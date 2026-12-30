export function isValidOrderDate(value) {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false
  const [year, month, day] = value.split('-').map(Number)
  const parsed = new Date(0)
  parsed.setUTCHours(0, 0, 0, 0)
  parsed.setUTCFullYear(year, month - 1, day)
  return parsed.getUTCFullYear() === year && parsed.getUTCMonth() === month - 1 && parsed.getUTCDate() === day
}

export function automaticDateAfterSync({ date, mode, busy, today }) {
  return mode === 'automatic' && !busy ? today : date
}

export function orderDateSubmitState({ date, mode, today }) {
  if (!isValidOrderDate(date)) return 'invalid'
  if (mode === 'automatic' && date !== today) return 'refresh'
  return 'ready'
}
