import assert from 'node:assert/strict'
import test from 'node:test'
import { SIDEBAR_STORAGE_KEY, readSidebarCollapsed, sidebarToggleLabel, workspaceClass,
  writeSidebarCollapsed } from './src/sidebar-state.js'

function memoryStorage(initial = {}) {
  const data = { ...initial }
  return {
    getItem: key => (key in data ? data[key] : null),
    setItem: (key, value) => { data[key] = String(value) },
    data,
  }
}

test('侧边栏默认收起：没有存储记录时读成收起态', () => {
  // 用户 2026-12-06 的要求：首次访问、无 localStorage 记录时就是 68px 图标栏。
  assert.equal(readSidebarCollapsed(memoryStorage()), true)
  assert.equal(readSidebarCollapsed(null), true)
  assert.equal(readSidebarCollapsed(undefined), true)
})

test('侧边栏记忆：显式展开记 false，显式收起记 true', () => {
  assert.equal(readSidebarCollapsed(memoryStorage({ [SIDEBAR_STORAGE_KEY]: '0' })), false)
  assert.equal(readSidebarCollapsed(memoryStorage({ [SIDEBAR_STORAGE_KEY]: '1' })), true)
  // 不认识的旧值按默认收起处理，不能因为脏数据把侧栏撑开。
  assert.equal(readSidebarCollapsed(memoryStorage({ [SIDEBAR_STORAGE_KEY]: 'yes' })), true)
})

test('侧边栏记忆：写入用 1/0，隐私模式下不抛错', () => {
  const storage = memoryStorage()
  writeSidebarCollapsed(storage, false)
  assert.equal(storage.data[SIDEBAR_STORAGE_KEY], '0')
  writeSidebarCollapsed(storage, true)
  assert.equal(storage.data[SIDEBAR_STORAGE_KEY], '1')
  const broken = { getItem() { throw new Error('denied') }, setItem() { throw new Error('denied') } }
  assert.equal(readSidebarCollapsed(broken), true)
  assert.doesNotThrow(() => writeSidebarCollapsed(broken, false))
})

test('侧边栏外壳类名与按钮文案', () => {
  assert.equal(workspaceClass(true), 'workspace is-sidebar-collapsed')
  assert.equal(workspaceClass(false), 'workspace')
  assert.equal(sidebarToggleLabel(true), '展开侧边栏')
  assert.equal(sidebarToggleLabel(false), '收起侧边栏')
})
