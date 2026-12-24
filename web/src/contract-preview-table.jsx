import { contractFieldStatusClass, moneyText } from './order-lines.js'

const amountText = value => value == null ? '—' : moneyText(value)

export function ContractPreviewTable({ lines }) {
  if (!Array.isArray(lines) || !lines.length) return null
  return <table className="detail-status">
    <thead><tr><th>商品</th><th>业务类型</th><th>上报单位</th><th>上报数量</th><th>上报单价</th><th>上报金额</th><th>辅助单位</th><th>辅助数量</th><th>运费</th><th>优惠后总价计算</th><th>返利</th><th>实收金额</th><th>智邦明细字段</th></tr></thead>
    <tbody>{lines.map((line, index) => <tr key={index}>
      <td>{line.product}{line.gift ? <span className="badge pending">{line.gift_origin === 'manual' ? '手工赠送' : '搭赠'}</span> : null}
        {line.conversion_error && <small className="error" role="alert">{line.conversion_error}</small>}</td>
      <td>{line.business_type}</td>
      <td>{line.contract_unit_name ?? '—'}</td>
      <td className="numeric">{line.contract_quantity ?? '—'}</td>
      <td className="numeric">{amountText(line.contract_price_cents)}</td>
      <td className="numeric">{amountText(line.contract_amount_cents)}</td>
      <td>{line.auxiliary_unit || '—'}</td>
      <td className="numeric">{line.auxiliary_quantity || '—'}</td>
      <td className="numeric">{amountText(line.freight_cents)}</td>
      <td className="numeric">{amountText(line.discounted_total_cents)}</td>
      <td className="numeric">{amountText(line.rebate_cents)}</td>
      <td className="numeric">{amountText(line.receipt_amount_cents)}</td>
      <td>{line.fields?.filter(field => field.field !== 'sysIcusIInheritIdIidI4637').map((field, fieldIndex) => <span key={fieldIndex}
        className={`badge ${contractFieldStatusClass(field.status)}`}
        title={field.field}>{field.label} {field.value} {field.status}</span>)}</td>
    </tr>)}</tbody>
  </table>
}
