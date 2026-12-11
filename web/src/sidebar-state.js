// 沿用既有 key：'0' 展开、'1' 收起；未设置或无法访问存储时默认展开。
// 只控制桌面图标栏，移动端抽屉有独立的开关状态，始终默认关闭。
export const SIDEBAR_STORAGE_KEY = 'workspace:sidebar-collapsed'

function sidebarStorage(storage) {
  return storage === undefined ? (typeof window === 'undefined' ? null : window.localStorage) : storage
}

export function initialSidebarCollapsed(storage) {
  try {
    return sidebarStorage(storage)?.getItem(SIDEBAR_STORAGE_KEY) === '1'
  } catch {
    return false
  }
}

export function persistSidebarCollapsed(collapsed, storage) {
  try {
    sidebarStorage(storage)?.setItem(SIDEBAR_STORAGE_KEY, collapsed ? '1' : '0')
  } catch {
    // 禁用存储（例如隐私模式）不应阻止本次页面内的切换。
  }
}

export function workspaceClass(collapsed) {
  return 'workspace' + (collapsed ? ' is-sidebar-collapsed' : '')
}

export function sidebarToggleLabel(collapsed) {
  return collapsed ? '展开侧边栏' : '收起侧边栏'
}
