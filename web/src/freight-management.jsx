import { useEffect, useRef, useState } from 'react'
import { protectPolicyRequests } from './session-refresh.js'
import { CatalogSelect } from './catalog-select.jsx'
import { adoptConfirmText, canAdoptFreight, createFreightRuleList, customerDisplayName, freightUnitLabel, manualRecordRow, matchesFreightReadback, matchesFreightReceipt, productDisplayName } from './freight-records.js'
import { moneyCents } from './policy-editor-state.js'
import { FreightImportDialog } from './freight-import.jsx'
import { isPolicySchemaConflict, policySchemaConflictMessage } from './policy-schema.js'

const rulePath = '/admin/freight'
const manualPath = '/admin/freight/manual'
const price = cents => (cents / 100).toFixed(2)

const seedValue = (input, key) => input?.[key] === null || input?.[key] === undefined
  ? '' : String(input[key])

export function FreightManagement({ api, useResource, sessionFetch, initialFilters = null, embedded = false,
  guard = null, pageBusy = false, initialPage = null, refreshKey = 0 }) {
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
  const [customer, setCustomer] = useState(() => seedValue(initialFilters, 'customer_id'))
  const [product, setProduct] = useState(() => seedValue(initialFilters, 'product_id'))
  const [amount, setAmount] = useState('')
  const [revision, setRevision] = useState(null)
  const [filters, setFilters] = useState(() => initialFilters ?? {})
  const [offset, setOffset] = useState(0)
  const [recordsOffset, setRecordsOffset] = useState(0)
  const [refresh, setRefresh] = useState(0)
  const [working, setBusy] = useState(false)
  const apiRef = useRef(api)
  apiRef.current = api
  const [rules] = useState(() => createFreightRuleList({ initialPage,
    read: (path, options) => apiRef.current(path, undefined, 'GET', options) }))
  const [list, setList] = useState(rules.getSnapshot)
  const busy = working || pageBusy || list.phase !== 'ready'
  const formBaseline = useRef('')
  const live = useRef(null)
  const alive = useRef(true)
  const pending = useRef(false)
  live.current = amount
  const dirty = () => live.current !== formBaseline.current
  function resetPrice() {
    formBaseline.current = ''; live.current = ''
    setAmount(''); setRevision(null); setNotice(''); setError('')
  }
  async function discard() {
    resetPrice()
    setRefresh(value => value + 1)
    return true
  }
  useEffect(() => {
    const unsubscribe = rules.subscribe(setList)
    const unregister = guard?.register('freight-management', { dirty, reload: async () => {
      await discard()
      return rules.reload()
    } })
    return () => { alive.current = false; unregister?.(); unsubscribe(); rules.dispose() }
  }, [guard, rules])
  useEffect(() => { guard?.changed() }, [customer, product, amount])
  async function selectCoordinate(action) {
    if (busy || (guard && !await guard.guardPolicyAction('切换运费编辑坐标'))) return
    if (rules.getSnapshot().phase !== 'ready' || (guard && guard.getSnapshot().phase !== 'idle')) return
    resetPrice()
    action()
  }
  async function mutate(task, { discardInput = false } = {}) {
    if (pending.current || busy) return
    if (discardInput && guard && !await guard.guardPolicyAction('更新运费规则')) return
    const release = guard?.acquire('saving')
    if (guard && !release) return
    pending.current = true; setBusy(true); setNotice(''); setError('')
    try { if (discardInput) resetPrice(); await task() }
    catch (err) { if (alive.current) setError(isPolicySchemaConflict(err) ? policySchemaConflictMessage(err) : err.message) }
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
    resetPrice()
    setFilters({ ...initialFilters })
    setOffset(0)
  }, [initialFilters?.customer_id, initialFilters?.product_id])
  const listPath = `${rulePath}?${new URLSearchParams({ ...filters, offset })}`
  const previousRefresh = useRef(refreshKey)
  useEffect(() => {
    // A mutation may already have started this exact read before React commits the filter change.
    if (rules.getSnapshot().path !== listPath || previousRefresh.current !== refreshKey) void rules.reload(listPath)
    previousRefresh.current = refreshKey
  }, [rules, listPath, refreshKey])
  const { page, error: listError } = list
  // 手动录入记录：开单时手填的每单位运费，可一键采纳成正式规则（Issue #25）。
  const { value: manualPage, error: manualError } = useResource(`${manualPath}?${new URLSearchParams({ ...filters, offset: recordsOffset })}`, `${refreshKey}/${refresh}`)
  // 后端字段是 entries；保留 records 兼容旧版本与测试替身。
  const manualRecords = manualPage?.entries ?? manualPage?.records ?? []

  function filter(next, nextOffset = 0) {
    setRecordsOffset(0)
    setFilters(next)
    setOffset(nextOffset)
    return rules.reload(`${rulePath}?${new URLSearchParams({ ...next, offset: nextOffset })}`)
  }

  async function save(event) {
    event.preventDefault()
    setNotice('')
    setError('')
    const parts = /^(\d{1,5})(?:\.(\d{1,2}))?$/.exec(amount.trim())
    if (!customer || !product || !parts) {
      setError('请选择客户、商品，并填写最多两位小数的每主单位运费。')
      return
    }
    const cents = Number(parts[1]) * 100 + Number((parts[2] ?? '').padEnd(2, '0'))
    const coordinate = { customer_id: customer, product_id: product }
    const input = { unit_cents: cents, expected_revision: revision }
    const unchanged = formBaseline.current === price(cents)
    await mutate(async () => {
      const receipt = await api(`${rulePath}/${customer}/${product}`, input, 'PUT')
      if (!alive.current) return
      if (!matchesFreightReceipt(receipt, coordinate, input, unchanged)) {
        setError('运费保存回执与提交内容不一致，请重新核对规则后再操作。')
        return
      }
      const ok = await filter(coordinate)
      if (!alive.current) return
      if (!ok) {
        setNotice('运费规则已保存，但清单重读失败，请重试后再编辑。')
        return
      }
      const saved = rules.currentRule(coordinate)
      if (!matchesFreightReadback(saved, receipt)) {
        setError('运费保存回执与清单重读不一致，请重新核对规则后再操作。')
        return
      }
      formBaseline.current = live.current = price(saved.unit_cents)
      setRevision(saved.revision); setAmount(formBaseline.current)
      guard?.changed()
      setRefresh(value => value + 1)
      setNotice('设置已保存')
    })
  }

  async function remove(row) {
    if (!window.confirm(`删除${customerDisplayName(row)}的${productDisplayName(row)}运费规则？新开订单此商品的系统运费按 0 元计算。`)) return
    await mutate(async () => {
      await api(`${rulePath}/${row.customer_id}/${row.product_id}?expected_revision=${row.revision}`, undefined, 'DELETE')
      if (!alive.current) return
      const ok = await filter(filters)
      setRefresh(value => value + 1); setNotice(ok ? '运费规则已删除。' : '运费规则已删除，但清单重读失败，请重试后再编辑。')
    }, { discardInput: true })
  }

  async function adopt(record) {
    if (!canAdoptFreight(record)) return
    const row = manualRecordRow(record)
    if (row.id == null) { setError('这条手动记录没有可采纳的编号，请刷新后重试。'); return }
    let cents = record.adoption_unit_cents
    if (!Number.isSafeInteger(cents) || cents < 0 || cents > 1000000) {
      const raw = window.prompt((record.adoption_reason || '缺少冻结换算依据或折算后不是整数分。') + '请确认并输入每商品主单位运费（元），最多两位小数：', '')
      if (raw == null) return
      cents = moneyCents(raw)
      if (!Number.isSafeInteger(cents) || cents < 0 || cents > 1000000) { setError('请手动填写 0 至 10000 元的主单位运费，最多两位小数。'); return }
    }
    if (!window.confirm(adoptConfirmText({ ...record, adoption_unit_cents: cents }, value => '¥' + price(value)))) return
    await mutate(async () => {
      const input = { expected_revision: record.current_revision, unit_cents: cents }
      const receipt = await api(`${manualPath}/${row.id}/adopt`, input, 'POST')
      if (!matchesFreightReceipt(receipt, record, input, false) && !matchesFreightReceipt(receipt, record, input, true)) throw new Error('采纳回执与确认内容不一致，请重新读取核对。')
      if (!alive.current) return
      const ok = await rules.reload()
      setRefresh(value => value + 1); setNotice(ok ? '已按这条手动记录更新运费规则。' : '已更新运费规则，但清单重读失败，请重试后再编辑。')
    }, { discardInput: true })
  }

  async function retryList() {
    if (pending.current || working || pageBusy) return
    const release = guard?.acquire('reloading')
    if (guard && !release) return
    try { await rules.reload() } finally { release?.() }
  }

  return <div className="column">
    <section className="card rule-form">
      <div className="card-title"><h2>设置客户商品运费</h2>
        <p className="muted">按商品主单位精确换算数量（含搭赠商品）计费。20 包一件时，10 包按半件计费。合计写入合同「运费参考」，不计入合同金额。</p></div>
      <form onSubmit={save}>
        <fieldset disabled={busy}><legend className="visually-hidden">客户商品运费设置</legend>
          <div className="report-fields">
            <CatalogSelect useResource={useResource} kind="customers" label="客户" value={customer}
              disabled={busy} required onChange={choice => selectCoordinate(() => setCustomer(choice?.id ?? ''))} />
            <CatalogSelect useResource={useResource} kind="products" label="商品" value={product}
              disabled={busy} required onChange={choice => selectCoordinate(() => setProduct(choice?.id ?? ''))} />
            <label>每主单位运费（元）<input min="0" max="10000" step="0.01" type="number" required
              disabled={!product} value={amount} onChange={event => setAmount(event.target.value)} /></label>
          </div>
          <div className="rule-actions">
            <button className="button primary" type="submit" disabled={!product || !customer}>保存运费规则</button>
            <small>{revision == null ? '新增规则，修改已有价格请点清单中的「编辑」。' : '正在编辑此商品的主单位规则。'}</small>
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
      {listError && <p className="inline-alert error" role="alert">{listError}；重读成功前暂不能编辑运费规则。
        <button type="button" className="text-button" disabled={working || pageBusy} onClick={retryList}>重试完整读取</button></p>}
      <div className="table-scroll" role="region" aria-label="客户商品运费规则" tabIndex={0}>
        <table><thead><tr><th scope="col">客户名称</th><th scope="col">商品名称</th>
          <th scope="col">计量口径</th><th scope="col" className="numeric">每主单位运费（元）</th><th scope="col">操作</th></tr></thead>
        <tbody>{!page?.rates.length && <tr><td colSpan={5} className="report-empty">
          {listError || (page ? '没有符合条件的运费规则。' : '正在读取运费规则…')}
        </td></tr>}{page?.rates.map(row => <tr key={`${row.customer_id}/${row.product_id}`}>
          <td>{customerDisplayName(row)}</td>
          <td>{productDisplayName(row)}</td>
          <td>{row.main_unit_name || '商品主单位'}</td>
          <td className="numeric">{price(row.unit_cents)}</td>
          <td><div className="rule-row-actions"><button className="text-button" disabled={busy} onClick={() => selectCoordinate(() => {
            const current = rules.currentRule(row)
            if (!current) return
            setCustomer(String(current.customer_id))
            setProduct(String(current.product_id))
            setRevision(current.revision)
            formBaseline.current = price(current.unit_cents)
            setAmount(price(current.unit_cents))
          })}>编辑</button>
            <button className="text-button" disabled={busy} onClick={() => remove(row)}>删除</button></div></td>
        </tr>)}</tbody></table>
      </div>
      {page && (page.previous_offset != null || page.next_offset != null) && <div className="filters rule-actions">
        <button className="button secondary" type="button" disabled={busy || page.previous_offset == null}
          onClick={() => void filter(filters, page.previous_offset)}>上一页</button>
        <button className="button secondary" type="button" disabled={busy || page.next_offset == null}
          onClick={() => void filter(filters, page.next_offset)}>下一页</button>
      </div>}
    </section>
    <section className="card">
      <div className="card-title"><h2>手动录入记录</h2>
        <p className="muted">开单时手填的本行总运费会记在这里，保留订单原值；设为正式规则时须按订单冻结换算确认折算后的每主单位金额，缺少冻结依据或折算非整分时由人工确认输入。每个订单只保留最近一次成功提交的手填值：退回重提会替换成最新值，取消手填会清空该订单的记录。</p></div>
      <div className="table-scroll" role="region" aria-label="手动录入的运费记录" tabIndex={0}>
        <table><thead><tr><th scope="col">时间</th><th scope="col">订单号</th><th scope="col">客户</th>
          <th scope="col">商品</th><th scope="col">下单销售单位</th><th scope="col" className="numeric">手填运费（元）</th>
          <th scope="col">折算主单位运费</th>
          <th scope="col" className="numeric">数量</th><th scope="col">操作</th></tr></thead>
        <tbody>{!manualRecords.length && <tr><td colSpan={9} className="report-empty">
          {manualError || (manualPage ? '还没有手动录入的运费记录。' : '正在读取手动录入记录…')}
        </td></tr>}{manualRecords.map((record, index) => {
          const row = manualRecordRow(record)
          const adoptionText = Number.isSafeInteger(record.adoption_unit_cents) && record.adoption_unit_cents >= 0
            ? `¥${price(record.adoption_unit_cents)} / ${record.main_unit_name || '主单位'}`
            : `需人工输入${record.adoption_reason ? `（${record.adoption_reason}）` : ''}`
          return <tr key={row.id ?? 'manual-' + index}>
            <td>{row.time}</td>
            <td>{row.orderNumber}</td>
            <td>{row.customer}</td>
            <td>{row.product}</td>
            <td>{freightUnitLabel(record)}</td>
            <td className="numeric">{row.totalCents != null ? <>{price(row.totalCents)}<small>本行合计</small></> : row.unitCents == null ? '—' : <>{price(row.unitCents)}<small>每销售单位</small></>}</td>
            <td>{adoptionText}</td>
            <td className="numeric">{row.quantity == null ? '—' : row.quantity}</td>
            <td><button className="text-button" type="button" disabled={busy || !canAdoptFreight(record)} onClick={() => adopt(record)}>设为规则</button></td>
          </tr>
        })}</tbody></table>
      </div>
      {manualPage && (manualPage.previous_offset != null || manualPage.next_offset != null) && <div className="filters rule-actions">
        <button className="button secondary" type="button" disabled={busy || manualPage.previous_offset == null}
          onClick={() => setRecordsOffset(manualPage.previous_offset)}>上一页</button>
        <button className="button secondary" type="button" disabled={busy || manualPage.next_offset == null}
          onClick={() => setRecordsOffset(manualPage.next_offset)}>下一页</button>
      </div>}
    </section>
    {!embedded && <FreightImportDialog open={importOpen} onClose={() => setImportOpen(false)} api={api}
      sessionFetch={sessionFetch} disabled={busy} beforeCommit={() => !guard || guard.guardPolicyAction('确认运费导入')}
      acquire={guard?.acquire} onImported={async () => {
        await discard()
        const ok = await rules.reload()
        setRefresh(value => value + 1)
        setNotice(ok ? '批量导入完成，运费规则清单已刷新。' : '导入已完成，但运费清单重读失败，请重试后再编辑。')
      }} />}
  </div>
}
