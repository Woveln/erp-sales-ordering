import assert from 'node:assert/strict'
import { ADMIN_PASSWORD, CUSTOMER_PASSWORD, MOCK_PASSWORD } from './stack.mjs'
import { Bindings, businessDay, digest, dumpDb, workbook } from './normalize.mjs'
import { ROUTES } from './routes.mjs'

const credentials = {
  local: ['admin', ADMIN_PASSWORD, 'local', 'admin'],
  staff: ['mock', MOCK_PASSWORD, 'zhibang', 'staff'],
  finance: ['mock', MOCK_PASSWORD, 'zhibang', 'review_finance'],
  admin: ['mock', MOCK_PASSWORD, 'zhibang', 'admin'],
  customer: ['customer', CUSTOMER_PASSWORD, 'customer', 'customer', 1],
  other: ['othercustomer', CUSTOMER_PASSWORD, 'customer', 'customer', 2],
  reset: ['parity-cust', 'parity-cust-pw2', 'customer', 'customer', 2],
}
const templates = ROUTES.map(route => ({ ...route, match: new RegExp('^' + route.path.replaceAll('.', '\\.').replace(/\{.*?\}/g, '[^/]+') + '$') }))
const uuid = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/

export class Client {
  cookies = new Map()
  keys = new Bindings()
  http = {}
  requests = {}
  coverage = []
  evidence = {}
  checkpoints = {}
  orders = new Map()
  constructor(stack, plan, start) {
    Object.assign(this, { stack, plan, start })
  }
  input(index, quantity, extra = {}) {
    const input = {
      request_id: this.plan[index], customer_id: 1,
      header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13, date: '2026-12-02' },
      items: [{ product_id: 1, quantity }], ...extra,
    }
    assert.match(input.request_id, uuid)
    input.items = input.items.map((item, position) => ({ row_key: `row-${index}-${position}`, ...item }))
    return input
  }
  async login(actor) {
    const [username, password, provider, role, customer_id = null] = credentials[actor]
    const login = await this.request(`login-${actor}-${this.coverage.length}`, null, 'POST', '/api/auth/login', { username, password })
    assert.match(login.cookie, /=.+/)
    this.cookies.set(actor, login.cookie)
    const current = await this.request(`session-${actor}-${this.coverage.length}`, actor, 'GET', '/api/auth/session')
    assert.deepEqual(current.body, login.body)
    const expected = { username, provider, role, customer_id, staff: !customer_id,
      can_view_rebates: ['admin', 'review_finance'].includes(role), can_open_order: provider !== 'local',
      can_submit_contract: provider === 'zhibang', can_manage_rules: role === 'admin', can_manage_personnel: role === 'admin',
      can_manage_settings: role === 'admin', can_lookup_contract: provider === 'zhibang' }
    for (const [key, value] of Object.entries(expected)) assert.equal(current.body[key], value, `${actor}.${key}`)
    this.evidence[actor] = expected
  }
  async raw(method, path, data, actor, headers) {
    const bytes = Buffer.isBuffer(data)
    const cookie = this.cookies.get(actor)
    const response = await fetch(this.stack.sales + path, {
      method, redirect: 'manual', signal: AbortSignal.any([this.stack.signal, AbortSignal.timeout(45000)]),
      headers: { ...(cookie && { Cookie: cookie }), ...(data !== undefined && { 'Content-Type': bytes ? 'application/octet-stream' : 'application/json' }), ...headers },
      body: bytes ? data : JSON.stringify(data),
    })
    const buffer = Buffer.from(await response.arrayBuffer())
    const type = response.headers.get('content-type') ?? ''
    const body = type.includes('json') ? JSON.parse(buffer.toString()) : type.startsWith('text/') ? buffer.toString() : buffer
    return { status: response.status, body, headers: Object.fromEntries(response.headers) }
  }
  async request(step, actor, method, path, data, expected = 200, headers = {}) {
    if (actor && !this.cookies.has(actor)) await this.login(actor)
    assert.ok(!Object.hasOwn(this.http, step), step)
    this.step = step
    const request = Buffer.isBuffer(data) ? (step === 'bad-zip' ? { digest: digest(data) } : workbook(data))
      : data === undefined ? null : JSON.parse(JSON.stringify(data))
    if (request?.password) request.password = '<fixture>'
    this.requests[step] = { method, path, actor, headers, body: request }
    const result = await this.raw(method, path, data, actor, headers)
    const { status, body } = result
    assert.equal(status, expected, `${step} ${method} ${path} expected ${expected}, got ${status} ${JSON.stringify(body).slice(0, 180)}`)
    const businessHeaders = {}
    for (const name of ['content-type', 'content-disposition', 'cache-control', 'location', 'vary', 'x-content-type-options', 'content-language']) {
      if (name in result.headers) businessHeaders[name] = result.headers[name]
    }
    const set = result.headers['set-cookie']
    if (set) {
      result.cookie = set.split(';')[0]
      businessHeaders.cookie = set.replace(/=[^;]+/, '=<session>')
    }
    if (path.endsWith('.xlsx') || path.includes('/export')) {
      if (status === 200) {
        assert.match(businessHeaders['content-type'], /spreadsheetml/)
        assert.match(businessHeaders['content-disposition'], /filename/i)
        result.book = workbook(body)
      }
    }
    if (body?.preview_token) {
      assert.match(body.preview_token, /^[a-f0-9]{64}$/)
      this.keys.create('preview', step, body.preview_token)
    }
    if (path.startsWith('/api/order-drafts/') && method === 'PUT' && status === 200) {
      assert.match(body.revision, uuid)
      this.keys.create('draft', step, body.revision)
    }
    const route = templates.find(route => route.method === method && route.match.test(path.split('?')[0]))
    const instance = this.stack.mirror ? 'mirror' : this.stack.header ? 'header' : this.stack.legacy ? 'legacy' : 'main'
    this.coverage.push({ step, method, path: route?.path ?? path, instance, actor: actor ?? 'anonymous', status })
    const payload = result.book ?? (Buffer.isBuffer(body) ? { bytes: body.length, digest: digest(body) } : body)
    this.http[step] = { status, headers: businessHeaders, body: structuredClone(payload) }
    return result
  }
  async get(step, actor, path, expected) {
    return (await this.request(step, actor, 'GET', path, undefined, expected)).body
  }
  async post(step, actor, path, data, expected) {
    return (await this.request(step, actor, 'POST', path, data, expected)).body
  }
  async create(step, input, actor = 'admin', direct = false, draft) {
    const expected = await this.post(step + '-quote', actor, '/api/quote', input)
    assert.ok(expected.lines.length && !expected.line_errors?.length)
    const body = await this.post(step, actor, direct ? '/api/sales-contracts' : '/api/orders', { ...input, expected, draft })
    this.bindOrder(body, input, step, direct ? 'approved' : 'pending')
    assert.equal(body.order.total_cents, expected.total_cents)
    return body
  }
  bindOrder({ order, snapshot }, input, step, state) {
    assert.equal(order.id, input.request_id)
    assert.equal(order.customer_id, input.customer_id)
    assert.equal(order.state, state)
    assert.equal(snapshot.total_cents, order.total_cents)
    assert.match(order.number, /^SO-\d{8}-\d{4,}$/)
    assert.equal(order.number.slice(3, 11), businessDay(this.start).replaceAll('-', ''))
    assert.equal(order.created_at.slice(0, 10), businessDay(this.start))
    assert.ok(!this.orders.has(order.id))
    this.keys.create('number', step, order.number)
    this.orders.set(order.id, structuredClone(order))
    const db = dumpDb(this.stack.db)
    const saved = db.orders.find(item => item.id === order.id)
    assert.equal(saved.number, order.number)
    assert.equal(saved.created_at, order.created_at)
    assert.equal(saved.total_cents, order.total_cents)
    assert.equal(saved.customer_id, input.customer_id)
    assert.deepEqual(saved.snapshot.lines, snapshot.lines)
    const legacy = (input.manual_terms?.gifts ?? []).map((gift, index) => `legacy-gift-${index}`)
    assert.deepEqual(snapshot.lines.filter(line => line.line_origin === 'items').map(line => line.row_key), [...input.items.map(line => line.row_key), ...legacy])
  }
  checkpoint(name) {
    return this.checkpoints[name] = dumpDb(this.stack.db)
  }
  finish() {
    if (this.stack.recordError) throw this.stack.recordError
    assert.ok(this.coverage.length)
    const db = this.checkpoint('final')
    for (const row of db.orders) {
      if (!this.orders.has(row.id) && this.stack.legacy) continue
      const order = this.orders.get(row.id)
      assert.equal(row.number, order.number)
      assert.equal(row.customer_id, order.customer_id)
      assert.equal(row.total_cents, row.snapshot.total_cents)
      if (row.approved_at) assert.ok(Date.parse(row.approved_at) >= Date.parse(row.created_at))
      const events = db.order_events.filter(event => event.order_id === row.id)
      if (row.state === 'approved') assert.equal(events.filter(event => event.action === 'approved').length, 1)
      for (const event of events) assert.ok(Date.parse(event.created_at) >= Date.parse(row.created_at))
    }
    for (const order of this.orders.values()) assert.ok(db.orders.some(row => row.id === order.id))
    for (const link of db.contract_exports) {
      const order = db.orders.find(item => item.id === link.order_id)
      assert.equal(link.external_number, order.number)
      if (link.zhibang_id) assert.equal(link.zhibang_number, order.number)
    }
    return { http: this.http, requests: this.requests, wire: this.stack.events, db: this.checkpoints, coverage: this.coverage }
  }
}
