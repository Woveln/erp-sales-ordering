export const snapshotMoney = value => Number.isSafeInteger(value) ? '¥' + (value / 100).toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 }) : '—'

export function snapshotConversion({ base_quantity: quantity, base_unit_name: unit }) {
  if (typeof quantity !== 'string' || !quantity.trim() || typeof unit !== 'string' || !unit.trim()) return '—'
  return `${quantity} ${unit}`
}

export function snapshotLineTotal(line) {
  if (![line.price_cents, line.quantity, line.discount_cents].every(Number.isSafeInteger)) return null
  const total = line.price_cents * line.quantity - line.discount_cents
  return Number.isSafeInteger(total) ? total : null
}

export function shouldToggleOrderRow(target) {
  return !target?.closest?.('button, a, input, select, textarea, label, summary, [role="button"], [data-order-action]')
}

export function rebateSnapshotLabel(state) {
  return state === 'approved' ? '已审核确认返利；不代表已付款' : state === 'pending' ? '待审核预计返利' : '退回或取消时的快照返利，不计作确认返利'
}
