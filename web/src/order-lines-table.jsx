import { Fragment } from 'react'
import { moneyText, contractDetailFields, contractDetailOf, freightLineText, freightSourceLabel,
  giftPlaceholderText, lineContractTotals, lineFreightOf, linePriceState, linePriceText, lineRowKey,
  parseFreightInput, priceSourceClass, priceSourceHint, salesUnitName } from './order-lines.js'
import { businessTypeChoices, businessTypeNotice, businessTypeSelection, effectiveBusinessType,
  giftBusinessTypeOf, DEFAULT_GIFT_BUSINESS_TYPE, FALLBACK_BUSINESS_TYPES } from './line-business-types.js'

export function LineContractTotals({ totals, freight = null, gift = false, unit = '单位' }) {
  const freightTotal = freight?.totalCents
  const freightUnit = freight?.unitCents
  const freightLabel = freightSourceLabel(freight?.source)
  const rebate = gift ? '不计返利'
    : totals.rebateCents == null ? '—' : moneyText(totals.rebateCents)
  return <div className="line-totals-value">
    <span className={'line-rebate' + (gift || totals.rebateCents == null ? ' is-muted' : '')}
      title={gift ? '赠送行不计返利' : totals.rebateCents == null
        ? '合同未映射合计返利字段，暂不显示' : '这一行将写入智邦合同的合计返利'}>{rebate}</span>
    {freightTotal != null && <span className="line-freight"
      title={'运费来源：' + (freightLabel || '规则') + (freightUnit != null ? ' · 每单位 ' + moneyText(freightUnit) : '')
        + ' · 写入合同运费参考，不计入合同金额'}>
      运费 {moneyText(freightTotal)}
      {!!freightLabel && <small className={'line-freight-source is-' + (freight?.source ?? 'rule')}>
        {freightLabel}{freightUnit != null && freight.source !== 'none' ? ' ' + moneyText(freightUnit) + '/' + unit : ''}</small>}
    </span>}
  </div>
}

function LineFreightInput({ item, unit, index, busy, onChange }) {
  const value = item.freightText ?? (item.freight_unit_cents == null ? '' : (item.freight_unit_cents / 100).toFixed(2))
  const { invalid, empty } = parseFreightInput(value)
  return <label className="line-freight-input">
    <span>运费（元/{unit}）</span>
    <input inputMode="decimal" maxLength={12} value={value} disabled={busy}
      aria-label={`第${index + 1}行 ${item.product.name}运费（元/${unit}）`}
      aria-invalid={invalid || undefined} className={invalid ? 'is-invalid' : undefined}
      placeholder="可手填" title="填 0 免运费，清空或换单位恢复规则"
      onChange={event => onChange({ freightText: event.target.value })} />
    {invalid ? <small className="error" role="alert">0 至 10000 元，最多两位小数</small>
      : !empty && <small>清空恢复规则</small>}
  </label>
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
  lineErrorsByRow = new Map(), lastGiftCount = null, expandedLines = {}, onToggleDetail,
  onChangeLine, onRemove,
  businessTypeOptions = FALLBACK_BUSINESS_TYPES, businessTypeStatus = null,
  onRetryBusinessTypes = null, canReadStaffOptions = true, canManual = false,
}) {
  const businessNotice = businessTypeNotice(businessTypeStatus ?? {})
  // 选项为空时仍按兜底两项渲染，避免下拉变成只有一条不可选中的旧值。
  const typeOptions = businessTypeOptions?.length ? businessTypeOptions : FALLBACK_BUSINESS_TYPES
  // 所有手工赠送（含旧 gifts 迁移行）都在 items 里；这里只列规则自动搭赠。
  // row_key 是 items 行身份；自动搭赠的 row_key（含拆分段的 -s 序号）与 items 不重叠，不会重复。
  const itemRowKeys = new Set(items.map(item => item.row_key).filter(Boolean))
  const giftLines = quoteReady && quote
    ? quote.lines.filter(line => line.gift && !(line.row_key && itemRowKeys.has(line.row_key)))
    : []
  // 试算没完成时搭赠区不能整块消失（Issue #16），算不出时给一行占位说明。
  // lastGiftCount 是最近一次成功试算的搭赠行数，整单失败时用于判断自动搭赠是否需要占位。
  const giftPlaceholder = giftPlaceholderText({ quoteReady, quoteStatus, giftLines, items,
    lineErrorsByRow, lastGiftCount })
  return <>
    {canReadStaffOptions && businessNotice.text && <div className={'business-type-notice is-' + businessNotice.tone}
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
          const rowKey = lineRowKey(item, index)
          const declaredGift = effectiveBusinessType({ value: item.business_type, gift: false })
            === DEFAULT_GIFT_BUSINESS_TYPE
          const lineError = lineErrorsByRow.get(rowKey) ?? null
          const quoteLine = quoteReady && quote && !lineError
            ? (quote.lines.find(line => line.row_key === rowKey)
              ?? quote.lines.find(line => !line.row_key && line.product_id === item.product_id
                && !items.some(other => other !== item && other.product_id === item.product_id)
                && !!line.gift === declaredGift))
            : null
          const giftItem = declaredGift || !!quoteLine?.gift
          const priceState = linePriceState({ quoteReady, quoteStatus, quoteLine })
          // 逐行降级：合法行照常给价，失败行给「待修复」而不是裸「—」。
          const priceText = linePriceText({ quoteReady, quoteStatus, quoteLine, lineError })
          // 价格来源只靠颜色区分，原因收进悬浮提示，不再占行位。
          const sourceHint = quoteReady && !lineError ? priceSourceHint(quoteLine) : ''
          const sourceClass = priceState.cents == null || lineError ? '' : priceSourceClass(quoteLine)
          // 这一行有没有通过本次试算：行级失败行不展示合同明细与运费口径。
          const quoted = quoteReady && !!quoteLine && !lineError
          const detail = contractDetailOf(quoteLine)
          const totals = lineContractTotals(detail)
          const freight = lineFreightOf(quoteLine, item.quantity)
          const unit = salesUnitName(item.product, item.unit_id)
          const open = !!expandedLines[rowKey]
          const detailId = 'line-detail-' + rowKey
          return <Fragment key={rowKey}>
            <tr className={'line-row' + (giftItem ? ' line-gift-row' : '') + (open ? ' is-open' : '')}>
              <td className="line-product"><strong>{item.product.name}</strong><small>{[item.product.code,
                giftItem ? '手工赠送' : item.product.model].filter(Boolean).join(' · ') || '无型号'}</small></td>
              <td>{(item.product.units?.length ?? 0) > 1
                ? <select aria-label={item.product.name + '单位'} disabled={busy} value={String(item.unit_id ?? '')}
                  onChange={event => onChangeLine(rowKey, { unit_id: event.target.value ? Number(event.target.value) : null })}>
                  {item.product.units.map(unit => <option key={unit.unit_id} value={String(unit.unit_id)}>{unit.name}</option>)}
                </select>
                : unit}</td>
              <td className="line-business-type">{canReadStaffOptions ? <LineBusinessTypeSelect
                label={item.product.name + '业务类型'} busy={busy} options={typeOptions}
                value={effectiveBusinessType({ value: item.business_type, gift: false })}
                onChange={value => onChangeLine(rowKey, { business_type: value })} />
                : <span>{effectiveBusinessType({ value: item.business_type, gift: false })}</span>}</td>
              <td><div className="quantity"><input aria-label={item.product.name + '数量'} type="number" min="1" max="100000" required
                disabled={busy} value={item.quantity} onChange={event => onChangeLine(rowKey, { quantity: event.target.value })} />
                {(item.product.minimum_quantity > 1 || item.product.quantity_multiple > 1) &&
                  <small>{item.product.minimum_quantity} 起订 · {item.product.quantity_multiple} 的倍数</small>}
              </div></td>
              <td className="numeric">{lineError
                ? <span className="price-unavailable" title={lineError.message}>待修复</span>
                : giftItem
                  ? <span className="gift-tag">手工赠送</span>
                  : priceState.cents == null
                    ? <span className="muted">{priceText}</span>
                    : <span className={'line-price ' + sourceClass} title={sourceHint || undefined}>{priceText}</span>}</td>
              <td className="numeric">{giftItem ? '—' : lineError || priceState.cents == null
                ? '—' : moneyText(priceState.cents * Number(item.quantity || 0))}</td>
              <td className="line-totals">
                {canManual && !giftItem && <LineFreightInput item={item} unit={unit} index={index} busy={busy}
                  onChange={patch => onChangeLine(rowKey, patch)} />}
                <LineContractTotals totals={totals} freight={freight} gift={giftItem} unit={unit} />
              </td>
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
                  freightLineText(freight, item.quantity, unit) || '这一行没有运费'}</p>}
                {quoted && !detail && <p className="muted">合同明细字段未配置：这一行只写商品、数量与单价；配置映射后这里会显示将写入智邦合同的值。</p>}
              </div></td>
            </tr>}
          </Fragment>
        })}
        {giftPlaceholder && <tr className="line-row line-gift-row">
          <td colSpan={8} className="muted" role="status">{giftPlaceholder}</td>
        </tr>}
        {giftLines.map((line, index) => {
          // 拆分档位每个段各生成一行赠品，各写各的业务类型：按行实际值显示（缺省回退「赠送」），
          // 行身份优先用后端已有的 row_key（如 gift-<规则>-<源>-s<段>），旧数据回退占位键。
          const key = line.row_key || 'gift-' + line.product_id + '-' + (line.source_product_id ?? '') + '-' + index
          const freight = lineFreightOf(line, line.quantity)
          const detail = contractDetailOf(line)
          const totals = lineContractTotals(detail)
          const giftType = giftBusinessTypeOf(null, line)
          const open = !!expandedLines[key]
          const detailId = 'line-detail-gift-' + index
          return <Fragment key={key}>
            <tr className={'line-row line-gift-row' + (open ? ' is-open' : '')}>
              <td className="line-product"><strong>{line.name}</strong><small>{[line.code, '搭赠']
                .filter(Boolean).join(' · ')}</small></td>
              <td>{line.unit}</td>
              <td className="line-business-type"><span className="line-business-type-readonly"
                title="规则自动搭赠按本行业务类型写入合同；如要其它类型，请修改拆分档位或改为手工添加赠品行">{giftType}</span></td>
              <td className="numeric">{line.quantity}</td>
              <td className="numeric"><span className="gift-tag">搭赠</span></td>
              <td className="numeric muted">—</td>
              <td className="line-totals"><LineContractTotals totals={totals} freight={freight} gift unit={line.unit} /></td>
              <td className="line-actions"><button type="button" className="text-button line-detail-toggle"
                aria-expanded={open} aria-controls={detailId} onClick={() => onToggleDetail(key)}>
                明细<span className="line-detail-caret" aria-hidden="true">{open ? '▴' : '▾'}</span></button></td>
            </tr>
            {open && <tr className="line-detail-row">
              <td colSpan={8}><div className="line-detail" id={detailId}>
                {quoteReady && <ContractDetailChips detail={detail} gift />}
                {quoteReady && <p className="muted line-freight-detail">运费口径：{
                  freightLineText(freight, line.quantity, line.unit) || '这一行没有运费'}</p>}
                <p className="muted">{line.policy
                  ? '搭赠来源：' + line.policy + '（规则自动搭赠，随商品数量自动增减）'
                  : '规则自动搭赠，随商品数量自动增减。'}</p>
              </div></td>
            </tr>}
          </Fragment>
        })}
      </tbody>
    </table>
  </div>
  </>
}
