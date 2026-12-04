import { test } from 'node:test'
import assert from 'node:assert/strict'
import { buildPages } from './pages-smoke.helper.mjs'

// SSR 渲染冒烟：页面模块必须在服务端可独立渲染，缺失 import（如 SearchField）
// 会在这一步以 ReferenceError 暴露，避免上线白屏。
const [bundle] = await buildPages(['pages-smoke.render.jsx'])
const ui = await import(bundle)

test('PriceSchemes 渲染数据行、解析失败原因与同步入口', () => {
  const html = ui.renderPriceSchemesData()
  assert.match(html, /客户价格方案/)
  assert.match(html, /禾川商贸（模拟）/)
  assert.match(html, /12345\.67/)
  assert.match(html, /不是有效的十进制数/)
  assert.match(html, /立即同步/)
  assert.match(html, /年度协议/)
})

test('PriceSchemes 空数据与错误态都渲染可读文案', () => {
  const empty = ui.renderPriceSchemesEmpty()
  assert.match(empty, /没有符合条件的价格方案/)
  assert.match(empty, /每 30 分钟自动刷新/)
  const failure = ui.renderPriceSchemesError()
  assert.match(failure, /智邦返回 HTTP 错误/)
})

test('PriceSchemes 演示模式有提示且非管理员隐藏同步按钮', () => {
  const demo = ui.renderPriceSchemesDemo()
  assert.match(demo, /演示模式没有接入智邦/)
  const staff = ui.renderPriceSchemesStaff()
  assert.doesNotMatch(staff, /立即同步/)
})

test('buildSchemeQuery 组合出预期查询串（参数回归）', () => {
  assert.equal(ui.buildSchemeQuery({ query: undefined }, 1), 'page=1&page_size=50')
  assert.equal(ui.buildSchemeQuery({ only_active: 'true' }, 2), 'only_active=true&page=2&page_size=50')
})

test('PersonnelPage 渲染角色与权限页', () => {
  assert.match(ui.renderPersonnel(), /角色与权限/)
})

test('PolicyImport 渲染导入面板', () => {
  assert.match(ui.renderPolicyImport(), /导入/)
})

test('ZhibangSettings 渲染设置页', () => {
  assert.match(ui.renderZhibangSettings(), /智邦/)
  assert.match(ui.renderZhibangSettings(), /测试连接/)
})

test('ZhibangSettings 连接测试按 Bridge 三态提示', () => {
  // 200：受鉴权的 GET /v1/session 返回 200，Bridge 可达且令牌有效。
  assert.match(ui.zhibangTestText({ reachable: true, token_valid: true, http_status: 200 }), /连接可达，Bridge 令牌有效（HTTP 200）/)
  // 401/403：Bridge 可达但令牌无效或缺失，提示核对 ZHIBANG_BRIDGE_TOKEN。
  assert.match(ui.zhibangTestText({ reachable: true, token_valid: false, http_status: 401 }), /Bridge 令牌无效或缺失，请核对 ZHIBANG_BRIDGE_TOKEN/)
  assert.match(ui.zhibangTestText({ reachable: true, token_valid: false, http_status: 403 }), /Bridge 令牌无效或缺失，请核对 ZHIBANG_BRIDGE_TOKEN/)
  // 其它状态（含 404）：连接失败或 Bridge 版本过旧，提示确认 /v1/session 端点。
  assert.match(ui.zhibangTestText({ reachable: false, token_valid: false, http_status: 502 }), /连接失败或 Bridge 版本过旧（HTTP 502）；请确认 Bridge 已包含 \/v1\/session 端点/)
  assert.match(ui.zhibangTestText({ reachable: false, token_valid: false, http_status: 404 }), /连接失败或 Bridge 版本过旧（HTTP 404）；请确认 Bridge 已包含 \/v1\/session 端点/)
  // 兼容旧后端：没有 token_valid 字段时按令牌有效处理。
  assert.match(ui.zhibangTestText({ reachable: true, http_status: 200 }), /连接可达/)
})
