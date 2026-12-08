import { useEffect, useRef, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { confirmLineGuard, contractDetailFields, duplicateSaleLineMessage, freightInputState,
  freightRequestValue, giftSwitchPlan, giftUnitHint, giftUnitOf, lineFreightOf, manualPriceDecision, moneyText, shouldRequestQuote,
  unitPriceOf } from './order-lines.js'
import { businessTypeChoices, businessTypeNotice, DEFAULT_GIFT_BUSINESS_TYPE,
  DEFAULT_NORMAL_BUSINESS_TYPE, FALLBACK_BUSINESS_TYPES } from './line-business-types.js'

// 添加商品改成弹窗（Issue #14 方案 A）：搜索 → 选商品 → 业务类型 → 单位 → 数量 → 成交单价，
// 右侧只读预览「这一行将写入智邦合同」的明细字段。预览值一律取 /api/quote 的试算结果，
// 前端不自己乘除、不自己算返利与运费。
//
// 业务类型决定这一行是不是赠品（不再有独立的「赠送标记」）：选「赠送」按手工搭赠
// 提交（manual_terms.gifts，成交价 0、不计返利）；选其它类型按正常销售行，成交价
// 必须大于 0；用户把成交价填成 0 时自动切到「赠送」并提示。
const PREVIEW_KEYS = ['business_type', 'rebate_unit_cents', 'rebate_total_cents',
  'freight_unit_cents', 'freight_total_cents']

const ZERO_PRICE_NOTICE = '0 元视为赠送，已自动切换到「赠送」'

// 0 元不是非法输入：它表示这一行按赠送处理。空串、负数和非数字仍然是无效值。
const parsePriceCents = text => {
  const raw = String(text).trim()
  if (raw === '') return null
  const value = Number(raw)
  if (!Number.isFinite(value) || value < 0) return null
  return Math.round(value * 100)
}

export function AddLineDialog({ open, onClose, onConfirm, previewLine, api, useResource, customerId,
  exclude = [], canManual = false, defaultReason = '', disabled = false,
  businessTypeOptions = FALLBACK_BUSINESS_TYPES, businessTypeStatus = null }) {
  const ref = useRef(null)
  const [choice, setChoice] = useState(null)
  const [product, setProduct] = useState(null)
  const [unitId, setUnitId] = useState('')
  const [quantity, setQuantity] = useState('')
  const [price, setPrice] = useState('')
  // 单价是否被用户改过：没改时按试算价同步显示，改过才算手工调价。
  const [touched, setTouched] = useState(false)
  // 这一行的试算默认价（方案命中即方案价），手改单价的判定基准；不再拿档案价当基准。
  const [baselineCents, setBaselineCents] = useState(null)
  // 业务类型是这一行唯一的「是否赠品」入口：选「赠送」即按手工搭赠提交。
  const [businessType, setBusinessType] = useState(DEFAULT_NORMAL_BUSINESS_TYPE)
  // 切到赠送前用户选过的单位，切回正常销售时原样恢复，不能把用户的单位选择一起丢掉。
  const [unitBeforeGift, setUnitBeforeGift] = useState('')
  // 0 元自动切赠送的提示；用户改回正常或重新开弹窗时清掉。
  const [autoGiftNotice, setAutoGiftNotice] = useState('')
  const [reason, setReason] = useState(defaultReason)
  // 手动运费（Issue #25）：留空回落到规则值；ruleKnown 表示后端已按新契约返回运费来源。
  const [freight, setFreight] = useState('')
  const [ruleFreightCents, setRuleFreightCents] = useState(null)
  const [ruleFreightKnown, setRuleFreightKnown] = useState(false)
  // 后端给的运费来源：'rule' 命中规则（0 元规则也算命中）、'none' 没有规则、'manual' 已被手填覆盖。
  const [ruleFreightSource, setRuleFreightSource] = useState(null)
  const freightRef = useRef(null)
  const [preview, setPreview] = useState({ status: 'idle' })
  const [error, setError] = useState('')

  const gift = businessType === DEFAULT_GIFT_BUSINESS_TYPE
  const typeOptions = businessTypeOptions?.length ? businessTypeOptions : FALLBACK_BUSINESS_TYPES
  const typeNotice = businessTypeNotice(businessTypeStatus ?? {})

  useEffect(() => {
    const node = ref.current
    if (!node) return
    if (open && !node.open) node.showModal()
    else if (!open && node.open) node.close()
  }, [open])

  // 每次打开都从干净的一行开始，避免继承上一行选过的商品与单价。
  useEffect(() => {
    if (open) return
    setChoice(null); setProduct(null); setUnitId(''); setQuantity(''); setPrice('')
    setBusinessType(DEFAULT_NORMAL_BUSINESS_TYPE); setUnitBeforeGift('')
    setTouched(false); setBaselineCents(null); setAutoGiftNotice(''); setReason(defaultReason)
    setFreight(''); setRuleFreightCents(null); setRuleFreightKnown(false); setRuleFreightSource(null)
    setPreview({ status: 'idle' }); setError('')
  }, [open])

  useEffect(() => {
    let active = true
    setProduct(null)
    setPreview({ status: 'idle' })
    setError('')
    setAutoGiftNotice('')
    if (!open || !choice || !customerId) return
    const query = new URLSearchParams({ customer_id: String(customerId), product_id: String(choice.id) })
    api('/products?' + query).then(([found]) => {
      if (!active) return
      if (!found) throw new Error('智邦未返回该客户可用的商品价格')
      const units = found.units ?? []
      const selectedUnit = units.find(unit => Number(unit.unit_id) === Number(found.unit_id)) ?? units[0]
      const nextUnitId = selectedUnit?.unit_id ?? found.unit_id ?? ''
      // 默认单位价格缺失（不是显式 0 价）时不要自动切赠送：后端会拒绝并提示改选单位。
      const cents = found.price_missing ? null : (selectedUnit?.price_cents ?? found.price_cents ?? null)
      const multiple = Number(found.quantity_multiple) || 1
      const minimum = Number(found.minimum_quantity) || 1
      setProduct(found)
      setUnitId(nextUnitId === '' ? '' : String(nextUnitId))
      setQuantity(String(Math.max(multiple, Math.ceil(minimum / multiple) * multiple)))
      setTouched(false)
      setBaselineCents(null)
      setUnitBeforeGift('')
      setFreight('')
      setRuleFreightCents(null)
      setRuleFreightKnown(false)
      setRuleFreightSource(null)
      if (cents === 0) {
        // 商品档案/方案价就是 0：这一行按赠送处理，避免用户以为还在正常销售。
        setBusinessType(DEFAULT_GIFT_BUSINESS_TYPE)
        setPrice('')
        setAutoGiftNotice(ZERO_PRICE_NOTICE)
      } else {
        setPrice(cents == null ? '' : (cents / 100).toFixed(2))
      }
    }).catch(err => { if (active) setError(err.message) })
    return () => { active = false }
  }, [open, choice, customerId])

  function selectUnit(nextUnitId) {
    setUnitId(nextUnitId)
    // 改单位即换成该单位的档案价做初始值；试算回来后单价框仍会同步成这一行的试算默认价。
    const cents = unitPriceOf(product, nextUnitId)
    setTouched(false)
    setBaselineCents(null)
    // 运费规则也是按销售单位配置的，换单位后手填值不再可信，回到该单位的规则值。
    setFreight('')
    setAutoGiftNotice('')
    if (cents === 0) {
      enterGift(ZERO_PRICE_NOTICE, nextUnitId)
      return
    }
    setPrice(cents == null ? '' : (cents / 100).toFixed(2))
  }

  // 切到「赠送」：按商品默认单位成交并清空单价；切回正常销售必须把单价、手改判定、
  // 试算基准和预览一起重置，再按恢复后的单位重新报一次正常价。
  function enterGift(notice = '', fromUnit = null) {
    if (gift) {
      if (notice) setAutoGiftNotice(notice)
      return
    }
    const beforeUnit = fromUnit ?? unitId
    const plan = giftSwitchPlan({ next: true, product, unitId: beforeUnit, unitBeforeGift })
    setUnitBeforeGift(beforeUnit)
    setBusinessType(DEFAULT_GIFT_BUSINESS_TYPE)
    setUnitId(plan.unitId)
    setPrice(plan.priceText)
    setTouched(plan.touched)
    setBaselineCents(plan.baselineCents)
    // 搭赠走 manual_terms.gifts，契约不带手动运费；切过去就清掉手填值，避免留着一个不会生效的数。
    setFreight('')
    setPreview({ status: 'idle' })
    setError('')
    setAutoGiftNotice(notice)
  }

  function exitGift() {
    const plan = giftSwitchPlan({ next: false, product, unitId, unitBeforeGift })
    setUnitId(plan.unitId)
    setPrice(plan.priceText)
    setTouched(plan.touched)
    setBaselineCents(plan.baselineCents)
    setFreight('')
    setPreview({ status: 'idle' })
    setError('')
    setAutoGiftNotice('')
  }

  function selectBusinessType(next) {
    if (next === businessType) return
    if (next === DEFAULT_GIFT_BUSINESS_TYPE) {
      enterGift()
      return
    }
    if (gift) {
      // 商品本身是 0 元时不存在正常销售行：留在「赠送」并提示，不能切回正常却让后端再转成赠送。
      const restoredUnit = unitBeforeGift === '' ? giftUnit.unitId : unitBeforeGift
      if (unitPriceOf(product, restoredUnit) === 0) {
        setAutoGiftNotice(ZERO_PRICE_NOTICE)
        return
      }
      exitGift()
    }
    setBusinessType(next)
  }

  function changePrice(text) {
    setTouched(true)
    setPrice(text)
    // 0 元不是报错，而是「赠送」：立刻切换，且不让用户继续填一个不会被采用的成交价。
    if (parsePriceCents(text) === 0 && !gift) enterGift(ZERO_PRICE_NOTICE)
  }

  const giftUnit = giftUnitOf(product)
  // 搭赠行按商品默认单位成交（契约不带 unit_id），单位下拉锁死，不能再让改选单位静默失效。
  const shownUnitId = gift ? (giftUnit.unitId === '' ? '' : String(giftUnit.unitId)) : unitId
  const priceCents = parsePriceCents(price)
  const decision = manualPriceDecision({ canManual, touched, priceCents, baselineCents })
  const priceChanged = decision.changed
  const needsTerms = gift || priceChanged
  const quantityValue = Number(quantity)
  const freightState = freightInputState({ ruleUnitCents: ruleFreightCents, ruleKnown: ruleFreightKnown,
    ruleSource: ruleFreightSource, text: freight })
  const sentFreight = gift ? undefined : freightRequestValue(freightState)
  // B3：运费格式不对时不能「静默按规则价落行」，必须拦住确认，并把焦点送回运费输入框。
  const freightInvalid = !gift && freightState.invalid
  // 不用原生 disabled：禁用元素收不到点击，焦点会掉到 body。用 aria-disabled + 守卫拦住，
  // 这样点下去仍会把焦点和提示送到运费输入框。
  const lineBlocked = disabled || !product || freightInvalid
  const commentOnFreight = freightInvalid ? '运费格式不对，改好之前不能加入明细' : ''

  // 试算预览：输入停顿 250ms 后按「当前明细 + 这一行」重新试算，右侧只读展示后端结果。
  // 只有判定为手改时才把 price_cents 传进去；否则请求这一行的默认价，顺便记下判定基准。
  useEffect(() => {
    if (!open || !product || !Number.isInteger(quantityValue) || quantityValue < 1) return
    if (!shouldRequestQuote({ gift, touched, priceCents })) return
    if (needsTerms && !reason.trim()) {
      setPreview({ status: 'blocked', message: gift
        ? '赠送需要填写审批原因，填好后这里显示将写入合同的明细。'
        : '手改单价需要填写审批原因，填好后这里显示将写入合同的明细。' })
      return
    }
    const sentPrice = gift ? null : decision.cents
    let active = true
    const timer = window.setTimeout(async () => {
      setPreview({ status: 'loading' })
      try {
        const line = await previewLine({
          product, quantity: quantityValue, unit_id: shownUnitId === '' ? null : Number(shownUnitId),
          gift, business_type: gift ? DEFAULT_GIFT_BUSINESS_TYPE : businessType,
          price_cents: sentPrice, freight_unit_cents: sentFreight, reason: reason.trim(),
        })
        if (!active) return
        setPreview({ status: 'ready', line })
        const quoted = line?.price_cents
        // 没传价的那次试算价就是「默认价」，留着判定手改；手改时的返回价是用户价，不能当基准。
        // 搭赠试算返回的是 0，既不能当基准也不能写回单价框。
        if (!gift && sentPrice == null && Number.isInteger(quoted) && quoted > 0) {
          setBaselineCents(current => current === quoted ? current : quoted)
        }
        // 未手改单价时，单价框显示后端试算价（方案价可能不同于档案价），避免框里与预览不一致。
        if (!gift && !touched && Number.isInteger(quoted) && quoted > 0) {
          const text = (quoted / 100).toFixed(2)
          setPrice(current => current === text ? current : text)
        }
        // 没手填运费时，这一次试算用的就是规则值，留着给「命中规则」提示与清空回落用。
        if (!gift && sentFreight == null) {
          const detail = line?.contract_detail ?? null
          const known = line?.freight_source !== undefined || line?.freight_unit_cents !== undefined
            || (detail != null && ('freight_unit_cents' in detail || 'freight_total_cents' in detail))
          const applied = lineFreightOf(line, quantityValue)
          setRuleFreightKnown(known)
          setRuleFreightCents(applied.unitCents)
          setRuleFreightSource(applied.source ?? null)
        }
      } catch (err) {
        if (active) setPreview({ status: 'error', message: err.message })
      }
    }, 250)
    return () => { active = false; window.clearTimeout(timer) }
  }, [open, product, shownUnitId, quantity, price, gift, businessType, reason, canManual, touched, baselineCents, freight])

  useEffect(() => {
    if (!freightInvalid) return
    const node = freightRef.current
    if (node && document.activeElement !== node) node.focus()
  }, [freightInvalid])

  function confirm() {
    // 同一商品只拦第二条正常销售行；赠品行由业务类型「赠送」表达，可与正常行并存。
    const duplicateMessage = !gift && product ? duplicateSaleLineMessage(product.id, exclude) : ''
    const guard = confirmLineGuard({ product, gift, canManual, quantity: quantityValue, priceCents,
      freightState, needsTerms, reason, duplicateMessage })
    if (!guard.ok) {
      setError(guard.error)
      if (guard.focus === 'freight') freightRef.current?.focus()
      return
    }
    onConfirm({
      product, quantity: quantityValue, unit_id: shownUnitId === '' ? null : Number(shownUnitId),
      gift, business_type: gift ? DEFAULT_GIFT_BUSINESS_TYPE : businessType,
      price_cents: decision.cents, baseline_cents: gift ? null : baselineCents,
      freight_unit_cents: sentFreight, reason: reason.trim(),
    })
    // 落行后立即关闭；onClose 由父级把 open 置回 false。
    ref.current?.close()
  }

  const detail = preview.status === 'ready' ? preview.line?.contract_detail ?? null : null
  const fields = contractDetailFields(detail, { gift }).filter(field => PREVIEW_KEYS.includes(field.key))

  return <dialog className="order-dialog line-dialog" ref={ref} aria-labelledby="line-dialog-title"
    closedby="any" onClose={onClose}>
    <div className="order-dialog-head">
      <div className="order-dialog-heading">
        <h1 id="line-dialog-title">添加商品</h1>
        <span className="muted">确认后才加入明细，取消不产生行</span>
      </div>
      <button type="button" className="icon-button order-dialog-close" aria-label="关闭添加商品" onClick={() => ref.current?.close()}>
        <svg width="19" height="19" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55"
          strokeLinecap="round" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18" /></svg>
      </button>
    </div>
    <div className="order-dialog-body line-dialog-body">
      <div className="line-dialog-form">
        {/* 不再排除明细里已有的商品：同一商品允许再送一份，能否落行交给业务类型与确认提示。 */}
        <CatalogSelect useResource={useResource} kind="products" label="搜索商品" required
          disabled={disabled} exclude={[]}
          value={choice?.id ?? ''} onChange={setChoice} />
        <label>业务类型<select value={businessType} disabled={disabled}
          onChange={event => selectBusinessType(event.target.value)}>
          {businessTypeChoices(typeOptions, businessType).map(option => <option key={option.value}
            value={option.value} disabled={option.historical || undefined}>{option.label}</option>)}
        </select>
          <small className={typeNotice.tone === 'error' ? 'field-warning' : undefined}
            role={typeNotice.tone === 'error' ? 'alert' : 'status'}>
            {typeNotice.text || (gift ? '赠送按手工搭赠提交：成交价 0、不计返利，运费按赠品商品规则' :
              '选「赠送」按搭赠提交；其它类型按正常销售行，成交价需大于 0')}
          </small>
        </label>
        <label>销售单位<select value={shownUnitId} disabled={disabled || !product || gift} onChange={event => selectUnit(event.target.value)}>
          {(product?.units ?? []).map(unit => <option key={unit.unit_id} value={String(unit.unit_id)}>{unit.name}</option>)}
          {!product?.units?.length && <option value={shownUnitId}>{product?.unit ?? '先选择商品'}</option>}
        </select>
          {gift && product && <small>{giftUnitHint(product)}</small>}
        </label>
        <label>数量<input type="number" min="1" max="100000" step="1" value={quantity} disabled={disabled || !product}
          onChange={event => setQuantity(event.target.value)} />
          {!!product && (product.minimum_quantity > 1 || product.quantity_multiple > 1) &&
            <small>{product.minimum_quantity} 起订 · {product.quantity_multiple} 的倍数</small>}
        </label>
        <label>成交单价（元）<input inputMode="decimal" maxLength={12} value={gift ? '' : price}
          disabled={disabled || !product || !canManual || gift} placeholder={gift ? '搭赠不计价' : '按试算结果'}
          onChange={event => changePrice(event.target.value)} />
          <small className={autoGiftNotice ? 'field-warning' : undefined} role={autoGiftNotice ? 'status' : undefined}>
            {autoGiftNotice || (gift ? '搭赠只计数量与运费，单价与返利不写合同'
              : canManual ? '可手改；填 0 自动按赠送处理，与该行试算默认价不同会作为手工调价'
                : '当前账号无手工调价权限，按客户价成交')}
          </small>
        </label>
        <label>运费（元/单位）<input ref={freightRef} inputMode="decimal" maxLength={12} value={gift ? '' : freight}
          className={[freightState.conflict ? 'is-conflict' : '', freightState.invalid ? 'is-invalid' : '']
            .filter(Boolean).join(' ') || undefined}
          aria-invalid={freightState.invalid || freightState.conflict || undefined}
          disabled={disabled || !product || gift}
          placeholder={gift ? '按规则' : freightState.hasRule ? moneyText(ruleFreightCents)
            : ruleFreightKnown ? '无规则，可填 0.00' : '留空按规则'}
          onChange={event => setFreight(event.target.value)} />
          <small className={freightState.conflict || freightState.invalid ? 'field-warning' : undefined}
            role={freightState.invalid ? 'alert' : undefined}>
            {gift ? '搭赠行运费按客户商品运费规则计算，不能单行手填'
              : freightState.hint || '按客户商品运费规则自动计算，留空即按规则；手填会覆盖规则'}
          </small>
        </label>
        <label>审批原因<input maxLength={200} value={reason} disabled={disabled || !canManual}
          placeholder={needsTerms ? '手改单价或搭赠时必填' : '留空沿用现有原因'}
          onChange={event => setReason(event.target.value)} />
        </label>
      </div>
      <aside className="line-dialog-preview" aria-label="将写入智邦合同的明细字段">
        <h2>这一行将写入智邦合同</h2>
        {/* 还没拿到试算结果时不渲染字段表：那时每项都是「未配置」，会被读成已映射但留空。 */}
        {preview.status === 'ready' && detail && <dl>
          {fields.map(field => <div key={field.key}>
            <dt>{field.label}</dt>
            <dd className={field.missing ? 'muted' : undefined}>{field.value}</dd>
          </div>)}
        </dl>}
        {preview.status === 'loading' && <p className="muted" role="status">正在按当前开单内容试算…</p>}
        {preview.status === 'blocked' && <p className="muted" role="status">{preview.message}</p>}
        {preview.status === 'error' && <p className="error" role="alert">{preview.message}</p>}
        {preview.status === 'ready' && detail && <p className="muted">
          金额与返利由后端试算返回，这里只读展示；未映射的合同字段显示「未配置」，已映射但本行没有值时显示「无值」。</p>}
        {preview.status === 'ready' && !detail && <p className="muted">
          后端没有返回合同明细字段（接口未启用或未映射），此单暂不预览合同值。</p>}
        {error && <p className="error" role="alert">{error}</p>}
      </aside>
    </div>
    <div className="order-dialog-foot">
      <button type="button" className="button secondary" onClick={() => ref.current?.close()}>取消</button>
      <button type="button"
        className={`button primary${lineBlocked ? ' is-blocked' : ''}`}
        aria-disabled={lineBlocked ? 'true' : undefined}
        title={commentOnFreight || undefined} onClick={confirm}>加入明细</button>
    </div>
  </dialog>
}
