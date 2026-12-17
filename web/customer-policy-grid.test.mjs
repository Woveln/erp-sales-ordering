import assert from 'node:assert/strict'
import { test } from 'node:test'
import { changeGiftTierQuantity, changeQuickGift, changeQuickRebate, changeQuickRebateMethod, createCustomerPolicyRow, newProductRebate, quickGift, quickRebate,
  readCustomerPolicyRows, rowIsDirty } from './src/customer-policy-grid.js'
import { createPolicyActionGuard, diffPolicy, policyDraft, policySnapshot, reconcilePolicy } from './src/policy-editor-state.js'

const product = { id: '2', label: '商品 A', main_unit_name: '件' }
const blank = policySnapshot({ freight: {}, remark: null })
const rate = (unit_cents, revision = 1) => ({ customer_id: 1, product_id: 2, unit_cents, revision, main_unit_name: '件' })
const newRate = unit_cents => ({ expected_revision: null, expected_unit_cents: null, unit_cents })
const rebate = (overrides = {}) => ({ id: 1, version: 1, updated_at: '2026-12-01T10:00:00+08:00',
  customer_id: 1, product_id: 2, type_id: 1, rate_bps: 250, enabled: true, main_unit_name: '件', ...overrides })
const gift = (overrides = {}) => ({ id: 2, version: 1, enabled: true, customer_id: 1, product_id: 2,
  tiers: [{ buy_quantity: 10, gift_quantity: 2, gift_product_id: 2 }], ...overrides })
const remark = (overrides = {}) => ({ customer_id: 1, product_id: 2, remark: '按季度结算', version: 'v1', ...overrides })

test('商品主单位运费单条保存与变零版本递增，不发 unit_id', async () => {
  const writes = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (_path, body) => {
    writes.push(body.freights)
    return { customer_id: 1, product_id: 2, rebates: [], freights: writes.length === 1 ? [rate(180, 1)] : [rate(0, 2)] }
  } })
  row.edit(next => ({ ...next, freight: { product: '1.80' } }))
  assert.equal(await row.save(), true)
  assert.deepEqual(writes[0], [newRate(180)])
  assert.equal('unit_id' in writes[0][0], false)
  row.edit(next => ({ ...next, freight: { product: '0' } }))
  assert.equal(await row.save(), true)
  assert.deepEqual(writes[1], [{ expected_revision: 1, expected_unit_cents: 180, unit_cents: 0 }])
  assert.deepEqual(row.getSnapshot().draft.freight, { product: '0.00' })
  assert.equal(rowIsDirty(row), false)
})

test('运费回执含 unit_id、错版本、错商品、漏项或重复均保留输入并重读', async () => {
  for (const freights of [[{ ...rate(9, 2), unit_id: 368 }], [rate(9, 1)], [{ ...rate(9, 2), product_id: 1 }], [], [rate(9, 2), rate(9, 2)]]) {
    const row = createCustomerPolicyRow({ customerId: '1', product, baseline: policySnapshot({ freight: { product: rate(180) } }),
      api: async (path, body) => {
        if (body) return { customer_id: 1, product_id: 2, rebates: [], freights }
        if (!path.includes('/freight?')) return []
        return { rates: [rate(180)] }
      } })
    row.edit(next => ({ ...next, freight: { product: '0.09' } }))
    assert.equal(await row.save(), false)
    assert.equal(row.getSnapshot().phase, 'conflict')
    row.adopt()
    assert.deepEqual(row.getSnapshot().draft.freight, { product: '0.09' })
  }
})

test('客户清单批量汇总返利、搭赠、分页主单位运费与备注，保留仅有备注商品', async () => {
  const paths = []
  const signal = new AbortController().signal
  const rows = await readCustomerPolicyRows(async (path, _body, method, options) => {
    paths.push(path)
    assert.equal(method, 'GET')
    assert.equal(options.signal, signal)
    if (path.includes('rebate-rules')) return [rebate(), rebate({ id: 6, type_id: 2 }), rebate({ customer_id: 9, product_id: 4 })]
    if (path.includes('gift-rules')) return [gift({ product_id: 3 })]
    if (path === '/admin/customer-policies/1') return [remark({ product_id: 6 })]
    if (path.includes('offset=0')) return { rates: [rate(125)], next_offset: 50 }
    return { rates: [{ customer_id: 1, product_id: 5, product_code: 'P05', revision: 1, unit_cents: 0 }], next_offset: null }
  }, '1', signal)
  assert.deepEqual([...rows.keys()], ['2', '3', '5', '6'])
  assert.deepEqual(rows.get('2').baseline.rebates.map(rule => rule.type_id), [1, 2])
  assert.equal(rows.get('2').baseline.freight.product.unit_cents, 125)
  assert.equal(rows.get('5').baseline.freight.product.unit_cents, 0)
  assert.equal(rows.get('6').baseline.remark.remark, '按季度结算')
})

test('未完整读取时不产生空基线', async () => {
  await assert.rejects(readCustomerPolicyRows(async path => path.includes('freight')
    ? { rates: [], next_offset: 0 } : [], '1'), /运费清单读取结果不完整/)
  await assert.rejects(readCustomerPolicyRows(async path => path.includes('freight') ? { rates: [] } :
    path === '/admin/customer-policies/1' ? [remark({ customer_id: 9 })] : [], '1'), /备注读取结果不完整或坐标不匹配/)
})

test('整商品一次写入返利、搭赠、主单位运费与备注，快捷编辑和清空恢复均无单位字段', async () => {
  const writes = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: blank, api: async (_path, body) => {
    writes.push(body)
    return { customer_id: 1, product_id: 2,
      rebates: body.rebates?.map((op, index) => ({ type_id: op.type_id, rule: op.op === 'delete' ? null : rebate({ id: index + 2, type_id: op.type_id, ...op.value }) })) ?? [],
      ...(body.gift && { gift: gift(body.gift.value) }),
      ...(body.freights && { freights: body.freights.map(op => rate(op.unit_cents)) }),
      ...(body.remark && { remark: remark({ remark: body.remark.text }) }) }
  } })
  row.edit(draft => changeQuickRebate(draft, blank, '1.25'))
  row.edit(draft => changeQuickGift(draft, blank, product, 'buy_quantity', '10'))
  row.edit(draft => changeQuickGift(draft, blank, product, 'gift_quantity', '2'))
  row.edit(draft => ({ ...draft, freight: { product: '3.00' }, remark: '季度返利' }))
  assert.equal(await row.save(), true)
  assert.equal(writes[0].rebates[0].value.per_unit_cents, 125)
  assert.equal('unit_id' in writes[0].rebates[0], false)
  assert.deepEqual(writes[0].gift.value.tiers[0], { buy_quantity: 10, gift_product_id: 2, gift_quantity: 2, label: '买10送2', repeat: false, max_uses: null })
  assert.deepEqual(writes[0].freights, [newRate(300)])
  assert.equal(row.getSnapshot().baseline.remark.remark, '季度返利')
  assert.equal(rowIsDirty(row), false)
})

test('多返利种类或拆分/多档/阻断搭赠交给详情编辑，非法数字与超长备注拦截保存', async () => {
  const multi = policySnapshot({ rebates: [rebate(), rebate({ id: 2, type_id: 2 })], freight: {} })
  assert.equal(quickRebate(policyDraft(multi), multi), null)
  const splitGift = policySnapshot({ gift: gift({ tiers: [{ buy_quantity: 10, gift_product_id: 2, gift_quantity: 2,
    split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] }] }), freight: {} })
  assert.equal(quickGift(policyDraft(splitGift), splitGift, '2'), null)
  const saved = policySnapshot({ rebates: [rebate({ rate_bps: 0 })], freight: {}, remark: null })
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: saved, api: async () => assert.fail('不可写入') })
  row.edit(next => changeQuickRebate(next, saved, '0.001'))
  assert.equal(await row.save(), false)
  assert.match(row.getSnapshot().errors['draft:saved-1'], /最多两位小数/)
  row.edit(() => ({ ...policyDraft(saved), remark: '😀'.repeat(101) }))
  assert.equal(await row.save(), false)
  assert.match(row.getSnapshot().errors.remark, /200 个 UTF-16/)
})

test('清空最后一档新增搭赠恢复未设置，切换方式清数值并保留备注冲突三方合并', async () => {
  const writes = []
  const baseline = policySnapshot({ remark: remark(), freight: {} })
  const latest = remark({ remark: '服务端更新', version: 'v2' })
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
  row.edit(next => changeQuickGift(next, baseline, product, 'buy_quantity', '5'))
  row.edit(next => changeQuickGift(next, baseline, product, 'buy_quantity', ''))
  assert.deepEqual(row.getSnapshot().draft.gift, policyDraft(baseline).gift)
  const switched = changeQuickRebateMethod(changeQuickRebate(policyDraft(blank), blank, '2'), blank, 'rate')
  assert.equal(quickRebate(switched, blank).value, '')
  assert.equal(changeGiftTierQuantity({ buy_quantity: '10', gift_quantity: '2', label: '买10送2' }, 'buy_quantity', '20').label, '买20送2')
  assert.equal(newProductRebate(policyDraft(blank), 2).type_id, '2')
  row.edit(next => ({ ...next, remark: '', freight: { product: '1' } }))
  assert.equal(await row.save(), false)
  assert.equal(row.getSnapshot().phase, 'conflict')
  row.adopt()
  assert.equal(await row.save(), true)
  assert.deepEqual(writes.map(body => body.remark.expected_version), ['v1', 'v2'])
  const guard = createPolicyActionGuard({ confirmDiscard: () => false })
  guard.register('grid', { dirty: () => rowIsDirty(row) })
  assert.equal(guard.canLeave('切换'), true)
})

test('冲突只重读本行；采用最新值后，未修改的规则不进入重试', async () => {
  const original = policySnapshot({ rebates: [rebate()], gift: gift(), freight: {} })
  const latest = rebate({ version: 2, rate_bps: 350 })
  const writes = []
  const row = createCustomerPolicyRow({ customerId: '1', product, baseline: original, api: async (path, body) => {
    if (body) {
      writes.push(body)
      if (writes.length === 1) throw Object.assign(new Error('版本冲突'), { status: 409 })
      return { customer_id: 1, product_id: 2, rebates: [{ type_id: 1, rule: rebate({ version: 3, rate_bps: 475 }) }] }
    }
    if (path.includes('rebate-rules')) return [latest]
    if (path.includes('gift-rules')) return [gift({ version: 3, no_auto_gift: true, tiers: [] })]
    if (path === '/admin/customer-policies/1?product_id=2') return []
    assert.match(path, /customer_id=1&product_id=2/)
    return { rates: [rate(0)] }
  } })
  row.edit(draft => changeQuickRebate(draft, original, '4.75'))
  assert.equal(await row.save(), false)
  assert.equal(row.getSnapshot().phase, 'conflict')
  assert.equal(row.getSnapshot().draft.rebates[0].value, '4.75')
  row.adopt()
  assert.equal(row.getSnapshot().draft.freight.product, '0.00')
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
  row.edit(next => ({ ...next, remark: '', freight: { product: '1' } }))
  assert.equal(await row.save(), false)
  const conflict = row.getSnapshot()
  assert.equal(conflict.phase, 'conflict')
  assert.deepEqual(conflict.latest.remark, latest)
  assert.equal(conflict.draft.remark, '')
  assert.equal(conflict.draft.freight.product, '1')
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
  row.edit(next => ({ ...next, remark: draft.remark + '字', freight: { product: '1' } }))
  assert.equal(await row.save(), false)
  assert.match(row.getSnapshot().errors.remark, /200 个 UTF-16/)
  assert.equal(row.getSnapshot().draft.remark, draft.remark + '字')
})
