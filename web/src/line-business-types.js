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
 * 新设计把 items 产生的赠品保留在 items 里（gift=true + business_type=赠送），
 * 因此这里不能过滤所有 gift 行；只排除规则自动搭赠和旧手工搭赠——它们分别由
 * 规则重算、manual_terms.gifts 恢复，避免同一条赠品恢复两次。
 * row_key 缺失时由调用方补，保持行身份逻辑。
 */
export function restoredSalesItems(lines, manual = null) {
  // 旧快照的 items 赠品行可能没有 row_key。先按商品/数量/单位/运费消费掉
  // manual_terms.gifts 里对应的旧手工搭赠，剩下的 gift 行才按 items 赠品恢复；
  // 规则自动搭赠仍由规则重算，不能混进 items。
  const legacyGifts = Array.isArray(manual?.gifts) ? manual.gifts.slice() : []
  const takeLegacyGift = line => {
    const index = legacyGifts.findIndex(gift =>
      Number(gift?.product_id) === Number(line?.product_id)
      && Number(gift?.quantity) === Number(line?.quantity)
      // 旧 Gift 可能没有 unit_id/运费字段，不能拿缺失值当不匹配。
      && (gift?.unit_id == null || line?.unit_id == null
        || Number(gift.unit_id) === Number(line.unit_id))
      && (gift?.freight_unit_cents == null || line?.freight_unit_cents == null
        || Number(gift.freight_unit_cents) === Number(line.freight_unit_cents)))
    if (index < 0) return false
    legacyGifts.splice(index, 1)
    return true
  }
  return (Array.isArray(lines) ? lines : [])
    .filter(line => {
      if (!line?.gift) return true
      if (line?.row_key) return true
      // 有其它 rule_source 的是规则自动搭赠，应由规则重算而不是恢复成 items。
      if (line?.rule_source && line.rule_source !== 'manual') return false
      // 更早的快照可能连 rule_source 都没有；只有 0 元搭赠的留档才按 items 赠品恢复，
      // 避免把旧自动搭赠也恢复一遍。
      if (!line?.rule_source && line?.policy !== '0 元搭赠') return false
      return !takeLegacyGift(line)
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
    }))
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
