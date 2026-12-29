import { Fragment, useCallback, useEffect, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import './style.css'
import { ManualShipping } from './manual-shipping.jsx'
import './ui.css'
import './session-boundary.css'
import { APP_VERSION } from './version.js'
import './theme.css'
import { Chip, DateRange, Field, Icon, InfoTip, SearchField, Tooltip } from './ui.jsx'
import { captureGiftLineContexts, clearProductOutboundFields, collectLineErrors, contractDetailFields,
  canOpenReturnedEditor, contractDetailOf, contractFieldStatusClass, editSalesLine, extractCustomerOutboundConflicts,
  giftContextKey, giftLineCounts, giftOriginLabel, hasGiftAssignmentConflict,
  hasPreservedOutboundInfo,
  giftDetailFieldError, invalidateGiftDetailsForItems, isCustomerOutboundConflictError,
  isGiftDetailValid, isReturnedPrivilegeBlocked, itemOutboundError, normalizeGiftDetails, parseFreightInput,
  pruneGiftDetailsForQuote, reconcilePrunedGiftDetails, RETURNED_PRIVILEGE_BLOCKED_MESSAGE,
  salesUnitName, upsertGiftDetail,
  lineContractTotals, linePriceState, priceSourceClass, priceSourceHint,
  quoteErrorText, rememberedGiftCount, submitBlockReason,
  manualPriceForGiftSwitch, manualPriceKey, manualPriceTarget, productManualPriceKey } from './order-lines.js'
import { AddLineDialog } from './order-line-dialog.jsx'
import { Brand, SidebarToggle, WorkspaceHelpLink, WorkspaceNav } from './sidebar-nav.jsx'
import { initialSidebarCollapsed, persistSidebarCollapsed, workspaceClass } from './sidebar-state.js'
import { ManualTermsSummary } from './manual-summary.jsx'
import { OrderSnapshotLines } from './order-snapshot-lines.jsx'
import { ContractPreviewTable } from './contract-preview-table.jsx'
import { snapshotMoney, shouldToggleOrderRow, rebateSnapshotLabel } from './orders-inline.js'
import { OrderEntryHelp } from './order-entry-help.jsx'
import { automaticDateAfterSync, isValidOrderDate, orderDateSubmitState } from './order-date.js'
import { parseOrderDiscount } from './order-discount.js'
import { OrderLinesTable } from './order-lines-table.jsx'
import { buildSalesLineCandidate, businessTypeOptionsState, DEFAULT_GIFT_BUSINESS_TYPE,
  DEFAULT_NORMAL_BUSINESS_TYPE, effectiveBusinessType, fallbackBusinessTypeOptions, orderItemsInput,
  resolveBusinessTypeConfig, restoredSalesItems, salesItemInput, snapshotLineBusinessType } from './line-business-types.js'
import { logisticsChoices, logisticsCompaniesState, logisticsCompanyInput, logisticsNotice,
  logisticsSelection } from './logistics-company.js'
import { ReportTable } from './report-table.jsx'
import { CatalogSelect } from './catalog-select.jsx'
import { Fulfillment } from './fulfillment.jsx'
import { ZhibangSettings } from './zhibang-settings.jsx'
import { PriceSchemes } from './price-schemes.jsx'
import { PersonnelPage } from './personnel.jsx'
import { Tabs } from './rebate-gift-rules.jsx'
import { CustomerPoliciesPage } from './customer-policies.jsx'
import { HelpManual } from './help-manual.jsx'
import { DraftBox, canUseDrafts, draftCountText, draftEditorKey, useOwnerDrafts } from './draft-box.jsx'
import { defaultPage, pageDeclaresTabs, pageLabel, pageTabs, pageTitle, resolvePage, resolveTab,
  visibleNavigationItems } from './navigation.js'
import { createSessionController, createSessionFetch, staleSessionError, reportAccess } from './session-refresh.js'
import { createPolicyImportApi, isPolicyBatchQuery } from './policy-import-batch.js'
import { composeAbortSignals } from './abort-signals.js'
import { attachDialogBackdropFallback } from './dialog-backdrop.js'
import { isPolicySchemaConflict, isPolicyWriteRequest, policySchemaConflictMessage, withPolicySchemaHeader } from './policy-schema.js'
import { ShippingAddressPicker, ShippingStatusPanel, ShippingStatusText } from './shipping-address.jsx'
import {
  historicalShippingAddress, matchShippingSelection, normalizeShippingAddresses, shippingDeadline,
  canReadManualShipping, normalizeShippingSelection, resolveInitialShippingSelection,
  shippingAddressChanged, shippingAddressLoadError, shippingAddressServiceUnavailable,
  shippingAddressServiceUnavailableText, shippingAddressesPath, shippingCustomerKey,
  shippingReconcileErrorText, shippingReconcileInput, shippingReconcilePath, shippingReconcileResultText,
  shippingSelectionBody, shippingSelectionForRow, shippingSelectionState, shippingStatusMeta,
  shippingSubmissionErrorText, shippingWriteUnavailable, shippingWriteUnavailableText,
} from './shipping-selection.js'

const status = { pending: '待审核', approved: '已审核', returned: '已退回', cancelled: '已取消' }
const contractLabels = { pending: '待关联', uncertain: '写入结果待确认', linked: '已关联' }
const deliveryMethods = { delivery: '送货', pickup: '自提' }
const freightModes = ['公司承担公司自付', '公司承担客户代付', '客户承担公司代付', '客户承担客户自付']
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
// 明细行的稳定标识：同一商品允许「销售行 + 手工搭赠行」并存，所以行 key、展开区定位
// 和移除回调都不能依赖 product_id 唯一，每条销售行自带一个 row_key（草稿恢复时补发）。
const newRowKey = () => 'line-' + newId()
const shortNumber = value => value.length > 25 ? value.slice(0, 12) + '…' + value.slice(-8) : value
const moneyCents = value => {
  const match = /^(\d{1,9})(?:\.(\d{1,2}))?$/.exec(value.trim())
  return match ? Number(match[1]) * 100 + Number((match[2] ?? '').padEnd(2, '0')) : 0
}
const blankTerms = { reason: '', prices: {}, gifts: [] }
const editTerms = (terms, items = []) => {
  if (!terms) return blankTerms
  const prices = {}
  const entries = terms.prices ?? []
  // 先登记按行调价，再映射旧的商品级调价：旧记录只落到还没有行价的同商品行，
  // 不能把一个商品级价格盖到该商品的所有行上。
  for (const price of entries) {
    if (price.row_key) prices[manualPriceKey(price)] = (price.price_cents / 100).toFixed(2)
  }
  for (const price of entries) {
    if (price.row_key) continue
    const key = manualPriceKey(price)
    if (key in prices) continue
    const target = items.find(item => Number(item.product_id) === Number(price.product_id)
      && !(manualPriceKey(item) in prices))
    prices[target ? manualPriceKey(target) : key] = (price.price_cents / 100).toFixed(2)
  }
  return {
    reason: terms.reason,
    prices,
    // 旧 manual_terms.gifts 已在 restoredSalesItems 里单向展开成 items 赠品行。
    // 这里不再保留 gifts，下一次暂存/提交就只剩 items 一种表示。
    gifts: [],
  }
}

let sessionController = null
export async function sessionFetch(path, options = {}, consume = response => response) {
  const requestOptions = withPolicySchemaHeader(path, options)
  if (sessionController) return createSessionFetch(sessionController, (url, init) => fetch('/api' + url, init))(path, requestOptions, consume)
  const { access, resource, capability, ...init } = requestOptions
  return consume(await fetch('/api' + path, init))
}

// 手册客户端使用完整同源路径，仍经过会话 epoch/401 边界而非独立裸 fetch。
function manualRequest(path, options) {
  return sessionFetch(path.slice('/api'.length), options, async response => {
    if (!response.ok) return response
    // consume 保持旧浏览器组合信号连接，直到 JSON 体读完；不留下退出后仍在读的旧正文。
    const body = await response.json()
    return { ok: true, status: response.status, json: async () => body }
  })
}


export async function api(path, data, method = data === undefined ? 'GET' : 'POST', options = {}) {
  const epoch = sessionController?.getSnapshot().epoch
  return sessionFetch(path, {
    method,
    ...options,
    ...(data === undefined ? {} : {
      headers: { 'Content-Type': 'application/json', ...(options.headers ?? {}) },
      body: JSON.stringify(data),
    }),
  }, async res => {
    if (!res.ok) {
      const problem = await res.json().catch(() => null)
      if (sessionController && !sessionController.isCurrent(epoch)) throw staleSessionError()
      const error = new Error(problem?.error ?? problem?.message ?? ('请求失败 (' + res.status + ')'))
      error.body = problem
      if (typeof problem?.code === 'string') error.code = problem.code
      // 行级错误是可选契约：后端未带 line_errors 时保持旧行为，只显示顶层 error。
      if (Array.isArray(problem?.line_errors)) error.lineErrors = problem.line_errors
      // 新聚合接口用局部错误响应定位字段；其它接口没有 status/path 时保持旧行为。
      error.status = res.status
      if (typeof problem?.path === 'string') error.path = problem.path
      if (isPolicyWriteRequest(path, method) && isPolicySchemaConflict(error)) {
        error.policySchemaConflict = true
        error.message = policySchemaConflictMessage(error)
      }
      throw error
    }
    const result = res.status === 204 ? null : await res.json()
    if (sessionController && !sessionController.isCurrent(epoch)) throw staleSessionError()
    return result
  })
}

async function downloadExcel(path, fallback, options = {}) {
  const epoch = sessionController?.getSnapshot().epoch
  const { response, blob } = await sessionFetch(path, options, async response => {
    if (!response.ok) {
      const message = await response.json().catch(() => null)
      throw new Error(message?.error ?? 'Excel 导出失败')
    }
    return { response, blob: await response.blob() }
  })
  if (sessionController && !sessionController.isCurrent(epoch)) throw staleSessionError()
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = response.headers.get('content-disposition')?.match(/filename="([^"]+)"/)?.[1] ?? fallback
  document.body.append(link)
  link.click()
  link.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function Empty({ text }) {
  return <div className="empty" role="status"><span className="empty-icon"><Icon name="boxes" /></span><p>{text}</p></div>
}

function Badge({ state }) {
  return <span className={'badge ' + state}>{status[state] ?? state}</span>
}

// 只有需要显式超时的资源才传 timeoutMs；其它 GET 保持原来的等待行为，
// 避免 30 秒中止误伤订单、报表等正常但较慢的请求。
export function resourceErrorMessage(error, timeoutMs = 0) {
  if (error?.name === 'AbortError') {
    return timeoutMs > 0 ? `加载超时（${Math.round(timeoutMs / 1000)} 秒），请重试` : '请求已取消'
  }
  return error?.message ?? '加载失败，请重试'
}

function useResource(path, refreshKey = 0, timeoutMs = 0, options = {}) {
  const [value, setValue] = useState(null)
  const [error, setError] = useState('')
  const [version, setVersion] = useState(0)
  const [resolvedKey, setResolvedKey] = useState('')
  const { access = 'local', resource, capability, signal: callerSignal } = options
  const requestKey = path + '/' + version + '/' + refreshKey
  useEffect(() => {
    let valid = true
    setError('')
    setValue(null)
    if (!path) return
    const controller = new AbortController()
    const { signal, dispose } = composeAbortSignals(callerSignal ? [controller.signal, callerSignal] : [controller.signal])
    const timeout = timeoutMs > 0 ? setTimeout(() => controller.abort(), timeoutMs) : null
    const timer = setTimeout(() => {
      api(path, undefined, 'GET', { signal, access, resource, capability })
        .then(data => { if (valid) { setValue(data); setResolvedKey(requestKey) } })
        .catch(e => { if (valid) setError(resourceErrorMessage(e, timeoutMs)) })
        .finally(dispose)
    }, 140)
    return () => { clearTimeout(timer); clearTimeout(timeout); valid = false; controller.abort(); dispose() }
  }, [path, requestKey, timeoutMs, access, resource, capability, callerSignal])
  return { value: resolvedKey === requestKey ? value : null, error, refresh: () => setVersion(v => v + 1) }
}

function emptyShippingState(historical = null) {
  return {
    customerId: '', phase: 'idle', addresses: [], selection: null, invalidSelection: false,
    explicitBlank: false, conflict: false, notice: '', tone: '', error: '', errorKind: '',
    loaded: false, historical, writeEnabled: null,
  }
}

export function OrderEditor({ onSaved, returned, repeated, onCancel, customerId, draftEntry, canDraft, canManual,
  canSubmitContract = false, canReadStaffOptions = false, username = '',
  normalBusinessType = DEFAULT_NORMAL_BUSINESS_TYPE, giftBusinessType = DEFAULT_GIFT_BUSINESS_TYPE,
  onDraftChanged, onDirtyChange }) {
  const businessTypeConfig = resolveBusinessTypeConfig({ normalBusinessType, giftBusinessType })
  const fallbackTypes = fallbackBusinessTypeOptions(businessTypeConfig)
  const rebateTypes = useResource(customerId ? null : '/rebate-types').value ?? []
  const copyFrom = returned ?? repeated
  const draft = draftEntry?.draft
  const initialShippingSaved = { selection: null, invalid: false, explicitBlank: true }
  const initialShippingHistorical = historicalShippingAddress(copyFrom?.snapshot, draft)
  const [oldDraftAddress, setOldDraftAddress] = useState(() => Boolean(draft &&
    (draft.shipping_selection || draft.shipping_address || initialShippingHistorical)))
  const draftAddressWarning = '旧草稿含收货信息。重新保存会清除这些信息，提交也不会带入。请先记录并交由经办人在智邦手工核对和设置。'
  const initialShippingMode = draft || returned ? 'restore' : repeated ? 'repeated' : 'new'
  const [customer, setCustomer] = useState(() => {
    if (draft?.customer_id) return { id: String(draft.customer_id), label: draft.customer_name }
    if (copyFrom) return { id: String(copyFrom.order.customer_id), label: copyFrom.snapshot.customer_name }
    return null
  })
  const [deliveryMethod, setDeliveryMethod] = useState(draft?.delivery_method ?? copyFrom?.snapshot.delivery_method ?? 'delivery')
  const [freightMode, setFreightMode] = useState(draft?.freight_mode ?? copyFrom?.snapshot.freight_mode ?? '')
  // 整单物流公司（仅送货）：草稿/复制/退回重提都恢复已存值；旧数据没有该字段时为空。
  const [logisticsCompany, setLogisticsCompany] = useState(
    canReadStaffOptions ? (draft?.logistics_company ?? copyFrom?.snapshot.logistics_company ?? '') : '')
  // 草稿恢复/复制/退回重提共用同一映射：每行 business_type 与手填运费原样恢复，
  // 旧数据没有业务类型时正常行按「正常」。row_key 缺失时补发，保证行身份稳定。
  const [items, setItems] = useState(() => restoredSalesItems(
    draft?.items ?? copyFrom?.snapshot.lines ?? [],
    draft?.manual_terms ?? copyFrom?.snapshot.manual_terms,
    { customerMode: !canReadStaffOptions, ...businessTypeConfig })
    .map(item => ({ ...item, row_key: item.row_key ?? newRowKey() })))
  const restoredKey = items.map(item => item.product_id).join(',')
  // 草稿恢复/复制开单时快照行不含销售单位字典，按商品重新拉取详情补全，
  // 单条失败保留原条目，不阻断整体恢复。
  useEffect(() => {
    if (!customerId && !customer?.id) return
    let cancelled = false
    const customerIdValue = customerId || customer.id
    items.forEach((item, index) => {
      if (item.product.units?.length) return
      const query = new URLSearchParams({ customer_id: String(customerIdValue), product_id: String(item.product_id) })
      api('/products?' + query).then(([product]) => {
        if (cancelled || !product) return
        setItems(previous => previous.map((current, position) => position === index && !current.product.units?.length
          ? { ...current, product } : current))
      }).catch(() => { /* 保留原条目 */ })
    })
    return () => { cancelled = true }
    // eslint 不启用；items 初次恢复后 product.units 缺失时才请求，setItems 内部再判一次避免覆盖用户后续编辑。
  }, [customerId, customer?.id, restoredKey])
  const [remark, setRemark] = useState(draft?.remark ?? copyFrom?.order.remark ?? '')
  // 首次聚焦后保持展开，避免失焦收缩让下方按钮在点击过程中移位。
  const [remarkExpanded, setRemarkExpanded] = useState(false)
  const priorHeader = draft?.header ?? copyFrom?.snapshot.header ?? {}
  const [dateMode, setDateMode] = useState(() => draft?.header?.date_mode === 'manual' ? 'manual' : 'automatic')
  const [header, setHeader] = useState(() => ({
    date: draft?.header?.date_mode === 'manual' && isValidOrderDate(priorHeader.date) ? priorHeader.date : todayDate(), department: priorHeader.department ?? '',
    salesperson: priorHeader.salesperson ?? username,
    discount_mode: priorHeader.discount_mode ?? 'amount',
    discount_value: priorHeader.discount_value == null ? '' : (Number(priorHeader.discount_value) / 100).toFixed(2),
    invoice_plan: priorHeader.invoice_plan ?? 'immediate',
    invoice_type: priorHeader.invoice_type ?? '',
    invoice_tax_rate: priorHeader.invoice_tax_rate ?? null,
  }))
  const [customInvoiceType, setCustomInvoiceType] = useState(() =>
    !!priorHeader.invoice_type && !invoiceTypes.includes(priorHeader.invoice_type))
  // 开单编号由后端按日生成（如 SO-20261203-0001），前端不再预生成或编辑；已有编号只读展示。
  const carriedNumber = returned?.order.number ?? draft?.order_number ?? ''
  const copiedNumber = repeated?.order.number ?? ''
  const previousTerms = canReadStaffOptions ? (draft?.manual_terms ?? copyFrom?.snapshot.manual_terms) : null
  const [manual, setManual] = useState(() => editTerms(previousTerms, items))
  const [giftDetails, setGiftDetails] = useState(() => canReadStaffOptions ? normalizeGiftDetails(previousTerms?.gift_details) : [])
  const [pendingClearProductId, setPendingClearProductId] = useState(null)
  const lastTrustedQuoteLinesRef = useRef(null)
  const giftContextsRef = useRef(new Map())
  const [quote, setQuote] = useState(null)
  const [quoteResultKey, setQuoteResultKey] = useState('')
  const [quoteStatus, setQuoteStatus] = useState('idle')
  // 最近一次成功试算里的自动搭赠行数，以及产生它的输入上下文（客户 + 商品/数量/单位）。
  // 整单失败时搭赠区据此判断要不要给占位；上下文一变记忆就失效为「未知」，
  // 不会把上一个客户或数量下的赠品状态带过来（#16 复审二）。
  const [lastGiftCount, setLastGiftCount] = useState(null)
  const [lastGiftContext, setLastGiftContext] = useState(null)
  const [quoteRetry, setQuoteRetry] = useState(0)
  const [helpOpen, setHelpOpen] = useState(false)
  // 最近一次试算/提交失败带回来的行级错误；能落到行的提示就地显示，不进顶部。
  const [lineErrors, setLineErrors] = useState([])
  // 添加入口改成弹窗；展开态按行记在本地，试算重算后不塌陷（Issue #14）。
  const [pickerOpen, setPickerOpen] = useState(false)
  const [expandedLines, setExpandedLines] = useState({})
  const [draftRef, setDraftRef] = useState(() => draftEntry
    ? { id: draftEntry.id, revision: draftEntry.revision }
    : { id: newId(), revision: null })
  const [draftSaved, setDraftSaved] = useState('')
  const [requestId, setRequestId] = useState(() => newId())
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  const submitAttemptRef = useRef(false)
  const [error, setError] = useState('')
  const [submitNotice, setSubmitNotice] = useState('')
  const [shippingSubmitBlock, setShippingSubmitBlock] = useState('')
  // 明细行业务类型选项：页面加载拉一次；失败/为空回退「正常 / 赠送」，不挡开单。
  // 重试带 refresh=1 让后端跳过 60 秒缓存，重新向智邦取一次。
  const [businessTypes, setBusinessTypes] = useState(() => ({
    options: fallbackTypes, loading: true, degraded: false, stale: false, error: '',
  }))
  const [businessTypeRefresh, setBusinessTypeRefresh] = useState(0)
  useEffect(() => {
    let active = true
    if (!canReadStaffOptions) { setBusinessTypes({ options: [], loading: false }); return }
    const controller = new AbortController()
    setBusinessTypes(previous => ({ ...previous, loading: true, error: '' }))
    api('/business-type-options' + (businessTypeRefresh > 0 ? '?refresh=1' : ''), undefined, 'GET', { access: 'optional', signal: controller.signal })
      .then(data => {
        if (active) setBusinessTypes({ ...businessTypeOptionsState(data, businessTypeConfig), loading: false })
      })
      .catch(err => {
        if (active) setBusinessTypes({ ...businessTypeOptionsState(null, { error: err.message, ...businessTypeConfig }), loading: false })
      })
    return () => { active = false; controller.abort() }
  }, [businessTypeRefresh, canReadStaffOptions, businessTypeConfig.normalType, businessTypeConfig.giftType])
  // 物流公司下拉：页面加载拉一次智邦档案；失败/为空只提示可先不选，不挡开单。
  // 重试带 refresh=1 让后端跳过 300 秒缓存，重新向智邦取一次。
  const [logistics, setLogistics] = useState(() => ({
    options: [], loading: true, degraded: false, stale: false, error: '',
  }))
  const [logisticsRefresh, setLogisticsRefresh] = useState(0)
  useEffect(() => {
    let active = true
    if (!canReadStaffOptions) { setLogistics({ options: [], loading: false }); return }
    const controller = new AbortController()
    setLogistics(previous => ({ ...previous, loading: true, error: '' }))
    api('/logistics-companies' + (logisticsRefresh > 0 ? '?refresh=1' : ''), undefined, 'GET', { access: 'optional', signal: controller.signal })
      .then(data => {
        if (active) setLogistics({ ...logisticsCompaniesState(data), loading: false })
      })
      .catch(err => {
        if (active) setLogistics({ ...logisticsCompaniesState(null, { error: err.message }), loading: false })
      })
    return () => { active = false; controller.abort() }
  }, [logisticsRefresh, canReadStaffOptions])
  // 自动模式使用北京时间当日，跨日或页面重新聚焦时更新并触发试算。
  useEffect(() => {
    const syncDate = () => {
      const today = todayDate()
      setHeader(previous => {
        const date = automaticDateAfterSync({ date: previous.date, mode: dateMode, busy: busyRef.current, today })
        return previous.date === date ? previous : { ...previous, date }
      })
    }
    syncDate()
    const timer = window.setInterval(syncDate, 30000)
    window.addEventListener('focus', syncDate)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener('focus', syncDate)
    }
  }, [dateMode])
  const invoiceCatalog = useResource('/invoice-options')
  const invoiceOptions = invoiceCatalog.value?.options
  const selectedInvoice = findInvoiceOption(invoiceOptions, header.invoice_type, header.invoice_tax_rate)
  const invoiceReady = !!invoiceCatalog.value && (invoiceOptions
    ? !!selectedInvoice : !!header.invoice_type.trim() && header.invoice_tax_rate != null)
  const selectedId = customerId || customer?.id
  const profile = useResource(selectedId ? '/customers?customer_id=' + selectedId : null)
  const record = profile.value?.[0]
  const currentCustomer = customerId ? record : customer && { ...customer, salesperson: record ? (record.salesperson ?? '') : '' }
  const loadingProfile = !!selectedId && !profile.value && !profile.error
  const customerSalesperson = currentCustomer?.salesperson ?? ''
  useEffect(() => {
    setHeader(previous => previous.salesperson === customerSalesperson ? previous : { ...previous, salesperson: customerSalesperson })
  }, [selectedId, customerSalesperson])
  const delivery = deliveryMethod === 'delivery'
  const [shipping, setShipping] = useState(() => ({
    ...emptyShippingState(initialShippingHistorical),
    selection: initialShippingSaved.selection,
    invalidSelection: initialShippingSaved.invalid,
    explicitBlank: initialShippingSaved.explicitBlank,
  }))
  const shippingRef = useRef(shipping)
  shippingRef.current = shipping
  const shippingSequence = useRef(0)
  const shippingAbort = useRef(null)
  const shippingContext = useRef({
    mode: initialShippingMode,
    saved: initialShippingSaved.selection,
    invalidSaved: initialShippingSaved.invalid,
    explicitBlank: initialShippingSaved.explicitBlank,
    historical: initialShippingHistorical,
  })
  const [shippingReload, setShippingReload] = useState(0)

  function commitShipping(next) {
    shippingRef.current = next
    setShipping(next)
  }

  function resetShippingState() {
    shippingSequence.current += 1
    shippingAbort.current?.abort()
    shippingContext.current = { mode: 'new', saved: null, invalidSaved: false, explicitBlank: false, historical: null }
    setShippingSubmitBlock('')
    commitShipping(emptyShippingState(null))
  }

  function finishShippingError({ ticket, customerKey, mode, saved, invalidSaved, historical, info, preserve, conflict }) {
    if (ticket !== shippingSequence.current) return
    const latest = shippingRef.current
    const clickedBlank = latest.explicitBlank
    const keepSelection = preserve || mode === 'refresh' || mode === 'conflict'
    let selection = null
    let invalidSelection = false
    let keepConflict = false
    if (clickedBlank) {
      selection = null
    } else if (keepSelection) {
      selection = latest.selection
      invalidSelection = latest.invalidSelection
      keepConflict = latest.conflict || mode === 'conflict' || conflict
    } else if (mode === 'restore') {
      selection = normalizeShippingSelection(saved)
      invalidSelection = Boolean(invalidSaved && !selection)
    }
    commitShipping({
      ...emptyShippingState(historical),
      customerId: customerKey,
      phase: 'error',
      selection,
      invalidSelection,
      explicitBlank: clickedBlank,
      conflict: keepConflict,
      error: info.message,
      errorKind: info.kind,
      loaded: false,
    })
  }

  function startShippingRequest({
    customerKey, mode, saved, invalidSaved, historical,
    preserve = false, conflict = false, preselected, savedBlank = false,
  }) {
    const ticket = ++shippingSequence.current
    shippingAbort.current?.abort()
    const previous = shippingRef.current
    if (!customerKey) {
      commitShipping(emptyShippingState(historical ?? previous.historical))
      return Promise.resolve()
    }
    const keepSelection = preserve || mode === 'refresh' || mode === 'conflict'
    const keepBlank = previous.customerId === customerKey
      ? previous.explicitBlank
      : Boolean(mode === 'restore' && savedBlank)
    const selected = keepBlank ? null
      : preselected !== undefined ? preselected
        : keepSelection ? previous.selection
          : mode === 'restore' ? normalizeShippingSelection(saved) : null
    const invalidSelection = keepBlank ? false
      : keepSelection ? previous.invalidSelection
        : Boolean(mode === 'restore' && invalidSaved && !selected)
    const keepConflict = keepBlank ? false
      : conflict || (keepSelection && previous.conflict) || mode === 'conflict'
    const keepHistorical = historical ?? previous.historical
    commitShipping({
      ...emptyShippingState(keepHistorical),
      customerId: customerKey,
      phase: 'loading',
      selection: selected,
      invalidSelection,
      explicitBlank: keepBlank,
      conflict: keepConflict,
      writeEnabled: previous.customerId === customerKey ? previous.writeEnabled : null,
      notice: keepConflict ? '收货地址已变化，请重新选择或明确选择留空下单' : '',
      tone: keepConflict ? 'error' : '',
    })
    const controller = new AbortController()
    shippingAbort.current = controller
    return api(shippingAddressesPath(customerKey), undefined, 'GET', {
      signal: controller.signal, cache: 'no-store',
    }).then(raw => {
      if (ticket !== shippingSequence.current || controller.signal.aborted) return
      const normalized = normalizeShippingAddresses(raw, customerKey)
      if (!normalized.ok) {
        finishShippingError({
          ticket, customerKey, mode, saved, invalidSaved, historical: keepHistorical,
          info: shippingAddressLoadError({ code: normalized.code }), preserve, conflict: keepConflict,
        })
        return
      }
      const latest = shippingRef.current
      const selectable = !customerId && (normalized.writeEnabled || raw.shipping_after_add === true) && raw.shipping_selection_enabled === true
      const clickedBlank = !selectable || latest.explicitBlank
      let resolved
      if (clickedBlank) {
        resolved = { selection: null, invalid: false, conflict: false, notice: '', tone: '' }
      } else if (mode === 'conflict' || latest.conflict) {
        resolved = resolveInitialShippingSelection({
          mode: 'conflict',
          addresses: normalized.addresses,
          saved: latest.selection ?? normalizeShippingSelection(saved),
          invalidSelection: latest.invalidSelection,
        })
      } else if (mode === 'refresh' || preserve) {
        const current = latest.selection
        const matched = matchShippingSelection(normalized.addresses, current)
        if (current) {
          resolved = matched
            ? { selection: shippingSelectionForRow(matched), invalid: false, conflict: false, notice: '', tone: '' }
            : {
              selection: current, invalid: false, conflict: false,
              notice: '所选收货地址已变更或不可用，请重新选择或明确留空下单', tone: 'error',
            }
        } else if (latest.invalidSelection) {
          resolved = {
            selection: null, invalid: true, conflict: false,
            notice: '原收货地址选择信息不完整，请重新选择或明确留空下单', tone: 'error',
          }
        } else {
          resolved = {
            selection: null, invalid: false, conflict: false,
            notice: latest.notice, tone: latest.tone,
          }
        }
      } else {
        resolved = resolveInitialShippingSelection({
          mode, addresses: normalized.addresses, saved, invalidSelection: invalidSaved,
          allowAutoSelect: false,
        })
      }
      commitShipping({
        ...emptyShippingState(keepHistorical),
        customerId: customerKey,
        phase: 'ready',
        addresses: normalized.addresses,
        selection: resolved.selection,
        invalidSelection: Boolean(resolved.invalid),
        explicitBlank: clickedBlank,
        conflict: Boolean(resolved.conflict),
        notice: resolved.notice ?? '',
        tone: resolved.tone ?? '',
        loaded: true,
        writeEnabled: selectable,
      })
      shippingContext.current = {
        mode: 'refresh', saved: null, invalidSaved: false,
        explicitBlank: clickedBlank, historical: keepHistorical,
      }
    }).catch(error => {
      if (ticket !== shippingSequence.current || controller.signal.aborted || error?.name === 'AbortError') return
      finishShippingError({
        ticket, customerKey, mode, saved, invalidSaved, historical: keepHistorical,
        info: shippingAddressLoadError(error), preserve, conflict: keepConflict,
      })
    })
  }

  function reloadShipping() {
    if (!delivery) return
    const customerKey = shippingCustomerKey(selectedId)
    if (!customerKey) return
    const latest = shippingRef.current
    const ctx = shippingContext.current
    if (latest.conflict) {
      startShippingRequest({
        customerKey, mode: 'conflict', saved: ctx.saved, invalidSaved: false,
        historical: latest.historical, preserve: true, preselected: latest.selection, conflict: true,
      })
    } else if (latest.phase === 'error') {
      startShippingRequest({
        customerKey, mode: ctx.mode, saved: ctx.saved, invalidSaved: ctx.invalidSaved,
        historical: latest.historical, preserve: ctx.mode === 'refresh', savedBlank: ctx.explicitBlank,
      })
    } else {
      startShippingRequest({
        customerKey, mode: 'refresh', saved: null, invalidSaved: false,
        historical: latest.historical, preserve: true,
      })
    }
  }

  function retryShipping() {
    setShippingSubmitBlock('')
    reloadShipping()
  }

  function reloadShippingAfterConflict() {
    if (!delivery) return
    const customerKey = shippingCustomerKey(selectedId)
    if (!customerKey) return
    const latest = shippingRef.current
    const selection = latest.selection ?? normalizeShippingSelection(shippingContext.current.saved)
    shippingContext.current = {
      ...shippingContext.current, mode: 'conflict', saved: selection, invalidSaved: false, explicitBlank: false,
    }
    startShippingRequest({
      customerKey, mode: 'conflict', saved: selection, invalidSaved: false,
      historical: latest.historical, preserve: true, preselected: selection, conflict: true,
    })
  }

  function chooseShippingAddress(row) {
    if (!delivery || !row) return
    const next = shippingSelectionForRow(row)
    setShippingSubmitBlock('')
    shippingContext.current = {
      mode: 'refresh', saved: null, invalidSaved: false, explicitBlank: false,
      historical: shippingRef.current.historical,
    }
    commitShipping({
      ...shippingRef.current,
      selection: next,
      invalidSelection: false,
      explicitBlank: false,
      conflict: false,
      error: '',
      errorKind: '',
      notice: '',
      tone: '',
    })
    change(() => {})
  }

  function clearShippingSelection() {
    if (!delivery) return
    setShippingSubmitBlock('')
    shippingContext.current = {
      mode: 'refresh', saved: null, invalidSaved: false, explicitBlank: true,
      historical: shippingRef.current.historical,
    }
    commitShipping({
      ...shippingRef.current,
      selection: null,
      invalidSelection: false,
      explicitBlank: true,
      conflict: false,
      error: '',
      errorKind: '',
      notice: '',
      tone: '',
    })
    change(() => {})
  }

  useEffect(() => {
    if (!delivery || !selectedId) {
      shippingSequence.current += 1
      shippingAbort.current?.abort()
      const historical = delivery ? shippingContext.current.historical : null
      shippingContext.current = { mode: 'new', saved: null, invalidSaved: false, explicitBlank: false, historical: null }
      commitShipping(emptyShippingState(historical))
      return undefined
    }
    const customerKey = shippingCustomerKey(selectedId)
    if (!customerKey) {
      shippingSequence.current += 1
      shippingAbort.current?.abort()
      commitShipping({
        ...emptyShippingState(shippingContext.current.historical),
        phase: 'error',
        error: '无法确认订货客户编号，可留空下单或重新选择客户。',
        errorKind: 'invalid',
      })
      return undefined
    }
    const ctx = shippingContext.current
    startShippingRequest({
      customerKey, mode: ctx.mode, saved: ctx.saved, invalidSaved: ctx.invalidSaved,
      historical: ctx.historical, savedBlank: ctx.explicitBlank,
    })
    return () => { shippingAbort.current?.abort() }
    // 客户或交付方式变化时重置上下文；手动重载由 shippingReload 触发，迟到响应由 ticket 丢弃。
  }, [selectedId, delivery, shippingReload])

  useEffect(() => () => {
    shippingSequence.current += 1
    shippingAbort.current?.abort()
  }, [])

  const shippingReadOnly = Boolean(customerId) || shipping.writeEnabled !== true || shipping.customerId !== shippingCustomerKey(selectedId)
  const shippingRow = delivery ? matchShippingSelection(shipping.addresses, shipping.selection) : null
  const shippingUiState = shippingSelectionState({
    delivery,
    addresses: shipping.addresses,
    selection: shipping.selection,
    loading: shipping.phase === 'loading',
    loaded: shipping.loaded,
    error: shipping.error,
    notice: shipping.notice,
    tone: shipping.tone,
    explicitBlank: shipping.explicitBlank,
    conflict: shipping.conflict,
    invalidSelection: shipping.invalidSelection,
    writeDisabled: shipping.writeEnabled === false,
  })
  const shippingBlockReason = shippingReadOnly ? '' : shippingSubmitBlock || shippingUiState.blockReason
  const shippingDisplayState = shippingSubmitBlock
    ? { ...shippingUiState, notice: shippingSubmitBlock, tone: 'error' }
    : shippingUiState
  const shippingBody = shippingSelectionBody(delivery && !shippingReadOnly, shipping.selection, shippingRow)
  // 列表可用时送货必选物流公司；列表降级/加载中不阻断，值不在档案内则要求重选。
  const logisticsState = logisticsSelection({
    value: logisticsCompany, options: logistics.options,
    degraded: logistics.degraded, loading: logistics.loading,
  })
  const logisticsNoticeState = logisticsNotice(logistics)
  const logisticsBlockReason = canReadStaffOptions && delivery && (logisticsState.missing || logisticsState.invalid)
    ? logisticsState.hint : ''
  const totalQuantity = items.reduce((sum, item) => sum + (Number(item.quantity) || 0), 0)
  const previousHasManualPrice = (previousTerms?.prices?.length ?? 0) > 0 || (previousTerms?.gifts?.length ?? 0) > 0
  const returnedPrivilegeBlocked = Boolean(returned && isReturnedPrivilegeBlocked(returned, {
    canReadStaffOptions,
    canManual,
    ...businessTypeConfig,
  }))
  const returnedPrivilegeReason = returnedPrivilegeBlocked
    ? RETURNED_PRIVILEGE_BLOCKED_MESSAGE
    : ''
  const manualInput = ({ giftDetailsOverride = null } = {}) => {
    if (!canReadStaffOptions) return undefined
    const rawDetails = normalizeGiftDetails(giftDetailsOverride ?? giftDetails)
    const normalizedDetails = rawDetails.filter(isGiftDetailValid)
    if (previousTerms && !canManual) {
      // 旧 gifts 已迁移到 items；没有调价时不再返回空 gifts 的无效手工条款。
      const priorPrices = Array.isArray(previousTerms.prices) ? previousTerms.prices : []
      if (!priorPrices.length && !normalizedDetails.length) return undefined
      const { gift_details: _droppedGiftDetails, ...restTerms } = previousTerms
      return {
        ...restTerms,
        prices: priorPrices,
        gifts: [],
        reason: previousTerms.reason ?? '',
        ...(normalizedDetails.length ? { gift_details: normalizedDetails } : {}),
      }
    }
    if (!canManual) return normalizedDetails.length ? { prices: [], gifts: [], gift_details: normalizedDetails, reason: '' } : undefined
    const prices = Object.entries(manual.prices)
      .filter(([, value]) => String(value ?? '').trim() !== '')
      .map(([key, value]) => {
        const target = manualPriceTarget(key, items)
        return target ? { ...target, price_cents: moneyCents(String(value)) } : null
      })
      .filter(Boolean)
    if (!prices.length && !normalizedDetails.length) return undefined
    return {
      prices,
      gifts: [],
      reason: manual.reason ?? '',
      ...(normalizedDetails.length ? { gift_details: normalizedDetails } : {}),
    }
  }
  // items[] 只在用户真的手填了每单位运费时才带 freight_unit_cents，留空按规则计算。
  // business_type 始终带上：正常行缺省「正常」，与试算/提交共用同一份入参。
  // 必须定义在 input() 之前：input() 在渲染期就会被调用，晚于它的 const 会触发 TDZ。
  const discount = parseOrderDiscount(header.discount_value, header.discount_mode)
  const headerInput = () => ({
    ...header,
    recipient: shippingBody.recipient,
    recipient_phone: shippingBody.recipient_phone,
    discount_value: discount.value,
    invoice_type: header.invoice_type.trim() || null,
  })
  const input = ({ forQuote = false, giftDetailsOverride = null } = {}) => ({
    request_id: requestId, customer_id: Number(currentCustomer.id),
    header: headerInput(), address: shippingBody.address,
    shipping_selection: shippingBody.shipping_selection ?? null,
    delivery_method: deliveryMethod || undefined,
    freight_mode: freightMode || undefined,
    logistics_company: canReadStaffOptions ? logisticsCompanyInput(delivery, logisticsCompany) : undefined,
    items: orderItemsInput(items, businessTypeConfig), remark,
    manual_terms: manualInput({ forQuote, giftDetailsOverride }),
  })
  const freightError = items.some(item => parseFreightInput(item.freightText).invalid)
    ? '请先修正明细中的运费' : ''
  const itemOutboundValidationError = items.map(itemOutboundError).find(Boolean) || ''
  const giftDetailValidationErrorText = giftDetails.map(giftDetailFieldError).find(Boolean) || ''
  const outboundError = itemOutboundValidationError || giftDetailValidationErrorText
  const dateError = isValidOrderDate(header.date) ? '' : '请选择有效的开单日期（YYYY-MM-DD）'
  const canQuote = !!currentCustomer && items.length > 0 && !dateError && !discount.error && !freightError && !itemOutboundValidationError && !shippingBlockReason
  const quoteInput = canQuote ? input({ forQuote: true }) : null
  const quoteKey = quoteInput ? JSON.stringify(quoteInput) : ''
  const quoteTriggerKey = quoteInput ? quoteKey : JSON.stringify({
    customer_id: currentCustomer?.id ?? null,
    product_ids: items.map(item => item.product_id),
    invoice_type: header.invoice_type,
  })
  const quoteReady = canQuote && !!quote && quoteStatus === 'ready' && quoteResultKey === quoteKey
  // 逐行降级（Issue #16 方案 B）：试算 200 时以响应里的 line_errors 为准，
  // 请求失败时的行级错误仍走 state；两种来源都落到同一套行级显示。
  const quoteLineErrors = quoteReady && Array.isArray(quote?.line_errors) ? quote.line_errors : []
  const activeLineErrors = quoteReady ? quoteLineErrors : lineErrors
  const { byRow: lineErrorsByRow, unplaced: unplacedLineErrors } = collectLineErrors(activeLineErrors, items)
  const customerConflicts = !canReadStaffOptions ? extractCustomerOutboundConflicts(activeLineErrors, items) : []
  const preservedOutboundNotice = !canReadStaffOptions && customerConflicts.length === 0 && hasPreservedOutboundInfo(items)
  const unpricedCount = [...lineErrorsByRow.values()].filter(entry => !isCustomerOutboundConflictError(entry)).length
  // 合计只累计可计价的行：还有未计价行时金额一律显示「待补全」，不给看似确定的合计。
  const quoteComplete = quoteReady && unpricedCount === 0 && customerConflicts.length === 0 && unplacedLineErrors.length === 0
  const pricedQuantity = quoteReady
    ? quote.lines.filter(line => !line.gift).reduce((sum, line) => sum + Number(line.quantity || 0), 0)
    : totalQuantity
  const giftCounts = giftLineCounts(quoteReady ? quote.lines : [])
  // 自动搭赠资格只由客户 + 商品/数量/单位决定；只改整单优惠、地址等输入时上下文不变，
  // 保留上次成功试算的赠品记忆（#16 复审二）。
  const currentGiftContext = giftContextKey({ customerId: currentCustomer?.id ?? customerId, items })
  const rememberedGifts = rememberedGiftCount({ lastGiftCount, lastGiftContext, currentGiftContext })
  const needsGiftAssignment = canReadStaffOptions && quoteReady && hasGiftAssignmentConflict(quote.lines)
  const submitReason = dateError || returnedPrivilegeReason || freightError || outboundError || (busy ? '正在处理，请稍候' : shippingBlockReason) || submitBlockReason({
    quoteReady, quoteStatus, unpricedCount, unplacedCount: unplacedLineErrors.length,
    invoiceReady, busy, loadingProfile,
    needsLogistics: !!logisticsBlockReason, logisticsReason: logisticsState.hint,
    needsGiftAssignment, customerConflictCount: customerConflicts.length,
    lockedManual: !canManual && previousHasManualPrice,
    lockedPrivilegeReason: returnedPrivilegeReason,
  })

  // 行级错误就地展示：能落到行的错误不进顶部；定位不到行的才回退到顶层文案。
  // 全部归位时保留不同原因的订单级 error，但不再重复首条行级提示（后端会把它同时放在顶层）。
  function applyLineErrors(err) {
    const errors = Array.isArray(err?.lineErrors) ? err.lineErrors : []
    setLineErrors(errors)
    // 定位不到行的提示显示在明细区上方；只有与行级提示不同原因的订单级文案才进结算区。
    // 没有 line_errors 的整单失败（如整单优惠超额）必须显示后端顶层原因，不能留白。
    setError(quoteErrorText(err))
  }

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
    setLineErrors([])
    const abort = new AbortController()
    const timer = window.setTimeout(async () => {
      setQuoteStatus('loading')
      try {
        const result = await api('/quote', quoteInput, 'POST', { signal: abort.signal })
        if (!active) return
        const nextContexts = canReadStaffOptions ? captureGiftLineContexts(result.lines, items, businessTypeConfig) : new Map()
        if (canReadStaffOptions) {
          const prunedDetails = pruneGiftDetailsForQuote(giftDetails, result.lines, items, {
            lineErrors: result.line_errors,
            previousGiftContexts: giftContextsRef.current,
            ...businessTypeConfig,
          })
          const reconciliation = reconcilePrunedGiftDetails({
            sentQuoteKey: quoteKey,
            buildQuoteKeyForGiftDetails: nextDetails => JSON.stringify(input({ forQuote: true, giftDetailsOverride: nextDetails })),
            currentGiftDetails: giftDetails,
            prunedGiftDetails: prunedDetails,
          })
          lastTrustedQuoteLinesRef.current = result.lines
          if (reconciliation.updateGiftDetails) {
            setGiftDetails(prunedDetails)
            if (!reconciliation.acceptResult) {
              giftContextsRef.current = nextContexts
              return
            }
          }
          giftContextsRef.current = nextContexts
        }
        setQuote(result)
        // 只记自动搭赠；items 里的赠品行按行身份展示，不占自动搭赠数量。
        const itemRowKeys = new Set(items.map(item => item.row_key).filter(Boolean))
        setLastGiftCount(result.lines.filter(line => line.gift && line.rule_source !== 'manual' && !(line.row_key && itemRowKeys.has(line.row_key))).length)
        setLastGiftContext(currentGiftContext)
        setQuoteResultKey(quoteKey)
        setQuoteStatus('ready')
      } catch (err) {
        if (!active) return
        setQuote(null)
        setQuoteResultKey('')
        if (shippingAddressChanged(err)) {
          setQuoteStatus('idle')
          setLineErrors([])
          setError('收货地址已变化，请重新选择，或明确选择留空下单。已保留原选择，不会自动改用其他地址或回填客户档案地址。')
          reloadShippingAfterConflict()
          return
        }
        if (shippingWriteUnavailable(err)) {
          setQuoteStatus('idle')
          setLineErrors([])
          setError(shippingWriteUnavailableText())
          reloadShipping()
          return
        }
        if (shippingAddressServiceUnavailable(err)) {
          setQuoteStatus('idle')
          setLineErrors([])
          setError(shippingAddressServiceUnavailableText())
          reloadShipping()
          return
        }
        setQuoteStatus('error')
        applyLineErrors(err)
      }
    }, 250)
    return () => {
      active = false
      window.clearTimeout(timer)
      abort.abort()
    }
  }, [quoteTriggerKey, quoteRetry])

  function change(fn) {
    fn()
    onDirtyChange?.(true)
    setPendingClearProductId(null)
    setQuote(null)
    setQuoteResultKey('')
    setError('')
    setSubmitNotice('')
    setLineErrors([])
    setDraftSaved('')
    setRequestId(newId())
  }
  // 弹窗预览：把「当前明细 + 待加入的一行」按同一套入参试算，右侧只读展示后端返回的合同明细字段。
  // 新产生的赠品也留在 items[]（business_type=赠送），manual_terms 只保留旧手工搭赠与手改价。
  async function previewLine({ product: picked, quantity, unit_id, gift, business_type, price_cents,
    freight_unit_cents, reason, warehouse = '', storage_location = '', outbound_method = '' }) {
    if (!currentCustomer) throw new Error('请先选择订货客户')
    if (discount.error) throw new Error(discount.error)
    if (shippingBlockReason) throw new Error(shippingBlockReason)
    const id = Number(picked.id)
    const previewKey = newRowKey()
    const candidate = buildSalesLineCandidate({
      product: picked, quantity, unit_id, gift, business_type, freight_unit_cents,
      warehouse, storage_location, outbound_method, row_key: previewKey,
    }, { canReadStaffOptions, ...businessTypeConfig })
    const nextItems = [...items, candidate]
    const quotedLines = quote?.lines ?? lastTrustedQuoteLinesRef.current
    const previewGiftDetails = canReadStaffOptions
      ? invalidateGiftDetailsForItems(giftDetails, items, nextItems, quotedLines, giftContextsRef.current, businessTypeConfig)
      : []
    const base = manualInput({ forQuote: true, giftDetailsOverride: previewGiftDetails })
    const { gift_details: _ignoredBaseGiftDetails, ...baseRest } = base && typeof base === 'object' ? base : {}
    const basePrices = Array.isArray(base?.prices) ? base.prices : []
    const baseGiftDetails = Array.isArray(base?.gift_details) ? base.gift_details : []
    // 赠品行不新增/不改手工调价；正常行手改价按这一新行的 row_key 记录，
    // 同商品其它行保留自己的价格。
    const prices = !canReadStaffOptions || gift || price_cents == null
      ? basePrices
      : [...basePrices, { row_key: previewKey, product_id: id, price_cents }]
    const manualTerms = canReadStaffOptions && (prices.length > 0 || baseGiftDetails.length > 0)
      ? {
        ...baseRest,
        reason: reason || base?.reason || manual.reason || '',
        prices,
        gifts: [],
        ...(baseGiftDetails.length ? { gift_details: baseGiftDetails } : {}),
      }
      : undefined
    let result
    try {
      result = await api('/quote', {
        ...input({ forQuote: true, giftDetailsOverride: previewGiftDetails }),
        request_id: newId(),
        items: orderItemsInput(nextItems, businessTypeConfig),
        manual_terms: manualTerms,
      })
    } catch (err) {
      if (shippingAddressChanged(err)) {
        reloadShippingAfterConflict()
        throw new Error('收货地址已变化，请重新选择，或明确选择留空下单。已保留原选择，不会自动改用其他地址或回填客户档案地址。')
      }
      if (shippingAddressServiceUnavailable(err)) {
        reloadShipping()
        throw new Error(shippingAddressServiceUnavailableText())
      }
      throw err
    }
    // row_key 是行的稳定身份：同一商品可同时有正常行和多条赠品行，不能按 product_id 猜。
    const preview = result.lines.find(line => line.row_key === previewKey)
      ?? result.lines.find(line => !line.row_key && Number(line.product_id) === id && !!line.gift === !!gift
        && !items.some(item => item.product_id === id))
      ?? null
    // 试算逐行降级后，这一行不合法时不会再整单 400：把它的行级原因交给弹窗显示，
    // 避免把「未计价」误读成「后端没有返回合同明细字段」。
    if (!preview) {
      const problem = (Array.isArray(result.line_errors) ? result.line_errors : [])
        .find(entry => Number(entry.product_id) === id && (entry.index == null || entry.index === items.length))
      if (problem?.message) throw new Error(problem.message)
    }
    return preview
  }
  function addLineFromDialog({ product: picked, quantity, unit_id, gift, business_type: businessType,
    price_cents, freight_unit_cents: freightUnitCents, baseline_cents: baselineCents, reason,
    warehouse = '', storage_location = '', outbound_method = '' }) {
    const id = Number(picked.id)
    // 手改价按弹窗给的「该行试算默认价」基准判定（方案命中即方案价），不再拿所选单位档案价当基准：
    // 客户有方案价时把价格改回档案价，早先会被判成没改，调价被静默丢掉。
    const manualCents = canReadStaffOptions && canManual && price_cents != null && price_cents !== baselineCents ? price_cents : null
    const rowKey = newRowKey()
    const candidate = buildSalesLineCandidate({
      product: picked, quantity, unit_id, gift, business_type: businessType,
      freight_unit_cents: freightUnitCents, warehouse, storage_location, outbound_method,
      row_key: rowKey,
    }, { canReadStaffOptions, ...businessTypeConfig })
    const nextItems = [...items, candidate]
    const quotedLines = quote?.lines ?? lastTrustedQuoteLinesRef.current
    change(() => {
      setItems(nextItems)
      if (canReadStaffOptions) {
        setGiftDetails(previous => invalidateGiftDetailsForItems(previous, items, nextItems, quotedLines, giftContextsRef.current, businessTypeConfig))
      }
      // 赠品行不写 manual_terms，也不动同商品正常行已有的手改价。
      if (gift || !canReadStaffOptions) return
      // 弹窗确认时只有「手改过单价」才会带 price_cents；没带就只清这一行的调价记录，
      // 不沿用上一行的手改价，也不影响同商品其它行。
      const priceKey = manualPriceKey({ row_key: rowKey })
      const staleProductKey = productManualPriceKey(id)
      if (manualCents != null) {
        setManual(previous => ({ ...previous, reason: reason || previous.reason,
          prices: { ...previous.prices, [priceKey]: (manualCents / 100).toFixed(2) } }))
      } else {
        setManual(previous => {
          const { [priceKey]: droppedRow, [staleProductKey]: droppedProduct, ...prices } = previous.prices
          if (droppedRow == null && droppedProduct == null && !(reason && !previous.reason)) return previous
          return { ...previous, prices, reason: reason || previous.reason }
        })
      }
    })
  }
  function toggleLineDetail(key) {
    setExpandedLines(previous => ({ ...previous, [key]: !previous[key] }))
  }
  function removeLine(item) {
    // 只删除这一行自己的调价；同商品其它行（含赠品行）的价格不受影响。
    const priceKey = manualPriceKey(item)
    const nextItems = items.filter(entry => entry !== item)
    const quotedLines = quote?.lines ?? lastTrustedQuoteLinesRef.current
    change(() => {
      setItems(nextItems)
      if (canReadStaffOptions) {
        setGiftDetails(previous => invalidateGiftDetailsForItems(previous, items, nextItems, quotedLines, giftContextsRef.current, businessTypeConfig))
      }
      setManual(previous => {
        if (!(priceKey in previous.prices)) return previous
        const { [priceKey]: dropped, ...prices } = previous.prices
        return { ...previous, prices, gifts: [] }
      })
    })
  }
  async function submitOrder() {
    if (submitAttemptRef.current || busyRef.current) return
    const dateState = orderDateSubmitState({ date: header.date, mode: dateMode, today: todayDate() })
    if (dateState === 'invalid') { setError('请选择有效的开单日期（YYYY-MM-DD）'); return }
    if (dateState === 'refresh') {
      const nextDate = todayDate()
      setHeader(previous => ({ ...previous, date: nextDate }))
      setQuote(null)
      setQuoteResultKey('')
      setQuoteStatus('waiting')
      setError('已进入新的开单日期，正在重新试算，请稍后提交')
      return
    }
    if (returnedPrivilegeReason || discount.error || freightError || outboundError) {
      setError(returnedPrivilegeReason || discount.error || freightError || outboundError)
      return
    }
    if (shippingBlockReason) { setError(shippingBlockReason); return }
    if (oldDraftAddress && !window.confirm(draftAddressWarning + '确认无地址提交？')) return
    submitAttemptRef.current = true
    busyRef.current = true
    setBusy(true)
    setError('')
    setSubmitNotice('')
    try {
      if (!quoteReady) throw new Error('正在更新订单试算，请稍候')
      if (needsGiftAssignment) throw new Error('请明确选择自动赠品的仓库、库位或出库方式，并确认归属')
      const submission = { ...input(), expected: quote,
        ...(draftRef.revision ? { draft: draftRef } : {}),
      }
      let saved
      if (canSubmitContract && !returned) {
        saved = await api('/sales-contracts', submission)
      } else if (returned) {
        saved = await api('/orders/' + encodeURIComponent(String(returned.order.id)) + '/resubmit', {
          return_revision: returned.order.return_revision, input: submission,
        })
      } else {
        saved = await api('/orders', submission)
      }
      // 带草稿提交成功后，owner 草稿列表随本次提交一起变化，共享状态立即重取。
      if (draftRef.revision) onDraftChanged?.()
      onSaved(saved)
    } catch (err) {
      if (shippingAddressChanged(err)) {
        setQuote(null)
        setQuoteResultKey('')
        setQuoteStatus('idle')
        setLineErrors([])
        setShippingSubmitBlock('')
        setError('收货地址已变化，请重新选择，或明确选择留空下单。已保留原选择，不会自动重试或改用客户档案地址。')
        reloadShippingAfterConflict()
        return
      }
      if (shippingWriteUnavailable(err)) {
        setQuote(null)
        setQuoteResultKey('')
        setQuoteStatus('idle')
        setLineErrors([])
        setError('')
        setShippingSubmitBlock(shippingWriteUnavailableText())
        reloadShipping()
        return
      }
      if (shippingAddressServiceUnavailable(err)) {
        setQuote(null)
        setQuoteResultKey('')
        setQuoteStatus('idle')
        setLineErrors([])
        setError('')
        setShippingSubmitBlock(shippingAddressServiceUnavailableText())
        reloadShipping()
        return
      }
      if (err?.body?.order) {
        if (draftRef.revision) onDraftChanged?.()
        onSaved(err.body)
        return
      }
      const shippingError = shippingSubmissionErrorText(err)
      if (shippingError) {
        setQuote(null)
        setQuoteResultKey('')
        setQuoteStatus('error')
        setLineErrors([])
        setError(shippingError)
        return
      }
      if (!returned) {
        try {
          const existing = await api('/orders/' + encodeURIComponent(requestId))
          if (existing?.order) {
            if (draftRef.revision) onDraftChanged?.()
            onSaved(existing)
            return
          }
        } catch { /* The order was not durably created; keep the original error below. */ }
      }
      if (returned && err?.status === 403) {
        const base = String(err.message ?? '').trim().replace(/[。！!]+$/, '')
        const suffix = /刷新/.test(base)
          ? (/管理员/.test(base) ? '' : '，请联系有权限的管理员处理')
          : (/管理员/.test(base) ? '，请刷新页面核对最新状态' : '，请刷新页面并联系有权限的管理员处理')
        setLineErrors([])
        setError((base || '当前账号无权重新提交此退回订单') + suffix + '。')
        return
      }
      if (err.status === 409 && /搭赠归属/.test(err.message ?? '')) {
        setRequestId(newId())
        setQuoteRetry(value => value + 1)
        setSubmitNotice(err.message)
        return
      }
      if (err.message.includes('已变化')) {
        setRequestId(newId())
        setSubmitNotice('订单资料已变化，正在自动更新价格与搭赠…')
        return
      }
      const localGuard = !err?.status && /正在更新订单试算/.test(err?.message ?? '')
      if (!localGuard && (!err?.status || err.status >= 500)) {
        setError('提交结果暂未确认，请先到订单列表或原单详情核对是否已生成订单，不要重复提交；已创建的合同不会重复新增。')
        return
      }
      setQuote(null)
      setQuoteResultKey('')
      setQuoteStatus('error')
      applyLineErrors(err)
    }
    finally {
      submitAttemptRef.current = false
      busyRef.current = false
      setBusy(false)
      if (dateMode === 'automatic') {
        const today = todayDate()
        setHeader(previous => {
          const date = automaticDateAfterSync({ date: previous.date, mode: dateMode, busy: false, today })
          return previous.date === date ? previous : { ...previous, date }
        })
      }
    }
  }
  async function saveDraft() {
    if (busyRef.current) return
    if (oldDraftAddress && !window.confirm(draftAddressWarning + '确认清除并保存？')) return
    if (discount.error || freightError || outboundError) { setError(discount.error || freightError || outboundError); return }
    busyRef.current = true
    setBusy(true)
    setError('')
    setDraftSaved('')
    try {
      const staleHistory = !shippingReadOnly && delivery && !shippingRow && (shipping.selection || shipping.invalidSelection)
        ? shipping.historical : null
      const draftHeader = {
        ...headerInput(),
        date_mode: dateMode,
        recipient: shippingBody.recipient || staleHistory?.recipient || '',
        recipient_phone: shippingBody.recipient_phone
          || staleHistory?.mobile || staleHistory?.phone || '',
      }
      const saved = await api('/order-drafts/' + draftRef.id, { revision: draftRef.revision, draft: {
        header: draftHeader,
        customer_id: customer ? Number(customer.id) : null, customer_name: customer?.label ?? '',
        address: delivery ? (shippingBody.address || staleHistory?.address || '') : '',
        delivery_method: deliveryMethod || null,
        shipping_selection: shippingBody.shipping_selection ?? null,
        freight_mode: freightMode || null,
        logistics_company: delivery ? logisticsCompany.trim() || null : null, remark,
          items: items.map(item => ({ ...salesItemInput(item, businessTypeConfig),
            freight_unit_cents: item.freight_unit_cents ?? null,
            name: item.product.name, code: item.product.code, unit: salesUnitName(item.product, item.unit_id) })),
        manual_terms: manualInput(),
      } }, 'PUT')
      setDraftRef({ id: saved.id, revision: saved.revision })
      setOldDraftAddress(false)
      setDraftSaved('草稿已保存')
      onDirtyChange?.(false)
      onDraftChanged?.()
    } catch (err) {
      setError(err.message)
      // 草稿被其它窗口改过：保留当前输入，同时刷新箱内列表、提示重新打开。
      if (err?.status === 409 || /草稿已变化/.test(err?.message ?? '')) onDraftChanged?.()
    }
    finally {
      busyRef.current = false
      setBusy(false)
      if (dateMode === 'automatic') {
        const today = todayDate()
        setHeader(previous => {
          const date = automaticDateAfterSync({ date: previous.date, mode: dateMode, busy: false, today })
          return previous.date === date ? previous : { ...previous, date }
        })
      }
    }
  }
  function updateLine(rowKey, rawPatch) {
    // 业务类型改成「赠送」行内就地更新：该行仍留在 items[]，后端按赠送处理，
    // 同一商品可以同时有正常行和赠品行；按 row_key 定位，不能按 product_id 一次改多行。
    const patch = canReadStaffOptions
      ? rawPatch
      : Object.fromEntries(Object.entries(rawPatch).filter(([key]) => !['freightText', 'freight_unit_cents', 'business_type', 'warehouse', 'storage_location', 'outbound_method'].includes(key)))
    if (Object.keys(patch).length === 0) return
    const target = items.find(item => item.row_key === rowKey)
    const nextItems = items.map(item => item.row_key === rowKey ? editSalesLine(item, patch, businessTypeConfig) : item)
    const quotedLines = quote?.lines ?? lastTrustedQuoteLinesRef.current
    change(() => {
      setItems(nextItems)
      if (canReadStaffOptions) {
        setGiftDetails(previous => invalidateGiftDetailsForItems(previous, items, nextItems, quotedLines, giftContextsRef.current, businessTypeConfig))
      }
      // 同商品还有正常行时保留调价；只有全切成赠送后才清掉这条已无正常行承载的覆盖。
      if (canReadStaffOptions && target && patch.business_type === businessTypeConfig.giftType) {
        setManual(previous => manualPriceForGiftSwitch(previous, items, target, businessTypeConfig))
      }
    })
  }
  function confirmClearProductOutbound(productId) {
    change(() => {
      setItems(previous => clearProductOutboundFields(previous, productId))
    })
  }
  return <div className="order-entry-lite">
    <div className="order-entry-meta">
      <label className="order-date-field"><span>开单日期（北京时间）</span><input type="date" aria-label="开单日期"
        aria-invalid={!!dateError} aria-describedby={dateError ? 'order-date-error' : undefined}
        value={header.date} disabled={busy} onChange={event => {
          const value = event.target.value
          setDateMode('manual')
          change(() => setHeader(previous => ({ ...previous, date: value })))
        }} /></label>
      {dateError && <span id="order-date-error" className="inline-alert error" role="alert">{dateError}</span>}
      <span>{returned ? '原单号：' + carriedNumber + ' · 重提沿用原号'
        : copiedNumber ? '复制自：' + copiedNumber + ' · 新单号提交后生成'
          : carriedNumber ? '草稿历史编号：' + carriedNumber + ' · 提交后生成新编号'
            : '单号：提交后生成'}</span>
      <button type="button" className="button secondary order-entry-help-trigger" aria-haspopup="dialog"
        onClick={() => setHelpOpen(true)}>开单说明</button>
    </div>
    <div className="editor-grid">
    <div className="column">
      <section className="card">
        <div className="card-title"><h2>客户与配送信息</h2></div>
        <div className="form-grid">
          {customerId ? <div><span className="muted">订货客户<span className="required-mark" aria-label="必填">*</span></span><p>{record?.name ?? (profile.error || null) ??
            (profile.value ? '智邦未返回该客户资料' : '正在读取客户资料…')}</p></div> :
          <CatalogSelect useResource={useResource} kind="customers" label="订货客户" required disabled={busy}
            value={customer?.id ?? ''} onChange={selected => {
              resetShippingState()
              change(() => {
                lastTrustedQuoteLinesRef.current = null
                giftContextsRef.current = new Map()
                setCustomer(selected); setHeader(previous => ({ ...previous, salesperson: selected?.salesperson ?? '' }));
                setItems([]); setManual(blankTerms); setGiftDetails([])
              })
              setShippingReload(value => value + 1)
            }} />}
          <label>交付方式<select value={deliveryMethod} disabled={!currentCustomer || busy}
            onChange={event => {
              const next = event.target.value
              resetShippingState()
              change(() => setDeliveryMethod(next))
              setShippingReload(value => value + 1)
            }}>
            {Object.entries(deliveryMethods).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
          </select></label>
          {canReadStaffOptions && delivery && <label>物流公司<select value={logisticsCompany} disabled={!currentCustomer || busy}
            onChange={e => change(() => setLogisticsCompany(e.target.value))}>
            <option value="">{logistics.loading && !logistics.options.length ? '正在读取物流公司档案…' : (logisticsState.required ? '请选择' : '未选择')}</option>
            {logisticsChoices(logistics.options, logisticsCompany, { loading: logistics.loading, degraded: logistics.degraded }).map(option => <option key={option.value}
              value={option.value} disabled={option.historical}>{option.label}</option>)}
          </select></label>}
          {canReadStaffOptions && delivery && logisticsNoticeState.text && <div className={'wide-field business-type-notice logistics-company-notice is-' + logisticsNoticeState.tone}
            role={logisticsNoticeState.tone === 'error' ? 'alert' : 'status'}>
            {logisticsNoticeState.text}
            {logisticsNoticeState.retry && <button type="button" className="text-button"
              disabled={logistics.loading}
              onClick={() => setLogisticsRefresh(value => value + 1)}>重试</button>}
          </div>}
          <label>运费承担方式<select value={freightMode} disabled={!currentCustomer || busy}
            onChange={e => change(() => setFreightMode(e.target.value))}>
            <option value="">未选择</option>
            {freightModes.map(mode => <option key={mode} value={mode}>{mode}</option>)}
          </select></label>
          {oldDraftAddress && <p className="wide-field error" role="alert">{draftAddressWarning}</p>}
          {delivery && (selectedId ? <ShippingAddressPicker
            readOnly={shippingReadOnly}
            customerView={Boolean(customerId)}
            addresses={shipping.customerId === shippingCustomerKey(selectedId) ? shipping.addresses : []}
            selection={shipping.selection}
            status={shippingDisplayState}
            loading={shipping.phase === 'loading'}
            error={shipping.error}
            disabled={busy}
            busy={busy}
            historical={shipping.historical}
            writeEnabled={shipping.writeEnabled}
            onSelect={chooseShippingAddress}
            onClear={clearShippingSelection}
            onRetry={retryShipping}
          /> : <div className="wide-field muted">选择订货客户后可按权限查看收货地址。</div>)}
          {!customerId && profile.error && <div className="wide-field error" role="alert">
            客户详情读取失败。{profile.error} <button className="text-button" onClick={profile.refresh}>重试</button>
          </div>}
        </div>
      </section>
      <section className="card">
        <div className="card-title spread"><h2 id="product-lines">商品明细<span className="required-mark" aria-label="必填">*</span></h2>
          <span className="item-count">{items.length} 种商品</span></div>
        {unplacedLineErrors.length > 0 && <p className="inline-alert error" role="alert">{unplacedLineErrors.map(entry => entry.message).join('；')}</p>}
        {items.length === 0 ? <Empty text={currentCustomer ? '添加商品开始开单' : '先选择订货客户'} /> :
          <OrderLinesTable canReadStaffOptions={canReadStaffOptions} canManual={canManual} items={items} quote={quote} quoteReady={quoteReady} quoteStatus={quoteStatus} busy={busy}
            normalBusinessType={businessTypeConfig.normalType} giftBusinessType={businessTypeConfig.giftType}
            lineErrorsByRow={lineErrorsByRow} lastGiftCount={rememberedGifts} expandedLines={expandedLines}
            businessTypeOptions={businessTypes.options} businessTypeStatus={businessTypes}
            onRetryBusinessTypes={() => {
              setBusinessTypes(previous => ({ ...previous, loading: true }))
              setBusinessTypeRefresh(value => value + 1)
            }}
            onToggleDetail={toggleLineDetail} onChangeLine={updateLine}
            giftDetails={giftDetails}
            customerConflicts={customerConflicts}
            pendingClearProductId={pendingClearProductId}
            onRequestClearProductOutbound={productId => setPendingClearProductId(productId)}
            onConfirmClearProductOutbound={confirmClearProductOutbound}
            onCancelClearProductOutbound={() => setPendingClearProductId(null)}
            preservedOutboundNotice={preservedOutboundNotice}
            onAssignGift={(rowKey, detail) => {
              if (quote?.lines) {
                const latestContexts = captureGiftLineContexts(quote.lines, items, businessTypeConfig)
                if (latestContexts.has(rowKey)) giftContextsRef.current.set(rowKey, latestContexts.get(rowKey))
              }
              change(() => setGiftDetails(previous => upsertGiftDetail(previous, rowKey, detail)))
            }}
            onClearGift={rowKey => change(() => setGiftDetails(previous => previous.filter(entry => entry.row_key !== rowKey)))}
            onClearAllGiftDetails={() => change(() => setGiftDetails([]))}
            onRemove={removeLine} />}
        <div className="picker line-picker">
          <button type="button" className="button add-line-button" disabled={!currentCustomer || busy || !!freightError}
            onClick={() => setPickerOpen(true)}><Icon name="plus" />添加商品</button>
        </div>
      </section>
      {returnedPrivilegeReason && <p className="inline-alert error" role="alert">{returnedPrivilegeReason}</p>}
      {!returnedPrivilegeReason && !canManual && previousHasManualPrice && <p className="inline-alert" role="status">此单包含手工调价或搭赠，请由有权限的员工继续处理。</p>}
      <section className="card">
        <label className="note order-entry-remark"><span>合同备注</span><textarea aria-label="订单备注" maxLength={200} rows={1} disabled={busy}
          className={remarkExpanded ? 'is-expanded' : undefined} onFocus={() => setRemarkExpanded(true)}
          placeholder="填写需要记录在合同中的内容" value={remark} onChange={e => change(() => setRemark(e.target.value))} /></label>
      </section>
      <details className="card card-details order-entry-more">
        <summary>更多信息
          <span className="muted">{[
            header.salesperson && '销售人员：' + header.salesperson,
            header.department && '部门：' + header.department,
          ].filter(Boolean).join(' · ')}</span>
        </summary>
        <div className="form-grid">
          <label>所属部门<input maxLength={100} value={header.department} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, department: event.target.value }))} /></label>
          <label>销售人员<input maxLength={100} value={header.salesperson} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, salesperson: event.target.value }))} /></label>
        </div>
      </details>
    </div>
    <aside className="editor-summary" aria-label="订单结算">
      <section className="card summary">
        <div className="card-title"><h2>订单结算</h2></div>
        <div className="form-grid">
          <label>整单优惠<select value={header.discount_mode} disabled={busy}
            onChange={event => change(() => setHeader({ ...header, discount_mode: event.target.value }))}>
            <option value="amount">优惠金额</option><option value="rate">折扣比例</option>
          </select></label>
          <label>{header.discount_mode === 'amount' ? '优惠金额（元）' : '折扣比例（%）'}
            <input inputMode="decimal" maxLength={12} value={header.discount_value} disabled={busy}
              aria-invalid={!!discount.error} aria-describedby={discount.error ? 'order-discount-error' : undefined}
              placeholder={header.discount_mode === 'amount' ? '0.00' : '例如 95 表示 95%'}
              onChange={event => change(() => setHeader({ ...header, discount_value: event.target.value }))} />
            {discount.error && <small id="order-discount-error" className="error" role="alert">{discount.error}</small>}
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
        </div>
        <dl><div><dt>计价商品</dt><dd>{pricedQuantity}</dd></div>
          {quoteComplete && giftCounts.manual > 0 &&
            <div><dt>手工赠送</dt><dd>{giftCounts.manual} 行</dd></div>}
          {quoteComplete && giftCounts.rule > 0 &&
            <div><dt>搭赠</dt><dd>{giftCounts.rule} 行</dd></div>}
          {quoteComplete && giftCounts.total === 0 && <div><dt>赠品</dt><dd>0 行</dd></div>}</dl>
        <div className="amount" role="status"><span className="amount-label">合同金额</span><strong>{quoteComplete ? yuan(quote.total_cents) : quoteReady ? '待补全' : '—'}</strong></div>
        {quoteReady && unpricedCount > 0 && <p className="error" role="status">
          未计价行不计入合计，合同金额待补全；修复后才能提交审核。</p>}
        {quoteComplete && <dl><div><dt>商品总额</dt><dd>{yuan(quote.total_cents + quote.discount_cents)}</dd></div>
          <div><dt>整单优惠</dt><dd>{yuan(quote.discount_cents)}</dd></div>
          <div><dt>运费参考</dt><dd>{yuan(quote.freight_cents ?? 0)}</dd></div>
          {!customerId && <div><dt>预计返利合计</dt><dd>{yuan(quote.rebate_cents ?? 0)}</dd></div>}
          {rebateTypes.filter(kind => quote.rebate_by_type?.[kind.id] != null).map(kind =>
            <div key={kind.id}><dt>{kind.name}</dt><dd>{yuan(quote.rebate_by_type[kind.id])}</dd></div>)}</dl>}
        {canManual && <ManualTermsSummary compact value={manual} disabled={busy || !currentCustomer}
          onChange={next => change(() => setManual(next))} />}
        {(quoteStatus === 'waiting' || quoteStatus === 'loading') &&
          <p className="muted" role="status">正在根据当前开单内容更新价格与搭赠…</p>}
        {unpricedCount > 0 && <p className="error" role="status">商品明细中有 {unpricedCount} 行需要处理，请查看对应行下方的提示。</p>}
        {customerConflicts.length > 0 && <p className="error" role="alert">有 {customerConflicts.length} 种商品的出库信息不一致，请在上方明细区确认清除后再重新试算，或联系业务员处理。</p>}
        {quoteReady && !invoiceReady && <p className="error" role="status">请选择本单票据类型及税率。</p>}
        {(shippingSubmitBlock || error) && <p className="error" role="alert">{shippingSubmitBlock || error}</p>}
        {submitNotice && <p className="error" role="alert">{submitNotice}</p>}
        {quoteStatus === 'error' && canQuote && <button type="button" className="button secondary" disabled={busy}
          onClick={() => change(() => setQuoteRetry(value => value + 1))}>重新试算</button>}
        {draftSaved && <p className="muted" role="status">{draftSaved}</p>}
        {freightError && <p className="error" role="status">{freightError}</p>}
        {canDraft && <button className="button secondary" disabled={busy || !!discount.error || !!freightError || !!outboundError || !!returnedPrivilegeReason || (!canManual && previousHasManualPrice) || (!customer && !remark.trim())}
          onClick={saveDraft}>保存草稿</button>}
        <button className="button primary" disabled={!!submitReason} title={submitReason || undefined}
          onClick={submitOrder}>
          {canSubmitContract && !returned ? '开单并生成智邦合同' : returned ? '重新提交审核' : '提交审核'} <Icon name="arrow" /></button>
        {onCancel && <button className="button secondary" disabled={busy} onClick={onCancel}>
          {draftEntry ? '退出草稿编辑' : '返回订单详情'}</button>}
      </section>
    </aside>
    {helpOpen && <OrderEntryHelp onClose={() => setHelpOpen(false)} />}
    <AddLineDialog canReadStaffOptions={canReadStaffOptions} open={pickerOpen} onClose={() => setPickerOpen(false)} onConfirm={addLineFromDialog}
      previewLine={previewLine} api={api} useResource={useResource} customerId={currentCustomer?.id}
      canManual={canManual}
      normalBusinessType={businessTypeConfig.normalType} giftBusinessType={businessTypeConfig.giftType}
      businessTypeOptions={businessTypes.options} businessTypeStatus={businessTypes}
      defaultReason={manual.reason} disabled={busy || !currentCustomer} />
    </div>
  </div>
}

function approvalLabel(order, identity, shippingContractCreated = false) {
  if (order.contract_submitted || shippingContractCreated) return '核对合同并完成审核'
  return identity.contract_submission_required ? '审核并提交智邦合同' : '审核通过'
}

function approvalBlock(identity) {
  if (!identity.contract_submission_required || identity.can_submit_contract) return ''
  if (identity.contract_write_configured === false) {
    return '智邦合同写入尚未启用。请在「系统管理 → 智邦设置 → 智邦高级设置」检查合同回查和写入配置。连接原点智邦可使用内置默认值，保存后重启服务。'
  }
  return '请用具备合同新增和查询权限的智邦员工账号登录。'
}

function OrderList({ onOpen, refreshKey, identity }) {
  const { staff } = identity
  const [dateRange, setDateRange] = useState({ from: '', to: '' })
  const [month, setMonth] = useState('')
  const [state, setState] = useState('')
  const [search, setSearch] = useState('')
  const [contractStatus, setContractStatus] = useState('')
  const [hasGifts, setHasGifts] = useState('')
  const [operator, setOperator] = useState('')
  const [customer, setCustomer] = useState('')
  const [customerName, setCustomerName] = useState('')
  const [moreOpen, setMoreOpen] = useState(false)
  const [exportError, setExportError] = useState('')
  const [exporting, setExporting] = useState(false)
  const [expandedId, setExpandedId] = useState(null)
  const [reviewing, setReviewing] = useState({})
  const [reviewResult, setReviewResult] = useState(null)
  const dateInvalid = Boolean(dateRange.from && dateRange.to && dateRange.from > dateRange.to)
  const q = new URLSearchParams()
  if (!dateInvalid) {
    if (dateRange.from) q.set('date_from', dateRange.from)
    if (dateRange.to) q.set('date_to', dateRange.to)
  }
  if (month) q.set('month', month)
  if (state) q.set('state', state)
  if (search.trim()) q.set('search', search.trim())
  if (contractStatus) q.set('contract_status', contractStatus)
  if (hasGifts) q.set('has_gifts', hasGifts)
  if (operator.trim()) q.set('operator', operator.trim())
  if (customer) q.set('customer_id', customer)
  const resource = useResource('/orders?' + q, refreshKey)
  const rows = resource.value
  useEffect(() => setExpandedId(null), [String(q), refreshKey, resource.value])
  const toggleExpanded = id => setExpandedId(previous => previous === id ? null : id)
  const blocked = approvalBlock(identity)
  const totalCents = (rows ?? []).reduce((sum, row) => sum + row.snapshot.total_cents, 0)
  const moreActive = [month, contractStatus, hasGifts, customer, operator].filter(Boolean).length
  const hasFilters = Boolean(dateRange.from || dateRange.to || month || state || search.trim() ||
    contractStatus || hasGifts || operator.trim() || customer)
  const dateLabel = !dateRange.from || !dateRange.to
    ? (dateRange.from ? dateRange.from + ' 起' : '截至 ' + dateRange.to)
    : (dateRange.from === dateRange.to ? dateRange.from : dateRange.from + ' 至 ' + dateRange.to)
  const chips = []
  if (dateRange.from || dateRange.to) chips.push({ key: 'date', label: '日期 ' + dateLabel,
    clear: () => setDateRange({ from: '', to: '' }) })
  if (month) chips.push({ key: 'month', label: '月份 ' + month, clear: () => setMonth('') })
  if (state) chips.push({ key: 'state', label: '状态 ' + status[state], clear: () => setState('') })
  if (search.trim()) chips.push({ key: 'search', label: '搜索 ' + search.trim(), clear: () => setSearch('') })
  if (contractStatus) chips.push({ key: 'contract', label: '智邦合同 ' + contractLabels[contractStatus],
    clear: () => setContractStatus('') })
  if (hasGifts) chips.push({ key: 'gift', label: hasGifts === 'true' ? '有赠品' : '无赠品',
    clear: () => setHasGifts('') })
  if (customer) chips.push({ key: 'customer', label: '客户 ' + (customerName || customer),
    clear: () => { setCustomer(''); setCustomerName('') } })
  if (operator.trim()) chips.push({ key: 'operator', label: '操作员 ' + operator.trim(),
    clear: () => setOperator('') })
  function resetAll() {
    setDateRange({ from: '', to: '' })
    setMonth('')
    setState('')
    setSearch('')
    setContractStatus('')
    setHasGifts('')
    setOperator('')
    setCustomer('')
    setCustomerName('')
    setExportError('')
    setReviewResult(null)
  }
  async function exportOrders() {
    setExportError('')
    setExporting(true)
    try { await downloadExcel('/orders/export?' + q, 'sales-orders.xlsx') }
    catch (err) { setExportError(err.message) }
    finally { setExporting(false) }
  }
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
        const meta = shippingStatusMeta(result, { staff: identity.staff, identity })
        const contractNumber = result?.order?.zhibang_number
        const shippingText = meta.recognized && ['pending_verification', 'conflict', 'verified'].includes(meta.status)
          ? meta.label + '。' : ''
        setReviewResult({ order, text: shippingText
          ? (contractNumber ? '审核通过，智邦合同 ' + contractNumber + '。' : '审核通过。') + shippingText
          : (contractNumber ? '审核通过，智邦合同 ' + contractNumber + ' 已核对。' : '审核通过。') })
      }
    } catch (err) {
      setReviewResult({ order, text: shippingSubmissionErrorText(err) || err.message, error: true })
    } finally {
      resource.refresh()
      setReviewing(current => ({ ...current, [order.id]: false }))
    }
  }
  async function reconcileShipping(row) {
    const order = row?.order
    const payload = shippingReconcileInput(row)
    if (!order?.id || !payload) {
      setReviewResult({ order: order ?? { number: '' },
        text: shippingReconcileErrorText({ body: { code: 'no_shipping_progress' } }), error: true })
      return
    }
    setReviewing(current => ({ ...current, [order.id]: true }))
    setReviewResult(null)
    try {
      const result = await api(shippingReconcilePath(order.id), payload)
      setReviewResult({ order: result?.order ?? order,
        text: shippingReconcileResultText(result, { staff: true }), error: false })
      resource.refresh()
    } catch (err) {
      setReviewResult({ order, text: shippingReconcileErrorText(err), error: true })
      if (err?.code === 'shipping_progress_changed') resource.refresh()
    } finally {
      setReviewing(current => ({ ...current, [order.id]: false }))
    }
  }
  return <section className="card filter-card orders-inline-view">
    <search className="filter-panel" aria-label="订单筛选">
      <div className="order-filter-grid">
        <DateRange idPrefix="orders-date" className="filter-span-2 orders-date-compact" from={dateRange.from} to={dateRange.to}
          onChange={setDateRange} />
        <Field label="订单状态" htmlFor="orders-state">
          <select id="orders-state" value={state} onChange={e => setState(e.target.value)}>
            <option value="">全部状态</option>
            {Object.entries(status).map(([key, label]) => <option value={key} key={key}>{label}</option>)}
          </select>
        </Field>
        <SearchField id="orders-search" label="搜索" value={search} onChange={setSearch}
          placeholder={staff ? '客户名称、订单号或合同号' : '订单号'}
          tip={staff ? '支持按客户名称、订单号或智邦合同号模糊匹配。' : '支持按订单号模糊匹配。'} />
      </div>
      <div className="filter-toolbar">
        <Tooltip content={moreOpen ? '收起低频筛选条件' : '展开合同状态、搭赠、客户、实际操作员与订单月份'} align="start">
          <button type="button" className="button secondary more-toggle" aria-expanded={moreOpen}
            aria-controls="orders-more-filters" onClick={() => setMoreOpen(open => !open)}>
            <Icon name="menu" />更多筛选
            {moreActive > 0 && <span className="count-pill" aria-label={moreActive + ' 个更多筛选已启用'}>{moreActive}</span>}
          </button>
        </Tooltip>
        <div className="filter-actions">
          <button type="button" className="button secondary" onClick={resetAll} disabled={!hasFilters}>重置全部</button>
          {staff && <Tooltip content="按当前筛选条件导出 Excel；设置日期区间时包含起止当天" align="end">
            <button type="button" className="button primary" disabled={exporting} onClick={exportOrders}>
              {exporting ? '正在导出…' : '导出 Excel'}
            </button>
          </Tooltip>}
        </div>
      </div>
      <div id="orders-more-filters" className="order-filter-grid filter-more-panel" hidden={!moreOpen}>
        <Field label="订单月份" htmlFor="orders-month" tip="与日期区间同时设置时需同时满足，用于按月补查。">
          <input id="orders-month" type="month" value={month} onChange={e => setMonth(e.target.value)} />
        </Field>
        {staff && <Field label="智邦合同" htmlFor="orders-contract"
          tip="待关联：已审核但尚未取得智邦合同号；写入结果待确认：提交后回查暂未确认；已关联：合同号已回写。">
          <select id="orders-contract" value={contractStatus} onChange={e => setContractStatus(e.target.value)}>
            <option value="">全部</option>
            <option value="pending">待关联</option>
            <option value="uncertain">写入结果待确认</option>
            <option value="linked">已关联</option>
          </select>
        </Field>}
        <Field label="赠品" htmlFor="orders-gift" tip="按订单中是否包含赠品行（手工赠送或规则搭赠）筛选。">
          <select id="orders-gift" value={hasGifts} onChange={e => setHasGifts(e.target.value)}>
            <option value="">全部</option><option value="true">有赠品</option><option value="false">无赠品</option>
          </select>
        </Field>
        {staff && <CatalogSelect useResource={useResource} kind="customers" label="客户" value={customer}
          onChange={selected => { setCustomer(selected?.id ?? ''); setCustomerName(selected?.label ?? '') }} />}
        {staff && <Field label="实际操作员" htmlFor="orders-operator" tip="按完整登录名精确匹配，用于内部对账。">
          <input id="orders-operator" value={operator} maxLength={200} onChange={e => setOperator(e.target.value)}
            placeholder="输入完整登录名" />
        </Field>}
      </div>
      {chips.length > 0 && <div className="chip-row" aria-label="已选筛选条件">
        {chips.map(chip => <Chip key={chip.key} onRemove={chip.clear}
          removeLabel={'移除筛选：' + chip.label}>{chip.label}</Chip>)}
        <button type="button" className="text-button" onClick={resetAll}>重置全部</button>
      </div>}
    </search>
    {exportError && <p className="inline-alert error" role="alert">{exportError}</p>}
    {reviewResult && <p className={'inline-alert ' + (reviewResult.error ? 'error' : 'success')}
      role={reviewResult.error ? 'alert' : 'status'}>
      {shortNumber(reviewResult.order.number)} · {reviewResult.text}
    </p>}
    {staff && rows?.some(row => row.can_review && row.order.state === 'pending') &&
      <p className="inline-alert">{shippingDeadline}</p>}
    {blocked && rows?.some(row => row.can_review && row.order.state === 'pending') &&
      <p className="inline-alert">{blocked}</p>}
    {rows?.length > 0 && <div className="result-bar">
      <span>共 <strong>{rows.length}</strong> 笔订单</span>
      <span className="result-divider" aria-hidden="true">·</span>
      <span className="result-amount">合计金额 <strong>{yuan(totalCents)}</strong>
        <InfoTip label="合计金额口径">按当前筛选结果统计的订单金额合计，不受分页与显示条数影响。</InfoTip>
      </span>
    </div>}
    {resource.error ? <div className="empty" role="alert">
      <p>{resource.error}</p>
      <Tooltip content="重新加载订单列表" align="center">
        <button type="button" className="button secondary" aria-label="重新加载订单列表" onClick={resource.refresh}>
          <Icon name="refresh" />重试
        </button>
      </Tooltip>
    </div> :
      !rows?.length ? <Empty text={rows ? '暂无符合条件的记录，可调整日期区间或清空筛选条件' : '正在加载…'} /> :
      <div className="table-scroll orders-scroll" role="region" aria-label="订单查询结果" tabIndex={0}>
        <table className="orders-table"><thead><tr><th scope="col" className="order-expand-cell" aria-label="展开商品"></th><th scope="col">订单号</th><th scope="col">客户</th><th scope="col">日期</th>
          <th scope="col" className="numeric">金额</th>{staff && <th scope="col" className="numeric">总返利<InfoTip label="总返利口径">取订单快照：待审核为预计，已审核为确认，退回或取消仅留痕；不代表已付款。订单金额不含运费。</InfoTip></th>}<th scope="col">搭赠</th><th scope="col">状态</th><th scope="col">收货地址</th>{staff && <th scope="col">智邦合同</th>}
          <th scope="col">操作</th></tr></thead>
          <tbody>{rows.map(row => {
            const { order, snapshot, can_review, can_delete } = row
            const shippingMeta = shippingStatusMeta(row, { staff, identity })
            const shippingContractCreated = ['pending_verification', 'conflict'].includes(shippingMeta.status)
            const reconcilePayload = shippingReconcileInput(row)
            return <Fragment key={order.id}>
            <tr className="order-summary-row" onClick={event => { if (shouldToggleOrderRow(event.target)) toggleExpanded(order.id) }}>
            <td className="order-expand-cell"><button type="button" className="icon-button order-expand-button"
              aria-expanded={expandedId === order.id} aria-controls={'order-inline-' + order.id}
              aria-label={(expandedId === order.id ? '收起' : '展开') + '订单 ' + order.number + ' 商品明细'}
              onClick={() => toggleExpanded(order.id)}>{expandedId === order.id ? '▾' : '▸'}</button></td>
            <td><button className="text-button order-number-button" title={order.number}
              aria-label={'查看订单 ' + order.number} onClick={() => onOpen(order.id)}>{shortNumber(order.number)}</button></td>
            <td>{snapshot.customer_name}</td><td>{date(order.created_at)}</td><td className="numeric">{snapshotMoney(snapshot.total_cents)}</td>
            {staff && <td className="numeric" title={rebateSnapshotLabel(order.state)}>{snapshotMoney(snapshot.rebate_cents)}</td>}
            <td>{snapshot.lines?.some(line => line.gift) ? '有' : '—'}</td>
            <td><Badge state={order.state} /></td>
            <td><ShippingStatusText meta={shippingMeta} />
              {shippingMeta.canReconcile && reconcilePayload && <button type="button"
                className="text-button shipping-reconcile-inline" disabled={reviewing[order.id]}
                onClick={() => reconcileShipping(row)}>{reviewing[order.id] ? '核对中…' : '只读核对'}</button>}
            </td>
            {staff && <td>{order.zhibang_number ?? (order.contract_submitted
              ? <Tooltip content="已提交智邦合同，回查结果暂未确认，可在订单详情中重新回查。" align="end">
                <span className="contract-flag" tabIndex={0}>写入结果待确认</span>
              </Tooltip>
              : (order.state === 'approved' ? <span className="contract-flag muted-flag">待关联</span> : '—'))}</td>}
            <td data-order-action><div className="order-row-actions">
              {staff && can_review && order.state === 'pending' &&
                <button className="button primary" disabled={reviewing[order.id] || Boolean(blocked)}
                  onClick={() => act(order)}>{reviewing[order.id] ? '处理中…' : approvalLabel(order, identity, shippingContractCreated)}</button>}
              <button className="button secondary" onClick={() => onOpen(order.id)}>详情</button>
              {can_delete && !shippingContractCreated && <button className="text-button danger-text" disabled={reviewing[order.id]}
                onClick={() => act(order, true)}>删除订单</button>}
            </div></td>
          </tr>
          <tr id={'order-inline-' + order.id} hidden={expandedId !== order.id} className="order-inline-row">
            <td colSpan={staff ? 10 : 8}>{expandedId === order.id && <OrderSnapshotLines snapshot={snapshot} />}</td>
          </tr></Fragment>})}</tbody></table>
      </div>}
  </section>
}

function ReportPage({ page, onOpen, refreshKey, canExportMonthEnd, retryRevision = 0 }) {
  const isRebate = page === 'rebates'
  const defaults = isRebate ? { month: todayMonth() } : {}
  const initialSort = isRebate ? { key: 'customer', direction: 'asc' } : { key: 'date', direction: 'desc' }
  const [filters, setFilters] = useState(defaults)
  const [sort, setSort] = useState(initialSort)
  const [exporting, setExporting] = useState(false)
  const [exportError, setExportError] = useState('')
  const dateInvalid = Boolean(filters.date_from && filters.date_to && filters.date_from > filters.date_to)
  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(filters)) {
    if (dateInvalid && (key === 'date_from' || key === 'date_to')) continue
    if (value.trim()) query.set(key, value.trim())
  }
  query.set('sort', sort.key)
  query.set('direction', sort.direction)
  const queryString = query.toString()
  const resource = useResource('/' + page + '?' + queryString, refreshKey + retryRevision, 0, reportAccess(page))
  const rows = (isRebate ? resource.value?.customers : resource.value) ?? []
  const rebateTypes = isRebate ? resource.value?.types ?? [] : []
  const change = (key, value) => { setFilters(f => ({ ...f, [key]: value })); setExportError('') }
  const fieldId = key => page + '-' + key
  const textFilter = (key, label, placeholder, tip) => <Field key={key} label={label} htmlFor={fieldId(key)} tip={tip}>
    <input id={fieldId(key)} value={filters[key] ?? ''} maxLength={100} placeholder={placeholder}
      onChange={e => change(key, e.target.value)} /></Field>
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
      await downloadExcel(path, page + '.xlsx', reportAccess(page))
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
    { key: 'product', label: '赠品', sortable: true, render: row => <><strong>{row.line.name}</strong><small>{row.line.code} · {giftOriginLabel(row.line)}</small></> },
    { key: 'quantity', label: '赠送数量', numeric: true, sortable: true, render: row => <>{row.line.quantity} {row.line.unit}</> },
    { key: 'source', label: '关联正品', sortable: true, render: row => <>{row.source_name || '—'}{row.source_code && <small>{row.source_code}</small>}</> },
    { key: 'policy', label: '赠送政策', sortable: true, render: row => row.line.policy ?? '—' },
    { key: 'order', label: '订单编号', sortable: true, render: row => <>{orderLink(row.order_id, row.number)}{row.zhibang_number && <small>{row.zhibang_number}</small>}</> },
    { key: 'state', label: '订单状态', sortable: true, render: row => <Badge state={row.state} /> },
  ]
  const total = isRebate ? rows.reduce((sum, row) => sum + row.total_cents, 0) : 0
  return <section className="card report">
    <div className="report-toolbar">
      <search className="report-fields" aria-label={isRebate ? '月度返利筛选' : '赠品查询筛选'}>
        {!isRebate && <DateRange idPrefix="gifts-date" from={filters.date_from ?? ''} to={filters.date_to ?? ''}
          onChange={({ from, to }) => { setFilters(f => ({ ...f, date_from: from, date_to: to })); setExportError('') }} />}
        <Field label={isRebate ? '统计月份' : '下单月份'} htmlFor={fieldId('month')}
          tip={isRebate ? '按自然月汇总返利；切换月份后其他筛选条件仍同时生效。' : '与日期区间同时设置时需同时满足。'}>
          <input id={fieldId('month')} type="month" value={filters.month ?? ''}
            onChange={e => change('month', e.target.value || (isRebate ? todayMonth() : ''))} />
        </Field>
        {textFilter('customer', '客户', '输入客户名称')}
        {textFilter('order', '订单／合同', '输入订单号或智邦合同号')}
        {!isRebate && <>
          {textFilter('product', '赠品', '输入名称或编码')}
          {textFilter('source', '关联正品', '输入名称或编码')}
          {textFilter('policy', '赠送政策', '输入政策名称')}
          <Field label="赠送来源" htmlFor={fieldId('gift_origin')} tip="搭赠：按搭赠政策自动带出；手工赠送：开单时人工添加。">
            <select id={fieldId('gift_origin')} value={filters.gift_origin ?? ''}
              onChange={event => change('gift_origin', event.target.value)}>
              <option value="">全部</option><option value="automatic">搭赠</option><option value="manual">手工赠送</option>
            </select>
          </Field>
          <Field label="订单状态" htmlFor={fieldId('state')}>
            <select id={fieldId('state')} value={filters.state ?? ''} onChange={e => change('state', e.target.value)}>
              <option value="">全部状态</option>{Object.entries(status).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
            </select>
          </Field>
        </>}
      </search>
      <div className="report-action-bar">
        <span className="muted">{isRebate && resource.value ? <>筛选结果净返利 <strong>{yuan(total)}</strong></> : null}</span>
        <button className="button secondary" onClick={() => { setFilters(defaults); setSort(initialSort); setExportError('') }}>重置筛选</button>
        {isRebate && canExportMonthEnd && <Tooltip content="按所选月份导出全公司月末汇总，其他筛选条件仅用于当前报表" align="end">
          <button className="button secondary" onClick={() => exportReport(true)} disabled={exporting}>导出全公司月末汇总</button>
        </Tooltip>}
        <Tooltip content={isRebate ? '按月导出当前筛选结果' : '按当前筛选条件导出，日期区间包含起止当天'} align="end">
          <button className="button primary" onClick={() => exportReport()} disabled={!resource.value || exporting}>
            {exporting ? '正在导出…' : '导出 Excel'}
          </button>
        </Tooltip>
      </div>
    </div>
    {(exportError || resource.error) && <p className="inline-alert error" role="alert">{exportError || resource.error}</p>}
    <ReportTable key={queryString} label={isRebate ? '月度返利结果' : '赠品查询结果'}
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

export function OrderDetail({ id, onBack, onEditReturned, onRepeat, identity, dialog = false, onClose, onShippingSettled }) {
  const rebateTypes = useResource(identity.staff ? '/rebate-types' : null).value ?? []
  const { value: loadedValue, error, refresh } = useResource('/orders/' + id)
  const [shippingView, setShippingView] = useState(null)
  const [reconciling, setReconciling] = useState(false)
  const [errorAction, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [preview, setPreview] = useState(null)
  const [lookupResult, setLookup] = useState(null)
  const lookup = lookupResult?.orderId === id ? lookupResult.result : null
  const [contract, setContract] = useState('')
  const [notice, setNotice] = useState('')
  const [fulfillmentRefresh, setFulfillmentRefresh] = useState(0)
  const value = shippingView?.order?.id === id ? shippingView : loadedValue
  useEffect(() => {
    setShippingView(null)
    setReconciling(false)
  }, [id])
  async function perform(suffix, body, success) {
    setError('')
    setNotice('')
    setShippingView(null)
    if (suffix === 'contract-lookup') setLookup(null)
    setBusy(true)
    try {
      const result = await api('/orders/' + id + '/' + suffix, body)
      if (suffix === 'contract-preview') setPreview(result)
      else if (suffix === 'contract-lookup') setLookup({ orderId: id, result })
      else {
        if (['contract-link', 'contract-submit'].includes(suffix)) {
          setLookup(null)
          setFulfillmentRefresh(version => version + 1)
        }
        refresh()
        setNotice(success)
      }
    } catch (e) {
      setError(shippingSubmissionErrorText(e) || e.message)
      if (['actions', 'contract-submit'].includes(suffix)) refresh()
    }
    finally { setBusy(false) }
  }
  const closeControl = <button type="button" className="icon-button order-dialog-close"
    aria-label="关闭订单详情" title="关闭订单详情（Esc）" onClick={onClose}>
    <Icon name="close" />
  </button>
  const dialogHeader = meta => dialog ? <header className="order-dialog-head">
    <div className="order-dialog-heading"><h1 id="order-dialog-title">订单详情</h1>{meta}</div>
    {closeControl}
  </header> : null
  if (!value) {
    if (!dialog) return <section className="card"><Empty text={error || '正在加载订单…'} /></section>
    return <>
      {dialogHeader(null)}
      <div className="order-dialog-body order-dialog-status">
        {error ? <>
          <p className="inline-alert error" role="alert">{error}</p>
          <button type="button" className="button secondary" onClick={refresh}><Icon name="refresh" />重新加载</button>
        </> : <Empty text="正在加载订单…" />}
      </div>
    </>
  }
  const { order, snapshot, can_edit, can_review, can_manage_contract, can_delete } = value
  const canPreview = identity.staff && can_manage_contract && (identity.can_lookup_contract || identity.can_submit_contract)
  const businessTypeConfig = resolveBusinessTypeConfig(identity)
  const returnedBlocked = order.state === 'returned' && can_edit && isReturnedPrivilegeBlocked(value, {
    canReadStaffOptions: Boolean(identity.staff),
    canManual: Boolean(identity.can_use_manual_terms),
    ...businessTypeConfig,
  })
  const shippingMeta = shippingStatusMeta(value, { staff: identity.staff, identity, lookup })
  const shippingContractCreated = ['pending_verification', 'conflict'].includes(shippingMeta.status)
  const canDeleteOrder = can_delete && !shippingContractCreated
  async function reconcileShipping() {
    if (reconciling) return
    const payload = shippingReconcileInput(value)
    if (!payload) {
      setError(shippingReconcileErrorText({ body: { code: 'no_shipping_progress' } }))
      return
    }
    setError('')
    setNotice('')
    setReconciling(true)
    try {
      const updated = await api(shippingReconcilePath(id), payload)
      if (updated?.order && updated?.snapshot) setShippingView(updated)
      else {
        setShippingView(null)
        refresh()
      }
      setNotice(shippingReconcileResultText(updated, { staff: identity.staff }))
    } catch (err) {
      setError(shippingReconcileErrorText(err))
      if (err?.code === 'shipping_progress_changed') {
        setShippingView(null)
        refresh()
      }
    } finally { setReconciling(false) }
  }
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
  const actions = <div className="detail-actions">
    {identity.staff && order.state === 'pending' && (can_review || can_manage_contract) &&
      <p className="inline-alert">{shippingDeadline}</p>}
    <button className="button secondary" onClick={dialog ? onClose : onBack}>返回列表</button>
    {order.state === 'pending' && can_review && <>
      <button className="button primary" disabled={busy || Boolean(approvalBlock(identity))}
        onClick={() => perform('actions', 'approve', shippingContractCreated
          ? '订单已审核，原智邦合同状态已刷新。'
          : (identity.contract_submission_required ? '订单已审核，智邦合同已提交；收货地址状态以页面显示为准。' : '订单已审核。'))}>
        {approvalLabel(order, identity, shippingContractCreated)}
      </button>
      {!order.contract_submitted && !shippingContractCreated && <button className="button secondary" disabled={busy} onClick={() => perform('actions', 'return', '订单已退回。')}>退回</button>}
      {approvalBlock(identity) && <p className="inline-alert">{approvalBlock(identity)}</p>}
    </>}
    {order.state === 'returned' && can_edit && onEditReturned && <button className="button primary"
      disabled={busy || returnedBlocked}
      title={returnedBlocked ? RETURNED_PRIVILEGE_BLOCKED_MESSAGE : undefined}
      onClick={() => {
        if (returnedBlocked) {
          setError(RETURNED_PRIVILEGE_BLOCKED_MESSAGE)
          return
        }
        onEditReturned(value)
      }}>修改后重新提交</button>}
    {onRepeat && <button className="button secondary" disabled={busy} onClick={() => onRepeat(value)}>{identity.staff ? '复制开单' : '再次订购'}</button>}
    {canDeleteOrder && <button type="button" className="text-button danger-text" disabled={busy} onClick={removeOrder}>删除订单</button>}
    {order.state === 'returned' && !shippingContractCreated && (can_edit || can_review) && <button className="button secondary" disabled={busy}
      onClick={() => { if (window.confirm('取消这张订单？')) perform('actions', 'cancel', '订单已取消。') }}>取消订单</button>}
  </div>
  const returnedBlockedAlert = returnedBlocked && !errorAction
    ? <p className="inline-alert error" role="alert">{RETURNED_PRIVILEGE_BLOCKED_MESSAGE}</p>
    : null
  const noticeLine = (errorAction || notice) && <p className={'inline-alert ' + (errorAction ? 'error' : 'success')} role={errorAction ? 'alert' : 'status'}>{errorAction || notice}</p>
  // 摘要区分组展示：空组不渲染，智邦合同状态归一为 number / uncertain / pending。
  const hasDeliveryInfo = Boolean(snapshot.header.recipient || snapshot.header.recipient_phone
    || snapshot.delivery_method || snapshot.address || snapshot.logistics_company)
  const contractMeta = order.zhibang_number
    ?? (order.contract_submitted ? 'uncertain' : (order.state === 'approved' ? 'pending' : ''))
  const summaryHead = dialog
    ? <div className="order-dialog-subhead">
        <h2>{snapshot.customer_name}</h2>
        <small className="muted">共 {snapshot.lines.length} 行商品</small>
        {identity.staff && snapshot.manual_terms && <span className="badge pending">手工调整</span>}
      </div>
    : <div className="card-title spread"><div><h2>{snapshot.customer_name}</h2><small className="break-word">{order.number}</small></div>
        <Badge state={order.state} /></div>
  const summarySection = <section className={dialog ? 'order-dialog-section' : 'card'}>
    {summaryHead}
      <ShippingStatusPanel meta={shippingMeta} orderNumber={order.number}
        busy={reconciling} disabled={busy} onReconcile={reconcileShipping} />
      {canReadManualShipping(identity, value) &&
        <ManualShipping key={order.id} order={order} selection={snapshot.shipping_selection} api={api} onSettled={onShippingSettled}
          onRefresh={updated => setShippingView(updated ?? { ...value, order: { ...order, shipping_status: '', shipping_actions: [] } })}
          disabled={busy || reconciling} />}
      <div className="detail-groups">
        <section className="detail-group">
          <h3 className="detail-group-title">单据信息</h3>
          <dl className="detail-fields">
            <div className="detail-field"><dt>开单日期</dt><dd>{snapshot.header.date || date(order.created_at)}</dd></div>
            <div className="detail-field"><dt>开票计划</dt><dd>{snapshot.header.invoice_plan === 'deferred' ? '延后开票' : '开票'}</dd></div>
            {snapshot.header.invoice_type && <div className="detail-field"><dt>本单票据</dt>
              <dd>{snapshot.header.invoice_type}{snapshot.header.invoice_tax_rate != null && ` · ${snapshot.header.invoice_tax_rate}%`}</dd></div>}
            <div className="detail-field"><dt>币种</dt><dd>人民币（CNY）</dd></div>
            {snapshot.header.department && <div className="detail-field"><dt>所属部门</dt><dd>{snapshot.header.department}</dd></div>}
            {snapshot.header.salesperson && <div className="detail-field"><dt>销售人员</dt><dd>{snapshot.header.salesperson}</dd></div>}
            {identity.staff && <div className="detail-field"><dt>开单人</dt>
              <dd>{order.source === 'customer' ? '客户自助' : '业务开单'}{order.created_by && ` · ${order.created_by}`}</dd></div>}
          </dl>
        </section>
        <section className="detail-group">
          <h3 className="detail-group-title">金额与返利</h3>
          <dl className="detail-fields">
            <div className="detail-field is-amount"><dt>商品原额</dt><dd>{yuan(snapshot.total_cents + snapshot.discount_cents)}</dd></div>
            {snapshot.discount_cents > 0 && <div className="detail-field is-amount"><dt>整单优惠</dt><dd>{yuan(snapshot.discount_cents)}</dd></div>}
            <div className="detail-field is-amount"><dt>商品应收</dt><dd>{yuan(snapshot.total_cents)}</dd></div>
            {(snapshot.freight_cents ?? 0) > 0 && <div className="detail-field is-amount"><dt>运费参考
              <InfoTip label="运费参考说明">仅作参考：按客户商品运费规则计算，写入智邦合同「运费参考」自定义字段，不计入合同金额，也不写入运杂费。</InfoTip>
            </dt><dd>{yuan(snapshot.freight_cents)}</dd></div>}
            {snapshot.freight_mode && <div className="detail-field"><dt>运费承担方式</dt>
              <dd>{snapshot.freight_mode}</dd></div>}
            <div className="detail-field is-amount is-emphasis"><dt>合同金额
              <InfoTip label="金额口径说明">合同金额为应收商品金额，已扣除整单优惠与手工调整；运费参考单独展示，不计入合同金额。</InfoTip></dt>
              <dd>{yuan(snapshot.total_cents)}</dd></div>
            {snapshot.rebate_cents != null && ['pending', 'approved'].includes(order.state) &&
              <div className="detail-field is-amount"><dt>{order.state === 'approved' ? '订单确认返利' : '预计返利'}</dt><dd>{yuan(snapshot.rebate_cents)}</dd></div>}
            {['pending', 'approved'].includes(order.state) &&
              rebateTypes.filter(kind => snapshot.rebate_by_type?.[kind.id] != null).map(kind =>
                <div className="detail-field is-amount" key={kind.id}><dt>{kind.name}</dt><dd>{yuan(snapshot.rebate_by_type[kind.id])}</dd></div>)}
          </dl>
        </section>
        {hasDeliveryInfo && <section className="detail-group">
          <h3 className="detail-group-title">交付信息</h3>
          <dl className="detail-fields">
            {snapshot.header.recipient && <div className="detail-field"><dt>收货人</dt><dd>{snapshot.header.recipient}</dd></div>}
            {snapshot.header.recipient_phone && <div className="detail-field"><dt>收货电话</dt><dd>{snapshot.header.recipient_phone}</dd></div>}
            {snapshot.delivery_method && <div className="detail-field"><dt>交付方式</dt><dd>{deliveryMethods[snapshot.delivery_method]}</dd></div>}
            {snapshot.logistics_company && <div className="detail-field"><dt>物流公司</dt><dd>{snapshot.logistics_company}</dd></div>}
            {snapshot.address && <div className="detail-field is-wide"><dt>收货地址</dt><dd>{snapshot.address}</dd></div>}
          </dl>
        </section>}
        {identity.staff && contractMeta && <section className="detail-group">
          <h3 className="detail-group-title">智邦合同信息</h3>
          <dl className="detail-fields">
            <div className="detail-field"><dt>智邦合同</dt>
              <dd>{contractMeta === 'uncertain'
                ? <Tooltip content="已提交智邦合同，回查暂未确认；可在下方“回查智邦合同”重新核对。" align="start">
                  <span className="contract-flag" tabIndex={0}>写入结果待确认</span></Tooltip>
                : contractMeta === 'pending' ? '待关联' : contractMeta}</dd></div>
            {order.zhibang_id && <div className="detail-field"><dt>智邦内部 ID</dt><dd>{order.zhibang_id} · 已核对</dd></div>}
          </dl>
        </section>}
      </div>
      <div className="table-scroll" role="region" aria-label="订单商品明细" tabIndex={0}>
        <table><thead><tr><th scope="col">商品</th><th scope="col">型号</th><th scope="col">类型</th>
          <th scope="col">业务类型</th>
          <th scope="col" className="numeric">数量</th>
          <th scope="col" className="numeric">成交单价</th><th scope="col" className="numeric">整单优惠</th>
          <th scope="col" className="numeric">行应收</th>
          {(snapshot.freight_cents ?? 0) > 0 && <th scope="col" className="numeric">行运费</th>}
          <th scope="col">备注</th><th scope="col">积分</th>
          {identity.staff && <th scope="col">赠送政策</th>}</tr></thead>
        <tbody>{snapshot.lines.map((line, index) => <tr key={index}><td><strong>{line.name}</strong><small>{line.code}</small></td>
          <td>{line.model || '—'}</td>
          <td>{line.gift ? <span className="badge approved">{giftOriginLabel(line)}</span> : '销售'}</td>
          <td>{identity.staff ? snapshotLineBusinessType(line, businessTypeConfig) : '—'}</td>
          <td className="numeric">{line.quantity} {line.unit}</td>
          <td className="numeric">{yuan(line.price_cents)}</td><td className="numeric">{yuan(line.discount_cents)}</td>
          <td className="numeric">{yuan(line.price_cents * line.quantity - line.discount_cents)}</td>
          {(snapshot.freight_cents ?? 0) > 0 && <td className="numeric">{yuan(line.freight_cents ?? 0)}</td>}
          <td>{line.line_origin === 'rule_gift' && line.policy === '搭赠' && line.note === '搭赠｜搭赠' ? '搭赠' : line.note || '—'}</td><td>{line.points || 0}</td>
          {identity.staff && <td>{line.policy ?? '—'}</td>}</tr>)}</tbody></table></div>
      {order.remark && <p className="inline-alert">备注 · {order.remark}</p>}
      {identity.staff && value.events?.length > 0 && <details className="order-events">
        <summary>处理记录</summary>
        <ul>{value.events.map((event, index) => <li key={index}>
          {event.time.slice(0, 19).replace('T', ' ')} · {event.actor} · {status[event.action]}
        </li>)}</ul>
      </details>}
      {identity.staff && snapshot.manual_terms && <p className="inline-alert">手工调价／手工赠送审批原因 · {snapshot.manual_terms.reason}</p>}
      {!dialog && actions}
      {!dialog && returnedBlockedAlert}
      {!dialog && noticeLine}
    </section>
  const contractSection = order.state === 'pending' && identity.staff && can_manage_contract && identity.can_lookup_contract ? <section className={dialog ? 'order-dialog-section' : 'card'}>
    <button className="button secondary" disabled={busy} onClick={() => perform('contract-lookup')}>核对原合同</button>
    <p className="muted">只查询合同，不会提交或批准订单。结果不明时请联系财务，不要重新开单。</p>
    {lookup && <p className="inline-alert" role="status">{lookup.ownership === 'receipt_bound'
      ? `原合同 ${lookup.number} 的创建回执已核对。${lookup.approval === 'pending' ? '智邦待审批。' : ''}${lookup.shipping === 'address_matches_only' ? '地址相同，保存结果仍未确认。' : ''}请财务核对，订单尚未批准。`
      : lookup.status === 'found'
      ? `查到同号候选合同 ${lookup.number}，尚未证明由本单创建，请财务核对。${lookup.requested_ord ? `查询编号 ${lookup.requested_ord}，详情返回的合同编号 ${lookup.reported_ord ?? '未核实'}，客户编号 ${lookup.reported_customer_id ?? '未核实'}。` : ''}`
      : lookup.status === 'not_found' ? '未查到同号合同，不能据此重发。' : '无法确认合同归属，请财务核对原单。'}</p>}
  </section> : order.state === 'approved' && identity.staff ? <section className={dialog ? 'order-dialog-section' : 'card'}>
    <div className="card-title spread"><h2>智邦合同</h2>
      <InfoTip label="合同字段预览说明">字段预览展示将要提交到智邦的合同报文，可先核对客户、商品明细与返利口径再提交。</InfoTip></div>
      {can_manage_contract && !order.zhibang_number && approvalBlock(identity) &&
        <p className="inline-alert">{approvalBlock(identity)}</p>}
      {shippingContractCreated && !order.zhibang_number &&
        <p className="inline-alert">收货地址状态显示智邦合同已创建，请先回查或人工关联原合同，不要重复提交新增。</p>}
      {canPreview && !preview && value.contract_write_notes?.length > 0 && <p className="inline-alert" role="status">
        {[...new Set(value.contract_write_notes)].join('。')}。金额已在本系统记录，可展开字段预览查看说明。
      </p>}
      <div className="detail-actions">{canPreview && <button className="button secondary" disabled={busy}
        onClick={() => preview ? setPreview(null) : perform('contract-preview')}>{preview ? '收起字段预览' : '查看字段预览'}</button>}
        {identity.can_lookup_contract && <button className="button secondary" disabled={busy}
          onClick={() => perform('contract-lookup')}>回查智邦合同</button>}
        {identity.can_submit_contract && can_manage_contract && !order.zhibang_number && !(shippingContractCreated && !order.contract_submitted) && <button className="button primary" disabled={busy}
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
      {!order.zhibang_number && <p className="muted">智邦待审批时请等待审批结束，再从原入口核对。审批状态无法确认或合同内容已变化时，请联系管理员核对原合同，不要重新开单。</p>}
      {lookup && <p className="inline-alert" role="status">{{
        found: lookup.ownership === 'linked' ? `已关联 ${lookup.number}（内部 ID ${lookup.id}）。` : `查到同号候选合同 ${lookup.number}，请财务核对归属。`,
        not_found: '当前智邦账号未查到编号完全一致的合同。',
        ambiguous: '查到多份同编号合同，请到智邦人工核对。',
        customer_mismatch: '合同客户名称与订单快照不同，请到智邦人工核对。',
        incomplete: '当前结果无法确认是否完整，请到智邦人工核对。',
      }[lookup.status]}</p>}
      {canPreview && preview && <div className="preview">
        <p>订单确认返利 {yuan(preview.local_policy_summary.order_rebate_cents)} · {preview.local_policy_summary.gift_summary}</p>
        {preview.contract_write_notes?.length > 0 && <div className="inline-alert">
          {preview.contract_write_notes.map((note, index) => <p key={index}>{note}</p>)}
        </div>}
        <ContractPreviewTable lines={preview.detail_status} />
        <pre>{JSON.stringify(preview.contract, null, 2)}</pre>
        <small>{preview.pending_verification.join('；')}</small>
      </div>}
    </section> : null
  const fulfillmentSection = order.state === 'approved' ? <Fulfillment useResource={useResource} orderId={id}
    refreshKey={fulfillmentRefresh} staff={identity.staff} /> : null
  if (dialog) return <>
    {dialogHeader(<><span className="order-dialog-number">{order.number}</span><Badge state={order.state} /></>)}
    <div className="order-dialog-body">
      {summarySection}
      {contractSection}
      {fulfillmentSection}
    </div>
    <footer className="order-dialog-foot">
      {returnedBlockedAlert}
      {noticeLine}
      {actions}
    </footer>
  </>
  return <div className="column">
    {summarySection}
    {contractSection}
    {fulfillmentSection}
  </div>
}

export function OrderDialog({ id, identity, onClose, onEditReturned, onRepeat, onShippingSettled }) {
  const ref = useRef(null)
  const closeRef = useRef(onClose)
  const finished = useRef(false)
  closeRef.current = onClose
  useEffect(() => {
    const node = ref.current
    if (!node) return
    if (!node.open) node.showModal()
    const handleClose = () => {
      if (finished.current) return
      finished.current = true
      closeRef.current?.()
    }
    node.addEventListener('close', handleClose)
    const disposeBackdrop = attachDialogBackdropFallback(node)
    return () => {
      node.removeEventListener('close', handleClose)
      disposeBackdrop()
      if (node.open) node.close()
    }
  }, [])
  function requestClose() {
    const node = ref.current
    if (node?.open) node.close()
    else if (!finished.current) {
      finished.current = true
      closeRef.current?.()
    }
  }
  return <dialog className="order-dialog" ref={ref} aria-labelledby="order-dialog-title" closedby="any">
    <OrderDetail id={id} identity={identity} dialog onClose={requestClose} onBack={requestClose} onShippingSettled={onShippingSettled}
      onEditReturned={onEditReturned && (order => {
        if (!canOpenReturnedEditor(order, identity)) return
        requestClose()
        onEditReturned(order)
      })}
      onRepeat={onRepeat && (order => { requestClose(); onRepeat(order) })} />
  </dialog>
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
      await onLogin({ username, password })
      setPassword('')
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
    <p className="app-version sign-in-version">版本 v{APP_VERSION}</p>
  </main>
}

async function authRequest(path, data, { signal } = {}) {
  const response = await fetch('/api/auth/' + path, { signal, method: data === undefined ? 'GET' : 'POST',
    ...(data === undefined ? {} : { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) }) })
  const result = response.status === 204 ? null : await response.json()
  if (!response.ok) throw Object.assign(new Error(result?.error ?? '无法更新登录状态，请重试。'), { status: response.status })
  return result
}

function App() {
  const [controller] = useState(() => createSessionController({
    readSession: ticket => authRequest('session', undefined, ticket),
    login: (credentials, ticket) => authRequest('login', credentials, ticket),
    logout: ticket => authRequest('logout', {}, ticket),
  }))
  sessionController = controller
  const [session, setSession] = useState(controller.getSnapshot)
  useEffect(() => {
    const unsubscribe = controller.subscribe(setSession)
    void controller.bootstrap()
    return unsubscribe
  }, [controller])
  if (session.phase === 'booting') return <main className="sign-in" role="status">正在检查登录状态…</main>
  if (session.phase === 'signingOut') return <main className="sign-in" role="status">
    <section className="card card-body"><h1>正在退出登录</h1><p>{session.notice || '退出完成前不能重新登录。'}</p>
      {session.notice && <button className="button secondary" onClick={controller.logout}>重试退出</button>}</section>
  </main>
  if (!session.identity) return <SignIn notice={session.notice} onLogin={controller.login} />
  return <Workspace key={session.workspaceId} identity={session.identity} signOut={controller.logout}
    notice={session.notice} session={session} onRetryResource={controller.retryResource} />
}

export function Workspace({ identity, signOut, notice, initialPage = null, initialTab = null,
  session = null, onRetryResource = null }) {
  const [page, setPage] = useState(() => resolvePage(initialPage, identity) || defaultPage(identity))
  const [tab, setTab] = useState(initialTab)
  const [orderId, setOrderId] = useState(null)
  const [returned, setReturned] = useState(null)
  const [repeated, setRepeated] = useState(null)
  const [draft, setDraft] = useState(null)
  const [draftInstance, setDraftInstance] = useState(0)
  const [draftOpen, setDraftOpen] = useState(false)
  const [draftActionError, setDraftActionError] = useState('')
  const [draftBusy, setDraftBusy] = useState(false)
  const draftAction = useRef(0)
  const policyGuard = useRef(null)
  const policyImportApi = session && sessionController
    ? createPolicyImportApi({ api, sessionFetch, controller: sessionController, epoch: session.epoch, account: identity.username })
    : api
  const [orderDirty, setOrderDirty] = useState(false)
  const [policyDirty, setPolicyDirty] = useState(false)
  const [policyBusy, setPolicyBusy] = useState(false)
  const [reportRefresh, setReportRefresh] = useState(0)
  const [menuOpen, setMenuOpen] = useState(false)
  const canDraft = canUseDrafts(identity)
  const ownerDrafts = useOwnerDrafts(api, canDraft)
  // 导航、标题、Tab、默认页与挂载都来自 navigation.js 的同一份权限结果。
  const pageKey = resolvePage(page, identity)
  const tabs = pageTabs(pageKey, identity)
  const activeTab = resolveTab(pageKey, tab, identity)
  // 桌面默认展开，沿用旧 key 保存手动选择；移动抽屉的 menuOpen 独立默认关闭。
  const [sidebarCollapsed, setSidebarCollapsed] = useState(initialSidebarCollapsed)
  useEffect(() => { persistSidebarCollapsed(sidebarCollapsed) }, [sidebarCollapsed])
  const toggleSidebar = () => setSidebarCollapsed(previous => !previous)
  const drawer = useRef(null)
  const closeMenuButton = useRef(null)
  const heading = useRef(null)
  const closeMenu = useCallback(() => {
    drawer.current?.close()
    setMenuOpen(false)
  }, [])

  const groups = visibleNavigationItems(identity)
  // 客户角色才使用「商品订购 / 我的订单」文案；审核 / 财务按员工视角使用默认导航文案。
  const isCustomer = identity.role ? identity.role === 'customer' : !identity.staff
  const labels = isCustomer ? { new: '商品订购', orders: '我的订单' } : {}
  const workspaceLabel = { admin: '管理工作台', review_finance: '审核工作台', staff: '销售工作台',
    customer: '客户订货' }[identity.role] ?? (identity.staff ? '销售工作台' : '客户订货')
  const editorTitle = draft ? '继续编辑草稿' : repeated ? (identity.staff ? '复制开单' : '再次订购')
    : returned ? '修改退回订单' : null
  const title = editorTitle ?? pageTitle(pageKey, identity, activeTab)
  const previousTitle = useRef(title)
  const previousPage = useRef(pageKey)

  // 页面失权或被回退时清空编辑上下文，避免旧内容继续挂在无权页面上。
  useEffect(() => {
    if (page === pageKey) return
    setPage(pageKey)
    setOrderId(null); setReturned(null); setRepeated(null); setDraft(null)
    setOrderDirty(false)
  }, [page, pageKey])
  // 只有声明了 Tab 的合并页才把零可用 Tab 视为父页失权；普通页零 Tab 是正常状态，
  // 由 resolvePage 统一做页面级权限回退。
  useEffect(() => {
    if (pageDeclaresTabs(pageKey) && tabs.length === 0) setPage(defaultPage(identity))
  }, [pageKey, tabs.length, identity])
  // 身份权限变化时同步收口编辑模式与草稿箱，避免旧弹窗继续使用已失权动作。
  useEffect(() => {
    if (!canDraft && draftOpen) setDraftOpen(false)
    if (!identity.can_open_order && (returned || repeated || draft)) {
      setOrderId(null); setReturned(null); setRepeated(null); setDraft(null)
      setOrderDirty(false)
    }
  }, [identity.can_open_order, identity.staff, canDraft, draftOpen, returned, repeated, draft])
  useEffect(() => {
    if (previousTitle.current === title) return
    previousTitle.current = title
    heading.current?.focus()
  }, [title])
  // 换页时把焦点移到新页面标题，键盘用户不会停在旧页面留下的控件上。
  useEffect(() => {
    if (previousPage.current === pageKey) return
    previousPage.current = pageKey
    heading.current?.focus()
  }, [pageKey])
  useEffect(() => {
    const desktop = window.matchMedia('(min-width: 48rem)')
    const closeOnDesktop = event => { if (event.matches) closeMenu() }
    desktop.addEventListener('change', closeOnDesktop)
    return () => desktop.removeEventListener('change', closeOnDesktop)
  }, [closeMenu])
  useEffect(() => {
    if (!menuOpen) return
    const root = document.scrollingElement
    const scrollbarWidth = window.innerWidth - root.clientWidth
    root.style.setProperty('--mobile-menu-scrollbar', `${scrollbarWidth}px`)
    root.classList.add('mobile-menu-scroll-locked')
    return () => {
      root.classList.remove('mobile-menu-scroll-locked')
      root.style.removeProperty('--mobile-menu-scrollbar')
    }
  }, [menuOpen])
  function openMenu() {
    drawer.current.showModal()
    closeMenuButton.current.focus({ preventScroll: true })
    setMenuOpen(true)
  }

  function invalidateDraftActions() {
    draftAction.current += 1
    setDraftBusy(false)
  }
  function leaveOrderContext() {
    invalidateDraftActions()
    setOrderId(null); setReturned(null); setRepeated(null); setDraft(null); setOrderDirty(false)
    setPolicyDirty(false); setPolicyBusy(false)
  }
  function cancelOrderContext() {
    if (orderDirty && !window.confirm('当前开单内容尚未保存，退出会丢弃这些输入，确定继续？')) return
    leaveOrderContext()
  }
  function confirmLeave() {
    if (!orderDirty) return true
    return window.confirm('当前开单内容尚未保存，离开会丢弃这些输入，确定继续？')
  }
  const go = next => {
    const target = resolvePage(next, identity)
    if (policyBusy || draftBusy) return
    // 点当前侧栏只保留当前视图；只有正处在草稿/退回/复制编辑里时才允许退出。
    if (target === pageKey && !(returned || repeated || draft)) return
    if (!confirmLeave()) return
    if (pageKey === 'policies' && target !== 'policies' && !policyGuard.current?.canLeave('离开页面')) return
    invalidateDraftActions()
    setPage(target); setTab(null); leaveOrderContext()
  }
  const open = id => setOrderId(id)
  function changeTab(next) {
    if (policyBusy || draftBusy) return
    if (pageKey === 'policies' && !policyGuard.current?.canLeave('切换页签')) return
    setTab(next)
    setPolicyDirty(false)
    setReportRefresh(value => value + 1)
  }

  async function continueDraft(entry) {
    if (draftBusy) return
    if (orderDirty && !window.confirm('当前开单内容尚未保存，打开草稿会替换这些输入，确定继续？')) return
    const token = ++draftAction.current
    setDraftActionError('')
    setDraftBusy(true)
    try {
      const latest = await api('/order-drafts/' + entry.id)
      if (token !== draftAction.current) return
      setPage('new'); setTab(null)
      setOrderId(null); setReturned(null); setRepeated(null)
      // 每次恢复都用新的编辑实例：即使同一草稿再次打开，也用最新 GET 的 revision 与内容重建表单。
      setDraft(latest)
      setDraftInstance(value => value + 1)
      setDraftOpen(false)
      setOrderDirty(false)
    } catch (err) {
      if (token === draftAction.current) setDraftActionError(err.message)
      ownerDrafts.refresh()
    } finally {
      if (token === draftAction.current) setDraftBusy(false)
    }
  }
  async function removeDraft(entry) {
    if (draftBusy) return
    if (!window.confirm('作废这份草稿？')) return
    const token = ++draftAction.current
    setDraftActionError('')
    setDraftBusy(true)
    try {
      await api('/order-drafts/' + entry.id + '/' + entry.revision, undefined, 'DELETE')
      ownerDrafts.refresh()
    } catch (err) {
      if (token === draftAction.current) setDraftActionError(err.message)
      ownerDrafts.refresh()
    } finally {
      if (token === draftAction.current) setDraftBusy(false)
    }
  }

  const editorMode = returned ? 'returned' : repeated ? 'repeated' : draft ? 'draft' : pageKey === 'new' ? 'new' : null
  const orderContextActive = Boolean(returned || repeated || draft)
  const businessTypeConfig = resolveBusinessTypeConfig(identity)
  const commonEditor = {
    canManual: identity.can_use_manual_terms,
    canReadStaffOptions: Boolean(identity.staff),
    canSubmitContract: identity.can_submit_contract,
    username: identity.username,
    normalBusinessType: businessTypeConfig.normalType,
    giftBusinessType: businessTypeConfig.giftType,
    onDraftChanged: ownerDrafts.refresh,
    onDirtyChange: setOrderDirty,
  }

  const resourceKey = pageKey === 'policies' ? 'policies' : pageKey === 'system' ? activeTab
    : pageKey === 'reports' ? activeTab : null
  const denial = session?.resources?.[resourceKey]
  const retryRevision = denial?.revision ?? 0
  const protectedResource = useCallback((path, key = 0, timeout = 0, options = {}) =>
    useResource(path, key + retryRevision, timeout, options), [retryRevision])
  return <div className={workspaceClass(sidebarCollapsed)}>
    <a className="skip-link" href="#page-title">跳到主要内容</a>
    <aside className="sidebar" id="workspace-nav-panel">
      <Brand collapsed={sidebarCollapsed} onToggle={toggleSidebar} />
      <WorkspaceNav items={groups} page={pageKey} labels={labels} collapsed={sidebarCollapsed} onNavigate={go} />
      <WorkspaceHelpLink page={pageKey} collapsed={sidebarCollapsed} onNavigate={go} />
    </aside>
    <dialog id="workspace-menu" className="mobile-menu" aria-label="工作台导航" ref={drawer}
      onCancel={() => setMenuOpen(false)}
      onClick={event => { if (event.target === event.currentTarget) closeMenu() }}>
      <div className="mobile-menu-content">
        <div className="mobile-menu-header"><Brand />
          <button type="button" className="icon-button nav-toggle" ref={closeMenuButton}
            aria-label="关闭导航" onClick={closeMenu}><Icon name="close" /></button>
        </div>
        <WorkspaceNav items={groups} page={pageKey} labels={labels} onNavigate={next => {
          closeMenu()
          go(next)
        }} />
        <WorkspaceHelpLink page={pageKey} onNavigate={next => { closeMenu(); go(next) }} />
      </div>
    </dialog>
    <div className="workspace-body">
      <header className="top">
        <button type="button" className="icon-button nav-toggle menu-toggle" aria-label="打开导航"
          aria-controls="workspace-menu" aria-expanded={menuOpen} onClick={openMenu}><Icon name="menu" /></button>
        <SidebarToggle collapsed={sidebarCollapsed} onToggle={toggleSidebar} />
        <strong className="workspace-label">{workspaceLabel}</strong>
        <div className="session-controls"><span className="session-icon"><Icon name="user" /></span>
          <span className="session-name" title={identity.username}>{identity.username}</span>
          <button className="button secondary" onClick={signOut}>退出登录</button></div>
      </header>
      <main className={"content" + (pageKey === 'orders' ? ' orders-page' : '')}>
        {notice && <p className="inline-alert error" role="alert">{notice}</p>}
        <div className="page-header"><h1 ref={heading} id="page-title" tabIndex={-1}>{title}</h1>
          {canDraft && pageKey === 'new' && <button type="button" className="button secondary draft-box-trigger"
            aria-haspopup="dialog" onClick={() => { invalidateDraftActions(); setDraftActionError(''); setDraftOpen(true); ownerDrafts.refresh() }}>
            <Icon name="draft" />{draftCountText(ownerDrafts.count)}
          </button>}
          {identity.can_open_order && pageKey !== 'new' && pageKey !== 'orders' &&
            <button className="button primary" onClick={() => go('new')}><Icon name="plus" />{labels.new ?? '开销售单'}</button>}
        </div>
        <div className="sensitive-region">
        {denial?.blocked && <section className="card card-body sensitive-mask" role="alert" aria-busy={denial.status === 'checking'}>
          <h2>当前区域暂不可用</h2>
          <p>{denial.status === 'checking' ? '正在核对账号最新权限；编辑输入仍保留。' : denial.error}</p>
          <button type="button" className="button secondary" disabled={denial.status === 'checking'}
            onClick={() => onRetryResource?.(resourceKey)}>重新核对并重试</button>
        </section>}
        <div inert={denial?.blocked ? '' : undefined} aria-hidden={denial?.blocked || undefined}
          className={'page-panels' + (denial?.blocked ? ' sensitive-obscured' : '')}>
          {tabs.length > 1 && pageKey !== 'policies' && <Tabs tabs={tabs} value={activeTab}
            onChange={changeTab} label={pageLabel(pageKey, identity)} idPrefix={pageKey}
            activateOnFocus={false} />}
          {pageKey === 'new' && editorMode === 'new' && <OrderEditor key="new-order" customerId={identity.customer_id}
            canDraft={canDraft} {...commonEditor}
            onSaved={saved => { setOrderDirty(false); setPage('orders'); open(saved.order.id) }} />}
          {editorMode === 'returned' && <OrderEditor key={'returned-' + returned.order.return_revision}
            returned={returned} customerId={identity.customer_id} {...commonEditor}
            onCancel={cancelOrderContext} onSaved={() => {
              setOrderDirty(false); leaveOrderContext(); setReportRefresh(value => value + 1)
            }} />}
          {editorMode === 'repeated' && <OrderEditor key={'repeated-' + repeated.order.id}
            repeated={repeated} customerId={identity.customer_id} canDraft={canDraft} {...commonEditor}
            onCancel={cancelOrderContext} onSaved={saved => {
              setOrderDirty(false); leaveOrderContext(); setPage('orders'); setOrderId(saved.order.id)
            }} />}
          {editorMode === 'draft' && <OrderEditor key={draftEditorKey(draft, draftInstance)}
            draftEntry={draft} canDraft={canDraft} {...commonEditor}
            onCancel={cancelOrderContext} onSaved={saved => {
              setOrderDirty(false); leaveOrderContext(); setPage('orders'); setOrderId(saved.order.id)
            }} />}
          {orderId && !returned && !repeated && !draft && <OrderDialog key={orderId} id={orderId} identity={identity}
            onShippingSettled={() => setReportRefresh(value => value + 1)}
            onEditReturned={identity.can_open_order ? order => {
              if (!canOpenReturnedEditor(order, identity)) {
                setNotice(RETURNED_PRIVILEGE_BLOCKED_MESSAGE)
                return
              }
              setOrderId(null)
              setReturned(order)
            } : undefined}
            onRepeat={identity.can_open_order ? order => { setOrderId(null); setRepeated(order) } : undefined}
            onClose={() => { setOrderId(null); setReportRefresh(value => value + 1) }} />}
          {!orderContextActive && pageKey === 'orders' && <OrderList onOpen={open} refreshKey={reportRefresh} identity={identity} />}
          {!orderContextActive && pageKey === 'price-schemes' && <PriceSchemes identity={identity} useResource={useResource} api={api} />}
          {!orderContextActive && pageKey === 'reports' && activeTab && (tabs.length > 1
            ? <div role="tabpanel" id={'reports-panel-' + activeTab}
              aria-labelledby={'reports-tab-' + activeTab}>
              <ReportPage key={activeTab} page={activeTab} onOpen={open} retryRevision={retryRevision}
                refreshKey={reportRefresh} canExportMonthEnd={identity.can_view_rebates} />
            </div>
            : <ReportPage key={activeTab} page={activeTab} onOpen={open} retryRevision={retryRevision}
              refreshKey={reportRefresh} canExportMonthEnd={identity.can_view_rebates} />)}
          {!orderContextActive && pageKey === 'policies' && activeTab && <CustomerPoliciesPage tab={activeTab}
            onTabChange={next => { setTab(next); setPolicyDirty(false); setReportRefresh(value => value + 1) }}
            onPolicyDirtyChange={setPolicyDirty} onPolicyBusyChange={setPolicyBusy}
            registerPolicyGuard={guard => { policyGuard.current = guard }}
            retryRevision={retryRevision} useResource={protectedResource} api={api} importApi={policyImportApi}
            sessionFetch={sessionFetch} identity={identity} />}
          {!orderContextActive && pageKey === 'system' && activeTab === 'personnel' && (tabs.length > 1
            ? <div role="tabpanel" id="system-panel-personnel" aria-labelledby="system-tab-personnel">
              <PersonnelPage api={api} useResource={protectedResource} identity={identity} />
            </div>
            : <PersonnelPage api={api} useResource={protectedResource} identity={identity} />)}
          {!orderContextActive && pageKey === 'system' && activeTab === 'settings' && (tabs.length > 1
            ? <div role="tabpanel" id="system-panel-settings" aria-labelledby="system-tab-settings">
              <ZhibangSettings useResource={protectedResource} api={api} />
            </div>
            : <ZhibangSettings useResource={protectedResource} api={api} />)}
          {pageKey === 'help' && <HelpManual identity={identity} sessionEpoch={session?.epoch} request={manualRequest} />}
        </div></div>
        <footer className="app-footer">
          <span>原点销售开单</span>
          <span className="app-version">版本 v{APP_VERSION}</span>
        </footer>
      </main>
    </div>
    <DraftBox open={draftOpen && canDraft} count={ownerDrafts.count} drafts={ownerDrafts.drafts}
      error={ownerDrafts.error} loading={ownerDrafts.loading} actionError={draftActionError}
      busy={ownerDrafts.loading || draftBusy}
      onRetry={() => { setDraftActionError(''); ownerDrafts.refresh() }}
      onContinue={continueDraft} onDelete={removeDraft} onClose={() => {
        invalidateDraftActions(); setDraftOpen(false)
      }} />
  </div>
}

// 浏览器入口；单测/SSR 直接 import 本模块时不挂载，只取导出的组件。
if (typeof document !== 'undefined' && document.getElementById('root')) {
  createRoot(document.getElementById('root')).render(<App />)
}
