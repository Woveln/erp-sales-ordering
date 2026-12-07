import { manualTermsSummary } from './order-lines.js'

// Issue #17：开单页不再有「手工调价与搭赠」折叠面板。手改价和搭赠只能在添加商品弹窗里产生，
// 结算区只留一行只读摘要（影响行数）和本次审批原因；原因在提交前仍可编辑，不需要每行都填。
export function ManualTermsSummary({ value, disabled = false, onChange, compact = false }) {
  const summary = manualTermsSummary(value)
  if (!summary.total) return null
  return <div className="manual-summary" aria-label="手工调整摘要">
    <p className="manual-summary-line" role="status">
      <span className="manual-summary-tag">手工调整</span>
      <span>{summary.text}</span>
    </p>
    {!compact && <p className="muted">单价与搭赠只在添加商品弹窗里设置；要改价请移除该行后重新添加。</p>}
    <label>审批原因<input maxLength={200} value={value?.reason ?? ''} disabled={disabled}
      placeholder="手改单价或搭赠时必填"
      onChange={event => onChange({ ...value, reason: event.target.value })} /></label>
  </div>
}
