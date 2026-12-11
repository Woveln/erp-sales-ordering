// 侧栏导航的唯一配置：分组、顺序与权限过滤都从这里派生，页面标题也从 navigationItems 查。
export const navigationGroups = [
  { title: '开单', items: [['new', '开销售单', 'plus'], ['drafts', '我的草稿', 'draft']] },
  {
    title: '查询',
    items: [['orders', '订单管理', 'orders'], ['price-schemes', '客户价格方案', 'chart'],
      ['gifts', '搭赠查询', 'gift'], ['rebates', '月度返利', 'chart']],
  },
  {
    title: '规则',
    items: [['rebate-rules', '返利规则', 'rules'], ['gift-rules', '搭赠规则', 'gift'],
      ['freight', '客户商品运费', 'rules']],
  },
  { title: '管理', items: [['personnel', '人员管理', 'user'], ['settings', '系统设置', 'settings']] },
  { title: '帮助', items: [['help', '使用手册', 'help']] },
]

export const navigationItems = navigationGroups.flatMap(group => group.items)

export function canSeeNavItem(key, identity = {}) {
  const staff = !!identity.staff
  if (key === 'help') return true
  if (key === 'new') return !!identity.can_open_order
  if (key === 'drafts') return staff && !!identity.can_open_order
  if (key === 'rebate-rules' || key === 'gift-rules' || key === 'freight') return !!identity.can_manage_rules
  if (key === 'gifts' || key === 'price-schemes') return staff
  if (key === 'rebates') return !!identity.can_view_rebates
  if (key === 'personnel') return !!identity.can_manage_personnel
  if (key === 'settings') return !!identity.can_manage_settings
  return true
}

// 先按权限过滤再分组：整组没有可见项时连标题和分隔线都不渲染。
export function visibleNavigationGroups(identity = {}) {
  return navigationGroups
    .map(group => ({ title: group.title, items: group.items.filter(([key]) => canSeeNavItem(key, identity)) }))
    .filter(group => group.items.length > 0)
}
