// 运费清单页的展示口径（Issue #25）：规则行要显示客户/商品名称而不是裸 ID，
// 主数据缺失时明确写「未知客户（123）」；手动录入记录同样按这套口径呈现。
// 抽成纯函数，便于 node --test 直接断言名称回退与金额口径。

/** Awaitable list authority: stale prices are unavailable from READ_START through failure/retry. */
export function createFreightRuleList({ read, initialPage = null }) {
  let state = { path: null, page: initialPage, phase: initialPage ? 'ready' : 'loading', error: '' }
  let serial = 0, abort = null, disposed = false
  const listeners = new Set()
  const publish = patch => { state = { ...state, ...patch }; listeners.forEach(fn => fn(state)) }
  async function reload(path = state.path) {
    if (disposed || !path) return false
    const requestId = ++serial
    abort?.abort(); abort = new AbortController()
    publish({ path, page: null, phase: 'loading', error: '' })
    try {
      const page = await read(path, { signal: abort.signal })
      if (disposed || requestId !== serial) return false
      if (!Array.isArray(page?.rates) || !page.rates.every(isFreightRule)) throw new Error('运费规则清单读取不完整，请重试。')
      publish({ page, phase: 'ready', error: '' })
      return true
    } catch (error) {
      if (!disposed && requestId === serial) publish({ page: null, phase: 'error', error: error.message })
      return false
    }
  }
  return { getSnapshot: () => state, reload,
    currentRule(row) { return state.phase === 'ready' ? state.page.rates.find(current => sameFreightCoordinate(current, row)) ?? null : null },
    subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn) },
    dispose() { disposed = true; abort?.abort(); listeners.clear() } }
}

const text = value => (typeof value === 'string' ? value.trim() : '')
const positive = value => Number.isSafeInteger(value) && value > 0
export const isFreightRule = rate => positive(rate?.customer_id) && positive(rate.product_id) && !Object.prototype.hasOwnProperty.call(rate, 'unit_id') &&
  positive(rate.revision) && Number.isSafeInteger(rate.unit_cents) && rate.unit_cents >= 0
export const canAdoptFreight = record => positive(record?.id) && positive(record?.customer_id) && positive(record?.product_id) && (record.current_revision === null || positive(record.current_revision))
export const freightUnitLabel = record => positive(record?.unit_id) ? `${text(record.unit_name) || '未知单位'}（${record.unit_id}）` : '缺少销售单位'
const sameFreightCoordinate = (rate, row) => String(rate.customer_id) === String(row.customer_id) &&
  String(rate.product_id) === String(row.product_id)

export function matchesFreightReceipt(receipt, coordinate, input, unchanged) {
  if (!isFreightRule(receipt) || !sameFreightCoordinate(receipt, coordinate) || receipt.unit_cents !== input.unit_cents) return false
  if (input.expected_revision === null) return true
  return unchanged ? receipt.revision === input.expected_revision : receipt.revision > input.expected_revision
}

export function matchesFreightReadback(listed, receipt) {
  return isFreightRule(listed) && sameFreightCoordinate(listed, receipt) &&
    listed.unit_cents === receipt.unit_cents && listed.revision === receipt.revision
}

export function knownName(name) {
  return text(name)
}

export function unknownName(kind, id) {
  const suffix = id == null || id === '' ? '未知编号' : String(id)
  return '未知' + kind + '（' + suffix + '）'
}

export function customerDisplayName(record) {
  const name = knownName(record?.customer_name)
  return name || unknownName('客户', record?.customer_id)
}

export function productDisplayName(record) {
  const name = knownName(record?.product_name)
  const code = knownName(record?.product_code)
  if (name) return code ? name + '（' + code + '）' : name
  return unknownName('商品', record?.product_id)
}

const finite = value => (typeof value === 'number' && Number.isFinite(value) ? value : null)
const firstFinite = (...values) => {
  for (const value of values) {
    const found = finite(value)
    if (found != null) return found
  }
  return null
}

/** 手动录入记录的时间：后端给 RFC3339，这里只取到分钟，避免表格被秒与毫秒撑宽。 */
export function recordTimeText(value) {
  const raw = text(value)
  if (!raw) return '—'
  const match = /^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2})/.exec(raw)
  return match ? match[1] + ' ' + match[2] : raw
}

/**
 * 一条手动运费记录的展示值。后端字段尚未完全定稿时按常见别名取值，
 * 缺哪个就显示「—」，不猜金额、不把缺失渲染成 0.00。
 */
export function manualRecordRow(record) {
  return {
    id: record?.id ?? record?.record_id ?? null,
    time: recordTimeText(record?.created_at ?? record?.created_time ?? record?.time),
    orderNumber: text(record?.order_number) || text(record?.number) || '—',
    customer: customerDisplayName(record),
    product: productDisplayName(record),
    unitCents: firstFinite(record?.freight_unit_cents, record?.unit_cents),
    totalCents: firstFinite(record?.freight_total_cents),
    quantity: firstFinite(record?.quantity, record?.units),
  }
}

/** 「设为规则」的二次确认文案：写清会覆盖哪条规则、按什么金额。 */
export function adoptConfirmText(record, moneyText) {
  const row = manualRecordRow(record)
  const validCents = Number.isSafeInteger(record.adoption_unit_cents) && record.adoption_unit_cents >= 0 && record.adoption_unit_cents <= 1_000_000
  const amount = validCents ? moneyText(record.adoption_unit_cents) : '待人工确认金额'
  return `把 ${row.customer} 的 ${row.product} 每${record.main_unit_name || '商品主单位'}运费设为 ${amount}？此金额依据订单冻结换算或本次人工输入确认，将覆盖该客户此商品的运费规则。手填原值随订单保留。`
}
