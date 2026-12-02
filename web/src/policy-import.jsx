import { useRef, useState } from 'react'

const importKinds = {
  category: {
    title: '客户类别返利',
    columns: ['category', 'rate_percent', 'enabled', 'starts_on', 'ends_on'],
    instructions: [
      '列顺序为客户类别标识、返利比例（%）、启用状态、生效日、截止日。',
      '比例填 2.50 表示 2.5%。启用状态填 1 或 0，留空表示启用。日期使用 YYYY-MM-DD，可留空。',
      '同一类别的现有规则会更新。',
    ],
  },
  product: {
    title: '商品默认搭赠',
    columns: ['product_id', 'buy_quantity', 'gift_product_id', 'gift_quantity', 'label',
      'repeat', 'max_uses', 'enabled', 'starts_on', 'ends_on'],
    instructions: [
      '列顺序为销售商品 ID、买入门槛、赠品 ID、赠送数量、规则名称、循环赠送、最多触发次数、启用状态、生效日、截止日。',
      '循环赠送填 1，达标只赠一次填 0 或留空。最多触发次数仅循环赠送时可填。启用状态填 1 或 0，留空表示启用。日期使用 YYYY-MM-DD，可留空。',
      '每档一行。同一销售商品的各档必须使用相同的启用状态和日期，导入时会替换该商品的整组搭赠档位。',
    ],
  },
  rebate: {
    title: '客户商品返利',
    columns: ['customer_id', 'product_id', 'rebate_type', 'method', 'value'],
    instructions: [
      '列顺序为客户 ID、销售商品 ID、已配置的返利种类名称、返利方式、返利值。每种返利填写一行。',
      '返利方式填「成交额比例」或「销售单位定额」。对应返利值分别以百分比（如 2.50）或元（如 1.20）填写。',
      '导入会更新相同客户、商品及返利种类的设置。',
    ],
  },
}

export function PolicyImport({ kind, api, onImported }) {
  const config = importKinds[kind]
  const dialog = useRef(null)
  const form = useRef(null)
  const [file, setFile] = useState(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  function downloadTemplate() {
    const csv = new Blob(['\uFEFF', config.columns.join(','), '\r\n'], { type: 'text/csv;charset=utf-8' })
    const url = URL.createObjectURL(csv)
    const link = document.createElement('a')
    link.href = url
    link.download = config.title + '导入模板.csv'
    link.click()
    setTimeout(() => URL.revokeObjectURL(url), 0)
  }

  async function submit(event) {
    event.preventDefault()
    if (busy || !file) return
    setError('')
    if (file.size > 512 * 1024) {
      setError('CSV 文件最大 512 KB')
      return
    }
    setBusy(true)
    try {
      const buffer = await file.arrayBuffer()
      let csv
      try {
        csv = new TextDecoder('utf-8', { fatal: true }).decode(buffer)
      } catch {
        throw new Error('请将文件另存为 CSV UTF-8（逗号分隔）后重试')
      }
      const { count } = await api('/admin/policy-import/' + kind, { csv })
      setNotice(`已导入 ${count} 条${config.title}规则。`)
      dialog.current.close()
      onImported()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return <div>
    <button className="button secondary" type="button" onClick={() => {
      setNotice('')
      dialog.current.showModal()
    }}>批量导入{config.title}</button>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    <dialog ref={dialog} className="rule-dialog" aria-label={`批量导入${config.title}`}
      onCancel={event => { if (busy) event.preventDefault() }} onClose={() => {
        form.current.reset()
        setFile(null)
        setError('')
      }}>
      <div className="rule-dialog-card">
        <div className="rule-dialog-head"><h2>批量导入{config.title}</h2>
          <button className="icon-button" type="button" aria-label="关闭" disabled={busy}
            onClick={() => dialog.current.close()}>×</button>
        </div>
        {config.instructions.map(instruction => <p className="muted" key={instruction}>{instruction}</p>)}
        <p className="muted">请选择 UTF-8 编码的 CSV，每批最多 1000 行。任一行校验失败时，整批导入会撤销。</p>
        <form ref={form} onSubmit={submit}>
          <fieldset disabled={busy}>
            <label>CSV 文件<input required type="file" accept=".csv,text/csv"
              onChange={event => { setFile(event.target.files[0] ?? null); setError('') }} /></label>
            {error && <p className="error" role="alert">{error}</p>}
            <div className="rule-actions">
              <button className="button secondary" type="button" onClick={downloadTemplate}>下载 CSV 模板</button>
              <button className="button primary" type="submit" disabled={!file}>{busy ? '导入中…' : '导入并更新规则'}</button>
            </div>
          </fieldset>
        </form>
      </div>
    </dialog>
  </div>
}
