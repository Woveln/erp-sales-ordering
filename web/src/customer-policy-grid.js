import { blankGiftTier, createPolicyEditor, diffPolicy, policySnapshot, rebateForm } from './policy-editor-state.js'
import { isPolicyRemark, readPolicyRemarks, readPolicySnapshot } from './use-policy-editor.js'
import { POLICY_ACCESS } from './session-refresh.js'

export async function readCustomerPolicyRows(api, customerId, signal) {
  const read = path => api(path, undefined, 'GET', { ...POLICY_ACCESS, signal })
  async function readFreight() {
    const rates = []
    let offset = 0
    do {
      const page = await read('/admin/freight?' + new URLSearchParams({ customer_id: customerId, offset }))
      if (!Array.isArray(page?.rates) || (page.next_offset != null &&
        (!Number.isSafeInteger(page.next_offset) || page.next_offset <= offset))) {
        throw new Error('运费清单读取结果不完整，请重试。')
      }
      rates.push(...page.rates)
      offset = page.next_offset
    } while (offset != null && !signal?.aborted)
    return rates
  }
  const [rebates, gifts, freight, remarks] = await Promise.all([
    read('/admin/rebate-rules?scope=customer_product'), read('/admin/gift-rules?scope=customer'), readFreight(),
    readPolicyRemarks(api, customerId, null, signal),
  ])
  if (!Array.isArray(rebates) || !Array.isArray(gifts)) throw new Error('商品规则读取结果不完整，请重试。')
  const rows = new Map()
  function add(rule, update) {
    if (String(rule.customer_id) !== String(customerId) || !rule.product_id) return
    const id = String(rule.product_id)
    if (!rows.has(id)) rows.set(id, { product: { id, label: rule.product_name }, baseline: policySnapshot({ freight: null, remark: null }) })
    const row = rows.get(id)
    if (!row.product.label && rule.product_name) row.product.label = rule.product_name
    update(row, rule)
  }
  for (const rule of rebates) add(rule, row => row.baseline.rebates.push(rule))
  for (const rule of gifts) add(rule, row => { row.baseline.gift = rule })
  for (const rate of freight) add(rate, row => { row.baseline.freight = rate.unit_cents; row.product.code = rate.product_code })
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
      if (String(response?.customer_id) !== String(customerId) || String(response?.product_id) !== product.id ||
        response.rebates?.length !== (body.rebates?.length ?? 0) ||
        (body.gift && (body.gift.op === 'delete' ? response.gift !== null : !response.gift)) ||
        (body.freight && response.freight?.unit_cents !== body.freight.unit_cents) || !remarkMatches) {
        throw new Error('保存读回结果不完整或坐标不匹配，请核对最新规则。')
      }
      return response
    },
    validate,
  })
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
  if (!draft.rebates.length) return baseline.rebates.length ? null :
    { ...rebateForm(null), method: draft.quickRebateMethod ?? 'unit' }
  const [rule] = draft.rebates
  return draft.rebates.length === 1 && baseline.rebates.length <= 1 && rule.type_id === '1' &&
    !rule.unit_id && editableRule(rule) ? rule : null
}

export function quickGift(draft, productId) {
  const { state, form } = draft.gift
  if (state === 'absent') return { ...blankGiftTier(), gift_quantity: '' }
  const [tier] = form.tiers
  return state === 'present' && editableRule(form) && !form.no_auto_gift && form.tiers.length === 1 &&
    (!tier.gift_product || String(tier.gift_product.id) === String(productId)) &&
    !tier.buy_unit_id && !tier.gift_unit_id && tier.repeat === 'once' && !tier.split?.length ? tier : null
}

export function changeQuickRebate(draft, baseline, value) {
  const rule = quickRebate(draft, baseline)
  if (!rule) return draft
  return { ...draft, quickRebateMethod: rule.method, rebates: value === '' && !rule.persistedId ? [] : [{ ...rule, value }] }
}

export function changeQuickRebateMethod(draft, baseline, method) {
  const rule = quickRebate(draft, baseline)
  if (!rule || rule.method === method) return draft
  return { ...draft, quickRebateMethod: method, rebates: rule.persistedId ? [{ ...rule, method, value: '' }] : [] }
}

export function changeQuickGift(draft, baseline, product, key, value) {
  const tier = quickGift(draft, product.id)
  if (!tier) return draft
  const next = { ...changeGiftTierQuantity(tier, key, value), gift_product: product }
  const state = !baseline.gift && !next.buy_quantity && !next.gift_quantity ? 'absent' : 'present'
  return { ...draft, gift: { state, form: { ...draft.gift.form, tiers: [next] } } }
}
