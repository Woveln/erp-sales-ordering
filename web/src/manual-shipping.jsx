import { useEffect, useRef, useState } from 'react'
import { manualConflictMessage, matchShippingSelection } from './shipping-selection.js'
import { ShippingAddressPicker } from './shipping-address.jsx'

function describe(row) {
  return `收货人：${row.recipient || '无'}，手机：${row.mobile || '无'}，电话：${row.phone || '无'}，地址：${row.address || '无'}，邮编：${row.postal_code || '无'}`
}

export function ManualShipping({ order, selection, api, disabled, onRefresh, onSettled }) {
  const sequence = useRef(0)
  useEffect(() => () => { sequence.current++ }, [order.id])
  const [view, setView] = useState(null)
  const [selected, setSelected] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const row = view?.addresses?.find(item => item.address_id === selected)
  async function request(write) {
    if (busy || disabled) return
    if (write && !row) return
    if (write && view.has_existing && !window.confirm(`确认替换合同 ${order.zhibang_number} 的收货地址？\n原：${describe(view.current)}\n新：${describe(row)}`)) return
    const path = `/orders/${encodeURIComponent(order.id)}/shipping-address`
    const ticket = ++sequence.current
    const active = () => ticket === sequence.current
    setBusy(true)
    setError('')
    setSelected('')
    setView(null)
    try {
      const result = write ? await api(path, {
        confirmation_id: view.confirmation_id,
        expected_address_revision: view.address_revision,
        replace_existing: view.has_existing === true,
        address_id: row.address_id,
        expected_address_version: row.address_version,
        expected_contract_version: view.contract_version,
      }, 'PUT') : await api(path)
      if (!active()) return
      setView(result)
      if (!write && !result.has_existing) setSelected(matchShippingSelection(result.addresses, selection)?.address_id ?? '')
    } catch (err) {
      if (!active()) return
      if (write && err.status === 409) {
        try {
          const fresh = await api(path)
          if (!active()) return
          setView(fresh)
          setError(manualConflictMessage(fresh))
        } catch (readError) { setError(readError.message) }
      } else setError(write ? `${err.message} 请重新读取现址核对，不要重复提交。` : err.message)
    } finally {
      try {
        if (active()) {
          const updated = await api(`/orders/${encodeURIComponent(order.id)}`)
          if (updated?.order?.id !== order.id || !updated.snapshot) throw new Error()
          if (active()) onRefresh(updated)
        }
      } catch {
        if (active()) {
          onRefresh(null)
          setView(null)
          setSelected('')
          setError('地址状态未刷新，旧结果不可用，请重新读取核对。')
        }
      }
      if (active()) setBusy(false)
      onSettled?.()
    }
  }
  return <section className="detail-group">
    <h3>补录或修改合同收货地址</h3>
    <button type="button" className="button secondary" disabled={disabled || busy} onClick={() => request(false)}>
      {busy ? '处理中…' : '读取合同收货地址'}
    </button>
    {error && <p className="inline-alert" role="alert">{error}</p>}
    {view && <p role="status">{view.verified ? '已核对五项收货信息' : view.writable ? '合同现址' : '合同现址（只读）'}：{describe(view.current)}</p>}
    {view?.pending && <p role="alert">上次修改结果还未确认，只能读取现址核对。请勿重复提交。</p>}
    {view?.writable && (view.addresses?.length ? <>
      <ShippingAddressPicker manual addresses={view.addresses} selection={row} disabled={disabled || busy}
        onSelect={item => setSelected(item.address_id)} onClear={() => setSelected('')} onRetry={() => request(false)} />
      {row && <p>{describe(row)}</p>}
      <button type="button" className="button primary" disabled={disabled || busy || !row} onClick={() => request(true)}>{view.has_existing ? '修改合同收货地址' : '确认补录收货地址'}</button>
    </> : <p>该客户暂无收货地址</p>)}
  </section>
}
