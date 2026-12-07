// 运费规则批量导入（Issue #30）：CSV 表头 customer_code,customer_name,product_code,product_name,unit_price，
// 客户与商品各可用编号或名称定位（二选一）。
// 前后端都按「客户编号 × 商品编号」匹配档案，这里只做状态映射、文案拼装与兜底名称，
// 金额一律用后端给的整数分展示，前端不自己乘除。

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

export function importRowCustomer(row) {
  const name = String(row?.customer_name ?? '').trim()
  return name || fallbackName('客户', row?.customer_code)
}

export function importRowProduct(row) {
  const name = String(row?.product_name ?? '').trim()
  return name || fallbackName('商品', row?.product_code)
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
  if (overwrite) return '已勾选覆盖：冲突的 ' + conflicts + ' 行会覆盖现有规则。'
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
