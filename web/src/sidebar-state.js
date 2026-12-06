// 桌面端侧边栏收起状态。用户 2026-12-06 更正后的口径：每次打开页面都从收起开始，
// 不读也不写「展开」记忆；页面内手动展开只在本次挂载期间有效，刷新或重新挂载回到收起。
export const LEGACY_SIDEBAR_KEY = 'workspace:sidebar-collapsed'

// 旧版本把用户的展开选择写在 localStorage 里（'0' 展开、'1' 收起）。这里一律忽略，
// 无论存储里有什么（包括旧的「展开」记录）初始化都是收起。
export function initialSidebarCollapsed() {
  return true
}

export function workspaceClass(collapsed) {
  return 'workspace' + (collapsed ? ' is-sidebar-collapsed' : '')
}

export function sidebarToggleLabel(collapsed) {
  return collapsed ? '展开侧边栏' : '收起侧边栏'
}
