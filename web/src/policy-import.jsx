import { useEffect, useRef, useState } from 'react'
import { guardedPolicyImport } from './policy-editor-state.js'
import { POLICY_ACCESS } from './session-refresh.js'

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
    columns: ['product_code', 'product_name', 'buy_quantity', 'gift_product_code',
      'gift_product_name', 'gift_quantity', 'label', 'repeat', 'max_uses', 'enabled',
      'starts_on', 'ends_on'],
    instructions: [
      '列顺序为销售商品编号、销售商品名称、买入门槛、赠品商品编号、赠品商品名称、赠送数量、规则名称、循环赠送、最多触发次数、启用状态、生效日、截止日。',
      '销售商品和赠品商品各有编号、名称两列，填写其中一列即可；两列都填时必须指向同一商品，否则整批拒绝。编号不区分大小写，名称区分大小写。',
      '循环赠送填 1，达标只赠一次填 0 或留空。最多触发次数仅循环赠送时可填。启用状态填 1 或 0，留空表示启用。日期使用 YYYY-MM-DD，可留空。',
      '每档一行。同一销售商品的各档必须使用相同的启用状态和日期，导入时会替换该商品的整组搭赠档位。',
    ],
  },
  rebate: {
    title: '客户商品返利',
    columns: ['customer_code', 'customer_name', 'product_code', 'product_name',
      'rebate_type', 'method', 'value'],
    instructions: [
      '列顺序为客户编号、客户名称、销售商品编号、销售商品名称、已配置的返利种类名称、返利方式、返利值。每种返利填写一行。',
      '客户和商品各有编号、名称两列，填写其中一列即可；两列都填时必须指向同一对象，否则整批拒绝。编号不区分大小写，名称区分大小写。',
      '返利方式填「成交额比例」或「销售单位定额」。对应返利值分别以百分比（如 2.50）或元（如 1.20）填写。',
      '导入会更新相同客户、商品及返利种类的设置。',
    ],
  },
  'rebate-rules': {
    title: '返利规则',
    columns: ['适用范围', '客户类别', '客户编号', '客户名称', '销售商品编号', '销售商品名称',
      '返利种类', '返利方式', '返利值', '启用规则', '生效日', '截止日'],
    instructions: [
      '列顺序为适用范围、客户类别、客户编号、客户名称、销售商品编号、销售商品名称、返利种类、返利方式、返利值、启用规则、生效日、截止日；请勿改动模板的列名与顺序。',
      '客户和商品各有编号、名称两列，填写其中一列即可；两列都填时必须指向同一对象，否则整批拒绝。编号不区分大小写，名称区分大小写。',
      '适用范围填「客户类别」「客户全部商品」或「客户指定商品」。填客户类别时只填客户类别，客户编号、客户名称、销售商品编号与销售商品名称留空；填客户全部商品时只填客户编号或客户名称；填客户指定商品时客户与销售商品都必须填写。',
      '返利种类填已在本页「返利种类设置」中配置的名称；客户类别与客户全部商品只能使用「正常返利」。',
      '返利方式填「成交额比例」或「销售单位定额」。前者返利值填百分比（如 2.50 表示 2.5%，最多两位小数）；后者填每销售单位金额（元，如 1.20，最多两位小数），且仅适用于客户指定商品。',
      '启用规则填「是」或「否」，留空视为启用；生效日与截止日使用 YYYY-MM-DD，可留空表示不限，截止日当天仍然有效。',
      '同一适用范围与客户/商品/类别/返利种类重复出现时，整批导入会被拒绝；请先合并为一行后再导入。',
    ],
    notice: count => `已导入 ${count} 行返利规则。`,
  },
  'gift-rules': {
    title: '搭赠规则',
    columns: ['适用范围', '客户编号', '客户名称', '销售商品编号', '销售商品名称', '自动搭赠安排',
      '买入门槛', '赠品商品编号', '赠品商品名称', '每档赠送数量', '规则名称', '赠送方式',
      '单订单最多触发次数', '启用规则', '生效日', '截止日'],
    instructions: [
      '列顺序为适用范围、客户编号、客户名称、销售商品编号、销售商品名称、自动搭赠安排、买入门槛、赠品商品编号、赠品商品名称、每档赠送数量、规则名称、赠送方式、单订单最多触发次数、启用规则、生效日、截止日；请勿改动模板的列名与顺序。',
      '客户、销售商品和赠品商品各有编号、名称两列，填写其中一列即可；两列都填时必须指向同一对象，否则整批拒绝。编号不区分大小写，名称区分大小写。',
      '适用范围填「所有客户」或「指定客户」。填指定客户时必须填写客户编号或客户名称；填所有客户时客户编号与客户名称都留空。销售商品每行都必须填写，一个档位占一行。',
      '自动搭赠安排填「按本页档位赠送」或「不自动搭赠」。选择不自动搭赠时，该商品只写一行，买入门槛、赠品商品编号、赠品商品名称、每档赠送数量、规则名称、赠送方式、单订单最多触发次数必须留空；填写档位字段会被拒绝。',
      '赠送方式填「每满门槛赠一次」或「达标只赠一次」。只有「每满门槛赠一次」可以填写单订单最多触发次数（1 至 100000 的整数，留空表示不限制）。',
      '买入门槛与每档赠送数量为 1 至 100000 的整数；规则名称 1 至 120 个字符。',
      '同一销售商品最多 25 档，且买入门槛不能重复；同一适用范围、客户与商品的多行必须使用相同的启用规则、生效区间与自动搭赠安排。',
      '启用规则填「是」或「否」，留空视为启用；生效日与截止日使用 YYYY-MM-DD，可留空表示不限；生效日不能晚于截止日。',
    ],
    notice: count => `已导入 ${count} 组搭赠规则（同一适用范围、客户与商品的多行归并为一组）。`,
  },
}

export function PolicyImport({ kind, api, onImported, showNotice = true,
  beforeOpen = async () => true, beforeCommit = async () => true, disabled = false,
  onBusyChange, acquire = () => () => {} }) {
  const config = importKinds[kind]
  const dialog = useRef(null)
  const form = useRef(null)
  const [file, setFile] = useState(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const current = useRef(null)
  const pending = useRef(false)
  const alive = useRef(true)
  current.current = { beforeOpen, beforeCommit, disabled, onImported }
  useEffect(() => () => { alive.current = false }, [])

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
    if (pending.current || current.current.disabled || !file) return
    setError('')
    if (file.size > 512 * 1024) {
      setError('CSV 文件最大 512 KB')
      return
    }
    pending.current = true
    setBusy(true)
    onBusyChange?.(true)
    try {
      await guardedPolicyImport({
        guard: async () => alive.current && !current.current.disabled && await current.current.beforeCommit(),
        readFile: async () => {
          const buffer = await file.arrayBuffer()
          try { return new TextDecoder('utf-8', { fatal: true }).decode(buffer) }
          catch { throw new Error('请将文件另存为 CSV UTF-8（逗号分隔）后重试') }
        }, acquire,
        commit: async csv => {
          const { count } = await api('/admin/policy-import/' + kind, { csv }, 'POST', POLICY_ACCESS)
          if (!alive.current) return false
          setNotice(config.notice ? config.notice(count) : `已导入 ${count} 条${config.title}规则。`)
          await current.current.onImported?.()
          dialog.current.close()
          return true
        },
      })
    } catch (err) {
      if (alive.current) setError(err.status ? err.message : err.message + '；结果不明，请先核对规则，勿重复导入。')
    } finally {
      pending.current = false
      if (alive.current) setBusy(false)
      onBusyChange?.(false)
    }
  }

  return <div>
    <button className="button secondary" type="button" disabled={busy || disabled} onClick={async () => {
      if (pending.current || current.current.disabled || !await current.current.beforeOpen()) return
      if (!alive.current || current.current.disabled) return
      setNotice('')
      dialog.current.showModal()
    }}>批量导入{config.title}</button>
    {showNotice && notice && <p className="inline-alert success" role="status">{notice}</p>}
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
          <fieldset disabled={busy || disabled}><legend className="visually-hidden">导入文件与提交</legend>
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
