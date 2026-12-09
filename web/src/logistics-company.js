// 整单「物流公司」的选项状态与提交口径。抽成纯函数便于 node --test 直接断言：
// 档案接口不可用时页面仍要能开单，自提单不显示也不提交。
//
// 后端契约：
//   GET /api/logistics-companies[?refresh=1]
//   200 { options: [{ value, label }], fetched_at, stale, degraded }
// - stale: 用的是最近一次成功获取的物流公司档案；
// - degraded: 连不上智邦或 Bridge 未部署该接口，选项为空，不会 5xx 挡开单；
// - 请求失败或 options 为空时前端同样标记 degraded 并提示，允许不选。
//
// 提交口径：
// - 只有送货单带 logistics_company（整单一个值，名称即智邦 4023 的写入值）；
// - 自提不显示、不提交，后端也会清空；
// - 列表可用时送货必须选一个；值不在当前列表里要重新选择（后端同样 400）。

export const LOGISTICS_COMPANY_MAX_LENGTH = 50

/** 把接口返回的 options 规整成 { value, label }[]：去空、去重、label 缺省用 value。 */
export function normalizeLogisticsCompanies(options) {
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
 * 接口响应 → 页面状态。请求失败（error 非空）或 options 为空时标记 degraded：
 * 没有兜底选项，页面只提示可先不选，不阻断开单。
 */
export function logisticsCompaniesState(payload = null, { error = '' } = {}) {
  const options = normalizeLogisticsCompanies(payload?.options)
  const reason = typeof error === 'string' ? error.trim() : ''
  if (!options.length || reason) {
    return {
      options: [],
      degraded: true,
      stale: false,
      error: reason,
      fetchedAt: null,
    }
  }
  return {
    options,
    degraded: !!payload?.degraded,
    stale: !!payload?.stale,
    error: '',
    fetchedAt: typeof payload?.fetched_at === 'string' ? payload.fetched_at : null,
  }
}

/**
 * 下拉的候选值：已存值不在当前选项里时补一条旧值排在最前，
 * 让用户看到原值并主动重选，而不是被下拉静默改掉。
 * 档案还没加载或处于降级时只保留原值展示，不标「不在当前档案」（P2-5）。
 */
export function logisticsChoices(options, value = '', { loading = false, degraded = false } = {}) {
  const normalized = normalizeLogisticsCompanies(options)
  const stored = value == null ? '' : String(value).trim()
  if (!stored || normalized.some(option => option.value === stored)) return normalized
  if (loading || degraded || !normalized.length) {
    return [{ value: stored, label: stored, historical: false }, ...normalized]
  }
  return [{ value: stored, label: '旧值：' + stored + '（不在当前档案）', historical: true }, ...normalized]
}

/**
 * 整单物流公司的展示与校验状态：
 * - required: 列表可用（拿到了档案、非降级）时送货必须选；刷新期间沿用已有列表；
 * - missing: 必选但没选；
 * - invalid: 选了值但不在当前档案内，提交前要重新选择；
 * - hint: 给结算区/提交阻断用的中文原因。
 */
export function logisticsSelection({ value = '', options = [], degraded = false, loading = false } = {}) {
  const stored = value == null ? '' : String(value).trim()
  const normalized = normalizeLogisticsCompanies(options)
  // 首屏读取档案期间也要必选（P2-1）；只有降级或列表为空时放行。
  const required = !degraded && (loading || normalized.length > 0)
  const missing = required && !stored
  const tooLong = Array.from(stored).length > LOGISTICS_COMPANY_MAX_LENGTH
  // 列表未加载/降级时无法判断成员资格，只标长度问题（P2-5）。
  const unknown = !loading && !degraded && normalized.length > 0
    && !!stored && !normalized.some(option => option.value === stored)
  const invalid = tooLong || unknown
  return {
    value: stored,
    required,
    missing,
    invalid,
    hint: tooLong
      ? '物流公司名称不可超过 ' + LOGISTICS_COMPANY_MAX_LENGTH + ' 字，请重新选择'
      : missing
        ? (loading && !normalized.length ? '正在读取物流公司档案，请稍候' : '请选择物流公司')
        : unknown
          ? '物流公司「' + stored + '」不在智邦当前档案内，请重新选择'
          : '',
  }
}

/** 客户与配送信息里的物流公司提示：加载中 / 请求失败 / 降级 / 最近一次成功值。 */
export function logisticsNotice(status = {}) {
  if (status?.loading) {
    return { tone: 'loading', text: '正在读取智邦物流公司档案…', retry: false }
  }
  if (status?.error) {
    return {
      tone: 'error',
      text: '物流公司档案读取失败，可先不选继续开单：' + status.error + '。可点重试刷新。',
      retry: true,
    }
  }
  if (status?.degraded) {
    return {
      tone: 'degraded',
      text: '当前无法读取智邦物流公司档案，可先不选继续开单；恢复后可点重试刷新。',
      retry: true,
    }
  }
  if (status?.stale) {
    return { tone: 'stale', text: '使用的是最近一次成功获取的物流公司档案，可点重试刷新。', retry: true }
  }
  return { tone: '', text: '', retry: false }
}

/**
 * 请求体里的整单物流公司：自提或空值不提交（JSON 里整个键省略）。
 * 不截断超长值：截断会掩盖草稿里的脏值，交给 logisticsSelection 标 invalid 并提示（P2-4）。
 */
export function logisticsCompanyInput(delivery, value = '') {
  if (!delivery) return undefined
  const stored = value == null ? '' : String(value).trim()
  if (!stored) return undefined
  return stored
}
