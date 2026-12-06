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
  const shown = items ? collectLineErrors(entries, items).byProduct : entries
  const lineMessages = [...shown.values()].map(entry => entry.message)
  return summary && !lineMessages.includes(summary) ? summary : ''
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
