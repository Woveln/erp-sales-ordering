/** Pure B (confirmed baseline) / D (raw local intent) / S (fresh latest) state machine. */
const copyPolicyData = value => Array.isArray(value) ? value.map(copyPolicyData) : value !== null && typeof value === 'object'
  ? Object.fromEntries(Object.entries(value).map(([key, entry]) => [key, copyPolicyData(entry)])) : value
const copy = value => typeof structuredClone === 'function' ? structuredClone(value) : copyPolicyData(value)
// JSON's NaN -> null conversion must not make invalid draft IDs/amounts equal to valid empty values.
const comparableNumber = (_key, value) => typeof value === 'number' && !Number.isFinite(value) ? { invalidNumber: String(value) } : value
const same = (a, b) => JSON.stringify(a, comparableNumber) === JSON.stringify(b, comparableNumber)
const date = value => value ? String(value).slice(0, 10) : ''
const enabled = rule => rule?.enabled !== false && rule?.enabled !== 0
export const coordinate = row => String(Number(row.type_id) || 1) + ':' + (row.unit_id == null || row.unit_id === '' ? 'all' : row.unit_id)
export const stamp = rule => rule?.id == null ? null : { id: rule.id, version: rule.version, updated_at: rule.updated_at }
const numberId = value => value == null || value === '' ? null : Number(value)
const integer = value => /^\d+$/.test(String(value ?? '').trim()) ? Number(value) : NaN
const remarkText = value => String(value ?? '').trim() || null
export function moneyCents(value) {
  const text = String(value ?? '').trim()
  if (!text) return null
  const match = /^(\d{1,5})(?:\.(\d{1,2}))?$/.exec(text)
  return match ? Number(match[1]) * 100 + Number((match[2] ?? '').padEnd(2, '0')) : NaN
}
export function rebateForm(rule, uid = null) {
  const unit = rule?.per_unit_cents != null
  return { uid: uid ?? (rule?.id == null ? 'new' : 'saved-' + rule.id), persistedId: rule?.id ?? null, type_id: String(rule?.type_id ?? 1),
    unit_id: rule?.unit_id == null ? '' : String(rule.unit_id), method: unit ? 'unit' : 'rate',
    value: rule ? String(Number(unit ? rule.per_unit_cents : rule.rate_bps) / 100) : '',
    enabled: rule ? enabled(rule) : true, starts_on: date(rule?.starts_on), ends_on: date(rule?.ends_on) }
}
export const blankGiftTier = () => ({ buy_quantity: '', buy_unit_id: '', gift_product: null, gift_unit_id: '',
  gift_quantity: '1', label: '', repeat: 'once', max_uses: '', split: null })
export function giftForm(rule) {
  return { no_auto_gift: Boolean(rule?.no_auto_gift), enabled: rule ? enabled(rule) : true,
    starts_on: date(rule?.starts_on), ends_on: date(rule?.ends_on),
    tiers: rule?.tiers?.length ? rule.tiers.map(tier => ({ buy_quantity: String(tier.buy_quantity ?? ''),
      buy_unit_id: tier.buy_unit_id == null ? '' : String(tier.buy_unit_id),
      gift_product: tier.gift_product_id == null ? null : { id: String(tier.gift_product_id), label: tier.gift_product_name ?? String(tier.gift_product_id) },
      gift_unit_id: tier.gift_unit_id == null ? '' : String(tier.gift_unit_id), gift_quantity: String(tier.gift_quantity ?? ''),
      label: tier.label ?? '', repeat: tier.repeat ? 'repeat' : 'once', max_uses: tier.max_uses == null ? '' : String(tier.max_uses),
      split: tier.split?.length ? tier.split.map(segment => ({ quantity: String(segment.quantity), business_type: segment.business_type })) : null,
    })) : [blankGiftTier()] }
}
function rebateAmount(form) {
  const raw = String(form.value ?? '').trim()
  return /^[+-]?(?:\d+(?:\.\d{0,2})?|\.\d{1,2})$/.test(raw) ? Number(raw) : NaN
}
export function rebateValue(form) {
  const amount = rebateAmount(form)
  return { rate_bps: form.method === 'unit' ? 0 : Math.round(amount * 100),
    per_unit_cents: form.method === 'unit' ? Math.round(amount * 100) : null, enabled: !!form.enabled,
    starts_on: form.starts_on || null, ends_on: form.ends_on || null }
}
export function giftValue(form) {
  return { no_auto_gift: !!form.no_auto_gift, enabled: !!form.enabled, starts_on: form.starts_on || null,
    ends_on: form.ends_on || null, tiers: form.no_auto_gift ? [] : (form.tiers ?? []).map(tier => ({
      buy_quantity: integer(tier.buy_quantity), buy_unit_id: numberId(tier.buy_unit_id), gift_product_id: numberId(tier.gift_product?.id),
      gift_unit_id: numberId(tier.gift_unit_id), gift_quantity: integer(tier.gift_quantity), label: String(tier.label ?? '').trim(),
      repeat: tier.repeat === 'repeat', max_uses: tier.repeat === 'repeat' && String(tier.max_uses ?? '').trim() ? integer(tier.max_uses) : null,
      ...(tier.split?.length ? { split: tier.split.map(segment => ({ quantity: integer(segment.quantity), business_type: String(segment.business_type ?? '').trim() })) } : {}),
    })) }
}
const ruleValue = rule => rule ? rebateValue(rebateForm(rule)) : null
// Match checked_tiers: Option<unit_id> (None first), then buy_quantity. Never sort split segments
// or the raw form; incomplete/invalid draft coordinates keep their original order as well.
const normalizedGiftValue = value => {
  if (!value || !value.tiers.every(tier => Number.isInteger(tier.buy_quantity) && tier.buy_quantity > 0
    && (tier.buy_unit_id == null || (Number.isInteger(tier.buy_unit_id) && tier.buy_unit_id > 0)))) return value
  return { ...value, tiers: [...value.tiers].sort((a, b) => (a.buy_unit_id ?? 0) - (b.buy_unit_id ?? 0) || a.buy_quantity - b.buy_quantity) }
}
const giftRuleValue = rule => rule ? normalizedGiftValue(giftValue(giftForm(rule))) : null
const sameVersion = (a, b) => same(stamp(a), stamp(b))
const mapRows = rows => new Map((rows ?? []).map(row => [coordinate(row), row]))
export const persistedRebateRule = (row, rules) => row.persistedId == null ? null
  : rules.find(rule => rule.id === row.persistedId) ?? null

/** One coordinate index for diff and reconciliation; placeholders/duplicates never overwrite intent. */
export function normalizeRebateDrafts(rules, rows) {
  const byCoordinate = new Map(), placeholders = [], duplicates = [], businessRows = []
  for (const row of rows) {
    if (!String(row.value ?? '').trim() && !persistedRebateRule(row, rules)) { placeholders.push(row); continue }
    businessRows.push(row)
    const key = coordinate(row)
    if (byCoordinate.has(key)) duplicates.push(row)
    else byCoordinate.set(key, row)
  }
  return { byCoordinate, placeholders, duplicates, businessRows }
}
export function policySnapshot({ rebates = [], gift = null, freight = undefined, remark } = {}) {
  return copy({ rebates, gift, freight, ...(remark !== undefined && { remark }) })
}
export function policyDraft(snapshot) {
  return { rebates: snapshot.rebates.map(rule => rebateForm(rule)),
    gift: { state: snapshot.gift ? 'present' : 'absent', form: giftForm(snapshot.gift) },
    freight: Object.fromEntries(Object.entries(snapshot.freight ?? {}).map(([unit, rate]) => [unit, (rate.unit_cents / 100).toFixed(2)])),
    ...(snapshot.remark !== undefined && { remark: snapshot.remark?.remark ?? '' }) }
}

/** Only this diff determines writes, summaries and dirty. Raw invalid input is never coerced to zero. */
export function diffPolicy(baseline, draft) {
  const errors = {}, targets = [], rebates = []
  if (!baseline || !draft) return { body: {}, targets, errors, empty: true, dirty: false }
  const base = mapRows(baseline.rebates)
  const { byCoordinate: local, placeholders, duplicates, businessRows } = normalizeRebateDrafts(baseline.rebates, draft.rebates)
  let rawDirty = placeholders.length > 0
  for (const row of duplicates) {
    const message = '同一返利种类与单位只能设置一条，请删除重复行。'
    errors['draft:' + row.uid] = message
    errors['draft:' + local.get(coordinate(row)).uid] = message
  }
  for (const row of businessRows) {
    const key = coordinate(row), old = base.get(key), value = rebateValue(row), raw = String(row.value ?? '').trim()
    if (local.get(key) !== row) continue
    if (old && same(ruleValue(old), value) && raw) continue
    rawDirty = true
    if (!Number.isFinite(rebateAmount(row))) errors['draft:' + row.uid] = '请填写有效的返利数字，最多两位小数。'
    else if (Number(raw) < 0 || Number(raw) > (row.method === 'unit' ? 10000 : 100)) errors['draft:' + row.uid] = row.method === 'unit' ? '每销售单位返利应为 0 至 10000 元。' : '返利比例需在 0 到 100 之间。'
    else if (row.starts_on && row.ends_on && row.ends_on < row.starts_on) errors['draft:' + row.uid] = '截止日不能早于生效日。'
    rebates.push({ type_id: Number(row.type_id), unit_id: numberId(row.unit_id), op: 'save', expected: stamp(old), value })
    targets.push({ kind: 'draft', uid: row.uid })
  }
  for (const [key, old] of base) {
    if (local.has(key)) continue
    rebates.push({ type_id: Number(old.type_id ?? 1), unit_id: numberId(old.unit_id), op: 'delete', expected: stamp(old) })
    targets.push({ kind: 'deleted', id: old.id })
  }
  let gift
  if (draft.gift.state === 'deleted' && baseline.gift) gift = { op: 'delete', expected: stamp(baseline.gift) }
  else if (draft.gift.state === 'present') {
    const value = giftValue(draft.gift.form)
    if (!same(normalizedGiftValue(value), giftRuleValue(baseline.gift))) gift = { op: 'save', expected: stamp(baseline.gift), value }
  }
  const freights = []
  for (const [unit, raw] of Object.entries(draft.freight)) {
    const key = 'freight:' + unit, old = baseline.freight?.[unit], cents = moneyCents(raw)
    if (cents === null) { if (old) rawDirty = true; continue }
    if (baseline.freight === undefined) errors[key] = '运费基线尚未读取成功，请重试后再保存。'
    else if (!/^[1-9]\d*$/.test(unit) || !Number.isSafeInteger(Number(unit))) errors[key] = '请选择有效的销售单位。'
    else if (Number.isNaN(cents)) errors[key] = '请填写最多两位小数的每单位运费。'
    else if (cents > 1_000_000) errors[key] = '每单位运费须为 0 至 10000 元。'
    else if (cents !== old?.unit_cents) freights.push({ unit_id: Number(unit), expected_revision: old?.revision ?? null,
      expected_unit_cents: old?.unit_cents ?? null, unit_cents: cents })
  }
  let remark
  if (baseline.remark !== undefined) {
    const text = remarkText(draft.remark)
    if ((text?.length ?? 0) > 200) errors.remark = '备注最多 200 个 UTF-16 单元，部分字符（如表情）占两个。'
    if (text !== (baseline.remark?.remark ?? null)) remark = { expected_version: baseline.remark?.version ?? null, text }
  }
  const body = { ...(rebates.length ? { rebates } : {}), ...(gift ? { gift } : {}), ...(freights.length ? { freights } : {}),
    ...(remark ? { remark } : {}) }
  const empty = !Object.keys(body).length
  return { body, targets, errors, empty, dirty: rawDirty || !empty || !!Object.keys(errors).length }
}

function mergeRebateFields(b, d, s) {
  // Price/method is one business field: merging its SQL columns independently can lose a local method change.
  const compact = value => ({ amount: { rate_bps: value.rate_bps, per_unit_cents: value.per_unit_cents },
    enabled: value.enabled, starts_on: value.starts_on, ends_on: value.ends_on })
  const merged = mergeFields(compact(b), compact(d), compact(s))
  return { value: { ...merged.value.amount, enabled: merged.value.enabled, starts_on: merged.value.starts_on, ends_on: merged.value.ends_on }, conflicts: merged.conflicts }
}
function mergeFields(b, d, s) {
  const value = { ...s }, conflicts = []
  for (const key of Object.keys(d)) {
    if (same(d[key], b[key])) continue
    if (!same(s[key], b[key]) && !same(d[key], s[key])) conflicts.push(key)
    value[key] = d[key]
  }
  return { value, conflicts }
}
const describe = (key, kind, B, D, S, fields = []) => ({ key, kind, B, D, S, fields,
  detail: kind === 'gone' ? '服务端已删除；保留输入将重建，expected=null。' : kind === 'deleteChanged'
    ? '将删除服务端最新版本，请确认。' : kind === 'saved' ? '服务端已包含本次输入。' : kind === 'conflict'
      ? '同字段或同坐标冲突；采用后保留本地意图，再保存须手动点击。' : '本地改动仍待保存。' })

/** Three-way merge by business coordinate, never by UID, array index or stale version. */
export function reconcilePolicy(B, D, S) {
  const draft = { ...policyDraft(S), quickRebateMethod: D.quickRebateMethod }, items = [], base = mapRows(B.rebates), latest = mapRows(S.rebates)
  const { byCoordinate: local, placeholders, duplicates } = normalizeRebateDrafts(B.rebates, D.rebates)
  draft.rebates = []
  for (const key of new Set([...base.keys(), ...local.keys(), ...latest.keys()])) {
    const b = base.get(key), d = local.get(key), s = latest.get(key)
    const bv = ruleValue(b), dv = d ? rebateValue(d) : null, sv = ruleValue(s)
    if (same(dv, bv)) { if (s) draft.rebates.push(rebateForm(s, d?.uid)); continue }
    if (same(dv, sv)) {
      if (s) draft.rebates.push(rebateForm(s, d?.uid))
      items.push(describe(key, 'saved', bv, dv, sv)); continue
    }
    if (!d) {
      if (s) items.push(describe(key, same(bv, sv) && sameVersion(b, s) ? 'pending' : 'deleteChanged', bv, null, sv))
      continue
    }
    if (!s) {
      draft.rebates.push({ ...copy(d), persistedId: null }); items.push(describe(key, b ? 'gone' : 'new', bv, dv, null)); continue
    }
    const merged = b ? mergeRebateFields(bv, dv, sv) : { value: dv, conflicts: ['coordinate'] }
    const row = rebateForm({ ...s, ...merged.value }, d.uid)
    // Invalid/unfinished raw input must survive a merge and still fail validation.
    if (!Number.isFinite(rebateAmount(d))) row.value = d.value
    draft.rebates.push(row)
    items.push(describe(key, merged.conflicts.length ? 'conflict' : 'pending', bv, dv, sv, merged.conflicts))
  }
  draft.rebates.push(...copy([...duplicates, ...placeholders]))
  const bv = giftRuleValue(B.gift), dv = D.gift.state === 'present' ? normalizedGiftValue(giftValue(D.gift.form)) : null, sv = giftRuleValue(S.gift)
  if (!same(bv, dv)) {
    if (same(dv, sv)) items.push(describe('gift', 'saved', bv, dv, sv))
    else if (!dv) {
      draft.gift = { state: S.gift ? 'deleted' : 'absent', form: giftForm(S.gift) }
      if (S.gift) items.push(describe('gift', same(bv, sv) && sameVersion(B.gift, S.gift) ? 'pending' : 'deleteChanged', bv, null, sv))
    } else if (!sv) {
      draft.gift = copy(D.gift); items.push(describe('gift', bv ? 'gone' : 'new', bv, dv, null))
    } else {
      const merged = bv ? mergeFields(bv, dv, sv) : { value: dv, conflicts: ['coordinate'] }
      draft.gift = { state: 'present', form: giftForm({ ...S.gift, ...merged.value }) }
      // tiers are one business field (outer order is immaterial); retain locally edited raw input.
      if (!bv || !same(bv.tiers, dv.tiers)) draft.gift.form.tiers = copy(D.gift.form.tiers)
      items.push(describe('gift', merged.conflicts.length ? 'conflict' : 'pending', bv, dv, sv, merged.conflicts))
    }
  }
  for (const [unit, raw] of Object.entries(D.freight)) {
    const key = 'freight:' + unit, old = B.freight?.[unit], latestRate = S.freight?.[unit]
    const cents = moneyCents(raw), before = old?.unit_cents ?? null, after = latestRate?.unit_cents ?? null
    if (cents === before || cents === null) continue
    if (cents === after) items.push(describe(key, 'saved', before, cents, after))
    else {
      draft.freight[unit] = raw
      items.push(describe(key, latestRate?.revision === old?.revision && before === after ? 'pending' : 'conflict', before, cents, after))
    }
  }
  const originalRemark = B.remark?.remark ?? null, localRemark = remarkText(D.remark), latestRemark = S.remark?.remark ?? null
  if (B.remark !== undefined && localRemark !== originalRemark) {
    if (localRemark === latestRemark) items.push(describe('remark', 'saved', originalRemark, localRemark, latestRemark))
    else {
      draft.remark = D.remark
      const kind = B.remark?.version === S.remark?.version ? 'pending' : 'conflict'
      items.push(describe('remark', kind, originalRemark, localRemark, latestRemark))
    }
  }
  const baseline = copy(S), diff = diffPolicy(baseline, draft)
  return { baseline, draft, items, diff }
}

export function createPolicyState(contextKey, generation = 0, initial = null) {
  return { contextKey, generation, phase: initial ? 'ready' : 'loading', baseline: initial,
    draft: initial ? policyDraft(initial) : null, latest: null, readStatus: { status: initial ? 'success' : 'unknown', readId: 0 },
    errors: {}, notice: '', requestId: 0 }
}
const matches = (state, action) => action.contextKey === state.contextKey && action.generation === state.generation && action.requestId === state.requestId
export function policyEditorReducer(state, action) {
  if (action.type === 'RESET') return createPolicyState(action.contextKey, state.generation + 1)
  if (action.type === 'READ_START') return { ...state, phase: state.baseline ? 'rechecking' : 'loading', latest: null,
    errors: {}, requestId: action.requestId, readStatus: { status: 'loading', readId: action.requestId } }
  if (action.type === 'EDIT') {
    if (state.phase !== 'ready') return state
    return { ...state, draft: action.update(copy(state.draft)), errors: {}, notice: '' }
  }
  if (action.type === 'ADOPT') {
    if (state.phase !== 'conflict' || state.readStatus.status !== 'success' || !state.latest) return state
    const merged = reconcilePolicy(state.baseline, state.draft, state.latest)
    return { ...state, baseline: merged.baseline, draft: merged.draft, latest: null, phase: 'ready', errors: {},
      notice: merged.diff.dirty ? '已采用最新基线并保留本地意图，请核对后再次保存。' : '服务端已包含本次全部变更，全部已落库，无需再次保存。' }
  }
  if (action.type === 'SAVE_START') {
    if (state.phase !== 'ready' || state.readStatus.status !== 'success') return state
    return { ...state, phase: 'saving', requestId: action.requestId, errors: {}, notice: '' }
  }
  if (action.type === 'VALIDATION') return { ...state, errors: action.errors }
  if (!matches(state, action)) return state
  if (action.type === 'READ_OK') {
    if (state.readStatus.readId !== action.requestId || state.readStatus.status !== 'loading') return state
    return { ...state, phase: action.preserve && state.baseline ? 'conflict' : 'ready',
      baseline: action.preserve && state.baseline ? state.baseline : action.snapshot,
      draft: action.preserve && state.draft ? state.draft : policyDraft(action.snapshot),
      latest: action.preserve && state.baseline ? action.snapshot : null,
      readStatus: { status: 'success', readId: action.requestId }, errors: {} }
  }
  if (action.type === 'READ_ERROR' && state.readStatus.status === 'loading') return { ...state, phase: 'loadError', latest: null,
    readStatus: { status: 'error', readId: action.requestId }, errors: { read: action.error } }
  if (action.type === 'SAVE_OK' && state.phase === 'saving') {
    const baseline = copy(state.baseline), draft = copy(state.draft)
    for (const result of action.response.rebates ?? []) {
      const { byCoordinate, placeholders } = normalizeRebateDrafts(baseline.rebates, draft.rebates)
      const key = coordinate(result), old = byCoordinate.get(key)
      baseline.rebates = baseline.rebates.filter(row => coordinate(row) !== key)
      draft.rebates = draft.rebates.filter(row => coordinate(row) !== key || placeholders.includes(row))
      if (result.rule) { baseline.rebates.push(result.rule); draft.rebates.push(rebateForm(result.rule, old?.uid)) }
    }
    if (Object.prototype.hasOwnProperty.call(action.response, 'gift')) {
      baseline.gift = action.response.gift
      draft.gift = { state: baseline.gift ? 'present' : 'absent', form: giftForm(baseline.gift) }
    }
    for (const rate of action.response.freights ?? []) {
      baseline.freight[rate.unit_id] = rate
      draft.freight[rate.unit_id] = (rate.unit_cents / 100).toFixed(2)
    }
    if (Object.prototype.hasOwnProperty.call(action.response, 'remark')) {
      baseline.remark = action.response.remark
      draft.remark = baseline.remark?.remark ?? ''
    }
    return { ...state, phase: 'ready', baseline, draft, errors: {}, notice: '设置已保存' }
  }
  if (action.type === 'SAVE_ERROR' && state.phase === 'saving') return { ...state, phase: 'ready', errors: action.errors }
  return state
}

/** Synchronous controller used by the React hook and by deferred timing tests. */
export function createPolicyEditor({ contextKey, read, write, validate = () => ({}), initial = null }) {
  let state = createPolicyState(contextKey, 0, initial), serial = 0, disposed = false, abort = null
  const listeners = new Set()
  const dispatch = action => {
    if (disposed) return
    const next = policyEditorReducer(state, action)
    if (next !== state) { state = next; listeners.forEach(listener => listener(state)) }
  }
  const ticket = () => ({ contextKey: state.contextKey, generation: state.generation, requestId: ++serial })
  async function reload({ discard = false } = {}) {
    if (disposed || state.phase === 'saving') return false
    if (discard) dispatch({ type: 'RESET', contextKey: state.contextKey })
    abort?.abort(); abort = new AbortController()
    const id = ticket(), preserve = Boolean(state.baseline)
    dispatch({ type: 'READ_START', ...id })
    try {
      const snapshot = await read({ ...id, signal: abort.signal })
      dispatch({ type: 'READ_OK', ...id, snapshot, preserve })
      return matches(state, id) && state.readStatus.status === 'success'
    } catch (error) { dispatch({ type: 'READ_ERROR', ...id, error: error.message }); return false }
  }
  async function save() {
    if (disposed || state.phase !== 'ready' || state.readStatus.status !== 'success') return false
    const diff = diffPolicy(state.baseline, state.draft)
    const errors = { ...diff.errors, ...validate(diff, state) }
    if (Object.keys(errors).length) { dispatch({ type: 'VALIDATION', errors }); return false }
    if (diff.empty) return false
    const id = ticket(), frozen = copy(diff)
    dispatch({ type: 'SAVE_START', ...id }) // Occupies synchronously, before the first await.
    try {
      const response = await write(frozen.body, id)
      dispatch({ type: 'SAVE_OK', ...id, response })
      return !disposed && matches(state, id)
    } catch (error) {
      if (!matches(state, id) || disposed) return false
      if (error.status === 409 || !error.status) {
        // No PUT replay: only a complete, successful read may supply S.
        dispatch({ type: 'SAVE_ERROR', ...id, errors: { server: error.message } })
        await reload()
      } else {
        const target = /^rebates\.(\d+)$/.exec(error.path ?? '')
        const row = target ? frozen.targets[Number(target[1])] : null
        const freight = /^freights\.(\d+)$/.exec(error.path ?? '')
        const rate = freight && frozen.body.freights?.[Number(freight[1])]
        const key = rate ? 'freight:' + rate.unit_id : row ? row.kind === 'draft' ? 'draft:' + row.uid : 'deleted:' + row.id : error.path || 'server'
        dispatch({ type: 'SAVE_ERROR', ...id, errors: { [key]: error.message } })
      }
      return false
    }
  }
  return { getSnapshot: () => state, subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn) },
    edit: update => dispatch({ type: 'EDIT', update }), adopt: () => dispatch({ type: 'ADOPT' }), reload, save,
    reset(nextKey) { abort?.abort(); dispatch({ type: 'RESET', contextKey: nextKey }) },
    dispose() { disposed = true; abort?.abort(); listeners.clear() } }
}

/** Page-level synchronous latch. React booleans are only a subscription, never the lock. */
export function createPolicyActionGuard({ confirmDiscard = () => true } = {}) {
  let phase = 'idle'
  const editors = new Map(), listeners = new Set()
  const dirty = () => [...editors.values()].some(editor => editor.dirty())
  const notify = () => listeners.forEach(fn => fn({ phase, dirty: dirty() }))
  function acquire(next) {
    if (phase !== 'idle') return null
    phase = next; notify()
    let released = false
    return () => { if (!released) { released = true; phase = 'idle'; notify() } }
  }
  return { getSnapshot: () => ({ phase, dirty: dirty() }),
    subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn) },
    register(key, editor) { editors.set(key, editor); notify(); return () => { editors.delete(key); notify() } },
    changed: notify, acquire,
    canLeave(what) { return phase === 'idle' && (!dirty() || confirmDiscard(what)) },
    async reloadEditors({ discard = true } = {}) {
      return (await Promise.all([...editors.values()].map(editor => editor.reload(discard)))).every(value => value !== false)
    },
    async guardPolicyAction(what, { discard = true, reload = false } = {}) {
      if (phase !== 'idle' || (dirty() && !confirmDiscard(what))) return false
      if ((!dirty() && !reload) || !discard) return true
      const release = acquire('reloading')
      try { return (await Promise.all([...editors.values()].map(editor => editor.reload(true)))).every(value => value !== false) }
      finally { release() }
    },
  }
}

/** Await active rule reads once, then invalidate auxiliary data without resetting editor generations. */
export async function refreshImportedPolicies(guard, refreshLists) {
  const ok = await guard.reloadEditors({ discard: true })
  refreshLists()
  return ok
}

export async function readGeneralPolicyLists(api, signal) {
  async function read(path) {
    try {
      const value = await api(path, undefined, 'GET', { signal, cache: 'no-store' })
      if (!Array.isArray(value)) throw new Error('规则清单读取不完整，请重试。')
      return { value, error: '' }
    } catch (error) {
      return { value: null, error: error.message || '规则清单读取失败，请重试。' }
    }
  }
  return Promise.all([
    read('/admin/rebate-rules?scope=category'),
    read('/admin/gift-rules?scope=all'),
  ])
}

/** Re-check before/after file awaits and immediately before POST; cancellation never calls commit. */
export async function guardedPolicyImport({ guard, readFile, commit, acquire }) {
  if (!await guard('提交导入')) return false
  const content = await readFile()
  if (!await guard('读取文件后提交导入')) return false
  const release = acquire('importing')
  if (!release) return false
  try { return await commit(content) }
  finally { release() }
}
