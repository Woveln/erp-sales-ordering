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

// 单个档位的摘要：「买 10 箱 送 2 包」；任一侧未指定时退回「买 10」「送 2」。
export function giftTierLine(tier, buyUnits, giftUnits) {
  const buyName = unitDisplay(buyUnits, tier?.buy_unit_id)
  const giftName = unitDisplay(giftUnits, tier?.gift_unit_id)
  return '买 ' + quantityText(tier?.buy_quantity) + (buyName ? ' ' + buyName : '') +
    ' 送 ' + quantityText(tier?.gift_quantity) + (giftName ? ' ' + giftName : '')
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
  return (Number(bps) / 100).toFixed(2).replace(/\.?0+$/, '') + '%'
}
