// 侧栏导航与页面 Tab 的唯一权限配置。导航顺序、标题、默认页、焦点和挂载都由这里的
// 同一份计算结果决定；服务端授权不受菜单可见性影响。
//
// 侧栏按业务平铺六项（不再分组标题），底部另设「使用手册」轻入口：
//   开销售单 / 订单管理 / 客户价格方案 / 返利与搭赠查询 / 优惠与规则 / 系统管理

const hasRules = identity => !!identity?.can_manage_rules

export const navigationPages = [
  {
    key: 'new', label: '开销售单', customerLabel: '商品订购', icon: 'plus',
    visible: identity => !!identity?.can_open_order,
  },
  {
    key: 'orders', label: '订单管理', customerLabel: '我的订单', icon: 'orders',
    visible: () => true,
  },
  {
    key: 'price-schemes', label: '客户价格方案', icon: 'chart',
    visible: identity => !!identity?.staff,
  },
  {
    key: 'reports', label: '返利与搭赠查询', icon: 'gift', sensitive: true,
    visible: identity => !!identity?.can_view_rebates || !!identity?.staff,
    tabs: [
      { key: 'rebates', label: '月度返利', visible: identity => !!identity?.can_view_rebates },
      { key: 'gifts', label: '搭赠查询', visible: identity => !!identity?.staff },
    ],
  },
  {
    key: 'policies', label: '优惠与规则', icon: 'rules',
    visible: hasRules,
    tabs: [
      { key: 'overview', label: '客户总览', visible: hasRules },
      { key: 'customer', label: '按客户配置', visible: hasRules },
      { key: 'general', label: '通用规则', visible: hasRules },
      { key: 'freight', label: '客户商品运费', visible: hasRules },
    ],
  },
  {
    key: 'system', label: '系统管理', icon: 'settings',
    visible: identity => !!identity?.can_manage_personnel || !!identity?.can_manage_settings,
    tabs: [
      { key: 'personnel', label: '人员管理', visible: identity => !!identity?.can_manage_personnel },
      { key: 'settings', label: '智邦设置', visible: identity => !!identity?.can_manage_settings },
    ],
  },
]

// 底部轻入口：所有登录账号可见，不属于业务页面序列。
export const helpPage = { key: 'help', label: '使用手册', icon: 'help' }

export const navigationItems = navigationPages.map(page => [page.key, page.label, page.icon])

const pageOf = key => navigationPages.find(page => page.key === key)

/** 页面级可见性；help 永远可见。 */
export function canSeeNavItem(key, identity = {}) {
  if (key === helpPage.key) return true
  const page = pageOf(key)
  return page ? page.visible(identity) : false
}

/** 当前身份可进入的页面，保持配置顺序。 */
export function visibleNavigationPages(identity = {}) {
  return navigationPages.filter(page => page.visible(identity))
}

/** 侧栏条目：按页面顺序返回 [key, label, icon] 三元组，文案按客户/员工视角取。 */
export function visibleNavigationItems(identity = {}) {
  return visibleNavigationPages(identity).map(page => [page.key, pageLabel(page.key, identity), page.icon])
}

/** 单个页面的可用 Tab（已按权限过滤）。没有 Tab 的页面返回空数组。 */
export function pageTabs(key, identity = {}) {
  const page = pageOf(key)
  if (!page || !page.visible(identity)) return []
  return (page.tabs ?? []).filter(tab => tab.visible(identity))
}

/** 页面是否声明了 Tab（普通页零 Tab 是正常状态，不能据此判定失权）。 */
export function pageDeclaresTabs(key) {
  return Boolean(pageOf(key)?.tabs?.length)
}

function firstBusinessPage(identity = {}) {
  const pages = visibleNavigationPages(identity)
  // 未知/失权页面回退首个可用业务页：优先开单，其次订单。
  return pages.find(page => page.key === 'new')?.key
    ?? pages.find(page => page.key === 'orders')?.key
    ?? pages[0]?.key
    ?? 'help'
}

/** 把任意页面 key 解析成当前身份可进入的页面；未知或失权时回退首个可用业务页。 */
export function resolvePage(key, identity = {}) {
  if (key === helpPage.key) return helpPage.key
  const page = pageOf(key)
  if (page && page.visible(identity)) return page.key
  return firstBusinessPage(identity)
}

/** 默认落地页。 */
export function defaultPage(identity = {}) {
  return resolvePage(null, identity)
}

/** Tab 解析：失权时选首个可用 Tab，零个可用的合并页返回 null（由页面退出父页）。 */
export function resolveTab(key, tab, identity = {}) {
  const tabs = pageTabs(key, identity)
  if (!tabs.length) return null
  return tabs.some(item => item.key === tab) ? tab : tabs[0].key
}

export function pageLabel(key, identity = {}) {
  if (key === helpPage.key) return helpPage.label
  const page = pageOf(key)
  if (!page) return ''
  const customer = identity.role ? identity.role === 'customer' : !identity.staff
  return (customer && page.customerLabel) || page.label
}

export function tabLabel(key, tab, identity = {}) {
  return pageTabs(key, identity).find(item => item.key === tab)?.label ?? ''
}

/**
 * 页面标题：只有单个可用 Tab 的合并页直接用该 Tab 名（例如只有「搭赠查询」的员工），
 * 双 Tab 页面用页面名。开单/订单沿用客户文案。
 */
export function pageTitle(key, identity = {}, tab = null) {
  const tabs = pageTabs(key, identity)
  if (tabs.length === 1) return tabs[0].label
  const single = tab ? tabs.find(item => item.key === tab) : null
  if (tabs.length === 0 && single) return single.label
  return pageLabel(key, identity)
}

/** 页面切换时是否重置编辑上下文（开单、草稿、复制、退回）：除开单页外都重置。 */
export function isOrderContext(key) {
  return key === 'new'
}
