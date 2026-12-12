import { canSeeNavItem, navigationPages, pageTabs, pageTitle } from '../navigation.js'

export const MANUAL_VERSION = 1
export const MANUAL_GATES = Object.freeze([
  'internal', 'customer', 'open-order', 'drafts', 'manage-rules', 'view-rebates',
  'manage-personnel', 'manage-settings', 'manual-terms', 'submit-contract',
  'submit-review', 'review-orders', 'edit-returned', 'lookup-contract',
  'manage-contract', 'admin-price-sync', 'customer-open-order', 'order-lookup-image', 'order-review-image',
  'rules-admin-image', 'rules-maintenance-image',
])

// 名称、顺序、入口和镜头属于公共契约，专题只提供文字与图片描述。
export const MANUAL_CATALOG = Object.freeze([
  { id: 'sales-entry', page: 'new', gate: 'open-order' },
  { id: 'drafts', page: 'new', gate: 'drafts' },
  { id: 'orders', page: 'orders', gate: 'internal' },
  { id: 'prices', page: 'price-schemes', gate: 'internal' },
  { id: 'rebate-report', page: 'reports', tabs: ['rebates'], gate: 'view-rebates' },
  { id: 'gift-report', page: 'reports', tabs: ['gifts'], gate: 'internal' },
  { id: 'rebate-rules', page: 'policies', tabs: ['customer', 'general'], gate: 'manage-rules' },
  { id: 'gift-rules', page: 'policies', tabs: ['customer', 'general'], gate: 'manage-rules' },
  { id: 'gift-split', page: 'policies', gate: 'internal' },
  { id: 'freight', page: 'policies', tabs: ['freight'], gate: 'manage-rules' },
  { id: 'imports', page: 'policies', tabs: ['customer', 'general'], gate: 'manage-rules' },
  { id: 'personnel', page: 'system', tabs: ['personnel'], gate: 'manage-personnel' },
  { id: 'settings', page: 'system', tabs: ['settings'], gate: 'manage-settings' },
  { id: 'customer-buy', page: 'new', gate: 'customer-open-order' },
  { id: 'customer-orders', page: 'orders', gate: 'customer' },
])

const availableTopics = typeof __MANUAL_TOPICS__ === 'undefined' ? [] : __MANUAL_TOPICS__
export const MANUAL_TOPICS = availableTopics

export function manualAudience(identity) {
  if (!identity || typeof identity !== 'object') return 'unknown'
  const legacy = identity.role === undefined || identity.role === null
  if (identity.role === 'customer' || (legacy && identity.staff === false)) return 'customer'
  if (identity.staff === true && (legacy || ['admin', 'staff', 'review_finance'].includes(identity.role)))
    return identity.can_manage_rules === true ? 'manager' : 'staff'
  return 'unknown'
}

const internal = identity => ['manager', 'staff'].includes(manualAudience(identity))
const at = (identity, page, tabs = []) => canSeeNavItem(page, identity)
  && tabs.every(key => pageTabs(page, identity).some(tab => tab.key === key))

export function manualGateAllows(gate, identity) {
  const isInternal = internal(identity)
  const open = isInternal && identity.can_open_order === true && at(identity, 'new')
  switch (gate) {
    case 'internal': return isInternal
    case 'customer': return manualAudience(identity) === 'customer'
    case 'open-order': case 'drafts': case 'edit-returned': return open
    case 'manage-rules': return isInternal && identity.can_manage_rules === true && at(identity, 'policies', ['customer', 'general'])
    case 'view-rebates': return isInternal && identity.can_view_rebates === true && at(identity, 'reports', ['rebates'])
    case 'manage-personnel': return isInternal && identity.can_manage_personnel === true && at(identity, 'system', ['personnel'])
    case 'manage-settings': return isInternal && identity.can_manage_settings === true && at(identity, 'system', ['settings'])
    case 'manual-terms': return open && identity.can_use_manual_terms === true
    case 'submit-contract': return open && identity.can_submit_contract === true
    case 'submit-review': return open && identity.can_submit_contract !== true
    case 'review-orders': return isInternal && ['admin', 'review_finance'].includes(identity.role)
    case 'lookup-contract': return isInternal && identity.can_lookup_contract === true
    case 'manage-contract': return isInternal && identity.can_submit_contract === true
    case 'order-lookup-image': return open && manualGateAllows('lookup-contract', identity)
    case 'order-review-image': return manualGateAllows('review-orders', identity) && manualGateAllows('submit-contract', identity)
    case 'rules-admin-image': return manualGateAllows('open-order', identity) && manualGateAllows('rules-maintenance-image', identity)
    case 'rules-maintenance-image': return ['manage-rules', 'view-rebates', 'manage-personnel', 'manage-settings']
      .every(name => manualGateAllows(name, identity))
    case 'admin-price-sync': return isInternal && identity.role === 'admin'
    case 'customer-open-order': return manualAudience(identity) === 'customer' && identity.can_open_order === true && at(identity, 'new')
    default: return false
  }
}

export function manualTopicPage(id, identity) {
  if (id === 'gift-split') return manualGateAllows('manage-rules', identity) ? 'policies'
    : manualGateAllows('open-order', identity) ? 'new' : 'orders'
  return MANUAL_CATALOG.find(topic => topic.id === id)?.page ?? null
}

const customerFallback = {
  id: 'customer-guide', title: '客户自助使用说明', intro: '从选购商品到查看进度，了解日常订货。',
  steps: [
    { key: 'buy', title: '选择商品并提交订单', text: '在「商品订购」选择商品与数量，核对信息后提交订单。', gate: 'customer-open-order' },
    { key: 'orders', title: '查看订单进度与商品明细', text: '在「我的订单」随时查看订单进度与商品明细。' },
  ], contact: '如有价格或订单疑问，请联系对应业务员。',
}

export function manualTopicsFor(identity, topics = availableTopics) {
  const audience = manualAudience(identity)
  if (audience === 'unknown') return []
  if (audience === 'customer' && !['customer-buy', 'customer-orders'].every(id => topics.some(topic => topic.id === id))) {
    return [{ ...customerFallback, page: 'orders', steps: customerFallback.steps.filter(step => !step.gate || manualGateAllows(step.gate, identity)) }]
  }
  return MANUAL_CATALOG.flatMap(entry => {
    if ((audience === 'customer') !== entry.id.startsWith('customer-')) return []
    if (!manualGateAllows(entry.gate, identity)) return []
    const page = manualTopicPage(entry.id, identity)
    if (!at(identity, page, entry.tabs)) return []
    const source = topics.find(topic => topic.id === entry.id)
    const variantKey = entry.id === 'gift-split' ? manualGateAllows('manage-rules', identity) ? 'rules'
      : manualGateAllows('open-order', identity) ? 'sales' : 'orders' : 'default'
    const variant = source?.variants.find(item => item.key === variantKey)
    if (!variant) return []
    const visible = item => !item.gate || manualGateAllows(item.gate, identity)
    const steps = variant.steps.filter(visible)
      .filter((step, index, all) => all.findIndex(item => item.key === step.key) === index)
      .map(step => {
        if (!step.image || visible(step.image)) return step
        const { image, ...textOnly } = step
        return textOnly
      })
    if (!steps.length) return []
    return [{ id: entry.id, page, ...variant, steps, ...(variant.tips ? { tips: variant.tips.filter(visible) } : {}) }]
  }).sort((a, b) => navigationPages.findIndex(page => page.key === a.page) - navigationPages.findIndex(page => page.key === b.page))
}

export function manualGroupsFor(identity, topics = manualTopicsFor(identity)) {
  if (manualAudience(identity) === 'customer') return topics.map(topic => ({ key: topic.id, title: topic.title, topics: [topic] }))
  return navigationPages.flatMap(page => {
    const entries = topics.filter(topic => topic.page === page.key)
    return entries.length ? [{ key: page.key, title: pageTitle(page.key, identity), topics: entries }] : []
  })
}

// 身份、会话、全部相关能力共同定义正文实例；同角色切号也不能保留旧预览。
export function manualIdentityKey(identity, sessionEpoch = '') {
  return JSON.stringify([sessionEpoch, ...[
    'id', 'account_id', 'username', 'customer_id', 'provider', 'role', 'staff',
    'can_open_order', 'can_manage_rules', 'can_view_rebates', 'can_manage_personnel',
    'can_manage_settings', 'can_use_manual_terms', 'can_submit_contract',
    'can_lookup_contract', 'contract_submission_required', 'contract_write_configured',
  ].map(key => identity?.[key] ?? null)])
}

export function resolveManualTopic(selectedId, topics, identity) {
  if (selectedId === 'customer-guide' && manualAudience(identity) === 'customer') return topics[0] ?? null
  return topics.find(topic => topic.id === selectedId) ?? topics[0] ?? null
}
