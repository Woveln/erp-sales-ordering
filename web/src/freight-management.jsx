import { useEffect, useRef, useState } from 'react'
import { protectPolicyRequests } from './session-refresh.js'
import { CatalogSelect } from './catalog-select.jsx'
import { adoptConfirmText, customerDisplayName, manualRecordRow, productDisplayName } from './freight-records.js'
import { FreightImportDialog } from './freight-import.jsx'

const rulePath = '/admin/freight'
const manualPath = '/admin/freight/manual'
const price = cents => (cents / 100).toFixed(2)

const seedValue = (input, key) => input?.[key] === null || input?.[key] === undefined
  ? '' : String(input[key])

export function FreightManagement({ api, useResource, sessionFetch, initialFilters = null, embedded = false,
  guard = null, pageBusy = false }) {
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
  const [customer, setCustomer] = useState(() => seedValue(initialFilters, 'customer_id'))
  const [product, setProduct] = useState(() => seedValue(initialFilters, 'product_id'))
  const [amount, setAmount] = useState('')
  const [filters, setFilters] = useState(() => initialFilters ?? {})
  const [offset, setOffset] = useState(0)
  const [recordsOffset, setRecordsOffset] = useState(0)
  const [refresh, setRefresh] = useState(0)
  const [working, setBusy] = useState(false)
  const busy = working || pageBusy
  const formBaseline = useRef({ customer: seedValue(initialFilters, 'customer_id'), product: seedValue(initialFilters, 'product_id'), amount: '' })
  const live = useRef(null)
  const alive = useRef(true)
  const pending = useRef(false)
  live.current = { customer, product, amount }
  const dirty = () => JSON.stringify(live.current) !== JSON.stringify(formBaseline.current)
  async function discard() {
    formBaseline.current = { ...live.current, amount: '' }; live.current = formBaseline.current
    setAmount('')
    return true
  }
  useEffect(() => {
    const unregister = guard?.register('freight-management', { dirty, reload: discard })
    return () => { alive.current = false; unregister?.() }
  }, [guard])
  useEffect(() => { guard?.changed() }, [customer, product, amount])
  async function selectCoordinate(action) {
    if (busy || (guard && !await guard.guardPolicyAction('切换运费编辑坐标'))) return
    action()
  }
  async function mutate(task, { discardInput = false } = {}) {
    if (pending.current || busy) return
    if (discardInput && guard && !await guard.guardPolicyAction('更新运费规则')) return
    const release = guard?.acquire('saving')
    if (guard && !release) return
    pending.current = true; setBusy(true); setNotice(''); setError('')
    try { await task() }
    catch (err) { if (alive.current) setError(err.message) }
    finally { pending.current = false; release?.(); if (alive.current) setBusy(false) }
  }
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')
  const [importOpen, setImportOpen] = useState(false)
  // 从客户×商品联合配置跳进来时带入精确坐标；先显示该组合的运费规则。
  useEffect(() => {
    if (!initialFilters) return
    setCustomer(seedValue(initialFilters, 'customer_id'))
    setProduct(seedValue(initialFilters, 'product_id'))
    setFilters({ ...initialFilters })
    setOffset(0)
  }, [initialFilters?.customer_id, initialFilters?.product_id])
  const query = new URLSearchParams({ ...filters, offset })
  const { value: page, error: listError } = useResource(`${rulePath}?${query}`, refresh)
  // 手动录入记录：开单时手填的每单位运费，可一键采纳成正式规则（Issue #25）。
  const { value: manualPage, error: manualError } = useResource(`${manualPath}?offset=${recordsOffset}`, refresh)
  // 后端字段是 entries；保留 records 兼容旧版本与测试替身。
  const manualRecords = manualPage?.entries ?? manualPage?.records ?? []

  function filter(next) {
    setFilters(next)
    setOffset(0)
  }

  async function save(event) {
    event.preventDefault()
    setNotice('')
    setError('')
    const parts = /^(\d{1,5})(?:\.(\d{1,2}))?$/.exec(amount.trim())
    if (!customer || !product || !parts) {
      setError('请选择客户和商品，并填写最多两位小数的每单位运费。')
      return
    }
    const cents = Number(parts[1]) * 100 + Number((parts[2] ?? '').padEnd(2, '0'))
    await mutate(async () => {
      await api(`${rulePath}/${customer}/${product}`, { unit_cents: cents }, 'PUT')
      if (!alive.current) return
      formBaseline.current = { customer, product, amount }
      guard?.changed()
      filter({ customer_id: customer, product_id: product })
      setRefresh(value => value + 1)
      setNotice('运费规则已保存。')
    })
  }

  async function remove(row) {
    if (!window.confirm('删除这条运费规则？新开订单时该客户的此商品运费按 0 元计算。')) return
    await mutate(async () => {
      await api(`${rulePath}/${row.customer_id}/${row.product_id}`, undefined, 'DELETE')
      if (!alive.current) return
      setOffset(0); setRefresh(value => value + 1); setNotice('运费规则已删除。')
    }, { discardInput: true })
  }

  async function adopt(record) {
    const row = manualRecordRow(record)
    if (row.id == null) { setError('这条手动记录没有可采纳的编号，请刷新后重试。'); return }
    if (!window.confirm(adoptConfirmText(record, cents => '¥' + price(cents)))) return
    await mutate(async () => {
      await api(`${manualPath}/${row.id}/adopt`, undefined, 'POST')
      if (!alive.current) return
      setRefresh(value => value + 1); setNotice('已按这条手动记录更新运费规则。')
    }, { discardInput: true })
  }

  return <div className="column">
    <section className="card rule-form">
      <div className="card-title"><h2>设置客户商品运费</h2>
        <p className="muted">按销售数量（含搭赠商品）乘以每单位运费，合计写入智邦合同「运费参考」自定义字段，不写入运杂费，也不计入合同金额。</p></div>
      <form onSubmit={save}>
        <fieldset disabled={busy}><legend className="visually-hidden">客户商品运费设置</legend>
          <div className="report-fields">
            <CatalogSelect useResource={useResource} kind="customers" label="客户" value={customer}
              disabled={busy} required onChange={choice => selectCoordinate(() => setCustomer(choice?.id ?? ''))} />
            <CatalogSelect useResource={useResource} kind="products" label="商品" value={product}
              disabled={busy} required onChange={choice => selectCoordinate(() => setProduct(choice?.id ?? ''))} />
            <label>每单位运费（元）<input min="0" max="10000" step="0.01" type="number" required
              value={amount} onChange={event => setAmount(event.target.value)} /></label>
          </div>
          <div className="rule-actions">
            <button className="button primary" type="submit">保存运费规则</button>
            {!embedded && <button className="button secondary" type="button" disabled={busy}
              onClick={async () => { if (!guard || await guard.guardPolicyAction('打开运费导入')) setImportOpen(true) }}>批量导入</button>}
            <button className="button secondary" type="button" disabled={!customer && !product}
              onClick={() => filter({ ...(customer && { customer_id: customer }), ...(product && { product_id: product }) })}>按所选档案筛选</button>
            {Object.keys(filters).length > 0 && <button className="button secondary" type="button"
              onClick={() => filter({})}>清除筛选</button>}
          </div>
        </fieldset>
        {error && <p className="error" role="alert">{error}</p>}
        {notice && <p className="muted" role="status">{notice}</p>}
      </form>
    </section>
    <section className="card">
      <div className="card-title"><h2>已配置的运费规则</h2></div>
      <div className="table-scroll" role="region" aria-label="客户商品运费规则" tabIndex={0}>
        <table><thead><tr><th scope="col">客户名称</th><th scope="col">商品名称</th>
          <th scope="col" className="numeric">每单位运费（元）</th><th scope="col">操作</th></tr></thead>
        <tbody>{!page?.rates.length && <tr><td colSpan={4} className="report-empty">
          {listError || (page ? '没有符合条件的运费规则。' : '正在读取运费规则…')}
        </td></tr>}{page?.rates.map(row => <tr key={`${row.customer_id}/${row.product_id}`}>
          <td>{customerDisplayName(row)}</td>
          <td>{productDisplayName(row)}</td>
          <td className="numeric">{price(row.unit_cents)}</td>
          <td><div className="rule-row-actions"><button className="text-button" disabled={busy} onClick={() => selectCoordinate(() => {
            setCustomer(String(row.customer_id))
            setProduct(String(row.product_id))
            setAmount(price(row.unit_cents))
          })}>编辑</button>
            <button className="text-button" disabled={busy} onClick={() => remove(row)}>删除</button></div></td>
        </tr>)}</tbody></table>
      </div>
      {page && (page.previous_offset != null || page.next_offset != null) && <div className="filters rule-actions">
        <button className="button secondary" type="button" disabled={page.previous_offset == null}
          onClick={() => setOffset(page.previous_offset)}>上一页</button>
        <button className="button secondary" type="button" disabled={page.next_offset == null}
          onClick={() => setOffset(page.next_offset)}>下一页</button>
      </div>}
    </section>
    <section className="card">
      <div className="card-title"><h2>手动录入记录</h2>
        <p className="muted">开单时在添加商品弹窗里手填的每单位运费会记在这里，便于日后设为正式规则。每个订单只保留最近一次成功提交的手填值：退回重提会替换成最新值，取消手填会清空该订单的记录。设为规则前请确认该客户此商品确实按这个价格计运费。</p></div>
      <div className="table-scroll" role="region" aria-label="手动录入的运费记录" tabIndex={0}>
        <table><thead><tr><th scope="col">时间</th><th scope="col">订单号</th><th scope="col">客户</th>
          <th scope="col">商品</th><th scope="col" className="numeric">手填单价（元/单位）</th>
          <th scope="col" className="numeric">数量</th><th scope="col">操作</th></tr></thead>
        <tbody>{!manualRecords.length && <tr><td colSpan={7} className="report-empty">
          {manualError || (manualPage ? '还没有手动录入的运费记录。' : '正在读取手动录入记录…')}
        </td></tr>}{manualRecords.map((record, index) => {
          const row = manualRecordRow(record)
          return <tr key={row.id ?? 'manual-' + index}>
            <td>{row.time}</td>
            <td>{row.orderNumber}</td>
            <td>{row.customer}</td>
            <td>{row.product}</td>
            <td className="numeric">{row.unitCents == null ? '—' : price(row.unitCents)}</td>
            <td className="numeric">{row.quantity == null ? '—' : row.quantity}</td>
            <td><button className="text-button" type="button" disabled={busy} onClick={() => adopt(record)}>设为规则</button></td>
          </tr>
        })}</tbody></table>
      </div>
      {manualPage && (manualPage.previous_offset != null || manualPage.next_offset != null) && <div className="filters rule-actions">
        <button className="button secondary" type="button" disabled={manualPage.previous_offset == null}
          onClick={() => setRecordsOffset(manualPage.previous_offset)}>上一页</button>
        <button className="button secondary" type="button" disabled={manualPage.next_offset == null}
          onClick={() => setRecordsOffset(manualPage.next_offset)}>下一页</button>
      </div>}
    </section>
    {!embedded && <FreightImportDialog open={importOpen} onClose={() => setImportOpen(false)} api={api}
      sessionFetch={sessionFetch} disabled={busy} beforeCommit={() => !guard || guard.guardPolicyAction('确认运费导入')}
      acquire={guard?.acquire} onImported={() => {
        setRefresh(value => value + 1)
        setNotice('批量导入完成，运费规则清单已刷新。')
      }} />}
  </div>
}
