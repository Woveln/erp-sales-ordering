// 规则展示格式化工具：搭赠档位与主单位定额返利的展示文案。
// 口径：返利、搭赠与运费规则按商品主单位生效，不再按销售单位分轨。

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

// 单个档位的摘要：「买 10 件 送 2 件」；缺主单位名时退回「主单位」。
export function giftTierLine(tier, buyMainUnitName = '', giftMainUnitName = '') {
  const buyName = tier?.main_unit_name || (typeof buyMainUnitName === 'string' && buyMainUnitName) || '主单位'
  const giftName = tier?.gift_main_unit_name || tier?.gift_product?.main_unit_name || (typeof giftMainUnitName === 'string' && giftMainUnitName) || '主单位'
  return '买 ' + quantityText(tier?.buy_quantity) + (buyName ? ' ' + buyName : '') +
    ' 送 ' + quantityText(tier?.gift_quantity) + (giftName ? ' ' + giftName : '')
}

// 规则列表摘要：「3 档 · 买 10 件 送 2 件、…」。
export function giftTierBrief(rule) {
  if (rule?.no_auto_gift) return '不自动搭赠'
  const tiers = [...(rule?.tiers ?? [])]
    .sort((a, b) => Number(a.buy_quantity) - Number(b.buy_quantity))
  if (!tiers.length) return '未设置档位'
  const parts = tiers.slice(0, 3).map(tier =>
    giftTierLine(tier, rule?.main_unit_name || ''))
  return tiers.length + ' 档 · ' + parts.join('、') + (tiers.length > 3 ? ' 等' : '')
}

// 按主单位定额或成交额比例返利的展示：「¥5.00 / 件」或「2.5%」。
export function rebateRateText(rule) {
  if (!rule) return '—'
  if (rule.per_unit_cents !== null && rule.per_unit_cents !== undefined) {
    const amount = (Number(rule.per_unit_cents) / 100).toFixed(2)
    return '¥' + amount + ' / ' + (rule.main_unit_name || '主单位')
  }
  const bps = rule.rate_bps
  if (bps === null || bps === undefined || bps === '') return '—'
  const percent = (Number(bps) / 100).toFixed(2).replace(/\.?0+$/, '') + '%'
  return percent
}

/**
 * 返利规则的业务坐标：同一客户、同一商品的同一返利种类唯一，不再区分单位。
 */
export function rebateCoordKey(scope, { category, customerId, productId, typeId }) {
  return [
    scope,
    category ?? '',
    customerId ?? '',
    scope === 'category' ? '' : (productId ?? ''),
    scope === 'customer_product' ? (typeId ?? 1) : 1,
  ].join('|')
}

export function rebateRuleKey(rule) {
  if (rule?.scope === 'category') return rebateCoordKey('category', { category: rule.category })
  if (rule?.scope === 'customer_all') return rebateCoordKey('customer_all', { customerId: rule.customer_id })
  return rebateCoordKey('customer_product', {
    customerId: rule?.customer_id,
    productId: rule?.product_id,
    typeId: rule?.type_id,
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
  })
}
