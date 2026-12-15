// 开单明细的行级提示与价格展示口径。抽成纯函数便于 node --test 直接断言：
// main.jsx 依赖 DOM 与请求，不方便单独渲染，而这些判断正是回归重点。
//
// 后端契约：试算/提交失败可带 `line_errors: [{ index, product_id, code, message }]`。
// 该字段是可选增强，缺失时前端回退到顶层 `error` 字符串，两种响应都要能跑。

/** 明细行的稳定身份：新行带 row_key，旧行沿用主表相同的 row-序号 回退。 */
export function lineRowKey(item, index) {
  const key = item?.row_key
  return key == null || String(key).trim() === '' ? 'row-' + index : String(key)
}

/**
 * 把行级错误匹配到明细行。
 * 优先用 `index`（提交的 items 顺序）定位并核对 product_id，再按该行的 row_key
 * 落到唯一一行；同一商品多行时不能按 product_id 汇总，否则一条错行会连带另一条。
 * 只有旧响应无法按 index 定位时才回退 product_id 的第一条。
 */
export function collectLineErrors(lineErrors, items) {
  const byRow = new Map()
  const unplaced = []
  const errors = Array.isArray(lineErrors) ? lineErrors : []
  for (const raw of errors) {
    const message = typeof raw?.message === 'string' ? raw.message.trim() : ''
    if (!message) continue
    const productId = Number(raw?.product_id)
    const index = Number(raw?.index)
    const hasIndex = raw?.index != null && raw.index !== '' && Number.isInteger(index)
    let item = null
    let rowIndex = -1
    if (hasIndex) {
      // 只要响应带了整数 index，就按服务端行位置处理：越界或 product_id
      // 不一致都说明响应与当前明细已错位，不能拿 product_id 猜到另一条行。
      if (index >= 0 && index < items.length && Number(items[index].product_id) === productId) {
        item = items[index]
        rowIndex = index
      }
    } else {
      // 只有旧响应没有 index 时才按 product_id 回退，且只取第一条同商品行。
      rowIndex = items.findIndex(entry => Number(entry.product_id) === productId)
      if (rowIndex >= 0) item = items[rowIndex]
    }
    if (!item) {
      unplaced.push({ code: raw?.code ?? null, message })
      continue
    }
    const key = lineRowKey(item, rowIndex)
    if (!byRow.has(key)) byRow.set(key, { code: raw?.code ?? null, message })
  }
  return { byRow, unplaced }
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
  const shown = Array.isArray(items) ? collectLineErrors(entries, items).byRow : entries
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
 * 成交单价单元格的文案（Issue #16 方案 B 逐行降级）。
 * - 行级错误：这一行没有参与计价，给可读的「待修复」而不是裸「—」；
 * - 试算成功：合法行显示本次试算价，不因为别的行失败变「—」；
 * - 整单失败：显示「待试算」，配合「重新试算」按钮；
 * - 试算中：显示「计算中…」。
 */
export function linePriceText({ quoteReady = false, quoteStatus = null, quoteLine = null, lineError = null } = {}) {
  if (lineError) return '待修复'
  if (quoteReady) {
    const cents = typeof quoteLine?.price_cents === 'number' ? quoteLine.price_cents : null
    return cents == null ? '待修复' : moneyText(cents)
  }
  if (quoteStatus === 'error') return '待试算'
  if (quoteStatus === 'waiting' || quoteStatus === 'loading') return '计算中…'
  return '—'
}

/**
 * 赠品来源展示口径：快照/试算行的 `rule_source == "manual"` 是手工赠送，
 * 其余赠品行来自搭赠规则（含旧快照没有来源字段的自动赠品）。
 */
export function isManualGift(line = null) {
  return !!line?.gift && line?.rule_source === 'manual'
}

export function giftOriginLabel(line = null) {
  return isManualGift(line) ? '手工赠送' : '搭赠'
}

/** 订单/试算摘要：手工赠送与规则搭赠分别按行计数，只有一类时另一类为 0。 */
export function giftLineCounts(lines = []) {
  let manual = 0
  let rule = 0
  for (const line of Array.isArray(lines) ? lines : []) {
    if (!line?.gift) continue
    if (isManualGift(line)) manual += 1
    else rule += 1
  }
  return { manual, rule, total: manual + rule }
}

/**
 * 影响自动搭赠资格的输入上下文：客户、销售商品、数量与销售单位。
 * 整单优惠、地址、备注等不改变赠品资格，因此不进入上下文——只改这些时
 * 仍沿用上次成功试算的搭赠状态（#16 复审二）。
 */
export function giftContextKey({ customerId = null, items = [] } = {}) {
  const customer = customerId == null || customerId === '' ? '' : String(customerId)
  const lines = (Array.isArray(items) ? items : []).map(item => [
    Number(item?.product_id) || 0,
    Number(item?.quantity) || 0,
    item?.unit_id ?? '',
  ].join(':'))
  return customer + '|' + lines.join(',')
}

/**
 * 把记忆的搭赠行数解析成三态：null = 当前上下文未知（不能沿用旧记忆），
 * 0 = 当前上下文已知没有自动赠品，正数 = 当前上下文已知有自动赠品。
 * 记忆值只有在上下文一致时才有效（#16 复审二）。
 */
export function rememberedGiftCount({ lastGiftCount = null, lastGiftContext = null,
  currentGiftContext = null } = {}) {
  if (lastGiftContext == null || currentGiftContext == null) return null
  if (lastGiftContext !== currentGiftContext) return null
  return Number.isFinite(lastGiftCount) && lastGiftCount >= 0 ? lastGiftCount : null
}

/**
 * 搭赠区占位：试算没完成时不能整块消失（Issue #16 的原始现象）。
 * - 逐行降级且所有销售行都未计价：算不出搭赠，给一行说明；
 * - 整单失败：按三态 `lastGiftCount` 判断——null（未知）和正数给占位，
 *   0（已知当前上下文没有自动赠品）不占位；
 * - 还在试算（waiting/loading）时不占位，避免闪一下。
 * `lastGiftCount` 必须来自 `rememberedGiftCount`，不能直接用上一次成功试算的数字。
 */
export function giftPlaceholderText({ quoteReady = false, quoteStatus = null, giftLines = [],
  items = [], lineErrorsByRow = null, lastGiftCount = null } = {}) {
  if (Array.isArray(giftLines) && giftLines.length) return ''
  const failed = lineErrorsByRow instanceof Map ? lineErrorsByRow : new Map()
  if (quoteReady) {
    const allFailed = items.length > 0 && items.every((item, index) => failed.has(lineRowKey(item, index)))
    return allFailed ? '试算未完成，搭赠明细暂不显示。' : ''
  }
  if (quoteStatus !== 'error') return ''
  const remembered = Number.isFinite(lastGiftCount) ? lastGiftCount : null
  if (remembered != null) {
    return remembered > 0 ? '试算未完成，搭赠明细暂不显示。' : ''
  }
  return items.length > 0 ? '试算未完成，搭赠明细暂不显示。' : ''
}

/**
 * 提交按钮的禁用原因（Issue #16）：有未计价行时按钮保持禁用并说明原因，
 * 不能只把按钮变灰。空字符串表示可以提交。
 */
export function submitBlockReason({ quoteReady = false, quoteStatus = null, unpricedCount = 0,
  unplacedCount = 0, invoiceReady = true, busy = false, needsAddress = false,
  needsLogistics = false, logisticsReason = '',
  loadingProfile = false, lockedManual = false } = {}) {
  if (busy) return '正在处理，请稍候'
  if (unpricedCount > 0) return '商品明细中有 ' + unpricedCount + ' 行未计价，请先修复后再提交'
  if (unplacedCount > 0) return '有需要处理的明细提示，请先修复后再提交'
  if (!quoteReady) {
    return quoteStatus === 'error' ? '试算未完成，请先重新试算' : '正在更新订单试算，请稍候'
  }
  if (!invoiceReady) return '请选择本单票据类型及税率'
  if (loadingProfile) return '正在读取客户资料，请稍候'
  if (needsAddress) return '请填写本次订单的收货地址'
  if (needsLogistics) return logisticsReason || '请选择物流公司'
  if (lockedManual) return '此单包含手工调价或搭赠，请由有权限的员工继续处理'
  return ''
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
 * `configured === false` 表示整块未配置；`mapped` 是后端回传的已映射逻辑键。
 * 「没配映射」与「配了但本行没值」必须分开：前者显示「未配置」，后者显示「无值」。
 * 合同里 0 与「没填」是两回事，不能把缺省渲染成 0.00。
 */
export const CONTRACT_DETAIL_FIELDS = [
  ['business_type', '业务类型'],
  ['base_quantity', '常用单位数量'],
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
  // 旧后端没有 mapped：退回旧语义（null 一律视为未配置）。
  const mapped = Array.isArray(detail.mapped) ? detail.mapped.includes(key) : null
  if (mapped === false) return '未配置'
  const absent = mapped === true ? '无值' : '未配置'
  const value = detail[key]
  if (value == null) return absent
  if (typeof value === 'number') return Number.isFinite(value) ? moneyText(value) : absent
  const text = String(value).trim()
  return text || absent
}

/** 展开区与弹窗共用的一行字段表；搭赠行返利按「不计返利」表达。 */
export function contractDetailFields(detail, { gift = false } = {}) {
  return CONTRACT_DETAIL_FIELDS.filter(([key]) => key !== 'base_quantity' || detail?.mapped?.includes(key)).map(([key, label]) => {
    const value = gift && (key === 'rebate_unit_cents' || key === 'rebate_total_cents')
      ? '不计返利'
      : contractDetailValue(detail, key)
    return { key, label, value, missing: value === '未配置' || value === '无值' }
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

/** 经 Bridge 补写的明细列只保证「报文已提交」，落库结果另见合同告警。 */
export const BRIDGED_DETAIL_STATUS = '已提交·待补写'

/** 合同预览里明细字段状态对应的徽标样式。 */
export function contractFieldStatusClass(status) {
  if (status === '已写入') return 'approved'
  if (status === '未写入' || status === BRIDGED_DETAIL_STATUS || status === '未补写') return 'pending'
  return 'cancelled'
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
  // price_missing 表示价格缺失/非法，不是显式 0 价：返回 null 让界面提示改选单位。
  if (unitId == null || unitId === '' || Number(unitId) === 0) {
    return product?.price_missing ? null : (product?.price_cents ?? null)
  }
  const found = units.find(unit => Number(unit.unit_id) === Number(unitId))
  if (found) return found.price_cents ?? null
  const isDefault = Number(product?.unit_id) === Number(unitId) || !units.length
  return isDefault ? (product?.price_missing ? null : (product?.price_cents ?? null)) : null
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
 * 业务类型切到「赠送」后的价格状态（PR #15 B4）：按商品默认单位、单价清空；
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
  return { priceLines: prices.length, giftLines: 0, total: prices.length, text: prices.length ? '手改价 ' + prices.length + ' 行' : '' }
}

/**
 * 手工调价在本地状态里的键：新记录按行 `row:<row_key>`，旧记录按商品 `product:<id>`。
 * 同一商品允许多条正常行，价格不能再按 product_id 共享。
 */
export function manualPriceKey({ row_key: rowKey, product_id: productId } = {}) {
  return rowKey ? 'row:' + rowKey : 'product:' + Number(productId)
}

export function productManualPriceKey(productId) {
  return 'product:' + Number(productId)
}

/** 把本地调价键还原成请求里的定位字段；行已被删除时返回 null。 */
export function manualPriceTarget(key, items = []) {
  const text = String(key ?? '')
  if (text.startsWith('row:')) {
    const rowKey = text.slice(4)
    const item = (Array.isArray(items) ? items : []).find(entry => entry.row_key === rowKey)
    return item ? { row_key: rowKey, product_id: Number(item.product_id) } : null
  }
  if (text.startsWith('product:')) return { product_id: Number(text.slice(8)) }
  // 兼容旧内存态：没有前缀的键仍按 product_id 读取。
  return { product_id: Number(text) }
}

/**
 * 明细表把某行切成「赠送」时，只清理这一行自己的手工调价；
 * 同商品其它正常行的价格互不影响。旧商品级记录只在该商品已无正常行时清理。
 */
export function manualPriceForGiftSwitch(manual = null, items = [], target = null) {
  if (!target || !manual?.prices) return manual
  const prices = { ...manual.prices }
  let changed = false
  if (target.row_key) {
    const rowKey = manualPriceKey(target)
    if (rowKey in prices) {
      delete prices[rowKey]
      changed = true
    }
  }
  const productKey = productManualPriceKey(target.product_id)
  if (productKey in prices) {
    const otherNormal = (Array.isArray(items) ? items : []).some(item =>
      item !== target && Number(item.product_id) === Number(target.product_id) && item.business_type !== '赠送')
    if (!otherNormal) {
      delete prices[productKey]
      changed = true
    }
  }
  return changed ? { ...manual, prices } : manual
}

/**
 * 手动行运费（Issue #25）：`items[].freight_unit_cents` 是「每单位多少分」，
 * 与客户商品运费规则的 `unit_cents` 同一口径；合计金额一律以 /api/quote 的
 * `freight_cents` 为准，前端只做输入校验与「有没有手填」的判定。
 */
export function parseFreightInput(text) {
  const raw = String(text ?? '').trim()
  if (raw === '') return { empty: true, cents: null, invalid: false }
  // 非负、最多两位小数；不接受「1.234」这类超过分精度的输入，避免静默四舍五入。
  if (!/^\d{1,6}(?:\.\d{1,2})?$/.test(raw)) return { empty: false, cents: null, invalid: true }
  const cents = Math.round(Number(raw) * 100)
  if (cents > 1_000_000) return { empty: false, cents: null, invalid: true }
  return { empty: false, cents, invalid: false }
}

export function salesUnitName(product, unitId) {
  return product?.units?.find(unit => String(unit.unit_id) === String(unitId))?.name || product?.unit || '单位'
}

export function editSalesLine(item, patch) {
  if (patch.business_type === '赠送' || ('unit_id' in patch && patch.unit_id !== item.unit_id)) {
    return { ...item, ...patch, freightText: '', freight_unit_cents: null }
  }
  if ('freightText' in patch) {
    return { ...item, ...patch, freight_unit_cents: parseFreightInput(patch.freightText).cents }
  }
  return { ...item, ...patch }
}

/**
 * 运费输入框的状态机：
 * - invalid：格式不对，提示改；
 * - 空输入：回落到规则值（有规则）或 0，不算手填；
 * - 有值：算手填；命中规则且与规则不同时 conflict 为真（输入框爆红，但仍可提交）。
 * `ruleKnown` 表示后端已经按新契约返回了运费来源；旧后端没有这些字段时不做「命中/未命中」判断。
 */
export function freightInputState({ ruleUnitCents = null, ruleKnown = false, ruleSource = null, text = '', unit = '单位' } = {}) {
  const parsed = parseFreightInput(text)
  // `freight_source` 是后端给的权威口径：'rule' 表示命中规则（0 元规则也算命中），'none' 表示查不到规则。
  // 旧后端没有来源字段时退回「单价大于 0 才算命中」，与接口升级前的表现保持一致。
  const hasRule = ruleKnown && ruleUnitCents != null
    && (ruleSource != null ? ruleSource === 'rule' : ruleUnitCents > 0)
  if (parsed.invalid) {
    // 输入非法时也要保留「有没有命中规则」，否则提示会被误写成「没有规则」。
    return { cents: null, overridden: false, conflict: false, invalid: true, hasRule, tone: 'invalid',
      hint: '运费请填写 0 至 10000 元，最多两位小数，改好之前不能加入明细' }
  }
  if (parsed.empty) {
    if (!ruleKnown) {
      return { cents: null, overridden: false, conflict: false, invalid: false, hasRule: false, tone: 'neutral', hint: '' }
    }
    if (!hasRule) {
      return { cents: 0, overridden: false, conflict: false, invalid: false, hasRule: false, tone: 'none',
        hint: '该客户此商品没有运费规则，可手动填写' }
    }
    return { cents: ruleUnitCents, overridden: false, conflict: false, invalid: false, hasRule: true, tone: 'rule',
      hint: '按规则 ' + moneyText(ruleUnitCents) + '/' + unit + '，留空即按规则计算' }
  }
  const conflict = hasRule && parsed.cents !== ruleUnitCents
  if (!ruleKnown) {
    return { cents: parsed.cents, overridden: true, conflict: false, invalid: false, hasRule: false, tone: 'manual',
      hint: '按手动值 ' + moneyText(parsed.cents) + '/' + unit + '计算' }
  }
  if (!hasRule) {
    return { cents: parsed.cents, overridden: true, conflict: false, invalid: false, hasRule: false, tone: 'manual',
      hint: '该客户此商品没有运费规则，将按手动值 ' + moneyText(parsed.cents) + '/' + unit + '计算' }
  }
  if (!conflict) {
    return { cents: parsed.cents, overridden: true, conflict: false, invalid: false, hasRule: true, tone: 'rule',
      hint: '与规则一致 ' + moneyText(ruleUnitCents) + '/' + unit }
  }
  return { cents: parsed.cents, overridden: true, conflict: true, invalid: false, hasRule: true, tone: 'conflict',
    hint: '已命中规则 ' + moneyText(ruleUnitCents) + '/' + unit + '，手动值将覆盖' }
}

/**
 * 「加入明细」前的统一校验（Issue #25 B3）：按顺序给出第一条拦截原因和应该聚焦的输入。
 * 运费格式不合法时绝不静默按规则价落行，必须先改好输入。
 */
export function confirmLineGuard({ product = null, gift = false, businessType = '', canManual = false,
  quantity = null, priceCents = null, freightState = null, needsTerms = false, reason = '' } = {}) {
  if (!product) return { ok: false, error: '请先选择商品', focus: null }
  if (!Number.isInteger(quantity) || quantity < 1) return { ok: false, error: '数量必须是大于 0 的整数', focus: 'quantity' }
  if (gift && !canManual) return { ok: false, error: '当前账号没有手工赠送权限', focus: null }
  if (canManual && !gift && priceCents == null) {
    return { ok: false, error: '请填写成交单价；0 元仅样品可提交', focus: 'price' }
  }
  if (!gift && priceCents === 0 && String(businessType).trim() !== '样品') {
    return { ok: false, error: '正常/促销行成交价需大于 0；如需 0 元请选择业务类型「样品」或「赠送」',
      focus: 'price' }
  }
  if (!gift && freightState?.invalid) {
    return { ok: false, error: '运费格式不对，请填写 0 至 10000 元，最多两位小数', focus: 'freight' }
  }
  if (needsTerms && !String(reason ?? '').trim()) {
    return { ok: false, error: gift ? '请填写手工赠送审批原因' : '手改单价需要填写审批原因', focus: 'reason' }
  }
  return { ok: true, error: '', focus: null }
}

/** 只有用户真的填了合法值才把运费带进请求；留空回落到规则值，不发送该字段。 */
export function freightRequestValue(state) {
  if (!state || state.invalid || !state.overridden) return undefined
  return state.cents == null ? undefined : state.cents
}

/**
 * 一行实际采用的运费：优先新契约的行级字段，旧后端回退到 `contract_detail` 里的映射值
 * （那里本来就是写入合同的合计运费/单件运费），保证界面在接口未升级时仍能显示。
 */
export function lineFreightOf(quoteLine, quantity = null) {
  const detail = quoteLine?.contract_detail ?? null
  const pick = (value, fallback) => (typeof value === 'number' && Number.isFinite(value) ? value
    : typeof fallback === 'number' && Number.isFinite(fallback) ? fallback : null)
  const totalCents = pick(quoteLine?.freight_cents, detail?.freight_total_cents)
  const quantityValue = Number.isInteger(quantity) ? quantity
    : Number.isInteger(quoteLine?.quantity) ? quoteLine.quantity : null
  // 后端只给手填行回填每单位值（规则行的 freight_unit_cents 省略），规则行用
  // 「行合计 ÷ 数量」还原每单位价，避免把已生效的规则运费显示成「—」。
  const declaredUnit = pick(quoteLine?.freight_unit_cents, detail?.freight_unit_cents)
  const unitCents = declaredUnit != null ? declaredUnit
    : totalCents != null && quantityValue != null && quantityValue > 0
      ? Math.round(totalCents / quantityValue) : null
  const declared = quoteLine?.freight_source
  const source = declared === 'manual' || declared === 'rule' || declared === 'none'
    ? declared
    : (totalCents != null && totalCents > 0 ? 'rule' : 'none')
  return { unitCents, totalCents, source }
}

export function freightSourceLabel(source) {
  if (source === 'manual') return '手动'
  if (source === 'rule') return '规则'
  if (source === 'none') return '无规则'
  return ''
}

/**
 * 明细展开区的运费口径说明：来源、每单位金额、数量与合计，手动运费额外标注「覆盖规则」。
 * 只做文案拼装，数值来自试算结果。
 */
export function freightLineText(freight, quantity = null, unit = '单位') {
  if (!freight) return ''
  const { unitCents, totalCents, source } = freight
  if (totalCents == null) return ''
  const label = freightSourceLabel(source)
  const pieces = []
  if (unitCents != null) pieces.push((label && source !== 'none' ? label + '运费 ' : '运费 ') + moneyText(unitCents) + '/' + unit)
  if (quantity != null && Number(quantity) > 0) pieces.push('× ' + Number(quantity))
  pieces.push('= ' + moneyText(totalCents))
  const base = pieces.join(' ')
  return source === 'manual' ? base + '（覆盖规则运费）' : base
}
