import { test, after } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, writeFileSync, existsSync } from 'node:fs'
import { createHash } from 'node:crypto'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { fileURLToPath } from 'node:url'
import { inflateSync } from 'node:zlib'
import { build } from 'esbuild'
import { APP_VERSION } from './src/version.js'
import { canSeeNavItem, helpPage, navigationPages, pageTabs, pageTitle, resolvePage, resolveTab,
  visibleNavigationItems } from './src/navigation.js'
import { buildPages, stop } from './pages-smoke.helper.mjs'
import { loadManualTopics, assertManualText } from './manual-topics.mjs'
import { loadManualAssets } from './manual-assets.mjs'
import { manualShotStems } from './manual-shots.mjs'
import { manualIdentityKey, manualGateAllows } from './src/manual/index.js'
import { manualCatalogFixture } from './manual-contract.helper.mjs'
import { validateManualCatalog } from './src/manual/client.js'
import { withMissingBrowserApis } from './browser-capabilities.helper.mjs'
import { attachDialogBackdropFallback } from './src/dialog-backdrop.js'
import { columns, exampleCsv, examplePreview } from './policy-import.fixture.mjs'
import {
  COMBINED_POLICY_COLUMNS, canConfirmPolicyPreview, closePolicyBatch, combinedPolicyKind, confirmPolicyImport,
  isValidCombinedPolicyHeader, policyBatchId, policyBatchStorage, previewPolicyImport, queryPolicyBatch,
  readCombinedPolicyTemplate, readPolicyCsv,
} from './src/policy-import-batch.js'
import { POLICY_ACCESS } from './src/session-refresh.js'
import { automaticDateAfterSync, isValidOrderDate, orderDateSubmitState } from './src/order-date.js'

// SSR 渲染冒烟：页面模块必须在服务端可独立渲染，缺失 import（如 SearchField）
// 会在这一步以 ReferenceError 暴露，避免上线白屏。
const staffIdentity = { staff: true, can_open_order: true, can_manage_rules: true,
  can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true }
const customerIdentity = { staff: false, can_open_order: true }
const customerRole = { role: 'customer', staff: false, can_open_order: true }
const [bundle] = await buildPages(['pages-smoke.render.jsx'])
const ui = await import(bundle)
after(stop)

test('expanded product grouping includes header, unit rows and detail ending without changing folded row density', () => {
  const source = readFileSync(new URL('./src/customer-policies.jsx', import.meta.url), 'utf8')
  assert.match(source, /<tbody role="rowgroup" className=\{'policy-product-group' \+ \(isOpen \? ' policy-product-group-expanded' : ''\)\}/)
  const css = readFileSync(new URL('./src/ui.css', import.meta.url), 'utf8')
  assert.match(css, /\.policy-grid \.policy-product-group-expanded > tr > td \{ background: #eaf2fc; \}/)
  assert.match(css, /box-shadow: inset 3px 0 #50759c, inset 0 -2px #50759c/)
  assert.match(css, /\.policy-product-group-expanded > tr:not\(:focus\):not\(:focus-within\) \{ background: transparent; \}/)
  assert.match(css, /\.policy-product-group-expanded \+ \.policy-product-group/)
  assert.doesNotMatch(css, /:has\(/)
  assert.match(ui.renderPolicyGridRow({ expanded: true }), /aria-label="收起 /)
  assert.match(ui.renderPolicyGridRow(), /aria-label="展开 /)
})

test('import read lock replaces inert list retry with page-top recovery guidance', () => {
  const locked = ui.renderRuleReadError(true)
  assert.match(locked, /请使用页顶的「重试读取规则」恢复读取后再编辑/)
  assert.doesNotMatch(locked, /<button/)
  assert.match(ui.renderRuleReadError(), /<button[^>]*>重试<\/button>/)
})

test('advanced settings preserve inherited defaults without Object.hasOwn', async () => {
  const native = ui.renderZhibangSettings()
  assert.match(native, /value="inherit" selected="">使用默认或启动配置/)
  await withMissingBrowserApis('Object.hasOwn', () => assert.equal(ui.renderZhibangSettings(), native))
})

test('general rule controls have a native fieldset fallback on browsers without inert', () => {
  assert.doesNotMatch(ui.renderCustomerPoliciesTab('general'), /<fieldset class="rg-tier-fieldset"/)
  globalThis.HTMLElement = class {}
  try {
    const html = ui.renderCustomerPoliciesTab('general')
    assert.match(html, /<fieldset class="rg-tier-fieldset">/)
    assert.match(html, /客户类别返利/)
  } finally {
    delete globalThis.HTMLElement
  }
})

test('backdrop fallback honors the native dialog, drag, cancellation, busy lock and cleanup', () => {
  let closeCount = 0, locked = false
  const dialog = Object.assign(new EventTarget(), {
    getBoundingClientRect: () => ({ left: 10, right: 30, top: 10, bottom: 30 }),
    close: () => { closeCount++ },
  })
  const pointer = (type, point = 0) => dialog.dispatchEvent(Object.assign(new Event(type), { clientX: point, clientY: point }))
  dialog.closedBy = 'any'
  const native = attachDialogBackdropFallback(dialog)
  pointer('pointerdown'); pointer('pointerup')
  assert.equal(closeCount, 0)
  native()
  delete dialog.closedBy

  const dispose = attachDialogBackdropFallback(dialog, () => !locked)
  pointer('pointerdown', 20); pointer('pointerup')
  pointer('pointerdown'); pointer('pointerup', 20); pointer('pointerup')
  pointer('pointerdown'); pointer('pointercancel'); pointer('pointerup')
  locked = true
  pointer('pointerdown'); pointer('pointerup')
  assert.equal(closeCount, 0)
  locked = false
  pointer('pointerdown'); pointer('pointerup')
  assert.equal(closeCount, 1)
  dispose()
  pointer('pointerdown'); pointer('pointerup')
  assert.equal(closeCount, 1)
})

// The existing CI entry point must run the new real controller/reducer timing suites as well.
test('PR63 convergence: real deferred controller/reducer suites', async () => {
  const webDir = fileURLToPath(new URL('.', import.meta.url))
  await promisify(execFile)(process.execPath, ['--test', 'session-refresh.test.mjs'], { cwd: webDir, maxBuffer: 1024 * 1024 })
  await promisify(execFile)(process.execPath, ['--test', 'policy-editor-state.test.mjs'], { cwd: webDir, maxBuffer: 1024 * 1024 })
  await promisify(execFile)(process.execPath, ['--test', 'customer-policy-grid.test.mjs'], { cwd: webDir, maxBuffer: 1024 * 1024 })
  await promisify(execFile)(process.execPath, ['--test', 'customer-policy-details.test.mjs'], { cwd: webDir, maxBuffer: 1024 * 1024 })
  await promisify(execFile)(process.execPath, ['--test', 'manual.test.mjs', 'manual-client.test.mjs'], { cwd: webDir, maxBuffer: 1024 * 1024 })
})

test('P1-A customer SSR hides staff selectors/retries while keeping historical types read-only', () => {
  const html = ui.renderWorkspaceFor(customerRole, 'new')
  assert.doesNotMatch(html, /物流公司|正在读取物流|business-type-notice|line-business-type-select/)
  assert.doesNotMatch(ui.renderCustomerLineDialog(), /业务类型<select|赠送.*option/)
})

test('P1-1 overlapping new rebate placeholder keeps kind editable while persisted rows stay locked', () => {
  const html = ui.renderRebateLinesOverlappingPlaceholder()
  assert.match(html, /id="rebate-type-0" disabled=""/)
  assert.match(html, /id="rebate-type-1" disabled=""/)
  assert.match(html, /id="rebate-type-2"><option/)
  const tiers = html.split('class="rg-tier"')
  assert.match(tiers[3], /<option value="1" selected="">正常返利/)
  assert.doesNotMatch(tiers[3], /<select[^>]*disabled=""/)
  assert.match(tiers[3], /移除这行/)
  assert.doesNotMatch(html, /全部单位|购买单位|销售单位<\/label>/)
})

test('P2-1 page preview latch freezes all unified rule inputs, not only the import dialog', () => {
  const html = ui.renderPreviewLockedProductPolicyEditor()
  assert.match(html, /id="rebate-value-0"[^>]*disabled=""/)
  assert.match(html, /id="policy-freight-product"[^>]*disabled=""/)
  const row = ui.renderPolicyGridRow({ busy: true })
  assert.match(row, /aria-label="红糖馒头 正常返利（%）"[^>]*disabled=""/)
  assert.match(row, /aria-label="红糖馒头 搭赠购买数量"[^>]*disabled=""/)
  assert.match(row, /aria-label="红糖馒头 件 每主单位运费（元）"[^>]*disabled=""/)
  assert.match(row, /aria-label="红糖馒头 备注"[^>]*disabled=""/)
})

test('P1-3 parent import refresh signals auxiliary/general lists without advancing unified editor generation', () => {
  const source = readFileSync(new URL('./src/customer-policies.jsx', import.meta.url), 'utf8')
  assert.match(source, /refreshImportedPolicies\(guard, \(\) => setRefreshKey\(value => value \+ 1\)\)/)
  assert.match(source, /initialTarget=\{target\} editorRefreshKey=\{editorRefreshKey\}/)
  assert.match(source, /guard=\{guard\} refreshKey=\{editorRefreshKey\}/)
  assert.match(source, /GeneralPolicyPanel[^>]*refreshKey=\{refreshKey\}/)
})

test('P1-E unknown/error freight never enables input; P2-B disabled/expired fallback copy', () => {
  for (const html of [ui.renderFreightPolicyUnknown(), ui.renderFreightPolicyError()]) {
    assert.match(html, /id="policy-freight-product"[^>]*disabled=""/)
  }
  assert.match(ui.renderFreightPolicyError(), /精确运费读取失败/)
  const source = ui.renderPolicySourceSummary()
  assert.match(source, /生效中的显式 0 会阻断下层同种类返利；停用、未生效或过期后继续向下回退/)
  assert.doesNotMatch(source, /显式 0 或停用规则会阻断/)
})

test('protected mask uses inert and keeps the editor subtree mounted', () => {
  const html = ui.renderWorkspaceDenial({ staff: true, username: 'admin', can_manage_rules: true })
  assert.match(html, /sensitive-mask/)
  assert.match(html, /inert="" aria-hidden="true"/)
  assert.match(html, /按客户配置/)
})

test('订单行内快照显示优惠后金额、零价赠品和缺失历史值', () => {
  const html = ui.renderOrderSnapshotLines({ lines: [
    { name: '模拟商品', code: 'MOCK', quantity: 10, unit: '箱', price_cents: 1234, discount_cents: 340,
      business_type: '促销' },
    { name: '模拟赠品', gift: true, quantity: 1, unit: '袋', price_cents: 0, discount_cents: 0 },
    { name: '历史商品', quantity: 2 },
  ] })
  assert.match(html, /¥120\.00/)
  assert.match(html, /¥12\.34/)
  assert.match(html, /赠品/)
  assert.match(html, /¥0\.00/)
  assert.match(html, /—/)
  assert.match(html, /<th scope="col">业务类型<\/th>/)
  assert.match(html, /<td>促销<\/td>/)
  // 旧快照没有业务类型时按搭赠/正常补默认，不显示空白。
  assert.match(html, /<td>赠送<\/td>/)
  assert.match(html, /<td>正常<\/td>/)
  assert.match(html, /aria-label="订单快照商品明细" tabindex="0"/)
  assert.match(ui.renderOrderSnapshotLines({}), /暂无历史商品快照/)
})

test('新旧快照均保留原销售单位数量，忽略已保存的常用换算', () => {
  const product = { product_id: 1, name: '模拟商品', quantity: 2, unit: '件', base_unit_name: '包' }
  const snapshot = { lines: [
    { ...product, base_quantity: '40' },
    { ...product, business_type: '促销', unit: '包', base_quantity: '2' },
    { ...product, gift: true, rule_source: 'manual', quantity: 1, base_quantity: '20' },
    { ...product, gift: true, product_id: 2, line_origin: 'rule_gift', base_quantity: '24' },
    { ...product, product_id: 3, base_quantity: '2.123456789123000001', base_unit_name: '箱' },
    { ...product, base_quantity: '40', base_unit_name: undefined, unit_name: '件' },
    { ...product, base_quantity: undefined },
    { name: '历史商品', quantity: 1, unit: '袋' },
  ] }
  const html = ui.renderOrderSnapshotLines(snapshot)
  assert.match(html, /数量 \/ 销售单位<\/th><th[^>]*>成交单价/)
  const rows = [...html.replaceAll('<!-- -->', '').matchAll(/<tr>(<td>.*?)<\/tr>/g)]
  assert.deepEqual(rows.map(row => row[1].split('</td>')[3]),
    ['2 件', '2 包', '1 件', '2 件', '2 件', '2 件', '2 件', '1 袋'].map(text => `<td>${text}`))
  assert.doesNotMatch(html, /常用换算|40 包|2\.123456789123000001/)
  assert.doesNotMatch(ui.renderOrderSnapshotLines(snapshot, false), /常用换算|40 包/)
  assert.match(ui.renderOrderSnapshotLines({}), /colSpan="7"/i)
  assert.match(ui.renderOrderSnapshotLines({}, false), /colSpan="7"/i)
})

test('合同预览使用后端发送值，旧单缺值不回退销售价量或补算', () => {
  const line = { product: '商品', business_type: '正常', quantity: 10, price_cents: 100,
    amount_cents: 1000, freight_cents: 90, rebate_cents: 20, fields: [
      { field: 'sysIcusIInheritIdIidI4637', label: '常用单位数量', value: '999', status: '已提交·待补写' },
      { field: 'sysIcusIInheritIdIidI4102', label: '业务类型', status: '已提交·待补写' },
    ],
    contract_unit_name: '件', contract_quantity: '0.50', contract_price_cents: 2000, contract_amount_cents: 1000 }
  const html = ui.renderContractPreviewTable([line, { ...line, gift: true, gift_origin: 'manual',
    contract_price_cents: 0, contract_amount_cents: 0 }])
  assert.match(html, /上报单位/)
  assert.match(html, /0\.50/)
  assert.match(html, /¥20\.00/)
  assert.match(html, /¥0\.90/)
  assert.match(html, /手工赠送/)
  assert.match(html, /¥0\.00/)
  assert.doesNotMatch(html, /4637|常用单位数量|999/)
  assert.match(html, /sysIcusIInheritIdIidI4102/)
  const missing = ui.renderContractPreviewTable([{ ...line, contract_unit_name: null,
    contract_quantity: null, contract_price_cents: null, contract_amount_cents: null,
    conversion_error: '缺少历史上报依据' }])
  assert.match(missing, /缺少历史上报依据/)
  assert.doesNotMatch(missing, /¥1\.00|¥10\.00|0\.50/)
  const chips = ui.renderContractDetailChips({ configured: false, mapped: [],
    contract_unit_name: '件', contract_quantity: '0.50', contract_price_cents: 2000,
    contract_amount_cents: 1000, base_quantity: '999', conversion_error: '缺少历史上报依据' })
  assert.match(chips, /0\.50/)
  assert.match(chips, /缺少历史上报依据/)
  assert.doesNotMatch(chips, /999|常用单位数量/)
})

test('档案请求超时使用可读文案，其它错误保留后端说明', () => {
  const aborted = Object.assign(new Error('The operation was aborted'), { name: 'AbortError' })
  assert.equal(ui.resourceErrorMessage(aborted, 30000), '加载超时（30 秒），请重试')
  assert.equal(ui.resourceErrorMessage(aborted), '请求已取消')
  assert.equal(ui.resourceErrorMessage(new Error('智邦档案加载超时（60 秒），请稍后重试'), 30000),
    '智邦档案加载超时（60 秒），请稍后重试')
})

test('开单说明使用可命名原生弹窗，手工调整收起说明后仍保留审批原因', () => {
  const help = ui.renderOrderEntryHelp()
  assert.match(help, /<dialog/)
  assert.match(help, /aria-modal="true"/)
  assert.match(help, /aria-labelledby=/)
  assert.match(help, /开单说明/)
  assert.match(help, /知道了/)
  assert.match(help, /不含运费参考/)
  assert.match(help, /按智邦客户资料自动带出/)
  assert.match(help, /资料为空或读取失败时保持空值/)
  assert.match(help, /实际开单人仍按当前登录账号记录/)
  const compact = ui.renderCompactManualSummary()
  assert.match(compact, /审批原因/)
  assert.match(compact, /演示调整/)
  assert.doesNotMatch(compact, /要改价请移除该行后重新添加/)
})

test('选客销售人员取当前客户资料，切换与历史恢复不回退到操作员或旧客户', () => {
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  assert.match(source, /salesperson: ''/)
  assert.ok(source.includes("setHeader(previous => ({ ...previous, salesperson: selected?.salesperson ?? '' }))"))
  assert.ok(source.includes("const customerSalesperson = currentCustomer?.salesperson ?? ''"))
  assert.ok(source.includes('previous.salesperson === customerSalesperson ? previous : { ...previous, salesperson: customerSalesperson }'))
  assert.doesNotMatch(source, /salesperson: priorHeader.salesperson ?? username/)
  assert.doesNotMatch(source, /header.Salespersons*=s*user.Username/)
})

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

test('返利与搭赠导入按所选类型显示模板、示例和覆盖范围', () => {
  const rebate = ui.renderPolicyImport('rebate-rules')
  assert.match(rebate, /下载返利规则模板/)
  assert.match(rebate, /<h4>客户类别<\/h4>.*<h4>客户全部商品<\/h4>.*<h4>客户指定商品<\/h4>/)
  assert.match(rebate, /定额统一按商品主单位精确换算/)
  assert.match(rebate, /相同范围.*现有规则会被覆盖/)
  assert.doesNotMatch(rebate, /全部单位|销售单位|赠品单位/)
  assert.doesNotMatch(rebate, /下载搭赠规则模板|确认写入返利规则/)
  const gift = ui.renderPolicyImport('gift-rules')
  assert.match(gift, /下载搭赠规则模板/)
  assert.match(gift, /<h4>所有客户<\/h4>.*模拟满 10 赠 2.*<h4>指定客户<\/h4>.*不自动搭赠/)
  assert.match(gift, /整组档位会被替换.*已有拆分搭赠/)
  assert.doesNotMatch(gift, /下载返利规则模板|确认写入搭赠规则/)
  for (const kind of ['rebate-rules', 'gift-rules']) {
    const html = ui.renderPolicyImport(kind)
    assert.match(html, /选择 CSV 文件.*尚未选择文件/)
    assert.match(html, /预检只读取数据.*任何错误都会阻止整批确认/)
    assert.match(html, /type="button" disabled="">预检文件/)
    assert.match(ui.renderPolicyImport(kind, { disabled: true }), /disabled="">批量导入/)
  }
  for (const kind of ['category', 'product', 'rebate']) {
    assert.match(ui.renderPolicyImport(kind), /下载.+模板.*提交将校验并写入规则/)
  }
})

test('优惠与规则四个页签共用一个导入入口、模板和确认流程，非管理员不可见', () => {
  for (const tab of ['overview', 'customer', 'general', 'freight']) {
    const html = ui.renderCustomerPoliciesTab(tab)
    assert.equal([...html.matchAll(/<button[^>]*>批量导入<\/button>/g)].length, 1)
    assert.equal([...html.matchAll(/<button[^>]*>下载 CSV 模板<\/button>/g)].length, 1)
    assert.equal([...html.matchAll(/<button[^>]*>下载 Excel 模板<\/button>/g)].length, 1)
    assert.match(html, /选择 Excel 或 CSV 文件.*下载 Excel 模板.*下载 CSV 模板.*粘贴 CSV 内容.*允许覆盖表中涉及的现有规则/)
    assert.match(html, /accept="\.xlsx,\.csv,/)
    assert.match(html, /只读取「导入表」.*其他工作表不导入.*Excel 文件最大 2 MB，转换后 CSV 最大 512 KB/)
    assert.match(html, /预检只读，任一错误都会阻止整批确认/)
    assert.doesNotMatch(html, /id="policy-import-kind"|选择类型|批量导入返利规则|批量导入搭赠规则|打开运费批量导入/)
  }
  assert.doesNotMatch(ui.renderCustomerPoliciesTab('customer', false), /批量导入|下载 CSV 模板/)
})

test('Excel 预检保留导入表物理行号、列名和文件级问题', () => {
  const preview = examplePreview({ invalid: true })
  preview.issues.push({ line: 8, field: '销售单位', message: '单位不存在' })
  const html = ui.renderCombinedPolicyReview(preview, false, true).replaceAll('<!-- -->', '')
  assert.match(html, /行号按 Excel「导入表」计算.*第 1 行表头与空行.*列名定位/)
  assert.match(html, /第 8 行.*销售单位列.*单位不存在/)
  assert.match(html, /行号对应 Excel「导入表」.*第 1 行表头和空行/)
  assert.match(html, /<th[^>]*>5<\/th>.*客户名称.*匹配多个档案/)
  assert.doesNotMatch(html, /按 CSV 原文件计算|行号包含 CSV 表头/)
})

test('同组 Excel 第 2、3 行详情与 CSV 对照使用各自来源，未知批次使用原文件行号', () => {
  for (const excel of [true, false]) {
    const rows = ui.combinedReviewRows(examplePreview(), excel)
    for (const line of [2, 3]) {
      const notes = rows.find(row => row.line === line).details.map(detail => detail.note).join(' ')
      assert.match(notes, excel ? /涉及 Excel「导入表」 第 2、3 行/ : /涉及 CSV 第 2、3 行/)
      if (excel) assert.doesNotMatch(notes, /CSV/)
    }
  }
  const issues = [{ line: 3, field: '销售单位', message: '预检已失效，请重新预检' }]
  for (const [excel, expected] of [[true, /行号按 Excel「导入表」计算/], [false, /行号按 CSV 原文件计算/], [null, /行号按原文件计算/]]) {
    const html = ui.renderPolicyImportIssues(issues, excel).replaceAll('<!-- -->', '')
    assert.match(html, expected)
    assert.match(html, /第 3 行.*销售单位.*预检已失效/)
    if (excel !== false) assert.doesNotMatch(html, /CSV/)
  }
})

test('统一预检显示实际 CSV 行号、各销售单位、有效零、共用变更计数和行列错误', () => {
  const html = ui.renderCombinedPolicyReview(examplePreview({ invalid: true, overwrite: false })).replaceAll('<!-- -->', '')
  assert.match(html, /<th scope="col">行号<\/th><th scope="col">客户<\/th><th scope="col">销售商品<\/th><th scope="col">返利<\/th><th scope="col">搭赠<\/th><th scope="col">每主单位运费<\/th><th scope="col">状态<\/th>/)
  assert.match(html, /整批不可确认/)
  assert.match(html, /共核对 4 个规则坐标.*搭赠按组、运费按客户与商品计数/)
  assert.match(html, /<th[^>]*>2<\/th>.*模拟禾川（DEMO-C01）.*¥1\.25 \/ 件.*买 10 件 送 1 件.*¥1\.80.*搭赠买入量.*允许覆盖/)
  assert.match(html, /<th[^>]*>3<\/th>.*2\.5%.*买 15 件 送 2 件.*¥1\.80/)
  assert.match(html, /<th[^>]*>5<\/th>.*模拟云岭.*客户名称.*匹配多个档案/)
  assert.doesNotMatch(html, /保留原拆分档位|现有值/)
  const good = ui.renderCombinedPolicyReview(examplePreview(), true).replaceAll('<!-- -->', '')
  assert.match(good, /覆盖选项已变更，请重新预检/)
  assert.match(good, /<th[^>]*>5<\/th>.*模拟云岭（DEMO-C02）.*<td>—<\/td><td>—<\/td><td><small[^>]*>件<\/small>¥0\.00<\/td>/)
  const units = examplePreview()
  const gift = units.impacts.find(impact => impact.kind === 'gift')
  gift.new_tiers = gift.new_tiers.map(tier => ({ ...tier,
    gift_product: { ...tier.gift_product, main_unit_name: '盒' } }))
  assert.match(ui.renderCombinedPolicyReview(units), /买 10 件 送 1 盒/)
  assert.doesNotMatch(ui.renderCombinedPolicyReview(units), /销售单位|全部单位/)
})

test('同一行显示各类规则的实际适用范围，并点明赠品从异品换成同品', () => {
  const preview = examplePreview()
  const [row] = preview.rows
  const oldGift = { id: 5, code: 'DEMO-G05', name: '模拟杂粮发糕', main_unit_name: '盒' }
  const previous = { ...preview.impacts[2].new_tiers[1], gift_product_id: oldGift.id,
    gift_product: oldGift }
  const [rebate, , gift, freight] = preview.impacts
  preview.rows = [row]
  preview.impacts = [
    { ...rebate, scope: 'customer_all', product_id: null, action: 'overwrite',
      old_state: { ...rebate.new_state, per_unit_cents: null, rate_bps: 200 },
      new_state: { ...rebate.new_state, per_unit_cents: null, rate_bps: 0 } },
    { ...gift, scope: 'all', customer_id: null, lines: [row.line],
      old_tiers: [previous], new_tiers: [{ ...previous, gift_product_id: row.product.id,
        gift_product: row.product }] },
    { ...freight, lines: [row.line] },
  ]
  const html = ui.renderCombinedPolicyReview(preview).replaceAll('<!-- -->', '')
  const mainRow = html.match(/<tbody><tr>(.*?)<\/tr>/s)[1]
  assert.match(mainRow, /客户全部商品 · 正常返利<\/small>2% → 0%/)
  assert.match(mainRow, /所有客户<\/small>.*原赠品：模拟杂粮发糕（DEMO-G05） · 盒.*新赠品：模拟荞麦点心（DEMO-P01） · 件.*异品将替换为同品/)
  assert.match(mainRow, /<small class="policy-import-scope muted">件<\/small>¥1\.80/)
  assert.match(ui.renderPolicyImport(combinedPolicyKind), /整类留空时保留原值。填写搭赠档位且未指定赠品商品时使用销售商品/)
})

test('多单位多档预检详情每个旧新档位只拼接一次拆分摘要', () => {
  const preview = examplePreview()
  const gift = preview.impacts.find(impact => impact.kind === 'gift')
  const split = [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }]
  gift.old_tiers = gift.old_tiers.map(tier => ({ ...tier, split }))
  gift.new_tiers = gift.new_tiers.map(tier => ({ ...tier, split }))
  const html = ui.renderCombinedPolicyReview(preview).replaceAll('<!-- -->', '')
  assert.equal((html.match(/拆分 1×赠送、1×促销/g) ?? []).length, 2)
})

test('政策预检集中展示文件与行级错误、部分统计、匹配档案和整组替换旧档位', () => {
  const preview = {
    count: 3, created: 1, overwritten: 1, unchanged: 1, preview_token: null, row_count: 3,
    issues: [{ line: null, field: null, message: '模板列不符' },
      { line: 8, field: '赠品商品编号', message: '请核对档案编号' }],
    rows: [{ line: 3, fields: { '自动搭赠安排': '按本页档位赠送' }, customer: { id: 1, name: '模拟客户', code: 'C01' },
      product: { id: 2, name: '模拟商品', code: 'P01' }, gift_product: { id: 3, name: '模拟赠品', code: 'P02' } }],
    impacts: [{ scope: 'customer', action: 'overwrite', lines: [3], customer_id: 1, product_id: 2, replaces_entire_group: true,
      old_tiers: [{ label: '旧档', buy_quantity: 5, gift_product_id: 9, gift_quantity: 1, repeat: false }],
      new_tiers: [{ label: '新档', buy_quantity: 10, gift_product_id: 3, gift_quantity: 2, repeat: true, max_uses: 3 }] }],
  }
  const html = ui.renderPolicyImportReview(preview, '组').replaceAll('<!-- -->', '')
  assert.match(html, /整批禁止确认.*仅供核对/)
  assert.match(html, /整个文件.*模板列不符.*第 8 行.*赠品商品编号.*请核对档案编号/)
  assert.match(html, /合计.*3.*组.*新增.*覆盖.*未变/)
  assert.match(html, /模拟客户.*C01.*模拟商品.*P01/)
  assert.match(html, /文件中缺少的旧档位也会移除.*现有档位.*旧档.*档案未找到（ID 9）.*文件档位.*新档.*模拟赠品/)
  assert.equal(canConfirmPolicyPreview({ ...preview, preview_token: 'mock-token' }), false)
  assert.equal(canConfirmPolicyPreview({ ...preview, issues: [] }), false)
  assert.equal(canConfirmPolicyPreview({ ...preview, issues: [], preview_token: 'mock-token' }), true)
})

test('搭赠旧档位优先使用服务端匹配，可按同 ID 找到销售商品或明确显示档案缺失', () => {
  const sales = { id: 1, code: 'P01', name: '仅在销售列' }
  const after = { id: 2, code: 'P02', name: '文件赠品' }
  const catalogOnly = { id: 3, code: 'P03', name: '仅在档案中' }
  const tier = (label, gift_product_id, gift_product = null) =>
    ({ label, gift_product_id, gift_product, buy_quantity: 10, gift_quantity: 1 })
  const preview = {
    preview_token: 'mock-token', issues: [], row_count: 1, count: 1, created: 0, overwritten: 1, unchanged: 0,
    rows: [{ line: 2, fields: {}, product: sales, gift_product: after }],
    impacts: [{ scope: 'all', lines: [2], action: 'overwrite', replaces_entire_group: true,
      old_tiers: [tier('旧档甲', 1), tier('旧档乙', 3, catalogOnly), tier('旧档丙', 9, after)],
      new_tiers: [tier('新档', 2, { ...after, name: '优先使用档位匹配' })] }],
  }
  const html = ui.renderPolicyImportReview(preview, '组').replaceAll('<!-- -->', '')
  assert.match(html, /现有档位.*旧档甲.*赠 仅在销售列.*P01.*旧档乙.*赠 仅在档案中.*P03.*旧档丙.*赠 档案未找到（ID 9）/)
  assert.match(html, /文件档位.*新档.*赠 优先使用档位匹配.*P02/)
})

test('返利与搭赠影响项对照单独停用、延期和新增规则的启停及不限日期', () => {
  const enabled = { enabled: true, starts_on: null, ends_on: null }
  const cases = [
    { old: enabled, next: { ...enabled, enabled: false }, expected:
      /现有规则.*启停状态.*启用.*生效日.*不限.*截止日.*不限.*文件规则.*启停状态.*停用.*生效日.*不限.*截止日.*不限/ },
    { old: { ...enabled, starts_on: '2027-01-01' }, next: { ...enabled, starts_on: '2028-01-01' }, expected:
      /现有规则.*启停状态.*启用.*生效日.*2027-01-01.*截止日.*不限.*文件规则.*启停状态.*启用.*生效日.*2028-01-01.*截止日.*不限/ },
    { old: null, next: enabled, expected:
      /现有规则.*无现有规则.*文件规则.*启停状态.*启用.*生效日.*不限.*截止日.*不限/ },
  ]
  for (const [scope, unit] of [['customer_product', '行'], ['customer', '组']]) {
    for (const { old, next, expected } of cases) {
      const preview = {
        preview_token: 'mock-token', issues: [], row_count: 1, count: 1,
        created: Number(!old), overwritten: Number(!!old), unchanged: 0, rows: [],
        impacts: [{ scope, lines: [2], action: old ? 'overwrite' : 'create', old_state: old, new_state: next,
          old_tiers: [], new_tiers: [] }],
      }
      assert.match(ui.renderPolicyImportReview(preview, unit), expected)
    }
  }
})

test('模拟政策接口使用原始 CSV、按账号和类型保存批次号，并区分无回执和预检冲突', async () => {
  const account = '甲管理员'
  const kind = 'gift-rules'
  const storage = new Map()
  const tabStorage = {
    getItem: key => storage.get(key) ?? null,
    setItem: (key, value) => storage.set(key, value),
    removeItem: key => storage.delete(key),
  }
  const crypto = { getRandomValues: bytes => bytes.fill(0xff) }
  const id = policyBatchId(crypto)
  assert.equal(id, 'ffffffff-ffff-4fff-bfff-ffffffffffff')
  const batch = policyBatchStorage(account, kind, tabStorage)
  const csv = '\uFEFF适用范围,买入门槛\r\n"指定客户",10\r\n'
  assert.equal(await readPolicyCsv(new Blob([csv])), csv)
  await assert.rejects(readPolicyCsv(new Blob([Uint8Array.of(0xc3, 0x28)])), /CSV UTF-8/)
  const preview = { actor: account, kind, count: 1, created: 0, overwritten: 0, unchanged: 1, row_count: 1,
    issues: [], preview_token: 'mock-token', rows: [], impacts: [] }
  const receipt = { count: 1, created: 0, overwritten: 0, unchanged: 1, batch_id: id,
    actor: account, kind, status: 'succeeded', code: 'committed', message: '完成', issues: [] }
  const payload = { csv, preview_token: 'mock-token', batch_id: id }
  let outcome = 'preview'
  const pending = { code: 'batch_pending', actor: account, kind, batch_id: id, error: '尚无终态' }
  const api = async (path, body, method, access) => {
    assert.deepEqual(access, { ...POLICY_ACCESS, cache: 'no-store',
      headers: { 'X-Policy-Expected-Account': Buffer.from(account).toString('base64url') } })
    if (outcome === 'preview') {
      assert.deepEqual([path, body, method], ['/admin/policy-import/gift-rules/preview', { csv }, 'POST'])
      return preview
    }
    assert.deepEqual([...storage.values()], [id])
    if (method === 'GET') {
      assert.equal(path, '/admin/policy-import/gift-rules/batches/' + id)
      assert.equal(body, undefined)
      if (outcome === 'missing') throw Object.assign(new Error('missing'), { status: 404, body: pending })
      return receipt
    }
    assert.deepEqual([path, body, method], ['/admin/policy-import/gift-rules/confirm', payload, 'POST'])
    if (outcome === 'interrupted') throw new TypeError('request interrupted')
    if (outcome === 'stale') throw Object.assign(new Error('规则已变化'), { status: 409, body: {
      ...receipt, status: 'rejected', code: 'preview_stale', count: 0, unchanged: 0, issues: [
        { line: 3, field: '销售商品编号', message: '规则版本已变化' },
      ],
    } })
    return receipt
  }
  assert.deepEqual(await previewPolicyImport(api, account, kind, csv), preview)
  await assert.rejects(previewPolicyImport(async () => assert.fail('no request'), '', kind, csv), /登录原账号/)
  for (const value of [{ ...preview, actor: undefined }, { ...preview, actor: '甲管理员 ' }, { ...preview, kind: 'rebate-rules' }]) {
    await assert.rejects(previewPolicyImport(async () => value, account, kind, csv), /无法核对本账号/)
  }
  assert.equal(batch.read(), null)
  batch.save(id)
  assert.equal(policyBatchStorage('other-admin', 'gift-rules', tabStorage).read(), null)
  assert.equal(policyBatchStorage(account, 'rebate-rules', tabStorage).read(), null)
  assert.throws(() => batch.save('11111111-1111-4111-8111-111111111111'), /已有/)
  outcome = 'interrupted'
  await assert.rejects(confirmPolicyImport(api, account, kind, payload), /interrupted/)
  outcome = 'missing'
  assert.equal(await queryPolicyBatch(api, account, kind, id), null)
  for (const body of [null, {}, { ...pending, actor: 'other' }, { ...pending, kind: 'rebate-rules' },
    { ...pending, batch_id: 'other' }, { ...pending, error: undefined }]) {
    await assert.rejects(queryPolicyBatch(async () => { throw Object.assign(new Error('404'), { status: 404, body }) },
      account, kind, id), /无法核对本账号/)
  }
  outcome = 'stale'
  const rejected = await confirmPolicyImport(api, account, kind, payload)
  assert.equal(rejected.code, 'preview_stale')
  assert.equal(rejected.issues[0].line, 3)
  outcome = 'finished'
  assert.deepEqual(await confirmPolicyImport(api, account, kind, payload), receipt)
  assert.deepEqual(await queryPolicyBatch(api, account, kind, id), receipt)
  await assert.rejects(queryPolicyBatch(async () => ({ ...receipt, kind: 'rebate-rules' }), account, kind, id), /终态回执/)
  assert.equal(batch.clear('unrelated'), false)
  assert.equal(batch.read(), id)
  assert.equal(batch.clear(id), true)
  assert.equal(batch.read(), null)
})

test('结束导入批次仅接受同类型同号终态，支持封存及竞态中的原回执', async () => {
  const account = 'AdMin'
  const id = 'ffffffff-ffff-4fff-bfff-ffffffffffff'
  const kind = 'rebate-rules'
  const closed = { batch_id: id, actor: account, kind, status: 'rejected', code: 'batch_closed',
    count: 0, created: 0, overwritten: 0, unchanged: 0, issues: [] }
  const committed = { ...closed, status: 'succeeded', code: 'committed', count: 1, created: 1 }
  const stale = { ...closed, code: 'preview_stale', issues: [{ line: 2, field: '客户编号', message: '档案已变化' }] }
  for (const expected of [closed, committed, stale]) {
    const result = await closePolicyBatch(async (...args) => {
      assert.deepEqual(args, [`/admin/policy-import/${kind}/batches/${id}/close`, undefined, 'POST', {
        ...POLICY_ACCESS, cache: 'no-store', headers: { 'X-Policy-Expected-Account': 'QWRNaW4' },
      }])
      return expected
    }, account, kind, id)
    assert.deepEqual(result, expected)
  }
  assert.deepEqual(await queryPolicyBatch(async () => closed, account, kind, id), closed)
  assert.deepEqual(await confirmPolicyImport(async () => {
    throw Object.assign(new Error('closed'), { status: 409, body: closed })
  }, account, kind, { batch_id: id }), closed)
  for (const invalid of [null, { ...closed, actor: 'admin' }, { ...closed, actor: undefined },
    { ...closed, kind: 'gift-rules' }, { ...closed, batch_id: 'other-id' },
    { ...closed, code: 'unknown' }, { ...closed, count: 1, created: 1 }]) {
    await assert.rejects(closePolicyBatch(async () => invalid, account, kind, id), /终态回执/)
  }
  for (const error of [new TypeError('request interrupted'), Object.assign(new Error('missing'), { status: 404 })]) {
    await assert.rejects(closePolicyBatch(async () => { throw error }, account, kind, id), reason => reason === error)
  }
})

test('统一导入使用同一份 CSV 与覆盖选项确认，并将不可信回执和待定批次分开', async () => {
  const actor = '模拟管理员'
  const kind = combinedPolicyKind
  const base = '/admin/policy-import/customer-policies'
  const batchId = '11111111-1111-4111-8111-111111111111'
  const headers = { ...POLICY_ACCESS, cache: 'no-store',
    headers: { 'X-Policy-Expected-Account': Buffer.from(actor).toString('base64url') } }
  const template = columns.join(',') + '\r\n'
  assert.equal(COMBINED_POLICY_COLUMNS.length, 44)
  assert.deepEqual(COMBINED_POLICY_COLUMNS, columns)
  assert.equal(isValidCombinedPolicyHeader(template), true)
  assert.equal(isValidCombinedPolicyHeader('\uFEFF' + template), true)
  for (const badTemplate of [
    ['客户名称', '销售商品名称', '销售单位', ...columns.slice(2)].join(',') + '\r\n',
    [...columns.slice(0, 2), '销售单位', ...columns.slice(2, 10), '赠品单位', ...columns.slice(10)].join(',') + '\r\n',
    columns.slice(0, 27).join(',') + '\r\n',
    [columns[1], columns[0], ...columns.slice(2)].join(',') + '\r\n',
  ]) {
    assert.equal(isValidCombinedPolicyHeader(badTemplate), false)
    await assert.rejects(readCombinedPolicyTemplate(async () => badTemplate, actor), /44 列格式/)
  }
  assert.equal(await readCombinedPolicyTemplate(async (...args) => {
    assert.deepEqual(args, [base + '/template', undefined, 'GET', headers])
    return template
  }, actor), '\uFEFF' + template)

  for (const overwrite of [false, true]) {
    const preview = await previewPolicyImport(async (...args) => {
      assert.deepEqual(args, [base + '/preview', { csv: exampleCsv, overwrite }, 'POST', headers])
      return examplePreview({ actor, overwrite })
    }, actor, kind, exampleCsv, overwrite)
    assert.equal(canConfirmPolicyPreview(preview), overwrite)
  }
  await assert.rejects(previewPolicyImport(async () => examplePreview({ actor, overwrite: true }),
    actor, kind, exampleCsv, false), /无法核对本账号的预检结果/)
  for (const mutate of [
    value => { value.unit_id = null },
    value => { value.rows[0].unit_id = null },
    value => { value.rows[0].unit_id = 368 },
    value => { value.rows[0].sale_unit = '件' },
    value => { value.rows[0].gift_unit = '件' },
    value => { value.rows[0].fields['销售单位'] = '包' },
    value => { value.rows[0].fields['赠品单位'] = '件' },
    value => { value.rows[0].fields['未知旧列'] = '值' },
    value => { value.impacts[0].unit_id = 368 },
    value => { value.impacts[0].new_state.unit_id = 4 },
    value => { value.impacts[0].new_state.per_unit_cents = '125' },
    value => { value.impacts[0].old_state = { unit_id: 368, enabled: true, starts_on: null, ends_on: null, rate_bps: 0, per_unit_cents: 125 } },
    value => { value.impacts[0].old_state = { enabled: true, starts_on: null, ends_on: null, rate_bps: '100', per_unit_cents: null } },
    value => { value.impacts.find(impact => impact.kind === 'gift').new_state.unit_id = 4 },
    value => { value.impacts.find(impact => impact.kind === 'freight').new_state.unit_id = 368 },
    value => { value.impacts.find(impact => impact.kind === 'freight').old_state = { unit_cents: '180' } },
    value => { value.impacts.find(impact => impact.kind === 'gift').new_tiers[0].buy_unit_id = 368 },
    value => { value.impacts.find(impact => impact.kind === 'gift').new_tiers[0].gift_unit_id = 368 },
    value => { value.impacts.find(impact => impact.kind === 'gift').old_tiers[0].buy_unit_name = '件' },
    value => { value.impacts.find(impact => impact.kind === 'gift').new_tiers[0].gift_unit_name = '件' },
    value => { value.impacts.find(impact => impact.kind === 'gift').new_tiers[0].buy_quantity = '10' },
    value => { value.impacts.find(impact => impact.kind === 'gift').new_tiers[0].split[0].quantity = '1' },
  ]) {
    const staleUnitPreview = examplePreview({ actor, overwrite: true })
    mutate(staleUnitPreview)
    await assert.rejects(previewPolicyImport(async () => staleUnitPreview,
      actor, kind, exampleCsv, true), /无法核对本账号的预检结果/)
  }
  const preview = examplePreview({ actor })
  const payload = { csv: exampleCsv, overwrite: true, preview_token: preview.preview_token, batch_id: batchId }
  const terminal = { actor, kind, batch_id: batchId, status: 'succeeded', code: 'committed',
    issues: [], count: 5, created: 4, overwritten: 1, unchanged: 0 }
  assert.deepEqual(await confirmPolicyImport(async (...args) => {
    assert.deepEqual(args, [base + '/confirm', payload, 'POST', headers])
    return terminal
  }, actor, kind, payload), terminal)
  await assert.rejects(confirmPolicyImport(async () => ({ ...terminal, actor: '另一个账号' }), actor, kind, payload), /终态回执/)
  assert.equal(await queryPolicyBatch(async (...args) => {
    assert.deepEqual(args, [base + '/batches/' + batchId, undefined, 'GET', headers])
    throw Object.assign(new Error('待定'), { status: 404, body: { actor, kind, batch_id: batchId, code: 'batch_pending', error: '未知' } })
  }, actor, kind, batchId), null)
  assert.deepEqual(await queryPolicyBatch(async () => terminal, actor, kind, batchId), terminal)
})

test('政策导入保留服务端行号与修正原因，区分未写入和结果待核对', () => {
  const rejected = ui.importRequestError(Object.assign(new Error('CSV 第 12 行：未找到销售商品'), { status: 400 }))
  assert.equal(rejected.title, '第 12 行需要修正')
  assert.equal(rejected.message, '未找到销售商品')
  assert.match(rejected.help, /本批未写入.*行号包含表头.*重新选择文件/)
  const header = ui.importRequestError(Object.assign(new Error('CSV 列名或顺序与模板不一致，请重新下载模板'), { status: 400 }))
  assert.equal(header.title, '导入失败')
  assert.match(header.message, /重新下载模板/)
  for (const status of [undefined, 408, 499, 500, 503]) {
    const uncertain = ui.importRequestError(Object.assign(new Error('请求未完成'), { status }))
    assert.equal(uncertain.type, 'uncertain')
    assert.match(uncertain.help, /核对已保存的规则.*重新导入/)
    assert.doesNotMatch(uncertain.help, /本批未写入/)
  }
})

test('ZhibangSettings 渲染设置页', () => {
  assert.match(ui.renderZhibangSettings(), /智邦/)
  assert.match(ui.renderZhibangSettings(), /测试连接/)
})

test('客户配置显示紧凑选择区，复杂商品规则保留共用详情和首开分区', () => {
  const overview = ui.renderCustomerPoliciesTab()
  assert.match(overview, /class="card policy-grid-toolbar"/)
  assert.match(overview, /<button[^>]*>设置全部商品返利/)
  const all = ui.renderAllProductsEditor()
  assert.match(all, /<form class="card-body"[^>]*><div class="rg-form-grid">/)
  assert.match(all, /返回商品明细/)
  const editor = ui.renderProductPolicyEditor()
  const sections = [...editor.matchAll(/<div role="tabpanel"[^>]*data-policy-panel="(\w+)"[^>]*>/g)]
  assert.equal(sections.length, 3)
  assert.deepEqual(sections.filter(([tag]) => !tag.includes(' hidden=""')).map(([, key]) => key), ['rebate'])
  assert.match(editor, /aria-label="指定商品返利"/)
  assert.match(editor, /<h3>规则来源<\/h3>/)
  assert.match(editor, /aria-label="客户商品搭赠"/)
  const empty = ui.renderProductPolicyEditorUnconfigured()
  assert.match(empty, /<button[^>]*>添加搭赠规则/)
  assert.doesNotMatch(empty, /请至少添加一个搭赠档位|请选择赠品商品/)
})

test('各卡片保留展开结构，运费分区显示零元且遵守读锁', () => {
  const freight = ui.renderFreightPolicyZero()
  assert.match(freight, /aria-label="每主单位运费".*id="policy-freight-product"[^>]*value="0.00"/)
  assert.match(freight, /已保存 ¥0\.00\/件/)
  assert.match(freight, /<details class="policy-detail-settings"><summary>运费适用说明<\/summary>/)
  assert.match(ui.renderFreightPolicyUnknown(), /id="policy-freight-product"[^>]*disabled=""/)
  assert.match(ui.renderPreviewLockedProductPolicyEditor(), /data-policy-panel="freight"[^>]*hidden="".*id="policy-freight-product"[^>]*disabled=""/)
  assert.match(ui.renderZhibangSettings(), /<details class="card-details"><summary class="card-title">/)
  assert.match(ui.renderOrderEditorPickup(), /<details class="card card-details order-entry-more">/)
})

test('价格方案筛选与分页、草稿操作有独立正文或 actions，数据表仍可横滚', () => {
  const prices = ui.renderPriceSchemesData()
  assert.match(prices, /class="card-body"><div class="report-fields">/)
  assert.match(prices, /class="card-body"><p class="muted" role="status">共 /)
  assert.match(prices, /class="actions"><button[^>]*>上一页/)
  assert.match(prices, /class="table-scroll" role="region" aria-label="客户价格方案"/)
  const drafts = ui.renderDraftListFor({ drafts: [{ id: 'layout-draft', customer_name: '模拟客户', item_count: 2, updated_at: '2026-12-01T10:00:00+08:00' }] })
  assert.match(drafts, /<td><div class="actions"><button[^>]*>继续编辑<\/button><button[^>]*>删除/)
  assert.match(ui.renderFreightImportDialog(), /class="order-dialog-body freight-import-body"/)
})

test('布局样式契约：统一 padding/gap、可换行按钮组及独立徽标', () => {
  const css = readFileSync(new URL('./src/ui.css', import.meta.url), 'utf8')
  assert.match(css, /\.card-body\s*\{[^}]*gap: var\(--section-gap\);[^}]*padding: var\(--card-space\);/)
  assert.match(css, /\.actions, \.rg-form-action\s*\{[^}]*flex-wrap: wrap;[^}]*gap: var\(--action-gap\);/)
  assert.match(css, /\.card-details > summary\s*\{[^}]*padding: 1rem var\(--card-space\);[^}]*list-style-position: inside;/)
  assert.match(css, /\.rg-tier-brief\s*\{[^}]*display: inline-flex;[^}]*gap: var\(--action-gap\);/)
  assert.match(css, /\.rg-tier-text\s*\{[^}]*min-inline-size: 0;[^}]*text-overflow: ellipsis;/)
  assert.match(css, /\.order-dialog-body\.freight-import-body\s*\{[^}]*padding: var\(--card-space\);/)
  assert.match(css, /\.order-dialog-heading\s*\{[^}]*flex: 1 1 0;/, '标题应在关闭按钮旁换行，而不是把关闭按钮挤到下一行')
  assert.match(css, /\.order-dialog-section > \.table-scroll > table\s*\{ min-inline-size: 52rem; \}/, '窄屏详情表在本地滚动，不能把商品和金额压成碎字')
  const baseCss = readFileSync(new URL('./src/style.css', import.meta.url), 'utf8')
  assert.match(baseCss, /\.order-lines\s*\{ min-inline-size: 54rem;/, '桌面侧栏展开后仍保留开单表格的可读列宽')
  assert.match(css, /\.page-panels[^}]*grid-template-columns: minmax\(0, 1fr\);[^}]*gap: var\(--section-gap\);/, '查询 tabpanel 不得被数据表的最小宽度撑开')
  assert.match(ui.renderPolicyGridRow({ complex: true }), /1 档 · 含拆分/)
  const rules = readFileSync(new URL('./src/rebate-gift-rules.jsx', import.meta.url), 'utf8')
  assert.equal((rules.match(/className="rg-tier-text"/g) ?? []).length, 2, '通用与客户搭赠列表都应分离摘要文字与徽标')
  assert.match(rules, /<form className="card-body rg-form"/)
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

// Issue #14：主表精简、行内展开合同字段、搭赠行与行级错误的紧贴关系。
test('OrderLinesTable 精简 8 列并展示业务类型与返利/运费窄列', () => {
  const html = ui.renderOrderLinesCompact()
  assert.equal((html.match(/<th scope="col"/g) ?? []).length, 8)
  assert.match(html, /<th scope="col">业务类型<\/th>/)
  assert.match(html, /返利 \/ 运费/)
  assert.match(html, /餐盒 A/)
  assert.match(html, /P001 · 500ml/)
  // 成交单价按方案价标色，金额 = 单价 × 数量；返利窄列显示合计返利与合计运费。
  assert.match(html, /class="line-price price-scheme"/)
  assert.match(html, /¥1,234\.50/)
  assert.match(html, /¥184\.00/)
  assert.match(html, /运费 (<!-- -->)?¥12\.00/)
  // 价格来源不再用醒目徽标，改由颜色 + title 表达。
  assert.doesNotMatch(html, /未命中客户专属价方案/)
})

test('OrderLinesTable 行内展开合同明细并保留行级错误紧贴', () => {
  const html = ui.renderOrderLinesCompact()
  assert.match(html, /aria-expanded="true"/)
  assert.match(html, /id="line-detail-row-0"/)
  for (const label of ['业务类型', '单件返利', '合计返利', '单件运费', '合计运费', '运费支付方式', '物流公司'])
    assert.match(html, new RegExp(label))
  assert.doesNotMatch(html, /赠送标记/)
  assert.match(html, /客户承担客户自付/)
})

test('OrderLinesTable 行级错误紧贴对应行，且失败行价格不回退', () => {
  const html = ui.renderOrderLinesError()
  assert.match(html, /该单位暂无价格，请改选单位/)
  // 失败行价格给可读的「待修复」（Issue #16 方案 B），不是裸「—」。
  assert.match(html, /class="price-unavailable" title="该单位暂无价格，请改选单位">待修复/)
  // 失败行金额仍是「—」，不回退商品默认单位价。
  assert.doesNotMatch(html, /¥1,234\.50/)
  const main = html.indexOf('line-row')
  const problem = html.indexOf('line-problem-row')
  const detail = html.indexOf('line-gift-row')
  assert.ok(main > -1 && problem > main && detail > problem, '行级错误必须紧跟主行，不能跑到明细区之外')
})

test('OrderLinesTable 搭赠行显示业务类型「赠送」且返利不计', () => {
  const html = ui.renderOrderLinesCompact()
  assert.match(html, /赠品勺/)
  assert.match(html, /class="gift-tag">搭赠/)
  assert.match(html, /不计返利/)
  assert.match(html, /G001 · 搭赠/)
  const gift = ui.renderOrderLinesGiftDetail()
  assert.match(gift, /业务类型<\/dt><dd>赠送/)
  assert.doesNotMatch(gift, /赠送标记/)
  assert.match(gift, /不计返利/)
  assert.match(gift, /满 10 箱赠 2 个/)
})

test('OrderLinesTable 混仓合量赠品归属不唯一时强制展示归属选择，确认后解除提示', () => {
  const unassigned = ui.renderOrderLinesMixedWarehouseGift({ assigned: false })
  assert.match(unassigned, /待明确归属/)
  assert.match(unassigned, /来源仓库、库位或出库方式不唯一/)
  assert.match(unassigned, /合量来源明细：<!-- -->2<!-- --> 行/)
  assert.match(unassigned, /确认赠品归属/)
  const assigned = ui.renderOrderLinesMixedWarehouseGift({ assigned: true })
  assert.doesNotMatch(assigned, /待明确归属/)
  assert.match(assigned, /已显式指定该自动赠品的出库归属/)
  assert.match(assigned, /value="一仓"/)
})

test('items 赠品行在主表渲染为赠品：0 价、不计返利、可展开明细', () => {
  const html = ui.renderOrderLinesItemGift()
  assert.match(html, /line-row line-gift-row is-open/)
  assert.match(html, /P001 · 手工赠送/)
  assert.match(html, /aria-label="餐盒 A业务类型"/)
  assert.match(html, /<option value="赠送" selected="">赠送<\/option>/)
  assert.match(html, /class="gift-tag">手工赠送/)
  assert.match(html, /不计返利/)
  assert.match(html, /aria-label="移除餐盒 A"/)
  assert.match(html, /aria-expanded="true"/)
  assert.doesNotMatch(html, /¥1,234\.50/)
})

test('明细业务类型：选项来自接口，正常行默认正常，自动搭赠只读赠送', () => {
  const html = ui.renderOrderLinesBusinessTypes()
  // 表头多一列，正常行有下拉，8 个智邦选项都在。
  assert.match(html, /<th scope="col">业务类型<\/th>/)
  for (const value of ['正常', '赠送', '样品', '促销', '客情关系', '补损', '市场活动', '展会样品'])
    assert.match(html, new RegExp('<option value="' + value + '"(?: selected="")?>' + value))
  assert.match(html, /aria-label="餐盒 A业务类型"/)
  assert.match(html, /<option value="正常" selected="">正常<\/option>/)
  // 规则自动搭赠只读固定「赠送」，不提供可编辑下拉。
  assert.match(html, /<span class="line-business-type-readonly"[^>]*>赠送<\/span>/)
  assert.doesNotMatch(html, /aria-label="自动赠品盘业务类型"/)
})

test('草稿恢复 UI 入口保留每行业务类型与手工搭赠类型', () => {
  const html = ui.renderOrderEditorDraftRestore()
  assert.match(html, /草稿历史编号：SO-DRAFT-1/)
  // 草稿恢复的销售行按已存「促销」选中（SSR 尚未拉到选项，显示为保留的旧值）。
  assert.match(html, /<option value="促销" disabled="" selected="">旧值：促销（不在当前选项）<\/option>/)
  // 旧 manual_terms.gifts 已展开成独立 items 行，不再走手工调整摘要。
  assert.match(html, /line-detail-legacy-gift-0/)
  assert.match(html, /<option value="补损" disabled="" selected="">旧值：补损（不在当前选项）<\/option>/)
  assert.doesNotMatch(html, /aria-label="手工调整摘要"/)
  // 送货草稿的物流公司随行恢复：选项还没加载时也显示为旧值，不会被静默清空。
  // P2-5：档案还没加载时只按原值展示，不误标「不在当前档案」。
  assert.match(html, /<option value="顺丰速运" selected="">顺丰速运<\/option>/)
  assert.doesNotMatch(html, /不在当前档案/)
})

test('自提单不显示物流公司', () => {
  const html = ui.renderOrderEditorPickup()
  assert.doesNotMatch(html, /物流公司/)
  assert.match(html, /<option value="pickup" selected="">自提<\/option>/)
})

test('退回重提 UI 入口保留每行业务类型与手工搭赠类型', () => {
  const html = ui.renderOrderEditorReturnedRestore()
  assert.match(html, /原单号：SO-OLD-1 · 重提沿用原号/)
  assert.match(html, /<option value="促销" disabled="" selected="">旧值：促销（不在当前选项）<\/option>/)
  assert.match(html, /line-detail-legacy-gift-0/)
  assert.match(html, /<option value="补损" disabled="" selected="">旧值：补损（不在当前选项）<\/option>/)
  assert.doesNotMatch(html, /aria-label="手工调整摘要"/)
})

test('开单请求路径：恢复映射带 business_type，试算/提交/草稿都走同一构造', () => {
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  const lineTypes = readFileSync(new URL('./src/line-business-types.js', import.meta.url), 'utf8')
  // 草稿/退回重提/复制共用的恢复映射在模块里保留每行 business_type。
  assert.match(lineTypes, /business_type: effectiveBusinessType\(\{ value: line\.business_type, gift: !!line\.gift, \.\.\.config \}\)/)
  assert.match(source, /const \[items, setItems\] = useState\(\(\) => restoredSalesItems\(\s*draft\?\.items \?\? copyFrom\?\.snapshot\.lines \?\? \[\],/)
  assert.match(source, /draft\?\.manual_terms \?\? copyFrom\?\.snapshot\.manual_terms/)
  // 试算与提交共用 input() 的 orderItemsInput(items)；草稿保存用同一行构造 salesItemInput。
  assert.match(source, /items: orderItemsInput\(items, businessTypeConfig\)/)
  assert.match(source, /items: items\.map\(item => \(\{ \.\.\.salesItemInput\(item, businessTypeConfig\)/)
  assert.match(source, /invalidateGiftDetailsForItems\(/)
  assert.match(source, /pruneGiftDetailsForQuote\(/)
  assert.match(source, /onClearAllGiftDetails=/)
  const dialogSource = readFileSync(new URL('./src/order-line-dialog.jsx', import.meta.url), 'utf8')
  assert.match(dialogSource, /ruleFreightQuantity/)
  assert.match(dialogSource, /function changeQuantity\(next\)/)
  assert.match(dialogSource, /warehouse: warehouse\.trim\(\), storage_location: storageLocation\.trim\(\)/)
  const tableSource = readFileSync(new URL('./src/order-lines-table.jsx', import.meta.url), 'utf8')
  assert.match(tableSource, /\[\s*'warehouse',\s*'仓库'\s*\],\s*\[\s*'storage_location',\s*'库位'\s*\],\s*\[\s*'outbound_method',\s*'出库方式'\s*\]/)
  assert.match(tableSource, /onChangeLine\(rowKey, \{ \[field\]: event\.target\.value \}\)/)
  assert.match(tableSource, /清除已保存归属/)
  // items 赠品行随行恢复；旧 manual_terms.gifts 单向展开成独立行。
  assert.match(lineTypes, /if \(line\.line_origin === 'items'\) return true/)
  assert.match(lineTypes, /return \[\.\.\.items, \.\.\.legacyItems\]/)
  assert.match(source, /item\.row_key === rowKey \? editSalesLine\(item, patch, businessTypeConfig\) : item/)
  assert.match(source, /manualPriceForGiftSwitch\(previous, items, target, businessTypeConfig\)/)
  // 同一商品允许任意多行，添加路径不再按商品过滤或拦截。
  assert.doesNotMatch(source, /duplicateSaleLineMessage/)
  assert.doesNotMatch(source, /items\.filter\(item => item\.business_type !== '赠送'\)/)
})

test('开单日期接受严格日历日期并保留自动与手选语义', () => {
  assert.equal(isValidOrderDate('2026-12-29'), true)
  assert.equal(isValidOrderDate('2026-02-29'), false)
  assert.equal(isValidOrderDate('2024-02-29'), true)
  assert.equal(isValidOrderDate('2026-2-09'), false)
  assert.equal(isValidOrderDate(''), false)
  assert.equal(orderDateSubmitState({ date: '', mode: 'manual', today: '2026-12-29' }), 'invalid')
  assert.equal(orderDateSubmitState({ date: '2026-02-30', mode: 'manual', today: '2026-12-29' }), 'invalid')
  assert.equal(orderDateSubmitState({ date: '2026-12-28', mode: 'manual', today: '2026-12-29' }), 'ready')
  assert.equal(orderDateSubmitState({ date: '2026-12-28', mode: 'automatic', today: '2026-12-29' }), 'refresh')
  assert.equal(automaticDateAfterSync({ date: '2026-12-29', mode: 'automatic', busy: true, today: '2026-12-30' }), '2026-12-29')
  assert.equal(automaticDateAfterSync({ date: '2026-12-29', mode: 'automatic', busy: false, today: '2026-12-30' }), '2026-12-30')
  assert.equal(automaticDateAfterSync({ date: '2026-12-28', mode: 'manual', busy: false, today: '2026-12-30' }), '2026-12-28')
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  assert.match(source, /date: draft\?\.header\?\.date_mode === 'manual' && isValidOrderDate\(priorHeader\.date\) \? priorHeader\.date : todayDate\(\)/)
  assert.match(source, /mode: dateMode, busy: busyRef\.current, today/)
  assert.match(source, /setDateMode\('manual'\)/)
  assert.match(source, /date_mode: dateMode/)
  assert.match(source, /const headerInput = \(\) => \(\{\s*\.\.\.header,/)
  assert.match(source, /aria-invalid=\{!!dateError\}/)
  assert.match(source, /const submitReason = dateError \|\|/)
  assert.match(source, /orderDateSubmitState\(\{ date: header\.date, mode: dateMode, today: todayDate\(\) \}\)/)
  assert.match(source, /submitAttemptRef\.current \|\| busyRef\.current/)
  assert.match(source, /if \(dateState === 'refresh'\)/)
  assert.match(source, /automaticDateAfterSync\(\{ date: previous\.date, mode: dateMode, busy: busyRef\.current, today \}\)/)
  assert.match(source, /header: headerInput\(\)/)
})

test('复制开单从 repeated 恢复销售行与手工搭赠及其业务类型', () => {
  // 真正走 OrderEditor 的复制开单入口（repeated），不是只调 editTerms 纯函数：
  // 修复前 previousTerms 只读 draft/returned，手工搭赠摘要与类型都不会出现。
  const html = ui.renderOrderEditorCopy()
  assert.match(html, /复制自：SO-20261208-0001/)
  // 销售行按快照已存值选中。
  assert.match(html, /aria-label="餐盒 A业务类型"/)
  assert.match(html, /<option value="正常" selected="">正常<\/option>/)
  // 旧 gifts 展开成独立 items 行，业务类型随行恢复，不再重复出现在手工调整摘要。
  assert.match(html, /line-detail-legacy-gift-0/)
  assert.match(html, /<option value="促销" disabled="" selected="">旧值：促销（不在当前选项）<\/option>/)
  assert.doesNotMatch(html, /aria-label="手工调整摘要"/)
})

test('明细业务类型：历史值不在当前选项里时保留原值并提示，不静默改值', () => {
  const html = ui.renderOrderLinesBusinessTypeHistorical()
  assert.match(html, /line-business-type-select is-historical/)
  assert.match(html, /<option value="历史业务类型" disabled="" selected="">旧值：历史业务类型（不在当前选项）<\/option>/)
  assert.match(html, /当前选项里没有「历史业务类型」，已保留原值提交；可改选其它业务类型/)
})

test('明细业务类型：degraded / stale / 请求失败都提示且不挡开单', () => {
  const degraded = ui.renderOrderLinesBusinessTypesDegraded()
  assert.match(degraded, /class="business-type-notice is-degraded" role="status"/)
  assert.match(degraded, /暂时只能选择「正常 \/ 赠送」/)
  assert.match(degraded, /重试/)
  // 降级时下拉仍可操作，只有 正常/赠送。
  assert.match(degraded, /aria-label="餐盒 A业务类型"/)
  assert.doesNotMatch(degraded, /<option value="促销"/)

  const stale = ui.renderOrderLinesBusinessTypesStale()
  assert.match(stale, /class="business-type-notice is-stale" role="status"/)
  assert.match(stale, /使用的是最近一次成功获取的业务类型选项/)
  assert.doesNotMatch(stale, /business-type-notice is-degraded/)

  const failed = ui.renderOrderLinesBusinessTypesFailed()
  assert.match(failed, /class="business-type-notice is-error" role="alert"/)
  assert.match(failed, /读取失败，已回退为「正常 \/ 赠送」：请求失败 \(500\)/)
  assert.match(failed, /重试/)
})

test('#21 回归：items 赠品行有移除入口，自动搭赠行没有', () => {
  const html = ui.renderOrderLinesGiftRemoval()
  assert.match(html, /aria-label="移除手工赠品勺"/)
  assert.match(html, /手工赠品勺/)
  assert.match(html, /自动赠品盘/)
  assert.doesNotMatch(html, /aria-label="移除自动赠品盘"/)
  // items 赠品行仍可改业务类型；规则自动搭赠只读。
  assert.match(html, /aria-label="手工赠品勺业务类型"/)
  assert.match(html, /规则自动搭赠/)
})

test('0 元样品仍是正常行：不显示搭赠、成交价 0 元', () => {
  const html = ui.renderOrderLinesZeroPriceSample()
  assert.match(html, /aria-label="样品盒业务类型"/)
  assert.match(html, /<option value="样品" disabled="" selected="">旧值：样品（不在当前选项）<\/option>/)
  assert.doesNotMatch(html, /class="gift-tag">搭赠/)
  assert.match(html, /¥0\.00/)
  assert.doesNotMatch(html, /line-row line-gift-row/)
})

test('用户要求：同一商品可以同时有销售行和赠品行，两行都渲染且无 key 冲突', () => {
  const warnings = []
  const originalError = console.error
  console.error = (...args) => { warnings.push(args.map(String).join(' ')) }
  let html = ''
  try {
    html = ui.renderOrderLinesSameProductSoldAndGift()
  } finally {
    console.error = originalError
  }
  // 销售行与赠品行各一条，都是同一个商品。
  assert.equal((html.match(/红糖馒头/g) ?? []).length >= 2, true)
  assert.equal((html.match(/line-gift-row/g) ?? []).length, 1)
  assert.match(html, /class="line-row"><td class="line-product"><strong>红糖馒头/)
  assert.match(html, /aria-label="移除红糖馒头"/)
  // 两行都用各自的 row_key 作为身份，不应出现重复 key 警告。
  assert.equal(warnings.filter(warning => /same key|unique "key"/.test(warning)).length, 0)
})

test('质检 B1：同品自动搭赠与 items 手工搭赠并存时，只有 items 那条能撤且文案分开', () => {
  const html = ui.renderOrderLinesAutoAndManualGiftSameProduct()
  // 两条赠品行都渲染，移除入口只有 items 那条（自动行没有 row_key）。
  assert.equal((html.match(/line-gift-row/g) ?? []).length, 2)
  assert.equal((html.match(/aria-label="移除餐盒 A"/g) ?? []).length, 2)
  assert.doesNotMatch(html, /aria-label="移除自动赠品盘"/)
  assert.match(html, /搭赠来源：满 10 箱赠 2 箱（规则自动搭赠，随商品数量自动增减）/)
  // 手工赠送行与规则搭赠行文案分开：items 那条是「手工赠送」，规则那条是「搭赠」。
  assert.match(html, /class="gift-tag">手工赠送/)
  assert.match(html, /class="gift-tag">搭赠/)
})

test('OrderLinesTable 未配置合同明细显示「未配置」而不是 0.00', () => {
  const html = ui.renderOrderLinesUnconfigured()
  assert.match(html, /未配置/)
  assert.match(html, /合同明细字段未配置/)
  assert.doesNotMatch(html, /¥0\.00/)
})

test('试算失败时展开区不冒充「未配置」，行级错误仍紧贴该行', () => {
  const html = ui.renderOrderLinesQuoteFailed()
  assert.match(html, /这一行还没通过试算/)
  assert.doesNotMatch(html, /业务类型.{0,40}未配置/s)
  // 失败行价格显示可读的「待修复」，不回退档案价，也不再是裸「—」。
  assert.match(html, /class="price-unavailable" title="[^"]+">待修复</)
  // 行顺序：主行 → 行级错误 → 展开行
  const main = html.indexOf('class="line-row is-open"')
  const problem = html.indexOf('class="line-problem-row"')
  const detail = html.indexOf('class="line-detail-row"')
  assert.ok(main > -1 && problem > main && detail > problem, '错误行与展开行都应紧跟所属主行')
})

test('#16 方案 B：一行未计价时合法行照常显示价格，失败行待修复', () => {
  const html = ui.renderOrderLinesPartial()
  // 合法行照常显示本次试算价与合同明细，不因为另一行失败变「—」。
  assert.match(html, /¥123\.45/)
  assert.match(html, /客户专属价/)
  // 失败行有可读状态和紧贴该行的原因。
  assert.match(html, /class="price-unavailable" title="该单位暂无价格，请改选单位">待修复</)
  assert.match(html, /class="line-problem" role="alert">该单位暂无价格，请改选单位/)
  // 还有合法行时不出现搭赠占位（本来就没有赠品）。
  assert.doesNotMatch(html, /搭赠明细暂不显示/)
})

test('第四轮复审：同商品一行错一行对，只错行显示错误', () => {
  const html = ui.renderOrderLinesSameProductPartialError()
  // 只有数量非法的正常行有错误提示与「待修复」。
  assert.equal((html.match(/class="line-problem"/g) ?? []).length, 1)
  assert.equal((html.match(/>待修复</g) ?? []).length, 1)
  assert.match(html, /class="line-problem" role="alert">数量须大于 0/)
  // 同商品的合法手工赠品行仍按「手工赠送」显示，并能展开合同明细。
  assert.match(html, /class="gift-tag">手工赠送/)
  assert.match(html, /class="line-detail-row"/)
  assert.match(html, /合同明细|业务类型/)
})

test('#16 复审 P2-1：整单错误时自动搭赠也有占位，不是整块消失', () => {
  const html = ui.renderOrderLinesAutoGiftQuoteError()
  // 失败态每行给出「待试算」，同时搭赠区保留占位说明。
  assert.equal((html.match(/>待试算</g) ?? []).length, 2)
  assert.match(html, /试算未完成，搭赠明细暂不显示。/)
})

test('#16 方案 B：全部行未计价时搭赠区保留占位，不整块消失', () => {
  const html = ui.renderOrderLinesAllUnpriced()
  assert.equal((html.match(/>待修复</g) ?? []).length, 2)
  assert.match(html, /试算未完成，搭赠明细暂不显示。/)
  // 两行都未计价时不渲染任何成交价。
  assert.doesNotMatch(html, /¥123\.45/)
})

test('AddLineDialog 渲染右侧合同字段预览与加入明细', () => {
  const html = ui.renderAddLineDialog()
  assert.match(html, /这一行将写入智邦合同/)
  assert.match(html, /搜索商品/)
  assert.match(html, /加入明细/)
  // 单价框说明：手改的判定基准是「这一行试算默认价」，不是档案价（PR #15 阻断 2）。
  assert.match(html, /按试算结果/)
  assert.match(html, /与该行试算默认价不同会作为手工调价/)
  // 业务类型下拉常驻（默认正常）；还没选中商品、没有试算结果时不渲染字段表。
  assert.match(html, /<label>业务类型<select>/)
  assert.match(html, /<option value="正常" selected="">正常<\/option>/)
  assert.match(html, /<option value="赠送">赠送<\/option>/)
  assert.doesNotMatch(html, /赠送标记/)
  assert.doesNotMatch(html, /未配置/)
  // 「加入明细」不能用原生 disabled：禁用元素收不到点击，焦点会掉到 body（PR #26 质检 N3）。
  const foot = html.slice(html.indexOf('order-dialog-foot'))
  assert.doesNotMatch(foot, /<button[^>]*\sdisabled/)
})

test('侧栏默认展开且平铺六项，手动收起态保留可访问名称与悬浮提示', () => {
  const collapsed = ui.renderNavFor(staffIdentity, { collapsed: true })
  assert.match(collapsed, /class="workspace is-sidebar-collapsed"/)
  assert.match(collapsed, /aria-expanded="false"/)
  assert.match(collapsed, /aria-controls="workspace-nav-panel"/)
  // 六项平铺、没有分组标题；顺序与 navigation.js 一致。
  assert.deepEqual(visibleNavigationItems(staffIdentity).map(item => item[1]),
    ['开销售单', '订单管理', '客户价格方案', '返利与搭赠查询', '优惠与规则', '系统管理'])
  assert.doesNotMatch(collapsed, /nav-group-title/)
  assert.doesNotMatch(collapsed, /class="nav-group"/)
  const labels = [...collapsed.matchAll(/<button[^>]*aria-label="([^"]+)"[^>]*class="nav-item|<button[^>]*aria-label="([^"]+)"[^>]*>/g)]
  // 收起态每个导航按钮都有 title 与 aria-label，名称即可见文案。
  for (const label of ['开销售单', '订单管理', '客户价格方案', '返利与搭赠查询', '优惠与规则', '系统管理', '使用手册']) {
    assert.match(collapsed, new RegExp('title="' + label + '"'))
    assert.match(collapsed, new RegExp('aria-label="' + label + '"'))
  }
  assert.ok(labels.length > 0)

  // 点侧栏顶部「原」logo 也能收起/展开，做成 button 并带 aria-expanded。
  assert.match(collapsed, /<button[^>]*class="brand brand-toggle"[^>]*aria-controls="workspace-nav-panel"[^>]*aria-expanded="false"/)
  assert.match(collapsed, /aria-label="展开侧边栏"/)
  assert.match(collapsed, /<span class="logo" aria-hidden="true">原<\/span>/)
  assert.match(collapsed, /<strong>原点销售开单<\/strong>/)
  const tips = [...collapsed.matchAll(/<span class="rail-tip" aria-hidden="true">([^<]+)<\/span>/g)].map(match => match[1])
  assert.deepEqual(tips, ['展开侧边栏'])

  const expanded = ui.renderWorkspaceSidebarDefault()
  assert.match(expanded, /class="workspace"/)
  assert.doesNotMatch(expanded, /is-sidebar-collapsed/)
  assert.match(expanded, /aria-expanded="true"/)
  assert.match(expanded, /title="收起侧边栏"/)
  assert.doesNotMatch(expanded, /title="开销售单"/)
  // 展开时六项与底部手册都渲染图标 + 文字。
  for (const label of ['开销售单', '订单管理', '客户价格方案', '返利与搭赠查询', '优惠与规则', '系统管理', '使用手册'])
    assert.match(expanded, new RegExp('<span class="nav-label">' + label + '</span>'))

  // 两个入口同源：侧栏品牌区与顶栏按钮都接 toggleSidebar。
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  assert.match(source, /<Brand collapsed=\{sidebarCollapsed\} onToggle=\{toggleSidebar\} \/>/)
  assert.match(source, /<SidebarToggle collapsed=\{sidebarCollapsed\} onToggle=\{toggleSidebar\} \/>/)
  assert.match(source, /persistSidebarCollapsed\(sidebarCollapsed\)/)
  const workspace = ui.renderWorkspaceFor(staffIdentity)
  assert.match(workspace, /^<div class="workspace">/)
  assert.match(workspace, /class="icon-button nav-toggle sidebar-toggle"[^>]*aria-expanded="true"/)
  // 桌面展开不等于移动抽屉打开，SSR 不得带 open 属性。
  const mobileMenu = workspace.match(/<dialog[^>]*id="workspace-menu"[^>]*>/)?.[0]
  assert.ok(mobileMenu)
  assert.doesNotMatch(mobileMenu, /\sopen(?:=|\s|>)/)
  assert.match(workspace, /class="icon-button nav-toggle menu-toggle"[^>]*aria-expanded="false"/)
  const css = readFileSync(new URL('./src/style.css', import.meta.url), 'utf8')
  assert.match(css, /\.nav-toggle\.sidebar-toggle\s*\{[^}]*display: none;/, '移动端桌面按钮不能被通用 icon-button 样式覆盖')
  assert.match(css, /@media \(min-width: 48rem\)[\s\S]*\.nav-toggle\.sidebar-toggle\s*\{ display: grid; \}/)
  // 底部手册入口独立于业务页序列，且移动抽屉底部同样可以进入。
  assert.match(source, /<WorkspaceHelpLink page=\{pageKey\} collapsed=\{sidebarCollapsed\} onNavigate=\{go\} \/>/)
  assert.match(source, /<WorkspaceHelpLink page=\{pageKey\} onNavigate=\{next =>/)
})

test('客户账号只看到商品订购、我的订单，管理/规则/运费整项不渲染', () => {
  const html = ui.renderWorkspaceSidebarCustomer()
  assert.deepEqual(visibleNavigationItems(customerIdentity).map(item => item[1]), ['商品订购', '我的订单'])
  assert.match(html, /商品订购/)
  assert.match(html, /我的订单/)
  assert.doesNotMatch(html, /开销售单|订单管理/)
  for (const absent of ['人员管理', '系统管理', '优惠与规则', '返利与搭赠查询', '客户价格方案', '草稿箱'])
    assert.doesNotMatch(html, new RegExp(absent))
  // 底部手册对所有登录账号可见。
  assert.match(html, /title="使用手册"/)
})

test('Issue #17 结算区只剩手工调整摘要，面板已从开单页移除', async () => {
  const html = ui.renderManualTermsSummary()
  assert.match(html, /手工调整/)
  assert.match(html, /手改价 1 行/)
  assert.match(html, /审批原因/)
  assert.match(html, /客户临时议价/)
  // 没有手改价/搭赠时整块不渲染，不留空壳。
  assert.equal(ui.renderManualTermsSummaryEmpty(), '')
  // 面板确实从开单页代码里撤掉了：没有折叠面板、没有 ManualTerms 组件，摘要与无权限提示都在。
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  assert.ok(!source.includes('manual-terms'), '开单页不应再出现手工调价与搭赠面板')
  assert.ok(!source.includes('function ManualTerms('), 'ManualTerms 组件应已删除')
  assert.ok(source.includes('<ManualTermsSummary'), '结算区应渲染手工调整摘要')
  assert.ok(source.includes('此单包含手工调价或搭赠，请由有权限的员工继续处理'), '无权限提示文案不能变')
  assert.ok(!source.includes('manualGiftIds'), '不再按 product_id 识别手工赠品')
  assert.ok(source.includes('gifts: []'), '赠品只走 items，不再写 manual_terms.gifts')
})

test('页脚展示产品名与构建版本号', () => {
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  assert.match(source, /className="app-footer"/)
  assert.match(source, /版本 v\{APP_VERSION\}/)
  // 构建时由 web/build.mjs 按 Cargo.toml 注入；直接跑源码时是 dev，不能是 undefined。
  assert.equal(typeof APP_VERSION, 'string')
  assert.ok(APP_VERSION.length > 0)
})

// ---------- Issue #25：手动行运费与运费清单名称化 ----------
test('#25 明细行显示实际采用的每主单位运费与来源，展开区同步口径', () => {
  const html = ui.renderOrderLinesManualFreight()
  // JSX 在「运费」与金额之间会插 <!-- -->，断言按来源标记与展开区口径判。
  assert.match(html, /手动<!-- --> ¥0\.60\/箱/)
  assert.match(html, /运费口径：<!-- -->手动运费 ¥0\.60\/箱 × 2 = ¥1\.20（覆盖规则运费）/)
  assert.match(html, /合计运费<\/dt><dd>¥1\.20/)
  const rule = ui.renderOrderLinesRuleFreight()
  assert.match(rule, /运费 <!-- -->¥12\.00<small class="line-freight-source is-rule">规则<\/small>/)
  // 规则行只显示合计与来源，不回填合同单价或臆造每销售单位金额。
  assert.doesNotMatch(rule, /规则<!-- -->|¥1\.20\/箱/)
})

test('运费输入保留原始文本，等待试算可编辑，保存时锁定，无权限隐藏', () => {
  const field = html => html.match(/<input[^>]*aria-label="第1行 红糖馒头运费（元\/箱）"[^>]*>/)?.[0]
  assert.match(field(ui.renderOrderLinesManualFreight()), /value="0.60"/)
  const pending = field(ui.renderOrderLinesManualFreight({ loading: true, text: '0' }))
  assert.match(pending, /value="0"/)
  assert.doesNotMatch(pending, /disabled/)
  assert.match(field(ui.renderOrderLinesManualFreight({ busy: true })), /disabled/)
  assert.equal(field(ui.renderOrderLinesManualFreight({ canManual: false })), undefined)
  assert.doesNotMatch(ui.renderOrderLinesItemGift(), /line-freight-input/)
  const invalid = field(ui.renderOrderLinesManualFreight({ loading: true, text: '1.' }))
  assert.match(invalid, /aria-invalid="true".*value="1\."/)
})

test('#25 运费清单用名称显示，含未知回退与手动录入记录区块', () => {
  const html = ui.renderFreightManagement()
  assert.match(html, /客户名称/)
  assert.match(html, /商品名称/)
  assert.match(html, /禾川商贸（模拟）/)
  assert.match(html, /荞麦窝窝头（DEMO-001）/)
  assert.match(html, /未知客户（123）/)
  assert.match(html, /未知商品（456）/)
  // 手动录入记录：时间、订单号、客户、商品、手填单价、数量、设为规则。
  assert.match(html, /手动录入记录/)
  assert.match(html, /2026-12-07 06:30/)
  assert.match(html, /SO-20261207-0001/)
  assert.match(html, /红糖馒头（DEMO-002）/)
  assert.match(html, /设为规则/)
  // 「客户 ID / 商品 ID」这种裸 ID 表头不能再出现。
  assert.doesNotMatch(html, /<th scope="col">客户 ID<\/th>/)
  // 兼容旧字段名 records 的响应也要能列出记录。
  assert.match(ui.renderFreightManagementLegacyRecords(), /SO-20261207-0001/)
  const empty = ui.renderFreightManagementEmpty()
  assert.match(empty, /没有符合条件的运费规则/)
  assert.match(empty, /还没有手动录入的运费记录/)
})

test('合同头业务类型已移除：更多信息无下拉，订单详情不显示', () => {
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  // 只保留逐行业务类型；合同头字段不再进入 header 状态、更多信息与订单详情。
  assert.doesNotMatch(source, /header\.business_type/)
  assert.doesNotMatch(source, /snapshot\.header\.business_type/)
  assert.doesNotMatch(source, /<label>业务类型<select value=\{header\.business_type\}/)
})

test('添加商品弹窗：业务类型加载中回退正常/赠送并给提示', () => {
  const html = ui.renderAddLineDialogTypesLoading()
  assert.match(html, /正在读取业务类型选项/)
  assert.match(html, /<option value="正常" selected="">正常<\/option>/)
  assert.match(html, /<option value="赠送">赠送<\/option>/)
})

test('#25 添加商品弹窗有运费输入与手填说明', () => {
  const html = ui.renderAddLineDialog()
  assert.match(html, /运费（元\/单位）/)
  assert.match(html, /留空按规则/)
  assert.match(html, /可手填，留空按规则/)
  // 质检 B3/N3：运费非法时按钮呈禁用态，且确认逻辑统一走 confirmLineGuard；
  // 不用原生 disabled（禁用元素收不到点击，焦点会掉到 body），改 aria-disabled + 守卫拦截。
  const dialogSource = readFileSync(new URL('./src/order-line-dialog.jsx', import.meta.url), 'utf8')
  assert.match(dialogSource, /const lineBlocked = disabled \|\| !product \|\| freightInvalid/)
  assert.match(dialogSource, /aria-disabled=\{lineBlocked \? 'true' : undefined\}/)
  assert.doesNotMatch(dialogSource, /(?:^|[\s"'])disabled=\{lineBlocked/m)
  assert.match(dialogSource, /confirmLineGuard\(/)
  assert.match(dialogSource, /guard\.focus === 'freight'/)
  assert.match(dialogSource, /freightRef\.current\?\.focus\(\)/)
  // 业务类型驱动赠送：选「赠送」作为 items 赠品行提交，价格输入禁用；0 元不改变业务类型。
  assert.match(dialogSource, /businessType === giftType/)
  assert.match(dialogSource, /enterGift\(/)
  assert.doesNotMatch(dialogSource, /0 元视为赠送|自动切换到「赠送」/)
  assert.match(dialogSource, /成交价需大于 0/)
  assert.match(dialogSource, /除正常销售外，成交单价可为 0 元/)
  assert.match(dialogSource, /disabled=\{disabled \|\| !product \|\| !canManual \|\| gift\}/)
  assert.match(dialogSource, /businessType/)
  assert.match(dialogSource, /business_type: gift \? giftType : businessType/)
  // 价格缺失（不是显式 0 价）不自动切赠送，避免把缺价商品当免费赠品。
  assert.match(dialogSource, /found\.price_missing \? null/)
  // 选品阶段不排除已在明细中的商品，也不再拦截同商品再次添加。
  assert.doesNotMatch(dialogSource, /exclude=/)
  assert.doesNotMatch(dialogSource, /duplicateSaleLineMessage/)
})

test('#25 开单页把 freight_unit_cents 带进 items 与草稿，且只在手填时发送', () => {
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  const lineTypes = readFileSync(new URL('./src/line-business-types.js', import.meta.url), 'utf8')
  assert.match(lineTypes, /freight_unit_cents != null \? \{ freight_unit_cents: item\.freight_unit_cents \}/)
  assert.match(source, /items: orderItemsInput\(items, businessTypeConfig\)/)
  assert.match(source, /salesItemInput\(item, businessTypeConfig\)/)
  assert.match(source, /freight_unit_cents: item\.freight_unit_cents \?\? null/)
  assert.match(source, /function addLineFromDialog\(\{ product: picked, quantity, unit_id, gift, business_type: businessType,/)
  assert.match(source, /function previewLine\(\{ product: picked, quantity, unit_id, gift, business_type,/)
})

test('#30 运费清单有「批量导入」入口，弹窗含模板下载与文件/粘贴两步', () => {
  const list = ui.renderFreightManagement()
  assert.match(list, /批量导入/)
  // 弹窗常挂在清单页里，SSR 能渲染出标题就说明 import 与结构都在。
  assert.match(list, /批量导入运费规则/)
  const html = ui.renderFreightImportDialog()
  assert.match(html, /批量导入运费规则/)
  assert.match(html, /1\. 下载模板/)
  assert.match(html, /下载 CSV 模板/)
  assert.match(html, /2\. 选择文件或粘贴内容/)
  assert.match(html, /type="file"/)
  assert.match(html, /customer_code,customer_name,product_code,product_name,unit_price/)
  assert.doesNotMatch(html, /unit_name/)
  assert.match(html, />预览</)
  // 没有内容时预览按钮禁用，避免空提交。
  assert.match(html, /disabled=""[^>]*>预览</)
  // 初始不展示预览表与确认按钮。
  assert.doesNotMatch(html, /3\. 预览与确认/)
  assert.doesNotMatch(html, /覆盖已存在的规则/)
})

test('#30 导入预览按五种状态显示标签、兜底名称与冲突灰显', () => {
  const html = ui.renderFreightImportPreview()
  assert.match(html, /3\. 预览与确认/)
  assert.match(html, /共 5 行：新增 1、更新 1、无变化 1、冲突 1、错误 1/)
  // 状态用现有 badge 组件类，五种状态各有配色。
  for (const tone of ['new', 'update', 'unchanged', 'conflict', 'error']) {
    assert.match(html, new RegExp('badge freight-' + tone))
  }
  for (const label of ['新增', '更新', '无变化', '冲突', '错误']) assert.match(html, new RegExp('>' + label + '<'))
  // 名称缺失时按编号兜底，单价按元展示，缺价为「—」。
  assert.match(html, /未知客户（C003）/)
  assert.match(html, /未知商品（NOPE）/)
  assert.match(html, /¥1\.20/)
  assert.match(html, /找不到客户编号 C999/)
  // 未勾覆盖：冲突行灰显并注明会跳过，勾选框默认不勾。
  assert.match(html, /class="is-skipped"/)
  assert.match(html, /未勾选覆盖：冲突的 1 行会被跳过，现有规则不变。/)
  assert.match(html, /覆盖已存在的规则（冲突行会被覆盖）/)
  assert.doesNotMatch(html, /checked=""/)
  // 勾上覆盖后冲突行不再灰显，说明改为覆盖口径。
  const overwritten = ui.renderFreightImportPreviewOverwrite()
  assert.match(overwritten, /已勾选覆盖：1 行会覆盖现有规则。/)
  assert.doesNotMatch(overwritten, /class="is-skipped"/)
  assert.match(overwritten, /checked=""/)
})

test('#59 返利与搭赠规则页默认进入「按客户设置」', () => {
  const rebate = ui.renderRebateRulesDefaultTab()
  assert.match(rebate, /id="rebate-tab-customer"[^>]*aria-selected="true"/)
  assert.match(rebate, /id="rebate-tab-category"[^>]*aria-selected="false"/)
  assert.match(rebate, /按客户设置返利/)
  const gift = ui.renderGiftRulesDefaultTab()
  assert.match(gift, /id="gift-tab-customer"[^>]*aria-selected="true"/)
  assert.match(gift, /id="gift-tab-all"[^>]*aria-selected="false"/)
})

test('#59 新增客户返利默认选中「指定商品」且不再提供单位下拉', () => {
  const html = ui.renderRebateCustomerDialogNew()
  assert.match(html, /is-active"><input type="radio"[^>]*checked=""[^>]*\/><span><strong>指定商品/)
  assert.doesNotMatch(html, /is-active"><input type="radio"[^>]*\/><span><strong>全部商品/)
  assert.match(html, /返利方式/)
  assert.match(html, /按主单位定额/)
  assert.doesNotMatch(html, /全部单位|购买单位|销售单位<\/span>|<span>单位<\/span>/)
  // 打开页面不自动弹新增窗口：页面本身没有 dialog 表单。
  assert.doesNotMatch(ui.renderRebateRulesDefaultTab(), /新增客户返利<\/h2>/)
})

test('#59 编辑客户返利按主单位回显金额；档案缺失时给出兜底而不空白', () => {
  const html = ui.renderRebateCustomerDialogEditing()
  assert.match(html, /每主单位返利（元）/)
  assert.match(html, /value="5\.00"/)
  assert.match(html, /档案不可用（1）/)
  assert.match(html, /档案不可用（2）/)
  assert.doesNotMatch(html, /单位 <!-- -->369|全部单位|购买单位|赠品单位/)
})

test('#59 搭赠档位按主单位填写，不再提供购买或赠品单位下拉', () => {
  const html = ui.renderGiftCustomerDialogEditing()
  assert.doesNotMatch(html, /购买单位|赠品单位|任意单位|默认单位|不做换算/)
  assert.match(html, /按销售商品主单位填写，混合销售单位精确换算后合量/)
  assert.match(html, /买入门槛/)
  assert.match(html, /总赠送数量/)
  assert.match(html, /value="10"/)
  assert.match(html, /value="2"/)
})

// ---------- item 46：搭赠档位拆分赠品行 ----------

test('#46 客户搭赠弹窗回显已保存的拆分：两段、数量与业务类型选中值', () => {
  const html = ui.renderGiftCustomerDialogWithSplit()
  assert.match(html, /赠品段明细/)
  assert.match(html, /段 1 数量/)
  assert.match(html, /段 2 数量/)
  assert.match(html, /<option value="赠送" selected="">赠送<\/option>/)
  assert.match(html, /<option value="促销" selected="">促销<\/option>/)
  assert.match(html, /value="1"/)
  // 只读选项来自服务端：8 个智邦选项里的「促销」在，硬编码兜底不会出现假项。
  assert.match(html, /总赠送数量 <!-- -->2/)
})

test('#46 所有客户搭赠弹窗复用同一拆分编辑区', () => {
  const html = ui.renderGiftAllDialogWithSplit()
  assert.match(html, /赠品段明细/)
  assert.match(html, /<option value="促销" selected="">促销<\/option>/)
})

test('#46 业务类型选项降级或失败时不出假选项、禁用拆分下拉并提供重试', () => {
  const degraded = ui.renderGiftCustomerDialogSplitDegraded()
  assert.match(degraded, /当前无法核验业务类型选项/)
  assert.match(degraded, /重试/)
  // 降级时下拉禁用；已存的段值仍回显为旧值，但不会补造「促销」等假选项，也没有空占位项。
  assert.match(degraded, /<select id="[^"]*split-\d+-type" disabled="" aria-invalid="true"><option value="赠送" disabled="" selected="">旧值：赠送（不在当前选项）<\/option><\/select>/)
  assert.match(degraded, /<option value="促销" disabled="" selected="">旧值：促销（不在当前选项）<\/option>/)
  assert.doesNotMatch(degraded, /<option value="促销" selected="">促销<\/option>/)
  assert.doesNotMatch(degraded, /<option value=""[^>]*>无可用业务类型选项/)  // 仅从未存储过值时才出现
  const failed = ui.renderGiftCustomerDialogSplitFailed()
  assert.match(failed, /请求失败 \(500\)/)
  assert.match(failed, /重试/)
  assert.doesNotMatch(failed, /<option value="促销" selected="">促销<\/option>/)
})

test('#46 stale 提示最近一次成功选项，历史失效值回显旧值并警示可停用', () => {
  const html = ui.renderGiftCustomerDialogSplitStaleHistorical()
  assert.match(html, /使用的是最近一次成功获取的业务类型选项。/)
  assert.match(html, /<option value="已失效类型"[^>]*>旧值：已失效类型（不在当前选项）<\/option>/)
  assert.match(html, /业务类型「<!-- -->已失效类型<!-- -->」不在当前选项/)
  assert.match(html, /保留原值只能停用保存/)
  // 有效段照常显示。
  assert.match(html, /<option value="促销" selected="">促销<\/option>/)
})

test('#46 拆分还原与序列化：编辑回显、取消拆分省略 split 字段', () => {
  const tier = ui.tierToForm({
    buy_quantity: 10, gift_product_id: 3,
    gift_quantity: 2, label: '买十送二拆分', repeat: false, max_uses: null,
    split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
  })
  assert.deepEqual(tier.split, [
    { quantity: '1', business_type: '赠送' }, { quantity: '1', business_type: '促销' },
  ])
  const payload = ui.tierPayload(tier)
  assert.deepEqual(payload.split, [
    { quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' },
  ])
  // 取消拆分（split: null / 空数组）直接省略字段，不传空数组或 null。
  const cancelled = ui.tierPayload({ ...tier, split: null })
  assert.equal('split' in cancelled, false)
  assert.equal('split' in ui.tierPayload({ ...tier, split: [] }), false)
  // 未拆分旧档的往返：payload 不出现 split。
  assert.deepEqual(ui.tierPayload(ui.tierToForm({ buy_quantity: 10, gift_product_id: 3,
    gift_quantity: 2, label: '旧档', repeat: false, max_uses: null })).split, [{ quantity: 2, business_type: '赠送' }])
  assert.deepEqual(ui.splitPayload(null), null)
  assert.deepEqual(ui.splitPayload([]), null)
})

test('#46 赠品段校验：单段与多段数量总和派生赠送数量', () => {
  const base = { scope: 'all', product: { id: '1' }, customer: null, no_auto_gift: false,
    starts_on: '', ends_on: '', tiers: [] }
  const tier = quantity => ({
    buy_quantity: '10', gift_product: { id: '3' },
    gift_quantity: '2', label: '拆分档位', repeat: 'once', max_uses: '', split: quantity,
  })
  // 合计不符。
  let errors = ui.validateGiftForm({ ...base, tiers: [tier([
    { quantity: '1', business_type: '赠送' }, { quantity: '2', business_type: '促销' },
  ])] })
  assert.equal(errors['tier-0-split'], undefined)
  // 只有 1 段。
  errors = ui.validateGiftForm({ ...base, tiers: [tier([{ quantity: '2', business_type: '赠送' }])] })
  assert.equal(errors['tier-0-split'], undefined)
  // 11 段（段数上限）：合计不等先报合计，把 gift_quantity 也凑到 11 才暴露段数上限。
  errors = ui.validateGiftForm({ ...base, tiers: [{ ...tier(Array.from({ length: 11 },
    () => ({ quantity: '1', business_type: '赠送' }))), gift_quantity: '11' }] })
  assert.match(errors['tier-0-split'], /最多 10 段/)
  // 段数量为 0 / 非整数 / 空。
  errors = ui.validateGiftForm({ ...base, tiers: [tier([
    { quantity: '0', business_type: '赠送' }, { quantity: '2', business_type: '促销' },
  ])] })
  assert.match(errors['tier-0-split-0-quantity'], /每段数量需为正整数/)
  errors = ui.validateGiftForm({ ...base, tiers: [tier([
    { quantity: '1.5', business_type: '赠送' }, { quantity: '1', business_type: '促销' },
  ])] })
  assert.match(errors['tier-0-split-0-quantity'], /每段数量需为正整数/)
  errors = ui.validateGiftForm({ ...base, tiers: [tier([
    { quantity: '', business_type: '赠送' }, { quantity: '2', business_type: '促销' },
  ])] })
  assert.match(errors['tier-0-split-0-quantity'], /请填写该段数量/)
  // 业务类型为空。
  errors = ui.validateGiftForm({ ...base, tiers: [tier([
    { quantity: '1', business_type: '  ' }, { quantity: '1', business_type: '促销' },
  ])] })
  assert.match(errors['tier-0-split-0-business_type'], /请选择该段业务类型/)
  // 合法拆分：无拆分错误。
  errors = ui.validateGiftForm({ ...base, tiers: [tier([
    { quantity: '1', business_type: '赠送' }, { quantity: '1', business_type: '促销' },
  ])] })
  assert.equal(errors['tier-0-split'], undefined)
  assert.equal(errors['tier-0-split-0-quantity'], undefined)
})

test('#46 拆分工具：合计、摘要与选项状态纯函数', () => {
  assert.equal(ui.giftSplitTotal([{ quantity: '2', business_type: '赠送' },
    { quantity: '3', business_type: '促销' }]), 5)
  assert.equal(ui.giftSplitTotal([{ quantity: 'x', business_type: '赠送' }]), 0)
  assert.equal(ui.giftSplitBrief({ split: [{ quantity: 1, business_type: '赠送' },
    { quantity: 1, business_type: '促销' }] }), '拆分赠品行：1×赠送、1×促销')
  assert.equal(ui.giftSplitBrief({}), '')
  // 只认服务端真实选项：degraded/空/失败一律不可用，前端不提供硬编码兜底。
  const ready = ui.giftSplitTypesState({ options: [{ value: '促销', label: '促销' }], degraded: false })
  assert.equal(ready.ready, true)
  assert.deepEqual(ready.options, [{ value: '促销', label: '促销' }])
  const degraded = ui.giftSplitTypesState({ options: [], degraded: true })
  assert.equal(degraded.ready, false)
  assert.deepEqual(degraded.options, [])
  const failed = ui.giftSplitTypesState(null, '请求失败 (500)')
  assert.equal(ready.loading, false)
  assert.equal(failed.ready, false)
  assert.equal(failed.error, '请求失败 (500)')
  assert.deepEqual(ui.giftSplitTypesState(null).options, [])
  // stale 保留最近一次成功列表。
  const stale = ui.giftSplitTypesState({ options: [{ value: '赠送', label: '赠送' }], stale: true })
  assert.equal(stale.ready, true)
  assert.equal(stale.stale, true)
})

test('拆分赠品试算与再次订购按角色显示业务类型', () => {
  for (const quantity of [1, 2]) {
    const customer = ui.renderOrderLinesSplitGifts(false, quantity)
    assert.equal((customer.match(/title="随商品数量自动赠送">—</g) ?? []).length, 2)
    assert.doesNotMatch(customer, /促销|买十送二拆分|>赠送</)
    const staff = ui.renderOrderLinesSplitGifts(true, quantity)
    assert.match(staff, />促销</)
    assert.match(staff, />赠送</)
  }
})

test('#46 开单表格：拆分赠品两行各显示实际业务类型，row_key 作展开键', () => {
  const html = ui.renderOrderLinesSplitGifts()
  // 两行赠品各自显示：第一行赠送、第二行促销；不再是硬编码的固定「赠送」。
  assert.match(html, /title="规则自动搭赠按本行业务类型写入合同[^"]*">赠送</)
  assert.match(html, /title="规则自动搭赠按本行业务类型写入合同[^"]*">促销</)
  // 继续按 gift 展示搭赠标识，row_key 作行展开键（第二行预展开）。
  assert.equal((html.match(/class="gift-tag">搭赠/g) ?? []).length, 2)
  assert.match(html, /id="line-detail-gift-1"/)
  assert.match(html, /搭赠来源：买十送二拆分/)
})

// ---------- P2 复核：降级禁启用、提交拦截、逃生通道与段 id 唯一性 ----------

function extractIds(html) {
  return [...html.matchAll(/\sid="([^"]+)"/g)].map(match => match[1])
}

function extractForIds(html) {
  return [...html.matchAll(/\sfor="([^"]+)"/g)].map(match => match[1])
}

test('#59 P2 降级 SSR：段明细回显、禁用类型选择和新增，保留删除与重试', () => {
  for (const html of [ui.renderGiftCustomerDialogSplitDegraded(),
    ui.renderGiftAllDialogSplitDegraded(), ui.renderGiftCustomerDialogSplitMixedTiersDegraded(),
    ui.renderGiftCustomerDialogSplitDegradedNew()]) {
    assert.match(html, /赠品段明细/)
    assert.match(html, /重试/)
    assert.match(html, /<select id="[^"]*split-\d+-type" disabled=""/)
    assert.match(html, /<button type="button" class="button secondary" disabled="">.*?添加拆分段/s)
    assert.match(html, /删除拆分段 1/)
    assert.doesNotMatch(html, /rg-split-toggle/)
  }
})

test('#59 P2 提交前拦截：启用含拆分时降级/为空/失效段都在客户端拦截，停用与无拆分不受影响', () => {
  const enabledSplitForm = {
    enabled: true, customer: { id: '1' }, product: { id: '2' }, no_auto_gift: false,
    tiers: [{ buy_quantity: '10', gift_product: { id: '3' },
      gift_quantity: '2', label: '买十送二拆分', repeat: 'once', max_uses: '',
      split: [{ quantity: '1', business_type: '赠送' }, { quantity: '1', business_type: '促销' }] }],
  }
  const readyTypes = { ready: true, loading: false, stale: false, error: '',
    options: [{ value: '正常', label: '正常' }, { value: '赠送', label: '赠送' }, { value: '促销', label: '促销' }] }
  const degradedTypes = { ready: false, loading: false, stale: false, degraded: true, error: '请求失败 (500)', options: [] }
  const loadingTypes = { ready: false, loading: true, stale: false, error: '', options: [] }
  // 合法选项 + 有效段：放行。
  assert.equal(ui.giftSplitEnabledSubmitError(enabledSplitForm, readyTypes), '')
  // 降级 / 加载中：拦截并给出停用或重试出口。
  assert.match(ui.giftSplitEnabledSubmitError(enabledSplitForm, degradedTypes), /不能保存启用拆分的规则/)
  assert.match(ui.giftSplitEnabledSubmitError(enabledSplitForm, degradedTypes), /取消拆分或停用保存/)
  assert.match(ui.giftSplitEnabledSubmitError(enabledSplitForm, loadingTypes), /正在读取业务类型选项/)
  assert.match(ui.giftSplitEnabledSubmitError(enabledSplitForm, loadingTypes), /停用保存或稍后重试/)
  // 历史失效段值：启用保存被拦，指向具体档位与段。
  const historical = { ...enabledSplitForm, tiers: [{ ...enabledSplitForm.tiers[0],
    split: [{ quantity: '1', business_type: '已失效类型' }, { quantity: '1', business_type: '促销' }] }] }
  assert.match(ui.giftSplitEnabledSubmitError(historical, readyTypes), /档位 1拆分段 1/)
  assert.match(ui.giftSplitEnabledSubmitError(historical, readyTypes), /不在当前有效选项/)
  // 逃生通道：停用保存、无拆分规则不受影响。
  assert.equal(ui.giftSplitEnabledSubmitError({ ...enabledSplitForm, enabled: false }, degradedTypes), '')
  assert.equal(ui.giftSplitEnabledSubmitError({ ...enabledSplitForm, tiers: [{ ...enabledSplitForm.tiers[0], split: null }] }, degradedTypes), '')

  // 两个弹窗的 submit 都在 setBusy 之前调用该守卫，不发起无效启用请求。
  const source = readFileSync(new URL('./src/rebate-gift-rules.jsx', import.meta.url), 'utf8')
  assert.equal((source.match(/const splitBlock = giftSplitEnabledSubmitError\(form, splitTypesOverride \?\? splitTypes\)/g) ?? []).length, 2)
  for (const match of source.matchAll(/const splitBlock = giftSplitEnabledSubmitError/g)) {
    const busy = source.indexOf('setBusy(true)', match.index)
    const guard = source.indexOf('nextErrors.split_enabled = splitBlock', match.index)
    assert.ok(busy > match.index && guard > match.index && guard < busy, '守卫必须发生在发起请求之前')
  }
})

test('#59 P2 逃生通道：停用态规则含历史失效拆分值仍回显，可保持停用保存', () => {
  const html = ui.renderGiftCustomerDialogSplitDisabledHistorical()
  // 历史失效值回显旧值，且选项可用时下拉不禁用。
  assert.match(html, /<option value="已停用类型" disabled="" selected="">旧值：已停用类型（不在当前选项）<\/option>/)
  assert.match(html, /保留原值只能停用保存/)
  assert.doesNotMatch(html, /<select id="[^"]*split-type" disabled/)
  // 规则处于停用态：启用勾选框未选中，保持停用保存不被提交守卫拦截。
  assert.doesNotMatch(html, /<input type="checkbox" checked=""[^>]*aria-label="启用规则|aria-label="启用规则"[^>]*checked/)})

test('#59 P2 段控件 DOM id 唯一：段序号纳入 id/for，label 与错误提示一一对应', () => {
  const html = ui.renderGiftCustomerDialogMultiTierSplit()
  // 两档各两段：数量与业务类型控件共 8 个，id 全部互不重复。
  const ids = extractIds(html)
  const duplicates = ids.filter((id, index) => ids.indexOf(id) !== index)
  assert.deepEqual(duplicates, [], 'SSR 输出中不得出现重复 DOM id：' + duplicates.join(', '))
  const quantityIds = ids.filter(id => /-split-\d+-quantity$/.test(id))
  const typeIds = ids.filter(id => /-split-\d+-type$/.test(id))
  assert.equal(quantityIds.length, 4)
  assert.equal(typeIds.length, 4)
  // 段序号确实进了 id：同一档位（-<档>-split-<段>-quantity）两段的 id 不同。
  const tier0 = quantityIds.filter(id => /-0-split-\d+-quantity$/.test(id))
  assert.equal(tier0.length, 2)
  assert.notEqual(tier0[0], tier0[1])
  // 所有 htmlFor 都能对应到真实存在的 id。
  const forIds = extractForIds(html)
  assert.ok(forIds.length >= 8)
  const missing = forIds.filter(forId => !ids.includes(forId))
  assert.deepEqual(missing, [], 'htmlFor 指向了不存在的 id：' + missing.join(', '))

  // 单档两段同样 id 互不重复，且错误提示经 aria-describedby 关联到带段序号的唯一 id。
  const single = ui.renderGiftCustomerDialogWithSplit()
  const singleIds = extractIds(single)
  assert.deepEqual(singleIds.filter((id, index) => singleIds.indexOf(id) !== index), [])
  // 旧式无段序号的 id（…-split-quantity）不得再出现，否则同档两段会撞车。
  assert.doesNotMatch(single, /\sid="[^"]*split-quantity"/)
  assert.doesNotMatch(single, /\sid="[^"]*split-quantity-error"/)

  const withErrors = ui.renderGiftCustomerDialogSplitSegmentErrors()
  const quantityInput = /id="([^"]+-0-split-0-quantity)"/.exec(withErrors)[1]
  const typeSelect = /id="([^"]+-0-split-1-type)"/.exec(withErrors)[1]
  assert.match(withErrors, new RegExp('id="' + quantityInput + '"[^>]*aria-describedby="' + quantityInput + '-error"'))
  assert.match(withErrors, new RegExp('id="' + typeSelect + '"[^>]*aria-describedby="' + typeSelect + '-error"'))
  assert.match(withErrors, new RegExp('<span class="field-error" id="' + quantityInput + '-error" role="alert">请填写该段数量。</span>'))
  assert.match(withErrors, new RegExp('<span class="field-error" id="' + typeSelect + '-error" role="alert">请选择该段业务类型。</span>'))
  const errorIds = extractIds(withErrors).filter(id => /-error$/.test(id))
  assert.ok(errorIds.includes(quantityInput + '-error'))
  assert.ok(errorIds.includes(typeSelect + '-error'))
})

test('#59 P2 指定客户规则改为「不自动搭赠」跳过隐藏拆分草稿的守卫，报文发 tiers: []', () => {
  // 复现：编辑一条已有拆分档位的客户规则，保留草稿档位再切换为「不自动搭赠」。
  // 此时档位表单隐藏、保存报文发 tiers: []，提交守卫必须与报文同口径，
  // 不被隐藏的草稿档位拦住，否则指定客户规则无法用「不自动搭赠」阻断通用搭赠。
  const savedTier = {
    buy_quantity: 10, gift_product_id: 3, gift_product_name: '模拟商品3',
    gift_quantity: 2, label: '买十送二拆分', repeat: false, max_uses: null,
    split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
  }
  const base = {
    scope: 'customer', customer: { id: '1' }, product: { id: '2' }, enabled: true,
    tiers: [ui.tierToForm(savedTier)],
  }
  const noAuto = { ...base, no_auto_gift: true }
  const tiersMode = { ...base, no_auto_gift: false }
  const readyTypes = { options: [{ value: '正常' }, { value: '赠送' }, { value: '促销' }],
    ready: true, stale: false, loading: false, error: '', degraded: false }
  // 4102 选项为空（ready 但无选项）、降级与加载中都要挡住启用拆分，但不该挡住「不自动搭赠」。
  const emptyTypes = { options: [], ready: true, stale: false, loading: false, error: '', degraded: false }
  const degradedTypes = { options: [], ready: false, stale: false, loading: false,
    degraded: true, error: '请求失败 (500)' }
  const loadingTypes = { options: [], ready: false, loading: true, stale: false, error: '' }

  // 常规校验对两种模式都通过，差别只在拆分守卫上。
  assert.deepEqual(ui.validateGiftForm(noAuto), {})
  assert.deepEqual(ui.validateGiftForm(tiersMode), {})

  // 1) 降级 / 为空 / 加载中：「不自动搭赠」不提交档位，守卫放行。
  for (const status of [degradedTypes, emptyTypes, loadingTypes]) {
    assert.equal(ui.giftSplitEnabledSubmitError(noAuto, status), '')
  }
  // 对照：切回「按本页档位赠送」仍被拦，分别指向停用/改选/稍后重试。
  assert.match(ui.giftSplitEnabledSubmitError(tiersMode, degradedTypes), /不能保存启用拆分的规则/)
  assert.match(ui.giftSplitEnabledSubmitError(tiersMode, emptyTypes), /不在当前有效选项/)
  assert.match(ui.giftSplitEnabledSubmitError(tiersMode, loadingTypes), /正在读取业务类型选项/)

  // 2) 保存报文：no_auto_gift 时确实发 tiers: []，切回档位模式后档位与拆分照常提交。
  assert.deepEqual(ui.giftSubmitTiers(noAuto), [])
  const tiersPayload = ui.giftSubmitTiers(tiersMode)
  assert.equal(tiersPayload.length, 1)
  assert.deepEqual(tiersPayload[0].split, [
    { quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }])
  // 守卫与报文同源：两套弹窗的请求体都走 giftSubmitTiers，判断只看 no_auto_gift。
  const source = readFileSync(new URL('./src/rebate-gift-rules.jsx', import.meta.url), 'utf8')
  assert.equal((source.match(/tiers: giftSubmitTiers\(form\)/g) ?? []).length, 2)
  assert.match(source, /if \(form\?\.no_auto_gift\) return \[\]/)
  // 档位、商品或搭赠安排一变就同步清掉上一轮的拆分守卫错误，避免残留在界面上误导。
  assert.match(source, /key === 'tiers' \|\| key === 'duplicate' \|\| key === 'split_enabled'/)

  // 3) 草稿残留失效历史业务类型值：「不自动搭赠」同样放行，切回档位模式被拦并指向具体档位与段。
  const staleSplit = [{ quantity: 1, business_type: '已失效类型' }, { quantity: 1, business_type: '促销' }]
  const staleNoAuto = { ...noAuto, tiers: [{ ...ui.tierToForm(savedTier), split: ui.splitToForm(staleSplit) }] }
  const staleTiers = { ...staleNoAuto, no_auto_gift: false }
  assert.equal(ui.giftSplitEnabledSubmitError(staleNoAuto, readyTypes), '')
  assert.equal(ui.giftSplitEnabledSubmitError(staleNoAuto, degradedTypes), '')
  assert.match(ui.giftSplitEnabledSubmitError(staleTiers, readyTypes), /档位 1拆分段 1/)
  assert.match(ui.giftSplitEnabledSubmitError(staleTiers, readyTypes), /不在当前有效选项/)
  assert.deepEqual(ui.giftSubmitTiers(staleNoAuto), [])

  // 4) 既有逃生通道不受影响：停用保存仍然放行，所有客户弹窗口径不变。
  assert.equal(ui.giftSplitEnabledSubmitError({ ...noAuto, enabled: false }, degradedTypes), '')
  assert.equal(ui.giftSplitEnabledSubmitError({ ...staleTiers, enabled: false }, degradedTypes), '')
  assert.match(ui.giftSplitEnabledSubmitError({ ...staleTiers,
    scope: 'all', customer: null, no_auto_gift: false }, readyTypes), /不在当前有效选项/)
})

test('#59 P2 「不自动搭赠」弹窗隐藏档位表单与拆分错误，保存按钮不被拆分守卫禁用', () => {
  const html = ui.renderGiftCustomerDialogNoAutoGiftSplitDraft()
  // 档位表单整体隐藏：拆分编辑区与降级重试说明都不出现，改选说明可见。
  assert.match(html, /保存后，该客户购买此商品时不会自动搭赠/)
  assert.doesNotMatch(html, /拆分赠品行/)
  assert.doesNotMatch(html, /业务类型选项暂不可用/)
  // 遗留的拆分守卫错误不再展示，避免误导成「不自动搭赠」也受选项降级限制。
  assert.doesNotMatch(html, /不能保存启用拆分的规则/)
  // 「不自动搭赠」单选选中，保存按钮只有 busy 才禁用，不被隐藏的拆分守卫挡住。
  assert.match(html, /<input type="radio"[^>]*checked=""/)
  assert.match(html, /<button type="submit"[^>]*>保存客户商品搭赠<\/button>/)
  assert.doesNotMatch(html, /<button type="submit"[^>]*disabled/)
})

// ---------- 内置使用手册：静态资源、导航与三类账号 ----------
const manualAdmin = { role: 'admin', staff: true, username: '沈禾', can_manage_rules: true, can_open_order: true,
  can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true,
  can_use_manual_terms: true, can_submit_contract: true, can_lookup_contract: true }
const manualStaff = { role: 'staff', staff: true, username: '林禾', can_manage_rules: false, can_open_order: true }
const manualCustomer = { role: 'customer', staff: false, username: '青谷', can_manage_rules: false, can_open_order: true }
const manualRegistry = await loadManualTopics()
const manualAssets = await loadManualAssets(manualRegistry)
const manualCatalog = identity => manualCatalogFixture(identity, manualRegistry, manualAssets)
const renderManual = (identity, topicId) => ui.renderHelpManual(identity, topicId, manualCatalog(identity))
const runtimeTopics = identity => manualCatalog(identity).topics
const imageSources = html => [...html.matchAll(/<img\b[^>]*\bsrc="([^"]+)"/g)].map(match => match[1])
const withoutComments = html => html.replace(/<!--.*?-->/g, '')
const manualStems = manualRegistry.images.map(image => image.stem)

function assertManualPng(src) {
  assert.match(src, /^\/manual\/[a-z-]+-\d{2}-[a-z]+\.[0-9a-f]{12}\.png$/)
  const content = readFileSync(new URL('./private' + src, import.meta.url))
  assert.ok(content.length > 0)
  assert.deepEqual(content.subarray(0, 8), Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]))
  assert.equal(content.toString('ascii', 12, 16), 'IHDR')
  assert.equal(content.readUInt32BE(16), 1440)
  assert.ok(content.readUInt32BE(20) >= 900)
  assert.equal(content.toString('ascii', content.length - 8, content.length - 4), 'IEND')
  const data = []
  for (let offset = 8; offset < content.length;) {
    const length = content.readUInt32BE(offset)
    assert.ok(offset + length + 12 <= content.length)
    if (content.toString('ascii', offset + 4, offset + 8) === 'IDAT')
      data.push(content.subarray(offset + 8, offset + 8 + length))
    offset += length + 12
  }
  assert.ok(inflateSync(Buffer.concat(data)).length > 0)
}

// SSR 显式注入已裁剪契约响应；图片字节必须只在私有目录。
function assertManualImages(html) {
  const sources = imageSources(html)
  for (const src of sources) {
    assert.match(src, /^\/manual\/[a-z-]+-\d{2}-[a-z]+\.[0-9a-f]{12}\.png$/, src + ' 必须是带 12 位内容哈希的站内路径')
    assert.ok(existsSync(new URL('./private' + src, import.meta.url)), src + ' 必须真实存在于 web/private/manual/')
    assert.equal(existsSync(new URL('./dist' + src, import.meta.url)), false, '公开目录不得有副本')
  }
  return sources
}

test('手册枚举与 SSR 同源，图片内容指纹正确且重建淘汰旧哈希', async () => {
  const run = () => promisify(execFile)(process.execPath, ['build.mjs'], { cwd: new URL('.', import.meta.url) })
  await run()
  const oldAsset = new URL('./private/manual/gift-split-01-entry.000000000000.png', import.meta.url)
  writeFileSync(oldAsset, 'obsolete')
  writeFileSync(new URL('./dist/main.000000000000.js', import.meta.url), 'old inline topic')
  writeFileSync(new URL('./dist/main.000000000000.js.map', import.meta.url), 'old source')
  await run()
  assert.equal(existsSync(oldAsset), false)
  assert.equal(existsSync(new URL('./dist/main.000000000000.js', import.meta.url)), false)
  assert.equal(existsSync(new URL('./dist/main.000000000000.js.map', import.meta.url)), false)
  assert.equal(existsSync(new URL('./dist/manual/', import.meta.url)), false)
  const files = readdirSync(new URL('./private/manual/', import.meta.url)).filter(file => file.endsWith('.png')).sort()
  assert.equal(files.length, manualStems.length)
  const browserBundle = readFileSync(new URL('./dist/' + readdirSync(new URL('./dist/', import.meta.url))
    .find(file => /^main\.[0-9a-f]+\.js$/.test(file)), import.meta.url), 'utf8')
  for (const stem of manualStems) {
    const original = readFileSync(new URL('./assets/manual/' + stem + '.png', import.meta.url))
    const hash = createHash('sha256').update(original).digest('hex').slice(0, 12)
    const src = `/manual/${stem}.${hash}.png`
    assert.ok(files.includes(`${stem}.${hash}.png`))
    assert.deepEqual(readFileSync(new URL('./private' + src, import.meta.url)), original)
    assertManualPng(src)
    assert.equal(browserBundle.includes(src), false, '公共包不能内联图片映射')
    assert.equal(browserBundle.includes(stem), false, '公共包不能内联镜头stem')
  }
  assert.ok(browserBundle.includes('/api/manual'))
  for (const topic of manualRegistry.topics) for (const variant of topic.variants) {
    assert.equal(browserBundle.includes(variant.intro), false, '公共包不能包含手册正文')
    for (const step of variant.steps) {
      assert.equal(browserBundle.includes(step.text), false)
      if (step.image) assert.equal(browserBundle.includes(step.image.alt), false)
    }
  }
})

test('使用手册是侧栏底部独立轻入口，所有登录角色均可见且带书本图标', () => {
  assert.equal(helpPage.key, 'help')
  assert.equal(helpPage.label, '使用手册')
  for (const identity of [manualAdmin, manualStaff, manualCustomer]) {
    assert.equal(canSeeNavItem('help', identity), true)
    assert.ok(!visibleNavigationItems(identity).some(item => item[0] === 'help'))
  }
  for (const html of [ui.renderWorkspaceSidebarDefault(), ui.renderWorkspaceSidebarCustomer()]) {
    assert.match(html, /class="workspace-nav workspace-nav-footer" aria-label="使用手册"/)
    assert.match(html, /aria-label="使用手册"/)
    assert.match(html, /<svg width="18" height="18"[^>]*aria-hidden="true"><path d="M12 5C9/)
  }
  const main = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  assert.match(main, /pageKey === 'help' && <HelpManual identity=\{identity\}/)
  assert.match(main, /<WorkspaceHelpLink/)
})

test('显式选择每个可见专题，逐步检查正文、编号、图片与预览，目录不会输出空组', () => {
  for (const identity of [manualAdmin, manualStaff, manualCustomer,
    { ...manualAdmin, can_open_order: false }, { ...manualStaff, can_open_order: false },
    { ...manualCustomer, can_open_order: false }, { ...manualAdmin, role: 'review_finance', can_manage_rules: false }]) {
    const topics = runtimeTopics(identity)
    validateManualCatalog(manualCatalog(identity))
    for (const topic of topics) {
      const html = withoutComments(renderManual(identity, topic.id))
      assert.match(html, /专题手册/)
      assert.ok(html.includes(topic.title))
      assert.equal((html.match(/class="card manual-step"/g) ?? []).length, topic.steps.length)
      for (const [index, step] of topic.steps.entries()) {
        assert.ok(html.includes(step.title), topic.id + ':' + step.key)
        assert.ok(html.includes(step.text.replaceAll('&', '&amp;').replaceAll('"', '&quot;')), topic.id + ':' + step.key)
        assert.match(html, new RegExp('步骤 ' + (index + 1)))
      }
      const sources = assertManualImages(html)
      assert.equal(sources.length, topic.steps.filter(step => step.image).length)
      sources.forEach(assertManualPng)
      assert.equal((html.match(/aria-haspopup="dialog"/g) ?? []).length, sources.length)
      assert.equal((html.match(/loading="lazy"/g) ?? []).length, Math.max(0, sources.length - 1))
      assertManualText(html.replace(/<[^>]*>/g, ''))
    }
  }
  const split = withoutComments(renderManual(manualAdmin, 'gift-split'))
  for (const label of ['选项同步', '维护入口']) assert.ok(split.includes(label))
  assert.equal((split.match(/class="card manual-step"/g) ?? []).length, 5)
})

test('拆行保留配置五/四步与查看两/一步的精确授权，阶段旧图没有残留引用', () => {
  for (const [identity, count] of [[manualAdmin, 5], [{ ...manualAdmin, can_open_order: false }, 4],
    [manualStaff, 2], [{ ...manualStaff, can_open_order: false }, 1]]) {
    const html = withoutComments(renderManual(identity, 'gift-split'))
    assert.equal((html.match(/class="card manual-step"/g) ?? []).length, count)
    if (!identity.can_manage_rules) assert.doesNotMatch(html, /进入优惠与规则|设置各段|含拆分|选项同步|维护入口|恢复单行|gift-split-0[123]/)
  }
  if (!manualStems.some(stem => stem.startsWith('gift-split-'))) {
    assert.deepEqual(imageSources(renderManual(manualAdmin, 'gift-split')), [])
    for (const stem of manualShotStems('gift-split')) assert.ok(!readdirSync(new URL('./private/manual/', import.meta.url)).some(file => file.startsWith(stem)))
  }
})

test('客户双专题原子替换且无图片和内部字样，无身份只显示安全帮助', () => {
  for (const identity of [manualCustomer, { ...manualAdmin, role: 'customer' }, { staff: false, can_open_order: true }]) {
    for (const topic of runtimeTopics(identity)) {
      const html = withoutComments(renderManual(identity, topic.id))
      assertManualText(html.replace(/<[^>]*>/g, ''), true)
      assert.doesNotMatch(html, /开销售单|订单管理|<img|\/manual\/|gift-split|manual-image-missing/)
      assert.deepEqual(imageSources(html), [])
    }
  }
  const readOnly = runtimeTopics({ ...manualCustomer, can_open_order: false })
  const html = renderManual({ ...manualCustomer, can_open_order: false }, 'customer-buy')
  assert.equal(readOnly.length, 1)
  assert.match(html, /我的订单/)
  assert.doesNotMatch(html, /商品订购|再次订购/)
  for (const identity of [null, undefined, {}, { role: 'staff', staff: false }, { role: 'unknown', staff: true }]) {
    const html = renderManual(identity)
    assert.match(html, /当前没有可显示的内容/)
    assert.doesNotMatch(html, /专题目录|manual-article|<img|\/manual\/|gift-split/)
  }
})

test('整份手册源码、三角色文案与图片预览均不包含禁用词', () => {
  const forbidden = /测试|验收|验证|PASS|作废|清理|demo|mock|演示|模拟|临时/i
  for (const file of ['./src/help-manual.jsx', './manual-assets.mjs'])
    assert.doesNotMatch(readFileSync(new URL(file, import.meta.url), 'utf8'), forbidden)
  for (const identity of [manualAdmin, manualStaff, manualCustomer])
    for (const topic of runtimeTopics(identity)) assertManualText(renderManual(identity, topic.id).replace(/<[^>]*>/g, ''))
  assert.doesNotMatch(ui.renderManualImagePreview(), forbidden)
})

test('手册预览复用可命名原生 Modal，提供关闭、返回按钮和键盘可滚动大图', () => {
  const html = ui.renderManualImagePreview()
  assert.match(html, /<dialog class="rg-dialog manual-preview"[^>]*aria-labelledby=/)
  assert.match(html, /aria-label="关闭弹窗"/)
  assert.match(html, /返回手册/)
  assert.match(html, /按 Esc/)
  assert.match(html, /tabindex="0" role="region" aria-label="大图内容，可滚动查看"/)
  assert.match(html, /适合宽度/)
  assert.match(html, /原始尺寸/)
  for (const src of imageSources(html)) assertManualPng(src)
})

test('矮屏大图预览的中间层按可用高度收缩，不再固定 65svh', () => {
  const css = readFileSync(new URL('./src/ui.css', import.meta.url), 'utf8')
  const rule = selector => new RegExp(selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '\\s*\\{([^}]*)\\}')
    .exec(css)?.[1] ?? ''
  // 固定 65svh 在 390×320 类矮屏下会超出弹窗可用高度，被 overflow: hidden 裁掉且滚不到底。
  assert.doesNotMatch(css, /65svh/)
  const body = rule('.manual-preview .rg-dialog-body')
  assert.match(body, /display: flex/)
  assert.match(body, /flex-direction: column/)
  assert.match(body, /min-block-size: 0/)
  const scroll = rule('.manual-preview-scroll')
  assert.match(scroll, /flex: 1 1 auto/)
  assert.match(scroll, /min-block-size: 0/)
  assert.match(scroll, /overflow: auto/)
})

test('运行时未完成不显示正文；缺映射不猜裸路径，只给安全文字占位', () => {
  for (const identity of [manualAdmin, manualStaff, manualCustomer]) {
    const loading = ui.renderManualLoading(identity)
    assert.match(loading, /正在加载使用说明|aria-busy="true"/)
    assert.doesNotMatch(loading, /专题目录|manual-article|<img|\/manual\/|gift-split/)
  }
  assert.match(ui.renderManualLoading(null), /当前没有可显示的内容/)
  for (const identity of [manualAdmin, manualStaff]) {
    const catalog = manualCatalog(identity)
    catalog.images = {}
    for (const topic of catalog.topics.filter(topic => topic.steps.some(step => step.image))) {
      const html = ui.renderHelpManual(identity, topic.id, catalog)
      assert.equal((html.match(/class="manual-image-missing"/g) ?? []).length, topic.steps.filter(step => step.image).length)
      assert.match(html, /示意图暂不可用，按上方文字步骤操作即可。/)
      assert.doesNotMatch(html, /<img|\/manual\/|aria-haspopup="dialog"/)
      assert.deepEqual(imageSources(html), [])
    }
  }
})

/* ------------------------------------------------------------------ *
 * item 54：侧栏精简、合并页权限矩阵、草稿箱与优惠规则联合配置
 * ------------------------------------------------------------------ */

const liveAdmin = { role: 'admin', staff: true, can_open_order: true, can_manage_rules: true,
  can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true,
  can_use_manual_terms: true, can_submit_contract: true }
const liveLocalAdmin = { role: 'admin', staff: true, can_open_order: false, can_manage_rules: true,
  can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true }
const demoAdmin = { role: 'admin', staff: true, can_open_order: true, can_manage_rules: true,
  can_manage_personnel: true, can_manage_settings: false }
const reviewFinance = { role: 'review_finance', staff: true, can_open_order: true,
  can_view_rebates: true, can_manage_rules: false, can_manage_personnel: false, can_manage_settings: false }
const plainStaff = { role: 'staff', staff: true, can_open_order: true }

const labelsOf = identity => visibleNavigationItems(identity).map(item => item[1])

test('侧栏权限矩阵覆盖全部真实角色与合成 can_* 组合', () => {
  assert.deepEqual(labelsOf(liveAdmin),
    ['开销售单', '订单管理', '客户价格方案', '返利与搭赠查询', '优惠与规则', '系统管理'])
  assert.deepEqual(labelsOf(liveLocalAdmin),
    ['订单管理', '客户价格方案', '返利与搭赠查询', '优惠与规则', '系统管理'])
  assert.deepEqual(labelsOf(demoAdmin),
    ['开销售单', '订单管理', '客户价格方案', '返利与搭赠查询', '优惠与规则', '系统管理'])
  assert.deepEqual(labelsOf(reviewFinance), ['开销售单', '订单管理', '客户价格方案', '返利与搭赠查询'])
  assert.deepEqual(labelsOf(plainStaff), ['开销售单', '订单管理', '客户价格方案', '返利与搭赠查询'])
  assert.deepEqual(labelsOf(customerRole), ['商品订购', '我的订单'])
  // 合成权限位：只有返利、只有智邦设置、双禁、当前视图失权。
  assert.deepEqual(labelsOf({ staff: true, can_view_rebates: true }),
    ['订单管理', '客户价格方案', '返利与搭赠查询'])
  assert.deepEqual(labelsOf({ staff: true, can_manage_settings: true }),
    ['订单管理', '客户价格方案', '返利与搭赠查询', '系统管理'])
  assert.deepEqual(labelsOf({ staff: true }), ['订单管理', '客户价格方案', '返利与搭赠查询'])
  assert.deepEqual(labelsOf({}), ['我的订单'])
  // 菜单可见性不授予服务端权限：这里只校验前端能力映射。
  assert.equal(navigationPages.length, 6)
})

test('合并页 Tab：零/单/双 Tab 与隐藏 Tab 不挂载', () => {
  assert.deepEqual(pageTabs('reports', liveAdmin).map(tab => tab.key), ['rebates', 'gifts'])
  assert.deepEqual(pageTabs('reports', plainStaff).map(tab => tab.key), ['gifts'])
  assert.deepEqual(pageTabs('reports', { staff: false }), [])
  assert.deepEqual(pageTabs('policies', liveAdmin).map(tab => tab.key), ['overview', 'customer', 'general', 'freight'])
  assert.deepEqual(pageTabs('policies', plainStaff), [])
  assert.deepEqual(pageTabs('system', demoAdmin).map(tab => tab.key), ['personnel'])
  assert.deepEqual(pageTabs('system', { staff: true, can_manage_settings: true }).map(tab => tab.key), ['settings'])
  assert.deepEqual(pageTabs('system', { staff: true }), [])
  assert.deepEqual(pageTabs('orders', customerRole), [])

  // 当前 Tab 失权 → 首个可用 Tab；零个可用 → null（父页退出）。
  assert.equal(resolveTab('reports', 'rebates', plainStaff), 'gifts')
  assert.equal(resolveTab('system', 'settings', demoAdmin), 'personnel')
  assert.equal(resolveTab('system', 'personnel', { staff: true }), null)
  // 单 Tab 合并页直接用该视图名做标题，双 Tab 用页面名。
  assert.equal(pageTitle('reports', plainStaff, 'gifts'), '搭赠查询')
  assert.equal(pageTitle('reports', liveAdmin, 'rebates'), '返利与搭赠查询')
  assert.equal(pageTitle('system', demoAdmin, 'personnel'), '人员管理')
  assert.equal(pageTitle('new', customerRole), '商品订购')

  // 未知 / 失权页面回退首个可用业务页，优先开单，其次订单。
  assert.equal(resolvePage('does-not-exist', liveAdmin), 'new')
  assert.equal(resolvePage('drafts', liveAdmin), 'new')
  assert.equal(resolvePage('policies', plainStaff), 'new')
  assert.equal(resolvePage('policies', { staff: true }), 'orders')

  // 隐藏 Tab 的内容不渲染：只有「搭赠查询」的员工看不到「月度返利」。
  const reportStaff = ui.renderWorkspaceFor(plainStaff, 'reports', 'gifts')
  assert.match(reportStaff, /赠品查询筛选/)
  assert.doesNotMatch(reportStaff, /月度返利筛选/)
  assert.doesNotMatch(reportStaff, /role="tablist" aria-label="返利与搭赠查询"/)
  // 双 Tab：两个 Tab 都出现，只挂载当前 Tab。
  const reportAdmin = ui.renderWorkspaceFor(liveAdmin, 'reports', 'rebates')
  assert.match(reportAdmin, /role="tab" id="reports-tab-rebates"/)
  assert.match(reportAdmin, /role="tab" id="reports-tab-gifts"/)
  assert.match(reportAdmin, /月度返利筛选/)
  assert.doesNotMatch(reportAdmin, /赠品查询筛选/)
  // 系统管理双 Tab 只挂当前视图，隐藏的人员管理不请求也不渲染。
  const systemSettings = ui.renderWorkspaceFor(liveAdmin, 'system', 'settings')
  assert.match(systemSettings, /智邦设置|智邦连接/)
  assert.doesNotMatch(systemSettings, /角色与权限/)
  const systemPersonnel = ui.renderWorkspaceFor(liveAdmin, 'system', 'personnel')
  assert.match(systemPersonnel, /角色与权限/)
  assert.doesNotMatch(systemPersonnel, /测试连接/)
  // 零个可用 Tab 的保护页直接把内容清空，不挂载任何子页面。
  const policiesDenied = ui.renderWorkspaceFor(plainStaff)
  assert.doesNotMatch(policiesDenied, /按客户配置/)
})

test('开单页右上角草稿箱严格门控 staff && can_open_order', () => {
  const staffNew = ui.renderWorkspaceFor(plainStaff, 'new')
  assert.match(staffNew, /class="button secondary draft-box-trigger"/)
  assert.match(staffNew, /草稿箱/)
  // Live 本地管理员没有开单与草稿权限：默认落在订单管理，不发草稿列表请求。
  const localAdmin = ui.renderWorkspaceFor(liveLocalAdmin)
  assert.match(localAdmin, /<h1[^>]*id="page-title"[^>]*>订单管理<\/h1>/)
  assert.doesNotMatch(localAdmin, /draft-box-trigger/)
  const customer = ui.renderWorkspaceFor(customerRole, 'new')
  assert.match(customer, /<h1[^>]*id="page-title"[^>]*>商品订购<\/h1>/)
  assert.doesNotMatch(customer, /draft-box-trigger/)
  // 只有 can_open_order、没有 staff 的合成账号同样不能碰草稿。
  const outsider = ui.renderWorkspaceFor({ staff: false, can_open_order: true }, 'new')
  assert.doesNotMatch(outsider, /draft-box-trigger/)

  assert.equal(ui.draftCountText(null), '草稿箱')
  assert.equal(ui.draftCountText(0), '草稿箱 (0)')
  assert.equal(ui.draftCountText(3), '草稿箱 (3)')
  assert.equal(ui.draftBoxSummary({ drafts: null, error: '', loading: true }), '正在读取草稿…')
  assert.equal(ui.draftBoxSummary({ drafts: [], error: '', loading: false }), '草稿箱中有 0 份草稿')
  assert.equal(ui.draftBoxSummary({ drafts: null, error: '请求失败 (500)', loading: false }),
    '草稿读取失败：请求失败 (500)')
})

test('草稿箱独立展示空/加载/错误重试与行操作', () => {
  const loading = ui.renderDraftListFor({ drafts: null, loading: true })
  assert.match(loading, /正在读取草稿/)
  const failed = ui.renderDraftListFor({ drafts: null, error: '请求失败 (500)' })
  assert.match(failed, /请求失败 \(500\)/)
  assert.match(failed, /<button[^>]*>重试<\/button>/)
  const empty = ui.renderDraftListFor({ drafts: [] })
  assert.match(empty, /草稿箱是空的/)
  const list = ui.renderDraftListFor({ drafts: [
    { id: 'draft-1', revision: 2, customer_name: '禾川商贸', item_count: 3,
      updated_at: '2026-12-08T10:30:00+08:00' },
    { id: 'draft-2', revision: 1, customer_name: '', item_count: 1,
      updated_at: '2026-12-09T09:00:00+08:00' },
  ] })
  assert.match(list, /禾川商贸/)
  assert.match(list, /2026-12-08 10:30:00/)
  assert.match(list, /未选客户/)
  assert.match(list, /继续编辑/)
  assert.match(list, />删除<\/button>/)
  assert.match(list, /<caption class="visually-hidden">我的草稿<\/caption>/)
  // 弹窗标题跟数量同步；数量未知时不冒充 0。
  assert.match(ui.renderDraftBoxFor({ count: 3, drafts: [] }), /草稿箱 \(3\)/)
  assert.match(ui.renderDraftBoxFor({ count: null, drafts: null }), /草稿箱/)
})

test('优惠与规则：全部商品、多返利种类、联合保存 payload', () => {
  const saved = ui.rebateDraftFromRule({ id: 11, type_id: 1, rate_bps: 150,
    per_unit_cents: null, enabled: true, starts_on: null, ends_on: null, version: 3,
    updated_at: '2026-12-01T10:00:00+08:00' })
  // 未改动 → 不发请求。
  assert.equal(ui.buildPolicyPayload({ productId: 2, drafts: [saved] }).empty, true)
  // 比例改动 → save + expected 乐观锁。
  const changed = { ...saved, value: '2.5' }
  const changePayload = ui.buildPolicyPayload({ productId: 2, drafts: [changed] })
  assert.deepEqual(changePayload.body, {
    product_id: 2,
    rebates: [{ type_id: 1, op: 'save',
      expected: { id: 11, version: 3, updated_at: '2026-12-01T10:00:00+08:00' },
      value: { rate_bps: 250, per_unit_cents: null, enabled: true, starts_on: null, ends_on: null } }],
  })
  // 同商品不同返利种类并存；新增条目 expected 为 null，不发送任何单位键。
  const perUnit = { ...ui.blankRebateDraft(2, 1), method: 'unit', value: '5.00' }
  const twoRows = ui.buildPolicyPayload({ productId: 2, drafts: [saved, perUnit] })
  assert.equal(twoRows.body.rebates.length, 1)
  assert.deepEqual(twoRows.body.rebates[0], {
    type_id: 2, op: 'save', expected: null,
    value: { rate_bps: 0, per_unit_cents: 500, enabled: true, starts_on: null, ends_on: null },
  })
  // 全部商品返利：product_id 为 null 且只有正常返利。
  const all = ui.buildPolicyPayload({ productId: null, drafts: [
    { ...ui.blankRebateDraft(1, 0), value: '1.5' }] })
  assert.equal(all.body.product_id, null)
  assert.equal(Object.hasOwn(all.body.rebates[0], 'unit_id'), false)
  // 删除必须携带已读版本。
  const deletePayload = ui.buildPolicyPayload({ productId: 2, drafts: [],
    deleted: [{ id: 12, type_id: 2, version: 2, updated_at: '2026-12-01T10:00:00+08:00' }] })
  assert.deepEqual(deletePayload.body.rebates, [{ type_id: 2, op: 'delete',
    expected: { id: 12, version: 2, updated_at: '2026-12-01T10:00:00+08:00' } }])
  // 重复坐标与非法值就地报错。
  const duplicate = ui.buildPolicyPayload({ productId: 2, drafts: [
    { ...ui.blankRebateDraft(1, 0), value: '1' }, { ...ui.blankRebateDraft(1, 1), value: '2' }] })
  assert.match(duplicate.errors['draft:new-1'], /同一返利种类只能设置一条/)
  assert.ok(ui.duplicateRebateCoordinates([{ type_id: '1' }, { type_id: 1 }])
    .has(ui.rebateCoordinate(1)))
  const invalid = ui.buildPolicyPayload({ productId: 2, drafts: [{ ...ui.blankRebateDraft(1, 0), value: '150' }] })
  assert.match(invalid.errors['draft:new-0'], /0 到 100/)
  assert.match(ui.validateRebateDraft({ method: 'unit', value: '-1' }).value, /不能小于 0/)
  // 与后端 checked_rebate 的边界对齐：每主单位返利 0 元至 10000 元。
  assert.equal(ui.validateRebateDraft({ method: 'unit', value: '10000' }).value, undefined)
  assert.match(ui.validateRebateDraft({ method: 'unit', value: '10000.01' }).value, /0 至 10000 元/)
})

test('联合保存：搭赠 #59 防退化与运费折叠口径', () => {
  const baselineGift = { id: 21, version: 4, updated_at: '2026-12-01T10:00:00+08:00',
    enabled: true, starts_on: null, ends_on: null, no_auto_gift: false,
    tiers: [{ buy_quantity: 10, gift_product_id: 3,
      gift_quantity: 2, label: '买十送二', repeat: false, max_uses: null,
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] }] }
  const form = ui.giftFormFromRule(baselineGift)
  assert.equal(ui.giftSignature(form), ui.giftSignature(ui.giftFormFromRule(baselineGift)))
  // 未改动 → 不提交搭赠。
  const unchanged = ui.buildPolicyPayload({ productId: 2, drafts: [], gift: { ...form, splitTypes:
    { ready: true, options: [{ value: '赠送' }, { value: '促销' }], loading: false, error: '' } },
  giftBaseline: baselineGift })
  assert.equal(unchanged.body.gift, undefined)
  // 「不自动搭赠」提交 tiers: []。
  const noAuto = ui.buildPolicyPayload({ productId: 2, drafts: [],
    gift: { ...form, no_auto_gift: true }, giftBaseline: baselineGift })
  assert.equal(noAuto.body.gift.op, 'save')
  assert.deepEqual(noAuto.body.gift.value.tiers, [])
  assert.equal(noAuto.body.gift.value.no_auto_gift, true)
  // 未改动的搭赠段即使选项降级也不挡住同批保存（放行）。
  assert.equal(ui.buildPolicyPayload({ productId: 2, drafts: [], gift: { ...form, splitTypes:
    { ready: false, options: [], loading: false, error: '请求失败 (500)' } },
  giftBaseline: baselineGift }).errors.gift, undefined)
  // 启用态含拆分且确有改动：选项降级/为空/失效值拦截；停用放行。
  const degraded = ui.buildPolicyPayload({ productId: 2, drafts: [], gift: { ...form, tiers: [
    { ...form.tiers[0], label: '买十送二（改）', split: [...form.tiers[0].split] }],
    splitTypes: { ready: false, options: [], loading: false, error: '请求失败 (500)' } }, giftBaseline: baselineGift })
  assert.match(degraded.errors.gift, /业务类型选项暂不可用/)
  const disabledRule = { ...form, enabled: false, splitTypes: { ready: false, options: [], loading: false, error: '' } }
  assert.equal(ui.buildPolicyPayload({ productId: 2, drafts: [], gift: disabledRule,
    giftBaseline: baselineGift }).errors.gift, undefined)
  // 拆分结构校验：段数不足或合计不符仍要拦。
  const brokenSplit = { ...form, tiers: [{ ...form.tiers[0], split: [{ quantity: '0', business_type: '赠送' }] }],
    splitTypes: { ready: true, options: [{ value: '赠送' }, { value: '促销' }], loading: false, error: '' } }
  assert.match(ui.buildPolicyPayload({ productId: 2, drafts: [], gift: brokenSplit,
    giftBaseline: baselineGift }).errors.gift, /段数量合计须为 1 到 100000/)
  // 运费：折叠只影响显示；未改/空值不写，明确 0 即使折叠也写有效零价。
  const freightBase = { product: { unit_cents: 120, revision: 1 } }
  assert.deepEqual(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '2.00' },
    freightBaseline: freightBase }).body.freights, [{ expected_revision: 1, expected_unit_cents: 120, unit_cents: 200 }])
  assert.equal(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '1.20' },
    freightBaseline: freightBase }).body.freights, undefined)
  assert.equal(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '' },
    freightBaseline: freightBase }).body.freights, undefined)
  assert.deepEqual(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '0' },
    freightBaseline: freightBase }).body.freights, [{ expected_revision: 1, expected_unit_cents: 120, unit_cents: 0 }])
  assert.deepEqual(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '0' },
    freightBaseline: {} }).body.freights, [{ expected_revision: null, expected_unit_cents: null, unit_cents: 0 }])
  assert.match(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '1.234' },
    freightBaseline: {} }).errors['freight:product'], /最多两位小数/)
  // 与后端 0..=1_000_000 分边界对齐。
  assert.equal(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '10000' },
    freightBaseline: {} }).errors['freight:product'], undefined)
  assert.match(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '10000.01' },
    freightBaseline: {} }).errors['freight:product'], /0 至 10000 元/)
  assert.equal(ui.parseMoneyCents('0'), 0)
  assert.equal(ui.parseMoneyCents('1.2'), 120)
})

test('联合保存 JSON 契约：expected 显式可空，档位与拆分只发送白名单字段', () => {
  const stamp = { id: 11, version: 3, updated_at: '2026-12-01T10:00:00+08:00' }
  const rebateRule = { ...stamp, type_id: 1, rate_bps: 100,
    per_unit_cents: null, enabled: true }
  const giftStamp = { ...stamp, id: 21 }
  const giftRule = { ...giftStamp, no_auto_gift: false, enabled: true,
    tiers: [{ buy_quantity: 10, gift_product_id: 3,
      gift_quantity: 2, label: '买十送二', repeat: false, max_uses: null,
      split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] }] }
  const form = ui.giftFormFromRule(giftRule)
  const gift = { ...form, tiers: form.tiers.map(tier => ({ ...tier, label: '买十送二（改）',
    unknown_tier: '仅用于界面的状态',
    split: tier.split.map(segment => ({ ...segment, unknown_split: '仅用于界面的状态' })) })),
    splitTypes: { ready: true, options: [{ value: '赠送' }, { value: '促销' }], loading: false, error: '' } }
  // 按真实 JSON 请求检查：undefined 会被省略，不能冒充显式 null。
  const wire = input => {
    const built = ui.buildPolicyPayload(input)
    assert.deepEqual(built.errors, {})
    return JSON.parse(JSON.stringify(built.body))
  }
  const created = wire({ productId: 2, drafts: [{ ...ui.blankRebateDraft(), value: '2' }],
    gift, freight: { product: '1.00' }, freightBaseline: {} })
  assert.equal(created.rebates[0].expected, null)
  assert.equal(created.gift.expected, null)
  assert.deepEqual(created.freights, [{ expected_revision: null, expected_unit_cents: null, unit_cents: 100 }])
  assert.deepEqual(created.gift.value.tiers, [{
    buy_quantity: 10, gift_product_id: 3,
    gift_quantity: 2, label: '买十送二（改）', repeat: false, max_uses: null,
    split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
  }])
  const updated = wire({ productId: 2,
    drafts: [{ ...ui.rebateDraftFromRule(rebateRule), value: '2' }], gift, giftBaseline: giftRule,
    freight: { product: '1.00' }, freightBaseline: { product: { unit_cents: 0, revision: 1 } } })
  assert.deepEqual(updated.rebates[0].expected, stamp)
  assert.deepEqual(updated.gift.expected, giftStamp)
  assert.deepEqual(updated.freights, [{ expected_revision: 1, expected_unit_cents: 0, unit_cents: 100 }])
  assert.deepEqual(updated.gift.value.tiers, created.gift.value.tiers)
  const deleted = wire({ productId: 2, deleted: [rebateRule], giftDeleted: true, giftBaseline: giftRule })
  assert.deepEqual(deleted.rebates[0], { type_id: 1, op: 'delete', expected: stamp })
  assert.deepEqual(deleted.gift, { op: 'delete', expected: giftStamp })
  const noAuto = wire({ productId: 2, gift: { ...gift, no_auto_gift: true } })
  assert.equal(noAuto.gift.expected, null)
  assert.deepEqual(noAuto.gift.value.tiers, [])
  const unsplit = wire({ productId: 2, gift: { ...gift,
    tiers: gift.tiers.map(tier => ({ ...tier, split: [{ quantity: '2', business_type: '赠送' }] })) } })
  assert.deepEqual(unsplit.gift.value.tiers[0].split, [{ quantity: 2, business_type: '赠送' }])
  assert.equal(Object.hasOwn(unsplit.gift.value.tiers[0], 'unknown_tier'), false)
})

test('联合保存：200 权威行回填、400 path 就地错误与 409 差异', () => {
  const drafts = [
    { ...ui.rebateDraftFromRule({ id: 11, type_id: 1, rate_bps: 150,
      enabled: true, version: 3, updated_at: '2026-12-01T10:00:00+08:00' }), value: '2' },
    { ...ui.blankRebateDraft(2, 1), method: 'unit', value: '5' },
  ]
  const applied = ui.applyRebateResponse(drafts, [
    { type_id: 1, rule: { id: 11, type_id: 1, rate_bps: 200,
      enabled: true, version: 4, updated_at: '2026-12-02T10:00:00+08:00', starts_on: null, ends_on: null } },
    { type_id: 2, rule: { id: 77, type_id: 2, rate_bps: 0,
      per_unit_cents: 500, enabled: true, version: 1, updated_at: '2026-12-02T10:00:00+08:00' } },
  ])
  assert.equal(applied.drafts[0].rule.version, 4)
  assert.equal(applied.drafts[0].uid, drafts[0].uid)
  assert.equal(applied.drafts[1].rule.id, 77)
  // 删除成功的条目从删除列表移除。
  const cleanup = ui.applyRebateResponse([], [
    { type_id: 2, rule: null },
  ], [{ id: 12, type_id: 2, version: 2, updated_at: 'x' }])
  assert.deepEqual(cleanup.deleted, [])

  // 400 局部错误按 path 定位。
  const giftError = Object.assign(new Error('档位名称不能为空'), { status: 400, path: 'gift' })
  assert.deepEqual(ui.policyPathError(giftError), { key: 'gift', message: '档位名称不能为空' })
  const rowError = Object.assign(new Error('返利比例需在 0 到 100 之间'), { status: 400, path: 'rebates.1' })
  assert.equal(ui.policyPathError(rowError).key, 'rebates.1')
  assert.deepEqual(ui.policyPathError(new Error('boom')), { key: '', message: 'boom' })
  assert.deepEqual(ui.policyPathError(Object.assign(new Error('x'), { path: 'something' })).key, '')

  // 409：本地表单保留，差异按版本列出。
  const diffs = ui.conflictDiffText(
    [{ ...ui.rebateDraftFromRule({ id: 11, type_id: 1, rate_bps: 150, enabled: true,
      version: 3, updated_at: '2026-12-01T10:00:00+08:00' }) }],
    [], { id: 21, version: 4, updated_at: '2026-12-01T10:00:00+08:00' },
    { rebates: [{ type_id: 1, version: 5, updated_at: '2026-12-03T10:00:00+08:00' }],
      gift: { version: 6, updated_at: '2026-12-03T10:00:00+08:00' } })
  assert.equal(diffs.length, 2)
  assert.match(diffs[0], /本地基线 v3，服务端最新 v5/)
  assert.match(diffs[1], /客户商品搭赠：本地基线 v4，服务端最新 v6/)
  assert.equal(ui.conflictDiffText([], [], null, {}).length, 0)
  assert.equal(ui.ruleStateText(null), '无规则')
  assert.equal(ui.ruleStateText({ enabled: false }), '已停用')
  assert.equal(ui.ruleStateText({ enabled: true, starts_on: '2999-01-01' }), '未生效或已到期')
})

test('每商品一行，按商品主单位展示返利、搭赠与运费', () => {
  const row = ui.renderPolicyGridRow()
  assert.match(row, /红糖馒头.+P002 · 400g/)
  assert.match(row, /商品主单位：<!-- -->件/)
  assert.match(row, /aria-label="红糖馒头 正常返利（%）"[^>]*value="1.5"/)
  assert.equal(row.match(/class="policy-unit-row"/g).length, 1)
  assert.equal(row.match(/aria-label="保存本商品/g).length, 1)
  assert.equal(row.match(/aria-label="红糖馒头 备注"/g).length, 1)
  assert.equal(row.match(/aria-label="红糖馒头 件 每主单位运费（元）"/g).length, 1)
  assert.match(row, /aria-label="红糖馒头 件 每主单位运费（元）"[^>]*value="0.00"/)
  assert.match(row, /aria-label="红糖馒头 搭赠购买数量"/)
  assert.doesNotMatch(row, /全部单位|任意单位|购买单位|赠品单位|单位选择/)
  const fresh = ui.renderPolicyGridRow({ unconfigured: true })
  assert.match(fresh, /商品主单位：<!-- -->件/)
  assert.match(fresh, /正常返利（元\/件）"[^>]*value=""/)
  assert.match(fresh, /搭赠购买数量/)
  assert.equal(fresh.match(/class="policy-unit-row"/g).length, 1)
  assert.doesNotMatch(fresh, /全部单位|任意单位|购买单位|赠品单位/)
  const remarkOnly = ui.renderPolicyGridRow({ unconfigured: true, freight: {},
    remark: { customer_id: 1, product_id: 2, remark: '季度结算', version: 'v1' } })
  assert.match(remarkOnly, /<textarea[^>]*aria-label="红糖馒头 备注"[^>]*aria-describedby="contract-remark-hint"[^>]*>季度结算<\/textarea>/)
  assert.match(remarkOnly, /已设备注/)
  assert.doesNotMatch(remarkOnly, /移除空商品/)
  const open = ui.renderPolicyGridRow({ expanded: true })
  assert.match(open, /aria-controls="policy-item-2-details"/)
  assert.match(open, /aria-label="红糖馒头 件 每主单位运费（元）"/)
  assert.match(ui.renderPolicyGridRow({ complex: true }), /2 条 · 详情/)
  assert.match(ui.renderPolicyGridRow({ complex: true }), /1 档 · 含拆分/)
  assert.match(ui.renderProductPolicyEditor(null, undefined, []), /<option value="2" selected="">陈列费<\/option>/)
  const entries = ui.customerPolicyEntries({ customerId: 1,
    rebateRows: [
      { id: 11, scope: 'customer_all', customer_id: 1, rate_bps: 100, enabled: true },
      { id: 12, scope: 'customer_product', customer_id: 1, product_id: 2, product_name: '红糖馒头',
        type_id: 2, rate_bps: 0, per_unit_cents: 500, enabled: true },
      { id: 13, scope: 'customer_product', customer_id: 2, product_id: 9 },
    ],
    giftRows: [{ id: 21, customer_id: 1, product_id: 2, product_name: '红糖馒头', no_auto_gift: true, enabled: true }] })
  assert.deepEqual(entries.map(entry => entry.entryKind), ['all', 'product', 'gift'])
  assert.deepEqual(ui.customerPolicyEntries({ customerId: null }), [])

  const editor = ui.renderProductPolicyEditor()
  const rebatePanel = /<section[^>]*aria-label="指定商品返利"[^>]*>(.*?)<\/section>/.exec(editor)?.[1]
  assert.ok(rebatePanel)
  assert.deepEqual([...rebatePanel.matchAll(/class="rg-tier-head"><h3>([^<]+)<\/h3>/g)].map(match => match[1]),
    ['正常返利', '陈列费'])
  assert.match(editor, /按主单位定额/)
  assert.doesNotMatch(editor, /全部单位|单位 368|购买单位|赠品单位/)
  // 已存坐标锁定、可显式删除。
  assert.match(editor, /<select id="rebate-type-0" disabled=""><option value="1" selected="">正常返利/)
  assert.match(editor, /删除这条返利/)
  // #59 拆分口径可见：含拆分摘要、每档/段说明。
  assert.match(editor, /赠品段明细/)
  assert.match(editor, /单段为原赠送/)
  assert.match(editor, /档位 1/)
  assert.match(editor, /「不自动搭赠」会关闭该客户此商品的自动搭赠；「停用规则」保留原档位并退出计算。/)
  assert.doesNotMatch(editor, /tiers:\s*\[\]/)
  // 运费默认折叠，标题摘要来自精确读数；展开才可编辑，0 也是有效值。
  assert.match(editor, /每主单位运费/)
  assert.match(editor, /已保存 ¥0\.00\/件/)
  assert.match(editor, /到「客户商品运费」删除规则或采纳手动录入/)
  // 规则来源摘要：客户类别、客户全部商品、商品通用搭赠与状态文案。
  assert.match(editor, /客户类别返利/)
  assert.match(editor, /餐饮渠道/)
  assert.match(editor, /客户全部商品返利/)
  assert.match(editor, /商品通用搭赠/)
  assert.match(ui.renderPolicySourceSummary(), /生效中|无规则/)
  // 全部商品编辑只有一个正常返利比例，含启停/有效期/删除。
  const all = ui.renderAllProductsEditor()
  assert.match(all, /全部商品返利/)
  assert.match(all, /返利比例（%）/)
  assert.match(all, /删除这条全部商品返利/)
  assert.match(ui.renderCustomerPoliciesTab(), /role="tab" id="policies-tab-customer"/)
  assert.match(ui.renderCustomerPoliciesTab(), /按客户配置/)
})

test('通用规则并列客户类别返利与通用商品搭赠，并提供客户跳转', () => {
  const general = ui.renderGeneralPolicy()
  assert.match(general, /按客户类别设置返利/)
  assert.match(general, /面向所有客户的商品搭赠/)
  // 列表行带「按客户配置」入口，点后跳到按客户配置并带商品。
  assert.match(readFileSync(new URL('./src/rebate-gift-rules.jsx', import.meta.url), 'utf8'),
    /onOpenCustomerPolicy\(rule\.product_id/)
  assert.match(renderManual(manualAdmin, 'gift-split'), /优惠与规则/)
})

test('批量停用删除只在按客户配置页暴露，超限有提示且失败显示真实原因', () => {
  const customerSource = readFileSync(new URL('./src/customer-policies.jsx', import.meta.url), 'utf8')
  const rulesSource = readFileSync(new URL('./src/rebate-gift-rules.jsx', import.meta.url), 'utf8')
  assert.match(customerSource, /<BulkRules kind="rebate"/)
  assert.match(customerSource, /<BulkRules kind="gift"/)
  assert.doesNotMatch(rulesSource, /<BulkRules/)
  assert.match(rulesSource, /一次最多批量操作 500 条规则/)
  assert.match(rulesSource, /data\.error \|\| data\.message/)
  const manualSource = readFileSync(new URL('./src/manual/topics/rebate-rules.js', import.meta.url), 'utf8')
  assert.match(manualSource, /入口在「按客户配置」/)
  assert.match(manualSource, /最多 500 条/)
  assert.match(manualSource, /批量删除有单独二次确认/)
  assert.match(manualSource, /不含运费、默认赠品或已提交订单快照/)
})

test('普通页零 Tab 是正常状态，不会被合并页失权逻辑踢回默认页', () => {
  // 只有声明 Tab 的合并页才需要「零可用 Tab → 退出父页」。
  assert.equal(ui.pageDeclaresTabs('orders'), false)
  assert.equal(ui.pageDeclaresTabs('price-schemes'), false)
  assert.equal(ui.pageDeclaresTabs('new'), false)
  assert.equal(ui.pageDeclaresTabs('help'), false)
  assert.equal(ui.pageDeclaresTabs('reports'), true)
  assert.equal(ui.pageDeclaresTabs('system'), true)
  assert.equal(ui.pageDeclaresTabs('policies'), true)
  // 订单管理、价格方案与客户「我的订单」在 SSR 中直接渲染自身内容，不是开单页。
  const orders = ui.renderWorkspaceFor(liveAdmin, 'orders')
  assert.match(orders, /<h1[^>]*id="page-title"[^>]*>订单管理<\/h1>/)
  assert.match(orders, /订单列表|还没有订单|订单管理/)
  const schemes = ui.renderWorkspaceFor(liveAdmin, 'price-schemes')
  assert.match(schemes, /<h1[^>]*id="page-title"[^>]*>客户价格方案<\/h1>/)
  assert.doesNotMatch(schemes, /<h1[^>]*id="page-title"[^>]*>开销售单<\/h1>/)
  const customerOrders = ui.renderWorkspaceFor(customerRole, 'orders')
  assert.match(customerOrders, /<h1[^>]*id="page-title"[^>]*>我的订单<\/h1>/)
})

test('草稿每次恢复都有独立编辑实例键，同一草稿 ID 重开也会重建', () => {
  const draft = { id: 'draft-1', revision: 'rev-2' }
  assert.equal(ui.draftEditorKey(draft, 1), 'draft-draft-1-1')
  assert.notEqual(ui.draftEditorKey(draft, 1), ui.draftEditorKey(draft, 2))
})

test('会话刷新单飞：并发 403 共享一次请求，结束后重试可再次发起', async () => {
  const run = ui.createSingleFlight()
  let calls = 0
  let release
  const gate = new Promise(resolve => { release = resolve })
  const task = () => { calls += 1; return gate.then(() => 'ok') }
  const first = run(task)
  const second = run(task)
  assert.equal(first, second)
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(calls, 1)
  release()
  assert.equal(await first, 'ok')
  const third = run(() => { calls += 1; return Promise.resolve('again') })
  assert.notEqual(third, first)
  assert.equal(await third, 'again')
  assert.equal(calls, 2)
})

test('联合配置 409/断线逐项核对：已落库、冲突、服务端已删除与运费 0', () => {
  const baseline = { id: 11, scope: 'customer_product', customer_id: 1, product_id: 2, type_id: 1,
    rate_bps: 150, per_unit_cents: null, enabled: true, starts_on: null, ends_on: null,
    version: 3, updated_at: '2026-12-01T10:00:00+08:00' }
  const savedDraft = { ...ui.rebateDraftFromRule(baseline), value: '7.25' }
  const savedServer = { ...baseline, rate_bps: 725, version: 4, updated_at: '2026-12-02T10:00:00+08:00' }
  assert.equal(ui.policyConflictItems({ drafts: [savedDraft], serverRebates: [savedServer] })[0].state, 'saved')
  const conflictServer = { ...baseline, rate_bps: 500, version: 4, updated_at: '2026-12-02T10:00:00+08:00' }
  const conflict = ui.policyConflictItems({ drafts: [savedDraft], serverRebates: [conflictServer] })
  assert.equal(conflict[0].state, 'conflict')
  assert.match(conflict[0].detail, /最新 v4/)
  const gone = ui.policyConflictItems({ drafts: [savedDraft], serverRebates: [] })
  assert.equal(gone[0].state, 'gone')
  // 新增行：没有记录是待新增，服务端已有同值算已落库。
  const newDraft = { ...ui.blankRebateDraft(2, 0), method: 'unit', value: '5.00' }
  assert.equal(ui.policyConflictItems({ drafts: [newDraft], serverRebates: [] })[0].state, 'new')
  const newServer = { ...baseline, id: 77, type_id: 2, rate_bps: 0, per_unit_cents: 500,
    version: 1, updated_at: '2026-12-02T10:00:00+08:00' }
  assert.equal(ui.policyConflictItems({ drafts: [newDraft], serverRebates: [newServer] })[0].state, 'saved')
  // 删除：服务端已没有 = 已落库；版本变化 = 需先采用基线。
  const deleted = { ...baseline }
  assert.equal(ui.policyConflictItems({ drafts: [], deleted: [deleted], serverRebates: [] })[0].state, 'saved')
  assert.equal(ui.policyConflictItems({ drafts: [], deleted: [deleted], serverRebates: [deleted] })[0].state, 'pending')
  assert.equal(ui.policyConflictItems({ drafts: [], deleted: [deleted],
    serverRebates: [{ ...baseline, version: 5 }] })[0].state, 'conflict')
  // 运费：输入 0 且服务端已落库 0 算已保存；服务端仍 120 是冲突。
  const freightZero = { product: '0' }
  assert.equal(ui.policyConflictItems({ freight: freightZero, freightBaseline: { product: { unit_cents: 120, revision: 1 } },
    serverFreight: { product: { unit_cents: 0, revision: 2 } } })[0].state, 'saved')
  assert.equal(ui.policyConflictItems({ freight: freightZero, freightBaseline: { product: { unit_cents: 120, revision: 1 } },
    serverFreight: { product: { unit_cents: 120, revision: 2 } } })[0].state, 'conflict')
  // 搭赠删除：服务端 null 是已落库。
  const giftBase = { id: 21, version: 4, updated_at: '2026-12-01T10:00:00+08:00', no_auto_gift: false,
    enabled: true, starts_on: null, ends_on: null, tiers: [] }
  assert.equal(ui.policyConflictItems({ drafts: [], gift: ui.giftFormFromRule(giftBase),
    giftBaseline: giftBase, giftDeleted: true, serverGift: null })[0].state, 'saved')
})

test('返利 400 的 rebates.N 按请求序号映射回稳定行/删除项', () => {
  const unchanged = ui.rebateDraftFromRule({ id: 31, type_id: 1, rate_bps: 150,
    enabled: true, starts_on: null, ends_on: null, version: 1,
    updated_at: '2026-12-01T10:00:00+08:00' })
  const changed = { ...ui.rebateDraftFromRule({ id: 32, type_id: 2, rate_bps: 0,
    per_unit_cents: 500, enabled: true, starts_on: null, ends_on: null, version: 1,
    updated_at: '2026-12-01T10:00:00+08:00' }), value: '6.00' }
  const deleting = { id: 33, type_id: 3, rate_bps: 100, enabled: true,
    version: 2, updated_at: '2026-12-01T10:00:00+08:00' }
  const built = ui.buildPolicyPayload({ productId: 2, drafts: [unchanged, changed], deleted: [deleting] })
  assert.deepEqual(built.targets, [
    { kind: 'draft', uid: changed.uid },
    { kind: 'deleted', id: deleting.id },
  ])
  // 服务器 rebates.0 指向第二个返利行，而不是未提交的第一行。
  assert.equal(built.targets[0].uid, changed.uid)
  assert.equal(built.targets[1].id, deleting.id)
  const mapped = ui.policyPathError(Object.assign(new Error('bad'), { status: 400, path: 'rebates.0' }))
  assert.equal(mapped.key, 'rebates.0')
})

test('新返利行可直接移除，行键单调递增且不复用', () => {
  assert.equal(ui.nextRebateRowKey(1), 'new-row-1')
  assert.notEqual(ui.nextRebateRowKey(1), ui.nextRebateRowKey(2))
  const html = ui.renderRebateLinesWithNewRow()
  assert.match(html, /移除这行/)
  assert.doesNotMatch(html, /删除这条返利/)
  // 未持久化新行不会进入删除操作。
  const built = ui.buildPolicyPayload({ productId: 2, drafts: [] })
  assert.equal(built.empty, true)
})

test('折叠运费写零与水合不误标脏；有未保存改动时标题提示', () => {
  const zero = ui.renderFreightPolicyZero()
  assert.match(zero, /¥0\.00\/件/)
  assert.doesNotMatch(zero, /有未保存的运费改动/)
  const changed = ui.renderFreightPolicyChangedCollapsed()
  assert.match(changed, /有未保存的运费改动，保存时一并提交/)
  assert.match(changed, /2\.00/)
  // 折叠不参与报文判断：输入有效零价就提交。
  assert.deepEqual(ui.buildPolicyPayload({ productId: 2, drafts: [], freight: { product: '0' },
    freightBaseline: {} }).body.freights, [{ expected_revision: null, expected_unit_cents: null, unit_cents: 0 }])
})

test('未配置客户商品搭赠只显示添加入口，不预显空档位错误', () => {
  const html = ui.renderProductPolicyEditorUnconfigured()
  assert.match(html, /添加搭赠规则/)
  assert.doesNotMatch(html, /请选择赠品商品/)
  assert.doesNotMatch(html, /请填写每档赠送数量/)
  assert.match(html, /通用商品搭赠照常生效/)
})

test('规则来源摘要补齐覆盖链、显式零与不自动搭赠阻断，并区分类别读取失败', () => {
  const chain = ui.renderPolicySourceWithBlock()
  assert.match(chain, /客户指定商品 → 客户全部商品 → 客户类别/)
  assert.match(chain, /买 10 件 送 2 个/)
  assert.match(chain, /显式 0/)
  assert.match(chain, /阻断通用档位/)
  const failed = ui.renderPolicySourceSummary()
  assert.match(failed, /无规则|生效中/)
  const uiFailed = ui.renderPolicySourceSummary
  assert.equal(typeof uiFailed, 'function')
})

test('合并页 Tab 渲染匹配的 aria-controls 面板；运费跳转带坐标并去掉重复导入按钮', () => {
  const reports = ui.renderWorkspaceFor(liveAdmin, 'reports', 'rebates')
  assert.match(reports, /role="tabpanel" id="reports-panel-rebates" aria-labelledby="reports-tab-rebates"/)
  assert.match(reports, /id="reports-tab-rebates"/)
  assert.doesNotMatch(reports, /赠品查询筛选/)
  const system = ui.renderWorkspaceFor(liveAdmin, 'system', 'settings')
  assert.match(system, /role="tabpanel" id="system-panel-settings" aria-labelledby="system-tab-settings"/)
  assert.doesNotMatch(system, /角色与权限/)
  const seeded = ui.renderFreightManagementSeeded({ customer_id: 1, product_id: 2 })
  assert.match(seeded, /设置客户商品运费/)
  // 跳转种子带入客户与商品坐标，运费页不再要求重新选择。
  assert.match(seeded, /档案不可用（1）/)
  assert.match(seeded, /档案不可用（2）/)
  assert.doesNotMatch(seeded, /批量导入/)
})

test('gift_details 与普通行出库字段展示 100/101 中文计数校验且不静默截断恢复旧值', () => {
  const zh100 = '仓'.repeat(100)
  const zh101 = '仓'.repeat(101)
  const okHtml = ui.renderOrderLinesMixedWarehouseGift({
    assigned: true,
    giftDetail: { warehouse: zh100 },
  })
  assert.match(okHtml, new RegExp(zh100))
  assert.match(okHtml, /100\/100 字/)
  assert.doesNotMatch(okHtml, /aria-label="自动赠品盘赠品仓库"[^>]*maxLength/i)
  assert.doesNotMatch(okHtml, /不可超过 100 字/)

  const restoredOverHtml = ui.renderOrderLinesMixedWarehouseGift({
    assigned: false,
    giftDetail: { warehouse: zh101 },
    items: [{
      product_id: 1, product: { id: 1, name: '餐盒 A', code: 'P001', unit: '箱', units: [{ unit_id: 1, name: '箱', price_cents: 1000 }] },
      quantity: 2, unit_id: 1, business_type: '正常', row_key: 'row-0', warehouse: zh101,
    }],
    expandedLines: { 'row-0': true, 'gift-4-row-0': true },
  })
  assert.match(restoredOverHtml, new RegExp(zh101))
  assert.match(restoredOverHtml, /仓库不可超过 100 字（当前 101 字）/)
  assert.match(restoredOverHtml, /已保存的自动赠品归属超出限制/)
  assert.match(restoredOverHtml, /aria-invalid="true"/)
  assert.doesNotMatch(restoredOverHtml, /aria-label="自动赠品盘赠品仓库"[^>]*maxLength/i)
  assert.doesNotMatch(restoredOverHtml, /aria-label="餐盒 A仓库"[^>]*maxLength/i)
})

test('仅 freight/manual 返回冻结 main_unit_name，其余页面缺该字段时展示商品主单位而非重复文案', () => {
  const productNoMainUnit = { id: '2', label: '红糖馒头', detail: 'P002 · 箱' }
  const rowHtml = ui.renderPolicyGridRow({
    product: productNoMainUnit,
    freight: { product: { unit_cents: 250, revision: 1 } },
  })
  assert.match(rowHtml, /<span class="policy-unit-name">商品主单位<\/span>/)
  assert.doesNotMatch(rowHtml, /商品主单位：主单位/)

  const editorHtml = ui.renderProductPolicyEditor(
    null,
    { rebates: [], gift: null, freight: { product: { unit_cents: 250, revision: 1 } } },
    ui.policyTypes,
    productNoMainUnit,
  )
  assert.match(editorHtml, /按商品主单位/)
  assert.doesNotMatch(editorHtml, /商品主单位：主单位/)
  assert.match(editorHtml, /已保存 ¥2\.50\/主单位/)
})

test('客户添加商品弹窗隐藏员工出库字段、业务类型与手填运费且不显示智邦合同字样', () => {
  const html = ui.renderCustomerAddLineDialog()
  assert.match(html, /本行试算预览/)
  assert.doesNotMatch(html, /业务类型/)
  assert.doesNotMatch(html, /运费（元\//)
  assert.doesNotMatch(html, />仓库</)
  assert.doesNotMatch(html, />库位</)
  assert.doesNotMatch(html, />出库方式</)
  assert.doesNotMatch(html, /审批原因/)
  assert.doesNotMatch(html, /将写入智邦合同/)
})

test('客户混仓冲突展示提示、商品名与行号、清除二次确认且不把冲突标成缺价，明细只读展示历史出库', () => {
  const initial = ui.renderCustomerMixedConflictTable({ pendingClearProductId: null })
  assert.match(initial, /同一商品的出库信息不一致/)
  assert.match(initial, /餐盒 A/)
  assert.match(initial, /第 1、2 行/)
  assert.match(initial, /清除此商品出库信息/)
  assert.match(initial, /出库信息冲突/)
  assert.doesNotMatch(initial, />待修复</)
  assert.match(initial, /已沿用历史出库信息：仓库 A仓/)
  assert.doesNotMatch(initial, /aria-label="餐盒 A仓库"/)
  assert.doesNotMatch(initial, /运费（元\/箱）/)
  assert.doesNotMatch(initial, /确认赠品归属/)

  const confirming = ui.renderCustomerMixedConflictTable({ pendingClearProductId: 1 })
  assert.match(confirming, /确认清除「餐盒 A」本次编辑中全部普通行的出库信息/)
  assert.match(confirming, /确认清除并重新试算/)
  assert.match(confirming, /取消，保留原出库信息/)
  assert.match(confirming, /请联系业务员/)
})

test('客户试算无 contract_detail 时照常展示单价、运费与自动赠品，提示沿用历史出库且不出现未配置合同文案', () => {
  const html = ui.renderCustomerQuoteWithoutContractDetail()
  assert.match(html, /已原样沿用原订单的出库信息/)
  assert.match(html, /已沿用历史出库信息：仓库 A仓/)
  assert.match(html, /运费 ¥40\.00/)
  assert.match(html, /随商品数量自动赠送/)
  assert.doesNotMatch(html, /合同明细字段未配置/)
  assert.doesNotMatch(html, /将写入智邦合同/)
  assert.doesNotMatch(html, /写入合同|拆分档位|手工添加赠品行/)
  assert.doesNotMatch(html, /返利 \/ 运费/)
})

test('客户退回订单包含权限外手工成交条件时明确提示管理员处理并禁用重提', () => {
  const html = ui.renderCustomerReturnedPrivilegedOrder()
  assert.match(html, /原单号：SO-RET-001 · 重提沿用原号/)
  assert.match(html, /此退回订单包含超出当前账号权限的手工成交条件，请联系有权限的管理员处理/)
  assert.match(html, /<button class="button primary" disabled=""/)
})

test('只读地址即使可写也没有选择入口，重读和失败不显示上一客户地址', () => {
  const render = props => ui.renderShippingAddressPicker({ readOnly: true, writeEnabled: true, ...props })
  const html = render({ selection: { address_id: 'old' } })
  assert.match(html, /合同生成后，请经办人在智邦核对并设置收货地址/)
  assert.match(html, /合成收件人甲/)
  assert.doesNotMatch(html, /radio|改用留空|本单已选/)
  assert.match(render({ addresses: [] }), /暂无收货地址/)
  assert.doesNotMatch(render({ loading: true }), /合成收件人/)
  const denied = render({ error: '无权读取' })
  assert.match(denied, /无权读取.*重新读取地址/)
  assert.doesNotMatch(denied, /合成收件人/)
})

test('收货地址选择器展示真实联系信息、三态默认和可留空入口', () => {
  const html = ui.renderShippingAddressPicker({ status: { state: 'optional' } })
  assert.match(html, /不使用客户地址（留空）/)
  assert.match(html, /<input type="radio" name="[^"]+" checked="" value=""/)
  assert.match(html, /合成收件人甲/)
  assert.match(html, /手机.*13800000000/)
  assert.match(html, /合成省合成市合成路 1 号/)
  assert.match(html, /邮编.*000000/)
  assert.match(html, /class="badge approved">默认/)
  assert.match(html, /合成收件人乙/)
  assert.match(html, /电话.*0512-00000000/)
  assert.match(html, /本次不填写收货地址，不调用智邦地址写入或清除/)

  const unknown = ui.renderShippingAddressPicker({
    addresses: [{
      address_id: 'sa_003', address_version: 'v1_003', is_default: null, recipient: '合成收件人丙',
      mobile: null, phone: null, address: '合成省合成市合成路 3 号', postal_code: null,
    }],
    status: { state: 'optional' },
  })
  assert.match(unknown, /默认状态未知/)
  assert.match(unknown, /未登记电话/)
  assert.doesNotMatch(unknown, /class="badge approved">默认/)
})

test('收货地址只读能力与历史信息提示不暗示自动写入', () => {
  const readOnly = ui.renderShippingAddressPicker({
    writeEnabled: false, status: { state: 'optional', notice: '' },
  })
  assert.match(readOnly, /当前仅可读取客户地址，暂不能自动写入智邦合同/)
  assert.match(readOnly, /可留空开单/)
  assert.match(readOnly, /请经办人在智邦手工核对和设置/)

  const selected = ui.renderShippingAddressPicker({
    writeEnabled: false,
    selection: { address_id: 'sa_001', address_version: 'v1_001' },
    status: { state: 'read_only', selected: true, notice: '当前仅可读取客户地址，暂不能自动写入智邦合同。' },
  })
  assert.match(selected, /本单已选/)
  assert.match(selected, /暂不可自动写入/)
  assert.match(selected, /改用留空/)

  const history = ui.renderShippingAddressPicker({
    status: { state: 'optional', notice: '' },
    historical: { recipient: '旧收件人', mobile: '', phone: '0512-1', address: '旧通讯地址', postal_code: '000000' },
  })
  assert.match(history, /历史收货信息（仅供核对，不会自动套用）/)
  assert.match(history, /旧收件人/)
  assert.match(history, /旧通讯地址/)
  assert.match(history, /0512-1/)
})

test('收货地址状态面板保留单号与只读核对，客户视角不暴露原因与内部提示', () => {
  const view = {
    shipping_status: 'pending_verification', shipping_reason: 'content_mismatch',
    shipping_actions: ['reconcile'], shipping_revision: 3,
  }
  const staff = ui.renderShippingStatusPanel({ view, staff: true })
  assert.match(staff, /合同已创建，收货地址待核对/)
  assert.match(staff, /订单号 (?:<!-- -->)?SO-SHIP-0001/)
  assert.match(staff, /只读核对收货地址/)
  assert.match(staff, /不会自动覆盖/)
  assert.doesNotMatch(staff, /审批锁定|重新提交/)

  const customer = ui.renderShippingStatusPanel({ view, staff: false })
  assert.match(customer, /合同已创建，收货地址待核对/)
  assert.match(customer, /无需重复下单/)
  assert.doesNotMatch(customer, /只读核对收货地址|content_mismatch|智邦|覆盖/)

  const conflict = ui.renderShippingStatusPanel({
    view: { shipping_status: 'conflict', shipping_reason: 'content_mismatch',
      shipping_actions: ['reconcile'], shipping_revision: 4 },
    staff: true,
  })
  assert.match(conflict, /收货地址冲突，请人工核对/)
  assert.match(conflict, /部分人工填写/)
  assert.match(conflict, /不会覆盖/)
  assert.match(conflict, /订单号 (?:<!-- -->)?SO-SHIP-0001/)

  const noRevision = ui.renderShippingStatusPanel({
    view: { shipping_status: 'conflict', shipping_reason: 'content_mismatch',
      shipping_actions: ['reconcile'], shipping_revision: null },
    staff: true,
  })
  assert.doesNotMatch(noRevision, /只读核对收货地址/)

  const verified = ui.renderShippingStatusText({
    view: { shipping_status: 'verified', shipping_reason: 'verified' }, staff: true,
  })
  assert.match(verified, /收货地址已核对/)
  const customerVerified = ui.renderShippingStatusText({
    view: { shipping_status: 'verified', shipping_reason: 'verified' }, staff: false,
  })
  assert.match(customerVerified, /收货地址已核对/)
  assert.doesNotMatch(customerVerified, /verified/)

  const nested = ui.renderShippingStatusPanel({
    view: { order: { shipping_status: 'pending_verification', shipping_reason: 'set_unknown',
      shipping_actions: [], shipping_revision: null } },
    staff: true,
  })
  assert.match(nested, /合同已创建，收货地址待核对/)
  assert.match(nested, /订单号 (?:<!-- -->)?SO-SHIP-0001/)
  assert.doesNotMatch(nested, /只读核对收货地址/)
})

test('订单列表和详情接入收货状态、只读核对及防重复新增入口', () => {
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  assert.match(source, /shippingStatusMeta\(row, \{ staff, identity \}\)/)
  assert.match(source, /shippingStatusMeta\(value, \{ staff: identity.staff, identity, lookup \}\)/)
  assert.match(source, /shippingReconcilePath\(order\.id\)/)
  assert.match(source, /colSpan=\{staff \? 10 : 8\}/)
  assert.match(source, /<ShippingStatusPanel meta=\{shippingMeta\}/)
  assert.match(source, /shippingContractCreated && !order\.contract_submitted/)
  assert.match(source, /\(shippingContractCreated && !order\.contract_submitted\)/)
  assert.match(source, /\['pending_verification', 'conflict'\]\.includes\(shippingMeta\.status\)/)
  assert.match(source, /can_delete && !shippingContractCreated/)
  assert.match(source, /const canDeleteOrder = can_delete && !shippingContractCreated/)
  assert.match(source, /cache: 'no-store'/)
  assert.match(source, /shipping_selection: shippingBody\.shipping_selection \?\? null/)
  assert.equal(source.match(/shipping_selection: shippingBody\.shipping_selection \?\? null/g).length, 2)
  assert.equal(source.match(/oldDraftAddress && !window\.confirm/g).length, 2)
})
