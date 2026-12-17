import { useEffect, useRef, useState } from 'react'
import {
  canConfirmFreight, canPreviewImport, createFreightImportOperation, importLineNumber, importResultErrors, importResultText, importRowCustomer,
  importRowPrice, importRowProduct, importRowSkipNote, importRowSkipped, importSkipNote,
  importStatusClass, importStatusLabel, importSummaryText, isValidFreightHeader, isValidFreightPreview,
} from './freight-import.js'
import { POLICY_ACCESS } from './session-refresh.js'
import { isPolicySchemaConflict, policySchemaConflictMessage } from './policy-schema.js'
import { attachDialogBackdropFallback } from './dialog-backdrop.js'

const previewPath = '/admin/freight/import/preview'
const confirmPath = '/admin/freight/import/confirm'
const templatePath = '/admin/freight/import/template'
const TEMPLATE_FILE = '客户商品运费规则模板.csv'

/**
 * 运费规则批量导入（Issue #30）：下载模板 → 选择文件或粘贴 CSV → 预览 → 勾选是否覆盖冲突 → 确认导入。
 * 所有金额解析与档案匹配都在后端完成，这里只负责把 content 原样提交并展示结果。
 */
export function FreightImportDialog({ open, onClose, api, sessionFetch, onImported, disabled = false,
  beforeCommit = async () => true, acquire = () => () => {}, onBusyChange }) {
  const ref = useRef(null)
  const bodyRef = useRef(null)
  const fileRef = useRef(null)
  const previewRef = useRef(null)
  const [fileName, setFileName] = useState('')
  const [content, setContent] = useState('')
  const [preview, setPreview] = useState(null)
  const [overwrite, setOverwrite] = useState(false)
  const [result, setResult] = useState(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [templateNote, setTemplateNote] = useState('')
  // 每次预览请求领一张号；关闭弹窗或发起新请求都会作废旧号，
  // 晚到的响应既不能写回预览，也不能把 busy 留在 true 上锁死控件。
  const requestRef = useRef(0)
  const current = useRef(null)
  const alive = useRef(true)
  current.current = { open, disabled, busy, beforeCommit, onImported, acquire, onBusyChange }
  const [operation] = useState(() => createFreightImportOperation({
    canRun: () => alive.current && current.current.open && !current.current.disabled,
    beforeCommit: () => current.current.beforeCommit(), acquire: phase => current.current.acquire(phase),
    onBusyChange: next => { if (alive.current) setBusy(next); current.current.onBusyChange?.(next) },
  }))
  useEffect(() => () => { alive.current = false; requestRef.current += 1 }, [])
  const requestClose = () => { if (!operation.isPending() && !busy) ref.current?.close() }

  useEffect(() => {
    const node = ref.current
    if (!node) return
    if (open) {
      if (!node.open) node.showModal()
      return attachDialogBackdropFallback(node, () => !current.current.busy && !operation.isPending())
    }
    if (node.open && !operation.isPending()) node.close()
  }, [open])

  // 预览出现在弹窗滚动区下方，出结果后把滚动区定位到预览段落，否则只能看到表头。
  useEffect(() => {
    const body = bodyRef.current
    const node = previewRef.current
    if (!preview || !body || !node) return
    body.scrollTop = node.getBoundingClientRect().top - body.getBoundingClientRect().top + body.scrollTop
  }, [preview])

  // 每次关闭都从干净状态开始：上次的预览和结果不能带到下一次导入。
  // 同时作废在途请求并解锁——关窗时若正好有一次预览在飞，busy 会一直留着把控件禁用。
  useEffect(() => {
    if (open) return
    requestRef.current += 1
    setBusy(false)
    setFileName(''); setContent(''); setPreview(null); setOverwrite(false)
    setResult(null); setError(''); setTemplateNote('')
  }, [open])

  async function downloadTemplate() {
    if (!sessionFetch) { setError('当前页面没有配置文件下载通道，请刷新后重试。'); return }
    setBusy(true); setError(''); setTemplateNote('')
    try {
      const response = await sessionFetch(templatePath, POLICY_ACCESS)
      if (!response.ok) throw new Error('模板下载失败（' + response.status + '）')
      const text = await response.text()
      if (!isValidFreightHeader(text)) throw new Error('服务返回的运费模板表头不是当前 5 列格式，请确认页面与服务版本一致后重试。')
      const url = URL.createObjectURL(new Blob([text], { type: 'text/csv;charset=utf-8' }))
      const link = document.createElement('a')
      link.href = url
      link.download = TEMPLATE_FILE
      link.click()
      URL.revokeObjectURL(url)
      setTemplateNote('模板已开始下载，可用 Excel 打开填写；单价按元填写，最多两位小数。')
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  async function pickFile(event) {
    const file = event.target.files?.[0]
    if (!file || operation.isPending() || current.current.disabled) return
    const ticket = ++requestRef.current
    setBusy(true); setError(''); setResult(null); setPreview(null)
    try {
      const text = await file.text()
      if (ticket !== requestRef.current || !alive.current || current.current.disabled) return
      setFileName(file.name)
      setContent(text)
    } catch (err) { setError('读取文件失败：' + err.message) }
    finally { setBusy(false) }
  }

  async function runPreview(nextOverwrite = overwrite) {
    if (busy) return
    if (!canPreviewImport(content)) { setError('请先选择 CSV 文件或粘贴内容'); return }
    await operation.run('previewing', async () => {
      const ticket = ++requestRef.current
      setOverwrite(nextOverwrite); setError(''); setResult(null)
      try {
        const next = await api(previewPath, { content, overwrite: nextOverwrite }, 'POST', POLICY_ACCESS)
        if (ticket !== requestRef.current || !alive.current) return
        if (!isValidFreightPreview(next)) {
          setPreview(null)
          setError('无法核对运费预检结果。请确认页面与服务版本一致后重新预览。')
          return
        }
        setPreview(next)
      } catch (err) {
        if (ticket !== requestRef.current || !alive.current) return
        setPreview(null); setError(err.message)
      }
    })
  }

  async function runConfirm() {
    if (busy) return
    if (!canConfirmFreight(preview)) { setError('请先预览，确认无误后再导入'); return }
    await operation.run('importing', async () => {
      const ticket = ++requestRef.current
      setError('')
      try {
        const done = await api(confirmPath, { content, overwrite, preview_token: preview.preview_token }, 'POST', POLICY_ACCESS)
        if (ticket !== requestRef.current || !alive.current) return
        setResult(done)
        setPreview(null)
        await current.current.onImported?.()
      } catch (err) {
        if (ticket !== requestRef.current || !alive.current) return
        setPreview(null)
        setError(isPolicySchemaConflict(err)
          ? policySchemaConflictMessage(err)
          : err.status ? err.message : err.message + '；结果不明，请先核对规则，勿重复导入。')
      }
    })
  }

  function clearAll() {
    setContent(''); setFileName(''); setPreview(null); setResult(null); setError(''); setTemplateNote('')
    // 原生 file input 不会随受控 state 复位，不清掉会让人以为还在用上一份文件。
    if (fileRef.current) fileRef.current.value = ''
    // 「重新开始」回到默认口径：不能把上一次的覆盖选择带进下一次导入。
    setOverwrite(false)
  }

  // 覆盖开关直接调用同一持闩预览入口，不用 effect 绕过页面操作登记。

  const rows = Array.isArray(preview?.rows) ? preview.rows : []
  const summary = preview?.summary ?? null
  const resultErrors = importResultErrors(result)

  return <dialog className="order-dialog freight-import" ref={ref} aria-labelledby="freight-import-title"
    closedby={busy ? 'none' : 'any'} onCancel={event => { if (busy || operation.isPending()) event.preventDefault() }}
    onClose={() => { if (!operation.isPending()) onClose?.() }}>
    <div className="order-dialog-head">
      <div className="order-dialog-heading">
        <h1 id="freight-import-title">批量导入运费规则</h1>
        <span className="muted">每个客户商品一行，按商品主单位计费，编号与名称二选一</span>
      </div>
      <button type="button" className="icon-button order-dialog-close" aria-label="关闭批量导入"
        disabled={busy} onClick={requestClose}>
        <svg width="19" height="19" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55"
          strokeLinecap="round" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18" /></svg>
      </button>
    </div>
    <div className="order-dialog-body freight-import-body" ref={bodyRef}>
      <section className="freight-import-step">
        <h2>1. 下载模板</h2>
        <p className="muted">模板固定五列表头 <code>customer_code,customer_name,product_code,product_name,unit_price</code>，
          客户与商品「编号」和「名称」二选一：只填编号、只填名称都可以，两列都填时必须指向同一条智邦档案；
          单价按每商品主单位的元填写（最多两位小数），旧的含单位模板不可使用。有错误行时整批不写入。</p>
        <div className="rule-actions">
          <button className="button secondary" type="button" disabled={busy || disabled}
            onClick={downloadTemplate}>下载 CSV 模板</button>
        </div>
        {templateNote && <p className="muted" role="status">{templateNote}</p>}
      </section>

      <section className="freight-import-step">
        <h2>2. 选择文件或粘贴内容</h2>
        <div className="freight-import-inputs">
          <label>CSV 文件<input ref={fileRef} type="file" accept=".csv,text/csv" disabled={busy || disabled}
            onChange={pickFile} /></label>
          <label>或直接粘贴 CSV 内容<textarea rows={6} value={content} disabled={busy || disabled}
            placeholder={'customer_code,customer_name,product_code,product_name,unit_price\nKH001,,DEMO-001,,0.09'}
            onChange={event => { setContent(event.target.value); setPreview(null); setResult(null) }} /></label>
        </div>
        {fileName && <p className="muted" role="status">已读取文件：{fileName}</p>}
        <div className="rule-actions">
          <button className="button primary" type="button" disabled={busy || disabled || !canPreviewImport(content)}
            onClick={() => runPreview()}>预览</button>
          <button className="button secondary" type="button" disabled={busy || disabled || !content}
            onClick={clearAll}>清空</button>
        </div>
      </section>

      {preview && <div ref={previewRef}>
        <FreightImportPreview rows={rows} summary={summary} overwrite={overwrite} confirmable={canConfirmFreight(preview)}
          busy={busy} disabled={disabled} onToggleOverwrite={runPreview} onConfirm={runConfirm} />
      </div>}

      {result && <section className="freight-import-step">
        <h2>导入结果</h2>
        <p role="status">{importResultText(result)}</p>
        {resultErrors.length > 0 && <div className="table-scroll freight-import-table" role="region" aria-label="导入失败的行">
          <table><thead><tr><th scope="col">行号</th><th scope="col">原因</th></tr></thead>
            <tbody>{resultErrors.map((item, index) => <tr key={index}>
              <td>{importLineNumber(item)}</td><td>{item.message || '—'}</td>
            </tr>)}</tbody></table>
        </div>}
      </section>}

      {error && <p className="error" role="alert">{error}</p>}
    </div>
    <div className="order-dialog-foot">
      <button type="button" className="button secondary" disabled={busy} onClick={requestClose}>关闭</button>
      {!!content && <button type="button" className="button secondary" disabled={busy || disabled}
        onClick={clearAll}>重新开始</button>}
    </div>
  </dialog>
}

/**
 * 预览段落单独导出，SSR 冒烟可以直接渲染固定数据，不必驱动弹窗内部状态。
 * 只做展示：勾选覆盖与确认导入通过回调交给 FreightImportDialog。
 */
export function FreightImportPreview({ rows = [], summary = null, overwrite = false, busy = false, confirmable = false,
  disabled = false, onToggleOverwrite = () => {}, onConfirm = () => {} }) {
  return <section className="freight-import-step">
    <h2>3. 预览与确认</h2>
    <p className="muted" role="status">{importSummaryText(summary)}</p>
    <label className="freight-import-overwrite">
      <input type="checkbox" checked={overwrite} disabled={busy || disabled}
        onChange={event => onToggleOverwrite(event.target.checked)} />
      <span>覆盖已存在的规则（冲突行会被覆盖）</span>
    </label>
    <p className="muted">{importSkipNote(overwrite, summary)}</p>
    <div className="table-scroll freight-import-table" role="region" aria-label="导入预览" tabIndex={0}>
      <table><thead><tr>
        <th scope="col">行号</th><th scope="col">客户</th><th scope="col">商品</th><th scope="col">计量口径</th>
        <th scope="col" className="numeric">单价（元）</th><th scope="col">状态</th><th scope="col">说明</th>
      </tr></thead>
      <tbody>{!rows.length && <tr><td colSpan={7} className="report-empty">这份 CSV 没有可预览的数据行。</td></tr>}
        {rows.map((row, index) => {
          const skipped = importRowSkipped(row, overwrite)
          return <tr key={(row.line ?? 'row') + '-' + index} className={skipped ? 'is-skipped' : undefined}>
            <td>{importLineNumber(row)}</td>
            <td>{importRowCustomer(row)}</td>
            <td>{importRowProduct(row)}</td>
            <td>{row.main_unit_name || '商品主单位'}</td>
            <td className="numeric">{importRowPrice(row.unit_price_cents)}</td>
            <td><span className={importStatusClass(row.status)}>{importStatusLabel(row.status)}</span></td>
            <td>{row.message || (skipped ? importRowSkipNote() : '—')}</td>
          </tr>
        })}</tbody></table>
    </div>
    <div className="rule-actions">
      <button className="button primary" type="button" disabled={busy || disabled || !confirmable}
        onClick={() => onConfirm()}>确认导入</button>
    </div>
  </section>
}
