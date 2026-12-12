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
  imports: ['rebate', 'gift', 'preview', 'result'],
  personnel: ['role', 'bind', 'list'],
  settings: ['address', 'advanced'],
  'customer-buy': [], 'customer-orders': [],
})
export const manualShotStems = id => (MANUAL_SHOTS[id] ?? []).map((slug, index) => `${id}-${String(index + 1).padStart(2, '0')}-${slug}`)
// 仅以下两个镜头经协调者批准可用完整文字替代。其余最终必须带齐。
export const OPTIONAL_MANUAL_SHOTS = ['sales-entry-01-header', 'settings-01-address']
