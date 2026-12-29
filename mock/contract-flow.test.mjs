import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { request } from 'node:http'
import { randomUUID } from 'node:crypto'
import { mkdtempSync, readFileSync } from 'node:fs'
import { DatabaseSync } from 'node:sqlite'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { after, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { paths, mockContractFields } from './zhibang.mjs'
import { orderItemsInput, restoredSalesItems } from '../web/src/line-business-types.js'
import { isPolicyWriteRequest, POLICY_SCHEMA_HEADER, POLICY_SCHEMA_VERSION } from '../web/src/policy-schema.js'

const repo = fileURLToPath(new URL('..', import.meta.url))
const stackScript = join(repo, 'mock/e2e-stack.mjs')

// 三层端到端：开单服务 → 本地临时 zhibang-bridge → mock/zhibang.mjs。
// 显式设置 MOCK_TEST_* 时直接使用；否则尝试自己拉起一套临时环境，拉不起来就明确跳过。
// 设置 MOCK_TEST_REQUIRE_BRIDGE=1 时改为强制模式：环境起不来直接失败并打印排查提示（不跳过），
// 供 scripts/ci.sh 在本地强制跑通三层 e2e 使用。
const requireBridge = process.env.MOCK_TEST_REQUIRE_BRIDGE === '1'
const dropFirstContractResponse = process.env.MOCK_TEST_DROP_FIRST_CONTRACT_RESPONSE === '1'
const bridgeBin = process.env.MOCK_TEST_BRIDGE_BIN ||
  join(repo, '..', 'zhibang-bridge', 'target', 'debug', process.platform === 'win32' ? 'zhibang-bridge.exe' : 'zhibang-bridge')

function bridgeRequiredError(reason) {
  return new Error(
    '\n[contract-flow] MOCK_TEST_REQUIRE_BRIDGE=1：三层端到端测试必须真正运行，临时环境未就绪即失败（不再跳过）。\n' +
    reason.trim() + '\n' +
    '排查提示：先在 ../zhibang-bridge 仓库执行 cargo build --locked 构建 Bridge（默认期望二进制：' + bridgeBin + '，' +
    '也可用 MOCK_TEST_BRIDGE_BIN 指向已有构建产物）；再在开单仓库根目录 go build -o target/sales-go ./cmd/sales 构建开单服务；' +
    '也可以先运行 `node mock/e2e-stack.mjs start`，再用 MOCK_TEST_* 环境变量复用该环境。'
  )
}

let stackDir = null
const env = {
  sales: process.env.MOCK_TEST_SALES_URL,
  mock: process.env.MOCK_TEST_ZHIBANG_URL,
  log: process.env.MOCK_TEST_LOG,
  bridge: process.env.MOCK_TEST_BRIDGE_URL,
  mirror: process.env.MOCK_TEST_MIRROR_SALES_URL,
  headerTypeSales: process.env.MOCK_TEST_HEADER_TYPE_SALES_URL,
  coldBridge: process.env.MOCK_TEST_COLD_BRIDGE_URL,
}
let stackSkip = ''
if (!env.sales) {
  const dataDir = mkdtempSync(join(tmpdir(), 'sales-e2e-'))
  const started = spawnSync(process.execPath, [stackScript, 'start', '--data-dir', dataDir], {
    cwd: repo, encoding: 'utf8',
  })
  if (started.status === 0) {
    const manifest = JSON.parse(started.stdout.trim().split('\n').at(-1))
    stackDir = manifest.data_dir
    Object.assign(env, {
      sales: manifest.sales, mock: manifest.mock, log: manifest.log,
      bridge: manifest.bridge, mirror: manifest.mirror,
      headerTypeSales: manifest.header_type_sales, coldBridge: manifest.cold_bridge,
    })
  } else {
    stackSkip = (started.stderr || started.stdout || '未知错误').trim()
    if (requireBridge) throw bridgeRequiredError(stackSkip)
    console.warn('\n[contract-flow] 跳过三层端到端测试：无法自动拉起临时环境。\n' + stackSkip +
      '\n提示：先在 ../zhibang-bridge 执行 cargo build --locked 构建 Bridge（或设置 MOCK_TEST_BRIDGE_BIN 指向已有二进制），' +
      '再在开单仓库根目录 go build -o target/sales-go ./cmd/sales；也可以自行运行 mock/e2e-stack.mjs start 后设置 MOCK_TEST_* 环境变量。\n')
  }
}

function stopStack() {
  if (!stackDir) return
  const dir = stackDir
  stackDir = null
  spawnSync(process.execPath, [stackScript, 'stop', dir], { cwd: repo, encoding: 'utf8' })
}
after(stopStack)
process.on('exit', stopStack)

const sales = env.sales
const mock = env.mock
const log = env.log
// 三层链路的其余两层：临时 zhibang-bridge 与其后映射了整数单位键的取价镜像实例。
const bridge = env.bridge
// 冷启动 Bridge：没有字段选项成功缓存，用于验证页面结构变化且无上次好值时返回 502。
const coldBridge = env.coldBridge
const mirrorSales = env.mirror
// 头业务类型实例：ZHIBANG_CONTRACT_WRITE.header_fields 显式映射 506_0 的独立 sales 实例。
const headerTypeSales = env.headerTypeSales
const skipCatalogRun = sales && mock && log
  ? false : (stackSkip ? '临时三层环境未就绪：' + stackSkip : '未设置 MOCK_TEST_* 环境变量')
const skipFullRun = sales && mock && log && bridge && mirrorSales && headerTypeSales
  ? false : (stackSkip ? '临时三层环境未就绪：' + stackSkip : '未设置 MOCK_TEST_* 环境变量')
// 强制模式不允许任何一层缺失：缺环境变量同样直接失败，而不是悄悄跳过。
if (requireBridge && skipFullRun) throw bridgeRequiredError(skipFullRun)

function http(base, path, data, headers = {}, method = data === undefined ? 'GET' : 'POST') {
  const url = new URL(path, base)
  assert.equal(url.hostname, '127.0.0.1', 'Test must use loopback mock services')
  const body = data === undefined ? null : Buffer.from(JSON.stringify(data))
  const requestHeaders = { ...headers }
  const skipPolicySchema = requestHeaders.__skipPolicySchema === true
  delete requestHeaders.__skipPolicySchema
  const policyPath = url.pathname.startsWith('/api/') ? url.pathname.slice(4) : url.pathname
  const hasSchemaHeader = Object.keys(requestHeaders).some(key => key.toLowerCase() === POLICY_SCHEMA_HEADER.toLowerCase())
  if (!skipPolicySchema && base !== mock && isPolicyWriteRequest(policyPath, method) && !hasSchemaHeader) {
    requestHeaders[POLICY_SCHEMA_HEADER] = POLICY_SCHEMA_VERSION
  }
  return new Promise((resolve, reject) => {
    const req = request(url, {
      method, timeout: 45000,
      headers: { ...requestHeaders, ...(body && { 'Content-Type': 'application/json', 'Content-Length': body.length }) },
    }, response => {
      const chunks = []
      response.on('data', chunk => chunks.push(chunk))
      response.on('error', reject)
      response.on('end', () => {
        const raw = Buffer.concat(chunks)
        const result = raw.length && response.headers['content-type']?.includes('json')
          ? JSON.parse(raw.toString('utf8')) : raw
        resolve({ status: response.statusCode, headers: response.headers, body: result })
      })
    })
    req.on('error', reject)
    req.on('timeout', () => req.destroy(new Error('HTTP timeout: ' + path)))
    req.end(body ?? undefined)
  })
}

async function ok(base, path, data, headers) {
  const result = await http(base, path, data, headers)
  assert.equal(result.status, 200, JSON.stringify(result.body))
  return result
}

test('policy writes require exactly one X-Policy-Schema: 28 and reject legacy requests without side effects', {
  skip: skipCatalogRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'admin', password: 'mock-sales-admin' })
  const admin = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const write = headers => http(sales, '/api/admin/rules/1/1',
    { rebate_bps: 777, gift: null, enabled: true }, { ...admin, ...headers })
  const listPath = '/api/admin/rebate-rules?scope=customer_product&customer_id=1&product_id=1'
  const before = await ok(sales, listPath, undefined, admin)
  assert.equal((await write({ __skipPolicySchema: true })).status, 409)
  assert.equal((await write({ 'X-Policy-Schema': '27' })).status, 409)
  assert.equal((await write({ 'X-Policy-Schema': ['28', '28'] })).status, 409)
  assert.equal((await write({ 'X-Policy-Schema': '' })).status, 409)
  const unchanged = await ok(sales, listPath, undefined, admin)
  assert.deepEqual(unchanged.body, before.body, 'legacy policy writes must not mutate rules')
  try {
    const saved = await write({})
    assert.equal(saved.status, 200, JSON.stringify(saved.body))
    assert.equal(saved.body.rebate_bps, 777)
  } finally {
    assert.equal((await http(sales, '/api/admin/rules/1/1', undefined, admin, 'DELETE')).status, 204)
  }
})

test('staff drafts are private, revision-checked and consumed transactionally', {
  skip: skipCatalogRun,
}, async () => {
  const login = async (username, password) => {
    const result = await ok(sales, '/api/auth/login', { username, password })
    return { Cookie: result.headers['set-cookie'][0].split(';')[0] }
  }
  const [staff, admin, customer] = await Promise.all([
    login('mock', 'mock-password'), login('admin', 'mock-sales-admin'),
    login('customer', 'mock-sales-customer'),
  ])
  const id = randomUUID()
  const path = '/api/order-drafts/' + id
  const draft = {
    customer_id: 1, customer_name: '禾川商贸（模拟）', address: '测试地址',
    logistics_company: '顺丰速运', delivery_method: 'delivery', remark: '',
    items: [{ product_id: 1, quantity: 10, name: '荞麦窝窝头', code: 'DEMO-001', unit: '箱' }],
  }
  const save = (revision, data = draft) => http(sales, path, { revision, draft: data }, staff, 'PUT')
  const saved = await save(null)
  assert.equal(saved.status, 200)
  assert.equal(saved.body.draft.items[0].quantity, 10)
  assert.equal((await http(sales, path, undefined, admin)).status, 404)
  assert.equal((await http(sales, '/api/order-drafts', undefined, customer)).status, 403)
  assert.equal((await http(sales, path, { revision: saved.body.revision, draft }, admin, 'PUT')).status, 409)
  const matches = await Promise.all([
    save(saved.body.revision, { ...draft, remark: '窗口一' }),
    save(saved.body.revision, { ...draft, remark: '窗口二' }),
  ])
  assert.deepEqual(matches.map(result => result.status).sort(), [200, 409])
  const current = (await ok(sales, path, undefined, staff)).body
  assert.equal((await http(sales, path + '/' + saved.body.revision, undefined, staff, 'DELETE')).status, 409)
  assert.equal((await ok(sales, '/api/order-drafts', undefined, staff)).body.find(d => d.id === id).item_count, 1)

  const order = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 }, items: [{ product_id: 1, quantity: 10 }] }
  const quote = (await ok(sales, '/api/quote', order, staff)).body
  const submit = (revision, expected = quote) =>
    http(sales, '/api/orders', { ...order, draft: { id, revision }, expected }, staff)
  assert.equal((await submit(current.revision, { ...quote, total_cents: 1 })).status, 409)
  assert.equal((await submit(saved.body.revision)).status, 409)
  assert.equal((await ok(sales, path, undefined, staff)).body.revision, current.revision)
  const created = await submit(current.revision)
  assert.equal(created.status, 200)
  assert.equal(created.body.order.state, 'pending')
  assert.deepEqual((await submit(current.revision)).body, created.body)
  assert.equal((await http(sales, path, undefined, staff)).status, 404)
})

test('manual terms require authorization and preserve the order pricing audit', {
  skip: skipCatalogRun,
}, async () => {
  const staffLogin = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const customerLogin = await ok(sales, '/api/auth/login', { username: 'customer', password: 'mock-sales-customer' })
  const staff = { Cookie: staffLogin.headers['set-cookie'][0].split(';')[0] }
  const customer = { Cookie: customerLogin.headers['set-cookie'][0].split(';')[0] }
  const sale = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 }, items: [{ product_id: 1, quantity: 10 }] }
  const manual = {
    reason: '手工搭赠测试原因',
    prices: [{ product_id: 1, price_cents: 8000 }],
    gifts: [{ product_id: 2, quantity: 3, source_product_id: 1 }],
  }
  const input = { ...sale, manual_terms: manual }
  assert.equal((await http(sales, '/api/quote', input, customer)).status, 403)
  assert.equal((await http(sales, '/api/quote', { ...sale, manual_terms: { ...manual, reason: '' } }, staff)).status, 400)
  const quote = (await ok(sales, '/api/quote', input, staff)).body
  assert.equal(quote.total_cents, 80000)
  assert.equal(quote.rebate_cents, 1600)
  assert.equal(quote.lines[0].catalog_price_cents, 9200)
  const manualGiftLine = quote.lines.find(line => line.row_key === 'legacy-gift-0')
  assert.equal(manualGiftLine.gift, true)
  assert.equal(manualGiftLine.source_product_id, 1)
  const submitted = (await ok(sales, '/api/orders', { ...input, expected: quote }, staff)).body
  const detail = (await ok(sales, '/api/orders/' + submitted.order.id, undefined, customer)).body
  assert.equal(detail.snapshot.manual_terms, undefined)
  assert.equal(detail.snapshot.lines[0].catalog_price_cents, undefined)
  assert.equal(detail.snapshot.total_cents, 80000)
  const gifts = (await ok(sales, '/api/gifts?gift_origin=manual&order=' + submitted.order.number, undefined, staff)).body
  assert.equal(gifts.length, 1)
  assert.equal(gifts[0].line.quantity, 3)
})

test('sales service writes, reconciles, verifies and links contracts using HTTP', {
  skip: skipCatalogRun,
}, async () => {
  await ok(sales, '/')
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  assert.equal(login.body.can_submit_contract, true)
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const customerProfile = (await api('/customers?customer_id=1'))[0]
  assert.equal(customerProfile.category, '经销商')
  assert.equal(customerProfile.address, '苏州模拟收货点')
  const catalogProduct = (await api('/products?customer_id=1'))[0]
  assert.equal(catalogProduct.price_cents, 9200)
  assert.equal(Object.hasOwn(catalogProduct, 'tax_bps'), false)
  assert.equal(Object.hasOwn(catalogProduct, 'invoice_type'), false)
  const options = (kind, search = '', selected = '') => api('/catalog?' + new URLSearchParams({ kind, search, selected }))
  assert.deepEqual((await options('customers', 'c001')).map(row => row.id), ['1'])
  assert.deepEqual((await options('products', 'demo-002 箱')).map(row => row.id), ['2'])
  assert.deepEqual((await options('categories', '经销')).map(row => row.label), ['经销商'])
  assert.deepEqual((await options('products', '不存在', '1')).map(row => row.id), ['1'])
  assert.deepEqual((await api('/products?customer_id=2&product_id=1')).map(row => row.price_cents), [9800])

  const draft = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 }, items: [{ product_id: 1, quantity: 10 }] }
  const draftQuote = await api('/quote', draft)
  const { order: original } = await api('/orders', { ...draft, expected: draftQuote })
  const draftPath = '/orders/' + original.id
  const { order: returned } = await api(draftPath + '/actions', 'return')
  const revision = { ...draft, request_id: randomUUID(),
    items: [{ product_id: 1, quantity: 20 }] }
  const revise = input => http(sales, '/api' + draftPath + '/resubmit',
    { return_revision: returned.return_revision, input }, browser)
  assert.equal((await revise({ ...revision, expected: draftQuote })).status, 409)
  const revisedQuote = await api('/quote', revision)
  const payload = { ...revision, expected: revisedQuote }
  const retried = await Promise.all([revise(payload), revise(payload)])
  for (const result of retried) {
    assert.equal(result.status, 200)
    assert.equal(result.body.order.number, original.number)
    assert.equal(result.body.order.state, 'pending')
    assert.equal(result.body.order.total_cents, 184000)
    assert.equal(result.body.snapshot.lines[1].quantity, 4)
  }
  const { order: returnedAgain } = await api(draftPath + '/actions', 'return')
  assert.equal(returnedAgain.return_revision, returned.return_revision + 1)
  assert.equal((await revise({ ...payload, request_id: randomUUID() })).status, 409)
  assert.equal((await revise(payload)).body.order.state, 'returned')
  await api(draftPath + '/actions', 'cancel')

  const createOrder = async (quantity = 10) => {
    const customerProfile = (await api('/customers?customer_id=1'))[0]
    assert.equal(customerProfile.salesperson, '客户销售员甲')
    const input = { request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 }, items: [{ product_id: 1, quantity }],
      remark: '写入联调 "报价" \\ 核对',
      logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
    const quote = await api('/quote', input)
    assert.equal(quote.total_cents, 9200 * quantity)
    assert.equal(quote.rebate_cents, 184 * quantity)
    assert.equal(quote.lines[1]?.quantity, quantity === 10 ? 2 : undefined)
    const { order, snapshot } = await api('/orders', { ...input, expected: quote })
    assert.equal(snapshot.header.salesperson, '客户销售员甲')
    assert.equal(order.created_by, 'mock')
    const root = '/orders/' + order.id
    assert.equal((await http(sales, '/api' + root + '/contract-submit', {}, browser)).status, 409)
    return { root, id: order.id, number: order.number, input }
  }

  const lost = await createOrder(10)
  const countersBeforeLost = (await ok(mock, '/__test/counters')).body
  if (!dropFirstContractResponse) await ok(mock, '/__test/drop-next-add?on=1')
  const firstSubmission = await http(sales, '/api' + lost.root + '/actions', 'approve', browser)
  const lostApprovalStatus = firstSubmission.status
  assert.equal(firstSubmission.status, 409, JSON.stringify(firstSubmission.body))
  const uncertain = await api(lost.root)
  assert.equal(uncertain.order.state, 'pending')
  assert.equal(uncertain.order.contract_submitted, true)
  assert.equal(uncertain.events.some(event => event.action === 'approved'), false)
  const lostLedger = (await ok(mock, '/__test/contract-claim?order_id=' + lost.id)).body
  assert.equal(lostLedger.stage, 'conflict')
  assert.equal(lostLedger.conflict_reason, 'add_unconfirmed')
  assert.equal(lostLedger.add_outcome_state, 'uncertain')
  assert.equal(lostLedger.add_transport_outcome, 'bridge_error')
  assert.equal(lostLedger.add_http_status, 502)
  assert.equal(lostLedger.add_outcome_class, 'add_unconfirmed')
  assert.equal(lostLedger.confirmed_ord, '')
  assert.equal(lostLedger.observed_ord, '')
  assert.equal(lostLedger.detail_attempt, 0)
  const lostWrites = (await ok(mock, '/__test/contract-ledger?order_id=' + lost.id)).body
  assert.deepEqual(lostWrites.writes.map(write => [write.kind, write.state]), [['add', 'claimed']])
  assert.equal(lostWrites.writes[0].http_status, 0)
  assert.equal(lostWrites.claim.stage, 'conflict')
  assert.equal(lostWrites.claim.conflict_reason, 'add_unconfirmed')
  assert.equal(lostWrites.claim.confirmed_ord, '')
  assert.equal(lostWrites.claim.observed_ord, '')
  assert.equal(lostWrites.linked, undefined)
  assert.deepEqual(lostWrites.outcomes.map(outcome => [outcome.kind, outcome.state, outcome.http_status]),
    [['add', 'uncertain', 502]])
  assert.deepEqual(lostWrites.events, [])
  assert.equal(lostApprovalStatus, 409)
  const countersAfterLost = (await ok(mock, '/__test/counters')).body
  assert.equal(countersAfterLost.addCount - countersBeforeLost.addCount, 1)
  assert.equal(countersAfterLost.detailFieldsWriteCount - countersBeforeLost.detailFieldsWriteCount, 0)
  assert.equal((await http(sales, '/api' + lost.root + '/actions', 'return', browser)).status, 409)
  assert.equal((await http(sales, '/api' + lost.root + '/actions', 'cancel', browser)).status, 409)
  assert.equal((await http(sales, '/api' + lost.root, undefined, browser, 'DELETE')).status, 409)
  assert.equal((await http(sales, '/api' + lost.root + '/actions', 'approve', browser)).status, 409)
  assert.equal((await http(sales, '/api' + lost.root + '/contract-submit', {}, browser)).status, 409)
  assert.equal((await ok(mock, '/__test/counters')).body.addCount, countersAfterLost.addCount)
  const first = await createOrder(10)
  const submitPath = first.root + '/contract-submit'
  const linked = (await api(first.root + '/actions', 'approve')).order
  const successfulLedger = (await ok(mock, '/__test/contract-ledger?order_id=' + first.id)).body
  assert.deepEqual(successfulLedger.writes.map(write => [write.kind, write.state]), [
    ['add', 'claimed'], ['detail_post', 'claimed'],
  ])
  assert.equal(successfulLedger.claim.stage, 'confirmed')
  assert.equal(successfulLedger.claim.confirmed_ord, linked.zhibang_id)
  assert.equal(successfulLedger.claim.observed_ord, linked.zhibang_id)
  assert.equal(successfulLedger.linked.zhibang_id, linked.zhibang_id)
  assert.deepEqual(successfulLedger.outcomes.map(outcome => [outcome.kind, outcome.state, outcome.http_status]), [
    ['add', 'returned', 200], ['detail_post', 'returned', 200],
  ])
  assert.deepEqual(successfulLedger.events.map(event => event.action), ['approved'])
  const flow = (await ok(mock, '/__test/contract-flow?number=' + encodeURIComponent(first.number))).body.flow
  const firstDetail = flow.findIndex(entry => entry.step === 'detail')
  const patchPage = flow.findIndex(entry => entry.step === 'patch-page')
  const patchRequest = flow.findIndex(entry => entry.step === 'patch')
  const postPatchDetail = flow.findIndex((entry, index) => index > patchRequest && entry.step === 'detail')
  assert.equal(flow[0].step, 'add')
  assert.equal(flow[0].status, 200)
  assert(firstDetail > 0 && patchPage > firstDetail && patchRequest > patchPage && postPatchDetail > patchRequest, JSON.stringify(flow))
  assert.equal(flow[patchPage].status, 200)
  assert.equal(flow[patchRequest].status, 200)
  assert(flow.filter(entry => entry.step === 'detail').every(entry => entry.status === 200))
  assert.equal(linked.state, 'approved')
  assert.equal(linked.zhibang_number, first.number)
  assert.ok(linked.zhibang_id)
  assert.equal((await http(sales, '/api' + first.root, undefined, browser, 'DELETE')).status, 409)
  assert.equal((await api(submitPath, {})).order.zhibang_id, linked.zhibang_id)
  assert.equal((await api(first.root + '/actions', 'approve')).order.zhibang_id, linked.zhibang_id)
  assert.equal((await api(first.root)).events.filter(event => event.action === 'approved').length, 1)
  const successfulAdd = (await ok(mock, '/__test/last-contract-add')).body.body
  assert.equal(successfulAdd.SalesPersonName, '客户销售员甲')
  assert.notEqual(successfulAdd.SalesPersonName, 'mock')

  const { contract: firstContract } = await api(first.root + '/contract-preview')
  {
    const contract = firstContract
    const { input } = first
    assert.equal(contract.DeliveryAddress, input.address)
    assert.equal(contract.DeliveryWay, '送货')
    assert.equal(contract.Remark, input.remark)
    assert.equal(contract.Extras, undefined)
    assert.equal(contract.contractList[0].InvoiceTypeName, input.header.invoice_type)
    assert(contract.contractList.every(line => line.TaxRate === 13 && line.IsTax === 1))
    assert.equal(contract[mockContractFields.freightAmount], undefined)
  }

  const { body: { header } } = await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' }, { id: 'serialnum', val: 'txt:e2e' },
  ] })
  const tokenHeader = { 'ZBAPI-Token': header.session }
  const { body: { Data: detail } } = await ok(mock, paths.contractDetail, { ord: linked.zhibang_id }, tokenHeader)
  assert.equal(detail.SeleManName, '客户销售员甲')
  assert.equal(detail.CateName, '客户销售员甲')
  assert.equal(detail.Money1, 920)
  assert.equal(detail.Extras, undefined)
  assert.equal(detail.Intro4, '苏州模拟收货点')
  assert.equal(detail.Intro5, '送货')
  assert.equal(detail.Intro2, '写入联调 "报价" \\ 核对')
  assert.equal(detail[mockContractFields.rebateAmount], 18.4)
  assert.match(detail[mockContractFields.giftSummary], /搭赠 1 行/)
  assert.deepEqual(detail.contractlist.map(line => [line.num1, line.priceAfterTax]), [[10, 92], [2, 0]])
  assert(detail.contractlist.every(line => line.InvoiceType === '模拟业务票据'))
  assert(detail.contractlist.every(line => line.taxRate === 13 && line.isTax === 1))

  const fullForm = {
    request_id: randomUUID(), order_number: 'FULL-FORM-' + randomUUID().slice(0, 8), customer_id: 1,
    header: {
      date: '2026-12-02', department: '销售一部', salesperson: 'mock', business_type: '促销',
      recipient: '张三', recipient_phone: '13800000000',
      discount_mode: 'amount', discount_value: 1000, invoice_plan: 'deferred',
      invoice_type: '单据专用票据', invoice_tax_rate: 13,
    },
    address: '苏州全字段收货点', logistics_company: '顺丰速运', delivery_method: 'delivery',
    items: [{ product_id: 1, quantity: 10, auxiliary_quantity: '20', warehouse: '一号仓',
      storage_location: 'A-01', outbound_method: '正常出库', note: '按原味包装', points: 3 }],
    remark: '整单备注',
  }
  const fullQuote = await api('/quote', fullForm)
  assert.equal(fullQuote.total_cents, 91000)
  assert.equal(fullQuote.discount_cents, 1000)
  assert.equal(fullQuote.rebate_cents, 1820)
  const fullOrder = await api('/sales-contracts', { ...fullForm, expected: fullQuote })
  assert.equal(fullOrder.order.state, 'approved')
  // 订单编号由系统按日生成，客户端传入的 order_number 只为旧请求体兼容保留。
  assert.equal(fullOrder.order.zhibang_number, fullOrder.order.number)
  assert.ok(fullOrder.order.zhibang_id)
  const { contract: fullPayload } = await api('/orders/' + fullOrder.order.id + '/contract-preview')
  assert.equal(fullPayload['!B__SysCusmf_0_11001_505_0'], undefined)
  assert.equal(fullPayload['!B__SysCusmf_0_11001_507_0'], undefined)
  const { body: { Data: fullDetail } } = await ok(mock, paths.contractDetail, { ord: fullOrder.order.zhibang_id }, tokenHeader)
  assert.equal(fullDetail.Money1, 910)
  assert.equal(fullDetail.Extras, undefined)
  assert.equal(fullDetail.Intro2, '整单备注')
  // 实测 506_0 不回写且默认配置已不再发送：详情顶层不应出现该键。
  assert.equal(fullDetail[mockContractFields.businessType], undefined)
  assert.equal(fullDetail.DepartmentName, '销售一部')
  assert.equal(fullDetail.SalesPersonName, 'mock')
  assert.equal(fullDetail.DeliveryRecipient, '张三')
  assert.equal(fullDetail.DeliveryPhone, '13800000000')
  // 模拟环境保存的是旧配置 deferred_invoice_mode=1（汇总）；启动归一后按明细模式提交。
  assert.equal(fullDetail.InvoiceMode, '2')
  assert.equal(fullDetail.contractlist[0].InvoiceType, '单据专用票据')
  assert.equal(fullDetail.contractlist[0].taxRate, 13)
  assert.equal(fullDetail.contractlist[0].isTax, 1)
  assert.equal(fullDetail.contractlist[0].concessions, '10')
  // 主销售服务使用 archive_units（单位键 +100），件为106；取价镜像的 units 才是6。
  assert.equal(fullDetail.contractlist[0].AssistUnit, 106)
  assert.equal(fullDetail.contractlist[0].AssistNum, 14.127907)
  const fullAdd = (await ok(mock, '/__test/last-contract-add')).body.body
  const fullSentLine = JSON.parse(fullAdd.contractList)[0]
  // 新增载荷沿用主销售服务的档案单位 ID，与详情回读保持一致。
  assert.equal(fullSentLine.AssistUnit, 106)
  assert.equal(fullSentLine.AssistNum, 14.127907)
  assert.equal(typeof fullSentLine.AssistNum, 'number')
  assert.equal(fullDetail.contractlist[0].WarehouseName, '一号仓')
  assert.equal(fullDetail.contractlist[0].LocationName, 'A-01')
  assert.equal(fullDetail.contractlist[0].DeliveryMethod, '正常出库')
  assert.equal(fullDetail.contractlist[0].Jf, '3')
  assert.equal(fullDetail.contractlist[0].Intro, '按原味包装')
  assert.equal((await api('/orders/' + fullOrder.order.id)).snapshot.header.invoice_plan, 'deferred')

  const second = await createOrder(1)
  const concurrent = await Promise.all(Array.from({ length: 3 }, () =>
    http(sales, '/api' + second.root + '/actions', 'approve', browser)))
  assert.ok(concurrent.some(result => result.status === 200))
  assert.ok(concurrent.every(result => [200, 409].includes(result.status)))
  assert.equal((await api(second.root)).order.zhibang_number, second.number)

  const wrong = await createOrder()
  const contract = structuredClone(firstContract)
  contract.HTId = wrong.number
  contract.contractList[0].Price = 1
  contract.contractList = JSON.stringify(contract.contractList)
  const countersBeforeWrong = (await ok(mock, '/__test/counters')).body
  assert.equal((await ok(mock, paths.contractAdd, contract, tokenHeader)).body.Code, 200)
  assert.equal((await http(sales, '/api' + wrong.root + '/actions', 'approve', browser)).status, 409)
  assert.equal((await api(wrong.root)).order.state, 'pending')
  assert.equal((await api(wrong.root)).order.zhibang_number, null)
  const countersAfterWrong = (await ok(mock, '/__test/counters')).body
  assert.equal(countersAfterWrong.addCount, countersBeforeWrong.addCount + 1)
  assert.equal(countersAfterWrong.detailFieldsWriteCount, countersBeforeWrong.detailFieldsWriteCount)
  const wrongLookup = (await ok(mock, paths.contractList, { session: header.session, cmdkey: 'refresh',
    datas: [{ id: 'htbh', val: wrong.number }] })).body.body.source.table
  const wrongCandidate = String(wrongLookup.rows[0][0])
  {
    const db = new DatabaseSync(join(dirname(log), 'sales.sqlite'))
    try {
      const claim = db.prepare('SELECT stage,conflict_reason,observed_ord,candidate_ids_json FROM contract_claims WHERE order_id=?').get(wrong.id)
      assert.equal(claim?.stage, 'conflict')
      assert.equal(claim?.conflict_reason, 'contract_preexisting')
      assert.equal(db.prepare('SELECT send_attempt FROM contract_claims WHERE order_id=?').get(wrong.id).send_attempt, 0)
      const linkedCount = db.prepare('SELECT COUNT(*) AS n FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL').get(wrong.id)
      assert.equal(linkedCount.n, 0)
      const approvalCount = db.prepare("SELECT COUNT(*) AS n FROM order_events WHERE order_id=? AND action='approved'").get(wrong.id)
      assert.equal(approvalCount.n, 0)
      const rebateCount = db.prepare('SELECT COUNT(*) AS n FROM rebate_entries WHERE order_id=?').get(wrong.id)
      assert.equal(rebateCount.n, 0)
    } finally {
      db.close()
    }
  }

  // 有发送凭证的错价单：首次 add 断应答落库发送凭证，随后上游价格被改；回查触发 verify/mismatch，零后续写入。
  const tampered = await createOrder()
  const countersBeforeTampered = (await ok(mock, '/__test/counters')).body
  await ok(mock, '/__test/drop-next-add?on=1')
  assert.equal((await http(sales, '/api' + tampered.root + '/actions', 'approve', browser)).status, 409)
  assert.equal((await ok(mock, `/__test/mutate-contract-price?htbh=${encodeURIComponent(tampered.number)}&price=1`)).body.mutated, true)
  assert.equal((await http(sales, '/api' + tampered.root + '/actions', 'approve', browser)).status, 409)
  assert.equal((await api(tampered.root)).order.state, 'pending')
  assert.equal((await api(tampered.root)).order.zhibang_number, null)
  const countersAfterTampered = (await ok(mock, '/__test/counters')).body
  assert.equal(countersAfterTampered.addCount, countersBeforeTampered.addCount + 1)
  assert.equal(countersAfterTampered.detailFieldsWriteCount, countersBeforeTampered.detailFieldsWriteCount)

  const added = readFileSync(log, 'utf8').split(/\r?\n/)
    .filter(line => line.startsWith('{')).map(line => JSON.parse(line))
    .filter(record => record.path === paths.contractAdd)
  for (const number of [lost.number, first.number, second.number, wrong.number, tampered.number]) {
    assert.equal(added.filter(record => record.request.number === number).length, 1)
  }
  const audit = readFileSync(join(dirname(log), 'sales-error.log'), 'utf8')
    .split(/\r?\n/).filter(line => line.startsWith('{')).map(line => JSON.parse(line))
  assert(audit.some(row => row.event === 'order.result' && row.data.operation === 'create' &&
    row.data.order_id === first.id && row.data.order_number === first.number))
  const progress = id => audit.filter(row => row.event === "contract.progress" && row.data.order_id === id).map(row => row.data.stage)
  assert.deepEqual(progress(first.id).filter(stage => ['add', 'patch', 'attach'].includes(stage)), ['add', 'patch', 'attach'])
  assert.deepEqual(progress(lost.id).filter(stage => ['add', 'patch', 'attach'].includes(stage)), ['add'])
  assert(progress(first.id).includes("attach"))
  assert(!progress(wrong.id).includes("add"))
  assert.deepEqual(progress(tampered.id).filter(stage => ["add", "patch", "attach"].includes(stage)), ["add"])
  assert(!JSON.stringify(audit).includes(header.session))
  assert(!JSON.stringify(audit).includes('mock-password'))

  const adjustment = { request_id: randomUUID(), amount_cents: 400, reason: '测试部分退货' }
  assert([404, 405].includes((await http(sales, '/api' + first.root + '/rebate-adjustments', adjustment, browser)).status))
  const admin = await ok(sales, '/api/auth/login', { username: 'admin', password: 'mock-sales-admin' })
  const adminHeaders = { Cookie: admin.headers['set-cookie'][0].split(';')[0] }
  const adminCatalog = await ok(sales, '/api/catalog?kind=products&selected=2', undefined, adminHeaders)
  assert.ok(adminCatalog.body.some(row => row.id === '2'))
  const { body: report } = await ok(sales, '/api/rebates', undefined, adminHeaders)
  assert.equal(report.customers[0].total_cents, 3844)
  const workbook = await ok(sales, '/api/month-end/export', undefined, adminHeaders)
  assert.match(workbook.headers['content-type'], /spreadsheet/)
  assert.equal(workbook.body.subarray(0, 2).toString(), 'PK')

  // 智邦新增可能丢弃辅助两列。用真实服务走完首次授权、补写及最终回读。
  const zeroAux = { ...fullForm, request_id: crypto.randomUUID(), remark: 'MOCK-ZERO-AUX' }
  const patched = await api('/sales-contracts', { ...zeroAux, expected: await api('/quote', zeroAux) })
  assert.equal(patched.order.state, 'approved')
  const initialLine = (await ok(mock, '/__test/last-detail-save')).body.before.contractlist[0]
  assert.equal(initialLine.AssistUnit, 0)
  assert.equal(initialLine.AssistNum, '0.000000000000')
  const patchedDetail = await ok(mock, paths.contractDetail, { ord: patched.order.zhibang_id }, tokenHeader)
  const patchedLine = patchedDetail.body.Data.contractlist[0]
  assert.equal(String(patchedLine.AssistUnit), '106')
  assert.equal(Number(patchedLine.AssistNum), 14.127907)
  assert.equal(Number(patchedLine.sysIcusIInheritIdIidI4103), 891.8)
})

test('customer price, admin member access and normalized fulfillment through HTTP', {
  skip: skipCatalogRun,
}, async () => {
  async function login(username, password) {
    const result = await ok(sales, '/api/auth/login', { username, password })
    return { Cookie: result.headers['set-cookie'][0].split(';')[0] }
  }
  const [customer, other, admin, reviewer] = await Promise.all([
    login('customer', 'mock-sales-customer'), login('othercustomer', 'mock-sales-customer'),
    login('admin', 'mock-sales-admin'), login('mock', 'mock-password'),
  ])
  const call = (headers, path, body) => http(sales, '/api' + path, body, headers)
  const get = (headers, path, body) => ok(sales, '/api' + path, body, headers).then(r => r.body)
  assert.deepEqual((await get(customer, '/customers')).map(row => row.id), [1])
  assert.equal((await call(customer, '/customers?customer_id=2')).status, 404)
  assert.equal((await call(customer, '/products?customer_id=2&product_id=1')).status, 404)
  assert.equal((await get(customer, '/products?customer_id=1&product_id=1'))[0].price_cents, 9200)
  assert.equal((await get(other, '/products?customer_id=2&product_id=1'))[0].price_cents, 9800)
  assert.equal((await call(customer, '/catalog?kind=categories')).status, 403)
  assert.deepEqual((await get(customer, '/catalog?kind=products&search=demo-002')).map(row => row.id), ['2'])
  for (const path of ['/admin/rules', '/gifts', '/rebates', '/orders/export', '/month-end/export']) {
    assert.equal((await call(customer, path)).status, 403, path)
  }

  const input = { request_id: randomUUID(), customer_id: 1, order_number: 'MOCK-FULFILLMENT-9001',
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 }, items: [{ product_id: 1, quantity: 10 }] }
  assert.equal((await call(customer, '/quote', { ...input, customer_id: 2 })).status, 404)
  // 商品 2 起订 2、按 2 的倍数：数量不合规的行逐行降级为 line_errors，其余行照常试算。
  const restricted = { ...input, items: [{ product_id: 2, quantity: 1 }] }
  const restrictedQuote = await get(customer, '/quote', restricted)
  assert.equal(restrictedQuote.lines.length, 0)
  assert.equal(restrictedQuote.line_errors[0].code, 'quantity_rule')
  const oddQuote = await get(customer, '/quote', { ...restricted, items: [{ product_id: 2, quantity: 3 }] })
  assert.equal(oddQuote.line_errors[0].code, 'quantity_rule')
  const pickup = await get(customer, '/quote', {
    ...restricted, items: [{ product_id: 2, quantity: 2 }], delivery_method: 'pickup', address: '不用于自提',
  })
  assert.equal(pickup.delivery_method, 'pickup')
  assert.equal(pickup.address, '')
  const quote = await get(customer, '/quote', input)
  assert.equal(quote.total_cents, 92000)
  assert.equal(quote.rebate_cents, null)
  assert.equal(quote.lines[1].quantity, 2)
  assert.equal(quote.lines[1].policy, null)
  const { order } = await get(customer, '/orders', { ...input, expected: quote })
  assert.equal(order.created_by, undefined)
  const storedDetail = await get(admin, '/orders/' + order.id)
  const storedOrder = storedDetail.order
  assert.equal(storedOrder.created_by, 'customer')
  assert.equal(storedDetail.snapshot.header.salesperson, '客户销售员甲')
  const root = '/orders/' + order.id
  const otherInput = { ...input, request_id: randomUUID(), customer_id: 2, order_number: 'MOCK-FULFILLMENT-9003' }
  const otherQuote = await get(other, '/quote', otherInput)
  const otherOrder = (await get(other, '/orders', { ...otherInput, expected: otherQuote })).order
  assert.equal((await call(other, '/orders/' + otherOrder.id + '/actions', 'approve')).status, 403)
  assert.equal((await http(sales, '/api/orders/' + otherOrder.id, undefined, customer, 'DELETE')).status, 404)
  assert.equal((await call(other, root)).status, 404)
  assert.equal((await call(other, root + '/fulfillment')).status, 404)
  assert.equal((await get(other, '/orders')).length, 1)
  assert.equal((await call(customer, root + '/actions', 'approve')).status, 403)
  assert.equal((await call(customer, root + '/contract-submit', {})).status, 403)
  assert.equal((await call(customer, root + '/contract-preview')).status, 403)
  assert.equal((await get(reviewer, '/orders')).find(row => row.order.id === order.id).can_review, true)
  assert.equal((await call(admin, root + '/actions', 'approve')).status, 403)
  assert.equal((await get(admin, root)).order.state, 'pending')
  const approval = await call(reviewer, root + '/actions', 'approve')
  assert.equal(approval.status, 200, JSON.stringify(approval.body))
  const reviewed = await get(admin, root)
  assert.equal(reviewed.order.source, 'customer')
  assert.equal(reviewed.order.created_by, 'customer')
  assert.equal(reviewed.order.state, 'approved')
  assert.equal(reviewed.snapshot.header.salesperson, '客户销售员甲')
  assert.equal(reviewed.events[0].actor, 'mock')
  const contractAdd = (await ok(mock, '/__test/last-contract-add')).body.body
  assert.equal(contractAdd.SalesPersonName, '客户销售员甲')
  assert.equal((await get(reviewer, '/orders?operator=customer&customer_id=1')).length, 1)
  assert.equal((await get(reviewer, '/orders/export?operator=customer&customer_id=1')).subarray(0, 2).toString(), 'PK')

  const progress = root + '/fulfillment'
  assert.equal((await get(customer, progress)).production.status, 'pending')
  const number = (await get(customer, root)).order.number
  assert.equal((await get(customer, root)).order.zhibang_number, undefined)
  // mock 智邦按新增顺序分配合同内部 ID，必须取本单回写值；'9001' 只是取价方案的编号。
  const contract = reviewed.order.zhibang_id
  const timestamp = shift => new Date(Date.now() + shift * 1000).toISOString()
  const line = (id, contract_id, product_name) => ({
    id, contract_id, product_name, product_code: 'DEMO-001', quantity_millis: 2500,
    unit: '箱', delivery_date: '2026-12-03',
  })
  const plan = (id, lines) => ({
    id, number: 'PLAN-' + id, title: '模拟生产计划', approval_status: '已审批',
    preplan_numbers: ['PRE-1'], contract_ids: [contract, '9002'], lines,
  })
  const observed_at = timestamp(-3)
  const data = {
    contract_number: number, contract_id: contract, source: '脱敏模拟导出', observed_at,
    update: { section: 'production', plans: [
      plan('1', [line('a', contract, '荞麦窝窝头'), line('b', '9002', '其他客户商品'), line('c', null, '未归属商品')]),
      plan('2', []),
    ] },
  }
  assert.equal((await call(customer, progress, data)).status, 403)
  assert.equal((await call(admin, progress, { ...data, contract_number: 'OTHER' })).status, 409)
  const invalid = { ...data, update: { ...data.update, plans: [plan('bad', [line('a', contract, '商品'), line('a', contract, '重复行')])] } }
  assert.equal((await call(admin, progress, invalid)).status, 400)
  assert.equal((await call(admin, progress, data)).status, 204)
  assert.equal((await call(admin, progress, data)).status, 204)
  assert.equal((await call(admin, progress, { ...data, contract_id: '9876' })).status, 400)
  const available = (await get(customer, progress)).production
  assert.equal(available.status, 'available')
  assert.equal(available.entries[0].id, undefined)
  assert.equal(available.entries[0].number, undefined)
  assert.equal(available.entries.length, 2)
  assert.equal(available.entries[0].lines.length, 1)
  assert.equal(available.entries[0].lines[0].quantity_millis, 2500)
  assert.equal(available.entries[0].lines[0].contract_id, undefined)
  assert.equal((await get(reviewer, progress)).production.entries[0].number, 'PLAN-1')

  const failure = { ...data, observed_at: timestamp(-2), update: {
    section: 'failure', failed_section: 'production', issue: 'incomplete',
  } }
  assert.equal((await call(admin, progress, failure)).status, 204)
  assert.equal((await call(admin, progress, data)).status, 409)
  const previous = (await get(reviewer, progress)).production
  assert.equal(previous.status, 'error')
  assert.equal(previous.issue, 'incomplete')
  assert.equal(previous.verified_at, available.verified_at)
  assert.equal(previous.entries.length, 2)
  const shipment = { ...data, observed_at: timestamp(-90_000), update: { section: 'shipment', shipments: [
    { id: '1', number: 'SHIP-1', shipped_date: '2026-12-02', lines: [line('s1', contract, '荞麦窝窝头')] },
  ] } }
  assert.equal((await call(admin, progress, shipment)).status, 204)
  const final = await get(customer, progress)
  assert.equal(final.shipment.status, 'stale')
  assert.equal(final.shipment.entries[0].shipped_date, '2026-12-02')
  assert.equal(final.production.status, 'error')
  const empty = { ...data, observed_at: timestamp(-1), update: { section: 'production', plans: [] } }
  assert.equal((await call(admin, progress, empty)).status, 204)
  assert.equal((await get(customer, progress)).production.status, 'empty')
  assert.equal((await call(customer, progress + '/refresh-shipment', {})).status, 403)
  const pulled = await call(admin, progress + '/refresh-shipment', {})
  assert.equal(pulled.status, 204)
  const remoteShipment = (await get(admin, progress)).shipment
  assert.equal(remoteShipment.status, 'available')
  assert.equal(remoteShipment.entries[0].number, 'MOCK-SHIP-' + contract)
  assert.deepEqual(remoteShipment.entries[0].lines.map(row => row.quantity_millis), [2500])

  const otherRoot = '/orders/' + otherOrder.id
  assert.equal((await call(customer, '/admin/members', { username: 'mock' })).status, 403)
  assert.equal((await call(admin, '/admin/members', { username: 'customer' })).status, 409)
  assert.equal((await call(admin, '/admin/members', { username: 'mock' })).status, 204)
  assert.deepEqual(await get(reviewer, '/admin/members'), ['mock'])
  const member = await get(reviewer, '/auth/session')
  assert.equal(member.provider, 'zhibang')
  assert.equal(member.can_manage_settings, true)
  assert.equal(member.can_submit_contract, true)
  await get(reviewer, otherRoot + '/actions', 'approve')
  // 人员管理：角色写在 accounts 表，审核/财务账号可审任意客户，内置管理员与当前登录账号不可删。
  const created = await http(sales, '/api/personnel/accounts', { username: 'finance-1', role: 'review_finance' }, reviewer)
  assert.equal(created.status, 201)
  assert.equal(created.body.account.username, 'finance-1')
  assert.equal(created.body.account.role, 'review_finance')
  assert.equal((await call(customer, '/personnel/accounts')).status, 403)
  assert.equal((await call(reviewer, '/personnel/accounts', { username: 'finance-1', role: 'review_finance' })).status, 409)
  const personnel = await get(reviewer, '/personnel/accounts')
  assert(personnel.accounts.some(row => row.username === 'finance-1' && row.role === 'review_finance'))
  assert.equal((await http(sales, '/api/personnel/accounts/finance-1', undefined, reviewer, 'DELETE')).status, 204)
  assert.equal((await http(sales, '/api/personnel/accounts/admin', undefined, reviewer, 'DELETE')).status, 400)
  assert.equal((await http(sales, '/api/personnel/accounts/mock', undefined, reviewer, 'DELETE')).status, 400)
  assert.equal((await get(reviewer, otherRoot)).can_review, true)
  const disposableInput = { ...input, order_number: 'MOCK-DELETE-' + randomUUID().slice(0, 8), request_id: randomUUID() }
  const disposableQuote = await get(customer, '/quote', disposableInput)
  const disposable = (await get(customer, '/orders', { ...disposableInput, expected: disposableQuote })).order
  const disposablePath = '/api/orders/' + disposable.id
  assert.equal((await http(sales, disposablePath, undefined, other, 'DELETE')).status, 404)
  assert.equal((await http(sales, disposablePath, undefined, reviewer, 'DELETE')).status, 200)
  assert.equal((await http(sales, disposablePath, undefined, admin)).status, 404)
  assert(!(await get(customer, '/orders')).some(row => row.order.id === disposable.id))
  const badProgress = otherRoot + '/fulfillment'
  assert.equal((await call(admin, badProgress + '/refresh-shipment', {})).status, 502)
  assert.equal((await get(other, badProgress)).shipment.status, 'error')
})

test('gift and rebate matrix preserves calculated snapshots through contract middleware', {
  skip: skipCatalogRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const rulePath = '/api/admin/rules/1/'
  const gift = { product_id: 2, buy_quantity: 3, quantity: 2, label: '买三赠二', repeat: true, max_uses: null }
  const rule = (rebate_bps, extra = {}) => ({ rebate_bps, gift: null, enabled: true, ...extra })
  const cases = [
    { name: '门槛前', quantity: 2, rule: rule(333, { gift }), total: 18400, rebate: 613, gifts: [] },
    { name: '正好门槛', quantity: 3, rule: rule(333, { gift }), total: 27600, rebate: 919, gifts: [2] },
    { name: '循环取整', quantity: 8, rule: rule(333, { gift }), total: 73600, rebate: 2451, gifts: [4] },
    // 通用档（商品 1 买 10 赠 2）与客户档同时命中：每条规则各出一行，客户行在前。
    { name: '循环上限', quantity: 10, rule: rule(333, { gift: { ...gift, max_uses: 2 } }), total: 92000, rebate: 3064, gifts: [4, 2] },
    { name: '仅赠一次', quantity: 10, rule: rule(0, { gift: { ...gift, repeat: false } }), total: 92000, rebate: 0, gifts: [2, 2] },
    { name: '单位定额', quantity: 4, rule: rule(0, { rebate_per_unit_cents: 125, gift }), total: 36800, rebate: 500, gifts: [2] },
    { name: '有效期外回退', quantity: 10, rule: rule(9000, { ends_on: '2000-01-01', gift }), total: 92000, rebate: 1840, gifts: [2] },
    { name: '混合商品统一舍入', quantity: 1, rule: rule(333), secondRule: rule(333),
      items: [{ product_id: 1, quantity: 1 }, { product_id: 3, quantity: 1 }],
      manual_terms: { reason: '分币舍入验收', prices: [{ product_id: 1, price_cents: 15 }, { product_id: 3, price_cents: 15 }], gifts: [] },
      total: 30, rebate: 1, gifts: [] },
    { name: '定额与比例混合', quantity: 1, rule: rule(0, { rebate_per_unit_cents: 125 }), secondRule: rule(333),
      items: [{ product_id: 1, quantity: 1 }, { product_id: 3, quantity: 1 }], total: 20400, rebate: 498, gifts: [] },
    { name: '自动加手工搭赠', quantity: 3, rule: rule(200, { gift }),
      manual_terms: { reason: '额外搭赠验收', prices: [], gifts: [{ product_id: 3, quantity: 1, source_product_id: 1 }] },
      total: 27600, rebate: 552, gifts: [2, 1] },
  ]
  const auth = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' }, { id: 'serialnum', val: 'txt:matrix' },
  ] })).body.header.session
  try {
    for (const sample of cases) {
      await api('/admin/rules/1/1', sample.rule)
      await api('/admin/rules/1/3', sample.secondRule ?? rule(0))
      const input = { request_id: randomUUID(), customer_id: 1,
        header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
        items: sample.items ?? [{ product_id: 1, quantity: sample.quantity }],
        ...(sample.manual_terms && { manual_terms: sample.manual_terms }), remark: sample.name }
      const quote = await api('/quote', input)
      assert.equal(quote.total_cents, sample.total, sample.name)
      assert.equal(quote.rebate_cents, sample.rebate, sample.name)
      assert.deepEqual(quote.lines.filter(line => line.gift).map(line => line.quantity), sample.gifts, sample.name)
      assert(quote.lines.filter(line => line.gift).every(line => line.price_cents === 0))
      const { order } = await api('/orders', { ...input, expected: quote })
      const root = '/orders/' + order.id
      // A subsequent rule edit must not alter the submitted order or its contract.
      await api('/admin/rules/1/1', rule(9999))
      const { order: linked } = await api(root + '/actions', 'approve')
      const preview = await api(root + '/contract-preview')
      assert.equal(Math.round(preview.contract[mockContractFields.rebateAmount] * 100), sample.rebate)
      assert.equal((await api(root + '/contract-submit', {})).order.zhibang_id, linked.zhibang_id)
      const detail = (await ok(mock, paths.contractDetail, { ord: Number(linked.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
      assert.equal(Math.round(detail.Money1 * 100), sample.total)
      assert.equal(Math.round(detail[mockContractFields.rebateAmount] * 100), sample.rebate)
      assert.deepEqual(detail.contractlist.filter(line => /^(搭赠|手工赠送)/.test(line.Intro)).map(line => line.num1), sample.gifts)
      const saved = await api(root)
      assert.equal(saved.snapshot.rebate_cents, sample.rebate)
      // 4089 与快照逐行一致：赠品行是规则名/手工赠送，正常行是返利类型名。
      assert.deepEqual(
        detail.contractlist.map(row => row.sysIcusIInheritIdIidI4089 ?? ''),
        saved.snapshot.lines.map(line => line.discount_policy ?? ''),
        sample.name)
    }
  } finally {
    for (const id of [1, 3]) {
      assert.equal((await http(sales, rulePath + id, undefined, browser, 'DELETE')).status, 204)
    }
  }
})

test('customer-product freight is frozen at order creation and written to the contract freight field', {
  skip: skipFullRun,
}, async () => {
  const session = async (username, password) => {
    const login = await ok(mirrorSales, '/api/auth/login', { username, password })
    return { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  }
  const [staff, customer] = await Promise.all([
    session('mock', 'mock-password'), session('customer', 'mock-sales-customer'),
  ])
  const api = (path, data) => ok(mirrorSales, '/api' + path, data, staff).then(result => result.body)
  const revisions = new Map()
  const writeRate = async (product, unit_cents) => {
    const path = `/api/admin/freight/1/${product}`
    const result = await http(mirrorSales, path, { unit_cents, expected_revision: revisions.get(path) ?? null }, staff, 'PUT')
    if (result.status === 200) revisions.set(path, result.body.revision)
    return result
  }
  const input = {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    freight_mode: '公司承担客户代付',
    items: [{ product_id: 1, quantity: 10 }, { product_id: 3, quantity: 2 }],
  }
  const giftRule = '/admin/rules/1/1'
  assert.equal((await http(mirrorSales, '/api/admin/freight', undefined, customer)).status, 403)
  assert.equal((await writeRate(1, -1)).status, 400)
  await api(giftRule, { rebate_bps: 200,
    gift: { product_id: 2, buy_quantity: 10, quantity: 1, label: '运费联调赠品' } })
  try {
    const originalQuote = await api('/quote', input)
    assert.equal((await writeRate(1, 125)).status, 200)
    assert.equal((await writeRate(2, 500)).status, 200)
    assert.equal((await writeRate(3, 101)).status, 200)
    const rates = (await api('/admin/freight?customer_id=1&product_id=3')).rates
    assert.equal(rates.length, 1)
    assert.equal(rates[0].customer_id, 1)
    assert.equal(rates[0].product_id, 3)
    assert.equal(rates[0].unit_cents, 101)
    // 列表直接带客户和商品名称，前端不再按 ID 展示。
    assert.equal(rates[0].customer_name, '禾川商贸（模拟）')
    assert.equal(rates[0].product_name, '杂粮发糕')
    assert.equal(rates[0].product_code, 'DEMO-003')
    const quote = await api('/quote', input)
    // 125×10（正常销售 1）+101×2（正常销售 3）+125×1 和 125×2（自动搭赠继承来源行费率）。
    assert.equal(quote.freight_cents, 1827)
    assert.equal(quote.freight_mode, '公司承担客户代付')
    assert.equal(quote.total_cents, originalQuote.total_cents)
    assert.equal(quote.rebate_cents, originalQuote.rebate_cents)
    assert(quote.lines.some(line => line.gift && line.product_id === 2))
    assert.equal(quote.lines.find(line => line.gift).freight_cents, 125)
    const other = await api('/quote', { ...input, customer_id: 2 })
    assert.equal(other.freight_cents, 0)

    const { order } = await api('/orders', { ...input, expected: quote })
    // 合同金额只含商品应收，运费不进入订单总额。
    assert.equal(order.total_cents, quote.total_cents)
    assert.equal((await writeRate(1, 999)).status, 200)
    const { order: linked } = await api(`/orders/${order.id}/actions`, 'approve')
    const preview = await api(`/orders/${order.id}/contract-preview`)
    assert.equal(preview.contract.Extras, undefined)
    assert.equal(preview.contract[mockContractFields.freightAmount], 18.27)
    assert.equal(preview.contract[mockContractFields.freightMode], '公司承担客户代付')
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:freight' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail, { ord: Number(linked.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
    assert.equal(detail.Extras, undefined)
    assert.equal(detail[mockContractFields.freightAmount], 18.27)
    assert.equal(detail[mockContractFields.freightMode], '公司承担客户代付')
    assert.equal(Math.round(detail.Money1 * 100), quote.total_cents)

    const pieces = { product_id: 3, quantity: 2, unit_id: 368 }
    const packs = { product_id: 3, quantity: 20, unit_id: 369, freight_unit_cents: null }
    const mixed = { ...input, request_id: randomUUID(), items: [pieces, packs], remark: 'MOCK-SHUFFLE-DETAILS' }
    assert.equal((await writeRate(3, 180)).status, 200)
    const configured = await api('/quote', mixed)
    assert.deepEqual(configured.lines.map(line => line.freight_cents), [360, 180])
    const batch = { overwrite: false, content: 'customer_code,customer_name,product_code,product_name,unit_price\nC001,,DEMO-003,,1.80\n' }
    const checked = await api('/admin/freight/import/preview', batch)
    assert.deepEqual(checked.rows.map(row => row.status), ['unchanged'])
    const imported = await api('/admin/freight/import/confirm', { ...batch, preview_token: checked.preview_token })
    assert.deepEqual(imported, { created: 0, updated: 0, skipped: 1, errors: [] })
    const overridden = await http(mirrorSales, '/api/quote',
      { ...mixed, items: [pieces, { ...packs, freight_unit_cents: 0 }] }, staff)
    assert.equal(overridden.status, 400)
    assert.match(overridden.body.error, /多条正常销售行运费不同/)
    const expected = await api('/quote', mixed)
    assert.deepEqual(expected.lines.map(line => line.freight_cents), [360, 180])
    assert.equal(expected.freight_cents, 540)
    assert.equal(expected.total_cents, configured.total_cents)
    const created = await api('/orders', { ...mixed, expected })
    assert.equal(created.order.total_cents, expected.total_cents)
    assert.deepEqual(created.snapshot.lines.map(line => [line.unit_id, line.freight_cents]), [[368, 360], [369, 180]])
    const approved = await api(`/orders/${created.order.id}/actions`, 'approve')
    const saved = (await ok(mock, paths.contractDetail,
      { ord: Number(approved.order.zhibang_id) }, detailAuthHeader(auth))).body.Data
    assert.equal(saved.Extras, undefined)
    assert.equal(saved[mockContractFields.freightAmount], 5.4)
    assert.equal(Math.round(saved.Money1 * 100), expected.total_cents)
    assert.deepEqual(saved.contractlist.map(row => [row.UnitName, row.num1, row.sysIcusIInheritIdIidI4090, row.sysIcusIInheritIdIidI4091]),
      [['件', 1, '1.80', '1.80'], ['件', 2, '1.80', '3.60']])
    const remaining = await api('/admin/freight?customer_id=1&product_id=3')
    assert.deepEqual(remaining.rates.map(row => row.unit_cents), [180])
  } finally {
    for (const [path, revision] of revisions) {
      assert.equal((await http(mirrorSales, `${path}?expected_revision=${revision}`, undefined, staff, 'DELETE')).status, 204)
    }
    assert.equal((await http(mirrorSales, '/api' + giftRule, undefined, staff, 'DELETE')).status, 204)
  }
  assert.equal((await api('/quote', input)).freight_cents, 0)
})

// 手填明细运费：提交后留档，管理员清单带名称，可按需采纳为正式规则。
test('manual line freight is recorded on submission and can be adopted as a rule', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(mirrorSales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const staff = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(mirrorSales, '/api' + path, data, staff).then(result => result.body)
  const input = {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 2, freight_unit_cents: 300 }],
  }
  // 手填运费非法只影响这一行：试算降级为 200 + line_errors。
  const invalid = await http(mirrorSales, '/api/quote', {
    ...input, items: [{ product_id: 1, quantity: 1, freight_unit_cents: 3.5 }],
  }, staff)
  assert.equal(invalid.status, 200)
  assert.equal(invalid.body.lines.length, 0)
  assert.equal(invalid.body.line_errors[0].code, 'freight_unit_invalid')
  const quote = await api('/quote', input)
  // 手填 3 元/件覆盖档案默认 1.25 元/件，按 2 件合计 6 元。
  assert.equal(quote.freight_cents, 600)
  assert.equal(quote.lines[0].freight_source, 'manual')
  assert.equal(quote.lines[0].freight_unit_cents, 300)
  const { order } = await api('/orders', { ...input, expected: quote })
  const page = await api('/admin/freight/manual?customer_id=1')
  const entry = page.entries.find(item => item.order_number === order.number)
  assert(entry, 'submitted manual freight should be listed')
  assert.equal(entry.unit_cents, 300)
  assert.equal(entry.quantity, 2)
  assert.equal(entry.customer_name, '禾川商贸（模拟）')
  assert.equal(entry.product_name, '荞麦窝窝头')
  assert.equal(entry.product_code, 'DEMO-001')
  assert.equal((await http(mirrorSales, '/api/admin/freight/manual/999999/adopt', {}, staff)).status, 404)
  assert.equal(entry.unit_id, 7)
  const adopted = await api(`/admin/freight/manual/${entry.id}/adopt`, { expected_revision: entry.current_revision, unit_cents: 300 })
  assert.equal(adopted.unit_cents, 300)
  assert.equal((await api('/admin/freight?customer_id=1&product_id=1')).rates[0].unit_cents, 300)
  assert.equal((await http(mirrorSales, `/api/admin/freight/1/1?expected_revision=${adopted.revision}`, undefined, staff, 'DELETE')).status, 204)
})

// 三层链路：开单服务 → 临时 zhibang-bridge → mock/zhibang.mjs。
// 镜像实例的商品档案映射了整数单位键，取价走 bridge 预置的价格镜像；
// 主销售实例没有该映射，仍按商品档案价成交，用来证明镜像不是无条件生效。
test('three-layer stack reads catalog through a temporary bridge and its price mirror', {
  skip: skipFullRun,
}, async () => {
  const health = await ok(bridge, '/healthz')
  assert.equal(health.body.ok, true)
  assert.equal(health.body.service, 'zhibang-bridge')
  assert.equal(health.body.price_schemes.count, 1)
  const signIn = async base => {
    const result = await ok(base, '/api/auth/login', { username: 'mock', password: 'mock-password' })
    return { Cookie: result.headers['set-cookie'][0].split(';')[0] }
  }
  const mirrored = { ...await signIn(mirrorSales) }
  const hit = (await ok(mirrorSales, '/api/products?customer_id=1&product_id=1', undefined, mirrored)).body
  // 预置镜像：客户 1 / 商品 1 / 单位 7 = 12345.67 元，优先于商品档案价 92 元。
  assert.equal(hit[0].price_cents, 1234567)
  // 镜像未配置客户 2 的维度，回退到商品档案价。
  const miss = (await ok(mirrorSales, '/api/products?customer_id=2&product_id=1', undefined, mirrored)).body
  assert.equal(miss[0].price_cents, 9800)
  const quote = (await ok(mirrorSales, '/api/quote', {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 1 }],
  }, mirrored)).body
  assert.equal(quote.lines[0].price_cents, 1234567)
  assert.equal(quote.total_cents, 1234567)
  const archive = (await ok(sales, '/api/products?customer_id=1&product_id=1', undefined, await signIn(sales))).body
  assert.equal(archive[0].price_cents, 9200)
})


// 三层链路补充用例：镜像取价命中客户专属价 → 开单 → 审核写合同 → 明细建议性字段回查告警。
test('price scheme hit flows through ordering and advisory detail fields warn on reconciliation', {
  skip: skipFullRun,
}, async () => {
  const signIn = async base => {
    const result = await ok(base, '/api/auth/login', { username: 'mock', password: 'mock-password' })
    return { Cookie: result.headers['set-cookie'][0].split(';')[0] }
  }
  // 1) 取价命中：镜像实例商品与试算都携带客户专属价来源与方案信息。
  const mirrorBrowser = await signIn(mirrorSales)
  const hit = (await ok(mirrorSales, '/api/products?customer_id=1&product_id=1', undefined, mirrorBrowser)).body[0]
  assert.equal(hit.price_cents, 1234567)
  assert.equal(hit.price_source, 'scheme')
  assert.equal(hit.scheme.scheme_title, '模拟方案')
  assert.equal(hit.scheme.unit_name, '盒')
  assert.ok(hit.scheme.refreshed_at)
  const miss = (await ok(mirrorSales, '/api/products?customer_id=2&product_id=1', undefined, mirrorBrowser)).body[0]
  assert.equal(miss.price_cents, 9800)
  assert.equal(miss.price_source, 'catalog')
  const mirrorQuote = (await ok(mirrorSales, '/api/quote', {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 1 }],
  }, mirrorBrowser)).body
  assert.equal(mirrorQuote.lines[0].price_source, 'scheme')
  assert.equal(mirrorQuote.lines[0].price_cents, 1234567)
  assert.equal(mirrorQuote.lines[0].scheme_title, '模拟方案')

  // 2) 主实例开单 → 审核 → 写合同（明细建议性字段随 payload 提交）。
  const browser = await signIn(sales)
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const input = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 10 }],
    remark: 'advisory 告警链路', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
  const quote = await api('/quote', input)
  const { order } = await api('/orders', { ...input, expected: quote })
  // 栈以 --drop-first-contract-response 启动时首个合同响应被断开；全量跑时
  // 前面用例已消耗首个合同，这里直接关联成功。两种情况都兼容。
  const firstApprove = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
  const linked = firstApprove.status === 409
    ? (await api(`/orders/${order.id}/actions`, 'approve')).order
    : firstApprove.body.order
  assert.equal(linked.state, 'approved')
  assert.ok(linked.zhibang_id)

  // 3) 回查告警：明细业务类型（4102）由 Bridge 老版保存页补写成功，不再告警；
  //    赠送标记已停传，不再产生 IsGift 告警；其余未映射明细自定义字段仍保留告警。
  const preview = await api(`/orders/${order.id}/contract-preview`)
  const notes = preview.contract_write_notes
  assert.ok(Array.isArray(notes), JSON.stringify(notes))
  assert(!notes.some(note => note.includes('赠送标记') || note.includes('IsGift')), JSON.stringify(notes))
  assert(!notes.some(note => note.includes('业务类型（sysIcusIInheritIdIidI4102）')), JSON.stringify(notes))
  // 返利/运费/运费支付方式经 Bridge 2.0.2 按列补写后回读一致，不再落告警。
  assert(!notes.some(note => note.includes('合计运费（sysIcusIInheritIdIidI4091）')), JSON.stringify(notes))
  assert(!notes.some(note => note.includes('单件返利（sysIcusIInheritIdIidI4092）')), JSON.stringify(notes))
  // 4089 已改走 Bridge 补写：同样不应再出现「优惠政策」回写告警。
  assert(!notes.some(note => note.includes('优惠政策（sysIcusIInheritIdIidI4089）')), JSON.stringify(notes))
  // 默认配置不再映射合同头业务类型：不应产生合同头告警，关联照常成功。
  assert(!notes.some(note => note.includes('未回写合同头字段')))
  // 每行本地口径与映射状态：payload 已提交桥接列 → 状态为「已提交·待补写」，
  // 回读落库结果看 contract_write_notes，不再冒充「已写入」。
  const statusLine = preview.detail_status[0]
  assert.equal(statusLine.business_type, '正常')
  const businessType = statusLine.fields.find(field => field.label === '业务类型')
  assert.equal(businessType.status, '已提交·待补写')
})


// 明细自定义列（单件/合计返利、单件/合计运费、运费支付方式）经 Bridge 2.0.2 按
// dbname 补写；回读三态：写入一致不再告警，缺键落到 detail_field_missing。
const detailAuthHeader = (value) => ({ [['ZBAPI', 'Token'].join('-')]: value })
test('bridged detail columns round-trip and drop detection', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const submit = async (remark) => {
    const input = { request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
      freight_mode: '公司承担客户代付',
      items: [{ product_id: 1, quantity: 10 }],
      remark, logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
    const quote = await api('/quote', input)
    const { order } = await api('/orders', { ...input, expected: quote })
    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    const linked = first.status === 409
      ? (await api(`/orders/${order.id}/actions`, 'approve')).order
      : first.body.order
    assert.equal(linked.state, 'approved')
    return { order, linked }
  }
  const auth = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
    { id: 'serialnum', val: 'txt:detail6' },
  ] })).body.header.session

  // 正例：六列按页面 dbname 写入，合同详情回读一致。
  const positive = await submit('明细自定义列正例')
  const detail = (await ok(mock, paths.contractDetail,
    { ord: Number(positive.linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
  const row = detail.contractlist[0]
  // 返利 184 分/件 × 10 = 1840 分；本单无运费，4090/4091 不占位写 0.00。
  assert.equal(row.sysIcusIInheritIdIidI4092, '1.84')
  assert.equal(row.sysIcusIInheritIdIidI4093, '18.40')
  assert.notEqual(row.sysIcusIInheritIdIidI4090, '0.00')
  assert.notEqual(row.sysIcusIInheritIdIidI4091, '0.00')
  assert.equal(row.sysIcusIInheritIdIidI4088, '公司承担客户代付')
  const preview = await api(`/orders/${positive.order.id}/contract-preview`)
  const notes = preview.contract_write_notes
  for (const label of ['单件返利', '合计返利', '单件运费', '合计运费', '运费支付方式']) {
    assert(!notes.some(note => note.includes(label)), label + ' 不应告警：' + JSON.stringify(notes))
  }
  const rebateTotal = preview.detail_status[0].fields.find(field => field.label === '合计返利')
  assert.equal(rebateTotal.status, '已提交·待补写')

  // 负例：mock 详情整行缺 4092 键 → detail_field_missing（样本合同证明未填列是「键在、值为空串」，
  // 缺键只可能是该列不在详情模型里，因此单独告警）。
  const negative = await submit('实例不接受某明细列 MOCK-DROP-4092')
  const droppedPreview = await api(`/orders/${negative.order.id}/contract-preview`)
  assert(droppedPreview.contract_write_notes.some(note =>
    note.includes('智邦合同明细回读缺键：单件返利（sysIcusIInheritIdIidI4092）')),
  JSON.stringify(droppedPreview.contract_write_notes))
  {
    const db = new DatabaseSync(join(dirname(log), 'sales.sqlite'))
    try {
      const rows = db.prepare('SELECT kind, detail FROM contract_write_notes WHERE order_id=?').all(negative.order.id)
      assert(rows.some(item => item.kind === 'detail_field_missing' &&
        item.detail.includes('智邦合同明细回读缺键：单件返利（sysIcusIInheritIdIidI4092）')),
      JSON.stringify(rows))
      const unique = new Set(rows.map(item => `${item.kind}\0${item.detail}`))
      assert.equal(unique.size, rows.length, '告警记录不应重复：' + JSON.stringify(rows))
    } finally {
      db.close()
    }
  }
  assert.equal(negative.linked.state, 'approved')
})


test('base quantities round-trip through Bridge with ordinary decimal text', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(mirrorSales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(mirrorSales, '/api' + path, data, browser).then(result => result.body)
  const input = {
    request_id: randomUUID(), customer_id: 2,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [
      { product_id: 1, quantity: 3, unit_id: 6 },
      { product_id: 1, quantity: 2, unit_id: 7, business_type: '赠送' },
    ],
    remark: 'MOCK-SHUFFLE-DETAILS',
  }
  const quote = await api('/quote', input)
  assert.deepEqual(quote.lines.map(line => [line.contract_detail.contract_unit_name, line.contract_detail.contract_quantity]), [['箱', '2.12'], ['箱', '2.00']])
  const { order, snapshot } = await api('/orders', { ...input, expected: quote })
  assert.deepEqual(snapshot.lines.map(line => line.contract_unit.quantity), ['2.12', '2.00'])
  assert.deepEqual(snapshot.lines.map(line => line.contract_unit.unit_name), ['箱', '箱'])
  const { order: linked } = await api(`/orders/${order.id}/actions`, 'approve')
  assert.ok(linked.zhibang_id)

  const field = mockContractFields.baseQuantity
  const sent = JSON.parse((await ok(mock, '/__test/last-contract-add')).body.body.contractList)
  assert.deepEqual(sent.map(row => [row.productUnitName, row.Num]), [['箱', 2.12], ['箱', 2]])
  assert.ok(sent.every(row => !Object.hasOwn(row, field)))
  assert.ok(sent.every(row => !Object.hasOwn(row, 'base_unit_name')))
  const auth = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
    { id: 'serialnum', val: 'txt:basequantity' },
  ] })).body.header.session
  const detail = (await ok(mock, paths.contractDetail,
    { ord: Number(linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
  assert.deepEqual(detail.contractlist.map(row => [row.num1, row[field] || '']), [[2, ''], [2.12, '']])

  const packs = { ...input, request_id: randomUUID(), remark: '', items: [{ product_id: 3, quantity: 10, unit_id: 369 }] }
  const preview = await api('/quote', packs)
  assert.equal(preview.lines[0].contract_detail.contract_quantity, '0.50')
  assert.equal(preview.lines[0].contract_detail.contract_unit_name, '件')
  assert.equal(preview.lines[0].contract_detail.contract_price_cents, 2000)
  assert.equal(preview.lines[0].contract_detail.contract_amount_cents, 1000)
  assert.equal(preview.total_cents, 1000)
  const created = await api('/orders', { ...packs, expected: preview })
  const converted = created.snapshot.lines[0]
  assert.deepEqual([converted.quantity, converted.unit, converted.contract_unit.quantity, converted.contract_unit.unit_name], [10, '包', '0.50', '件'])
  const approved = await api(`/orders/${created.order.id}/actions`, 'approve')
  const sentPacks = JSON.parse((await ok(mock, '/__test/last-contract-add')).body.body.contractList)
  assert.deepEqual(sentPacks.map(row => [row.productUnitName, row.Num, row.Price]), [['件', 0.5, 20]])
  assert.ok(sentPacks.every(row => !Object.hasOwn(row, field)))
  const saved = (await ok(mock, paths.contractDetail,
    { ord: Number(approved.order.zhibang_id) }, detailAuthHeader(auth))).body.Data
  assert.equal(Math.round(saved.Money1 * 100), 1000)
  assert.deepEqual(saved.contractlist.map(row => [row.UnitName, row.num1, row[field] || '']), [['件', 0.5, '']])

  const missingColumn = { ...input, request_id: randomUUID(), remark: 'MOCK-SKIP-4637' }
  const expected = await api('/quote', missingColumn)
  const { order: pending } = await api('/orders', { ...missingColumn, expected })
  const skipped = await http(mirrorSales, `/api/orders/${pending.id}/actions`, 'approve', browser)
  assert.equal(skipped.status, 200, JSON.stringify(skipped.body))
  assert.ok((await api(`/orders/${pending.id}`)).order.zhibang_id)
})

// 智邦升级后的真实回读形状：contract/detail 明细不再返回发送侧固定键 productUnitName，
// Unit 变成与名称不同的单位 ID，单位名称只在 UnitName。本用例把 mock 切到该形状后
// 提交带非零整单优惠的合同，验证关联核对读的是 UnitName（旧读法会 409），
// 两行同为商品 1（同编码、仅数量/业务类型不同）且回读顺序与提交相反，
// 按数量定位实际 row_id 校验各列，避免按编码回退蒙混错配（旧 Bridge 单位读法会写反）。
// 并核验 4102 / 4089 / 4090–4093 的 Bridge 补写仍按行落到正确明细行。
test('upgraded contract detail shape keeps discount linking and bridged rows per line', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  // 只在本用例内切换形状（升级态回读含倒序），finally 恢复默认夹具，避免影响其它用例。
  const shape = await ok(mock, '/__test/upgrade-detail-shape?on=1')
  assert.equal(shape.body.upgraded, true)
  try {
    const input = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13,
        discount_mode: 'amount', discount_value: 1000 },
      freight_mode: '公司承担客户代付',
      items: [
        { product_id: 1, quantity: 9, business_type: '正常', row_key: 'upgrade-sale', freight_unit_cents: 125 },
        { product_id: 1, quantity: 2, business_type: '赠送', row_key: 'upgrade-gift' },
      ],
      remark: '升级后详情形状联调', logistics_company: '顺丰速运',
      delivery_method: 'delivery', address: '苏州模拟收货点',
    }
    const quote = await api('/quote', input)
    assert.equal(quote.discount_cents, 1000)
    assert.equal(quote.lines.length, 2)
    const { order } = await api('/orders', { ...input, expected: quote })
    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    const linked = first.status === 409
      ? (await api(`/orders/${order.id}/actions`, 'approve')).order
      : first.body.order
    assert.equal(linked.state, 'approved', JSON.stringify(first.body))
    assert.ok(linked.zhibang_id)

    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:upgradedshape' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail,
      { ord: Number(linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
    assert.equal(detail.contractlist.length, 2, JSON.stringify(detail.contractlist))
    // 夹具本身必须是升级后形状：没有 productUnitName，Unit 是单位 ID，UnitName 是名称。
    for (const row of detail.contractlist) {
      assert(!Object.hasOwn(row, 'productUnitName'), JSON.stringify(row))
      assert.match(String(row.Unit), /^\d+$/, JSON.stringify(row))
      assert.equal(row.UnitName, '箱')
      assert.notEqual(row.Unit, row.UnitName)
    }
    // 非零整单优惠按 UnitName 关联成功，逐行优惠金额与发送报文一致。
    // 回读顺序与提交相反且两行同编码：按数量把回读行与发送行配对后比较金额。
    const sent = JSON.parse((await ok(mock, '/__test/last-contract-add')).body.body.contractList)
    assert.deepEqual(sent.map(row => row.Num), [9, 2])
    assert.deepEqual(detail.contractlist.map(row => row.num1), [2, 9])
    const sentCentsByQuantity = new Map(sent.map(row =>
      [row.Num, Math.round(row.Concessions * 100)]))
    for (const row of detail.contractlist) {
      assert.equal(Math.round(Number(row.concessions) * 100),
        sentCentsByQuantity.get(Number(row.num1)), JSON.stringify(row))
    }
    assert.equal(Math.round(detail.contractlist.reduce((sum, row) =>
      sum + Number(row.concessions) * 100, 0)), 1000)

    const saleQuote = quote.lines.find(line => line.product_id === 1 && !line.gift)
    const giftQuote = quote.lines.find(line => line.product_id === 1 && line.gift)
    // 同编码两行不能按 Order1 区分：按数量定位实际 row_id，赠品行（2）排在回读首位、
    // 正常行（9）在后，row_id 与提交顺序相反；旧 Bridge 配对（读 Unit 单位 ID）会写反。
    const saleRow = detail.contractlist.find(row => Number(row.num1) === 9)
    const giftRow = detail.contractlist.find(row => Number(row.num1) === 2)
    assert.ok(saleRow && giftRow, JSON.stringify(detail.contractlist))
    assert.equal(saleRow.Order1, 'DEMO-001')
    assert.equal(giftRow.Order1, 'DEMO-001')
    assert.notEqual(saleRow.Id, giftRow.Id)
    assert.ok(detail.contractlist[0].Id === giftRow.Id && detail.contractlist[1].Id === saleRow.Id,
      JSON.stringify(detail.contractlist.map(row => row.Id)))
    // 按实际 row_id 核 Bridge 补写落点（last-detail-save 按行 ID 记录）。
    const savedRows = (await ok(mock, '/__test/last-detail-save')).body.rows
    const savedById = new Map(savedRows.map(row => [String(row.id), row]))
    assert.ok(savedById.get(String(saleRow.Id)) && savedById.get(String(giftRow.Id)),
      JSON.stringify(savedRows))
    assert.equal(savedById.get(String(saleRow.Id))?.sysIcusIInheritIdIidI4102, '正常')
    assert.equal(savedById.get(String(giftRow.Id))?.sysIcusIInheritIdIidI4102, '赠送')
    assert.equal(savedById.get(String(saleRow.Id))?.sysIcusIInheritIdIidI4090, '1.25')
    assert.equal(savedById.get(String(saleRow.Id))?.sysIcusIInheritIdIidI4091, '11.25')
    assert.equal(savedById.get(String(giftRow.Id))?.sysIcusIInheritIdIidI4089, '手工赠送')
    const cents = value => (value / 100).toFixed(2)
    // 业务类型与优惠政策按行走，赠品行与正常行各自落自己的值。
    assert.equal(saleRow.sysIcusIInheritIdIidI4102, '正常')
    assert.equal(giftRow.sysIcusIInheritIdIidI4102, '赠送')
    assert.equal(saleRow.sysIcusIInheritIdIidI4089, saleQuote.discount_policy)
    assert.equal(giftRow.sysIcusIInheritIdIidI4089, '手工赠送')
    // 返利两列每行都写：正常行按快照，赠品行 0.00。
    assert.equal(saleRow.sysIcusIInheritIdIidI4092, cents(saleQuote.contract_detail.rebate_unit_cents))
    assert.equal(saleRow.sysIcusIInheritIdIidI4093, cents(saleQuote.contract_detail.rebate_total_cents))
    assert.equal(giftRow.sysIcusIInheritIdIidI4092, '0.00')
    assert.equal(giftRow.sysIcusIInheritIdIidI4093, '0.00')
    // 手工赠品使用赠品商品默认费率；此夹具未给商品 2 配运费，所以赠品值为 0。
    assert.equal(saleRow.sysIcusIInheritIdIidI4090, '1.25')
    assert.equal(saleRow.sysIcusIInheritIdIidI4091, '11.25')
    assert.equal(giftRow.sysIcusIInheritIdIidI4090 ?? '', '')
    assert.equal(giftRow.sysIcusIInheritIdIidI4091, '0')
    // 运费支付方式两行同一值。
    assert.equal(saleRow.sysIcusIInheritIdIidI4088, '公司承担客户代付')
    assert.equal(giftRow.sysIcusIInheritIdIidI4088, '公司承担客户代付')
    // 手工赠送按赠品商品默认运费计算；此夹具中的商品 1 默认运费为 0。
    assert.equal(giftQuote.quantity, 2)
    assert.equal(giftQuote.freight_cents, 0)
  } finally {
    const restored = await ok(mock, '/__test/upgrade-detail-shape?on=0')
    assert.equal(restored.body.upgraded, false)
  }
})


// 七个 detail 键全配：contract/add 明细绝不能带桥接专用列（生产实测会让智邦抛 NRE），
// 五列只能经 Bridge 补写。mock 会静默丢弃 add 里的自定义键，所以这里直接查
// mock 记录的原始 add 报文，而不是只看详情回读。
// 七个 detail 键全配：contract/add 明细绝不能带桥接专用列（生产实测会让智邦抛 NRE），
// 五列只能经 Bridge 补写。mock 会静默丢弃 add 里的自定义键，所以这里直接查
// mock 记录的原始 add 报文，而不是只看详情回读。
test('contract add payload drops bridge-only detail columns while bridge keeps writing them', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const input = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    freight_mode: '公司承担客户代付',
    // 手工行运费让本用例不依赖前面用例是否建过客户商品运费规则。
    items: [{ product_id: 1, quantity: 10, freight_unit_cents: 125 }],
    remark: '七个桥接明细键全配', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
  const quote = await api('/quote', input)
  const { order } = await api('/orders', { ...input, expected: quote })
  const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
  const linked = first.status === 409
    ? (await api(`/orders/${order.id}/actions`, 'approve')).order
    : first.body.order
  assert.equal(linked.state, 'approved')
  assert.ok(linked.zhibang_id)

  const recorded = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
  assert.ok(recorded, 'mock 应记录到 contract/add 报文')
  const sent = typeof recorded.contractList === 'string'
    ? JSON.parse(recorded.contractList) : recorded.contractList
  assert.ok(Array.isArray(sent) && sent.length > 0)
  const bridgeKeys = [
    'sysIcusIInheritIdIidI4090', 'sysIcusIInheritIdIidI4091',
    'sysIcusIInheritIdIidI4092', 'sysIcusIInheritIdIidI4093',
    'sysIcusIInheritIdIidI4088', 'sysIcusIInheritIdIidI4089',
    'sysIcusIInheritIdIidI4023', 'sysIcusIInheritIdIidI4103', 'sysIcusIInheritIdIidI4955', 'sysIcusIInheritIdIidI4962',
  ]
  // 自动搭赠会让报文明细同时出现正常行和赠送行；4102（业务类型）是安全键，
  // 可以进 add（智邦静默忽略），既有行为保留。
  const types = sent.map(row => {
    for (const key of bridgeKeys) {
      assert(!(key in row), `contract/add 明细不应含桥接列 ${key}：${JSON.stringify(row)}`)
    }
    return row.sysIcusIInheritIdIidI4102
  })
  assert(types.includes('正常'), JSON.stringify(types))
  assert(types.every(type => type === '正常' || type === '赠送'), JSON.stringify(types))

  // 同一张合同经 Bridge 老版保存页补写后，五列在详情里全部有值。
  const auth = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
    { id: 'serialnum', val: 'txt:addpayload' },
  ] })).body.header.session
  const detail = (await ok(mock, paths.contractDetail,
    { ord: Number(linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
  const sale = quote.lines.find(line => !line.gift)
  const row = detail.contractlist.find(item => item.Order1 === sale.code) ?? detail.contractlist[0]
  const cents = value => (value / 100).toFixed(2)
  // 4091/4093 不是智邦公式列：合计由主系统按快照写全，不能只写单件等智邦重算。
  assert.equal(row.sysIcusIInheritIdIidI4091, cents(sale.freight_cents))
  assert.equal(row.sysIcusIInheritIdIidI4090,
    cents(Math.round(sale.freight_cents / sale.quantity)))
  assert.equal(row.sysIcusIInheritIdIidI4093, cents(sale.contract_detail.rebate_total_cents))
  assert.equal(row.sysIcusIInheritIdIidI4092, cents(sale.contract_detail.rebate_unit_cents))
  assert.equal(row.sysIcusIInheritIdIidI4088, '公司承担客户代付')
  // 4023「物流公司」: 整单一个值，合同明细每一行（含搭赠行）都是同一个名称。
  assert.ok(detail.contractlist.length >= 2, JSON.stringify(detail.contractlist))
  for (const item of detail.contractlist) {
    assert.equal(item.sysIcusIInheritIdIidI4023, '顺丰速运', JSON.stringify(item))
  }
  const savedRows = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
  assert.equal(savedRows.length, detail.contractlist.length)
  for (const saved of savedRows) {
    assert.equal(saved.sysIcusIInheritIdIidI4023, '顺丰速运', JSON.stringify(saved))
  }

  // 自提单不显示、不提交、后端清空：即使请求里带了物流公司，也不会写 4023。
  const pickupInput = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 2 }],
    remark: '自提不写物流公司', logistics_company: '顺丰速运',
    delivery_method: 'pickup', address: '' }
  const pickupQuote = await api('/quote', pickupInput)
  const { order: pickupOrder } = await api('/orders', { ...pickupInput, expected: pickupQuote })
  const pickupApprove = await http(sales, `/api/orders/${pickupOrder.id}/actions`, 'approve', browser)
  const pickupLinked = pickupApprove.status === 409
    ? (await api(`/orders/${pickupOrder.id}/actions`, 'approve')).order
    : pickupApprove.body.order
  assert.equal(pickupLinked.state, 'approved')
  const pickupDetail = (await ok(mock, paths.contractDetail,
    { ord: Number(pickupLinked.zhibang_id) }, detailAuthHeader(auth))).body.Data
  for (const item of pickupDetail.contractlist) {
    assert.ok(!item.sysIcusIInheritIdIidI4023,
      '自提单不得写 4023：' + JSON.stringify(item))
  }
  const pickupRows = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
  for (const saved of pickupRows) {
    // Bridge 回放老版页面会把该列的现有空值一并提交，这里只要不是名称即可。
    assert.equal(saved.sysIcusIInheritIdIidI4023 ?? '', '',
      '自提单 Bridge 补写也不应带 4023：' + JSON.stringify(saved))
  }
  // 快照同样清空：退回重提/复制不会把自提单的旧值带回来。
  const pickupSaved = await api(`/orders/${pickupOrder.id}`)
  assert.ok(!pickupSaved.snapshot?.logistics_company,
    JSON.stringify(pickupSaved.snapshot?.logistics_company))
})


// 同一商品 A 正常销售 + A 手工搭赠：两条明细并存，4102 回读「正常 / 赠送」，
// 搭赠行 0 元；contract/add 报文不再带 IsGift，订单详情与合同预览也不再出现赠送标记。

// 搭赠档位拆分（10 送 2 拆 1 赠送 + 1 促销）三层端到端：
// 保存拆分规则 → 试算两段赠品行 → 提交/审核 → 真实 Bridge 补写 → Mock 详情乱序回读。
// 一条同 SKU 同单位同数量的正价行参与乱序；补写前/后按行 ID 验证正价行不被串写，
// 两条克隆赠品各拿一套 4102/4089；配对失败用例断言零 Bridge 写入且重试不再 add。
test('gift tier split writes per-segment 4102/4089 through shuffled detail rows', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  // 建拆分规则：商品 1 买 10 送 2（赠品也是商品 1），拆 1 件「赠送」+ 1 件「促销」。
  // 赠品与正价同编码，让同 SKU 同单位同数量的正价行与两条拆分赠品行真正同单。
  const savedRule = await api('/admin/gift-rules', {
    scope: 'all', product_id: 1, enabled: true,
    tiers: [{
      buy_quantity: 10, gift_product_id: 1, gift_quantity: 2, label: '买10送2拆分',
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
    }],
  })
  const tierWithSplit = savedRule.tiers.find(tier => tier.split)
  assert.ok(tierWithSplit, '保存后应回传拆分档位：' + JSON.stringify(savedRule))
  const ruleId = savedRule.id
  try {
    // 同 SKU 同单位同数量的正价行参与乱序：买 10 赠 2 的同时再买 1 件商品 1，
    // 与两条克隆赠品行同编码，验证配对不按编码兜底串行。
    const input = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
      items: [
        { product_id: 1, quantity: 10, freight_unit_cents: 125 },
        { product_id: 1, quantity: 1, freight_unit_cents: 125 },
      ],
      remark: '拆分搭赠乱序联调 MOCK-SHUFFLE-DETAILS',
      logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
      freight_mode: '公司承担客户代付',
    }
    const quote = await api('/quote', input)
    const gifts = quote.lines.filter(line => line.gift)
    assert.equal(gifts.length, 2, JSON.stringify(quote.lines))
    assert.deepEqual(gifts.map(line => line.business_type), ['赠送', '促销'])
    assert.deepEqual(gifts.map(line => line.line_origin), ['rule_gift', 'rule_gift'])
    assert.ok(gifts.every(line => line.price_cents === 0))
    assert.notEqual(gifts[0].row_key, gifts[1].row_key)
    assert.equal(quote.lines[0].business_type, undefined, '正价行不应有显式类型')
    // 三条商品 1 的行：10 件正价、1 件正价与两条 1 件克隆赠品同编码同单位同数量，
    // 全部参与乱序回读；配对只能靠五元组分桶 + 行 ID，不能按编码兜底串行。
    const salesLines = quote.lines.filter(line => !line.gift)
    assert.equal(salesLines.length, 2, JSON.stringify(quote.lines))
    assert.ok(gifts.every(line => line.code === salesLines[0].code),
      '赠品与正价应同 SKU：' + JSON.stringify(quote.lines))
    assert.ok(gifts.every(line => line.unit === salesLines[1].unit),
      '赠品与正价应同单位：' + JSON.stringify(quote.lines))
    assert.ok(gifts.every(line => line.quantity === salesLines[1].quantity),
      '赠品与 1 件正价应同数量：' + JSON.stringify(quote.lines))

    const { order } = await api('/orders', { ...input, expected: quote })
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:giftsplit' },
    ] })).body.header.session
    const countersBeforeBridge = (await ok(mock, '/__test/counters')).body
    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    assert.equal(first.status, 200, JSON.stringify(first.body))
    const before = (await ok(mock, '/__test/last-detail-save')).body.before
    assert.ok(before, '首次审核后应能回查到合同详情：' + JSON.stringify(first.body))
    assert.equal(before.contractlist.length, 4, JSON.stringify(before.contractlist))
    const beforeByNum = new Map(before.contractlist.map(row => [Number(row.num1), row]))
    assert.ok(beforeByNum.get(10) && beforeByNum.get(1), JSON.stringify(before.contractlist))
    let preWriteCaptured = true
    for (const row of before.contractlist) {
      // 行 ID 是唯一正整数（后续按 ID 断言整组值的前提）。
      assert.ok(Number.isInteger(row.Id) && row.Id > 0, JSON.stringify(row))
      // 首次审核停在补写前时，桥接列必须全为空串；已补写（首响应未断开）则跳过
      // 该前置断言，改为校验补写前 ID 已被记录。
      if ((row.sysIcusIInheritIdIidI4090 ?? '') !== '') preWriteCaptured = false
    }
    if (preWriteCaptured) {
      for (const row of before.contractlist) {
        assert.equal(row.sysIcusIInheritIdIidI4092 ?? '', '',
          '补写前 4092 应为空串：' + JSON.stringify(row))
        assert.equal(row.sysIcusIInheritIdIidI4093, '0',
          '补写前 4093 应为初始零：' + JSON.stringify(row))
      }
    }
    // 补写前记录 ID/原生值：10 件正价、1 件正价、两条 1 件同 SKU 克隆赠品。
    const saleRowBefore = beforeByNum.get(10)
    const extraSaleRowBefore = before.contractlist.find(
      row => row.Order1 === 'DEMO-001' && Number(row.num1) === 1
        && Number(row.priceAfterTax) > 0)
    const giftRowsBefore = before.contractlist.filter(
      row => row.Order1 === 'DEMO-001' && Number(row.priceAfterTax) === 0)
    assert.equal(giftRowsBefore.length, 2, JSON.stringify(before.contractlist))
    const beforeFingerprint = row => JSON.stringify([row.Id, row.num1, row.priceAfterTax, row.Intro])
    const beforeById = new Map(before.contractlist.map(row => [row.Id, beforeFingerprint(row)]))
    // 确定观测点：此处合同已 add、尚未 Bridge 补写（4090 列为空才能确认）。
    assert.ok(preWriteCaptured, '未在补写前观测到详情，计数对账不成立：' + JSON.stringify(before.contractlist))
    const linked = first.body.order
    assert.equal(linked.state, 'approved')
    assert.ok(linked.zhibang_id)
    const detail = (await ok(mock, paths.contractDetail,
      { ord: Number(linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
    // 乱序：详情按行 ID 倒序。
    const ids = detail.contractlist.map(row => row.Id)
    assert.deepEqual(ids, [...ids].sort((a, b) => b - a), JSON.stringify(ids))
    // 行 ID 与原生字段在补写前后不变（Bridge 只 patch 自定义列，不动 Id/数量/价格/备注）。
    assert.deepEqual(detail.contractlist.map(beforeFingerprint).sort(),
      [...before.contractlist].map(beforeFingerprint).sort())
    // 正价行参与乱序且未被串写：按 ID 断言各自的 4102/4089/4090–4093/4088/4023。
    const detailByNum = new Map(detail.contractlist.map(row => [Number(row.num1), row]))
    const saleRow = detail.contractlist.find(row => row.Order1 === 'DEMO-001' && Number(row.num1) === 10)
    assert.ok(saleRow, JSON.stringify(detail.contractlist))
    assert.equal(saleRow.Id, saleRowBefore.Id, '行 ID 补写前后不变')
    assert.equal(saleRow.sysIcusIInheritIdIidI4102, '正常')
    assert.equal(saleRow.sysIcusIInheritIdIidI4089, '正常返利')
    // 10 件正价行手填运费 125 分/件：4090=1.25、4091=12.50；返利 1.84/18.40。
    assert.equal(saleRow.sysIcusIInheritIdIidI4090, '1.25', JSON.stringify(saleRow))
    assert.equal(saleRow.sysIcusIInheritIdIidI4091, '12.50', JSON.stringify(saleRow))
    assert.equal(saleRow.sysIcusIInheritIdIidI4092, '1.84', JSON.stringify(saleRow))
    assert.equal(saleRow.sysIcusIInheritIdIidI4093, '18.40', JSON.stringify(saleRow))
    assert.equal(saleRow.sysIcusIInheritIdIidI4088, '公司承担客户代付', JSON.stringify(saleRow))
    assert.equal(saleRow.sysIcusIInheritIdIidI4023, '顺丰速运', JSON.stringify(saleRow))
    // 同 SKU 的 1 件正价行：自己的整组值，不与赠品行串写。
    assert.ok(extraSaleRowBefore, JSON.stringify(before.contractlist))
    const extraSaleRow = detail.contractlist.find(row => row.Id === extraSaleRowBefore.Id)
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4102, '正常', JSON.stringify(extraSaleRow))
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4090, '1.25', JSON.stringify(extraSaleRow))
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4091, '1.25', JSON.stringify(extraSaleRow))
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4092, '1.84', JSON.stringify(extraSaleRow))
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4093, '1.84', JSON.stringify(extraSaleRow))
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4089, '正常返利', JSON.stringify(extraSaleRow))
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4088, '公司承担客户代付', JSON.stringify(extraSaleRow))
    assert.equal(extraSaleRow.sysIcusIInheritIdIidI4023, '顺丰速运', JSON.stringify(extraSaleRow))
    // 两条克隆赠品行（同 SKU 同五元组）各拿一套整组值，只更新一次；赠品与 1 件
    // 正价同编码同数量同单位，按 ID 断言互不串写。
    const giftRows = detail.contractlist.filter(
      row => row.Order1 === 'DEMO-001' && Number(row.priceAfterTax) === 0)
    assert.equal(giftRows.length, 2, JSON.stringify(detail.contractlist))
    assert.deepEqual(giftRows.map(row => row.sysIcusIInheritIdIidI4089), ['买10送2拆分', '买10送2拆分'])
    // 按 row_id 升序逐 ID 精确断言（不只比排序集合）：小 ID=段0「赠送」、大 ID=段1「促销」。
    const giftRowsById = [...giftRows].sort((a, b) => a.Id - b.Id)
    assert.deepEqual(giftRowsById.map(row => row['sysIcusIInheritIdIidI4102']), ['赠送', '促销'],
      '克隆行4102须按ID升序对应拆分段：' + JSON.stringify(giftRowsById))
    assert.equal(giftRowsById[0].sysIcusIInheritIdIidI4102, '赠送',
      '较小ID整组断言：' + JSON.stringify(giftRowsById[0]))
    assert.equal(giftRowsById[1].sysIcusIInheritIdIidI4102, '促销',
      '较大ID整组断言：' + JSON.stringify(giftRowsById[1]))
    for (const row of giftRows) {
      assert.equal(row.sysIcusIInheritIdIidI4089, '买10送2拆分', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4092, '0.00', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4093, '0.00', JSON.stringify(row))
      // 自动搭赠继承来源正常销售行的费率，数量为 1 时 4090/4091 均为 1.25。
      assert.equal(row.sysIcusIInheritIdIidI4090, '1.25', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4091, '1.25', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4088, '公司承担客户代付', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4023, '顺丰速运', JSON.stringify(row))
    }
    // 补写记录按行 ID 各写一次、正价行也在内；计数做差：观测点后恰好一次批写、
    // 不再有新 add（首次 add 发生在观测点前）。
    const savedRows = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
    assert.equal(savedRows.length, detail.contractlist.length)
    const countersAfterLink = (await ok(mock, '/__test/counters', undefined)).body
    assert.equal(countersAfterLink.addCount - countersBeforeBridge.addCount, 1,
      '观测点后不得再次 add：' + JSON.stringify({ before: countersBeforeBridge, after: countersAfterLink }))
    assert.equal(countersAfterLink.detailFieldsWriteCount - countersBeforeBridge.detailFieldsWriteCount, 1,
      '观测点后应恰好一次 Bridge 批写：' + JSON.stringify({ before: countersBeforeBridge, after: countersAfterLink }))
    const savedById = new Map(savedRows.map(row => [Number(row.id), row]))
    for (const row of detail.contractlist) {
      assert.ok(savedById.has(row.Id), '每行恰好补写一次：' + JSON.stringify(savedRows))
    }
    const savedSale = savedById.get(saleRow.Id)
    assert.equal(savedSale.sysIcusIInheritIdIidI4102, '正常')
    assert.equal(savedSale.sysIcusIInheritIdIidI4090, '1.25')
    const savedGiftTypes = giftRowsById
      .map(row => savedById.get(row.Id)['sysIcusIInheritIdIidI4102'])
    assert.deepEqual(savedGiftTypes, ['赠送', '促销'],
      '补写记录须按ID升序对应拆分段：' + JSON.stringify(savedGiftTypes))
    // 订单已自动关联：拆分行 4102/4089 回读一致。
    const saved = await api(`/orders/${order.id}`)
    assert.equal(saved.order.zhibang_id, linked.zhibang_id)
    const preview = await api(`/orders/${order.id}/contract-preview`)
    const splitNotes = preview.contract_write_notes.filter(note => note.includes('拆分'))
    assert.equal(splitNotes.length, 0, JSON.stringify(splitNotes))
  } finally {
    assert.equal((await http(sales, `/api/admin/gift-rules/${ruleId}`, undefined, browser, 'DELETE')).status, 204)
    // 恢复演示种子规则（同一坐标被本用例覆盖过）：后续用例依赖「买 10 箱赠 2 箱」。
    await api('/admin/gift-rules', {
      scope: 'all', product_id: 1, enabled: true,
      tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2,
        label: '买 10 箱赠 2 箱', repeat: true }],
    })
  }
})

// 配对失败 → 整单零 Bridge 写入（409），保留 submitted 状态；重试走回查不再 add。
test('gift split pairing failure writes zero bridge rows and retries without add', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const savedRule = await api('/admin/gift-rules', {
    scope: 'all', product_id: 1, enabled: true,
    tiers: [{
      buy_quantity: 10, gift_product_id: 2, gift_quantity: 2, label: '买10送2失败例',
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
    }],
  })
  const ruleId = savedRule.id
  try {
    const input = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
      items: [{ product_id: 1, quantity: 10 }],
      // 负例钩子：备注含 MOCK-DUP-ID 时 mock 详情把第一条明细复制成同 Id、
      // 错误业务类型/优惠政策的错误副本——真正的配对失败（重复行 ID）路径。
      remark: '拆分配对失败联调 MOCK-DUP-ID',
      logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
    }
    const quote = await api('/quote', input)
    assert.equal(quote.lines.filter(line => line.gift).length, 2)
    // 零补写与不重复 add：last-detail-save 是全栈累计计数，提交本单前记下基线。
    const countersBefore = (await ok(mock, '/__test/counters', undefined)).body
    const savesBefore = ((await ok(mock, '/__test/last-detail-save', undefined)).body.rows ?? []).length
    const { order } = await api('/orders', { ...input, expected: quote })
    // 栈以 --drop-first-contract-response 启动时首个合同响应被断开：首次审核回到
    // 「尚未返回这张合同」（submitted 已 claim）；全量跑时前面用例已消耗首个合同，
    // 首次审核直接命中配对失败。两种情况最终都必须走到「行 ID 重复」的 409。
    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    assert.equal(first.status, 409, JSON.stringify(first.body))
    const second = first.body.error.includes('行 ID 重复')
      ? null
      : await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    const pairingError = second && second.status === 409 ? second.body : first.body
    assert.equal(second === null || second.status === 409, true, JSON.stringify(second?.body))
    assert.ok(/行 ID 重复|重复行 ID|明细字段无法核实/.test(pairingError.error), JSON.stringify(pairingError))
    // 零补写：配对失败前后累计批写总数不得增加。
    const savesAfterPairing = ((await ok(mock, '/__test/last-detail-save', undefined)).body.rows ?? []).length
    assert.equal(savesAfterPairing, savesBefore, '配对失败必须整单零 Bridge 补写')
    // 计数做差：首次+重试累计 add 恰好 1 次，Bridge 补写累计 0 次。
    const countersAfterPairing = (await ok(mock, '/__test/counters', undefined)).body
    assert.equal(countersAfterPairing.addCount - countersBefore.addCount, 1,
      '配对失败全流程累计 add 应恰好 1 次：' + JSON.stringify({ before: countersBefore, after: countersAfterPairing }))
    assert.equal(countersAfterPairing.detailFieldsWriteCount - countersBefore.detailFieldsWriteCount, 0,
      '配对失败累计 Bridge 补写应为 0：' + JSON.stringify({ before: countersBefore, after: countersAfterPairing }))
    // 发送凭证存在于合同认领表，只有核验通过才写入关联。
    if (stackDir) {
      const exportsDb = new DatabaseSync(join(stackDir, 'sales.sqlite'))
      try {
        const row = exportsDb.prepare('SELECT stage,send_attempt FROM contract_claims WHERE order_id=?').get(order.id)
        assert.equal(row.stage, 'conflict')
        assert.equal(row.send_attempt, 1)
        assert.equal(exportsDb.prepare('SELECT COUNT(*) AS n FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL').get(order.id).n, 0)
      } finally {
        exportsDb.close()
      }
    }
    const state = await api(`/orders/${order.id}`)
    assert.equal(state.order.state, 'pending', JSON.stringify(state.order))
    assert.ok(state.order.zhibang_id === undefined || state.order.zhibang_id === null,
      '配对失败不得关联：' + JSON.stringify(state.order.zhibang_id))
    // 重试：详情重复 ID 仍在，第二次审核仍 409；submit 只回查不重复 add 的
    // 既有语义下，回查成功拿到合同号后直接进入配对（合同已存在）。
    const beforeAdd = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    const countersBeforeRetry = (await ok(mock, '/__test/counters', undefined)).body
    const addCountBeforeRetry = countersBeforeRetry.addCount
    const detailWriteBeforeRetry = countersBeforeRetry.detailFieldsWriteCount
    const retry = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    assert.equal(retry.status, 409, JSON.stringify(retry.body))
    const afterAdd = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    assert.deepEqual(afterAdd, beforeAdd, '重试不得再次 add')
    // 第三层证据：重试后累计 add 计数不变（回查成功不重复 add）。
    const addCountAfterRetry = (await ok(mock, '/__test/counters', undefined)).body.addCount
    assert.equal(addCountAfterRetry, addCountBeforeRetry, '重试累计 add 计数不得增加')
    // 最终重试之后再对 Bridge 补写计数做差：首次及重试全过程累计补写差为 0。
    const countersAfterRetry = (await ok(mock, '/__test/counters', undefined)).body
    assert.equal(countersAfterRetry.detailFieldsWriteCount - detailWriteBeforeRetry, 0,
      '最终重试后 Bridge 补写计数差须为 0：' + JSON.stringify({ before: countersBeforeRetry, after: countersAfterRetry }))
    assert.equal(countersAfterRetry.detailFieldsWriteCount - countersBefore.detailFieldsWriteCount, 0,
      '首次及重试全过程累计 Bridge 补写差须为 0：' + JSON.stringify({ before: countersBefore, after: countersAfterRetry }))
    // 第二层证据：直接读 mock 详情确认重复 ID 钩子生效（同一 Id 出现两行）。
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:giftsplitfail' },
    ] })).body.header.session
    const lookup = (await ok(mock, paths.contractList, { session: auth, cmdkey: 'refresh',
      datas: [{ id: 'htbh', val: 'txt:' + state.order.number }] })).body.body.source.table
    if (lookup?.rows?.length) {
      const contractOrd = Number(lookup.rows[0][0])
      const detail = (await ok(mock, paths.contractDetail,
        { ord: contractOrd }, detailAuthHeader(auth))).body.Data
      const idCounts = new Map()
      for (const row of detail.contractlist) {
        idCounts.set(row.Id, (idCounts.get(row.Id) ?? 0) + 1)
      }
      assert.ok([...idCounts.values()].some(count => count > 1),
        '重复 ID 钩子应生效：' + JSON.stringify(detail.contractlist))
    }
    // 订单仍未关联、零 Bridge 写入。
    const stillPending = await api(`/orders/${order.id}`)
    assert.equal(stillPending.order.state, 'pending')
    assert.ok(stillPending.order.zhibang_id === undefined || stillPending.order.zhibang_id === null,
      '重试仍不得关联：' + JSON.stringify(stillPending.order.zhibang_id))
  } finally {
    assert.equal((await http(sales, `/api/admin/gift-rules/${ruleId}`, undefined, browser, 'DELETE')).status, 204)
    // 恢复演示种子规则（同一坐标被本用例覆盖过）：后续用例依赖「买 10 箱赠 2 箱」。
    await api('/admin/gift-rules', {
      scope: 'all', product_id: 1, enabled: true,
      tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2,
        label: '买 10 箱赠 2 箱', repeat: true }],
    })
  }
})

// 新单不再发 4637，但实例里已有人工填写的 4637 时，Bridge 补写其他列只能更新对应列，不能清空/覆盖 4637。
// 同时核对销售端请求（contract/add 原始报文）和网关实际保存表单（mock last-detail-save）及详情回读。
test('existing manual 4637 detail value is preserved when Bridge patches other columns', {
  skip: skipFullRun,
}, async () => {
  await ok(mock, `/__test/preset-detail?column=${encodeURIComponent(mockContractFields.baseQuantity)}&value=77`)
  try {
    const login = await ok(mirrorSales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
    const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
    const api = (path, data) => ok(mirrorSales, '/api' + path, data, browser).then(result => result.body)
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:preserve4637' },
    ] })).body.header.session

    const input = {
      request_id: randomUUID(), customer_id: 2,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
      freight_mode: '公司承担客户代付',
      logistics_company: '顺丰速运',
      delivery_method: 'delivery',
      address: '苏州模拟收货点',
      items: [{ product_id: 1, quantity: 2, unit_id: 7, freight_unit_cents: 125 }],
      remark: '人工4637保留',
    }
    const quote = await api('/quote', input)
    const { order } = await api('/orders', { ...input, expected: quote })
    const approved = await api(`/orders/${order.id}/actions`, 'approve')
    assert.ok(approved.order.zhibang_id)

    // 销售端请求：add 报文不含 4637，且换算了单位。
    const added = JSON.parse((await ok(mock, '/__test/last-contract-add')).body.body.contractList)
    assert.equal(added.length, 1)
    assert.equal(added[0].productUnitName, '箱')
    assert.equal(Object.hasOwn(added[0], mockContractFields.baseQuantity), false)

    // 网关实际表单：Bridge 回填老版修改页时带出了 4637=77，补写其他列后表单中仍保留 77。
    const saved = (await ok(mock, '/__test/last-detail-save')).body.rows
    assert.equal(saved.length, 1)
    assert.equal(saved[0][mockContractFields.baseQuantity], '77')
    assert.equal(saved[0].sysIcusIInheritIdIidI4102, '正常')
    assert.equal(saved[0].sysIcusIInheritIdIidI4023, '顺丰速运')
    assert.equal(saved[0].sysIcusIInheritIdIidI4088, '公司承担客户代付')
    assert.equal(saved[0].sysIcusIInheritIdIidI4090, '1.25')
    assert.equal(saved[0].sysIcusIInheritIdIidI4091, '2.50')

    // 详情回读：4637 原值保留，其他补写列已写入。
    const detail = (await ok(mock, paths.contractDetail, { ord: Number(approved.order.zhibang_id) }, detailAuthHeader(auth))).body.Data
    assert.equal(detail.contractlist[0][mockContractFields.baseQuantity], '77')
    assert.equal(detail.contractlist[0].sysIcusIInheritIdIidI4102, '正常')
    assert.equal(detail.contractlist[0].sysIcusIInheritIdIidI4023, '顺丰速运')
    assert.equal(detail.contractlist[0].sysIcusIInheritIdIidI4088, '公司承担客户代付')
    assert.equal(detail.contractlist[0].sysIcusIInheritIdIidI4090, '1.25')
    assert.equal(detail.contractlist[0].sysIcusIInheritIdIidI4091, '2.50')
  } finally {
    await ok(mock, '/__test/preset-detail?column=')
  }
})

test('same product sale plus manual gift round-trips normal and gift business types', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const input = {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 2, business_type: '正常' }],
    manual_terms: {
      reason: '同一商品正常销售再加一条赠送',
      prices: [],
      gifts: [{ product_id: 1, quantity: 1, source_product_id: null, business_type: '赠送' }],
    },
    remark: '同商品正常+赠送联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  }
  const quote = await api('/quote', input)
  const sameProduct = quote.lines.filter(line => line.product_id === 1)
  assert.equal(sameProduct.length, 2, JSON.stringify(quote.lines))
  assert.equal(sameProduct.filter(line => line.gift).length, 1)
  assert.equal(sameProduct.find(line => line.gift).price_cents, 0)
  assert.equal(quote.total_cents, 18400)

  const { order } = await api('/orders', { ...input, expected: quote })
  const firstApprove = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
  const linked = firstApprove.status === 409
    ? (await api(`/orders/${order.id}/actions`, 'approve')).order
    : firstApprove.body.order
  assert.equal(linked.state, 'approved')
  assert.ok(linked.zhibang_id)

  // contract/add 报文：业务类型正常/赠送都在，IsGift 不再出现。
  const recorded = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
  const sent = typeof recorded.contractList === 'string'
    ? JSON.parse(recorded.contractList) : recorded.contractList
  assert.equal(sent.length, 2, JSON.stringify(sent))
  assert(sent.every(row => !Object.hasOwn(row, 'IsGift')), JSON.stringify(sent))
  assert.deepEqual(sent.map(row => row.sysIcusIInheritIdIidI4102), ['正常', '赠送'])
  // 桥接专用列只能走 Bridge，任何一行都不能进 contract/add（生产会让智邦 NRE）。
  for (const row of sent) {
    for (const field of ['sysIcusIInheritIdIidI4090', 'sysIcusIInheritIdIidI4091',
      'sysIcusIInheritIdIidI4092', 'sysIcusIInheritIdIidI4093', 'sysIcusIInheritIdIidI4088',
      'sysIcusIInheritIdIidI4089']) {
      assert(!Object.hasOwn(row, field), `${field} 只能走 Bridge：${JSON.stringify(row)}`)
    }
  }

  // 合同 4102 回读：同商品两行仍按各自业务类型落库，搭赠行 0 元。
  const auth = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
    { id: 'serialnum', val: 'txt:sameproduct' },
  ] })).body.header.session
  const detail = (await ok(mock, paths.contractDetail,
    { ord: Number(linked.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
  const sale = quote.lines.find(line => !line.gift)
  const rows = detail.contractlist.filter(row => row.Order1 === sale.code)
  assert.equal(rows.length, 2, JSON.stringify(detail.contractlist))
  const normalRow = rows.find(row => Number(row.num1) === 2)
  const giftRow = rows.find(row => Number(row.num1) === 1)
  assert.equal(normalRow.sysIcusIInheritIdIidI4102, '正常')
  assert.equal(giftRow.sysIcusIInheritIdIidI4102, '赠送')
  assert.equal(Number(giftRow.priceAfterTax), 0)
  // 单件/合计返利随 4102 同一次补写、每行都写：正常行按快照返利，
  // 赠品行没有返利也写 0.00；预览与补写同源，直接用报价预览核对。
  const rebateText = value => (value / 100).toFixed(2)
  const normalLine = quote.lines.find(line => !line.gift)
  assert.equal(normalRow.sysIcusIInheritIdIidI4092,
    rebateText(normalLine.contract_detail.rebate_unit_cents))
  assert.equal(normalRow.sysIcusIInheritIdIidI4093,
    rebateText(normalLine.contract_detail.rebate_total_cents))
  assert.equal(giftRow.sysIcusIInheritIdIidI4092, '0.00')
  assert.equal(giftRow.sysIcusIInheritIdIidI4093, '0.00')
  // 优惠政策 4089 改为单行文本、经 Bridge 同一次补写：正常行写返利类型名，
  // 手工赠送行写「手工赠送」，都与订单快照逐行一致。
  assert.equal(normalRow.sysIcusIInheritIdIidI4089, normalLine.discount_policy)
  assert.equal(giftRow.sysIcusIInheritIdIidI4089, '手工赠送')

  // 刷新订单与合同预览：快照两行业务类型保留，详情不再显示赠送标记。
  const saved = await api(`/orders/${order.id}`)
  assert.deepEqual(saved.snapshot.lines.map(line => [line.product_id, line.gift, line.business_type]),
    [[1, false, '正常'], [1, true, '赠送']])
  const preview = await api(`/orders/${order.id}/contract-preview`)
  const fields = preview.detail_status.flatMap(line => line.fields)
  assert(!fields.some(field => field.label === '赠送标记'), JSON.stringify(fields))
  assert(!preview.contract_write_notes.some(note => note.includes('IsGift')), JSON.stringify(preview.contract_write_notes))
})


// 与复制订单/退回重提相同的恢复链：items 原样恢复（含 items 赠品行），
// 旧 manual_terms.gifts 单向展开成 items 行；保存时只保留 items，清空 gifts。
function restoredOrderInput(snapshot, base) {
  const restored = {
    ...base,
    request_id: randomUUID(),
    items: orderItemsInput(restoredSalesItems(snapshot.lines, snapshot.manual_terms)),
  }
  const prices = snapshot.manual_terms?.prices ?? []
  if (prices.length) {
    restored.manual_terms = { reason: snapshot.manual_terms.reason, prices, gifts: [] }
  }
  return restored
}

// 复审场景①：同商品正常行 + items 赠品行 + 手工调价 8000 分，复制后应收不变。
test('same product sale and item gift keep manual price through copy', {
  skip: skipCatalogRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const base = {
    customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    remark: '同商品正常+赠送调价联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  }
  const input = {
    ...base, request_id: randomUUID(),
    items: [
      { product_id: 1, quantity: 2, business_type: '正常', row_key: 'sale-a' },
      { product_id: 1, quantity: 1, business_type: '赠送', row_key: 'gift-a' },
    ],
    manual_terms: { reason: '同商品正常行调价', prices: [{ product_id: 1, price_cents: 8000 }], gifts: [] },
  }
  const quote = await api('/quote', input)
  assert.equal(quote.total_cents, 16000)
  const { order } = await api('/orders', { ...input, expected: quote })
  const snapshot = (await api(`/orders/${order.id}`)).snapshot
  assert.equal(snapshot.lines.filter(line => line.gift).length, 1)
  assert.deepEqual(snapshot.manual_terms.prices, [{ product_id: 1, price_cents: 8000 }])
  assert.deepEqual(snapshot.manual_terms.gifts, [])

  const restored = restoredOrderInput(snapshot, base)
  assert.deepEqual(restored.items.map(item => item.row_key), ['sale-a', 'gift-a'])
  const restoredQuote = await api('/quote', restored)
  assert.equal(restoredQuote.total_cents, 16000, JSON.stringify(restoredQuote.lines))
  const copied = await api('/orders', { ...restored, request_id: randomUUID(), expected: restoredQuote })
  const copiedSnapshot = (await api(`/orders/${copied.order.id}`)).snapshot
  assert.equal(copiedSnapshot.total_cents, 16000)
  assert.equal(copiedSnapshot.lines.find(line => !line.gift).price_cents, 8000)
  // 复制/重提不重算历史政策文本：行序、行标识与 4089 和原单一致。
  assert.deepEqual(copiedSnapshot.lines.map(line => line.row_key), snapshot.lines.map(line => line.row_key))
  assert.deepEqual(
    copiedSnapshot.lines.map(line => line.discount_policy ?? ''),
    snapshot.lines.map(line => line.discount_policy ?? ''))
})


// 复审场景②：同商品旧手工赠品 2 箱 + 新 items 赠品 2 箱（手填 125/箱、备注），
// 两条赠品都保留；旧 gifts 展开一次后收敛成 items，复制不再重复。
test('existing manual gift and new item gift stay independent through copy', {
  skip: skipCatalogRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api'+path, data, browser).then(result => result.body)
  const base = {
    customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    remark: '手工赠品与 items 赠品独立联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  }
  const input = {
    ...base, request_id: randomUUID(),
    items: [
      { product_id: 1, quantity: 2, business_type: '赠送', row_key: 'item-gift',
        freight_unit_cents: 125, note: '赠品备注' },
      { product_id: 3, quantity: 1, business_type: '正常', row_key: 'sale-3' },
    ],
    manual_terms: {
      reason: '旧手工赠品 2 箱', prices: [],
      gifts: [{ product_id: 1, quantity: 2, source_product_id: null, business_type: '促销' }],
    },
  }
  const quote = await api('/quote', input)
  const itemGift = quote.lines.find(line => line.row_key === 'item-gift')
  assert.equal(itemGift.quantity, 2)
  assert.equal(itemGift.freight_unit_cents, 125)
  assert.equal(itemGift.freight_cents, 250)
  const manualGift = quote.lines.find(line => line.row_key === 'legacy-gift-0')
  assert.equal(manualGift.quantity, 2)
  assert.equal(manualGift.freight_unit_cents, undefined)

  const { order } = await api('/orders', { ...input, expected: quote })
  const snapshot = (await api(`/orders/${order.id}`)).snapshot
  assert.deepEqual(snapshot.lines.filter(line => line.gift).map(line => line.quantity).sort(), [2, 2])
  assert.equal(snapshot.manual_terms, undefined)
  assert.deepEqual(snapshot.lines.filter(line => line.gift).map(line => line.row_key).sort(),
    ['item-gift', 'legacy-gift-0'])

  const restored = restoredOrderInput(snapshot, base)
  // items 行原样保留，旧 gifts 展开成独立 legacy 行；保存时不再带 gifts。
  assert.deepEqual(restored.items.map(item => item.row_key), ['item-gift', 'sale-3', 'legacy-gift-0'])
  assert.equal(restored.manual_terms, undefined)
  const restoredItem = restored.items.find(item => item.row_key === 'item-gift')
  assert.equal(restoredItem.freight_unit_cents, 125)
  assert.equal(restoredItem.note, '赠品备注')
  const restoredLegacy = restored.items.find(item => item.row_key === 'legacy-gift-0')
  assert.equal(restoredLegacy.business_type, '促销')
  assert.equal(restoredLegacy.legacy_gift, true)
  assert.equal(restoredLegacy.freight_unit_cents, undefined)
  assert.equal(restoredLegacy.note, '')

  // 草稿保存同样收敛：旧 gifts 已展开成 items，manual_terms 不再带 gifts。
  const draftId = randomUUID()
  const draftItems = restored.items.map(item => ({
    ...item, name: '模拟商品', code: 'P001', unit: '箱',
  }))
  const savedDraft = await http(sales, '/api/order-drafts/' + draftId, {
    revision: null,
    draft: {
      customer_id: 1, customer_name: '禾川商贸（模拟）', address: '苏州模拟收货点',
      logistics_company: '顺丰速运', delivery_method: 'delivery', remark: '草稿收敛', items: draftItems,
      ...(restored.manual_terms ? { manual_terms: restored.manual_terms } : {}),
    },
  }, browser, 'PUT')
  assert.equal(savedDraft.status, 200, JSON.stringify(savedDraft.body))
  const draft = (await ok(sales, '/api/order-drafts/' + draftId, undefined, browser)).body.draft
  assert.equal(draft.items.length, 3)
  assert.equal(draft.manual_terms, undefined)
  assert.deepEqual(draft.items.map(item => item.row_key).sort(),
    ['item-gift', 'legacy-gift-0', 'sale-3'])
  assert.equal(draft.items.find(item => item.row_key === 'item-gift').note, '赠品备注')
  assert.equal(draft.items.find(item => item.row_key === 'legacy-gift-0').business_type, '促销')
  assert.equal(draft.items.find(item => item.row_key === 'legacy-gift-0').legacy_gift, true)
  assert.equal(savedDraft.body.draft.items.length, 3)

  const restoredQuote = await api('/quote', restored)
  assert.deepEqual(restoredQuote.lines.filter(line => line.gift).map(line => line.quantity).sort(), [2, 2])
  const restoredItemGift = restoredQuote.lines.find(line => line.row_key === 'item-gift')
  assert.equal(restoredItemGift.freight_unit_cents, 125)
  assert.equal(restoredItemGift.freight_cents, 250)
  assert.equal(restoredItemGift.note, '赠品备注')
  const restoredLegacyGift = restoredQuote.lines.find(line => line.row_key === 'legacy-gift-0')
  assert.equal(restoredLegacyGift.gift, true)
  assert.equal(restoredLegacyGift.business_type, '促销')
  assert.equal(restoredLegacyGift.freight_unit_cents, undefined)
  assert.equal(restoredLegacyGift.freight_cents, 250)
  const copied = await api('/orders', { ...restored, request_id: randomUUID(), expected: restoredQuote })
  const copiedSnapshot = (await api(`/orders/${copied.order.id}`)).snapshot
  assert.deepEqual(copiedSnapshot.lines.filter(line => line.gift).map(line => line.quantity).sort(), [2, 2])
  assert.equal(copiedSnapshot.manual_terms, undefined)
  assert.deepEqual(copiedSnapshot.lines.filter(line => line.gift).map(line => line.row_key).sort(),
    ['item-gift', 'legacy-gift-0'])

  // 再复制一轮：快照只有 items，不再展开/重复。
  const copiedAgain = restoredOrderInput(copiedSnapshot, base)
  assert.deepEqual(copiedAgain.items.map(item => item.row_key), ['item-gift', 'sale-3', 'legacy-gift-0'])
  assert.equal(copiedAgain.manual_terms, undefined)
  const copiedAgainQuote = await api('/quote', copiedAgain)
  assert.deepEqual(copiedAgainQuote.lines.filter(line => line.gift).map(line => line.quantity).sort(), [2, 2])
  const copiedAgainOrder = await api('/orders', { ...copiedAgain, request_id: randomUUID(), expected: copiedAgainQuote })
  const copiedAgainSnapshot = (await api(`/orders/${copiedAgainOrder.order.id}`)).snapshot
  assert.equal(copiedAgainSnapshot.manual_terms, undefined)
  assert.deepEqual(copiedAgainSnapshot.lines.filter(line => line.gift).map(line => line.row_key).sort(),
    ['item-gift', 'legacy-gift-0'])

  // 退回重提同样只恢复 items 一种表示，赠品行和手填运费/备注不丢。
  await api(`/orders/${copiedAgainOrder.order.id}/actions`, 'return')
  const returnedOrder = (await api(`/orders/${copiedAgainOrder.order.id}`)).order
  const resubmitted = await http(sales, `/api/orders/${copiedAgainOrder.order.id}/resubmit`, {
    return_revision: returnedOrder.return_revision,
    input: { ...copiedAgain, request_id: randomUUID(), expected: copiedAgainQuote },
  }, browser)
  assert.equal(resubmitted.status, 200, JSON.stringify(resubmitted.body))
  const resubmittedSnapshot = resubmitted.body.snapshot
  assert.equal(resubmittedSnapshot.manual_terms, undefined)
  assert.deepEqual(resubmittedSnapshot.lines.filter(line => line.gift).map(line => line.row_key).sort(),
    ['item-gift', 'legacy-gift-0'])
  const resubmittedItem = resubmittedSnapshot.lines.find(line => line.row_key === 'item-gift')
  assert.equal(resubmittedItem.freight_unit_cents, 125)
  assert.equal(resubmittedItem.note, '赠品备注')
  assert.equal(resubmittedSnapshot.lines.find(line => line.row_key === 'legacy-gift-0')
    .business_type, '促销')
})


// 0 元样品与促销不是赠品：quote/create/合同 4102、赠品查询、复制/草稿/退回重提均保持。
for (const businessType of ['样品', '促销']) test('zero price ' + businessType + ' stays non-gift through contract copy draft and resubmit', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const base = {
    customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    remark: '0 元' + businessType + '联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  }
  const input = {
    ...base, request_id: randomUUID(),
    items: [{ product_id: 1, quantity: 2, business_type: businessType, row_key: 'sample-row' }],
    manual_terms: { reason: '0 元' + businessType, prices: [{ product_id: 1, price_cents: 0 }], gifts: [] },
  }
  const quote = await api('/quote', input)
  assert.equal(quote.total_cents, 0)
  const sample = quote.lines.find(line => line.row_key === 'sample-row')
  assert.equal(sample.gift, false)
  assert.equal(sample.business_type, businessType)
  assert.equal(sample.price_cents, 0)
  assert.notEqual(sample.rule_source, 'manual')

  const { order } = await api('/orders', { ...input, expected: quote })
  const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
  const linked = first.status === 409
    ? (await api(`/orders/${order.id}/actions`, 'approve')).order
    : first.body.order
  assert.equal(linked.state, 'approved')
  assert.ok(linked.zhibang_id)

  const auth = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
    { id: 'serialnum', val: 'txt:zerosample' },
  ] })).body.header.session
  const detail = (await ok(mock, paths.contractDetail,
    { ord: Number(linked.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
  const row = detail.contractlist.find(line => line.Order1 === sample.code)
  assert.equal(row.sysIcusIInheritIdIidI4102, businessType)
  assert.equal(Number(row.priceAfterTax), 0)

  for (const origin of ['manual', 'automatic']) {
    const gifts = await api(`/gifts?gift_origin=${origin}&order=${linked.number}`)
    assert.deepEqual(gifts, [], `${origin}: ${JSON.stringify(gifts)}`)
  }

  const saved = await api(`/orders/${order.id}`)
  assert.equal(saved.snapshot.lines[0].gift, false)
  assert.equal(saved.snapshot.lines[0].business_type, businessType)
  assert.deepEqual(saved.snapshot.manual_terms.prices, [{ product_id: 1, price_cents: 0 }])

  // 复制：恢复映射保留原行 0 元语义。
  const restored = restoredOrderInput(saved.snapshot, base)
  const restoredQuote = await api('/quote', restored)
  const restoredSample = restoredQuote.lines.find(line => line.business_type === businessType)
  assert.equal(restoredSample.gift, false)
  assert.equal(restoredSample.price_cents, 0)
  const copied = await api('/orders', { ...restored, expected: restoredQuote })
  const copiedDetail = await api(`/orders/${copied.order.id}`)
  assert.equal(copiedDetail.snapshot.lines[0].gift, false)
  assert.equal(copiedDetail.snapshot.lines[0].business_type, businessType)

  // 草稿：0 元样品保存/读回不经过赠送。
  const draftId = randomUUID()
  const draftItems = restored.items.map(item => ({ ...item, name: '模拟商品', code: 'P001', unit: '箱' }))
  const draftSaved = await http(sales, '/api/order-drafts/' + draftId, {
    revision: null,
    draft: { ...base, customer_name: '禾川商贸（模拟）', items: draftItems,
      manual_terms: restored.manual_terms },
  }, browser, 'PUT')
  assert.equal(draftSaved.status, 200, JSON.stringify(draftSaved.body))
  const draft = (await api('/order-drafts/' + draftId)).draft
  assert.equal(draft.items[0].business_type, businessType)
  assert.ok(!draft.items[0].legacy_gift)

  // 退回重提：仍是 0 元，不进赠品分类。用复制出的 pending 单走退回流程。
  await api(`/orders/${copied.order.id}/actions`, 'return')
  const returned = (await api(`/orders/${copied.order.id}`)).order
  const resubmitted = await api(`/orders/${copied.order.id}/resubmit`, {
    return_revision: returned.return_revision,
    input: { ...restored, request_id: randomUUID(), expected: restoredQuote },
  })
  assert.equal(resubmitted.snapshot.lines[0].gift, false)
  assert.equal(resubmitted.snapshot.lines[0].business_type, businessType)
})

// 复审场景③：全单赠送时 items 仍有赠品行，复制与退回重提都能恢复并提交。
test('all gift order restores from items and resubmits', {
  skip: skipCatalogRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const base = {
    customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    remark: '全单赠送恢复联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  }
  const input = {
    ...base, request_id: randomUUID(),
    items: [{ product_id: 1, quantity: 2, business_type: '赠送', row_key: 'only-gift' }],
  }
  const quote = await api('/quote', input)
  assert.equal(quote.lines.filter(line => line.gift).length, 1)
  assert.equal(quote.total_cents, 0)
  const { order } = await api('/orders', { ...input, expected: quote })
  const snapshot = (await api(`/orders/${order.id}`)).snapshot
  assert.equal(snapshot.lines.length, 1)
  assert.equal(snapshot.lines[0].gift, true)
  assert.equal(snapshot.manual_terms, undefined)

  const restored = restoredOrderInput(snapshot, base)
  assert.equal(restored.items.length, 1, '全单赠送恢复后不能是空 items')
  assert.equal(restored.items[0].row_key, 'only-gift')
  const restoredQuote = await api('/quote', restored)
  assert.equal(restoredQuote.lines.filter(line => line.gift).length, 1)

  const copied = await api('/orders', { ...restored, request_id: randomUUID(), expected: restoredQuote })
  assert.equal(copied.order.state, 'pending')

  const returned = (await api(`/orders/${order.id}/actions`, 'return')).order
  assert.equal(returned.state, 'returned')
  const resubmitted = await api(`/orders/${order.id}/resubmit`, {
    return_revision: returned.return_revision,
    input: { ...restored, request_id: randomUUID(), expected: restoredQuote },
  })
  assert.equal(resubmitted.order.state, 'pending')
  assert.equal(resubmitted.snapshot.lines[0].gift, true)
})


// 三层链路补充用例：旧配置仍映射 header_fields.business_type=506_0 时，
// 合同头业务类型已从产品口径移除——配置可加载，但不再写入、不再校验、不再告警。
test('legacy header business_type config is accepted but never written or warned', {
  skip: skipFullRun,
}, async () => {
  const signIn = await ok(headerTypeSales, '/api/auth/login',
    { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: signIn.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(headerTypeSales, '/api' + path, data, browser).then(result => result.body)
  const input = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13, business_type: '促销' },
    items: [{ product_id: 1, quantity: 2 }],
    remark: '头业务类型已移除', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
  const quote = await api('/quote', input)
  const { order } = await api('/orders', { ...input, expected: quote })
  const firstApprove = await http(headerTypeSales, `/api/orders/${order.id}/actions`, 'approve', browser)
  const linked = firstApprove.status === 409
    ? (await api(`/orders/${order.id}/actions`, 'approve')).order
    : firstApprove.body.order
  assert.equal(linked.state, 'approved')
  assert.ok(linked.zhibang_id)

  const preview = await api(`/orders/${order.id}/contract-preview`)
  const notes = preview.contract_write_notes
  assert.ok(Array.isArray(notes), JSON.stringify(notes))
  assert(!notes.some(note => note.includes('未回写合同头字段')), JSON.stringify(notes))
  assert.equal(preview.contract['!B__SysCusmf_0_11001_506_0'], undefined)
  assert(!notes.some(note => note.includes('业务类型（sysIcusIInheritIdIidI4102）')), JSON.stringify(notes))
  assert.equal(linked.state, 'approved')
})


test('unit switch reprices lines by the chosen sales unit and persists unit on snapshot lines', {
  skip: skipFullRun,
}, async () => {
  const signIn = await ok(mirrorSales, '/api/auth/login',
    { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: signIn.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(mirrorSales, '/api' + path, data, browser).then(result => result.body)

  // 镜像实例映射了单位键与销售单位字典：箱（默认，方案价 12345.67 元）与件（9.2 元）。
  const products = await api('/products?customer_id=1')
  const product = products.find(item => item.id === 1)
  assert.ok(product, JSON.stringify(products))
  assert.equal(product.unit_id, 7)
  const units = product.units.map(unit => [unit.unit_id, unit.name, unit.price_cents])
  assert.deepEqual(units, [[6, '件', 920], [7, '箱', 9200]])

  // 按件开单：价格方案按单位配置（件 = 150 元），试算行价 15000 分并标注方案来源。
  // 商品 1 数量组 件->箱 倍率 0.707818929707666667，3 件折算 2.12 箱，行金额 45000 分无法用整数分单价精确保分，写前拦截且零新增。
  const input = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 3, unit_id: 6 }],
    remark: '多单位开单', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
  const beforeAdds = (await ok(mock, '/__test/last-contract-add')).body?.body?.HTId ?? null
  const blockedQuote = await http(mirrorSales, '/api/quote', input, browser)
  assert.equal(blockedQuote.status, 400)
  assert.match(blockedQuote.body.error, /金额不一致/)
  const blockedOrder = await http(mirrorSales, '/api/orders', input, browser)
  assert.equal(blockedOrder.status, 400)
  const afterAdds = (await ok(mock, '/__test/last-contract-add')).body?.body?.HTId ?? null
  assert.equal(afterAdds, beforeAdds)

  // 正常单位切换成功用例：商品 3 按包（369，20 包/件）切换下单，保留原销售单位与快照。
  const switchInput = { ...input, request_id: randomUUID(), items: [{ product_id: 3, quantity: 10, unit_id: 369 }] }
  const quote = await api('/quote', switchInput)
  const line = quote.lines.find(item => !item.gift)
  assert.equal(line.price_cents, 100)
  assert.equal(line.unit, '包')
  assert.equal(line.unit_id, 369)
  assert.equal(line.contract_detail.contract_unit_name, '件')
  assert.equal(line.contract_detail.contract_quantity, '0.50')
  assert.equal(quote.total_cents, 1000)

  const { order } = await api('/orders', { ...switchInput, expected: quote })
  const detail = await api('/orders/' + order.id)
  const savedLine = detail.snapshot.lines.find(item => !item.gift)
  assert.equal(savedLine.unit_id, 369)
  assert.equal(savedLine.unit, '包')

  // 选错单位（价格缺失）只降级该行：试算返回 200 + line_errors，但提交仍整体拒绝，不产生订单。
  const badItems = [{ product_id: 2, quantity: 1, unit_id: 999 }]
  const badQuote = await http(mirrorSales, '/api/quote', { ...input, request_id: randomUUID(),
    items: badItems }, browser)
  assert.equal(badQuote.status, 200)
  assert.equal(badQuote.body.line_errors[0].code, 'main_unit_invalid')
  const badSubmit = await http(mirrorSales, '/api/orders', { ...input, request_id: randomUUID(),
    items: badItems }, browser)
  assert.equal(badSubmit.status, 400)
  assert.equal(badSubmit.body.line_errors[0].code, 'main_unit_invalid')

  const policyPath = '/api/admin/customer-policies/1'
  const savedPolicy = await http(mirrorSales, policyPath, { product_id: 3,
    rebates: [{ type_id: 1, op: 'save', expected: null,
      value: { rate_bps: 0, per_unit_cents: 200, enabled: true, starts_on: null, ends_on: null } }] }, browser, 'PUT')
  assert.equal(savedPolicy.status, 200, JSON.stringify(savedPolicy.body))
  const rule = savedPolicy.body.rebates[0].rule
  try {
    assert.equal(rule.per_unit_cents, 200)
    const pieces = await api('/quote', { ...switchInput, request_id: randomUUID(),
      items: [{ product_id: 3, quantity: 10, unit_id: 369, business_type: '正常' }] })
    const piecesLine = pieces.lines.find(item => !item.gift)
    assert.equal(piecesLine.unit, '包')
    assert.equal(piecesLine.rebate_cents, 100)
    assert.equal(pieces.rebate_cents, 100)
  } finally {
    const removed = await http(mirrorSales, policyPath, { product_id: 3,
      rebates: [{ type_id: 1, op: 'delete',
        expected: { id: rule.id, version: rule.version, updated_at: rule.updated_at } }] }, browser, 'PUT')
    assert.equal(removed.status, 200, JSON.stringify(removed.body))
  }
})

test('orders without an explicit unit keep the default unit and its scheme price', {
  skip: skipFullRun,
}, async () => {
  const signIn = await ok(mirrorSales, '/api/auth/login',
    { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: signIn.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(mirrorSales, '/api' + path, data, browser).then(result => result.body)

  // 未传 unit_id 时沿用默认单位（箱）：方案价 12345.67 元照常生效。
  const input = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 2 }],
    remark: '默认单位下单', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
  const quote = await api('/quote', input)
  const line = quote.lines.find(item => !item.gift)
  assert.equal(line.price_cents, 1234567)
  assert.equal(line.price_source, 'scheme')
  assert.equal(line.unit, '箱')
  assert.equal(line.unit_id, 7)

  const { order } = await api('/orders', { ...input, expected: quote })
  const detail = await api('/orders/' + order.id)
  const savedLine = detail.snapshot.lines.find(item => !item.gift)
  assert.equal(savedLine.unit_id, 7)
  assert.equal(savedLine.unit, '箱')
})

test('price scheme page lists mirrored rows, filters and gates refresh', {
  skip: skipFullRun,
}, async () => {
  // 员工登录映射镜像实例：方案 9001「模拟方案」（客户 1 禾川商贸，商品 1 两个单位）。
  const staffIn = await ok(mirrorSales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const staff = { Cookie: staffIn.headers['set-cookie'][0].split(';')[0] }
  const staffApi = (path, data) => ok(mirrorSales, '/api' + path, data, staff).then(result => result.body)

  // 1) 列表展平：2 行（两单位），价格解析为分，镜像时间与方案标题齐全。
  const page = await staffApi('/price-schemes')
  assert.equal(page.total, 2)
  assert.equal(page.demo, undefined)
  assert.ok(page.refreshed_at, '镜像更新时间应存在')
  const box = page.rows.find(row => row.unit_id === 7)
  const piece = page.rows.find(row => row.unit_id === 6)
  assert.ok(box && piece, '两个单位各一行')
  assert.equal(box.price_cents, 1234567)
  assert.equal(piece.price_cents, 15000)
  assert.equal(box.scheme_title, '模拟方案')
  assert.equal(box.customer_name, '禾川商贸（模拟）')
  assert.equal(box.product_code, 'P001')

  // 2) 关键字过滤：query=P001 仍命中 2 行；only_active 过滤无期限方案也生效。
  const filtered = await staffApi('/price-schemes?query=P001')
  assert.equal(filtered.total, 2)
  assert.equal(filtered.total_all, 2)
  const active = await staffApi('/price-schemes?only_active=true')
  assert.equal(active.total, 2)

  // 3) 客户门户账号不可见（403）。
  const customerIn = await ok(mirrorSales, '/api/auth/login',
    { username: 'customer', password: 'mock-sales-customer' })
  const customer = { Cookie: customerIn.headers['set-cookie'][0].split(';')[0] }
  const denied = await http(mirrorSales, '/api/price-schemes', undefined, customer)
  assert.equal(denied.status, 403)
  assert.equal(denied.body.error, '当前账号无权执行此操作')

  // 4) 管理员触发同步：模拟实例没有价格方案入口，Bridge 返回 502 信封，
  //    sales 端原样透出 Bridge 原因并给出中文提示，不泄露令牌。
  const adminIn = await ok(mirrorSales, '/api/auth/login',
    { username: 'admin', password: 'mock-sales-admin' })
  const admin = { Cookie: adminIn.headers['set-cookie'][0].split(';')[0] }
  const refresh = await http(mirrorSales, '/api/price-schemes/refresh', {}, admin)
  assert.equal(refresh.status, 502)
  assert.ok(String(refresh.body.error).includes('价格方案同步失败'),
    '错误文案应包含「价格方案同步失败」：' + JSON.stringify(refresh.body))
  assert.ok(String(refresh.body.error).includes('保留旧镜像'),
    '错误文案应说明旧镜像仍可查询：' + JSON.stringify(refresh.body))
  assert.ok(!String(refresh.body.error).toLowerCase().includes('bearer'), '不得泄露令牌')

  // 5) 同步失败保留旧镜像：列表仍可查询。
  const after = await staffApi('/price-schemes')
  assert.equal(after.total, 2)
})


// 每行业务类型：选项接口（Bridge 的合同添加页实时解析）→ 开单选非默认值 →
// 合同 4102 回读等于所选值。Bridge 新接口未合并时，选项接口按设计降级为
// 正常/赠送两项且不挡开单；写路径不依赖选项接口，始终验证。
test('per-line business type options feed ordering and round-trip through contract 4102', {
  skip: skipFullRun,
}, async (t) => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)

  const fetched = await http(sales, '/api/business-type-options', undefined, browser)
  assert.equal(fetched.status, 200, JSON.stringify(fetched.body))
  const options = fetched.body
  assert.ok(Array.isArray(options.options) && options.options.length > 0, JSON.stringify(options))
  let bridgeOptionsLive = options.degraded !== true
  if (bridgeOptionsLive) {
    // Bridge 已提供 /v1/fields：选项实时来自智邦合同添加页，8 个业务类型顺序一致。
    assert.notEqual(options.stale, true, JSON.stringify(options))
    assert.ok(options.fetched_at, JSON.stringify(options))
    assert.deepEqual(options.options.map(option => [option.value, option.label]), [
      ['正常', '正常'], ['赠送', '赠送'], ['样品', '样品'], ['促销', '促销'],
      ['客情关系', '客情关系'], ['补损', '补损'], ['市场活动', '市场活动'], ['展会样品', '展会样品'],
    ])
  } else {
    // 本地 Bridge 还没有 /v1/fields 路由（或页面解析失败）：固定兜底两项，HTTP 仍 200。
    assert.deepEqual(options.options.map(option => option.value), ['正常', '赠送'])
    assert.equal(options.fetched_at, undefined)
    t.diagnostic('Bridge /v1/fields 未就绪：选项接口走降级；本机应使用 zhibang-bridge feat/field-options 二进制')
  }

  if (bridgeOptionsLive) {
    const bearer = { Authorization: 'Bearer mock-bridge-token' }
    // 字段不存在（或存在但没有 source.options）→ Bridge 404 field_not_found。
    const unknown = await http(bridge, '/v1/fields/noSuchField/options', undefined, bearer)
    assert.equal(unknown.status, 404, JSON.stringify(unknown.body))
    assert.equal(unknown.body.error.code, 'field_not_found')
    // 页面结构变化且 Bridge 没有任何上次好值 → 502 upstream_error（冷启动实例）。
    if (coldBridge) {
      assert.equal((await ok(mock, '/__test/add-page-broken?on=1')).body.broken, true)
      try {
        const broken = await http(coldBridge, '/v1/fields/sysIcusIInheritIdIidI4102/options', undefined, bearer)
        assert.equal(broken.status, 502, JSON.stringify(broken.body))
        assert.equal(broken.body.error.code, 'upstream_error')
        assert.match(String(broken.body.error.message), /PageInitParams/)
      } finally {
        assert.equal((await ok(mock, '/__test/add-page-broken?on=0')).body.broken, false)
      }
    } else {
      t.diagnostic('未提供冷启动 Bridge 地址，跳过 502 无上次好值断言')
    }
  }

  if (bridgeOptionsLive) {
    // P1：不在智邦选项内的行值必须在试算/提交前 400，且不能进入 contract/add 报文。
    const beforeAdd = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    const invalid = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
      items: [{ product_id: 1, quantity: 10, business_type: '非法选项PROOF' }],
      remark: '非法业务类型拒绝联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
    }
    const invalidQuote = await http(sales, '/api/quote', invalid, browser)
    assert.equal(invalidQuote.status, 400, JSON.stringify(invalidQuote.body))
    assert.match(String(invalidQuote.body.error), /非法选项PROOF/)
    const invalidOrder = await http(sales, '/api/orders', invalid, browser)
    assert.equal(invalidOrder.status, 400, JSON.stringify(invalidOrder.body))
    const afterAdd = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    assert.deepEqual(afterAdd, beforeAdd, '非法业务类型不得触达 contract/add')
  }

  const input = {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [
      { product_id: 1, quantity: 10, business_type: '正常' },
      { product_id: 3, quantity: 1, business_type: '促销' },
    ],
    remark: '每行业务类型联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  }
  const quote = await api('/quote', input)
  const sale = quote.lines.find(line => line.business_type === '促销')
  assert.equal(sale.business_type, '促销')
  assert.equal(sale.contract_detail.business_type, '促销')
  const gift = quote.lines.find(line => line.gift)
  assert(gift, '搭赠规则应生成赠品行')
  assert.equal(gift.business_type, undefined)
  assert.equal(gift.contract_detail.business_type, '赠送')

  const { order } = await api('/orders', { ...input, expected: quote })
  const firstApprove = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
  const linked = firstApprove.status === 409
    ? (await api(`/orders/${order.id}/actions`, 'approve')).order
    : firstApprove.body.order
  assert.equal(linked.state, 'approved')
  assert.ok(linked.zhibang_id)
  const saved = await api(`/orders/${order.id}`)
  assert.equal(saved.snapshot.lines.find(line => line.business_type === '促销').business_type, '促销')

  const auth = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
    { id: 'serialnum', val: 'txt:businesstype' },
  ] })).body.header.session
  const detail = (await ok(mock, paths.contractDetail,
    { ord: Number(linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
  const detailRow = detail.contractlist.find(row => row.Order1 === sale.code)
  assert.equal(detailRow.sysIcusIInheritIdIidI4102, '促销')
  assert.deepEqual(
    detail.contractlist.filter(row => row.Intro?.startsWith('搭赠'))
      .map(row => row.sysIcusIInheritIdIidI4102),
    ['赠送'],
  )

  // Bridge 接口已上线时，再验证「成功过一次后上游页面结构变化」的降级：
  // 打开失败页 → 管理员 refresh 透传 → 开单侧仍返回上次好值并标 stale，不 5xx。
  if (bridgeOptionsLive) {
    assert.equal((await ok(mock, '/__test/add-page-broken?on=1')).body.broken, true)
    try {
      const stale = await http(sales, '/api/business-type-options?refresh=1', undefined, browser)
      assert.equal(stale.status, 200, JSON.stringify(stale.body))
      assert.equal(stale.body.stale, true, JSON.stringify(stale.body))
      assert.ok(stale.body.options.length >= 8, JSON.stringify(stale.body))
      assert.ok(stale.body.fetched_at, JSON.stringify(stale.body))
    } finally {
      assert.equal((await ok(mock, '/__test/add-page-broken?on=0')).body.broken, false)
    }
  }

  // P1：模拟上一版留下的脏快照（仅改快照行值，删除校验标记），审核与补建
  // 都必须在首次外部写入前 400，且 mock 的 last-contract-add 不变。
  if (stackDir) {
    const dirtyInput = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
      items: [{ product_id: 1, quantity: 10, business_type: '促销' }],
      remark: '历史脏快照审核拒绝联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
    }
    const dirtyQuote = await api('/quote', dirtyInput)
    const dirtyOrder = (await api('/orders', { ...dirtyInput, expected: dirtyQuote })).order
    assert.equal(dirtyOrder.state, 'pending')
    const db = new DatabaseSync(join(stackDir, 'sales.sqlite'))
    try {
      db.exec('PRAGMA busy_timeout=5000')
      // P2：成功选项列表已持久化，进程重启/选项接口故障时可作 stale 校验依据。
      const storedOptions = db.prepare(
        "SELECT value FROM system_settings WHERE key='zhibang_business_type_options'").get()
      assert.ok(storedOptions, '成功选项列表应持久化到 system_settings')
      assert(JSON.parse(storedOptions.value).options.some(option => option.value === '促销'))
      const row = db.prepare('SELECT snapshot FROM orders WHERE id=?').get(dirtyOrder.id)
      const snapshot = JSON.parse(row.snapshot)
      const line = snapshot.lines.find(item => !item.gift)
      line.business_type = '非法选项PROOF'
      delete line.business_type_verified
      db.prepare('UPDATE orders SET snapshot=? WHERE id=?').run(JSON.stringify(snapshot), dirtyOrder.id)
    } finally {
      db.close()
    }
    const beforeDirtyAdd = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    const rejectedApprove = await http(sales, `/api/orders/${dirtyOrder.id}/actions`, 'approve', browser)
    assert.equal(rejectedApprove.status, 400, JSON.stringify(rejectedApprove.body))
    assert.match(String(rejectedApprove.body.error), /非法选项PROOF/)
    // 补建合同走已审核订单路径：直接把本地状态置为 approved，再触发 contract-submit。
    const db2 = new DatabaseSync(join(stackDir, 'sales.sqlite'))
    try {
      db2.exec('PRAGMA busy_timeout=5000')
      db2.prepare("UPDATE orders SET state='approved',approved_at=? WHERE id=?")
        .run(new Date().toISOString(), dirtyOrder.id)
    } finally {
      db2.close()
    }
    const rejectedSubmit = await http(sales, `/api/orders/${dirtyOrder.id}/contract-submit`, {}, browser)
    assert.equal(rejectedSubmit.status, 400, JSON.stringify(rejectedSubmit.body))
    assert.match(String(rejectedSubmit.body.error), /非法选项PROOF/)
    const afterDirtyAdd = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    assert.deepEqual(afterDirtyAdd, beforeDirtyAdd, '脏快照不得进入 contract/add')
  } else {
    t.diagnostic('未托管 sales DB（外部 MOCK_TEST_* 环境），跳过历史脏快照审核/补建回归')
  }
})


// 业务类型口径：只有「正常」行参与返利与搭赠。0 元样例行、促销行即使命中规则也写
// 0.00 且不生成搭赠；正常行的合同明细仍按快照数值回写。
test('only normal business type lines earn rebate and gifts on the contract', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const ruleApi = '/admin/rules/1/'
  const rulePath = '/api' + ruleApi
  const gift = (buyQuantity, giftProduct, label) => ({
    product_id: giftProduct, buy_quantity: buyQuantity, quantity: 1, label, repeat: false,
  })
  try {
    // 三个商品都配返利 + 满赠：正常行应各按自己规则返利/搭赠，非正常行一律不参与。
    await api(ruleApi + '1', { rebate_bps: 200, gift: gift(3, 2, '正常行满3赠1'), enabled: true })
    await api(ruleApi + '2', { rebate_bps: 300, gift: gift(4, 1, '样品行满4赠1'), enabled: true })
    await api(ruleApi + '3', { rebate_bps: 400, gift: gift(3, 1, '促销行满3赠1'), enabled: true })

    const input = {
      request_id: randomUUID(),
      customer_id: 1,
      header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
      // 0 元只允许样品/赠送：给样品行的商品 2 手工定价 0。
      manual_terms: {
        reason: '0元样品验收', prices: [{ product_id: 2, price_cents: 0 }], gifts: [],
      },
      items: [
        { product_id: 1, quantity: 3, business_type: '正常', row_key: 'normal-1' },
        { product_id: 3, quantity: 2, business_type: '正常', row_key: 'normal-2' },
        { product_id: 3, quantity: 3, business_type: '促销', row_key: 'promo-1' },
        { product_id: 2, quantity: 4, business_type: '样品', row_key: 'sample-1' },
      ],
      remark: '业务类型返利搭赠验收',
    }
    const quote = await api('/quote', input)
    // 正常 1：27600×200/10000=552；正常 3：22400×400/10000=896；促销/样品 0。
    assert.equal(quote.total_cents, 27600 + 22400 + 33600)
    assert.equal(quote.rebate_cents, 552 + 896)
    assert.deepEqual(quote.rebate_by_type, { 1: 552 + 896 })
    const gifts = quote.lines.filter(line => line.line_origin === 'rule_gift')
    assert.equal(gifts.length, 1, '只有正常行触发搭赠：' + JSON.stringify(quote.lines))
    assert.equal(gifts[0].product_id, 2)
    assert.equal(gifts[0].quantity, 1)
    const byRow = Object.fromEntries(quote.lines.map(line => [line.row_key, line]))
    assert(byRow['normal-1'] && byRow['normal-2'], JSON.stringify(quote.lines))
    assert.equal(byRow['normal-1'].rebate_cents, 552)
    assert.equal(byRow['normal-2'].rebate_cents, 896)
    assert.equal(byRow['promo-1'].rebate_cents, 0)
    assert.equal(byRow['promo-1'].price_cents, 11200)
    assert.equal(byRow['promo-1'].quantity, 3)
    assert.equal((quote.line_errors ?? []).length, 0)
    assert.equal(byRow['sample-1'].rebate_cents, 0)
    assert.equal(byRow['sample-1'].price_cents, 0)

    const { order } = await api('/orders', { ...input, expected: quote })
    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    const approved = first.status === 409
      ? { order: (await api(`/orders/${order.id}/actions`, 'approve')).order }
      : first.body
    assert.equal(approved.order.state, 'approved')
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:normalfirst' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail,
      { ord: Number(approved.order.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
    const rows = detail.contractlist
    assert.equal(rows.length, 5, JSON.stringify(rows))
    const text = value => (value / 100).toFixed(2)
    const normalOne = rows.find(row => row.sysIcusIInheritIdIidI4102 === '正常' && Number(row.num1) === 3 && row.sysIcusIInheritIdIidI4092 !== '0.00')
    const normalTwo = rows.find(row => row.sysIcusIInheritIdIidI4102 === '正常' && Number(row.num1) === 2)
    const promo = rows.find(row => row.sysIcusIInheritIdIidI4102 === '促销')
    const sample = rows.find(row => row.sysIcusIInheritIdIidI4102 === '样品')
    const giftRow = rows.find(row => row.sysIcusIInheritIdIidI4102 === '赠送')
    assert(normalOne && normalTwo && promo && sample && giftRow, JSON.stringify(rows))
    assert.equal(normalOne.sysIcusIInheritIdIidI4092, text(Math.round(552 / 3)))
    assert.equal(normalOne.sysIcusIInheritIdIidI4093, text(552))
    assert.equal(normalTwo.sysIcusIInheritIdIidI4092, text(Math.round(896 / 2)))
    assert.equal(normalTwo.sysIcusIInheritIdIidI4093, text(896))
    for (const row of [promo, sample, giftRow]) {
      assert.equal(row.sysIcusIInheritIdIidI4092, '0.00', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4093, '0.00', JSON.stringify(row))
    }
    assert.equal(Number(sample.priceAfterTax), 0)

    const saved = await api(`/orders/${order.id}`)
    assert.equal(saved.snapshot.rebate_cents, 552 + 896)
    assert.equal(saved.snapshot.lines.filter(line => line.line_origin === 'rule_gift').length, 1)
  } finally {
    for (const product of [1, 2, 3]) {
      await http(sales, rulePath + product, undefined, browser, 'DELETE')
    }
  }
})

// item 54：一次 `PUT /api/admin/customer-policies/1` 建好「客户商品返利 + 拆分搭赠 + 每单位运费」，
// 再由真实 Bridge 写合同、Mock 详情逐行核对 4102/4089/金额/返利/运费与「运费参考」；
// 顺带覆盖堆叠、门槛未达走通用、停用恢复、不自动搭赠阻断和选项拒绝的同批原子性。
test('unified customer policy writes rebate, split gift and freight in one transaction', {
  skip: skipFullRun,
}, async t => {
  // 一个账号覆盖两件事：mock 既是本地管理员（组合保存要管理员），也有智邦合同写入权限。
  // 登录接口限制每分钟 30 次，全量套件跑得快时最后几个用例可能撞上 429，这里短暂退避重试。
  let login = null
  for (let attempt = 0; attempt < 6; attempt += 1) {
    login = await http(mirrorSales, '/api/auth/login',
      { username: 'mock', password: 'mock-password' })
    if (login.status !== 429) break
    await new Promise(resolve => setTimeout(resolve, 2000))
  }
  assert.equal(login.status, 200, JSON.stringify(login.body))
  const admin = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const staff = admin
  const adminApi = (path, data) => ok(mirrorSales, '/api' + path, data, admin).then(result => result.body)
  const api = (path, data) => ok(mirrorSales, '/api' + path, data, staff).then(result => result.body)
  const putPolicy = body => http(mirrorSales, '/api/admin/customer-policies/1', body, admin, 'PUT')
  const stamp = rule => ({ id: rule.id, version: rule.version, updated_at: rule.updated_at })
  const giftValue = ({ buyQuantity = 10, enabled = true, noAutoGift = false } = {}) => ({
    no_auto_gift: noAutoGift, enabled, starts_on: null, ends_on: null,
    tiers: noAutoGift ? [] : [{
      buy_quantity: buyQuantity, gift_product_id: 1, gift_quantity: 2, label: '聚合买10送2',
      repeat: false,
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
    }],
  })
  const rebateValue = rateBps => ({
    rate_bps: rateBps, per_unit_cents: null, enabled: true, starts_on: null, ends_on: null,
  })
  const orderInput = (quantity, items, remark) => ({
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    freight_mode: '公司承担客户代付',
    items: items ?? [{ product_id: 1, quantity }],
    remark: remark ?? '聚合保存三层联调',
    logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  })

  // 清理可能的遗留坐标并恢复「所有客户买 10 箱赠 2 箱」种子规则，保证堆叠基线可复现。
  for (const row of await adminApi('/admin/rebate-rules?scope=customer_product')) {
    if (row.customer_id === 1 && row.product_id === 1) {
      assert.equal((await http(mirrorSales, '/api/admin/rebate-rules/' + row.id, undefined, admin, 'DELETE')).status, 204)
    }
  }
  for (const row of await adminApi('/admin/gift-rules?scope=customer')) {
    if (row.customer_id === 1 && row.product_id === 1) {
      assert.equal((await http(mirrorSales, '/api/admin/gift-rules/' + row.id, undefined, admin, 'DELETE')).status, 204)
    }
  }
  const clearRates = async () => {
    const page = await adminApi('/admin/freight?customer_id=1&product_id=1')
    for (const rate of page.rates) {
      assert.equal((await http(mirrorSales, `/api/admin/freight/1/1?expected_revision=${rate.revision}`, undefined, admin, 'DELETE')).status, 204)
    }
  }
  await clearRates()
  await adminApi('/admin/gift-rules', {
    scope: 'all', product_id: 1, enabled: true,
    tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2,
      label: '买 10 箱赠 2 箱', repeat: true }],
  })
  // 原种子也允许任意客户退订，这里确保通用档存在且未拆分。

  let rebateStamp = null
  let giftStamp = null
  try {
    const created = await putPolicy({
      product_id: 1,
      rebates: [{ type_id: 1, op: 'save', expected: null, value: rebateValue(200) }],
      gift: { op: 'save', expected: null, value: giftValue() },
      freights: [{ expected_revision: null, expected_unit_cents: null, unit_cents: 125 }],
    })
    assert.equal(created.status, 200, JSON.stringify(created.body))
    assert.equal(created.body.customer_id, 1)
    assert.equal(created.body.product_id, 1)
    assert.equal(created.body.rebates.length, 1)
    assert.equal(created.body.rebates[0].rule.version, 1)
    assert.equal(created.body.rebates[0].rule.rate_bps, 200)
    assert.equal(created.body.gift.version, 1)
    assert.equal(created.body.gift.tiers[0].split.length, 2)
    assert.equal(created.body.freights[0].unit_cents, 125)
    rebateStamp = stamp(created.body.rebates[0].rule)
    giftStamp = stamp(created.body.gift)

    // 试算：客户拆分档（同品 10 送 2，1 赠送 + 1 促销）与通用档（10 送 2）叠加成 3 行赠品。
    const quote = await api('/quote', orderInput(10))
    const gifts = quote.lines.filter(line => line.gift)
    assert.equal(quote.total_cents, 12345670, JSON.stringify(quote.lines))
    assert.equal(quote.rebate_cents, 246913)
    assert.deepEqual(gifts.map(line => line.quantity), [1, 1, 2], JSON.stringify(gifts))
    assert.deepEqual(gifts.map(line => line.business_type), ['赠送', '促销', undefined])
    assert.deepEqual(gifts.map(line => line.policy), ['聚合买10送2', '聚合买10送2', '买 10 箱赠 2 箱'])
    assert(gifts.every(line => line.price_cents === 0))
    // 运费按每个商品行（含赠品）各自取客户商品运费：125 分 × (10 + 1 + 1 + 2)。
    assert.equal(quote.freight_cents, 1750, JSON.stringify(quote.lines.map(line => [line.quantity, line.freight_cents])))
    assert.equal(quote.total_cents, 12345670)
    assert.equal(quote.freight_mode, '公司承担客户代付')

    const { order } = await api('/orders', { ...orderInput(10), expected: quote })
    const first = await http(mirrorSales, '/api/orders/' + order.id + '/actions', 'approve', staff)
    const linked = first.status === 409
      ? (await api('/orders/' + order.id + '/actions', 'approve')).order
      : first.body.order
    assert.equal(linked?.state, 'approved', JSON.stringify({ status: first.status, body: first.body }))
    const saved = await api('/orders/' + order.id)
    assert.equal(saved.snapshot.rebate_cents, 246913)
    assert.equal(saved.snapshot.freight_cents, 1750)
    assert.deepEqual(saved.snapshot.lines.filter(line => line.gift).map(line => line.business_type),
      ['赠送', '促销', undefined])

    const preview = await api('/orders/' + order.id + '/contract-preview')
    assert.equal(preview.contract.Extras, undefined)
    assert.equal(preview.contract[mockContractFields.rebateAmount], 2469.13)
    assert.equal(preview.contract[mockContractFields.freightAmount], 17.5)
    assert.equal(preview.contract[mockContractFields.freightMode], '公司承担客户代付')
    assert.match(preview.contract[mockContractFields.giftSummary], /搭赠 3 行/)

    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:unifiedpolicy' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail,
      { ord: Number(linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
    assert.equal(detail.Money1, 123456.7)
    assert.equal(detail[mockContractFields.rebateAmount], 2469.13)
    assert.equal(detail[mockContractFields.freightAmount], 17.5)
    assert.equal(detail[mockContractFields.freightMode], '公司承担客户代付')
    const rows = detail.contractlist
    assert.equal(rows.length, 4, JSON.stringify(rows))
    const normal = rows.find(row => row.sysIcusIInheritIdIidI4102 === '正常')
    const giftRows = rows.filter(row => row !== normal)
    assert.ok(normal, JSON.stringify(rows))
    assert.equal(normal.sysIcusIInheritIdIidI4089, '正常返利')
    assert.equal(normal.sysIcusIInheritIdIidI4092, '246.91')
    assert.equal(normal.sysIcusIInheritIdIidI4093, '2469.13')
    assert.equal(normal.sysIcusIInheritIdIidI4090, '1.25')
    assert.equal(normal.sysIcusIInheritIdIidI4091, '12.50')
    assert.deepEqual(giftRows.map(row => row.sysIcusIInheritIdIidI4102).sort(),
      ['促销', '赠送', '赠送'], JSON.stringify(giftRows))
    assert.deepEqual(giftRows.map(row => row.sysIcusIInheritIdIidI4089).sort(),
      ['买 10 箱赠 2 箱', '聚合买10送2', '聚合买10送2'], JSON.stringify(giftRows))
    for (const row of giftRows) {
      assert.equal(Number(row.priceAfterTax), 0, JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4092, '0.00', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4093, '0.00', JSON.stringify(row))
      // 自动搭赠继承来源正常销售行 1.25 元/箱，通用档 2 箱合计 2.50 元。
      assert.equal(row.sysIcusIInheritIdIidI4090, '1.25', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4091,
        Number(row.num1) === 2 ? '2.50' : '1.25', JSON.stringify(row))
      assert.equal(row.sysIcusIInheritIdIidI4088, '公司承担客户代付', JSON.stringify(row))
    }
    // 合同头「运费参考」= 整单运费（17.50），不进入合同金额。
    assert.equal(Math.round(detail.Money1 * 100), quote.total_cents)

    // 明确输入 0：有效零价规则，整单（含赠品）运费归零。
    const zero = await putPolicy({
      product_id: 1, freights: [{ expected_revision: created.body.freights[0].revision, expected_unit_cents: 125, unit_cents: 0 }],
    })
    assert.equal(zero.status, 200, JSON.stringify(zero.body))
    assert.equal(zero.body.freights[0].unit_cents, 0)
    assert.equal((await api('/quote', orderInput(10))).freight_cents, 0)
    const restored = await putPolicy({
      product_id: 1, freights: [{ expected_revision: zero.body.freights[0].revision, expected_unit_cents: 0, unit_cents: 125 }],
    })
    assert.equal(restored.body.freights[0].unit_cents, 125)

    // 行手填运费覆盖来源行费率：正常销售与自动搭赠均按 300 分/件计费。
    const manual = await api('/quote', orderInput(10,
      [{ product_id: 1, quantity: 10, freight_unit_cents: 300 }]))
    assert.equal(manual.lines.find(line => !line.gift).freight_source, 'manual')
    assert.equal(manual.freight_cents, 3000 + 300 * 4, JSON.stringify(manual.lines))

    // 门槛未达仍走通用档：客户档门槛调到 20 后，买 10 只剩通用档 1 行赠品。
    const raised = await putPolicy({
      product_id: 1, gift: { op: 'save', expected: giftStamp, value: giftValue({ buyQuantity: 20 }) },
    })
    assert.equal(raised.status, 200, JSON.stringify(raised.body))
    giftStamp = stamp(raised.body.gift)
    let current = await api('/quote', orderInput(10))
    assert.deepEqual(current.lines.filter(line => line.gift).map(line => line.quantity), [2])
    assert.equal(current.lines.find(line => line.gift).policy, '买 10 箱赠 2 箱')
    const lowered = await putPolicy({
      product_id: 1, gift: { op: 'save', expected: giftStamp, value: giftValue() },
    })
    assert.equal(lowered.status, 200, JSON.stringify(lowered.body))
    giftStamp = stamp(lowered.body.gift)

    // 停用保留原档并退出计算：通用档照常；重新启用后拆分档恢复。
    const disabled = await putPolicy({
      product_id: 1, gift: { op: 'save', expected: giftStamp, value: giftValue({ enabled: false }) },
    })
    assert.equal(disabled.status, 200, JSON.stringify(disabled.body))
    giftStamp = stamp(disabled.body.gift)
    current = await api('/quote', orderInput(10))
    assert.deepEqual(current.lines.filter(line => line.gift).map(line => line.policy), ['买 10 箱赠 2 箱'])
    const reenabled = await putPolicy({
      product_id: 1, gift: { op: 'save', expected: giftStamp, value: giftValue() },
    })
    assert.equal(reenabled.status, 200, JSON.stringify(reenabled.body))
    giftStamp = stamp(reenabled.body.gift)
    current = await api('/quote', orderInput(10))
    assert.equal(current.lines.filter(line => line.gift).length, 3)

    // 不自动搭赠：整组阻断，通用档也不再生效。
    const blocked = await putPolicy({
      product_id: 1, gift: {
        op: 'save', expected: giftStamp, value: giftValue({ noAutoGift: true }),
      },
    })
    assert.equal(blocked.status, 200, JSON.stringify(blocked.body))
    giftStamp = stamp(blocked.body.gift)
    current = await api('/quote', orderInput(10))
    assert.deepEqual(current.lines.filter(line => line.gift), [])
    // 删除客户规则后回到通用档。
    const removed = await putPolicy({
      product_id: 1, gift: { op: 'delete', expected: giftStamp },
    })
    assert.equal(removed.status, 200, JSON.stringify(removed.body))
    assert.equal(removed.body.gift, null)
    current = await api('/quote', orderInput(10))
    assert.deepEqual(current.lines.filter(line => line.gift).map(line => line.policy), ['买 10 箱赠 2 箱'])

    // 选项不在智邦当前可选项内：整批 400 定位 gift，同批返利/运费一条不改。
    //（降级无缓存时拒绝启用由 src/tests.rs 的单连接池用例覆盖。）
    const rejected = await putPolicy({
      product_id: 1,
      rebates: [{ type_id: 1, op: 'save', expected: rebateStamp,
        value: rebateValue(300) }],
      gift: { op: 'save', expected: null, value: {
        no_auto_gift: false, enabled: true, starts_on: null, ends_on: null,
        tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2,
          label: '失效选项拆分', repeat: false,
          split: [{ quantity: 1, business_type: '赠送' },
            { quantity: 1, business_type: '已失效类型' }] }],
      } },
      freights: [{ expected_revision: restored.body.freights[0].revision, expected_unit_cents: 125, unit_cents: 0 }],
    })
    assert.equal(rejected.status, 400, JSON.stringify(rejected.body))
    assert.equal(rejected.body.path, 'gift')
    assert.match(String(rejected.body.error), /已失效类型/)
    const rebates = await adminApi('/admin/rebate-rules?scope=customer_product')
    assert.equal(rebates.length, 1)
    assert.equal(rebates[0].version, 1)
    assert.equal(rebates[0].rate_bps, 200)
    assert.equal(rebates[0].id, rebateStamp.id)
    const freightRows = await adminApi('/admin/freight?customer_id=1&product_id=1')
    assert.equal(freightRows.rates.length, 1)
    assert.equal(freightRows.rates[0].unit_cents, 125)
    current = await api('/quote', orderInput(10))
    assert.equal(current.rebate_cents, 246913)
    assert.deepEqual(current.lines.filter(line => line.gift).map(line => line.policy), ['买 10 箱赠 2 箱'])

    const [catalogProduct] = await api('/products?customer_id=1&product_id=1')
    assert.equal(catalogProduct.id, 1)
    assert.equal(catalogProduct.unit, '箱')
    const previousRebate = rebateStamp
    const fixed = await putPolicy({ product_id: 1,
      rebates: [{ type_id: 1, op: 'save', expected: previousRebate,
        value: { ...rebateValue(0), per_unit_cents: 200 } }] })
    assert.equal(fixed.status, 200, JSON.stringify(fixed.body))
    const fixedRule = fixed.body.rebates[0].rule
    rebateStamp = stamp(fixedRule)
    assert.equal(fixedRule.id, previousRebate.id)
    assert.equal(fixedRule.version, previousRebate.version + 1)
    assert.equal(fixedRule.rate_bps, 0)
    assert.equal(fixedRule.per_unit_cents, 200)
    const fixedRules = await adminApi('/admin/rebate-rules?scope=customer_product&customer_id=1&product_id=1')
    assert.equal(fixedRules.length, 1)
    assert.deepEqual(stamp(fixedRules[0]), rebateStamp)
    assert.equal(fixedRules[0].unit_id, undefined)
    assert.equal(fixedRules[0].rate_bps, 0)
    assert.equal(fixedRules[0].per_unit_cents, 200)

    const sale = { product_id: 1, quantity: 10, business_type: '正常' }
    const invalidUnit = await api('/quote', orderInput(10, [{ ...sale, unit_id: 99 }]))
    assert.deepEqual(invalidUnit.line_errors, [{ index: 0, product_id: 1,
      code: 'main_unit_invalid', message: '销售单位缺失、重名或无效，请核对商品档案' }])
    assert.deepEqual(invalidUnit.lines, [])
    assert.equal(invalidUnit.rebate_cents, 0)

    const validUnit = await api('/quote', orderInput(10, [{ ...sale, unit_id: catalogProduct.unit_id || undefined }]))
    assert.deepEqual(validUnit.line_errors ?? [], [])
    const mirrorSalesLines = validUnit.lines.filter(line => !line.gift)
    const giftLines = validUnit.lines.filter(line => line.gift)
    assert.deepEqual(mirrorSalesLines.map(line => [line.product_id, line.unit, line.unit_id, line.quantity, line.rebate_cents]),
      [[1, '箱', catalogProduct.unit_id || undefined, 10, 2000]])
    assert.deepEqual(giftLines.map(line => [line.unit, line.quantity, line.price_cents, line.rebate_cents ?? 0]),
      [['箱', 2, 0, 0]])
    assert.equal(validUnit.rebate_cents, 2000)
    const combined = await putPolicy({ product_id: 1, freights: [
      { expected_revision: restored.body.freights[0].revision, expected_unit_cents: 125, unit_cents: 150 },
    ] })
    assert.equal(combined.status, 200, JSON.stringify(combined.body))
    assert.deepEqual(combined.body.freights.map(rate => rate.unit_cents), [150])
    const stale = await putPolicy({ product_id: 1, freights: [
      { expected_revision: restored.body.freights[0].revision, expected_unit_cents: 125, unit_cents: 0 },
    ] })
    assert.equal(stale.status, 409)
    assert.equal(stale.body.path, 'freights.0')
    const retained = await adminApi('/admin/freight?customer_id=1&product_id=1')
    assert.deepEqual(retained.rates.map(rate => rate.unit_cents), [150])
    t.diagnostic(`原聚合商品销售单位 ${catalogProduct.unit}，默认单位 ID ${catalogProduct.unit_id ?? '未返回'}，` +
      `销售单位字典 ${JSON.stringify(catalogProduct.units ?? [])}；显式单位 99 返回 ${invalidUnit.line_errors[0].code}` +
      `、${invalidUnit.lines.length} 条明细、返利 ${invalidUnit.rebate_cents} 分；有效单位返利 ${validUnit.rebate_cents} 分。`)
  } finally {
    if (rebateStamp) {
      const removedRebate = await putPolicy({
        product_id: 1, rebates: [{ type_id: 1, op: 'delete', expected: rebateStamp }],
      })
      assert.equal(removedRebate.status, 200, JSON.stringify(removedRebate.body))
    }
    const gifts = await adminApi('/admin/gift-rules?scope=customer')
    for (const row of gifts) {
      if (row.customer_id === 1 && row.product_id === 1) {
        await http(mirrorSales, '/api/admin/gift-rules/' + row.id, undefined, admin, 'DELETE')
      }
    }
    await clearRates()
    // 恢复演示种子规则（同坐标被本用例覆盖过），后续用例依赖「买 10 箱赠 2 箱」。
    await adminApi('/admin/gift-rules', {
      scope: 'all', product_id: 1, enabled: true,
      tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2,
        label: '买 10 箱赠 2 箱', repeat: true }],
    })
  }
})

test('customer product policy remarks stay private and write once from the order snapshot', {
  skip: skipFullRun,
}, async t => {
  const login = async (username, password) => {
    const result = await ok(mirrorSales, '/api/auth/login', { username, password })
    return { Cookie: result.headers['set-cookie'][0].split(';')[0] }
  }
  const admin = await login('mock', 'mock-password')
  const customer = await login('customer', 'mock-sales-customer')
  const call = (path, body, headers = admin, method) => http(mirrorSales, '/api' + path, body, headers, method)
  const api = (path, body, headers = admin) => ok(mirrorSales, '/api' + path, body, headers).then(result => result.body)
  const policyPath = '/admin/customer-policies/1'
  const put = async body => {
    const result = await call(policyPath, body, admin, 'PUT')
    assert.equal(result.status, 200, JSON.stringify(result.body))
    return result.body
  }
  const input = (items, remark = '  模拟原始开单备注  ') => ({
    request_id: randomUUID(), customer_id: 1, items, remark,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    delivery_method: 'pickup',
  })
  const withQuote = async (order, headers = admin) => ({ ...order, expected: await api('/quote', order, headers) })
  const approve = async id => {
    const path = `/orders/${id}/actions`
    let result = await call(path, 'approve')
    if (result.status === 409 && result.body.error.includes('尚未返回')) result = await call(path, 'approve')
    assert.equal(result.status, 200, JSON.stringify(result.body))
    return result.body.order
  }
  const lastAdd = async () => (await ok(mock, '/__test/last-contract-add')).body.body
  const counters = async () => (await ok(mock, '/__test/counters')).body
  const mockLogin = (await ok(mock, paths.login, { datas: [
    { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
    { id: 'serialnum', val: 'txt:policyremarks' },
  ] })).body.header.session
  const assertWrittenRemark = async (order, expected) => {
    const sent = await lastAdd()
    assert.equal(sent.HTId, order.number)
    assert.equal(sent.Remark, expected)
    const detail = (await ok(mock, paths.contractDetail,
      { ord: Number(order.zhibang_id) }, detailAuthHeader(mockLogin))).body.Data
    assert.equal(detail.Intro2, expected)
    return { detail, sent }
  }

  const saleOne = { product_id: 1, quantity: 10, note: '模拟明细原备注' }
  const saleTwo = { product_id: 2, quantity: 2 }
  const legacy = input([saleOne])
  const legacyOrder = (await api('/orders', await withQuote(legacy))).order
  assert.deepEqual(await api(policyPath), [])
  assert.equal((await call(policyPath, undefined, customer)).status, 403)
  assert.equal((await call(policyPath, { product_id: 1,
    remark: { expected_version: null, text: '模拟越权' } }, customer, 'PUT')).status, 403)
  const firstNote = '模拟商品一搭赠备注'
  const secondNote = '模拟商品二返利备注'
  const gift = await put({
    product_id: 1,
    remark: { expected_version: null, text: firstNote },
    freights: [{ expected_revision: null, expected_unit_cents: null, unit_cents: 25 }],
    gift: { op: 'save', expected: null, value: {
      no_auto_gift: false, enabled: true, tiers: [
        { buy_quantity: 20, gift_product_id: 2, gift_quantity: 2, label: '模拟客户满20赠2' },
      ],
    } },
  })
  const rebate = await put({
    product_id: 2,
    remark: { expected_version: null, text: secondNote },
    rebates: [{ type_id: 1, op: 'save', expected: null,
      value: { rate_bps: 0, per_unit_cents: 100, enabled: true } }],
  })
  t.after(async () => {
    for (const row of await api(policyPath)) {
      await put({ product_id: row.product_id, remark: { expected_version: row.version, text: null } })
    }
    assert.equal((await call('/admin/gift-rules/' + gift.gift.id, undefined, admin, 'DELETE')).status, 204)
    assert.equal((await call('/admin/rebate-rules/' + rebate.rebates[0].rule.id, undefined, admin, 'DELETE')).status, 204)
    assert.equal((await call(`/admin/freight/1/1?expected_revision=${gift.freights[0].revision}`, undefined, admin, 'DELETE')).status, 204)
  })
  assert.deepEqual(await api(policyPath + '?product_id=2'), [rebate.remark])
  const beforeLegacy = (await counters()).addCount
  await assertWrittenRemark(await approve(legacyOrder.id), legacy.remark)
  assert.equal((await counters()).addCount, beforeLegacy + 1)

  const negative = input([saleOne, { ...saleTwo, business_type: '赠送' }])
  const negativePayload = await withQuote(negative)
  assert(negativePayload.expected.freight_cents > 0)
  assert(negativePayload.expected.rebate_cents > 0)
  assert(negativePayload.expected.lines.some(row => row.rule_source === 'product_default'))
  assert(negativePayload.expected.lines.some(row => row.rule_source === 'manual'))
  const negativeOrder = (await api('/sales-contracts', negativePayload)).order
  await assertWrittenRemark(negativeOrder, negative.remark)

  const positive = input([saleOne, saleTwo, { ...saleOne, quantity: 20 }, saleTwo])
  const payload = await withQuote(positive)
  const fake = { ...payload, expected: { ...payload.expected, contract_remark: '客户端伪造备注' } }
  assert.equal((await call('/orders', fake)).status, 409)
  const created = await api('/orders', payload)
  assert.equal(created.order.remark, positive.remark)
  const privateOrder = await api(`/orders/${created.order.id}`, undefined, customer)
  assert.equal(privateOrder.order.remark, positive.remark)
  assert(!JSON.stringify(privateOrder).includes(firstNote))
  assert(!JSON.stringify(privateOrder).includes(secondNote))
  const customerQuote = await api('/quote', positive, customer)
  assert(!JSON.stringify(customerQuote).includes(firstNote))
  assert(!JSON.stringify(customerQuote).includes(secondNote))
  assert.equal((await call(`/orders/${created.order.id}/contract-preview`, undefined, customer)).status, 403)

  const revisedNote = '模拟更新的商品二备注'
  const update = await put({ product_id: 2, remark: { expected_version: rebate.remark.version, text: revisedNote } })
  const expected = [positive.remark, firstNote, secondNote].join('\n')
  const beforeAdd = (await counters()).addCount
  const linked = await approve(created.order.id)
  assert.equal((await lastAdd()).Remark, expected)
  const cleared = await put({ product_id: 1, remark: { expected_version: gift.remark.version, text: null } })
  assert.equal(cleared.remark, null)
  assert.equal((await approve(created.order.id)).zhibang_id, linked.zhibang_id)
  assert.equal((await counters()).addCount, beforeAdd + 1)
  const { detail, sent } = await assertWrittenRemark(linked, expected)
  assert.equal(Math.round(detail.Money1 * 100), payload.expected.total_cents)
  const sentLines = JSON.parse(sent.contractList)
  assert.equal(sentLines[0].Intro, saleOne.note)
  assert(sentLines.some(row => row.Intro === '搭赠｜模拟客户满20赠2'))
  assert(sentLines.every(row => !row.Intro.includes(firstNote) && !row.Intro.includes(secondNote)))
  assert.equal((await api(`/orders/${linked.id}/contract-preview`)).contract.Remark, expected)
  assert.equal((await api(`/orders/${linked.id}/contract-submit`, {})).order.zhibang_id, linked.zhibang_id)
  assert.equal((await counters()).addCount, beforeAdd + 1)

  const returnedOrder = (await api('/orders', await withQuote(input([saleTwo])))).order
  const returned = (await api(`/orders/${returnedOrder.id}/actions`, 'return')).order
  const newestNote = '模拟退回后新备注'
  await put({ product_id: 2, remark: { expected_version: update.remark.version, text: newestNote } })
  const resubmit = await withQuote(input([saleTwo], ''))
  const revised = await api(`/orders/${returned.id}/resubmit`, { return_revision: returned.return_revision, input: resubmit })
  assert.equal(revised.order.remark, '')
  await assertWrittenRemark(await approve(returned.id), newestNote)

  const max = '录'.repeat(200 - newestNote.length - 1)
  const edge = input([saleTwo], max)
  const edgePayload = await withQuote(edge)
  const direct = (await api('/sales-contracts', edgePayload)).order
  await assertWrittenRemark(direct, `${max}\n${newestNote}`)
  const countAtLimit = (await counters()).addCount
  const over = input([saleTwo], max + '长')
  for (const headers of [admin, customer]) {
    const invalidQuote = await call('/quote', over, headers)
    assert.equal(invalidQuote.status, 400, JSON.stringify(invalidQuote.body))
    assert.match(invalidQuote.body.error, /200.*缩短开单备注/)
    assert(!JSON.stringify(invalidQuote.body).includes(newestNote))
  }
  const partial = await api('/quote', { ...over, items: [saleTwo, { ...saleTwo, quantity: 1 }] })
  assert.equal(partial.line_errors[0].code, 'quantity_rule')
  assert.equal(partial.lines.length, 1)
  const rejected = await call('/sales-contracts', { ...over, expected: edgePayload.expected })
  assert.equal(rejected.status, 400, JSON.stringify(rejected.body))
  assert.match(rejected.body.error, /200/)
  assert.equal((await counters()).addCount, countAtLimit)
  assert.equal((await call(`/orders/${over.request_id}`)).status, 404)
})

for (const [mapping, base] of [['legacy', sales], ['explicit', headerTypeSales]]) {
  test('discount detail through Bridge with ' + mapping + ' mapping', { skip: skipFullRun }, async () => {
    const login = await ok(base, '/api/auth/login', { username: 'mock', password: 'mock-password' })
    const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
    const api = (path, data) => ok(base, '/api' + path, data, browser).then(result => result.body)
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:discount' },
    ] })).body.header.session
    const rule = { rebate_bps: 0, gift: null, enabled: true }
    try {
      await api('/admin/rules/1/2', { ...rule, rebate_per_unit_cents: 500 })
      await api('/admin/rules/1/3', rule)
      const results = []
      for (const discount of [0, 20800]) {
        const input = {
          request_id: randomUUID(), customer_id: 1,
          header: { invoice_type: '模拟票据', invoice_tax_rate: 13, discount_mode: 'amount', discount_value: discount },
          items: [
            { product_id: 2, quantity: 100 },
            { product_id: 1, quantity: 1, business_type: '赠送' },
            { product_id: 1, quantity: 2, business_type: '赠送' },
            { product_id: 3, quantity: 100 },
          ],
          manual_terms: { reason: '模拟优惠后金额', gifts: [], prices: [
            { product_id: 2, price_cents: 5300 }, { product_id: 3, price_cents: 15500 },
          ] },
        }
        const quote = await api('/quote', input)
        assert.equal(quote.rebate_cents, 50000)
        assert.equal(quote.total_cents, 2080000 - discount)
        const { order } = await api('/orders', { ...input, expected: quote })
        const path = '/orders/' + order.id + '/actions'
        const first = await http(base, '/api' + path, 'approve', browser)
        const linked = first.status === 409 ? (await api(path, 'approve')).order : first.body.order
        assert.ok(linked?.zhibang_id, JSON.stringify(first.body))
        const detail = (await ok(mock, paths.contractDetail,
          { ord: Number(linked.zhibang_id) }, detailAuthHeader(auth))).body.Data
        assert.equal(Number(detail[mockContractFields.rebateAmount]), 500)
        const saved = (await ok(mock, '/__test/last-detail-save')).body.rows
        const byId = new Map(saved.map(row => [String(row.id), row]))
        const receipts = [discount ? '4747.00' : '4800.00', '0.00', '0.00', discount ? '15345.00' : '15500.00']
        assert.deepEqual(detail.contractlist.map(row => row.sysIcusIInheritIdIidI4103), receipts)
        assert.deepEqual(detail.contractlist.map(row => byId.get(String(row.Id)).sysIcusIInheritIdIidI4103), receipts)
        assert.deepEqual(quote.lines.map(line => line.contract_detail.receipt_amount_cents),
          receipts.map(text => Number(text.replace('.', ''))))
        const pair = row => [row.sysIcusIInheritIdIidI4955, row.sysIcusIInheritIdIidI4962]
        const expected = [
          discount ? ['52.470000', '5247.00'] : ['53.000000', '5300.00'],
          ['0.000000', '0.00'], ['0.000000', '0.00'],
          discount ? ['153.450000', '15345.00'] : ['155.000000', '15500.00'],
        ]
        results.push({
          discount, expected, saved: detail.contractlist.map(row => pair(byId.get(String(row.Id)))),
          read: detail.contractlist.map(pair),
        })
      }
      assert.deepEqual(results.map(({ saved, read }) => [saved, read]), results.map(({ expected }) => [expected, expected]))
    } finally {
      for (const id of [2, 3]) await http(base, '/api/admin/rules/1/' + id, undefined, browser, 'DELETE')
    }
  })
}

test('discount detail rejects skipped, missing, overwritten and blank zero fields without resending', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const db = new DatabaseSync(join(dirname(log), 'sales.sqlite'), { readOnly: true })
  try {
    for (const remark of ['MOCK-EXISTING-4103', 'MOCK-ZERO-4103', 'MOCK-RESET-4103', 'MOCK-DROP-4962', 'MOCK-SKIP-4955', 'MOCK-RESET-4962', 'MOCK-BLANK-GIFT-4955']) {
      const input = {
        request_id: randomUUID(), customer_id: 1, remark,
        header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
        items: [{ product_id: 1, quantity: 3 }, { product_id: 2, quantity: 2, business_type: '赠送' }],
      }
      const expected = await api('/quote', input)
      const { order } = await api('/orders', { ...input, expected })
      const before = (await ok(mock, '/__test/counters')).body
      for (let attempt = 0; attempt < 2; attempt++) {
        const response = await http(sales, '/api/orders/' + order.id + '/actions', 'approve', browser)
        assert.notEqual(response.status, 200, remark)
        assert.ok(response.body.error, remark)
      }
      const after = (await ok(mock, '/__test/counters')).body
      assert.equal(after.addCount - before.addCount, 1, remark)
      assert.equal(after.detailFieldsWriteCount - before.detailFieldsWriteCount, ['MOCK-DROP-4962', 'MOCK-EXISTING-4103', 'MOCK-ZERO-4103'].includes(remark) ? 0 : 1, remark)
      assert.equal(db.prepare('SELECT COUNT(*) AS n FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL').get(order.id).n, 0)
      if (remark === 'MOCK-SKIP-4955') {
        const claim = db.prepare('SELECT conflict_reason FROM contract_claims WHERE order_id=?').get(order.id)
        assert.equal(claim.conflict_reason, 'write_skipped')
      }
    }
  } finally {
    db.close()
  }
})
