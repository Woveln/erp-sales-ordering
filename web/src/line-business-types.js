// 明细行「业务类型」的选项状态与请求口径。抽成纯函数便于 node --test 直接断言：
// 选项接口不可用时页面仍要能开单，历史值也不能被静默改掉。
//
// 后端契约：
//   GET /api/business-type-options[?refresh=1]
//   200 { options: [{ value, label }], fetched_at, stale, degraded }
// - stale: 用的是最近一次成功获取的选项；
// - degraded: 连不上智邦，只有 正常 / 赠送，不会 5xx 挡开单；
// - 请求失败或 options 为空时前端同样回退到 正常 / 赠送 并提示。
//
// 提交口径：
// - 正常行与新的赠品行都走 items[].business_type，赠品行不写 manual_terms.gifts；
// - manual_terms.gifts 只用于兼容旧手工搭赠数据；
// - 规则自动搭赠行：只读固定「赠送」，不提交该字段（规则重算会重新生成，改了会静默丢失）。

export const FALLBACK_BUSINESS_TYPES = [
  { value: '正常', label: '正常' },
  { value: '赠送', label: '赠送' },
]

export const DEFAULT_NORMAL_BUSINESS_TYPE = '正常'
export const DEFAULT_GIFT_BUSINESS_TYPE = '赠送'

/** 把接口返回的 options 规整成 { value, label }[]：去空、去重、label 缺省用 value。 */
export function normalizeBusinessTypeOptions(options) {
  const seen = new Set()
  const normalized = []
  for (const raw of Array.isArray(options) ? options : []) {
    const value = (typeof raw === 'string' ? raw : raw?.value ?? '').toString().trim()
    if (!value || seen.has(value)) continue
    seen.add(value)
    const label = (raw?.label ?? '').toString().trim()
    normalized.push({ value, label: label || value })
  }
  return normalized
}

/**
 * 接口响应 → 页面状态。
 * 请求失败（error 非空）或 options 为空时回退为 正常 / 赠送，并标记 degraded，
 * 保证选项服务不可用不挡开单；此时错误原因原样留给页面提示。
 */
export function businessTypeOptionsState(payload = null, { error = '' } = {}) {
  const options = normalizeBusinessTypeOptions(payload?.options)
  const reason = typeof error === 'string' ? error.trim() : ''
  if (!options.length || reason) {
    return {
      options: FALLBACK_BUSINESS_TYPES,
      degraded: true,
      stale: false,
      error: reason,
      fetchedAt: null,
      usingFallback: true,
    }
  }
  return {
    options,
    degraded: !!payload?.degraded,
    stale: !!payload?.stale,
    error: '',
    fetchedAt: typeof payload?.fetched_at === 'string' ? payload.fetched_at : null,
    usingFallback: false,
  }
}

/**
 * 一行的业务类型：已存值优先；缺省时正常行「正常」、搭赠行「赠送」。
 * 历史值即使不在当前选项里也原样保留，由界面标成旧值，避免静默改值。
 */
export function effectiveBusinessType({ value = '', gift = false } = {}) {
  const stored = value == null ? '' : String(value).trim()
  if (stored) return stored
  return gift ? DEFAULT_GIFT_BUSINESS_TYPE : DEFAULT_NORMAL_BUSINESS_TYPE
}

/** 草稿 / 复制订单 / 退回重提恢复正常行时的取值；旧数据没有该字段按「正常」。 */
export function restoredBusinessType(line) {
  return effectiveBusinessType({ value: line?.business_type, gift: false })
}

/**
 * 草稿/订单快照行 → 开单 items 的恢复映射。
 * 新快照只有 items 一种表示：gift 行靠 row_key / line_origin=items 保留，
 * 规则自动搭赠由规则重算。旧快照额外带 manual_terms.gifts：每条 gift 单向展开成
 * 独立 items 行，items 行原样保留，二者互不吞并。保存时由调用方清空 gifts，
 * 下次读到的快照就只剩 items。
 */
function legacyGiftMatchesLine(gift, line) {
  if (!line?.gift || line?.row_key) return false
  if (Number(line.product_id) !== Number(gift?.product_id)) return false
  if (Number(line.quantity) !== Number(gift?.quantity)) return false
  // unit_id 在旧 Gift 里可能是缺省，line 会回退到商品默认单位，不能当不匹配。
  if (gift?.unit_id != null && Number(line.unit_id) !== Number(gift.unit_id)) return false
  // 运费、备注、仓库等必须一致：同商品同数量但带 125 分运费/备注的 items 行
  // 不能因为商品和数量相同就被当成旧 gifts 的序列化行。
  const numberOrNull = value => value == null || value === '' ? null : Number(value)
  const sameText = (left, right) => String(left ?? '') === String(right ?? '')
  if (numberOrNull(gift?.freight_unit_cents) !== numberOrNull(line.freight_unit_cents)) return false
  if (!sameText(gift?.note, line.note)) return false
  if (numberOrNull(gift?.points ?? 0) !== numberOrNull(line.points ?? 0)) return false
  if (numberOrNull(gift?.source_product_id) !== numberOrNull(line.source_product_id)) return false
  for (const field of ['warehouse', 'storage_location', 'outbound_method', 'auxiliary_quantity']) {
    if (!sameText(gift?.[field], line[field])) return false
  }
  // 旧快照行可能连 business_type/policy 都没写；有值时才比较，避免漏认序列化行。
  if (gift?.business_type && line.business_type != null
    && !sameText(gift.business_type, line.business_type)) return false
  if (gift?.policy && line.policy != null && !sameText(gift.policy, line.policy)) return false
  return true
}

function legacyGiftLineIndex(lines, gift, claimed) {
  let fallback = -1
  for (let index = 0; index < lines.length; index += 1) {
    if (claimed.has(index)) continue
    const line = lines[index]
    // 明确标了 manual_gift 的序列化行只可能是旧 gifts，不会误伤 items 行。
    if (line?.line_origin === 'manual_gift' && !line?.row_key
      && Number(line.product_id) === Number(gift?.product_id)
      && Number(line.quantity) === Number(gift?.quantity)) return index
    if (!legacyGiftMatchesLine(gift, line)) continue
    // 优先选旧手工搭赠的序列化行，而不是恰好字段相同的 items 行。
    if (line.line_origin === 'manual_gift' || line.policy === '手工搭赠'
      || line.source_product_id != null) return index
    if (fallback < 0) fallback = index
  }
  return fallback
}

function legacyGiftItem(gift, index, template) {
  const productId = Number(gift?.product_id)
  const product = template
    ? { ...template, id: productId }
    : { id: productId, name: '赠品 #' + productId, code: '', unit: '', units: [] }
  return {
    product_id: productId,
    product,
    quantity: gift.quantity,
    fromSnapshot: true,
    unit_id: gift.unit_id ?? template?.unit_id ?? null,
    business_type: effectiveBusinessType({ value: gift.business_type, gift: true }),
    freight_unit_cents: gift.freight_unit_cents ?? null,
    note: gift.note ?? '',
    points: gift.points ?? 0,
    warehouse: gift.warehouse ?? '',
    storage_location: gift.storage_location ?? '',
    outbound_method: gift.outbound_method ?? '',
    auxiliary_quantity: gift.auxiliary_quantity ?? '',
    row_key: 'legacy-gift-' + index,
    from_legacy_gift: true,
    legacy_gift: true,
    legacy_gift_index: index,
    policy: gift.policy ?? '手工搭赠',
    source_product_id: gift.source_product_id ?? null,
  }
}

export function restoredSalesItems(lines, manual = null) {
  const sourceLines = Array.isArray(lines) ? lines : []
  const gifts = Array.isArray(manual?.gifts) ? manual.gifts : []
  const claimed = new Set()
  const legacyItems = gifts.map((gift, index) => {
    const lineIndex = legacyGiftLineIndex(sourceLines, gift, claimed)
    if (lineIndex >= 0) claimed.add(lineIndex)
    const template = lineIndex >= 0
      ? sourceLines[lineIndex]
      : sourceLines.find(line => Number(line?.product_id) === Number(gift?.product_id))
    return legacyGiftItem(gift, index, template)
  })
  const items = sourceLines
    .filter((line, index) => !claimed.has(index))
    .filter(line => {
      if (!line?.gift) return true
      // 新快照有明确来源：items 赠品保留，规则/旧手工序列化行由各自通道恢复。
      if (line.line_origin === 'items') return true
      if (line.line_origin === 'manual_gift' || line.line_origin === 'rule_gift') return false
      // 兼容没有 line_origin 的旧快照。
      if (line.row_key) return true
      if (line.rule_source && line.rule_source !== 'manual') return false
      if (!line.rule_source && line.policy !== '0 元搭赠') return false
      return true
    })
    .map(line => ({
      product_id: line.product_id,
      product: line,
      quantity: line.quantity,
      fromSnapshot: true,
      unit_id: line.unit_id ?? null,
      business_type: effectiveBusinessType({ value: line.business_type, gift: !!line.gift }),
      freight_unit_cents: line.freight_unit_cents ?? null,
      note: line.note ?? '',
      points: line.points ?? 0,
      row_key: line.row_key,
      legacy_gift: !!line.legacy_gift,
      policy: line.policy ?? null,
      source_product_id: line.source_product_id ?? null,
    }))
  return [...items, ...legacyItems]
}

/**
 * 下拉的候选值：当前选项里没有该行的历史值时，补一条不可选中的旧值排在最前，
 * 让用户看到「原值是什么、为什么发不出去」而不是被下拉静默改成第一项。
 */
export function businessTypeChoices(options, value = '') {
  const normalized = normalizeBusinessTypeOptions(options)
  const stored = value == null ? '' : String(value).trim()
  if (!stored || normalized.some(option => option.value === stored)) return normalized
  return [{ value: stored, label: '旧值：' + stored + '（不在当前选项）', historical: true }, ...normalized]
}

/** 一行业务类型的展示与校验状态；missing 表示历史值不在当前选项里。 */
export function businessTypeSelection({ value = '', gift = false, options = [] } = {}) {
  const current = effectiveBusinessType({ value, gift })
  const normalized = normalizeBusinessTypeOptions(options)
  const missing = !normalized.some(option => option.value === current)
  return {
    value: current,
    missing,
    hint: missing ? '当前选项里没有「' + current + '」，已保留原值提交；可改选其它业务类型' : '',
  }
}

/** 明细区顶部提示：加载中 / 请求失败 / 降级 / 最近一次成功值，按严重程度只显示一条。 */
export function businessTypeNotice(status = {}) {
  if (status?.loading) {
    return { tone: 'loading', text: '正在读取业务类型选项…', retry: false }
  }
  if (status?.error) {
    return {
      tone: 'error',
      text: '业务类型选项读取失败，已回退为「正常 / 赠送」：' + status.error + '。可点重试刷新。',
      retry: true,
    }
  }
  if (status?.degraded) {
    return {
      tone: 'degraded',
      text: '当前连不上智邦，业务类型暂时只能选择「正常 / 赠送」；恢复后可点重试刷新。',
      retry: true,
    }
  }
  if (status?.stale) {
    return { tone: 'stale', text: '使用的是最近一次成功获取的业务类型选项。', retry: false }
  }
  return { tone: '', text: '', retry: false }
}

/** 正常销售行提交/试算的 items[] 元素；business_type 始终带上（缺省按正常）。 */
export function salesItemInput(item = {}) {
  return {
    product_id: item.product_id,
    quantity: Number(item.quantity),
    unit_id: item.unit_id ?? null,
    note: item.note?.trim() ?? '',
    points: Number(item.points || 0),
    business_type: effectiveBusinessType({ value: item.business_type, gift: false }),
    ...(item.row_key ? { row_key: String(item.row_key) } : {}),
    ...(item.freight_unit_cents != null ? { freight_unit_cents: item.freight_unit_cents } : {}),
    ...(item.from_legacy_gift || item.legacy_gift
      ? {
        legacy_gift: true,
        ...(item.policy ? { policy: String(item.policy) } : {}),
        ...(item.source_product_id != null ? { source_product_id: item.source_product_id } : {}),
      }
      : {}),
  }
}

/**
 * 旧手工搭赠行提交/试算的 manual_terms.gifts[] 元素（新赠品行走 items）。
 * business_type 只在有值时带（旧草稿的请求形状保持不变），缺省由后端按「赠送」处理。
 */
export function giftInput(gift = {}) {
  const stored = gift.business_type == null ? '' : String(gift.business_type).trim()
  const input = {
    product_id: gift.product_id,
    quantity: Number(gift.quantity),
    source_product_id: gift.source_product_id ?? null,
    ...(stored ? { business_type: stored } : {}),
  }
  // 旧快照的 manual_terms.gifts 可能带单位/手填运费/行字段；恢复时原样带回。
  if (gift.unit_id != null && Number(gift.unit_id) > 0) input.unit_id = Number(gift.unit_id)
  if (gift.freight_unit_cents != null) input.freight_unit_cents = Number(gift.freight_unit_cents)
  if (String(gift.note ?? '').trim()) input.note = String(gift.note).trim()
  if (Number(gift.points || 0)) input.points = Number(gift.points)
  if (String(gift.warehouse ?? '').trim()) input.warehouse = String(gift.warehouse).trim()
  if (String(gift.storage_location ?? '').trim()) input.storage_location = String(gift.storage_location).trim()
  if (String(gift.outbound_method ?? '').trim()) input.outbound_method = String(gift.outbound_method).trim()
  if (String(gift.auxiliary_quantity ?? '').trim()) input.auxiliary_quantity = String(gift.auxiliary_quantity).trim()
  if (String(gift.policy ?? '').trim()) input.policy = String(gift.policy).trim()
  return input
}

/** 试算/提交共用的 items[] 构造：恢复后的行也走同一口径，避免某条请求漏带业务类型。 */
export function orderItemsInput(items) {
  return (Array.isArray(items) ? items : []).map(salesItemInput)
}

/** 搭赠行的展示值：手工值优先，其次试算行/合同明细里的值，最后默认「赠送」。 */
export function giftBusinessTypeOf(gift = null, quoteLine = null) {
  const stored = gift?.business_type == null ? '' : String(gift.business_type).trim()
  if (stored) return stored
  const quoted = quoteLine?.business_type ?? quoteLine?.contract_detail?.business_type
  if (quoted != null && String(quoted).trim()) return String(quoted).trim()
  return DEFAULT_GIFT_BUSINESS_TYPE
}

/** 只读快照（订单详情 / 客户视图 / 行内快照）展示已存值，旧数据按默认补。 */
export function snapshotLineBusinessType(line) {
  return effectiveBusinessType({ value: line?.business_type, gift: !!line?.gift })
}
