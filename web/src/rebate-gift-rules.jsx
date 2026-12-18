import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { PolicyImport } from './policy-import.jsx'
import { Chip, DateRange, Field, InfoTip, ResultSummary, SearchField, Tooltip } from './ui.jsx'
import {
  giftTierBrief, giftTierLine, rebateRateText, rebateRuleKey, rebateFormKey,
} from './rule-units.js'
import { businessTypeChoices, businessTypeOptionsState } from './line-business-types.js'
import { protectPolicyRequests, POLICY_ACCESS } from './session-refresh.js'
import { isPolicySchemaConflict, policySchemaConflictMessage, readPolicyDeleteError } from './policy-schema.js'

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
  giftCustomerNote: '客户商品搭赠与通用商品搭赠可叠加：客户档位未达门槛时，通用档位照常生效；只有有效的客户「不自动搭赠」才阻断通用档位。',
  giftCustomerDisable: '"不自动搭赠"是一条可启用的明确约定；"停用规则"表示该规则退出计算，并恢复通用商品搭赠。',
}

const MAX_TIERS = 25
const MAX_LABEL = 120
const MIN_GIFT_SPLIT_SEGMENTS = 2
const MAX_GIFT_SPLIT_SEGMENTS = 10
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

export function percentText(bps) {
  if (bps === null || bps === undefined || bps === '') return '—'
  return (Number(bps) / 100).toFixed(2).replace(/\.?0+$/, '') + '%'
}

export function percentInput(bps) {
  if (bps === null || bps === undefined) return ''
  return String(Number(bps) / 100)
}

function rateText(rule) {
  return rebateRateText(rule)
}

export function dateInput(value) {
  return value ? String(value).slice(0, 10) : ''
}

function dateText(value) {
  return value ? String(value).slice(0, 10) : '不限'
}

export function validityText(rule) {
  if (!rule) return '—'
  if (!rule.starts_on && !rule.ends_on) return '长期有效'
  return dateText(rule.starts_on) + ' 至 ' + dateText(rule.ends_on)
}

function dateTimeText(value) {
  if (!value) return '—'
  return String(value).replace('T', ' ').slice(0, 16)
}

export function enabledOf(rule) {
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

export function typeNameFor(rule, types) {
  if (rule?.type_name) return rule.type_name
  const id = Number(rule?.type_id ?? 1)
  const match = (types ?? []).find(type => Number(type.id) === id)
  if (match) return match.name
  return id === 1 ? NORMAL_TYPE.name : '返利种类 ' + id
}

export function sortedTiers(rule) {
  return [...(rule?.tiers ?? [])].sort((a, b) => Number(a.buy_quantity) - Number(b.buy_quantity))
}

export function blankTier() {
  return {
    buy_quantity: '', gift_product: null,
    gift_quantity: '1', label: '', repeat: 'once', max_uses: '', split: null,
  }
}

/* ---------- 搭赠档位拆分（item 46）：表单还原、序列化与选项状态 ---------- */

export function blankSplitSegment(businessType = '') {
  return { quantity: '1', business_type: businessType }
}

/** 服务端 tiers[].split → 表单段：数量转字符串，业务类型原样保留（历史失效值也回显）。 */
export function splitToForm(split) {
  return (Array.isArray(split) ? split : []).map(segment => ({
    quantity: segment?.quantity === null || segment?.quantity === undefined ? '' : String(segment.quantity),
    business_type: String(segment?.business_type ?? ''),
  }))
}

/** 表单段 → 请求 tiers[].split；取消拆分（空/null/缺省）返回 null，由 tierPayload 省略该字段。 */
export function splitPayload(split) {
  const segments = (Array.isArray(split) ? split : []).map(segment => ({
    quantity: parseInteger(segment?.quantity),
    business_type: String(segment?.business_type ?? '').trim(),
  }))
  return segments.length ? segments : null
}

/** 当前拆分数量合计；非法数量按 0 计，由校验提示。 */
export function giftSplitTotal(split) {
  return (Array.isArray(split) ? split : []).reduce((total, segment) => {
    const quantity = parseInteger(segment?.quantity)
    return Number.isInteger(quantity) && quantity > 0 ? total + quantity : total
  }, 0)
}

/** 规则列表里拆分档位的摘要：拆分赠品行：1×赠送、1×促销；未拆分返回空串。 */
export function giftSplitBrief(tier) {
  const split = tier?.split
  if (!Array.isArray(split) || !split.length) return ''
  return '拆分赠品行：' + split.map(segment => {
    const quantity = parseInteger(segment?.quantity)
    const type = String(segment?.business_type ?? '').trim()
    return (Number.isInteger(quantity) ? quantity : '—') + '×' + (type || '—')
  }).join('、')
}

/**
 * 拆分业务类型选项状态：只认服务端真实选项（GET /api/business-type-options）。
 * degraded、请求失败或空列表一律不可用于新增/启用拆分，前端绝不提供硬编码兜底选项；
 * stale 使用最近一次成功列表并提示。纯函数，node --test 可直接断言。
 */
export function giftSplitTypesState(payload = null, fetchError = '') {
  const status = businessTypeOptionsState(payload, { error: fetchError })
  const ready = !status.usingFallback && !status.degraded && status.options.length > 0
  return {
    options: ready ? status.options : [],
    ready,
    stale: ready && status.stale,
    loading: payload === null && !fetchError,
    error: fetchError || '',
    degraded: !ready && !fetchError,
  }
}

export function tierToForm(tier) {
  return {
    buy_quantity: tier?.buy_quantity === null || tier?.buy_quantity === undefined ? '' : String(tier.buy_quantity),
    gift_product: tier?.gift_product_id
      ? { id: String(tier.gift_product_id), label: tier.gift_product_name ?? String(tier.gift_product_id) }
      : null,
    gift_quantity: tier?.gift_quantity === null || tier?.gift_quantity === undefined ? '' : String(tier.gift_quantity),
    label: tier?.label ?? '',
    repeat: tier?.repeat ? 'repeat' : 'once',
    max_uses: tier?.max_uses === null || tier?.max_uses === undefined ? '' : String(tier.max_uses),
    split: tier?.split?.length ? splitToForm(tier.split) : null,
  }
}

export function tierPayload(tier) {
  const repeat = tier.repeat === 'repeat'
  const maxUses = repeat && String(tier.max_uses ?? '').trim() !== '' ? parseInteger(tier.max_uses) : null
  const payload = {
    buy_quantity: parseInteger(tier.buy_quantity),
    gift_product_id: idValue(tier.gift_product?.id),
    gift_quantity: parseInteger(tier.gift_quantity),
    label: String(tier.label ?? '').trim(),
    repeat,
    max_uses: maxUses,
  }
  // 取消拆分（或未启用拆分）时直接省略 split，不传空数组或 null。
  const split = splitPayload(tier.split)
  if (split) payload.split = split
  return payload
}

/**
 * 保存报文里的档位：与界面一致——「不自动搭赠」时档位表单隐藏且不提交 tiers（空数组），
 * 其余模式按档位编辑态序列化。提交守卫与请求体共用这一处判断，避免隐藏的表单草稿拦住保存。
 */
export function giftSubmitTiers(form) {
  if (form?.no_auto_gift) return []
  return (form?.tiers ?? []).map(tierPayload)
}

function withoutTierErrors(errors) {
  let changed = false
  const next = { ...errors }
  Object.keys(next).forEach(key => {
    // split_enabled 由档位拆分状态推导，档位、商品或搭赠安排一变就失效，一并清掉。
    if (key.startsWith('tier-') || key === 'tiers' || key === 'duplicate' || key === 'split_enabled') {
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
      errors.value = form.method === 'unit' ? '请填写每主单位返利。' : '请填写返利比例。'
    } else {
      const value = parseNumber(raw)
      if (!Number.isFinite(value)) errors.value = '请填写有效数字。'
      else if (form.method === 'rate' && (value < 0 || value > 100)) errors.value = '返利比例需在 0 到 100 之间。'
      else if (form.method === 'unit' && value < 0) errors.value = '每主单位返利不能小于 0。'
      else if (form.method === 'unit' && value > 100000) errors.value = '每主单位返利金额超出上限，请核对。'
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
    const buyKey = buy
    if (!String(tier.buy_quantity ?? '').trim()) errors[prefix + 'buy_quantity'] = '请填写买入门槛。'
    else if (!Number.isInteger(buy) || buy < 1 || buy > 100000) errors[prefix + 'buy_quantity'] = '买入门槛需为 1 到 100000 的整数。'
    else if (seen.has(buyKey)) errors[prefix + 'buy_quantity'] = '买入门槛与档位 ' + (seen.get(buyKey) + 1) + ' 重复。'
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
    // 拆分段：启用了拆分编辑（tier.split 为数组）才校验；业务类型是否仍在服务端
    // 选项里只作警示，不在这里拦截——历史失效值允许保留原值停用保存。
    const split = Array.isArray(tier.split) ? tier.split : []
    if (split.length) {
      if (split.length < MIN_GIFT_SPLIT_SEGMENTS) {
        errors[prefix + 'split'] = '拆分赠品行至少需要 ' + MIN_GIFT_SPLIT_SEGMENTS + ' 段；不拆分请点「取消拆分」。'
      } else if (split.length > MAX_GIFT_SPLIT_SEGMENTS) {
        errors[prefix + 'split'] = '拆分赠品行最多 ' + MAX_GIFT_SPLIT_SEGMENTS + ' 段。'
      }
      split.forEach((segment, segmentIndex) => {
        const segmentPrefix = prefix + 'split-' + segmentIndex + '-'
        const rawQuantity = String(segment?.quantity ?? '').trim()
        const quantity = parseInteger(rawQuantity)
        if (!rawQuantity) errors[segmentPrefix + 'quantity'] = '请填写该段数量。'
        else if (!Number.isInteger(quantity) || quantity < 1) errors[segmentPrefix + 'quantity'] = '每段数量需为正整数。'
        if (!String(segment?.business_type ?? '').trim()) errors[segmentPrefix + 'business_type'] = '请选择该段业务类型。'
      })
      const giftOfTier = parseInteger(tier.gift_quantity)
      if (Number.isInteger(giftOfTier) && giftOfTier >= 1) {
        const total = giftSplitTotal(split)
        if (total !== giftOfTier) {
          errors[prefix + 'split'] = '拆分数量合计 ' + total + ' 须等于每档赠送数量 ' + giftOfTier + '。'
        }
      }
    }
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

export function Tabs({ tabs, value, onChange, label, idPrefix, activateOnFocus = true }) {
  const refs = useRef([])
  const [focusIndex, setFocusIndex] = useState(null)
  const current = Math.max(0, tabs.findIndex(tab => tab.key === value))
  // 按需取数的 Tab 用「移动焦点 + Enter/Space 激活」：方向键跨过多个 Tab 时不会逐个触发请求。
  function activate(index) {
    setFocusIndex(null)
    onChange(tabs[index].key)
    refs.current[index]?.focus()
  }
  function handleKeyDown(event, index) {
    let next = null
    if (event.key === 'ArrowRight') next = (index + 1) % tabs.length
    else if (event.key === 'ArrowLeft') next = (index - 1 + tabs.length) % tabs.length
    else if (event.key === 'Home') next = 0
    else if (event.key === 'End') next = tabs.length - 1
    else if (!activateOnFocus && (event.key === 'Enter' || event.key === ' ')) {
      event.preventDefault()
      activate(index)
      return
    }
    if (next === null) return
    event.preventDefault()
    if (activateOnFocus) activate(next)
    else {
      setFocusIndex(next)
      refs.current[next]?.focus()
    }
  }
  return <div className="rg-tabs" role="tablist" aria-label={label} aria-orientation="horizontal">
    {tabs.map((tab, index) => <button type="button" key={tab.key} role="tab"
      id={idPrefix + '-tab-' + tab.key} className="rg-tab"
      aria-selected={value === tab.key} aria-controls={idPrefix + '-panel-' + tab.key}
      tabIndex={focusIndex === null ? (index === current ? 0 : -1) : (index === focusIndex ? 0 : -1)}
      ref={node => { refs.current[index] = node }}
      onClick={() => activate(index)}
      onFocus={() => { if (!activateOnFocus) setFocusIndex(index) }}
      onBlur={() => setFocusIndex(null)}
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

export function useRuleFilters(rows, values) {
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

export function ListFilters({
  id, searchLabel, searchPlaceholder, searchTip, query, onQuery, range, onRange,
  status, onStatus, total, filtered, filtering, chips, onClear, actions, unavailable = false,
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
        {!unavailable && <ResultSummary>
          {filtering ? '筛选结果' : '规则总数'} <strong>{filtered}</strong> 条
          {filtering ? <> · 全部 <strong>{total}</strong> 条</> : null}
        </ResultSummary>}
        {chips.length > 0 && <div className="chip-row">
          {chips.map(chip => <Chip key={chip.key} onRemove={chip.clear}>{chip.label}</Chip>)}
          <button type="button" className="text-button" onClick={onClear}>清除全部筛选</button>
        </div>}
      </div>
    </div>
  </section>
}

export function BulkRules({ kind, rows, filtered, sessionFetch, refresh }) {
  const [selected, setSelected] = useState([])
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState('')
  const [status, setStatus] = useState('all')
  const [query, setQuery] = useState('')
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const candidates = (rows ?? []).filter(rule => status === 'all' || Boolean(rule.enabled) === (status === 'enabled'))
    .filter(rule => !from || !rule.ends_on || rule.ends_on >= from)
    .filter(rule => !to || !rule.starts_on || rule.starts_on <= to)
    .filter(rule => !query || JSON.stringify(rule).toLowerCase().includes(query.toLowerCase()))
  const visibleRows = candidates
  const rowIds = (rows ?? []).map(row => row.id).join(',')
  useEffect(() => { setSelected(current => current.filter(id => (rows ?? []).some(row => row.id === id))) }, [kind, rowIds])
  const visible = visibleRows.map(row => row.id)
  const overLimit = selected.length > 500
  const toggleAll = checked => setSelected(checked ? visible : [])
  async function run(action) {
    if (!selected.length) return
    const maxBatch = 500
    if (selected.length > maxBatch) { setResult('一次最多选择 500 条规则，请缩小筛选范围后重试。'); return }
    const label = action === 'disable' ? '停用' : '永久删除'
    const labelKind = kind === 'mixed' ? '返利/搭赠' : kind === 'gift' ? '搭赠' : '返利'
    if (!window.confirm(`将${label}${action === 'delete' ? '（删除不可撤销）' : ''}已选的 ${selected.length} 条${labelKind}规则，是否继续？`)) return
    setBusy(true); setResult('')
    try {
      const response = await sessionFetch('/admin/rules/bulk', { method: 'POST', ...POLICY_ACCESS,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ kind, action, ids: selected }) })
      const data = await response.json()
      if (!response.ok) throw new Error(data.error || data.message || '批量操作失败')
      setResult(`已${label} ${data.changed} 条规则。`); setSelected([]); refresh()
    } catch (error) { setResult(`操作失败：${error.message}`) } finally { setBusy(false) }
  }
  return <div className="rg-bulk-tools">
    <label>状态 <select value={status} onChange={event => setStatus(event.target.value)}><option value="all">全部</option><option value="enabled">已启用</option><option value="disabled">已停用</option></select></label>
    <label>有效期从 <input type="date" value={from} onChange={event => setFrom(event.target.value)} /></label>
    <label>至 <input type="date" value={to} onChange={event => setTo(event.target.value)} /></label>
    <label>关键词 <input type="search" value={query} onChange={event => setQuery(event.target.value)} placeholder="名称、条件、规则内容" /></label>
    <p>预览：{visibleRows.length} 条{kind === 'gift' ? '搭赠' : '返利'}规则符合筛选条件（客户范围完整规则）；逐条勾选后可批量操作。</p>
    <label><input type="checkbox" checked={visible.length > 0 && visible.every(id => selected.includes(id))}
      onChange={event => toggleAll(event.target.checked)} />选择当前筛选结果（{visible.length} 条）</label>
    <span>已选 {selected.length} 条</span>
    {overLimit && <span className="inline-alert error" role="alert">一次最多批量操作 500 条规则，请缩小筛选范围。</span>}
    <button type="button" className="button secondary" disabled={!selected.length || overLimit || busy} onClick={() => run('disable')}>批量停用</button>
    <button type="button" className="button danger" disabled={!selected.length || overLimit || busy} onClick={() => run('delete')}>批量删除</button>
    {result && <span role="status">{result}</span>}
    <details><summary>逐条选择</summary><div className="rg-bulk-selection">{visibleRows.map(rule => <label key={rule.id}>
      <input type="checkbox" checked={selected.includes(rule.id)} onChange={event => setSelected(current => event.target.checked
        ? [...current, rule.id] : current.filter(id => id !== rule.id))} />
      {rule.customer_name ?? rule.product_name ?? rule.category ?? ('规则 ' + rule.id)} · ID {rule.id}
    </label>)}</div></details>
  </div>
}

export function LoadError({ message, onRetry, importReadBlocked = false }) {
  return <section className="card card-body">
    <p className="inline-alert error rg-error" role="alert">{message}
      {importReadBlocked ? <span> 请使用页顶的「重试读取规则」恢复读取后再编辑。</span>
        : onRetry && <button type="button" className="text-button" onClick={onRetry}>重试</button>}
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
      const response = await sessionFetch(path, { method: 'DELETE', ...POLICY_ACCESS })
      if (!response.ok) {
        throw await readPolicyDeleteError(response, '删除失败')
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
  ;({ api, useResource } = protectPolicyRequests({ api, useResource }))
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
      setServerError(isPolicySchemaConflict(err) ? policySchemaConflictMessage(err) : err.message)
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

export function CategoryRebatePanel({ useResource, api, sessionFetch, categoryOptions, categoryError, setNotice, ruleList = null }) {
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
  const automaticList = useResource(ruleList ? null : '/admin/rebate-rules?scope=category')
  const resource = ruleList ?? automaticList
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
      total={rows.length} filtered={filters.filtered.length} filtering={filters.filtering} unavailable={resource.value === null}
      chips={filters.chips} onClear={filters.clear}
      actions={<><button type="button" className="button primary" disabled={resource.value === null}
        onClick={() => setEditing({ rule: null })}><PlusIcon />新增客户类别返利</button></>} />

    {resource.error && <LoadError message={resource.error} onRetry={resource.refresh} importReadBlocked={resource.importReadBlocked} />}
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
  ;({ api, useResource } = protectPolicyRequests({ api, useResource }))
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
  const scope = form.scope
  const typeOptions = types.length ? types : [NORMAL_TYPE]
  const isProductScope = scope === 'customer_product'
  const method = isProductScope ? form.method : 'rate'
  const valueLabel = method === 'unit' ? '每主单位返利（元）' : '返利比例（%）'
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
      return next
    })
    setErrors(current => {
      const removed = [key]
      if (key === 'scope') removed.push('product', 'type', 'method', 'value', 'duplicate')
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
    } else {
      body.type_id = 1
    }
    try {
      await api('/admin/rebate-rules', body)
      onSaved(editingId
        ? '客户返利已更新'
        : '客户返利已保存')
    } catch (err) {
      setServerError(isPolicySchemaConflict(err) ? policySchemaConflictMessage(err) : err.message)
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
            <option value="unit">按主单位定额</option>
          </select>
          {errorFor('method')}
        </Field>}
        <Field label={valueLabel} htmlFor={valueId}
          hint={method === 'unit' ? '元 / 商品主单位，支持两位小数。' : '0 到 100，可保留两位小数。'}>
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
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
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
      actions={<><button type="button" className="button primary" onClick={() => setEditing({ rule: null })}><PlusIcon />新增客户返利</button></>} />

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
              <td className="numeric">{rebateRateText(rule)}</td>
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

export function RebateTypesPanel({ useResource, api, typesResource, setNotice }) {
  ;({ api, useResource } = protectPolicyRequests({ api, useResource }))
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
      <form className="card-body rg-form" onSubmit={submit} noValidate>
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

/* ------------------------------------------------------------------ *
 * 搭赠档位拆分编辑器（item 46）：增删段、数量与业务类型、失效值警示
 * 业务类型选项只来自服务端真实选项，无法核验时禁止新增/启用拆分并可重试。
 * ------------------------------------------------------------------ */

export function GiftSplitFields({ split = [], total = 0, errors = {}, options = [], typesReady,
  typesStatus, onRetryTypes, onSplitChange, inputPrefix: propsInputPrefix }) {
  function updateSegment(index, key, value) {
    onSplitChange(split.map((segment, position) => position === index ? { ...segment, [key]: value } : segment))
  }
  function removeSegment(index) {
    onSplitChange(split.filter((segment, position) => position !== index))
  }
  const segmentError = errors.split
  const totalMismatch = segmentError && /合计/.test(segmentError)
  // 服务端选项暂不可用（降级/为空/失败）：不出假选项、禁用新增/启用，给出重试。
  const typesBlocked = !typesReady && !typesStatus?.loading
  const status = typesStatus ?? {}
  return <div className="rg-split" data-testid="gift-split-editor">
    <div className="rg-tier-head">
      <h4>拆分赠品行</h4>
      <span className="rg-note">2–10 段，各段数量合计须等于每档赠送数量</span>
    </div>
    {status.loading && <p className="rg-note" role="status">正在读取业务类型选项…</p>}
    {status.stale && <p className="rg-note" role="status">使用的是最近一次成功获取的业务类型选项。</p>}
    {typesBlocked && <p className="inline-alert error" role="alert">
      {status.error || '当前无法核验业务类型选项，暂不能新增或启用拆分。'}
      {onRetryTypes && <button type="button" className="text-button" onClick={onRetryTypes}>重试</button>}
    </p>}
    {segmentError && !totalMismatch && <p className="field-error" role="alert">{segmentError}</p>}
    {split.map((segment, index) => {
      // 段序号必须进 DOM id：同一档位多段、多档位之间都不得复用同一 id，
      // 否则 label htmlFor 与错误提示（aria-describedby）无法区分各段。
      const inputPrefix = propsInputPrefix + '-' + index
      const quantityError = errors['split-' + index + '-quantity']
      const typeError = errors['split-' + index + '-business_type']
      const storedType = String(segment?.business_type ?? '').trim()
      // 历史失效值：只警示和回显，可保留停用或换成有效选项后再启用。
      const staleValue = storedType && !(options ?? []).some(option => option.value === storedType)
      const choices = businessTypeChoices(options, staleValue ? storedType : '')
      return <div className="rg-split-segment" key={index}>
        <Field label={'段 ' + (index + 1) + ' 数量'} htmlFor={inputPrefix + '-quantity'}
          hint="1 到 100000 的整数。">
          <input id={inputPrefix + '-quantity'} type="number" inputMode="numeric" min="1" step="1"
            value={segment?.quantity ?? ''} aria-invalid={quantityError ? 'true' : undefined}
            aria-describedby={quantityError ? inputPrefix + '-quantity-error' : undefined}
            onChange={event => updateSegment(index, 'quantity', event.target.value)} />
          {quantityError && <FieldError id={inputPrefix + '-quantity-error'}>{quantityError}</FieldError>}
        </Field>
        <div className="rg-field">
          <span className="field-label">
            <label htmlFor={inputPrefix + '-type'}>{'段 ' + (index + 1) + ' 业务类型'}</label>
          </span>
          <select id={inputPrefix + '-type'} value={storedType} disabled={typesBlocked}
            aria-invalid={typeError || staleValue ? 'true' : undefined}
            aria-describedby={typeError ? inputPrefix + '-type-error' : undefined}
            onChange={event => updateSegment(index, 'business_type', event.target.value)}>
            {storedType && !(choices ?? []).some(choice => choice.value === storedType) &&
              <option value={storedType}>{'旧值：' + storedType + '（不在当前选项）'}</option>}
            {(choices ?? []).length === 0 && <option value="">无可用业务类型选项</option>}
            {(choices ?? []).map(option => <option key={option.value} value={option.value}
              disabled={option.historical || undefined}>{option.label}</option>)}
          </select>
          {typeError && <FieldError id={inputPrefix + '-type-error'}>{typeError}</FieldError>}
          {staleValue && <span className="rg-warning" role="status">
            业务类型「{storedType}」不在当前选项，保留原值只能停用保存；改选有效选项后才能启用。</span>}
        </div>
        <button type="button" className="text-button danger-text rg-split-remove"
          aria-label={'删除拆分段 ' + (index + 1)} onClick={() => removeSegment(index)}>删除段 {index + 1}</button>
      </div>
    })}
    <div className="rg-split-foot">
      <button type="button" className="button secondary" disabled={!typesReady || split.length >= MAX_GIFT_SPLIT_SEGMENTS}
        onClick={() => onSplitChange([...split, blankSplitSegment(options[0]?.value ?? '')])}>
        <PlusIcon />添加拆分段
      </button>
      <span className="rg-note" aria-live="polite">当前合计 {giftSplitTotal(split)} / 每档赠送 {total}</span>
      {split.length >= MAX_GIFT_SPLIT_SEGMENTS && <span className="rg-note">已达 {MAX_GIFT_SPLIT_SEGMENTS} 段上限。</span>}
    </div>
    {totalMismatch && <p className="field-error" role="alert">{segmentError}</p>}
    <p className="rg-note">拆分后同一档位按各段生成多行赠品，仍不参与金额与返利；4089 优惠政策沿本档位规则名。</p>
  </div>
}

export function TierFields({ useResource, api, productId, tiers, errors = {}, onChange, splitTypes = null,
  onToggleSplit = null, splitTypesOverride = null, busy = false, updateTier = null }) {
  const base = useId()
  const effectiveSplitTypes = splitTypesOverride ?? splitTypes
  // 降级 / 加载失败 / 空选项：不能新勾选「拆分赠品行」制造新拆分；
  // 已拆分的档位仍可取消勾选（合法逃生通道），由弹窗提交前检查拦住无效启用。
  const splitToggleBlocked = effectiveSplitTypes ? !effectiveSplitTypes.ready && !effectiveSplitTypes.loading : false
  const splitToggleReason = !effectiveSplitTypes || effectiveSplitTypes.loading ? ''
    : effectiveSplitTypes.error || '当前无法核验业务类型选项，暂不能新增拆分。'
  function update(index, key, value) {
    onChange(tiers.map((tier, position) => position === index ? (updateTier?.(tier, key, value) ?? { ...tier, [key]: value }) : tier))
  }
  function remove(index) {
    onChange(tiers.filter((tier, position) => position !== index))
  }
  // 赠品商品变了，赠品单位字典也变了，必须重新选择。
  function updateGift(index, choice) {
    onChange(tiers.map((tier, position) => position === index
      ? { ...tier, gift_product: choice }
      : tier))
  }
  // fieldset disabled 会禁用内部全部表单控件（含档案选择与档位删除），保存期间避免并发改档位。
  return <fieldset className="rg-tiers rg-tier-fieldset" disabled={busy || undefined} aria-busy={busy || undefined}>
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
      return <div className="rg-tier" key={index}>
        <div className="rg-tier-head">
          <h3>档位 {index + 1}</h3>
          <span className="rg-tier-head-actions">
            {onToggleSplit && <span className="rg-split-toggle-block">
              <label className="check-field rg-split-toggle" title={splitToggleBlocked ? splitToggleReason : undefined}>
                <input type="checkbox" checked={Array.isArray(tier.split)}
                  disabled={splitToggleBlocked && !Array.isArray(tier.split) || undefined}
                  aria-label={'档位 ' + (index + 1) + '拆分赠品行'}
                  onChange={event => onToggleSplit(index)(event)} />
                拆分赠品行
              </label>
            </span>}
            <button type="button" className="text-button danger-text" onClick={() => remove(index)}>
              删除档位 {index + 1}
            </button>
          </span>
        </div>
        <div className="rg-tier-fields">
          <Field label="买入门槛" htmlFor={base + '-' + index + '-buy'}
            hint="按销售商品主单位填写，混合销售单位精确换算后合量。1 到 100000 的整数。">
            <input id={base + '-' + index + '-buy'} type="number" inputMode="numeric" min="1" max="100000"
              step="1" value={tier.buy_quantity} aria-invalid={buyError ? 'true' : undefined}
              onChange={event => update(index, 'buy_quantity', event.target.value)} />
            {buyError && <FieldError>{buyError}</FieldError>}
          </Field>
          <div className="rg-field">
            <CatalogSelect useResource={useResource} kind="products" label="赠品商品" required
              value={tier.gift_product?.id ?? ''} onChange={choice => updateGift(index, choice)} />
            {giftError && <FieldError>{giftError}</FieldError>}
          </div>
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
        {tier.split && effectiveSplitTypes && <GiftSplitFields split={tier.split}
          total={Number.isInteger(parseInteger(tier.gift_quantity)) ? parseInteger(tier.gift_quantity) : 0}
          errors={Object.fromEntries(Object.entries(errors)
            .filter(([key]) => key.startsWith(prefix + 'split'))
            .map(([key, value]) => [key.slice(prefix.length), value]))}
          options={effectiveSplitTypes.options}
          typesReady={effectiveSplitTypes.ready}
          typesStatus={effectiveSplitTypes}
          onRetryTypes={effectiveSplitTypes.retry}
          inputPrefix={base + '-' + index + '-split'}
          onSplitChange={next => update(index, 'split', next)} />}
      </div>
    })}
    <div className="rg-tier-foot">
      <button type="button" className="button secondary" disabled={tiers.length >= MAX_TIERS}
        onClick={() => onChange([...tiers, blankTier()])}><PlusIcon />添加档位</button>
      {tiers.length >= MAX_TIERS && <span className="rg-note">已达 {MAX_TIERS} 档上限。</span>}
    </div>
    <p className="rg-note">多个档位同时达标时，仅使用买入门槛最高的一档。</p>
  </fieldset>
}

/**
 * 搭赠弹窗的拆分业务类型选项：弹窗加载时拉一次 GET /api/business-type-options，
 * 只用服务端真实选项，绝不硬编码兜底。重试带 refresh=1 跳过后端缓存。
 */
export function useGiftSplitTypes(fetch) {
  const [state, setState] = useState(() => ({
    options: [], ready: false, stale: false, loading: true, error: '', degraded: true,
  }))
  const [refresh, setRefresh] = useState(0)
  useEffect(() => {
    let active = true
    setState(previous => ({ ...previous, loading: true, error: '' }))
    fetch('/business-type-options' + (refresh > 0 ? '?refresh=1' : ''), undefined, 'GET', { access: 'optional' })
      .then(payload => {
        if (active) setState({ ...giftSplitTypesState(payload), retry: () => setRefresh(value => value + 1) })
      })
      .catch(error => {
        if (active) setState({
          ...giftSplitTypesState(null, error.message),
          retry: () => setRefresh(value => value + 1),
        })
      })
    return () => { active = false }
  }, [refresh])
  return state
}

export function toggleSplit(tier, enable, firstOption = '') {
  if (enable) return Array.isArray(tier.split) && tier.split.length ? tier.split : [blankSplitSegment(firstOption)]
  return null
}

/**
 * 启用态含拆分档位的提交前检查（客户与所有客户弹窗共用）：
 * 选项降级 / 为空 / 加载失败时，不能发起启用拆分的保存——后端也会拦，
 * 但前端应先拦住并给出可读错误，避免无效请求。停用保存与无拆分规则不受影响；
 * 历史失效值回显仍保留，可停用保存。
 * 返回中文错误文案，或空串表示通过。
 */
export function giftSplitEnabledSubmitError(form, splitTypes) {
  if (!form?.enabled) return ''
  // 与保存报文一致（见 giftSubmitTiers）：「不自动搭赠」时档位表单隐藏、不提交 tiers，
  // 草稿里残留的拆分档位不参与校验；否则降级/空选项或失效历史值会把这条
  // 本来用于阻断通用搭赠的路径一并挡住，规则无法改为「不自动搭赠」。
  if (form?.no_auto_gift) return ''
  const tiers = form?.tiers ?? []
  if (!tiers.some(tier => Array.isArray(tier.split) && tier.split.length)) return ''
  if (!splitTypes || splitTypes.loading) {
    return '正在读取业务类型选项，暂不能保存启用拆分的规则；可先停用保存或稍后重试。'
  }
  if (!splitTypes.ready) {
    return '业务类型选项暂不可用（' + (splitTypes.error || '无法核验服务端选项')
      + '），不能保存启用拆分的规则；可取消拆分或停用保存。'
  }
  const known = new Set((splitTypes.options ?? []).map(option => option.value))
  for (let index = 0; index < tiers.length; index += 1) {
    const split = tiers[index].split
    if (!Array.isArray(split)) continue
    for (let segment = 0; segment < split.length; segment += 1) {
      const type = String(split[segment]?.business_type ?? '').trim()
      if (!known.has(type)) {
        return '档位 ' + (index + 1) + '拆分段 ' + (segment + 1)
          + '的业务类型「' + (type || '空') + '」不在当前有效选项，请改选或停用保存。'
      }
    }
  }
  return ''
}

/** 降级 / 失败时在档位头部展示的固定重试说明，保证存在可见重试入口。 */
function SplitToggleBlockedNote({ status }) {
  if (!status || status.ready || status.loading) return null
  return <p className="rg-note" role="status">
    业务类型选项暂不可用，不能新增拆分；已拆分档位可取消拆分或停用保存。
    {status.retry && <button type="button" className="text-button" onClick={status.retry}>重试</button>}
  </p>
}

/* ------------------------------------------------------------------ *
 * 搭赠：面向所有客户
 * ------------------------------------------------------------------ */

export function GiftAllDialog({
  useResource, api, rows = [], rule = null, initialErrors = {}, onClose, onSaved, fetch = null,
  splitTypesOverride = null,
}) {
  ;({ api, useResource } = protectPolicyRequests({ api, useResource }))
  const formId = useId()
  const startsId = useId()
  const endsId = useId()
  const editingId = rule?.id ?? null
  const splitTypes = useGiftSplitTypes(fetch ?? api)
  const firstTypeOption = splitTypes.options[0]?.value ?? ''
  const renderTierFields = () => <>
    <SplitToggleBlockedNote status={splitTypesOverride ?? splitTypes} />
    <TierFields useResource={useResource} api={api} productId={form.product?.id}
      tiers={form.tiers} errors={errors} onChange={updateTiers}
      onToggleSplit={index => event => toggleTierSplit(index, event.target.checked)}
      splitTypesOverride={splitTypesOverride ?? splitTypes} />
  </>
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
        next.tiers = next.tiers.map(tier => ({ ...tier }))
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

  // 拆分开关按档位切换；停用拆分只清掉编辑态（保存时省略 split），
  // 历史失效值在重新打开时仍可回显。
  function toggleTierSplit(index, enable) {
    updateTiers(form.tiers.map((tier, position) => position === index
      ? { ...tier, split: toggleSplit(tier, enable, firstTypeOption) }
      : tier))
  }

  async function submit(event) {
    event.preventDefault()
    const nextErrors = validateGiftForm(form)
    if (!Object.keys(nextErrors).length && findDuplicateGift(form, rows, editingId)) {
      nextErrors.duplicate = '该销售商品已有面向所有客户的搭赠规则，请直接编辑原规则。'
    }
    // 启用态含拆分：选项降级/为空/失败或段值不在服务端选项时，客户端直接拦截，
    // 不发起无效的启用请求；停用保存与无拆分规则不受影响。
    if (!Object.keys(nextErrors).length) {
      const splitBlock = giftSplitEnabledSubmitError(form, splitTypesOverride ?? splitTypes)
      if (splitBlock) nextErrors.split_enabled = splitBlock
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
        tiers: giftSubmitTiers(form),
      })
      onSaved(editingId ? '商品搭赠规则已更新' : '商品搭赠规则已保存')
    } catch (err) {
      setServerError(isPolicySchemaConflict(err) ? policySchemaConflictMessage(err) : err.message)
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
      {renderTierFields()}
      {errors.duplicate && <p className="field-error" role="alert">{errors.duplicate}</p>}
      {errors.split_enabled && <p className="field-error" role="alert">{errors.split_enabled}</p>}
      {rule && <SystemFields rule={rule} />}
      {serverError && <p className="inline-alert error" role="alert">{serverError}</p>}
    </form>
  </Modal>
}

export function GiftAllPanel({ useResource, api, sessionFetch, setNotice, onShowCustomer, onOpenCustomerPolicy, ruleList = null }) {
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
  const automaticList = useResource(ruleList ? null : '/admin/gift-rules?scope=all')
  const resource = ruleList ?? automaticList
  const rows = Array.isArray(resource.value) ? resource.value : []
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
          {onOpenCustomerPolicy && ' 每一行的「按客户配置」会带着该商品跳到按客户配置，选好客户后即可在此商品上配置客户专属搭赠。'}
        </p>
      </div>
    </section>

    <ListFilters id="gift-all" searchLabel="搜索商品搭赠"
      searchPlaceholder="销售商品、赠品或规则名称"
      searchTip="同时匹配销售商品、赠品商品与档位规则名称；日期区间按有效期重叠筛选。"
      query={filters.query} onQuery={filters.setQuery}
      range={filters.range} onRange={filters.setRange}
      status={filters.status} onStatus={filters.setStatus}
      total={rows.length} filtered={filters.filtered.length} filtering={filters.filtering} unavailable={resource.value === null}
      chips={filters.chips} onClear={filters.clear}
      actions={<button type="button" className="button primary" disabled={resource.value === null}
        onClick={() => setEditing({ rule: null })}><PlusIcon />新增商品搭赠规则</button>} />

    {resource.error && <LoadError message={resource.error} onRetry={resource.refresh} importReadBlocked={resource.importReadBlocked} />}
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
                {sortedTiers(rule).map(tier => <span key={tier.buy_quantity}>
                  {giftTierLine(tier, rule.main_unit_name || '')}（{tier.label}）
                  {giftSplitBrief(tier) && <><br />{giftSplitBrief(tier)}</>}
                </span>)}
              </span>} align="start">
                <span className="rg-tier-brief"><span className="rg-tier-text">{giftTierBrief(rule)}</span>
                  {sortedTiers(rule).some(tier => tier.split?.length) &&
                    <span className="badge">含拆分</span>}</span>
              </Tooltip></td>
              <td><StatusBadge enabled={enabledOf(rule)} /></td>
              <td>{validityText(rule)}</td>
              <td><span>{rule.updated_by ?? '—'}</span><small>{dateTimeText(rule.updated_at)}</small></td>
              <td className="rg-actions-cell">
                <button type="button" className="text-button" onClick={() => setEditing({ rule })}>编辑</button>
                {onOpenCustomerPolicy && <button type="button" className="text-button"
                  onClick={() => onOpenCustomerPolicy(rule.product_id, rule.product_name ?? ('商品 ' + rule.product_id))}>按客户配置</button>}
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
  useResource, api, rows = [], rule = null, initialErrors = {}, onClose, onSaved, fetch = null,
  splitTypesOverride = null,
}) {
  ;({ api, useResource } = protectPolicyRequests({ api, useResource }))
  const formId = useId()
  const startsId = useId()
  const endsId = useId()
  const editingId = rule?.id ?? null
  const splitTypes = useGiftSplitTypes(fetch ?? api)
  const firstTypeOption = splitTypes.options[0]?.value ?? ''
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
  const splitTypesForRender = splitTypesOverride ?? splitTypes
  const renderTierFields = () => <>
    <SplitToggleBlockedNote status={splitTypesForRender} />
    <TierFields useResource={useResource} api={api} productId={form.product?.id}
      tiers={form.tiers} errors={errors} onChange={updateTiers}
      onToggleSplit={index => event => toggleTierSplit(index, event.target.checked)}
      splitTypesOverride={splitTypesForRender} />
  </>

  function change(key, value) {
    setForm(current => {
      const next = { ...current, [key]: value }
      // 销售商品变了，购买单位字典也变了：档位里的购买单位必须重新选择，
      // 否则会留下一份「单位不在新商品档案里」的规则，永远命中不了。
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

  // 拆分开关按档位切换；停用拆分只清掉编辑态（保存时省略 split），
  // 历史失效值在重新打开时仍可回显。
  function toggleTierSplit(index, enable) {
    updateTiers(form.tiers.map((tier, position) => position === index
      ? { ...tier, split: toggleSplit(tier, enable, firstTypeOption) }
      : tier))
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
    // 启用态含拆分：选项降级/为空/失败或段值不在服务端选项时，客户端直接拦截，
    // 不发起无效的启用请求；停用保存与无拆分规则不受影响。
    if (!Object.keys(nextErrors).length) {
      const splitBlock = giftSplitEnabledSubmitError(form, splitTypesOverride ?? splitTypes)
      if (splitBlock) nextErrors.split_enabled = splitBlock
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
        tiers: giftSubmitTiers(form),
      })
      onSaved(editingId ? '客户商品搭赠已更新' : '客户商品搭赠已保存')
    } catch (err) {
      setServerError(isPolicySchemaConflict(err) ? policySchemaConflictMessage(err) : err.message)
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
              <small>生效期内与通用商品搭赠分别命中、可叠加；选择「不自动搭赠」会阻断通用档位。</small></span>
          </label>
          <label className={'rg-choice' + (arrangement === ARRANGEMENT_NONE ? ' is-active' : '')}>
            <input type="radio" name={formId + '-arrangement'} checked={arrangement === ARRANGEMENT_NONE}
              onChange={() => change('no_auto_gift', true)} />
            <span><strong>不自动搭赠</strong>
              <small>明确约定该客户购买此商品时不参与任何自动搭赠，包括下方通用档位。</small></span>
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
        : renderTierFields()}
      {errors.duplicate && <p className="field-error" role="alert">{errors.duplicate}</p>}
      {/* 档位表单隐藏时不再展示拆分校验结果，避免误导成「不自动搭赠」也要拆分选项。 */}
      {!form.no_auto_gift && errors.split_enabled
        && <p className="field-error" role="alert">{errors.split_enabled}</p>}
      {rule && <SystemFields rule={rule} />}
      {serverError && <p className="inline-alert error" role="alert">{serverError}</p>}
    </form>
  </Modal>
}

function GiftCustomerPanel({ useResource, api, sessionFetch, setNotice }) {
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
  const resource = useResource('/admin/gift-rules?scope=customer')
  const rows = Array.isArray(resource.value) ? resource.value : []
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
      actions={<><button type="button" className="button primary" onClick={() => setEditing({ rule: null })}><PlusIcon />新增客户商品搭赠</button></>} />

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
                  {sortedTiers(rule).map(tier => <span key={tier.buy_quantity}>
                    {giftTierLine(tier, rule.main_unit_name || '')}（{tier.label}）
                    {giftSplitBrief(tier) && <><br />{giftSplitBrief(tier)}</>}
                  </span>)}
                </span>} align="start">
                  <span className="rg-tier-brief"><span className="rg-tier-text">{giftTierBrief(rule)}</span>
                    {sortedTiers(rule).some(tier => tier.split?.length) &&
                      <span className="badge">含拆分</span>}</span>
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
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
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
        <PolicyImport kind="rebate-rules" api={api} account={identity?.username} showNotice={false} onImported={() => {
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
  ;({ api, useResource, sessionFetch } = protectPolicyRequests({ api, useResource, sessionFetch }))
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
        <PolicyImport kind="gift-rules" api={api} account={identity?.username} showNotice={false} onImported={() => {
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
