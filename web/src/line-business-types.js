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

const trimmedText = value => (value == null ? '' : String(value).trim())

export function resolveBusinessTypeConfig(config = {}) {
  const rawNormal = config?.normalBusinessType ?? config?.normal_business_type ?? config?.normalType
  const rawGift = config?.giftBusinessType ?? config?.gift_business_type ?? config?.giftType
  const normalType = trimmedText(rawNormal) || DEFAULT_NORMAL_BUSINESS_TYPE
  const giftType = trimmedText(rawGift) || DEFAULT_GIFT_BUSINESS_TYPE
  return {
    normalType,
    giftType,
    normalBusinessType: normalType,
    giftBusinessType: giftType,
  }
}

export function fallbackBusinessTypeOptions(config = {}) {
  const { normalType, giftType } = resolveBusinessTypeConfig(config)
  return normalizeBusinessTypeOptions([
    { value: normalType, label: normalType },
    { value: giftType, label: giftType },
  ])
}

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
export function businessTypeOptionsState(payload = null, { error = '', normalBusinessType, giftBusinessType, normal_business_type, gift_business_type } = {}) {
  const options = normalizeBusinessTypeOptions(payload?.options)
  const reason = typeof error === 'string' ? error.trim() : ''
  const fallback = fallbackBusinessTypeOptions({ normalBusinessType, giftBusinessType, normal_business_type, gift_business_type })
  if (!options.length || reason) {
    return {
      options: fallback,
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
export function effectiveBusinessType({ value = '', gift = false, normalBusinessType, giftBusinessType, normal_business_type, gift_business_type } = {}) {
  const stored = value == null ? '' : String(value).trim()
  if (stored) return stored
  const { normalType, giftType } = resolveBusinessTypeConfig({ normalBusinessType, giftBusinessType, normal_business_type, gift_business_type })
  return gift ? giftType : normalType
}

/** 草稿 / 复制订单 / 退回重提恢复正常行时的取值；旧数据没有该字段按「正常」。 */
export function restoredBusinessType(line, config = {}) {
  return effectiveBusinessType({ value: line?.business_type, gift: false, ...config })
}

/**
 * 草稿/订单快照行 → 开单 items 的恢复映射。
 * 终态只有 items 一种编辑表示：新快照按 line_origin=items / row_key 恢复；
 * 旧 manual_terms.gifts 逐条单向展开成独立 items 赠品行，items 行原样保留，
 * 不做 product_id/数量/属性匹配，也不吞并任何行。下一次保存即清空 gifts。
 */
function isItemGiftLine(line, hasLegacyGifts) {
  if (line?.line_origin === 'rule_gift') return false
  if (Array.isArray(line?.source_row_keys) || typeof line?.requires_gift_assignment === 'boolean') return false
  if (!line?.gift) return true
  if (line.line_origin === 'items') return true
  if (line.line_origin === 'manual_gift') return false
  if (line.rule_source && line.rule_source !== 'manual') return false
  if (line.row_key) return true
  // 没有来源标记的旧快照：只认显式的 0 元搭赠 items 行；规则自动行由规则重算，
  // 旧 gifts 的序列化行由下面的 gifts 单向展开恢复，不能按商品/数量猜哪条是它。
  if (line.policy === '0 元搭赠') return true
  // 没有 gifts 可展开时，保留旧手工赠品行比静默丢行安全；有 gifts 时以 gifts 为准。
  return !hasLegacyGifts && line.rule_source === 'manual'
}

function isCustomerPurchasedLine(line, config = {}) {
  if (!line) return false
  if (line.gift) return false
  if (line.line_origin === 'rule_gift' || line.line_origin === 'manual_gift') return false
  if (line.legacy_gift || line.from_legacy_gift) return false
  if (line.rule_source && line.rule_source !== '') return false
  if (line.policy === '0 元搭赠') return false
  if (Array.isArray(line.source_row_keys) || typeof line.requires_gift_assignment === 'boolean') return false
  const { giftType } = resolveBusinessTypeConfig(config)
  const businessType = trimmedText(line.business_type)
  if (businessType === giftType || businessType === DEFAULT_GIFT_BUSINESS_TYPE) return false
  if (Number(line.price_cents) === 0 && trimmedText(line.note) === '搭赠') return false
  return true
}

function legacyGiftItem(gift, index, template, config = {}) {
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
    business_type: effectiveBusinessType({ value: gift.business_type, gift: true, ...config }),
    freight_total_cents: gift.freight_total_cents ?? (gift.freight_unit_cents == null ? null : gift.freight_unit_cents * gift.quantity),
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

export function restoredSalesItems(lines, manual = null, { customerMode = false, normalBusinessType, giftBusinessType, normal_business_type, gift_business_type } = {}) {
  const config = { normalBusinessType, giftBusinessType, normal_business_type, gift_business_type }
  const { normalType } = resolveBusinessTypeConfig(config)
  const sourceLines = Array.isArray(lines) ? lines : []
  const gifts = customerMode ? [] : (Array.isArray(manual?.gifts) ? manual.gifts : [])
  const hasLegacyGifts = gifts.length > 0
  const usedKeys = new Set()
  const uniqueKey = raw => {
    const base = trimmedText(raw)
    if (!base) return undefined
    let key = base
    while (usedKeys.has(key)) key += '_'
    usedKeys.add(key)
    return key
  }
  const items = sourceLines
    .filter(line => customerMode ? isCustomerPurchasedLine(line, config) : isItemGiftLine(line, hasLegacyGifts))
    .map(line => {
      const base = {
        product_id: line.product_id,
        product: line,
        quantity: line.quantity,
        fromSnapshot: true,
        unit_id: line.unit_id ?? null,
        business_type: effectiveBusinessType({ value: line.business_type, gift: !!line.gift, ...config }),
        freight_total_cents: line.freight_source === 'rule' || line.freight_source === 'none' ? null : line.freight_total_cents ?? (line.freight_unit_cents == null ? null : line.freight_unit_cents * line.quantity),
        warehouse: line.warehouse == null ? '' : String(line.warehouse),
        storage_location: line.storage_location == null ? '' : String(line.storage_location),
        outbound_method: line.outbound_method == null ? '' : String(line.outbound_method),
        note: line.note ?? '',
        points: line.points ?? 0,
        row_key: uniqueKey(line.row_key),
        legacy_gift: !!line.legacy_gift,
        policy: line.policy ?? null,
        source_product_id: line.source_product_id ?? null,
      }
      if (!customerMode) return base
      return {
        ...base,
        business_type: normalType,
        freight_total_cents: null,
        freightText: '',
        legacy_gift: false,
        policy: null,
        source_product_id: null,
      }
    })
  const legacyItems = gifts.map((gift, index) => {
    const template = sourceLines.find(line => Number(line?.product_id) === Number(gift?.product_id))
    const item = legacyGiftItem(gift, index, template, config)
    return { ...item, row_key: uniqueKey(item.row_key) }
  })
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
export function businessTypeSelection({ value = '', gift = false, options = [], normalBusinessType, giftBusinessType, normal_business_type, gift_business_type } = {}) {
  const current = effectiveBusinessType({ value, gift, normalBusinessType, giftBusinessType, normal_business_type, gift_business_type })
  const normalized = normalizeBusinessTypeOptions(options)
  const missing = !normalized.some(option => option.value === current)
  return {
    value: current,
    missing,
    hint: missing ? '当前选项里没有「' + current + '」，已保留原值提交；可改选其它业务类型' : '',
  }
}

/** 明细区顶部提示：加载中 / 请求失败 / 降级 / 最近一次成功值，按严重程度只显示一条。 */
export function businessTypeNotice(status = {}, config = {}) {
  const { normalType, giftType } = resolveBusinessTypeConfig(config)
  const pairLabel = `「${normalType} / ${giftType}」`
  if (status?.loading) {
    return { tone: 'loading', text: '正在读取业务类型选项…', retry: false }
  }
  if (status?.error) {
    return {
      tone: 'error',
      text: '业务类型选项读取失败，已回退为' + pairLabel + '：' + status.error + '。可点重试刷新。',
      retry: true,
    }
  }
  if (status?.degraded) {
    return {
      tone: 'degraded',
      text: '当前连不上智邦，业务类型暂时只能选择' + pairLabel + '；恢复后可点重试刷新。',
      retry: true,
    }
  }
  if (status?.stale) {
    return { tone: 'stale', text: '使用的是最近一次成功获取的业务类型选项。', retry: false }
  }
  return { tone: '', text: '', retry: false }
}

/** 弹窗预览与确认共用的候选明细行构造：默认值与 salesItemInput 序列化口径完全一致。 */
export function buildSalesLineCandidate({
  product,
  quantity,
  unit_id = null,
  gift = false,
  business_type = '',
  freight_total_cents = null,
  warehouse = '',
  storage_location = '',
  outbound_method = '',
  note = '',
  points = 0,
  row_key = '',
} = {}, { canReadStaffOptions = true, normalBusinessType, giftBusinessType, normal_business_type, gift_business_type } = {}) {
  const config = resolveBusinessTypeConfig({ normalBusinessType, giftBusinessType, normal_business_type, gift_business_type })
  const resolvedType = canReadStaffOptions
    ? effectiveBusinessType({ value: business_type, gift: !!gift, normalBusinessType: config.normalType, giftBusinessType: config.giftType })
    : config.normalType
  return {
    product_id: Number(product?.id),
    product,
    quantity,
    unit_id: unit_id ?? null,
    business_type: resolvedType,
    freight_total_cents: canReadStaffOptions ? (freight_total_cents ?? null) : null,
    note: trimmedText(note),
    points: Number(points || 0),
    row_key: trimmedText(row_key),
    warehouse: canReadStaffOptions ? trimmedText(warehouse) : '',
    storage_location: canReadStaffOptions ? trimmedText(storage_location) : '',
    outbound_method: canReadStaffOptions ? trimmedText(outbound_method) : '',
  }
}

/** 正常销售行提交/试算的 items[] 元素；business_type 始终带上（缺省按正常）。 */
export function salesItemInput(item = {}, config = {}) {
  return {
    product_id: item.product_id,
    quantity: Number(item.quantity),
    unit_id: item.unit_id ?? null,
    warehouse: trimmedText(item.warehouse),
    storage_location: trimmedText(item.storage_location),
    outbound_method: trimmedText(item.outbound_method),
    note: trimmedText(item.note),
    points: Number(item.points || 0),
    business_type: effectiveBusinessType({ value: item.business_type, gift: false, ...config }),
    ...(item.row_key ? { row_key: String(item.row_key) } : {}),
    ...(item.freight_total_cents != null ? { freight_total_cents: item.freight_total_cents } : {}),
    ...(item.from_legacy_gift || item.legacy_gift
      ? {
        legacy_gift: true,
        ...(item.policy ? { policy: String(item.policy) } : {}),
        ...(item.source_product_id != null ? { source_product_id: item.source_product_id } : {}),
      }
      : {}),
  }
}

/** 试算/提交共用的 items[] 构造：恢复后的行也走同一口径，避免某条请求漏带业务类型。 */
export function orderItemsInput(items, config = {}) {
  return (Array.isArray(items) ? items : []).map(item => salesItemInput(item, config))
}

/** 搭赠行的展示值：手工值优先，其次试算行/合同明细里的值，最后默认「赠送」。 */
export function giftBusinessTypeOf(gift = null, quoteLine = null, config = {}) {
  const { giftType } = resolveBusinessTypeConfig(config)
  const stored = gift?.business_type == null ? '' : String(gift.business_type).trim()
  if (stored) return stored
  const quoted = quoteLine?.business_type ?? quoteLine?.contract_detail?.business_type
  if (quoted != null && String(quoted).trim()) return String(quoted).trim()
  return giftType
}

/** 只读快照（订单详情 / 客户视图 / 行内快照）展示已存值，旧数据按默认补。 */
export function snapshotLineBusinessType(line, config = {}) {
  return effectiveBusinessType({ value: line?.business_type, gift: !!line?.gift, ...config })
}
