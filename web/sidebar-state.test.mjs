import assert from 'node:assert/strict'
import test from 'node:test'
import { LEGACY_SIDEBAR_KEY, initialSidebarCollapsed, sidebarToggleLabel, workspaceClass } from './src/sidebar-state.js'

function memoryStorage(initial = {}) {
  const data = { ...initial }
  return {
    getItem: key => (key in data ? data[key] : null),
    setItem: (key, value) => { data[key] = String(value) },
    data,
  }
}

test('侧边栏每次打开都是收起态：无存储记录时初始化收起', () => {
  // 用户 2026-12-06 更正：默认收起，之后每次打开都默认收起。
  assert.equal(initialSidebarCollapsed(), true)
  assert.equal(initialSidebarCollapsed(memoryStorage()), true)
  assert.equal(initialSidebarCollapsed(null), true)
})

test('侧边栏不记忆展开：localStorage 里有旧的展开记录时初始化仍是收起', () => {
  const legacyExpanded = memoryStorage({ [LEGACY_SIDEBAR_KEY]: '0' })
  assert.equal(initialSidebarCollapsed(legacyExpanded), true)
  // 旧记录原样保留也不影响结果，且初始化不会去写存储。
  assert.equal(legacyExpanded.data[LEGACY_SIDEBAR_KEY], '0')
  assert.equal(initialSidebarCollapsed(memoryStorage({ [LEGACY_SIDEBAR_KEY]: '1' })), true)
  assert.equal(initialSidebarCollapsed(memoryStorage({ [LEGACY_SIDEBAR_KEY]: 'yes' })), true)
})

test('侧边栏初始化不依赖、也不会抛错于存储访问', () => {
  const broken = { getItem() { throw new Error('denied') }, setItem() { throw new Error('denied') } }
  assert.equal(initialSidebarCollapsed(broken), true)
  assert.doesNotThrow(() => initialSidebarCollapsed(broken))
})

test('侧边栏外壳类名与按钮文案', () => {
  assert.equal(workspaceClass(true), 'workspace is-sidebar-collapsed')
  assert.equal(workspaceClass(false), 'workspace')
  assert.equal(sidebarToggleLabel(true), '展开侧边栏')
  assert.equal(sidebarToggleLabel(false), '收起侧边栏')
})
