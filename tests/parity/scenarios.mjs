// 场景：同一函数在 A/B 两侧顺序执行，结果+双库快照+mock 外发载荷由 run.mjs 归一化比对。
// 场景按数组顺序在同一对栈上累计执行；需要干净状态的场景自建新实体（UUID/新单号）。
import { randomUUID } from 'node:crypto'
import { ROUTES, probePath } from './routes.mjs'
import { xlsxDigest } from './normalize.mjs'
import { MOCK_PASSWORD, ADMIN_PASSWORD, CUSTOMER_PASSWORD } from './stack.mjs'

export class Client {
  constructor(stack, base = 'sales') { this.stack = stack; this.base = base; this.cookies = new Map(); this.logins = {} }
  url() { return this.stack[this.base] }
  async login(role, base = null) {
    const creds = {
      admin: ['admin', ADMIN_PASSWORD], staff: ['mock', MOCK_PASSWORD],
      customer: ['customer', CUSTOMER_PASSWORD], othercustomer: ['othercustomer', CUSTOMER_PASSWORD],
    }[role]
    if (!creds) throw new Error('未知角色 ' + role)
    const r = await this.raw('POST', '/api/auth/login', { username: creds[0], password: creds[1] }, { base })
    const set = r.headers['set-cookie']
    if (set?.length) this.cookies.set(role + '|' + (base ?? this.stack[this.base]), set[0].split(';')[0])
    else if (r.status === 200) throw new Error('登录成功但无 Set-Cookie: ' + JSON.stringify(r.body).slice(0, 200))
    this.logins[role] = r
    return r
  }
  async raw(method, path, body, { role = null, base = null, headers = {} } = {}) {
    const url = new URL(path, base ?? this.stack[this.base])
    // 字符串 body 一律 JSON 编码（动作动词如 'approve' 合约如此；与 mock/contract-flow 的 http() 一致）
    const payload = body === undefined ? null : Buffer.from(JSON.stringify(body))
    const res = await fetch(url, {
      method, redirect: 'manual', signal: AbortSignal.timeout(45000),
      headers: {
        ...(role && this.cookies.get(role + '|' + (base ?? this.stack[this.base])) ? { Cookie: this.cookies.get(role + '|' + (base ?? this.stack[this.base])) } : {}),
        ...(payload ? { 'Content-Type': 'application/json', 'Content-Length': String(payload.length) } : {}),
        ...headers,
      },
      body: payload ?? undefined,
    })
    const buf = Buffer.from(await res.arrayBuffer())
    const ct = res.headers.get('content-type') ?? ''
    let parsed = buf
    if (ct.includes('json') && buf.length) { try { parsed = JSON.parse(buf.toString('utf8')) } catch { parsed = buf } }
    else if (!ct.includes('json') && buf.length && (ct.includes('text') || ct.includes('html'))) parsed = buf.toString('utf8')
    const hdrs = {}; res.headers.forEach((v, k) => { hdrs[k] = v })
    if (res.headers.getSetCookie) hdrs['set-cookie'] = res.headers.getSetCookie()
    return { status: res.status, headers: hdrs, body: parsed }
  }
  async req(role, method, path, body, opts) {
    const baseKey = opts?.base ?? this.stack[this.base]
    if (role && !this.cookies.get(role + '|' + baseKey)) await this.login(role, opts?.base ?? null)
    return this.raw(method, path, body, { role, ...opts })
  }
}

const brief = r => ({ status: r.status, body: r.body })
const orderInput = (qty = 10, extra = {}) => ({
  request_id: randomUUID(), customer_id: 1,
  header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13, date: '2026-12-02' },
  items: [{ product_id: 1, quantity: qty }], ...extra,
})
async function createApproved(c, input, role = 'staff') {
  const q = await c.req(role, 'POST', '/api/quote', input)
  const created = await c.req(role, 'POST', '/api/orders', { ...input, expected: q.body })
  const id = created.body.order?.id
  const approved = id ? await c.req('admin', 'POST', `/api/orders/${id}/actions`, 'approve') : null
  return { quote: brief(q), created: brief(created), approved: approved ? brief(approved) : null, id }
}

export const SCENARIOS = [
  {
    name: 'health-session',
    fn: async c => {
      const out = {}
      out.health = brief(await c.raw('GET', '/api/health'))
      out.sessionAnon = brief(await c.raw('GET', '/api/auth/session'))
      const bad = await c.raw('POST', '/api/auth/login', { username: 'admin', password: 'wrong-password' })
      out.loginWrong = brief(bad)
      for (const role of ['admin', 'staff', 'customer', 'othercustomer']) {
        const r = await c.login(role)
        out['login_' + role] = brief(r)
        out['session_' + role] = brief(await c.req(role, 'GET', '/api/auth/session'))
      }
      out.logout = brief(await c.req('othercustomer', 'POST', '/api/auth/logout', {}))
      out.sessionAfterLogout = brief(await c.raw('GET', '/api/auth/session', undefined, { headers: {} }))
      await c.login('othercustomer')
      return out
    },
  },
  {
    name: 'unauth-probe',
    fn: async c => {
      const out = {}
      for (const route of ROUTES) {
        const path = probePath(route)
        const body = route.method === 'GET' ? undefined : {}
        out[route.method + ' ' + route.path] = brief(await c.raw(route.method, path, body))
      }
      out.rootAnon = brief(await c.raw('GET', '/'))
      out.unknownApi = brief(await c.raw('GET', '/api/__parity_nope__'))
      return out
    },
  },
  {
    name: 'catalog-reads',
    fn: async c => {
      const urls = [
        '/api/customers', '/api/customers?customer_id=1', '/api/customers?customer_id=999999',
        '/api/products?customer_id=1', '/api/products?customer_id=2&product_id=1',
        '/api/catalog?kind=customers&search=c001', '/api/catalog?kind=products&search=demo-002',
        '/api/catalog?kind=categories&search=经销', '/api/catalog?kind=不存在',
        '/api/invoice-options', '/api/business-type-options', '/api/logistics-companies',
        '/api/rebate-types', '/api/price-schemes', '/api/manual',
        '/api/products?customer_id=1&page=999999', '/api/customers?customer_id=abc',
      ]
      const out = {}
      for (const role of ['staff', 'customer', 'admin']) {
        out[role] = {}
        for (const u of urls) out[role][u] = brief(await c.req(role, 'GET', u))
      }
      out.mirrorUnits = brief(await c.req('staff', 'GET', '/api/products/units?product_id=1'))
      out.mainUnits = brief(await c.req('staff', 'GET', '/api/products/units?product_id=1', undefined, { base: c.stack.mirror }))
      return out
    },
  },
  {
    name: 'manual-static',
    fn: async c => {
      const out = {}
      for (const p of ['/', '/index.html', '/manual', '/manual/', '/manual/不存在.png', '/manual/%2e%2e%2fsecret', '/favicon.ico']) {
        const r = await c.raw('GET', p)
        out[p] = r.body instanceof Uint8Array || Buffer.isBuffer(r.body)
          ? { status: r.status, bytes: r.body.length, contentType: r.headers['content-type'] }
          : brief(r)
        if (typeof out[p].body === 'string') out[p].body = out[p].body.slice(0, 200)
      }
      return out
    },
  },
  {
    name: 'quote-basic',
    fn: async c => {
      const out = {}
      const base = orderInput(10)
      out.quote10 = brief(await c.req('staff', 'POST', '/api/quote', base))
      out.quote1 = brief(await c.req('staff', 'POST', '/api/quote', orderInput(1)))
      out.quoteCustomer403 = brief(await c.req('customer', 'POST', '/api/quote', base))
      out.quoteQty0 = brief(await c.req('staff', 'POST', '/api/quote', orderInput(0)))
      out.quoteBadProduct = brief(await c.req('staff', 'POST', '/api/quote', { ...orderInput(1), items: [{ product_id: 999999, quantity: 1 }] }))
      out.quoteBadCustomer = brief(await c.req('staff', 'POST', '/api/quote', { ...orderInput(1), customer_id: 999999 }))
      const manual = { reason: '差分手工条款原因', prices: [{ product_id: 1, price_cents: 8000 }], gifts: [{ product_id: 2, quantity: 3, source_product_id: 1 }] }
      out.quoteManualNoReason = brief(await c.req('staff', 'POST', '/api/quote', { ...base, manual_terms: { ...manual, reason: '' } }))
      const mq = await c.req('staff', 'POST', '/api/quote', { ...base, manual_terms: manual })
      out.quoteManual = brief(mq)
      const created = await c.req('staff', 'POST', '/api/orders', { ...base, manual_terms: manual, expected: mq.body })
      out.createManual = brief(created)
      out.createStale409 = brief(await c.req('staff', 'POST', '/api/orders', { ...orderInput(10), expected: { ...mq.body, total_cents: 1 } }))
      out.createIdempotentReplay = brief(await c.req('staff', 'POST', '/api/orders', { ...base, manual_terms: manual, expected: mq.body, request_id: created.body.request_id ?? base.request_id }))
      // 注意：request_id 在提交体中（snapshot 外），用回显值重放验证幂等
      const replayInput = { ...base, manual_terms: manual, expected: mq.body }
      const first = await c.req('staff', 'POST', '/api/orders', replayInput)
      out.createReplay1 = brief(first)
      out.createReplay2 = brief(await c.req('staff', 'POST', '/api/orders', replayInput))
      out.orderByCustomer = brief(await c.req('customer', 'GET', '/api/orders/' + (first.body.order?.id ?? '1')))
      out.orderByOtherCustomer = brief(await c.req('othercustomer', 'GET', '/api/orders/' + (first.body.order?.id ?? '1')))
      return out
    },
  },
  {
    name: 'units-mirror',
    fn: async c => {
      const out = {}
      const mirror = { base: c.stack.mirror }
      for (const [label, item] of [
        ['unit7', { product_id: 1, quantity: 2, unit_id: 7 }],
        ['unit6', { product_id: 1, quantity: 2, unit_id: 6 }],
        ['unitNone', { product_id: 1, quantity: 2 }],
        ['unitBad', { product_id: 1, quantity: 2, unit_id: 424242 }],
      ]) {
        out[label] = brief(await c.req('staff', 'POST', '/api/quote', { ...orderInput(2), items: [item] }, mirror))
      }
      out.mainUnit7 = brief(await c.req('staff', 'POST', '/api/quote', { ...orderInput(2), items: [{ product_id: 1, quantity: 2, unit_id: 7 }] }))
      // 镜像下单带 4637 快照行（base_quantity），供 contract-write 4637 外发比对复用同一单
      const input = { ...orderInput(2), items: [{ product_id: 1, quantity: 2, unit_id: 7 }] }
      const q = await c.req('staff', 'POST', '/api/quote', input, mirror)
      const created = await c.req('staff', 'POST', '/api/sales-contracts', { ...input, expected: q.body }, mirror)
      out.mirrorContractOrder = brief(created)
      out.mirrorOrderId = created.body.order?.id ?? null
      return out
    },
  },
  {
    name: 'draft-lifecycle',
    fn: async c => {
      const out = {}
      const id = randomUUID()
      const path = '/api/order-drafts/' + id
      const draft = {
        customer_id: 1, customer_name: '禾川商贸（模拟）', address: '测试地址',
        logistics_company: '顺丰速运', delivery_method: 'delivery', remark: '', items: [{ product_id: 1, quantity: 10, name: '荞麦窝窝头', code: 'DEMO-001', unit: '箱' }],
      }
      const save = (revision, data = draft, role = 'staff') => c.req(role, 'PUT', path, { revision, draft: data })
      out.save1 = brief(await save(null))
      const saved = out.save1.body
      out.adminRead404 = brief(await c.req('admin', 'GET', path))
      out.customerList403 = brief(await c.req('customer', 'GET', '/api/order-drafts'))
      out.wrongOwnerPut409 = brief(await save(saved.revision, draft, 'admin'))
      const race = await Promise.all([
        save(saved.revision, { ...draft, remark: '窗口一' }),
        save(saved.revision, { ...draft, remark: '窗口二' }),
      ])
      out.raceStatuses = race.map(r => r.status).sort()
      const current = await c.req('staff', 'GET', path)
      // 竞态赢家不确定：只存确定性字段，赢家备注不进比对面
      out.current = { status: current.status, revision: current.body?.revision ?? null, item_count: current.body?.draft?.items?.length ?? current.body?.item_count ?? null }
      out.discardStaleRevision409 = brief(await c.req('staff', 'DELETE', path + '/' + saved.revision))
      out.list = brief(await c.req('staff', 'GET', '/api/order-drafts'))
      const order = { request_id: randomUUID(), customer_id: 1, header: { invoice_type: '模拟票据', invoice_tax_rate: 13, date: '2026-12-02' }, items: [{ product_id: 1, quantity: 10 }] }
      const quote = await c.req('staff', 'POST', '/api/quote', order)
      out.consume = brief(await c.req('staff', 'POST', '/api/orders', { ...order, draft: { id, revision: current.body.revision }, expected: quote.body }))
      out.draftGoneAfterSubmit = brief(await c.req('staff', 'GET', path))
      out.consumeReplay = brief(await c.req('staff', 'POST', '/api/orders', { ...order, draft: { id, revision: current.body.revision }, expected: quote.body }))
      return out
    },
  },
  {
    name: 'order-lifecycle',
    fn: async c => {
      const out = {}
      const input = orderInput(10)
      const q = await c.req('staff', 'POST', '/api/quote', input)
      const created = await c.req('staff', 'POST', '/api/orders', { ...input, expected: q.body })
      out.created = brief(created)
      const id = created.body.order?.id
      out.detailStaff = brief(await c.req('staff', 'GET', '/api/orders/' + id))
      out.actionBadVerb = brief(await c.req('staff', 'POST', `/api/orders/${id}/actions`, 'frobnicate'))
      // 先退回（pending 态）：approve 会触发合同写入，须在退回/重提序列之后验证
      out.returnByAdmin = brief(await c.req('admin', 'POST', `/api/orders/${id}/actions`, 'return'))
      const returned = out.returnByAdmin.body.order
      out.approveReturned = brief(await c.req('admin', 'POST', `/api/orders/${id}/actions`, 'approve'))
      const reviseInput = { ...orderInput(20), request_id: randomUUID() }
      const rq = await c.req('staff', 'POST', '/api/quote', reviseInput)
      out.resubmitStaleQuote409 = brief(await c.req('staff', 'POST', `/api/orders/${id}/resubmit`, { return_revision: returned.return_revision, input: { ...reviseInput, expected: q.body } }))
      const payload = { return_revision: returned.return_revision, input: { ...reviseInput, expected: rq.body } }
      const race = await Promise.all([c.req('staff', 'POST', `/api/orders/${id}/resubmit`, payload), c.req('staff', 'POST', `/api/orders/${id}/resubmit`, payload)])
      // 并发重提：赢家响应确定、败者 409；只存状态与确定性字段（完整体含事件动态值，不进比对面）
      out.resubmitRace = race.map(r => ({
        status: r.status, state: r.body?.order?.state ?? null,
        total_cents: r.body?.order?.total_cents ?? r.body?.snapshot?.total_cents ?? null,
        hasNumber: Boolean(r.body?.order?.number),
      })).sort((x, y) => x.status - y.status)
      out.returnAgain = brief(await c.req('admin', 'POST', `/api/orders/${id}/actions`, 'return'))
      out.cancel = brief(await c.req('admin', 'POST', `/api/orders/${id}/actions`, 'cancel'))
      out.cancelAgain = brief(await c.req('admin', 'POST', `/api/orders/${id}/actions`, 'cancel'))
      // 并发 approve 同一单：状态集合比对（谁赢不确定，排序后比）
      const second = orderInput(1)
      const q2 = await c.req('staff', 'POST', '/api/quote', second)
      const created2 = await c.req('staff', 'POST', '/api/orders', { ...second, expected: q2.body })
      const id2 = created2.body.order?.id
      const conc = await Promise.all(Array.from({ length: 3 }, () => c.req('admin', 'POST', `/api/orders/${id2}/actions`, 'approve')))
      out.concurrentApproveStatuses = conc.map(r => r.status).sort()
      out.detail2 = brief(await c.req('admin', 'GET', '/api/orders/' + id2))
      out.deleteApproved409or200 = brief(await c.req('admin', 'DELETE', '/api/orders/' + id2))
      out.fulfillmentGet = brief(await c.req('staff', 'GET', `/api/orders/${id2}/fulfillment`))
      out.fulfillmentRefresh = brief(await c.req('staff', 'POST', `/api/orders/${id2}/fulfillment/refresh-shipment`, {}))
      return out
    },
  },
  {
    name: 'money-rules-admin',
    fn: async c => {
      const out = {}
      const adm = 'admin'
      out.rulesList = brief(await c.req(adm, 'GET', '/api/admin/rules'))
      out.defaultRules = brief(await c.req(adm, 'GET', '/api/admin/default-rules'))
      out.freightList = brief(await c.req(adm, 'GET', '/api/admin/freight'))
      out.freightManual = brief(await c.req(adm, 'GET', '/api/admin/freight/manual'))
      out.freightPut = brief(await c.req(adm, 'PUT', '/api/admin/freight/1/1', { unit_cents: 250 }))
      out.freightPutBad = brief(await c.req(adm, 'PUT', '/api/admin/freight/1/1', { unit_cents: -5 }))
      out.freightList2 = brief(await c.req(adm, 'GET', '/api/admin/freight'))
      out.freightDelete = brief(await c.req(adm, 'DELETE', '/api/admin/freight/1/1'))
      out.freightAdoptMissing = brief(await c.req(adm, 'POST', '/api/admin/freight/manual/999999/adopt', {}))
      const tmpl = await c.req(adm, 'GET', '/api/admin/freight/import/template')
      out.freightTemplate = { status: tmpl.status, body: typeof tmpl.body === 'string' ? tmpl.body.slice(0, 400) : brief(tmpl).body }
      out.freightImportPreviewBad = brief(await c.req(adm, 'POST', '/api/admin/freight/import/preview', { content: '坏表头\n1,2' }))
      out.rebateTypes = brief(await c.req(adm, 'GET', '/api/admin/rebate-types'))
      out.rebateTypeAdd = brief(await c.req(adm, 'POST', '/api/admin/rebate-types', { name: '差分返利种类' }))
      out.rebateTypeAddDup = brief(await c.req(adm, 'POST', '/api/admin/rebate-types', { name: '差分返利种类' }))
      const typeId = out.rebateTypeAdd.body?.id ?? 1
      out.rebateSave = brief(await c.req(adm, 'POST', '/api/admin/rebate-rules', { scope: 'customer_product', customer_id: 1, product_id: 1, type_id: typeId, rate_bps: 500 }))
      out.rebateSaveBadScope = brief(await c.req(adm, 'POST', '/api/admin/rebate-rules', { scope: 'nope', type_id: typeId, rate_bps: 1 }))
      out.rebateList = brief(await c.req(adm, 'GET', '/api/admin/rebate-rules'))
      const rid = out.rebateSave.body?.id
      if (rid) out.rebateDelete = brief(await c.req(adm, 'DELETE', '/api/admin/rebate-rules/' + rid))
      out.giftSave = brief(await c.req(adm, 'POST', '/api/admin/gift-rules', { scope: 'all', product_id: 1, tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2, label: '差分买10赠2', repeat: true, max_uses: null }] }))
      out.giftList = brief(await c.req(adm, 'GET', '/api/admin/gift-rules'))
      const gid = out.giftSave.body?.id
      if (gid) out.giftDelete = brief(await c.req(adm, 'DELETE', '/api/admin/gift-rules/' + gid))
      out.categoryRule = brief(await c.req(adm, 'POST', '/api/admin/default-rules/category', { category: '经销商', rate_bps: 260 }))
      out.productRule = brief(await c.req(adm, 'POST', '/api/admin/default-rules/product/1', { tiers: [] }))
      out.customerPoliciesGet = brief(await c.req(adm, 'GET', '/api/admin/customer-policies/1'))
      out.staffRules403 = brief(await c.req('staff', 'GET', '/api/admin/rules'))
      out.customerRules403 = brief(await c.req('customer', 'GET', '/api/admin/rebate-rules'))
      // 以差分运费验证 quote：设 250 分/单位后试算应含运费
      await c.req(adm, 'PUT', '/api/admin/freight/1/1', { unit_cents: 250 })
      out.quoteWithFreight = brief(await c.req('staff', 'POST', '/api/quote', orderInput(10)))
      await c.req(adm, 'DELETE', '/api/admin/freight/1/1')
      return out
    },
  },
  {
    name: 'policy-import',
    fn: async c => {
      const out = {}
      const adm = 'admin'
      const mirror = { base: c.stack.mirror }
      const acct = u => Buffer.from(u).toString('base64url')
      const hdrOk = { headers: { 'X-Policy-Expected-Account': acct('admin') } }
      const hdrBad = { headers: { 'X-Policy-Expected-Account': acct('someone-else') } }
      const pickReceipt = r => ({
        status: r.status, code: r.body?.code ?? null,
        receipt: r.body?.status ? { status: r.body.status, code: r.body.code, count: r.body.count, created: r.body.created, overwritten: r.body.overwritten, unchanged: r.body.unchanged, issues: r.body.issues } : null,
        error: r.body?.error ?? null,
      })
      const tmpl = await c.req(adm, 'GET', '/api/admin/policy-import/customer-policies/template')
      out.template = { status: tmpl.status, body: typeof tmpl.body === 'string' ? tmpl.body : brief(tmpl).body }
      const cols = String(tmpl.body).replace(/^\ufeff/, '').split(/\r?\n/)[0].split(',')
      const row = ['禾川商贸（模拟）', '荞麦窝窝头', '箱', '', '3', '10', '2', '箱', '0.5']
      while (row.length < cols.length) row.push('')
      const csv = '\ufeff' + cols.join(',') + '\r\n' + row.join(',') + '\r\n'
      // 分阶段导入账号头（X-Policy-Expected-Account = base64url-nopad(用户名)）：
      // 缺失 409 required、错配 409 mismatch 且不写批次；单位字典在镜像实例，故走镜像基线
      out.previewNoHeader = pickReceipt(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/preview', { csv }, { ...mirror }))
      out.previewBadHeader = pickReceipt(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/preview', { csv }, { ...mirror, ...hdrBad }))
      const pv = await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/preview', { csv }, { ...mirror, ...hdrOk })
      out.previewOk = {
        status: pv.status, actor: pv.body?.actor, kind: pv.body?.kind,
        row_count: pv.body?.row_count, count: pv.body?.count, created: pv.body?.created,
        overwritten: pv.body?.overwritten, unchanged: pv.body?.unchanged,
        issues: (pv.body?.issues ?? []).map(i => ({ line: i.line, field: i.field, code: i.code })),
        hasToken: typeof pv.body?.preview_token === 'string', tokenLen: pv.body?.preview_token?.length ?? 0,
      }
      out.previewBadKind = pickReceipt(await c.req(adm, 'POST', '/api/admin/policy-import/nope/preview', { csv }, { ...mirror, ...hdrOk }))
      const token = pv.body?.preview_token
      const batchId = randomUUID()
      const confirmBody = { csv, preview_token: token, batch_id: batchId }
      out.confirmBadHeader = pickReceipt(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/confirm', confirmBody, { ...mirror, ...hdrBad }))
      out.statusAfterBadHeader = pickReceipt(await c.req(adm, 'GET', `/api/admin/policy-import/customer-policies/batches/${batchId}`, undefined, { ...mirror, ...hdrOk }))
      out.confirmOk = pickReceipt(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/confirm', confirmBody, { ...mirror, ...hdrOk }))
      out.confirmReplay = pickReceipt(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/confirm', confirmBody, { ...mirror, ...hdrOk }))
      const tampered = typeof token === 'string' ? token.replace(/^./, token[0] === 'a' ? 'b' : 'a') : '0'.repeat(64)
      out.confirmTamperedToken = pickReceipt(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/confirm', { csv, preview_token: tampered, batch_id: randomUUID() }, { ...mirror, ...hdrOk }))
      out.batchStatus = pickReceipt(await c.req(adm, 'GET', `/api/admin/policy-import/customer-policies/batches/${batchId}`, undefined, { ...mirror, ...hdrOk }))
      out.batchStatusWrongAccount = pickReceipt(await c.req(adm, 'GET', `/api/admin/policy-import/customer-policies/batches/${batchId}`, undefined, { ...mirror, ...hdrBad }))
      const closeId = randomUUID()
      out.batchCloseFresh = pickReceipt(await c.req(adm, 'POST', `/api/admin/policy-import/customer-policies/batches/${closeId}/close`, {}, { ...mirror, ...hdrOk }))
      out.batchCloseAgain = pickReceipt(await c.req(adm, 'POST', `/api/admin/policy-import/customer-policies/batches/${closeId}/close`, {}, { ...mirror, ...hdrOk }))
      out.rulesAfterImport = brief(await c.req(adm, 'GET', '/api/admin/rebate-rules', undefined, mirror))
      out.importDirect = brief(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies', { csv }))
      const xlsx = await c.req(adm, 'GET', '/api/admin/policy-import/customer-policies/template.xlsx')
      out.templateXlsx = xlsx.body instanceof Uint8Array || Buffer.isBuffer(xlsx.body)
        ? { status: xlsx.status, entries: xlsxDigest(xlsx.body) } : brief(xlsx)
      out.parseXlsxGarbage = brief(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/parse-xlsx', 'not-a-zip'))
      out.batchMissing = brief(await c.req(adm, 'GET', '/api/admin/policy-import/customer-policies/batches/999999'))
      out.batchCloseMissing = brief(await c.req(adm, 'POST', '/api/admin/policy-import/customer-policies/batches/999999/close', {}))
      return out
    },
  },
  {
    name: 'personnel-settings',
    fn: async c => {
      const out = {}
      out.settings = brief(await c.req('admin', 'GET', '/api/admin/zhibang-settings'))
      out.advanced = brief(await c.req('admin', 'GET', '/api/admin/zhibang-settings/advanced'))
      out.accounts = brief(await c.req('admin', 'GET', '/api/personnel/accounts'))
      out.createReviewer = brief(await c.req('admin', 'POST', '/api/personnel/accounts', { role: 'review_finance', username: 'parity-reviewer' }))
      out.createDup = brief(await c.req('admin', 'POST', '/api/personnel/accounts', { role: 'review_finance', username: 'parity-reviewer' }))
      out.createCustomer = brief(await c.req('admin', 'POST', '/api/personnel/accounts', { role: 'customer', username: 'parity-cust', customer_id: 1, password: 'parity-cust-pw' }))
      out.resetPassword = brief(await c.req('admin', 'POST', '/api/personnel/accounts/parity-cust/password', { password: 'parity-cust-pw2' }))
      const custLogin = await c.raw('POST', '/api/auth/login', { username: 'parity-cust', password: 'parity-cust-pw2' })
      out.customerRelogin = brief(custLogin)
      out.members = brief(await c.req('admin', 'GET', '/api/admin/members'))
      out.staffAccounts403 = brief(await c.req('staff', 'GET', '/api/personnel/accounts'))
      out.deleteParityCust = brief(await c.req('admin', 'DELETE', '/api/personnel/accounts/parity-cust'))
      out.deleteMissing = brief(await c.req('admin', 'DELETE', '/api/personnel/accounts/nobody-parity'))
      return out
    },
  },
  {
    name: 'contract-write',
    fn: async c => {
      const out = {}
      const input = {
        ...orderInput(10, { logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点', remark: '差分合同备注' }),
        header: { invoice_type: '模拟业务票据', invoice_tax_rate: 13, date: '2026-12-02', department: '销售一部', salesperson: 'mock', recipient: '张三', recipient_phone: '13800000000', discount_mode: 'amount', discount_value: 1000 },
      }
      const q = await c.req('staff', 'POST', '/api/quote', input)
      out.quote = brief(q)
      const created = await c.req('staff', 'POST', '/api/sales-contracts', { ...input, expected: q.body })
      out.created = brief(created)
      const id = created.body.order?.id
      out.previewDelivery = brief(await c.req('staff', 'GET', `/api/orders/${id}/contract-preview`))
      out.lookup = brief(await c.req('staff', 'GET', `/api/orders/${id}/contract-lookup`))
      out.detail = brief(await c.req('staff', 'GET', `/api/orders/${id}`))
      // 自提单不写 4023
      const pickup = { ...orderInput(1), logistics_company: '顺丰速运', delivery_method: 'pickup' }
      const pq = await c.req('staff', 'POST', '/api/quote', pickup)
      const pCreated = await c.req('staff', 'POST', '/api/sales-contracts', { ...pickup, expected: pq.body })
      out.pickupCreated = brief(pCreated)
      out.previewPickup = brief(await c.req('staff', 'GET', `/api/orders/${pCreated.body.order?.id}/contract-preview`))
      // mock 侧外发载荷（本场景最后一次写入）由 run.mjs 统一快照进 mockState
      return out
    },
  },
  {
    name: 'bridge-retry-drop',
    fn: async c => {
      const out = {}
      await c.stack.mockState.setDropNextAdd(true)
      const input = orderInput(10, { logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点' })
      const q = await c.req('staff', 'POST', '/api/quote', input)
      const created = await c.req('staff', 'POST', '/api/sales-contracts', { ...input, expected: q.body })
      // 掉响应后首单状态可能停在不确定态（时序相关）；再调一次 contract-submit 收敛到确定终态后比对
      const id = created.body.order?.id
      const resumed = id ? await c.req('staff', 'POST', `/api/orders/${id}/contract-submit`, {}) : null
      out.created = { status: created.status, state: created.body?.order?.state ?? null, contractSubmitted: created.body?.order?.contract_submitted ?? null }
      out.resumed = resumed ? { status: resumed.status, state: resumed.body?.order?.state ?? null, hasZhibangId: Boolean(resumed.body?.order?.zhibang_id) } : null
      out.detail = brief(await c.req('staff', 'GET', `/api/orders/${id}`))
      await c.stack.mockState.setDropNextAdd(false)
      return out
    },
  },
  {
    name: 'reports-exports',
    fn: async c => {
      const out = {}
      const urls = [
        '/api/orders', '/api/orders?state=approved', '/api/orders?customer_id=1',
        '/api/gifts', '/api/reports/gifts', '/api/rebates',
        '/api/orders?page=999999&per_page=20', '/api/rebates?month=2026-12',
      ]
      for (const role of ['admin', 'staff', 'customer']) {
        out[role] = {}
        for (const u of urls) {
          const r = await c.req(role, 'GET', u)
          // 列表在同刻时间戳下排序不保证稳定（同秒行序），且行含每侧不同的动态 ID：
          // 先剥离动态字段再排序比对内容集合
          if (Array.isArray(r.body)) {
            const strip = v => {
              if (Array.isArray(v)) return v.map(strip)
              if (v && typeof v === 'object') {
                const o = {}
                for (const [k, x] of Object.entries(v)) {
                  if (/(^|_)(id|no|number|at|time|hash|token)$/i.test(k) || /_id$/.test(k)) continue
                  o[k] = strip(x)
                }
                return o
              }
              return v
            }
            r.body = r.body.map(strip).sort((x, y) => JSON.stringify(x) < JSON.stringify(y) ? -1 : 1)
          }
          out[role][u] = brief(r)
        }
      }
      const xlsx = async (name, url, role = 'admin') => {
        const r = await c.req(role, 'GET', url)
        if (process.env.PARITY_DUMP_XLSX && (Buffer.isBuffer(r.body) || r.body instanceof Uint8Array)) {
          const { writeFileSync } = await import('node:fs')
          writeFileSync(`/tmp/opencode/parity-${c.stack.label}-${name}.xlsx`, r.body)
        }
        out[name] = Buffer.isBuffer(r.body) || r.body instanceof Uint8Array
          ? { status: r.status, contentType: (r.headers['content-type'] ?? '').split(';')[0], entries: xlsxDigest(r.body) }
          : brief(r)
      }
      await xlsx('ordersExport', '/api/orders/export')
      await xlsx('giftsExport', '/api/gifts/export')
      await xlsx('rebatesExport', '/api/rebates/export')
      await xlsx('monthEndExport', '/api/month-end/export')
      await xlsx('ordersExportCustomer', '/api/orders/export', 'customer')
      return out
    },
  },
  {
    name: 'price-schemes',
    fn: async c => {
      const out = {}
      out.listMain = brief(await c.req('staff', 'GET', '/api/price-schemes'))
      out.refreshStaff = brief(await c.req('staff', 'POST', '/api/price-schemes/refresh', {}))
      out.listAfterRefresh = brief(await c.req('staff', 'GET', '/api/price-schemes'))
      out.mirrorList = brief(await c.req('staff', 'GET', '/api/price-schemes', undefined, { base: c.stack.mirror }))
      return out
    },
  },
]

// 旧库场景只在 legacy 栈上跑（第三对栈，主库预置到 0017 再启动）。
export const LEGACY_SCENARIOS = [
  {
    name: 'legacy-db-migration',
    fn: async c => {
      const out = {}
      out.rules = brief(await c.req('admin', 'GET', '/api/admin/rules'))
      out.rebates = brief(await c.req('admin', 'GET', '/api/admin/rebate-rules'))
      out.gifts = brief(await c.req('admin', 'GET', '/api/admin/gift-rules'))
      out.quoteLegacy = brief(await c.req('staff', 'POST', '/api/quote', { ...orderInput(10), customer_id: 1 }))
      return out
    },
  },
]
