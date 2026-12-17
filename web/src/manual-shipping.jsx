import { useState } from 'react'
import { matchShippingSelection } from './shipping-selection.js'

function describe(row) {
  return `收货人：${row.recipient || '无'}，手机：${row.mobile || '无'}，电话：${row.phone || '无'}，地址：${row.address || '无'}，邮编：${row.postal_code || '无'}`
}

export function ManualShipping({ order, selection, api, disabled }) {
  const [view, setView] = useState(null)
  const [selected, setSelected] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const row = view?.addresses?.find(item => item.address_id === selected)
  async function request(write) {
    if (busy || disabled) return
    if (write && (!row || !window.confirm(`确认修改合同 ${order.zhibang_number} 的收货地址？\n原：${describe(view.current)}\n新：${describe(row)}`))) return
    setBusy(true)
    setError('')
    setSelected('')
    setView(null)
    try {
      const path = `/orders/${encodeURIComponent(order.id)}/shipping-address`
      const result = write ? await api(path, {
        address_id: row.address_id,
        expected_address_version: row.address_version,
        expected_contract_version: view.contract_version,
      }, 'PUT') : await api(path)
      setView(result)
      if (!write) setSelected(matchShippingSelection(result.addresses, selection)?.address_id ?? '')
    } catch (err) {
      setError(write ? `${err.message} 请重新读取现址核对，不要重复提交。` : err.message)
    } finally {
      setBusy(false)
    }
  }
  return <section className="detail-group">
    <h3>补录或修改合同收货地址</h3>
    <button type="button" className="button secondary" disabled={disabled || busy} onClick={() => request(false)}>
      {busy ? '处理中…' : '读取合同收货地址'}
    </button>
    {error && <p className="inline-alert" role="alert">{error}</p>}
    {view && <p role="status">{view.verified ? '已核对五项收货信息' : view.writable ? '合同现址' : '合同现址（只读）'}：{describe(view.current)}</p>}
    {view?.writable && (view.addresses?.length ? <>
      <label>本客户收货地址<select style={{maxWidth: '100%'}} value={selected} onChange={event => setSelected(event.target.value)}>
        <option value="">请选择</option>
        {view.addresses.map(item => <option key={item.address_id} value={item.address_id}>{describe(item)}</option>)}
      </select></label>
      {row && <p>{describe(row)}</p>}
      <button type="button" className="button primary" disabled={disabled || busy || !row} onClick={() => request(true)}>修改合同收货地址</button>
    </> : <p>该客户暂无收货地址</p>)}
  </section>
}
