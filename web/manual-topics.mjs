import { readFile, readdir } from 'node:fs/promises'
import { build } from 'esbuild'
import { MANUAL_CATALOG, MANUAL_GATES, MANUAL_VERSION } from './src/manual/index.js'
import { manualShotHeight, manualShotStems, OPTIONAL_MANUAL_SHOTS } from './manual-shots.mjs'

export const normalizeManualText = value => String(value).normalize('NFKC').replace(/[\p{White_Space}\p{Cf}]/gu, '').toLowerCase()
const forbidden = ['测试', 'demo', 'mock', '验收', '验证', '临时', '清理', 'pass', '作废', '演示', '模拟']
const customerForbidden = ['智邦', '4102', '4089', '返利', '搭赠', '运费规则', '拆分赠品行', '业务类型', '草稿箱', '系统管理', '优惠与规则', '合同', '审核财务', '管理员', '赠送政策', 'erp', 'bridge', '内部管理', '审核人员']
export function assertManualText(value, customer = false) {
  const normalized = normalizeManualText(value)
  const match = [...forbidden, ...(customer ? customerForbidden : [])].find(word => normalized.includes(normalizeManualText(word)))
  if (match) throw new Error('手册含不允许的词语：' + match)
  if (/<\/?[a-z!]|https?:\/\/|javascript:|data:/i.test(value)) throw new Error('手册只允许纯文字')
}

const plain = value => value && typeof value === 'object' && !Array.isArray(value) && Object.getPrototypeOf(value) === Object.prototype
function shape(value, keys, required, context) {
  if (!plain(value) || Object.keys(value).some(key => !keys.includes(key)) || required.some(key => !(key in value))) throw new Error(context + ' 字段不符合契约')
}
function text(value, customer, context) {
  if (typeof value !== 'string' || !value.trim()) throw new Error(context + ' 不能为空')
  assertManualText(value, customer)
}
function gate(value) {
  if (value !== undefined && !MANUAL_GATES.includes(value)) throw new Error('未知手册 gate：' + value)
}
export const MANUAL_SHOT_GATES = {
  'sales-entry-02-line': 'manual-terms', 'sales-entry-03-total': 'submit-review',
  'sales-entry-04-adjust': 'manual-terms', 'sales-entry-05-submit': 'submit-contract',
  'orders-01-filter': 'open-order', 'orders-02-detail': 'open-order', 'orders-03-progress': 'order-lookup-image',
  'orders-04-review': 'order-review-image', 'orders-05-return': 'edit-returned', 'orders-06-lookup': 'order-lookup-image',
  'drafts-01-save': 'submit-contract',
  'prices-01-search': 'open-order', 'prices-02-sync': 'rules-maintenance-image',
  'rebate-report-01-month': 'open-order', 'rebate-report-02-expand': 'open-order',
  'gift-report-01-source': 'open-order', 'gift-report-02-lines': 'open-order',
  'gift-split-04-order': 'open-order', 'gift-split-05-detail': 'open-order',
  ...Object.fromEntries([
    'gift-rules-01-customer', 'gift-rules-02-general', 'gift-rules-03-block',
    'gift-split-01-entry', 'gift-split-02-config', 'gift-split-03-saved',
  ].map(stem => [stem, 'rules-admin-image'])),
  ...Object.fromEntries([
    'rebate-rules-01-types', 'rebate-rules-02-all', 'rebate-rules-03-product', 'rebate-rules-04-general',
    'freight-01-set', 'freight-02-list', 'freight-03-adopt',
    'imports-01-template', 'imports-02-errors', 'imports-03-preview', 'imports-04-result', 'imports-05-receipt',
    'personnel-01-role', 'personnel-02-bind', 'personnel-03-list', 'settings-01-address', 'settings-02-advanced',
  ].map(stem => [stem, 'rules-maintenance-image'])),
}

export function validateManualTopics(topics, { final = false, requireShots = false } = {}) {
  if (!Array.isArray(topics)) throw new Error('手册注册表必须是数组')
  const ids = new Set()
  const stems = new Map()
  for (const topic of topics) {
    shape(topic, ['id', 'variants'], ['id', 'variants'], '专题')
    const entry = MANUAL_CATALOG.find(item => item.id === topic.id)
    if (!entry || ids.has(topic.id)) throw new Error('未知或重复专题：' + topic.id)
    ids.add(topic.id)
    const customer = topic.id.startsWith('customer-')
    const variants = topic.id === 'gift-split' ? ['rules', 'sales', 'orders'] : ['default']
    if (!Array.isArray(topic.variants) || variants.length !== topic.variants.length || variants.some(key => !topic.variants.some(item => item.key === key))) throw new Error('专题变体不符合契约：' + topic.id)
    for (const variant of topic.variants) {
      shape(variant, ['key', 'title', 'intro', 'steps', 'tips', 'contact'], ['key', 'title', 'intro', 'steps'], topic.id)
      for (const field of ['title', 'intro']) text(variant[field], customer, field)
      if (variant.contact !== undefined) text(variant.contact, customer, '联系提示')
      if (!Array.isArray(variant.steps) || !variant.steps.length) throw new Error('空专题：' + topic.id)
      const keys = new Set()
      for (const step of variant.steps) {
        shape(step, ['key', 'title', 'text', 'gate', 'image'], ['key', 'title', 'text'], '步骤')
        if (typeof step.key !== 'string' || !/^[a-z][a-z0-9-]*$/.test(step.key) || keys.has(step.key)) throw new Error('无效或重复步骤 key：' + step.key)
        keys.add(step.key)
        text(step.title, customer, '步骤标题'); text(step.text, customer, '步骤正文'); gate(step.gate)
        if (step.image) {
          shape(step.image, ['stem', 'alt', 'width', 'height', 'gate'], ['stem', 'alt', 'width', 'height'], '图片')
          const image = step.image
          gate(image.gate)
          const allowed = manualShotStems(topic.id)
          if (customer || !allowed.includes(image.stem)) throw new Error('图片不属于固定镜头：' + image.stem)
          const requiredGate = MANUAL_SHOT_GATES[image.stem]
          if (requiredGate && (image.gate ?? step.gate) !== requiredGate) throw new Error('图片必须使用指定 gate：' + image.stem)
          if ((['rules-admin-image', 'rules-maintenance-image'].includes(requiredGate) || image.stem === 'drafts-01-save') && image.gate !== requiredGate) throw new Error('背景图必须独立使用 image.gate：' + image.stem)
          if (image.stem === 'prices-02-sync' && step.gate !== 'admin-price-sync') throw new Error('同步说明必须保留 admin-price-sync gate')
          if (topic.id === 'gift-split' && /^gift-split-0[123]-/.test(image.stem) && variant.key !== 'rules') throw new Error('配置图只属于规则变体')
          if (image.width !== 1440 || image.height !== manualShotHeight(image.stem)) throw new Error('图片尺寸不符合契约：' + image.stem + ' 应为 1440×' + manualShotHeight(image.stem))
          text(image.alt, customer, '图片描述')
          if (stems.has(image.stem) && JSON.stringify(stems.get(image.stem)) !== JSON.stringify(image)) throw new Error('同一镜头描述不一致：' + image.stem)
          stems.set(image.stem, image)
        }
      }
      if (variant.tips !== undefined) {
        if (!Array.isArray(variant.tips)) throw new Error('提示必须是数组')
        for (const tip of variant.tips) {
          shape(tip, ['title', 'text', 'gate'], ['title', 'text'], '提示')
          text(tip.title, customer, '提示标题'); text(tip.text, customer, '提示正文'); gate(tip.gate)
        }
      }
    }
  }
  if (['customer-buy', 'customer-orders'].filter(id => ids.has(id)).length === 1) throw new Error('客户双专题必须一起交付')
  if (final) {
    const missing = MANUAL_CATALOG.filter(topic => !ids.has(topic.id)).map(topic => topic.id)
    if (missing.length) throw new Error('最终手册缺少专题：' + missing.join(', '))
    const missingShots = MANUAL_CATALOG.flatMap(topic => manualShotStems(topic.id))
      .filter(stem => !stems.has(stem) && !OPTIONAL_MANUAL_SHOTS.includes(stem))
    if (missingShots.length) throw new Error('最终手册缺少镜头：' + missingShots.join(', '))
    // 拆行专题必须有按直提权分流的提交提示，否则低权限读者看不到自己的提交入口。
    const split = topics.find(topic => topic.id === 'gift-split')
    for (const key of ['rules', 'sales']) {
      const gates = split?.variants.find(variant => variant.key === key)?.tips?.map(tip => tip.gate) ?? []
      for (const gate of ['submit-contract', 'submit-review'])
        if (!gates.includes(gate)) throw new Error('拆行专题缺少提交提示：' + key + ' ' + gate)
    }
  }
  if (requireShots) {
    for (const topic of topics) {
      const expected = manualShotStems(topic.id)
      // 旧专题整组退文字只限过渡；最终检查仍强制五图恢复。
      if (!final && topic.id === 'gift-split' && !expected.some(stem => stems.has(stem))) continue
      const missing = expected.filter(stem => !stems.has(stem) && !OPTIONAL_MANUAL_SHOTS.includes(stem))
      if (missing.length) throw new Error('已交付专题缺少镜头：' + missing.join(', '))
    }
  }
  return { topics, images: [...stems.values()], missing: MANUAL_CATALOG.filter(topic => !ids.has(topic.id)).map(topic => topic.id) }
}

export async function loadManualTopics(options = {}) {
  const directory = new URL('./src/manual/topics/', import.meta.url)
  const files = (await readdir(directory)).filter(file => file.endsWith('.js')).sort()
  const topics = []
  for (const file of files) {
    if (!MANUAL_CATALOG.some(topic => file === topic.id + '.js')) throw new Error('未知手册文件：' + file)
    const source = await readFile(new URL(file, directory), 'utf8')
    assertManualText(source, file.startsWith('customer-'))
    // 允许本文件常量与展开复用，不允许导入、调用、函数或任意执行语句。
    const code = source.replace(/\/\*[\s\S]*?\*\/|\/\/[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'/g, '')
    if (/[()`]|=>|\b(import|function|class|throw|await|new|while|for|if|switch)\b/.test(code)) throw new Error('专题只允许可序列化数据：' + file)
    const bundled = await build({ stdin: { contents: source, loader: 'js', sourcefile: file }, write: false, bundle: true, format: 'esm', platform: 'node', logLevel: 'silent' })
    const loaded = await import('data:text/javascript;base64,' + Buffer.from(bundled.outputFiles[0].text).toString('base64'))
    if (loaded.default?.id + '.js' !== file || Object.keys(loaded).join() !== 'default') throw new Error('专题默认导出不符合文件名：' + file)
    topics.push(loaded.default)
  }
  return validateManualTopics(topics, { requireShots: true, ...options })
}

/** 供服务端隔离使用的私有产物；不含可执行代码，字段与前端注册表同源。 */
export async function manualPrivateArtifacts(registry, assets, authz) {
  const table = authz ?? JSON.parse(await readFile(new URL('./manual-authz.json', import.meta.url), 'utf8'))
  const { validateManualAuthz } = await import('./manual-authorization.mjs')
  validateManualAuthz(table)
  validateManualTopics(registry.topics, { requireShots: true })
  const imageMap = Object.fromEntries(assets.map(({ stem, filename }) => [stem, '/manual/' + filename]))
  return {
    'manual/authz.json': JSON.stringify(table, null, 2) + '\n',
    'manual/topics.json': JSON.stringify({
      version: MANUAL_VERSION,
      topics: registry.topics,
      shotHeights: table.shotHeights,
      optionalShots: table.optionalShots,
    }, null, 2) + '\n',
    'manual/assets.json': JSON.stringify({ version: MANUAL_VERSION, images: imageMap }, null, 2) + '\n',
  }
}
