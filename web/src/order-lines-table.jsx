import { Fragment } from 'react'
import { moneyText, contractDetailFields, contractDetailOf, lineContractTotals, linePriceState,
  priceSourceClass, priceSourceHint, canRemoveGiftLine } from './order-lines.js'

/** 主表「返利 / 运费」窄列：合计返利来自合同明细，运费非零才显示并标色。 */
export function LineContractTotals({ totals, gift = false }) {
  const rebate = gift ? '不计返利'
    : totals.rebateCents == null ? '—' : moneyText(totals.rebateCents)
  return <div className="line-totals-value">
    <span className={'line-rebate' + (gift || totals.rebateCents == null ? ' is-muted' : '')}
      title={gift ? '搭赠行不计返利' : totals.rebateCents == null
        ? '合同未映射合计返利字段，暂不显示' : '这一行将写入智邦合同的合计返利'}>{rebate}</span>
    {totals.freightCents > 0 && <span className="line-freight"
      title="按客户商品运费规则计算，写入合同运费参考，不计入合同金额">运费 {moneyText(totals.freightCents)}</span>}
  </div>
}

/** 合同明细展开区：业务类型、赠送标记、单件/合计返利、单件/合计运费、运费支付方式、物流公司。 */
export function ContractDetailChips({ detail, gift = false }) {
  return <dl className="contract-chips">{contractDetailFields(detail, { gift }).map(field =>
    <div key={field.key} className={field.missing ? 'is-missing' : undefined}>
      <dt>{field.label}</dt><dd>{field.value}</dd></div>)}</dl>
}

/**
 * 开单明细主表（Issue #14 方案 A）：主行精简，行内「明细」展开合同字段。
 * 成交价只认本次试算结果；展开态由父组件持有，试算重算后不塌陷。
 */
export function OrderLinesTable({
  items = [], quote = null, quoteReady = false, quoteStatus = null, busy = false,
  lineErrorsByProduct = new Map(), expandedLines = {}, onToggleDetail, onChangeLine, onRemove,
  manualGiftIds = new Set(), onRemoveGift,
}) {
  const giftLines = quoteReady && quote ? quote.lines.filter(line => line.gift) : []
  return <div className="table-scroll order-lines-scroll" role="region" aria-labelledby="product-lines" tabIndex={0}>
    <table className="order-lines">
      <colgroup>
        <col className="order-col-product" /><col className="order-col-unit" /><col className="order-col-quantity" />
        <col className="order-col-price" /><col className="order-col-amount" /><col className="order-col-totals" />
        <col className="order-col-actions" />
      </colgroup>
      <thead><tr><th scope="col">商品<span className="required-mark" aria-label="必填">*</span></th>
        <th scope="col">单位</th>
        <th scope="col">数量<span className="required-mark" aria-label="必填">*</span></th>
        <th scope="col" className="numeric">成交单价</th>
        <th scope="col" className="numeric">金额</th>
        <th scope="col" className="line-totals-col">返利 / 运费</th>
        <th scope="col" aria-label="操作" /></tr></thead>
      <tbody>
        {items.map((item, index) => {
          const quoteLine = quoteReady && quote
            ? quote.lines.find(line => !line.gift && line.product_id === item.product_id)
            : null
          const priceState = linePriceState({ quoteReady, quoteStatus, quoteLine })
          // 价格来源只靠颜色区分，原因收进悬浮提示，不再占行位。
          const sourceHint = quoteReady ? priceSourceHint(quoteLine) : ''
          const sourceClass = priceState.cents == null ? '' : priceSourceClass(quoteLine)
          const lineError = lineErrorsByProduct.get(item.product_id) ?? null
          const detail = contractDetailOf(quoteLine)
          const totals = lineContractTotals(detail)
          // 行 key 不依赖 product_id 唯一：同一商品允许再有一条手工搭赠，
          // 行序或商品行自带的 row_key 才是明细行的身份。
          const rowKey = item.row_key ?? 'row-' + index
          const open = !!expandedLines[rowKey]
          const detailId = 'line-detail-' + rowKey
          return <Fragment key={rowKey}>
            <tr className={'line-row' + (open ? ' is-open' : '')}>
              <td className="line-product"><strong>{item.product.name}</strong><small>{[item.product.code, item.product.model]
                .filter(Boolean).join(' · ') || '无型号'}</small></td>
              <td>{(item.product.units?.length ?? 0) > 1
                ? <select aria-label={item.product.name + '单位'} disabled={busy} value={String(item.unit_id ?? '')}
                  onChange={event => onChangeLine(item.product_id, { unit_id: event.target.value ? Number(event.target.value) : null })}>
                  {item.product.units.map(unit => <option key={unit.unit_id} value={String(unit.unit_id)}>{unit.name}</option>)}
                </select>
                : item.product.unit}</td>
              <td><div className="quantity"><input aria-label={item.product.name + '数量'} type="number" min="1" max="100000" required
                disabled={busy} value={item.quantity} onChange={event => onChangeLine(item.product_id, { quantity: event.target.value })} />
                {(item.product.minimum_quantity > 1 || item.product.quantity_multiple > 1) &&
                  <small>{item.product.minimum_quantity} 起订 · {item.product.quantity_multiple} 的倍数</small>}
              </div></td>
              <td className="numeric">{lineError
                ? <span className="price-unavailable" title={lineError.message}>—</span>
                : priceState.cents == null
                  ? <span className="muted">{priceState.pending ? '计算中…' : '—'}</span>
                  : <span className={'line-price ' + sourceClass} title={sourceHint || undefined}>{moneyText(priceState.cents)}</span>}</td>
              <td className="numeric">{lineError || priceState.cents == null
                ? '—' : moneyText(priceState.cents * Number(item.quantity || 0))}</td>
              <td className="line-totals"><LineContractTotals totals={totals} /></td>
              <td className="line-actions">
                <button type="button" className="text-button line-detail-toggle" aria-expanded={open}
                  aria-controls={detailId} disabled={busy} onClick={() => onToggleDetail(rowKey)}>
                  明细<span className="line-detail-caret" aria-hidden="true">{open ? '▴' : '▾'}</span></button>
                <button className="icon-button" disabled={busy} aria-label={'移除' + item.product.name}
                  onClick={() => onRemove(item)}><span aria-hidden="true">✕</span></button>
              </td>
            </tr>
            {lineError && <tr className="line-problem-row">
              <td colSpan={7}><small className="line-problem" role="alert">{lineError.message}</small></td>
            </tr>}
            {open && <tr className="line-detail-row">
              <td colSpan={7}><div className="line-detail" id={detailId}>
                {quoteReady
                  ? <ContractDetailChips detail={detail} />
                  : <p className="muted" role="status">这一行还没通过试算：改正下方的提示后，这里会显示将写入智邦合同的明细字段。</p>}
                <div className="line-fields">
                  <label>备注<input aria-label={item.product.name + '明细备注'} maxLength={200} value={item.note ?? ''}
                    disabled={busy} onChange={event => onChangeLine(item.product_id, { note: event.target.value })} /></label>
                  <label>积分<input aria-label={item.product.name + '积分'} type="number" min="0" step="1"
                    value={item.points ?? 0} disabled={busy}
                    onChange={event => onChangeLine(item.product_id, { points: event.target.value })} /></label>
                </div>
                {quoteReady && !detail && <p className="muted">合同明细字段未配置：这一行只写商品、数量与单价；配置映射后这里会显示将写入智邦合同的值。</p>}
              </div></td>
            </tr>}
          </Fragment>
        })}
        {giftLines.map((line, index) => {
          const key = 'gift-' + line.product_id + '-' + (line.source_product_id ?? '') + '-' + index
          const detail = contractDetailOf(line)
          const totals = lineContractTotals(detail)
          const open = !!expandedLines[key]
          const detailId = 'line-detail-gift-' + index
          const manualGift = line.rule_source === 'manual'
          return <Fragment key={key}>
            <tr className={'line-row line-gift-row' + (open ? ' is-open' : '')}>
              <td className="line-product"><strong>{line.name}</strong><small>{[line.code, '搭赠']
                .filter(Boolean).join(' · ')}</small></td>
              <td>{line.unit}</td>
              <td className="numeric">{line.quantity}</td>
              <td className="numeric"><span className="gift-tag">搭赠</span></td>
              <td className="numeric muted">—</td>
              <td className="line-totals"><LineContractTotals totals={totals} gift /></td>
              <td className="line-actions"><button type="button" className="text-button line-detail-toggle"
                aria-expanded={open} aria-controls={detailId} onClick={() => onToggleDetail(key)}>
                明细<span className="line-detail-caret" aria-hidden="true">{open ? '▴' : '▾'}</span></button>
                {/* 只有 manual_terms.gifts 里登记过的手工赠品才能撤；规则自动生成的搭赠不给入口。 */}
                {canRemoveGiftLine(line, manualGiftIds) && <button className="icon-button" disabled={busy}
                  aria-label={'移除赠品' + line.name} title="从本单移除这条手工搭赠"
                  onClick={() => onRemoveGift?.(line)}><span aria-hidden="true">✕</span></button>}</td>
            </tr>
            {open && <tr className="line-detail-row">
              <td colSpan={7}><div className="line-detail" id={detailId}>
                {quoteReady && <ContractDetailChips detail={detail} gift />}
                <p className="muted">{manualGift
                  ? '手工搭赠，可点行尾移除：只按数量计运费，不计成交额与返利。'
                  : line.policy ? '搭赠来源：' + line.policy + '（规则自动搭赠，随商品数量自动增减，不能再手工移除）'
                    : '规则自动搭赠，随商品数量自动增减，不能再手工移除。'}</p>
              </div></td>
            </tr>}
          </Fragment>
        })}
      </tbody>
    </table>
  </div>
}
