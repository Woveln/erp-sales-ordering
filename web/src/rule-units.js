// 规则单位的纯格式化工具：搭赠档位与按单位返利的展示文案。
// 口径：单位只用于匹配同一条明细行，不做任何换算；未指定单位时按旧行为展示。

export function unitIdValue(value) {
  if (value === null || value === undefined || value === '') return null
  const text = String(value)
  return /^\d+$/.test(text) ? Number(text) : null
}

export function unitNameOf(units, unitId) {
  if (unitId === null || unitId === undefined || unitId === '') return ''
  const found = (units ?? []).find(unit => String(unit.unit_id) === String(unitId))
  return found?.name ?? ''
}

// 有单位键但档案里查不到名称时给一个可读的兜底，不出现 undefined / 空括号。
export function unitDisplay(units, unitId) {
  if (unitId === null || unitId === undefined || unitId === '') return ''
  return unitNameOf(units, unitId) || ('单位 ' + String(unitId))
}

function quantityText(value) {
  const text = String(value ?? '').trim()
  return text === '' ? '—' : text
}

// 拆分摘要：「（赠送 1 名A、促销 1）」；未配置拆分时不追加任何内容。
function splitBrief(tier) {
  const rows = Array.isArray(tier?.split) ? tier.split : []
  if (!rows.length) return ''
  return '（' + rows.map(row => {
    const type = String(row?.business_type ?? '').trim()
    const label = String(row?.label ?? '').trim()
    return type + ' ' + quantityText(row?.quantity) + (label ? ' ' + label : '')
  }).join('、') + '）'
}

// 单个档位的摘要：「买 10 箱 送 2 包」；任一侧未指定时退回「买 10」「送 2」。
export function giftTierLine(tier, buyUnits, giftUnits) {
  const buyName = unitDisplay(buyUnits, tier?.buy_unit_id)
  const giftName = unitDisplay(giftUnits, tier?.gift_unit_id)
  return '买 ' + quantityText(tier?.buy_quantity) + (buyName ? ' ' + buyName : '') +
    ' 送 ' + quantityText(tier?.gift_quantity) + (giftName ? ' ' + giftName : '') + splitBrief(tier)
}

// 规则列表摘要：「3 档 · 买 10 箱 送 2 包、…」；unitNames 为 { 商品ID: units[] }。
export function giftTierBrief(rule, unitNames = {}) {
  if (rule?.no_auto_gift) return '不自动搭赠'
  const tiers = [...(rule?.tiers ?? [])]
    .sort((a, b) => Number(a.buy_quantity) - Number(b.buy_quantity))
  if (!tiers.length) return '未设置档位'
  const buyUnits = unitNames?.[rule?.product_id] ?? []
  const parts = tiers.slice(0, 3).map(tier =>
    giftTierLine(tier, buyUnits, unitNames?.[tier?.gift_product_id] ?? []))
  return tiers.length + ' 档 · ' + parts.join('、') + (tiers.length > 3 ? ' 等' : '')
}

// 按单位返利的展示：指定单位「¥5.00 / 件」，未指定「¥5.00 / 销售单位（全部单位）」。
export function rebateRateText(rule, unitName = '') {
  if (!rule) return '—'
  if (rule.per_unit_cents !== null && rule.per_unit_cents !== undefined) {
    const amount = (Number(rule.per_unit_cents) / 100).toFixed(2)
    return '¥' + amount + ' / ' + (unitName || '销售单位（全部单位）')
  }
  const bps = rule.rate_bps
  if (bps === null || bps === undefined || bps === '') return '—'
  const percent = (Number(bps) / 100).toFixed(2).replace(/\.?0+$/, '') + '%'
  // 比例返利也要带单位，否则「5%（只算件）」和「5%（全部单位）」在列表里长得一样。
  return percent + (unitName ? '（仅 ' + unitName + '）' : '')
}

/**
 * 返利规则的业务坐标：同客户同商品可以分别配「件」「箱」两套规则，
 * 所以单位必须进 key，否则新增第二条会被前端判成重复。
 */
export function rebateCoordKey(scope, { category, customerId, productId, typeId, unitId }) {
  return [
    scope,
    category ?? '',
    customerId ?? '',
    scope === 'category' ? '' : (productId ?? ''),
    scope === 'customer_product' ? (typeId ?? 1) : 1,
    scope === 'customer_product' ? (unitId ?? 0) : 0,
  ].join('|')
}

export function rebateRuleKey(rule) {
  if (rule?.scope === 'category') return rebateCoordKey('category', { category: rule.category })
  if (rule?.scope === 'customer_all') return rebateCoordKey('customer_all', { customerId: rule.customer_id })
  return rebateCoordKey('customer_product', {
    customerId: rule?.customer_id,
    productId: rule?.product_id,
    typeId: rule?.type_id,
    unitId: rule?.unit_id,
  })
}

export function rebateFormKey(form) {
  if (!form) return ''
  if (form.scope === 'category') return rebateCoordKey('category', { category: form.category })
  if (form.scope === 'customer_all') return rebateCoordKey('customer_all', { customerId: form.customer?.id })
  return rebateCoordKey('customer_product', {
    customerId: form.customer?.id,
    productId: form.product?.id,
    typeId: form.type,
    unitId: unitIdValue(form.unit_id),
  })
}

/** 换销售商品后档案单位字典就变了，档位里的购买单位必须重新选，不能沿用旧值。 */
export function clearTierBuyUnits(tiers) {
  return (Array.isArray(tiers) ? tiers : []).map(tier => ({ ...tier, buy_unit_id: '' }))
}
