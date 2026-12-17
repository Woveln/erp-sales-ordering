import { Fragment, useState } from 'react'
import { moneyText, contractDetailFields, contractDetailOf, formatLineOutboundSummary, freightLineText,
  freightSourceLabel, giftDetailFieldError, giftDetailValidationError, giftPlaceholderText,
  isCustomerOutboundConflictError, lineContractTotals, lineFreightOf, linePriceState, linePriceText,
  lineRowKey, OUTBOUND_FIELD_MAX_CHARS, outboundFieldError, parseFreightInput, priceSourceClass,
  priceSourceHint, salesUnitName, unicodeCharCount } from './order-lines.js'
import { businessTypeChoices, businessTypeNotice, businessTypeSelection, effectiveBusinessType,
  giftBusinessTypeOf, DEFAULT_GIFT_BUSINESS_TYPE, DEFAULT_NORMAL_BUSINESS_TYPE,
  FALLBACK_BUSINESS_TYPES, fallbackBusinessTypeOptions, resolveBusinessTypeConfig } from './line-business-types.js'

export function LineContractTotals({ totals, freight = null, gift = false, unit = '单位', canReadStaffOptions = true }) {
  const freightTotal = freight?.totalCents
  const freightUnit = freight?.unitCents
  const freightLabel = freightSourceLabel(freight?.source)
  if (!canReadStaffOptions) {
    return <div className="line-totals-value">
      {freightTotal != null ? <span className="line-freight"
        title="运费参考，不计入商品应收">
        {`运费 ${moneyText(freightTotal)}`}
      </span> : <span className="muted">—</span>}
    </div>
  }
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

export function GiftAssignment({ line, assigned = null, busy = false, onAssign = null, onClear = null }) {
  const [detail, setDetail] = useState(() => ({
    warehouse: assigned?.warehouse ?? line?.warehouse ?? '',
    storage_location: assigned?.storage_location ?? line?.storage_location ?? '',
    outbound_method: assigned?.outbound_method ?? line?.outbound_method ?? '',
  }))
  const [error, setError] = useState('')
  const fieldErrors = {
    warehouse: outboundFieldError(detail.warehouse, '仓库'),
    storage_location: outboundFieldError(detail.storage_location, '库位'),
    outbound_method: outboundFieldError(detail.outbound_method, '出库方式'),
  }
  function confirm() {
    const trimmed = {
      warehouse: detail.warehouse.trim(),
      storage_location: detail.storage_location.trim(),
      outbound_method: detail.outbound_method.trim(),
    }
    const problem = giftDetailValidationError(trimmed)
    if (problem) {
      setError(problem)
      return
    }
    setError('')
    onAssign?.(line.row_key, trimmed)
  }
  return <div className="line-fields">
    {line.requires_gift_assignment
      ? <p role="alert">同商品合量触发搭赠，来源仓库、库位或出库方式不唯一，请明确赠品归属（仓库、库位、出库方式至少填写一项）。</p>
      : <p className="muted">已显式指定该自动赠品的出库归属，可直接修改后重新确认。</p>}
    {Array.isArray(line.source_row_keys) && line.source_row_keys.length > 0 && <p className="muted">
      合量来源明细：{line.source_row_keys.length} 行
    </p>}
    {[[ 'warehouse', '仓库' ], [ 'storage_location', '库位' ], [ 'outbound_method', '出库方式' ]].map(([field, label]) =>
      <label key={field}>{label}<input aria-label={line.name + '赠品' + label}
        aria-invalid={fieldErrors[field] ? true : undefined}
        className={fieldErrors[field] ? 'is-invalid' : undefined}
        value={detail[field]} disabled={busy} onChange={event => {
          setError('')
          setDetail(previous => ({ ...previous, [field]: event.target.value }))
        }} />
        {fieldErrors[field]
          ? <small className="error" role="alert">{fieldErrors[field]}</small>
          : <small className="muted">{`${unicodeCharCount(detail[field].trim())}/${OUTBOUND_FIELD_MAX_CHARS} 字`}</small>}
      </label>)}
    <button type="button" className="button secondary" disabled={busy} onClick={confirm}>确认赠品归属</button>
    {assigned && onClear && <button type="button" className="text-button" disabled={busy} onClick={() => onClear(line.row_key)}>清除归属</button>}
    {error && <p className="error" role="alert">{error}</p>}
  </div>
}

/** 合同明细展开区：业务类型、单件/合计返利、单件/合计运费、运费支付方式、物流公司。 */
export function ContractDetailChips({ detail, gift = false }) {
  return <><dl className="contract-chips">{contractDetailFields(detail, { gift }).map(field =>
    <div key={field.key} className={field.missing ? 'is-missing' : undefined}>
      <dt>{field.label}</dt><dd>{field.value}</dd></div>)}</dl>
    {detail?.conversion_error && <p className="error" role="alert">{detail.conversion_error}</p>}</>
}

/**
 * 明细行「业务类型」下拉：选项来自智邦配置，历史值不在当前选项时保留为不可选中的旧值，
 * 不静默改值。搭赠行的缺省值是「赠送」，正常行是「正常」。
 */
function LineBusinessTypeSelect({ label, busy = false, value = '', gift = false, options, onChange,
  normalBusinessType = DEFAULT_NORMAL_BUSINESS_TYPE, giftBusinessType = DEFAULT_GIFT_BUSINESS_TYPE }) {
  const selection = businessTypeSelection({ value, gift, options, normalBusinessType, giftBusinessType })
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
  onChangeLine, onRemove, giftDetails = [], onAssignGift = null, onClearGift = null,
  onClearAllGiftDetails = null,
  customerConflicts = [], pendingClearProductId = null, onRequestClearProductOutbound = null,
  onConfirmClearProductOutbound = null, onCancelClearProductOutbound = null,
  preservedOutboundNotice = false,
  businessTypeOptions = FALLBACK_BUSINESS_TYPES, businessTypeStatus = null,
  onRetryBusinessTypes = null, canReadStaffOptions = true, canManual = false,
  normalBusinessType = DEFAULT_NORMAL_BUSINESS_TYPE, giftBusinessType = DEFAULT_GIFT_BUSINESS_TYPE,
}) {
  const businessTypeConfig = resolveBusinessTypeConfig({ normalBusinessType, giftBusinessType })
  const { normalType, giftType } = businessTypeConfig
  const fallbackTypes = fallbackBusinessTypeOptions(businessTypeConfig)
  const businessNotice = businessTypeNotice(businessTypeStatus ?? {}, businessTypeConfig)
  // 选项为空时仍按兜底两项渲染，避免下拉变成只有一条不可选中的旧值。
  const typeOptions = businessTypeOptions?.length ? businessTypeOptions : fallbackTypes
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
  const invalidGiftDetailError = (Array.isArray(giftDetails) ? giftDetails : [])
    .map(giftDetailFieldError)
    .find(Boolean) || ''
  return <>
    {canReadStaffOptions && businessNotice.text && <div className={'business-type-notice is-' + businessNotice.tone}
      role={businessNotice.tone === 'error' ? 'alert' : 'status'}>
      <span>{businessNotice.text}</span>
      {businessNotice.retry && onRetryBusinessTypes && <button type="button" className="text-button"
        disabled={!!businessTypeStatus?.loading} onClick={onRetryBusinessTypes}>
        {businessTypeStatus?.loading ? '刷新中…' : '重试'}</button>}
    </div>}
    {canReadStaffOptions && invalidGiftDetailError && <div className="business-type-notice is-error" role="alert">
      <span>已保存的自动赠品归属超出限制：{invalidGiftDetailError}，请缩短至 {OUTBOUND_FIELD_MAX_CHARS} 字以内或清除后重新确认。</span>
      {onClearAllGiftDetails && <button type="button" className="text-button" disabled={busy} onClick={onClearAllGiftDetails}>清除已保存归属</button>}
    </div>}
    {canReadStaffOptions && !quoteReady && quoteStatus === 'error' && giftDetails.length > 0 && onClearAllGiftDetails && <div className="business-type-notice is-error" role="status">
      <span>当前存在已保存的自动赠品归属；若因来源变更导致试算失败，可先清除后重新试算并选择归属。</span>
      <button type="button" className="text-button" disabled={busy} onClick={onClearAllGiftDetails}>清除已保存归属</button>
    </div>}
    {!canReadStaffOptions && customerConflicts.length > 0 && <div className="business-type-notice is-error" role="alert">
      <div className="column">
        <span>{customerConflicts[0].message}</span>
        {customerConflicts.map(conflict => <div key={conflict.productId} className="detail-actions">
          <span><strong>{conflict.productName}</strong>{conflict.rowNumbers.length > 0 ? `（第 ${conflict.rowNumbers.join('、')} 行）` : ''}</span>
          {pendingClearProductId === conflict.productId ? <>
            <span>{`确认清除「${conflict.productName}」本次编辑中全部普通行的出库信息（仓库、库位、出库方式）？仅影响本次编辑，不修改历史订单；取消则保留原出库信息。如需保留不同出库安排，请取消并联系业务员。`}</span>
            <button type="button" className="button primary" disabled={busy}
              onClick={() => onConfirmClearProductOutbound?.(conflict.productId)}>确认清除并重新试算</button>
            <button type="button" className="button secondary" disabled={busy}
              onClick={() => onCancelClearProductOutbound?.()}>取消，保留原出库信息</button>
          </> : onRequestClearProductOutbound && <button type="button" className="button secondary" disabled={busy}
            onClick={() => onRequestClearProductOutbound(conflict.productId)}>清除此商品出库信息</button>}
        </div>)}
      </div>
    </div>}
    {!canReadStaffOptions && customerConflicts.length === 0 && preservedOutboundNotice && <div className="business-type-notice is-stale" role="status">
      <span>已原样沿用原订单的出库信息；如需调整出库安排，请联系业务员。</span>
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
        <th scope="col" className="line-totals-col">{canReadStaffOptions ? '返利 / 运费' : '运费'}</th>
        <th scope="col" aria-label="操作" /></tr></thead>
      <tbody>
        {items.map((item, index) => {
          // 行 key 不依赖 product_id 唯一：同一商品允许正常行 + 多条赠品行，
          // row_key 才是明细行的身份；旧数据没有时退回 index 占位。
          const rowKey = lineRowKey(item, index)
          const declaredGift = effectiveBusinessType({ value: item.business_type, gift: false, ...businessTypeConfig })
            === giftType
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
                normalBusinessType={normalType} giftBusinessType={giftType}
                value={effectiveBusinessType({ value: item.business_type, gift: false, ...businessTypeConfig })}
                onChange={value => onChangeLine(rowKey, { business_type: value })} />
                : <span>{effectiveBusinessType({ value: item.business_type, gift: false, ...businessTypeConfig })}</span>}</td>
              <td><div className="quantity"><input aria-label={item.product.name + '数量'} type="number" min="1" max="100000" required
                disabled={busy} value={item.quantity} onChange={event => onChangeLine(rowKey, { quantity: event.target.value })} />
                {(item.product.minimum_quantity > 1 || item.product.quantity_multiple > 1) &&
                  <small>{item.product.minimum_quantity} 起订 · {item.product.quantity_multiple} 的倍数</small>}
              </div></td>
              <td className="numeric">{lineError
                ? <span className="price-unavailable" title={lineError.message}>{isCustomerOutboundConflictError(lineError) ? '出库信息冲突' : '待修复'}</span>
                : giftItem
                  ? <span className="gift-tag">手工赠送</span>
                  : priceState.cents == null
                    ? <span className="muted">{priceText}</span>
                    : <span className={'line-price ' + sourceClass} title={sourceHint || undefined}>{priceText}</span>}</td>
              <td className="numeric">{giftItem ? '—' : lineError || priceState.cents == null
                ? '—' : moneyText(priceState.cents * Number(item.quantity || 0))}</td>
              <td className="line-totals">
                {canReadStaffOptions && canManual && !giftItem && <LineFreightInput item={item} unit={unit} index={index} busy={busy}
                  onChange={patch => onChangeLine(rowKey, patch)} />}
                <LineContractTotals totals={totals} freight={freight} gift={giftItem} unit={unit} canReadStaffOptions={canReadStaffOptions} />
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
                {canReadStaffOptions && (quoted
                  ? <ContractDetailChips detail={detail} gift={giftItem} />
                  : <p className="muted" role="status">这一行还没通过试算：改正下方的提示后，这里会显示将写入智邦合同的明细字段。</p>)}
                {!canReadStaffOptions && !quoted && <p className="muted" role="status">
                  {isCustomerOutboundConflictError(lineError)
                    ? '该商品存在出库信息冲突，请按上方提示处理后重新试算。'
                    : '这一行正在试算或待处理。'}</p>}
                {!canReadStaffOptions && formatLineOutboundSummary(item) && <p className="muted">{
                  `已沿用历史出库信息：${formatLineOutboundSummary(item)}`}</p>}
                <div className="line-fields">
                  {canReadStaffOptions && [[ 'warehouse', '仓库' ], [ 'storage_location', '库位' ], [ 'outbound_method', '出库方式' ]].map(([field, label]) => {
                    const fieldValue = item[field] ?? ''
                    const fieldError = outboundFieldError(fieldValue, label)
                    return <label key={field}>{label}<input aria-label={item.product.name + label}
                      aria-invalid={fieldError ? true : undefined}
                      className={fieldError ? 'is-invalid' : undefined}
                      value={fieldValue} disabled={busy}
                      onChange={event => onChangeLine(rowKey, { [field]: event.target.value })} />
                      {fieldError && <small className="error" role="alert">{fieldError}</small>}
                    </label>
                  })}
                  <label>备注<input aria-label={item.product.name + '明细备注'} maxLength={200} value={item.note ?? ''}
                    disabled={busy} onChange={event => onChangeLine(rowKey, { note: event.target.value })} /></label>
                  <label>积分<input aria-label={item.product.name + '积分'} type="number" min="0" step="1"
                    value={item.points ?? 0} disabled={busy}
                    onChange={event => onChangeLine(rowKey, { points: event.target.value })} /></label>
                </div>
                {quoted && <p className="muted line-freight-detail">运费口径：{
                  freightLineText(freight, item.quantity, unit) || '这一行没有运费'}</p>}
                {canReadStaffOptions && quoted && !detail && <p className="muted">合同明细字段未配置：这一行只写商品、数量与单价；配置映射后这里会显示将写入智邦合同的值。</p>}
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
          const giftTypeLabel = canReadStaffOptions ? giftBusinessTypeOf(null, line, businessTypeConfig) : '—'
          const open = !!expandedLines[key]
          const detailId = 'line-detail-gift-' + index
          const assigned = Array.isArray(giftDetails) && line.row_key
            ? giftDetails.find(entry => entry.row_key === line.row_key) ?? null
            : null
          const showAssignment = canReadStaffOptions && (!!line.requires_gift_assignment || !!giftDetailFieldError(assigned)
            || (open && (!!assigned || (Array.isArray(line.source_row_keys) && line.source_row_keys.length > 1))))
          return <Fragment key={key}>
            <tr className={'line-row line-gift-row' + (open ? ' is-open' : '')}>
              <td className="line-product"><strong>{line.name}</strong><small>{[line.code, '搭赠']
                .filter(Boolean).join(' · ')}{line.requires_gift_assignment ? ' · 待明确归属' : ''}</small></td>
              <td>{line.unit}</td>
              <td className="line-business-type"><span className="line-business-type-readonly"
                title={canReadStaffOptions
                  ? '规则自动搭赠按本行业务类型写入合同；如要其它类型，请修改拆分档位或改为手工添加赠品行'
                  : '随商品数量自动赠送'}>{giftTypeLabel}</span></td>
              <td className="numeric">{line.quantity}</td>
              <td className="numeric"><span className="gift-tag">搭赠</span></td>
              <td className="numeric muted">—</td>
              <td className="line-totals"><LineContractTotals totals={totals} freight={freight} gift unit={line.unit} canReadStaffOptions={canReadStaffOptions} /></td>
              <td className="line-actions"><button type="button" className="text-button line-detail-toggle"
                aria-expanded={open} aria-controls={detailId} onClick={() => onToggleDetail(key)}>
                明细<span className="line-detail-caret" aria-hidden="true">{open ? '▴' : '▾'}</span></button></td>
            </tr>
            {(open || line.requires_gift_assignment) && <tr className="line-detail-row">
              <td colSpan={8}><div className="line-detail" id={detailId}>
                {showAssignment && <GiftAssignment
                  key={`${key}:${assigned?.warehouse ?? ''}:${assigned?.storage_location ?? ''}:${assigned?.outbound_method ?? ''}`}
                  line={line} assigned={assigned} busy={busy} onAssign={onAssignGift} onClear={onClearGift} />}
                {canReadStaffOptions && quoteReady && <ContractDetailChips detail={detail} gift />}
                {quoteReady && <p className="muted line-freight-detail">运费口径：{
                  freightLineText(freight, line.quantity, line.unit) || '这一行没有运费'}</p>}
                <p className="muted">{canReadStaffOptions
                  ? (line.policy
                    ? '搭赠来源：' + line.policy + '（规则自动搭赠，随商品数量自动增减）'
                    : '规则自动搭赠，随商品数量自动增减。')
                  : '随商品数量自动赠送。'}</p>
              </div></td>
            </tr>}
          </Fragment>
        })}
      </tbody>
    </table>
  </div>
  </>
}
