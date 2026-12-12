// 构建与跨端检查读取的声明式授权器；不进入公共浏览器包。
import { MANUAL_CATALOG, MANUAL_GATES, MANUAL_VERSION, manualAudience } from './src/manual/index.js'
import { MANUAL_SHOT_GATES } from './manual-topics.mjs'
import { MANUAL_SHOT_HEIGHTS, OPTIONAL_MANUAL_SHOTS } from './manual-shots.mjs'

const own = (object, key) => Object.hasOwn(object, key)
const object = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const bad = message => { throw new Error('手册授权声明非法：' + message) }
const audience = identity => {
  const result = manualAudience(identity)
  return result === 'manager' || result === 'staff' ? 'internal' : result
}
const truthy = (identity, field) => Boolean(identity?.[field])
export function manualNavigationAllows(expression, identity) {
  if (expression?.always === true) return true
  if (expression?.allCapabilities) return expression.allCapabilities.every(field => truthy(identity, field))
  if (expression?.anyCapabilities) return expression.anyCapabilities.some(field => truthy(identity, field))
  return false
}
export function manualNavigationFromTable(table, identity) {
  return table.navigation.filter(page => manualNavigationAllows(page.visible, identity))
    .map(page => ({ key: page.key, tabs: (page.tabs ?? []).filter(tab => manualNavigationAllows(tab.visible, identity)).map(tab => tab.key) }))
}
export function manualGateFromTable(table, name, identity, seen = new Set()) {
  const gate = own(table.gates, name) && table.gates[name]
  if (!gate || seen.has(name)) return false
  const next = new Set(seen).add(name)
  if (gate.audience && audience(identity) !== gate.audience) return false
  if (gate.capabilities && Object.entries(gate.capabilities).some(([key, value]) => identity?.[key] !== value)) return false
  if (gate.roleIn && !gate.roleIn.includes(identity?.role)) return false
  if (gate.page) {
    const page = manualNavigationFromTable(table, identity).find(page => page.key === gate.page)
    if (!page || gate.tabs?.some(key => !page.tabs.includes(key))) return false
  }
  if (gate.all && !gate.all.every(key => manualGateFromTable(table, key, identity, next))) return false
  if (gate.any && !gate.any.some(key => manualGateFromTable(table, key, identity, next))) return false
  if (gate.not && gate.not.some(key => manualGateFromTable(table, key, identity, next))) return false
  return true
}

export function validateManualAuthz(table) {
  if (!object(table) || table.version !== MANUAL_VERSION || !object(table.gates) || !Array.isArray(table.navigation)
    || !Array.isArray(table.topics) || !Array.isArray(table.sharedCases) || !table.sharedCases.length) bad('版本或顶层结构')
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b)
  if (!same(Object.keys(table.gates).sort(), [...MANUAL_GATES].sort())) bad('gate 白名单漂移')
  if (!same(table.shotGates, MANUAL_SHOT_GATES) || !same(table.shotHeights, MANUAL_SHOT_HEIGHTS)
    || !same(table.optionalShots, OPTIONAL_MANUAL_SHOTS)) bad('镜头 gate 或尺寸漂移')
  if (!same(table.topics.map(topic => topic.id), MANUAL_CATALOG.map(topic => topic.id))) bad('专题白名单漂移')
  const pageIds = new Set()
  const expression = value => {
    if (!object(value) || Object.keys(value).length !== 1) bad('navigation 谓词')
    if (value.always === true) return
    const bits = value.allCapabilities ?? value.anyCapabilities
    if (!Array.isArray(bits) || !bits.length || bits.some(bit => bit !== 'staff' && !/^can_[a-z_]+$/.test(bit))) bad('navigation 能力字段')
  }
  for (const page of table.navigation) {
    if (!object(page) || typeof page.key !== 'string' || pageIds.has(page.key)) bad('navigation page')
    pageIds.add(page.key)
    expression(page.visible)
    const tabIds = new Set()
    for (const tab of page.tabs ?? []) {
      if (!object(tab) || typeof tab.key !== 'string' || tabIds.has(tab.key)) bad('navigation tab')
      tabIds.add(tab.key)
      expression(tab.visible)
    }
  }
  for (const [name, gate] of Object.entries(table.gates)) {
    if (!object(gate) || Object.keys(gate).some(key => !['audience', 'capabilities', 'roleIn', 'page', 'tabs', 'all', 'any', 'not'].includes(key))) bad(name)
    if (gate.audience !== undefined && !['internal', 'customer'].includes(gate.audience)) bad(name + ' audience')
    if (gate.capabilities && (!object(gate.capabilities) || Object.entries(gate.capabilities).some(([key, value]) => !/^can_[a-z_]+$/.test(key) || typeof value !== 'boolean'))) bad(name + ' capabilities')
    if (gate.page && !pageIds.has(gate.page)) bad(name + ' page')
    if (gate.tabs && (!gate.page || !Array.isArray(gate.tabs) || gate.tabs.some(key => !table.navigation.find(page => page.key === gate.page)?.tabs?.some(tab => tab.key === key)))) bad(name + ' tabs')
    for (const operator of ['all', 'any', 'not']) {
      if (gate[operator] !== undefined && (!Array.isArray(gate[operator]) || !gate[operator].length || gate[operator].some(key => !own(table.gates, key)))) bad(name + ' ' + operator)
    }
  }
  function visit(name, trail = new Set()) {
    if (trail.has(name)) bad('循环 gate ' + name)
    const next = new Set(trail).add(name)
    for (const key of ['all', 'any', 'not']) for (const child of table.gates[name][key] ?? []) visit(child, next)
  }
  for (const name of Object.keys(table.gates)) visit(name)
  for (const entry of MANUAL_CATALOG) {
    const declared = table.topics.find(topic => topic.id === entry.id)
    for (const key of ['page', 'gate', 'tabs']) if (!same(entry[key], declared[key])) bad(entry.id + ' ' + key)
  }
  return table
}
