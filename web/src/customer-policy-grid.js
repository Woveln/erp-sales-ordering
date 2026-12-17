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
    if (!row.product.main_unit_name && rule.main_unit_name) row.product.main_unit_name = rule.main_unit_name
    update(row, rule)
  }
  for (const rule of rebates) add(rule, row => row.baseline.rebates.push(rule))
  for (const rule of gifts) add(rule, row => { row.baseline.gift = rule })
  for (const rate of freight) add(rate, row => { row.baseline.freight.product = rate; row.product.code = rate.product_code })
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
          if (!result || Object.prototype.hasOwnProperty.call(result, 'unit_id') || !result.type_id) return false
          const key = coordinate(result), op = operations.get(key)
          operations.delete(key)
          return op && (op.op === 'delete' ? result.rule === null : sameProduct(result.rule) &&
            coordinate(result.rule) === key && Object.keys(op.value).every(field => (result.rule[field] ?? null) === op.value[field]))
        })
      const giftMatches = !body.gift ? response?.gift === undefined : body.gift.op === 'delete' ? response?.gift === null :
        sameProduct(response?.gift) && giftReadbackMatches(response.gift, body.gift.value)
      const expected = body.freights ?? []
      const rates = response?.freights === undefined ? [] : response.freights
      const freightMatches = Array.isArray(rates) && rates.length === expected.length && rates.length <= 1 && rates.every(rate => {
        const op = expected[0]
        return op && isFreightRule(rate) && sameProduct(rate) && rate.unit_cents === op.unit_cents &&
          (op.expected_revision == null || rate.revision > op.expected_revision)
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
    left.buy_quantity - right.buy_quantity) })
  return JSON.stringify(orderTiers(giftValue(giftForm(rule)))) === JSON.stringify(orderTiers(value))
}

export const rowIsDirty = editor => {
  const { baseline, draft } = editor.getSnapshot()
  return diffPolicy(baseline, draft).dirty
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

export function quickRebate(draft, baseline) {
  const current = draft.rebates
  const saved = baseline.rebates
  const [rule] = current
  if (!current.length) return saved.length ? null :
    { ...newProductRebate(draft, 1), method: draft.quickRebateMethod ?? 'unit' }
  return current.length === 1 && saved.length <= 1 && (!saved.length || rule.persistedId === saved[0].id) &&
    rule.type_id === '1' && editableRule(rule) ? rule : null
}

export function quickGift(draft, baseline, productId) {
  const { state, form } = draft.gift
  if (state === 'deleted' || !editableRule(form) || form.no_auto_gift) return null
  const tiers = state === 'present' ? form.tiers : []
  if (!tiers.length) {
    return !baseline.gift ? { ...blankGiftTier(), gift_quantity: '' } : null
  }
  const [tier] = tiers
  return tiers.length === 1 && String(tier.gift_product?.id) === String(productId) &&
    tier.repeat === 'once' && !tier.max_uses && !tier.split?.length ? tier : null
}

export function changeQuickRebate(draft, baseline, value) {
  const rule = quickRebate(draft, baseline)
  if (!rule) return draft
  if (draft.rebates.includes(rule)) {
    return { ...draft, rebates: draft.rebates.map(row => row === rule ? { ...row, value } : row) }
  }
  if (!value.trim()) return draft
  return { ...draft, rebates: [...draft.rebates, { ...rule, value }] }
}

export function changeQuickRebateMethod(draft, baseline, method) {
  const rule = quickRebate(draft, baseline)
  if (!rule || rule.method === method) return draft
  if (draft.rebates.includes(rule)) {
    return { ...draft, rebates: draft.rebates.map(row => row === rule ? { ...row, method, value: '' } : row) }
  }
  return { ...draft, quickRebateMethod: method }
}

export function changeQuickGift(draft, baseline, product, key, value) {
  const tier = quickGift(draft, baseline, product.id)
  if (!tier) return draft
  const { form, state } = draft.gift
  const next = { ...changeGiftTierQuantity(tier, key, value),
    gift_product: tier.gift_product ?? { id: product.id, label: product.label } }
  const tiers = state === 'present' ? [...form.tiers] : []
  const index = tiers.indexOf(tier)
  const hasSavedTier = Boolean(baseline.gift)
  const isEmpty = !next.buy_quantity.trim() && !next.gift_quantity.trim()
  if (!hasSavedTier && isEmpty) {
    if (index === -1) return draft
    tiers.splice(index, 1)
  } else if (index === -1) tiers.push(next)
  else tiers[index] = next
  const gift = !tiers.length && !baseline.gift ? policyDraft(baseline).gift : { state: 'present', form: { ...form, tiers } }
  return { ...draft, gift }
}
