import assert from 'node:assert/strict'
import { request } from 'node:http'
import { randomUUID } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { paths, mockContractFields } from './zhibang.mjs'

const sales = process.env.MOCK_TEST_SALES_URL
const mock = process.env.MOCK_TEST_ZHIBANG_URL
const log = process.env.MOCK_TEST_LOG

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
  skip: !sales || !mock || !log,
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
    delivery_method: 'delivery', remark: '',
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
  skip: !sales || !mock || !log,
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
  assert.equal(quote.lines.filter(line => line.gift).length, 2)
  assert.equal(quote.lines.find(line => line.rule_source === 'manual').source_product_id, 1)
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
  skip: !sales || !mock || !log,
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
      delivery_method: 'delivery', address: '苏州模拟收货点' }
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
    address: '苏州全字段收货点', delivery_method: 'delivery',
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
  assert.equal(fullOrder.order.zhibang_number, fullForm.order_number)
  assert.ok(fullOrder.order.zhibang_id)
  const { contract: fullPayload } = await api('/orders/' + fullOrder.order.id + '/contract-preview')
  assert.equal(fullPayload['!B__SysCusmf_0_11001_505_0'], undefined)
  assert.equal(fullPayload['!B__SysCusmf_0_11001_507_0'], undefined)
  const { body: { Data: fullDetail } } = await ok(mock, paths.contractDetail, { ord: fullOrder.order.zhibang_id }, tokenHeader)
  assert.equal(fullDetail.Money1, 910)
  assert.equal(fullDetail.Extras, undefined)
  assert.equal(fullDetail.Intro2, '整单备注')
  assert.equal(fullDetail[mockContractFields.businessType], '促销')
  assert.equal(fullDetail.DepartmentName, '销售一部')
  assert.equal(fullDetail.SalesPersonName, 'mock')
  assert.equal(fullDetail.DeliveryRecipient, '张三')
  assert.equal(fullDetail.DeliveryPhone, '13800000000')
  assert.equal(fullDetail.InvoiceMode, '1')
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
  skip: !sales || !mock || !log,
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
  const restricted = { ...input, items: [{ product_id: 2, quantity: 1 }] }
  assert.equal((await call(customer, '/quote', restricted)).status, 400)
  assert.equal((await call(customer, '/quote', { ...restricted, items: [{ product_id: 2, quantity: 3 }] })).status, 400)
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
  assert.equal((await call(reviewer, '/orders/' + otherOrder.id + '/actions', 'approve')).status, 403)
  assert.equal((await http(sales, '/api/orders/' + otherOrder.id, undefined, reviewer, 'DELETE')).status, 403)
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
  const number = input.order_number
  assert.equal((await get(customer, root)).order.zhibang_number, undefined)
  const contract = '9001'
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
  assert.equal((await call(reviewer, progress, data)).status, 403)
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
  assert.equal(remoteShipment.entries[0].number, 'MOCK-SHIP-9001')
  assert.deepEqual(remoteShipment.entries[0].lines.map(row => row.quantity_millis), [2500])

  const otherRoot = '/orders/' + otherOrder.id
  assert.equal((await call(reviewer, '/admin/members', { username: 'mock' })).status, 403)
  assert.equal((await call(admin, '/admin/members', { username: 'customer' })).status, 400)
  assert.equal((await call(admin, '/admin/members', { username: 'ADMIN' })).status, 400)
  assert.equal((await call(admin, '/admin/members', { username: 'mock' })).status, 204)
  assert.deepEqual(await get(reviewer, '/admin/members'), ['mock'])
  const member = await get(reviewer, '/auth/session')
  assert.equal(member.provider, 'zhibang')
  assert.equal(member.can_manage_settings, true)
  assert.equal(member.can_submit_contract, true)
  await get(reviewer, otherRoot + '/actions', 'approve')
  assert.equal((await http(sales, '/api/admin/members', { username: 'mock' }, admin, 'DELETE')).status, 204)
  assert.equal((await call(reviewer, '/admin/members')).status, 403)
  assert.equal((await get(reviewer, '/auth/session')).can_manage_settings, false)
  assert.equal((await get(reviewer, otherRoot)).can_review, false)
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
  skip: !sales || !mock || !log,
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
    { name: '循环上限', quantity: 10, rule: rule(333, { gift: { ...gift, max_uses: 2 } }), total: 92000, rebate: 3064, gifts: [4] },
    { name: '仅赠一次', quantity: 10, rule: rule(0, { gift: { ...gift, repeat: false } }), total: 92000, rebate: 0, gifts: [2] },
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
      assert.deepEqual(detail.contractlist.filter(line => line.Intro.startsWith('搭赠')).map(line => line.num1), sample.gifts)
      const saved = await api(root)
      assert.equal(saved.snapshot.rebate_cents, sample.rebate)
    }
  } finally {
    for (const id of [1, 3]) {
      assert.equal((await http(sales, rulePath + id, undefined, browser, 'DELETE')).status, 204)
    }
  }
})

test('customer-product freight is frozen at order creation and written to the contract freight field', {
  skip: !sales || !mock || !log,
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
    assert.deepEqual((await api('/admin/freight?customer_id=1&product_id=3')).rates,
      [{ customer_id: 1, product_id: 3, unit_cents: 101 }])
    const quote = await api('/quote', input)
    // 125×10（正品）+101×2（正品）+500（自动搭赠 1 件）。
    assert.equal(quote.freight_cents, 1952)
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
    assert.equal(preview.contract[mockContractFields.freightAmount], 19.52)
    assert.equal(preview.contract[mockContractFields.freightMode], '公司承担客户代付')
    const auth = (await ok(mock, paths.login, { datas: [
      { id: 'user', val: 'txt:mock' }, { id: 'password', val: 'txt:mock-password' },
      { id: 'serialnum', val: 'txt:freight' },
    ] })).body.header.session
    const detail = (await ok(mock, paths.contractDetail, { ord: Number(linked.zhibang_id) }, { 'ZBAPI-Token': auth })).body.Data
    assert.equal(detail.Extras, undefined)
    assert.equal(detail[mockContractFields.freightAmount], 19.52)
    assert.equal(detail[mockContractFields.freightMode], '公司承担客户代付')
    assert.equal(Math.round(detail.Money1 * 100), quote.total_cents)
  } finally {
    for (const product of [1, 2, 3]) assert.equal((await removeRate(product)).status, 204)
    assert.equal((await http(sales, '/api' + giftRule, undefined, staff, 'DELETE')).status, 204)
  }
  assert.equal((await api('/quote', input)).freight_cents, 0)
})
