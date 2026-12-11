import { dateInput, enabledOf, giftSplitEnabledSubmitError, giftSubmitTiers, typeNameFor, validateGiftForm } from './rebate-gift-rules.jsx'
import { coordinate, diffPolicy, giftForm, policyDraft, policySnapshot, rebateForm, reconcilePolicy, stamp, moneyCents, rebateValue } from './policy-editor-state.js'
export const rebateCoordinate = (type_id, unit_id) => coordinate({ type_id, unit_id })
export const rebateStamp = stamp
export const rebateDraftFromRule = (rule, index = 0) => ({ ...rebateForm(rule, rule?.id == null ? 'new-' + index : null), rule: rule ?? null })
export const blankRebateDraft = (type = 1, index = 0, uid = null) => ({ ...rebateDraftFromRule(null, index), type_id: String(type), ...(uid ? { uid } : {}) })
export const nextRebateRowKey = sequence => 'new-row-' + Number(sequence)
export const rebateDraftValue = rebateValue
export const giftFormFromRule = giftForm
export const giftPayloadFromForm = form => ({ no_auto_gift: !!form.no_auto_gift, enabled: !!form.enabled,
  starts_on: form.starts_on || null, ends_on: form.ends_on || null, tiers: giftSubmitTiers(form) })
export const giftSignature = form => JSON.stringify(giftPayloadFromForm(form ?? giftForm(null)))
export const parseMoneyCents = moneyCents
export function validateRebateDraft(draft) {
  const raw = String(draft?.value ?? '').trim(), errors = {}
  if (!raw) errors.value = draft?.method === 'unit' ? '请填写每销售单位返利。' : '请填写返利比例。'
  else if (!Number.isFinite(Number(raw))) errors.value = '请填写有效数字。'
  else if (Number(raw) < 0) errors.value = '返利不能小于 0。'
  else if (Number(raw) > (draft.method === 'unit' ? 10000 : 100)) errors.value = draft.method === 'unit' ? '每销售单位返利应为 0 至 10000 元。' : '返利比例需在 0 到 100 之间。'
  if (draft?.starts_on && draft?.ends_on && draft.ends_on < draft.starts_on) errors.dates = '截止日不能早于生效日。'
  return errors
}
export function duplicateRebateCoordinates(drafts) {
  const seen = new Set(), duplicates = new Set()
  drafts.forEach(row => { const key = coordinate(row); if (seen.has(key)) duplicates.add(key); seen.add(key) })
  return duplicates
}
export function validatePolicyGift(diff, draft, productId, splitTypes) {
  if (diff.body.gift?.op !== 'save') return {}
  const form = draft.gift.form
  const errors = validateGiftForm({ scope: 'customer', customer: { id: '1' }, product: { id: String(productId ?? 1) }, ...form })
  const error = Object.values(errors)[0] ?? giftSplitEnabledSubmitError(form, splitTypes)
  return error ? { gift: error } : {}
}
/** Compatibility adapter for existing pure helpers; actual editors use B/D directly. */
export function buildPolicyPayload({ productId = null, drafts = [], deleted = [], gift = null, giftBaseline = null,
  freight = null, freightBaseline = undefined, giftDeleted = false }) {
  const B = policySnapshot({ rebates: [...drafts.map(row => row.rule).filter(Boolean), ...deleted], gift: giftBaseline,
    freight: freightBaseline?.unit_cents ?? (freightBaseline === undefined ? undefined : null) })
  const D = policyDraft(B)
  D.rebates = drafts
  D.gift = { state: giftDeleted ? 'deleted' : gift ? 'present' : giftBaseline ? 'present' : 'absent', form: gift ?? giftForm(giftBaseline) }
  // An untouched blank gift section is not an explicit add intent.
  if (!giftBaseline && gift && giftSignature(gift) === giftSignature(giftForm(null))) D.gift.state = 'absent'
  if (freight) D.freight.value = freight.value
  const diff = diffPolicy(B, D)
  const errors = { ...diff.errors, ...validatePolicyGift(diff, D, productId, gift?.splitTypes) }
  if (freight?.error) errors.freight = '运费基线尚未读取成功，请重试后再保存。'
  return { ...diff, body: { product_id: productId == null || productId === '' ? null : Number(productId), ...diff.body }, errors }
}
export function applyRebateResponse(drafts, results = [], deleted = []) {
  const next = [], removed = []
  drafts.forEach(row => {
    const result = results.find(item => coordinate(item) === coordinate(row))
    if (!result) next.push(row)
    else if (result.rule) next.push({ ...rebateDraftFromRule(result.rule), uid: row.uid })
    else removed.push(row)
  })
  return { drafts: next, deleted: deleted.filter(row => !results.some(item => coordinate(item) === coordinate(row) && item.rule === null)), removed }
}
export function policyPathError(error) {
  const path = error?.path ?? ''
  return { key: /^rebates\.\d+$/.test(path) || path === 'gift' || path === 'freight' ? path : '', message: error?.message ?? '保存失败，请重试。' }
}
export const rebateLabel = rule => typeNameFor(rule, []) + (rule?.unit_id ? ' · 单位 ' + rule.unit_id : ' · 全部单位')
export function conflictDiffText(drafts = [], deleted = [], giftBaseline = null, serverRules = {}) {
  const lines = []
  const compare = (label, b, s) => {
    if (!b) return
    if (!s) lines.push(label + '：服务端已没有这条规则，本次基线已失效。')
    else if (s.version !== b.version || s.updated_at !== b.updated_at) lines.push(label + '：本地基线 v' + b.version + '，服务端最新 v' + s.version + '。')
  }
  ;[...drafts.map(row => row.rule).filter(Boolean), ...deleted].forEach(row => compare(rebateLabel(row), row,
    serverRules.rebates?.find(rule => coordinate(rule) === coordinate(row))))
  compare('客户商品搭赠', giftBaseline, serverRules.gift)
  return lines
}
export function policyConflictItems({ drafts = [], deleted = [], gift = null, giftBaseline = null, giftDeleted = false,
  freight = null, freightBaseline = undefined, serverRebates = [], serverGift = null, serverFreight = undefined }) {
  const B = policySnapshot({ rebates: [...drafts.map(row => row.rule).filter(Boolean), ...deleted], gift: giftBaseline,
    freight: freightBaseline?.unit_cents ?? (freightBaseline === undefined ? undefined : null) })
  const D = policyDraft(B)
  D.rebates = drafts
  if (gift) D.gift = { state: giftDeleted ? 'deleted' : !giftBaseline && giftSignature(gift) === giftSignature(giftForm(null)) ? 'absent' : 'present', form: gift }
  if (freight) D.freight.value = freight.value
  return reconcilePolicy(B, D, policySnapshot({ rebates: serverRebates, gift: serverGift, freight: serverFreight })).items.map(item => {
    const row = drafts.find(row => coordinate(row) === item.key), deletion = deleted.find(rule => coordinate(rule) === item.key)
    return { ...item, key: row ? 'draft:' + row.uid : deletion ? 'deleted:' + deletion.id : item.key,
      label: row ? rebateLabel(row) : deletion ? rebateLabel(deletion) : item.key === 'gift' ? '客户商品搭赠' : '每单位运费',
      state: item.kind === 'deleteChanged' || item.key === 'freight' && item.kind === 'pending' ? 'conflict' : item.kind,
      detail: item.detail + (serverRebates.find(rule => coordinate(rule) === item.key)?.version ? ' 服务端最新 v' + serverRebates.find(rule => coordinate(rule) === item.key).version : '') }
  })
}
export function ruleStateText(rule) {
  if (!rule) return '无规则'
  if (!enabledOf(rule)) return '已停用'
  const today = new Intl.DateTimeFormat('sv-SE', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date())
  return rule.starts_on && dateInput(rule.starts_on) > today || rule.ends_on && dateInput(rule.ends_on) < today ? '未生效或已到期' : '生效中'
}
export function customerPolicyEntries({ customerId, rebateRows = [], giftRows = [] }) {
  if (customerId == null || customerId === '') return []
  return [...rebateRows.filter(row => String(row.customer_id) === String(customerId)).map(row => ({ ...row, entryKey: 'rebate-' + row.id,
    entryKind: row.scope === 'customer_all' ? 'all' : 'product' })),
  ...giftRows.filter(row => String(row.customer_id) === String(customerId)).map(row => ({ ...row, entryKey: 'gift-' + row.id, entryKind: 'gift' }))]
}
