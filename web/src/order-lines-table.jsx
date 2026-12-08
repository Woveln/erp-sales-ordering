import { Fragment } from 'react'
import { moneyText, contractDetailFields, contractDetailOf, freightLineText, freightSourceLabel,
  giftPlaceholderText, lineContractTotals, lineFreightOf, linePriceState, linePriceText,
  priceSourceClass, priceSourceHint, canRemoveGiftLine } from './order-lines.js'
import { businessTypeChoices, businessTypeNotice, businessTypeSelection, effectiveBusinessType,
  DEFAULT_GIFT_BUSINESS_TYPE, giftBusinessTypeOf, FALLBACK_BUSINESS_TYPES } from './line-business-types.js'

/**
 * 主表「返利 / 运费」窄列：合计返利来自合同明细，运费非零才显示。
 * 运费后跟「规则/手动 + 每单位金额」，来源用文字标出，不只靠颜色（Issue #25）。
 */
export function LineContractTotals({ totals, freight = null, gift = false }) {
  const freightTotal = freight?.totalCents != null && freight.totalCents > 0 ? freight.totalCents : null
  const freightUnit = freight?.unitCents
  const freightLabel = freightSourceLabel(freight?.source)
  const rebate = gift ? '不计返利'
    : totals.rebateCents == null ? '—' : moneyText(totals.rebateCents)
  return <div className="line-totals-value">
    <span className={'line-rebate' + (gift || totals.rebateCents == null ? ' is-muted' : '')}
      title={gift ? '搭赠行不计返利' : totals.rebateCents == null
        ? '合同未映射合计返利字段，暂不显示' : '这一行将写入智邦合同的合计返利'}>{rebate}</span>
    {freightTotal != null && <span className="line-freight"
      title={'运费来源：' + (freightLabel || '规则') + (freightUnit != null ? ' · 每单位 ' + moneyText(freightUnit) : '')
        + ' · 写入合同运费参考，不计入合同金额'}>
      运费 {moneyText(freightTotal)}
      {!!freightLabel && <small className={'line-freight-source is-' + (freight?.source ?? 'rule')}>
        {freightLabel}{freightUnit != null ? ' ' + moneyText(freightUnit) + '/单位' : ''}</small>}
    </span>}
  </div>
}

/** 合同明细展开区：业务类型、单件/合计返利、单件/合计运费、运费支付方式、物流公司。 */
export function ContractDetailChips({ detail, gift = false }) {
  return <dl className="contract-chips">{contractDetailFields(detail, { gift }).map(field =>
    <div key={field.key} className={field.missing ? 'is-missing' : undefined}>
      <dt>{field.label}</dt><dd>{field.value}</dd></div>)}</dl>
}

/**
 * 明细行「业务类型」下拉：选项来自智邦配置，历史值不在当前选项时保留为不可选中的旧值，
 * 不静默改值。搭赠行的缺省值是「赠送」，正常行是「正常」。
 */
function LineBusinessTypeSelect({ label, busy = false, value = '', gift = false, options, onChange }) {
  const selection = businessTypeSelection({ value, gift, options })
  return <>
    <select className={'line-business-type-select' + (selection.missing ? ' is-historical' : '')}
      aria-label={label} title={selection.hint || '这一行写入智邦合同的业务类型'}
      disabled={busy} value={selection.value}
      onChange={event => onChange(event.target.value)}>
      {businessTypeChoices(options, selection.value).map(option => <option key={option.value}
        value={option.value} disabled={option.historical || undefined}>{option.label}</option>)}
    </select>
    {selection.missing && <small className="line-business-type-warning" role="status">{selection.hint}</small>}
  </>
}

/**
 * 开单明细主表（Issue #14 方案 A）：主行精简，行内「明细」展开合同字段。
 * 成交价只认本次试算结果；展开态由父组件持有，试算重算后不塌陷。
 */
export function OrderLinesTable({
  items = [], quote = null, quoteReady = false, quoteStatus = null, busy = false,
  lineErrorsByProduct = new Map(), lastGiftCount = null, expandedLines = {}, onToggleDetail,
  onChangeLine, onRemove, manualGiftIds = new Set(), onRemoveGift,
  businessTypeOptions = FALLBACK_BUSINESS_TYPES, businessTypeStatus = null,
  onRetryBusinessTypes = null, onChangeGiftBusinessType = null, giftBusinessTypes = null,
}) {
  const businessNotice = businessTypeNotice(businessTypeStatus ?? {})
  // 选项为空时仍按兜底两项渲染，避免下拉变成只有一条不可选中的旧值。
  const typeOptions = businessTypeOptions?.length ? businessTypeOptions : FALLBACK_BUSINESS_TYPES
  const giftTypeValue = line => {
    if (!giftBusinessTypes) return undefined
    if (giftBusinessTypes instanceof Map) return giftBusinessTypes.get(Number(line.product_id))
    return giftBusinessTypes[line.product_id]
  }
  // items 里的赠品行已由主表渲染；这里只列规则自动搭赠和旧 manual_terms.gifts，
  // 避免同一条赠品出现两次。row_key 是 item 赠品行的身份。
  const itemRowKeys = new Set(items.map(item => item.row_key).filter(Boolean))
  const giftLines = quoteReady && quote
    ? quote.lines.filter(line => line.gift && !(line.row_key && itemRowKeys.has(line.row_key)))
    : []
  // 试算没完成时搭赠区不能整块消失（Issue #16），算不出时给一行占位说明。
  // lastGiftCount 是最近一次成功试算的搭赠行数，整单失败时用于判断自动搭赠是否需要占位。
  const giftPlaceholder = giftPlaceholderText({ quoteReady, quoteStatus, giftLines, items,
    lineErrorsByProduct, manualGiftIds, lastGiftCount })
  return <>
    {businessNotice.text && <div className={'business-type-notice is-' + businessNotice.tone}
      role={businessNotice.tone === 'error' ? 'alert' : 'status'}>
      <span>{businessNotice.text}</span>
      {businessNotice.retry && onRetryBusinessTypes && <button type="button" className="text-button"
        disabled={!!businessTypeStatus?.loading} onClick={onRetryBusinessTypes}>
        {businessTypeStatus?.loading ? '刷新中…' : '重试'}</button>}
    </div>}
    <div className="table-scroll order-lines-scroll" role="region" aria-labelledby="product-lines" tabIndex={0}>
    <table className="order-lines">
      <colgroup>
        <col className="order-col-product" /><col className="order-col-unit" /><col className="order-col-business" />
        <col className="order-col-quantity" /><col className="order-col-price" /><col className="order-col-amount" />
        <col className="order-col-totals" /><col className="order-col-actions" />
      </colgroup>
      <thead><tr><th scope="col">商品<span className="required-mark" aria-label="必填">*</span></th>
        <th scope="col">单位</th>
        <th scope="col">业务类型</th>
        <th scope="col">数量<span className="required-mark" aria-label="必填">*</span></th>
        <th scope="col" className="numeric">成交单价</th>
        <th scope="col" className="numeric">金额</th>
        <th scope="col" className="line-totals-col">返利 / 运费</th>
        <th scope="col" aria-label="操作" /></tr></thead>
      <tbody>
        {items.map((item, index) => {
          // 行 key 不依赖 product_id 唯一：同一商品允许正常行 + 多条赠品行，
          // row_key 才是明细行的身份；旧数据没有时退回 index 占位。
          const rowKey = item.row_key ?? 'row-' + index
          const declaredGift = effectiveBusinessType({ value: item.business_type, gift: false })
            === DEFAULT_GIFT_BUSINESS_TYPE
          const quoteLine = quoteReady && quote
            ? (quote.lines.find(line => line.row_key === rowKey)
              ?? quote.lines.find(line => line.product_id === item.product_id
                && !!line.gift === declaredGift))
            : null
          const giftItem = declaredGift || !!quoteLine?.gift
          const priceState = linePriceState({ quoteReady, quoteStatus, quoteLine })
          // 逐行降级：合法行照常给价，失败行给「待修复」而不是裸「—」。
          const lineError = lineErrorsByProduct.get(item.product_id) ?? null
          const priceText = linePriceText({ quoteReady, quoteStatus, quoteLine, lineError })
          // 价格来源只靠颜色区分，原因收进悬浮提示，不再占行位。
          const sourceHint = quoteReady && !lineError ? priceSourceHint(quoteLine) : ''
          const sourceClass = priceState.cents == null || lineError ? '' : priceSourceClass(quoteLine)
          // 这一行有没有通过本次试算：行级失败行不展示合同明细与运费口径。
          const quoted = quoteReady && !!quoteLine && !lineError
          const detail = contractDetailOf(quoteLine)
          const totals = lineContractTotals(detail)
          const freight = lineFreightOf(quoteLine, item.quantity)
          const open = !!expandedLines[rowKey]
          const detailId = 'line-detail-' + rowKey
          return <Fragment key={rowKey}>
            <tr className={'line-row' + (giftItem ? ' line-gift-row' : '') + (open ? ' is-open' : '')}>
              <td className="line-product"><strong>{item.product.name}</strong><small>{[item.product.code,
                giftItem ? '搭赠' : item.product.model].filter(Boolean).join(' · ') || '无型号'}</small></td>
              <td>{(item.product.units?.length ?? 0) > 1
                ? <select aria-label={item.product.name + '单位'} disabled={busy} value={String(item.unit_id ?? '')}
                  onChange={event => onChangeLine(rowKey, { unit_id: event.target.value ? Number(event.target.value) : null })}>
                  {item.product.units.map(unit => <option key={unit.unit_id} value={String(unit.unit_id)}>{unit.name}</option>)}
                </select>
                : item.product.unit}</td>
              <td className="line-business-type"><LineBusinessTypeSelect
                label={item.product.name + '业务类型'} busy={busy} options={typeOptions}
                value={effectiveBusinessType({ value: item.business_type, gift: false })}
                onChange={value => onChangeLine(rowKey, { business_type: value })} /></td>
              <td><div className="quantity"><input aria-label={item.product.name + '数量'} type="number" min="1" max="100000" required
                disabled={busy} value={item.quantity} onChange={event => onChangeLine(rowKey, { quantity: event.target.value })} />
                {(item.product.minimum_quantity > 1 || item.product.quantity_multiple > 1) &&
                  <small>{item.product.minimum_quantity} 起订 · {item.product.quantity_multiple} 的倍数</small>}
              </div></td>
              <td className="numeric">{lineError
                ? <span className="price-unavailable" title={lineError.message}>待修复</span>
                : giftItem
                  ? <span className="gift-tag">搭赠</span>
                  : priceState.cents == null
                    ? <span className="muted">{priceText}</span>
                    : <span className={'line-price ' + sourceClass} title={sourceHint || undefined}>{priceText}</span>}</td>
              <td className="numeric">{giftItem ? '—' : lineError || priceState.cents == null
                ? '—' : moneyText(priceState.cents * Number(item.quantity || 0))}</td>
              <td className="line-totals"><LineContractTotals totals={totals} freight={freight} gift={giftItem} /></td>
              <td className="line-actions">
                <button type="button" className="text-button line-detail-toggle" aria-expanded={open}
                  aria-controls={detailId} disabled={busy} onClick={() => onToggleDetail(rowKey)}>
                  明细<span className="line-detail-caret" aria-hidden="true">{open ? '▴' : '▾'}</span></button>
                <button className="icon-button" disabled={busy} aria-label={'移除' + item.product.name}
                  onClick={() => onRemove(item)}><span aria-hidden="true">✕</span></button>
              </td>
            </tr>
            {lineError && <tr className="line-problem-row">
              <td colSpan={8}><small className="line-problem" role="alert">{lineError.message}</small></td>
            </tr>}
            {open && <tr className="line-detail-row">
              <td colSpan={8}><div className="line-detail" id={detailId}>
                {quoted
                  ? <ContractDetailChips detail={detail} gift={giftItem} />
                  : <p className="muted" role="status">这一行还没通过试算：改正下方的提示后，这里会显示将写入智邦合同的明细字段。</p>}
                <div className="line-fields">
                  <label>备注<input aria-label={item.product.name + '明细备注'} maxLength={200} value={item.note ?? ''}
                    disabled={busy} onChange={event => onChangeLine(rowKey, { note: event.target.value })} /></label>
                  <label>积分<input aria-label={item.product.name + '积分'} type="number" min="0" step="1"
                    value={item.points ?? 0} disabled={busy}
                    onChange={event => onChangeLine(rowKey, { points: event.target.value })} /></label>
                </div>
                {quoted && <p className="muted line-freight-detail">运费口径：{
                  freightLineText(freight, item.quantity) || '这一行没有运费'}</p>}
                {quoted && !detail && <p className="muted">合同明细字段未配置：这一行只写商品、数量与单价；配置映射后这里会显示将写入智邦合同的值。</p>}
              </div></td>
            </tr>}
          </Fragment>
        })}
        {giftPlaceholder && <tr className="line-row line-gift-row">
          <td colSpan={8} className="muted" role="status">{giftPlaceholder}</td>
        </tr>}
        {giftLines.map((line, index) => {
          const key = 'gift-' + line.product_id + '-' + (line.source_product_id ?? '') + '-' + index
          const freight = lineFreightOf(line, line.quantity)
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
              <td className="line-business-type">{manualGift
                ? <LineBusinessTypeSelect label={line.name + '业务类型'} busy={busy} gift
                  options={typeOptions}
                  value={giftBusinessTypeOf({ business_type: giftTypeValue(line) }, line)}
                  onChange={value => onChangeGiftBusinessType?.(line.product_id, value)} />
                : <span className="line-business-type-readonly"
                  title="规则自动搭赠固定按「赠送」写入合同；如要其它类型，请修改规则或改为手工搭赠">赠送</span>}</td>
              <td className="numeric">{line.quantity}</td>
              <td className="numeric"><span className="gift-tag">搭赠</span></td>
              <td className="numeric muted">—</td>
              <td className="line-totals"><LineContractTotals totals={totals} freight={freight} gift /></td>
              <td className="line-actions"><button type="button" className="text-button line-detail-toggle"
                aria-expanded={open} aria-controls={detailId} onClick={() => onToggleDetail(key)}>
                明细<span className="line-detail-caret" aria-hidden="true">{open ? '▴' : '▾'}</span></button>
                {/* 只有 manual_terms.gifts 里登记过的手工赠品才能撤；规则自动生成的搭赠不给入口。 */}
                {canRemoveGiftLine(line, manualGiftIds) && <button className="icon-button" disabled={busy}
                  aria-label={'移除赠品' + line.name} title="从本单移除这条手工搭赠"
                  onClick={() => onRemoveGift?.(line)}><span aria-hidden="true">✕</span></button>}</td>
            </tr>
            {open && <tr className="line-detail-row">
              <td colSpan={8}><div className="line-detail" id={detailId}>
                {quoteReady && <ContractDetailChips detail={detail} gift />}
                {quoteReady && <p className="muted line-freight-detail">运费口径：{
                  freightLineText(freight, line.quantity) || '这一行没有运费'}</p>}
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
  </>
}
