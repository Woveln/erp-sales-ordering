import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { historyId, root } from './stack.mjs'
import { ROUTES, probePath } from './routes.mjs'
import { digest } from './normalize.mjs'
import { policyImport } from './import.mjs'
import { contracts } from './contracts.mjs'
import { flows } from './flows.mjs'

async function session(client) {
  assert.equal((await client.get('health', null, '/api/health')).status, 'ok')
  await client.get('anon', null, '/api/auth/session', 401)
  await client.post('wrong', null, '/api/auth/login', { username: 'admin', password: 'wrong-password' }, 401)
  for (const actor of ['local', 'staff', 'customer', 'other']) await client.login(actor)
  await client.post('logout', 'other', '/api/auth/logout', {}, 204)
  await client.get('revoked', 'other', '/api/auth/session', 401)
  await client.login('other')
}

async function anonymous(client) {
  for (const route of ROUTES) {
    const publicStatus = { '/api/health': 200, '/api/auth/login': 422, '/api/auth/logout': 204 }
    const expected = route.path.startsWith('/manual') ? 403 : publicStatus[route.path] ?? 401
    await client.request(route.method + route.path, null, route.method, probePath(route), route.method === 'GET' ? undefined : {}, expected)
  }
  await client.get('unknown', null, '/api/__parity_nope__', 404)
}

async function catalog(client) {
  const reads = ['customers', 'customers?customer_id=1', 'products?customer_id=1', 'catalog?kind=products&search=demo-002',
    'invoice-options', 'manual', 'products/units?product_id=1', 'products?customer_id=1&page=999999']
  for (const actor of ['staff', 'customer', 'local']) {
    for (const path of reads) await client.get(actor + path, actor, '/api/' + path)
    for (const path of ['business-type-options', 'logistics-companies', 'rebate-types', 'price-schemes', 'catalog?kind=categories&search=经销', 'catalog?kind=customers&search=c001']) {
      await client.get(actor + path, actor, '/api/' + path, actor === 'customer' ? 403 : 200)
    }
    await client.get(actor + 'other', actor, '/api/products?customer_id=2&product_id=1', actor === 'customer' ? 404 : 200)
    await client.get(actor + 'kind', actor, '/api/catalog?kind=不存在', 400)
    await client.get(actor + 'invalid', actor, '/api/customers?customer_id=abc', 400)
  }
}

async function manual(client) {
  for (const path of ['/', '/index.html', '/manual', '/manual/', '/manual/不存在.png', '/favicon.ico']) {
    await client.get(path, null, path, path.includes('manual') ? 403 : path.endsWith('ico') ? 404 : 200)
  }
}

async function quote(client) {
  const input = client.input(0, 10)
  const path = '/api/quote'
  const normal = await client.post('normal', 'staff', path, input)
  assert.equal(normal.total_cents, 92000)
  assert.equal(normal.lines[1].quantity, 2)
  await client.post('customer', 'customer', path, input)
  for (const [step, item] of [['quantity', { quantity: 0, product_id: 1 }], ['product', { quantity: 1, product_id: 999999 }]]) {
    const invalid = await client.post(step, 'staff', path, client.input(1, 1, { items: [item] }))
    assert.equal(invalid.line_errors.length, 1)
  }
  await client.post('unknown', 'staff', path, { ...input, customer_id: 999999 }, 400)
  const terms = { reason: '差分手工条款原因', prices: [{ product_id: 1, price_cents: 8000 }], gifts: [{ product_id: 2, quantity: 3, source_product_id: 1 }] }
  await client.post('reason', 'staff', path, { ...input, manual_terms: { ...terms, reason: '' } }, 400)
  input.manual_terms = terms
  const created = await client.create('manual', input, 'staff')
  assert.equal(created.order.total_cents, 80000)
  const expected = client.http['manual-quote'].body
  await client.post('stale', 'staff', '/api/orders', { ...input, request_id: client.plan[2], expected: { ...expected, total_cents: 1 } }, 409)
  const replay = await client.post('repeat', 'staff', '/api/orders', { ...input, expected })
  assert.deepEqual(replay.order, created.order)
  const detail = '/api/orders/' + created.order.id
  await client.get('visible', 'customer', detail)
  await client.get('hidden', 'other', detail, 404)
  await client.post('staff-review', 'staff', detail + '/actions', 'approve', 403)
  await client.post('local-review', 'local', detail + '/actions', 'approve', 403)
  assert.equal(client.checkpoint('pending').orders.length, 1)
}

async function drafts(client) {
  const id = client.plan[0]
  const path = '/api/order-drafts/' + id
  const draft = { customer_id: 1, customer_name: '禾川商贸（模拟）', address: '测试地址', logistics_company: '顺丰速运',
    delivery_method: 'delivery', remark: '', items: [{ product_id: 1, quantity: 10, name: '荞麦窝窝头', code: 'DEMO-001', unit: '箱' }] }
  const save = (step, revision, status, actor = 'staff') => client.request(step, actor, 'PUT', path, { revision, draft }, status)
  const first = (await save('first', null)).body
  assert.equal(first.id, id)
  await client.get('not-owner', 'local', path, 404)
  await client.get('forbidden', 'customer', '/api/order-drafts', 403)
  await save('wrong-owner', first.revision, 409, 'local')
  const current = (await save('edit', first.revision)).body
  await save('stale', first.revision, 409)
  assert.equal((await client.get('current', 'staff', path)).revision, current.revision)
  await client.request('discard-stale', 'staff', 'DELETE', `${path}/${first.revision}`, undefined, 409)
  await client.get('list', 'staff', '/api/order-drafts')
  const input = client.input(1, 10)
  const reference = { id, revision: current.revision }
  await client.create('consume', input, 'staff', false, reference)
  await client.get('consumed', 'staff', path, 404)
  await client.post('replay', 'staff', '/api/orders', { ...input, draft: reference, expected: client.http['consume-quote'].body })
}

async function orders(client) {
  const { order } = await client.create('create', client.input(0, 10), 'staff')
  const path = `/api/orders/${order.id}`
  const action = (step, verb, status) => client.post(step, 'local', path + '/actions', verb, status)
  await client.get('detail', 'staff', path)
  await action('invalid', 'frobnicate', 422)
  const returned = await action('return', 'return')
  assert.equal(returned.order.state, 'returned')
  const input = client.input(1, 20)
  const expected = await client.post('reprice', 'staff', '/api/quote', input)
  const resubmit = (step, price, status) => client.post(step, 'staff', path + '/resubmit', {
    return_revision: returned.order.return_revision, input: { ...input, expected: price },
  }, status)
  await resubmit('stale', client.http['create-quote'].body, 409)
  const revised = await resubmit('revise', expected)
  assert.equal(revised.order.number, order.number)
  assert.equal(revised.order.total_cents, 184000)
  await resubmit('repeat', expected)
  await action('again', 'return')
  await action('cancel', 'cancel')
  await action('cancel-again', 'cancel', 409)
  const second = await client.create('other', client.input(2, 1), 'staff')
  await client.request('delete', 'local', 'DELETE', '/api/orders/' + second.order.id)
  await client.get('gone', 'staff', '/api/orders/' + second.order.id, 404)
}

async function personnel(client) {
  const accounts = '/api/personnel/accounts'
  for (const path of [accounts, '/api/admin/zhibang-settings', '/api/admin/zhibang-settings/advanced', '/api/admin/members']) await client.get(path, 'local', path)
  await client.get('denied', 'staff', accounts, 403)
  const reviewer = { role: 'review_finance', username: 'mock' }
  await client.post('reviewer', 'local', accounts, reviewer, 201)
  await client.post('duplicate', 'local', accounts, reviewer, 409)
  client.cookies.delete('staff')
  await client.get('finance-denied', 'finance', accounts, 403)
  await client.request('remove', 'local', 'DELETE', accounts + '/othercustomer', undefined, 204)
  const customer = { role: 'customer', username: 'parity-cust', customer_id: 2, customer_name: '南浦食品（模拟）', password: 'parity-cust-pw' }
  await client.post('customer', 'local', accounts, customer, 201)
  await client.post('reset', 'local', accounts + '/parity-cust/password', { password: 'parity-cust-pw2' }, 204)
  await client.login('reset')
  await client.request('delete', 'local', 'DELETE', accounts + '/parity-cust', undefined, 204)
  await client.request('missing', 'local', 'DELETE', accounts + '/parity-cust', undefined, 404)
}

async function rules(client) {
  for (const path of ['default-rules', 'freight', 'freight/manual', 'freight/import/template', 'rebate-types', 'customer-policies/1']) await client.get(path, 'local', '/api/admin/' + path)
  assert.equal((await client.get('baseline', 'local', '/api/admin/rules', 500)).error, '数据库操作失败')
  await client.get('staff', 'staff', '/api/admin/rules', 403)
  await client.get('customer', 'customer', '/api/admin/rebate-rules', 403)
  const freight = '/api/admin/freight/1/1'
  await client.request('save', 'local', 'PUT', freight, { unit_cents: 250 })
  await client.request('bad', 'local', 'PUT', freight, { unit_cents: -5 }, 400)
  const priced = await client.post('quote', 'staff', '/api/quote', client.input(0, 10))
  assert.equal(priced.freight_cents, 3000)
  await client.request('clear', 'local', 'DELETE', freight, undefined, 204)
  await client.post('unknown', 'local', '/api/admin/freight/manual/999999/adopt', {}, 404)
  await client.post('bad-csv', 'local', '/api/admin/freight/import/preview', { content: '坏表头\n1,2' }, 400)
  const type = await client.post('add', 'local', '/api/admin/rebate-types', { name: '差分返利种类' })
  await client.post('dup', 'local', '/api/admin/rebate-types', { name: type.name }, 400)
  for (const [kind, rule] of Object.entries({
    rebate: { scope: 'customer_product', customer_id: 1, product_id: 1, type_id: type.id, rate_bps: 500 },
    gift: { scope: 'all', product_id: 1, tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2, label: '差分买10赠2', repeat: true, max_uses: null }] },
  })) {
    const path = `/api/admin/${kind}-rules`
    const saved = await client.post(kind, 'local', path, rule)
    assert.ok((await client.get(kind + '-list', 'local', path)).some(row => row.id === saved.id))
    await client.request(kind + '-remove', 'local', 'DELETE', path + '/' + saved.id, undefined, 204)
  }
}

async function prices(client) {
  const path = '/api/price-schemes'
  await client.get('list', 'staff', path)
  await client.post('deny', 'staff', path + '/refresh', {}, 403)
  await client.post('mock-sync', 'local', path + '/refresh', {}, 502)
  await client.get('after', 'staff', path)
}

async function legacy(client) {
  const before = client.before
  assert.equal(before._sqlx_migrations.length, 17)
  const first = client.checkpoint('migrated')
  const migrations = join(root, 'migrations')
  const files = readdirSync(migrations).filter(name => name.endsWith('.sql')).sort()
  assert.equal(files.length, 24)
  assert.deepEqual(first._sqlx_migrations.map(row => [row.version, row.success, row.checksum.blob]), files.map((file, index) =>
    [index + 1, 1, digest(createHash('sha384').update(readFileSync(join(migrations, file))).digest())]))
  for (const table of ['orders', 'accounts', 'order_events', 'contract_exports', 'product_gift_defaults', 'customer_category_rebates', 'customer_product_rules']) assert.deepEqual(first[table], before[table])
  assert.deepEqual(first.rebate_rules.map(row => row.rate_bps).sort(), [250, 300])
  assert.deepEqual(first.gift_rules_v2.map(row => row.tiers_json[0].buy_quantity).sort(), [5, 7])
  for (const rule of [...first.rebate_rules, ...first.gift_rules_v2]) assert.equal(rule.source, 'migration')
  assert.deepEqual(first.legacy_rule_records.map(row => row.source_table).sort(), ['customer_category_rebates', 'customer_product_rules', 'product_gift_defaults', 'rebate_types'])
  const old = await client.get('history', 'customer', '/api/orders/' + historyId)
  assert.equal(old.order.total_cents, 8638)
  assert.deepEqual(old.snapshot.lines.map(row => [row.quantity, row.gift]), [[3, false], [4, false], [2, true]])
  const created = await client.create('new', client.input(0, 10), 'staff')
  assert.equal(created.snapshot.rebate_cents, 2760)
  const saved = client.checkpoint('saved')
  for (const rollback of [false, true]) {
    await client.stack.restart(false, rollback ? client.stack.ref : client.stack.bin, rollback)
    client.cookies.clear()
    assert.deepEqual(client.checkpoint(rollback ? 'rollback' : 'restart'), saved)
    const detail = await client.get('reread-' + rollback, 'staff', '/api/orders/' + created.order.id)
    assert.deepEqual(detail.snapshot, created.snapshot)
    assert.deepEqual(await client.get('history-' + rollback, 'customer', '/api/orders/' + historyId), old)
  }
  client.evidence.migration = { from: 17, to: 24, oldTotal: old.order.total_cents, newTotal: created.order.total_cents, restart: true, rollback: true }
}

export const scenarios = {
  ...flows,
  ...contracts,
  'policy-import': { fn: policyImport, mirror: true },
  'health-session': { role: 'staff', fn: session },
  'unauth-probe': { fn: anonymous },
  'catalog-reads': { role: 'staff', fn: catalog },
  'manual-static': { fn: manual },
  'quote-basic': { role: 'staff', fn: quote },
  'draft-lifecycle': { role: 'staff', fn: drafts },
  'order-lifecycle': { role: 'staff', fn: orders },
  'money-rules-admin': { role: 'staff', fn: rules },
  'personnel-settings': { role: 'staff', fn: personnel },
  'price-schemes': { role: 'staff', fn: prices },
  'legacy-db-migration': { legacy: true, fn: legacy },
}
