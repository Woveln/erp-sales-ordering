import test from 'node:test'
import assert from 'node:assert/strict'
import { createPolicyEditor, createPolicyState, policyEditorReducer, policySnapshot, policyDraft, rebateForm,
  diffPolicy, reconcilePolicy, createPolicyActionGuard, guardedPolicyImport, moneyCents,
  persistedRebateRule, normalizeRebateDrafts, readGeneralPolicyLists, refreshImportedPolicies } from './src/policy-editor-state.js'
import { browserModes, withMissingBrowserApis } from './browser-capabilities.helper.mjs'
import { readPolicySnapshot } from './src/use-policy-editor.js'
const deferred = () => { let resolve, reject; const promise = new Promise((yes, no) => { resolve = yes; reject = no }); return { promise, resolve, reject } }
const flush = async () => { for (let i = 0; i < 10; i++) await Promise.resolve() }
const rule = (id = 1, type_id = 1, rate_bps = 100, extras = {}) => ({ id, type_id, customer_id: 1, product_id: 2, unit_id: null,
  rate_bps, per_unit_cents: null, enabled: true, starts_on: null, ends_on: null, version: 1, updated_at: 'v1', ...extras })
const snapshot = (rebates = [rule()], freight = null, gift = null) => policySnapshot({ rebates, freight: freight == null ? {} : { 368: { unit_cents: freight, revision: 1 } }, gift })
const editValue = (editor, value, index = 0) => editor.edit(D => { D.rebates[index].value = value; return D })
const setup = async (options = {}) => {
  const e = createPolicyEditor({ contextKey: '1/product/2', read: async () => snapshot(), write: async () => ({}), ...options })
  await e.reload(); return e
}

test('通用列表读取跟随导入锁，失败不变成空列表，重试仅重新读取', async () => {
  const guard = createPolicyActionGuard()
  const started = []
  const readGift = deferred()
  const signal = new AbortController().signal
  let result
  let retry = false
  const api = async (path, body, method, options) => {
    started.push({ path, body, method, options })
    if (path.includes('gift-rules')) return retry ? [{ id: 9 }] : readGift.promise
    return []
  }
  guard.register('general', { dirty: () => false, reload: async () => {
    result = await readGeneralPolicyLists(api, signal)
    return result.every(list => list.value !== null)
  } })
  const release = guard.acquire('importing')
  const pending = refreshImportedPolicies(guard, () => {}).finally(release)
  let settled = false
  void pending.then(() => { settled = true })
  await flush()
  assert.equal(settled, false)
  assert.equal(guard.getSnapshot().phase, 'importing')
  readGift.reject(new Error('模拟搭赠列表 HTTP 503'))
  assert.equal(await pending, false)
  assert.deepEqual(result, [{ value: [], error: '' }, { value: null, error: '模拟搭赠列表 HTTP 503' }])
  retry = true
  assert.equal(await refreshImportedPolicies(guard, () => {}), true)
  assert.deepEqual(result[1], { value: [{ id: 9 }], error: '' })
  assert.deepEqual(started.map(({ path }) => path), [
    '/admin/rebate-rules?scope=category', '/admin/gift-rules?scope=all',
    '/admin/rebate-rules?scope=category', '/admin/gift-rules?scope=all',
  ])
  assert(started.every(request => request.method === 'GET' && request.body === undefined && request.options.signal === signal))
})

for (const mode of browserModes) {
  test(`joint policy editing and authoritative save (${mode})`, () => withMissingBrowserApis(mode, async () => {
    const tier = (buy_unit_id, buy_quantity) => ({ buy_unit_id, buy_quantity, gift_quantity: 2, label: undefined,
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] })
    const gift = { id: 20, customer_id: 1, product_id: 2, version: 1, enabled: true, tiers: [tier(null, 10), tier(2, 5)] }
    const unknown = policySnapshot({ gift, freight: undefined })
    assert.deepEqual(unknown, { rebates: [], gift, freight: undefined })
    assert.notEqual(unknown.gift.tiers[0].split[0], gift.tiers[0].split[0])
    let writes = 0
    const read = ticket => readPolicySnapshot(async path => {
      if (path === '/admin/rebate-rules?scope=customer_product') return [rule()]
      if (path === '/admin/gift-rules?scope=customer') return [gift]
      if (path === '/admin/customer-policies/1?product_id=2') return []
      assert.equal(path, '/admin/freight?customer_id=1&product_id=2&offset=0')
      return { rates: [] }
    }, 1, 2, ticket)
    const editor = await setup({ read, write: async body => {
      writes++
      if (writes === 2) {
        assert.deepEqual(body, { gift: { op: 'delete', expected: { id: 20, version: 2, updated_at: undefined } } })
        return { gift: null }
      }
      assert.deepEqual(Object.keys(body), ['rebates', 'gift'])
      assert.equal(body.rebates[0].value.rate_bps, 250)
      assert.equal(body.gift.expected.version, 1)
      assert.deepEqual(body.gift.value.tiers.map(row => row.buy_unit_id), [2, null])
      assert.deepEqual(body.gift.value.tiers[1].split, gift.tiers[0].split)
      return { rebates: [{ type_id: 1, unit_id: null, rule: rule(1, 1, 250, { version: 2 }) }],
        gift: { ...body.gift.value, id: 20, version: 2, tiers: [...body.gift.value.tiers].reverse() } }
    } })
    const initial = editor.getSnapshot()
    assert.equal(initial.phase, 'ready')
    editor.edit(draft => { draft.gift.form.tiers.reverse(); return draft })
    const reordered = editor.getSnapshot()
    assert.equal(diffPolicy(reordered.baseline, reordered.draft).dirty, false)
    assert.deepEqual(reordered.draft.gift.form.tiers.map(row => row.buy_unit_id), ['2', ''])
    assert.deepEqual(initial.draft.gift.form.tiers.map(row => row.buy_unit_id), ['', '2'])
    editor.edit(draft => { draft.gift.form.tiers[0].split[0].business_type = '样品'; draft.rebates[0].value = '2.5'; return draft })
    assert.equal(reordered.draft.gift.form.tiers[0].split[0].business_type, '赠送')
    assert.equal(await editor.save(), true)
    const saved = editor.getSnapshot()
    assert.equal(saved.baseline.gift.version, 2)
    assert.equal(saved.baseline.rebates[0].version, 2)
    assert.equal(diffPolicy(saved.baseline, saved.draft).dirty, false)
    editor.edit(draft => { draft.gift.state = 'deleted'; return draft })
    assert.equal(await editor.save(), true)
    assert.equal(editor.getSnapshot().baseline.gift, null)
    assert.equal(editor.getSnapshot().draft.gift.state, 'absent')
    assert.equal(writes, 2)
    editor.dispose()
  }))
}

test('P1-C untouched B row adopts S amount/version, only local A is in PUT', () => {
  const B = snapshot([rule(1, 1, 100), rule(2, 2, 200)])
  const D = policyDraft(B); D.rebates[0].value = '3'
  const S = snapshot([rule(1, 1, 100, { version: 2 }), rule(2, 2, 900, { version: 5, updated_at: 'v5' })])
  const merged = reconcilePolicy(B, D, S)
  assert.equal(merged.draft.rebates[1].value, '9')
  assert.equal(merged.baseline.rebates[1].version, 5)
  assert.equal(merged.diff.body.rebates.length, 1)
  assert.equal(merged.diff.body.rebates[0].value.rate_bps, 300)
  assert.deepEqual(merged.diff.body.rebates[0].expected, { id: 1, version: 2, updated_at: 'v1' })
})

test('P1-C remote additions included, untouched deletions disappear; UI UID is not coordinate', () => {
  const B = snapshot([rule(1, 1), rule(2, 2)])
  const D = policyDraft(B); D.rebates[0].uid = 'random-ui-id'; D.rebates[0].value = '3'
  const S = snapshot([rule(1, 1), rule(3, 3, 700)])
  const merged = reconcilePolicy(B, D, S)
  assert.deepEqual(merged.draft.rebates.map(row => row.type_id), ['1', '3'])
  assert.equal(merged.draft.rebates[0].uid, 'random-ui-id')
  assert.equal(merged.draft.rebates[1].value, '7')
  assert.equal(merged.diff.body.rebates.length, 1)
})

test('P1-C disjoint field merge preserves remote dates/enabled and local amount only', () => {
  const B = snapshot(), D = policyDraft(B); D.rebates[0].value = '5'
  const S = snapshot([rule(1, 1, 100, { enabled: false, starts_on: '2026-11-01', ends_on: '2026-12-31', version: 8 })])
  const merged = reconcilePolicy(B, D, S)
  assert.equal(merged.draft.rebates[0].value, '5'); assert.equal(merged.draft.rebates[0].enabled, false)
  assert.equal(merged.draft.rebates[0].ends_on, '2026-12-31')
  assert.equal(merged.items[0].kind, 'pending'); assert.deepEqual(merged.items[0].fields, [])
  assert.equal(merged.diff.body.rebates[0].expected.version, 8)
})

test('P1-C same-field conflict explicitly includes B/D/S; remote delete reconstructs expected=null', () => {
  const B = snapshot(), D = policyDraft(B); D.rebates[0].value = '5'
  const conflict = reconcilePolicy(B, D, snapshot([rule(1, 1, 900)]))
  assert.equal(conflict.items[0].kind, 'conflict')
  assert.equal(conflict.items[0].B.rate_bps, 100); assert.equal(conflict.items[0].D.rate_bps, 500); assert.equal(conflict.items[0].S.rate_bps, 900)
  const gone = reconcilePolicy(B, D, snapshot([]))
  assert.equal(gone.items[0].kind, 'gone'); assert.match(gone.items[0].detail, /重建/)
  assert.equal(gone.diff.body.rebates[0].expected, null)
})

test('P1-C local delete/remote update uses latest stamp and asks to delete new version', () => {
  const B = snapshot(), D = policyDraft(B); D.rebates = []
  const merged = reconcilePolicy(B, D, snapshot([rule(1, 1, 300, { version: 6, updated_at: 'v6' })]))
  assert.equal(merged.items[0].kind, 'deleteChanged'); assert.match(merged.items[0].detail, /删除.*最新版本/)
  assert.deepEqual(merged.diff.body.rebates[0], { type_id: 1, unit_id: null, op: 'delete', expected: { id: 1, version: 6, updated_at: 'v6' } })
})

test('new business row merges by coordinate; blank placeholder stays separate from the remote row', () => {
  const B = snapshot([]), D = policyDraft(B)
  D.rebates.push({ ...rebateForm(null, 'new-1'), value: '4' })
  const merged = reconcilePolicy(B, D, snapshot([rule(9, 1, 200, { version: 3 })]))
  assert.equal(merged.draft.rebates.length, 1); assert.equal(merged.items[0].kind, 'conflict')
  assert.equal(merged.diff.body.rebates[0].expected.id, 9)
  D.rebates[0].value = ''
  const placeholder = reconcilePolicy(B, D, snapshot([rule(9, 1, 200)]))
  assert.equal(placeholder.draft.rebates.length, 2); assert.equal(placeholder.draft.rebates[0].value, '2')
  assert.equal(placeholder.draft.rebates[1].value, ''); assert.equal(placeholder.draft.rebates[1].uid, 'new-1')
  assert.equal(placeholder.diff.empty, true); assert.equal(placeholder.diff.dirty, true)
})

test('P1-1 4%/7% + 4.5% edit + overlapping blank: 409 D=450 survives adoption and saves with latest stamp', async () => {
  const B = snapshot([rule(1, 1, 400), rule(2, 2, 700)])
  const S = snapshot([rule(1, 1, 620, { version: 2, updated_at: 'v2' }), rule(2, 2, 700)])
  let reads = 0
  const payloads = []
  const e = await setup({ read: async () => ++reads === 1 ? B : S,
    write: async body => {
      payloads.push(body)
      if (payloads.length === 1) throw Object.assign(new Error('conflict'), { status: 409 })
      return { rebates: [{ type_id: 1, unit_id: null, rule: rule(1, 1, 450, { version: 3, updated_at: 'v3' }) }] }
    } })
  editValue(e, '4.5')
  e.edit(D => ({ ...D, rebates: [...D.rebates, rebateForm(null, 'blank-overlap')] }))
  const drafts = e.getSnapshot().draft.rebates
  assert.equal(persistedRebateRule(drafts[0], B.rebates).id, 1)
  assert.equal(persistedRebateRule(drafts[2], B.rebates), null, 'new row must not lock kind/unit at the occupied coordinate')
  assert.equal(await e.save(), false)
  assert.equal(payloads[0].rebates.length, 1); assert.equal(payloads[0].rebates[0].value.rate_bps, 450)
  const state = e.getSnapshot(), conflict = reconcilePolicy(state.baseline, state.draft, state.latest)
  assert.equal(conflict.items.find(item => item.key === '1:all').D.rate_bps, 450)
  e.adopt()
  assert.deepEqual(e.getSnapshot().draft.rebates.map(row => row.value), ['4.5', '7', ''])
  assert.equal(persistedRebateRule(e.getSnapshot().draft.rebates[2], S.rebates), null)
  assert.equal(await e.save(), true)
  assert.deepEqual(payloads[1].rebates[0].expected, { id: 1, version: 2, updated_at: 'v2' })
  assert.equal(payloads[1].rebates[0].value.rate_bps, 450)
  assert.equal(e.getSnapshot().draft.rebates.find(row => row.uid === 'blank-overlap').value, '')
  assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).empty, true)
})

test('P1-1 meaningful duplicate coordinates fail before PUT; reconciliation retains all raw inputs', async () => {
  let writes = 0
  const e = await setup({ write: async () => { writes++; return {} } })
  e.edit(D => ({ ...D, rebates: [...D.rebates, { ...rebateForm(null, 'duplicate'), value: '4.5' }] }))
  assert.equal(await e.save(), false); assert.equal(writes, 0)
  assert.match(e.getSnapshot().errors['draft:duplicate'], /同一返利种类与单位只能设置一条/)
  const merged = reconcilePolicy(e.getSnapshot().baseline, e.getSnapshot().draft, snapshot())
  assert.deepEqual(merged.draft.rebates.map(row => row.value), ['1', '4.5'])
  assert.ok(merged.diff.errors['draft:duplicate'])
})

test('P1-1 placeholders do not mask deleted/blank persisted rows, independent of array order', () => {
  const B = snapshot(), D = policyDraft(B), blank = rebateForm(null, 'placeholder')
  D.rebates.unshift(blank)
  D.rebates[1].value = ''
  const normalized = normalizeRebateDrafts(B.rebates, D.rebates)
  assert.equal(normalized.placeholders[0], blank)
  assert.equal(normalized.byCoordinate.get('1:all').uid, 'saved-1')
  assert.ok(diffPolicy(B, D).errors['draft:saved-1'])
  D.rebates = [blank]
  assert.equal(diffPolicy(B, D).body.rebates[0].op, 'delete')
  const adopted = reconcilePolicy(B, D, snapshot([rule(1, 1, 400, { version: 3 })]))
  assert.equal(adopted.diff.body.rebates[0].op, 'delete')
  assert.equal(adopted.diff.body.rebates[0].expected.version, 3)
  assert.equal(adopted.draft.rebates[0].uid, 'placeholder')
})

test('P2-A empty absent gift is never an intent, diff or pending-add summary', () => {
  const B = snapshot(), D = policyDraft(B)
  assert.equal(diffPolicy(B, D).dirty, false)
  D.rebates[0].value = '2'
  const merged = reconcilePolicy(B, D, snapshot([rule(1, 1, 200, { version: 2 })]))
  assert.equal(merged.draft.gift.state, 'absent')
  assert.equal(merged.items.some(item => item.key === 'gift'), false)
  assert.equal(merged.diff.dirty, false); assert.equal(merged.diff.empty, true)
})

test('P2-A D=S create/update/delete all clear intent and acquire real IDs/stamps', () => {
  for (const kind of ['create', 'update', 'delete']) {
    const B = snapshot(kind === 'create' ? [] : [rule()]), D = policyDraft(B)
    if (kind === 'create') D.rebates.push({ ...rebateForm(null, 'local-row'), value: '4' })
    else if (kind === 'delete') D.rebates = []
    else D.rebates[0].value = '4'
    const S = snapshot(kind === 'delete' ? [] : [rule(8, 1, 400, { version: 4 })])
    const merged = reconcilePolicy(B, D, S)
    assert.equal(merged.diff.dirty, false, kind)
    assert.equal(merged.diff.empty, true, kind)
    assert.deepEqual(merged.baseline, S)
    assert.equal(merged.draft.rebates[0]?.value, kind === 'delete' ? undefined : '4')
  }
})

test('raw blank/invalid existing values stay dirty/error; placeholder protects navigation but emits no PUT', () => {
  const B = snapshot(), D = policyDraft(B)
  for (const value of ['', 'bad', '101']) {
    D.rebates[0].value = value
    const diff = diffPolicy(B, D)
    assert.equal(diff.dirty, true); assert.ok(diff.errors['draft:saved-1'])
  }
  D.rebates[0].value = '1.00'; assert.equal(diffPolicy(B, D).dirty, false)
  D.rebates.push({ ...rebateForm(null, 'new-placeholder'), type_id: '2' })
  assert.equal(diffPolicy(B, D).dirty, true); assert.equal(diffPolicy(B, D).empty, true)
})

test('P1-E unknown/error first baseline blocks EDIT and SAVE; late old coordinate response ignored', async () => {
  const first = deferred(); let writes = 0
  const e = createPolicyEditor({ contextKey: '1/product/2', read: () => first.promise, write: async () => { writes++; return {} } })
  const loading = e.reload()
  e.edit(D => { throw new Error('must not edit unknown') })
  assert.equal(await e.save(), false); assert.equal(e.getSnapshot().draft, null)
  e.reset('2/product/3')
  first.resolve(snapshot([rule()], 120)); await loading
  assert.equal(e.getSnapshot().contextKey, '2/product/3'); assert.equal(e.getSnapshot().baseline, null); assert.equal(writes, 0)
})

test('P1-E two reads racing publish only complete latest generation, never overwrite D', async () => {
  const a = deferred(), b = deferred(); let reads = 0
  const e = createPolicyEditor({ contextKey: '1/product/2', read: () => ++reads === 1 ? a.promise : b.promise })
  const old = e.reload(), next = e.reload()
  b.resolve(snapshot([rule(1, 1, 300)], 0)); await next
  editValue(e, '7')
  a.resolve(snapshot([rule(1, 1, 100)], 120)); await old
  assert.equal(e.getSnapshot().draft.rebates[0].value, '7'); assert.equal(e.getSnapshot().baseline.freight[368].unit_cents, 0)
})

for (const baseline of [null, 120]) test('P1-E freight ' + baseline + ' -> 0 valid, collapsed state irrelevant, expected explicit', async () => {
  let body
  const e = await setup({ read: async () => snapshot([], baseline), write: async value => { body = value; return { freights: [{ unit_id: 368, unit_cents: 0, revision: 2 }] } } })
  e.edit(D => ({ ...D, freight: { 368: '0' } }))
  await e.save()
  assert.deepEqual(body.freights, [{ unit_id: 368, expected_revision: baseline == null ? null : 1, expected_unit_cents: baseline, unit_cents: 0 }])
  assert.equal(e.getSnapshot().baseline.freight[368].unit_cents, 0); assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).dirty, false)
})

test('P1-E freight unknown value and bad raw input are explicit errors, leave blank never deletes', () => {
  const B = policySnapshot({ rebates: [], freight: undefined }), D = policyDraft(B)
  D.freight[368] = '0'
  assert.match(diffPolicy(B, D).errors['freight:368'], /尚未读取成功/)
  B.freight = {}
  for (const raw of ['1.234', 'bad', '-1', '10000.01']) { D.freight[368] = raw; assert.ok(diffPolicy(B, D).errors['freight:368']) }
  B.freight = { 368: { unit_cents: 120, revision: 1 } }; D.freight[368] = ''
  assert.equal(diffPolicy(B, D).body.freights, undefined)
  assert.equal(diffPolicy(B, D).dirty, true)
  assert.equal(moneyCents('0'), 0)
})

test('read failure after known B preserves B/D, rejects edit/save/adopt until fresh success', async () => {
  let fail = false
  const e = await setup({ read: async () => { if (fail) throw new Error('no GET'); return snapshot([rule(1, 1, 700)]) } })
  editValue(e, '4'); const B = e.getSnapshot().baseline, D = e.getSnapshot().draft
  fail = true; await e.reload()
  assert.equal(e.getSnapshot().phase, 'loadError'); assert.equal(e.getSnapshot().latest, null)
  assert.deepEqual(e.getSnapshot().baseline, B); assert.deepEqual(e.getSnapshot().draft, D)
  e.adopt(); editValue(e, '9'); assert.deepEqual(e.getSnapshot().draft, D); assert.equal(await e.save(), false)
  fail = false; await e.reload(); assert.equal(e.getSnapshot().phase, 'conflict'); e.adopt()
  assert.equal(e.getSnapshot().draft.rebates[0].value, '4'); assert.equal(e.getSnapshot().phase, 'ready')
})

for (const scope of ['1/all', '1/product/2']) {
  for (const operation of ['create', 'update', 'delete']) test('shared reducer ' + scope + ' ' + operation + ' 409 then fresh adoption', async () => {
    let reads = 0, puts = 0; const payloads = []
    const B = snapshot(operation === 'create' ? [] : [rule()]), S = snapshot([rule(7, 1, 500, { version: 4, updated_at: 'v4' })])
    const e = await setup({ contextKey: scope, read: async () => ++reads === 1 ? B : S,
      write: async body => { payloads.push(body); if (++puts === 1) throw Object.assign(new Error('conflict'), { status: 409 });
        return { rebates: [{ type_id: 1, unit_id: null, rule: operation === 'delete' ? null : rule(7, 1, 400, { version: 5 }) }] } } })
    if (operation === 'create') e.edit(D => ({ ...D, rebates: [{ ...rebateForm(null), value: '4' }] }))
    else if (operation === 'delete') e.edit(D => ({ ...D, rebates: [] }))
    else editValue(e, '4')
    assert.equal(await e.save(), false); assert.equal(puts, 1); assert.equal(reads, 2)
    assert.equal(e.getSnapshot().phase, 'conflict'); assert.equal(await e.save(), false)
    e.adopt(); await e.save()
    assert.equal(puts, 2); assert.deepEqual(payloads[1].rebates[0].expected, { id: 7, version: 4, updated_at: 'v4' })
    assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).dirty, false)
  })
  test(scope + ' lost 200 create/delete gets satisfied D=S; no second PUT or recreated deletion', async () => {
    for (const deleting of [false, true]) {
      let reads = 0, writes = 0
      const B = snapshot(deleting ? [rule()] : []), S = snapshot(deleting ? [] : [rule(8, 1, 400, { version: 2 })])
      const e = await setup({ contextKey: scope, read: async () => ++reads === 1 ? B : S,
        write: async () => { writes++; throw new Error('response lost') } })
      e.edit(D => ({ ...D, rebates: deleting ? [] : [{ ...rebateForm(null), value: '4' }] }))
      await e.save(); assert.equal(e.getSnapshot().phase, 'conflict')
      e.adopt(); assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).dirty, false)
      assert.match(e.getSnapshot().notice, /全部已落库/)
      assert.equal(await e.save(), false); assert.equal(writes, 1)
    }
  })
  test(scope + ' remote delete after local update rebuilds with null expected, failed reread never adopts stale S', async () => {
    let reads = 0, fail = false
    const e = await setup({ contextKey: scope, read: async () => { if (fail) throw new Error('GET failed'); return ++reads === 1 ? snapshot() : snapshot([]) } })
    editValue(e, '3'); await e.reload(); assert.ok(e.getSnapshot().latest)
    fail = true; await e.reload(); assert.equal(e.getSnapshot().latest, null)
    const before = e.getSnapshot(); e.adopt(); assert.equal(e.getSnapshot(), before)
    fail = false; await e.reload(); e.adopt()
    assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).body.rebates[0].expected, null)
  })
  test(scope + ' import discard reload advances generation, replaces B=D, old callback cannot land', async () => {
    let reads = 0
    const e = await setup({ contextKey: scope, read: async () => ++reads === 1 ? snapshot() : snapshot([rule(9, 1, 600, { version: 8 })]) })
    editValue(e, '3'); const generation = e.getSnapshot().generation
    await e.reload({ discard: true })
    assert.equal(e.getSnapshot().generation, generation + 1); assert.equal(e.getSnapshot().draft.rebates[0].value, '6')
    assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).dirty, false)
    editValue(e, '7'); assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).body.rebates[0].expected.version, 8)
  })
}

test('P1-D page guard rejects open and submit without reading file or calling API; checks after file await', async () => {
  let isDirty = true, allowed = false, reads = 0, commits = 0, reloads = 0
  const g = createPolicyActionGuard({ confirmDiscard: () => allowed })
  g.register('editor', { dirty: () => isDirty, reload: async () => { reloads++; isDirty = false; return true } })
  assert.equal(await g.guardPolicyAction('open'), false)
  const denied = await guardedPolicyImport({ guard: () => g.guardPolicyAction('commit'), readFile: async () => { reads++; return 'csv' }, commit: async () => commits++, acquire: g.acquire })
  assert.equal(denied, false); assert.equal(reads, 0); assert.equal(commits, 0)
  allowed = true; assert.equal(await g.guardPolicyAction('open'), true); assert.equal(reloads, 1)
  const file = deferred()
  const pending = guardedPolicyImport({ guard: () => g.guardPolicyAction('commit'), readFile: () => { reads++; return file.promise }, commit: async () => commits++, acquire: g.acquire })
  await flush(); isDirty = true; allowed = false; file.resolve('csv')
  assert.equal(await pending, false); assert.equal(commits, 0); assert.equal(isDirty, true)
})

test('P1-D synchronous saving/importing/reloading latch mutually excludes double clicks and navigation', async () => {
  const g = createPolicyActionGuard(), release = g.acquire('saving')
  assert.equal(g.acquire('importing'), null); assert.equal(await g.guardPolicyAction('open'), false); assert.equal(g.canLeave('leave'), false)
  release(); const gate = deferred(); let commits = 0
  const run = () => guardedPolicyImport({ guard: () => g.guardPolicyAction('commit'), readFile: async () => 'csv', acquire: g.acquire,
    commit: async () => { commits++; await gate.promise; return true } })
  const a = run(), b = run(); await flush()
  assert.equal(commits, 1); assert.equal(g.getSnapshot().phase, 'importing'); assert.equal(g.acquire('saving'), null)
  gate.resolve(); await a; await b; assert.equal(g.getSnapshot().phase, 'idle')
})

test('P1-D accepted dirty import waits for authoritative reload, failure keeps active form locked', async () => {
  const g = createPolicyActionGuard({ confirmDiscard: () => true }), gate = deferred()
  let dirty = true, commits = 0
  g.register('all', { dirty: () => dirty, reload: async () => { await gate.promise; dirty = false; return false } })
  const pending = guardedPolicyImport({ guard: () => g.guardPolicyAction('commit'), readFile: async () => 'csv', acquire: g.acquire, commit: async () => commits++ })
  await flush(); assert.equal(g.getSnapshot().phase, 'reloading'); assert.equal(commits, 0)
  gate.resolve(); assert.equal(await pending, false); assert.equal(commits, 0)
})

test('P1-D successful import performs one discard reload for each registered scope before releasing latch', async () => {
  const g = createPolicyActionGuard(), calls = []
  for (const scope of ['all', 'product']) g.register(scope, { dirty: () => false, reload: async () => { calls.push(scope); return true } })
  await guardedPolicyImport({ guard: () => g.guardPolicyAction('commit'), readFile: async () => 'csv', acquire: g.acquire,
    commit: async () => { assert.equal(g.getSnapshot().phase, 'importing'); await g.reloadEditors(); return true } })
  assert.deepEqual(calls, ['all', 'product']); assert.equal(g.getSnapshot().phase, 'idle')
})

test('same-tick save twice freezes D/payload/targets and sends exactly one write', async () => {
  const gate = deferred(); let puts = 0
  const e = await setup({ write: async body => { puts++; assert.equal(body.rebates[0].value.rate_bps, 300); await gate.promise; return { rebates: [{ type_id: 1, unit_id: null, rule: rule(1, 1, 300, { version: 2 }) }] } } })
  editValue(e, '3'); const first = e.save(), second = e.save()
  editValue(e, '9'); assert.equal(e.getSnapshot().draft.rebates[0].value, '3'); assert.equal(puts, 1)
  gate.resolve(); assert.equal(await first, true); assert.equal(await second, false)
  assert.equal(e.getSnapshot().baseline.rebates[0].version, 2)
})

test('400 rebates.N maps frozen targets to stable changed UID, ignoring unchanged row', async () => {
  const gate = deferred()
  const e = await setup({ read: async () => snapshot([rule(1, 1), rule(2, 2)]), write: () => gate.promise })
  editValue(e, '3', 1); const pending = e.save()
  const uid = e.getSnapshot().draft.rebates[1].uid
  gate.reject(Object.assign(new Error('bad row'), { status: 400, path: 'rebates.0' })); await pending
  assert.deepEqual(e.getSnapshot().errors, { ['draft:' + uid]: 'bad row' })
  assert.equal(e.getSnapshot().draft.rebates[1].value, '3')
})

test('permission errors and disposal never publish stale success or lose local D', async () => {
  const e = await setup({ write: async () => { throw Object.assign(new Error('forbidden'), { status: 403 }) } })
  editValue(e, '3'); await e.save(); assert.equal(e.getSnapshot().phase, 'ready')
  assert.equal(e.getSnapshot().errors.server, 'forbidden'); assert.equal(e.getSnapshot().latest, null)
  const gate = deferred(), old = await setup({ write: () => gate.promise })
  editValue(old, '4'); const pending = old.save(); old.dispose()
  const before = old.getSnapshot(); gate.resolve({ rebates: [{ type_id: 1, rule: rule(1, 1, 400) }] }); await pending
  assert.equal(old.getSnapshot(), before)
})

test('all customer coordinate reset rejects old save/GET replies; a new customer starts empty until success', async () => {
  const gate = deferred(), e = await setup({ contextKey: 'customer-A/all', write: () => gate.promise })
  editValue(e, '3'); const oldSave = e.save(); e.reset('customer-B/all')
  gate.resolve({ rebates: [{ type_id: 1, unit_id: null, rule: rule(1, 1, 300) }] }); await oldSave
  assert.equal(e.getSnapshot().contextKey, 'customer-B/all'); assert.equal(e.getSnapshot().baseline, null)
  assert.equal(await e.save(), false)
})

test('duplicate completion READ_OK/ERROR cannot change a completed successful read credential', () => {
  let s = createPolicyState('1/all'), id = { contextKey: '1/all', generation: 0, requestId: 1 }
  s = policyEditorReducer(s, { type: 'READ_START', ...id })
  s = policyEditorReducer(s, { type: 'READ_OK', ...id, snapshot: snapshot() })
  const completed = s
  s = policyEditorReducer(s, { type: 'READ_OK', ...id, snapshot: snapshot([]) })
  assert.equal(s, completed)
  assert.equal(policyEditorReducer(s, { type: 'READ_ERROR', ...id, error: 'old failure' }), completed)
})

test('gift tiers merge as one business field; disjoint remote header is retained, #59 split payload whitelisted', () => {
  const gift = { id: 20, version: 1, updated_at: 'v1', enabled: true, no_auto_gift: false,
    tiers: [{ buy_quantity: 10, gift_product_id: 3, gift_quantity: 2, label: 'gift', repeat: false,
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] }] }
  const B = snapshot([], null, gift), D = policyDraft(B)
  D.gift.form.tiers[0].label = 'local'; D.gift.form.tiers[0].uiOnly = true
  const S = snapshot([], null, { ...gift, enabled: false, version: 4 })
  const merged = reconcilePolicy(B, D, S)
  assert.equal(merged.draft.gift.form.enabled, false); assert.equal(merged.draft.gift.form.tiers[0].label, 'local')
  assert.equal(merged.diff.body.gift.expected.version, 4)
  const tier = JSON.parse(JSON.stringify(merged.diff.body.gift.value.tiers[0]))
  assert.equal(tier.uiOnly, undefined); assert.equal(tier.split.length, 2)
  const conflict = reconcilePolicy(B, D, snapshot([], null, { ...gift, tiers: [{ ...gift.tiers[0], gift_quantity: 4 }] }))
  assert.equal(conflict.items[0].kind, 'conflict'); assert.deepEqual(conflict.items[0].fields, ['tiers'])
  assert.equal(conflict.draft.gift.form.tiers[0].gift_quantity, '2')
})

test('P2-2 lost 200 for [20,10] tiers reads [10,20], adoption clears dirty with no second PUT', async () => {
  const tier = quantity => ({ buy_quantity: quantity, buy_unit_id: null, gift_product_id: 3, gift_unit_id: null,
    gift_quantity: 2, label: '模拟搭赠', repeat: false, max_uses: null,
    split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] })
  const gift = { id: 20, version: 1, updated_at: 'v1', enabled: true, no_auto_gift: false, tiers: [tier(5)] }
  const B = snapshot([], null, gift), S = snapshot([], null, { ...gift, version: 2, updated_at: 'v2', tiers: [tier(10), tier(20)] })
  let reads = 0, puts = 0
  const e = await setup({ read: async () => ++reads === 1 ? B : S, write: async body => {
    puts++
    assert.deepEqual(body.gift.value.tiers.map(t => t.buy_quantity), [20, 10])
    throw new Error('200 response lost')
  } })
  e.edit(D => { D.gift.form.tiers = policyDraft(snapshot([], null, { ...gift, tiers: [tier(20), tier(10)] })).gift.form.tiers; return D })
  await e.save()
  const state = e.getSnapshot(), merged = reconcilePolicy(state.baseline, state.draft, state.latest)
  assert.equal(merged.items.find(item => item.key === 'gift').kind, 'saved')
  e.adopt()
  assert.match(e.getSnapshot().notice, /全部已落库/)
  assert.equal(diffPolicy(e.getSnapshot().baseline, e.getSnapshot().draft).dirty, false)
  assert.equal(await e.save(), false); assert.equal(puts, 1)
})

test('P2-2 tier equality sorts None/units/quantity like server but never reorders split segments or raw invalid drafts', () => {
  const tier = (unit, quantity) => ({ buy_quantity: quantity, buy_unit_id: unit, gift_product_id: 3, gift_quantity: 2,
    label: '模拟档位', repeat: false, split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] })
  const gift = { id: 20, version: 1, enabled: true, tiers: [tier(null, 10), tier(null, 20), tier(2, 5), tier(3, 1)] }
  const B = snapshot([], null, gift), D = policyDraft(B)
  D.gift.form.tiers.reverse()
  assert.equal(diffPolicy(B, D).dirty, false)
  assert.deepEqual(D.gift.form.tiers.map(t => [t.buy_unit_id, t.buy_quantity]), [['3', '1'], ['2', '5'], ['', '20'], ['', '10']])
  D.gift.form.tiers[0].split.reverse()
  assert.equal(diffPolicy(B, D).dirty, true, 'split order remains meaningful')
  D.gift.form.tiers[1].buy_quantity = 'not a number'
  const raw = structuredClone(D.gift.form.tiers)
  const merged = reconcilePolicy(B, D, snapshot([], null, { ...gift, version: 2, enabled: false }))
  assert.deepEqual(merged.draft.gift.form.tiers, raw)
  assert.equal(merged.draft.gift.form.enabled, false)
  assert.equal(merged.diff.dirty, true)
  const invalidUnit = policyDraft(B)
  invalidUnit.gift.form.tiers[0].buy_unit_id = 'invalid-unit'
  assert.equal(diffPolicy(B, invalidUnit).dirty, true, 'NaN must not compare equal to a valid null unit')
  const preserved = reconcilePolicy(B, invalidUnit, snapshot([], null, { ...gift, version: 2 }))
  assert.equal(preserved.draft.gift.form.tiers[0].buy_unit_id, 'invalid-unit')
  assert.equal(preserved.diff.dirty, true)
})
