import { useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { PolicyImport } from './policy-import.jsx'
import { isPolicySchemaConflict, policySchemaConflictMessage, readPolicyDeleteError } from './policy-schema.js'

const empty = { customer: '', product: '', type: '1', method: 'rate', value: '' }

function displayRate(rate) {
  if (!rate) return '—'
  if (rate.per_unit_cents != null) return '¥' + (rate.per_unit_cents / 100).toFixed(2) + ' / 销售单位'
  return (rate.rate_bps / 100).toFixed(2) + '%'
}

export function RebateManagement({ useResource, api, sessionFetch }) {
  const types = useResource('/admin/rebate-types')
  const policies = useResource('/admin/rebate-policies')
  const legacy = useResource('/admin/rules')
  const [name, setName] = useState('')
  const [filter, setFilter] = useState('')
  const [form, setForm] = useState(empty)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')
  const change = (key, value) => setForm(current => ({ ...current, [key]: value }))
  const kinds = types.value ?? []
  const grouped = new Map()
  for (const rule of [...(legacy.value ?? []).map(row => ({
    ...row, type_id: 1, per_unit_cents: row.rebate_per_unit_cents, legacy: true,
  })), ...(policies.value ?? [])]) {
    const key = rule.customer_id + ':' + rule.product_id
    if (!grouped.has(key)) grouped.set(key, { key, customer: rule.customer_id, product: rule.product_id, entries: new Map() })
    grouped.get(key).entries.set(rule.type_id, rule)
  }
  const rows = [...grouped.values()].filter(row => row.key.includes(filter.trim()))
  const selected = grouped.get(form.customer + ':' + form.product)?.entries.get(Number(form.type))
  const path = '/admin/rebate-policies/' + [form.customer, form.product, form.type].join('/')

  async function perform(action, success) {
    setError('')
    setMessage('')
    setBusy(true)
    try {
      await action()
      setMessage(success)
    } catch (err) { setError(isPolicySchemaConflict(err) ? policySchemaConflictMessage(err) : err.message) }
    finally { setBusy(false) }
  }

  function save(event) {
    event.preventDefault()
    if (!form.customer || !form.product || !form.type || !form.value.trim()) {
      setError('请选择客户、商品和返利种类，并填写返利值')
      return
    }
    const value = Math.round(Number(form.value) * 100)
    perform(async () => {
      await api(path, { rate_bps: form.method === 'rate' ? value : 0,
        per_unit_cents: form.method === 'unit' ? value : null })
      policies.refresh()
    }, '返利政策已保存')
  }

  function remove() {
    if (!window.confirm('移除该客户与商品的这项返利政策？')) return
    perform(async () => {
      const response = await sessionFetch(path, { method: 'DELETE' })
      if (!response.ok) throw await readPolicyDeleteError(response, '无法移除返利政策')
      policies.refresh()
      change('value', '')
    }, '返利政策已移除')
  }

  function edit(row, kind, rate) {
    setForm({ customer: String(row.customer), product: String(row.product), type: String(kind),
      method: rate?.per_unit_cents == null ? 'rate' : 'unit',
      value: rate ? String((rate.per_unit_cents ?? rate.rate_bps) / 100) : '' })
    setMessage('')
    setError('')
  }

  return <div className="column">
    <section className="card rule-form">
      <div className="card-title"><h2>返利种类</h2></div>
      <form onSubmit={event => {
        event.preventDefault()
        perform(async () => {
          await api('/admin/rebate-types', { name: name.trim() })
          setName('')
          types.refresh()
        }, '返利种类已添加')
      }}>
        <div className="report-fields"><label>新返利种类<input required maxLength={40}
          value={name} onChange={event => setName(event.target.value)} /></label></div>
        <button className="button secondary" disabled={busy || !name.trim()}>添加种类</button>
      </form>
    </section>
    <section className="card rule-form">
      <div className="card-title"><h2>客户商品返利政策</h2>
        <p className="muted">同一客户和商品可以设置多个种类。此处设置的正常返利优先于专属规则和客户类别默认值。</p></div>
      <form onSubmit={save}>
        <fieldset disabled={busy}>
          <div className="report-fields">
            <CatalogSelect useResource={useResource} kind="customers" label="智邦客户" value={form.customer}
              onChange={choice => change('customer', String(choice?.id ?? ''))} />
            <CatalogSelect useResource={useResource} kind="products" label="销售商品" value={form.product}
              onChange={choice => change('product', String(choice?.id ?? ''))} />
            <label>返利种类<select value={form.type} onChange={event => change('type', event.target.value)}>
              {kinds.map(kind => <option key={kind.id} value={kind.id}>{kind.name}</option>)}
            </select></label>
            <label>返利方式<select value={form.method} onChange={event => setForm({
              ...form, method: event.target.value, value: '',
            })}><option value="rate">按成交额比例</option><option value="unit">按销售单位定额</option></select></label>
            <label>{form.method === 'rate' ? '返利比例（%）' : '每销售单位返利（元）'}
              <input required type="number" min="0" max={form.method === 'rate' ? 100 : 10000} step="0.01"
                value={form.value} onChange={event => change('value', event.target.value)} />
            </label>
          </div>
          <div className="rule-actions">
            <button className="button primary">保存返利政策</button>
            {selected && !selected.legacy && <button type="button" className="button secondary"
              onClick={remove}>移除当前种类的政策</button>}
          </div>
        </fieldset>
      </form>
      {(error || message || types.error || policies.error || legacy.error) &&
        <p role="status" className={'inline-alert ' + (message ? 'success' : 'error')}>{error || message || types.error || policies.error || legacy.error}</p>}
    </section>
    <PolicyImport kind="rebate" api={api} onImported={policies.refresh} />
    <section className="card">
      <div className="filters"><label>筛选规则<input placeholder="客户 ID 或商品 ID" value={filter}
        onChange={event => setFilter(event.target.value)} /></label></div>
      <div className="table-scroll"><table>
        <thead><tr><th>客户 ID</th><th>销售商品 ID</th>
          {kinds.map(kind => <th key={kind.id}>{kind.name}</th>)}</tr></thead>
        <tbody>
          {!rows.length && <tr><td colSpan={kinds.length + 2} className="report-empty">
            {policies.value ? '暂无匹配的返利政策' : '正在加载…'}</td></tr>}
          {rows.map(row => <tr key={row.key}><td>{row.customer}</td><td>{row.product}</td>
            {kinds.map(kind => {
              const rate = row.entries.get(kind.id)
              return <td key={kind.id}><button type="button" className="text-button" disabled={busy}
                aria-label={'编辑' + kind.name} onClick={() => edit(row, kind.id, rate)}>{displayRate(rate)}</button>
                {rate?.legacy && <small>专属规则{rate.enabled ? '' : '（已停用）'}</small>}</td>
            })}
          </tr>)}
        </tbody>
      </table></div>
    </section>
  </div>
}
