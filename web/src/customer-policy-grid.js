import { blankGiftTier, coordinate, createPolicyEditor, diffPolicy, giftForm, giftValue, policyDraft, policySnapshot, rebateForm } from './policy-editor-state.js'
import { isPolicyRemark, readPolicyFreight, readPolicyRemarks, readPolicySnapshot } from './use-policy-editor.js'
import { isFreightRule } from './freight-records.js'
import { POLICY_ACCESS } from './session-refresh.js'

export async function readCustomerPolicyRows(api, customerId, signal) {
  const read = path => api(path, undefined, 'GET', { ...POLICY_ACCESS, signal })
  const [rebates, gifts, freight, remarks] = await Promise.all([
    read('/admin/rebate-rules?scope=customer_product'), read('/admin/gift-rules?scope=customer'), readPolicyFreight(api, customerId, null, signal),
    readPolicyRemarks(api, customerId, null, signal),
  ])
  if (!Array.isArray(rebates) || !Array.isArray(gifts)) throw new Error('商品规则读取结果不完整，请重试。')
  const rows = new Map()
  function add(rule, update) {
    if (String(rule.customer_id) !== String(customerId) || !rule.product_id) return
    const id = String(rule.product_id)
    if (!rows.has(id)) rows.set(id, { product: { id, label: rule.product_name }, baseline: policySnapshot({ freight: {}, remark: null }) })
    const row = rows.get(id)
    if (!row.product.label && rule.product_name) row.product.label = rule.product_name
    update(row, rule)
  }
  for (const rule of rebates) add(rule, row => row.baseline.rebates.push(rule))
  for (const rule of gifts) add(rule, row => { row.baseline.gift = rule })
  for (const rate of freight) add(rate, row => { row.baseline.freight[rate.unit_id] = rate; row.product.code = rate.product_code })
  for (const remark of remarks) add(remark, row => { row.baseline.remark = remark })
  return new Map([...rows].sort(([left], [right]) => Number(left) - Number(right)))
}

export function createCustomerPolicyRow({ api, customerId, product, baseline, validate }) {
  return createPolicyEditor({
    contextKey: customerId + '/product/' + product.id,
    initial: baseline,
    read: ticket => readPolicySnapshot(api, customerId, product.id, ticket),
    async write(body) {
      const response = await api('/admin/customer-policies/' + customerId,
        { product_id: Number(product.id), ...body }, 'PUT', POLICY_ACCESS)
      const remarkMatches = !body.remark ? response?.remark === undefined : body.remark.text === null ? response?.remark === null :
        isPolicyRemark(response?.remark, customerId, product.id) && response.remark.remark === body.remark.text
      const sameProduct = row => String(row?.customer_id) === String(customerId) && String(row?.product_id) === product.id
      const operations = new Map((body.rebates ?? []).map(op => [coordinate(op), op]))
      const rebateMatches = Array.isArray(response?.rebates) && response.rebates.length === operations.size &&
        response.rebates.every(result => {
          if (!result || !Object.prototype.hasOwnProperty.call(result, 'unit_id') || !result.type_id) return false
          const key = coordinate(result), op = operations.get(key)
          operations.delete(key)
          return op && (op.op === 'delete' ? result.rule === null : sameProduct(result.rule) &&
            coordinate(result.rule) === key && Object.keys(op.value).every(field => (result.rule[field] ?? null) === op.value[field]))
        })
      const giftMatches = !body.gift ? response?.gift === undefined : body.gift.op === 'delete' ? response?.gift === null :
        sameProduct(response?.gift) && giftReadbackMatches(response.gift, body.gift.value)
      const expected = new Map((body.freights ?? []).map(rate => [rate.unit_id, rate]))
      const rates = response?.freights === undefined ? [] : response.freights
      const freightMatches = Array.isArray(rates) && rates.length === expected.size && rates.every(rate => {
        const op = expected.get(rate?.unit_id)
        return op && expected.delete(rate.unit_id) && isFreightRule(rate) && sameProduct(rate) &&
          rate.unit_cents === op.unit_cents && rate.revision !== op.expected_revision
      })
      if (!sameProduct(response) || !rebateMatches || !giftMatches || !freightMatches || !remarkMatches) {
        throw new Error('保存读回结果不完整或坐标不匹配，请核对最新规则。')
      }
      return response
    },
    validate,
  })
}

function giftReadbackMatches(rule, value) {
  if (!Array.isArray(rule.tiers)) return false
  const orderTiers = gift => ({ ...gift, tiers: [...gift.tiers].sort((left, right) =>
    (left.buy_unit_id ?? 0) - (right.buy_unit_id ?? 0) || left.buy_quantity - right.buy_quantity) })
  return JSON.stringify(orderTiers(giftValue(giftForm(rule)))) === JSON.stringify(orderTiers(value))
}

export const rowIsDirty = editor => {
  const { baseline, draft } = editor.getSnapshot()
  return diffPolicy(baseline, draft).dirty
}

const policyUnit = value => String(value ?? '')
const validUnit = id => Number.isSafeInteger(id) && id > 0

export async function readProductUnitDirectory(api, id, signal) {
  const request = new AbortController()
  const cancel = () => request.abort()
  if (signal?.aborted) cancel()
  else signal?.addEventListener('abort', cancel, { once: true })
  const timer = setTimeout(cancel, 30000)
  try {
    const result = await api('/products/units?product_id=' + id, undefined, 'GET', { ...POLICY_ACCESS, signal: request.signal })
    if (String(result?.product_id) !== id || !Array.isArray(result.units)) throw new Error('单位档案返回不完整')
    const units = new Map()
    for (const { unit_id, name } of result.units) {
      if (!validUnit(unit_id) || typeof name !== 'string' || !name.trim() || units.has(String(unit_id))) {
        throw new Error('单位档案返回不完整')
      }
      units.set(String(unit_id), name.trim())
    }
    return { status: units.size ? 'ready' : 'missing', units,
      defaultUnit: units.has(policyUnit(result.default_unit_id)) ? policyUnit(result.default_unit_id) : null }
  } catch (error) {
    if (signal?.aborted) throw error
    return { status: error.status === 404 ? 'missing' : 'error', units: new Map(), defaultUnit: null }
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', cancel)
  }
}

export function productUnitRows(baseline, draft, preferred, defaultUnit) {
  const used = new Set([
    ...Object.keys(baseline.freight ?? {}), ...Object.keys(draft.freight).filter(id => draft.freight[id].trim()),
    ...baseline.rebates.map(rule => policyUnit(rule.unit_id)), ...draft.rebates.map(rule => policyUnit(rule.unit_id)),
    ...((baseline.gift?.tiers ?? []).map(tier => policyUnit(tier.buy_unit_id))),
    ...(draft.gift.state === 'present' ? draft.gift.form.tiers.map(tier => policyUnit(tier.buy_unit_id)) : []),
  ])
  if ((baseline.gift && !baseline.gift.tiers?.length) || (draft.gift.state === 'present' && draft.gift.form.no_auto_gift)) used.add('')
  const rows = [...new Set([...preferred, ...used])].filter(id => id !== null || !used.size)
  return (rows.length ? rows : [defaultUnit]).map(id => ({ id, assigned: used.has(id) }))
}

const editableRule = rule => rule.enabled && !rule.starts_on && !rule.ends_on
const quickGiftLabel = tier => tier.buy_quantity && tier.gift_quantity ? '买' + tier.buy_quantity + '送' + tier.gift_quantity : ''
export function changeGiftTierQuantity(tier, key, value) {
  const next = { ...tier, [key]: value }
  if (['buy_quantity', 'gift_quantity'].includes(key) && (!tier.label || tier.label === quickGiftLabel(tier))) {
    next.label = quickGiftLabel(next)
  }
  return next
}

export function newProductRebate(draft, typeId) {
  const ids = new Set(draft.rebates.map(rule => rule.uid))
  let sequence = 1
  while (ids.has('new-row-' + sequence)) sequence += 1
  return { ...rebateForm(null, 'new-row-' + sequence), type_id: String(typeId), method: 'unit' }
}

export function quickRebate(draft, baseline, unitId) {
  if (unitId === null) return null
  const current = draft.rebates.filter(rule => policyUnit(rule.unit_id) === unitId)
  const saved = baseline.rebates.filter(rule => policyUnit(rule.unit_id) === unitId)
  const [rule] = current
  if (!current.length) return !unitId || saved.length ? null :
    { ...newProductRebate(draft, 1), unit_id: unitId, method: draft.quickRebateMethods?.[unitId] ?? 'unit' }
  return current.length === 1 && saved.length <= 1 && (!saved.length || rule.persistedId === saved[0].id) &&
    rule.type_id === '1' && editableRule(rule) ? rule : null
}

export function quickGift(draft, baseline, productId, unitId) {
  const { state, form } = draft.gift
  if (unitId === null || state === 'deleted' || !editableRule(form) || form.no_auto_gift) return null
  const tiers = state === 'present' ? form.tiers.filter(tier => policyUnit(tier.buy_unit_id) === unitId) : []
  if (!tiers.length) {
    const hasSavedTier = baseline.gift?.tiers?.some(tier => policyUnit(tier.buy_unit_id) === unitId)
    return unitId && !hasSavedTier ? { ...blankGiftTier(), buy_unit_id: unitId, gift_quantity: '' } : null
  }
  const [tier] = tiers
  return tiers.length === 1 && String(tier.gift_product?.id) === String(productId) &&
    tier.repeat === 'once' && !tier.max_uses && !tier.split?.length ? tier : null
}

export function changeQuickRebate(draft, baseline, unitId, value) {
  const rule = quickRebate(draft, baseline, unitId)
  if (!rule) return draft
  if (draft.rebates.includes(rule)) {
    return { ...draft, rebates: draft.rebates.map(row => row === rule ? { ...row, value } : row) }
  }
  if (!value.trim()) return draft
  const quickRebateMethods = { ...draft.quickRebateMethods }
  delete quickRebateMethods[unitId]
  return { ...draft, quickRebateMethods, rebates: [...draft.rebates, { ...rule, value }] }
}

export function changeQuickRebateMethod(draft, baseline, unitId, method) {
  const rule = quickRebate(draft, baseline, unitId)
  if (!rule || rule.method === method) return draft
  if (draft.rebates.includes(rule)) {
    return { ...draft, rebates: draft.rebates.map(row => row === rule ? { ...row, method, value: '' } : row) }
  }
  return { ...draft, quickRebateMethods: { ...draft.quickRebateMethods, [unitId]: method } }
}

export function changeQuickGift(draft, baseline, product, unitId, key, value) {
  const tier = quickGift(draft, baseline, product.id, unitId)
  if (!tier) return draft
  const { form, state } = draft.gift
  const next = { ...changeGiftTierQuantity(tier, key, value),
    gift_product: tier.gift_product ?? { id: product.id, label: product.label } }
  const tiers = state === 'present' ? [...form.tiers] : []
  const index = tiers.indexOf(tier)
  const hasSavedTier = baseline.gift?.tiers?.some(saved => policyUnit(saved.buy_unit_id) === unitId)
  const isEmpty = !next.buy_quantity.trim() && !next.gift_quantity.trim() && (key !== 'gift_unit_id' || !value)
  if (!hasSavedTier && isEmpty) {
    if (index === -1) return draft
    tiers.splice(index, 1)
  } else if (index === -1) tiers.push(next)
  else tiers[index] = next
  const gift = !tiers.length && !baseline.gift ? policyDraft(baseline).gift : { state: 'present', form: { ...form, tiers } }
  return { ...draft, gift }
}
