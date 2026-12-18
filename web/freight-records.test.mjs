import assert from 'node:assert/strict'
import test from 'node:test'
import { adoptConfirmText, canAdoptFreight, createFreightRuleList, customerDisplayName, manualRecordRow, matchesFreightReadback, matchesFreightReceipt, productDisplayName,
  recordTimeText, unknownName } from './src/freight-records.js'

import { createPolicyActionGuard, createPolicyEditor, policySnapshot, refreshImportedPolicies } from './src/policy-editor-state.js'

const money = cents => '¥' + (cents / 100).toFixed(2)
const deferred = () => { let resolve, reject; const promise = new Promise((yes, no) => { resolve = yes; reject = no }); return { promise, resolve, reject } }
const flush = async () => { for (let i = 0; i < 10; i++) await Promise.resolve() }
const freightPage = cents => ({ rates: [{ customer_id: 1, product_id: 2, main_unit_name: '件', revision: 1, unit_cents: cents }], previous_offset: null, next_offset: null })
const coordinate = { customer_id: '1', product_id: '2' }

test('运费原价保存接受未变的版本，读回可继续使用同一版本编辑', async () => {
  const receipt = freightPage(125).rates[0]
  const list = createFreightRuleList({ read: async () => freightPage(125) })
  assert.equal(matchesFreightReceipt(receipt, coordinate, { unit_cents: 125, expected_revision: 1 }, true), true)
  assert.equal(await list.reload('/admin/freight?customer_id=1&product_id=2'), true)
  assert.equal(matchesFreightReadback(list.currentRule(coordinate), receipt), true)
})

test('运费变价需要新版回执，拒绝错误金额、带 unit_id 和旧版本', () => {
  const input = { unit_cents: 150, expected_revision: 1 }
  const receipt = { ...freightPage(150).rates[0], revision: 4 }
  assert.equal(matchesFreightReceipt(receipt, coordinate, input, false), true)
  for (const invalid of [null, { revision: 1 }, { unit_cents: 125 }, { unit_id: 369 }, { unit_id: null }, { customer_id: 2 }, { product_id: 3 }]) {
    assert.equal(matchesFreightReceipt(invalid && { ...receipt, ...invalid }, coordinate, input, false), false)
  }
  assert.equal(matchesFreightReceipt(receipt, coordinate, input, true), false)
})

test('运费新增零值、改为零值和零值原价保存都能核对回执', () => {
  const receipt = { ...freightPage(0).rates[0], revision: 2 }
  assert.equal(matchesFreightReceipt(receipt, coordinate, { unit_cents: 0, expected_revision: null }, false), true)
  assert.equal(matchesFreightReceipt(receipt, coordinate, { unit_cents: 0, expected_revision: 1 }, false), true)
  assert.equal(matchesFreightReceipt(receipt, coordinate, { unit_cents: 0, expected_revision: 2 }, true), true)
  assert.equal(matchesFreightReadback({ ...receipt }, receipt), true)
})

test('运费重读发现同价不同版本、金额变化或规则消失均不采纳为编辑基线', () => {
  const receipt = freightPage(125).rates[0]
  for (const change of [null, { revision: 3 }, { unit_cents: 0 }, { unit_id: 369 }]) {
    assert.equal(matchesFreightReadback(change && { ...receipt, ...change }, receipt), false)
  }
})

test('同客户商品唯一定位，手填记录缺标识或版本不能采纳', () => {
  const initialPage = freightPage(180)
  const list = createFreightRuleList({ initialPage })
  assert.equal(list.currentRule({ customer_id: 1, product_id: 2 }).unit_cents, 180)
  assert.equal(canAdoptFreight({ id: 9, customer_id: 1, product_id: 2 }), false)
  assert.equal(canAdoptFreight({ id: 9, customer_id: 1, product_id: 2, current_revision: null }), true)
  assert.equal(canAdoptFreight({ id: 9, customer_id: 1, product_id: 2, current_revision: 1 }), true)
})

test('#25 运费清单用名称显示，缺失时明确「未知客户/商品（ID）」', () => {
  assert.equal(customerDisplayName({ customer_id: 1, customer_name: '禾川商贸（模拟）' }), '禾川商贸（模拟）')
  assert.equal(customerDisplayName({ customer_id: 123, customer_name: '  ' }), '未知客户（123）')
  assert.equal(customerDisplayName({ customer_id: null }), '未知客户（未知编号）')
  assert.equal(productDisplayName({ product_id: 1, product_name: '荞麦窝窝头', product_code: 'DEMO-001' }),
    '荞麦窝窝头（DEMO-001）')
  assert.equal(productDisplayName({ product_id: 2, product_name: '红糖馒头' }), '红糖馒头')
  assert.equal(productDisplayName({ product_id: 456 }), '未知商品（456）')
  assert.equal(unknownName('商品', 7), '未知商品（7）')
})

test('#25 手动录入记录：时间只到分钟，金额与数量缺字段不猜 0', () => {
  assert.equal(recordTimeText('2026-12-07T06:30:45+08:00'), '2026-12-07 06:30')
  assert.equal(recordTimeText('2026-12-07 06:30:45'), '2026-12-07 06:30')
  assert.equal(recordTimeText(''), '—')
  const row = manualRecordRow({ id: 9, created_at: '2026-12-07T06:30:45+08:00', order_number: 'SO-20261207-0001',
    customer_id: 1, customer_name: '禾川商贸（模拟）', product_id: 2, product_name: '红糖馒头', product_code: 'DEMO-002',
    freight_unit_cents: 120, quantity: 2 })
  assert.deepEqual(row, { id: 9, time: '2026-12-07 06:30', orderNumber: 'SO-20261207-0001',
    customer: '禾川商贸（模拟）', product: '红糖馒头（DEMO-002）', unitCents: 120, totalCents: null, quantity: 2 })
  // 缺价格时显示「—」，不能把缺失当成 0.00。
  const missing = manualRecordRow({ id: 10, product_id: 3 })
  assert.equal(missing.unitCents, null)
  assert.equal(missing.quantity, null)
  assert.equal(missing.orderNumber, '—')
  assert.equal(missing.customer, '未知客户（未知编号）')
})

test('#25 「设为规则」二次确认按主单位写清客户、商品与折算后金额', () => {
  const text = adoptConfirmText({ id: 9, customer_id: 1, customer_name: '禾川商贸（模拟）',
    product_id: 2, product_name: '红糖馒头', unit_id: 369, unit_name: '包', freight_unit_cents: 5,
    adoption_unit_cents: 100, main_unit_name: '件' }, money)
  assert.match(text, /禾川商贸（模拟）/)
  assert.match(text, /红糖馒头/)
  assert.match(text, /每件运费设为 ¥1\.00/)
  assert.match(text, /覆盖/)
})

test('P1-3 successful import waits for fresh 250-cent freight list before releasing page latch', async () => {
  const gate = deferred(), calls = []
  let reads = 0
  const list = createFreightRuleList({ read: async path => { calls.push(path); return ++reads === 1 ? freightPage(120) : gate.promise } })
  await list.reload('/admin/freight?customer_id=1&offset=0')
  assert.equal(list.getSnapshot().page.rates[0].unit_cents, 120)
  const oldRow = list.getSnapshot().page.rates[0]
  const guard = createPolicyActionGuard()
  guard.register('freight-management', { dirty: () => false, reload: () => list.reload() })
  const release = guard.acquire('importing')
  const afterImport = guard.reloadEditors().finally(release)
  await flush()
  assert.equal(guard.getSnapshot().phase, 'importing')
  assert.equal(list.getSnapshot().phase, 'loading')
  assert.equal(list.getSnapshot().page, null, 'old row cannot prefill the edit form')
  assert.equal(list.currentRule(oldRow), null)
  assert.equal(guard.acquire('saving'), null)
  gate.resolve(freightPage(250))
  assert.equal(await afterImport, true)
  assert.equal(guard.getSnapshot().phase, 'idle')
  assert.equal(list.getSnapshot().page.rates[0].unit_cents, 250)
  assert.equal(list.currentRule(oldRow).unit_cents, 250, 'even a delayed click resolves only the newly read price')
  assert.deepEqual(calls, ['/admin/freight?customer_id=1&offset=0', '/admin/freight?customer_id=1&offset=0'])
})

test('P1-3 failed post-import freight read keeps stale rows unavailable until explicit retry succeeds', async () => {
  let fail = false
  const list = createFreightRuleList({ read: async () => { if (fail) throw new Error('GET failed'); return freightPage(fail === null ? 250 : 120) } })
  await list.reload('/admin/freight?offset=0')
  fail = true
  assert.equal(await list.reload(), false)
  assert.equal(list.getSnapshot().phase, 'error'); assert.equal(list.getSnapshot().page, null)
  assert.equal(list.getSnapshot().error, 'GET failed')
  fail = null
  assert.equal(await list.reload(), true)
  assert.equal(list.getSnapshot().phase, 'ready'); assert.equal(list.getSnapshot().error, '')
  assert.equal(list.getSnapshot().page.rates[0].unit_cents, 250)
})

test('P1-3 freight late old-filter responses cannot restore a stale import list, incomplete reads fail closed', async () => {
  const old = deferred(), fresh = deferred()
  let calls = 0
  const list = createFreightRuleList({ read: () => ++calls === 1 ? old.promise : fresh.promise })
  const a = list.reload('/admin/freight?customer_id=1'), b = list.reload('/admin/freight?customer_id=2')
  fresh.resolve(freightPage(250)); assert.equal(await b, true)
  old.resolve(freightPage(120)); assert.equal(await a, false)
  assert.equal(list.getSnapshot().page.rates[0].unit_cents, 250)
  const incomplete = createFreightRuleList({ read: async () => ({}) })
  assert.equal(await incomplete.reload('/admin/freight'), false)
  assert.match(incomplete.getSnapshot().error, /不完整/)
})

test('P1-3 list refresh does not cause a second destructive reload of the unified editor snapshot', async () => {
  let reads = 0, listSignals = 0
  const editor = createPolicyEditor({ contextKey: '1/all', read: async () => {
    reads++
    return policySnapshot({ rebates: [{ id: 1, type_id: 1, rate_bps: reads === 1 ? 400 : 800, version: reads }] })
  } })
  await editor.reload()
  const guard = createPolicyActionGuard()
  guard.register('editor', { dirty: () => false, reload: () => editor.reload({ discard: true }) })
  const release = guard.acquire('importing')
  assert.equal(await refreshImportedPolicies(guard, () => { listSignals++ }), true)
  release()
  assert.equal(reads, 2); assert.equal(listSignals, 1)
  assert.equal(editor.getSnapshot().draft.rebates[0].value, '8')
})

test('采纳确认文案拒绝超出 0 至 10000 元范围的自动折算分值', () => {
  assert.match(adoptConfirmText({ customer_id: 1, product_id: 2, adoption_unit_cents: 1000000 }, v => String(v)), /设为 1000000？/)
  assert.match(adoptConfirmText({ customer_id: 1, product_id: 2, adoption_unit_cents: 1000001 }, v => String(v)), /设为 待人工确认金额？/)
  assert.match(adoptConfirmText({ customer_id: 1, product_id: 2, adoption_unit_cents: -1 }, v => String(v)), /设为 待人工确认金额？/)
})
