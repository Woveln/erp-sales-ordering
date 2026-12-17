import { useId } from 'react'
import { defaultShippingAddressStatus, shippingPhoneLines } from './shipping-selection.js'

function addressSelected(selection, row) {
  return Boolean(selection && row
    && selection.address_id === row.address_id
    && selection.address_version === row.address_version)
}

export function ShippingAddressPicker({
  addresses = [], selection = null, status = {}, loading = false, error = '',
  disabled = false, busy = false, historical = null, writeEnabled = null,
  onSelect = () => {}, onClear = () => {}, onRetry = () => {},
}) {
  const name = useId()
  const writeDisabled = writeEnabled === false
  const blankChecked = !selection && (
    ['optional', 'empty', 'error'].includes(status.state)
    || (status.state === 'loading' && !status.blockReason)
  )
  const defaultStatus = defaultShippingAddressStatus(addresses)
  const historyPhones = historical ? shippingPhoneLines(historical) : []
  const showHistory = Boolean(historical && !selection && !status.selected)
  const canRetry = !loading
  const canClearAction = Boolean(selection) && !loading && status.state !== 'loading'
  return <fieldset className="shipping-address-field wide-field" disabled={disabled || busy}>
    <legend>客户收货地址<span className="muted">（可不选）</span></legend>
    <p className="shipping-address-help">选择后将随本单保存为收货信息；是否自动写入并回读以当前能力和订单核对状态为准。留空不会写入或清除智邦合同地址，可稍后在智邦合同修改中补录。</p>
    {writeDisabled && !(status.notice && status.notice.includes('暂不能自动写入')) &&
      <p className="shipping-address-capability" role="status">当前仅可读取客户地址，暂不能自动写入智邦合同；可留空开单，稍后在智邦合同修改中补录收货地址。</p>}
    {showHistory && <div className="shipping-address-history" role="note">
      <strong>历史收货信息（仅供核对，不会自动套用）</strong>
      <span>{historical.recipient || '未登记收件人'}</span>
      {historyPhones.length > 0 && <span>{historyPhones.map(line => line.label + ' ' + line.value).join(' · ')}</span>}
      <span>{historical.address || '地址未填写'}{historical.postal_code ? ' · 邮编 ' + historical.postal_code : ''}</span>
    </div>}
    {status.notice && <p className={'shipping-address-notice' + (status.tone ? ' is-' + status.tone : '')}
      role={status.tone === 'error' ? 'alert' : 'status'}>
      {status.notice}
    </p>}
    <div className="shipping-address-list">
      <label className={'shipping-address-option' + (blankChecked ? ' is-selected' : '')}>
        <input type="radio" name={name} value="" checked={blankChecked}
          onChange={onClear} />
        <span className="shipping-address-body">
          <strong>不使用客户地址（留空）</strong>
          <small>本次不填写收货地址，不调用智邦地址写入或清除。</small>
        </span>
      </label>
      {addresses.map(row => {
        const selected = addressSelected(selection, row)
        const phones = shippingPhoneLines(row)
        return <label key={row.address_id + '\u0000' + row.address_version}
          className={'shipping-address-option' + (selected ? ' is-selected' : '')}>
          <input type="radio" name={name} value={row.address_id} checked={selected}
            onChange={() => onSelect(row)} />
          <span className="shipping-address-body">
            <span className="shipping-address-head">
              <strong>{row.recipient || '未登记收件人'}</strong>
              {row.is_default === true && <span className="badge approved">
                {defaultStatus === 'ambiguous' ? '标记为默认（不唯一）' : '默认'}
              </span>}
              {row.is_default === null && <span className="badge builtin">默认状态未知</span>}
              {selected && <span className="badge current">本单已选</span>}
              {selected && writeDisabled && <span className="badge builtin">暂不可自动写入</span>}
            </span>
            <span className="shipping-address-line">{row.address || '地址未填写'}
              {row.postal_code && <small> · 邮编 {row.postal_code}</small>}
            </span>
            <span className="shipping-address-contact">
              {phones.length ? phones.map(phone => <span key={phone.label}>{phone.label} {phone.value}</span>)
                : <span>未登记电话</span>}
            </span>
          </span>
        </label>
      })}
    </div>
    {(canRetry || canClearAction) && <div className="shipping-address-actions">
      {canRetry && <button type="button" className="button secondary" disabled={disabled || busy}
        onClick={onRetry}>重新读取地址</button>}
      {canClearAction && <button type="button" className="button secondary" disabled={disabled || busy}
        onClick={onClear}>改用留空</button>}
    </div>}
  </fieldset>
}

export function ShippingStatusPanel({ meta, orderNumber = '', busy = false, disabled = false, onReconcile = () => {} }) {
  if (!meta?.recognized) return null
  return <div className={'shipping-status-panel is-' + (meta.tone || 'neutral')}
    role={meta.tone === 'error' ? 'alert' : 'status'}>
    <div className="shipping-status-heading">
      <strong>{meta.label}</strong>
      {['pending_verification', 'conflict'].includes(meta.status) && orderNumber
        && <small>订单号 {orderNumber}</small>}
    </div>
    <p>{meta.detail}</p>
    {meta.canReconcile && <div className="shipping-status-actions">
      <button type="button" className="button secondary" disabled={busy || disabled} onClick={onReconcile}>
        {busy ? '核对中…' : '只读核对收货地址'}
      </button>
    </div>}
  </div>
}

export function ShippingStatusText({ meta }) {
  if (!meta?.recognized) return <span className="muted">—</span>
  return <span className={'shipping-status-text is-' + (meta.tone || 'neutral')} title={meta.detail}>
    {meta.label}
  </span>
}
