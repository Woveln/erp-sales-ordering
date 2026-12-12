// 仅制作与构建使用，不注入浏览器。序号与英文名冻结，阶段文字替代不改变编号。
export const MANUAL_SHOTS = Object.freeze({
  'sales-entry': ['header', 'line', 'total', 'adjust', 'submit'],
  drafts: ['save', 'list', 'resume'],
  orders: ['filter', 'detail', 'progress', 'review', 'return', 'lookup'],
  prices: ['search', 'sync'],
  'rebate-report': ['month', 'expand'],
  'gift-report': ['source', 'lines'],
  'rebate-rules': ['types', 'all', 'product', 'general'],
  'gift-rules': ['customer', 'general', 'block'],
  'gift-split': ['entry', 'config', 'saved', 'order', 'detail'],
  freight: ['set', 'list', 'adopt'],
  imports: ['template', 'errors', 'preview', 'result', 'receipt'],
  personnel: ['role', 'bind', 'list'],
  settings: ['address', 'advanced'],
  'customer-buy': [], 'customer-orders': [],
})
export const manualShotStems = id => (MANUAL_SHOTS[id] ?? []).map((slug, index) => `${id}-${String(index + 1).padStart(2, '0')}-${slug}`)
// 仅以下镜头经协调者批准可用完整文字替代。其余最终必须带齐。
export const OPTIONAL_MANUAL_SHOTS = ['settings-01-address']
// 只有这三个长表单镜头允许 1160 高；其余固定 1440×900。
export const MANUAL_SHOT_HEIGHTS = Object.freeze({
  'gift-split-02-config': 1160, 'drafts-01-save': 1160, 'rebate-rules-03-product': 1160,
})
export const manualShotHeight = stem => MANUAL_SHOT_HEIGHTS[stem] ?? 900
