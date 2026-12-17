import { useState } from 'react'
import { DefaultRuleManagement, WindowFields } from './default-rule-management.jsx'
import { CatalogSelect } from './catalog-select.jsx'
import { RebateManagement } from './rebate-management.jsx'
import { isPolicySchemaConflict, policySchemaConflictMessage, readPolicyDeleteError } from './policy-schema.js'

const blank = { customer: '', product: '', rate: '0', rebateMode: 'rate', unitAmount: '0',
  enabled: true, starts_on: '', ends_on: '', gift: false, giftProduct: '', buy: '10', give: '1',
  label: '', repeat: true, maxUses: '' }
const percent = rate => (rate / 100).toFixed(2) + '%'

export function RuleManagement(props) {
  const [mode, setMode] = useState('category')
  return <div className="column">
    <nav className="rule-actions rule-tabs" aria-label="规则类型">
      {[['category','客户类别返利'],['rebate','返利种类与政策'],['product','商品默认搭赠'],['specific','客户商品专属']].map(([key,label]) =>
        <button key={key} type="button" aria-pressed={mode === key} className={'button secondary ' + (mode === key ? 'selected' : '')}
          onClick={() => setMode(key)}>{label}</button>)}
    </nav>
    {mode === 'rebate' ? <RebateManagement {...props} /> : mode === 'specific'
      ? <SpecificRules {...props} /> : <DefaultRuleManagement key={mode} mode={mode} {...props} />}
  </div>
}

function SpecificRules({ useResource, api, sessionFetch }) {
  const rules = useResource('/admin/rules')
  const [form, setForm] = useState(blank)
  const [filter, setFilter] = useState('')
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')
  const change = (key, value) => setForm(form => ({ ...form, [key]: value }))
  const number = (key, title) => <label>{title}<input required type="number" min="1" step="1"
    value={form[key]} onChange={e => change(key, e.target.value)} /></label>
  async function perform(remove = false) {
    setError('')
    setMessage('')
    if (!form.customer || !form.product || (!remove && form.gift && !form.giftProduct)) {
      setError('请选择客户、销售商品及需要的赠品')
      return
    }
    const path = '/admin/rules/' + Number(form.customer) + '/' + Number(form.product)
    setBusy(true)
    try {
      if (remove) {
        const response = await sessionFetch(path, { method: 'DELETE' })
        if (!response.ok) throw await readPolicyDeleteError(response, '无法移除规则')
        setForm(blank)
      } else {
        await api(path, {
          rebate_bps: form.rebateMode === 'rate' ? Math.round(Number(form.rate) * 100) : 0,
          rebate_per_unit_cents: form.rebateMode === 'unit' ? Math.round(Number(form.unitAmount) * 100) : null,
          enabled: form.enabled, starts_on: form.starts_on || null, ends_on: form.ends_on || null,
          gift: form.gift ? { product_id: Number(form.giftProduct), buy_quantity: Number(form.buy),
            quantity: Number(form.give), label: form.label, repeat: form.repeat,
            max_uses: form.repeat && form.maxUses ? Number(form.maxUses) : null } : null,
        })
      }
      setMessage(remove ? '已移除专属规则，使用默认规则。' : '规则已保存。')
      rules.refresh()
    } catch (err) { setError(isPolicySchemaConflict(err) ? policySchemaConflictMessage(err) : err.message) }
    finally { setBusy(false) }
  }
  const visible = (rules.value ?? []).filter(row =>
    [row.customer_id, row.product_id, row.gift_product_id, row.label].some(value =>
      String(value ?? '').toLowerCase().includes(filter.trim().toLowerCase())))
  const existing = (rules.value ?? []).some(row => row.customer_id === Number(form.customer) && row.product_id === Number(form.product))
  const edit = row => {
    setError('')
    setMessage('')
    setForm({ customer: String(row.customer_id), product: String(row.product_id), rate: String(row.rebate_bps / 100),
      rebateMode: row.rebate_per_unit_cents == null ? 'rate' : 'unit', unitAmount: String((row.rebate_per_unit_cents ?? 0) / 100),
      enabled: row.enabled, starts_on: row.starts_on ?? '', ends_on: row.ends_on ?? '',
      gift: row.gift_product_id != null, giftProduct: String(row.gift_product_id ?? ''), buy: String(row.buy_quantity ?? 10),
      give: String(row.gift_quantity ?? 1), label: row.label ?? '', repeat: row.repeat_gift, maxUses: row.max_gift_uses ?? '' })
  }
  return <div className="column">
    <section className="card rule-form">
      <div className="card-title"><h2>客户商品规则</h2>
        <p className="muted">有效的专属规则优先。零返利或关闭搭赠也会覆盖默认规则。停用或过期后按默认规则执行。</p></div>
      <form onSubmit={e => { e.preventDefault(); perform() }}>
        <fieldset disabled={busy}>
          <div className="report-fields">
            <CatalogSelect useResource={useResource} kind="customers" label="智邦客户" value={form.customer}
              onChange={choice => change('customer', choice?.id ?? '')} />
            <CatalogSelect useResource={useResource} kind="products" label="销售商品" value={form.product}
              onChange={choice => change('product', choice?.id ?? '')} />
            <label>返利方式<select value={form.rebateMode} onChange={e => change('rebateMode', e.target.value)}>
              <option value="rate">按成交额比例</option><option value="unit">按销售单位定额</option>
            </select></label>
            {form.rebateMode === 'rate' ?
              <label>返利比例（%）<input required type="number" min="0" max="100" step="0.01"
                value={form.rate} onChange={e => change('rate', e.target.value)} /></label> :
              <label>每销售单位返利（元）<input required type="number" min="0" max="10000" step="0.01"
                value={form.unitAmount} onChange={e => change('unitAmount', e.target.value)} /></label>}
          </div>
          <WindowFields value={form} change={change} />
          <label className="check-field"><input type="checkbox" checked={form.gift}
            onChange={e => change('gift', e.target.checked)} />启用搭赠</label>
          {form.gift && <div className="report-fields">
            <CatalogSelect useResource={useResource} kind="products" label="赠品商品" value={form.giftProduct}
              onChange={choice => change('giftProduct', choice?.id ?? '')} />
            {number('buy', '每买数量')}
            {number('give', '赠送数量')}
            <label>规则名称<input required maxLength={120} value={form.label} onChange={e => change('label', e.target.value)} /></label>
            <label>计赠方式<select value={form.repeat ? 'repeat' : 'once'} onChange={e => change('repeat', e.target.value === 'repeat')}>
              <option value="repeat">每满门槛赠一次</option><option value="once">达标只赠一次</option>
            </select></label>
            {form.repeat && <label>每单最多赠几次<input type="number" min="1" max="100000" step="1"
              value={form.maxUses} onChange={e => change('maxUses', e.target.value)} /></label>}
          </div>}
          <div className="rule-actions">
            <button className="button primary" type="submit">{busy ? '处理中…' : '保存规则'}</button>
            <button className="button secondary" type="button" onClick={() => { setForm(blank); setError(''); setMessage('') }}>清空</button>
            {existing && <button className="button secondary" type="button"
              onClick={() => { if (window.confirm('移除该客户商品组合的专属规则？')) perform(true) }}>移除规则</button>}
          </div>
        </fieldset>
        {(error || message) && <p role="status" className={error ? 'error' : 'muted'}>{error || message}</p>}
      </form>
    </section>
    <section className="card">
      <div className="filters"><label>筛选规则<input placeholder="客户 ID、商品 ID 或规则名称" value={filter}
        onChange={e => setFilter(e.target.value)} /></label></div>
      <div className="table-scroll"><table>
        <thead><tr><th>客户 ID</th><th>销售商品 ID</th><th>返利</th><th>搭赠</th><th>生效区间</th><th>操作</th></tr></thead>
        <tbody>
          {!visible.length && <tr><td colSpan={6} className="report-empty">{rules.error || (rules.value ? '暂无匹配规则' : '正在加载…')}</td></tr>}
          {visible.map(row => <tr key={row.customer_id + ':' + row.product_id}>
            <td>{row.customer_id}</td><td>{row.product_id}</td>
            <td>{row.rebate_per_unit_cents == null ? percent(row.rebate_bps) : '¥' + (row.rebate_per_unit_cents / 100).toFixed(2) + ' / 销售单位'}</td>
            <td>{row.gift_product_id == null ? '无' : <>{row.label}<small>买 {row.buy_quantity} 赠 {row.gift_quantity} · 商品 ID {row.gift_product_id}</small>
              <small>{row.repeat_gift ? (row.max_gift_uses ? '循环，最多 ' + row.max_gift_uses + ' 次' : '循环') : '达标赠一次'}</small></>}</td>
            <td>{row.enabled ? '已启用' : '已停用'}<small>{row.starts_on || '不限起日'} 至 {row.ends_on || '不限截止日'}</small></td>
            <td><button className="text-button" disabled={busy} onClick={() => edit(row)}>编辑</button></td>
          </tr>)}
        </tbody>
      </table></div>
    </section>
  </div>
}
