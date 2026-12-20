import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { MANUAL_CATALOG, MANUAL_GATES, manualAudience, manualGateAllows, manualGroupsFor,
  manualIdentityKey, manualTopicsFor, resolveManualTopic } from './src/manual/index.js'
import { assertManualText, loadManualTopics, validateManualTopics } from './manual-topics.mjs'
import { loadManualAssets } from './manual-assets.mjs'
import { canSeeNavItem, pageTabs, visibleNavigationPages } from './src/navigation.js'
import { manualGateFromTable, manualNavigationFromTable, validateManualAuthz } from './manual-authorization.mjs'
import { manualShotHeight } from './manual-shots.mjs'
import { manualCatalogFixture } from './manual-contract.helper.mjs'

const admin = { role: 'admin', staff: true, username: '沈禾', can_open_order: true,
  can_manage_rules: true, can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true,
  can_use_manual_terms: true, can_submit_contract: true, can_lookup_contract: true }
const staff = { role: 'staff', staff: true, username: '林禾', can_open_order: true }
const customer = { role: 'customer', staff: false, username: '青谷', can_open_order: true }
const step = (key, gate) => ({ key, title: '查看内容', text: '打开页面查看内容。', ...(gate ? { gate } : {}) })
const topics = MANUAL_CATALOG.map(entry => ({ id: entry.id, variants: (entry.id === 'gift-split'
  ? ['rules', 'sales', 'orders'] : ['default']).map(key => ({ key, title: entry.id.startsWith('customer-') ? '日常订货' : entry.id,
  intro: '查看日常操作。', steps: [step('base'), ...MANUAL_GATES.map(gate => step(gate, gate))] })) }))
const ids = identity => manualTopicsFor(identity, topics).map(topic => topic.id)
const assertIds = (identity, expected) => assert.deepEqual(new Set(ids(identity)), new Set(expected))
const base = ['orders', 'prices', 'gift-report', 'gift-split']
const opening = ['sales-entry', 'drafts']
const rules = ['rebate-rules', 'gift-rules', 'freight', 'imports']

test('合同单位说明保留原销售口径并使用主单位上报示例', async () => {
  const registry = await loadManualTopics()
  const text = JSON.stringify(registry.topics.filter(topic => ['sales-entry', 'orders'].includes(topic.id)))
  assert.doesNotMatch(text, /常用单位数量|常用换算|4637|循环小数/)
  assert.match(text, /开 10 包上报 0\.50 件/)
  assert.match(text, /原销售单位、数量、单价与运费/)
  assert.match(text, /不按当前档案补算/)
  const guide = await readFile(new URL('../docs/user-guide.md', import.meta.url), 'utf8')
  assert.doesNotMatch(guide, /常用单位数量|常用换算|4637|测试/)
  assert.match(guide, /开 10 包上报 0\.50 件/)
})

test('manual permission matrix uses explicit role, strict capability bits, navigation and tab intersections', () => {
  assertIds(admin, [...base, ...opening, ...rules, 'rebate-report', 'personnel', 'settings'])
  assertIds({ ...admin, can_open_order: false }, [...base, ...rules, 'rebate-report', 'personnel', 'settings'])
  assertIds(staff, [...base, ...opening])
  assertIds({ ...staff, role: 'review_finance', can_view_rebates: true }, [...base, ...opening, 'rebate-report'])
  assertIds({ staff: true, role: 'staff' }, base)
  for (const [bit, extra] of [['can_manage_rules', rules], ['can_manage_personnel', ['personnel']],
    ['can_manage_settings', ['settings']], ['can_view_rebates', ['rebate-report']]]) {
    assertIds({ staff: true, role: 'staff', [bit]: true }, [...base, ...extra])
    assertIds({ staff: true, role: 'staff', [bit]: 'true' }, base)
  }
  assertIds(customer, ['customer-buy', 'customer-orders'])
  assertIds({ ...customer, can_open_order: false }, ['customer-orders'])
  assertIds({ ...admin, role: 'customer' }, ['customer-buy', 'customer-orders'])
  assertIds({ staff: false, can_open_order: true }, ['customer-buy', 'customer-orders'])
  assertIds({ staff: true }, base)
  for (const identity of [null, undefined, {}, { role: 'admin' }, { role: '', staff: true }, { role: 'alien', staff: true }, { role: 'staff', staff: false }]) {
    assertIds(identity, [])
    assert.equal(manualAudience(identity), 'unknown')
  }
})

test('manual steps narrow direct submission, manual terms, price sync, review, lookup and customer repeat independently', () => {
  assert.equal(manualGateAllows('manual-terms', staff), false)
  assert.equal(manualGateAllows('submit-review', staff), true)
  assert.equal(manualGateAllows('submit-contract', staff), false)
  assert.equal(manualGateAllows('manual-terms', { ...staff, can_use_manual_terms: true }), true)
  assert.equal(manualGateAllows('lookup-contract', { ...staff, can_lookup_contract: true }), true)
  assert.equal(manualGateAllows('review-orders', { ...staff, can_review: true }), false)
  assert.equal(manualGateAllows('review-orders', { ...staff, role: 'review_finance' }), true)
  assert.equal(manualGateAllows('admin-price-sync', { ...staff, can_manage_rules: true }), false)
  assert.equal(manualGateAllows('admin-price-sync', { ...admin, can_manage_rules: false }), true)
  const noOpen = { ...customer, can_open_order: false }
  const orders = manualTopicsFor(noOpen, topics)[0]
  assert.equal(orders.id, 'customer-orders')
  assert.ok(orders.steps.some(item => item.key === 'base'))
  assert.ok(!orders.steps.some(item => item.key === 'customer-open-order'))
  assert.equal(manualGateAllows('anything-new', admin), false)
  assert.equal(manualGateAllows('order-lookup-image', { ...staff, can_lookup_contract: true }), true)
  assert.equal(manualGateAllows('order-lookup-image', { ...staff, can_lookup_contract: true, can_open_order: false }), false)
  assert.equal(manualGateAllows('order-lookup-image', staff), false)
  assert.equal(manualGateAllows('order-review-image', admin), true)
  assert.equal(manualGateAllows('order-review-image', { ...admin, can_submit_contract: false }), false)
  assert.equal(manualGateAllows('order-review-image', { ...admin, role: 'staff' }), false)
})

test('gift split moves once to its allowed group with exact step subsets', async () => {
  const registry = await loadManualTopics()
  const pick = identity => manualTopicsFor(identity, registry.topics).find(topic => topic.id === 'gift-split')
  for (const [identity, keys, page] of [
    [admin, ['entry', 'config', 'saved', 'order', 'detail'], 'policies'],
    [{ ...admin, can_open_order: false }, ['entry', 'config', 'saved', 'detail'], 'policies'],
    [staff, ['order', 'detail'], 'new'],
    [{ ...staff, can_open_order: false }, ['detail'], 'orders'],
  ]) {
    const topic = pick(identity)
    assert.deepEqual(topic.steps.map(item => item.key), keys)
    assert.equal(topic.page, page)
    const tips = topic.tips ?? []
    const management = ['选项同步', '维护入口']
    const submission = tips.filter(tip => tip.gate === 'submit-contract' || tip.gate === 'submit-review')
    // 规则变体保留原三条管理提示；提交入口提示各自按当前提交权分流，内容不会同时出现。
    assert.deepEqual(tips.filter(tip => management.includes(tip.title)).map(tip => tip.title),
      topic.key === 'rules' ? management : [])
    assert.ok(submission.length <= 1)
    assert.deepEqual(submission.map(tip => tip.gate),
      submission.length ? [identity.can_submit_contract === true ? 'submit-contract' : 'submit-review'] : [])
    assert.equal(tips.length, (topic.key === 'rules' ? 3 : 0) + submission.length)
  }
  assert.equal(manualGroupsFor(customer, manualTopicsFor(customer, topics)).length, 2)
  assert.equal(new Set(manualGroupsFor(admin, manualTopicsFor(admin, topics)).flatMap(group => group.topics).map(topic => topic.id)).size, 13)
})

test('identity/session/capability changes reset the manual instance and stale selection falls into visible set', () => {
  const key = manualIdentityKey(admin, 1)
  assert.notEqual(key, manualIdentityKey({ ...admin, username: '林禾' }, 1))
  assert.notEqual(key, manualIdentityKey(admin, 2))
  for (const bit of Object.keys(admin).filter(key => key.startsWith('can_'))) assert.notEqual(key, manualIdentityKey({ ...admin, [bit]: false }, 1))
  const visible = manualTopicsFor(customer, topics)
  assert.equal(resolveManualTopic('settings', visible, customer), visible[0])
  assert.equal(resolveManualTopic('customer-guide', visible, customer), visible[0])
  assert.equal(resolveManualTopic('orders', [], {}), null)
})

test('no inline fallback remains and customer topics still have atomic delivery', () => {
  assert.deepEqual(manualTopicsFor(customer), [])
  assert.deepEqual(manualTopicsFor(admin), [])
  assert.throws(() => validateManualTopics(topics.filter(topic => topic.id === 'customer-buy')), /双专题/)
})

test('topic schema, gates, protected shots, normalized wording and final checklist fail closed', async () => {
  const registry = await loadManualTopics()
  assert.ok(registry.topics.some(topic => topic.id === 'gift-split'))
  assert.ok(Array.isArray(registry.missing))
  // 15 专题全部到位后最终检查必须通过；少任意一专题时仍必须失败。
  assert.equal(validateManualTopics(registry.topics, { final: true }).images.length, registry.images.length)
  for (const dropped of ['sales-entry', 'gift-split', 'imports']) {
    const partial = registry.topics.filter(topic => topic.id !== dropped)
    assert.throws(() => validateManualTopics(partial, { final: true }), /缺少专题/)
  }
  assert.throws(() => validateManualTopics(registry.topics.filter(topic => topic.id !== 'orders'), { final: true }), /缺少专题/)
  // 删掉引用但文件仍在也必须报缺镜头，不能靠目录里多出的文件蒙过。
  const withoutShot = structuredClone(registry.topics)
  const target = withoutShot.find(topic => topic.id === 'orders').variants[0]
  target.steps = target.steps.map(step => { const { image, ...rest } = step; return rest })
  assert.throws(() => validateManualTopics(withoutShot, { final: true }), /缺少镜头/)
  const imports = registry.topics.find(topic => topic.id === 'imports')
  const importStems = ['imports-01-template', 'imports-02-errors', 'imports-03-preview', 'imports-04-result', 'imports-05-receipt']
  assert.deepEqual(manualTopicsFor(admin, [imports])[0].steps.map(step => step.image?.stem), importStems)
  assert.ok(manualTopicsFor({ ...staff, can_manage_rules: true }, [imports])[0].steps.every(step => !step.image))
  for (const stem of importStems) {
    const partial = structuredClone(registry.topics)
    const shot = partial.find(topic => topic.id === 'imports').variants[0].steps.find(step => step.image?.stem === stem)
    delete shot.image
    assert.throws(() => validateManualTopics(partial, { final: true }), /缺少镜头/)
  }
  for (const word of ['测\u200b试', 'ＤＥＭＯ', 'M O C K', '验 收', '模拟']) assert.throws(() => assertManualText(word), /不允许/)
  for (const word of ['搭赠', '合同', 'E R P', '管理员']) assert.throws(() => assertManualText(word, true), /不允许/)
  const topic = { id: 'sales-entry', variants: [{ key: 'default', title: '销售开单', intro: '填写日常订单。', steps: [step('base')] }] }
  assert.throws(() => validateManualTopics([{ ...topic, url: '/other' }]), /字段/)
  topic.variants[0].steps.push({ ...step('line'), image: { stem: 'sales-entry-02-line', alt: '商品明细', width: 1440, height: 900 } })
  assert.throws(() => validateManualTopics([topic]), /指定 gate/)
  topic.variants[0].steps[1].gate = 'manual-terms'
  assert.equal(validateManualTopics([topic]).images.length, 1)
  const limited = manualTopicsFor(staff, [topic])[0]
  assert.deepEqual(limited.steps.map(step => step.key), ['base'])
  const enabled = manualTopicsFor({ ...staff, can_use_manual_terms: true }, [topic])[0]
  assert.equal(enabled.steps[1].image.stem, 'sales-entry-02-line')
  topic.variants[0].steps[1].gate = 'unknown'
  assert.throws(() => validateManualTopics([topic]), /未知手册 gate/)
  for (const topic of registry.topics) assertManualText(JSON.stringify(topic))
  await loadManualAssets(registry)
})

test('导入手册说明同一模板、整批确认和原批次恢复', async () => {
  const registry = await loadManualTopics()
  const topic = manualTopicsFor(admin, registry.topics).find(({ id }) => id === 'imports')
  const copy = JSON.stringify(topic)
  assert.match(copy, /首选 Excel 模板.*一份表可同时维护返利、搭赠与运费/)
  assert.match(copy, /下载 Excel 模板.*「导入表」填写.*44 列/)
  assert.match(copy, /旧版 .xls 请先另存为 .xlsx/)
  assert.match(copy, /旧版 27 列、31 列、45 列或 47 列须保留完整表头和单位/)
  assert.match(copy, /只读取「导入表」，示例页不写入/)
  assert.match(copy, /原始行号、列名和原因/)
  assert.match(copy, /「虚构示例（不导入）」/)
  assert.match(copy, /返利种类.*下载时.*配置.*重新下载/)
  assert.match(copy, /客户、商品和客户类别.*不提供档案下拉/)
  assert.match(copy, /固定 44 列.*移除原销售单位与赠品单位列/)
  assert.match(copy, /普通数值 2.5 或百分比 2.5%，都表示 2.5% 返利/)
  assert.match(copy, /运费按元填写数字.*不要填时间或百分比/)
  assert.match(copy, /日期填 YYYY-MM-DD，不带时间/)
  assert.match(copy, /格式不明确.*行、列及原因/)
  assert.match(topic.steps.find(step => step.key === 'template').image.alt, /下载 Excel 模板.*Excel 或 CSV/)
  assert.match(copy, /纯客户类别比例行.*客户与商品留空/)
  assert.match(copy, /单个客户全部商品比例行.*填客户与比例，商品留空/)
  assert.match(copy, /只导入所有客户搭赠.*客户留空.*填写销售商品与主单位档位/)
  assert.match(copy, /只设「不自动搭赠」时.*档位列留空/)
  assert.match(copy, /Y 至 AR 列.*拆分1为空表示单段原赠送/)
  assert.match(copy, /空白拆分列不清除已有拆分/)
  assert.match(copy, /任一错误都阻止整批确认/)
  assert.match(copy, /修改已有规则需勾选允许覆盖并重新预检/)
  assert.match(copy, /核对适用范围/)
  assert.match(copy, /本批已写入.*重试读取规则.*不要重复导入/)
  assert.match(copy, /留空保留原规则，明确填 0 写入有效零值/)
  assert.match(copy, /赠品编号与名称都留空表示同品赠送/)
  assert.match(copy, /在原标签页用原账号.*查询批次结果.*历史返利规则.*历史搭赠规则/)
  assert.doesNotMatch(copy, /三套模板|部分成功|合法行可成功写入|打开运费批量导入|确认写入返利规则|确认写入搭赠规则/)
  assert.ok(!manualTopicsFor(customer, registry.topics).some(({ id }) => id === 'imports'))
})

test('关联专题与用户指南同步 Excel 入口，保留 CSV 兼容说明', async () => {
  const registry = await loadManualTopics()
  const topics = manualTopicsFor(admin, registry.topics)
  for (const id of ['freight', 'gift-split']) {
    const copy = JSON.stringify(topics.find(topic => topic.id === id))
    assert.match(copy, /批量导入.*44 列/)
    assert.doesNotMatch(copy, /统一 CSV/)
  }
  const guide = await readFile(new URL('../docs/user-guide.md', import.meta.url), 'utf8')
  assert.match(guide, /首选「下载 Excel 模板」.*「导入表」填写.*下拉选项/)
  assert.match(guide, /示例页及其他工作表不写入/)
  assert.match(guide, /原始 XLSX 最大 2 MiB（2,097,152 字节），转换后 CSV 最大 512 KiB（524,288 字节）/)
  assert.match(guide, /表头和空行都计入/)
  assert.match(guide, /原 CSV 方式继续可用/)
  assert.match(guide, /普通数值 2.5 或百分比 2.5%，都表示 2.5% 返利/)
  assert.match(guide, /编号有前导零时按文本填写.*日期填 YYYY-MM-DD，不带时间/)
  assert.match(guide, /任一错误阻止整批确认.*本批已保存.*不要重新导入/s)
})

test('商品维护手册说明详情归属和保存成功提示', async () => {
  const registry = await loadManualTopics()
  const topics = manualTopicsFor(admin, registry.topics)
  for (const id of ['rebate-rules', 'gift-rules', 'gift-split', 'freight']) {
    const topic = topics.find(topic => topic.id === id)
    assert.match(JSON.stringify(topic), /保存本商品|保存设置|保存客户类别返利/)
  }
  const rebates = topics.find(topic => topic.id === 'rebate-rules')
  assert.match(JSON.stringify(rebates), /每商品一行/)
  assert.match(JSON.stringify(rebates), /保存本商品/)
})

// 服务端隔离表与前端判定必须同源：任何一侧改动都会在这里暴露。
const authz = JSON.parse(await import('node:fs/promises').then(fs => fs.readFile(new URL('./manual-authz.json', import.meta.url), 'utf8')))
const evaluateAuthz = (gate, identity) => manualGateFromTable(authz, gate, identity)

test('manual-authz.json 与 manualGateAllows 逐门逐身份一致，专题与镜头表同源', () => {
  validateManualAuthz(authz)
  assert.deepEqual(Object.keys(authz.gates).sort(), [...MANUAL_GATES].sort())
  assert.deepEqual(authz.topics.map(topic => topic.id), MANUAL_CATALOG.map(topic => topic.id))
  const identities = [admin, staff, customer,
    { ...admin, can_open_order: false }, { ...admin, can_manage_rules: false },
    { ...staff, role: 'review_finance', can_view_rebates: true }, { ...staff, can_lookup_contract: true },
    { ...staff, can_submit_contract: true, can_use_manual_terms: false },
    { ...customer, can_open_order: false }, { ...admin, role: 'customer' },
    {}, { staff: true }, { role: 'staff', staff: false }, null]
  for (const identity of identities)
    for (const gate of MANUAL_GATES)
      assert.equal(manualGateAllows(gate, identity), evaluateAuthz(gate, identity), gate + ' @ ' + JSON.stringify(identity))
})

test('navigation 与 sharedCases 是 Node/Rust 共用的精确授权矩阵', async () => {
  const registry = await loadManualTopics()
  for (const sample of authz.sharedCases) {
    const identity = sample.identity
    const actualGates = MANUAL_GATES.filter(gate => manualGateAllows(gate, identity))
    assert.deepEqual(actualGates, sample.gates, sample.name)
    assert.deepEqual(MANUAL_GATES.filter(gate => evaluateAuthz(gate, identity)), sample.gates, sample.name)
    const nav = visibleNavigationPages(identity).map(page => ({ key: page.key, tabs: pageTabs(page.key, identity).map(tab => tab.key) }))
    assert.deepEqual(manualNavigationFromTable(authz, identity), nav, sample.name)
    assert.deepEqual(nav, sample.navigation, sample.name)
    assert.deepEqual(ids(identity), sample.topicIds, sample.name)
    const split = manualTopicsFor(identity, registry.topics).find(topic => topic.id === 'gift-split')
    assert.deepEqual(split ? { page: split.page, key: split.key, stepKeys: split.steps.map(step => step.key) } : null, sample.giftSplit, sample.name)
  }
  for (const sample of authz.sharedCases) {
    for (const page of authz.navigation) assert.equal(manualNavigationFromTable(authz, sample.identity).some(item => item.key === page.key), canSeeNavItem(page.key, sample.identity))
  }
})

test('图片和图注按独立交集收窄，规则文字保留；三张长表单严格定高', () => {
  const image = { stem: 'rebate-rules-03-product', alt: '指定商品返利', width: 1440, height: 1160, gate: 'rules-maintenance-image' }
  const topic = { id: 'rebate-rules', variants: [{ key: 'default', title: '返利规则', intro: '维护日常返利。',
    steps: [{ ...step('product', 'manage-rules'), image }] }] }
  assert.equal(validateManualTopics([topic]).images.length, 1)
  const limited = manualTopicsFor({ role: 'staff', staff: true, can_manage_rules: true }, [topic])[0]
  assert.equal(limited.steps.length, 1)
  assert.equal(limited.steps[0].image, undefined)
  assert.doesNotMatch(JSON.stringify(limited), /指定商品返利|rebate-rules-03-product/)
  assert.deepEqual(manualTopicsFor({ ...admin, can_open_order: false }, [topic])[0].steps[0].image, image)
  assert.equal(manualGateAllows('rules-admin-image', { ...admin, can_open_order: false }), false)
  assert.equal(manualGateAllows('rules-maintenance-image', { ...admin, can_open_order: false }), true)
  for (const stem of ['drafts-01-save', 'gift-split-02-config', 'rebate-rules-03-product']) assert.equal(manualShotHeight(stem), 1160)
  assert.equal(manualShotHeight('orders-01-filter'), 900)
  assert.throws(() => validateManualTopics([{ ...topic, variants: [{ ...topic.variants[0], steps: [{ ...step('product', 'manage-rules'), image: { ...image, height: 900 } }] }] }]), /图片尺寸/)
  const illegal = structuredClone(authz)
  illegal.gates.internal.all = ['internal']
  assert.throws(() => validateManualAuthz(illegal), /循环/)
})

test('sharedImageCases 保留原权限文字，缺背景权限没有alt或图片映射', async () => {
  const registry = await loadManualTopics()
  const assets = await loadManualAssets(registry)
  for (const sample of authz.sharedImageCases) {
    const catalog = manualCatalogFixture(sample.identity, registry, assets)
    const step = catalog.topics.find(topic => topic.id === sample.topicId)?.steps.find(step => step.key === sample.stepKey)
    assert.equal(Boolean(step), sample.stepVisible, sample.name)
    assert.equal(Boolean(step?.image), sample.imageVisible, sample.name)
    assert.equal(Object.hasOwn(catalog.images, sample.stem), sample.imageVisible, sample.name)
    if (!sample.imageVisible) assert.ok(!JSON.stringify(catalog).includes(sample.stem), sample.name)
  }
})

test('商品单位配置说明和镜头保留独立授权，员工仍可查看拆分结果', async () => {
  const registry = await loadManualTopics()
  const assets = await loadManualAssets(registry)
  const adminImages = [
    'gift-rules-01-customer', 'gift-rules-03-block',
    'gift-split-01-entry', 'gift-split-02-config', 'gift-split-03-saved',
  ]
  const maintenanceImages = ['rebate-rules-02-all', 'rebate-rules-03-product', 'freight-01-set']
  const imagesFor = identity => manualCatalogFixture(identity, registry, assets).images
  const full = imagesFor(admin)
  const maintenance = imagesFor({ ...admin, can_open_order: false })
  const employee = imagesFor(staff)
  const buyer = imagesFor(customer)
  for (const stem of [...adminImages, ...maintenanceImages]) {
    assert.match(full[stem], new RegExp(`^/manual/${stem}\\.[a-f0-9]{12}\\.png$`))
    assert.equal(Object.hasOwn(maintenance, stem), maintenanceImages.includes(stem))
    assert.equal(Object.hasOwn(employee, stem), false)
    assert.equal(Object.hasOwn(buyer, stem), false)
  }
  assert.ok(employee['gift-split-04-order'])
  assert.ok(employee['gift-split-05-detail'])
  const stepsFor = (topicId, stepKey) => manualCatalogFixture(admin, registry, assets).topics
    .find(topic => topic.id === topicId).steps.find(step => step.key === stepKey)
  for (const [topicId, stepKey] of [
    ['rebate-rules', 'product'], ['rebate-rules', 'remark'], ['gift-rules', 'customer'],
    ['gift-rules', 'block'], ['gift-split', 'config'], ['freight', 'set'],
  ]) {
    const step = stepsFor(topicId, stepKey)
    assert.match(step.text, /保存本商品/)
    assert.doesNotMatch(step.text, /保存本行|该行「保存」/)
  }
  assert.match(stepsFor('gift-split', 'entry').image.alt, /商品列表展示主单位策略入口/)
  assert.match(stepsFor('gift-split', 'config').image.alt, /赠送与促销业务类型/)
  assert.match(stepsFor('freight', 'set').text, /运费与来源/)
})

test('商品备注维护只向规则维护者交付，开单人员可读合计长度提示', async () => {
  const registry = await loadManualTopics()
  const topicsFor = identity => manualCatalogFixture(identity, registry).topics
  const managerSteps = topicsFor(admin).find(topic => topic.id === 'rebate-rules').steps
  assert.match(managerSteps.find(step => step.key === 'remark').text, /200 个 UTF-16 单元/)
  const salesTopics = topicsFor(staff)
  assert.ok(!salesTopics.some(topic => topic.steps.some(step => step.key === 'remark')))
  const salesTips = salesTopics.find(topic => topic.id === 'sales-entry').tips
  assert.match(salesTips.find(tip => tip.title === '合同备注的合计长度').text, /200 个 UTF-16 单元/)
  assert.doesNotMatch(JSON.stringify(topicsFor(customer)), /商品备注|合同备注|UTF-16/)
})
