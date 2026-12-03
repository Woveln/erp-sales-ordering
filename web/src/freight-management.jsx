import { useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'

const rulePath = '/admin/freight'
const price = cents => (cents / 100).toFixed(2)

export function FreightManagement({ api, useResource }) {
  const [customer, setCustomer] = useState('')
  const [product, setProduct] = useState('')
  const [amount, setAmount] = useState('')
  const [filters, setFilters] = useState({})
  const [offset, setOffset] = useState(0)
  const [refresh, setRefresh] = useState(0)
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')
  const query = new URLSearchParams({ ...filters, offset })
  const { value: page, error: listError } = useResource(`${rulePath}?${query}`, refresh)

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
    setBusy(true)
    try {
      await api(`${rulePath}/${customer}/${product}`, { unit_cents: cents }, 'PUT')
      filter({ customer_id: customer, product_id: product })
      setRefresh(value => value + 1)
      setNotice('运费规则已保存。')
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  async function remove(row) {
    if (!window.confirm('删除这条运费规则？新开订单时该客户的此商品运费按 0 元计算。')) return
    setBusy(true)
    setNotice('')
    setError('')
    try {
      await api(`${rulePath}/${row.customer_id}/${row.product_id}`, undefined, 'DELETE')
      setOffset(0)
      setRefresh(value => value + 1)
      setNotice('运费规则已删除。')
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return <div className="column">
    <section className="card rule-form">
      <div className="card-title"><h2>设置客户商品运费</h2>
        <p className="muted">按销售数量（含搭赠商品）乘以每单位运费，合计写入智邦合同「运费参考」自定义字段，不写入运杂费，也不计入合同金额。</p></div>
      <form onSubmit={save}>
        <fieldset disabled={busy}>
          <div className="report-fields">
            <CatalogSelect useResource={useResource} kind="customers" label="客户" value={customer}
              disabled={busy} required onChange={choice => setCustomer(choice?.id ?? '')} />
            <CatalogSelect useResource={useResource} kind="products" label="商品" value={product}
              disabled={busy} required onChange={choice => setProduct(choice?.id ?? '')} />
            <label>每单位运费（元）<input min="0" max="10000" step="0.01" type="number" required
              value={amount} onChange={event => setAmount(event.target.value)} /></label>
          </div>
          <div className="rule-actions">
            <button className="button primary" type="submit">保存运费规则</button>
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
        <table><thead><tr><th scope="col">客户 ID</th><th scope="col">商品 ID</th>
          <th scope="col" className="numeric">每单位运费（元）</th><th scope="col">操作</th></tr></thead>
        <tbody>{!page?.rates.length && <tr><td colSpan={4} className="report-empty">
          {listError || (page ? '没有符合条件的运费规则。' : '正在读取运费规则…')}
        </td></tr>}{page?.rates.map(row => <tr key={`${row.customer_id}/${row.product_id}`}>
          <td>{row.customer_id}</td><td>{row.product_id}</td><td className="numeric">{price(row.unit_cents)}</td>
          <td><div className="rule-row-actions"><button className="text-button" disabled={busy} onClick={() => {
            setCustomer(String(row.customer_id))
            setProduct(String(row.product_id))
            setAmount(price(row.unit_cents))
          }}>编辑</button>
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
  </div>
}
