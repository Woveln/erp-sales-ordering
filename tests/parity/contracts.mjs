import assert from 'node:assert/strict'
import { paths, mockContractFields } from '../../mock/zhibang.mjs'
import { dumpDb } from './normalize.mjs'

const field = id => 'sysIcusIInheritIdIidI' + id
const money = cents => cents == null ? '' : (cents / 100).toFixed(2)
const delivery = { logistics_company: '顺丰速运', delivery_method: 'delivery', address: '苏州模拟收货点', freight_mode: '公司承担客户代付' }
const count = events => [events.filter(event => event.path === paths.contractAdd && event.layer === 'mock').length,
  events.filter(event => event.body?.b_f_sv_contractlist).length]
const values = counters => [counters.addCount, counters.detailFieldsWriteCount]

async function observe(client, step, delta, operation) {
  const { stack } = client
  const start = stack.events.length
  const before = values(await stack.hook('counters'))
  const response = await operation()
  const after = values(await stack.hook('counters'))
  const events = stack.events.slice(start)
  if (stack.recordError) throw stack.recordError
  assert.deepEqual(after.map((value, index) => value - before[index]), delta, step)
  assert.deepEqual(count(events), delta)
  assert.equal(events.filter(event => event.layer === 'sales' && event.path === paths.contractAdd).length, delta[0])
  client.evidence[step] = { delta, calls: events.map(event => [event.layer, event.method, event.path.split('?')[0], event.disconnected ? 'disconnect' : event.status]) }
  return { events, response }
}

function checkContract(client, step, { order, snapshot }, quote, events) {
  assert.equal(order.state, 'approved')
  assert.equal(order.zhibang_number, order.number)
  assert.match(order.zhibang_id, /^[1-9]\d*$/)
  assert.equal(order.number, client.orders.get(order.id).number)
  const ord = Number(order.zhibang_id)
  client.keys.create('ord', order.id, ord)
  const db = dumpDb(client.stack.db)
  const link = db.contract_exports.find(row => row.order_id === order.id)
  assert.equal(link.zhibang_id, order.zhibang_id)
  assert.equal(link.zhibang_number, order.number)
  const adds = events.filter(event => event.path === paths.contractAdd)
  assert.equal(adds.length, 2)
  const add = adds[0].body
  assert.deepEqual(add, adds[1].body)
  assert.equal(add.HTId, order.number)
  assert.equal(add.CompanyName, snapshot.customer_name)
  assert.ok(!Object.hasOwn(add, 'Extras') && !Object.hasOwn(add, mockContractFields.businessType))
  assert.equal(Math.round((add[mockContractFields.freightAmount] ?? 0) * 100), snapshot.freight_cents)
  const lines = JSON.parse(add.contractList)
  assert.equal(lines.length, snapshot.lines.length)
  const details = events.filter(event => event.layer === 'mock' && event.path === paths.contractDetail)
  const patches = events.filter(event => event.path === `/v1/contracts/${ord}/detail-fields`)
  const writes = events.filter(event => event.body?.b_f_sv_contractlist)
  assert.deepEqual([details.length, patches.length, writes.length], [2, 1, 1])
  const patch = patches[0], save = writes[0]
  const ordered = [adds[0], adds[1], details[0], patch, save, details[1]].map(event => events.indexOf(event))
  assert.deepEqual(ordered, [...ordered].sort((left, right) => left - right))
  assert.equal(patch.response.report.ord, ord)
  assert.equal(save.body.b_f_sv_htid, order.number)
  assert.match(save.response, /保存成功/)
  const [before, after] = details.map(event => {
    assert.equal(event.body.ord, ord)
    assert.equal(event.response.Data.Htid, order.number)
    assert.equal(Math.round(event.response.Data.Money1 * 100), order.total_cents)
    return event.response.Data.contractlist
  })
  const saved = save.body.b_f_sv_contractlist
  for (const rows of [before, after, patch.body.rows, saved]) assert.equal(rows.length, lines.length)
  const ids = before.map(row => row.Id).sort((left, right) => left - right)
  const rows = []
  for (const [index, line] of lines.entries()) {
    const id = ids[index]
    assert.ok(Number.isSafeInteger(id) && id > 0)
    const original = snapshot.lines[index]
    const detail = quote.lines[index].contract_detail
    client.keys.create('detail', `${order.id}/${original.row_key}`, id)
    const old = before.find(row => row.Id === id)
    const read = after.find(row => row.Id === id)
    const form = saved.find(row => row.id === String(id))
    const request = patch.body.rows.find(row => row.row_id === id)
    assert.equal(form.ord, String(ord))
    assert.equal(original.row_key, quote.lines[index].row_key)
    assert.deepEqual([line.ProductCode, line.Num, Math.round(line.Price * 100), Math.round(line.Concessions * 100)],
      [original.code, original.quantity, original.price_cents, original.discount_cents])
    for (const row of [old, read]) {
      assert.deepEqual([row.Ord, row.Order1, row.num1, row.UnitName, row.priceAfterTax, Number(row.concessions), row.Intro],
        [ord, line.ProductCode, line.Num, line.productUnitName, line.Price, line.Concessions, line.Intro ?? ''])
    }
    const expected = {
      4102: original.business_type ?? (original.gift ? '赠送' : '正常'), 4089: original.discount_policy ?? '',
      4090: money(detail.freight_unit_cents), 4091: money(detail.freight_total_cents),
      4092: money(detail.rebate_unit_cents), 4093: money(detail.rebate_total_cents),
      4088: snapshot.freight_mode ?? '', 4023: snapshot.logistics_company ?? '',
    }
    if (original.base_quantity) expected[4637] = original.base_quantity
    for (const [key, value] of Object.entries(expected)) {
      const column = field(key)
      assert.equal(old[column] ?? '', '', `before ${id} ${key}`)
      assert.equal(key === '4102' ? request.business_type : request.fields[column] ?? '', value, `patch ${id} ${key}`)
      assert.equal(form[column], value, `save ${id} ${key}`)
      assert.equal(read[column], value, `read ${id} ${key}`)
    }
    rows.push({ id, key: original.row_key, quantity: line.Num, price: original.price_cents, discount: original.discount_cents, fields: expected })
  }
  Object.assign(client.evidence[step], { number: order.number, ord, rows, readIds: after.map(row => row.Id), total: order.total_cents })
  return { before, after, add, rows }
}

export async function write(client, step, input, { actor = 'admin', direct = false, drop = false } = {}) {
  const quote = await client.post(step + '-quote', actor, '/api/quote', input)
  assert.ok(quote.lines.length && !quote.line_errors?.length)
  const payload = { ...input, expected: quote }
  const path = '/api/orders/' + input.request_id
  const submit = name => direct ? client.post(name, actor, '/api/sales-contracts', payload, name.endsWith('-lost') ? 409 : 200)
    : client.post(name, actor, path + '/actions', 'approve', name.endsWith('-lost') ? 409 : 200)
  if (!direct) {
    const created = await client.post(step + '-pending', actor, '/api/orders', payload)
    client.bindOrder(created, input, step, 'pending')
  }
  let events = []
  if (drop) {
    await client.stack.hook('drop-next-add', true)
    try {
      const lost = await observe(client, step + '-lost', [1, 0], () => submit(step + '-lost'))
      events = lost.events
      assert.match(lost.response.error, /状态待确认/)
      assert.equal(events.find(event => event.layer === 'mock' && event.path === paths.contractAdd).disconnected, true)
      assert.equal(events.find(event => event.layer === 'sales' && event.path === paths.contractAdd).status, 502)
      const pending = await client.get(step + '-uncertain', actor, path)
      if (direct) client.bindOrder(pending, input, step, 'approved')
      assert.equal(pending.order.state, direct ? 'approved' : 'pending')
      assert.equal(pending.order.zhibang_id, null)
      assert.equal(pending.order.contract_submitted, true)
      client.checkpoint(step + '-uncertain')
    } finally { await client.stack.hook('drop-next-add', false) }
  }
  const completed = await observe(client, step, [drop ? 0 : 1, 1], () => submit(step))
  if (direct && !drop) client.bindOrder(completed.response, input, step, 'approved')
  const { order } = completed.response
  assert.equal(order.id, input.request_id)
  const first = completed.events.find(event => event.layer === 'sales' && /contract/i.test(event.path))
  assert.equal(first.path, paths.contractList)
  assert.equal(first.body.datas.find(item => item.id === 'htbh').val, order.number)
  if (drop) assert.deepEqual(first.response.body.source.table.rows[0].slice(0, 2), [Number(order.zhibang_id), order.number])
  const saved = await client.get(step + '-read', actor, path)
  assert.deepEqual(saved.order, order)
  const proof = checkContract(client, step, saved, quote, events.concat(completed.events))
  return { ...saved, ...proof, quote }
}

async function contract(client) {
  const input = client.input(0, 10, { ...delivery, remark: '差分合同备注' })
  Object.assign(input.header, { department: '销售一部', salesperson: 'mock', recipient: '张三', recipient_phone: '13800000000', discount_mode: 'amount', discount_value: 1000 })
  input.items[0].freight_unit_cents = 125
  const result = await write(client, 'delivery', input, { direct: true })
  assert.deepEqual([result.order.total_cents, result.snapshot.freight_cents, result.rows.length], [91000, 1250, 2])
  const path = '/api/orders/' + result.order.id
  await client.get('preview', 'admin', path + '/contract-preview')
  const found = await client.get('lookup', 'admin', path + '/contract-lookup')
  assert.equal(found.id, result.order.zhibang_id)
  await client.post('existing-link', 'admin', path + '/contract-link', { number: result.order.number })
  await client.post('other-link', 'admin', path + '/contract-link', { number: 'WRONG' }, 409)
  const pickup = await write(client, 'pickup', client.input(1, 1, { logistics_company: '顺丰速运', delivery_method: 'pickup' }), { direct: true })
  assert.equal(pickup.rows[0].fields[4023], '')
  const sample = await write(client, 'sample', client.input(2, 2, { ...delivery,
    items: [{ product_id: 1, quantity: 2, business_type: '样品' }],
    manual_terms: { reason: '0 元样品', prices: [{ product_id: 1, price_cents: 0 }], gifts: [] },
  }))
  assert.deepEqual([sample.snapshot.lines[0].gift, sample.order.total_cents], [false, 0])
}

async function retry(client) {
  await client.get('denied', 'finance', '/api/personnel/accounts', 403)
  await write(client, 'approve', client.input(0, 10, delivery), { actor: 'finance', drop: true })
  await write(client, 'direct', client.input(1, 2, delivery), { actor: 'finance', drop: true, direct: true })
}

async function units(client) {
  for (const [index, unit_id] of [7, 6, undefined, 424242].entries()) {
    const input = client.input(index, 2, { items: [{ product_id: 1, quantity: 2, unit_id }] })
    const quote = await client.post('unit-' + index, 'staff', '/api/quote', input)
    if (unit_id === 7) assert.equal(quote.total_cents, 2469134)
    if (unit_id === 424242) assert.equal(quote.line_errors.length, 1)
  }
  const input = client.input(4, 2, { items: [{ product_id: 1, quantity: 2, unit_id: 7 }] })
  const mirror = await write(client, 'mirror', input, { actor: 'staff', direct: true })
  assert.equal(mirror.rows[0].fields[4637], '2')
}

async function mapping(client) {
  const input = client.input(0, 2, { items: [{ product_id: 1, quantity: 2, unit_id: 7 }] })
  const created = await client.create('freeze', input)
  assert.equal(created.snapshot.lines[0].base_quantity, '2')
  const restart = async mapped => {
    await client.stack.restart(mapped)
    client.cookies.clear()
    await client.login('admin')
  }
  await restart(false)
  const path = '/api/orders/' + created.order.id
  const denied = await observe(client, 'missing', [0, 0], () => client.post('missing', 'admin', path + '/actions', 'approve', 409))
  assert.match(denied.response.error, /恢复合同明细 4637 映射/)
  const pending = await client.get('pending', 'admin', path)
  assert.deepEqual([pending.order.state, pending.order.zhibang_id, pending.snapshot.lines[0].base_quantity], ['pending', null, '2'])
  await restart(true)
  const restored = await observe(client, 'restored', [1, 1], () => client.post('approve', 'admin', path + '/actions', 'approve'))
  checkContract(client, 'restored', restored.response, client.http['freeze-quote'].body, restored.events)
  const skip = await client.create('skip', { ...input, request_id: client.plan[1], remark: 'MOCK-SKIP-4637' })
  const skipPath = '/api/orders/' + skip.order.id
  const skipped = await observe(client, 'skipped', [1, 1], () => client.post('skipped', 'admin', skipPath + '/actions', 'approve', 409))
  assert.match(skipped.response.error, /4637.*被 Bridge 跳过/)
  const detail = skipped.events.find(event => event.layer === 'mock' && event.path === paths.contractDetail)
  assert.equal(detail.response.Data.Htid, skip.order.number)
  const rows = detail.response.Data.contractlist
  assert.equal(rows.length, 1)
  assert.equal(rows[0].Ord, detail.body.ord)
  client.keys.create('ord', skip.order.id, rows[0].Ord)
  client.keys.create('detail', `${skip.order.id}/${skip.snapshot.lines[0].row_key}`, rows[0].Id)
  assert.equal((await client.get('unlinked', 'admin', skipPath)).order.zhibang_id, null)
  client.evidence.mapping = [denied.response.error, skipped.response.error]
}

async function split(client) {
  const segments = [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }]
  const saved = await client.post('rule', 'admin', '/api/admin/gift-rules', { scope: 'all', product_id: 1, enabled: true,
    tiers: [{ buy_quantity: 10, gift_product_id: 1, gift_quantity: 2, label: '买10送2拆分', split: segments }] })
  assert.deepEqual(saved.tiers[0].split, segments)
  const input = client.input(0, 10, { ...delivery, remark: '拆分搭赠乱序联调 MOCK-SHUFFLE-DETAILS',
    items: [10, 1].map(quantity => ({ product_id: 1, quantity, freight_unit_cents: 125 })) })
  const { rows, before, after, snapshot } = await write(client, 'split', input, { drop: true })
  assert.deepEqual(snapshot.lines.filter(line => line.gift).map(line => line.line_origin), ['rule_gift', 'rule_gift'])
  assert.deepEqual(rows.map(row => [row.quantity, row.price, row.fields[4102], row.fields[4089]]), [
    [10, 9200, '正常', '正常返利'], [1, 0, '赠送', '买10送2拆分'], [1, 0, '促销', '买10送2拆分'], [1, 9200, '正常', '正常返利'],
  ])
  assert.deepEqual(rows.map(row => [4090, 4091, 4092, 4093].map(key => row.fields[key])), [
    ['1.25', '12.50', '1.84', '18.40'], ['', '', '0.00', '0.00'], ['', '', '0.00', '0.00'], ['1.25', '1.25', '1.84', '1.84'],
  ])
  for (const detail of [before, after]) assert.deepEqual(detail.map(row => row.Id), rows.map(row => row.id).reverse())
}

async function upgrade(client) {
  assert.equal((await client.stack.hook('upgrade-detail-shape', true)).upgraded, true)
  try {
    const input = client.input(0, 9, { ...delivery, remark: '升级后详情形状联调', items: [
      { product_id: 1, quantity: 9, business_type: '正常', freight_unit_cents: 125 }, { product_id: 1, quantity: 2, business_type: '赠送' },
    ] })
    Object.assign(input.header, { discount_mode: 'amount', discount_value: 1000 })
    const { after, rows } = await write(client, 'upgrade', input)
    assert.deepEqual(rows.map(row => [row.quantity, row.discount]), [[9, 1000], [2, 0]])
    assert.deepEqual(after.map(row => row.num1), [2, 9])
    for (const row of after) {
      assert.ok(!Object.hasOwn(row, 'productUnitName'))
      assert.match(row.Unit, /^\d+$/)
      assert.equal(row.UnitName, '箱')
    }
    client.evidence.upgrade.units = after.map(row => [row.Unit, row.UnitName])
  } finally { await client.stack.hook('upgrade-detail-shape', false) }
}

async function header(client) {
  assert.equal(client.stack.mapping.header_fields.business_type, mockContractFields.businessType)
  const input = client.input(0, 2, delivery)
  input.header.business_type = '促销'
  const result = await write(client, 'legacy-header', input)
  const preview = await client.get('preview', 'admin', `/api/orders/${result.order.id}/contract-preview`)
  assert.ok(!Object.hasOwn(preview.contract, mockContractFields.businessType))
  assert.doesNotMatch(JSON.stringify([preview.contract_write_notes, result.contract_write_notes, dumpDb(client.stack.db).contract_write_notes]), /506_0|未回写合同头字段|业务类型（sysIcusIInheritIdIidI4102）/)
  client.evidence.header = { configured: mockContractFields.businessType, sent: false, detail: result.rows[0].fields[4102] }
}

export const contracts = {
  'contract-write': { fn: contract },
  'bridge-retry-drop': { role: 'review_finance', fn: retry },
  'units-mirror': { role: 'staff', mirror: true, fn: units },
  'gap-4637-missing': { mirror: true, fn: mapping },
  'gap-split-shuffled': { fn: split },
  'gap-upgrade-shape': { fn: upgrade },
  'gap-header-506': { header: true, fn: header },
}
