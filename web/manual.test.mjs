import { test } from 'node:test'
import assert from 'node:assert/strict'
import { MANUAL_CATALOG, MANUAL_GATES, manualAudience, manualGateAllows, manualGroupsFor,
  manualIdentityKey, manualTopicsFor, resolveManualTopic } from './src/manual/index.js'
import { assertManualText, loadManualTopics, validateManualTopics } from './manual-topics.mjs'
import { loadManualAssets } from './manual-assets.mjs'

const admin = { role: 'admin', staff: true, username: '沈禾', can_open_order: true,
  can_manage_rules: true, can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true,
  can_use_manual_terms: true, can_submit_contract: true, can_lookup_contract: true }
const staff = { role: 'staff', staff: true, username: '林禾', can_open_order: true }
const customer = { role: 'customer', staff: false, username: '青谷', can_open_order: true }
const step = (key, gate) => ({ key, title: '查看内容', text: '打开页面查看内容。', ...(gate ? { gate } : {}) })
const topics = MANUAL_CATALOG.map(entry => ({ id: entry.id, variants: (entry.id === 'gift-split'
  ? ['rules', 'sales', 'orders'] : ['default']).map(key => ({ key, title: entry.id.startsWith('customer-') ? '日常订货' : entry.id,
  intro: '查看日常操作。', steps: [step('base'), ...MANUAL_GATES.map(gate => step(gate, gate))] })) }))
const ids = identity => manualTopicsFor(identity, topics).map(topic => topic.id)
const assertIds = (identity, expected) => assert.deepEqual(new Set(ids(identity)), new Set(expected))
const base = ['orders', 'prices', 'gift-report', 'gift-split']
const opening = ['sales-entry', 'drafts']
const rules = ['rebate-rules', 'gift-rules', 'freight', 'imports']

test('manual permission matrix uses explicit role, strict capability bits, navigation and tab intersections', () => {
  assertIds(admin, [...base, ...opening, ...rules, 'rebate-report', 'personnel', 'settings'])
  assertIds({ ...admin, can_open_order: false }, [...base, ...rules, 'rebate-report', 'personnel', 'settings'])
  assertIds(staff, [...base, ...opening])
  assertIds({ ...staff, role: 'review_finance', can_view_rebates: true }, [...base, ...opening, 'rebate-report'])
  assertIds({ staff: true, role: 'staff' }, base)
  for (const [bit, extra] of [['can_manage_rules', rules], ['can_manage_personnel', ['personnel']],
    ['can_manage_settings', ['settings']], ['can_view_rebates', ['rebate-report']]]) {
    assertIds({ staff: true, role: 'staff', [bit]: true }, [...base, ...extra])
    assertIds({ staff: true, role: 'staff', [bit]: 'true' }, base)
  }
  assertIds(customer, ['customer-buy', 'customer-orders'])
  assertIds({ ...customer, can_open_order: false }, ['customer-orders'])
  assertIds({ ...admin, role: 'customer' }, ['customer-buy', 'customer-orders'])
  assertIds({ staff: false, can_open_order: true }, ['customer-buy', 'customer-orders'])
  assertIds({ staff: true }, base)
  for (const identity of [null, undefined, {}, { role: 'admin' }, { role: '', staff: true }, { role: 'alien', staff: true }, { role: 'staff', staff: false }]) {
    assertIds(identity, [])
    assert.equal(manualAudience(identity), 'unknown')
  }
})

test('manual steps narrow direct submission, manual terms, price sync, review, lookup and customer repeat independently', () => {
  assert.equal(manualGateAllows('manual-terms', staff), false)
  assert.equal(manualGateAllows('submit-review', staff), true)
  assert.equal(manualGateAllows('submit-contract', staff), false)
  assert.equal(manualGateAllows('manual-terms', { ...staff, can_use_manual_terms: true }), true)
  assert.equal(manualGateAllows('lookup-contract', { ...staff, can_lookup_contract: true }), true)
  assert.equal(manualGateAllows('review-orders', { ...staff, can_review: true }), false)
  assert.equal(manualGateAllows('review-orders', { ...staff, role: 'review_finance' }), true)
  assert.equal(manualGateAllows('admin-price-sync', { ...staff, can_manage_rules: true }), false)
  assert.equal(manualGateAllows('admin-price-sync', { ...admin, can_manage_rules: false }), true)
  const noOpen = { ...customer, can_open_order: false }
  const orders = manualTopicsFor(noOpen, topics)[0]
  assert.equal(orders.id, 'customer-orders')
  assert.ok(orders.steps.some(item => item.key === 'base'))
  assert.ok(!orders.steps.some(item => item.key === 'customer-open-order'))
  assert.equal(manualGateAllows('anything-new', admin), false)
  assert.equal(manualGateAllows('order-lookup-image', { ...staff, can_lookup_contract: true }), true)
  assert.equal(manualGateAllows('order-lookup-image', { ...staff, can_lookup_contract: true, can_open_order: false }), false)
  assert.equal(manualGateAllows('order-lookup-image', staff), false)
  assert.equal(manualGateAllows('order-review-image', admin), true)
  assert.equal(manualGateAllows('order-review-image', { ...admin, can_submit_contract: false }), false)
  assert.equal(manualGateAllows('order-review-image', { ...admin, role: 'staff' }), false)
})

test('gift split moves once to its allowed group with exact step subsets', async () => {
  const registry = await loadManualTopics()
  const pick = identity => manualTopicsFor(identity, registry.topics).find(topic => topic.id === 'gift-split')
  for (const [identity, keys, page] of [
    [admin, ['entry', 'config', 'saved', 'order', 'detail'], 'policies'],
    [{ ...admin, can_open_order: false }, ['entry', 'config', 'saved', 'detail'], 'policies'],
    [staff, ['order', 'detail'], 'new'],
    [{ ...staff, can_open_order: false }, ['detail'], 'orders'],
  ]) {
    const topic = pick(identity)
    assert.deepEqual(topic.steps.map(item => item.key), keys)
    assert.equal(topic.page, page)
    assert.equal(pick(identity)?.tips?.length ?? 0, identity.can_manage_rules ? 3 : 0)
  }
  assert.equal(manualGroupsFor(customer, manualTopicsFor(customer, topics)).length, 2)
  assert.equal(new Set(manualGroupsFor(admin, manualTopicsFor(admin, topics)).flatMap(group => group.topics).map(topic => topic.id)).size, 13)
})

test('identity/session/capability changes reset the manual instance and stale selection falls into visible set', () => {
  const key = manualIdentityKey(admin, 1)
  assert.notEqual(key, manualIdentityKey({ ...admin, username: '林禾' }, 1))
  assert.notEqual(key, manualIdentityKey(admin, 2))
  for (const bit of Object.keys(admin).filter(key => key.startsWith('can_'))) assert.notEqual(key, manualIdentityKey({ ...admin, [bit]: false }, 1))
  const visible = manualTopicsFor(customer, topics)
  assert.equal(resolveManualTopic('settings', visible, customer), visible[0])
  assert.equal(resolveManualTopic('customer-guide', visible, customer), visible[0])
  assert.equal(resolveManualTopic('orders', [], {}), null)
})

test('customer fallback is atomic and no-open preserves only personal order instructions', () => {
  const full = manualTopicsFor(customer, [])
  assert.equal(full[0].id, 'customer-guide')
  assert.equal(full[0].steps.length, 2)
  const readOnly = manualTopicsFor({ ...customer, can_open_order: false }, [])
  assert.deepEqual(readOnly[0].steps.map(item => item.key), ['orders'])
  assert.throws(() => validateManualTopics(topics.filter(topic => topic.id === 'customer-buy')), /双专题/)
})

test('topic schema, gates, protected shots, normalized wording and final checklist fail closed', async () => {
  const registry = await loadManualTopics()
  assert.ok(registry.topics.some(topic => topic.id === 'gift-split'))
  assert.ok(Array.isArray(registry.missing))
  assert.throws(() => validateManualTopics(registry.topics, { final: true }), /缺少专题/)
  for (const word of ['测\u200b试', 'ＤＥＭＯ', 'M O C K', '验 收', '模拟']) assert.throws(() => assertManualText(word), /不允许/)
  for (const word of ['搭赠', '合同', 'E R P', '管理员']) assert.throws(() => assertManualText(word, true), /不允许/)
  const topic = { id: 'sales-entry', variants: [{ key: 'default', title: '销售开单', intro: '填写日常订单。', steps: [step('base')] }] }
  assert.throws(() => validateManualTopics([{ ...topic, url: '/other' }]), /字段/)
  topic.variants[0].steps.push({ ...step('line'), image: { stem: 'sales-entry-02-line', alt: '商品明细', width: 1440, height: 900 } })
  assert.throws(() => validateManualTopics([topic]), /指定 gate/)
  topic.variants[0].steps[1].gate = 'manual-terms'
  assert.equal(validateManualTopics([topic]).images.length, 1)
  const limited = manualTopicsFor(staff, [topic])[0]
  assert.deepEqual(limited.steps.map(step => step.key), ['base'])
  const enabled = manualTopicsFor({ ...staff, can_use_manual_terms: true }, [topic])[0]
  assert.equal(enabled.steps[1].image.stem, 'sales-entry-02-line')
  topic.variants[0].steps[1].gate = 'unknown'
  assert.throws(() => validateManualTopics([topic]), /未知手册 gate/)
  for (const topic of registry.topics) assertManualText(JSON.stringify(topic))
  await loadManualAssets(registry)
})
