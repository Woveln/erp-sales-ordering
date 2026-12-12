import assert from 'node:assert/strict'
import { test } from 'node:test'
import { changeQuickGift, changeQuickRebate, createCustomerPolicyRow, quickGift, quickRebate,
  readCustomerPolicyRows, rowIsDirty } from './src/customer-policy-grid.js'
import { createPolicyActionGuard, diffPolicy, policyDraft, policySnapshot } from './src/policy-editor-state.js'

const product = { id: '2', label: '商品 A' }
const blank = policySnapshot({ freight: null })
const rebate = (overrides = {}) => ({ id: 1, version: 1, updated_at: '2026-12-01T10:00:00+08:00',
  customer_id: 1, product_id: 2, type_id: 1, unit_id: null, rate_bps: 250, enabled: true, ...overrides })
const gift = (overrides = {}) => ({ id: 2, version: 1, enabled: true, customer_id: 1, product_id: 2,
  tiers: [{ buy_quantity: 10, gift_quantity: 2, gift_product_id: 2 }], ...overrides })

test('客户清单批量汇总指定返利、搭赠和分页运费，包含仅有零运费的商品', async () => {
  const paths = []
  const signal = new AbortController().signal
  const rows = await readCustomerPolicyRows(async (path, _body, method, options) => {
    paths.push(path)
    assert.equal(method, 'GET')
    assert.equal(options.signal, signal)
    assert.equal(options.capability, 'can_manage_rules')
    if (path.includes('rebate-rules')) return [rebate(), rebate({ customer_id: 9, product_id: 4 })]
    if (path.includes('gift-rules')) return [gift({ product_id: 3 })]
    if (path.includes('offset=0')) return { rates: [{ customer_id: 1, product_id: 2, unit_cents: 125 }], next_offset: 50 }
    return { rates: [{ customer_id: 1, product_id: 5, product_code: 'P05', unit_cents: 0 }], next_offset: null }
  }, '1', signal)
  assert.deepEqual([...rows.keys()], ['2', '3', '5'])
  assert.equal(rows.get('2').baseline.rebates.length, 1)
  assert.equal(rows.get('2').baseline.freight, 125)
  assert.equal(rows.get('3').baseline.gift.id, 2)
  assert.equal(rows.get('3').baseline.freight, null)
  assert.equal(rows.get('5').baseline.freight, 0)
  assert.equal(rows.get('5').product.code, 'P05')
  assert.equal(paths.length, 4)
  assert.ok(paths.filter(path => path.includes('freight')).every(path => path.includes('customer_id=1')))
})

test('未完整读取时不产生空基线', async () => {
  await assert.rejects(readCustomerPolicyRows(async path => path.includes('freight')
    ? { rates: [], next_offset: 0 } : [], '1'), /运费清单读取结果不完整/)
})

test('常用输入可新增同品搭赠和显式零返利；删除与清空分开', () => {
  let draft = changeQuickRebate(policyDraft(blank), blank, '0')
  draft = changeQuickGift(draft, blank, product, 'buy_quantity', '12')
  draft = changeQuickGift(draft, blank, product, 'gift_quantity', '2')
  draft.freight.value = '0'
  const { body } = diffPolicy(blank, draft)
  assert.equal(body.rebates[0].value.rate_bps, 0)
  assert.deepEqual(body.gift.value.tiers[0], { buy_quantity: 12, buy_unit_id: null, gift_product_id: 2,
    gift_unit_id: null, gift_quantity: 2, label: '买12送2', repeat: false, max_uses: null })
  assert.deepEqual(body.freight, { expected_unit_cents: null, unit_cents: 0 })
  const saved = policySnapshot({ rebates: [rebate()], gift: gift(), freight: 0 })
  const cleared = changeQuickRebate(policyDraft(saved), saved, '')
  assert.equal(diffPolicy(saved, cleared).body.rebates[0].op, 'save')
  assert.match(diffPolicy(saved, cleared).errors['draft:saved-1'], /数字/)
  const removed = policyDraft(saved)
  removed.rebates = []
  removed.gift.state = 'deleted'
  assert.equal(diffPolicy(saved, removed).body.rebates[0].op, 'delete')
  assert.equal(diffPolicy(saved, removed).body.gift.op, 'delete')
  removed.freight.value = ''
  assert.equal(diffPolicy(saved, removed).body.freight, undefined)
  const custom = policySnapshot({ gift: gift({ tiers: [{ ...gift().tiers[0], label: '常规搭赠' }] }) })
  const updated = changeQuickGift(policyDraft(custom), custom, product, 'gift_quantity', '3')
  assert.equal(diffPolicy(custom, updated).body.gift.value.tiers[0].label, '常规搭赠')
})

test('组合返利、拆分/多档/异品、停用或有效期及阻断规则交给行详情', () => {
  for (const rebates of [[rebate(), rebate({ type_id: 2 })], [rebate({ unit_id: 9 })], [rebate({ ends_on: '2026-12-31' })]]) {
    const snapshot = policySnapshot({ rebates })
    assert.equal(quickRebate(policyDraft(snapshot), snapshot), null)
  }
  const tier = gift().tiers[0]
  for (const rule of [gift({ no_auto_gift: true }), gift({ enabled: false }), gift({ starts_on: '2026-01-01' }),
    gift({ tiers: [tier, { ...tier, buy_quantity: 20 }] }), gift({ tiers: [{ ...tier, gift_product_id: 4 }] }),
    gift({ tiers: [{ ...tier, split: [{ quantity: 2, business_type: '促销' }] }] })]) {
    assert.equal(quickGift(policyDraft(policySnapshot({ gift: rule })), '2'), null)
  }
})

test('两行相继保存读回，第一行的读回和第二行的 403 都保留另一行', async () => {
  const requests = []
  let rejectSecond = true
  const api = async (path, body, method, options) => {
    requests.push([path, body, method, options])
    if (body.product_id === 3 && rejectSecond) throw Object.assign(new Error('无权维护规则'), { status: 403 })
    return { customer_id: 1, product_id: body.product_id, rebates: [
      { type_id: 1, unit_id: null, rule: rebate({ product_id: body.product_id, rate_bps: body.rebates[0].value.rate_bps, version: 2 }) },
    ] }
  }
  const make = item => createCustomerPolicyRow({ api, customerId: '1', product: item, baseline: blank })
  const first = make(product), second = make({ id: '3', label: '商品 B' })
  first.edit(next => changeQuickRebate(next, blank, '0'))
  second.edit(next => changeQuickRebate(next, blank, '2.50'))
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
  assert.equal(guard.canLeave('切换客户'), true)
  assert.deepEqual(requests.map(([path, body, method, options]) => [path, body.product_id, method, options.capability]),
    [2, 3, 3].map(id => ['/admin/customer-policies/1', id, 'PUT', 'can_manage_rules']))
})

test('冲突只重读本行；采用最新值后，未修改的规则不进入重试', async () => {
  const original = policySnapshot({ rebates: [rebate()], gift: gift(), freight: null })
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
    assert.match(path, /customer_id=1&product_id=2/)
    return { rates: [{ customer_id: 1, product_id: 2, unit_cents: 0 }] }
  } })
  row.edit(draft => changeQuickRebate(draft, original, '4.75'))
  assert.equal(await row.save(), false)
  assert.equal(row.getSnapshot().phase, 'conflict')
  assert.equal(row.getSnapshot().draft.rebates[0].value, '4.75')
  row.adopt()
  assert.equal(row.getSnapshot().draft.freight.value, '0.00')
  assert.equal(row.getSnapshot().draft.gift.form.no_auto_gift, true)
  assert.equal(await row.save(), true)
  assert.equal(writes[1].rebates[0].expected.version, 2)
  assert.equal(writes[1].gift, undefined)
  assert.equal(writes[1].freight, undefined)
})
