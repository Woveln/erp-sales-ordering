import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { PolicyImport } from './policy-import.jsx'
import { Chip, DateRange, Field, InfoTip, ResultSummary, SearchField, Tooltip } from './ui.jsx'
import {
  clearTierBuyUnits, giftTierBrief, giftTierLine, rebateRateText, rebateRuleKey, rebateFormKey,
  unitDisplay, unitIdValue, unitNameOf,
} from './rule-units.js'
import { UnitSelect, useProductUnits, useUnitNames } from './rule-units.jsx'
import { normalizeBusinessTypeOptions } from './line-business-types.js'
import {
  MAX_SPLIT_ROWS, SPLIT_BUSINESS_TYPES, addSplitRow, removeSplitRowAt, splitPayload,
  splitQuantityTotal, splitToForm, updateSplitRowAt, validateTierSplit,
} from './gift-split.js'

/* ------------------------------------------------------------------ *
 * 返利 / 搭赠规则页
 *
 * 设计依据：docs/rebate-gift-ia-design.md 4.2–4.6。
 * 页面只通过传入的 useResource / api / sessionFetch 访问后端，
 * 便于在没有后端接口时用 mock 做服务端渲染回归。
 * ------------------------------------------------------------------ */

const COPY = {
  categoryIntro: '为智邦某客户类别的全部商品设置正常返利比例。',
  categoryNote: '适用于该类别客户购买的全部商品。客户全部商品返利或客户指定商品返利存在有效设置时，按覆盖顺序执行。',
  customerIntro: '维护一个客户全部商品或指定商品的返利约定，每个返利种类独立设置。',
  customerNote: '按客户设置优先于按客户类别设置；同一客户与商品下，正常返利与其他种类分别计算后相加。',
  typeIntro: '管理返利在试算、月报和导出中的分类名称。',
  typeNote: '添加返利种类后，请到"按客户设置返利"填写适用客户、商品和返利值。添加名称后尚未产生返利。',
  giftAllIntro: '为一个销售商品设置适用于所有客户的自动搭赠档位。',
  giftAllNote: '多个档位同时达标时，仅使用买入门槛最高的一档。',
  giftAllCover: '客户覆盖可能导致部分客户使用不同档位。',
  giftCustomerIntro: '为客户购买某商品设置独立搭赠档位，或明确关闭该组合的自动搭赠。',
  giftCustomerNote: '客户规则在有效期内接管该客户商品的自动搭赠。未达到客户档位门槛时，本次没有自动赠品。',
  giftCustomerDisable: '"不自动搭赠"是一条可启用的明确约定；"停用规则"表示该规则退出计算，并恢复通用商品搭赠。',
}

const MAX_TIERS = 25
const MAX_LABEL = 120
const NORMAL_TYPE = { id: 1, name: '正常返利' }
const STATUS_FILTERS = [['all', '全部'], ['enabled', '已启用'], ['disabled', '已停用']]
const ARRANGEMENT_TIERS = 'tiers'
const ARRANGEMENT_NONE = 'none'

/* ------------------------------------------------------------------ *
 * 小工具
 * ------------------------------------------------------------------ */

function idValue(value) {
  if (value === null || value === undefined || value === '') return null
  const text = String(value)
  return /^\d+$/.test(text) ? Number(text) : text
}

function parseNumber(text) {
  const value = String(text ?? '').trim()
  if (!value) return NaN
  return Number(value)
}

function parseInteger(text) {
  const value = String(text ?? '').trim()
  if (!/^-?\d+$/.test(value)) return NaN
  return Number(value)
}

function percentText(bps) {
  if (bps === null || bps === undefined || bps === '') return '—'
  return (Number(bps) / 100).toFixed(2).replace(/\.?0+$/, '') + '%'
}

function percentInput(bps) {
  if (bps === null || bps === undefined) return ''
  return String(Number(bps) / 100)
}

function rateText(rule) {
  return rebateRateText(rule)
}

function dateInput(value) {
  return value ? String(value).slice(0, 10) : ''
}

function dateText(value) {
  return value ? String(value).slice(0, 10) : '不限'
}

function validityText(rule) {
  if (!rule) return '—'
  if (!rule.starts_on && !rule.ends_on) return '长期有效'
  return dateText(rule.starts_on) + ' 至 ' + dateText(rule.ends_on)
}

function dateTimeText(value) {
  if (!value) return '—'
  return String(value).replace('T', ' ').slice(0, 16)
}

function enabledOf(rule) {
  return Boolean(rule && rule.enabled !== false && rule.enabled !== 0)
}

// 有效期区间为闭区间：规则有效期与筛选区间只要有一天重叠就保留。
function overlapsRange(rule, from, to) {
  if (!rule) return false
  if (from && rule.ends_on && dateInput(rule.ends_on) < from) return false
  if (to && rule.starts_on && dateInput(rule.starts_on) > to) return false
  return true
}

function searchTerms(query) {
  const text = String(query ?? '').trim().toLowerCase()
  return text ? text.split(/\s+/) : []
}

function matchTerms(terms, values) {
  if (!terms.length) return true
  return terms.every(term => values.some(value =>
    String(value ?? '').toLowerCase().includes(term)))
}

function categoryLabel(categories, id) {
  const match = (categories ?? []).find(choice => String(choice.id) === String(id))
  return match?.label ?? String(id ?? '—')
}

function typeNameFor(rule, types) {
  if (rule?.type_name) return rule.type_name
  const id = Number(rule?.type_id ?? 1)
  const match = (types ?? []).find(type => Number(type.id) === id)
  if (match) return match.name
  return id === 1 ? NORMAL_TYPE.name : '返利种类 ' + id
}

function sortedTiers(rule) {
  return [...(rule?.tiers ?? [])].sort((a, b) => Number(a.buy_quantity) - Number(b.buy_quantity))
}

function blankTier() {
  return {
    buy_quantity: '', buy_unit_id: '', gift_product: null, gift_unit_id: '',
    gift_quantity: '1', label: '', repeat: 'once', max_uses: '', split: [],
  }
}

function tierToForm(tier) {
  return {
    buy_quantity: tier?.buy_quantity === null || tier?.buy_quantity === undefined ? '' : String(tier.buy_quantity),
    buy_unit_id: tier?.buy_unit_id ? String(tier.buy_unit_id) : '',
    gift_product: tier?.gift_product_id
      ? { id: String(tier.gift_product_id), label: tier.gift_product_name ?? String(tier.gift_product_id) }
      : null,
    gift_unit_id: tier?.gift_unit_id ? String(tier.gift_unit_id) : '',
    gift_quantity: tier?.gift_quantity === null || tier?.gift_quantity === undefined ? '' : String(tier.gift_quantity),
    label: tier?.label ?? '',
    repeat: tier?.repeat ? 'repeat' : 'once',
    max_uses: tier?.max_uses === null || tier?.max_uses === undefined ? '' : String(tier.max_uses),
    split: splitToForm(tier?.split),
  }
}

function tierPayload(tier) {
  const repeat = tier.repeat === 'repeat'
  const maxUses = repeat && String(tier.max_uses ?? '').trim() !== '' ? parseInteger(tier.max_uses) : null
  return {
    buy_quantity: parseInteger(tier.buy_quantity),
    buy_unit_id: unitIdValue(tier.buy_unit_id),
    gift_product_id: idValue(tier.gift_product?.id),
    gift_unit_id: unitIdValue(tier.gift_unit_id),
    gift_quantity: parseInteger(tier.gift_quantity),
    label: String(tier.label ?? '').trim(),
    repeat,
    max_uses: maxUses,
    split: splitPayload(tier.split),
  }
}

function withoutTierErrors(errors) {
  let changed = false
  const next = { ...errors }
  Object.keys(next).forEach(key => {
    if (key.startsWith('tier-') || key === 'tiers' || key === 'duplicate') {
      delete next[key]
      changed = true
    }
  })
  return changed ? next : errors
}

function blankGiftForm(overrides) {
  return {
    scope: 'all',
    customer: null,
    product: null,
    no_auto_gift: false,
    enabled: true,
    starts_on: '',
    ends_on: '',
    tiers: [],
    ...overrides,
  }
}

/* ------------------------------------------------------------------ *
 * 业务坐标与重复校验
 * ------------------------------------------------------------------ */

function findDuplicateRebate(form, rows, editingId) {
  if (!form.scope) return undefined
  const key = rebateFormKey(form)
  return (rows ?? []).find(rule => rule.id !== editingId && rebateRuleKey(rule) === key)
}

function findDuplicateGift(form, rows, editingId) {
  return (rows ?? []).find(rule => {
    if (rule.id === editingId) return false
    if (rule.scope !== form.scope) return false
    if (String(rule.product_id) !== String(form.product?.id ?? '')) return false
    if (form.scope === 'customer' && String(rule.customer_id) !== String(form.customer?.id ?? '')) return false
    return true
  })
}

/* ------------------------------------------------------------------ *
 * 校验（纯函数，SSR / 单测可直接调用）
 * ------------------------------------------------------------------ */

export function validateRebateForm(form) {
  const errors = {}
  const scope = form?.scope
  if (scope === 'category') {
    if (!String(form.category ?? '').trim()) errors.category = '请填写客户类别。'
    const raw = String(form.value ?? '').trim()
    if (!raw) errors.value = '请填写返利比例。'
    else {
      const rate = parseNumber(raw)
      if (!Number.isFinite(rate) || rate < 0 || rate > 100) errors.value = '返利比例需在 0 到 100 之间。'
    }
  } else if (scope === 'customer_all') {
    if (!form.customer?.id) errors.customer = '请选择客户。'
    const raw = String(form.value ?? '').trim()
    if (!raw) errors.value = '请填写返利比例。'
    else {
      const rate = parseNumber(raw)
      if (!Number.isFinite(rate) || rate < 0 || rate > 100) errors.value = '返利比例需在 0 到 100 之间。'
    }
  } else if (scope === 'customer_product') {
    if (!form.customer?.id) errors.customer = '请选择客户。'
    if (!form.product?.id) errors.product = '请选择销售商品。'
    if (!form.type) errors.type = '请选择返利种类。'
    if (!form.method) errors.method = '请选择返利方式。'
    const raw = String(form.value ?? '').trim()
    if (!raw) {
      errors.value = form.method === 'unit' ? '请填写每销售单位返利。' : '请填写返利比例。'
    } else {
      const value = parseNumber(raw)
      if (!Number.isFinite(value)) errors.value = '请填写有效数字。'
      else if (form.method === 'rate' && (value < 0 || value > 100)) errors.value = '返利比例需在 0 到 100 之间。'
      else if (form.method === 'unit' && value < 0) errors.value = '每销售单位返利不能小于 0。'
      else if (form.method === 'unit' && value > 100000) errors.value = '每销售单位返利金额超出上限，请核对。'
    }
  } else {
    errors.scope = '请选择商品范围。'
  }
  if (form?.starts_on && form?.ends_on && form.ends_on < form.starts_on) {
    errors.dates = '截止日不能早于生效日。'
  }
  return errors
}

export function validateGiftForm(form) {
  const errors = {}
  if (form?.scope === 'customer' && !form.customer?.id) errors.customer = '请选择客户。'
  if (!form?.product?.id) errors.product = '请选择销售商品。'
  if (form?.starts_on && form?.ends_on && form.ends_on < form.starts_on) {
    errors.dates = '截止日不能早于生效日。'
  }
  if (form?.no_auto_gift) return errors
  const tiers = form?.tiers ?? []
  if (!tiers.length) {
    errors.tiers = '请至少添加一个搭赠档位。'
    return errors
  }
  if (tiers.length > MAX_TIERS) errors.tiers = '搭赠档位最多 ' + MAX_TIERS + ' 个。'
  const seen = new Map()
  tiers.forEach((tier, index) => {
    const prefix = 'tier-' + index + '-'
    const buy = parseInteger(tier.buy_quantity)
    const buyKey = (unitIdValue(tier.buy_unit_id) ?? 'any') + ':' + buy
    if (!String(tier.buy_quantity ?? '').trim()) errors[prefix + 'buy_quantity'] = '请填写买入门槛。'
    else if (!Number.isInteger(buy) || buy < 1 || buy > 100000) errors[prefix + 'buy_quantity'] = '买入门槛需为 1 到 100000 的整数。'
    else if (seen.has(buyKey)) errors[prefix + 'buy_quantity'] = '同一购买单位下，买入门槛与档位 ' + (seen.get(buyKey) + 1) + ' 重复。'
    else seen.set(buyKey, index)
    if (!tier.gift_product?.id) errors[prefix + 'gift_product'] = '请选择赠品商品。'
    const gift = parseInteger(tier.gift_quantity)
    if (!String(tier.gift_quantity ?? '').trim()) errors[prefix + 'gift_quantity'] = '请填写每档赠送数量。'
    else if (!Number.isInteger(gift) || gift < 1 || gift > 100000) errors[prefix + 'gift_quantity'] = '赠送数量需为 1 到 100000 的整数。'
    if (!String(tier.label ?? '').trim()) errors[prefix + 'label'] = '请填写规则名称。'
    else if (String(tier.label).trim().length > MAX_LABEL) errors[prefix + 'label'] = '规则名称最多 ' + MAX_LABEL + ' 个字符。'
    if (!['once', 'repeat'].includes(tier.repeat)) errors[prefix + 'repeat'] = '请选择赠送方式。'
    const maxUses = String(tier.max_uses ?? '').trim()
    if (tier.repeat === 'repeat' && maxUses) {
      const uses = parseInteger(maxUses)
      if (!Number.isInteger(uses) || uses < 1 || uses > 100000) {
        errors[prefix + 'max_uses'] = '触发次数需为 1 到 100000 的整数，或留空表示不限制。'
      }
    }
    validateTierSplit(tier.split, gift, prefix, errors)
  })
  return errors
}

/* ------------------------------------------------------------------ *
 * 图标与展示组件
 * ------------------------------------------------------------------ */

function PlusIcon() {
  return <svg viewBox="0 0 20 20" aria-hidden="true" focusable="false">
    <path d="M10 4v12M4 10h12" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
  </svg>
}

function CloseIcon() {
  return <svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" strokeWidth="1.7"
    strokeLinecap="round" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18" /></svg>
}

function InboxIcon() {
  return <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round"
    strokeLinejoin="round" aria-hidden="true">
    <path d="M3.5 13.5 6 5.5h12l2.5 8v5h-17z" />
    <path d="M3.5 13.5h5l1 2h5l1-2h5" />
  </svg>
}

export function StatusBadge({ enabled }) {
  return <span className={'badge ' + (enabled ? 'approved' : 'cancelled')}>{enabled ? '已启用' : '已停用'}</span>
}

export function EmptyState({ title, hint, actionLabel, onAction }) {
  return <div className="rg-empty" role="status">
    <InboxIcon />
    <p><strong>{title}</strong></p>
    {hint && <p className="rg-note">{hint}</p>}
    {actionLabel && onAction && <button type="button" className="button secondary" onClick={onAction}>{actionLabel}</button>}
  </div>
}

export function SystemFields({ rule }) {
  if (!rule) return null
  return <dl className="rg-system" aria-label="系统字段">
    <div><dt>规则编号</dt><dd>{rule.id ?? '—'}</dd></div>
    <div><dt>版本</dt><dd>{rule.version ?? '—'}</dd></div>
    <div><dt>修改人</dt><dd>{rule.updated_by ?? '—'}</dd></div>
    <div><dt>修改时间</dt><dd>{dateTimeText(rule.updated_at)}</dd></div>
    <div><dt>迁移来源</dt><dd>{rule.source ?? '—'}</dd></div>
  </dl>
}

function FieldError({ id, children }) {
  return <span className="field-error" id={id} role="alert">{children}</span>
}

/* ------------------------------------------------------------------ *
 * 二级 tab（role=tablist + 方向键切换）
 * ------------------------------------------------------------------ */

export function Tabs({ tabs, value, onChange, label, idPrefix }) {
  const refs = useRef([])
  function handleKeyDown(event, index) {
    let next = null
    if (event.key === 'ArrowRight') next = (index + 1) % tabs.length
    else if (event.key === 'ArrowLeft') next = (index - 1 + tabs.length) % tabs.length
    else if (event.key === 'Home') next = 0
    else if (event.key === 'End') next = tabs.length - 1
    if (next === null) return
    event.preventDefault()
    onChange(tabs[next].key)
    refs.current[next]?.focus()
  }
  return <div className="rg-tabs" role="tablist" aria-label={label}>
    {tabs.map((tab, index) => <button type="button" key={tab.key} role="tab"
      id={idPrefix + '-tab-' + tab.key} className="rg-tab"
      aria-selected={value === tab.key} aria-controls={idPrefix + '-panel-' + tab.key}
      tabIndex={value === tab.key ? 0 : -1}
      ref={node => { refs.current[index] = node }}
      onClick={() => onChange(tab.key)}
      onKeyDown={event => handleKeyDown(event, index)}>{tab.label}</button>)}
  </div>
}

/* ------------------------------------------------------------------ *
 * 原生 <dialog> 弹窗：showModal + Esc + 遮罩 + 关闭按钮 + 焦点回归
 * ------------------------------------------------------------------ */

export function Modal({ title, description, busy = false, onClose, footer, className = '', children }) {
  const dialogRef = useRef(null)
  const titleId = useId()
  const descriptionId = useId()
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose
  const close = useCallback(() => {
    const node = dialogRef.current
    if (node?.open) node.close()
  }, [])
  useEffect(() => {
    const node = dialogRef.current
    if (!node) return undefined
    const previous = document.activeElement
    const handleClose = () => { if (onCloseRef.current) onCloseRef.current() }
    node.addEventListener('close', handleClose)
    if (!node.open) node.showModal()
    node.focus()
    return () => {
      node.removeEventListener('close', handleClose)
      if (node.open) node.close()
      const fallback = document.getElementById('page-title')
      const target = previous && previous !== node && previous !== document.body &&
        typeof previous.focus === 'function' && previous.isConnected ? previous : fallback
      if (target && typeof target.focus === 'function') target.focus()
    }
  }, [])
  return <dialog className={('rg-dialog ' + className).trim()} ref={dialogRef} tabIndex={-1}
    aria-labelledby={titleId} aria-modal="true" aria-describedby={description ? descriptionId : undefined}
    closedby={busy ? 'none' : 'any'}
    onCancel={event => { if (busy) event.preventDefault() }}
    onClick={event => { if (event.target === event.currentTarget && !busy) close() }}>
    <header className="rg-dialog-head">
      <div className="rg-dialog-heading">
        <h2 id={titleId}>{title}</h2>
        {description && <p className="rg-dialog-desc" id={descriptionId}>{description}</p>}
      </div>
      <Tooltip content="关闭弹窗" align="end">
        <button type="button" className="icon-button rg-dialog-close" aria-label="关闭弹窗"
          disabled={busy} onClick={close}><CloseIcon /></button>
      </Tooltip>
    </header>
    <div className="rg-dialog-body">{children}</div>
    <footer className="rg-dialog-foot">{footer}</footer>
  </dialog>
}

/* ------------------------------------------------------------------ *
 * 筛选区：搜索 + 有效期区间 + 状态 + 结果统计 + 筛选 chips
 * ------------------------------------------------------------------ */

function useRuleFilters(rows, values) {
  const [query, setQuery] = useState('')
  const [range, setRange] = useState({ from: '', to: '' })
  const [status, setStatus] = useState('all')
  const terms = searchTerms(query)
  const filtering = Boolean(terms.length || range.from || range.to || status !== 'all')
  const filtered = rows.filter(rule => {
    if (status !== 'all' && enabledOf(rule) !== (status === 'enabled')) return false
    if (!overlapsRange(rule, range.from, range.to)) return false
    return matchTerms(terms, values(rule))
  })
  const chips = []
  if (terms.length) chips.push({ key: 'search', label: '搜索：' + String(query).trim(), clear: () => setQuery('') })
  if (range.from || range.to) {
    chips.push({
      key: 'range',
      label: '有效期：' + (range.from || '不限') + ' 至 ' + (range.to || '不限'),
      clear: () => setRange({ from: '', to: '' }),
    })
  }
  if (status !== 'all') {
    chips.push({
      key: 'status',
      label: '状态：' + (status === 'enabled' ? '已启用' : '已停用'),
      clear: () => setStatus('all'),
    })
  }
  function clear() {
    setQuery('')
    setRange({ from: '', to: '' })
    setStatus('all')
  }
  return { query, setQuery, range, setRange, status, setStatus, filtering, filtered, chips, clear }
}

function ListFilters({
  id, searchLabel, searchPlaceholder, searchTip, query, onQuery, range, onRange,
  status, onStatus, total, filtered, filtering, chips, onClear, actions,
}) {
  return <section className="card filter-card rg-filter">
    <div className="filter-panel">
      <div className="rg-filter-grid">
        <SearchField id={id + '-search'} label={searchLabel} value={query} onChange={onQuery}
          placeholder={searchPlaceholder} tip={searchTip} />
        <DateRange idPrefix={id + '-dates'} label="有效期区间" from={range.from} to={range.to}
          onChange={onRange} hint="按有效期重叠筛选，首尾均包含"
          tip="筛选有效期与所选区间有重叠的规则。开始日与截止日均包含在区间内；留空表示不限制。" />
      </div>
      <div className="filter-toolbar">
        <div className="rg-status" role="group" aria-label="按启用状态筛选">
          {STATUS_FILTERS.map(([key, label]) => <button type="button" key={key} className="chip-button"
            aria-pressed={status === key} onClick={() => onStatus(key)}>{label}</button>)}
        </div>
        <div className="filter-actions">{actions}</div>
      </div>
      <div className="rg-result">
        <ResultSummary>
          {filtering ? '筛选结果' : '规则总数'} <strong>{filtered}</strong> 条
          {filtering ? <> · 全部 <strong>{total}</strong> 条</> : null}
        </ResultSummary>
        {chips.length > 0 && <div className="chip-row">
          {chips.map(chip => <Chip key={chip.key} onRemove={chip.clear}>{chip.label}</Chip>)}
          <button type="button" className="text-button" onClick={onClear}>清除全部筛选</button>
        </div>}
      </div>
    </div>
  </section>
}

function LoadError({ message, onRetry }) {
  return <section className="card">
    <p className="inline-alert error rg-error" role="alert">{message}
      {onRetry && <button type="button" className="text-button" onClick={onRetry}>重试</button>}
    </p>
  </section>
}

/* ------------------------------------------------------------------ *
 * 删除二次确认弹窗
 * ------------------------------------------------------------------ */

export function DeleteRuleDialog({
  title, description, detail, path, sessionFetch, onClose, onDone,
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function confirm() {
    setBusy(true)
    setError('')
    try {
      const response = await sessionFetch(path, { method: 'DELETE' })
      if (!response.ok) {
        const problem = await response.json().catch(() => null)
        throw new Error(problem?.error ?? ('删除失败 (' + response.status + ')'))
      }
      onDone()
    } catch (err) {
      setError(err.message)
      setBusy(false)
    }
  }
  return <Modal title={title} busy={busy} onClose={onClose}
    footer={<>
      <button type="button" className="button secondary" disabled={busy} onClick={onClose}>取消</button>
      <button type="button" className="button danger" disabled={busy} onClick={confirm}>
        {busy ? '正在删除…' : '删除规则'}
      </button>
    </>}>
    <p>{description}</p>
    {detail && <p className="rg-dialog-note">{detail}</p>}
    <p className="rg-dialog-note">删除后不可撤销。</p>
    {error && <p className="inline-alert error" role="alert">{error}</p>}
  </Modal>
}

/* ------------------------------------------------------------------ *
 * 返利：按客户类别
 * ------------------------------------------------------------------ */

export function RebateCategoryDialog({
  useResource, api, categoryOptions, categoryError, rows = [], rule = null,
  initialErrors = {}, onClose, onSaved,
}) {
  const formId = useId()
  const rateId = useId()
  const rateErrorId = useId()
  const startsId = useId()
  const endsId = useId()
  const manualCategoryId = useId()
  const editingId = rule?.id ?? null
  const [form, setForm] = useState(() => ({
    scope: 'category',
    category: rule?.category ?? '',
    value: rule ? percentInput(rule.rate_bps) : '',
    enabled: rule ? enabledOf(rule) : true,
    starts_on: dateInput(rule?.starts_on),
    ends_on: dateInput(rule?.ends_on),
  }))
  const [errors, setErrors] = useState(initialErrors)
  const [busy, setBusy] = useState(false)
  const [serverError, setServerError] = useState('')
  const options = Array.isArray(categoryOptions) ? categoryOptions : null
  const categoriesLoading = options === null && !categoryError
  const useCatalog = options !== null && !categoryError
  const unknownCategory = Boolean(form.category) && options !== null &&
    !options.some(choice => String(choice.id) === String(form.category))

  function change(key, value) {
    setForm(current => ({ ...current, [key]: value }))
    setErrors(current => {
      if (!current[key]) return current
      const next = { ...current }
      delete next[key]
      return next
    })
  }

  async function submit(event) {
    event.preventDefault()
    const nextErrors = validateRebateForm(form)
    if (!nextErrors.category && findDuplicateRebate(form, rows, editingId)) {
      nextErrors.category = '该客户类别已有返利规则，请直接编辑原规则。'
    }
    if (Object.keys(nextErrors).length) {
      setErrors(nextErrors)
      setServerError('')
      return
    }
    setBusy(true)
    setServerError('')
    try {
      await api('/admin/rebate-rules', {
        scope: 'category',
        category: form.category.trim(),
        type_id: 1,
        rate_bps: Math.round(Number(form.value) * 100),
        enabled: form.enabled,
        starts_on: form.starts_on || null,
        ends_on: form.ends_on || null,
      })
      onSaved(editingId ? '客户类别返利已更新' : '客户类别返利已保存')
    } catch (err) {
      setServerError(err.message)
      setBusy(false)
    }
  }

  const fieldCount = Object.keys(errors).length
  return <Modal title={editingId ? '编辑客户类别返利' : '新增客户类别返利'}
    description={COPY.categoryIntro} busy={busy} onClose={onClose}
    footer={<>
      <button type="button" className="button secondary" disabled={busy} onClick={onClose}>取消</button>
      <button type="submit" form={formId} className="button primary" disabled={busy}>
        {busy ? '正在保存…' : '保存客户类别返利'}
      </button>
    </>}>
    <form id={formId} className="rg-form" onSubmit={submit} noValidate>
      <p className="rg-note">{COPY.categoryNote}</p>
      {fieldCount > 0 && <p className="inline-alert error" role="alert">请检查表单中的提示后再保存。</p>}
      <div className="rg-form-grid">
        {useCatalog ? <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="categories" label="客户类别" required
            value={form.category} onChange={choice => change('category', String(choice?.id ?? ''))} />
          {errors.category && <FieldError>{errors.category}</FieldError>}
          {unknownCategory && <span className="rg-warning">
            智邦当前未返回此类别：<strong>{form.category}</strong></span>}
        </div> : <Field label="客户类别" htmlFor={manualCategoryId}
          hint={categoryError
            ? '智邦类别档案暂不可用，可直接输入类别标识。'
            : categoriesLoading ? '正在读取智邦类别档案…' : '请选择智邦已有类别。'}>
          <input id={manualCategoryId} type="text" maxLength={80} autoComplete="off" value={form.category}
            disabled={categoriesLoading}
            aria-invalid={errors.category ? 'true' : undefined}
            aria-describedby={errors.category ? manualCategoryId + '-error' : undefined}
            onChange={event => change('category', event.target.value)} />
          {errors.category && <FieldError id={manualCategoryId + '-error'}>{errors.category}</FieldError>}
        </Field>}
        <Field label="返利比例（%）" htmlFor={rateId} hint="0 到 100，可保留两位小数；提交时转换为万分比。">
          <input id={rateId} type="number" inputMode="decimal" min="0" max="100" step="0.01"
            value={form.value} aria-invalid={errors.value ? 'true' : undefined}
            aria-describedby={errors.value ? rateErrorId : undefined}
            onChange={event => change('value', event.target.value)} />
          {errors.value && <FieldError id={rateErrorId}>{errors.value}</FieldError>}
        </Field>
      </div>
      <div className="rg-form-grid rg-date-grid">
        <Field label="生效日" htmlFor={startsId} hint="留空表示立即生效。">
          <input id={startsId} type="date" value={form.starts_on} max={form.ends_on || undefined}
            onChange={event => change('starts_on', event.target.value)} />
        </Field>
        <Field label="截止日（含）" htmlFor={endsId} hint="截止当天仍然有效；留空表示长期有效。">
          <input id={endsId} type="date" value={form.ends_on} min={form.starts_on || undefined}
            onChange={event => change('ends_on', event.target.value)} />
        </Field>
      </div>
      {errors.dates && <p className="field-error" role="alert">{errors.dates}</p>}
      <label className="check-field">
        <input type="checkbox" checked={form.enabled}
          onChange={event => setForm(current => ({ ...current, enabled: event.target.checked }))} />
        启用规则
      </label>
      {rule && <SystemFields rule={rule} />}
      {serverError && <p className="inline-alert error" role="alert">{serverError}</p>}
    </form>
  </Modal>
}

function CategoryRebatePanel({ useResource, api, sessionFetch, categoryOptions, categoryError, setNotice }) {
  const resource = useResource('/admin/rebate-rules?scope=category')
  const rows = Array.isArray(resource.value) ? resource.value : []
  const filters = useRuleFilters(rows, rule => [
    rule.category, categoryLabel(categoryOptions, rule.category), typeNameFor(rule, []),
    rule.source, rule.updated_by,
  ])
  const [editing, setEditing] = useState(null)
  const [deleting, setDeleting] = useState(null)
  const loading = resource.value === null && !resource.error

  function saved(message) {
    setEditing(null)
    setNotice(message)
    resource.refresh()
  }

  return <>
    <section className="card rg-intro">
      <div className="card-title">
        <h2>按客户类别设置返利</h2>
        <p className="muted">{COPY.categoryIntro}</p>
      </div>
      <div className="rg-intro-body">
        <p className="rg-note">{COPY.categoryNote}
          <InfoTip label="覆盖顺序说明">客户指定商品返利覆盖客户全部商品返利，客户全部商品返利覆盖按客户类别设置。
            同一客户与商品下，正常返利与其他种类分别计算后相加。</InfoTip>
        </p>
        <p className="rg-note">本期固定为正常返利，且只支持按比例设置。</p>
      </div>
    </section>

    <ListFilters id="rebate-category" searchLabel="搜索客户类别"
      searchPlaceholder="类别名称或标识" searchTip="按客户类别名称或标识过滤；日期区间按有效期重叠筛选。"
      query={filters.query} onQuery={filters.setQuery}
      range={filters.range} onRange={filters.setRange}
      status={filters.status} onStatus={filters.setStatus}
      total={rows.length} filtered={filters.filtered.length} filtering={filters.filtering}
      chips={filters.chips} onClear={filters.clear}
      actions={<button type="button" className="button primary"
        onClick={() => setEditing({ rule: null })}><PlusIcon />新增客户类别返利</button>} />

    {resource.error && <LoadError message={resource.error} onRetry={resource.refresh} />}
    {loading && <section className="card"><p className="rg-loading" role="status">正在读取客户类别返利…</p></section>}
    {!loading && !resource.error && !rows.length && <section className="card">
      <EmptyState title="暂无客户类别返利规则"
        hint="新增后，该类别客户购买的全部商品将使用这里的正常返利比例。"
        actionLabel="新增客户类别返利" onAction={() => setEditing({ rule: null })} />
    </section>}
    {!loading && !resource.error && rows.length > 0 && !filters.filtered.length && <section className="card">
      <EmptyState title="没有符合筛选条件的规则"
        hint="调整搜索关键词、有效期区间或状态筛选后再试。"
        actionLabel="清除全部筛选" onAction={filters.clear} />
    </section>}
    {filters.filtered.length > 0 && <section className="card">
      <div className="table-scroll">
        <table className="rg-table">
          <thead><tr>
            <th>客户类别</th><th>返利比例</th><th>状态</th><th>有效期（首尾包含）</th>
            <th>版本</th><th>修改</th><th className="rg-actions-head">操作</th>
          </tr></thead>
          <tbody>
            {filters.filtered.map(rule => {
              const unknown = Array.isArray(categoryOptions) &&
                !categoryOptions.some(choice => String(choice.id) === String(rule.category))
              return <tr key={rule.id}>
                <td><span className="rg-name">{categoryLabel(categoryOptions, rule.category)}</span>
                  {unknown && <small className="rg-warning">智邦当前未返回此类别</small>}</td>
                <td className="numeric">{rateText(rule)}</td>
                <td><StatusBadge enabled={enabledOf(rule)} /></td>
                <td>{validityText(rule)}</td>
                <td>{rule.version ?? '—'}</td>
                <td><span>{rule.updated_by ?? '—'}</span><small>{dateTimeText(rule.updated_at)}</small></td>
                <td className="rg-actions-cell">
                  <button type="button" className="text-button" onClick={() => setEditing({ rule })}>编辑</button>
                  <button type="button" className="text-button danger-text" onClick={() => setDeleting(rule)}>删除</button>
                </td>
              </tr>
            })}
          </tbody>
        </table>
      </div>
    </section>}

    {editing && <RebateCategoryDialog useResource={useResource} api={api}
      categoryOptions={categoryOptions} categoryError={categoryError} rows={rows} rule={editing.rule}
      onClose={() => setEditing(null)} onSaved={saved} />}
    {deleting && <DeleteRuleDialog title="删除客户类别返利"
      description={'确定删除客户类别“' + categoryLabel(categoryOptions, deleting.category) + '”的返利规则？'}
      detail="删除后该类别将按覆盖顺序回退到其他返利设置；已产生的历史返利不追溯调整。"
      path={'/admin/rebate-rules/' + deleting.id} sessionFetch={sessionFetch}
      onClose={() => setDeleting(null)}
      onDone={() => { setDeleting(null); setNotice('客户类别返利已删除'); resource.refresh() }} />}
  </>
}

/* ------------------------------------------------------------------ *
 * 返利：按客户（全部商品 / 指定商品）
 * ------------------------------------------------------------------ */

export function RebateCustomerDialog({
  useResource, api, rows = [], types = [], rule = null, initialErrors = {}, onClose, onSaved,
}) {
  const formId = useId()
  const customerId = useId()
  const productId = useId()
  const typeId = useId()
  const methodId = useId()
  const valueId = useId()
  const valueErrorId = useId()
  const startsId = useId()
  const endsId = useId()
  const editingId = rule?.id ?? null
  const [form, setForm] = useState(() => ({
    scope: rule?.scope === 'customer_all' || rule?.scope === 'customer_product' ? rule.scope : 'customer_product',
    customer: rule?.customer_id
      ? { id: String(rule.customer_id), label: rule.customer_name ?? String(rule.customer_id) }
      : null,
    product: rule?.product_id
      ? { id: String(rule.product_id), label: rule.product_name ?? String(rule.product_id) }
      : null,
    unit_id: rule?.unit_id ? String(rule.unit_id) : '',
    type: String(rule?.type_id ?? 1),
    method: rule?.per_unit_cents !== null && rule?.per_unit_cents !== undefined ? 'unit' : 'rate',
    value: rule
      ? (rule.per_unit_cents !== null && rule.per_unit_cents !== undefined
        ? (Number(rule.per_unit_cents) / 100).toFixed(2)
        : percentInput(rule.rate_bps))
      : '',
    enabled: rule ? enabledOf(rule) : true,
    starts_on: dateInput(rule?.starts_on),
    ends_on: dateInput(rule?.ends_on),
  }))
  const [errors, setErrors] = useState(initialErrors)
  const [busy, setBusy] = useState(false)
  const [serverError, setServerError] = useState('')
  const unitsState = useProductUnits(api, form.product?.id)
  const scope = form.scope
  const typeOptions = types.length ? types : [NORMAL_TYPE]
  const isProductScope = scope === 'customer_product'
  const method = isProductScope ? form.method : 'rate'
  const valueLabel = method === 'unit' ? '每销售单位返利（元）' : '返利比例（%）'
  const zeroValue = String(form.value ?? '').trim() !== '' && Number(form.value) === 0
  const guidance = scope === 'customer_all'
    ? '本设置将覆盖的返利：该客户全部商品的正常返利，包括按客户类别设置的返利。'
    : isProductScope && Number(form.type) === 1
      ? '本设置将覆盖的返利：该客户该商品下层的正常返利（客户全部商品返利、客户类别返利）。'
      : isProductScope
        ? '此项将与正常返利及其他种类分别计算后相加。'
        : '请选择商品范围：全部商品只设置正常返利比例，指定商品可按返利种类分别设置。'

  function change(key, value) {
    setForm(current => {
      const next = { ...current, [key]: value }
      if (key === 'scope' && value === 'customer_all') {
        next.type = '1'
        next.method = 'rate'
      }
      // 单位字典随商品变化，换商品后必须重新选单位，避免把旧商品的单位带过去。
      if (key === 'product') next.unit_id = ''
      return next
    })
    setErrors(current => {
      const removed = [key]
      if (key === 'scope') removed.push('product', 'unit_id', 'type', 'method', 'value', 'duplicate')
      if (key === 'product') removed.push('unit_id')
      let changed = false
      const next = { ...current }
      removed.forEach(item => {
        if (next[item]) {
          delete next[item]
          changed = true
        }
      })
      return changed ? next : current
    })
  }

  function errorFor(key) {
    return errors[key] ? <FieldError id={formId + '-' + key + '-error'}>{errors[key]}</FieldError> : null
  }

  async function submit(event) {
    event.preventDefault()
    const nextErrors = validateRebateForm(form)
    if (!Object.keys(nextErrors).length && findDuplicateRebate(form, rows, editingId)) {
      nextErrors.duplicate = '同一客户、商品与返利种类已有设置，请直接编辑原规则。'
    }
    if (Object.keys(nextErrors).length) {
      setErrors(nextErrors)
      setServerError('')
      return
    }
    setBusy(true)
    setServerError('')
    const body = {
      scope: form.scope,
      customer_id: idValue(form.customer.id),
      enabled: form.enabled,
      starts_on: form.starts_on || null,
      ends_on: form.ends_on || null,
      rate_bps: method === 'unit' ? 0 : Math.round(Number(form.value) * 100),
      per_unit_cents: method === 'unit' ? Math.round(Number(form.value) * 100) : null,
    }
    if (form.scope === 'customer_product') {
      body.product_id = idValue(form.product.id)
      body.type_id = Number(form.type)
      body.unit_id = unitIdValue(form.unit_id)
    } else {
      body.type_id = 1
      body.unit_id = null
    }
    try {
      await api('/admin/rebate-rules', body)
      onSaved(editingId
        ? '客户返利已更新'
        : '客户返利已保存')
    } catch (err) {
      setServerError(err.message)
      setBusy(false)
    }
  }

  const fieldCount = Object.keys(errors).length
  return <Modal title={editingId ? '编辑客户返利' : '新增客户返利'}
    description={COPY.customerIntro} busy={busy} onClose={onClose}
    footer={<>
      <button type="button" className="button secondary" disabled={busy} onClick={onClose}>取消</button>
      <button type="submit" form={formId} className="button primary" disabled={busy}>
        {busy ? '正在保存…' : '保存客户返利'}
      </button>
    </>}>
    <form id={formId} className="rg-form" onSubmit={submit} noValidate>
      {fieldCount > 0 && <p className="inline-alert error" role="alert">请检查表单中的提示后再保存。</p>}
      <fieldset className="rg-fieldset" disabled={busy}>
        <legend>商品范围</legend>
        <div className="rg-choices" role="radiogroup" aria-label="商品范围">
          <label className={'rg-choice' + (scope === 'customer_all' ? ' is-active' : '')}>
            <input type="radio" name={formId + '-scope'} checked={scope === 'customer_all'}
              onChange={() => change('scope', 'customer_all')} />
            <span><strong>全部商品</strong><small>该客户购买的全部商品使用同一正常返利比例。</small></span>
          </label>
          <label className={'rg-choice' + (scope === 'customer_product' ? ' is-active' : '')}>
            <input type="radio" name={formId + '-scope'} checked={scope === 'customer_product'}
              onChange={() => change('scope', 'customer_product')} />
            <span><strong>指定商品</strong><small>为一个销售商品设置正常返利或指定返利种类。</small></span>
          </label>
        </div>
        {errors.scope && <FieldError>{errors.scope}</FieldError>}
      </fieldset>

      <div className="rg-form-grid">
        <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="customers" label="客户" required
            value={form.customer?.id ?? ''} onChange={choice => change('customer', choice)} />
          {errorFor('customer')}
        </div>
        {isProductScope && <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="products" label="销售商品" required
            value={form.product?.id ?? ''} onChange={choice => change('product', choice)} />
          {errorFor('product')}
        </div>}
        {isProductScope && <UnitSelect label="单位" value={form.unit_id}
          units={unitsState.units} loading={unitsState.loading} error={unitsState.error}
          disabled={!form.product?.id} placeholder="全部单位"
          hint={method === 'unit'
            ? '只按该单位的明细行判断，不做换算；留空表示全部单位。'
            : '只在该单位的明细行上计算返利，不做换算；留空表示全部单位。'}
          onChange={value => change('unit_id', value)} />}
        {isProductScope && <Field label="返利种类" htmlFor={typeId}>
          <select id={typeId} value={form.type} onChange={event => change('type', event.target.value)}>
            {typeOptions.map(type => <option key={type.id} value={String(type.id)}>{type.name}</option>)}
          </select>
          {errorFor('type')}
        </Field>}
        {isProductScope && <Field label="返利方式" htmlFor={methodId}>
          <select id={methodId} value={form.method}
            onChange={event => { change('method', event.target.value); change('value', '') }}>
            <option value="rate">按成交额比例</option>
            <option value="unit">按销售单位定额</option>
          </select>
          {errorFor('method')}
        </Field>}
        <Field label={valueLabel} htmlFor={valueId}
          hint={method === 'unit' ? '单位：元 / 销售单位，支持两位小数。' : '0 到 100，可保留两位小数。'}>
          <input id={valueId} type="number" inputMode="decimal" step="0.01" min="0"
            max={method === 'unit' ? 100000 : 100} value={form.value}
            aria-invalid={errors.value ? 'true' : undefined}
            aria-describedby={errors.value ? valueErrorId : undefined}
            onChange={event => change('value', event.target.value)} />
          {errors.value && <FieldError id={valueErrorId}>{errors.value}</FieldError>}
        </Field>
      </div>

      <p className="rg-guidance" aria-live="polite">{guidance}
        {zeroValue && method === 'rate' && scope === 'customer_product'
          ? ' 本种类返利为 0，覆盖下层同种类返利。'
          : ''}
      </p>

      <div className="rg-form-grid rg-date-grid">
        <Field label="生效日" htmlFor={startsId} hint="留空表示立即生效。">
          <input id={startsId} type="date" value={form.starts_on} max={form.ends_on || undefined}
            onChange={event => change('starts_on', event.target.value)} />
        </Field>
        <Field label="截止日（含）" htmlFor={endsId} hint="截止当天仍然有效；留空表示长期有效。">
          <input id={endsId} type="date" value={form.ends_on} min={form.starts_on || undefined}
            onChange={event => change('ends_on', event.target.value)} />
        </Field>
      </div>
      {errors.dates && <p className="field-error" role="alert">{errors.dates}</p>}
      {errors.duplicate && <p className="field-error" role="alert">{errors.duplicate}</p>}
      <label className="check-field">
        <input type="checkbox" checked={form.enabled}
          onChange={event => setForm(current => ({ ...current, enabled: event.target.checked }))} />
        启用规则
      </label>
      {rule && <SystemFields rule={rule} />}
      {serverError && <p className="inline-alert error" role="alert">{serverError}</p>}
    </form>
  </Modal>
}

export function CustomerRebatePanel({ useResource, api, sessionFetch, types, setNotice }) {
  const allResource = useResource('/admin/rebate-rules?scope=customer_all')
  const productResource = useResource('/admin/rebate-rules?scope=customer_product')
  const rows = [
    ...(Array.isArray(allResource.value) ? allResource.value : []),
    ...(Array.isArray(productResource.value) ? productResource.value : []),
  ].sort((a, b) => {
    const customer = String(a.customer_name ?? a.customer_id ?? '')
      .localeCompare(String(b.customer_name ?? b.customer_id ?? ''), 'zh-CN')
    if (customer) return customer
    if (a.scope !== b.scope) return a.scope === 'customer_all' ? -1 : 1
    return String(a.product_name ?? '').localeCompare(String(b.product_name ?? ''), 'zh-CN')
  })
  const unitNames = useUnitNames(api, rows.map(rule => rule.product_id))
  const filters = useRuleFilters(rows, rule => [
    rule.customer_name, rule.customer_id, rule.product_name, rule.product_id,
    rule.category, rule.type_name, typeNameFor(rule, types),
  ])
  const [editing, setEditing] = useState(null)
  const [deleting, setDeleting] = useState(null)
  const loading = (allResource.value === null && !allResource.error) ||
    (productResource.value === null && !productResource.error)
  const loadError = allResource.error || productResource.error

  function refresh() {
    allResource.refresh()
    productResource.refresh()
  }
  function saved(message) {
    setEditing(null)
    setNotice(message)
    refresh()
  }

  return <>
    <section className="card rg-intro">
      <div className="card-title">
        <h2>按客户设置返利</h2>
        <p className="muted">{COPY.customerIntro}</p>
      </div>
      <div className="rg-intro-body">
        <p className="rg-note">{COPY.customerNote}</p>
        <p className="rg-note">正常返利设置会覆盖下层同类返利；其他返利种类与正常返利分别计算后相加。</p>
      </div>
    </section>

    <ListFilters id="rebate-customer" searchLabel="搜索客户返利"
      searchPlaceholder="客户、商品、类别或种类名称"
      searchTip="同时匹配客户名称、商品名称、类别与返利种类；日期区间按有效期重叠筛选。"
      query={filters.query} onQuery={filters.setQuery}
      range={filters.range} onRange={filters.setRange}
      status={filters.status} onStatus={filters.setStatus}
      total={rows.length} filtered={filters.filtered.length} filtering={filters.filtering}
      chips={filters.chips} onClear={filters.clear}
      actions={<button type="button" className="button primary"
        onClick={() => setEditing({ rule: null })}><PlusIcon />新增客户返利</button>} />

    {loadError && <LoadError message={loadError} onRetry={refresh} />}
    {loading && !loadError && <section className="card"><p className="rg-loading" role="status">正在读取客户返利…</p></section>}
    {!loading && !loadError && !rows.length && <section className="card">
      <EmptyState title="暂无客户返利规则"
        hint="可以为一个客户的全部商品设置正常返利，或为指定商品按返利种类分别设置。"
        actionLabel="新增客户返利" onAction={() => setEditing({ rule: null })} />
    </section>}
    {!loading && !loadError && rows.length > 0 && !filters.filtered.length && <section className="card">
      <EmptyState title="没有符合筛选条件的规则"
        hint="调整搜索关键词、有效期区间或状态筛选后再试。"
        actionLabel="清除全部筛选" onAction={filters.clear} />
    </section>}
    {filters.filtered.length > 0 && <section className="card">
      <div className="table-scroll">
        <table className="rg-table">
          <thead><tr>
            <th>客户</th><th>商品范围</th><th>返利种类</th><th>返利值</th>
            <th>状态</th><th>有效期（首尾包含）</th><th className="rg-actions-head">操作</th>
          </tr></thead>
          <tbody>
            {filters.filtered.map(rule => <tr key={rule.id}>
              <td><span className="rg-name">{rule.customer_name ?? ('客户 ' + rule.customer_id)}</span>
                {rule.customer_name && <small>客户 {rule.customer_id}</small>}</td>
              <td>{rule.scope === 'customer_all'
                ? <span className="badge">全部商品</span>
                : <><span>{rule.product_name ?? ('商品 ' + rule.product_id)}</span>
                  <small>商品 {rule.product_id}</small></>}</td>
              <td>{typeNameFor(rule, types)}</td>
              <td className="numeric">{rebateRateText(rule,
                unitDisplay(unitNames[rule.product_id], rule.unit_id))}</td>
              <td><StatusBadge enabled={enabledOf(rule)} /></td>
              <td>{validityText(rule)}</td>
              <td className="rg-actions-cell">
                <button type="button" className="text-button" onClick={() => setEditing({ rule })}>编辑</button>
                <button type="button" className="text-button danger-text" onClick={() => setDeleting(rule)}>删除</button>
              </td>
            </tr>)}
          </tbody>
        </table>
      </div>
    </section>}

    {editing && <RebateCustomerDialog useResource={useResource} api={api}
      rows={rows} types={types} rule={editing.rule}
      onClose={() => setEditing(null)} onSaved={saved} />}
    {deleting && <DeleteRuleDialog title="删除客户返利"
      description={deleting.scope === 'customer_all'
        ? '确定删除客户“' + (deleting.customer_name ?? deleting.customer_id) + '”的全部商品返利？'
        : '确定删除客户“' + (deleting.customer_name ?? deleting.customer_id) + '”商品“' +
          (deleting.product_name ?? deleting.product_id) + '”的' + typeNameFor(deleting, types) + '？'}
      detail={deleting.scope === 'customer_all'
        ? '删除后该客户回退到按客户类别设置的返利。'
        : '删除后该客户该商品回退到客户全部商品返利或类别返利。'}
      path={'/admin/rebate-rules/' + deleting.id} sessionFetch={sessionFetch}
      onClose={() => setDeleting(null)}
      onDone={() => { setDeleting(null); setNotice('客户返利已删除'); refresh() }} />}
  </>
}

/* ------------------------------------------------------------------ *
 * 返利种类设置
 * ------------------------------------------------------------------ */

function RebateTypesPanel({ useResource, api, typesResource, setNotice }) {
  const categoryResource = useResource('/admin/rebate-rules?scope=category')
  const allResource = useResource('/admin/rebate-rules?scope=customer_all')
  const productResource = useResource('/admin/rebate-rules?scope=customer_product')
  const types = Array.isArray(typesResource.value) ? typesResource.value : []
  const [name, setName] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [query, setQuery] = useState('')
  const nameId = useId()
  const errorId = useId()

  const references = new Map()
  const countRows = list => (Array.isArray(list) ? list : []).forEach(rule => {
    const id = Number(rule.type_id ?? 1)
    references.set(id, (references.get(id) ?? 0) + 1)
  })
  countRows(categoryResource.value)
  countRows(allResource.value)
  countRows(productResource.value)

  const terms = searchTerms(query)
  const filtered = types.filter(type => matchTerms(terms, [type.id, type.name]))
  const loading = typesResource.value === null && !typesResource.error

  async function submit(event) {
    event.preventDefault()
    const value = name.trim()
    if (!value) return setError('请填写新返利种类名称。')
    if (value.length > 40) return setError('返利种类名称最多 40 个字符。')
    if (types.some(type => String(type.name).trim() === value)) {
      return setError('已有同名返利种类，请更换名称。')
    }
    setBusy(true)
    setError('')
    try {
      await api('/admin/rebate-types', { name: value })
      setName('')
      setNotice('返利种类已添加：' + value)
      typesResource.refresh()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return <>
    <section className="card rg-intro">
      <div className="card-title">
        <h2>返利种类设置</h2>
        <p className="muted">{COPY.typeIntro}</p>
      </div>
      <div className="rg-intro-body">
        <p className="rg-note">{COPY.typeNote}</p>
        <p className="rg-note">只支持新增种类，暂不支持删除或重命名；内置“正常返利”保持不变。</p>
      </div>
    </section>

    <section className="card rg-form-card">
      <div className="card-title"><h2>新增返利种类</h2></div>
      <form className="rg-form" onSubmit={submit} noValidate>
        <div className="rg-form-grid">
          <Field label="新返利种类名称" htmlFor={nameId} hint="最多 40 个字符；同名种类只保留一个。">
            <input id={nameId} type="text" maxLength={40} autoComplete="off" value={name}
              aria-invalid={error ? 'true' : undefined}
              aria-describedby={error ? errorId : undefined}
              onChange={event => { setName(event.target.value); setError('') }} />
            {error && <FieldError id={errorId}>{error}</FieldError>}
          </Field>
          <div className="rg-form-action">
            <button type="submit" className="button primary" disabled={busy || !name.trim()}>
              {busy ? '正在添加…' : '添加返利种类'}
            </button>
          </div>
        </div>
        {typesResource.error && <p className="inline-alert error" role="alert">{typesResource.error}</p>}
      </form>
    </section>

    <section className="card filter-card rg-filter">
      <div className="filter-panel">
        <div className="rg-filter-grid">
          <SearchField id="rebate-type-search" label="搜索返利种类" value={query}
            onChange={setQuery} placeholder="种类 ID 或名称"
            tip="只在已加载的返利种类中过滤。引用情况来自当前返利规则。" />
        </div>
        <div className="rg-result">
          <ResultSummary>种类总数 <strong>{types.length}</strong> 个
            {terms.length ? <> · 筛选结果 <strong>{filtered.length}</strong> 个</> : null}</ResultSummary>
          {terms.length > 0 && <div className="chip-row">
            <Chip onRemove={() => setQuery('')}>搜索：{String(query).trim()}</Chip>
            <button type="button" className="text-button" onClick={() => setQuery('')}>清除筛选</button>
          </div>}
        </div>
      </div>
    </section>

    {loading && <section className="card"><p className="rg-loading" role="status">正在读取返利种类…</p></section>}
    {!loading && <section className="card">
      <div className="table-scroll">
        <table className="rg-table rg-type-table">
          <thead><tr><th>种类 ID</th><th>名称</th><th>引用情况</th></tr></thead>
          <tbody>
            {filtered.map(type => {
              const count = references.get(Number(type.id)) ?? 0
              return <tr key={type.id}>
                <td>{type.id}</td>
                <td><span className="rg-name">{type.name}</span>
                  {Number(type.id) === NORMAL_TYPE.id && <span className="badge builtin">内置</span>}</td>
                <td>{count > 0
                  ? <span>{count} 条返利规则引用</span>
                  : <span className="muted">尚未被返利规则引用</span>}</td>
              </tr>
            })}
            {!filtered.length && <tr><td colSpan={3} className="report-empty">
              {types.length ? '没有匹配的返利种类' : '暂无返利种类'}</td></tr>}
          </tbody>
        </table>
      </div>
    </section>}
  </>
}

/* ------------------------------------------------------------------ *
 * 搭赠档位编辑器（所有客户 / 按客户共用）
 * ------------------------------------------------------------------ */

export function TierFields({ useResource, api, productId, tiers, errors = {}, onChange }) {
  const base = useId()
  const unitNames = useUnitNames(api, [productId, ...tiers.map(tier => tier.gift_product?.id)])
  const [businessTypes, setBusinessTypes] = useState(SPLIT_BUSINESS_TYPES)
  const [optionsDegraded, setOptionsDegraded] = useState(true)
  useEffect(() => {
    let active = true
    // 拆分行的业务类型最终写进合同明细 4102：编辑器只展示服务端有效选项，
    // 不能把兜底的 赠送/促销/样品 混进权威列表；降级时服务端只给默认项，
    // 保存还会再校验一次，避免存下命中后才被试算拒绝的配置。
    api('/business-type-options')
      .then(data => {
        if (!active) return
        const values = normalizeBusinessTypeOptions(data?.options).map(option => option.value)
        setBusinessTypes(values.length ? values : SPLIT_BUSINESS_TYPES)
        setOptionsDegraded(!values.length || !!data?.degraded)
      })
      .catch(() => {
        if (!active) return
        setBusinessTypes(SPLIT_BUSINESS_TYPES)
        setOptionsDegraded(true)
      })
    return () => { active = false }
  }, [api])
  function update(index, key, value) {
    onChange(tiers.map((tier, position) => position === index ? { ...tier, [key]: value } : tier))
  }
  function remove(index) {
    onChange(tiers.filter((tier, position) => position !== index))
  }
  // 赠品商品变了，赠品单位字典也变了，必须重新选择。
  function updateGift(index, choice) {
    onChange(tiers.map((tier, position) => position === index
      ? { ...tier, gift_product: choice, gift_unit_id: '' }
      : tier))
  }
  function updateSplit(index, split) {
    onChange(tiers.map((tier, position) => position === index ? { ...tier, split } : tier))
  }
  function updateSplitRow(index, rowIndex, key, value) {
    updateSplit(index, updateSplitRowAt(tiers[index].split, rowIndex, key, value))
  }
  function removeSplitRow(index, rowIndex) {
    updateSplit(index, removeSplitRowAt(tiers[index].split, rowIndex))
  }
  return <div className="rg-tiers">
    <div className="rg-tier-head">
      <h3>搭赠档位</h3>
      <span className="rg-note">最多 {MAX_TIERS} 档，当前 {tiers.length} 档</span>
    </div>
    {errors.tiers && <p className="field-error" role="alert">{errors.tiers}</p>}
    {tiers.map((tier, index) => {
      const prefix = 'tier-' + index + '-'
      const buyError = errors[prefix + 'buy_quantity']
      const giftError = errors[prefix + 'gift_product']
      const quantityError = errors[prefix + 'gift_quantity']
      const labelError = errors[prefix + 'label']
      const repeatError = errors[prefix + 'repeat']
      const maxUsesError = errors[prefix + 'max_uses']
      const split = Array.isArray(tier.split) ? tier.split : []
      const buyUnits = unitNames[productId] ?? []
      const giftUnits = unitNames[tier.gift_product?.id] ?? []
      const buyUnitMissing = tier.buy_unit_id && buyUnits.length > 0 &&
        !buyUnits.some(unit => String(unit.unit_id) === String(tier.buy_unit_id))
      const giftUnitMissing = tier.gift_unit_id && giftUnits.length > 0 &&
        !giftUnits.some(unit => String(unit.unit_id) === String(tier.gift_unit_id))
      return <div className="rg-tier" key={index}>
        <div className="rg-tier-head">
          <h3>档位 {index + 1}</h3>
          <button type="button" className="text-button danger-text" onClick={() => remove(index)}>
            删除档位 {index + 1}
          </button>
          {split.length === 0 && <button type="button" className="text-button"
            onClick={() => updateSplit(index, addSplitRow([]))}>拆分赠品</button>}
        </div>
        <div className="rg-tier-fields">
          <Field label="买入门槛" htmlFor={base + '-' + index + '-buy'}
            hint="按销售单位数量填写，1 到 100000 的整数。">
            <input id={base + '-' + index + '-buy'} type="number" inputMode="numeric" min="1" max="100000"
              step="1" value={tier.buy_quantity} aria-invalid={buyError ? 'true' : undefined}
              onChange={event => update(index, 'buy_quantity', event.target.value)} />
            {buyError && <FieldError>{buyError}</FieldError>}
          </Field>
          <UnitSelect label="购买单位" value={tier.buy_unit_id} units={buyUnits}
            disabled={!productId} placeholder="任意单位"
            error={buyUnitMissing ? '该购买单位已不在商品档案中，请重新选择。' : ''}
            hint="只在该单位的销售行上按数量判断，不做换算。"
            onChange={value => update(index, 'buy_unit_id', value)} />
          <div className="rg-field">
            <CatalogSelect useResource={useResource} kind="products" label="赠品商品" required
              value={tier.gift_product?.id ?? ''} onChange={choice => updateGift(index, choice)} />
            {giftError && <FieldError>{giftError}</FieldError>}
          </div>
          <UnitSelect label="赠品单位" value={tier.gift_unit_id} units={giftUnits}
            disabled={!tier.gift_product?.id} placeholder="默认单位"
            error={giftUnitMissing ? '该赠品单位已不在商品档案中，请重新选择。' : ''}
            hint="赠品按该单位生成，不做换算。"
            onChange={value => update(index, 'gift_unit_id', value)} />
          <Field label="每档赠送数量" htmlFor={base + '-' + index + '-quantity'}
            hint="1 到 100000 的整数。">
            <input id={base + '-' + index + '-quantity'} type="number" inputMode="numeric" min="1" max="100000"
              step="1" value={tier.gift_quantity} aria-invalid={quantityError ? 'true' : undefined}
              onChange={event => update(index, 'gift_quantity', event.target.value)} />
            {quantityError && <FieldError>{quantityError}</FieldError>}
          </Field>
          <Field label="规则名称" htmlFor={base + '-' + index + '-label'}
            hint="例如“买十赠一”，最多 120 个字符。">
            <input id={base + '-' + index + '-label'} type="text" maxLength={MAX_LABEL}
              value={tier.label} aria-invalid={labelError ? 'true' : undefined}
              onChange={event => update(index, 'label', event.target.value)} />
            {labelError && <FieldError>{labelError}</FieldError>}
          </Field>
          <Field label="赠送方式" htmlFor={base + '-' + index + '-repeat'}>
            <select id={base + '-' + index + '-repeat'} value={tier.repeat}
              aria-invalid={repeatError ? 'true' : undefined}
              onChange={event => update(index, 'repeat', event.target.value)}>
              <option value="once">达标只赠一次</option>
              <option value="repeat">每满门槛赠一次</option>
            </select>
            {repeatError && <FieldError>{repeatError}</FieldError>}
          </Field>
          {tier.repeat === 'repeat' && <Field label="单订单最多触发次数"
            htmlFor={base + '-' + index + '-max'} hint="留空表示不限制；填写需为 1 到 100000 的整数。">
            <input id={base + '-' + index + '-max'} type="number" inputMode="numeric" min="1" max="100000"
              step="1" value={tier.max_uses} aria-invalid={maxUsesError ? 'true' : undefined}
              onChange={event => update(index, 'max_uses', event.target.value)} />
            {maxUsesError && <FieldError>{maxUsesError}</FieldError>}
          </Field>}
        </div>
        {split.length > 0 && <div className="rg-split">
          <div className="rg-tier-head">
            <h3>赠品拆分（可选）</h3>
            <span className="rg-note">合计 {splitQuantityTotal(split)} / 应赠 {tier.gift_quantity || '—'}</span>
          </div>
          {optionsDegraded && <p className="rg-note" role="status">
            智邦业务类型选项暂不可用，当前只显示可用/兜底选项；保存时仍按服务端有效选项校验。
          </p>}
          {split.map((row, rowIndex) => {
            const rowPrefix = prefix + 'split-' + rowIndex + '-'
            const rowQuantityError = errors[rowPrefix + 'quantity']
            const rowTypeError = errors[rowPrefix + 'business_type']
            const rowLabelError = errors[rowPrefix + 'label']
            const rowId = base + '-' + index + '-split-' + rowIndex
            return <div className="rg-split-row" key={rowIndex}>
              <Field label="数量" htmlFor={rowId + '-quantity'} hint="1 到 100000 的整数。">
                <input id={rowId + '-quantity'} type="number" inputMode="numeric" min="1" max="100000"
                  step="1" value={row.quantity} aria-invalid={rowQuantityError ? 'true' : undefined}
                  onChange={event => updateSplitRow(index, rowIndex, 'quantity', event.target.value)} />
                {rowQuantityError && <FieldError>{rowQuantityError}</FieldError>}
              </Field>
              <Field label="业务类型" htmlFor={rowId + '-type'}>
                <select id={rowId + '-type'} value={row.business_type}
                  aria-invalid={rowTypeError ? 'true' : undefined}
                  onChange={event => updateSplitRow(index, rowIndex, 'business_type', event.target.value)}>
                  {!businessTypes.includes(row.business_type) &&
                    <option value={row.business_type}>
                      {row.business_type ? row.business_type + '（当前不可用，请改选）' : '请选择业务类型'}
                    </option>}
                  {businessTypes.map(value => <option key={value} value={value}>{value}</option>)}
                </select>
                {rowTypeError && <FieldError>{rowTypeError}</FieldError>}
              </Field>
              <Field label="名称（可选）" htmlFor={rowId + '-label'} hint="留空时沿用档位名称。">
                <input id={rowId + '-label'} type="text" maxLength={MAX_LABEL} value={row.label}
                  aria-invalid={rowLabelError ? 'true' : undefined}
                  onChange={event => updateSplitRow(index, rowIndex, 'label', event.target.value)} />
                {rowLabelError && <FieldError>{rowLabelError}</FieldError>}
              </Field>
              <div className="rg-split-remove">
                <button type="button" className="text-button danger-text"
                  onClick={() => removeSplitRow(index, rowIndex)}>删除拆分行 {rowIndex + 1}</button>
              </div>
            </div>
          })}
          {errors[prefix + 'split'] && <p className="field-error" role="alert">{errors[prefix + 'split']}</p>}
          {errors[prefix + 'split-total'] && <p className="field-error" role="alert">{errors[prefix + 'split-total']}</p>}
          <div className="rg-tier-foot">
            <button type="button" className="button secondary" disabled={split.length >= MAX_SPLIT_ROWS}
              onClick={() => updateSplit(index, addSplitRow(split))}><PlusIcon />添加拆分行</button>
            {split.length >= MAX_SPLIT_ROWS && <span className="rg-note">已达 {MAX_SPLIT_ROWS} 行上限。</span>}
          </div>
        </div>}
      </div>
    })}
    <div className="rg-tier-foot">
      <button type="button" className="button secondary" disabled={tiers.length >= MAX_TIERS}
        onClick={() => onChange([...tiers, blankTier()])}><PlusIcon />添加档位</button>
      {tiers.length >= MAX_TIERS && <span className="rg-note">已达 {MAX_TIERS} 档上限。</span>}
    </div>
    <p className="rg-note">多个档位同时达标时，仅使用买入门槛最高的一档。</p>
  </div>
}

/* ------------------------------------------------------------------ *
 * 搭赠：面向所有客户
 * ------------------------------------------------------------------ */

export function GiftAllDialog({
  useResource, api, rows = [], rule = null, initialErrors = {}, onClose, onSaved,
}) {
  const formId = useId()
  const startsId = useId()
  const endsId = useId()
  const editingId = rule?.id ?? null
  const [form, setForm] = useState(() => blankGiftForm({
    scope: 'all',
    product: rule
      ? { id: String(rule.product_id), label: rule.product_name ?? String(rule.product_id) }
      : null,
    enabled: rule ? enabledOf(rule) : true,
    starts_on: dateInput(rule?.starts_on),
    ends_on: dateInput(rule?.ends_on),
    tiers: rule?.tiers?.length ? rule.tiers.map(tierToForm) : [blankTier()],
  }))
  const [errors, setErrors] = useState(initialErrors)
  const [busy, setBusy] = useState(false)
  const [serverError, setServerError] = useState('')

  function change(key, value) {
    setForm(current => {
      const next = { ...current, [key]: value }
      // 销售商品变了，购买单位字典也变了，档位里的购买单位必须重新选择。
      if (key === 'product') {
        next.tiers = clearTierBuyUnits(next.tiers)
      }
      return next
    })
    setErrors(current => {
      if (!current[key]) return current
      const next = { ...current }
      delete next[key]
      return next
    })
  }

  function updateTiers(tiers) {
    setForm(current => ({ ...current, tiers }))
    setErrors(current => withoutTierErrors(current))
  }

  async function submit(event) {
    event.preventDefault()
    const nextErrors = validateGiftForm(form)
    if (!Object.keys(nextErrors).length && findDuplicateGift(form, rows, editingId)) {
      nextErrors.duplicate = '该销售商品已有面向所有客户的搭赠规则，请直接编辑原规则。'
    }
    if (Object.keys(nextErrors).length) {
      setErrors(nextErrors)
      setServerError('')
      return
    }
    setBusy(true)
    setServerError('')
    try {
      await api('/admin/gift-rules', {
        scope: 'all',
        product_id: idValue(form.product.id),
        no_auto_gift: false,
        enabled: form.enabled,
        starts_on: form.starts_on || null,
        ends_on: form.ends_on || null,
        tiers: form.tiers.map(tierPayload),
      })
      onSaved(editingId ? '商品搭赠规则已更新' : '商品搭赠规则已保存')
    } catch (err) {
      setServerError(err.message)
      setBusy(false)
    }
  }

  return <Modal title={editingId ? '编辑所有客户商品搭赠' : '新增所有客户商品搭赠'}
    description={COPY.giftAllIntro} busy={busy} onClose={onClose}
    footer={<>
      <button type="button" className="button secondary" disabled={busy} onClick={onClose}>取消</button>
      <button type="submit" form={formId} className="button primary" disabled={busy}>
        {busy ? '正在保存…' : '保存所有客户商品搭赠'}
      </button>
    </>}>
    <form id={formId} className="rg-form" onSubmit={submit} noValidate>
      <p className="rg-note">{COPY.giftAllNote}</p>
      {Object.keys(errors).length > 0 && <p className="inline-alert error" role="alert">请检查表单中的提示后再保存。</p>}
      <div className="rg-form-grid">
        <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="products" label="销售商品" required
            value={form.product?.id ?? ''} disabled={Boolean(editingId)}
            onChange={choice => change('product', choice)} />
          {errors.product && <FieldError>{errors.product}</FieldError>}
          {editingId && <span className="rg-note">销售商品是业务主键，保存后不可修改；如需更换请删除后新建。</span>}
        </div>
      </div>
      <div className="rg-form-grid rg-date-grid">
        <Field label="生效日" htmlFor={startsId} hint="留空表示立即生效。">
          <input id={startsId} type="date" value={form.starts_on} max={form.ends_on || undefined}
            onChange={event => change('starts_on', event.target.value)} />
        </Field>
        <Field label="截止日（含）" htmlFor={endsId} hint="截止当天仍然有效；留空表示长期有效。">
          <input id={endsId} type="date" value={form.ends_on} min={form.starts_on || undefined}
            onChange={event => change('ends_on', event.target.value)} />
        </Field>
      </div>
      {errors.dates && <p className="field-error" role="alert">{errors.dates}</p>}
      <label className="check-field">
        <input type="checkbox" checked={form.enabled}
          onChange={event => setForm(current => ({ ...current, enabled: event.target.checked }))} />
        启用规则
      </label>
      <TierFields useResource={useResource} api={api} productId={form.product?.id}
        tiers={form.tiers} errors={errors} onChange={updateTiers} />
      {errors.duplicate && <p className="field-error" role="alert">{errors.duplicate}</p>}
      {rule && <SystemFields rule={rule} />}
      {serverError && <p className="inline-alert error" role="alert">{serverError}</p>}
    </form>
  </Modal>
}

function GiftAllPanel({ useResource, api, sessionFetch, setNotice, onShowCustomer }) {
  const resource = useResource('/admin/gift-rules?scope=all')
  const rows = Array.isArray(resource.value) ? resource.value : []
  const unitNames = useUnitNames(api, rows.flatMap(rule => [
    rule.product_id, ...(rule.tiers ?? []).map(tier => tier.gift_product_id),
  ]))
  const filters = useRuleFilters(rows, rule => [
    rule.product_name, rule.product_id,
    ...(rule.tiers ?? []).flatMap(tier => [tier.gift_product_name, tier.gift_product_id, tier.label]),
  ])
  const [editing, setEditing] = useState(null)
  const [deleting, setDeleting] = useState(null)
  const loading = resource.value === null && !resource.error

  function saved(message) {
    setEditing(null)
    setNotice(message)
    resource.refresh()
  }

  return <>
    <section className="card rg-intro">
      <div className="card-title">
        <h2>面向所有客户的商品搭赠</h2>
        <p className="muted">{COPY.giftAllIntro}</p>
      </div>
      <div className="rg-intro-body">
        <p className="rg-note">{COPY.giftAllNote}</p>
        <p className="rg-note">{COPY.giftAllCover}
          <button type="button" className="text-button" onClick={onShowCustomer}>查看已设置客户搭赠</button>
        </p>
      </div>
    </section>

    <ListFilters id="gift-all" searchLabel="搜索商品搭赠"
      searchPlaceholder="销售商品、赠品或规则名称"
      searchTip="同时匹配销售商品、赠品商品与档位规则名称；日期区间按有效期重叠筛选。"
      query={filters.query} onQuery={filters.setQuery}
      range={filters.range} onRange={filters.setRange}
      status={filters.status} onStatus={filters.setStatus}
      total={rows.length} filtered={filters.filtered.length} filtering={filters.filtering}
      chips={filters.chips} onClear={filters.clear}
      actions={<button type="button" className="button primary"
        onClick={() => setEditing({ rule: null })}><PlusIcon />新增商品搭赠规则</button>} />

    {resource.error && <LoadError message={resource.error} onRetry={resource.refresh} />}
    {loading && <section className="card"><p className="rg-loading" role="status">正在读取商品搭赠规则…</p></section>}
    {!loading && !resource.error && !rows.length && <section className="card">
      <EmptyState title="暂无面向所有客户的商品搭赠规则"
        hint="为一个销售商品设置档位后，所有客户购买该商品时都会按档位自动搭赠。"
        actionLabel="新增商品搭赠规则" onAction={() => setEditing({ rule: null })} />
    </section>}
    {!loading && !resource.error && rows.length > 0 && !filters.filtered.length && <section className="card">
      <EmptyState title="没有符合筛选条件的规则"
        hint="调整搜索关键词、有效期区间或状态筛选后再试。"
        actionLabel="清除全部筛选" onAction={filters.clear} />
    </section>}
    {filters.filtered.length > 0 && <section className="card">
      <div className="table-scroll">
        <table className="rg-table">
          <thead><tr>
            <th>销售商品</th><th>搭赠档位</th><th>状态</th><th>有效期（首尾包含）</th>
            <th>修改</th><th className="rg-actions-head">操作</th>
          </tr></thead>
          <tbody>
            {filters.filtered.map(rule => <tr key={rule.id}>
              <td><span className="rg-name">{rule.product_name ?? ('商品 ' + rule.product_id)}</span>
                <small>商品 {rule.product_id}</small></td>
              <td><Tooltip content={<span className="rg-tier-list">
                {sortedTiers(rule).map(tier => <span key={(tier.buy_unit_id ?? 'any') + ':' + tier.buy_quantity}>
                  {giftTierLine(tier, unitNames[rule.product_id] ?? [],
                    unitNames[tier.gift_product_id] ?? [])}（{tier.label}）
                </span>)}
              </span>} align="start">
                <span className="rg-tier-brief">{giftTierBrief(rule, unitNames)}</span>
              </Tooltip></td>
              <td><StatusBadge enabled={enabledOf(rule)} /></td>
              <td>{validityText(rule)}</td>
              <td><span>{rule.updated_by ?? '—'}</span><small>{dateTimeText(rule.updated_at)}</small></td>
              <td className="rg-actions-cell">
                <button type="button" className="text-button" onClick={() => setEditing({ rule })}>编辑</button>
                <button type="button" className="text-button danger-text" onClick={() => setDeleting(rule)}>删除</button>
              </td>
            </tr>)}
          </tbody>
        </table>
      </div>
    </section>}

    {editing && <GiftAllDialog useResource={useResource} api={api} rows={rows} rule={editing.rule}
      onClose={() => setEditing(null)} onSaved={saved} />}
    {deleting && <DeleteRuleDialog title="删除商品搭赠规则"
      description={'确定删除商品“' + (deleting.product_name ?? deleting.product_id) + '”面向所有客户的搭赠规则？'}
      detail="删除后所有客户都不再使用这组档位；已设置的客户搭赠仍然有效。"
      path={'/admin/gift-rules/' + deleting.id} sessionFetch={sessionFetch}
      onClose={() => setDeleting(null)}
      onDone={() => { setDeleting(null); setNotice('商品搭赠规则已删除'); resource.refresh() }} />}
  </>
}

/* ------------------------------------------------------------------ *
 * 搭赠：按客户
 * ------------------------------------------------------------------ */

export function GiftCustomerDialog({
  useResource, api, rows = [], rule = null, initialErrors = {}, onClose, onSaved,
}) {
  const formId = useId()
  const startsId = useId()
  const endsId = useId()
  const editingId = rule?.id ?? null
  const [form, setForm] = useState(() => blankGiftForm({
    scope: 'customer',
    customer: rule?.customer_id
      ? { id: String(rule.customer_id), label: rule.customer_name ?? String(rule.customer_id) }
      : null,
    product: rule?.product_id
      ? { id: String(rule.product_id), label: rule.product_name ?? String(rule.product_id) }
      : null,
    no_auto_gift: Boolean(rule?.no_auto_gift),
    enabled: rule ? enabledOf(rule) : true,
    starts_on: dateInput(rule?.starts_on),
    ends_on: dateInput(rule?.ends_on),
    tiers: rule?.tiers?.length ? rule.tiers.map(tierToForm) : [blankTier()],
  }))
  const [errors, setErrors] = useState(initialErrors)
  const [busy, setBusy] = useState(false)
  const [serverError, setServerError] = useState('')
  const arrangement = form.no_auto_gift ? ARRANGEMENT_NONE : ARRANGEMENT_TIERS

  function change(key, value) {
    setForm(current => {
      const next = { ...current, [key]: value }
      // 销售商品变了，购买单位字典也变了：档位里的购买单位必须重新选择，
      // 否则会留下一份「单位不在新商品档案里」的规则，永远命中不了。
      if (key === 'product') {
        next.tiers = next.tiers.map(tier => ({ ...tier, buy_unit_id: '' }))
      }
      return next
    })
    setErrors(current => {
      let next = current
      if (key === 'no_auto_gift') next = withoutTierErrors(next)
      if (key === 'product') next = withoutTierErrors(next)
      if (!next[key]) return next
      const copy = { ...next }
      delete copy[key]
      return copy
    })
  }

  function updateTiers(tiers) {
    setForm(current => ({ ...current, tiers }))
    setErrors(current => withoutTierErrors(current))
  }

  async function submit(event) {
    event.preventDefault()
    const nextErrors = validateGiftForm(form)
    if (!Object.keys(nextErrors).length && findDuplicateGift(form, rows, editingId)) {
      nextErrors.duplicate = '该客户与商品已有搭赠规则，请直接编辑原规则。'
    }
    if (Object.keys(nextErrors).length) {
      setErrors(nextErrors)
      setServerError('')
      return
    }
    setBusy(true)
    setServerError('')
    try {
      await api('/admin/gift-rules', {
        scope: 'customer',
        customer_id: idValue(form.customer.id),
        product_id: idValue(form.product.id),
        no_auto_gift: form.no_auto_gift,
        enabled: form.enabled,
        starts_on: form.starts_on || null,
        ends_on: form.ends_on || null,
        tiers: form.no_auto_gift ? [] : form.tiers.map(tierPayload),
      })
      onSaved(editingId ? '客户商品搭赠已更新' : '客户商品搭赠已保存')
    } catch (err) {
      setServerError(err.message)
      setBusy(false)
    }
  }

  return <Modal title={editingId ? '编辑客户商品搭赠' : '新增客户商品搭赠'}
    description={COPY.giftCustomerIntro} busy={busy} onClose={onClose}
    footer={<>
      <button type="button" className="button secondary" disabled={busy} onClick={onClose}>取消</button>
      <button type="submit" form={formId} className="button primary" disabled={busy}>
        {busy ? '正在保存…' : '保存客户商品搭赠'}
      </button>
    </>}>
    <form id={formId} className="rg-form" onSubmit={submit} noValidate>
      <p className="rg-note">{COPY.giftCustomerNote}</p>
      {Object.keys(errors).length > 0 && <p className="inline-alert error" role="alert">请检查表单中的提示后再保存。</p>}
      <div className="rg-form-grid">
        <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="customers" label="客户" required
            value={form.customer?.id ?? ''} onChange={choice => change('customer', choice)} />
          {errors.customer && <FieldError>{errors.customer}</FieldError>}
        </div>
        <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="products" label="销售商品" required
            value={form.product?.id ?? ''} disabled={Boolean(editingId)}
            onChange={choice => change('product', choice)} />
          {errors.product && <FieldError>{errors.product}</FieldError>}
          {editingId && <span className="rg-note">客户与销售商品是业务主键，保存后不可修改。</span>}
        </div>
      </div>

      <fieldset className="rg-fieldset">
        <legend>自动搭赠安排</legend>
        <div className="rg-choices" role="radiogroup" aria-label="自动搭赠安排">
          <label className={'rg-choice' + (arrangement === ARRANGEMENT_TIERS ? ' is-active' : '')}>
            <input type="radio" name={formId + '-arrangement'} checked={arrangement === ARRANGEMENT_TIERS}
              onChange={() => change('no_auto_gift', false)} />
            <span><strong>按本页档位赠送</strong>
              <small>生效期内由这里的档位接管该客户商品的自动搭赠。</small></span>
          </label>
          <label className={'rg-choice' + (arrangement === ARRANGEMENT_NONE ? ' is-active' : '')}>
            <input type="radio" name={formId + '-arrangement'} checked={arrangement === ARRANGEMENT_NONE}
              onChange={() => change('no_auto_gift', true)} />
            <span><strong>不自动搭赠</strong>
              <small>明确约定该客户购买此商品时不参与任何自动搭赠。</small></span>
          </label>
        </div>
        <p className="rg-note">{COPY.giftCustomerDisable}</p>
      </fieldset>

      <div className="rg-form-grid rg-date-grid">
        <Field label="生效日" htmlFor={startsId} hint="留空表示立即生效。">
          <input id={startsId} type="date" value={form.starts_on} max={form.ends_on || undefined}
            onChange={event => change('starts_on', event.target.value)} />
        </Field>
        <Field label="截止日（含）" htmlFor={endsId} hint="截止当天仍然有效；留空表示长期有效。">
          <input id={endsId} type="date" value={form.ends_on} min={form.starts_on || undefined}
            onChange={event => change('ends_on', event.target.value)} />
        </Field>
      </div>
      {errors.dates && <p className="field-error" role="alert">{errors.dates}</p>}
      <label className="check-field">
        <input type="checkbox" checked={form.enabled}
          onChange={event => setForm(current => ({ ...current, enabled: event.target.checked }))} />
        启用规则
      </label>

      {form.no_auto_gift
        ? <p className="rg-guidance">保存后，该客户购买此商品时不会自动搭赠；停用或删除本规则后恢复通用商品搭赠。</p>
        : <TierFields useResource={useResource} api={api} productId={form.product?.id}
          tiers={form.tiers} errors={errors} onChange={updateTiers} />}
      {errors.duplicate && <p className="field-error" role="alert">{errors.duplicate}</p>}
      {rule && <SystemFields rule={rule} />}
      {serverError && <p className="inline-alert error" role="alert">{serverError}</p>}
    </form>
  </Modal>
}

function GiftCustomerPanel({ useResource, api, sessionFetch, setNotice }) {
  const resource = useResource('/admin/gift-rules?scope=customer')
  const rows = Array.isArray(resource.value) ? resource.value : []
  const unitNames = useUnitNames(api, rows.flatMap(rule => [
    rule.product_id, ...(rule.tiers ?? []).map(tier => tier.gift_product_id),
  ]))
  const filters = useRuleFilters(rows, rule => [
    rule.customer_name, rule.customer_id, rule.product_name, rule.product_id,
    ...(rule.tiers ?? []).flatMap(tier => [tier.gift_product_name, tier.gift_product_id, tier.label]),
  ])
  const [editing, setEditing] = useState(null)
  const [deleting, setDeleting] = useState(null)
  const loading = resource.value === null && !resource.error

  function saved(message) {
    setEditing(null)
    setNotice(message)
    resource.refresh()
  }

  return <>
    <section className="card rg-intro">
      <div className="card-title">
        <h2>按客户设置商品搭赠</h2>
        <p className="muted">{COPY.giftCustomerIntro}</p>
      </div>
      <div className="rg-intro-body">
        <p className="rg-note">{COPY.giftCustomerNote}</p>
        <p className="rg-note">{COPY.giftCustomerDisable}</p>
      </div>
    </section>

    <ListFilters id="gift-customer" searchLabel="搜索客户商品搭赠"
      searchPlaceholder="客户、商品、赠品或规则名称"
      searchTip="同时匹配客户名称、销售商品、赠品商品与档位规则名称；日期区间按有效期重叠筛选。"
      query={filters.query} onQuery={filters.setQuery}
      range={filters.range} onRange={filters.setRange}
      status={filters.status} onStatus={filters.setStatus}
      total={rows.length} filtered={filters.filtered.length} filtering={filters.filtering}
      chips={filters.chips} onClear={filters.clear}
      actions={<button type="button" className="button primary"
        onClick={() => setEditing({ rule: null })}><PlusIcon />新增客户商品搭赠</button>} />

    {resource.error && <LoadError message={resource.error} onRetry={resource.refresh} />}
    {loading && <section className="card"><p className="rg-loading" role="status">正在读取客户商品搭赠…</p></section>}
    {!loading && !resource.error && !rows.length && <section className="card">
      <EmptyState title="暂无按客户设置的商品搭赠"
        hint="为客户与销售商品的组合设置独立档位，或明确约定不自动搭赠。"
        actionLabel="新增客户商品搭赠" onAction={() => setEditing({ rule: null })} />
    </section>}
    {!loading && !resource.error && rows.length > 0 && !filters.filtered.length && <section className="card">
      <EmptyState title="没有符合筛选条件的规则"
        hint="调整搜索关键词、有效期区间或状态筛选后再试。"
        actionLabel="清除全部筛选" onAction={filters.clear} />
    </section>}
    {filters.filtered.length > 0 && <section className="card">
      <div className="table-scroll">
        <table className="rg-table">
          <thead><tr>
            <th>客户</th><th>销售商品</th><th>自动搭赠安排</th><th>状态</th>
            <th>有效期（首尾包含）</th><th>修改</th><th className="rg-actions-head">操作</th>
          </tr></thead>
          <tbody>
            {filters.filtered.map(rule => <tr key={rule.id}>
              <td><span className="rg-name">{rule.customer_name ?? ('客户 ' + rule.customer_id)}</span>
                {rule.customer_name && <small>客户 {rule.customer_id}</small>}</td>
              <td><span>{rule.product_name ?? ('商品 ' + rule.product_id)}</span>
                <small>商品 {rule.product_id}</small></td>
              <td>{rule.no_auto_gift
                ? <span className="badge cancelled">不自动搭赠</span>
                : <Tooltip content={<span className="rg-tier-list">
                  {sortedTiers(rule).map(tier => <span key={(tier.buy_unit_id ?? 'any') + ':' + tier.buy_quantity}>
                    {giftTierLine(tier, unitNames[rule.product_id] ?? [],
                      unitNames[tier.gift_product_id] ?? [])}（{tier.label}）
                  </span>)}
                </span>} align="start">
                  <span className="rg-tier-brief">{giftTierBrief(rule, unitNames)}</span>
                </Tooltip>}</td>
              <td><StatusBadge enabled={enabledOf(rule)} /></td>
              <td>{validityText(rule)}</td>
              <td><span>{rule.updated_by ?? '—'}</span><small>{dateTimeText(rule.updated_at)}</small></td>
              <td className="rg-actions-cell">
                <button type="button" className="text-button" onClick={() => setEditing({ rule })}>编辑</button>
                <button type="button" className="text-button danger-text" onClick={() => setDeleting(rule)}>删除</button>
              </td>
            </tr>)}
          </tbody>
        </table>
      </div>
    </section>}

    {editing && <GiftCustomerDialog useResource={useResource} api={api} rows={rows} rule={editing.rule}
      onClose={() => setEditing(null)} onSaved={saved} />}
    {deleting && <DeleteRuleDialog title="删除客户商品搭赠"
      description={'确定删除客户“' + (deleting.customer_name ?? deleting.customer_id) + '”商品“' +
        (deleting.product_name ?? deleting.product_id) + '”的搭赠规则？'}
      detail="删除后该客户该商品恢复通用商品搭赠（若已设置）。"
      path={'/admin/gift-rules/' + deleting.id} sessionFetch={sessionFetch}
      onClose={() => setDeleting(null)}
      onDone={() => { setDeleting(null); setNotice('客户商品搭赠已删除'); resource.refresh() }} />}
  </>
}

/* ------------------------------------------------------------------ *
 * 页面导出
 * ------------------------------------------------------------------ */

const REBATE_TABS = [
  { key: 'category', label: '按客户类别设置返利' },
  { key: 'customer', label: '按客户设置返利' },
  { key: 'types', label: '返利种类设置' },
]

const GIFT_TABS = [
  { key: 'all', label: '面向所有客户的商品搭赠' },
  { key: 'customer', label: '按客户设置商品搭赠' },
]

export function RebateRulesPage({
  useResource, api, sessionFetch, identity, initialTab = 'customer',
}) {
  const [tab, setTab] = useState(initialTab)
  const [notice, setNotice] = useState('')
  const [reloadKey, setReloadKey] = useState(0)
  const typesResource = useResource('/admin/rebate-types')
  const categoriesResource = useResource('/catalog?kind=categories')
  const types = Array.isArray(typesResource.value) ? typesResource.value : []
  const categoryOptions = Array.isArray(categoriesResource.value) ? categoriesResource.value : null

  if (identity && identity.can_manage_rules === false) {
    return <section className="card">
      <div className="card-title"><h2>无权维护返利规则</h2>
        <p className="muted">只有管理员可以维护返利与搭赠规则。</p></div>
    </section>
  }

  return <div className="column rg-page">
    <div className="rg-page-head">
      <Tabs tabs={REBATE_TABS} value={tab} onChange={key => { setTab(key); setNotice('') }}
        label="返利规则设置" idPrefix="rebate" />
      <div className="rg-page-actions">
        <PolicyImport kind="rebate-rules" api={api} showNotice={false} onImported={() => {
          setReloadKey(value => value + 1)
          setNotice('返利规则已批量导入，当前列表已刷新。')
        }} />
      </div>
    </div>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    <div key={reloadKey} role="tabpanel" id={'rebate-panel-' + tab} aria-labelledby={'rebate-tab-' + tab}>
      {tab === 'category' && <CategoryRebatePanel useResource={useResource} api={api}
        sessionFetch={sessionFetch} categoryOptions={categoryOptions}
        categoryError={categoriesResource.error} setNotice={setNotice} />}
      {tab === 'customer' && <CustomerRebatePanel useResource={useResource} api={api}
        sessionFetch={sessionFetch} types={types} setNotice={setNotice} />}
      {tab === 'types' && <RebateTypesPanel useResource={useResource} api={api}
        typesResource={typesResource} setNotice={setNotice} />}
    </div>
  </div>
}

export function GiftRulesPage({
  useResource, api, sessionFetch, identity, initialTab = 'customer',
}) {
  const [tab, setTab] = useState(initialTab)
  const [notice, setNotice] = useState('')
  const [reloadKey, setReloadKey] = useState(0)

  if (identity && identity.can_manage_rules === false) {
    return <section className="card">
      <div className="card-title"><h2>无权维护搭赠规则</h2>
        <p className="muted">只有管理员可以维护返利与搭赠规则。</p></div>
    </section>
  }

  return <div className="column rg-page">
    <div className="rg-page-head">
      <Tabs tabs={GIFT_TABS} value={tab} onChange={key => { setTab(key); setNotice('') }}
        label="搭赠规则设置" idPrefix="gift" />
      <div className="rg-page-actions">
        <PolicyImport kind="gift-rules" api={api} showNotice={false} onImported={() => {
          setReloadKey(value => value + 1)
          setNotice('搭赠规则已批量导入，当前列表已刷新。')
        }} />
      </div>
    </div>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    <div key={reloadKey} role="tabpanel" id={'gift-panel-' + tab} aria-labelledby={'gift-tab-' + tab}>
      {tab === 'all' && <GiftAllPanel useResource={useResource} api={api} sessionFetch={sessionFetch}
        setNotice={setNotice} onShowCustomer={() => { setTab('customer'); setNotice('') }} />}
      {tab === 'customer' && <GiftCustomerPanel useResource={useResource} api={api}
        sessionFetch={sessionFetch} setNotice={setNotice} />}
    </div>
  </div>
}
