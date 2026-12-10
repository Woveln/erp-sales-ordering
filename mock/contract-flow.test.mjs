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

const repo = fileURLToPath(new URL('..', import.meta.url))
const stackScript = join(repo, 'mock/e2e-stack.mjs')

// 三层端到端：开单服务 → 本地临时 zhibang-bridge → mock/zhibang.mjs。
// 显式设置 MOCK_TEST_* 时直接使用；否则尝试自己拉起一套临时环境，拉不起来就明确跳过。
// 设置 MOCK_TEST_REQUIRE_BRIDGE=1 时改为强制模式：环境起不来直接失败并打印排查提示（不跳过），
// 供 scripts/ci.sh 在本地强制跑通三层 e2e 使用。
const requireBridge = process.env.MOCK_TEST_REQUIRE_BRIDGE === '1'
const bridgeBin = process.env.MOCK_TEST_BRIDGE_BIN ||
  join(repo, '..', 'zhibang-bridge', 'target', 'debug', process.platform === 'win32' ? 'zhibang-bridge.exe' : 'zhibang-bridge')

function bridgeRequiredError(reason) {
  return new Error(
    '\n[contract-flow] MOCK_TEST_REQUIRE_BRIDGE=1：三层端到端测试必须真正运行，临时环境未就绪即失败（不再跳过）。\n' +
    reason.trim() + '\n' +
    '排查提示：先在 ../zhibang-bridge 仓库执行 cargo build --locked 构建 Bridge（默认期望二进制：' + bridgeBin + '，' +
    '也可用 MOCK_TEST_BRIDGE_BIN 指向已有构建产物）；再在开单仓库根目录 cargo build 构建开单服务；' +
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
  budgetedSales: process.env.MOCK_TEST_BUDGETED_SALES_URL,
  coldBridge: process.env.MOCK_TEST_COLD_BRIDGE_URL,
}
let stackSkip = ''
if (!env.sales) {
  const dataDir = mkdtempSync(join(tmpdir(), 'sales-e2e-'))
  const started = spawnSync(process.execPath, [stackScript, 'start', '--data-dir', dataDir, '--drop-first-contract-response'], {
    cwd: repo, encoding: 'utf8',
  })
  if (started.status === 0) {
    const manifest = JSON.parse(started.stdout.trim().split('\n').at(-1))
    stackDir = manifest.data_dir
    Object.assign(env, {
      sales: manifest.sales, mock: manifest.mock, log: manifest.log,
      bridge: manifest.bridge, mirror: manifest.mirror,
      headerTypeSales: manifest.header_type_sales, coldBridge: manifest.cold_bridge,
      budgetedSales: manifest.budgeted_sales,
    })
  } else {
    stackSkip = (started.stderr || started.stdout || '未知错误').trim()
    if (requireBridge) throw bridgeRequiredError(stackSkip)
    console.warn('\n[contract-flow] 跳过三层端到端测试：无法自动拉起临时环境。\n' + stackSkip +
      '\n提示：先在 ../zhibang-bridge 执行 cargo build --locked 构建 Bridge（或设置 MOCK_TEST_BRIDGE_BIN 指向已有二进制），' +
      '再在开单仓库根目录 cargo build；也可以自行运行 mock/e2e-stack.mjs start 后设置 MOCK_TEST_* 环境变量。\n')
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
// 小标记预算实例：detail_intro_marker_max_utf8_bytes=128 的独立 sales 实例，
// 用于「备注加标记超预算 → add 前 400」的能力负例；共享实例 2048 字节作对照。
const budgetedSales = env.budgetedSales
const skipCatalogRun = sales && mock && log
  ? false : (stackSkip ? '临时三层环境未就绪：' + stackSkip : '未设置 MOCK_TEST_* 环境变量')
const skipFullRun = sales && mock && log && bridge && mirrorSales && headerTypeSales && budgetedSales
  ? false : (stackSkip ? '临时三层环境未就绪：' + stackSkip : '未设置 MOCK_TEST_* 环境变量')
// 强制模式不允许任何一层缺失：缺环境变量同样直接失败，而不是悄悄跳过。
if (requireBridge && skipFullRun) throw bridgeRequiredError(skipFullRun)

function http(base, path, data, headers = {}, method = data === undefined ? 'GET' : 'POST') {
  const url = new URL(path, base)
  assert.equal(url.hostname, '127.0.0.1', 'Test must use loopback mock services')
  const body = data === undefined ? null : Buffer.from(JSON.stringify(data))
  return new Promise((resolve, reject) => {
    const req = request(url, {
      method, timeout: 45000,
      headers: { ...headers, ...(body && { 'Content-Type': 'application/json', 'Content-Length': body.length }) },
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
    const input = { request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 }, items: [{ product_id: 1, quantity }],
      remark: '写入联调 "报价" \\ 核对',
      logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
    const quote = await api('/quote', input)
    assert.equal(quote.total_cents, 9200 * quantity)
    assert.equal(quote.rebate_cents, 184 * quantity)
    assert.equal(quote.lines[1]?.quantity, quantity === 10 ? 2 : undefined)
    const { order } = await api('/orders', { ...input, expected: quote })
    const root = '/orders/' + order.id
    assert.equal((await http(sales, '/api' + root + '/contract-submit', {}, browser)).status, 409)
    return { root, id: order.id, number: order.number, input }
  }

  const first = await createOrder(10)
  const firstSubmission = await http(sales, '/api' + first.root + '/actions', 'approve', browser)
  assert.equal(firstSubmission.status, 409, JSON.stringify(firstSubmission.body))
  const uncertain = await api(first.root)
  assert.equal(uncertain.order.state, 'pending')
  assert.equal(uncertain.order.contract_submitted, true)
  assert.equal(uncertain.events.some(event => event.action === 'approved'), false)
  assert.equal((await http(sales, '/api' + first.root + '/actions', 'return', browser)).status, 409)
  assert.equal((await http(sales, '/api' + first.root + '/actions', 'cancel', browser)).status, 409)
  assert.equal((await http(sales, '/api' + first.root, undefined, browser, 'DELETE')).status, 409)
  const submitPath = first.root + '/contract-submit'
  const linked = (await api(first.root + '/actions', 'approve')).order
  assert.equal(linked.state, 'approved')
  assert.equal(linked.zhibang_number, first.number)
  assert.ok(linked.zhibang_id)
  assert.equal((await http(sales, '/api' + first.root, undefined, browser, 'DELETE')).status, 409)
  assert.equal((await api(submitPath, {})).order.zhibang_id, linked.zhibang_id)
  assert.equal((await api(first.root + '/actions', 'approve')).order.zhibang_id, linked.zhibang_id)
  assert.equal((await api(first.root)).events.filter(event => event.action === 'approved').length, 1)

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
  assert.equal(fullDetail.contractlist[0].AssistNum, 20)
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
  assert.equal((await ok(mock, paths.contractAdd, contract, tokenHeader)).body.Code, 200)
  assert.equal((await http(sales, '/api' + wrong.root + '/actions', 'approve', browser)).status, 409)
  assert.equal((await api(wrong.root)).order.state, 'pending')
  assert.equal((await api(wrong.root)).order.zhibang_number, null)

  const added = readFileSync(log, 'utf8').split(/\r?\n/)
    .filter(line => line.startsWith('{')).map(line => JSON.parse(line))
    .filter(record => record.path === paths.contractAdd)
  for (const number of [first.number, second.number, wrong.number]) {
    assert.equal(added.filter(record => record.request.number === number).length, 1)
  }
  const audit = readFileSync(join(dirname(log), 'sales-error.log'), 'utf8')
    .split(/\r?\n/).filter(line => line.startsWith('{')).map(line => JSON.parse(line))
  assert(audit.some(row => row.event === 'order.result' && row.data.operation === 'create' &&
    row.data.order_id === first.id && row.data.order_number === first.number))
  assert(audit.some(row => row.event === 'zhibang.response' && row.data.order_id === first.id &&
    row.data.endpoint === paths.contractDetail && row.data.http_status === 200 && row.data.erp_code === 200))
  assert(audit.some(row => row.event === 'contract.progress' && row.data.order_id === wrong.id &&
    row.data.stage === 'verify' && row.data.outcome === 'mismatch'))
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
  await get(reviewer, root + '/actions', 'approve')
  const reviewed = await get(admin, root)
  assert.equal(reviewed.order.source, 'customer')
  assert.equal(reviewed.order.created_by, 'customer')
  assert.equal(reviewed.events[0].actor, 'mock')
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
  skip: skipCatalogRun,
}, async () => {
  const session = async (username, password) => {
    const login = await ok(sales, '/api/auth/login', { username, password })
    return { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  }
  const [staff, customer] = await Promise.all([
    session('mock', 'mock-password'), session('customer', 'mock-sales-customer'),
  ])
  const api = (path, data) => ok(sales, '/api' + path, data, staff).then(result => result.body)
  const writeRate = (product, unit_cents) =>
    http(sales, `/api/admin/freight/1/${product}`, { unit_cents }, staff, 'PUT')
  const removeRate = product => http(sales, `/api/admin/freight/1/${product}`, undefined, staff, 'DELETE')
  const input = {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    freight_mode: '公司承担客户代付',
    items: [{ product_id: 1, quantity: 10 }, { product_id: 3, quantity: 2 }],
  }
  const giftRule = '/admin/rules/1/1'
  assert.equal((await http(sales, '/api/admin/freight', undefined, customer)).status, 403)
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
    // 125×10（正品）+101×2（正品）+500（客户档搭赠 1 件）+250（通用档搭赠 2 件）。
    assert.equal(quote.freight_cents, 2202)
    assert.equal(quote.freight_mode, '公司承担客户代付')
    assert.equal(quote.total_cents, originalQuote.total_cents)
    assert.equal(quote.rebate_cents, originalQuote.rebate_cents)
    assert(quote.lines.some(line => line.gift && line.product_id === 2))
    assert.equal(quote.lines.find(line => line.gift).freight_cents, 500)
    const other = await api('/quote', { ...input, customer_id: 2 })
    assert.equal(other.freight_cents, 0)

    const { order } = await api('/orders', { ...input, expected: quote })
    // 合同金额只含商品应收，运费不进入订单总额。
    assert.equal(order.total_cents, quote.total_cents)
    assert.equal((await writeRate(1, 999)).status, 200)
    const { order: linked } = await api(`/orders/${order.id}/actions`, 'approve')
    const preview = await api(`/orders/${order.id}/contract-preview`)
    assert.equal(preview.contract.Extras, undefined)
    assert.equal(preview.contract[mockContractFields.freightAmount], 22.02)
    assert.equal(preview.contract[mockContractFields.freightMode], '公司承担客户代付')
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:freight' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail, { ord: Number(linked.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
    assert.equal(detail.Extras, undefined)
    assert.equal(detail[mockContractFields.freightAmount], 22.02)
    assert.equal(detail[mockContractFields.freightMode], '公司承担客户代付')
    assert.equal(Math.round(detail.Money1 * 100), quote.total_cents)
  } finally {
    for (const product of [1, 2, 3]) assert.equal((await removeRate(product)).status, 204)
    assert.equal((await http(sales, '/api' + giftRule, undefined, staff, 'DELETE')).status, 204)
  }
  assert.equal((await api('/quote', input)).freight_cents, 0)
})

// 手填明细运费：提交后留档，管理员清单带名称，可按需采纳为正式规则。
test('manual line freight is recorded on submission and can be adopted as a rule', {
  skip: skipCatalogRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const staff = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, staff).then(result => result.body)
  const input = {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 2, freight_unit_cents: 300 }],
  }
  // 手填运费非法只影响这一行：试算降级为 200 + line_errors。
  const invalid = await http(sales, '/api/quote', {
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
  assert.equal((await http(sales, '/api/admin/freight/manual/999999/adopt', {}, staff)).status, 404)
  const adopted = await api(`/admin/freight/manual/${entry.id}/adopt`, {})
  assert.equal(adopted.unit_cents, 300)
  assert.equal((await api('/admin/freight?customer_id=1&product_id=1')).rates[0].unit_cents, 300)
  assert.equal((await http(sales, '/api/admin/freight/1/1', undefined, staff, 'DELETE')).status, 204)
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
  assert.equal(negative.linked.state, 'approved')
})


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
    'sysIcusIInheritIdIidI4023',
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
  assert.equal(restoredLegacyGift.freight_cents, 0)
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


// 0 元「样品」不是赠品：quote/create/合同 4102、赠品查询、复制/草稿/退回重提均保持。
test('zero price sample stays non-gift through contract copy draft and resubmit', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const base = {
    customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    remark: '0 元样品联调', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点',
  }
  const input = {
    ...base, request_id: randomUUID(),
    items: [{ product_id: 1, quantity: 2, business_type: '样品', row_key: 'sample-row' }],
    manual_terms: { reason: '0 元样品', prices: [{ product_id: 1, price_cents: 0 }], gifts: [] },
  }
  const quote = await api('/quote', input)
  assert.equal(quote.total_cents, 0)
  const sample = quote.lines.find(line => line.row_key === 'sample-row')
  assert.equal(sample.gift, false)
  assert.equal(sample.business_type, '样品')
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
  assert.equal(row.sysIcusIInheritIdIidI4102, '样品')
  assert.equal(Number(row.priceAfterTax), 0)

  for (const origin of ['manual', 'automatic']) {
    const gifts = await api(`/gifts?gift_origin=${origin}&order=${linked.number}`)
    assert.deepEqual(gifts, [], `${origin}: ${JSON.stringify(gifts)}`)
  }

  const saved = await api(`/orders/${order.id}`)
  assert.equal(saved.snapshot.lines[0].gift, false)
  assert.equal(saved.snapshot.lines[0].business_type, '样品')
  assert.deepEqual(saved.snapshot.manual_terms.prices, [{ product_id: 1, price_cents: 0 }])

  // 复制：恢复映射保留样品行 0 元语义。
  const restored = restoredOrderInput(saved.snapshot, base)
  const restoredQuote = await api('/quote', restored)
  const restoredSample = restoredQuote.lines.find(line => line.business_type === '样品')
  assert.equal(restoredSample.gift, false)
  assert.equal(restoredSample.price_cents, 0)
  const copied = await api('/orders', { ...restored, expected: restoredQuote })
  const copiedDetail = await api(`/orders/${copied.order.id}`)
  assert.equal(copiedDetail.snapshot.lines[0].gift, false)
  assert.equal(copiedDetail.snapshot.lines[0].business_type, '样品')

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
  assert.equal(draft.items[0].business_type, '样品')
  assert.ok(!draft.items[0].legacy_gift)

  // 退回重提：仍是 0 元样品，不进赠品分类。用复制出的 pending 单走退回流程。
  await api(`/orders/${copied.order.id}/actions`, 'return')
  const returned = (await api(`/orders/${copied.order.id}`)).order
  const resubmitted = await api(`/orders/${copied.order.id}/resubmit`, {
    return_revision: returned.return_revision,
    input: { ...restored, request_id: randomUUID(), expected: restoredQuote },
  })
  assert.equal(resubmitted.snapshot.lines[0].gift, false)
  assert.equal(resubmitted.snapshot.lines[0].business_type, '样品')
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
  const input = { request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 3, unit_id: 6 }],
    remark: '多单位开单', logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' }
  const quote = await api('/quote', input)
  const line = quote.lines.find(item => !item.gift)
  assert.equal(line.price_cents, 15000)
  assert.equal(line.price_source, 'scheme')
  assert.equal(line.unit, '件')
  assert.equal(line.unit_id, 6)
  assert.equal(quote.total_cents, 45000)

  const { order } = await api('/orders', { ...input, expected: quote })
  const detail = await api('/orders/' + order.id)
  const savedLine = detail.snapshot.lines.find(item => !item.gift)
  assert.equal(savedLine.unit_id, 6)
  assert.equal(savedLine.unit, '件')

  // 选错单位（价格缺失）只降级该行：试算返回 200 + line_errors，但提交仍整体拒绝，不产生订单。
  const badItems = [{ product_id: 2, quantity: 1, unit_id: 999 }]
  const badQuote = await http(mirrorSales, '/api/quote', { ...input, request_id: randomUUID(),
    items: badItems }, browser)
  assert.equal(badQuote.status, 200)
  assert.equal(badQuote.body.line_errors[0].code, 'unit_unknown')
  const badSubmit = await http(mirrorSales, '/api/orders', { ...input, request_id: randomUUID(),
    items: badItems }, browser)
  assert.equal(badSubmit.status, 400)
  assert.equal(badSubmit.body.line_errors[0].code, 'unit_unknown')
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

// 一条 10 送 2 的档位可把赠品拆成两行：1 件「赠送」+ 1 件「促销」，
// 每行 4102 写自己的业务类型，4089 写自己的名称，整单金额只算正常行。
test('a 10-for-2 gift tier splits into gift and promotion lines with their own 4089 names', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  let rule = null
  try {
    rule = await api('/admin/gift-rules', {
      scope: 'all', product_id: 1, enabled: true,
      tiers: [{
        buy_quantity: 10, gift_product_id: 2, gift_quantity: 2, label: '买十赠二',
        split: [
          { quantity: 1, business_type: '赠送', label: '名A' },
          { quantity: 1, business_type: '促销', label: '名B' },
        ],
      }],
    })
    assert.equal(rule.tiers[0].split.length, 2, JSON.stringify(rule))
    assert.equal(rule.tiers[0].split[0].business_type, '赠送')
    assert.equal(rule.tiers[0].split[1].business_type, '促销')

    const input = {
      request_id: randomUUID(),
      customer_id: 1,
      header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
      items: [{ product_id: 1, quantity: 10, business_type: '正常', row_key: 'split-sale' }],
      remark: '10送2拆分赠送+促销验收',
    }
    const quote = await api('/quote', input)
    assert.equal((quote.line_errors ?? []).length, 0, JSON.stringify(quote.line_errors))
    assert.equal(quote.total_cents, 92000, JSON.stringify(quote.lines))
    const gifts = quote.lines.filter(line => line.line_origin === 'rule_gift')
    assert.equal(gifts.length, 2, JSON.stringify(quote.lines))
    assert.deepEqual(gifts.map(line => [line.product_id, line.quantity, line.business_type,
      line.policy, line.discount_policy, line.price_cents]), [
      [2, 1, '赠送', '名A', '名A', 0],
      [2, 1, '促销', '名B', '名B', 0],
    ])
    assert.equal(new Set(gifts.map(line => line.row_key)).size, 2, JSON.stringify(gifts))

    const { order } = await api('/orders', { ...input, expected: quote })
    const saved = await api(`/orders/${order.id}`)
    const savedGifts = saved.snapshot.lines.filter(line => line.line_origin === 'rule_gift')
    assert.equal(savedGifts.length, 2, JSON.stringify(saved.snapshot.lines))
    assert.deepEqual(savedGifts.map(line => [line.quantity, line.business_type, line.policy,
      line.price_cents]), [[1, '赠送', '名A', 0], [1, '促销', '名B', 0]])
    assert.equal(saved.snapshot.total_cents, 92000)

    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    const approved = first.status === 409
      ? { order: (await api(`/orders/${order.id}/actions`, 'approve')).order }
      : first.body
    assert.equal(approved.order.state, 'approved')

    // contract/add 不带 4089；两行的 4102 由 contract/add 先写入。
    const recorded = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    const sent = typeof recorded.contractList === 'string'
      ? JSON.parse(recorded.contractList) : recorded.contractList
    assert.equal(sent.length, 3, JSON.stringify(sent))
    assert.deepEqual(sent.map(row => row.sysIcusIInheritIdIidI4102), ['正常', '赠送', '促销'])
    for (const row of sent) {
      assert(!Object.hasOwn(row, 'sysIcusIInheritIdIidI4089'), JSON.stringify(row))
    }

    // Bridge 补写按原始明细 Id 配对：先用补写计划的 Id 找到详情行，
    // 再核对该行自己的 Intro/4089，不能按刚补写的 4102 反查（否则写错行也能过）。
    const planned = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
    assert.equal(planned.length, 3, JSON.stringify(planned))
    const giftPlan = planned.find(row => row.sysIcusIInheritIdIidI4102 === '赠送')
    const promoPlan = planned.find(row => row.sysIcusIInheritIdIidI4102 === '促销')
    assert(giftPlan && promoPlan, JSON.stringify(planned))
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:giftsplit' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail,
      { ord: Number(approved.order.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
    const rows = detail.contractlist
    assert.equal(rows.length, 3, JSON.stringify(rows))
    const giftRow = rows.find(row => String(row.Id) === String(giftPlan.id))
    const promoRow = rows.find(row => String(row.Id) === String(promoPlan.id))
    assert(giftRow && promoRow, JSON.stringify(rows))
    assert.match(giftRow.Intro, /名A/)
    assert.equal(Number(giftRow.num1), 1)
    assert.equal(giftRow.sysIcusIInheritIdIidI4102, '赠送')
    assert.equal(giftRow.sysIcusIInheritIdIidI4089, '名A')
    assert.match(promoRow.Intro, /名B/)
    assert.equal(Number(promoRow.num1), 1)
    assert.equal(promoRow.sysIcusIInheritIdIidI4102, '促销')
    assert.equal(promoRow.sysIcusIInheritIdIidI4089, '名B')
    assert.equal(Number(giftRow.priceAfterTax), 0)
    assert.equal(Number(promoRow.priceAfterTax), 0)
  } finally {
    if (rule?.id) await http(sales, `/api/admin/gift-rules/${rule.id}`, undefined, browser, 'DELETE')
  }
})

// 空名称 + 换序：两条赠品只有 4102 不同，靠首次提交冻结的备注标记配对。
test('empty gift labels get frozen line markers and survive reversed detail order', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  let rule = null
  try {
    rule = await api('/admin/gift-rules', {
      scope: 'all', product_id: 1, enabled: true,
      tiers: [{
        buy_quantity: 10, gift_product_id: 2, gift_quantity: 2, label: '同标签拆分',
        split: [
          { quantity: 1, business_type: '赠送' },
          { quantity: 1, business_type: '促销' },
        ],
      }],
    })
    await ok(mock, '/__test/reverse-detail-rows?on=1', undefined)
    const input = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
      items: [{ product_id: 1, quantity: 10, business_type: '正常', row_key: 'marker-sale' }],
      remark: '空名称拆分标记验收',
    }
    const quote = await api('/quote', input)
    assert.equal((quote.line_errors ?? []).length, 0, JSON.stringify(quote.line_errors))
    const { order } = await api('/orders', { ...input, expected: quote })
    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    const approved = first.status === 409
      ? await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser).then(result => result.body)
      : first.body
    assert.equal(approved.order.state, 'approved')
    const recorded = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    const sent = typeof recorded.contractList === 'string'
      ? JSON.parse(recorded.contractList) : recorded.contractList
    const giftIntros = sent.filter(row => row.sysIcusIInheritIdIidI4102 !== '正常')
      .map(row => row.Intro)
    assert.equal(giftIntros.length, 2, JSON.stringify(sent))
    assert.notEqual(giftIntros[0], giftIntros[1], JSON.stringify(giftIntros))
    assert.match(giftIntros[0], /〔开单行 00[23]〕/)
    assert.match(giftIntros[1], /〔开单行 00[23]〕/)
    const planned = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
    const planGift = planned.find(row => row.sysIcusIInheritIdIidI4102 === '赠送')
    const planPromo = planned.find(row => row.sysIcusIInheritIdIidI4102 === '促销')
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:markers' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail,
      { ord: Number(approved.order.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
    const giftRow = detail.contractlist.find(row => String(row.Id) === String(planGift.id))
    const promoRow = detail.contractlist.find(row => String(row.Id) === String(planPromo.id))
    assert(giftRow && promoRow, JSON.stringify(detail.contractlist))
    assert.match(giftRow.Intro, /〔开单行 00[23]〕/)
    assert.match(promoRow.Intro, /〔开单行 00[23]〕/)
    assert.equal(giftRow.sysIcusIInheritIdIidI4102, '赠送')
    assert.equal(promoRow.sysIcusIInheritIdIidI4102, '促销')
    assert.equal(giftRow.sysIcusIInheritIdIidI4089, '同标签拆分')
    assert.equal(promoRow.sysIcusIInheritIdIidI4089, '同标签拆分')
  } finally {
    await ok(mock, '/__test/reverse-detail-rows?on=0', undefined)
    if (rule?.id) await http(sales, `/api/admin/gift-rules/${rule.id}`, undefined, browser, 'DELETE')
  }
})

// 首次提交前无法构造可回读身份：备注加行号超长时在 add 之前 400，不得先建合同。
test('unmarkable same-key lines are rejected before contract add', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  // 定稿 §2 能力开关按 UTF-8 字节计预算：本地行备注上限 200 字，195 个汉字
  // （585 字节）加「〔开单行 NNN〕」必然超过专用实例的 128 字节预算。
  // 预算负例走 budgetedSales（128 字节）；共享实例（2048 字节）同单可正常
  // 加标记提交，证明拒绝只来自预算而不是备注本身。
  const note = '备'.repeat(195)
  const buildInput = () => ({
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    items: [
      { product_id: 1, quantity: 1, business_type: '正常', row_key: 'long-note-normal', note },
      { product_id: 1, quantity: 1, business_type: '促销', row_key: 'long-note-promo', note },
    ],
    remark: '超长备注预检',
  })
  const budgetLogin = await ok(budgetedSales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const budgetBrowser = { Cookie: budgetLogin.headers['set-cookie'][0].split(';')[0] }
  const budgetApi = (path, data) => ok(budgetedSales, '/api' + path, data, budgetBrowser).then(result => result.body)
  const budgetQuote = await budgetApi('/quote', buildInput())
  assert.equal((budgetQuote.line_errors ?? []).length, 0, JSON.stringify(budgetQuote.line_errors))
  const { order } = await budgetApi('/orders', { ...buildInput(), expected: budgetQuote })
  const addBefore = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
  const response = await http(budgetedSales, `/api/orders/${order.id}/actions`, 'approve', budgetBrowser)
  assert.equal(response.status, 400, JSON.stringify(response.body))
  const message = JSON.stringify(response.body)
  assert.match(message, /超过本实例的明细备注上限/)
  assert.match(message, /行（DEMO-001）/)
  const addAfter = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
  assert.deepEqual(addAfter, addBefore, '预检失败不得调用 contract/add')
  await http(budgetedSales, `/api/orders/${order.id}`, undefined, budgetBrowser, 'DELETE')

  // 对照：同一订单在 2048 字节预算的共享实例上成功提交并加标记。
  const quote = await api('/quote', buildInput())
  assert.equal((quote.line_errors ?? []).length, 0, JSON.stringify(quote.line_errors))
  const { order: shared } = await api('/orders', { ...buildInput(), expected: quote })
  const firstApprove = await http(sales, `/api/orders/${shared.id}/actions`, 'approve', browser)
  const approved = firstApprove.status === 409
    ? await http(sales, `/api/orders/${shared.id}/actions`, 'approve', browser).then(result => result.body)
    : firstApprove.body
  assert.equal(approved.order.state, 'approved', JSON.stringify(approved))
  const recorded = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
  const sent = typeof recorded.contractList === 'string'
    ? JSON.parse(recorded.contractList) : recorded.contractList
  const intros = sent.filter(row => row.Intro.includes('备')).map(row => row.Intro)
  assert.equal(intros.length, 2, JSON.stringify(sent))
  assert(intros.every(intro => intro.includes('〔开单行 ')), JSON.stringify(intros))
  await http(sales, `/api/orders/${shared.id}`, undefined, browser, 'DELETE')
})

// 已创建但本地未关联：显式确认只回查同一合同，不再次 add/记账。
test('confirming an existing unlinked contract links once without a second add', {
  skip: skipFullRun,
}, async () => {
  const login = await ok(sales, '/api/auth/login', { username: 'mock', password: 'mock-password' })
  const browser = { Cookie: login.headers['set-cookie'][0].split(';')[0] }
  const api = (path, data) => ok(sales, '/api' + path, data, browser).then(result => result.body)
  const input = {
    request_id: randomUUID(), customer_id: 1,
    header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
    items: [{ product_id: 1, quantity: 2, business_type: '正常', row_key: 'recover-sale' }],
    remark: '恢复关联验收',
  }
  const quote = await api('/quote', input)
  const { order } = await api('/orders', { ...input, expected: quote })
  const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
  const approved = first.status === 409
    ? { order: (await api(`/orders/${order.id}/actions`, 'approve')).order }
    : first.body
  const remoteId = String(approved.order.zhibang_id)
  const addBefore = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
  const db = new DatabaseSync(join(stackDir, 'sales.sqlite'))
  try {
    db.exec('PRAGMA busy_timeout=5000')
    db.prepare('UPDATE contract_exports SET zhibang_number=NULL, zhibang_id=NULL, linked_at=NULL WHERE order_id=?').run(order.id)
    db.prepare("UPDATE orders SET state='pending', approved_at=NULL WHERE id=?").run(order.id)
    db.prepare('DELETE FROM rebate_entries WHERE order_id=?').run(order.id)
    db.prepare("DELETE FROM order_events WHERE order_id=? AND action='approved'").run(order.id)
  } finally { db.close() }

  const detailBefore = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
  const lookup = await api(`/orders/${order.id}/contract-lookup`)
  // 已提交未关联订单的回查返回 recovery 结果（定稿 §4）：完全可自动核对的合同
  // 只给 automatic_reconcile_available，人工确认入口必须拒绝，关联走正常提交入口。
  assert.equal(lookup.status, 'recovery', JSON.stringify(lookup))
  assert.equal(lookup.verdict, 'automatic_reconcile_available', JSON.stringify(lookup))
  assert.equal(String(lookup.remote_id), remoteId)
  const wrong = await http(sales, `/api/orders/${order.id}/contract-confirm`,
    { confirmed_remote_id: '999999', return_revision: order.return_revision }, browser)
  assert.equal(wrong.status, 409, JSON.stringify(wrong.body))
  const refused = await http(sales, `/api/orders/${order.id}/contract-confirm`,
    { confirmed_remote_id: remoteId, return_revision: order.return_revision }, browser)
  assert.equal(refused.status, 409, JSON.stringify(refused.body))
  assert.match(JSON.stringify(refused.body), /正常提交入口|自动核对通过/)
  const confirmed = await api(`/orders/${order.id}/actions`, 'approve')
  assert.equal(confirmed.order.state, 'approved')
  assert.equal(String(confirmed.order.zhibang_id), remoteId)
  const confirmedAgain = await api(`/orders/${order.id}/contract-confirm`, { confirmed_remote_id: remoteId, return_revision: order.return_revision })
  assert.equal(String(confirmedAgain.order.zhibang_id), remoteId)
  const addAfter = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
  assert.deepEqual(addAfter, addBefore, '确认恢复不得再次 contract/add')
  const detailAfter = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
  assert.deepEqual(detailAfter, detailBefore, '确认恢复不得自动补写合同明细')
  const check = new DatabaseSync(join(stackDir, 'sales.sqlite'))
  try {
    const rebates = check.prepare('SELECT COUNT(*) AS n FROM rebate_entries WHERE order_id=?').get(order.id)
    assert.equal(Number(rebates.n), 1, '恢复只能记一次返利')
    const events = check.prepare("SELECT COUNT(*) AS n FROM order_events WHERE order_id=? AND action='approved'").get(order.id)
    assert.equal(Number(events.n), 1, '恢复只能记一次审核事件')
    const notes = check.prepare("SELECT COUNT(*) AS n FROM contract_write_notes WHERE order_id=? AND kind='recovery'").get(order.id)
    assert.equal(Number(notes.n), 0, '自动核对关联不应走人工恢复审计')
  } finally { check.close() }
  let rule = null
  try {
    // 合法的 ManualOnly（冻结报文有标记、远端只缺后缀），五路并发确认。
    rule = await api('/admin/gift-rules', {
      scope: 'all', product_id: 1, enabled: true,
      tiers: [{
        buy_quantity: 10, gift_product_id: 2, gift_quantity: 2, label: '人工确认拆分',
        split: [
          { quantity: 1, business_type: '赠送' },
          { quantity: 1, business_type: '促销' },
        ],
      }],
    })
    const input = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
      items: [{ product_id: 1, quantity: 10, business_type: '正常', row_key: 'manual-sale' }],
      remark: 'MOCK-STRIP-MARKER 人工确认验收',
    }
    const quote = await api('/quote', input)
    assert.equal((quote.line_errors ?? []).length, 0, JSON.stringify(quote.line_errors))
    const { order: manualOrder } = await api('/orders', { ...input, expected: quote })
    const first = await http(sales, `/api/orders/${manualOrder.id}/actions`, 'approve', browser)
    // 首次提交自己创建合同后回查发现上游剥掉了后缀：不得自动关联，必须走人工确认入口。
    assert.equal(first.status, 409, JSON.stringify(first.body))
    assert.match(JSON.stringify(first.body), /核对并关联/)
    const recorded = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    const sent = typeof recorded.contractList === 'string'
      ? JSON.parse(recorded.contractList) : recorded.contractList
    const marked = sent.filter(row => /〔开单行 \d{3}〕/.test(row.Intro ?? ''))
    assert.equal(marked.length, 2, JSON.stringify(sent.map(row => row.Intro)))
    const addBefore = recorded
    const detailBefore = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
    const lookup = await api(`/orders/${manualOrder.id}/contract-lookup`)
    assert.equal(lookup.status, 'recovery', JSON.stringify(lookup))
    assert.equal(lookup.verdict, 'manual_confirmation_available', JSON.stringify(lookup))
    const remoteId = String(lookup.remote_id)
    assert(remoteId && remoteId !== 'undefined', JSON.stringify(lookup))
    assert.match(String(lookup.reason), /标记/)
    const stale = await http(sales, `/api/orders/${manualOrder.id}/contract-confirm`,
      { confirmed_remote_id: remoteId, return_revision: manualOrder.return_revision - 1 }, browser)
    assert.equal(stale.status, 409, JSON.stringify(stale.body))
    const current = await api(`/orders/${manualOrder.id}`)
    const body = { confirmed_remote_id: remoteId, return_revision: current.order.return_revision }
    const results = await Promise.all(Array.from({ length: 5 }, () =>
      http(sales, `/api/orders/${manualOrder.id}/contract-confirm`, body, browser)))
    const statuses = results.map(result => result.status)
    assert(statuses.includes(200), JSON.stringify(results.map(result => result.body)))
    assert(statuses.every(status => status === 200 || status === 409), JSON.stringify(statuses))
    const linked = await api(`/orders/${manualOrder.id}`)
    assert.equal(linked.order.state, 'approved')
    assert.equal(String(linked.order.zhibang_id), remoteId)
    const addAfter = (await ok(mock, '/__test/last-contract-add', undefined)).body.body
    assert.deepEqual(addAfter, addBefore, '人工确认不得再次 contract/add')
    const detailAfter = (await ok(mock, '/__test/last-detail-save', undefined)).body.rows
    assert.deepEqual(detailAfter, detailBefore, '人工确认不得自动补写合同明细')
    const check = new DatabaseSync(join(stackDir, 'sales.sqlite'))
    try {
      const rebates = check.prepare('SELECT COUNT(*) AS n FROM rebate_entries WHERE order_id=?').get(manualOrder.id)
      assert.equal(Number(rebates.n), 1, '五路确认只能记一次返利')
      const events = check.prepare("SELECT COUNT(*) AS n FROM order_events WHERE order_id=? AND action='approved'").get(manualOrder.id)
      assert.equal(Number(events.n), 1, '五路确认只能记一次审核事件')
      const notes = check.prepare("SELECT COUNT(*) AS n FROM contract_write_notes WHERE order_id=? AND kind='recovery'").get(manualOrder.id)
      assert.equal(Number(notes.n), 1, '人工确认必须留一条恢复审计')
      const origin = check.prepare('SELECT manual_confirm_origin FROM contract_exports WHERE order_id=?').get(manualOrder.id)
      assert.equal(origin.manual_confirm_origin, 'pending')
    } finally { check.close() }

  // 第三阶段：上游改写仓库 / 库位 / 优惠后的详情必须拒绝关联（普通提交与人工恢复
  // 都不得 200），旧实现只比身份键与备注会把这类差异放过。
  for (const scenario of [
    { remark: 'MOCK-SWAP-WAREHOUSE 仓库互换', field: /仓库|与订单快照不一致|无法证明/ },
    { remark: 'MOCK-SWAP-LOCATION 库位互换', field: /库位|与订单快照不一致|无法证明/ },
    { remark: 'MOCK-SWAP-CONCESSIONS 优惠互换', field: /优惠|与订单快照不一致|无法证明/ },
  ]) {
    const input = {
      request_id: randomUUID(), customer_id: 1,
      header: { invoice_type: '模拟票据', invoice_tax_rate: 13 },
      items: [{ product_id: 1, quantity: 1, business_type: '正常', row_key: `swap-${scenario.remark}` }],
      remark: scenario.remark,
    }
    const quote = await api('/quote', input)
    assert.equal((quote.line_errors ?? []).length, 0, JSON.stringify(quote.line_errors))
    const { order } = await api('/orders', { ...input, expected: quote })
    const first = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    assert.equal(first.status, 409, `${scenario.remark}: ${JSON.stringify(first.body)}`)
    assert.match(JSON.stringify(first.body), scenario.field, scenario.remark)
    const again = await http(sales, `/api/orders/${order.id}/actions`, 'approve', browser)
    assert.equal(again.status, 409, `${scenario.remark} 重试: ${JSON.stringify(again.body)}`)
    const lookup = await api(`/orders/${order.id}/contract-lookup`)
    if (lookup.status === 'recovery' && lookup.verdict === 'manual_confirmation_available') {
      const confirm = await http(sales, `/api/orders/${order.id}/contract-confirm`,
        { confirmed_remote_id: String(lookup.remote_id), return_revision: (await api(`/orders/${order.id}`)).order.return_revision }, browser)
      assert.equal(confirm.status, 409, `${scenario.remark} 人工确认: ${JSON.stringify(confirm.body)}`)
    } else {
      assert.notEqual(lookup.verdict, 'automatic_reconcile_available', JSON.stringify(lookup))
    }
    const check = new DatabaseSync(join(stackDir, 'sales.sqlite'))
    try {
      const linked = check.prepare('SELECT zhibang_id FROM contract_exports WHERE order_id=?').get(order.id)
      assert.equal(linked.zhibang_id, null, `${scenario.remark} 不得关联`)
      const rebates = check.prepare('SELECT COUNT(*) AS n FROM rebate_entries WHERE order_id=?').get(order.id)
      assert.equal(Number(rebates.n), 0, `${scenario.remark} 不得记返利`)
    } finally { check.close() }
  }
  } finally {
    if (rule?.id) await http(sales, `/api/admin/gift-rules/${rule.id}`, undefined, browser, 'DELETE')
  }
})
