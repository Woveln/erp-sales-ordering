export const FREIGHT_IMPORT_COLUMNS = ['customer_code', 'customer_name', 'product_code', 'product_name', 'unit_price']
const LEGACY_FREIGHT_KEYS = ['unit_id', 'unit_name', 'sale_unit', 'buy_unit_id', 'gift_unit_id', 'buy_unit_name', 'gift_unit_name']
const FREIGHT_STATUSES = ['new', 'update', 'unchanged', 'conflict', 'error']
const isPlainObject = value => value != null && typeof value === 'object' && !Array.isArray(value)
const hasNoLegacyFreightKeys = value => !value || (typeof value === 'object'
  && !LEGACY_FREIGHT_KEYS.some(key => Object.prototype.hasOwnProperty.call(value, key)))
const isValidFreightCents = value => Number.isSafeInteger(value) && value >= 0 && value <= 1_000_000

export function isValidFreightHeader(csv) {
  if (typeof csv !== 'string') return false
  const firstLine = csv.replace(/^\uFEFF/, '').split(/\r?\n/, 1)[0] ?? ''
  const columns = firstLine.split(',').map(column => column.trim())
  return columns.length === FREIGHT_IMPORT_COLUMNS.length
    && FREIGHT_IMPORT_COLUMNS.every((name, index) => columns[index] === name)
}

export function isValidFreightPreview(preview) {
  if (!isPlainObject(preview) || !hasNoLegacyFreightKeys(preview)) return false
  if (!isPlainObject(preview.summary) || !Number.isSafeInteger(preview.summary.total) || preview.summary.total < 0
    || !Number.isSafeInteger(preview.summary.error) || preview.summary.error < 0) return false
  if (!Array.isArray(preview.rows) || preview.rows.length !== preview.summary.total) return false
  return preview.rows.every(row => isPlainObject(row) && hasNoLegacyFreightKeys(row)
    && FREIGHT_STATUSES.includes(row.status)
    && (row.status === 'error'
      ? (row.unit_price_cents === null || row.unit_price_cents === undefined || isValidFreightCents(row.unit_price_cents))
      : isValidFreightCents(row.unit_price_cents)))
}

export function canConfirmFreight(preview) {
  return isValidFreightPreview(preview)
    && typeof preview.preview_token === 'string' && !!preview.preview_token.trim()
    && preview.summary.error === 0 && preview.rows.length > 0
    && preview.rows.every(row => row.status !== 'error')
}

/** The dialog and the page share this operation runner for both preview routes and final confirmation. */
export function createFreightImportOperation({ canRun, beforeCommit, acquire, onBusyChange }) {
  let pending = false
  return { isPending: () => pending,
    async run(phase, task) {
      if (pending || !canRun()) return false
      pending = true
      let release = null
      onBusyChange(true)
      try {
        if (!await beforeCommit() || !canRun()) return false
        release = acquire(phase)
        if (!release) return false
        return await task()
      } finally {
        pending = false
        release?.()
        onBusyChange(false)
      }
    } }
}

/** 预览行状态 → 中文标签与 badge 配色类（沿用 web/src/style.css 的 .badge 体系）。 */
const STATUS = {
  new: { label: '新增', tone: 'new' },
  update: { label: '更新', tone: 'update' },
  unchanged: { label: '无变化', tone: 'unchanged' },
  conflict: { label: '冲突', tone: 'conflict' },
  error: { label: '错误', tone: 'error' },
}

export function importStatusOf(status) {
  return STATUS[status] ?? { label: '未知状态', tone: 'unknown' }
}

export function importStatusLabel(status) {
  return importStatusOf(status).label
}

export function importStatusClass(status) {
  return 'badge freight-' + importStatusOf(status).tone
}

/** 档案没匹配上时用编号兜底，避免出现空白单元格让人不知道是哪一行。 */
function fallbackName(kind, code) {
  const value = String(code ?? '').trim()
  return value ? '未知' + kind + '（' + value + '）' : '未知' + kind
}

/**
 * 档案匹配上时名称与编号一起显示（名称 · 编号），只填名称也能看到对应编号；
 * 名称缺失才用编号兜底，两者都缺才显示「未知客户/商品」。
 */
function importRowLabel(kind, name, code) {
  const label = String(name ?? '').trim()
  const value = String(code ?? '').trim()
  if (label && value) return label + ' · ' + value
  if (label) return label
  return fallbackName(kind, value)
}

export function importRowCustomer(row) {
  return importRowLabel('客户', row?.customer_name, row?.customer_code)
}

export function importRowProduct(row) {
  return importRowLabel('商品', row?.product_name, row?.product_code)
}

/** 单价（元）：后端给整数分；缺值显示「—」，不显示 0.00 以免被读成免费。 */
export function importRowPrice(unitPriceCents) {
  return typeof unitPriceCents === 'number' && Number.isFinite(unitPriceCents)
    ? '¥' + (unitPriceCents / 100).toFixed(2)
    : '—'
}

export function importLineNumber(row) {
  const line = Number(row?.line)
  return Number.isInteger(line) && line > 0 ? '第 ' + line + ' 行' : '—'
}

/** 预览摘要：总数 + 五种状态计数。 */
export function importSummaryText(summary) {
  if (!summary) return ''
  const total = Number(summary.total) || 0
  const parts = ['new', 'update', 'unchanged', 'conflict', 'error']
    .map(status => importStatusLabel(status) + ' ' + (Number(summary[status]) || 0))
  return '共 ' + total + ' 行：' + parts.join('、')
}

/** 勾选框下方的说明：冲突行到底会跳过还是覆盖。 */
export function importSkipNote(overwrite, summary) {
  const conflicts = Number(summary?.conflict) || 0
  if (overwrite) {
    // 勾选覆盖后后端会把冲突行直接算成「更新」，所以文案要看 update 而不是 conflict。
    const updates = Number(summary?.update) || 0
    return updates > 0
      ? '已勾选覆盖：' + updates + ' 行会覆盖现有规则。'
      : '已勾选覆盖：有冲突的行会被覆盖。'
  }
  return conflicts > 0
    ? '未勾选覆盖：冲突的 ' + conflicts + ' 行会被跳过，现有规则不变。'
    : '未勾选覆盖：有冲突的行会被跳过。'
}

/** 确认结果摘要：新增/更新/跳过条数。 */
export function importResultText(result) {
  if (!result) return ''
  const created = Number(result.created) || 0
  const updated = Number(result.updated) || 0
  const skipped = Number(result.skipped) || 0
  return '导入完成：新增 ' + created + ' 条，更新 ' + updated + ' 条，跳过 ' + skipped + ' 条。'
}

export function importResultErrors(result) {
  return Array.isArray(result?.errors) ? result.errors : []
}

/** 没有 CSV 内容就没法预览，按钮据此禁用。 */
export function canPreviewImport(content) {
  return String(content ?? '').trim() !== ''
}

/** 冲突行在未勾选覆盖时灰显并标注会跳过（只影响展示，不改变提交内容）。 */
export function importRowSkipped(row, overwrite) {
  return row?.status === 'conflict' && !overwrite
}

export function importRowSkipNote() {
  return '未勾选覆盖，确认时会跳过'
}
