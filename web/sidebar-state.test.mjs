import assert from 'node:assert/strict'
import test from 'node:test'
import { SIDEBAR_STORAGE_KEY, initialSidebarCollapsed, persistSidebarCollapsed,
  sidebarToggleLabel, workspaceClass } from './src/sidebar-state.js'

function memoryStorage(initial = {}) {
  const data = { ...initial }
  return {
    getItem: key => (key in data ? data[key] : null),
    setItem: (key, value) => { data[key] = String(value) },
    data,
  }
}

test('桌面侧边栏无偏好或无浏览器环境时默认展开', () => {
  assert.equal(initialSidebarCollapsed(), false)
  assert.equal(initialSidebarCollapsed(memoryStorage()), false)
  assert.equal(initialSidebarCollapsed(null), false)
})

test('沿用既有 key，只有明确的 1 收起，0 与无效记录均展开', () => {
  assert.equal(SIDEBAR_STORAGE_KEY, 'workspace:sidebar-collapsed')
  const expanded = memoryStorage({ [SIDEBAR_STORAGE_KEY]: '0' })
  assert.equal(initialSidebarCollapsed(expanded), false)
  assert.equal(expanded.data[SIDEBAR_STORAGE_KEY], '0', '初始化不改写用户偏好')
  assert.equal(initialSidebarCollapsed(memoryStorage({ [SIDEBAR_STORAGE_KEY]: '1' })), true)
  for (const value of ['', 'yes', 'true', 'false', '2']) {
    assert.equal(initialSidebarCollapsed(memoryStorage({ [SIDEBAR_STORAGE_KEY]: value })), false)
  }
})

test('手动折叠和展开都持久化，刷新或重新挂载保持用户的选择', () => {
  const storage = memoryStorage()
  persistSidebarCollapsed(true, storage)
  assert.equal(storage.data[SIDEBAR_STORAGE_KEY], '1')
  assert.equal(initialSidebarCollapsed(storage), true)
  persistSidebarCollapsed(false, storage)
  assert.equal(storage.data[SIDEBAR_STORAGE_KEY], '0')
  assert.equal(initialSidebarCollapsed(storage), false)
})

test('存储读写被拒绝不影响默认展开和页面内切换', () => {
  const broken = { getItem() { throw new Error('denied') }, setItem() { throw new Error('denied') } }
  assert.equal(initialSidebarCollapsed(broken), false)
  assert.doesNotThrow(() => persistSidebarCollapsed(true, broken))
  assert.doesNotThrow(() => persistSidebarCollapsed(false, null))
  assert.doesNotThrow(() => persistSidebarCollapsed(false))
})

test('浏览器 localStorage getter 抛出 SecurityError 时仍可初始化与切换', () => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'window')
  Object.defineProperty(globalThis, 'window', { configurable: true, value: {
    get localStorage() { throw new Error('SecurityError') },
  } })
  try {
    assert.equal(initialSidebarCollapsed(), false)
    assert.doesNotThrow(() => persistSidebarCollapsed(true))
  } finally {
    if (previous) Object.defineProperty(globalThis, 'window', previous)
    else delete globalThis.window
  }
})

test('侧边栏外壳类名与按钮文案', () => {
  assert.equal(workspaceClass(true), 'workspace is-sidebar-collapsed')
  assert.equal(workspaceClass(false), 'workspace')
  assert.equal(sidebarToggleLabel(true), '展开侧边栏')
  assert.equal(sidebarToggleLabel(false), '收起侧边栏')
})
