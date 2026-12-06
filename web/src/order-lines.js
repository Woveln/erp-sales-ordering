// 开单明细的行级提示与价格展示口径。抽成纯函数便于 node --test 直接断言：
// main.jsx 依赖 DOM 与请求，不方便单独渲染，而这些判断正是回归重点。
//
// 后端契约：试算/提交失败可带 `line_errors: [{ index, product_id, code, message }]`。
// 该字段是可选增强，缺失时前端回退到顶层 `error` 字符串，两种响应都要能跑。

/**
 * 把行级错误匹配到明细行。
 * 优先用 `index`（提交的 items 顺序）定位，并核对 product_id；
 * 对不上再按 product_id 查找；都定位不到才算整单错误。
 */
export function collectLineErrors(lineErrors, items) {
  const byProduct = new Map()
  const unplaced = []
  const errors = Array.isArray(lineErrors) ? lineErrors : []
  for (const raw of errors) {
    const message = typeof raw?.message === 'string' ? raw.message.trim() : ''
    if (!message) continue
    const productId = Number(raw?.product_id)
    const index = Number(raw?.index)
    const indexed = Number.isInteger(index) && index >= 0 && index < items.length ? items[index] : null
    const item = indexed && Number(indexed.product_id) === productId
      ? indexed
      : items.find(entry => Number(entry.product_id) === productId)
    if (!item) {
      unplaced.push({ code: raw?.code ?? null, message })
      continue
    }
    const id = Number(item.product_id)
    if (!byProduct.has(id)) byProduct.set(id, { code: raw?.code ?? null, message })
  }
  return { byProduct, unplaced }
}

/**
 * 行级错误全部归位后，结算区还要不要显示顶层 `error`。
 * 后端会把首个行级 message 同时放在顶层（旧前端兼容），这种重复不再显示；
 * 只有与所有行级提示都不同原因的顶层文案才当作订单级原因保留。
 */
export function topLevelErrorText(message, lineErrors, items = null) {
  const summary = typeof message === 'string' ? message.trim() : ''
  const entries = Array.isArray(lineErrors) ? lineErrors : []
  // 与任一行级提示相同原因的顶层文案不再重复；items 传入时只排除「已落到行」的提示。
  // items 必须是数组：早期误把数量传进来会抛 TypeError，整块结算区提示一起消失。
  const shown = Array.isArray(items) ? collectLineErrors(entries, items).byProduct : entries
  const lineMessages = [...shown.values()].map(entry => entry.message)
  return summary && !lineMessages.includes(summary) ? summary : ''
}

/**
 * 试算/提交失败时结算区要显示的原因。
 * 没有行级错误（例如整单优惠超过订单金额）时必须显示后端顶层文案，不能因为
 * `line_errors` 缺失就整块留白。此前这里引用了一个不存在的变量，试算失败会直接抛
 * ReferenceError，结算区连原因都没有。
 */
export function quoteErrorText(err) {
  const errors = Array.isArray(err?.lineErrors) ? err.lineErrors : []
  const message = typeof err?.message === 'string' ? err.message : ''
  return topLevelErrorText(message, errors)
}

/**
 * 成交价只认本次试算结果。试算失败或仍在进行时一律显示占位，
 * 绝不回退 item.product.price_cents（那是商品默认单位价，会显示错价）。
 */
export function linePriceState({ quoteReady, quoteStatus, quoteLine }) {
  if (quoteReady) {
    return { pending: false, cents: typeof quoteLine?.price_cents === 'number' ? quoteLine.price_cents : null }
  }
  if (quoteStatus === 'waiting' || quoteStatus === 'loading') return { pending: true, cents: null }
  return { pending: false, cents: null }
}

/**
 * 价格来源不再用徽标，只靠颜色区分；原因文案收进 title 悬浮提示。
 * 命中客户专属价返回方案名与有效期，档案价返回回退原因。
 */
export function priceSourceHint(quoteLine) {
  if (!quoteLine) return ''
  if (quoteLine.price_source === 'scheme') {
    return ['客户专属价', quoteLine.scheme_title,
      quoteLine.effect_from && quoteLine.effect_to
        ? '有效期 ' + quoteLine.effect_from + ' ~ ' + quoteLine.effect_to : null]
      .filter(Boolean).join(' · ')
  }
  if (quoteLine.price_source === 'catalog') {
    return ['档案价', quoteLine.price_note].filter(Boolean).join(' · ')
  }
  return quoteLine.price_note ?? ''
}

export function priceSourceClass(quoteLine) {
  if (quoteLine?.price_source === 'scheme') return 'price-scheme'
  if (quoteLine?.price_source === 'catalog') return 'price-catalog'
  return ''
}

/**
 * 合同明细预览（Issue #14 后端契约）：`Line.contract_detail`。
 * 该字段缺失、`configured === false`、或单个键为 null，都表示「这一列没有映射」，
 * 界面必须显示「未配置」——合同里 0 与「没填」是两回事，不能把缺省渲染成 0.00。
 */
export const CONTRACT_DETAIL_FIELDS = [
  ['business_type', '业务类型'],
  ['gift_flag', '赠送标记'],
  ['rebate_unit_cents', '单件返利'],
  ['rebate_total_cents', '合计返利'],
  ['freight_unit_cents', '单件运费'],
  ['freight_total_cents', '合计运费'],
  ['freight_pay_mode', '运费支付方式'],
  ['logistics_company', '物流公司'],
]

/** 与 main.jsx 的 yuan() 同一口径，供纯函数与弹窗复用。 */
export function moneyText(cents) {
  return '¥' + (cents / 100).toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}

export function contractDetailOf(line) {
  const detail = line?.contract_detail
  return detail && typeof detail === 'object' ? detail : null
}

export function contractDetailValue(detail, key) {
  if (!detail || detail.configured === false) return '未配置'
  const value = detail[key]
  if (value == null) return '未配置'
  if (typeof value === 'number') return Number.isFinite(value) ? moneyText(value) : '未配置'
  const text = String(value).trim()
  return text || '未配置'
}

/** 展开区与弹窗共用的一行字段表；搭赠行返利按「不计返利」表达。 */
export function contractDetailFields(detail, { gift = false } = {}) {
  return CONTRACT_DETAIL_FIELDS.map(([key, label]) => {
    const value = gift && (key === 'rebate_unit_cents' || key === 'rebate_total_cents')
      ? '不计返利'
      : contractDetailValue(detail, key)
    return { key, label, value, missing: value === '未配置' }
  })
}

/** 主表窄列：这一行将写入合同的合计返利与合计运费；未配置时为 null，界面显示「—」。 */
export function lineContractTotals(detail) {
  const configured = !!detail && detail.configured !== false
  return {
    rebateCents: configured && typeof detail.rebate_total_cents === 'number' ? detail.rebate_total_cents : null,
    freightCents: configured && typeof detail.freight_total_cents === 'number' ? detail.freight_total_cents : null,
  }
}

/**
 * 手改单价的判定基准（PR #15 阻断 2）：基准价必须是「这一行的试算默认价」——
 * 命中客户专属价方案时就是方案价，未命中才是所选单位的档案价。
 * 早先拿档案价当基准，客户有方案价时把价格改回档案价会被判成「没改」，
 * 手工调价被静默丢掉，用户看到的成交价与填入的价不一致。
 * 基准价还没回来（首次试算未完成）时保守按手改处理，宁可多发一次调价，也不吞掉用户输入。
 */
export function manualPriceDecision({ canManual = false, touched = false, priceCents = null, baselineCents = null } = {}) {
  const baselineKnown = baselineCents != null
  if (!canManual || !touched || priceCents == null) return { changed: false, cents: null, baselineKnown }
  if (!baselineKnown) return { changed: true, cents: priceCents, baselineKnown: false }
  const changed = priceCents !== baselineCents
  return { changed, cents: changed ? priceCents : null, baselineKnown: true }
}

/**
 * 搭赠行的单位口径（PR #15 阻断 3）：手工搭赠契约里没有 `unit_id`，
 * 赠品一律按商品默认单位计价、计运费。弹窗据此把单位锁成默认单位并写明原因，
 * 不能让用户选了「箱」却在合同与运费上按默认单位静默成交。
 */
export function giftUnitOf(product) {
  const units = product?.units ?? []
  const defaultId = product?.unit_id ?? units[0]?.unit_id ?? ''
  const found = units.find(unit => Number(unit.unit_id) === Number(defaultId))
  return {
    unitId: defaultId === '' ? '' : defaultId,
    unitName: found?.name ?? product?.unit ?? '',
    priceCents: found?.price_cents ?? product?.price_cents ?? null,
  }
}

/** 搭赠时单位下拉的说明文案；与 giftUnitOf 同一口径，供界面与冒烟共用。 */
export function giftUnitHint(product) {
  const unit = giftUnitOf(product)
  return unit.unitName
    ? '搭赠按商品默认单位「' + unit.unitName + '」计价与计运费，不能改选单位'
    : '搭赠按商品默认单位计价与计运费，不能改选单位'
}

/** 商品在指定销售单位下的档案价（分）。没有单位字典时退回商品默认单位档案价。 */
export function unitPriceOf(product, unitId) {
  const units = product?.units ?? []
  // 商品没有单位字典（或未选单位）时只能按默认单位档案价取值，不能当成「换了单位」判空。
  if (unitId == null || unitId === '' || Number(unitId) === 0) return product?.price_cents ?? null
  const found = units.find(unit => Number(unit.unit_id) === Number(unitId))
  if (found) return found.price_cents ?? null
  const isDefault = Number(product?.unit_id) === Number(unitId) || !units.length
  return isDefault ? (product?.price_cents ?? null) : null
}

/**
 * 弹窗要不要发起这次试算（PR #15 B4）：只有「用户手改过单价、且改成了非法值」才停下等输入；
 * 没碰过单价时价格框是空的也要继续报价，否则拿不到默认价，
 * 从搭赠切回正常销售后就再也恢复不出成交价。
 */
export function shouldRequestQuote({ gift = false, touched = false, priceCents = null } = {}) {
  if (gift) return true
  if (touched) return priceCents != null
  return true
}

/**
 * 赠送标记切换后的价格状态（PR #15 B4）：切到搭赠按商品默认单位、单价清空；
 * 切回正常销售要恢复用户原先选的单位、单价回到该单位档案价，并清空手改判定与试算基准，
 * 让接下来那次正常试算重新按方案价/档案价报价。预览与错误由调用方一并重置。
 */
export function giftSwitchPlan({ next = false, product = null, unitId = '', unitBeforeGift = '' } = {}) {
  const base = giftUnitOf(product)
  if (next) {
    const giftUnitId = base.unitId === '' ? '' : String(base.unitId)
    return { unitId: giftUnitId, priceText: '', touched: false, baselineCents: null }
  }
  const restored = unitBeforeGift === '' || unitBeforeGift == null ? base.unitId : unitBeforeGift
  const restoredId = restored === '' || restored == null ? '' : String(restored)
  const cents = unitPriceOf(product, restoredId)
  return {
    unitId: restoredId,
    priceText: cents == null ? '' : (cents / 100).toFixed(2),
    touched: false,
    baselineCents: null,
  }
}

/**
 * 手工调整摘要（Issue #17）：面板撤掉后，结算区只留一行「影响行数」。
 * 手改价与手工搭赠都只来自添加商品弹窗，空字符串价格视为没填。
 */
export function manualTermsSummary(manual = null) {
  const prices = Object.entries(manual?.prices ?? {}).filter(([, value]) => String(value ?? '').trim() !== '')
  const gifts = Array.isArray(manual?.gifts) ? manual.gifts : []
  const parts = []
  if (prices.length) parts.push('手改价 ' + prices.length + ' 行')
  if (gifts.length) parts.push('搭赠 ' + gifts.length + ' 行')
  return { priceLines: prices.length, giftLines: gifts.length, total: prices.length + gifts.length, text: parts.join(' · ') }
}

/**
 * 手工赠品判定（#21 回归 + PR #22 B1）：撤掉「手工调价与搭赠」面板后，单据里只剩
 * 表单自己的 `manual_terms.gifts` 知道哪些搭赠是人工加的；规则算出来的自动搭赠只出现在
 * 试算返回的 `lines` 里，从不写进 `manual_terms.gifts`。因此用商品 ID 集合对位，
 * 再叠加行上的 rule_source === 'manual'：同一商品既有自动行又有手工行时只认手工那条。
 */
export function manualGiftIds(manual = null) {
  const gifts = Array.isArray(manual?.gifts) ? manual.gifts : []
  return new Set(gifts.map(gift => gift?.product_id).filter(id => id != null))
}

export function canRemoveGiftLine(line, manualGiftIds = null) {
  if (!line?.gift) return false
  // 同一商品可能同时有规则自动搭赠和手工搭赠两条，光看商品 ID 会两条都命中。
  // 试算返回的赠品行里，手工搭赠带 rule_source === 'manual'，规则自动搭赠没有这个值，
  // 所以入口必须同时满足「行本身是手工来源」和「商品在 manual_terms.gifts 里」。
  if (line.rule_source !== 'manual') return false
  if (!(manualGiftIds instanceof Set)) return false
  return manualGiftIds.has(line.product_id)
}

/**
 * 添加商品弹窗的检索排除集（用户要求「买了 A 还想再送几件 A」）：
 * - 正常销售模式：排除已有销售行的商品，避免同一商品出现两条销售行；
 * - 搭赠模式：只排除已登记的手工搭赠，已购商品照样能搜到、能选，重复加同一赠品时由
 *   addLineFromDialog 替换那一条。
 */
export function catalogExcludeFor({ gift = false, itemIds = [], giftIds = [] } = {}) {
  const ids = gift ? giftIds : itemIds
  return (Array.isArray(ids) ? ids : []).map(id => String(id))
}

/**
 * 正常销售模式下重复添加已在明细里的商品：不静默合并，直接告诉用户改原行数量或改用搭赠。
 */
export const DUPLICATE_SALE_LINE_MESSAGE = '该商品已有销售行，请直接修改原行数量；如果想再送几件，请把「赠送标记」改为「是（搭赠）」再添加。'

export function duplicateSaleLineMessage(productId, itemIds = []) {
  const id = Number(productId)
  const hit = (Array.isArray(itemIds) ? itemIds : []).some(itemId => Number(itemId) === id)
  return hit ? DUPLICATE_SALE_LINE_MESSAGE : ''
}

/**
 * 撤掉一条手工赠品：只从 `manual_terms.gifts` 删除，试算由父组件的 change() 触发重算。
 * 手改价与赠品都清空时把审批原因一起复位，摘要整块消失，不留没有作用的原因。
 */
export function removeManualGift(manual = null, productId = null) {
  const gifts = (Array.isArray(manual?.gifts) ? manual.gifts : [])
    .filter(gift => gift?.product_id !== productId)
  const prices = manual?.prices ?? {}
  const hasPrice = Object.values(prices).some(value => String(value ?? '').trim() !== '')
  const reason = hasPrice || gifts.length ? (manual?.reason ?? '') : ''
  return { ...manual, prices, gifts, reason }
}
