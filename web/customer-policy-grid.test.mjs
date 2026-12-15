import assert from 'node:assert/strict'
import { test } from 'node:test'
import { changeGiftTierQuantity, changeQuickGift, changeQuickRebate, changeQuickRebateMethod, createCustomerPolicyRow, newProductRebate, quickGift, quickRebate,
  productUnitRows, readCustomerPolicyRows, readProductUnitDirectory, rowIsDirty } from './src/customer-policy-grid.js'
import { createPolicyActionGuard, diffPolicy, policyDraft, policySnapshot, reconcilePolicy } from './src/policy-editor-state.js'

const product = { id: '2', label: '商品 A' }
const blank = policySnapshot({ freight: {} })
const rate = (unit_cents, unit_id = 368, revision = 1) => ({ customer_id: 1, product_id: 2, unit_id, unit_cents, revision })
const newRate = unit_cents => ({ unit_id: 368, expected_revision: null, expected_unit_cents: null, unit_cents })

test('包与件分别保存，逆序回执按单位匹配，二次修改只提交该单位的最新版本', async () => {
  const writes = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (path, body) => {
    writes.push(body.freights)
    return { customer_id: 1, product_id: 2, rebates: [], freights: writes.length === 1 ? [rate(9, 369), rate(180)] : [rate(0, 369, 2)] }
  } })
  row.edit(next => ({ ...next, freight: { 368: '1.80', 369: '0.09' } }))
  assert.equal(await row.save(), true)
  assert.deepEqual(writes[0], [newRate(180), { ...newRate(9), unit_id: 369 }])
  assert.deepEqual(row.getSnapshot().draft.freight, { 368: '1.80', 369: '0.09' })
  row.edit(next => ({ ...next, freight: { ...next.freight, 369: '0' } }))
  assert.equal(await row.save(), true)
  assert.deepEqual(writes[1], [{ unit_id: 369, expected_revision: 1, expected_unit_cents: 9, unit_cents: 0 }])
  const { baseline, draft } = row.getSnapshot()
  assert.deepEqual(draft.freight, { 368: '1.80', 369: '0.00' })
  assert.deepEqual(productUnitRows(baseline, draft, [], null).map(unit => unit.id), ['368', '369'])
  assert.equal(rowIsDirty(row), false)
})

test('运费回执错单位、错版本、错商品、漏项和重复均保留输入并重读所有单位', async () => {
  for (const freights of [[rate(9, 369)], [rate(9)], [{ ...rate(9, 368, 2), product_id: 1 }], [], [rate(9), rate(9)]]) {
    const row = createCustomerPolicyRow({ customerId: '1', product, baseline: policySnapshot({ freight: { 368: rate(180) } }),
      api: async (path, body) => {
        if (body) return { customer_id: 1, product_id: 2, rebates: [], freights }
        if (!path.includes('/freight?')) return []
        return path.includes('offset=0') ? { rates: [rate(180)], next_offset: 1 } : { rates: [rate(25, 369)] }
      } })
    row.edit(next => ({ ...next, freight: { 368: '0.09' } }))
    assert.equal(await row.save(), false)
    assert.equal(row.getSnapshot().phase, 'conflict')
    row.adopt()
    assert.deepEqual(row.getSnapshot().draft.freight, { 368: '0.09', 369: '0.25' })
  }
})
const rebate = (overrides = {}) => ({ id: 1, version: 1, updated_at: '2026-12-01T10:00:00+08:00',
  customer_id: 1, product_id: 2, type_id: 1, unit_id: null, rate_bps: 250, enabled: true, ...overrides })
const gift = (overrides = {}) => ({ id: 2, version: 1, enabled: true, customer_id: 1, product_id: 2,
  tiers: [{ buy_quantity: 10, gift_quantity: 2, gift_product_id: 2 }], ...overrides })
const remark = (overrides = {}) => ({ customer_id: 1, product_id: 2, remark: '按季度结算', version: 'v1', ...overrides })

test('客户清单批量汇总指定返利、搭赠、分页运费与备注，包含仅有备注的商品', async () => {
  const paths = []
  const signal = new AbortController().signal
  const rows = await readCustomerPolicyRows(async (path, _body, method, options) => {
    paths.push(path)
    assert.equal(method, 'GET')
    assert.equal(options.signal, signal)
    assert.equal(options.capability, 'can_manage_rules')
    if (path.includes('rebate-rules')) return [rebate(), rebate({ id: 6, unit_id: 6 }), rebate({ id: 7, unit_id: 7 }),
      rebate({ customer_id: 9, product_id: 4 })]
    if (path.includes('gift-rules')) return [gift({ product_id: 3 })]
    if (path === '/admin/customer-policies/1') return [remark({ product_id: 6 })]
    if (path.includes('offset=0')) return { rates: [rate(125)], next_offset: 50 }
    return { rates: [{ customer_id: 1, product_id: 5, product_code: 'P05', unit_id: 368, revision: 1, unit_cents: 0 }], next_offset: null }
  }, '1', signal)
  assert.deepEqual([...rows.keys()], ['2', '3', '5', '6'])
  assert.deepEqual(rows.get('2').baseline.rebates.map(rule => rule.unit_id), [null, 6, 7])
  assert.equal(rows.get('2').baseline.freight[368].unit_cents, 125)
  assert.equal(rows.get('3').baseline.gift.id, 2)
  assert.deepEqual(rows.get('3').baseline.freight, {})
  assert.equal(rows.get('5').baseline.freight[368].unit_cents, 0)
  assert.equal(rows.get('5').product.code, 'P05')
  assert.equal(rows.get('6').baseline.remark.remark, '按季度结算')
  assert.deepEqual(rows.get('6').baseline.rebates, [])
  assert.equal(rows.get('6').baseline.gift, null)
  assert.deepEqual(rows.get('6').baseline.freight, {})
  assert.equal(paths.length, 5)
  assert.ok(paths.filter(path => path.includes('freight')).every(path => path.includes('customer_id=1')))
})

test('未完整读取时不产生空基线', async () => {
  await assert.rejects(readCustomerPolicyRows(async path => path.includes('freight')
    ? { rates: [], next_offset: 0 } : [], '1'), /运费清单读取结果不完整/)
  await assert.rejects(readCustomerPolicyRows(async path => path.includes('freight') ? { rates: [] } :
    path === '/admin/customer-policies/1' ? [remark({ customer_id: 9 })] : [], '1'), /备注读取结果不完整或坐标不匹配/)
})

test('单位档案只采用实际字典和默认 ID，异常时仍按旧坐标呈现', async () => {
  const data = { product_id: 2, default_unit_id: 7, units: [{ unit_id: 7, name: '包' }, { unit_id: 6, name: '件' }] }
  const ready = await readProductUnitDirectory(async (path, _body, method, options) => {
    assert.equal(path, '/products/units?product_id=2')
    assert.equal(method, 'GET')
    assert.equal(options.capability, 'can_manage_rules')
    return data
  }, '2')
  assert.deepEqual(ready, { status: 'ready', defaultUnit: '7', units: new Map([['7', '包'], ['6', '件']]) })
  assert.deepEqual(productUnitRows(blank, policyDraft(blank), [], ready.defaultUnit), [{ id: '7', assigned: false }])
  const incompleteDefault = await readProductUnitDirectory(async () => ({ ...data, default_unit_id: 8 }), '2')
  assert.equal(incompleteDefault.status, 'ready')
  assert.equal(incompleteDefault.defaultUnit, null)
  assert.equal((await readProductUnitDirectory(async () => ({ ...data, product_id: 3 }), '2')).status, 'error')
  assert.equal((await readProductUnitDirectory(async () => ({ ...data, units: [] }), '2')).status, 'missing')
  for (const status of [404, 503]) {
    const directory = await readProductUnitDirectory(async () => { throw Object.assign(new Error(), { status }) }, '2')
    assert.equal(directory.status, status === 404 ? 'missing' : 'error')
    const baseline = policySnapshot({ rebates: [rebate(), rebate({ id: 9, unit_id: 123 })] })
    assert.deepEqual(productUnitRows(baseline, policyDraft(baseline), [], directory.defaultUnit),
      [{ id: '', assigned: true }, { id: '123', assigned: true }])
    assert.deepEqual(diffPolicy(baseline, policyDraft(baseline)).body, {})
  }
})

test('整商品一次写入多个单位、跨单位搭赠和共用字段，按坐标回读并可只删指定单位', async () => {
  const baseline = policySnapshot({ rebates: [rebate()], freight: {}, remark: null })
  const writes = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline, api: async (_path, body) => {
    writes.push(body)
    return { customer_id: 1, product_id: 2,
      rebates: [...body.rebates].reverse().map((op, index) => ({ type_id: op.type_id, unit_id: op.unit_id,
        rule: op.op === 'delete' ? null : rebate({ id: index + 2, unit_id: op.unit_id, ...op.value }) })),
      ...(body.gift && { gift: gift(body.gift.value) }),
      ...(body.freights && { freights: body.freights.map(op => rate(op.unit_cents, op.unit_id)) }),
      ...(body.remark && { remark: remark({ remark: body.remark.text }) }) }
  } })
  row.edit(draft => changeQuickRebate(draft, baseline, '6', '2'))
  row.edit(draft => changeQuickRebateMethod(draft, baseline, '7', 'rate'))
  row.edit(draft => changeQuickRebate(draft, baseline, '7', '3.5'))
  row.edit(draft => changeQuickGift(draft, baseline, product, '6', 'buy_quantity', '10'))
  row.edit(draft => changeQuickGift(draft, baseline, product, '6', 'gift_quantity', '2'))
  row.edit(draft => changeQuickGift(draft, baseline, product, '6', 'gift_unit_id', '7'))
  row.edit(draft => ({ ...draft, freight: { 368: '1.25' }, remark: '模拟备注' }))
  assert.equal(await row.save(), true)
  const committed = row.getSnapshot()
  assert.equal(committed.notice, '设置已保存')
  assert.deepEqual(writes[0].rebates.map(op => [op.unit_id, op.value.per_unit_cents, op.value.rate_bps]), [[6, 200, 0], [7, null, 350]])
  assert.deepEqual(committed.baseline.rebates.map(rule => rule.unit_id), [null, 7, 6])
  assert.equal(committed.baseline.rebates[0].rate_bps, 250)
  assert.equal(committed.baseline.freight[368].unit_cents, 125)
  assert.equal(committed.baseline.remark.remark, '模拟备注')
  assert.equal(rowIsDirty(row), false)
  assert.deepEqual(productUnitRows(committed.baseline, committed.draft, ['6', '6'], '7').map(unit => unit.id), ['6', '368', '', '7'])
  row.edit(draft => ({ ...draft, rebates: draft.rebates.filter(rule => rule.unit_id !== '7') }))
  assert.equal(quickRebate(row.getSnapshot().draft, committed.baseline, '7'), null)
  assert.equal(await row.save(), true)
  assert.deepEqual(Object.keys(writes[1]), ['product_id', 'rebates'])
  assert.deepEqual(writes[1].rebates.map(op => [op.unit_id, op.op]), [[7, 'delete']])
  assert.deepEqual(row.getSnapshot().baseline.gift, committed.baseline.gift)
  assert.deepEqual(row.getSnapshot().baseline.rebates.map(rule => rule.unit_id), [null, 6])
})

test('返回同样数量的重复单位时拒绝回填，以原单位和用户输入进行核对', async () => {
  let writes = 0
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (path, body) => {
    if (!body) return path.includes('freight') ? { rates: [] } : []
    writes += 1
    const first = { type_id: 1, unit_id: 6, rule: rebate({ unit_id: 6, ...body.rebates[0].value }) }
    return { customer_id: 1, product_id: 2, rebates: [first, first] }
  } })
  row.edit(draft => changeQuickRebate(draft, blank, '6', '2'))
  row.edit(draft => changeQuickRebate(draft, blank, '7', '3'))
  assert.equal(await row.save(), false)
  assert.equal(writes, 1)
  const { baseline, draft, phase } = row.getSnapshot()
  assert.equal(phase, 'conflict')
  assert.deepEqual(baseline.rebates, [])
  assert.deepEqual(draft.rebates.map(rule => [rule.unit_id, rule.value]), [['6', '2'], ['7', '3']])
})

test('两个购买单位独立快捷编辑，清空新增单位后可补回并整商品读回', async () => {
  const requests = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (_path, body) => {
    requests.push(body)
    const value = body.gift.value
    return { customer_id: 1, product_id: 2, rebates: [],
      gift: gift({ ...value, tiers: [...value.tiers].sort((left, right) => left.buy_unit_id - right.buy_unit_id) }) }
  } })
  function input(unit, key, value) {
    row.edit(next => changeQuickGift(next, row.getSnapshot().baseline, product, unit, key, value))
  }
  const fill = (unit, buy, count, giftUnit) => {
    input(unit, 'buy_quantity', buy)
    input(unit, 'gift_quantity', count)
    input(unit, 'gift_unit_id', giftUnit)
  }
  const tiers = () => row.getSnapshot().draft.gift.form.tiers
  fill('7', '3', '1', '6')
  fill('6', '10', '2', '7')
  assert.deepEqual(tiers().map(tier => [tier.buy_unit_id, tier.gift_unit_id]), [['7', '6'], ['6', '7']])
  const [pack, piece] = tiers()
  input('7', 'gift_quantity', '4')
  assert.equal(tiers()[0].gift_quantity, '4')
  assert.deepEqual(tiers()[1], piece)
  input('6', 'gift_quantity', '')
  input('6', 'buy_quantity', '')
  assert.deepEqual(tiers(), [{ ...pack, gift_quantity: '4', label: '买3送4' }])
  fill('6', '12', '3', '7')
  assert.equal(await row.save(), true)
  assert.deepEqual(tiers().map(tier => [tier.buy_unit_id, tier.buy_quantity, tier.gift_quantity, tier.gift_unit_id]),
    [['6', '12', '3', '7'], ['7', '3', '4', '6']])
  const [savedPiece] = tiers()
  input('7', 'buy_quantity', '5')
  assert.deepEqual(tiers()[0], savedPiece)
  assert.equal(await row.save(), true)
  assert.deepEqual(requests[1].gift.value.tiers.map(tier => [tier.buy_unit_id, tier.buy_quantity]), [[6, 12], [7, 5]])
  input('7', 'buy_quantity', '')
  input('7', 'gift_quantity', '')
  assert.equal(tiers().length, 2)
  assert.equal(row.getSnapshot().draft.gift.state, 'present')
})

test('清空最后一档新增搭赠恢复未设置，只保存同商品其他编辑', async () => {
  const requests = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (_path, body) => {
    requests.push(body)
    return { customer_id: 1, product_id: 2, rebates: [], freights: [rate(100)] }
  } })
  row.edit(next => changeQuickGift(next, blank, product, '6', 'buy_quantity', '5'))
  assert.equal(row.getSnapshot().draft.gift.state, 'present')
  row.edit(next => ({ ...next, freight: { 368: '1' } }))
  row.edit(next => changeQuickGift(next, blank, product, '6', 'buy_quantity', ''))
  assert.deepEqual(row.getSnapshot().draft.gift, policyDraft(blank).gift)
  assert.equal(quickGift(row.getSnapshot().draft, blank, product.id, '6').buy_quantity, '')
  assert.deepEqual(diffPolicy(blank, row.getSnapshot().draft).errors, {})
  assert.equal(await row.save(), true)
  assert.deepEqual(requests, [{ product_id: 2, freights: [newRate(100)] }])
  assert.equal(row.getSnapshot().baseline.gift, null)
})

test('一个单位的多档异品与拆分及历史任意档保持原顺序，其他单位仍可快捷新增', () => {
  const standard = gift().tiers[0]
  const historical = { ...standard, label: '旧规则' }
  const mixed = [
    { ...standard, buy_unit_id: 7, gift_product_id: 20, gift_unit_id: 50, label: '异品' },
    historical,
    { ...standard, buy_unit_id: 7, buy_quantity: 20, repeat: true, max_uses: 3, label: '循环拆分',
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] },
  ]
  const baseline = policySnapshot({ gift: gift({ tiers: mixed }) })
  const source = policyDraft(baseline)
  assert.equal(quickGift(source, baseline, product.id, '7'), null)
  assert.equal(changeQuickGift(source, baseline, product, '7', 'buy_quantity', '8'), source)
  let draft = changeQuickGift(source, baseline, product, '6', 'buy_quantity', '8')
  draft = changeQuickGift(draft, baseline, product, '6', 'gift_quantity', '2')
  draft = changeQuickGift(draft, baseline, product, '6', 'gift_unit_id', '7')
  assert.deepEqual(draft.gift.form.tiers.slice(0, 3), source.gift.form.tiers)
  assert.deepEqual(diffPolicy(baseline, draft).body.gift.value.tiers.map(tier => tier.buy_unit_id), [7, null, 7, 6])
  assert.equal(diffPolicy(baseline, draft).body.gift.value.tiers[1].gift_unit_id, null)
  draft = changeQuickGift(draft, baseline, product, '6', 'buy_quantity', '')
  draft = changeQuickGift(draft, baseline, product, '6', 'gift_quantity', '')
  assert.deepEqual(draft.gift, source.gift)
  assert.equal(diffPolicy(baseline, draft).dirty, false)
  for (const patch of [{ enabled: false }, { ends_on: '2026-12-31' }, { no_auto_gift: true }]) {
    const blocked = policySnapshot({ gift: gift({ tiers: mixed, ...patch }) })
    assert.equal(quickGift(policyDraft(blocked), blocked, product.id, '6'), null)
  }
})

test('常用输入可新增同品搭赠和显式零返利；删除与清空分开', () => {
  let draft = changeQuickRebate(policyDraft(blank), blank, '6', '0')
  draft = changeQuickGift(draft, blank, product, '6', 'buy_quantity', '12')
  draft = changeQuickGift(draft, blank, product, '6', 'gift_quantity', '2')
  draft = changeQuickGift(draft, blank, product, '6', 'gift_unit_id', '7')
  draft.freight[368] = '0'
  const { body } = diffPolicy(blank, draft)
  assert.equal(body.rebates[0].value.rate_bps, 0)
  assert.equal(body.rebates[0].value.per_unit_cents, 0)
  assert.equal(body.rebates[0].unit_id, 6)
  assert.deepEqual(body.gift.value.tiers[0], { buy_quantity: 12, buy_unit_id: 6, gift_product_id: 2,
    gift_unit_id: 7, gift_quantity: 2, label: '买12送2', repeat: false, max_uses: null })
  assert.deepEqual(body.freights, [newRate(0)])
  const saved = policySnapshot({ rebates: [rebate()], gift: gift(), freight: { 368: rate(0) } })
  const cleared = changeQuickRebate(policyDraft(saved), saved, '', '')
  assert.equal(diffPolicy(saved, cleared).body.rebates[0].op, 'save')
  assert.match(diffPolicy(saved, cleared).errors['draft:saved-1'], /数字/)
  const removed = policyDraft(saved)
  removed.rebates = []
  removed.gift.state = 'deleted'
  assert.equal(diffPolicy(saved, removed).body.rebates[0].op, 'delete')
  assert.equal(diffPolicy(saved, removed).body.gift.op, 'delete')
  removed.freight[368] = ''
  assert.equal(diffPolicy(saved, removed).body.freights, undefined)
  const custom = policySnapshot({ gift: gift({ tiers: [{ ...gift().tiers[0], label: '常规搭赠' }] }) })
  const updated = changeQuickGift(policyDraft(custom), custom, product, '', 'gift_quantity', '3')
  assert.deepEqual(diffPolicy(custom, updated).body.gift.value.tiers[0], { buy_quantity: 10, buy_unit_id: null,
    gift_product_id: 2, gift_unit_id: null, gift_quantity: 3, label: '常规搭赠', repeat: false, max_uses: null })
})

test('组合返利、拆分/多档/异品、停用或有效期及阻断规则交给行详情', () => {
  for (const rebates of [[rebate(), rebate({ type_id: 2 })], [rebate({ unit_id: 9 })], [rebate({ ends_on: '2026-12-31' })]]) {
    const snapshot = policySnapshot({ rebates })
    const draft = policyDraft(snapshot)
    assert.equal(quickRebate(draft, snapshot, ''), null)
    assert.equal(changeQuickRebate(draft, snapshot, '', '2'), draft)
    assert.equal(changeQuickRebateMethod(draft, snapshot, '', 'unit'), draft)
    assert.equal(diffPolicy(snapshot, { ...draft, freight: { 368: '1' } }).body.rebates, undefined)
  }
  const tier = gift().tiers[0]
  for (const rule of [gift({ no_auto_gift: true }), gift({ enabled: false }), gift({ starts_on: '2026-01-01' }),
    gift({ tiers: [tier, { ...tier, buy_quantity: 20 }] }), gift({ tiers: [{ ...tier, gift_product_id: 4 }] }),
    gift({ tiers: [{ ...tier, split: [{ quantity: 2, business_type: '促销' }] }] })]) {
    const baseline = policySnapshot({ gift: rule })
    assert.equal(quickGift(policyDraft(baseline), baseline, '2', ''), null)
  }
})

test('两行相继保存读回，第一行的读回和第二行的 403 都保留另一行', async () => {
  const requests = []
  let rejectSecond = true
  const api = async (path, body, method, options) => {
    requests.push([path, body, method, options])
    if (body.product_id === 3 && rejectSecond) throw Object.assign(new Error('无权维护规则'), { status: 403 })
    return { customer_id: 1, product_id: body.product_id, rebates: [
      { type_id: 1, unit_id: 6, rule: rebate({ product_id: body.product_id, unit_id: 6, ...body.rebates[0].value, version: 2 }) },
    ] }
  }
  const make = item => createCustomerPolicyRow({ api, customerId: '1', product: item, baseline: blank })
  const first = make(product), second = make({ id: '3', label: '商品 B' })
  first.edit(next => changeQuickRebate(next, blank, '6', '0'))
  second.edit(next => changeQuickRebate(next, blank, '6', '2.50'))
  const guard = createPolicyActionGuard({ confirmDiscard: () => false })
  guard.register('grid', { dirty: () => [first, second].some(rowIsDirty) })
  assert.equal(await first.save(), true)
  assert.equal(first.getSnapshot().baseline.rebates[0].rate_bps, 0)
  assert.equal(first.getSnapshot().baseline.rebates[0].version, 2)
  assert.equal(second.getSnapshot().draft.rebates[0].value, '2.50')
  assert.equal(guard.canLeave('切换客户'), false)
  assert.equal(await second.save(), false)
  assert.match(second.getSnapshot().errors.server, /无权/)
  assert.equal(second.getSnapshot().draft.rebates[0].value, '2.50')
  assert.equal(first.getSnapshot().draft.rebates[0].value, '0')
  rejectSecond = false
  assert.equal(await second.save(), true)
  assert.equal(second.getSnapshot().baseline.rebates[0].per_unit_cents, 250)
  assert.equal(second.getSnapshot().draft.rebates[0].method, 'unit')
  assert.equal(guard.canLeave('切换客户'), true)
  assert.deepEqual(requests.map(([path, body, method, options]) => [path, body.product_id, method, options.capability]),
    [2, 3, 3].map(id => ['/admin/customer-policies/1', id, 'PUT', 'can_manage_rules']))
})

test('切换方式清空原数值，空白默认不随搭赠或运费写入，旧比例原样读取', async () => {
  const requests = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (_path, body) => {
    requests.push(body)
    return { customer_id: 1, product_id: 2, rebates: [], freights: [rate(250)],
      gift: gift({ tiers: body.gift.value.tiers }) }
  } })
  assert.equal(quickRebate(row.getSnapshot().draft, blank, '6').method, 'unit')
  row.edit(next => changeQuickRebateMethod(next, blank, '6', 'rate'))
  assert.equal(rowIsDirty(row), false)
  assert.equal(row.getSnapshot().draft.rebates.length, 0)
  row.edit(next => changeQuickRebateMethod(next, blank, '6', 'unit'))
  row.edit(next => changeQuickRebate(next, blank, '6', '2'))
  row.edit(next => changeQuickRebateMethod(next, blank, '6', 'rate'))
  assert.equal(rowIsDirty(row), true)
  assert.equal(diffPolicy(blank, row.getSnapshot().draft).empty, true)
  assert.equal(await row.save(), false)
  assert.equal(quickRebate(row.getSnapshot().draft, blank, '6').value, '')
  row.edit(next => {
    next = changeQuickGift(next, blank, product, '6', 'buy_quantity', '10')
    next = changeQuickGift(next, blank, product, '6', 'gift_quantity', '2')
    next.gift.form.tiers[0] = changeGiftTierQuantity(next.gift.form.tiers[0], 'buy_quantity', '20')
    next.freight[368] = '2.50'
    return next
  })
  assert.equal(await row.save(), true)
  assert.deepEqual(requests, [{ product_id: 2, freights: [newRate(250)],
    gift: { op: 'save', expected: null, value: { no_auto_gift: false, enabled: true, starts_on: null, ends_on: null,
      tiers: [{ buy_quantity: 20, buy_unit_id: 6, gift_product_id: 2, gift_unit_id: null,
        gift_quantity: 2, label: '买20送2', repeat: false, max_uses: null }] } } }])
  assert.equal(quickRebate(row.getSnapshot().draft, row.getSnapshot().baseline, '6').method, 'rate')
  const saved = policySnapshot({ rebates: [rebate()], freight: {} })
  const old = policyDraft(saved)
  assert.equal(quickRebate(old, saved, '').method, 'rate')
  assert.equal(quickRebate(old, saved, '').value, '2.5')
  assert.equal(diffPolicy(saved, old).body.rebates, undefined)
  const switched = changeQuickRebateMethod(old, saved, '', 'unit')
  assert.equal(quickRebate(switched, saved, '').value, '')
  assert.match(diffPolicy(saved, switched).errors['draft:saved-1'], /数字/)
  assert.deepEqual(diffPolicy(saved, changeQuickRebate(switched, saved, '', '2')).body.rebates[0].value,
    { rate_bps: 0, per_unit_cents: 200, enabled: true, starts_on: null, ends_on: null })
})

test('详情新增的全部单位与非默认单位分别保留坐标、方式及行标识，空白可重填或移除', async () => {
  const requests = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (_path, body) => {
    requests.push(body)
    return { customer_id: 1, product_id: 2, rebates: body.rebates.map((op, index) => ({
      type_id: op.type_id, unit_id: op.unit_id, rule: rebate({ id: index + 1, unit_id: op.unit_id, ...op.value }),
    })) }
  } })
  const getDraft = () => row.getSnapshot().draft
  const add = (unit_id, value, method = 'unit') => row.edit(next => ({
    ...next, rebates: [...next.rebates, { ...newProductRebate(next, 1), unit_id, method, value }],
  }))
  add('', '4')
  add('6', '5.5', 'rate')
  const [all, piece] = getDraft().rebates
  row.edit(next => changeQuickRebateMethod(next, blank, '', 'rate'))
  assert.deepEqual(getDraft().rebates, [{ ...all, method: 'rate', value: '' }, piece])
  row.edit(next => changeQuickRebateMethod(next, blank, '6', 'unit'))
  assert.deepEqual(getDraft().rebates[1], { ...piece, method: 'unit', value: '' })
  assert.deepEqual(productUnitRows(blank, getDraft(), [], '7'), [{ id: '', assigned: true }, { id: '6', assigned: true }])
  assert.deepEqual(reconcilePolicy(blank, getDraft(), blank).draft.rebates, getDraft().rebates)
  assert.deepEqual(diffPolicy(blank, getDraft()).body, {})
  row.edit(next => changeQuickRebate(next, blank, '', '0'))
  row.edit(next => changeQuickRebate(next, blank, '', ''))
  assert.deepEqual(quickRebate(getDraft(), blank, ''), { ...all, method: 'rate', value: '' })
  row.edit(next => changeQuickRebate(next, blank, '', '3'))
  row.edit(next => changeQuickRebate(next, blank, '6', '0'))
  assert.equal(await row.save(), true)
  const shape = ({ unit_id, rate_bps, per_unit_cents }) => [unit_id, rate_bps, per_unit_cents]
  assert.deepEqual(requests[0].rebates.map(op => shape({ ...op.value, unit_id: op.unit_id })), [[null, 300, null], [6, 0, 0]])
  const saved = row.getSnapshot().baseline
  assert.deepEqual(saved.rebates.map(shape), [[null, 300, null], [6, 0, 0]])
  add('7', '2')
  row.edit(next => changeQuickRebateMethod(next, saved, '7', 'rate'))
  const pack = quickRebate(getDraft(), saved, '7')
  row.edit(next => ({ ...next, rebates: next.rebates.filter(item => item.uid !== pack.uid) }))
  assert.equal(quickRebate(getDraft(), saved, '7').method, 'unit')
  assert.equal(rowIsDirty(row), false)
  add('7', '2')
  row.edit(next => changeQuickRebate(next, saved, '7', ''))
  row.edit(() => policyDraft(saved))
  assert.deepEqual(getDraft(), policyDraft(saved))
  assert.equal(requests.length, 1)
})

test('非法数字阻止组合保存，含已存零返利时也保留原输入', async () => {
  const saved = policySnapshot({ rebates: [rebate({ rate_bps: 0 })], freight: {} })
  const requests = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: saved,
    api: async (_path, body) => requests.push(body) })
  for (const value of ['0x10', '0.001', '1e1']) {
    row.edit(next => ({ ...changeQuickRebate(next, saved, '', value), freight: { 368: '2' } }))
    assert.equal(await row.save(), false)
    assert.match(row.getSnapshot().errors['draft:saved-1'], /最多两位小数/)
    assert.equal(row.getSnapshot().draft.rebates[0].value, value)
    assert.equal(reconcilePolicy(saved, row.getSnapshot().draft, saved).draft.rebates[0].value, value)
  }
  assert.deepEqual(requests, [])
})

test('已保存的详情返利与重开后添加的两条草稿分开，移除后仅提交运费', async () => {
  const requests = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (_path, body) => {
    requests.push(body)
    return { customer_id: 1, product_id: 2,
      rebates: body.rebates?.map(rule => ({ ...rule, rule: rebate(rule.value) })) ?? [],
      ...(body.freights && { freights: body.freights.map(op => rate(op.unit_cents, op.unit_id)) }) }
  } })
  row.edit(next => ({ ...next, rebates: [{ ...newProductRebate(next, 1), value: '2' }] }))
  assert.equal(await row.save(), true)
  row.edit(next => {
    next.rebates.push(newProductRebate(next, 2))
    next.rebates.push(newProductRebate(next, 3))
    assert.equal(new Set(next.rebates.map(rule => rule.uid)).size, 3)
    next.rebates = next.rebates.filter(rule => rule.uid !== next.rebates[1].uid && rule.uid !== next.rebates[2].uid)
    next.freight[368] = '1'
    return next
  })
  assert.equal(await row.save(), true)
  assert.deepEqual(requests[1], { product_id: 2, freights: [newRate(100)] })
  assert.equal(row.getSnapshot().baseline.rebates[0].per_unit_cents, 200)
})

test('冲突只重读本行；采用最新值后，未修改的规则不进入重试', async () => {
  const original = policySnapshot({ rebates: [rebate()], gift: gift(), freight: {} })
  const latest = rebate({ version: 2, rate_bps: 350 })
  const writes = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: original, api: async (path, body) => {
    if (body) {
      writes.push(body)
      if (writes.length === 1) throw Object.assign(new Error('版本冲突'), { status: 409 })
      return { customer_id: 1, product_id: 2, rebates: [{ type_id: 1, unit_id: null, rule: rebate({ version: 3, rate_bps: 475 }) }] }
    }
    if (path.includes('rebate-rules')) return [latest]
    if (path.includes('gift-rules')) return [gift({ version: 3, no_auto_gift: true, tiers: [] })]
    if (path === '/admin/customer-policies/1?product_id=2') return []
    assert.match(path, /customer_id=1&product_id=2/)
    return { rates: [rate(0)] }
  } })
  row.edit(draft => changeQuickRebate(draft, original, '', '4.75'))
  assert.equal(await row.save(), false)
  assert.equal(row.getSnapshot().phase, 'conflict')
  assert.equal(row.getSnapshot().draft.rebates[0].value, '4.75')
  row.adopt()
  assert.equal(row.getSnapshot().draft.freight[368], '0.00')
  assert.equal(row.getSnapshot().draft.gift.form.no_auto_gift, true)
  assert.equal(await row.save(), true)
  assert.equal(writes[1].rebates[0].expected.version, 2)
  assert.equal(writes[1].gift, undefined)
  assert.equal(writes[1].freights, undefined)
})

test('备注可独立保存和清空，回填权威版本，同行保存锁住输入并保留另一行草稿', async () => {
  const writes = []
  let release
  const pending = new Promise(resolve => { release = resolve })
  const baseline = policySnapshot({ remark: null, freight: {} })
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline, api: async (path, body, method, options) => {
    assert.equal(path, '/admin/customer-policies/1')
    assert.equal(method, 'PUT')
    assert.equal(options.capability, 'can_manage_rules')
    writes.push(body)
    if (writes.length === 1) await pending
    return { customer_id: 1, product_id: 2, rebates: [],
      remark: body.remark.text === null ? null : remark({ remark: body.remark.text }) }
  } })
  const other = createCustomerPolicyRow({ customerId: '1', product: { id: '3' }, baseline })
  other.edit(next => ({ ...next, remark: '另一行备注' }))
  const guard = createPolicyActionGuard({ confirmDiscard: () => false })
  guard.register('grid', { dirty: () => [row, other].some(rowIsDirty) })
  row.edit(next => ({ ...next, remark: ' 按季度结算 ' }))
  const saving = row.save()
  assert.equal(row.getSnapshot().phase, 'saving')
  assert.equal(guard.canLeave('切换客户'), false)
  row.edit(next => ({ ...next, remark: '保存中的误修改' }))
  assert.equal(await row.save(), false)
  assert.equal(row.getSnapshot().draft.remark, ' 按季度结算 ')
  release()
  assert.equal(await saving, true)
  assert.deepEqual(row.getSnapshot().baseline.remark, remark())
  assert.equal(row.getSnapshot().draft.remark, '按季度结算')
  assert.equal(other.getSnapshot().draft.remark, '另一行备注')
  assert.equal(rowIsDirty(row), false)
  row.edit(next => ({ ...next, remark: '  ' }))
  assert.equal(await row.save(), true)
  assert.equal(row.getSnapshot().baseline.remark, null)
  assert.equal(row.getSnapshot().draft.remark, '')
  assert.deepEqual(writes, [
    { product_id: 2, remark: { expected_version: null, text: '按季度结算' } },
    { product_id: 2, remark: { expected_version: 'v1', text: null } },
  ])
})

test('备注版本冲突读取同一坐标，采用最新基线前禁止重试并保留清空意图', async () => {
  const baseline = policySnapshot({ remark: remark(), freight: {} })
  const latest = remark({ remark: '服务端更新', version: 'v2' })
  const writes = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline, api: async (path, body) => {
    if (body) {
      writes.push(body)
      if (writes.length === 1) throw Object.assign(new Error('备注版本冲突'), { status: 409, path: 'remark' })
      return { customer_id: 1, product_id: 2, rebates: [], remark: null, freights: [rate(100)] }
    }
    if (path === '/admin/customer-policies/1?product_id=2') return [latest]
    if (path.includes('/admin/freight?')) return { rates: [] }
    return []
  } })
  row.edit(next => ({ ...next, remark: '', freight: { 368: '1' } }))
  assert.equal(await row.save(), false)
  const conflict = row.getSnapshot()
  assert.equal(conflict.phase, 'conflict')
  assert.deepEqual(conflict.latest.remark, latest)
  assert.equal(conflict.draft.remark, '')
  assert.equal(conflict.draft.freight[368], '1')
  const [difference] = reconcilePolicy(conflict.baseline, conflict.draft, conflict.latest).items.filter(item => item.key === 'remark')
  assert.equal(difference.kind, 'conflict')
  assert.equal(difference.S, '服务端更新')
  assert.equal(await row.save(), false)
  assert.equal(writes.length, 1)
  row.adopt()
  assert.equal(await row.save(), true)
  assert.deepEqual(writes, ['v1', 'v2'].map(expected_version =>
    ({ product_id: 2, remark: { expected_version, text: null }, freights: [newRate(100)] })))
})

test('备注按修剪后的 UTF-16 单元校验，超长时保留原文并阻止整行写入', async () => {
  const baseline = policySnapshot({ remark: null, freight: {} })
  const draft = { ...policyDraft(baseline), remark: ' ' + '😀'.repeat(100) + ' ' }
  assert.deepEqual(diffPolicy(baseline, draft).errors, {})
  assert.equal(diffPolicy(baseline, draft).body.remark.text.length, 200)
  assert.equal(diffPolicy(baseline, { ...draft, remark: '  ' }).body.remark, undefined)
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline, api: async () => assert.fail('无效备注不能提交') })
  row.edit(next => ({ ...next, remark: draft.remark + '字', freight: { 368: '1' } }))
  assert.equal(await row.save(), false)
  assert.match(row.getSnapshot().errors.remark, /200 个 UTF-16/)
  assert.equal(row.getSnapshot().draft.remark, draft.remark + '字')
})
