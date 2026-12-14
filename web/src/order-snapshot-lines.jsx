import React from 'react'
import { snapshotConversion, snapshotMoney, snapshotLineTotal } from './orders-inline.js'
import { snapshotLineBusinessType } from './line-business-types.js'

export function OrderSnapshotLines({ snapshot, staff }) {
  const lines = snapshot?.lines
  return <div className="order-inline-details">
    <div className="table-scroll" role="region" aria-label="订单快照商品明细" tabIndex={0}>
      <table className="order-snapshot-lines"><thead><tr>
        <th scope="col">商品 / 编码</th><th scope="col">类型</th><th scope="col">业务类型</th><th scope="col">数量 / 销售单位</th>
        {staff && <th scope="col" className="numeric">常用换算</th>}
        <th scope="col" className="numeric">成交单价</th><th scope="col" className="numeric">分摊优惠</th>
        <th scope="col" className="numeric">优惠后行总价</th>
      </tr></thead><tbody>{lines?.length ? lines.map((line, index) => <tr key={index}>
        <td><strong>{line.name || '—'}</strong><small>{line.code || '—'}</small></td>
        <td>{line.gift ? <span className="badge approved">赠品</span> : '销售'}</td>
        <td>{snapshotLineBusinessType(line)}</td>
        <td>{line.quantity ?? '—'} {line.unit || '—'}</td>
        {staff && <td className="numeric">{snapshotConversion(line)}</td>}
        <td className="numeric">{snapshotMoney(line.price_cents)}</td>
        <td className="numeric">{snapshotMoney(line.discount_cents)}</td>
        <td className="numeric"><strong>{snapshotMoney(snapshotLineTotal(line))}</strong></td>
      </tr>) : <tr><td colSpan={staff ? 8 : 7}>暂无历史商品快照</td></tr>}</tbody></table>
    </div>
  </div>
}
