import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { BRIDGED_DETAIL_STATUS, collectLineErrors,
  contractDetailFields, contractDetailOf, contractDetailValue, contractFieldStatusClass,
  giftContextKey, giftLineCounts, giftOriginLabel, giftPlaceholderText, giftSwitchPlan, giftUnitHint, giftUnitOf, isManualGift, lineContractTotals,
  linePriceState, rememberedGiftCount,
  linePriceText, manualPriceDecision,
  manualTermsSummary, moneyText, priceSourceClass, priceSourceHint, quoteErrorText,
  manualPriceForGiftSwitch, manualPriceKey, manualPriceTarget,
  shouldRequestQuote, submitBlockReason, topLevelErrorText, unitPriceOf, parseFreightInput,
  editSalesLine, freightInputState, freightRequestValue, salesUnitName,
  confirmLineGuard,
  lineFreightOf, freightSourceLabel, freightLineText } from './src/order-lines.js'
import { FALLBACK_BUSINESS_TYPES, businessTypeChoices, businessTypeNotice,
  businessTypeOptionsState, businessTypeSelection, effectiveBusinessType, giftBusinessTypeOf,
  normalizeBusinessTypeOptions, orderItemsInput, restoredBusinessType, restoredSalesItems,
  salesItemInput, snapshotLineBusinessType
} from './src/line-business-types.js'
import { logisticsChoices, logisticsCompaniesState, logisticsCompanyInput, logisticsNotice,
  logisticsSelection, normalizeLogisticsCompanies } from './src/logistics-company.js'

const items = [
  { product_id: 11 },
  { product_id: 22 },
]

test('collectLineErrors 优先按 index 定位，并用 product_id 核对', () => {
  const { byRow, unplaced } = collectLineErrors([
    { index: 1, product_id: 22, code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' },
    { index: 0, product_id: 11, code: 'zero_price', message: '零价商品只能作为搭赠' },
  ], items)
  assert.deepEqual(unplaced, [])
  assert.equal(byRow.get('row-1').message, '该单位暂无价格，请改选单位')
  assert.equal(byRow.get('row-0').code, 'zero_price')
})

test('collectLineErrors 有效 index 但 product_id 不符时不贴到同商品其它行', () => {
  const { byRow, unplaced } = collectLineErrors([
    { index: 0, product_id: 22, message: '该单位暂无价格，请改选单位' },
  ], items)
  assert.equal(byRow.size, 0)
  assert.deepEqual(unplaced, [{ code: null, message: '该单位暂无价格，请改选单位' }])
})

test('collectLineErrors 有效 index 与 product_id 一致时映射该行', () => {
  const { byRow, unplaced } = collectLineErrors([
    { index: 1, product_id: 22, message: '数量须大于 0' },
  ], items)
  assert.deepEqual(unplaced, [])
  assert.deepEqual([...byRow.keys()], ['row-1'])
})

test('collectLineErrors 无 index 时按 product_id 回退第一条', () => {
  const sameProduct = [{ product_id: 1, row_key: 'first' }, { product_id: 1, row_key: 'second' }]
  const { byRow, unplaced } = collectLineErrors([{ product_id: 1, message: '旧响应' }], sameProduct)
  assert.deepEqual(unplaced, [])
  assert.deepEqual([...byRow.keys()], ['first'])
})

test('collectLineErrors 无 index 且 product_id 无匹配时留给整单提示', () => {
  const { byRow, unplaced } = collectLineErrors([{ product_id: 99, message: '找不到商品' }], items)
  assert.equal(byRow.size, 0)
  assert.deepEqual(unplaced, [{ code: null, message: '找不到商品' }])
})

test('collectLineErrors index 越界时即使商品存在也留给整单提示', () => {
  const { byRow, unplaced } = collectLineErrors([{ index: 9, product_id: 22, message: '越界' }], items)
  assert.equal(byRow.size, 0)
  assert.deepEqual(unplaced, [{ code: null, message: '越界' }])
})

test('collectLineErrors 按行身份定位，同商品一条错行不连带有效行', () => {
  const sameProduct = [
    { product_id: 1, row_key: 'bad-normal', quantity: 0 },
    { product_id: 1, row_key: 'good-gift', business_type: '赠送', quantity: 3 },
  ]
  const { byRow, unplaced } = collectLineErrors([
    { index: 0, product_id: 1, code: 'quantity_invalid', message: '数量须大于 0' },
  ], sameProduct)
  assert.deepEqual(unplaced, [])
  assert.deepEqual([...byRow.keys()], ['bad-normal'])
  assert.equal(byRow.has('good-gift'), false)
  // 旧响应没有可用 index 时才按 product_id 回退到第一条，不扩散到同商品另一行。
  const legacy = collectLineErrors([{ product_id: 1, message: '数量须大于 0' }], sameProduct)
  assert.deepEqual([...legacy.byRow.keys()], ['bad-normal'])
  // 只有一条失败行时不能判成「全部未计价」，否则有效赠品行会被搭赠占位隐藏。
  assert.equal(giftPlaceholderText({ quoteReady: true, quoteStatus: 'ready', giftLines: [],
    items: sameProduct, lineErrorsByRow: byRow }), '')
})

test('collectLineErrors 把定位不到行的错误留给整单提示', () => {
  const { byRow, unplaced } = collectLineErrors([
    { index: 9, product_id: 99, message: '订单不可为空' },
    { product_id: 11, message: '   ' },
  ], items)
  assert.equal(byRow.size, 0)
  assert.deepEqual(unplaced, [{ code: null, message: '订单不可为空' }])
})

test('collectLineErrors 容忍缺失的 line_errors（旧后端契约）', () => {
  assert.deepEqual(collectLineErrors(undefined, items), { byRow: new Map(), unplaced: [] })
  assert.deepEqual(collectLineErrors(null, []), { byRow: new Map(), unplaced: [] })
})

test('linePriceState 只认本次试算结果，试算失败不回退默认单位价', () => {
  assert.deepEqual(linePriceState({ quoteReady: true, quoteStatus: 'ready', quoteLine: { price_cents: 1234 } }),
    { pending: false, cents: 1234 })
  assert.deepEqual(linePriceState({ quoteReady: false, quoteStatus: 'error', quoteLine: null }),
    { pending: false, cents: null })
  assert.deepEqual(linePriceState({ quoteReady: false, quoteStatus: 'waiting', quoteLine: null }),
    { pending: true, cents: null })
  assert.deepEqual(linePriceState({ quoteReady: false, quoteStatus: 'loading', quoteLine: null }),
    { pending: true, cents: null })
  assert.deepEqual(linePriceState({ quoteReady: true, quoteStatus: 'ready', quoteLine: { price_cents: null } }),
    { pending: false, cents: null })
})

test('#16 方案 B：失败行显示「待修复」，合法行不因别的行失败而变「—」', () => {
  const failed = { code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' }
  const priced = { product_id: 11, price_cents: 5300 }
  // 非法行：可读文案 + 原因在行下方，不再是裸「—」。
  assert.equal(linePriceText({ quoteReady: true, quoteStatus: 'ready', quoteLine: null, lineError: failed }), '待修复')
  // 合法行：同一个降级响应里照常显示成交单价。
  assert.equal(linePriceText({ quoteReady: true, quoteStatus: 'ready', quoteLine: priced }), '¥53.00')
  assert.equal(linePriceText({ quoteReady: true, quoteStatus: 'ready', quoteLine: { price_cents: 0 } }), '¥0.00')
  // 合法行即使产品带默认单位价也不会凭空显示价格。
  assert.equal(linePriceText({ quoteReady: false, quoteStatus: 'error', quoteLine: null }), '待试算')
  assert.equal(linePriceText({ quoteReady: false, quoteStatus: 'loading', quoteLine: null }), '计算中…')
  assert.equal(linePriceText({ quoteReady: false, quoteStatus: null, quoteLine: null }), '—')
})

test('#16 方案 B：全部行未计价时搭赠区给占位说明，不整块消失', () => {
  const allFailed = new Map([['row-0', { message: '该单位暂无价格，请改选单位' }], ['row-1', { message: '数量非法' }]])
  const partial = new Map([['row-1', { message: '数量非法' }]])
  assert.equal(giftPlaceholderText({ quoteReady: true, quoteStatus: 'ready', giftLines: [],
    items, lineErrorsByRow: allFailed }), '试算未完成，搭赠明细暂不显示。')
  // 还有合法行时自动搭赠照常渲染，不占位。
  assert.equal(giftPlaceholderText({ quoteReady: true, quoteStatus: 'ready', giftLines: [],
    items, lineErrorsByRow: partial }), '')
  // 有赠品行时永远不占位。
  assert.equal(giftPlaceholderText({ quoteReady: true, quoteStatus: 'ready',
    giftLines: [{ product_id: 33, gift: true }], items, lineErrorsByRow: allFailed }), '')
  // 整单失败时只按上一次成功试算的自动搭赠数量判断；0 才不占位。
  assert.equal(giftPlaceholderText({ quoteReady: false, quoteStatus: 'error', giftLines: [],
    items, lineErrorsByRow: new Map(), lastGiftCount: 1 }),
  '试算未完成，搭赠明细暂不显示。')
  assert.equal(giftPlaceholderText({ quoteReady: false, quoteStatus: 'error', giftLines: [],
    items, lineErrorsByRow: new Map(), lastGiftCount: 0 }), '')
  assert.equal(giftPlaceholderText({ quoteReady: false, quoteStatus: 'loading', giftLines: [],
    items, lineErrorsByRow: new Map(), lastGiftCount: 1 }), '')
})

test('#16 复审二：搭赠记忆只对同一客户/商品/数量/单位上下文有效', () => {
  const base = { customerId: 1, items: [{ product_id: 1, quantity: 1, unit_id: 7 }] }
  const same = { customerId: 1, items: [{ product_id: 1, quantity: 1, unit_id: 7 }] }
  // 只改整单优惠 / 地址等不影响赠品资格的输入：上下文相同，记忆保留。
  assert.equal(giftContextKey(base), giftContextKey(same))
  // 换客户、改数量、改单位、换商品：上下文不同，记忆必须失效为未知。
  assert.notEqual(giftContextKey(base), giftContextKey({ customerId: 2, items: base.items }))
  assert.notEqual(giftContextKey(base),
    giftContextKey({ customerId: 1, items: [{ product_id: 1, quantity: 10, unit_id: 7 }] }))
  assert.notEqual(giftContextKey(base),
    giftContextKey({ customerId: 1, items: [{ product_id: 1, quantity: 1, unit_id: 8 }] }))
  assert.notEqual(giftContextKey(base),
    giftContextKey({ customerId: 1, items: [{ product_id: 2, quantity: 1, unit_id: 7 }] }))

  // 三态：未知 null / 已知 0 / 已知正数；上下文不一致一律回到未知。
  assert.equal(rememberedGiftCount({}), null)
  assert.equal(rememberedGiftCount({ lastGiftCount: 0 }), null)
  assert.equal(rememberedGiftCount({ lastGiftCount: 0, lastGiftContext: 'a', currentGiftContext: 'b' }), null)
  assert.equal(rememberedGiftCount({ lastGiftCount: 0, lastGiftContext: 'a', currentGiftContext: 'a' }), 0)
  assert.equal(rememberedGiftCount({ lastGiftCount: 2, lastGiftContext: 'a', currentGiftContext: 'a' }), 2)
  assert.equal(rememberedGiftCount({ lastGiftCount: Number.NaN, lastGiftContext: 'a', currentGiftContext: 'a' }), null)
})

test('#16 复审二：先无赠品成功 → 改数量且试算失败 → 未知态占位 → 修复恢复', () => {
  const before = { customerId: 1, items: [{ product_id: 1, quantity: 1, unit_id: 7 }] }
  const after = { customerId: 1, items: [{ product_id: 1, quantity: 10, unit_id: 7 }] }
  // 旧上下文成功试算出 0 个自动赠品：同一上下文下整单错误不占位。
  const knownNone = rememberedGiftCount({ lastGiftCount: 0, lastGiftContext: giftContextKey(before),
    currentGiftContext: giftContextKey(before) })
  assert.equal(giftPlaceholderText({ quoteStatus: 'error', items: before.items, lastGiftCount: knownNone }), '')
  // 改数量后赠品资格可能变化：旧记忆失效为未知，试算失败时必须占位。
  const unknown = rememberedGiftCount({ lastGiftCount: 0, lastGiftContext: giftContextKey(before),
    currentGiftContext: giftContextKey(after) })
  assert.equal(unknown, null)
  assert.equal(giftPlaceholderText({ quoteStatus: 'error', items: after.items, lastGiftCount: unknown }),
    '试算未完成，搭赠明细暂不显示。')
  // 修复优惠并重新试算成功、有自动赠品：赠品行照常渲染，占位消失。
  assert.equal(giftPlaceholderText({ quoteReady: true, quoteStatus: 'ready',
    giftLines: [{ product_id: 9, gift: true, rule_source: 'all' }], items: after.items }), '')
})

test('#16 复审二：有赠品客户切到无赠品客户不显示过期占位', () => {
  const withGifts = { customerId: 1, items: [{ product_id: 1, quantity: 10, unit_id: 7 }] }
  const noGifts = { customerId: 2, items: [{ product_id: 3, quantity: 1, unit_id: 7 }] }
  // 旧客户记忆 2 条赠品，切到新客户后上下文不符：不会沿用旧记忆。
  const carried = rememberedGiftCount({ lastGiftCount: 2, lastGiftContext: giftContextKey(withGifts),
    currentGiftContext: giftContextKey(noGifts) })
  assert.equal(carried, null)
  // 新客户试算成功且确认 0 条自动赠品后，再整单报错不占位。
  const fresh = rememberedGiftCount({ lastGiftCount: 0, lastGiftContext: giftContextKey(noGifts),
    currentGiftContext: giftContextKey(noGifts) })
  assert.equal(giftPlaceholderText({ quoteStatus: 'error', items: noGifts.items, lastGiftCount: fresh }), '')
})

test('#16 复审二：只改整单优惠不影响赠品记忆', () => {
  // 客户与明细不变、只有整单优惠变成超额：上下文一致，保留上次「有自动赠品」并继续占位。
  const context = giftContextKey({ customerId: 1, items: [{ product_id: 1, quantity: 10, unit_id: 7 }] })
  const remembered = rememberedGiftCount({ lastGiftCount: 2, lastGiftContext: context,
    currentGiftContext: context })
  assert.equal(remembered, 2)
  assert.equal(giftPlaceholderText({ quoteStatus: 'error',
    items: [{ product_id: 1, quantity: 10, unit_id: 7 }], lastGiftCount: remembered }),
  '试算未完成，搭赠明细暂不显示。')
})

test('#16 P2-1：自动搭赠在整单错误时的占位与恢复', () => {
  const autoGift = { product_id: 33, gift: true, rule_source: 'all' }
  // 1) 试算成功且有自动搭赠：照常渲染赠品行，不占位。
  assert.equal(giftPlaceholderText({ quoteReady: true, quoteStatus: 'ready', giftLines: [autoGift], items }), '')
  // 2) 输入超过商品金额的整单优惠后后端整单 400：没有赠品行，但按上次成功试算的
  //    搭赠行数给占位，纯自动搭赠也适用（复审 P2-1 的场景）。
  assert.equal(giftPlaceholderText({ quoteReady: false, quoteStatus: 'error', giftLines: [],
    items, lineErrorsByRow: new Map(), manualGiftIds: new Set(), lastGiftCount: 1 }),
  '试算未完成，搭赠明细暂不显示。')
  // 还没有任何成功试算结果时状态未知，自动搭赠无法排除，同样给通用占位。
  assert.equal(giftPlaceholderText({ quoteReady: false, quoteStatus: 'error', giftLines: [],
    items, lineErrorsByRow: new Map(), manualGiftIds: new Set() }),
  '试算未完成，搭赠明细暂不显示。')
  // 3) 改回合法优惠、重新试算成功：赠品行恢复，占位消失。
  assert.equal(giftPlaceholderText({ quoteReady: true, quoteStatus: 'ready', giftLines: [autoGift], items }), '')
  // 已知上一次试算确认没有赠品时，整单错误不再无端占位。
  assert.equal(giftPlaceholderText({ quoteReady: false, quoteStatus: 'error', giftLines: [],
    items, lineErrorsByRow: new Map(), manualGiftIds: new Set(), lastGiftCount: 0 }), '')
})

test('#16 方案 B：提交按钮在未计价时保持禁用并给出可读原因', () => {
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready', unpricedCount: 1 }),
    '商品明细中有 1 行未计价，请先修复后再提交')
  // 未计价优先于其它禁用原因：先让用户修明细。
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready', unpricedCount: 1, invoiceReady: false }),
    '商品明细中有 1 行未计价，请先修复后再提交')
  // 全部合法时只剩已知原因。
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready', invoiceReady: false }),
    '请选择本单票据类型及税率')
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready', needsAddress: true }),
    '请填写本次订单的收货地址')
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready' }), '')
  assert.equal(submitBlockReason({ quoteReady: false, quoteStatus: 'error' }), '试算未完成，请先重新试算')
  assert.equal(submitBlockReason({ quoteReady: false, quoteStatus: 'loading' }), '正在更新订单试算，请稍候')
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready', busy: true }), '正在处理，请稍候')
  // 送货必选物流公司：列表可用但没选时阻断；值不在档案内给出具体原因。
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready', needsLogistics: true }),
    '请选择物流公司')
  assert.equal(submitBlockReason({ quoteReady: true, quoteStatus: 'ready', needsLogistics: true,
    logisticsReason: '物流公司「旧物流」不在智邦当前档案内，请重新选择' }),
  '物流公司「旧物流」不在智邦当前档案内，请重新选择')
})

test('priceSourceHint 把方案名/有效期与回退原因收进悬浮提示', () => {
  assert.equal(priceSourceHint({
    price_source: 'scheme', scheme_title: '2026 年度协议价', effect_from: '2026-01-01', effect_to: '2026-12-31',
  }), '客户专属价 · 2026 年度协议价 · 有效期 2026-01-01 ~ 2026-12-31')
  assert.equal(priceSourceHint({ price_source: 'catalog', price_note: '未命中客户专属价方案' }),
    '档案价 · 未命中客户专属价方案')
  assert.equal(priceSourceHint({ price_source: 'catalog' }), '档案价')
  assert.equal(priceSourceHint(null), '')
})

test('priceSourceClass 只用颜色区分数值来源', () => {
  assert.equal(priceSourceClass({ price_source: 'scheme' }), 'price-scheme')
  assert.equal(priceSourceClass({ price_source: 'catalog' }), 'price-catalog')
  assert.equal(priceSourceClass({ price_source: 'other' }), '')
  assert.equal(priceSourceClass(null), '')
})

test('topLevelErrorText 不重复行级提示，但保留不同原因的订单级错误', () => {
  const line = [{ index: 1, product_id: 22, message: '该单位暂无价格，请改选单位' }]
  // 后端把首条行级 message 同时放在顶层：已就地展示，不再重复。
  assert.equal(topLevelErrorText('该单位暂无价格，请改选单位', line), '')
  // 顶层是另一个原因（订单级）：必须保留，不能被行级提示吞掉。
  assert.equal(topLevelErrorText('该客户已停用，不能开单', line), '该客户已停用，不能开单')
  // 无行级错误时维持旧行为，顶层文案照常显示。
  assert.equal(topLevelErrorText('存在智邦未返回的商品或赠品，请重新选择', []), '存在智邦未返回的商品或赠品，请重新选择')
  assert.equal(topLevelErrorText('  ', line), '')
  assert.equal(topLevelErrorText(undefined, undefined), '')
})

const configuredDetail = {
  configured: true, business_type: '正常',
  rebate_unit_cents: 1840, rebate_total_cents: 18400,
  freight_unit_cents: 120, freight_total_cents: 1200,
  freight_pay_mode: '公司承担公司自付', logistics_company: '顺丰',
}

test('#14 合同明细：1840 分/10 件显示 ¥18.40 与 ¥184.00', () => {
  const fields = Object.fromEntries(contractDetailFields(configuredDetail).map(({ key, value }) => [key, value]))
  assert.equal(fields.rebate_unit_cents, '¥18.40')
  assert.equal(fields.rebate_total_cents, '¥184.00')
  assert.equal(fields.freight_total_cents, '¥12.00')
  assert.equal(fields.business_type, '正常')
  assert.equal(fields.freight_pay_mode, '公司承担公司自付')
  assert.equal(contractDetailValue(configuredDetail, 'logistics_company'), '顺丰')
})

test('常用单位数量沿用后端十进制文本，赠品不显示为金额', () => {
  const detail = { configured: true, mapped: ['base_quantity'], base_quantity: '2.123456789123' }
  const fields = contractDetailFields(detail, { gift: true })
  assert.equal(fields.find(field => field.key === 'base_quantity').value, '2.123456789123')
  assert.ok(!contractDetailFields(configuredDetail).some(field => field.key === 'base_quantity'))
})

test('#14 合同明细：未配置的字段显示「未配置」而不是 0.00', () => {
  assert.equal(contractDetailValue(null, 'rebate_total_cents'), '未配置')
  assert.equal(contractDetailValue({ configured: false, rebate_total_cents: 0 }, 'rebate_total_cents'), '未配置')
  assert.equal(contractDetailValue({ configured: true, rebate_total_cents: null }, 'rebate_total_cents'), '未配置')
  assert.equal(contractDetailValue({ configured: true, freight_pay_mode: '  ' }, 'freight_pay_mode'), '未配置')
  assert.equal(contractDetailValue({ configured: true, rebate_total_cents: 0 }, 'rebate_total_cents'), '¥0.00')
  const fields = contractDetailFields(null)
  assert.equal(fields.length, 7)
  assert.ok(fields.every(field => field.missing && field.value === '未配置'))
})

test('P2 合同明细状态：桥接列只标「已提交·待补写」，不冒充已写入', () => {
  assert.equal(BRIDGED_DETAIL_STATUS, '已提交·待补写')
  assert.equal(contractFieldStatusClass('已写入'), 'approved')
  assert.equal(contractFieldStatusClass('未写入'), 'pending')
  assert.equal(contractFieldStatusClass(BRIDGED_DETAIL_STATUS), 'pending')
  assert.equal(contractFieldStatusClass('未补写'), 'pending')
  assert.equal(contractFieldStatusClass('未映射'), 'cancelled')
})

test('#14 搭赠行：业务类型按合同值显示，返利显示「不计返利」，不再有赠送标记', () => {
  const giftDetail = { ...configuredDetail, business_type: '赠送' }
  const fields = Object.fromEntries(contractDetailFields(giftDetail, { gift: true }).map(({ key, value }) => [key, value]))
  assert.equal(fields.business_type, '赠送')
  assert.equal('gift_flag' in fields, false)
  assert.equal(fields.rebate_unit_cents, '不计返利')
  assert.equal(fields.rebate_total_cents, '不计返利')
  assert.equal(fields.freight_total_cents, '¥12.00')
})

test('#14 合同明细：未映射显示「未配置」，已映射但本行无值显示「无值」', () => {
  const mappedDetail = {
    ...configuredDetail,
    rebate_unit_cents: null,
    mapped: ['business_type', 'rebate_unit_cents', 'rebate_total_cents'],
  }
  assert.equal(contractDetailValue(mappedDetail, 'rebate_unit_cents'), '无值')
  assert.equal(contractDetailValue(mappedDetail, 'logistics_company'), '未配置')
  const fields = Object.fromEntries(contractDetailFields(mappedDetail).map(({ key, value }) => [key, value]))
  assert.equal(fields.rebate_unit_cents, '无值')
  assert.equal(fields.logistics_company, '未配置')
  const rebateUnit = contractDetailFields(mappedDetail).find(field => field.key === 'rebate_unit_cents')
  assert.equal(rebateUnit.missing, true)
  // 旧后端没有 mapped 时保持旧语义：null 视为未配置。
  assert.equal(contractDetailValue({ configured: true, rebate_unit_cents: null }, 'rebate_unit_cents'), '未配置')
})

test('#14 窄列合计：未配置返回 null（界面显示「—」），零值仍显示 0', () => {
  assert.deepEqual(lineContractTotals(configuredDetail), { rebateCents: 18400, freightCents: 1200 })
  assert.deepEqual(lineContractTotals({ configured: true, rebate_total_cents: 0, freight_total_cents: 0 }),
    { rebateCents: 0, freightCents: 0 })
  assert.deepEqual(lineContractTotals(null), { rebateCents: null, freightCents: null })
  assert.deepEqual(lineContractTotals({ configured: false, rebate_total_cents: 0 }), { rebateCents: null, freightCents: null })
  assert.equal(contractDetailOf({ contract_detail: { configured: true } }).configured, true)
  assert.equal(contractDetailOf({}), null)
  assert.equal(contractDetailOf(null), null)
  assert.equal(moneyText(18400), '¥184.00')
})

// ---------- PR #15 三个阻断 ----------

test('#15 阻断1：整单失败没有 line_errors 时结算区必须给出后端原因', () => {
  // 整单优惠 99999 元超过订单金额：后端不带行级错误，只有顶层 message。
  assert.equal(quoteErrorText({ message: '整单优惠金额不能超过订单金额' }), '整单优惠金额不能超过订单金额')
  // lineErrors 缺失/非数组都不能抛错（早先这里引用了一个不存在的变量）。
  assert.equal(quoteErrorText({ message: '订单不可为空' }), '订单不可为空')
  assert.equal(quoteErrorText({ message: '订单不可为空', lineErrors: null }), '订单不可为空')
  assert.equal(quoteErrorText(null), '')
  assert.equal(quoteErrorText(undefined), '')
  // 与行级提示同因的顶层文案不重复；不同原因（订单级）仍要保留。
  const err = { message: '该单位暂无价格，请改选单位',
    lineErrors: [{ index: 0, product_id: 11, message: '该单位暂无价格，请改选单位' }] }
  assert.equal(quoteErrorText(err), '')
  assert.equal(quoteErrorText({ message: '该客户已停用', lineErrors: err.lineErrors }), '该客户已停用')
  // topLevelErrorText 的 items 参数必须是数组；传错类型不能连累整块提示。
  assert.equal(topLevelErrorText('该客户已停用', err.lineErrors, 2), '该客户已停用')
})

test('#15 阻断2：手改价基准取这一行的试算默认价（方案价优先于档案价）', () => {
  const schemeCents = 1234567 // 方案价 ¥12,345.67
  const catalogCents = 92000 // 所选单位档案价 ¥920.00
  // 客户有方案价，用户把价格改回档案价：与默认价不同，必须作为手工调价发出去。
  assert.deepEqual(manualPriceDecision({ canManual: true, touched: true, priceCents: catalogCents, baselineCents: schemeCents }),
    { changed: true, cents: catalogCents, baselineKnown: true })
  // 改回默认价本身 = 没改，不写 manual_terms.prices，也不需要审批原因。
  assert.deepEqual(manualPriceDecision({ canManual: true, touched: true, priceCents: schemeCents, baselineCents: schemeCents }),
    { changed: false, cents: null, baselineKnown: true })
  // 没碰过单价 / 无手工调价权限 / 价格为空，都不发调价。
  assert.equal(manualPriceDecision({ canManual: true, touched: false, priceCents: catalogCents, baselineCents: schemeCents }).changed, false)
  assert.equal(manualPriceDecision({ canManual: false, touched: true, priceCents: catalogCents, baselineCents: schemeCents }).changed, false)
  assert.equal(manualPriceDecision({ canManual: true, touched: true, priceCents: null, baselineCents: schemeCents }).changed, false)
  // 首次试算还没回来（基准未知）时宁可算手改，也不能吞掉用户输入。
  assert.deepEqual(manualPriceDecision({ canManual: true, touched: true, priceCents: catalogCents, baselineCents: null }),
    { changed: true, cents: catalogCents, baselineKnown: false })
})

test('#15 阻断3：搭赠单位锁商品默认单位并给出原因', () => {
  const product = { id: 3, name: '餐盒 A', unit: '箱', unit_id: 1, price_cents: 12345,
    units: [{ unit_id: 1, name: '箱', price_cents: 12345 }, { unit_id: 2, name: '个', price_cents: 1300 }] }
  assert.deepEqual(giftUnitOf(product), { unitId: 1, unitName: '箱', priceCents: 12345 })
  assert.equal(giftUnitHint(product), '搭赠按商品默认单位「箱」计价与计运费，不能改选单位')
  // 没有单位字典时按商品自身的默认单位与档案价。
  assert.deepEqual(giftUnitOf({ unit: '件', price_cents: 500 }), { unitId: '', unitName: '件', priceCents: 500 })
  assert.equal(giftUnitHint({ unit: '件' }), '搭赠按商品默认单位「件」计价与计运费，不能改选单位')
  assert.deepEqual(giftUnitOf(null), { unitId: '', unitName: '', priceCents: null })
})

test('#15 B4：赠送切回正常销售必须重置价格状态并重新报一次正常价', () => {
  // 真实商品：箱 7 是默认单位（档案价 9200），件 6 是本单选的单位（档案价 920）。
  const product = { id: 1, name: '荞麦窝窝头', unit: '箱', unit_id: 7, price_cents: 9200,
    units: [{ unit_id: 6, name: '件', price_cents: 920 }, { unit_id: 7, name: '箱', price_cents: 9200 }] }
  assert.equal(unitPriceOf(product, '6'), 920)
  // 价格缺失（不是显式 0）返回 null，界面提示改选单位；显式 0 才返回 0 供赠送兜底。
  const missing = { ...product, price_cents: 0, price_missing: true,
    units: [{ unit_id: 6, name: '件', price_cents: 920 }, { unit_id: 7, name: '箱', price_cents: null }] }
  assert.equal(unitPriceOf(missing, '7'), null)
  assert.equal(unitPriceOf(missing, ''), null)
  assert.equal(unitPriceOf(missing, '6'), 920)
  const explicitZero = { ...product, price_cents: 0, price_missing: false,
    units: [{ unit_id: 7, name: '箱', price_cents: 0 }] }
  assert.equal(unitPriceOf(explicitZero, '7'), 0)

  // 打开弹窗默认落在箱：9200。用户改选「件」后是 920。
  const before = { unitId: '6', priceText: '9.20' }
  // 勾搭赠：单位锁到默认单位「箱」，单价清空，手改判定与试算基准一起清零。
  const giftPlan = giftSwitchPlan({ next: true, product, unitId: before.unitId, unitBeforeGift: '' })
  assert.deepEqual(giftPlan, { unitId: '7', priceText: '', touched: false, baselineCents: null })
  // 搭赠那次试算返回价是 0：不能写回单价框，也不能当手改基准；空价时仍要继续报价。
  assert.equal(shouldRequestQuote({ gift: true, touched: false, priceCents: null }), true)
  assert.equal(shouldRequestQuote({ gift: false, touched: false, priceCents: null }), true)

  // 切回正常销售：单位恢复「件」、单价回到该单位档案价，状态全清零 —— 这就是重报价的起点。
  const backPlan = giftSwitchPlan({ next: false, product, unitId: '7', unitBeforeGift: before.unitId })
  assert.deepEqual(backPlan, { unitId: '6', priceText: '9.20', touched: false, baselineCents: null })
  // 恢复后的价格可解析、可直接加入明细；不会留下 0.00 或空价。
  assert.notEqual(backPlan.priceText, '')
  assert.ok(Number(backPlan.priceText) > 0)

  // 快速连点两次：先切搭赠再切回，最终状态等于起点，没有中间态残留。
  const toggleBack = giftSwitchPlan({ next: false, product, unitId: giftPlan.unitId,
    unitBeforeGift: before.unitId })
  assert.deepEqual(toggleBack, backPlan)
  // 没有记下原单位（例如刚换过商品）时按默认单位恢复，也不会回到空价。
  assert.deepEqual(giftSwitchPlan({ next: false, product, unitId: '7', unitBeforeGift: '' }),
    { unitId: '7', priceText: '92.00', touched: false, baselineCents: null })

  // 手改过非法单价时仍然停下等输入，不能拿空价去试算。
  assert.equal(shouldRequestQuote({ gift: false, touched: true, priceCents: null }), false)
  assert.equal(shouldRequestQuote({ gift: false, touched: true, priceCents: 9200 }), true)
})

test('#17 手工调整摘要：只数真正填了的行，空价与空搭赠都不算', () => {
  // 面板撤掉后结算区靠这条摘要说明「影响几行」，不能把空输入算进去。
  assert.deepEqual(manualTermsSummary(null), { priceLines: 0, giftLines: 0, total: 0, text: '' })
  assert.deepEqual(manualTermsSummary({ reason: '客户临时议价', prices: {}, gifts: [] }),
    { priceLines: 0, giftLines: 0, total: 0, text: '' })
  assert.deepEqual(manualTermsSummary({ prices: { 1: '92.00', 2: '  ' }, gifts: [] }),
    { priceLines: 1, giftLines: 0, total: 1, text: '手改价 1 行' })
  // 赠品已是 items 行，不再进 manual_terms；摘要只反映手改价。
  assert.deepEqual(manualTermsSummary({ prices: {}, gifts: [{ product_id: 3, quantity: 2 }] }),
    { priceLines: 0, giftLines: 0, total: 0, text: '' })
  assert.deepEqual(manualTermsSummary({ prices: { 1: '92.00', 2: '0.01' }, gifts: [{ product_id: 3 }, { product_id: 4 }] }),
    { priceLines: 2, giftLines: 0, total: 2, text: '手改价 2 行' })
})

test('手工调价按行键传递，同商品多行互不影响，旧商品键仍可读', () => {
  assert.equal(manualPriceKey({ row_key: 'line-1', product_id: 1 }), 'row:line-1')
  assert.equal(manualPriceKey({ product_id: 1 }), 'product:1')
  const rows = [{ row_key: 'line-1', product_id: 1 }, { row_key: 'line-2', product_id: 1 }]
  // 两行同商品：各自按 row_key 定位，不会把一行价格发给另一行。
  assert.deepEqual(manualPriceTarget('row:line-2', rows), { row_key: 'line-2', product_id: 1 })
  // 旧快照只有 product_id 时仍能读出商品级调价，由后端兜底到第一条同商品行。
  assert.deepEqual(manualPriceTarget('product:1', rows), { product_id: 1 })
  // 行删除后残留的调价不再发进请求。
  assert.equal(manualPriceTarget('row:gone', rows), null)
})

test('明细表切赠送只清该行调价，同商品其它行保留', () => {
  const normal = { product_id: 1, business_type: '正常', row_key: 'sale' }
  const second = { product_id: 1, business_type: '正常', row_key: 'sale-2' }
  const gift = { product_id: 1, business_type: '赠送', row_key: 'gift' }
  const manual = { reason: '调价', prices: {
    'row:sale': '80.00', 'row:sale-2': '70.00', 'row:gift': '60.00', 'product:2': '99.00' }, gifts: [] }
  // 切赠品行：只删这一行自己的调价，其它正常行保留自己的单价。
  assert.deepEqual(manualPriceForGiftSwitch(manual, [normal, second, gift], gift).prices,
    { 'row:sale': '80.00', 'row:sale-2': '70.00', 'product:2': '99.00' })
  // 这一行没有调价时原样返回。
  assert.equal(manualPriceForGiftSwitch(manual, [gift], { product_id: 3, row_key: 'other' }), manual)
  // 旧商品级调价：同商品仍有正常行时保留，只剩赠品行时才删除；其它行不动。
  const legacy = { reason: '调价', prices: { 'product:1': '80.00', 'row:other': '99.00' }, gifts: [] }
  assert.deepEqual(manualPriceForGiftSwitch(legacy, [normal, gift], gift).prices, legacy.prices)
  assert.deepEqual(manualPriceForGiftSwitch(legacy, [gift], gift).prices, { 'row:other': '99.00' })
  assert.equal(manualPriceForGiftSwitch(null, [gift], gift), null)
})

test('同一商品可连续添加多行，正常/促销不再被重复行拦截', () => {
  const product = { id: 1, name: '原点荠菜卷' }
  const state = freightInputState({ ruleUnitCents: 0, ruleKnown: true, ruleSource: 'rule', text: '' })
  // 同一商品先加正常行，再加促销、样品行都应放行；业务类型各行独立。
  for (const businessType of ['正常', '促销', '样品']) {
    const result = confirmLineGuard({ product, businessType, canManual: true, quantity: 1,
      priceCents: businessType === '样品' ? 0 : 9200, freightState: state })
    assert.equal(result.ok, true, businessType + ' 应允许再次添加')
  }
  // 前端不再保留任何重复正常行拦截和文案。
  for (const file of ['./src/order-lines.js', './src/main.jsx', './src/order-line-dialog.jsx']) {
    const source = readFileSync(new URL(file, import.meta.url), 'utf8')
    assert.doesNotMatch(source, /同一商品只能有一条正常销售行/, file)
    assert.doesNotMatch(source, /duplicateSaleLineMessage/, file)
  }
})

// ---------- Issue #25：手动行运费 ----------
test('#25 运费输入：两位小数校验，非负，超精度直接判无效', () => {
  assert.deepEqual(parseFreightInput(''), { empty: true, cents: null, invalid: false })
  assert.deepEqual(parseFreightInput(' 2.5 '), { empty: false, cents: 250, invalid: false })
  assert.deepEqual(parseFreightInput('0'), { empty: false, cents: 0, invalid: false })
  assert.deepEqual(parseFreightInput('12.30'), { empty: false, cents: 1230, invalid: false })
  // 超过两位小数、负数、带字母都拒绝，避免静默四舍五入。
  assert.equal(parseFreightInput('1.234').invalid, true)
  assert.equal(parseFreightInput('-1').invalid, true)
  assert.equal(parseFreightInput('abc').invalid, true)
  assert.equal(parseFreightInput('10000.00').cents, 1000000)
  assert.equal(parseFreightInput('10000.01').invalid, true)
})

test('普通行按销售单位手填运费，显式零、清空、换单位和转赠送分别构造请求', () => {
  const product = { unit: '件', units: [{ unit_id: 368, name: '件' }, { unit_id: 369, name: '包' }] }
  const item = { product_id: 3, product, unit_id: 369, row_key: 'package', quantity: 2 }
  const duplicate = { ...item, row_key: 'other', freight_unit_cents: 180 }
  assert.equal(salesUnitName(product, '369'), '包')
  const edited = editSalesLine(item, { freightText: '0.09' })
  assert.deepEqual(orderItemsInput([edited, duplicate]).map(line => line.freight_unit_cents), [9, 180])
  const zero = editSalesLine(edited, { freightText: '0' })
  assert.equal(salesItemInput(zero).freight_unit_cents, 0)
  assert.equal(editSalesLine(zero, { quantity: 4 }).freight_unit_cents, 0)
  for (const patch of [{ freightText: '' }, { unit_id: 368 }, { business_type: '赠送' }]) {
    const cleared = editSalesLine(edited, patch)
    assert.equal(cleared.freightText, '')
    assert.equal('freight_unit_cents' in salesItemInput(cleared), false)
    assert.equal('freightText' in salesItemInput(cleared), false)
  }
  assert.match(freightInputState({ ruleKnown: true, ruleSource: 'rule', ruleUnitCents: 180, unit: '包' }).hint, /¥1\.80\/包/)
})

test('#25 命中规则时手填爆红态，且仍可提交', () => {
  const hit = freightInputState({ ruleUnitCents: 120, ruleKnown: true, text: '2.00' })
  assert.equal(hit.conflict, true)
  assert.equal(hit.overridden, true)
  assert.equal(hit.invalid, false)
  assert.match(hit.hint, /已命中规则 ¥1\.20\/单位，手动值将覆盖/)
  // 爆红态不阻止提交：请求值就是手填值。
  assert.equal(freightRequestValue(hit), 200)
  // 与规则一致时不算覆盖，也不爆红。
  const same = freightInputState({ ruleUnitCents: 120, ruleKnown: true, text: '1.20' })
  assert.equal(same.conflict, false)
  assert.equal(freightRequestValue(same), 120)
})

test('#25 未命中规则给可手填提示，清空回落到规则值与 0', () => {
  const miss = freightInputState({ ruleUnitCents: null, ruleKnown: true, text: '' })
  assert.equal(miss.hint, '该客户此商品没有运费规则，可手动填写')
  assert.equal(miss.overridden, false)
  assert.equal(miss.cents, 0)
  assert.equal(freightRequestValue(miss), undefined)
  // 有规则时清空 = 回落到规则值，且不带 freight_unit_cents（没手填就不进请求）。
  const empty = freightInputState({ ruleUnitCents: 120, ruleKnown: true, text: '' })
  assert.equal(empty.cents, 120)
  assert.equal(empty.overridden, false)
  assert.match(empty.hint, /按规则 ¥1\.20\/单位/)
  assert.equal(freightRequestValue(empty), undefined)
  // 旧后端没有运费来源字段时不做命中判断，只按手动值算。
  const legacy = freightInputState({ ruleUnitCents: null, ruleKnown: false, text: '0.60' })
  assert.equal(legacy.conflict, false)
  assert.equal(freightRequestValue(legacy), 60)
  assert.equal(freightRequestValue(freightInputState({ ruleKnown: true, text: '1.234' })), undefined)
})

test('无规则的包行可手填 0.09 或 0，清空恢复 0；切到件不沿用包手填值', () => {
  const product = { id: 3, unit: '件', units: [{ unit_id: 368, name: '件' }, { unit_id: 369, name: '包' }] }
  const noRule = { ruleUnitCents: 0, ruleKnown: true, ruleSource: 'none', unit: '包' }
  const item = { product_id: 3, product, unit_id: 369, row_key: 'pkg', quantity: 2 }
  const nine = freightInputState({ ...noRule, text: '0.09' })
  assert.equal(nine.hasRule, false)
  assert.equal(nine.overridden, true)
  assert.equal(freightRequestValue(nine), 9)
  assert.match(nine.hint, /没有运费规则.*¥0\.09\/包/)
  assert.equal(salesItemInput(editSalesLine(item, { freightText: '0.09' })).freight_unit_cents, 9)
  const zero = freightInputState({ ...noRule, text: '0' })
  assert.equal(zero.overridden, true)
  assert.equal(freightRequestValue(zero), 0)
  assert.equal(salesItemInput(editSalesLine(item, { freightText: '0' })).freight_unit_cents, 0)
  const blank = freightInputState({ ...noRule, text: '' })
  assert.equal(blank.cents, 0)
  assert.equal(blank.overridden, false)
  assert.equal(freightRequestValue(blank), undefined)
  const switched = editSalesLine(editSalesLine(item, { freightText: '0.09' }), { unit_id: 368 })
  assert.equal(switched.freightText, '')
  assert.equal('freight_unit_cents' in salesItemInput(switched), false)
  assert.equal(salesItemInput(switched).unit_id, 368)
})

test('#25 B3 非法运费必须拦住「加入明细」，不能静默按规则价落行', () => {
  const product = { id: 2 }
  const invalid = freightInputState({ ruleUnitCents: 125, ruleKnown: true, ruleSource: 'rule', text: '1.234' })
  assert.equal(invalid.invalid, true)
  assert.equal(freightRequestValue(invalid), undefined)
  const blocked = confirmLineGuard({ product, canManual: true, quantity: 10, priceCents: 9200,
    freightState: invalid, needsTerms: false, reason: '' })
  assert.equal(blocked.ok, false)
  assert.equal(blocked.focus, 'freight')
  assert.match(blocked.error, /运费格式不对/)
  // 合法运费、其它条件齐全时才放行。
  const okState = freightInputState({ ruleUnitCents: 125, ruleKnown: true, ruleSource: 'rule', text: '' })
  assert.deepEqual(confirmLineGuard({ product, canManual: true, quantity: 10, priceCents: 9200,
    freightState: okState, needsTerms: false, reason: '' }), { ok: true, error: '', focus: null })
  // 搭赠行没有手填运费这回事，不因空值被拦。
  assert.equal(confirmLineGuard({ product, gift: true, canManual: true, quantity: 2, priceCents: null,
    freightState: { invalid: true }, needsTerms: true, reason: '送样' }).ok, true)
})

test('成交价 0 元：样品/赠送允许，正常/促销给出可读提示', () => {
  const product = { id: 2 }
  const state = freightInputState({ ruleUnitCents: 0, ruleKnown: true, ruleSource: 'rule', text: '' })
  // 样品可 0 元且不是赠品，仍走正常确认。
  assert.deepEqual(confirmLineGuard({ product, businessType: '样品', canManual: true, quantity: 1,
    priceCents: 0, freightState: state, needsTerms: true, reason: '0 元样品' }),
  { ok: true, error: '', focus: null })
  // 赠送由业务类型决定，价格天然为 0。
  assert.equal(confirmLineGuard({ product, gift: true, canManual: true, quantity: 1,
    priceCents: null, freightState: state, needsTerms: true, reason: '赠品' }).ok, true)
  for (const businessType of ['正常', '促销']) {
    const blocked = confirmLineGuard({ product, businessType, canManual: true, quantity: 1,
      priceCents: 0, freightState: state, needsTerms: true, reason: '手改' })
    assert.equal(blocked.ok, false)
    assert.equal(blocked.focus, 'price')
    assert.match(blocked.error, /成交价需大于 0/)
    assert.match(blocked.error, /样品/)
  }
  // 空价仍要填写；0 元不再暗示自动赠送。
  const blank = confirmLineGuard({ product, businessType: '正常', canManual: true, quantity: 1,
    priceCents: null, freightState: state })
  assert.match(blank.error, /0 元仅样品可提交/)
  assert.doesNotMatch(blank.error, /赠送处理/)
})

test('#25 N2 0 元规则算命中：提示按规则 ¥0.00，手填非 0 仍爆红覆盖', () => {
  const zero = freightInputState({ ruleUnitCents: 0, ruleKnown: true, ruleSource: 'rule', text: '' })
  assert.equal(zero.hasRule, true)
  assert.equal(zero.tone, 'rule')
  assert.equal(zero.hint, '按规则 ¥0.00/单位，留空即按规则计算')
  assert.equal(freightRequestValue(zero), undefined)
  // 手填非 0：0 元规则被覆盖，照样爆红并带手填值。
  const override = freightInputState({ ruleUnitCents: 0, ruleKnown: true, ruleSource: 'rule', text: '0.80' })
  assert.equal(override.conflict, true)
  assert.equal(override.hint, '已命中规则 ¥0.00/单位，手动值将覆盖')
  assert.equal(freightRequestValue(override), 80)
  // 手填 0 与规则一致，不报覆盖。
  const same = freightInputState({ ruleUnitCents: 0, ruleKnown: true, ruleSource: 'rule', text: '0' })
  assert.equal(same.conflict, false)
  assert.equal(same.hint, '与规则一致 ¥0.00/单位')
  // 后端明确说没规则（source none）时，即使单价是 0 也还是「没有规则」。
  const none = freightInputState({ ruleUnitCents: 0, ruleKnown: true, ruleSource: 'none', text: '' })
  assert.equal(none.hasRule, false)
  assert.equal(none.tone, 'none')
  assert.equal(none.hint, '该客户此商品没有运费规则，可手动填写')
})

test('#25 行运费：来源与每单位金额优先取行级字段，旧后端回退合同明细', () => {
  const manual = lineFreightOf({ freight_unit_cents: 60, freight_cents: 120, freight_source: 'manual' })
  assert.deepEqual(manual, { unitCents: 60, totalCents: 120, source: 'manual' })
  assert.equal(freightSourceLabel(manual.source), '手动')
  const rule = lineFreightOf({ freight_unit_cents: 120, freight_cents: 1200, freight_source: 'rule' })
  assert.equal(freightSourceLabel(rule.source), '规则')
  // 旧后端：只有 contract_detail 映射值。
  const legacy = lineFreightOf({ contract_detail: { configured: true, freight_unit_cents: 120, freight_total_cents: 240 } })
  assert.deepEqual(legacy, { unitCents: 120, totalCents: 240, source: 'rule' })
  assert.deepEqual(lineFreightOf(null), { unitCents: null, totalCents: null, source: 'none' })
  assert.equal(freightLineText(manual, 2), '手动运费 ¥0.60/单位 × 2 = ¥1.20（覆盖规则运费）')
  assert.equal(freightLineText(rule, 10), '规则运费 ¥1.20/单位 × 10 = ¥12.00')
  assert.equal(freightLineText(null, 10), '')
})

// ---------- 明细行「业务类型」：选项状态、默认值、历史值与请求口径 ----------

const configured = ['正常', '赠送', '样品', '促销', '客情关系', '补损', '市场活动', '展会样品']
  .map(value => ({ value, label: value }))

test('选项接口：规整、去空、去重、label 缺省用 value', () => {
  assert.deepEqual(normalizeBusinessTypeOptions([
    { value: ' 正常 ', label: ' 正常 ' },
    { value: '正常', label: '重复值' },
    { value: '' },
    { label: '没有 value' },
    '促销',
  ]), [
    { value: '正常', label: '正常' },
    { value: '促销', label: '促销' },
  ])
})

test('选项接口：正常返回、stale 与 degraded 都保留后端标记', () => {
  const normal = businessTypeOptionsState({ options: configured, fetched_at: '2026-12-08T10:00:00+08:00' })
  assert.equal(normal.options.length, 8)
  assert.equal(normal.degraded, false)
  assert.equal(normal.stale, false)
  assert.equal(normal.fetchedAt, '2026-12-08T10:00:00+08:00')

  const stale = businessTypeOptionsState({ options: configured, stale: true, fetched_at: null })
  assert.equal(stale.stale, true)
  assert.equal(stale.fetchedAt, null)

  const degraded = businessTypeOptionsState({ options: FALLBACK_BUSINESS_TYPES, degraded: true })
  assert.equal(degraded.degraded, true)
  assert.deepEqual(degraded.options.map(option => option.value), ['正常', '赠送'])
})

test('选项接口：请求失败或 options 为空时回退 正常/赠送，不挡开单', () => {
  const failure = businessTypeOptionsState(null, { error: '请求失败 (404)' })
  assert.deepEqual(failure.options, FALLBACK_BUSINESS_TYPES)
  assert.equal(failure.degraded, true)
  assert.equal(failure.usingFallback, true)
  assert.equal(failure.error, '请求失败 (404)')

  const empty = businessTypeOptionsState({ options: [] })
  assert.deepEqual(empty.options, FALLBACK_BUSINESS_TYPES)
  assert.equal(empty.degraded, true)
  assert.equal(empty.usingFallback, true)
})

test('默认值：正常行「正常」、搭赠行「赠送」，历史已存值优先', () => {
  assert.equal(effectiveBusinessType({ gift: false }), '正常')
  assert.equal(effectiveBusinessType({ gift: true }), '赠送')
  assert.equal(effectiveBusinessType({ value: '促销' }), '促销')
  assert.equal(effectiveBusinessType({ value: '  ', gift: true }), '赠送')
  // 旧草稿/复制订单没有字段时按正常行恢复，不被静默改成空值。
  assert.equal(restoredBusinessType({}), '正常')
  assert.equal(restoredBusinessType({ business_type: '补损' }), '补损')
})

test('历史值不在当前选项里：保留原值、标为不可选中的旧值并提示', () => {
  const selection = businessTypeSelection({ value: '旧业务类型', options: configured })
  assert.equal(selection.value, '旧业务类型')
  assert.equal(selection.missing, true)
  assert.match(selection.hint, /当前选项里没有「旧业务类型」/)
  const choices = businessTypeChoices(configured, '旧业务类型')
  assert.equal(choices[0].value, '旧业务类型')
  assert.equal(choices[0].historical, true)
  assert.match(choices[0].label, /旧值：旧业务类型（不在当前选项）/)
  assert.equal(choices.length, configured.length + 1)
  // 命中当前选项时不补旧值。
  assert.equal(businessTypeChoices(configured, '促销').length, configured.length)
  assert.equal(businessTypeSelection({ value: '补损', options: configured }).missing, false)
})

test('提示文案：加载中、请求失败、degraded、stale 各有一条可读说明', () => {
  assert.match(businessTypeNotice({ loading: true }).text, /正在读取业务类型选项/)

  const failure = businessTypeNotice({ error: '请求失败 (500)' })
  assert.equal(failure.tone, 'error')
  assert.match(failure.text, /读取失败，已回退为「正常 \/ 赠送」/)
  assert.match(failure.text, /请求失败 \(500\)/)
  assert.equal(failure.retry, true)

  const degraded = businessTypeNotice({ degraded: true })
  assert.equal(degraded.tone, 'degraded')
  assert.match(degraded.text, /暂时只能选择「正常 \/ 赠送」/)
  assert.match(degraded.text, /重试/)
  assert.equal(degraded.retry, true)

  const stale = businessTypeNotice({ stale: true })
  assert.equal(stale.tone, 'stale')
  assert.match(stale.text, /最近一次成功获取的业务类型选项/)
  assert.equal(stale.retry, false)

  assert.equal(businessTypeNotice({}).text, '')
})

test('切换到「促销」后请求体 items[] 带 business_type:促销', () => {
  const input = salesItemInput({ product_id: 7, quantity: 2, unit_id: 9, note: ' 备注 ', points: '3',
    business_type: '促销' })
  assert.equal(input.business_type, '促销')
  assert.equal(input.product_id, 7)
  assert.equal(input.quantity, 2)
  assert.equal(input.unit_id, 9)
  assert.equal(input.note, '备注')
  assert.equal(input.points, 3)
  assert.equal('freight_unit_cents' in input, false)
  // 已选业务类型随 JSON 请求体一起发送（报价与提交共用同一份入参）。
  assert.equal(JSON.parse(JSON.stringify(input)).business_type, '促销')
  // 没有显式选择时正常行按「正常」提交。
  assert.equal(salesItemInput({ product_id: 7, quantity: 1 }).business_type, '正常')
  // 手填运费只在有值时出现。
  assert.equal(salesItemInput({ product_id: 7, quantity: 1, freight_unit_cents: 60 }).freight_unit_cents, 60)
})

test('草稿/复制订单恢复的行值随试算与提交入参带上', () => {
  // 草稿/复制快照里的 business_type 先按已存值恢复，再原样进 items[]。
  const restored = { product_id: 1, quantity: 2, unit_id: 9,
    business_type: restoredBusinessType({ product_id: 1, business_type: '补损' }) }
  assert.equal(salesItemInput(restored).business_type, '补损')
  // 旧草稿没有该字段时按「正常」，不会因为恢复而丢成空字符串。
  const legacy = { product_id: 1, quantity: 2,
    business_type: restoredBusinessType({ product_id: 1 }) }
  assert.equal(salesItemInput(legacy).business_type, '正常')
})

test('草稿恢复与退回重提的行值进入试算/提交 items[]', () => {
  // 与 OrderEditor 相同的生产链：restoredSalesItems（UI 恢复映射）→ orderItemsInput
  // （/api/quote 与 /api/orders 共用的 items[]）。items 赠品行也留在 items 里。
  const draftLine = { product_id: 1, quantity: 10, business_type: '促销', row_key: 'draft-row' }
  const draftGift = { product_id: 9, quantity: 1, gift: true, business_type: '赠送',
    rule_source: 'manual', row_key: 'gift-row' }
  const draftItems = restoredSalesItems([draftLine, draftGift])
  assert.equal(draftItems.length, 2, 'items 赠品行随行恢复')
  assert.equal(draftItems[0].row_key, 'draft-row')
  assert.equal(draftItems[1].row_key, 'gift-row')
  assert.equal(draftItems[1].business_type, '赠送')
  const draftInput = JSON.parse(JSON.stringify(orderItemsInput(draftItems)))
  assert.equal(draftInput[0].business_type, '促销')
  assert.equal(draftInput[1].business_type, '赠送')
  assert.equal(draftInput[1].row_key, 'gift-row')
  // 规则自动搭赠/旧手工搭赠不占 items，分别由规则重算与 manual_terms.gifts 恢复。
  const ruleGift = { product_id: 8, quantity: 1, gift: true, rule_source: 'rule' }
  const manualGift = { product_id: 7, quantity: 1, gift: true, rule_source: 'manual' }
  const legacyManual = { gifts: [{ product_id: 7, quantity: 1 }] }
  const legacyExpanded = restoredSalesItems([draftLine, ruleGift, manualGift], legacyManual)
  assert.deepEqual(legacyExpanded.map(item => item.product_id), [1, 7])
  assert.equal(legacyExpanded[1].row_key, 'legacy-gift-0')
  // 旧快照没有 row_key 的 items 赠品仍要恢复；旧 manual_terms.gifts 对应的行不重复恢复。
  const legacyItemGift = { product_id: 2, quantity: 3, gift: true, rule_source: 'manual',
    business_type: '赠送', unit_id: 7, freight_unit_cents: 125, policy: '0 元搭赠' }
  const savedManualGift = { product_id: 3, quantity: 1, gift: true, rule_source: 'manual',
    business_type: '赠送' }
  const expandedLegacy = restoredSalesItems([legacyItemGift, savedManualGift],
    { gifts: [{ product_id: 3, quantity: 1 }] })
  assert.deepEqual(expandedLegacy.map(item => [item.product_id, item.quantity, item.business_type]),
    [[2, 3, '赠送'], [3, 1, '赠送']])
  assert.equal(expandedLegacy[1].row_key, 'legacy-gift-0')
  assert.equal(expandedLegacy[1].from_legacy_gift, true)
  // 更早的 items 赠品可能没有 rule_source，但 0 元搭赠留档能识别；旧自动搭赠仍不恢复。
  const olderItemGift = { ...legacyItemGift, rule_source: undefined, policy: '0 元搭赠' }
  const unknownAutoGift = { ...legacyItemGift, product_id: 4, quantity: 1,
    rule_source: undefined, policy: '满 10 箱赠 1 箱' }
  assert.deepEqual(restoredSalesItems([olderItemGift, unknownAutoGift])
    .map(item => item.product_id), [2])

  const returnedLine = { product_id: 1, quantity: 10, business_type: '补损' }
  const returnedItems = restoredSalesItems([returnedLine])
  assert.equal(JSON.parse(JSON.stringify(orderItemsInput(returnedItems)))[0].business_type, '补损')

  // 旧草稿/旧快照没有该字段时正常行按「正常」提交，不会被写成空。
  const legacyItems = restoredSalesItems([{ product_id: 1, quantity: 1 }])
  assert.equal(orderItemsInput(legacyItems)[0].business_type, '正常')
})

test('旧 gifts 单向展开：同商品同数量的 items 赠品运费和备注不丢', () => {
  // 复审完整快照：items 赠品 2 箱（手填运费 125、备注）与同商品同数量旧 gift 并存。
  const itemGift = { product_id: 1, quantity: 2, gift: true, row_key: 'item-gift',
    business_type: '赠送', unit_id: 7, freight_unit_cents: 125, freight_cents: 250,
    note: '赠品备注', rule_source: 'manual', policy: '0 元搭赠' }
  // 旧快照里 manual_terms.gifts 同时序列化出的行：没有 row_key、没有运费和备注。
  const serializedGift = { product_id: 1, quantity: 2, gift: true, business_type: '赠送',
    unit_id: 7, rule_source: 'manual', policy: '手工搭赠' }
  const manual = { gifts: [{ product_id: 1, quantity: 2, unit_id: 7, business_type: '赠送' }] }
  const restored = restoredSalesItems([itemGift, serializedGift], manual)
  assert.equal(restored.length, 2)
  const kept = restored.find(item => item.row_key === 'item-gift')
  const expanded = restored.find(item => item.row_key === 'legacy-gift-0')
  assert.equal(kept.freight_unit_cents, 125)
  assert.equal(kept.note, '赠品备注')
  assert.equal(expanded.from_legacy_gift, true)
  assert.equal(expanded.legacy_gift, true)
  assert.equal(expanded.policy, '手工搭赠')
  assert.equal(expanded.freight_unit_cents, null)
  assert.equal(expanded.note, '')
  const submitted = salesItemInput(expanded)
  assert.equal(submitted.business_type, '赠送')
  assert.equal(submitted.legacy_gift, true)
  assert.equal(submitted.policy, '手工搭赠')
  // 新快照带 line_origin：items 行保留，序列化旧 gifts 行被展开替代。
  const withOrigin = restoredSalesItems([
    { ...itemGift, line_origin: 'items' },
    { ...serializedGift, line_origin: 'manual_gift' },
  ], manual)
  assert.deepEqual(withOrigin.map(item => item.row_key), ['item-gift', 'legacy-gift-0'])
  assert.equal(withOrigin[0].freight_unit_cents, 125)
  assert.equal(withOrigin[0].note, '赠品备注')
})

test('复制订单/退回重提恢复：items 赠品留 items，旧 manual_terms.gifts 独立恢复', () => {
  const snapshot = {
    lines: [
      { product_id: 1, name: '同商品赠送', quantity: 1, unit: '件', unit_id: 368, gift: true,
        business_type: '赠送', price_cents: 0, note: '新赠送行', rule_source: 'manual',
        row_key: 'gift-item' },
      { product_id: 1, name: '正常商品', quantity: 2, unit: '件', unit_id: 368, gift: false,
        business_type: '正常', price_cents: 8000, row_key: 'sale-item' },
      { product_id: 3, name: '旧手工赠品', quantity: 3, unit: '箱', gift: true,
        business_type: '赠送', price_cents: 0, rule_source: 'manual' },
    ],
    manual_terms: {
      reason: '旧手工赠品保留',
      prices: [{ product_id: 1, price_cents: 8000 }],
      gifts: [{ product_id: 3, quantity: 3, source_product_id: null, business_type: '赠送' }],
    },
  }
  // items 赠品保留原行；旧 gifts 单向展开成另一条 items 行，二者不合并。
  const restored = restoredSalesItems(snapshot.lines, snapshot.manual_terms)
  assert.deepEqual(restored.map(item => [item.product_id, item.quantity, item.business_type]),
    [[1, 1, '赠送'], [1, 2, '正常'], [3, 3, '赠送']])
  assert.equal(restored[0].note, '新赠送行')
  assert.equal(restored[2].row_key, 'legacy-gift-0')
  assert.equal(restored[2].from_legacy_gift, true)
})

test('复制/退回重提保留同商品多条正常与促销行', () => {
  const lines = [
    { product_id: 7, name: '同商品正常', quantity: 2, unit: '件', unit_id: 368, gift: false,
      business_type: '正常', price_cents: 8000, row_key: 'sale-normal' },
    { product_id: 7, name: '同商品促销', quantity: 1, unit: '件', unit_id: 368, gift: false,
      business_type: '促销', price_cents: 6000, row_key: 'sale-promotion' },
  ]
  const restored = restoredSalesItems(lines)
  assert.deepEqual(restored.map(item => [item.product_id, item.business_type, item.row_key]),
    [[7, '正常', 'sale-normal'], [7, '促销', 'sale-promotion']])
})

test('搭赠行展示：手工值优先，其次试算/合同明细，最后默认赠送', () => {
  assert.equal(giftBusinessTypeOf({ business_type: '促销' }, { contract_detail: { business_type: '赠送' } }), '促销')
  assert.equal(giftBusinessTypeOf({}, { business_type: '样品' }), '样品')
  assert.equal(giftBusinessTypeOf({}, { contract_detail: { business_type: '赠送' } }), '赠送')
  assert.equal(giftBusinessTypeOf({}, null), '赠送')
})

test('只读快照：已存值优先，旧数据按搭赠/正常给默认', () => {
  assert.equal(snapshotLineBusinessType({ business_type: '市场活动' }), '市场活动')
  assert.equal(snapshotLineBusinessType({ gift: true }), '赠送')
  assert.equal(snapshotLineBusinessType({ gift: false }), '正常')
  assert.equal(snapshotLineBusinessType({}), '正常')
})

test('赠品来源：手工赠送与规则搭赠按 rule_source 区分', () => {
  assert.equal(isManualGift({ gift: true, rule_source: 'manual' }), true)
  assert.equal(isManualGift({ gift: true, rule_source: 'rule:1' }), false)
  assert.equal(isManualGift({ gift: true }), false, '旧快照无来源时仍按规则搭赠展示')
  assert.equal(isManualGift({ gift: false, rule_source: 'manual' }), false)
  assert.equal(giftOriginLabel({ gift: true, rule_source: 'manual' }), '手工赠送')
  assert.equal(giftOriginLabel({ gift: true, rule_source: 'rule:1' }), '搭赠')
})

// ---------- item 46：拆分赠品行 —— 恢复映射与展示 ----------

test('#46 拆分赠品行展示：按行 business_type 显示，缺省回退赠送', () => {
  // giftBusinessTypeOf(null, line) 是拆分行主表的取值链：行值优先，其次合同明细，最后「赠送」。
  assert.equal(giftBusinessTypeOf(null, { business_type: '促销', contract_detail: { business_type: '赠送' } }), '促销')
  assert.equal(giftBusinessTypeOf(null, { row_key: 'gift-5-row-0-s0', contract_detail: { business_type: '赠送' } }), '赠送')
  assert.equal(giftBusinessTypeOf(null, { business_type: '  市场活动  ' }), '市场活动')
  assert.equal(giftBusinessTypeOf(null, { contract_detail: { business_type: '样品' } }), '样品')
  // 旧快照拆分行没有 business_type 时不能崩，仍回退「赠送」。
  assert.equal(giftBusinessTypeOf(null, { row_key: 'gift-5-row-0-s1' }), '赠送')
  assert.equal(giftBusinessTypeOf(null, null), '赠送')
})

test('#46 复制/退回重提恢复：自动赠品（rule_gift，含拆分段的 -s 行键）不塞回 items', () => {
  const snapshotLines = [
    { product_id: 1, quantity: 10, gift: false, business_type: '正常', price_cents: 8000,
      row_key: 'row-0' },
    // 拆分档生成的两行自动赠品：line_origin=rule_gift、行键带 -s 段号。
    { product_id: 3, quantity: 1, gift: true, line_origin: 'rule_gift', business_type: '赠送',
      price_cents: 0, rule_source: 'customer_product', policy: '买十送二拆分',
      row_key: 'gift-5-row-0-s0' },
    { product_id: 3, quantity: 1, gift: true, line_origin: 'rule_gift', business_type: '促销',
      price_cents: 0, rule_source: 'customer_product', policy: '买十送二拆分',
      row_key: 'gift-5-row-0-s1' },
    // 未拆分旧档的自动赠品行键无 -s：同样不进 items。
    { product_id: 4, quantity: 2, gift: true, line_origin: 'rule_gift', price_cents: 0,
      rule_source: 'product_default', row_key: 'gift-6-row-0' },
  ]
  const restored = restoredSalesItems(snapshotLines)
  // 只有正常销售行恢复；三行自动赠品全部留给规则重算，绝不进手工 items。
  assert.deepEqual(restored.map(item => [item.product_id, item.quantity, item.row_key]), [[1, 10, 'row-0']])
  assert.ok(restored.every(item => !item.row_key.startsWith('gift-')), '自动赠品行不得进入 items')
  // 手工赠送行（manual/items 来源）仍随行恢复，不受影响。
  const withManual = restoredSalesItems([...snapshotLines, { product_id: 9, quantity: 1, gift: true,
    line_origin: 'items', business_type: '赠送', row_key: 'gift-9' }])
  assert.deepEqual(withManual.map(item => item.row_key), ['row-0', 'gift-9'])
})

test('#46 复制/退回重提提交口径：items 全部走 salesItemInput，不携带 rule_gift 行', () => {
  const lines = [
    { product_id: 1, quantity: 2, gift: false, business_type: '促销', row_key: 'sale-1' },
    { product_id: 3, quantity: 1, gift: true, line_origin: 'rule_gift', business_type: '促销',
      row_key: 'gift-5-row-0-s1' },
  ]
  const restored = restoredSalesItems(lines)
  const input = JSON.parse(JSON.stringify(orderItemsInput(restored)))
  assert.deepEqual(input.map(item => item.row_key), ['sale-1'])
  assert.equal(input[0].business_type, '促销')
})

test('订单/试算摘要：手工赠送与搭赠分开计数', () => {
  const lines = [
    { gift: false },
    { gift: true, rule_source: 'manual' },
    { gift: true, rule_source: 'manual' },
    { gift: true, rule_source: 'rule:1' },
  ]
  assert.deepEqual(giftLineCounts(lines), { manual: 2, rule: 1, total: 3 })
  assert.deepEqual(giftLineCounts([{ gift: true, rule_source: 'manual' }]),
    { manual: 1, rule: 0, total: 1 })
  assert.deepEqual(giftLineCounts([{ gift: true, rule_source: 'rule:1' }]),
    { manual: 0, rule: 1, total: 1 })
  assert.deepEqual(giftLineCounts([]), { manual: 0, rule: 0, total: 0 })
})


test('物流公司：接口响应规整、去重与降级状态', () => {
  assert.deepEqual(normalizeLogisticsCompanies(['顺丰速运', { value: ' 京东物流 ', label: '京东' },
    { value: '' }, '顺丰速运']), [
    { value: '顺丰速运', label: '顺丰速运' },
    { value: '京东物流', label: '京东' },
  ])
  // 正常响应保留 fetched_at / stale。
  const live = logisticsCompaniesState({
    options: [{ value: '顺丰速运', label: '顺丰速运' }],
    fetched_at: '2026-12-09T21:00:00+08:00', stale: true,
  })
  assert.deepEqual(live.options.map(option => option.value), ['顺丰速运'])
  assert.equal(live.stale, true)
  assert.equal(live.degraded, false)
  assert.equal(live.fetchedAt, '2026-12-09T21:00:00+08:00')
  // 空列表或请求失败都按降级处理：没有兜底选项，页面只提示可先不选。
  for (const state of [logisticsCompaniesState(null, { error: 'Bridge 未部署该接口' }),
    logisticsCompaniesState({ options: [] }), logisticsCompaniesState({ degraded: true })]) {
    assert.equal(state.degraded, true)
    assert.deepEqual(state.options, [])
  }
})

test('物流公司：历史值补旧值选项、必选与失效值阻断', () => {
  const options = [{ value: '顺丰速运', label: '顺丰速运' }, { value: '京东物流', label: '京东物流' }]
  // 已存值不在档案内：下拉里仍能看到原值，但标记为旧值。
  assert.deepEqual(logisticsChoices(options, '旧物流'), [
    { value: '旧物流', label: '旧值：旧物流（不在当前档案）', historical: true },
    { value: '顺丰速运', label: '顺丰速运' },
    { value: '京东物流', label: '京东物流' },
  ])
  assert.equal(logisticsChoices(options, '顺丰速运').length, 2)
  // P2-5：档案还没加载或处于降级时只保留原值展示，不标「不在当前档案」。
  assert.deepEqual(logisticsChoices([], '顺丰速运', { loading: true }), [
    { value: '顺丰速运', label: '顺丰速运', historical: false },
  ])
  assert.deepEqual(logisticsChoices([], '顺丰速运', { degraded: true }), [
    { value: '顺丰速运', label: '顺丰速运', historical: false },
  ])

  // 列表可用：送货必须选；选中档案内公司即合法。
  assert.deepEqual(logisticsSelection({ options, value: '' }),
    { value: '', required: true, missing: true, invalid: false, hint: '请选择物流公司' })
  assert.equal(logisticsSelection({ options, value: '顺丰速运' }).missing, false)
  // 选了但不在当前档案：提交前要求重选，文案与后端 400 一致。
  const invalid = logisticsSelection({ options, value: '旧物流' })
  assert.equal(invalid.invalid, true)
  assert.equal(invalid.missing, false)
  assert.equal(invalid.hint, '物流公司「旧物流」不在智邦当前档案内，请重新选择')
  // P2-1：首屏读取档案期间也必选，并提示正在读取；降级/空列表不阻断。
  assert.deepEqual(logisticsSelection({ options: [], value: '', loading: true }),
    { value: '', required: true, missing: true, invalid: false, hint: '正在读取物流公司档案，请稍候' })
  assert.equal(logisticsSelection({ options, value: '', loading: true }).required, true)
  assert.equal(logisticsSelection({ options: [], value: '', degraded: true }).required, false)
  // P2-5：降级/未加载时不把已选值判为失效。
  assert.equal(logisticsSelection({ options: [], value: '手填物流', degraded: true }).invalid, false)
  assert.equal(logisticsSelection({ options: [], value: '手填物流', loading: true }).invalid, false)
  // P2-4：超长值不再被静默截断，直接标 invalid 并提示。
  const tooLong = logisticsSelection({ options, value: '物'.repeat(51) })
  assert.equal(tooLong.invalid, true)
  assert.equal(tooLong.hint, '物流公司名称不可超过 50 字，请重新选择')
})

test('物流公司：提示按加载/失败/降级/最近成功值分级', () => {
  assert.deepEqual(logisticsNotice({ loading: true }),
    { tone: 'loading', text: '正在读取智邦物流公司档案…', retry: false })
  const failed = logisticsNotice({ error: 'Bridge 未部署该接口' })
  assert.equal(failed.tone, 'error')
  assert.equal(failed.retry, true)
  assert.ok(failed.text.includes('可先不选继续开单'))
  const degraded = logisticsNotice({ degraded: true })
  assert.equal(degraded.tone, 'degraded')
  assert.equal(degraded.retry, true)
  // P2-2：stale 也可重试（配合后端强制刷新限频）。
  assert.deepEqual(logisticsNotice({ stale: true }),
    { tone: 'stale', text: '使用的是最近一次成功获取的物流公司档案，可点重试刷新。', retry: true })
  assert.equal(logisticsNotice({}).text, '')
})

test('物流公司：自提不提交，送货提交去空白后的名称', () => {
  assert.equal(logisticsCompanyInput(false, '顺丰速运'), undefined)
  assert.equal(logisticsCompanyInput(true, '  '), undefined)
  assert.equal(logisticsCompanyInput(true, ' 顺丰速运 '), '顺丰速运')
  // P2-4：不截断，超长值交给 selection 标 invalid（后端也会 400）。
  assert.equal(logisticsCompanyInput(true, '物'.repeat(60)), '物'.repeat(60))
})
