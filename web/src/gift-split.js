// 搭赠档位的「赠品拆分」模型与校验：和 rebate-gift-rules.jsx 分开，
// 方便 node --test 直接覆盖纯逻辑。拆分只影响赠品行，不改变档位门槛。
export const MAX_SPLIT_ROWS = 10
export const MAX_SPLIT_BUSINESS_TYPE = 20
// Bridge/选项接口不可用时的兜底业务类型，至少覆盖常见的赠送/促销/样品。
export const SPLIT_BUSINESS_TYPES = ['赠送', '促销', '样品']

function parseInteger(text) {
  const value = String(text ?? '').trim()
  if (!/^-?\d+$/.test(value)) return NaN
  return Number(value)
}

export function blankSplit() {
  return { quantity: '', business_type: SPLIT_BUSINESS_TYPES[0], label: '' }
}

export function addSplitRow(split) {
  const rows = Array.isArray(split) ? split : []
  return rows.length >= MAX_SPLIT_ROWS ? rows : [...rows, blankSplit()]
}

export function removeSplitRowAt(split, index) {
  return (Array.isArray(split) ? split : []).filter((_, position) => position !== index)
}

export function updateSplitRowAt(split, index, key, value) {
  return (Array.isArray(split) ? split : []).map((row, position) =>
    position === index ? { ...row, [key]: value } : row)
}

export function splitToForm(split) {
  return (Array.isArray(split) ? split : []).map(row => ({
    quantity: row?.quantity === null || row?.quantity === undefined ? '' : String(row.quantity),
    business_type: row?.business_type ?? '',
    label: row?.label ?? '',
  }))
}

export function splitPayload(split) {
  return (Array.isArray(split) ? split : []).map(row => ({
    quantity: parseInteger(row.quantity),
    business_type: String(row.business_type ?? '').trim(),
    label: String(row.label ?? '').trim() || null,
  }))
}

export function splitQuantityTotal(split) {
  return (Array.isArray(split) ? split : []).reduce((total, row) => {
    const quantity = parseInteger(row.quantity)
    return total + (Number.isInteger(quantity) ? quantity : 0)
  }, 0)
}

// 与后端 Tier::validate 同步：行数/数量/业务类型/名称逐行校验，
// 且各行数量合计必须等于本档赠送数量。
export function validateTierSplit(split, giftQuantity, prefix, errors) {
  const rows = Array.isArray(split) ? split : []
  if (rows.length > MAX_SPLIT_ROWS) {
    errors[prefix + 'split'] = '赠品拆分最多 ' + MAX_SPLIT_ROWS + ' 行。'
  }
  let total = 0
  rows.forEach((row, index) => {
    const rowPrefix = prefix + 'split-' + index + '-'
    const quantity = parseInteger(row.quantity)
    if (!String(row.quantity ?? '').trim()) {
      errors[rowPrefix + 'quantity'] = '请填写拆分数量。'
    } else if (!Number.isInteger(quantity) || quantity < 1 || quantity > 100000) {
      errors[rowPrefix + 'quantity'] = '拆分数量需为 1 到 100000 的整数。'
    } else {
      total += quantity
    }
    const businessType = String(row.business_type ?? '').trim()
    if (!businessType) {
      errors[rowPrefix + 'business_type'] = '请选择业务类型。'
    } else if (businessType.length > MAX_SPLIT_BUSINESS_TYPE ||
      /[\u0000-\u001f\u007f-\u009f]/.test(businessType)) {
      errors[rowPrefix + 'business_type'] = '业务类型最多 ' + MAX_SPLIT_BUSINESS_TYPE + ' 个字符。'
    }
    if (String(row.label ?? '').trim().length > 120) {
      errors[rowPrefix + 'label'] = '拆分名称最多 120 个字符。'
    }
  })
  const gift = parseInteger(giftQuantity)
  if (rows.length && Number.isInteger(gift) && total !== gift) {
    errors[prefix + 'split-total'] = '拆分数量合计 ' + total + '，需等于每档赠送数量 ' + gift + '。'
  }
  return errors
}
