import { useEffect, useId, useRef, useState } from 'react'
import { guardedPolicyImport } from './policy-editor-state.js'
import { POLICY_ACCESS } from './session-refresh.js'
import './policy-import.css'

const maxFileBytes = 512 * 1024
const directoryHelp = '编号和名称任选其一。两列都填时须指向同一档案。编号不区分大小写，名称区分大小写。'
const windowHelp = '启用规则填「是」或「否」，留空表示启用。日期使用 YYYY-MM-DD，可留空。截止日当天有效。'

const importKinds = {
  category: {
    title: '客户类别返利',
    columns: ['category', 'rate_percent', 'enabled', 'starts_on', 'ends_on'],
    examples: [{ title: '客户类别', fields: [['客户类别标识', '模拟类别'], ['返利比例（%）', '2.50']] }],
    scope: '按文件中的客户类别更新规则。',
    instructions: [
      '列顺序为客户类别标识、返利比例（%）、启用状态、生效日、截止日。',
      '比例填 2.50 表示 2.5%。启用状态填 1 或 0，留空表示启用。日期使用 YYYY-MM-DD，可留空。',
    ],
  },
  product: {
    title: '商品默认搭赠',
    columns: ['product_code', 'product_name', 'buy_quantity', 'gift_product_code',
      'gift_product_name', 'gift_quantity', 'label', 'repeat', 'max_uses', 'enabled',
      'starts_on', 'ends_on'],
    examples: [{ title: '商品默认搭赠', fields: [['销售商品编号', 'DEMO-P01'], ['买入门槛', '10'],
      ['赠品商品编号', 'DEMO-P02'], ['赠送数量', '2'], ['规则名称', '模拟满 10 赠 2']] }],
    scope: '按销售商品替换整组搭赠档位。请在文件中填齐要保留的档位。',
    instructions: [
      '列顺序为销售商品编号、销售商品名称、买入门槛、赠品商品编号、赠品商品名称、赠送数量、规则名称、循环赠送、最多触发次数、启用状态、生效日、截止日。',
      '销售商品和赠品商品各有编号、名称两列，填写其中一列即可；两列都填时必须指向同一商品，否则整批拒绝。编号不区分大小写，名称区分大小写。',
      '循环赠送填 1，达标只赠一次填 0 或留空。最多触发次数仅循环赠送时可填。启用状态填 1 或 0，留空表示启用。日期使用 YYYY-MM-DD，可留空。',
      '每档一行。同一销售商品的各档必须使用相同的启用状态和日期。',
    ],
  },
  rebate: {
    title: '客户商品返利',
    columns: ['customer_code', 'customer_name', 'product_code', 'product_name',
      'rebate_type', 'method', 'value'],
    examples: [{ title: '客户商品返利', fields: [['客户编号', 'DEMO-C01'], ['销售商品编号', 'DEMO-P01'],
      ['返利种类', '正常返利'], ['返利方式', '销售单位定额'], ['返利值', '1.20']] }],
    scope: '按客户、商品和返利种类更新规则。',
    instructions: [
      '列顺序为客户编号、客户名称、销售商品编号、销售商品名称、已配置的返利种类名称、返利方式、返利值。每种返利填写一行。',
      '客户和商品各有编号、名称两列，填写其中一列即可；两列都填时必须指向同一对象，否则整批拒绝。编号不区分大小写，名称区分大小写。',
      '返利方式填「成交额比例」或「销售单位定额」。对应返利值分别以百分比（如 2.50）或元（如 1.20）填写。',
    ],
  },
  'rebate-rules': {
    title: '返利规则',
    columns: ['适用范围', '客户类别', '客户编号', '客户名称', '销售商品编号', '销售商品名称',
      '返利种类', '返利方式', '返利值', '启用规则', '生效日', '截止日'],
    examples: [
      { title: '客户类别', fields: [['客户类别', '模拟类别'], ['返利种类', '正常返利'],
        ['返利方式', '成交额比例'], ['返利值', '2.50']] },
      { title: '客户全部商品', fields: [['客户编号', 'DEMO-C01'], ['返利种类', '正常返利'],
        ['返利方式', '成交额比例'], ['返利值', '3.00']] },
      { title: '客户指定商品', fields: [['客户编号', 'DEMO-C01'], ['销售商品编号', 'DEMO-P01'],
        ['返利种类', '正常返利'], ['返利方式', '销售单位定额'], ['返利值', '1.20']] },
    ],
    scope: '按客户类别、客户全部商品或客户指定商品更新规则。客户指定商品的导入规则适用全部单位。',
    overwrite: '相同范围、客户类别或客户、商品和返利种类的现有规则会被覆盖。同一规则在文件中只能填写一行。',
    instructions: [
      directoryHelp,
      '客户类别只填类别，客户全部商品只填客户，客户指定商品须填写客户与销售商品。用不到的类别和档案列留空。',
      '返利种类填「返利种类管理」中已有的名称。客户类别与客户全部商品只支持「正常返利」。',
      '成交额比例按百分比填数字，如 2.50 表示 2.5%。销售单位定额仅用于客户指定商品，按每销售单位的金额（元）填写。返利值最多保留两位小数。',
      windowHelp,
    ],
    countUnit: '行',
  },
  'gift-rules': {
    title: '搭赠规则',
    columns: ['适用范围', '客户编号', '客户名称', '销售商品编号', '销售商品名称', '自动搭赠安排',
      '买入门槛', '赠品商品编号', '赠品商品名称', '每档赠送数量', '规则名称', '赠送方式',
      '单订单最多触发次数', '启用规则', '生效日', '截止日'],
    examples: [
      { title: '所有客户', fields: [['销售商品编号', 'DEMO-P01'], ['自动搭赠安排', '按本页档位赠送'],
        ['买入门槛', '10'], ['赠品商品编号', 'DEMO-P02'], ['每档赠送数量', '2'],
        ['规则名称', '模拟满 10 赠 2'], ['赠送方式', '每满门槛赠一次'], ['单订单最多触发次数', '3']] },
      { title: '指定客户', fields: [['客户编号', 'DEMO-C01'], ['销售商品编号', 'DEMO-P01'],
        ['自动搭赠安排', '不自动搭赠']] },
    ],
    scope: '按「所有客户 + 销售商品」或「指定客户 + 销售商品」更新规则。',
    overwrite: '同一范围、客户和销售商品的整组档位会被替换。请在文件中填齐要保留的档位。已有拆分搭赠的规则需在对应页面编辑。',
    instructions: [
      directoryHelp,
      '销售商品每行必填。「所有客户」的客户编号和名称留空。「指定客户」需要填写客户编号或名称。',
      '选择「不自动搭赠」时，同一组只填一行，从买入门槛到单订单最多触发次数的列全部留空。',
      '每档一行，同组最多 25 档，买入门槛不能重复。组内安排、启用状态和生效区间须一致。',
      '买入门槛和每档赠送数量填 1 至 100000 的整数，规则名称填 1 至 120 个字符。赠送方式填「每满门槛赠一次」或「达标只赠一次」，仅前者可填写单订单最多触发次数（1 至 100000，留空表示不限）。',
      windowHelp,
    ],
    countUnit: '组',
    countHelp: '同一范围、客户及销售商品的多行搭赠档位计为一组。',
  },
}

function ImportExamples({ config }) {
  return <details className="policy-import-details">
    <summary>填写示例与字段说明</summary>
    <div className="policy-import-examples">
      <p className="muted">{config.countUnit ? '将示例标题填入「适用范围」。' : ''}示例使用虚构档案，请换成实际编号或名称。</p>
      {config.examples.map(example => <section className="policy-import-example" key={example.title}>
        <h4>{example.title}</h4>
        <dl>{example.fields.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
      </section>)}
      <ul>{config.instructions.map(instruction => <li key={instruction}>{instruction}</li>)}</ul>
    </div>
  </details>
}

export function importRequestError(error) {
  const message = error.message
  const row = /^CSV 第 (\d+) 行：/.exec(message)
  if (error.status >= 400 && error.status < 500 && ![408, 499].includes(error.status)) {
    return {
      type: 'rejected', title: row ? `第 ${row[1]} 行需要修正` : '导入失败',
      message: row ? message.slice(row[0].length) : message,
      help: row
        ? '本批未写入。行号包含表头，请按提示修正该行，保存 CSV 后重新选择文件并提交。'
        : '本批未写入。请按上方提示处理后重试。修改文件后请重新选择。',
    }
  }
  return { type: 'uncertain', title: '导入结果待核对', message,
    help: '请关闭窗口并核对已保存的规则，再决定是否重新导入。' }
}

export function PolicyImport({ kind, api, onImported, showNotice = true,
  beforeOpen = async () => true, beforeCommit = async () => true, disabled = false,
  onBusyChange, acquire = () => () => {} }) {
  const config = importKinds[kind]
  const id = useId()
  const dialog = useRef(null)
  const fileInput = useRef(null)
  const feedbackPanel = useRef(null)
  const [file, setFile] = useState(null)
  const [busy, setBusy] = useState(false)
  const [feedback, setFeedback] = useState(null)
  const [notice, setNotice] = useState('')
  const current = useRef(null)
  const pending = useRef(false)
  const opening = useRef(false)
  const alive = useRef(true)
  current.current = { beforeOpen, beforeCommit, disabled, onImported }
  useEffect(() => {
    alive.current = true
    return () => { alive.current = false }
  }, [])
  useEffect(() => {
    if (!busy && feedback) feedbackPanel.current?.focus()
  }, [busy, feedback])

  const finished = feedback?.type === 'success' || feedback?.type === 'uncertain'
  const locked = busy || disabled || finished

  async function open() {
    if (opening.current || pending.current || current.current.disabled || dialog.current?.open) return
    opening.current = true
    try {
      if (!await current.current.beforeOpen() || !alive.current) return
      setNotice('')
      dialog.current.showModal()
    } finally {
      opening.current = false
    }
  }

  function downloadTemplate() {
    const csv = new Blob(['\uFEFF', config.columns.join(','), '\r\n'], { type: 'text/csv;charset=utf-8' })
    const url = URL.createObjectURL(csv)
    const link = document.createElement('a')
    link.href = url
    link.download = config.title + '导入模板.csv'
    link.click()
    setTimeout(() => URL.revokeObjectURL(url), 0)
  }

  function selectFile(event) {
    const selected = event.target.files[0]
    if (!selected) return
    setFile(selected)
    event.target.value = ''
    setFeedback(selected.size > maxFileBytes ? { type: 'local', title: '文件超过 512 KB',
      help: '请将规则拆成较小的 CSV 文件后重新选择。' } : null)
  }

  async function submit(event) {
    event.preventDefault()
    if (pending.current || current.current.disabled || finished || !file || file.size > maxFileBytes) return
    pending.current = true
    setBusy(true)
    setFeedback(null)
    onBusyChange?.(true)
    try {
      const submitted = await guardedPolicyImport({
        guard: async () => alive.current && !current.current.disabled && await current.current.beforeCommit(),
        readFile: async () => {
          let buffer
          try { buffer = await file.arrayBuffer() }
          catch { throw new Error('请确认文件仍可读取，然后重新选择文件。') }
          try { return new TextDecoder('utf-8', { fatal: true }).decode(buffer) }
          catch { throw new Error('请将文件另存为 CSV UTF-8（逗号分隔），然后重新选择。') }
        }, acquire,
        commit: async csv => {
          let count
          try {
            ({ count } = await api('/admin/policy-import/' + kind, { csv }, 'POST', POLICY_ACCESS))
            if (!Number.isInteger(count) || count < 0) throw new Error('服务未返回有效的导入数量。')
          } catch (error) {
            if (alive.current) setFeedback(importRequestError(error))
            return true
          }
          if (!alive.current) return true
          const title = `已导入 ${count} ${config.countUnit ?? '条'}${config.title}`
          setNotice(title + '。')
          setFeedback({ type: 'success', title, help: config.countHelp })
          try { await current.current.onImported?.() }
          catch {
            if (alive.current) setFeedback({ type: 'success', title, message: config.countHelp,
              help: '规则已写入，列表刷新失败。关闭窗口后请重新读取规则。' })
          }
          return true
        },
      })
      if (!submitted && alive.current) setFeedback({ type: 'local', title: '未提交导入',
        help: '处理完当前规则操作后，可以再次提交所选文件。' })
    } catch (err) {
      if (alive.current) setFeedback({ type: 'local', title: '未提交导入', help: err.message })
    } finally {
      pending.current = false
      if (alive.current) setBusy(false)
      onBusyChange?.(false)
    }
  }

  return <div>
    <button className="button secondary" type="button" disabled={busy || disabled} onClick={open}>{`批量导入${config.title}`}</button>
    {showNotice && notice && <p className="inline-alert success" role="status">{notice}</p>}
    <dialog ref={dialog} className="rule-dialog policy-import-dialog" aria-labelledby={`${id}-title`}
      onCancel={event => { if (pending.current) event.preventDefault() }} onClose={() => {
        setFile(null)
        setFeedback(null)
      }}>
      <header className="policy-import-header">
        <h2 id={`${id}-title`}>{`批量导入${config.title}`}</h2>
        <button className="icon-button" type="button" aria-label="关闭批量导入" disabled={busy}
          onClick={() => { if (!pending.current) dialog.current.close() }}>×</button>
      </header>
      <form className="policy-import-form" onSubmit={submit}>
        <div className="policy-import-body">
          <section className="policy-import-section">
            <h3>准备 CSV</h3>
            <p className="muted">使用本模板填写{config.title}，保留表头和列顺序。</p>
            <button className="button secondary" type="button" disabled={busy || disabled}
              onClick={downloadTemplate}>{`下载${config.title}模板`}</button>
            <ImportExamples config={config} />
          </section>
          <div className="policy-import-upload">
            <section className="policy-import-section">
              <h3>导入文件</h3>
              <div className="policy-import-file">
                <button className="button secondary" type="button" disabled={locked} aria-describedby={`${id}-file`}
                  onClick={() => fileInput.current.click()}>{file ? '更换文件' : '选择 CSV 文件'}</button>
                <input ref={fileInput} hidden type="file" accept=".csv,text/csv" aria-label="CSV 文件"
                  disabled={locked} onChange={selectFile} />
                <span id={`${id}-file`} className={file ? '' : 'muted'} aria-live="polite">{file?.name ?? '尚未选择文件'}</span>
              </div>
              <p className="muted">CSV UTF-8（逗号分隔），最大 512 KB，每批最多 1000 行。</p>
            </section>
            <section className="policy-import-impact" aria-labelledby={`${id}-impact`}>
              <h3 id={`${id}-impact`}>影响范围与覆盖</h3>
              <p>{config.scope}</p>
              {config.overwrite && <p>{config.overwrite}</p>}
              <p><strong>提交将校验并写入规则。</strong> 任一行校验失败，整批撤销。</p>
            </section>
            {feedback && <div ref={feedbackPanel} tabIndex={-1}
              className={`inline-alert ${feedback.type === 'success' ? 'success' : 'error'}`}
              role={feedback.type === 'success' ? 'status' : 'alert'}>
              <h3>{feedback.title}</h3>
              {feedback.message && <p>{feedback.message}</p>}
              {feedback.help && <p>{feedback.help}</p>}
            </div>}
          </div>
        </div>
        <footer className="policy-import-footer">
          {busy && <span className="muted" role="status">正在处理导入，请稍候…</span>}
          {finished
            ? <button className="button primary" type="button" disabled={busy}
              onClick={() => { if (!pending.current) dialog.current.close() }}>关闭</button>
            : <>
              <button className="button secondary" type="button" disabled={busy}
                onClick={() => { if (!pending.current) dialog.current.close() }}>取消</button>
              <button className="button primary" type="submit" aria-describedby={`${id}-impact`}
                disabled={locked || !file || file.size > maxFileBytes}>{`导入并更新${config.title}`}</button>
            </>}
        </footer>
      </form>
    </dialog>
  </div>
}
