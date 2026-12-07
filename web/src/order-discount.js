// API 使用整数分 / 百分之一百分点；空值沿用无优惠（0）的既有口径。
export function parseOrderDiscount(raw, mode = 'amount') {
  const text = String(raw ?? '').trim()
  if (!text) return { value: 0, error: '' }
  const match = /^(\d{1,9})(?:\.(\d{1,2}))?$/.exec(text)
  if (!match) return { value: null, error: '请输入非负数字，最多保留两位小数' }
  const value = Number(match[1]) * 100 + Number((match[2] ?? '').padEnd(2, '0'))
  if (mode === 'rate' && value > 10000) return { value: null, error: '折扣比例须在 0 至 100% 之间' }
  return { value, error: '' }
}
