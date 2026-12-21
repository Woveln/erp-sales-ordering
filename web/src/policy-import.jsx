import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { guardedPolicyImport } from './policy-editor-state.js'
import { POLICY_ACCESS } from './session-refresh.js'
import { isPolicySchemaConflict, policySchemaConflictMessage } from './policy-schema.js'
import {
  canConfirmPolicyPreview, closePolicyBatch, combinedPolicyKind, confirmPolicyImport, policyBatchId, policyBatchStorage,
  isPolicyXlsx, policyFileError, previewPolicyImport, queryPolicyBatch, readCombinedPolicyFile, readCombinedPolicyTemplate,
  readCombinedPolicyXlsxTemplate, readPolicyCsv,
} from './policy-import-batch.js'
import { combinedReviewRows, CustomerPolicyImportReview, PolicyImportCounts, PolicyImportIssues, PolicyImportReview } from './policy-import-review.jsx'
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
      ['返利种类', '正常返利'], ['返利方式', '主单位定额'], ['返利值', '1.20']] }],
    scope: '按客户、商品和返利种类更新规则。',
    instructions: [
      '列顺序为客户编号、客户名称、销售商品编号、销售商品名称、已配置的返利种类名称、返利方式、返利值。每种返利填写一行。',
      '客户和商品各有编号、名称两列，填写其中一列即可；两列都填时必须指向同一对象，否则整批拒绝。编号不区分大小写，名称区分大小写。',
      '返利方式填「成交额比例」或「主单位定额」。对应返利值分别以百分比（如 2.50）或每商品主单位金额（元，如 1.20）填写。',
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
        ['返利种类', '正常返利'], ['返利方式', '主单位定额'], ['返利值', '1.20']] },
    ],
    scope: '按客户类别、客户全部商品或客户指定商品更新规则。定额统一按商品主单位精确换算。',
    overwrite: '相同范围、客户类别或客户、商品和返利种类的现有规则会被覆盖。同一规则在文件中只能填写一行。',
    instructions: [
      directoryHelp,
      '客户类别只填类别，客户全部商品只填客户，客户指定商品须填写客户与销售商品。用不到的类别和档案列留空。',
      '返利种类填「返利种类管理」中已有的名称。客户类别与客户全部商品只支持「正常返利」。',
      '成交额比例按百分比填数字，如 2.50 表示 2.5%。主单位定额仅用于客户指定商品，按每商品主单位的金额（元）填写。返利值最多保留两位小数。',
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

const combinedConfig = {
  title: '优惠与规则',
  countUnit: '项',
  countHelp: '搭赠按规则组计数，运费按客户与商品计数；旧表无法核实单位时整批不写入，请按主单位重填。',
  examples: [
    { title: '同品主单位单行', fields: [['客户名称', '模拟禾川'], ['销售商品名称', '模拟点心'],
      ['定额返利（元）', '1.25'], ['搭赠买入量', '10'], ['拆分1数量 / 业务类型', '1 / 赠送'], ['每单位运费（元）', '3.00']] },
    { title: '主单位拆分搭赠', fields: [['客户名称', '模拟禾川'], ['销售商品名称', '模拟点心'],
      ['返利比例（%）', '2.5'], ['搭赠买入量', '10'],
      ['拆分1数量 / 业务类型', '1 / 赠送'], ['拆分2数量 / 业务类型', '1 / 促销']] },
  ],
  instructions: [
    directoryHelp,
    '本模板固定 44 列，已移除原销售单位、赠品单位和独立搭赠赠送数量列；旧版 27 列、31 列、45 列或 47 列请保留完整表头。全部单位比例返利、整组停赠可预检。定额、运费、搭赠仅在范围与主单位口径等价时可导入。',
    '一行可同时填返利、搭赠和运费，均按商品主单位生效；开单时按不同销售单位下单会自动精确换算后合并计算（如 20 包一件时，10 包按半件计费）。',
    '通常填写每商品主单位的定额返利（元），也可改填成交额比例（%）。两列选一列，最多两位小数，合法的 0 会写入。',
    '填写搭赠档位时，买入门槛按销售商品主单位；赠品总量由拆分1至拆分10数量求和。赠品商品编号和名称都留空即使用销售商品，原异品可能被更换。要保留原异品，请填写它的编号或名称。',
    '运费按每商品主单位填写。同一客户、商品的重复运费金额一致时合并，不一致时须修正。',
    '返利默认是「客户指定商品」的正常返利。也可按「客户全部商品」或「客户类别」设置正常返利比例。搭赠可选「指定客户」或「所有客户」。',
    '模板后部可设返利种类、分别启停返利与搭赠、填写有效期以及选择循环赠送和每单上限。模板 Y 至 AR 列为拆分1至拆分10共20列；填拆分1表示单段搭赠，填拆分2或更多段表示分行搭赠。每段数量和业务类型须成对、连续填写，数量总和就是赠送数量。业务类型以下拉选项为准。',
    '日期使用 YYYY-MM-DD，首尾均计入有效期。填「不限」可清除相应日期或循环上限。「不自动搭赠」作用于整组；拆分档位请在对应规则页面核对。',
    '已有拆分档位时，空白拆分列仍受保护，不会静默清除拆分；如需调整拆分结构，请填写完整拆分列或在「优惠与规则」页面编辑。',
  ],
}

function ImportExamples({ config, combined = false }) {
  return <details className="policy-import-details">
    <summary>填写示例与字段说明</summary>
    <div className="policy-import-examples">
      <p className="muted">{!combined && config.countUnit ? '将示例标题填入「适用范围」。' : ''}示例使用虚构档案，请换成实际编号或名称。</p>
      {config.examples.map(example => <section className="policy-import-example" key={example.title}>
        <h4>{example.title}</h4>
        <dl>{example.fields.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
      </section>)}
      <ul>{config.instructions.map(instruction => <li key={instruction}>{instruction}</li>)}</ul>
    </div>
  </details>
}

function downloadTemplate(text, filename) {
  const csv = text instanceof Blob ? text : new Blob([text], { type: 'text/csv;charset=utf-8' })
  const url = URL.createObjectURL(csv)
  const link = document.createElement('a')
  link.href = url
  link.download = filename
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 0)
}

function ImportPreparation({ config, disabled }) {
  return <section className="policy-import-section">
    <h3>准备 CSV</h3>
    <p className="muted">使用本模板填写{config.title}，保留表头和列顺序。</p>
    <button className="button secondary" type="button" disabled={disabled}
      onClick={() => downloadTemplate('\uFEFF' + config.columns.join(',') + '\r\n', config.title + '导入模板.csv')}>
      {`下载${config.title}模板`}</button>
    <ImportExamples config={config} />
  </section>
}

function ImportFile({ file, id, disabled, onSelect, compact = false, excel = false }) {
  const input = useRef(null)
  return <section className="policy-import-section">
    {!compact && <h3>导入文件</h3>}
    <div className="policy-import-file">
      <button className="button secondary" type="button" disabled={disabled} aria-describedby={`${id}-file`}
        onClick={() => input.current.click()}>{file ? '更换文件' : excel ? '选择 Excel 或 CSV 文件' : '选择 CSV 文件'}</button>
      <input ref={input} hidden type="file" accept={excel ? '.xlsx,.csv,application/vnd.openxmlformats-officedocument.spreadsheetml.sheet,text/csv' : '.csv,text/csv'} aria-label={excel ? 'Excel 或 CSV 文件' : 'CSV 文件'}
        disabled={disabled} onChange={event => {
          const selected = event.target.files[0]
          event.target.value = ''
          if (selected) onSelect(selected)
        }} />
      <span id={`${id}-file`} className={file ? '' : 'muted'} aria-live="polite">{file?.name ?? '尚未选择文件'}</span>
    </div>
    {!compact && <p className="muted">CSV UTF-8（逗号分隔），最大 512 KB，每批最多 1000 行。</p>}
  </section>
}

function CombinedImportInputs({ file, csv, id, disabled, onSelect, onPaste, onDownload, overwrite, onOverwrite, compact }) {
  return <section className="policy-import-inputs" aria-label="准备批量导入">
    <details className={`policy-import-source${compact ? ' policy-import-source-compact' : ''}`} open={!compact}>
      <summary>更换 Excel / CSV 文件或修改 CSV <span className="muted">· {file?.name ?? '已粘贴 CSV'}</span></summary>
      <div className="policy-import-source-fields">
        <div className="actions">
          <ImportFile file={file} id={id} disabled={disabled} onSelect={onSelect} compact excel />
          <button className="button primary" type="button" disabled={disabled} onClick={() => onDownload(true)}>下载 Excel 模板</button>
          <button className="button secondary" type="button" disabled={disabled} onClick={() => onDownload(false)}>下载 CSV 模板</button>
        </div>
        <label htmlFor={`${id}-csv`}>或粘贴 CSV 内容
          <textarea id={`${id}-csv`} rows={3} value={csv} disabled={disabled}
            placeholder="包含表头，从 CSV 文件复制" onChange={event => onPaste(event.target.value)} />
        </label>
        <p className="muted">推荐使用 Excel（.xlsx）模板，可从下拉选项填写。只读取「导入表」，其他工作表不导入。保留第 1 行表头和列顺序；错误按「导入表」原始行号和列名定位，空行也计入行号。填写后直接上传 .xlsx，无需另存 CSV。Excel 文件最大 2 MB，转换后 CSV 最大 512 KB，每批最多 1000 行。旧版 .xls 请先另存为 .xlsx。</p>
        <p className="muted">CSV UTF-8（逗号分隔），最大 512 KB，每批最多 1000 行。返利、搭赠或运费整类留空时保留原值。填写搭赠档位且未指定赠品商品时使用销售商品。预检只读，任一错误都会阻止整批确认。</p>
        <ImportExamples config={combinedConfig} combined />
      </div>
    </details>
    <label className="check-field"><input type="checkbox" checked={overwrite} disabled={disabled}
      onChange={event => onOverwrite(event.target.checked)} />允许覆盖表中涉及的现有规则</label>
  </section>
}

function ImportImpact({ config, id, reviewable = false }) {
  return <section className="policy-import-impact" aria-labelledby={`${id}-impact`}>
    <h3 id={`${id}-impact`}>影响范围与覆盖</h3>
    <p>{config.scope}</p>
    {config.overwrite && <p>{config.overwrite}</p>}
    {reviewable
      ? <p><strong>先预检，再确认写入。</strong> 预检只读取数据，任何错误都会阻止整批确认。</p>
      : <p><strong>提交将校验并写入规则。</strong> 任一行校验失败，整批撤销。</p>}
  </section>
}

export function importRequestError(error) {
  if (isPolicySchemaConflict(error)) {
    return {
      type: 'rejected',
      title: '页面版本已更新，请刷新页面',
      message: policySchemaConflictMessage(error),
      help: '本批未写入。请刷新页面加载最新规则界面后再重新导入，勿直接重试。',
    }
  }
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

export function PolicyImport({ kind, account = '', ...props }) {
  if (kind === combinedPolicyKind) return <ReviewedPolicyImport key={`${kind}/${account}`} kind={kind} account={account} {...props} />
  return importKinds[kind].countUnit
    ? <ReviewedPolicyImport key={`${kind}/${account}`} kind={kind} account={account} {...props} />
    : <LegacyPolicyImport kind={kind} {...props} />
}

function LegacyPolicyImport({ kind, api, onImported, showNotice = true,
  beforeOpen = async () => true, beforeCommit = async () => true, disabled = false,
  onBusyChange, acquire = () => () => {} }) {
  const config = importKinds[kind]
  const id = useId()
  const dialog = useRef(null)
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

  function selectFile(selected) {
    setFile(selected)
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
          const title = `已导入 ${count} 条${config.title}规则`
          setNotice(title + '。')
          setFeedback({ type: 'success', title })
          try { await current.current.onImported?.() }
          catch {
            if (alive.current) setFeedback({ type: 'success', title,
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
          <ImportPreparation config={config} disabled={busy || disabled} />
          <div className="policy-import-upload">
            <ImportFile file={file} id={id} disabled={locked} onSelect={selectFile} />
            <ImportImpact config={config} id={id} />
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

function ReviewedPolicyImport({ kind, account, api, onImported, showNotice = true,
  beforeOpen = async () => true, beforeCommit = async () => true, disabled = false, entryDisabled = false,
  acquire = () => () => {} }) {
  const combined = kind === combinedPolicyKind
  const config = combined ? combinedConfig : importKinds[kind]
  const id = useId()
  const dialog = useRef(null)
  const reviewPanel = useRef(null)
  const opening = useRef(false)
  const pending = useRef(null)
  const selection = useRef(0)
  const alive = useRef(true)
  const imported = useRef(onImported)
  imported.current = onImported
  const [file, setFile] = useState(null)
  const [pastedCsv, setPastedCsv] = useState('')
  const [receiptExcel, setReceiptExcel] = useState(null)
  const [overwrite, setOverwrite] = useState(false)
  const [review, setReview] = useState(null)
  const [acknowledgedReview, setAcknowledgedReview] = useState(null)
  const [batch, setBatch] = useState(null)
  const [receipt, setReceipt] = useState(null)
  const [feedback, setFeedback] = useState('')
  const [refreshFailed, setRefreshFailed] = useState(false)
  const [busy, setBusy] = useState('')
  const [notice, setNotice] = useState('')
  useEffect(() => {
    alive.current = true
    return () => { alive.current = false }
  }, [])
  useEffect(() => {
    if (!busy && (review || batch || receipt || feedback)) reviewPanel.current?.focus()
  }, [busy, review, batch, receipt, feedback])

  const locked = !!busy || disabled
  const successful = receipt?.status === 'succeeded'
  const closed = receipt?.code === 'batch_closed'
  const receiptConfig = receipt?.kind === kind ? config : importKinds[receipt?.kind]
  const overwriteChanged = combined && !!review && overwrite !== review.overwrite
  const ready = !overwriteChanged && canConfirmPolicyPreview(review?.preview)
  const reviewRows = useMemo(() => combined && review ? combinedReviewRows(review.preview, isPolicyXlsx(file)) : [], [combined, review, file])
  const replacementCount = reviewRows.filter(row => row.replacesWithSameProduct).length
  const needsAcknowledgment = ready && replacementCount > 0
  const giftChangesAcknowledged = !needsAcknowledgment || acknowledgedReview === review
  const csvSize = file?.size ?? (combined && pastedCsv ? new TextEncoder().encode(pastedCsv).length : 0)
  const sourceReady = file && combined ? !policyFileError(file) : csvSize <= maxFileBytes && (!!file || !!pastedCsv.trim())

  function findPendingBatch() {
    for (const batchKind of [kind, ...(combined ? ['rebate-rules', 'gift-rules'] : [])]) {
      const pendingId = policyBatchStorage(account, batchKind).read()
      if (pendingId) return { id: pendingId, kind: batchKind, payload: null, missing: false }
    }
    return null
  }

  async function open() {
    if (opening.current || pending.current || disabled || entryDisabled || dialog.current?.open) return
    opening.current = true
    try {
      if (!await beforeOpen() || !alive.current || !dialog.current) return
      try {
        const entry = findPendingBatch()
        setBatch(previous => entry && entry.id === previous?.id && entry.kind === previous.kind ? previous : entry)
      } catch {
        setFeedback('无法读取本页保存的导入批次号。请检查浏览器的会话存储设置。')
      }
      setNotice('')
      dialog.current.showModal()
    } finally {
      opening.current = false
    }
  }

  function close() {
    if (!pending.current) dialog.current.close()
  }

  function resetDialog() {
    selection.current++
    setReceiptExcel(null)
    setFile(null)
    setPastedCsv('')
    setOverwrite(false)
    setReview(null)
    setAcknowledgedReview(null)
    setReceipt(null)
    setFeedback('')
    setRefreshFailed(false)
  }

  function setSource(selected, csv) {
    if (pending.current || batch || successful) return
    selection.current++
    setFile(selected)
    setPastedCsv(csv)
    setReview(null)
    setAcknowledgedReview(null)
    setReceipt(null)
    setFeedback(combined && selected ? policyFileError(selected) : (selected?.size ?? new TextEncoder().encode(csv).length) > maxFileBytes
      ? 'CSV 内容超过 512 KB，请拆分后重试。' : '')
  }
  const selectFile = selected => setSource(selected, '')

  async function run(label, work, writing = false) {
    if (pending.current || disabled) return
    const ticket = {}
    const version = selection.current
    pending.current = ticket
    const current = () => alive.current && dialog.current?.open && pending.current === ticket && selection.current === version
    setBusy(label)
    setFeedback('')
    let release
    try {
      if (writing && !await beforeCommit()) {
        if (current()) setFeedback('处理完当前规则操作后，请再次核对。')
        return
      }
      if (!current()) return
      release = acquire(writing ? 'importing' : 'reloading')
      if (!release) {
        setFeedback('另一个规则操作正在进行，请稍后重试。')
        return
      }
      await work(current)
    } catch (error) {
      if (current() && error.name !== 'AbortError') setFeedback(error.message)
    } finally {
      release?.()
      if (pending.current === ticket) {
        pending.current = null
        if (alive.current) setBusy('')
      }
    }
  }

  function previewFile() {
    if (!sourceReady || batch || successful) return
    return run('正在预检文件…', async current => {
      setReview(null)
      setAcknowledgedReview(null)
      setReceipt(null)
      const csv = file ? (combined ? await readCombinedPolicyFile(api, account, file, current) : await readPolicyCsv(file)) : pastedCsv
      if (!current()) return
      const preview = await previewPolicyImport(api, account, kind, csv, overwrite)
      if (current()) setReview({ csv, preview, overwrite })
    })
  }

  function downloadCombinedTemplate(excel = true) {
    return run('正在下载模板…', async current => {
      const content = await (excel ? readCombinedPolicyXlsxTemplate(api, account) : readCombinedPolicyTemplate(api, account))
      if (current()) downloadTemplate(content, `优惠与规则导入模板.${excel ? 'xlsx' : 'csv'}`)
    })
  }

  function checkCurrentBatch(entry, current) {
    if (!current()) return false
    let currentBatchId
    try {
      currentBatchId = policyBatchStorage(account, entry.kind).read()
    } catch {
      setBatch({ ...entry, missing: false })
      setFeedback('无法读取本页记录的批次号。请检查会话存储后查询原批次。')
      return false
    }
    if (currentBatchId === entry.id) return true
    resetDialog()
    setBatch(currentBatchId ? { id: currentBatchId, kind: entry.kind, payload: null, missing: false } : null)
    setFeedback('本页记录的批次号已变化，请重新核对。')
    return false
  }

  async function applyReceipt(entry, result, current) {
    try {
      if (!policyBatchStorage(account, entry.kind).clear(entry.id)) {
        checkCurrentBatch(entry, current)
        return
      }
    } catch {
      setFeedback('无法清除本页记录的批次号。请检查会话存储后重新查询。')
      return
    }
    setBatch(null)
    setReview(null)
    setReceiptExcel(entry.excel ?? null)
    setReceipt(result)
    if (result.code === 'batch_closed' || result.status === 'succeeded') {
      setFile(null)
      setPastedCsv('')
    }
    if (result.status !== 'succeeded') return
    setNotice(`导入完成，共核对 ${result.count} ${importKinds[entry.kind]?.countUnit ?? config.countUnit}规则。`)
    await refreshRules(current)
  }

  async function refreshRules(current) {
    try {
      await imported.current?.()
      if (current()) setRefreshFailed(false)
    } catch {
      if (current()) setRefreshFailed(true)
    }
  }

  async function requestBatch(entry, current, request, { clearOnSchemaConflict = false } = {}) {
    if (!checkCurrentBatch(entry, current)) return
    setBatch({ ...entry, missing: false })
    let result
    try {
      result = await request()
    } catch (error) {
      if (isPolicySchemaConflict(error)) {
        if (clearOnSchemaConflict) {
          try { policyBatchStorage(account, entry.kind).clear(entry.id) } catch {}
          setBatch(null)
        }
        throw Object.assign(error, { message: policySchemaConflictMessage(error) })
      }
      if (checkCurrentBatch(entry, current)) throw error
      return
    }
    if (!checkCurrentBatch(entry, current)) return
    if (result) await applyReceipt(entry, result, current)
    else setBatch({ ...entry, missing: true })
  }

  function confirmFile() {
    if (!ready || !giftChangesAcknowledged || batch || successful) return
    return run('正在确认写入…', async current => {
      let entry
      try {
        const existing = findPendingBatch()
        if (existing) {
          setBatch(existing)
          return
        }
        const store = policyBatchStorage(account, kind)
        const batchId = policyBatchId()
        store.save(batchId)
        entry = { id: batchId, kind, excel: combined ? isPolicyXlsx(file) : false, payload: { csv: review.csv, preview_token: review.preview.preview_token,
          batch_id: batchId, ...(combined ? { overwrite: review.overwrite } : {}) }, missing: false }
      } catch {
        setFeedback('无法在本页保存批次号，尚未发送确认请求。请检查浏览器的会话存储设置后重试。')
        return
      }
      await requestBatch(entry, current, () => confirmPolicyImport(api, account, kind, entry.payload),
        { clearOnSchemaConflict: true })
    }, true)
  }

  function checkBatch() {
    if (!batch) return
    return run('正在查询批次结果…', current =>
      requestBatch(batch, current, () => queryPolicyBatch(api, account, batch.kind, batch.id)))
  }

  function retryBatch() {
    if (!batch?.missing || !batch.payload) return
    return run('正在用原批次重试…', current =>
      requestBatch(batch, current, () => confirmPolicyImport(api, account, batch.kind, batch.payload)), true)
  }

  function closeBatch() {
    if (!batch?.missing || pending.current || locked) return
    if (!window.confirm('确定结束本批次？如果已写入，将返回原导入结果。如果尚未写入，服务会封存该批次，之后可重新选择文件。')) return
    return run('正在核对并结束批次…', current =>
      requestBatch(batch, current, () => closePolicyBatch(api, account, batch.kind, batch.id)), true)
  }

  return <div>
    <button className={`button ${combined ? 'primary' : 'secondary'}`} type="button" disabled={locked || entryDisabled} onClick={open}>
      {combined ? '批量导入' : `批量导入${config.title}`}</button>
    {showNotice && notice && <p className="inline-alert success" role="status">{notice}</p>}
    <dialog ref={dialog} className={`rule-dialog policy-import-dialog policy-import-reviewed${combined ? ' policy-import-unified' : ''}`} aria-labelledby={`${id}-title`}
      onCancel={event => { if (pending.current) event.preventDefault() }} onClose={resetDialog}>
      <header className="policy-import-header">
        <h2 id={`${id}-title`}>{`批量导入${config.title}`}</h2>
        <button className="icon-button" type="button" aria-label="关闭批量导入" disabled={!!busy} onClick={close}>×</button>
      </header>
      <div className="policy-import-form">
        <div className="policy-import-body">
          {combined && !batch && !successful && <CombinedImportInputs file={file} csv={pastedCsv} id={id} disabled={locked}
            onSelect={selectFile} onPaste={csv => setSource(null, csv)} onDownload={downloadCombinedTemplate}
            overwrite={overwrite} onOverwrite={value => { setOverwrite(value); setAcknowledgedReview(null) }} compact={!!review} />}
          {!combined && !batch && !review && !receipt && <>
            <ImportPreparation config={config} disabled={locked} />
            <div className="policy-import-upload">
              <ImportFile file={file} id={id} disabled={locked} onSelect={selectFile} />
              <ImportImpact config={config} id={id} reviewable />
            </div>
          </>}
          {(review || receipt || batch || feedback) && <div className="policy-import-review" ref={reviewPanel} tabIndex={-1}>
            {!combined && !batch && !successful && (review || receipt) &&
              <ImportFile file={file} id={id} disabled={locked} onSelect={selectFile} compact />}
            {feedback && <p className="inline-alert error" role="alert">{feedback}</p>}
            {batch && <section className="policy-import-review-section">
              <h3>核对{combined && importKinds[batch.kind] ? `历史${importKinds[batch.kind].title}` : '导入'}批次</h3>
              <p>批次号 <code>{batch.id}</code></p>
              <p role="status">{batch.missing ? '暂未查到终态回执，服务可能仍在处理。' : '请按批次查询结果。'}</p>
              {batch.missing && !batch.payload && <p className="muted">原文件和预检凭证已从本页清除。</p>}
              {batch.missing && <p className="muted">{batch.payload && '可以用原文件和同一批次号重试。'}如选择结束本批次，服务会返回已有结果，或封存尚未写入的批次以便重新选文件。</p>}
            </section>}
            {receipt && <section className="policy-import-review-section">
              <h3 role="status">{successful ? '导入完成' : closed ? '本批次已封存，可以重新选择文件' : '本批未写入，请重新预检'}</h3>
              <p>批次号 <code>{receipt.batch_id}</code></p>
              {receipt.message && <p>{receipt.message}</p>}
              {successful && <PolicyImportCounts result={receipt} unit={receiptConfig.countUnit} />}
              {successful && receiptConfig.countHelp && <p className="muted">{receiptConfig.countHelp}</p>}
              <PolicyImportIssues key={receipt.batch_id} issues={receipt.issues} excel={combined ? receiptExcel : false} />
              {successful && refreshFailed && <p className="inline-alert error" role="alert">
                导入已写入，规则重读失败。请重试读取。
              </p>}
            </section>}
            {review && !batch && (combined ? <CustomerPolicyImportReview key={review.preview.preview_token ?? undefined}
              preview={review.preview} rows={reviewRows} overwriteChanged={overwriteChanged} excel={isPolicyXlsx(file)} />
              : <PolicyImportReview preview={review.preview} unit={config.countUnit} />)}
          </div>}
        </div>
        <footer className="policy-import-footer">
          {busy && <span className="muted" role="status">{busy}</span>}
          {needsAcknowledgment && !batch && <label className="check-field policy-import-acknowledgment">
            <input type="checkbox" disabled={locked} checked={giftChangesAcknowledged}
              onChange={event => setAcknowledgedReview(event.target.checked ? review : null)} />
            已核对 {replacementCount} 行异品搭赠，确认将赠品换成销售商品
          </label>}
          <button className={`button ${successful ? 'primary' : 'secondary'}`} type="button" disabled={!!busy} onClick={close}>关闭</button>
          {successful && refreshFailed && <button className="button secondary" type="button" disabled={locked}
            onClick={() => run('正在重新读取规则…', refreshRules)}>重试读取规则</button>}
          {batch ? <>
            {batch.missing && batch.payload && <button className="button secondary" type="button" disabled={locked}
              onClick={retryBatch}>用同一批次重试</button>}
            {batch.missing && <button className="button secondary" type="button" disabled={locked}
              onClick={closeBatch}>结束本批次并重新选文件</button>}
            <button className="button primary" type="button" disabled={locked} onClick={checkBatch}>查询批次结果</button>
          </> : !successful && (ready
            ? <button className="button primary" type="button" disabled={locked || !giftChangesAcknowledged} onClick={confirmFile}>{combined ? '确认导入' : `确认写入${config.title}`}</button>
            : <button className="button primary" type="button" disabled={locked || !sourceReady}
              onClick={previewFile}>{review || receipt ? '重新预检' : '预检文件'}</button>)}
        </footer>
      </div>
    </dialog>
  </div>
}
