import { test, after } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { buildPages, stop } from './pages-smoke.helper.mjs'
import {
  POLICY_OVERVIEW_PATH, customerLabel, filterPolicyCustomers, giftTierBusinessTypes, giftTierBuyText,
  giftTierGiftProductLabel, giftTierGiftText, giftTierGiftUnit, giftTierModeText, normalizePolicyOverview,
  policyState, policyStateCounts, policyStateText, productCode, rebateAmountText, rebateProductLabel,
  rebateTypeLabel, rebateUnitLabel, rebateValueLabel, ruleDateRange, sortGiftTiers, summarizeGifts,
  summarizeRebates,
} from './src/customer-policy-overview.js'

const rebate = (overrides = {}) => ({
  id: 11, scope: 'customer_product', category: null, customer_id: 1001, customer_name: '示例客户甲（合成）',
  product_id: 2001, product_name: '示例商品A（合成）', product_code: 'DEMO-SKU-A', product_missing: false,
  unit_id: 7, unit_name: '箱', unit_name_missing: false, type_id: 2, type_name: '促销返利',
  type_missing: false, rate_bps: 0, per_unit_cents: 500, enabled: true, starts_on: null,
  ends_on: '2026-12-31', version: 3, source: 'import', updated_by: 'admin',
  updated_at: '2026-12-16T09:00:00+08:00', ...overrides,
})

const tier = (overrides = {}) => ({
  buy_quantity: 10, buy_unit_id: 7, buy_unit_name: '箱', buy_unit_name_missing: false,
  gift_product_id: 2002, gift_product_name: '示例赠品B（合成）', gift_product_code: 'DEMO-SKU-B',
  gift_product_missing: false, gift_quantity: 2, gift_unit_id: 1, gift_unit_name: '袋',
  gift_unit_name_missing: false, repeat: true, max_uses: 2, label: '买十箱送两袋',
  split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销赠送' }], ...overrides,
})

const gift = (overrides = {}) => ({
  id: 21, scope: 'customer', customer_id: 1001, customer_name: '示例客户甲（合成）',
  product_id: 2001, product_name: '示例商品A（合成）', product_code: 'DEMO-SKU-A', product_missing: false,
  no_auto_gift: false, enabled: true, starts_on: null, ends_on: null, version: 2, source: 'manual',
  updated_by: 'admin', updated_at: '2026-12-16T09:00:00+08:00', tiers: [
    tier(),
    tier({ buy_quantity: 5, buy_unit_id: null, buy_unit_name: null, buy_unit_name_missing: false,
      gift_product_id: 2001, gift_product_name: '示例商品A（合成）', gift_product_code: 'DEMO-SKU-A',
      gift_quantity: 1, gift_unit_id: null, gift_unit_name: null, gift_unit_name_missing: false,
      repeat: false, max_uses: null, label: '买五送一', split: [] }),
  ], ...overrides,
})

const samplePayload = () => ({
  customers: [
    {
      id: 1001, name: '示例客户甲（合成）', code: 'DEMO-C001', name_missing: false,
      rebate_rules: [
        rebate({ id: 10, scope: 'customer_all', product_id: null, product_name: null, product_code: null,
          product_missing: false, unit_id: null, unit_name: null, type_id: 1, type_name: '正常返利',
          per_unit_cents: null, rate_bps: 300, ends_on: null }),
        rebate(),
        rebate({ id: 90, scope: 'category', product_id: null, product_name: null }),
      ],
      gift_rules: [
        gift(),
        gift({ id: 91, scope: 'all' }),
      ],
    },
    {
      id: 1001, name: '示例客户甲（合成）', code: 'DEMO-C001',
      rebate_rules: [
        rebate({ id: 11 }),
        rebate({ id: 12, unit_id: null, unit_name: null, rate_bps: 250, per_unit_cents: null }),
      ],
      gift_rules: [gift()],
    },
    {
      id: 5000, name: '仅有运费客户', code: 'DEMO-C500',
      rebate_rules: [], gift_rules: [],
    },
    {
      id: 9001, name: null, code: null, name_missing: true,
      rebate_rules: [
        rebate({ id: 31, customer_id: 9001, customer_name: null, product_id: 9999, product_name: null,
          product_code: null, product_missing: true, unit_id: 8, unit_name: null, unit_name_missing: true,
          type_id: 1, type_name: null, type_missing: true, rate_bps: 200, per_unit_cents: null }),
      ],
      gift_rules: [],
    },
  ],
})

const [bundle] = await buildPages(['pages-smoke.render.jsx'])
const ui = await import(bundle)
after(stop)

test('总览按客户ID去重，仅保留客户专属返利和搭赠并保留规则行', () => {
  const { customers, error } = normalizePolicyOverview(samplePayload())
  assert.equal(error, '')
  assert.equal(customers.length, 2)
  const customer = customers.find(item => String(item.id) === '1001')
  assert.equal(customer.label, '示例客户甲（合成）')
  assert.equal(customer.code, 'DEMO-C001')
  assert.deepEqual(customer.rebate_rules.map(rule => rule.id).sort((left, right) => left - right), [10, 11, 12])
  assert.deepEqual(customer.gift_rules.map(rule => rule.id), [21])
  assert.ok(customer.rebate_rules.every(rule => rule.scope !== 'category'))
  assert.ok(customer.gift_rules.every(rule => rule.scope === 'customer'))
  assert.equal(customers.some(item => String(item.id) === '5000'), false)
  const unknown = customers.find(item => String(item.id) === '9001')
  assert.equal(customerLabel(unknown), '未知客户（9001）')
  assert.equal(rebateProductLabel(unknown.rebate_rules[0]), '未知商品（9999）')
  assert.equal(rebateUnitLabel(unknown.rebate_rules[0]), '未知单位（8）')
  assert.equal(rebateTypeLabel(unknown.rebate_rules[0]), '未知返利种类（1）')
  assert.deepEqual(normalizePolicyOverview({}), { customers: [], error: '客户政策总览返回格式不正确，请重试。' })
  assert.equal(customerLabel({ id: 1, name: '旧名称', name_missing: true }), '未知客户（1）')
  assert.equal(rebateProductLabel({ scope: 'customer_product', product_id: 2, product_name: '旧名称',
    product_missing: true }), '未知商品（2）')
  assert.equal(rebateTypeLabel({ type_id: 1, type_name: '旧名称', type_missing: true }), '未知返利种类（1）')
  assert.equal(rebateUnitLabel({ unit_id: 7, unit_name: '旧单位', unit_name_missing: true }), '未知单位（7）')
})

test('有效期按北京时间首尾包含，区分停用、未生效、已到期和生效中', () => {
  const today = '2026-12-16'
  assert.equal(policyState({ enabled: false, starts_on: '2026-12-01', ends_on: '2026-12-31' }, today), 'disabled')
  assert.equal(policyState({ enabled: true, starts_on: '2026-12-17' }, today), 'upcoming')
  assert.equal(policyState({ enabled: true, ends_on: '2026-12-15' }, today), 'expired')
  assert.equal(policyState({ enabled: true, starts_on: '2026-12-16', ends_on: '2026-12-16' }, today), 'active')
  assert.equal(policyStateText({ enabled: true, starts_on: '2026-12-17' }, today), '未生效')
  assert.equal(ruleDateRange({}), '长期有效')
  assert.equal(ruleDateRange({ starts_on: '2026-01-01' }), '2026-01-01 起')
  assert.equal(ruleDateRange({ ends_on: '2026-01-31' }), '至 2026-01-31')
  assert.equal(ruleDateRange({ starts_on: '2026-01-01', ends_on: '2026-01-31' }), '2026-01-01 至 2026-01-31')
  assert.deepEqual(policyStateCounts([
    { enabled: true }, { enabled: false }, { enabled: true, starts_on: '2026-12-17' },
    { enabled: true, ends_on: '2026-12-15' },
  ], today), [
    { state: 'active', label: '生效中', count: 1 },
    { state: 'upcoming', label: '未生效', count: 1 },
    { state: 'expired', label: '已到期', count: 1 },
    { state: 'disabled', label: '已停用', count: 1 },
  ])
})

test('返利和搭赠详情保留商品、单位、数量、拆分业务类型和赠送方式', () => {
  const all = rebate({ scope: 'customer_all', product_id: null, product_name: null, unit_id: null, unit_name: null,
    type_id: 1, type_name: '正常返利', per_unit_cents: null, rate_bps: 300 })
  assert.equal(rebateProductLabel(all), '全部商品')
  assert.equal(rebateUnitLabel(all), '不区分单位')
  assert.equal(rebateAmountText(all), '3%')
  assert.equal(rebateValueLabel(all), '按成交额 3%（不区分单位）')
  const fixed = rebate()
  assert.equal(rebateValueLabel(fixed), '按销售单位定额 ¥5.00 / 箱')
  assert.equal(rebateAmountText(fixed), '¥5.00/箱')
  assert.equal(productCode(fixed), 'DEMO-SKU-A')

  const first = tier()
  assert.equal(giftTierBuyText(first), '买 10 箱')
  assert.equal(giftTierGiftProductLabel(first), '示例赠品B（合成）')
  assert.equal(giftTierGiftText(first, gift()), '示例赠品B（合成） 2 袋')
  assert.equal(giftTierBusinessTypes(first), '1 × 赠送；1 × 促销赠送')
  assert.equal(giftTierModeText(first), '每满门槛赠一次，每单最多 2 次')

  const defaults = tier({ buy_quantity: 5, buy_unit_id: null, buy_unit_name: null,
    gift_product_id: 2001, gift_product_name: null, gift_product_code: null,
    gift_quantity: 1, gift_unit_id: null, gift_unit_name: null, repeat: false, max_uses: null, split: [] })
  assert.equal(giftTierBuyText(defaults), '买 5 任意销售单位')
  assert.equal(giftTierGiftProductLabel(defaults, gift()), '示例商品A（合成）')
  assert.equal(giftTierGiftUnit(defaults), '默认单位')
  assert.equal(giftTierBusinessTypes(defaults), '未拆分')
  assert.equal(giftTierModeText(defaults), '达标只赠一次')
  const unknownUnits = tier({ buy_unit_id: 8, buy_unit_name: null, buy_unit_name_missing: true,
    gift_unit_id: 9, gift_unit_name: null, gift_unit_name_missing: true })
  assert.equal(giftTierBuyText(unknownUnits), '买 10 未知单位（8）')
  assert.equal(giftTierGiftUnit(unknownUnits), '未知单位（9）')
  assert.equal(giftTierGiftProductLabel(tier({ gift_product_id: 9999, gift_product_name: null }), gift()),
    '未知商品（9999）')
  assert.deepEqual(sortGiftTiers([first, defaults]).map(item => item.buy_quantity), [5, 10])
})

test('客户摘要只呈现简洁政策预览，搜索覆盖客户、商品、单位、业务类型及多关键字', () => {
  const { customers } = normalizePolicyOverview(samplePayload())
  const customer = customers.find(item => String(item.id) === '1001')
  const rebates = summarizeRebates(customer.rebate_rules, '2026-12-16')
  const gifts = summarizeGifts(customer.gift_rules, '2026-12-16')
  assert.equal(rebates.count, 3)
  assert.equal(rebates.states.find(item => item.state === 'active').count, 3)
  assert.match(rebates.preview, /全部商品 正常返利 3%/)
  assert.match(rebates.preview, /示例商品A（合成） 促销返利 2\.5%/)
  assert.match(rebates.preview, /等 3 条/)
  assert.equal(gifts.count, 1)
  assert.equal(gifts.invalidCount, 0)
  assert.match(gifts.preview, /示例商品A（合成） 2 档（买 5 任意销售单位 送 1 默认单位）/)

  for (const query of [
    'DEMO-C001', '1001', '示例客户甲', '促销返利', 'DEMO-SKU-B', '示例赠品B', '箱', '促销赠送',
    '全部商品', '生效中', '按成交额', '长期有效', '买十箱送两袋', '每单最多 2 次',
    '任意销售单位', '默认单位',
  ]) {
    assert.equal(filterPolicyCustomers(customers, query).some(item => String(item.id) === '1001'), true, query)
  }
  assert.equal(filterPolicyCustomers(customers, '示例 DEMO-SKU-A').length, 1)
  assert.match(filterPolicyCustomers(customers, '促销赠送')[0].gift_rules[0].tiers[0].split[1].business_type, /促销赠送/)
  assert.equal(filterPolicyCustomers(customers, '完全不匹配').length, 0)
})

test('搭赠档位异常全量计数独立于两条预览，详情异常优先且保留正常政策', () => {
  const healthyRule = gift({ id: 70, customer_id: 6002, product_id: 1, product_name: 'AAA 安全商品',
    product_code: 'DEMO-000', tiers: [tier({ gift_product_id: 1, gift_product_name: '安全商品',
      gift_product_code: 'DEMO-000', buy_unit_id: null, buy_unit_name: null, buy_unit_name_missing: false,
      gift_unit_id: null, gift_unit_name: null, gift_unit_name_missing: false, label: '常买常送' })] })
  const healthyRule2 = gift({ id: 73, customer_id: 6002, product_id: 2, product_name: 'BBB 正常商品',
    product_code: 'DEMO-001', tiers: [tier({ label: '正常档位' })] })
  const emptyObjectRule = gift({ id: 74, customer_id: 6002, product_id: 4, product_name: 'CCC 空对象商品',
    product_code: 'DEMO-003', enabled: false, tiers: [{}], tiers_invalid: true })
  const partialRule = gift({ id: 72, customer_id: 6002, product_id: 5, product_name: 'DDD 杂粮发糕',
    product_code: 'DEMO-004', starts_on: '2026-12-17',
    tiers: [tier({ label: '不应展示的档位', gift_product_name: '不应展示的赠品' }), null, '损坏档位'],
    tiers_invalid: true })
  const blockedInvalidRule = gift({ id: 75, customer_id: 6002, product_id: 6, product_name: 'EEE 阻断异常商品',
    product_code: 'DEMO-005', no_auto_gift: true, ends_on: '2026-12-15', tiers: [], tiers_invalid: true })
  const payload = {
    customers: [
      {
        id: 6001, name: '正常客户', code: 'K6001', name_missing: false,
        rebate_rules: [rebate({ id: 61, customer_id: 6001, product_id: 2001 })],
        gift_rules: [gift({ id: 62, customer_id: 6001 })],
      },
      {
        id: 6002, name: '档位异常客户', code: 'K6002', name_missing: false,
        rebate_rules: [rebate({ id: 63, customer_id: 6002, product_id: 2001 })],
        gift_rules: [healthyRule, healthyRule2, emptyObjectRule, partialRule, blockedInvalidRule, emptyObjectRule],
      },
    ],
  }
  const { customers, error } = normalizePolicyOverview(payload)
  assert.equal(error, '')
  assert.equal(customers.length, 2)
  const broken = customers.find(customer => String(customer.id) === '6002')
  const healthy = customers.find(customer => String(customer.id) === '6001')
  assert.equal(broken.rebate_rules.length, 1)
  assert.equal(broken.gift_rules.length, 5)
  assert.equal(healthy.gift_rules.length, 1)
  assert.equal(filterPolicyCustomers(customers, '搭赠档位异常').length, 1)
  assert.equal(filterPolicyCustomers(customers, '空对象商品').length, 1)
  const hit = filterPolicyCustomers(customers, '搭赠档位异常')[0]
  assert.equal(hit.gift_rules.length, 5)
  assert.doesNotThrow(() => normalizePolicyOverview({
    customers: [{ id: 6999, name: '空规则客户', gift_rules: [{}] }],
  }))

  const mixedSummary = summarizeGifts(broken.gift_rules, '2026-12-16')
  assert.match(mixedSummary.preview, /AAA 安全商品 1 档/)
  assert.doesNotMatch(mixedSummary.preview, /空对象商品|杂粮发糕|阻断异常商品|保留.*可读档位/)
  assert.match(mixedSummary.preview, /等 5 条/)
  assert.equal(mixedSummary.count, 5)
  assert.equal(mixedSummary.invalidCount, 3)
  assert.deepEqual(mixedSummary.states.map(item => [item.state, item.count]), [
    ['active', 2], ['upcoming', 1], ['expired', 1], ['disabled', 1],
  ])
  assert.equal(mixedSummary.states.reduce((sum, item) => sum + item.count, 0), mixedSummary.count)
  const previewOnlyTwo = summarizeGifts([healthyRule, healthyRule2, emptyObjectRule], '2026-12-16')
  assert.equal(previewOnlyTwo.invalidCount, 1)
  assert.doesNotMatch(previewOnlyTwo.preview, /空对象商品/)
  assert.match(previewOnlyTwo.preview, /安全商品 1 档.*BBB 正常商品.*等 3 条/)
  const invalidFirst = summarizeGifts([emptyObjectRule, healthyRule], '2026-12-16')
  assert.equal(invalidFirst.invalidCount, 1)
  assert.match(invalidFirst.preview, /CCC 空对象商品 搭赠档位异常，需核对/)
  assert.doesNotMatch(invalidFirst.preview, /已停用|必不赠送|不赠送/)

  const list = ui.renderCustomerPolicyOverview({ payload }).replaceAll('<!-- -->', '')
  assert.equal((list.match(/<tr class="policy-overview-row">/g) ?? []).length, 2)
  assert.match(list, /正常客户/)
  assert.match(list, /示例商品A/)
  assert.match(list, /档位异常客户/)
  assert.match(list, /AAA 安全商品 1 档.*等 5 条/)
  assert.match(list, /policy-overview-summary-badges[^]*?搭赠档位异常 3 条/)
  assert.doesNotMatch(list, /CCC 空对象商品|DDD 杂粮发糕|EEE 阻断异常商品|保留.*可读档位|买 0|未知商品（0）/)
  assert.doesNotMatch(list, /未设置/)

  const detail = ui.renderPolicyOverviewDetail(broken, '2026-12-16').replaceAll('<!-- -->', '')
  assert.equal((detail.match(/搭赠档位异常 3 条/g) ?? []).length, 1)
  assert.equal((detail.match(/<span class="badge returned">搭赠档位异常<\/span>/g) ?? []).length, 3)
  const warnings = detail.match(/搭赠档位异常，需核对[^<]*/g) ?? []
  assert.equal(warnings.length, 3)
  assert.ok(warnings.every(warning => !/已停用|必不赠送|不赠送/.test(warning)))
  assert.ok(warnings.every(warning => /原阻断设置照常保留/.test(warning)))
  assert.match(detail, /原阻断设置：未开启/)
  assert.match(detail, /原阻断设置：不自动搭赠/)
  assert.equal((detail.match(/原阻断设置：不自动搭赠/g) ?? []).length, 1)
  assert.doesNotMatch(detail, /不应展示的档位|不应展示的赠品|保留.*可读档位|买 0|送 0|未知商品（0）/)
  assert.doesNotMatch(detail, /有效期间内，该客户购买此商品不自动搭赠/)
  assert.match(detail, /商品编码 DEMO-000/)
  assert.match(detail, /商品编码 DEMO-005/)
  assert.match(detail, /AAA 安全商品/)
  assert.match(detail, /CCC 空对象商品/)
  assert.match(detail, /DDD 杂粮发糕/)
  assert.match(detail, /EEE 阻断异常商品/)
  assert.match(detail, /常买常送/)
  assert.match(detail, /买 10 任意销售单位/)
  assert.equal((detail.match(/赠送安排：按 1 个档位赠送/g) ?? []).length, 2)
  assert.match(detail, /示例赠品B（合成）/)
  assert.doesNotMatch(detail, /未设置档位/)

  const blockedValid = gift({ id: 80, customer_id: 6003, product_id: 610, product_name: '合法阻断商品',
    product_code: 'BLOCK-01', no_auto_gift: true, tiers: [], tiers_invalid: false })
  const blockedInvalid = gift({ id: 81, customer_id: 6003, product_id: 611, product_name: '阻断异常商品',
    product_code: 'BLOCK-02', no_auto_gift: true, tiers: [], tiers_invalid: true })
  const blockedHtml = ui.renderPolicyOverviewDetail({
    id: 6003, label: '阻断客户', code: 'K6003', rebate_rules: [], gift_rules: [blockedValid, blockedInvalid],
  }, '2026-12-16').replaceAll('<!-- -->', '')
  assert.equal((blockedHtml.match(/有效期间内，该客户购买此商品不自动搭赠/g) ?? []).length, 1)
  assert.match(blockedHtml, /停用、未生效或过期后恢复通用搭赠/)
  assert.match(blockedHtml, /原阻断设置：不自动搭赠/)
  assert.equal((blockedHtml.match(/原阻断设置：不自动搭赠/g) ?? []).length, 1)
  assert.match(blockedHtml, /设置：不自动搭赠/)
})

test('总览组件渲染加载、出错重试、空态、无匹配、列表和可关闭详情弹窗', () => {
  assert.equal(POLICY_OVERVIEW_PATH, '/admin/customer-policy-overview')
  const source = readFileSync(new URL('./src/customer-policy-overview.jsx', import.meta.url), 'utf8')
  assert.doesNotMatch(source, /\/products\/units|useUnitNames|useProductUnits/)
  assert.equal((source.match(/useResource\(POLICY_OVERVIEW_PATH, refreshKey\)/g) ?? []).length, 1)
  assert.match(source, /onClick=\{\(\) => setSelectedKey\(customer\.key\)\}/)
  assert.match(source, /onClick=\{resource\.refresh\}/)
  assert.match(source, /selected && <PolicyOverviewDetailDialog/)

  const loading = ui.renderCustomerPolicyOverview({ payload: null })
  assert.match(loading, /正在读取客户政策总览…/)
  assert.match(loading, /role="status"/)
  const failed = ui.renderCustomerPolicyOverview({ payload: null, error: '总览服务暂不可用' })
  assert.match(failed, /总览服务暂不可用/)
  assert.match(failed, />重试<\/button>/)
  const empty = ui.renderCustomerPolicyOverview({ onOpenCustomerConfig: () => {} })
  assert.match(empty, /暂无客户返利或搭赠规则/)
  assert.match(empty, /按客户配置<\/button>/)
  const noMatch = ui.renderCustomerPolicyOverview({ payload: samplePayload(), initialQuery: '不存在客户' })
  assert.match(noMatch, /没有匹配的客户/)
  assert.match(noMatch, /清除搜索<\/button>/)

  const list = ui.renderCustomerPolicyOverview({ payload: samplePayload() }).replaceAll('<!-- -->', '')
  assert.equal((list.match(/<tr class="policy-overview-row">/g) ?? []).length, 2)
  assert.match(list, /示例客户甲（合成）/)
  assert.match(list, /DEMO-C001/)
  assert.match(list, /ID 1001/)
  assert.match(list, /生效中 3/)
  assert.match(list, /全部商品 正常返利 3%/)
  assert.match(list, /示例商品A（合成） 2 档（买 5 任意销售单位 送 1 默认单位）/)
  assert.match(list, /未知客户（9001）/)
  assert.match(list, /未知商品（9999）/)
  assert.match(list, /未知返利种类（1）/)
  assert.doesNotMatch(list, /仅有运费客户/)

  const { customers } = normalizePolicyOverview(samplePayload())
  const customer = customers.find(item => String(item.id) === '1001')
  const detail = ui.renderPolicyOverviewDetail(customer, '2026-12-16').replaceAll('<!-- -->', '')
  assert.match(detail, /<dialog[^>]*aria-modal="true"/)
  assert.match(detail, /客户政策详情/)
  assert.match(detail, /aria-label="关闭弹窗"/)
  assert.match(detail, />关闭<\/button>/)
  assert.match(detail, /示例客户甲（合成） · 编码 DEMO-C001 · ID 1001/)
  assert.match(detail, /全部商品/)
  assert.match(detail, /按成交额 3%（不区分单位）/)
  assert.match(detail, /按销售单位定额 ¥5\.00 \/ 箱/)
  assert.match(detail, /按成交额 2\.5%（全部单位）/)
  assert.match(detail, /2026-12-31/)
  assert.match(detail, /示例赠品B（合成）/)
  assert.match(detail, /DEMO-SKU-B/)
  assert.match(detail, /买 10 箱/)
  assert.match(detail, /2 袋/)
  assert.match(detail, /1 × 赠送；1 × 促销赠送/)
  assert.match(detail, /每满门槛赠一次，每单最多 2 次/)
  assert.match(detail, /长期有效/)

  const states = { id: 1, label: '状态客户', code: 'S1', rebate_rules: [
    rebate({ id: 1, enabled: false }),
    rebate({ id: 2, starts_on: '2026-12-17', ends_on: null }),
    rebate({ id: 3, ends_on: '2026-12-15' }),
    rebate({ id: 4, starts_on: '2026-12-16', ends_on: '2026-12-16' }),
  ], gift_rules: [] }
  const statesHtml = ui.renderPolicyOverviewDetail(states, '2026-12-16')
  for (const label of ['已停用', '未生效', '已到期', '生效中']) assert.match(statesHtml, new RegExp(label))

  const blocked = { ...customer, gift_rules: [gift({ no_auto_gift: true, tiers: [] })] }
  const blockedHtml = ui.renderPolicyOverviewDetail(blocked, '2026-12-16')
  assert.match(blockedHtml, /不自动搭赠/)
  assert.match(blockedHtml, /有效期间内，该客户购买此商品不自动搭赠/)
  assert.match(blockedHtml, /停用、未生效或过期后恢复通用搭赠/)
})

test('超长客户名在列表和详情中完整呈现', () => {
  const longName = '演示市虚构区超长名称冷链体验门店示例客户甲第二经营分部（合成数据）'
  const payload = {
    customers: [{
      id: 7101, name: longName, code: 'DEMO-LONG-001', name_missing: false,
      rebate_rules: [rebate({ id: 710, customer_id: 7101, product_name: '超长客户商品' })],
      gift_rules: [],
    }],
  }
  const { customers, error } = normalizePolicyOverview(payload)
  assert.equal(error, '')
  assert.equal(customers[0].label, longName)
  const list = ui.renderCustomerPolicyOverview({ payload }).replaceAll('<!-- -->', '')
  assert.ok(list.includes(longName))
  const detail = ui.renderPolicyOverviewDetail(customers[0], '2026-12-16')
  assert.ok(detail.includes(longName))
})
