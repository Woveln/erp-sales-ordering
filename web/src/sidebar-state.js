// 桌面端侧边栏收起状态（Issue #18 的侧栏 + 用户 2026-12-06 的新要求：默认就是收起的）。
// 存储里只放用户的显式选择：'1' 收起、'0' 展开；没有记录、读不到或隐私模式下一律按收起处理。
export const SIDEBAR_STORAGE_KEY = 'workspace:sidebar-collapsed'

export function readSidebarCollapsed(storage) {
  try {
    const raw = storage?.getItem?.(SIDEBAR_STORAGE_KEY)
    if (raw === '0') return false
    return true
  } catch {
    return true
  }
}

export function writeSidebarCollapsed(storage, collapsed) {
  try {
    storage?.setItem?.(SIDEBAR_STORAGE_KEY, collapsed ? '1' : '0')
  } catch {
    // 隐私模式或存储被禁用时不记忆，本次会话内仍按点击结果切换。
  }
}

export function workspaceClass(collapsed) {
  return 'workspace' + (collapsed ? ' is-sidebar-collapsed' : '')
}

export function sidebarToggleLabel(collapsed) {
  return collapsed ? '展开侧边栏' : '收起侧边栏'
}
