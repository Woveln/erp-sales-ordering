import { useCallback, useEffect, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import './style.css'
import { ReportTable } from './report-table.jsx'
import { RuleManagement } from './rule-management.jsx'
import { FreightManagement } from './freight-management.jsx'
import { CatalogSelect } from './catalog-select.jsx'
import { Fulfillment } from './fulfillment.jsx'
import { ZhibangSettings } from './zhibang-settings.jsx'

const navigation = [
  ['new', '开销售单', 'plus'],
  ['drafts', '我的草稿', 'draft'],
  ['orders', '订单管理', 'orders'],
  ['gifts', '搭赠查询', 'gift'],
  ['rebates', '月度返利', 'chart'],
  ['rules', '返利与搭赠规则', 'rules'],
  ['freight', '客户商品运费', 'rules'],
  ['settings', '系统设置', 'settings'],
]
const status = { pending: '待审核', approved: '已审核', returned: '已退回', cancelled: '已取消' }
const deliveryMethods = { delivery: '送货', pickup: '自提' }
const invoiceTypes = ['不开票', '增值税普通发票', '增值税专用发票']
const invoiceTaxRates = [[13, '13%'], [9, '9%'], [6, '6%'], [3, '3%（简易计税）'],
  [10, '10%'], [0, '0%（按本单适用口径）']]
const findInvoiceOption = (options, name, rate) => {
  const matchingRate = options?.filter(option => option.rate === rate)
  const exact = matchingRate?.find(option => option.name === name.trim())
  if (exact) return exact
  const normalized = name.trim().replaceAll('(', '（').replaceAll(')', '）').replaceAll('％', '%')
  const legacyName = ['增值税普通发票', '增值税专用发票'].includes(normalized)
    ? normalized + '（' + rate + '%）' : normalized
  const matches = matchingRate?.filter(option =>
    [option.name, option.api_name, option.label].includes(legacyName) ||
    [rate + '.00%', rate + '%'].some(suffix =>
      legacyName.endsWith(suffix) && legacyName.slice(0, -suffix.length).trimEnd() === option.api_name))
  return matches?.length === 1 ? matches[0] : undefined
}
const yuan = cents => '¥' + (cents / 100).toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
const todayMonth = () => new Intl.DateTimeFormat('sv-SE', {
  timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit',
}).format(new Date())
const todayDate = () => new Intl.DateTimeFormat('sv-SE', {
  timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit',
}).format(new Date())
const date = value => value?.slice(0, 10) ?? '—'
// crypto.randomUUID 只在安全上下文（HTTPS 或 localhost）可用；内网 http 访问时退化为 getRandomValues。
const newId = () => {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID()
  return [...crypto.getRandomValues(new Uint8Array(16))]
    .map(byte => byte.toString(16).padStart(2, '0')).join('')
}
const shortNumber = value => value.length > 25 ? value.slice(0, 12) + '…' + value.slice(-8) : value
const moneyCents = value => {
  const match = /^(\d{1,9})(?:\.(\d{1,2}))?$/.exec(value.trim())
  return match ? Number(match[1]) * 100 + Number((match[2] ?? '').padEnd(2, '0')) : 0
}
const blankTerms = { reason: '', prices: {}, gifts: [] }
const editTerms = terms => terms ? {
  reason: terms.reason,
  prices: Object.fromEntries(terms.prices.map(price => [price.product_id, (price.price_cents / 100).toFixed(2)])),
  gifts: terms.gifts,
} : blankTerms

async function sessionFetch(path, options) {
  const response = await fetch('/api' + path, options)
  if (response.status === 401 && path !== '/auth/login' && path !== '/auth/session') {
    window.dispatchEvent(new Event('sales-session-expired'))
  }
  return response
}

async function api(path, data, method = data === undefined ? 'GET' : 'POST') {
  const res = await sessionFetch(path, {
    method,
    ...(data === undefined ? {} : {
      headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data),
    }),
  })
  if (!res.ok) {
    const problem = await res.json().catch(() => null)
    throw new Error(problem?.error ?? ('请求失败 (' + res.status + ')'))
  }
  return res.status === 204 ? null : await res.json()
}

async function downloadExcel(path, fallback) {
  const response = await sessionFetch(path)
  if (!response.ok) {
    const message = await response.json().catch(() => null)
    throw new Error(message?.error ?? 'Excel 导出失败')
  }
  const url = URL.createObjectURL(await response.blob())
  const link = document.createElement('a')
  link.href = url
  link.download = response.headers.get('content-disposition')?.match(/filename="([^"]+)"/)?.[1] ?? fallback
  document.body.append(link)
  link.click()
  link.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function Icon({ name }) {
  const paths = {
    plus: 'M12 5v14M5 12h14',
    orders: 'M6 4h12v16H6zM9 8h6m-6 4h6m-6 4h4',
    draft: 'M14 3H6v18h12v-6M14 3v5h5M14 3l5 5M9 11h4m-4 4h2m3 2 1-4 4-4 2 2-4 4-3 2Z',
    rules: 'M4 7h16M4 17h16M8 4v6m8 4v6',
    menu: 'M4 6h16M4 12h16M4 18h16',
    user: 'M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2m12-14a4 4 0 1 1-8 0 4 4 0 0 1 8 0Z',
    gift: 'M4 11h16v9H4zM3 7h18v4H3zm9 0v13M12 7c-6 0-6-5-3-5 2 0 3 3 3 5Zm0 0c6 0 6-5 3-5-2 0-3 3-3 5Z',
    chart: 'M4 4v16h16M8 16v-4m5 4V9m5 7V6',
    arrow: 'M6 12h12m-5-5 5 5-5 5',
    search: 'M16 16l4 4M18 11a7 7 0 1 1-14 0 7 7 0 0 1 14 0Z',
    close: 'm6 6 12 12M18 6 6 18',
    boxes: 'm12 3 8 4.5v9L12 21l-8-4.5v-9L12 3ZM4 7.5l8 4.5 8-4.5M12 12v9M8 5.2l8 4.6',
    settings: 'M12 8.2a3.8 3.8 0 1 0 0 7.6 3.8 3.8 0 0 0 0-7.6Zm0-5 1 .2.7 2.2 2 .8 2-1.1.8.7-.5 2.2 1.4 1.6-1.4 1.6.5 2.2-.8.7-2-1.1-2 .8-.7 2.2-1 .2-1-.2-.7-2.2-2-.8-2 1.1-.8-.7.5-2.2-1.4-1.6 1.4-1.6-.5-2.2.8-.7 2 1.1 2-.8.7-2.2Z',
  }
  return <svg width="19" height="19" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55"
    strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d={paths[name]} /></svg>
}

function Empty({ text }) {
  return <div className="empty" role="status"><span className="empty-icon"><Icon name="boxes" /></span><p>{text}</p></div>
}

function Brand() {
  return <div className="brand"><span className="logo" aria-hidden="true">原</span><strong>原点销售开单</strong></div>
}

function Badge({ state }) {
  return <span className={'badge ' + state}>{status[state] ?? state}</span>
}

function useResource(path, refreshKey = 0) {
  const [value, setValue] = useState(null)
  const [error, setError] = useState('')
  const [version, setVersion] = useState(0)
  const [resolvedKey, setResolvedKey] = useState('')
  const requestKey = path + '/' + version + '/' + refreshKey
  useEffect(() => {
    let valid = true
    setError('')
    setValue(null)
    if (!path) return
    const timer = setTimeout(() => {
      api(path).then(data => { if (valid) { setValue(data); setResolvedKey(requestKey) } })
        .catch(e => { if (valid) setError(e.message) })
    }, 140)
    return () => { clearTimeout(timer); valid = false }
  }, [path, requestKey])
  return { value: resolvedKey === requestKey ? value : null, error, refresh: () => setVersion(v => v + 1) }
}

function OrderEditor({ onSaved, returned, repeated, onCancel, customerId, draftEntry, canDraft, canManual,
  canSubmitContract = false, username = '' }) {
  const rebateTypes = useResource(customerId ? null : '/rebate-types').value ?? []
  const copyFrom = returned ?? repeated
  const draft = draftEntry?.draft
  const [customer, setCustomer] = useState(() => {
    if (draft?.customer_id) return { id: String(draft.customer_id), label: draft.customer_name }
    if (copyFrom) return { id: String(copyFrom.order.customer_id), label: copyFrom.snapshot.customer_name }
    return null
  })
  const [addressEdit, setAddressEdit] = useState(draft?.address ?? copyFrom?.snapshot.address ?? null)
  const [deliveryMethod, setDeliveryMethod] = useState(draft?.delivery_method ?? copyFrom?.snapshot.delivery_method ?? 'delivery')
  const [items, setItems] = useState(() => (draft?.items ?? copyFrom?.snapshot.lines ?? [])
    .filter(line => !line.gift).map(line => ({
      product_id: line.product_id, product: line, quantity: line.quantity, fromSnapshot: true,
      note: line.note ?? '', points: line.points ?? 0,
    })))
  const [remark, setRemark] = useState(draft?.remark ?? copyFrom?.order.remark ?? '')
  const priorHeader = draft?.header ?? copyFrom?.snapshot.header ?? {}
  const [header, setHeader] = useState(() => ({
    date: priorHeader.date ?? todayDate(), department: priorHeader.department ?? '',
    salesperson: priorHeader.salesperson ?? username, business_type: priorHeader.business_type ?? '正常',
    recipient: priorHeader.recipient ?? '', recipient_phone: priorHeader.recipient_phone ?? '',
    discount_mode: priorHeader.discount_mode ?? 'amount',
    discount_value: priorHeader.discount_value == null ? '' : (Number(priorHeader.discount_value) / 100).toFixed(2),
    invoice_plan: priorHeader.invoice_plan ?? 'immediate',
    invoice_type: priorHeader.invoice_type ?? '',
    invoice_tax_rate: priorHeader.invoice_tax_rate ?? null,
  }))
  const [customInvoiceType, setCustomInvoiceType] = useState(() =>
    !!priorHeader.invoice_type && !invoiceTypes.includes(priorHeader.invoice_type))
  const [orderNumber, setOrderNumber] = useState(() => draft?.order_number ?? returned?.order.number ??
    'SO-' + todayDate().replaceAll('-', '') + '-' + newId().replaceAll('-', '').slice(0, 8))
  const previousTerms = draft?.manual_terms ?? returned?.snapshot.manual_terms
  const [manual, setManual] = useState(() => editTerms(previousTerms))
  const [quote, setQuote] = useState(null)
  const [quoteResultKey, setQuoteResultKey] = useState('')
  const [quoteStatus, setQuoteStatus] = useState('idle')
  const [draftRef, setDraftRef] = useState(() => draftEntry
    ? { id: draftEntry.id, revision: draftEntry.revision }
    : { id: newId(), revision: null })
  const [draftSaved, setDraftSaved] = useState('')
  const [requestId, setRequestId] = useState(() => newId())
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const invoiceCatalog = useResource('/invoice-options')
  const invoiceOptions = invoiceCatalog.value?.options
  const selectedInvoice = findInvoiceOption(invoiceOptions, header.invoice_type, header.invoice_tax_rate)
  const invoiceReady = !!invoiceCatalog.value && (invoiceOptions
    ? !!selectedInvoice : !!header.invoice_type.trim() && header.invoice_tax_rate != null)
  const selectedId = customerId || customer?.id
  const profile = useResource(selectedId ? '/customers?customer_id=' + selectedId : null)
  const record = profile.value?.[0]
  const currentCustomer = customerId ? record : customer
  const loadingProfile = !!selectedId && !profile.value && !profile.error
  const delivery = deliveryMethod === 'delivery'
  const address = addressEdit ?? record?.address ?? customer?.address ?? ''
  const totalQuantity = items.reduce((sum, item) => sum + (Number(item.quantity) || 0), 0)
  const manualInput = () => {
    if (previousTerms && !canManual) return previousTerms
    if (!canManual) return undefined
    const prices = Object.entries(manual.prices).filter(([, value]) => value.trim() !== '')
      .map(([id, value]) => ({ product_id: Number(id), price_cents: moneyCents(value) }))
    const gifts = manual.gifts.map(gift => ({ ...gift, quantity: Number(gift.quantity) }))
    if (!prices.length && !gifts.length) return undefined
    return { prices, gifts, reason: manual.reason }
  }
  const headerInput = () => ({
    ...header,
    discount_value: moneyCents(header.discount_value || '0'),
    invoice_type: header.invoice_type.trim() || null,
  })
  const input = () => ({
    request_id: requestId, order_number: orderNumber.trim(), customer_id: Number(currentCustomer.id),
    header: headerInput(), address: delivery ? address : '',
    delivery_method: deliveryMethod || undefined,
    items: items.map(i => ({ product_id: i.product_id, quantity: Number(i.quantity),
      note: i.note?.trim() ?? '', points: Number(i.points || 0) })), remark,
    manual_terms: manualInput(),
  })
  const canQuote = !!currentCustomer && items.length > 0
  const quoteInput = canQuote ? input() : null
  const quoteKey = quoteInput ? JSON.stringify(quoteInput) : ''
  const quoteTriggerKey = quoteInput ? quoteKey : JSON.stringify({
    customer_id: currentCustomer?.id ?? null,
    product_ids: items.map(item => item.product_id),
    invoice_type: header.invoice_type,
  })
  const quoteReady = !!quote && quoteStatus === 'ready' && quoteResultKey === quoteKey

  useEffect(() => {
    let active = true
    if (!quoteInput) {
      setQuote(null)
      setQuoteResultKey('')
      setQuoteStatus('idle')
      return () => { active = false }
    }
    setQuote(null)
    setQuoteResultKey('')
    setQuoteStatus('waiting')
    setError('')
    const timer = window.setTimeout(async () => {
      setQuoteStatus('loading')
      try {
        const result = await api('/quote', quoteInput)
        if (!active) return
        setQuote(result)
        setQuoteResultKey(quoteKey)
        setQuoteStatus('ready')
      } catch (err) {
        if (!active) return
        setQuote(null)
        setQuoteResultKey('')
        setQuoteStatus('error')
        setError(err.message)
      }
    }, 250)
    return () => {
      active = false
      window.clearTimeout(timer)
    }
  }, [quoteTriggerKey])

  function change(fn) {
    fn()
    setQuote(null)
    setQuoteResultKey('')
    setError('')
    setDraftSaved('')
    setRequestId(newId())
  }
  async function addProduct(choice) {
    if (!choice || !currentCustomer || items.some(item => String(item.product_id) === choice.id)) return
    setBusy(true)
    setError('')
    try {
      const query = new URLSearchParams({ customer_id: currentCustomer.id, product_id: choice.id })
      const [product] = await api('/products?' + query)
      if (!product) throw new Error('智邦未返回该客户可用的商品价格')
      const quantity = Math.ceil(product.minimum_quantity / product.quantity_multiple) * product.quantity_multiple
      change(() => setItems(previous => [...previous, { product_id: product.id, product, quantity,
        note: '', points: 0 }]))
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }
  async function submitOrder() {
    setBusy(true)
    setError('')
    try {
      if (delivery && !address.trim()) throw new Error('请填写本次订单的收货地址')
      if (!quoteReady) throw new Error('正在更新订单试算，请稍候')
      const submission = { ...input(), expected: quote,
        ...(draftRef.revision ? { draft: draftRef } : {}),
      }
      const saved = canSubmitContract && !returned
        ? await api('/sales-contracts', submission)
        : await api(returned ? '/orders/' + returned.order.id + '/resubmit' : '/orders',
          returned ? { return_revision: returned.order.return_revision, input: submission } : submission)
      onSaved(saved)
    } catch (err) {
      if (canSubmitContract && !returned) {
        try {
          const existing = await api('/orders/' + requestId)
          onSaved(existing)
          return
        } catch { /* The order was not durably created; keep the original error below. */ }
      }
      if (err.message.includes('已变化')) {
        setRequestId(newId())
        setError('订单资料已变化，正在自动更新价格与搭赠…')
        return
      }
      setQuote(null)
      setQuoteResultKey('')
      setQuoteStatus('error')
      setError(err.message)
    }
    finally { setBusy(false) }
  }
  async function saveDraft() {
    setBusy(true)
    setError('')
    setDraftSaved('')
    try {
      const saved = await api('/order-drafts/' + draftRef.id, { revision: draftRef.revision, draft: {
        order_number: orderNumber.trim(), header: headerInput(),
        customer_id: customer ? Number(customer.id) : null, customer_name: customer?.label ?? '',
        address: delivery ? address : '', delivery_method: deliveryMethod || null, remark,
          items: items.map(item => ({ product_id: item.product_id, quantity: Number(item.quantity),
          name: item.product.name, code: item.product.code, unit: item.product.unit,
          note: item.note ?? '', points: Number(item.points || 0) })),
        manual_terms: manualInput(),
      } }, 'PUT')
      setDraftRef({ id: saved.id, revision: saved.revision })
      setDraftSaved('草稿已保存')
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }
  function updateLine(productId, patch) {
    change(() => setItems(previous => previous.map(item => item.product_id === productId ? { ...item, ...patch } : item)))
  }
  return <div className="editor-grid">
    <div className="column">
      <section className="card">
        <div className="card-title"><h2>开单信息</h2></div>
        <div className="form-grid">
          <label>开单编号<input maxLength={50} required value={orderNumber} disabled={busy}
            onChange={event => change(() => setOrderNumber(event.target.value))} /></label>
          <label><span>开单日期<span className="required-mark" aria-label="必填">*</span></span>
            <input type="date" required value={header.date} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, date: event.target.value }))} /></label>
          <label>所属部门<input maxLength={100} value={header.department} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, department: event.target.value }))} /></label>
          <label>销售人员<input maxLength={100} value={header.salesperson} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, salesperson: event.target.value }))} /></label>
          <label>业务类型<select value={header.business_type} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, business_type: event.target.value }))}>
            <option value="正常">正常</option><option value="促销">促销</option>
            <option value="赠送">赠送</option><option value="样品">样品</option>
          </select></label>
        </div>
      </section>
      <section className="card">
        <div className="card-title"><h2>客户与配送信息</h2></div>
        <div className="form-grid">
          {customerId ? <div><span className="muted">订货客户<span className="required-mark" aria-label="必填">*</span></span><p>{record?.name ?? (profile.error || null) ??
            (profile.value ? '智邦未返回该客户资料' : '正在读取客户资料…')}</p></div> :
          <CatalogSelect useResource={useResource} kind="customers" label="订货客户" required disabled={busy}
            value={customer?.id ?? ''} onChange={selected => change(() => {
              setCustomer(selected); setItems([]); setAddressEdit(null); setManual(blankTerms)
            })} />}
          <label>交付方式<select value={deliveryMethod} disabled={!currentCustomer || busy}
            onChange={e => change(() => setDeliveryMethod(e.target.value))}>
            {Object.entries(deliveryMethods).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
          </select></label>
          {delivery && <>
            <label>收货人<input maxLength={100} value={header.recipient} disabled={!currentCustomer || busy}
              onChange={event => change(() => setHeader({ ...header, recipient: event.target.value }))} /></label>
            <label>收货电话<input maxLength={50} value={header.recipient_phone} disabled={!currentCustomer || busy}
              onChange={event => change(() => setHeader({ ...header, recipient_phone: event.target.value }))} /></label>
            <label className="wide-field"><span>收货地址<span className="required-mark" aria-label="必填">*</span></span>
              <input maxLength={200} required value={address}
              disabled={!currentCustomer || busy} placeholder={loadingProfile ? '正在读取智邦客户地址…' : '填写本次订单的收货地址'}
              onChange={e => change(() => setAddressEdit(e.target.value))} /></label>
          </>}
          {!customerId && profile.error && <div className="wide-field error" role="alert">
            客户详情读取失败。{profile.error} <button className="text-button" onClick={profile.refresh}>重试</button>
          </div>}
        </div>
      </section>
      <section className="card">
        <div className="card-title spread"><h2 id="product-lines">商品明细<span className="required-mark" aria-label="必填">*</span></h2>
          <span className="item-count">{items.length} 种商品</span></div>
        <div className="picker">
          <CatalogSelect useResource={useResource} kind="products" label="添加商品" disabled={!currentCustomer || busy}
            exclude={items.map(item => String(item.product_id))} onChange={addProduct} />
        </div>
        {items.length === 0 ? <Empty text={currentCustomer ? '选择商品开始开单' : '先选择订货客户'} /> :
          <div className="table-scroll order-lines-scroll" role="region" aria-labelledby="product-lines" tabIndex={0}><table className="order-lines">
            <thead><tr><th scope="col">商品<span className="required-mark" aria-label="必填">*</span></th>
              <th scope="col">型号</th><th scope="col">单位</th>
              <th scope="col">数量<span className="required-mark" aria-label="必填">*</span></th>
              <th scope="col" className="numeric">成交单价</th>
              <th scope="col" className="numeric">建议总价</th><th scope="col">备注</th><th scope="col">积分</th>
              <th scope="col" aria-label="操作" /></tr></thead>
            <tbody>{items.map(item => {
              const price = quoteReady
                ? quote.lines.find(line => !line.gift && line.product_id === item.product_id)?.price_cents
                : quoteStatus === 'waiting' || quoteStatus === 'loading' || item.fromSnapshot
                  ? null : item.product.price_cents
              return <tr key={item.product_id}>
              <td><strong>{item.product.name}</strong><small>{item.product.code}</small></td>
              <td>{item.product.model || '—'}</td><td>{item.product.unit}</td>
              <td><div className="quantity"><input aria-label={item.product.name + '数量'} type="number" min="1" max="100000" required
                disabled={busy} value={item.quantity} onChange={e => updateLine(item.product_id, { quantity: e.target.value })} />
                {(item.product.minimum_quantity > 1 || item.product.quantity_multiple > 1) &&
                  <small>{item.product.minimum_quantity} 起订 · {item.product.quantity_multiple} 的倍数</small>}
                </div>
              </td>
              <td className="numeric">{price == null ? '计算中…' : yuan(price)}</td>
              <td className="numeric">{price == null ? '—' : yuan(price * Number(item.quantity || 0))}</td>
              <td><input aria-label={item.product.name + '明细备注'} maxLength={200} value={item.note ?? ''} disabled={busy}
                onChange={event => updateLine(item.product_id, { note: event.target.value })} /></td>
              <td><input aria-label={item.product.name + '积分'} type="number" min="0" step="1" value={item.points ?? 0} disabled={busy}
                onChange={event => updateLine(item.product_id, { points: event.target.value })} /></td>
              <td><button className="icon-button" disabled={busy} aria-label={'移除' + item.product.name}
                onClick={() => change(() => {
                  setItems(items.filter(i => i !== item))
                  const { [item.product_id]: removed, ...prices } = manual.prices
                  setManual({ ...manual, prices, gifts: manual.gifts.map(gift => gift.source_product_id === item.product_id
                    ? { ...gift, source_product_id: null } : gift) })
                })}><Icon name="close" /></button></td>
            </tr>
            })}</tbody>
          </table></div>}
      </section>
      <section className="card">
        <div className="card-title"><h2>金额与票据</h2></div>
        <div className="form-grid">
          <label>整单优惠<select value={header.discount_mode} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, discount_mode: event.target.value }))}>
            <option value="amount">优惠金额</option><option value="rate">折扣比例</option>
          </select></label>
          <label>{header.discount_mode === 'amount' ? '优惠金额（元）' : '折扣比例（%）'}
            <input inputMode="decimal" maxLength={12} value={header.discount_value} disabled={busy}
              placeholder={header.discount_mode === 'amount' ? '0.00' : '例如 95 表示 95%'}
              onChange={event => change(() => setHeader({ ...header, discount_value: event.target.value }))} />
          </label>
          <label><span>本单票据类型<span className="required-mark" aria-label="必填">*</span></span>
            <select required value={invoiceOptions ? selectedInvoice?.name ?? '' :
              customInvoiceType ? 'other' : header.invoice_tax_rate == null ? '' : header.invoice_type + ':' + header.invoice_tax_rate}
            disabled={busy || !invoiceCatalog.value} onChange={event => {
              const value = event.target.value
              if (invoiceOptions) {
                const option = invoiceOptions.find(({ name }) => name === value)
                if (option) change(() => setHeader({ ...header, invoice_type: option.name, invoice_tax_rate: option.rate }))
                return
              }
              const [type, rate] = value.split(':')
              change(() => {
                setCustomInvoiceType(value === 'other')
                setHeader({ ...header, invoice_type: value === 'other' ? '' : type,
                  invoice_tax_rate: rate === undefined ? null : Number(rate) })
              })
            }}>
            <option value="" disabled>{invoiceCatalog.value ? '请选择票据类型和税率' : '读取票据类型中'}</option>
            {invoiceOptions ? invoiceOptions.map(({ name, label }) =>
              <option key={name} value={name}>{label}</option>) :
              invoiceTypes.map(type => <optgroup key={type} label={type}>
              {invoiceTaxRates.map(([rate, label]) =>
                <option value={type + ':' + rate} key={rate}>{type} · {label}</option>)}
            </optgroup>)}
            {!invoiceOptions && <option value="other">其他（手动填写）</option>}
          </select></label>
          {invoiceCatalog.error && <button type="button" className="button secondary" onClick={invoiceCatalog.refresh}>票据类型读取失败，重试</button>}
          {invoiceCatalog.value && !invoiceOptions && customInvoiceType && <label>自定义票据类型<input required maxLength={100} value={header.invoice_type}
            disabled={busy} placeholder="填写智邦使用的票据类型"
            onChange={event => change(() => setHeader({ ...header, invoice_type: event.target.value }))} />
          </label>}
          {invoiceCatalog.value && !invoiceOptions && customInvoiceType && <label><span>本单税率<span className="required-mark" aria-label="必填">*</span></span>
            <select required value={header.invoice_tax_rate ?? ''} disabled={busy}
              onChange={event => {
                const rate = event.target.value
                change(() => setHeader({ ...header, invoice_tax_rate: rate === '' ? null : Number(rate) }))
              }}>
              <option value="" disabled>请选择适用税率或征收率</option>
              {invoiceTaxRates.map(([rate, label]) => <option key={rate} value={rate}>{label}</option>)}
            </select>
          </label>}
          <label>开票计划<select value={header.invoice_plan} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, invoice_plan: event.target.value }))}>
            <option value="immediate">开票</option><option value="deferred">延后开票</option>
          </select></label>
          <div><span className="muted">币种</span><p>人民币（CNY）</p></div>
          {quoteReady && <div><span className="muted">整单优惠核算</span><p>{yuan(quote.discount_cents)} · 商品应收 {yuan(quote.total_cents)}</p></div>}
        </div>
      </section>
      {canManual && <ManualTerms value={manual} items={items} disabled={!currentCustomer || busy}
        onChange={next => change(() => setManual(next))} />}
      {!canManual && previousTerms && <p className="inline-alert" role="status">此单包含手工调价或搭赠，请由有权限的员工继续处理。</p>}
      <section className="card">
        <div className="card-title"><h2>合同备注</h2><p className="muted">保存到智邦合同原生“备注”字段。</p></div>
        <label className="note"><textarea aria-label="订单备注" maxLength={200} rows={3} disabled={busy}
          placeholder="填写需要记录在合同中的内容" value={remark} onChange={e => change(() => setRemark(e.target.value))} /></label>
      </section>
    </div>
    <aside className="editor-summary" aria-label="订单结算">
      <section className="card summary">
        <div className="card-title"><h2>订单结算</h2></div>
        <dl><div><dt>计价商品</dt><dd>{totalQuantity}</dd></div>
          <div><dt>搭赠商品</dt><dd>{quoteReady ? quote.lines.filter(l => l.gift).reduce((sum, l) => sum + l.quantity, 0) : '—'}</dd></div></dl>
        <div className="amount" role="status"><span>合同总额</span><strong>{quoteReady ? yuan(quote.total_cents + (quote.freight_cents ?? 0)) : '—'}</strong></div>
        {quoteReady && <dl><div><dt>商品总额</dt><dd>{yuan(quote.total_cents + quote.discount_cents)}</dd></div>
          <div><dt>整单优惠</dt><dd>{yuan(quote.discount_cents)}</dd></div>
          <div><dt>运费</dt><dd>{yuan(quote.freight_cents ?? 0)}</dd></div>
          {!customerId && <div><dt>预计返利合计</dt><dd>{yuan(quote.rebate_cents ?? 0)}</dd></div>}
          {rebateTypes.filter(kind => quote.rebate_by_type?.[kind.id] != null).map(kind =>
            <div key={kind.id}><dt>{kind.name}</dt><dd>{yuan(quote.rebate_by_type[kind.id])}</dd></div>)}</dl>}
        {quoteReady && quote.lines.filter(l => l.gift).map((line, idx) => <div key={idx} className="gift-note">
          <Icon name="gift" /><div>{line.name} × {line.quantity} {line.unit}<small>{line.policy}</small></div>
        </div>)}
        <p className="muted" role="status">{quoteStatus === 'waiting' || quoteStatus === 'loading' ? '正在根据当前开单内容更新价格与搭赠…' :
          quoteReady && !invoiceReady ? '价格与搭赠已实时更新，选择票据类型及税率后即可提交。' :
            quoteReady ? '价格与搭赠已按当前内容实时更新。' : ''}</p>
        {error && <p className="error" role="alert">{error}</p>}
        {draftSaved && <p className="muted" role="status">{draftSaved}</p>}
        {canDraft && <button className="button secondary" disabled={busy || (!canManual && !!previousTerms) || (!customer && !remark.trim())}
          onClick={saveDraft}>保存草稿</button>}
        <button className="button primary" disabled={!quoteReady || !invoiceReady || busy || (delivery && loadingProfile) || (!canManual && !!previousTerms)}
          onClick={submitOrder}>
          {canSubmitContract && !returned ? '开单并生成智邦合同' : returned ? '重新提交审核' : '提交审核'} <Icon name="arrow" /></button>
        {onCancel && <button className="button secondary" disabled={busy} onClick={onCancel}>
          {draftEntry ? '返回草稿列表' : '返回订单详情'}</button>}
      </section>
    </aside>
  </div>
}

function ManualTerms({ value, items, disabled, onChange }) {
  const updateGift = (index, field, next) => onChange({ ...value,
    gifts: value.gifts.map((gift, i) => i === index ? { ...gift, [field]: next } : gift),
  })
  return <details className="card manual-terms">
    <summary className="card-title">手工调价与搭赠</summary>
    <div className="form-grid">
      <label className="wide-field">审批原因<input maxLength={200} value={value.reason} disabled={disabled}
        onChange={event => onChange({ ...value, reason: event.target.value })} /></label>
      {items.map(({ product_id, product }) => <label key={product_id}>{product.name} 手工含税单价（元）
        <input inputMode="decimal" placeholder="留空沿用客户价" value={value.prices[product_id] ?? ''} disabled={disabled}
          onChange={event => onChange({ ...value, prices: { ...value.prices, [product_id]: event.target.value } })} />
      </label>)}
      <CatalogSelect useResource={useResource} kind="products" label="添加手工赠品"
        disabled={disabled || value.gifts.length >= 20}
        exclude={value.gifts.map(gift => String(gift.product_id))}
        onChange={choice => choice && onChange({ ...value, gifts: [...value.gifts, {
          product_id: Number(choice.id), quantity: 1, source_product_id: null,
        }] })} />
      {value.gifts.map((gift, index) => <div className="wide-field" key={gift.product_id}>
        <CatalogSelect useResource={useResource} kind="products" label={'手工赠品 ' + (index + 1)}
          disabled value={String(gift.product_id)} onChange={() => {}} />
        <label>搭赠数量<input type="number" min="1" max="100000" value={gift.quantity} disabled={disabled}
          onChange={event => updateGift(index, 'quantity', event.target.value)} /></label>
        <label>关联正品<select value={gift.source_product_id ?? ''} disabled={disabled}
          onChange={event => updateGift(index, 'source_product_id', Number(event.target.value) || null)}>
          <option value="">整单</option>
          {items.map(({ product_id, product }) => <option key={product_id} value={product_id}>{product.name}</option>)}
        </select></label>
        <button className="text-button" disabled={disabled} onClick={() => onChange({ ...value,
          gifts: value.gifts.filter((_, i) => i !== index) })}>移除赠品</button>
      </div>)}
    </div>
  </details>
}

function DraftList({ onEdit }) {
  const { value: drafts, error, refresh } = useResource('/order-drafts')
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState('')
  async function act(draft, discard) {
    if (discard && !window.confirm('作废这份草稿？')) return
    setBusy(true)
    setActionError('')
    try {
      const path = '/order-drafts/' + draft.id
      if (discard) {
        await api(path + '/' + draft.revision, undefined, 'DELETE')
        refresh()
      } else {
        onEdit(await api(path))
      }
    } catch (err) { setActionError(err.message) }
    finally { setBusy(false) }
  }
  return <section className="card">
    {(error || actionError) && <p className="inline-alert error" role="alert">{actionError || error}</p>}
    {!error && !drafts?.length && <Empty text={drafts ? '暂无草稿' : '正在加载草稿…'} />}
    {!!drafts?.length && <div className="table-scroll"><table>
      <thead><tr><th>客户</th><th>商品数</th><th>更新时间</th><th>操作</th></tr></thead>
      <tbody>{drafts.map(draft => <tr key={draft.id}>
        <td>{draft.customer_name || '未选客户'}</td><td>{draft.item_count}</td>
        <td>{draft.updated_at.slice(0, 19).replace('T', ' ')}</td>
        <td><button className="text-button" disabled={busy} onClick={() => act(draft, false)}>继续编辑</button>
          {'　'}<button className="text-button" disabled={busy} onClick={() => act(draft, true)}>作废</button></td>
      </tr>)}</tbody>
    </table></div>}
  </section>
}

function approvalLabel(order, identity) {
  if (order.contract_submitted) return '核对合同并完成审核'
  return identity.contract_submission_required ? '审核并提交智邦合同' : '审核通过'
}

function approvalBlock(identity) {
  if (!identity.contract_submission_required || identity.can_submit_contract) return ''
  if (identity.contract_write_configured === false) {
    return '智邦合同写入尚未启用。请在「系统设置 → 智邦高级设置」检查合同回查和写入配置。连接原点智邦可使用内置默认值，保存后重启服务。'
  }
  return '请用具备合同新增和查询权限的智邦员工账号登录。'
}

function OrderList({ onOpen, refreshKey, identity }) {
  const { staff } = identity
  const [month, setMonth] = useState('')
  const [state, setState] = useState('')
  const [search, setSearch] = useState('')
  const [contractStatus, setContractStatus] = useState('')
  const [hasGifts, setHasGifts] = useState('')
  const [operator, setOperator] = useState('')
  const [customer, setCustomer] = useState('')
  const [exportError, setExportError] = useState('')
  const [exporting, setExporting] = useState(false)
  const [reviewing, setReviewing] = useState({})
  const [reviewResult, setReviewResult] = useState(null)
  const q = new URLSearchParams()
  if (month) q.set('month', month)
  if (state) q.set('state', state)
  if (search.trim()) q.set('search', search.trim())
  if (contractStatus) q.set('contract_status', contractStatus)
  if (hasGifts) q.set('has_gifts', hasGifts)
  if (operator.trim()) q.set('operator', operator.trim())
  if (customer) q.set('customer_id', customer)
  const resource = useResource('/orders?' + q, refreshKey)
  const rows = resource.value
  const blocked = approvalBlock(identity)
  async function act(order, deleting = false) {
    if (deleting && !window.confirm('删除这张待审核订单？')) return
    setReviewing(current => ({ ...current, [order.id]: true }))
    setReviewResult(null)
    try {
      if (deleting) {
        await api('/orders/' + order.id, undefined, 'DELETE')
        setReviewResult({ order, text: '订单已删除。' })
      } else {
        const result = await api('/orders/' + order.id + '/actions', 'approve')
        setReviewResult({ order, text: result.order.zhibang_number
          ? '审核通过，智邦合同 ' + result.order.zhibang_number + ' 已核对。' : '审核通过。' })
      }
    } catch (err) {
      setReviewResult({ order, text: err.message, error: true })
    } finally {
      resource.refresh()
      setReviewing(current => ({ ...current, [order.id]: false }))
    }
  }
  return <section className="card">
    <div className="filters order-filters">
      <label>月份<input type="month" value={month} onChange={e => setMonth(e.target.value)} /></label>
      <label>状态<select value={state} onChange={e => setState(e.target.value)}><option value="">全部</option>
        {Object.entries(status).map(([key, label]) => <option value={key} key={key}>{label}</option>)}</select></label>
      <label>搜索<input value={search} onChange={e => setSearch(e.target.value)} placeholder={staff ? '客户名称、订单号或合同号' : '订单号'} /></label>
      {staff && <label>智邦合同<select value={contractStatus} onChange={e => setContractStatus(e.target.value)}>
        <option value="">全部</option><option value="pending">待关联</option>
        <option value="uncertain">写入结果待确认</option><option value="linked">已关联</option>
      </select></label>}
      <label>搭赠<select value={hasGifts} onChange={e => setHasGifts(e.target.value)}>
        <option value="">全部</option><option value="true">有搭赠</option><option value="false">无搭赠</option>
      </select></label>
      {staff && <CatalogSelect useResource={useResource} kind="customers" label="客户" value={customer}
        onChange={selected => setCustomer(selected?.id ?? '')} />}
      {staff && <label>实际操作员<input value={operator} maxLength={200} onChange={e => setOperator(e.target.value)}
        placeholder="输入完整登录名" /></label>}
      {staff && <button className="button secondary" disabled={exporting} onClick={async () => {
        setExportError(''); setExporting(true)
        try { await downloadExcel('/orders/export?' + q, 'sales-orders.xlsx') }
        catch (err) { setExportError(err.message) }
        finally { setExporting(false) }
      }}>导出 Excel</button>}
    </div>
    {exportError && <p className="inline-alert error" role="alert">{exportError}</p>}
    {reviewResult && <p className={'inline-alert ' + (reviewResult.error ? 'error' : 'success')}
      role={reviewResult.error ? 'alert' : 'status'}>
      {shortNumber(reviewResult.order.number)} · {reviewResult.text}
    </p>}
    {blocked && rows?.some(row => row.can_review && row.order.state === 'pending') &&
      <p className="inline-alert">{blocked}</p>}
    {resource.error ? <p className="inline-alert error" role="alert">{resource.error}</p> :
      !rows?.length ? <Empty text={rows ? '暂无符合条件的记录' : '正在加载…'} /> :
      <div className="table-scroll" role="region" aria-label="订单查询结果" tabIndex={0}>
        <table><thead><tr><th scope="col">订单号</th><th scope="col">客户</th><th scope="col">日期</th>
          <th scope="col" className="numeric">金额</th><th scope="col">搭赠</th><th scope="col">状态</th>{staff && <th scope="col">智邦合同</th>}
          <th scope="col">操作</th></tr></thead>
          <tbody>{rows.map(({ order, snapshot, can_review, can_delete }) => <tr key={order.id}>
            <td><button className="text-button" title={order.number} onClick={() => onOpen(order.id)}>{shortNumber(order.number)}</button></td>
            <td>{snapshot.customer_name}</td><td>{date(order.created_at)}</td><td className="numeric">{yuan(order.total_cents)}</td>
            <td>{snapshot.lines.some(line => line.gift) ? '有' : '—'}</td>
            <td><Badge state={order.state} /></td>
            {staff && <td>{order.zhibang_number ?? (order.contract_submitted ? '写入结果待确认' : (order.state === 'approved' ? '待关联' : '—'))}</td>}
            <td><div className="order-row-actions">
              {staff && can_review && order.state === 'pending' &&
                <button className="button primary" disabled={reviewing[order.id] || Boolean(blocked)}
                  onClick={() => act(order)}>{reviewing[order.id] ? '处理中…' : approvalLabel(order, identity)}</button>}
              <button className="button secondary" onClick={() => onOpen(order.id)}>详情</button>
              {can_delete && <button className="text-button danger-text" disabled={reviewing[order.id]}
                onClick={() => act(order, true)}>删除订单</button>}
            </div></td>
          </tr>)}</tbody></table>
      </div>}
  </section>
}

function ReportPage({ page, onOpen, refreshKey, canExportMonthEnd }) {
  const isRebate = page === 'rebates'
  const defaults = isRebate ? { month: todayMonth() } : {}
  const initialSort = isRebate ? { key: 'customer', direction: 'asc' } : { key: 'date', direction: 'desc' }
  const [filters, setFilters] = useState(defaults)
  const [sort, setSort] = useState(initialSort)
  const [exporting, setExporting] = useState(false)
  const [exportError, setExportError] = useState('')
  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(filters)) if (value.trim()) query.set(key, value.trim())
  query.set('sort', sort.key)
  query.set('direction', sort.direction)
  const queryString = query.toString()
  const resource = useResource('/' + page + '?' + queryString, refreshKey)
  const rows = (isRebate ? resource.value?.customers : resource.value) ?? []
  const rebateTypes = isRebate ? resource.value?.types ?? [] : []
  const change = (key, value) => { setFilters(f => ({ ...f, [key]: value })); setExportError('') }
  const textFilter = (key, label, placeholder) => <label>{label}<input value={filters[key] ?? ''} maxLength={100}
    placeholder={placeholder} onChange={e => change(key, e.target.value)} /></label>
  function sortBy(key) {
    setSort(s => ({ key, direction: s.key === key && s.direction === 'asc' ? 'desc' : 'asc' }))
  }
  const orderLink = (id, number) => <button className="text-button" title={number}
    onClick={() => onOpen(id)}>{shortNumber(number)}</button>
  async function exportReport(monthEnd = false) {
    setExportError('')
    setExporting(true)
    try {
      const path = monthEnd ? '/month-end/export?' + new URLSearchParams({month: filters.month}) : '/' + page + '/export?' + queryString
      await downloadExcel(path, page + '.xlsx')
    } catch (err) { setExportError(err.message) }
    finally { setExporting(false) }
  }
  const columns = isRebate ? [
    { key: 'customer', label: '客户', sortable: true, render: row => <strong>{row.name}</strong> },
    { key: 'total', label: '返利金额', numeric: true, sortable: true, render: row => <strong>{yuan(row.total_cents)}</strong> },
    ...rebateTypes.map(kind => ({ key: 'type-' + kind.id, label: kind.name, numeric: true,
      render: row => yuan(row.by_type?.[kind.id] ?? 0) })),
    { key: 'entries', label: '明细笔数', numeric: true, sortable: true, render: row => row.entries.length },
  ] : [
    { key: 'date', label: '下单日期', sortable: true, render: row => date(row.date) },
    { key: 'customer', label: '客户', sortable: true, render: row => row.customer },
    { key: 'product', label: '赠品', sortable: true, render: row => <><strong>{row.line.name}</strong><small>{row.line.code}</small></> },
    { key: 'quantity', label: '赠送数量', numeric: true, sortable: true, render: row => <>{row.line.quantity} {row.line.unit}</> },
    { key: 'source', label: '关联正品', sortable: true, render: row => <>{row.source_name || '—'}{row.source_code && <small>{row.source_code}</small>}</> },
    { key: 'policy', label: '搭赠政策', sortable: true, render: row => row.line.policy ?? '—' },
    { key: 'order', label: '订单编号', sortable: true, render: row => <>{orderLink(row.order_id, row.number)}{row.zhibang_number && <small>{row.zhibang_number}</small>}</> },
    { key: 'state', label: '订单状态', sortable: true, render: row => <Badge state={row.state} /> },
  ]
  const total = isRebate ? rows.reduce((sum, row) => sum + row.total_cents, 0) : 0
  return <section className="card report">
    <div className="report-toolbar">
      <div className="report-fields">
        <label>{isRebate ? '统计月份' : '下单月份'}<input type="month" value={filters.month ?? ''}
          onChange={e => change('month', e.target.value || (isRebate ? todayMonth() : ''))} /></label>
        {textFilter('customer', '客户', '输入客户名称')}
        {textFilter('order', '订单／合同', '输入订单号或智邦合同号')}
        {!isRebate && <>
          {textFilter('product', '赠品', '输入名称或编码')}
          {textFilter('source', '关联正品', '输入名称或编码')}
          {textFilter('policy', '搭赠政策', '输入政策名称')}
          <label>搭赠来源<select value={filters.gift_origin ?? ''} onChange={event => change('gift_origin', event.target.value)}>
            <option value="">全部</option><option value="automatic">自动</option><option value="manual">手工</option>
          </select></label>
          <label>订单状态<select value={filters.state ?? ''} onChange={e => change('state', e.target.value)}>
            <option value="">全部状态</option>{Object.entries(status).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
          </select></label>
        </>}
      </div>
      <div className="report-action-bar">
        <span className="muted">{isRebate && resource.value ? <>筛选结果净返利 <strong>{yuan(total)}</strong></> : null}</span>
        <button className="button secondary" onClick={() => { setFilters(defaults); setSort(initialSort); setExportError('') }}>重置筛选</button>
        {isRebate && canExportMonthEnd && <button className="button secondary"
          onClick={() => exportReport(true)} disabled={exporting}
          title="导出所选月份的全公司返利与审核搭赠，其他筛选条件仅用于当前报表">导出全公司月末汇总</button>}
        <button className="button primary" onClick={() => exportReport()} disabled={!resource.value || exporting}>
          {exporting ? '正在导出…' : '导出 Excel'}
        </button>
      </div>
    </div>
    {(exportError || resource.error) && <p className="inline-alert error" role="alert">{exportError || resource.error}</p>}
    <ReportTable key={queryString} label={isRebate ? '月度返利结果' : '搭赠查询结果'}
      rows={rows} columns={columns} sort={sort} onSort={sortBy}
      emptyMessage={resource.error ? '查询失败' : (resource.value ? '暂无符合条件的记录' : '正在加载…')}
      rowKey={(row, index) => isRebate ? row.customer_id : row.order_id + ':' + index}
      detail={isRebate ? row => <div className="rebate-detail table-scroll">
        <table><thead><tr><th>订单编号</th><th>智邦合同号</th><th>原因</th><th className="numeric">金额</th>
          {rebateTypes.map(kind => <th key={kind.id} className="numeric">{kind.name}</th>)}</tr></thead>
          <tbody>{row.entries.map((entry, index) => <tr key={index}><td>{orderLink(entry.order_id, entry.number)}</td>
            <td>{entry.zhibang_number ?? '—'}</td>
            <td>{entry.reason}</td><td className="numeric">{yuan(entry.amount_cents)}</td>
            {rebateTypes.map(kind => <td key={kind.id} className="numeric">{yuan(entry.by_type?.[kind.id] ?? 0)}</td>)}
          </tr>)}</tbody>
        </table>
      </div> : undefined} />
  </section>
}

function OrderDetail({ id, onBack, onEditReturned, onRepeat, identity }) {
  const rebateTypes = useResource(identity.staff ? '/rebate-types' : null).value ?? []
  const { value, error, refresh } = useResource('/orders/' + id)
  const [errorAction, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [preview, setPreview] = useState(null)
  const [lookup, setLookup] = useState(null)
  const [contract, setContract] = useState('')
  const [notice, setNotice] = useState('')
  const [fulfillmentRefresh, setFulfillmentRefresh] = useState(0)
  async function perform(suffix, body, success) {
    setError('')
    setNotice('')
    if (suffix === 'contract-lookup') setLookup(null)
    setBusy(true)
    try {
      const result = await api('/orders/' + id + '/' + suffix, body)
      if (suffix === 'contract-preview') setPreview(result)
      else if (suffix === 'contract-lookup') setLookup(result)
      else {
        if (['contract-link', 'contract-submit'].includes(suffix)) {
          setLookup(null)
          setFulfillmentRefresh(version => version + 1)
        }
        refresh()
        setNotice(success)
      }
    } catch (e) {
      setError(e.message)
      if (['actions', 'contract-submit'].includes(suffix)) refresh()
    }
    finally { setBusy(false) }
  }
  if (!value) return <section className="card"><Empty text={error || '正在加载订单…'} /></section>
  const { order, snapshot, can_edit, can_review, can_manage_contract, can_delete } = value
  async function removeOrder() {
    if (!window.confirm('删除这张待审核订单？')) return
    setError('')
    setNotice('')
    setBusy(true)
    try {
      await api('/orders/' + id, undefined, 'DELETE')
      onBack()
    } catch (err) {
      setError(err.message)
      refresh()
    } finally { setBusy(false) }
  }
  return <div className="column">
    <section className="card">
      <div className="card-title spread"><div><h2>{snapshot.customer_name}</h2><small className="break-word">{order.number}</small></div>
        <Badge state={order.state} /></div>
      <div className="details-meta"><span>开单日期 {snapshot.header.date || date(order.created_at)}</span>
        <span>商品原额 {yuan(snapshot.total_cents + snapshot.discount_cents)}</span>
        {snapshot.discount_cents > 0 && <span>整单优惠 {yuan(snapshot.discount_cents)}</span>}
        <span>商品应收 {yuan(snapshot.total_cents)}</span>
        {(snapshot.freight_cents ?? 0) > 0 && <span>运费 {yuan(snapshot.freight_cents)}</span>}
        <span>合同总额 {yuan(order.total_cents)}</span>
        {snapshot.header.department && <span>所属部门 {snapshot.header.department}</span>}
        {snapshot.header.salesperson && <span>销售人员 {snapshot.header.salesperson}</span>}
        {snapshot.header.business_type && <span>业务类型 {snapshot.header.business_type}</span>}
        {snapshot.header.recipient && <span>收货人 {snapshot.header.recipient}</span>}
        {snapshot.header.recipient_phone && <span>收货电话 {snapshot.header.recipient_phone}</span>}
        <span>开票计划 {snapshot.header.invoice_plan === 'deferred' ? '延后开票' : '开票'}</span>
        {snapshot.header.invoice_type && <span>本单票据 {snapshot.header.invoice_type}
          {snapshot.header.invoice_tax_rate != null && ` · ${snapshot.header.invoice_tax_rate}%`}</span>}
        <span>币种 人民币（CNY）</span>
        {identity.staff && <span>{order.source === 'customer' ? '客户自助' : '业务开单'}
          {order.created_by && <> · {order.created_by}</>}</span>}
        {snapshot.rebate_cents != null && ['pending', 'approved'].includes(order.state) &&
          <span>{order.state === 'approved' ? '订单确认返利' : '预计返利'} {yuan(snapshot.rebate_cents)}</span>}
        {['pending', 'approved'].includes(order.state) &&
          rebateTypes.filter(kind => snapshot.rebate_by_type?.[kind.id] != null).map(kind =>
            <span key={kind.id}>{kind.name} {yuan(snapshot.rebate_by_type[kind.id])}</span>)}
        {snapshot.address && <span>收货地址 {snapshot.address}</span>}
        {snapshot.delivery_method && <span>交付方式 {deliveryMethods[snapshot.delivery_method]}</span>}
        {identity.staff && <span>智邦合同 {order.zhibang_number ?? (order.contract_submitted ? '写入结果待确认' : (order.state === 'approved' ? '待关联' : '—'))}</span>}
        {order.zhibang_id && <span>智邦内部 ID {order.zhibang_id} · 已核对</span>}</div>
      <div className="table-scroll" role="region" aria-label="订单商品明细" tabIndex={0}>
        <table><thead><tr><th scope="col">商品</th><th scope="col">型号</th><th scope="col">类型</th>
          <th scope="col">数量</th>
          <th scope="col" className="numeric">成交单价</th><th scope="col" className="numeric">整单优惠</th>
          <th scope="col" className="numeric">行应收</th>
          {(snapshot.freight_cents ?? 0) > 0 && <th scope="col" className="numeric">行运费</th>}
          <th scope="col">备注</th><th scope="col">积分</th>
          {identity.staff && <th scope="col">搭赠规则</th>}</tr></thead>
        <tbody>{snapshot.lines.map((line, index) => <tr key={index}><td><strong>{line.name}</strong><small>{line.code}</small></td>
          <td>{line.model || '—'}</td>
          <td>{line.gift ? <span className="badge approved">搭赠</span> : '销售'}</td>
          <td>{line.quantity} {line.unit}</td>
          <td className="numeric">{yuan(line.price_cents)}</td><td className="numeric">{yuan(line.discount_cents)}</td>
          <td className="numeric">{yuan(line.price_cents * line.quantity - line.discount_cents)}</td>
          {(snapshot.freight_cents ?? 0) > 0 && <td className="numeric">{line.gift ? '—' : yuan(line.freight_cents ?? 0)}</td>}
          <td>{line.note || '—'}</td><td>{line.points || 0}</td>
          {identity.staff && <td>{line.policy ?? '—'}</td>}</tr>)}</tbody></table></div>
      {order.remark && <p className="inline-alert">备注 · {order.remark}</p>}
      {identity.staff && value.events?.length > 0 && <details className="order-events">
        <summary>处理记录</summary>
        <ul>{value.events.map((event, index) => <li key={index}>
          {event.time.slice(0, 19).replace('T', ' ')} · {event.actor} · {status[event.action]}
        </li>)}</ul>
      </details>}
      {identity.staff && snapshot.manual_terms && <p className="inline-alert">手工调价／搭赠审批原因 · {snapshot.manual_terms.reason}</p>}
      <div className="detail-actions">
        <button className="button secondary" onClick={onBack}>返回列表</button>
        {order.state === 'pending' && can_review && <>
          <button className="button primary" disabled={busy || Boolean(approvalBlock(identity))}
            onClick={() => perform('actions', 'approve', identity.contract_submission_required ? '订单已审核，智邦合同已提交并核对。' : '订单已审核。')}>
            {approvalLabel(order, identity)}
          </button>
          {!order.contract_submitted && <button className="button secondary" disabled={busy} onClick={() => perform('actions', 'return', '订单已退回。')}>退回</button>}
          {approvalBlock(identity) && <p className="inline-alert">{approvalBlock(identity)}</p>}
        </>}
        {order.state === 'returned' && can_edit && onEditReturned && <button className="button primary" disabled={busy}
          onClick={() => onEditReturned(value)}>修改后重新提交</button>}
        {onRepeat && <button className="button secondary" disabled={busy} onClick={() => onRepeat(value)}>{identity.staff ? '复制开单' : '再次订购'}</button>}
        {can_delete && <button className="text-button danger-text" disabled={busy} onClick={removeOrder}>删除订单</button>}
        {order.state === 'returned' && (can_edit || can_review) && <button className="button secondary" disabled={busy}
          onClick={() => { if (window.confirm('取消这张订单？')) perform('actions', 'cancel', '订单已取消。') }}>取消订单</button>}
      </div>
      {(errorAction || notice) && <p className={'inline-alert ' + (errorAction ? 'error' : 'success')} role={errorAction ? 'alert' : 'status'}>{errorAction || notice}</p>}
    </section>
    {order.state === 'approved' && identity.staff && <section className="card">
      <div className="card-title"><h2>智邦合同</h2></div>
      {can_manage_contract && !order.zhibang_number && approvalBlock(identity) &&
        <p className="inline-alert">{approvalBlock(identity)}</p>}
      <div className="detail-actions"><button className="button secondary" disabled={busy}
        onClick={() => preview ? setPreview(null) : perform('contract-preview')}>{preview ? '收起字段预览' : '查看字段预览'}</button>
        {identity.can_lookup_contract && <button className="button secondary" disabled={busy}
          onClick={() => perform('contract-lookup')}>回查智邦合同</button>}
        {identity.can_submit_contract && can_manage_contract && !order.zhibang_number && <button className="button primary" disabled={busy}
          onClick={() => {
            if (order.contract_submitted || window.confirm('将这张订单提交为智邦销售合同？')) {
              perform('contract-submit', {}, '已在智邦读回合同并核对订单明细。')
            }
          }}>{order.contract_submitted ? '核对智邦合同状态' : '继续提交到智邦'}</button>}
        {can_manage_contract && !order.zhibang_number && !order.contract_submitted && <form className="inline-form" onSubmit={e => {
          e.preventDefault(); perform('contract-link', { number: contract }, '合同编号已登记。')
        }}><input aria-label="智邦合同编号" maxLength={50} required value={contract}
          placeholder="输入已核对的智邦合同编号" onChange={e => setContract(e.target.value)} />
          <button className="button primary" disabled={busy}>人工关联</button></form>}
      </div>
      {lookup && <p className="inline-alert" role="status">{{
        found: `已找到合同 ${lookup.number}（内部 ID ${lookup.id}），请核对合同明细。`,
        not_found: '当前智邦账号未查到编号完全一致的合同。',
        ambiguous: '查到多份同编号合同，请到智邦人工核对。',
        customer_mismatch: '合同客户名称与订单快照不同，请到智邦人工核对。',
        incomplete: '当前结果无法确认是否完整，请到智邦人工核对。',
      }[lookup.status]}</p>}
      {preview && <div className="preview">
        <p>订单确认返利 {yuan(preview.local_policy_summary.order_rebate_cents)} · {preview.local_policy_summary.gift_summary}</p>
        <pre>{JSON.stringify(preview.contract, null, 2)}</pre>
        <small>{preview.pending_verification.join('；')}</small>
      </div>}
    </section>}
    {order.state === 'approved' && <Fulfillment useResource={useResource} orderId={id}
      refreshKey={fulfillmentRefresh} staff={identity.staff} />}
  </div>
}

function SignIn({ onLogin, notice }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function submit(event) {
    event.preventDefault()
    setBusy(true)
    setError('')
    try {
      const identity = await api('/auth/login', { username, password })
      setPassword('')
      onLogin(identity)
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }
  return <main className="sign-in">
    <form className="card sign-in-card" onSubmit={submit} aria-labelledby="login-title">
      <Brand />
      <div className="sign-in-heading">
        <h1 id="login-title">登录</h1>
        <p className="muted">使用已开通的员工或订货账号登录。</p>
      </div>
      <label>账号<input name="username" autoComplete="username" required maxLength={100}
        value={username} onChange={event => setUsername(event.target.value)} disabled={busy} /></label>
      <label>密码<input name="password" type="password" autoComplete="current-password" required maxLength={256}
        value={password} onChange={event => setPassword(event.target.value)} disabled={busy} /></label>
      {(error || notice) && <p className="error" role="alert">{error || notice}</p>}
      <button className="button primary" type="submit" disabled={busy}>{busy ? '登录中…' : '登录'}</button>
    </form>
  </main>
}

function App() {
  const [identity, setIdentity] = useState(null)
  const [checking, setChecking] = useState(true)
  const [notice, setNotice] = useState('')
  useEffect(() => {
    let active = true
    const expired = () => {
      setIdentity(null)
      setNotice('会话已过期，请重新登录。')
    }
    window.addEventListener('sales-session-expired', expired)
    sessionFetch('/auth/session').then(async response => {
      if (active && response.ok) setIdentity(await response.json())
      else if (active && response.status !== 401) setNotice('无法检查登录状态，请重试。')
    }).catch(() => { if (active) setNotice('无法连接开单服务。') })
      .finally(() => { if (active) setChecking(false) })
    return () => { active = false; window.removeEventListener('sales-session-expired', expired) }
  }, [])
  async function signOut() {
    try {
      await api('/auth/logout', {})
      setIdentity(null)
      setNotice('')
    } catch (err) { setNotice(err.message) }
  }
  if (checking) return <main className="sign-in" role="status">正在检查登录状态…</main>
  if (!identity) return <SignIn notice={notice} onLogin={user => { setNotice(''); setIdentity(user) }} />
  return <Workspace key={identity.username} identity={identity} signOut={signOut} notice={notice} />
}

function WorkspaceNav({ entries, page, labels, onNavigate }) {
  return <nav className="workspace-nav" aria-label="主导航">
    {entries.map(([key, label, icon]) =>
      <button type="button" aria-current={key === page ? 'page' : undefined}
        key={key} onClick={() => onNavigate(key)}><Icon name={icon} />{labels[key] ?? label}</button>)}
  </nav>
}

function Workspace({ identity, signOut, notice }) {
  const [page, setPage] = useState(identity.can_open_order ? 'new' : 'orders')
  const [orderId, setOrderId] = useState(null)
  const [returned, setReturned] = useState(null)
  const [repeated, setRepeated] = useState(null)
  const [draft, setDraft] = useState(null)
  const canDraft = identity.staff && identity.can_open_order
  const [backPage, setBackPage] = useState('orders')
  const [reportRefresh, setReportRefresh] = useState(0)
  const [menuOpen, setMenuOpen] = useState(false)
  const drawer = useRef(null)
  const closeMenuButton = useRef(null)
  const heading = useRef(null)
  const closeMenu = useCallback(() => {
    drawer.current?.close()
    setMenuOpen(false)
  }, [])
  const go = next => { setPage(next); setOrderId(null); setReturned(null); setRepeated(null); setDraft(null) }
  const open = id => { setBackPage(page === 'new' ? 'orders' : page); setOrderId(id) }
  const labels = identity.staff ? {} : { new: '商品订购', orders: '我的订单' }
  const title = draft ? '继续编辑草稿' : repeated ? (identity.staff ? '复制开单' : '再次订购') :
    returned ? '修改退回订单' : orderId ? '订单详情' : labels[page] ?? navigation.find(([key]) => key === page)[1]
  const previousTitle = useRef(title)
  const entries = navigation.filter(([key]) => (key !== 'new' || identity.can_open_order)
    && (key !== 'drafts' || canDraft)
    && (!['rules', 'freight'].includes(key) || identity.can_manage_rules) && (key !== 'gifts' || identity.staff)
    && (key !== 'rebates' || identity.can_view_rebates)
    && (key !== 'settings' || identity.can_manage_settings))
  useEffect(() => {
    if (previousTitle.current === title) return
    previousTitle.current = title
    heading.current.focus()
  }, [title])
  useEffect(() => {
    const desktop = window.matchMedia('(min-width: 48rem)')
    const closeOnDesktop = event => { if (event.matches) closeMenu() }
    desktop.addEventListener('change', closeOnDesktop)
    return () => desktop.removeEventListener('change', closeOnDesktop)
  }, [closeMenu])
  function openMenu() {
    drawer.current.showModal()
    closeMenuButton.current.focus()
    setMenuOpen(true)
  }

  return <div className="workspace">
    <a className="skip-link" href="#page-title">跳到主要内容</a>
    <aside className="sidebar">
      <Brand />
      <WorkspaceNav entries={entries} page={page} labels={labels} onNavigate={go} />
    </aside>
    <dialog id="workspace-menu" className="mobile-menu" aria-label="工作台导航" ref={drawer}
      onCancel={() => setMenuOpen(false)}
      onClick={event => { if (event.target === event.currentTarget) closeMenu() }}>
      <div className="mobile-menu-content">
        <div className="mobile-menu-header"><Brand />
          <button type="button" className="icon-button nav-toggle" ref={closeMenuButton}
            aria-label="关闭导航" onClick={closeMenu}><Icon name="close" /></button>
        </div>
        <WorkspaceNav entries={entries} page={page} labels={labels} onNavigate={next => {
          closeMenu()
          go(next)
        }} />
      </div>
    </dialog>
    <div className="workspace-body">
      <header className="top">
        <button type="button" className="icon-button nav-toggle menu-toggle" aria-label="打开导航"
          aria-controls="workspace-menu" aria-expanded={menuOpen} onClick={openMenu}><Icon name="menu" /></button>
        <strong className="workspace-label">{identity.staff ? '销售工作台' : '客户订货'}</strong>
        <div className="session-controls"><span className="session-icon"><Icon name="user" /></span>
          <span className="session-name" title={identity.username}>{identity.username}</span>
          <button className="button secondary" onClick={signOut}>退出登录</button></div>
      </header>
      <main className="content">
        {notice && <p className="inline-alert error" role="alert">{notice}</p>}
        <div className="page-header"><h1 ref={heading} id="page-title" tabIndex={-1}>{title}</h1>
          {identity.can_open_order && page !== 'new' && !orderId && <button className="button primary" onClick={() => go('new')}><Icon name="plus" />{labels.new ?? '开销售单'}</button>}
        </div>
        {orderId && !returned && !repeated && <OrderDetail key={orderId} id={orderId} identity={identity}
          onEditReturned={identity.can_open_order ? setReturned : undefined}
          onRepeat={identity.can_open_order ? setRepeated : undefined} onBack={() => {
          go(backPage)
          setReportRefresh(value => value + 1)
        }} />}
        {returned && <OrderEditor key={returned.order.return_revision} returned={returned} customerId={identity.customer_id}
          canManual={identity.can_use_manual_terms} canSubmitContract={identity.can_submit_contract} username={identity.username}
          onCancel={() => setReturned(null)} onSaved={() => setReturned(null)} />}
        {repeated && <OrderEditor repeated={repeated} customerId={identity.customer_id} canDraft={canDraft}
          canManual={identity.can_use_manual_terms} canSubmitContract={identity.can_submit_contract} username={identity.username}
          onCancel={() => setRepeated(null)} onSaved={saved => {
            setRepeated(null); setPage('orders'); setBackPage('orders'); setOrderId(saved.order.id)
          }} />}
        {page === 'new' && !orderId && <OrderEditor customerId={identity.customer_id} canDraft={canDraft}
          canManual={identity.can_use_manual_terms} canSubmitContract={identity.can_submit_contract} username={identity.username}
          onSaved={saved => { setPage('orders'); open(saved.order.id) }} />}
        {page === 'drafts' && !draft && <DraftList onEdit={setDraft} />}
        {draft && <OrderEditor key={draft.id} draftEntry={draft} canDraft canManual={identity.can_use_manual_terms}
          canSubmitContract={identity.can_submit_contract} username={identity.username}
          onCancel={() => setDraft(null)} onSaved={saved => {
            setDraft(null); setPage('orders'); setBackPage('orders'); setOrderId(saved.order.id)
          }} />}
        {page === 'orders' && <div hidden={Boolean(orderId)}><OrderList onOpen={open} refreshKey={reportRefresh} identity={identity} /></div>}
        {page === 'rules' && identity.can_manage_rules && <RuleManagement
          useResource={useResource} api={api} sessionFetch={sessionFetch} />}
        {page === 'freight' && identity.can_manage_rules && <FreightManagement
          useResource={useResource} api={api} />}
        {page === 'settings' && identity.can_manage_settings && <ZhibangSettings
          useResource={useResource} api={api} />}
        {(page === 'rebates' || page === 'gifts') && <div hidden={Boolean(orderId)}>
          <ReportPage key={page} page={page} onOpen={open} refreshKey={reportRefresh} canExportMonthEnd={identity.can_view_rebates} />
        </div>}
      </main>
    </div>
  </div>
}

createRoot(document.getElementById('root')).render(<App />)
