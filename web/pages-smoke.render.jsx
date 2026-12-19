import React from 'react'
import { renderToString } from 'react-dom/server'
import { PriceSchemes, buildSchemeQuery } from './src/price-schemes.jsx'
import { PersonnelPage } from './src/personnel.jsx'
import { PolicyImport } from './src/policy-import.jsx'
import { CustomerPolicyImportReview, PolicyImportIssues, PolicyImportReview } from './src/policy-import-review.jsx'
export { combinedReviewRows } from './src/policy-import-review.jsx'
import { ZhibangSettings, connectionTestText } from './src/zhibang-settings.jsx'
import { OrderLinesTable } from './src/order-lines-table.jsx'
import { OrderEditor, Workspace } from './src/main.jsx'
export { resourceErrorMessage } from './src/main.jsx'
import { FALLBACK_BUSINESS_TYPES } from './src/line-business-types.js'
import { AddLineDialog } from './src/order-line-dialog.jsx'
import { Brand, SidebarToggle, WorkspaceHelpLink, WorkspaceNav } from './src/sidebar-nav.jsx'
import { defaultPage, pageDeclaresTabs, pageTabs, pageTitle, resolvePage, resolveTab,
  visibleNavigationItems } from './src/navigation.js'
import { DraftBox, DraftList, draftEditorKey, draftCountText, draftBoxSummary } from './src/draft-box.jsx'
import { CustomerPoliciesPage, ProductPolicyDetails, PolicyGridRow, GeneralPolicyPanel, RebateLinesEditor, GiftPolicySection, FreightPolicySection, PolicySourceSummary, AllProductsRebateEditor, buildPolicyPayload, applyRebateResponse, policyPathError, conflictDiffText, customerPolicyEntries, giftFormFromRule, giftSignature, parseMoneyCents, rebateCoordinate, rebateDraftFromRule, blankRebateDraft, ruleStateText, validateRebateDraft,
  duplicateRebateCoordinates, policyConflictItems, nextRebateRowKey, POLICY_TABS } from './src/customer-policies.jsx'
import { CustomerPolicyOverview, PolicyOverviewDetailDialog } from './src/customer-policy-overview.jsx'
import { initialSidebarCollapsed, workspaceClass } from './src/sidebar-state.js'
import { createSingleFlight } from './src/session-refresh.js'
import { createPolicyActionGuard, createPolicyState, diffPolicy, persistedRebateRule, rebateForm } from './src/policy-editor-state.js'
import { ManualTermsSummary } from './src/manual-summary.jsx'
import { OrderEntryHelp } from './src/order-entry-help.jsx'
import { HelpManual, ManualContent, ManualImagePreview } from './src/help-manual.jsx'
import { ShippingAddressPicker, ShippingStatusPanel, ShippingStatusText } from './src/shipping-address.jsx'
import { shippingStatusMeta } from './src/shipping-selection.js'

export const renderHelpManual = (identity, initialTopicId, catalog) => renderToString(<ManualContent
  identity={identity} initialTopicId={initialTopicId} catalog={catalog} />)
export const renderManualLoading = identity => renderToString(<HelpManual identity={identity} />)
export const renderManualImagePreview = (step, catalog) => renderToString(<ManualImagePreview
  step={step ?? { title: '查看操作画面', image: { stem: 'gift-split-01-entry', alt: '操作画面', width: 1440, height: 900 } }}
  catalog={catalog} onClose={() => {}} />)

import { OrderSnapshotLines } from './src/order-snapshot-lines.jsx'
import { ContractPreviewTable } from './src/contract-preview-table.jsx'
import { ContractDetailChips } from './src/order-lines-table.jsx'
export const renderContractPreviewTable = lines => renderToString(<ContractPreviewTable lines={lines} />)
export const renderContractDetailChips = detail => renderToString(<ContractDetailChips detail={detail} />)
export const renderOrderSnapshotLines = (snapshot, staff = true) => renderToString(<OrderSnapshotLines snapshot={snapshot} staff={staff} />)

export const renderOrderEntryHelp = () => renderToString(<OrderEntryHelp onClose={() => {}} />)
export const renderCompactManualSummary = () => renderToString(<ManualTermsSummary compact
  value={{ prices: [{ product_id: 1, price_cents: 100 }], gifts: [], reason: '演示调整' }} onChange={() => {}} />)

const shippingSampleAddresses = [
  { address_id: 'sa_001', address_version: 'v1_001', is_default: true, recipient: '合成收件人甲',
    mobile: '13800000000', phone: null, address: '合成省合成市合成路 1 号', postal_code: '000000' },
  { address_id: 'sa_002', address_version: 'v1_002', is_default: false, recipient: '合成收件人乙',
    mobile: null, phone: '0512-00000000', address: '合成省合成市合成路 2 号', postal_code: '000001' },
]

export function renderShippingAddressPicker({ addresses = shippingSampleAddresses, selection = null,
  writeEnabled = true, status = {}, historical = null, ...props } = {}) {
  return renderToString(<ShippingAddressPicker addresses={addresses} selection={selection}
    status={status} writeEnabled={writeEnabled} historical={historical} {...props} />)
}

export function renderShippingStatusPanel({ view, staff = true, orderNumber = 'SO-SHIP-0001', busy = false } = {}) {
  return renderToString(<ShippingStatusPanel meta={shippingStatusMeta(view, { staff })}
    orderNumber={orderNumber} busy={busy} onReconcile={() => {}} />)
}

export function renderShippingStatusText({ view, staff = true } = {}) {
  return renderToString(<ShippingStatusText meta={shippingStatusMeta(view, { staff })} />)
}
import { FreightManagement } from './src/freight-management.jsx'
import { RebateRulesPage, GiftRulesPage, RebateCustomerDialog, GiftCustomerDialog, GiftAllDialog, LoadError } from './src/rebate-gift-rules.jsx'
// 拆分纯函数供单测直接断言；显式 re-export 防止 esbuild tree-shake 掉未在页面里使用的导入。
export { tierToForm, tierPayload, splitToForm, splitPayload, giftSplitTotal, giftSplitBrief,
  giftSplitTypesState, validateGiftForm, giftSplitEnabledSubmitError, giftSubmitTiers } from './src/rebate-gift-rules.jsx'
import { FreightImportDialog, FreightImportPreview } from './src/freight-import.jsx'

const identity = { role: 'admin', staff: true, customer_id: null }
const api = async () => ({})
const okResource = value => () => ({ value, error: null, refresh: () => {} })
const failedResource = () => ({ value: null, error: '智邦返回 HTTP 错误', refresh: () => {} })
const schemePage = rows => ({ rows, total: rows.length, page: 1, page_size: 50, refreshed_at: '2026-12-03T22:00:00Z' })

const sampleRow = {
  row_key: '1:0:1', scheme_id: 1, scheme_title: '年度协议', customer_id: 1,
  customer_name: '禾川商贸（模拟）', customer_code: 'C001', product_id: 1,
  product_name: '模拟商品1', product_code: 'P001', product_model: 'M1',
  unit_id: 7, unit_name: '盒', price: '12345.67', price_cents: 1234567,
  order_index: 0, ladder_price: null, effect_from: '2026-01-01', effect_to: '2026-12-31',
  refreshed_at: '2026-12-03T22:00:00Z',
}
const failedRow = { ...sampleRow, row_key: '1:1:2', product_name: '模拟商品2', price: 'abc', price_cents: null, parse_error: '价格「abc」不是有效的十进制数，无法换算为分' }

export function renderPriceSchemesData() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={okResource(schemePage([sampleRow, failedRow]))} />)
}

export function renderPriceSchemesEmpty() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={okResource(schemePage([]))} />)
}

export function renderPriceSchemesError() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={failedResource} />)
}

export function renderPriceSchemesDemo() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={okResource({ demo: true, rows: [], total: 0, page: 1, page_size: 50, refreshed_at: null })} />)
}

export function renderPriceSchemesStaff() {
  return renderToString(<PriceSchemes identity={{ role: 'staff', staff: true }} api={api} useResource={okResource(schemePage([sampleRow]))} />)
}

export { buildSchemeQuery }

export function renderPersonnel() {
  return renderToString(<PersonnelPage identity={identity} api={api} useResource={okResource([])} />)
}

export { importRequestError } from './src/policy-import.jsx'

export function renderPolicyImport(kind = 'product', props = {}) {
  return renderToString(<PolicyImport kind={kind} api={api} {...props} />)
}

export function renderPolicyImportReview(preview, unit) {
  return renderToString(<PolicyImportReview preview={preview} unit={unit} />)
}

export function renderZhibangSettings() {
  return renderToString(<ZhibangSettings api={api} useResource={okResource({ environment: {}, overrides: {} })} />)
}

// 连接测试结果文案在 SSR 中不会出现（初始为 null），单独导出供冒烟断言三种结果。
export function zhibangTestText(testResult) {
  return connectionTestText(testResult)
}

// ---------- Issue #14：明细主表精简 + 行内展开 + 添加商品弹窗 ----------
const lineProduct = { id: 1, name: '餐盒 A', code: 'P001', model: '500ml', unit: '箱',
  units: [{ unit_id: 1, name: '箱', price_cents: 12345 }, { unit_id: 2, name: '个', price_cents: 1300 }],
  minimum_quantity: 1, quantity_multiple: 1 }
const lineDetail = { configured: true, business_type: '正常', gift_flag: '否', rebate_unit_cents: 1840,
  rebate_total_cents: 18400, freight_unit_cents: 120, freight_total_cents: 1200,
  freight_pay_mode: '客户承担客户自付', logistics_company: '顺丰' }
const lineQuote = { lines: [
  { product_id: 1, gift: false, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10,
    price_cents: 12345, price_source: 'scheme', policy: null, contract_detail: lineDetail },
  { product_id: 2, gift: true, rule_source: 'rule', name: '赠品勺', code: 'G001', unit: '个', quantity: 2, policy: '满 10 箱赠 2 个',
    contract_detail: { ...lineDetail, business_type: '赠送', gift_flag: '是',
      rebate_unit_cents: null, rebate_total_cents: null, freight_total_cents: 0 } },
] }
const lineItems = [{ product_id: 1, product: lineProduct, quantity: 10, unit_id: 1, note: '', points: 0 }]

export function renderOrderLinesCompact() {
  return renderToString(<OrderLinesTable items={lineItems} quote={lineQuote} quoteReady quoteStatus="ready"
    expandedLines={{ 'row-0': true }} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesError() {
  return renderToString(<OrderLinesTable items={lineItems} quote={lineQuote} quoteReady quoteStatus="ready"
    lineErrorsByRow={new Map([['row-0', { index: 0, code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' }]])}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesItemGift() {
  const giftItem = { ...lineItems[0], business_type: '赠送', row_key: 'gift-row' }
  const giftQuote = { lines: [{ product_id: 1, row_key: 'gift-row', gift: true, name: '餐盒 A',
    code: 'P001', unit: '箱', quantity: 10, price_cents: 0, policy: null,
    contract_detail: { ...lineDetail, business_type: '赠送', freight_total_cents: 1200 } }] }
  return renderToString(<OrderLinesTable canManual items={[giftItem]} quote={giftQuote} quoteReady quoteStatus="ready"
    expandedLines={{ 'gift-row': true }} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesGiftDetail() {
  return renderToString(<OrderLinesTable items={lineItems} quote={lineQuote} quoteReady quoteStatus="ready"
    expandedLines={{ 'gift-2--0': true }} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// 混仓/混货位合量触发的自动赠品：出库归属不唯一时必须显式选择，不能默认扣首行库存。
export function renderOrderLinesMixedWarehouseGift({ assigned = false, giftDetail = null, items = lineItems, expandedLines = { 'gift-4-row-0': true } } = {}) {
  const giftLine = { product_id: 4, gift: true, rule_source: 'rule', line_origin: 'rule_gift',
    name: '自动赠品盘', code: 'G002', unit: '个', quantity: 1, policy: '满 10 件赠 1 个',
    row_key: 'gift-4-row-0', requires_gift_assignment: !assigned, source_row_keys: ['row-1', 'row-2'],
    ...(assigned ? { warehouse: giftDetail?.warehouse ?? '一仓' } : {}),
    contract_detail: { ...lineDetail, business_type: '赠送', gift_flag: '是',
      rebate_unit_cents: null, rebate_total_cents: null, freight_total_cents: 60 } }
  const quote = { lines: [lineQuote.lines[0], giftLine] }
  const giftDetails = giftDetail
    ? [{ row_key: 'gift-4-row-0', warehouse: '', storage_location: '', outbound_method: '', ...giftDetail }]
    : assigned
    ? [{ row_key: 'gift-4-row-0', warehouse: '一仓', storage_location: '', outbound_method: '' }]
    : []
  return renderToString(<OrderLinesTable canManual items={items} quote={quote} quoteReady quoteStatus="ready"
    giftDetails={giftDetails} expandedLines={expandedLines} onClearAllGiftDetails={() => {}}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// 试算失败（quoteReady=false 且该行有 line_error）：展开区不能逐项显示「未配置」。
export function renderOrderLinesQuoteFailed() {
  return renderToString(<OrderLinesTable items={lineItems} quote={null} quoteReady={false} quoteStatus="error"
    lineErrorsByRow={new Map([['row-0', { index: 0, code: 'quantity_rule', message: '餐盒 A 起订 2 箱，订购数量须为 2 的倍数' }]])}
    expandedLines={{ 'row-0': true }} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// Issue #16 方案 B：试算 200 但一行未计价——合法行照常给价，失败行显示「待修复」，
// 全部销售行都失败时搭赠区给占位而不是整块消失。
const partialItems = [
  { product_id: 1, product: lineProduct, quantity: 10, unit_id: 1, note: '', points: 0 },
  { product_id: 2, product: { ...lineProduct, id: 2, name: '餐盒 B', code: 'P002' }, quantity: 1, unit_id: 2,
    note: '', points: 0, row_key: 'row-b' },
]

export function renderOrderLinesPartial() {
  const quote = {
    lines: [lineQuote.lines[0]],
    total_cents: 123450,
    line_errors: [{ index: 1, product_id: 2, code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' }],
  }
  return renderToString(<OrderLinesTable items={partialItems} quote={quote} quoteReady quoteStatus="ready"
    lineErrorsByRow={new Map([['row-b', { index: 1, code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' }]])}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// #16 复审 P2-1：自动搭赠先试算成功、再因整单优惠超限失败时，搭赠区保留占位。
export function renderOrderLinesAutoGiftQuoteError() {
  return renderToString(<OrderLinesTable items={partialItems} quote={null} quoteReady={false} quoteStatus="error"
    lastGiftCount={2} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesAllUnpriced() {
  const quote = {
    lines: [],
    total_cents: 0,
    line_errors: partialItems.map((item, index) => ({ index, product_id: item.product_id,
      code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' })),
  }
  return renderToString(<OrderLinesTable items={partialItems} quote={quote} quoteReady quoteStatus="ready"
    lineErrorsByRow={new Map(partialItems.map((item, index) => [item.row_key ?? 'row-' + index,
      { code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' }]))}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// 第四轮复审 P2：同商品一行数量非法、另一条赠品合法，错误只能贴到失败行，
// 有效赠品行仍显示搭赠和合同明细。
export function renderOrderLinesSameProductPartialError() {
  const sameItems = [
    { product_id: 1, product: lineProduct, quantity: 0, unit_id: 1, note: '', points: 0,
      row_key: 'bad-normal' },
    { product_id: 1, product: lineProduct, quantity: 3, unit_id: 1, note: '', points: 0,
      row_key: 'good-gift', business_type: '赠送' },
  ]
  const quote = {
    lines: [{ product_id: 1, row_key: 'good-gift', gift: true, name: '餐盒 A', code: 'P001',
      unit: '箱', quantity: 3, price_cents: 0, policy: null,
      contract_detail: { ...lineDetail, business_type: '赠送', rebate_unit_cents: null,
        rebate_total_cents: null, freight_unit_cents: 120, freight_total_cents: 360 } }],
    total_cents: 0,
    line_errors: [{ index: 0, product_id: 1, code: 'quantity_invalid', message: '数量须大于 0' }],
  }
  return renderToString(<OrderLinesTable items={sameItems} quote={quote} quoteReady quoteStatus="ready"
    lineErrorsByRow={new Map([['bad-normal', { code: 'quantity_invalid', message: '数量须大于 0' }]])}
    expandedLines={{ 'good-gift': true }} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// 复制开单：真正从 OrderEditor 的 repeated 入口恢复快照行与手工搭赠（含业务类型）。
export function renderOrderEditorCopy() {
  const repeated = {
    order: { id: 9, number: 'SO-20261208-0001', customer_id: 1, remark: '复制测试' },
    snapshot: {
      customer_name: '禾川商贸（模拟）',
      address: '测试地址',
      delivery_method: 'delivery',
      freight_mode: '公司承担公司自付',
      header: { salesperson: '张三', business_type: '正常' },
      lines: [
        { product_id: 1, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10,
          price_cents: 12345, unit_id: 1, business_type: '正常', gift: false, note: '', points: 0,
          units: [{ unit_id: 1, name: '箱', price_cents: 12345 }] },
        { product_id: 3, name: '赠品勺', code: 'G001', unit: '个', quantity: 2, gift: true, rule_source: 'manual' },
      ],
      manual_terms: { reason: '客户临时议价', prices: [], gifts: [
        { product_id: 3, quantity: 2, source_product_id: null, business_type: '促销' },
      ] },
    },
  }
  return renderToString(<OrderEditor canReadStaffOptions repeated={repeated} canDraft canManual customerId={null}
    onSaved={() => {}} />)
}

// 草稿恢复 / 退回重提：真正从 OrderEditor 的 draftEntry / returned 入口恢复已存值。
const restoreSourceLine = { product_id: 1, quantity: 10, name: '餐盒 A', code: 'P001', unit: '箱',
  price_cents: 12345, business_type: '促销', note: '', points: 0 }
const restoreManualTerms = { reason: '客户临时议价', prices: [], gifts: [
  { product_id: 3, quantity: 2, source_product_id: null, business_type: '补损' },
] }

export function renderOrderEditorDraftRestore() {
  const draftEntry = { id: 'draft-1', revision: 'rev-1', draft: {
    order_number: 'SO-DRAFT-1', customer_id: 1, customer_name: '禾川商贸（模拟）',
    address: '测试地址', delivery_method: 'delivery', freight_mode: '',
    logistics_company: '顺丰速运', remark: '',
    header: { salesperson: '张三', business_type: '正常' },
    items: [restoreSourceLine], manual_terms: restoreManualTerms,
  } }
  return renderToString(<OrderEditor canReadStaffOptions draftEntry={draftEntry} canDraft canManual customerId={null}
    onSaved={() => {}} onCancel={() => {}} />)
}

export function renderOrderEditorReturnedRestore() {
  const returned = { order: { id: 9, number: 'SO-OLD-1', customer_id: 1, return_revision: 1, remark: '' },
    snapshot: {
      customer_name: '禾川商贸（模拟）', address: '测试地址', delivery_method: 'delivery',
      freight_mode: '', header: { salesperson: '张三', business_type: '正常' },
      lines: [restoreSourceLine], manual_terms: restoreManualTerms,
    } }
  return renderToString(<OrderEditor canReadStaffOptions returned={returned} canManual customerId={null}
    onSaved={() => {}} onCancel={() => {}} />)
}

// 自提不显示物流公司，也不提交该字段。
export function renderOrderEditorPickup() {
  const draftEntry = { id: 'draft-pickup', revision: 'rev-pickup', draft: {
    customer_id: 1, customer_name: '禾川商贸（模拟）', address: '',
    delivery_method: 'pickup', freight_mode: '', logistics_company: '顺丰速运', remark: '',
    header: { salesperson: '张三' }, items: [restoreSourceLine], manual_terms: null,
  } }
  return renderToString(<OrderEditor draftEntry={draftEntry} canDraft canManual customerId={null}
    onSaved={() => {}} onCancel={() => {}} />)
}

// ---------- 明细行业务类型：接口选项、默认值、手工/自动搭赠与降级提示 ----------
const businessTypeOptions = ['正常', '赠送', '样品', '促销', '客情关系', '补损', '市场活动', '展会样品']
  .map(value => ({ value, label: value }))

const businessTypeQuote = { lines: [
  { product_id: 1, gift: false, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10,
    price_cents: 12345, price_source: 'scheme', policy: null, contract_detail: lineDetail },
  { product_id: 4, gift: true, rule_source: 'rule', name: '自动赠品盘', code: 'G002', unit: '个', quantity: 1,
    policy: '满 10 箱赠 1 个', contract_detail: { ...lineDetail, business_type: '赠送', gift_flag: '是' } },
] }

export function renderOrderLinesBusinessTypes() {
  return renderToString(<OrderLinesTable items={lineItems} quote={businessTypeQuote} quoteReady quoteStatus="ready"
    businessTypeOptions={businessTypeOptions}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// item 46：拆分档位两行赠品各显示自己的业务类型，行展开键用后端 row_key。
export function renderOrderLinesSplitGifts(staff = true, firstQuantity = 1) {
  const splitQuote = { lines: [
    { product_id: 1, gift: false, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10,
      price_cents: 12345, price_source: 'scheme', policy: null, contract_detail: lineDetail },
    { product_id: 3, gift: true, rule_source: 'rule', line_origin: 'rule_gift', business_type: '赠送',
      name: '赠品勺', code: 'G001', unit: '个', quantity: 1, policy: '买十送二拆分',
      row_key: 'gift-5-row-0-s0',
      contract_detail: { ...lineDetail, business_type: '赠送', rebate_unit_cents: null,
        rebate_total_cents: null, freight_total_cents: 60 } },
    { product_id: 3, gift: true, rule_source: 'rule', line_origin: 'rule_gift', business_type: '促销',
      name: '赠品勺', code: 'G001', unit: '个', quantity: 1, policy: '买十送二拆分',
      row_key: 'gift-5-row-0-s1',
      contract_detail: { ...lineDetail, business_type: '促销', rebate_unit_cents: null,
        rebate_total_cents: null, freight_total_cents: 60 } },
  ] }
  splitQuote.lines[1].quantity = firstQuantity
  if (!staff) for (const line of splitQuote.lines) {
    delete line.business_type
    delete line.contract_detail
    delete line.policy
  }
  return renderToString(<OrderLinesTable items={lineItems} quote={splitQuote} quoteReady quoteStatus="ready" canReadStaffOptions={staff}
    expandedLines={{ 'gift-5-row-0-s1': true }}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesBusinessTypeHistorical() {
  const items = [{ ...lineItems[0], business_type: '历史业务类型' }]
  return renderToString(<OrderLinesTable items={items} quote={businessTypeQuote} quoteReady quoteStatus="ready"
    businessTypeOptions={businessTypeOptions} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesBusinessTypesDegraded() {
  return renderToString(<OrderLinesTable items={lineItems} quote={businessTypeQuote} quoteReady quoteStatus="ready"
    businessTypeOptions={FALLBACK_BUSINESS_TYPES} businessTypeStatus={{ options: FALLBACK_BUSINESS_TYPES,
      degraded: true, stale: false, error: '', loading: false }}
    onRetryBusinessTypes={() => {}} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesBusinessTypesStale() {
  return renderToString(<OrderLinesTable items={lineItems} quote={businessTypeQuote} quoteReady quoteStatus="ready"
    businessTypeOptions={businessTypeOptions} businessTypeStatus={{ options: businessTypeOptions,
      degraded: false, stale: true, error: '', loading: false }}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesBusinessTypesFailed() {
  return renderToString(<OrderLinesTable items={lineItems} quote={businessTypeQuote} quoteReady quoteStatus="ready"
    businessTypeOptions={FALLBACK_BUSINESS_TYPES} businessTypeStatus={{ options: FALLBACK_BUSINESS_TYPES,
      degraded: true, stale: false, error: '请求失败 (500)', loading: false }}
    onRetryBusinessTypes={() => {}} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// #21 回归：items 里的赠品行按行移除，规则自动搭赠没有移除入口。
export function renderOrderLinesGiftRemoval() {
  const giftProduct = { id: 3, name: '手工赠品勺', code: 'G001', unit: '个', units: [] }
  const giftItem = { product_id: 3, product: giftProduct, quantity: 2, unit_id: null, note: '', points: 0,
    row_key: 'gift-3', business_type: '赠送', policy: '0 元搭赠' }
  const quote = { lines: [
    { product_id: 1, gift: false, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10,
      price_cents: 12345, price_source: 'scheme', policy: null, contract_detail: lineDetail },
    { product_id: 3, gift: true, rule_source: 'manual', row_key: 'gift-3', name: '手工赠品勺', code: 'G001', unit: '个', quantity: 2,
      policy: '0 元搭赠',
      contract_detail: { ...lineDetail, business_type: '赠送',
        rebate_unit_cents: null, rebate_total_cents: null, freight_total_cents: 0 } },
    { product_id: 4, gift: true, rule_source: 'rule', name: '自动赠品盘', code: 'G002', unit: '个', quantity: 1, policy: '满 10 箱赠 1 个',
      contract_detail: { ...lineDetail, business_type: '赠送',
        rebate_unit_cents: null, rebate_total_cents: null, freight_total_cents: 0 } },
  ] }
  return renderToString(<OrderLinesTable items={[...lineItems, giftItem]} quote={quote} quoteReady quoteStatus="ready"
    expandedLines={{ 'gift-3': true, 'gift-4--1': true }}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// 用户要求：同一商品既有销售行、又有一条手工搭赠（买了 A 再送几件 A），两行都要正常渲染。
export function renderOrderLinesZeroPriceSample() {
  const sampleProduct = { ...lineProduct, id: 5, name: '样品盒', code: 'S001' }
  const items = [{ product_id: 5, product: sampleProduct, quantity: 1, unit_id: 1, note: '', points: 0,
    row_key: 'sample-row', business_type: '样品' }]
  const quote = { lines: [{ product_id: 5, gift: false, row_key: 'sample-row', name: '样品盒', code: 'S001',
    unit: '箱', quantity: 1, price_cents: 0, price_source: 'catalog', policy: null,
    contract_detail: { ...lineDetail, business_type: '样品', rebate_unit_cents: 0,
      rebate_total_cents: 0, freight_total_cents: 0 } }] }
  return renderToString(<OrderLinesTable items={items} quote={quote} quoteReady quoteStatus="ready"
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesSameProductSoldAndGift() {
  const product = { id: 2, name: '红糖馒头', code: 'DEMO-002', model: '红糖', unit: '箱',
    units: [{ unit_id: 8, name: '箱', price_cents: 8600 }, { unit_id: 9, name: '件', price_cents: 860 }],
    minimum_quantity: 1, quantity_multiple: 1 }
  const items = [
    { product_id: 2, product, quantity: 10, unit_id: 8, note: '', points: 0, row_key: 'sale-2' },
    { product_id: 2, product, quantity: 2, unit_id: 8, note: '', points: 0, row_key: 'gift-2',
      business_type: '赠送', policy: '0 元搭赠' },
  ]
  const quote = { lines: [
    { product_id: 2, gift: false, row_key: 'sale-2', name: '红糖馒头', code: 'DEMO-002', unit: '箱', quantity: 10,
      price_cents: 8600, price_source: 'scheme', policy: null, contract_detail: lineDetail },
    { product_id: 2, gift: true, rule_source: 'manual', row_key: 'gift-2', name: '红糖馒头', code: 'DEMO-002', unit: '箱', quantity: 2, policy: '0 元搭赠',
      contract_detail: { ...lineDetail, business_type: '赠送',
        rebate_unit_cents: null, rebate_total_cents: null, freight_total_cents: 240 } },
  ] }
  return renderToString(<OrderLinesTable items={items} quote={quote} quoteReady quoteStatus="ready"
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

// 质检 B1：同一商品既有规则自动搭赠、又有 items 手工搭赠时，只有 items 那条能撤。
export function renderOrderLinesAutoAndManualGiftSameProduct() {
  const giftItem = { ...lineItems[0], row_key: 'gift-1-manual', business_type: '赠送', policy: '0 元搭赠' }
  const quote = { lines: [
    { product_id: 1, gift: false, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10,
      price_cents: 12345, price_source: 'scheme', policy: null, contract_detail: lineDetail },
    { product_id: 1, gift: true, rule_source: 'rule', name: '餐盒 A', code: 'P001', unit: '箱', quantity: 2,
      policy: '满 10 箱赠 2 箱',
      contract_detail: { ...lineDetail, business_type: '赠送',
        rebate_unit_cents: null, rebate_total_cents: null, freight_total_cents: 240 } },
    { product_id: 1, gift: true, rule_source: 'manual', row_key: 'gift-1-manual', name: '餐盒 A', code: 'P001', unit: '箱', quantity: 3,
      policy: '0 元搭赠',
      contract_detail: { ...lineDetail, business_type: '赠送',
        rebate_unit_cents: null, rebate_total_cents: null, freight_total_cents: 360 } },
  ] }
  return renderToString(<OrderLinesTable items={[...lineItems, giftItem]} quote={quote} quoteReady quoteStatus="ready"
    expandedLines={{ 'gift-1--0': true, 'gift-1-manual': true }}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesUnconfigured() {
  const quote = { lines: [{ product_id: 1, gift: false, name: '餐盒 A', code: 'P001', unit: '箱',
    quantity: 10, price_cents: 12345, price_source: 'catalog', policy: null }] }
  return renderToString(<OrderLinesTable items={lineItems} quote={quote} quoteReady quoteStatus="ready"
    expandedLines={{ 'row-0': true }} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderAddLineDialog() {
  return renderToString(<AddLineDialog open onClose={() => {}} onConfirm={() => {}}
    previewLine={async () => null} api={async () => []} useResource={okResource([])} customerId={1} canManual />)
}

export function renderAddLineDialogTypesLoading() {
  return renderToString(<AddLineDialog open onClose={() => {}} onConfirm={() => {}}
    previewLine={async () => null} api={async () => []} useResource={okResource([])} customerId={1} canManual
    businessTypeOptions={FALLBACK_BUSINESS_TYPES}
    businessTypeStatus={{ options: FALLBACK_BUSINESS_TYPES, loading: true, degraded: false, stale: false, error: '' }} />)
}

const staffIdentity = { staff: true, can_open_order: true, can_manage_rules: true,
  can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true }
const customerIdentity = { staff: false, can_open_order: true }

// 用户 2026-12-06 更正：每次打开开单页侧栏都是收起态（68px 图标栏），不看 localStorage。
export function renderWorkspaceSidebarDefault() {
  return renderWorkspaceSidebar(initialSidebarCollapsed(), staffIdentity, {})
}

// 页面内手动展开（不刷新）：同一挂载内保持展开，刷新或重新挂载回到收起。
export function renderWorkspaceSidebarExpandedInSession() {
  return renderWorkspaceSidebar(false, staffIdentity, {})
}

// 客户账号：只保留开单、查询及帮助，管理组整组不渲染。
export function renderWorkspaceSidebarCustomer() {
  return renderWorkspaceSidebar(true, customerIdentity, { new: '商品订购', orders: '我的订单' })
}

function renderWorkspaceSidebar(collapsed, identity, labels) {
  return renderToString(<div className={workspaceClass(collapsed)}>
    <aside className="sidebar" id="workspace-nav-panel">
      <Brand collapsed={collapsed} onToggle={() => {}} />
      <WorkspaceNav items={visibleNavigationItems(identity)} page="new" labels={labels}
        collapsed={collapsed} onNavigate={() => {}} />
      <WorkspaceHelpLink page="new" collapsed={collapsed} onNavigate={() => {}} />
    </aside>
    <SidebarToggle collapsed={collapsed} onToggle={() => {}} />
  </div>)
}

// Issue #17：手工调价与搭赠面板已撤掉，结算区只剩一行摘要 + 可编辑的审批原因。
export function renderManualTermsSummary() {
  return renderToString(<ManualTermsSummary disabled={false} onChange={() => {}}
    value={{ reason: '客户临时议价', prices: { 1: '92.00', 2: '' }, gifts: [] }} />)
}

export function renderManualTermsSummaryEmpty() {
  return renderToString(<ManualTermsSummary disabled={false} onChange={() => {}} value={{ reason: '', prices: {}, gifts: [] }} />)
}

// ---------- Issue #25：手动行运费 + 运费清单名称化 ----------
export function renderOrderLinesManualFreight({ canManual = true, busy = false, text, loading = false } = {}) {
  const items = [{ product_id: 2, product: { id: 2, name: '红糖馒头', code: 'DEMO-002', unit: '箱' },
    quantity: 2, unit_id: 8, freight_total_cents: 120, freightText: text ?? '1.20', note: '', points: 0 }]
  const quote = { lines: [
    { product_id: 2, gift: false, name: '红糖馒头', code: 'DEMO-002', unit: '箱', quantity: 2,
      price_cents: 8600, price_source: 'catalog', policy: null,
      freight_total_cents: 120, freight_cents: 120, freight_source: 'manual',
      contract_detail: { ...lineDetail, business_type: '正常', gift_flag: '否', rebate_unit_cents: 172,
        rebate_total_cents: 344, freight_unit_cents: 60, freight_total_cents: 120 } },
  ] }
  return renderToString(<OrderLinesTable items={items} quote={quote} quoteReady={!loading} quoteStatus={loading ? 'loading' : 'ready'}
    canManual={canManual} busy={busy}
    expandedLines={{ 'row-0': true }} onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderOrderLinesRuleFreight() {
  const quote = { lines: [
    { product_id: 1, gift: false, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10,
      price_cents: 12345, price_source: 'scheme', policy: null,
      freight_unit_cents: 120, freight_cents: 1200, freight_source: 'rule', contract_detail: lineDetail },
  ] }
  return renderToString(<OrderLinesTable items={lineItems} quote={quote} quoteReady quoteStatus="ready"
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

const freightRatePage = {
  rates: [
    { customer_id: 1, product_id: 1, main_unit_name: '件', revision: 1, unit_cents: 120, customer_name: '禾川商贸（模拟）',
      product_name: '荞麦窝窝头', product_code: 'DEMO-001' },
    { customer_id: 123, product_id: 456, main_unit_name: '件', revision: 1, unit_cents: 0, customer_name: null,
      product_name: null, product_code: null },
  ],
  previous_offset: null, next_offset: 50,
}
const freightManualPage = {
  // 后端字段名是 entries；旧版/测试替身用 records，两种都要能渲染。
  entries: [
    { id: 9, created_at: '2026-12-07T06:30:45+08:00', order_number: 'SO-20261207-0001',
      customer_id: 1, customer_name: '禾川商贸（模拟）', product_id: 2, product_name: '红糖馒头',
      product_code: 'DEMO-002', unit_id: 369, unit_name: '包', unit_cents: 60, current_revision: null,
      adoption_unit_cents: 100, adoption_reason: '', main_unit_name: '件', quantity: 2 },
  ],
  previous_offset: null, next_offset: 50,
}

export function renderFreightManagement() {
  const useResource = path => ({ value: String(path).startsWith('/admin/freight/manual') ? freightManualPage
    : String(path).startsWith('/admin/freight') ? freightRatePage : [], error: null, refresh: () => {} })
  return renderToString(<FreightManagement api={api} useResource={useResource} initialPage={freightRatePage} />)
}

export function renderFreightManagementLegacyRecords() {
  const useResource = path => ({ value: String(path).startsWith('/admin/freight/manual')
    ? { records: freightManualPage.entries } : String(path).startsWith('/admin/freight') ? freightRatePage : [],
    error: null, refresh: () => {} })
  return renderToString(<FreightManagement api={api} useResource={useResource} initialPage={freightRatePage} />)
}

export function renderFreightManagementSeeded(seed = { customer_id: 1, product_id: 2 }) {
  const useResource = path => ({ value: String(path).startsWith('/admin/freight/manual')
    ? { entries: [] } : String(path).startsWith('/admin/freight') ? { rates: [] } : [],
    error: null, refresh: () => {} })
  return renderToString(<FreightManagement embedded initialFilters={seed} initialPage={{ rates: [] }} api={api}
    useResource={useResource} />)
}

export function renderFreightManagementEmpty() {
  const useResource = path => ({ value: String(path).startsWith('/admin/freight/manual') ? { records: [] }
    : String(path).startsWith('/admin/freight') ? { rates: [] } : [], error: null, refresh: () => {} })
  return renderToString(<FreightManagement api={api} useResource={useResource} initialPage={{ rates: [] }} />)
}

/* #59 规则单位与默认入口 */

const giftRule = {
  id: 4, customer_id: 1, customer_name: '禾川商贸（模拟）',
  product_id: 2, product_name: '红糖馒头', main_unit_name: '件', enabled: true,
  tiers: [{ buy_quantity: 10, gift_product_id: 3, gift_product_name: '模拟商品3',
    gift_main_unit_name: '个', gift_quantity: 2, label: '满 10 件送 2 个', repeat: false, max_uses: null }],
}

export function renderRebateRulesDefaultTab() {
  return renderToString(<RebateRulesPage useResource={okResource([])} api={api}
    sessionFetch={api} identity={identity} />)
}

export function renderGiftRulesDefaultTab() {
  return renderToString(<GiftRulesPage useResource={okResource([])} api={api}
    sessionFetch={api} identity={identity} />)
}

export function renderRebateCustomerDialogNew() {
  return renderToString(<RebateCustomerDialog useResource={okResource([])} api={api}
    rows={[]} types={[]} rule={null} onClose={() => {}} onSaved={() => {}} />)
}

export function renderRebateCustomerDialogEditing() {
  return renderToString(<RebateCustomerDialog useResource={okResource([])} api={api}
    rows={[]} types={[]} rule={{ id: 3, scope: 'customer_product', customer_id: 1,
      customer_name: '禾川商贸（模拟）', product_id: 2, product_name: '红糖馒头', main_unit_name: '件',
      type_id: 1, per_unit_cents: 500, enabled: true }}
    onClose={() => {}} onSaved={() => {}} />)
}

export function renderGiftCustomerDialogEditing() {
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={giftRule} onClose={() => {}} onSaved={() => {}} />)
}

/* ---------- item 46：搭赠档位拆分 —— 弹窗 SSR、还原与序列化纯函数 ---------- */

const splitRule = {
  ...giftRule,
  id: 5,
  tiers: [{
    buy_quantity: 10, gift_product_id: 3, gift_product_name: '模拟商品3',
    gift_main_unit_name: '个', gift_quantity: 2, label: '买十送二拆分', repeat: false, max_uses: null,
    split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
  }],
}

const realTypeOptions = [
  { value: '正常', label: '正常' }, { value: '赠送', label: '赠送' }, { value: '促销', label: '促销' },
]

const splitTypesReady = { options: realTypeOptions, ready: true, stale: false,
  loading: false, error: '', degraded: false }

// 编辑含拆分档位的客户规则：拆分编辑区回显两段与业务类型下拉选中值。
export function renderGiftCustomerDialogWithSplit() {
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={splitRule} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ ...splitTypesReady, retry: () => {} }} />)
}

// 同一编辑区在所有客户弹窗也要可用（复用 TierFields）。
export function renderGiftAllDialogWithSplit() {
  return renderToString(<GiftAllDialog useResource={okResource([])} api={api}
    rows={[]} rule={{ ...splitRule, customer_id: null, customer_name: null, scope: 'all' }}
    onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ ...splitTypesReady, retry: () => {} }} />)
}

// 选项降级（degraded）时不出假选项、禁用编辑并提供重试入口。
export function renderGiftCustomerDialogSplitDegraded() {
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={splitRule} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ options: [], ready: false, stale: false, loading: false,
      error: '', degraded: true, retry: () => {} }} />)
}

// P2 复核：降级下新建（未拆分）规则不可勾选「拆分赠品行」，档位头部有可见重试说明。
export function renderGiftCustomerDialogSplitDegradedNew() {
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={null} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ options: [], ready: false, stale: false, loading: false,
      error: '', degraded: true, retry: () => {} }} />)
}

// P2 复核：所有客户弹窗在降级时同样有按档禁用说明与重试，段下拉禁用。
export function renderGiftAllDialogSplitDegraded() {
  return renderToString(<GiftAllDialog useResource={okResource([])} api={api}
    rows={[]} rule={{ ...splitRule, customer_id: null, customer_name: null, scope: 'all' }}
    onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ options: [], ready: false, stale: false, loading: false,
      error: '请求失败 (500)', degraded: true, retry: () => {} }} />)
}

// P2 复核：停用态规则含历史失效拆分值仍回显旧值，可保持停用保存。
export function renderGiftCustomerDialogSplitDisabledHistorical() {
  const disabledRule = { ...splitRule, id: 7, enabled: false,
    tiers: [{ ...splitRule.tiers[0], split: [
      { quantity: 1, business_type: '已停用类型' }, { quantity: 1, business_type: '促销' }] }] }
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={disabledRule} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ ...splitTypesReady, retry: () => {} }} />)
}

// P2 复核：多档拆分（两档各两段）用于 DOM id 唯一性断言。
export function renderGiftCustomerDialogMultiTierSplit() {
  const multi = { ...splitRule, id: 8, tiers: [
    { ...splitRule.tiers[0], label: '档一拆分' }, { ...splitRule.tiers[0], label: '档二拆分' } ] }
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={multi} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ ...splitTypesReady, retry: () => {} }} />)
}

// P2 复核：降级下「已拆分档 + 未拆分档」并存：前者可取消，后者禁止新勾选。
export function renderGiftCustomerDialogSplitMixedTiersDegraded() {
  const mixed = { ...splitRule, id: 9, tiers: [
    splitRule.tiers[0],
    { ...splitRule.tiers[0], split: null, label: '不拆分档' },
  ] }
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={mixed} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ options: [], ready: false, stale: false, loading: false,
      error: '', degraded: true, retry: () => {} }} />)
}

// P2 复核：段级校验错误经 aria-describedby 关联到带段序号的唯一 id。
export function renderGiftCustomerDialogSplitSegmentErrors() {
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={splitRule} onClose={() => {}} onSaved={() => {}}
    initialErrors={{
      'tier-0-split-0-quantity': '请填写该段数量。',
      'tier-0-split-1-business_type': '请选择该段业务类型。',
    }}
    splitTypesOverride={{ ...splitTypesReady, retry: () => {} }} />)
}

// 请求失败同样阻断，并保留重试。
export function renderGiftCustomerDialogSplitFailed() {
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={splitRule} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ options: [], ready: false, stale: false, loading: false,
      error: '请求失败 (500)', degraded: true, retry: () => {} }} />)
}

// stale：最近一次成功列表可用并提示，历史失效值只警示且回显旧值。
export function renderGiftCustomerDialogSplitStaleHistorical() {
  const historical = { ...splitRule }
  historical.tiers = [{
    ...splitRule.tiers[0],
    split: [{ quantity: 1, business_type: '已失效类型' }, { quantity: 1, business_type: '促销' }],
  }]
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={historical} onClose={() => {}} onSaved={() => {}}
    splitTypesOverride={{ ...splitTypesReady, stale: true, retry: () => {} }} />)
}

// P2 复核：已有拆分档位的旧规则改成「不自动搭赠」——档位表单隐藏、不展示拆分校验错误。
// 拆分档位属于历史草稿，降级选项也不应影响这条路径的保存（提交守卫跳过拆分校验）。
export function renderGiftCustomerDialogNoAutoGiftSplitDraft() {
  const noAuto = { ...splitRule, id: 12, no_auto_gift: true }
  return renderToString(<GiftCustomerDialog useResource={okResource([])} api={api}
    rows={[]} rule={noAuto} onClose={() => {}} onSaved={() => {}}
    initialErrors={{ split_enabled: '业务类型选项暂不可用（请求失败 (500)），不能保存启用拆分的规则；可取消拆分或停用保存。' }}
    splitTypesOverride={{ options: [], ready: false, stale: false, loading: false,
      error: '请求失败 (500)', degraded: true, retry: () => {} }} />)
}

// #30 批量导入：弹窗静态结构（模板下载 + 文件/粘贴 + 预览入口）。
export function renderFreightImportDialog() {
  return renderToString(<FreightImportDialog open api={api} onClose={() => {}} disabled={false} />)
}

// #30 批量导入：预览表固定五种状态各一行，含未勾覆盖时的灰显与错误说明。
const freightImportRows = [
  { line: 2, customer_code: 'C001', customer_name: '禾川商贸（模拟）', product_code: 'DEMO-001',
    product_name: '荞麦窝窝头', unit_price_cents: 120, status: 'new' },
  { line: 3, customer_code: 'C002', customer_name: '禾川商贸（模拟）', product_code: 'DEMO-002',
    product_name: '红糖馒头', unit_price_cents: 85, status: 'update' },
  { line: 4, customer_code: 'C003', customer_name: null, product_code: 'DEMO-001',
    product_name: null, unit_price_cents: 100, status: 'unchanged' },
  { line: 5, customer_code: 'C004', customer_name: '禾川商贸（模拟）', product_code: 'DEMO-002',
    product_name: '红糖馒头', unit_price_cents: 60, status: 'conflict' },
  { line: 6, customer_code: 'C999', customer_name: null, product_code: 'NOPE',
    product_name: null, unit_price_cents: null, status: 'error', message: '找不到客户编号 C999' },
]
const freightImportSummary = { total: 5, new: 1, update: 1, unchanged: 1, conflict: 1, error: 1 }

export function renderFreightImportPreview() {
  return renderToString(<FreightImportPreview rows={freightImportRows} summary={freightImportSummary} />)
}

export function renderFreightImportPreviewOverwrite() {
  return renderToString(<FreightImportPreview rows={freightImportRows} summary={freightImportSummary}
    overwrite={true} />)
}


/* ---------- item 54：侧栏平铺、合并页 Tab 与草稿箱 ---------- */

export function renderNavFor(identity, options = {}) {
  return renderToString(<div className={workspaceClass(options.collapsed !== false)}>
    <aside className="sidebar" id="workspace-nav-panel">
      <Brand collapsed={options.collapsed !== false} onToggle={() => {}} />
      <WorkspaceNav items={visibleNavigationItems(identity)} page={options.page ?? defaultPage(identity)}
        labels={options.labels ?? {}} collapsed={options.collapsed !== false} onNavigate={() => {}} />
      <WorkspaceHelpLink page={options.page ?? defaultPage(identity)} collapsed={options.collapsed !== false}
        onNavigate={() => {}} />
    </aside>
  </div>)
}

export function renderWorkspaceFor(identity, initialPage = null, initialTab = null) {
  return renderToString(<Workspace identity={identity} signOut={() => {}} notice=""
    initialPage={initialPage} initialTab={initialTab} />)
}

export const navigationModel = { defaultPage, pageTabs, pageTitle, resolvePage, resolveTab, visibleNavigationItems }

export function renderDraftListFor(state = {}) {
  return renderToString(<DraftList drafts={state.drafts ?? null} error={state.error ?? ''}
    loading={state.loading ?? false} busy={false} actionError={state.actionError ?? ''}
    onRetry={() => {}} onContinue={() => {}} onDelete={() => {}} />)
}

export function renderDraftBoxFor(state = {}) {
  return renderToString(<DraftBox open count={state.count ?? null} drafts={state.drafts ?? null}
    error={state.error ?? ''} loading={state.loading ?? false} busy={false} actionError=""
    onRetry={() => {}} onContinue={() => {}} onDelete={() => {}} onClose={() => {}} />)
}

export { draftCountText, draftBoxSummary, draftEditorKey, pageDeclaresTabs, createSingleFlight }

const policyTypes = [{ id: 1, name: '正常返利' }, { id: 2, name: '陈列费' }]
const policyRebates = [
  { id: 11, scope: 'customer_product', customer_id: 1, customer_name: '禾川商贸', product_id: 2,
    product_name: '红糖馒头', main_unit_name: '件', type_id: 1, type_name: '正常返利',
    rate_bps: 150, per_unit_cents: null, enabled: true, starts_on: null, ends_on: null, version: 3,
    updated_at: '2026-12-01T10:00:00+08:00', updated_by: 'admin' },
  { id: 12, scope: 'customer_product', customer_id: 1, customer_name: '禾川商贸', product_id: 2,
    product_name: '红糖馒头', main_unit_name: '件', type_id: 2, type_name: '陈列费',
    rate_bps: 0, per_unit_cents: 500, enabled: true, starts_on: '2026-01-01', ends_on: '2026-12-31', version: 2,
    updated_at: '2026-12-01T10:00:00+08:00', updated_by: 'admin' },
]
const policyGift = {
  id: 21, scope: 'customer', customer_id: 1, customer_name: '禾川商贸', product_id: 2,
  product_name: '红糖馒头', main_unit_name: '件', no_auto_gift: false, enabled: true, starts_on: null, ends_on: null,
  version: 4, updated_at: '2026-12-01T10:00:00+08:00', updated_by: 'admin',
  tiers: [{ buy_quantity: 10, gift_product_id: 3, gift_product_name: '赠品勺',
    gift_product: { id: 3, name: '赠品勺', main_unit_name: '个' }, gift_main_unit_name: '个',
    gift_quantity: 2, label: '买十送二', repeat: false, max_uses: null,
    split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] }],
}

const policyProduct = { id: '2', label: '红糖馒头', detail: 'P002 · 箱', main_unit_name: '件' }
export function renderProductPolicyEditor(guard = null, baseline = { rebates: policyRebates, gift: policyGift, freight: { product: { unit_cents: 0, revision: 1, main_unit_name: '件' } } }, types = policyTypes, product = policyProduct) {
  const state = createPolicyState('1/product/2', 0, baseline)
  const editor = { state, diff: diffPolicy(state.baseline, state.draft), edit() {} }
  return renderToString(<ProductPolicyDetails customer={{ id: '1', label: '禾川商贸' }} product={product}
    locked={Boolean(guard && guard.getSnapshot().phase !== 'idle')} editor={editor} splitTypes={{ options: [], ready: true }}
    sources={{ allGift: { ...policyGift, scope: 'all', customer_id: null, customer_name: null, id: 31 },
    categoryRule: { id: 41, scope: 'category', category: '5', rate_bps: 100, enabled: true,
      starts_on: null, ends_on: null, version: 1 },
    categoryState: 'ready', categoryLabelText: '餐饮渠道', allRebate: null }} types={types}
    api={api} useResource={okResource([])} onOpenFreightTab={() => {}} />)
}

export function renderPolicyGridRow({ busy = false, complex = false, unconfigured = false,
  product = policyProduct, remark = null, freight = unconfigured ? {} : { product: { unit_cents: 0, revision: 1, main_unit_name: '件' } },
  expanded = false } = {}) {
  const rebates = unconfigured ? [] : complex ? policyRebates : policyRebates.slice(0, 1)
  const baseline = { rebates, gift: complex ? policyGift : null, freight, remark }
  return renderToString(<table><tbody><PolicyGridRow product={product} model="400g" expanded={expanded}
    state={createPolicyState('1/product/2', 0, baseline)} busy={busy} remarkHintId="contract-remark-hint" /></tbody></table>)
}

export function renderFreightPolicyUnknown() {
  return renderToString(<FreightPolicySection value={{ product: '' }} mainUnitName="件" readStatus="unknown" busy={false} />)
}
export function renderFreightPolicyError() {
  return renderToString(<FreightPolicySection value={{ product: '2' }} mainUnitName="件" readStatus="error" error="精确运费读取失败" busy={false} onRetry={() => {}} />)
}
export function renderCustomerLineDialog() {
  return renderToString(<AddLineDialog canReadStaffOptions={false} open={false} api={api} useResource={() => ({ value: [], error: '', refresh() {} })} />)
}
export function renderWorkspaceDenial(identity) {
  return renderToString(<Workspace identity={identity} initialPage="policies" initialTab="customer"
    session={{ resources: { policies: { blocked: true, status: 'checking' } } }} />)
}
export function renderFreightPolicyZero() {
  return renderToString(<FreightPolicySection mainUnitName="件" baseline={{ product: { unit_cents: 0, revision: 1 } }} readStatus="success" busy={false}
    value={{ product: '0.00' }} changed={false} onChange={() => {}} onOpenFreightTab={() => {}} />)
}

export function renderFreightPolicyChangedCollapsed() {
  return renderToString(<FreightPolicySection mainUnitName="件" baseline={{ product: { unit_cents: 120, revision: 1 } }} readStatus="success" busy={false}
    value={{ product: '2.00' }} changed={true} onChange={() => {}} onOpenFreightTab={() => {}} />)
}

export function renderRebateLinesWithNewRow() {
  return renderToString(<RebateLinesEditor drafts={[ui_new_draft]} deleted={[]} onChange={() => {}}
    onDelete={() => {}} onRestore={() => {}} types={policyTypes}
    errors={{}} busy={false} />)
}

export function renderRebateLinesOverlappingPlaceholder() {
  const rules = [{ ...policyRebates[0], rate_bps: 400 }, { ...policyRebates[1], rate_bps: 700, per_unit_cents: null }]
  const rows = [...rules.map(rule => rebateForm(rule)), rebateForm(null, 'new-overlap')]
  const drafts = rows.map(row => ({ ...row, rule: persistedRebateRule(row, rules) }))
  return renderToString(<RebateLinesEditor drafts={drafts} deleted={[]} onChange={() => {}}
    onDelete={() => {}} onRestore={() => {}} types={policyTypes} busy={false} />)
}

export function renderPreviewLockedProductPolicyEditor() {
  const guard = createPolicyActionGuard()
  guard.acquire('previewing')
  return renderProductPolicyEditor(guard)
}

const ui_new_draft = ui_blank_new()

function ui_blank_new() {
  return { ...blankRebateDraft(1, 0, nextRebateRowKey(1)), value: '' }
}

export function renderProductPolicyEditorUnconfigured() {
  return renderProductPolicyEditor(null, { rebates: [], gift: null, freight: {} })
}

export function renderPolicySourceWithBlock() {
  return renderToString(<PolicySourceSummary categoryState="ready" categoryLabelText="餐饮渠道"
    categoryRule={{ id: 41, rate_bps: 100, enabled: true, starts_on: null, ends_on: null }}
    allRebate={{ id: 51, rate_bps: 200, enabled: true, starts_on: null, ends_on: null }}
    allRebateState="ready"
    allGift={{ id: 31, product_id: 2, main_unit_name: '件', no_auto_gift: false, enabled: true, starts_on: null, ends_on: null,
      tiers: [{ buy_quantity: 10, gift_product_id: 3, gift_product: { id: 3, name: '赠品勺', main_unit_name: '个' },
        gift_quantity: 2, label: '买十送二' }] }}
    productRebates={policyRebates.slice(0, 1)}
    giftBaseline={{ id: 21, product_id: 2, no_auto_gift: true, enabled: true, starts_on: null,
      ends_on: null, version: 4, tiers: [] }} />)
}

export function renderAllProductsEditor() {
  return renderToString(<AllProductsRebateEditor customer={{ id: '1', label: '禾川商贸' }}
    initialSnapshot={{ rebates: [{ id: 51, type_id: 1, scope: 'customer_all', customer_id: 1, rate_bps: 200, enabled: true,
      starts_on: null, ends_on: null, version: 2 }], gift: null }} api={api} onSaved={() => {}} onBack={() => {}} />)
}

export function renderGeneralPolicy() {
  const useResource = path => ({ value: String(path).includes('rebate-types')
    ? policyTypes : String(path).includes('categories') ? [{ id: '5', label: '餐饮渠道' }]
    : [], error: null, refresh: () => {} })
  return renderToString(<GeneralPolicyPanel useResource={useResource} api={api} sessionFetch={api}
    onOpenCustomerPolicy={() => {}} />)
}

export function renderRuleReadError(importReadBlocked = false) {
  return renderToString(<LoadError message="模拟规则读取失败" onRetry={() => {}} importReadBlocked={importReadBlocked} />)
}

export function renderCustomerPoliciesTab(tab = 'customer', canManageRules = true) {
  const useResource = path => {
    if (String(path).includes('customer-policy-overview')) return { value: { customers: [] }, error: null, refresh: () => {} }
    if (String(path).startsWith('/admin/freight/manual')) return { value: { entries: [] }, error: null, refresh: () => {} }
    if (String(path).includes('rebate-rules?scope=customer_all')) return { value: [], error: null, refresh: () => {} }
    if (String(path).includes('rebate-rules?scope=customer_product')) return { value: policyRebates, error: null, refresh: () => {} }
    if (String(path).includes('rebate-rules?scope=category')) return { value: [], error: null, refresh: () => {} }
    if (String(path).includes('/admin/gift-rules')) return { value: [policyGift], error: null, refresh: () => {} }
    if (String(path).includes('rebate-types')) return { value: policyTypes, error: null, refresh: () => {} }
    if (String(path).includes('kind=categories')) return { value: [{ id: '5', label: '餐饮渠道' }], error: null, refresh: () => {} }
    if (String(path).startsWith('/customers')) return { value: [{ id: 1, name: '禾川商贸', category: '5' }], error: null, refresh: () => {} }
    return { value: [], error: null, refresh: () => {} }
  }
  return renderToString(<CustomerPoliciesPage tab={tab} onTabChange={() => {}}
    useResource={useResource} api={api} sessionFetch={api} identity={{ staff: true, username: 'mock-admin', can_manage_rules: canManageRules }} />)
}

export function renderCustomerPolicyOverview({
  payload = { customers: [] }, error = '', refresh = () => {}, initialQuery = '', onOpenCustomerConfig = null,
} = {}) {
  const useResource = () => ({ value: payload, error, refresh })
  return renderToString(<CustomerPolicyOverview useResource={useResource} initialQuery={initialQuery}
    onOpenCustomerConfig={onOpenCustomerConfig} />)
}

export function renderPolicyOverviewDetail(customer, today = '2026-12-16') {
  return renderToString(<PolicyOverviewDetailDialog customer={customer} today={today} onClose={() => {}} />)
}

export const renderCombinedPolicyReview = (preview, overwriteChanged, excel = false) =>
  renderToString(<CustomerPolicyImportReview preview={preview} overwriteChanged={overwriteChanged} excel={excel} />)

export const renderPolicyImportIssues = (issues, excel) => renderToString(<PolicyImportIssues issues={issues} excel={excel} />)

export function renderPolicySourceSummary() {
  return renderToString(<PolicySourceSummary categoryState="ready" categoryLabelText="餐饮渠道"
    categoryRule={{ id: 1, rate_bps: 100, enabled: true }} allRebate={null} allGift={null} />)
}

export function renderCustomerAddLineDialog() {
  return renderToString(<AddLineDialog open canReadStaffOptions={false} canManual={false}
    onClose={() => {}} onConfirm={() => {}} previewLine={async () => null}
    api={async () => []} useResource={okResource([])} customerId={1} />)
}

export function renderCustomerMixedConflictTable({ pendingClearProductId = null } = {}) {
  const items = [
    { product_id: 1, product: { id: 1, name: '餐盒 A', code: 'P001', unit: '箱', units: [{ unit_id: 1, name: '箱', price_cents: 1000 }] },
      quantity: 5, unit_id: 1, business_type: '正常', row_key: 'r1', warehouse: 'A仓', storage_location: '', outbound_method: '' },
    { product_id: 1, product: { id: 1, name: '餐盒 A', code: 'P001', unit: '箱', units: [{ unit_id: 1, name: '箱', price_cents: 1000 }] },
      quantity: 5, unit_id: 1, business_type: '正常', row_key: 'r2', warehouse: 'B仓', storage_location: '', outbound_method: '' },
  ]
  const message = '同一商品的出库信息不一致。若本次无需指定出库信息，请清除该商品的出库信息后重新试算。需保留不同出库安排，请联系业务员。'
  const lineErrorsByRow = new Map([
    ['r1', { code: 'gift_assignment_conflict', message }],
    ['r2', { code: 'gift_assignment_conflict', message }],
  ])
  return renderToString(<OrderLinesTable canReadStaffOptions={false} canManual={false}
    items={items} quote={null} quoteReady={false} quoteStatus="error"
    lineErrorsByRow={lineErrorsByRow}
    customerConflicts={[{ productId: 1, productName: '餐盒 A', rowNumbers: [1, 2], rowKeys: ['r1', 'r2'], message }]}
    pendingClearProductId={pendingClearProductId}
    onRequestClearProductOutbound={() => {}}
    onConfirmClearProductOutbound={() => {}}
    onCancelClearProductOutbound={() => {}}
    expandedLines={{ r1: true }}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderCustomerQuoteWithoutContractDetail() {
  const items = [
    { product_id: 1, product: { id: 1, name: '餐盒 A', code: 'P001', unit: '箱', units: [{ unit_id: 1, name: '箱', price_cents: 1000 }] },
      quantity: 10, unit_id: 1, business_type: '正常', row_key: 'r1', warehouse: 'A仓', storage_location: '', outbound_method: '' },
  ]
  const quote = {
    total_cents: 10000, discount_cents: 0, freight_cents: 4000,
    lines: [
      { product_id: 1, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 10, price_cents: 1000, price_source: 'scheme',
        freight_cents: 4000, freight_source: 'rule', gift: false, row_key: 'r1' },
      { product_id: 1, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 2, price_cents: 0,
        freight_cents: 800, freight_source: 'rule', gift: true, line_origin: 'rule_gift', row_key: 'auto-gift-1', note: '搭赠', policy: null },
    ],
  }
  return renderToString(<OrderLinesTable canReadStaffOptions={false} canManual={false}
    items={items} quote={quote} quoteReady quoteStatus="ready" preservedOutboundNotice
    expandedLines={{ r1: true, 'auto-gift-1': true }}
    onToggleDetail={() => {}} onChangeLine={() => {}} onRemove={() => {}} />)
}

export function renderCustomerReturnedPrivilegedOrder() {
  const returned = {
    order: { id: 'o-ret-1', number: 'SO-RET-001', customer_id: 1, return_revision: 2 },
    snapshot: {
      customer_name: '禾川商贸', address: '上海市测试路 1 号', delivery_method: 'delivery',
      header: { date: '2026-12-17', invoice_type: '不开票', invoice_tax_rate: 0, invoice_plan: 'immediate' },
      lines: [{ product_id: 1, name: '餐盒 A', code: 'P001', unit: '箱', quantity: 5, unit_id: 1,
        price_cents: 880, price_source: 'manual', freight_source: 'rule', gift: false, row_key: 'r1' }],
    },
  }
  return renderToString(<OrderEditor canReadStaffOptions={false} canManual={false} customerId={1}
    returned={returned} onSaved={() => {}} onCancel={() => {}} />)
}
export { POLICY_TABS, buildPolicyPayload, applyRebateResponse, policyPathError, conflictDiffText,
  customerPolicyEntries, giftFormFromRule, giftSignature, parseMoneyCents, rebateCoordinate,
  rebateDraftFromRule, blankRebateDraft, ruleStateText, validateRebateDraft, duplicateRebateCoordinates,
  policyConflictItems, nextRebateRowKey,
  policyTypes, policyRebates, policyGift }
