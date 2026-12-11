import { useCallback, useEffect, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { FreightManagement } from './freight-management.jsx'
import { FreightImportDialog } from './freight-import.jsx'
import { PolicyImport } from './policy-import.jsx'
import {
  blankTier, dateInput, enabledOf, giftSplitEnabledSubmitError, giftSubmitTiers,
  CategoryRebatePanel, EmptyState, GiftAllPanel, ListFilters, LoadError, Modal,
  RebateTypesPanel, StatusBadge, Tabs, TierFields, toggleSplit, typeNameFor, useGiftSplitTypes,
  useRuleFilters, validateGiftForm, validityText, sortedTiers, tierToForm,
} from './rebate-gift-rules.jsx'
import { Field, todayISO } from './ui.jsx'
import { giftTierBrief, rebateRateText, unitDisplay, unitIdValue } from './rule-units.js'
import { UnitSelect, useProductUnits, useUnitNames } from './rule-units.jsx'

/* ------------------------------------------------------------------ *
 * item 54：「优惠与规则」——按客户配置 / 通用规则 / 客户商品运费
 *
 * 设计依据：/tmp/item54-policy-nav-design.md 第 2、3 节。
 * - 先选客户看聚合总览，再进入「全部商品」或「客户 + 指定商品」联合编辑；
 * - 联合编辑一次提交 PUT /admin/customer-policies/{customer_id}，带乐观锁 expected；
 * - 返利多行按 (type_id, unit_id) 唯一，搭赠单条，运费默认折叠并参与同一次保存。
 * ------------------------------------------------------------------ */

export const POLICY_TABS = [
  { key: 'customer', label: '按客户配置' },
  { key: 'general', label: '通用规则' },
  { key: 'freight', label: '客户商品运费' },
]

export const NORMAL_REBATE_TYPE = { id: 1, name: '正常返利' }

const COPY = {
  intro: '先选客户查看该客户全部返利与搭赠，再按「全部商品」或「指定商品」维护精确设置。',
  customerNote: '按客户设置优先于客户类别；同一客户与商品下，正常返利与其他种类分别计算后相加。',
  sourceNote: '规则来源按北京时间的当天与闭区间计算，只说明适用条件；最终以试算结果为准。',
  freightNote: '运费按客户 × 商品唯一价维护，没有单位维度；空值或未改动不写，明确输入 0 会写入有效零价。删除已有运费和采纳手动记录请到「客户商品运费」。',
}

/* ------------------------------------------------------------------ *
 * 纯函数：坐标、表单还原、保存报文与响应合并（单测直接断言）
 * ------------------------------------------------------------------ */

export function rebateCoordinate(typeId, unitId) {
  const type = String(Number(typeId) || 1)
  return type + ':' + (unitId === null || unitId === undefined || unitId === '' ? 'all' : String(unitId))
}

export function rebateStamp(rule) {
  if (!rule || rule.id === null || rule.id === undefined) return null
  return { id: rule.id, version: rule.version, updated_at: rule.updated_at }
}

function percentInput(bps) {
  if (bps === null || bps === undefined) return ''
  return String(Number(bps) / 100)
}

/** 已存返利规则 → 编辑行。已存的种类/单位坐标锁定，只允许改值、启停与有效期。 */
export function rebateDraftFromRule(rule, index = 0) {
  const perUnit = rule?.per_unit_cents !== null && rule?.per_unit_cents !== undefined
  return {
    uid: rule?.id != null ? 'saved-' + rule.id : 'new-' + index,
    type_id: String(rule?.type_id ?? 1),
    unit_id: rule?.unit_id === null || rule?.unit_id === undefined ? '' : String(rule.unit_id),
    method: perUnit ? 'unit' : 'rate',
    value: perUnit ? (Number(rule.per_unit_cents) / 100).toFixed(2) : percentInput(rule?.rate_bps),
    enabled: rule ? enabledOf(rule) : true,
    starts_on: dateInput(rule?.starts_on),
    ends_on: dateInput(rule?.ends_on),
    rule: rule ?? null,
  }
}

export function blankRebateDraft(typeId = 1, index = 0) {
  return { ...rebateDraftFromRule(null, index), type_id: String(typeId || 1) }
}

export function rebateDraftValue(draft) {
  const amount = Number(String(draft.value ?? '').trim())
  const unit = draft.method === 'unit'
  return {
    rate_bps: unit ? 0 : Math.round(amount * 100),
    per_unit_cents: unit ? Math.round(amount * 100) : null,
    enabled: !!draft.enabled,
    starts_on: draft.starts_on || null,
    ends_on: draft.ends_on || null,
  }
}

export function validateRebateDraft(draft) {
  const errors = {}
  const raw = String(draft?.value ?? '').trim()
  if (!raw) errors.value = draft?.method === 'unit' ? '请填写每销售单位返利。' : '请填写返利比例。'
  else {
    const value = Number(raw)
    if (!Number.isFinite(value)) errors.value = '请填写有效数字。'
    else if (draft.method === 'unit') {
      if (value < 0) errors.value = '每销售单位返利不能小于 0。'
      else if (value > 10000) errors.value = '每销售单位返利应为 0 至 10000 元。'
    } else if (value < 0 || value > 100) errors.value = '返利比例需在 0 到 100 之间。'
  }
  if (draft?.starts_on && draft?.ends_on && draft.ends_on < draft.starts_on) {
    errors.dates = '截止日不能早于生效日。'
  }
  return errors
}

/** 同一次提交里同一 (type_id, unit_id) 只允许出现一次。 */
export function duplicateRebateCoordinates(drafts) {
  const seen = new Set()
  const duplicates = new Set()
  drafts.forEach(draft => {
    const key = rebateCoordinate(draft.type_id, draft.unit_id)
    if (seen.has(key)) duplicates.add(key)
    seen.add(key)
  })
  return duplicates
}

function sameRebate(draft, rule) {
  if (!rule) return false
  const value = rebateDraftValue(draft)
  const storedUnit = rule.unit_id === null || rule.unit_id === undefined ? null : Number(rule.unit_id)
  const draftUnit = unitIdValue(draft.unit_id)
  return Number(rule.type_id ?? 1) === Number(draft.type_id)
    && storedUnit === (draftUnit === null ? null : Number(draftUnit))
    && Number(rule.rate_bps ?? 0) === value.rate_bps
    && (rule.per_unit_cents ?? null) === value.per_unit_cents
    && enabledOf(rule) === value.enabled
    && dateInput(rule.starts_on) === (value.starts_on ?? '')
    && dateInput(rule.ends_on) === (value.ends_on ?? '')
}

export function giftFormFromRule(rule) {
  return {
    no_auto_gift: Boolean(rule?.no_auto_gift),
    enabled: rule ? enabledOf(rule) : true,
    starts_on: dateInput(rule?.starts_on),
    ends_on: dateInput(rule?.ends_on),
    tiers: rule?.tiers?.length ? rule.tiers.map(tierToForm) : [blankTier()],
  }
}

export function giftPayloadFromForm(form) {
  return {
    no_auto_gift: Boolean(form.no_auto_gift),
    enabled: !!form.enabled,
    starts_on: form.starts_on || null,
    ends_on: form.ends_on || null,
    tiers: giftSubmitTiers(form),
  }
}

/** 表单镜像签名：忽略不影响提交的界面差异。 */
export function giftSignature(form) {
  return JSON.stringify(giftPayloadFromForm(form ?? giftFormFromRule(null)))
}

export function parseMoneyCents(text) {
  const raw = String(text ?? '').trim()
  if (!raw) return null
  const match = /^(\d{1,5})(?:\.(\d{1,2}))?$/.exec(raw)
  if (!match) return NaN
  return Number(match[1]) * 100 + Number((match[2] ?? '').padEnd(2, '0'))
}

/**
 * 组装统一保存报文：只发有改动且已成功读出基线的条目，删除必须带已读版本。
 * 返回 { body, errors, empty }；errors 的键是可定位路径（rebates.0 / gift / freight）。
 */
export function buildPolicyPayload({
  productId = null, drafts = [], deleted = [], gift = null, giftBaseline = null,
  freight = null, freightBaseline = undefined, giftDeleted = false,
}) {
  const errors = {}
  // 只提交有改动的返利行：未改动的既有行、以及新加但还没填金额的空行都不发、也不阻塞其它字段。
  const pending = drafts.map((draft, index) => ({ draft, index }))
    .filter(({ draft }) => !(!draft.rule && !String(draft.value ?? '').trim()))
    .filter(({ draft }) => draft.rule ? !sameRebate(draft, draft.rule) : true)
  const duplicates = duplicateRebateCoordinates(pending.map(({ draft }) => draft))
  const rebates = []
  pending.forEach(({ draft, index }) => {
    const key = rebateCoordinate(draft.type_id, draft.unit_id)
    if (duplicates.has(key)) {
      errors['rebates.' + index] = '同一返利种类与单位只能设置一条，请删除重复行。'
      return
    }
    const rowErrors = validateRebateDraft(draft)
    if (Object.keys(rowErrors).length) {
      errors['rebates.' + index] = Object.values(rowErrors)[0]
      return
    }
    rebates.push({
      type_id: Number(draft.type_id),
      unit_id: unitIdValue(draft.unit_id),
      op: 'save',
      expected: rebateStamp(draft.rule),
      value: rebateDraftValue(draft),
    })
  })
  deleted.forEach((rule, index) => {
    if (!rule || rule.id === null || rule.id === undefined) {
      errors['deleted.' + index] = '这条返利没有可删除的基线版本，请刷新后重试。'
      return
    }
    const key = rebateCoordinate(rule.type_id ?? 1, rule.unit_id)
    if (pending.some(({ draft }) => rebateCoordinate(draft.type_id, draft.unit_id) === key)) {
      errors['deleted.' + index] = '同一种类与单位仍在编辑列表中，不能同时删除。'
      return
    }
    rebates.push({
      type_id: Number(rule.type_id ?? 1),
      unit_id: rule.unit_id === null || rule.unit_id === undefined ? null : Number(rule.unit_id),
      op: 'delete',
      expected: rebateStamp(rule),
    })
  })

  let giftOp = null
  if (giftDeleted && giftBaseline) {
    giftOp = { op: 'delete', expected: rebateStamp(giftBaseline) }
  } else if (gift) {
    const baselineSignature = giftSignature(giftFormFromRule(giftBaseline))
    const changed = giftBaseline
      ? giftSignature(gift) !== baselineSignature
      : giftSignature(gift) !== giftSignature(giftFormFromRule(null))
    // 未改动的搭赠段放行：不能因为旧值回显（含停用/拆分选项加载中）挡住同批返利和运费。
    if (changed) {
      const giftErrors = validateGiftForm({
        scope: 'customer', customer: { id: '1' }, product: { id: String(productId ?? 1) }, ...gift,
      })
      const splitBlock = giftSplitEnabledSubmitError(gift, gift.splitTypes)
      const firstError = Object.values(giftErrors)[0] ?? splitBlock
      if (firstError) errors.gift = firstError
      else giftOp = { op: 'save', expected: giftBaseline ? rebateStamp(giftBaseline) : null, value: giftPayloadFromForm(gift) }
    }
  }

  let freightOp = null
  if (freight && freight.open && !freight.error) {
    const cents = parseMoneyCents(freight.value)
    if (Number.isNaN(cents)) errors.freight = '请填写最多两位小数的每单位运费。'
    else if (cents !== null && (cents < 0 || cents > 1_000_000)) errors.freight = '每单位运费须为 0 至 10000 元。'
    // 已成功读出基线（含「未设规则」的 null）且金额确有变化才写；未读取成功不提交。
    else if (cents !== null && freightBaseline !== undefined) {
      const stored = freightBaseline?.unit_cents ?? null
      if (stored !== cents) freightOp = { expected_unit_cents: stored, unit_cents: cents }
    }
  }

  const body = { product_id: productId === null || productId === undefined || productId === '' ? null : Number(productId) }
  if (rebates.length) body.rebates = rebates
  if (giftOp) body.gift = giftOp
  if (freightOp) body.freight = freightOp
  return { body, errors, empty: !rebates.length && !giftOp && !freightOp }
}

/** 200 返回的权威行逐项替换草稿的 ID/version/updated_at 与基线；删除项移出草稿列表。 */
export function applyRebateResponse(drafts, rebates = [], deleted = []) {
  const next = []
  const remaining = []
  ;(drafts ?? []).forEach(draft => {
    const key = rebateCoordinate(draft.type_id, draft.unit_id)
    const response = (rebates ?? []).find(item => rebateCoordinate(item.type_id, item.unit_id) === key)
    if (!response) { next.push(draft); return }
    if (!response.rule) { remaining.push(draft); return }
    next.push({ ...rebateDraftFromRule(response.rule, next.length), uid: draft.uid })
  })
  const stillDeleted = (deleted ?? []).filter(rule => {
    const key = rebateCoordinate(rule.type_id ?? 1, rule.unit_id)
    const response = (rebates ?? []).find(item => rebateCoordinate(item.type_id, item.unit_id) === key)
    return !(response && response.rule === null)
  })
  return { drafts: next, deleted: stillDeleted, removed: remaining }
}

/** 400 的 path 映射到就地错误：rebates.0 / gift / freight。 */
export function policyPathError(error) {
  const path = typeof error?.path === 'string' ? error.path : ''
  const key = /^rebates\.\d+$/.test(path) || path === 'gift' || path === 'freight' ? path : ''
  return { key, message: error?.message ?? '保存失败，请重试。' }
}

export function rebateLabel(rule) {
  return typeNameFor(rule, []) + (rule?.unit_id ? ' · 单位 ' + rule.unit_id : ' · 全部单位')
}

/** 409 / 断线后的差异摘要：本地表单不动，只列出服务端最新版本与本次基线的差别。 */
export function conflictDiffText(drafts = [], deleted = [], giftBaseline = null, serverRules = {}) {
  const lines = []
  const compare = (label, local, server) => {
    if (!local) return
    if (!server) { lines.push(label + '：服务端已没有这条规则，本次基线已失效。'); return }
    if (Number(server.version) !== Number(local.version) || server.updated_at !== local.updated_at) {
      lines.push(label + '：本地基线 v' + (local.version ?? '—') + '，服务端最新 v' + (server.version ?? '—') + '。')
    }
  }
  const findServer = rule => (serverRules.rebates ?? [])
    .find(item => rebateCoordinate(item.type_id, item.unit_id) === rebateCoordinate(rule.type_id ?? 1, rule.unit_id))
  drafts.forEach(draft => compare(rebateLabel(draft), draft.rule, findServer(draft)))
  deleted.forEach(rule => compare(rebateLabel(rule), rule, findServer(rule)))
  if (giftBaseline) compare('客户商品搭赠', giftBaseline, serverRules.gift)
  return lines
}

function activeToday(rule) {
  if (!rule || !enabledOf(rule)) return false
  const today = todayISO()
  if (rule.starts_on && dateInput(rule.starts_on) > today) return false
  if (rule.ends_on && dateInput(rule.ends_on) < today) return false
  return true
}

export function ruleStateText(rule) {
  if (!rule) return '无规则'
  if (!enabledOf(rule)) return '已停用'
  if (!activeToday(rule)) return '未生效或已到期'
  return '生效中'
}

/* ------------------------------------------------------------------ *
 * 客户总览：全部商品返利 + 各商品返利/搭赠聚合
 * ------------------------------------------------------------------ */

export function customerPolicyEntries({ customerId, rebateRows = [], giftRows = [] }) {
  if (customerId === null || customerId === undefined || customerId === '') return []
  const sameCustomer = row => String(row.customer_id) === String(customerId)
  const entries = []
  rebateRows.filter(sameCustomer).forEach(rule => entries.push({
    ...rule,
    entryKey: 'rebate-' + (rule.id ?? rebateCoordinate(rule.type_id, rule.unit_id)),
    entryKind: rule.scope === 'customer_all' ? 'all' : 'product',
  }))
  giftRows.filter(sameCustomer).forEach(rule => entries.push({
    ...rule,
    entryKey: 'gift-' + (rule.id ?? rule.product_id),
    entryKind: 'gift',
  }))
  return entries
}

function entryRange(entry) {
  if (entry.entryKind === 'all') return <span className="badge">全部商品</span>
  return <><span className="rg-name">{entry.product_name ?? ('商品 ' + entry.product_id)}</span>
    <small>商品 {entry.product_id}</small></>
}

function entryContent(entry, unitNames, types) {
  if (entry.entryKind === 'gift') {
    if (entry.no_auto_gift) return <span className="badge cancelled">不自动搭赠</span>
    return <span className="rg-tier-brief">{giftTierBrief(entry, unitNames)}
      {sortedTiers(entry).some(tier => tier.split?.length) && <span className="badge">含拆分</span>}</span>
  }
  return <>{typeNameFor(entry, types)} · {rebateRateText(entry,
    unitDisplay(unitNames[entry.product_id], entry.unit_id))}</>
}

/* ------------------------------------------------------------------ *
 * 全部商品返利（该客户唯一一条正常返利比例）
 * ------------------------------------------------------------------ */

export function AllProductsRebateEditor({ customer, allRule, api, onSaved, onBack, onDirtyChange }) {
  const [draft, setDraft] = useState(() => allRule
    ? rebateDraftFromRule(allRule)
    : { ...rebateDraftFromRule(null), type_id: '1', unit_id: '', method: 'rate', rule: null })
  const [deleting, setDeleting] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [pathError, setPathError] = useState('')
  const [conflict, setConflict] = useState('')

  function change(patch) {
    setDraft(current => ({ ...current, ...patch }))
    setPathError('')
    onDirtyChange?.(true)
  }

  function save() {
    setBusy(true)
    setError('')
    setPathError('')
    setConflict('')
    const built = buildPolicyPayload({
      productId: null,
      drafts: deleting ? [] : [draft],
      deleted: deleting && allRule ? [allRule] : [],
    })
    if (Object.keys(built.errors).length) {
      setPathError(Object.values(built.errors)[0])
      setBusy(false)
      return
    }
    if (built.empty) {
      setBusy(false)
      onSaved?.('没有需要保存的改动。')
      return
    }
    api('/admin/customer-policies/' + customer.id, built.body, 'PUT').then(response => {
      const saved = (response?.rebates ?? []).find(item => rebateCoordinate(item.type_id, item.unit_id)
        === rebateCoordinate(draft.type_id, draft.unit_id))?.rule
      setDraft(current => saved
        ? { ...rebateDraftFromRule(saved), uid: current.uid }
        : (deleting ? { ...rebateDraftFromRule(null), type_id: '1', unit_id: '', method: 'rate', rule: null } : current))
      setDeleting(false)
      onDirtyChange?.(false)
      onSaved?.(deleting ? '全部商品返利已删除。' : '全部商品返利已保存。', response)
    }).catch(err => {
      const mapped = policyPathError(err)
      if (err?.status === 409) setConflict(err.message + ' 请返回总览重新读取该客户全部商品返利后再确认。')
      else if (mapped.key) setPathError(mapped.message)
      else setError(err.message)
    }).finally(() => setBusy(false))
  }

  return <div className="column">
    <section className="card rg-intro">
      <div className="card-title">
        <button type="button" className="text-button" onClick={onBack}>返回客户总览</button>
        <h2>全部商品返利</h2>
        <p className="muted">客户“{customer.label ?? customer.id}”的全部商品使用同一正常返利比例。</p>
      </div>
      <p className="rg-note">{COPY.customerNote}</p>
    </section>
    <section className="card rg-form-card">
      <form className="rg-form" onSubmit={event => { event.preventDefault(); save() }} noValidate>
        {pathError && <p className="inline-alert error" role="alert">{pathError}</p>}
        {conflict && <p className="inline-alert error" role="alert">{conflict}</p>}
        {error && <p className="inline-alert error" role="alert">{error}</p>}
        <div className="rg-form-grid">
          <Field label="返利比例（%）" htmlFor="all-rebate-value"
            hint="0 到 100，可保留两位小数；同类正常返利会覆盖客户类别设置。">
            <input id="all-rebate-value" type="number" inputMode="decimal" min="0" max="100" step="0.01"
              value={draft.value} disabled={deleting || busy}
              onChange={event => change({ value: event.target.value })} />
          </Field>
          <Field label="生效日" htmlFor="all-rebate-start" hint="留空表示立即生效。">
            <input id="all-rebate-start" type="date" value={draft.starts_on} disabled={deleting || busy}
              onChange={event => change({ starts_on: event.target.value })} />
          </Field>
          <Field label="截止日（含）" htmlFor="all-rebate-end" hint="截止当天仍然有效；留空表示长期有效。">
            <input id="all-rebate-end" type="date" value={draft.ends_on} disabled={deleting || busy}
              onChange={event => change({ ends_on: event.target.value })} />
          </Field>
        </div>
        <label className="check-field">
          <input type="checkbox" checked={draft.enabled} disabled={deleting || busy}
            onChange={event => change({ enabled: event.target.checked })} /> 启用规则
        </label>
        {allRule && <label className="check-field">
          <input type="checkbox" checked={deleting} disabled={busy}
            onChange={event => { setDeleting(event.target.checked); onDirtyChange?.(true) }} /> 删除这条全部商品返利
        </label>}
        <p className="rg-note">全部商品返利只使用正常返利，不区分单位。</p>
        <div className="rg-form-action">
          <button type="button" className="button secondary" disabled={busy} onClick={onBack}>返回</button>
          <button type="submit" className="button primary" disabled={busy}>
            {busy ? '正在保存…' : '保存设置'}
          </button>
        </div>
      </form>
    </section>
  </div>
}

/* ------------------------------------------------------------------ *
 * 返利多行编辑
 * ------------------------------------------------------------------ */

export function RebateLinesEditor({ drafts, deleted, onChange, onDelete, onRestore, units, types, errors = {}, busy }) {
  const typeOptions = types.length ? types : [NORMAL_REBATE_TYPE]
  return <section className="card rg-form-card">
    <div className="rg-tier-head"><h2>指定商品返利</h2>
      <span className="rg-note">同一 (返利种类, 单位) 只保留一条；已存坐标锁定</span></div>
    {errors.rebates && <span className="field-error" role="alert">{errors.rebates}</span>}
    {drafts.length === 0 && <p className="rg-note">还没有指定商品返利。添加后与客户全部商品返利、客户类别返利按覆盖顺序计算。</p>}
    {drafts.map((draft, index) => {
      const locked = Boolean(draft.rule)
      const rowError = errors['rebates.' + index]
      return <div className="rg-tier" key={draft.uid}>
        <div className="rg-tier-head">
          <h3>{rebateLabel({ ...draft, type_name: typeNameFor(draft, typeOptions) })}</h3>
          {draft.rule && <button type="button" className="text-button danger-text" disabled={busy}
            onClick={() => onDelete(draft)}>删除这条返利</button>}
        </div>
        <div className="rg-tier-fields">
          <Field label="返利种类" htmlFor={'rebate-type-' + index}>
            <select id={'rebate-type-' + index} value={draft.type_id} disabled={locked || busy}
              onChange={event => onChange(index, { type_id: event.target.value })}>
              {typeOptions.map(type => <option key={type.id} value={String(type.id)}>{type.name}</option>)}
            </select>
          </Field>
          <UnitSelect label="单位" value={draft.unit_id} units={units} disabled={locked || busy}
            placeholder="全部单位" hint="同种类可并存指定单位；留空表示全部单位。"
            onChange={value => onChange(index, { unit_id: value })} />
          <Field label="返利方式" htmlFor={'rebate-method-' + index}>
            <select id={'rebate-method-' + index} value={draft.method} disabled={busy}
              onChange={event => onChange(index, { method: event.target.value })}>
              <option value="rate">按成交额比例</option>
              <option value="unit">按销售单位定额</option>
            </select>
          </Field>
          <Field label={draft.method === 'unit' ? '每销售单位返利（元）' : '返利比例（%）'}
            htmlFor={'rebate-value-' + index}
            hint={draft.method === 'unit' ? '最多两位小数。' : '0 到 100，可保留两位小数。'}>
            <input id={'rebate-value-' + index} type="number" inputMode="decimal" min="0" step="0.01"
              value={draft.value} disabled={busy}
              onChange={event => onChange(index, { value: event.target.value })} />
          </Field>
          <Field label="生效日" htmlFor={'rebate-start-' + index} hint="留空表示立即生效。">
            <input id={'rebate-start-' + index} type="date" value={draft.starts_on} disabled={busy}
              onChange={event => onChange(index, { starts_on: event.target.value })} />
          </Field>
          <Field label="截止日（含）" htmlFor={'rebate-end-' + index} hint="留空表示长期有效。">
            <input id={'rebate-end-' + index} type="date" value={draft.ends_on} disabled={busy}
              onChange={event => onChange(index, { ends_on: event.target.value })} />
          </Field>
        </div>
        <label className="check-field">
          <input type="checkbox" checked={draft.enabled} disabled={busy}
            onChange={event => onChange(index, { enabled: event.target.checked })} /> 启用这条返利
        </label>
        {locked && <p className="rg-note">返利种类与单位是业务坐标，保存后不能直接改；换坐标请删除旧条并新增一条。</p>}
        {rowError && <span className="field-error" role="alert">{rowError}</span>}
      </div>
    })}
    {deleted.length > 0 && <div className="rg-note" role="status">
      将删除：{deleted.map(rule => rebateLabel(rule)).join('、')}
      {deleted.map(rule => <button type="button" className="text-button" key={rule.id}
        onClick={() => onRestore(rule)}>撤销删除 {rebateLabel(rule)}</button>)}
    </div>}
    <div className="rg-tier-foot">
      <button type="button" className="button secondary" disabled={busy}
        onClick={() => onChange(-1, { add: true })}>添加返利</button>
    </div>
    <p className="rg-note">显式 0 是有效返利，会覆盖下层同种类返利；停用或超出有效期后回退下层。</p>
  </section>
}

/* ------------------------------------------------------------------ *
 * 搭赠区：单一客户商品规则，完整复用 #59 拆分口径
 * ------------------------------------------------------------------ */

export function GiftPolicySection({
  form, baseline, splitTypes, api, useResource, onFormChange, onDelete, deleted, busy, error,
}) {
  const firstTypeOption = splitTypes.options[0]?.value ?? ''
  const errors = validateGiftForm({
    scope: 'customer', customer: { id: '1' }, product: { id: String(form.productId ?? 1) }, ...form,
  })
  const splitBlock = giftSplitEnabledSubmitError(form, splitTypes)
  if (splitBlock && !form.no_auto_gift) errors.split_enabled = splitBlock

  function update(next) { onFormChange({ ...form, ...next }) }
  function toggle(index, enable) {
    update({ tiers: form.tiers.map((tier, position) => position === index
      ? { ...tier, split: toggleSplit(tier, enable, firstTypeOption) }
      : tier) })
  }

  return <section className="card rg-form-card">
    <div className="card-title"><h2>客户商品搭赠</h2>
      <p className="muted">一个客户商品只有一条规则；未配置时可选「不自动搭赠」明确阻断通用档位。</p></div>
    {(error || errors.split_enabled) && <p className="inline-alert error" role="alert">{error || errors.split_enabled}</p>}
    <div className="rg-fieldset">
      <p className="field-label">自动搭赠安排</p>
      <div className="rg-choices" role="radiogroup" aria-label="自动搭赠安排">
        <label className={'rg-choice' + (!form.no_auto_gift ? ' is-active' : '')}>
          <input type="radio" checked={!form.no_auto_gift} disabled={busy || deleted}
            onChange={() => update({ no_auto_gift: false })} />
          <span><strong>按本页档位赠送</strong><small>生效期内由这里的档位接管该客户商品的自动搭赠。</small></span>
        </label>
        <label className={'rg-choice' + (form.no_auto_gift ? ' is-active' : '')}>
          <input type="radio" checked={form.no_auto_gift} disabled={busy || deleted}
            onChange={() => update({ no_auto_gift: true })} />
          <span><strong>不自动搭赠</strong><small>明确约定该客户购买此商品时不参与任何自动搭赠。</small></span>
        </label>
      </div>
      <p className="rg-note">「不自动搭赠」提交空档位（tiers: []）；「停用规则」保留原档并退出计算。</p>
    </div>
    <div className="rg-form-grid rg-date-grid">
      <Field label="生效日" htmlFor="policy-gift-start" hint="留空表示立即生效。">
        <input id="policy-gift-start" type="date" value={form.starts_on} disabled={busy || deleted}
          onChange={event => update({ starts_on: event.target.value })} />
      </Field>
      <Field label="截止日（含）" htmlFor="policy-gift-end" hint="截止当天仍然有效；留空表示长期有效。">
        <input id="policy-gift-end" type="date" value={form.ends_on} disabled={busy || deleted}
          onChange={event => update({ ends_on: event.target.value })} />
      </Field>
    </div>
    {errors.dates && <span className="field-error" role="alert">{errors.dates}</span>}
    <label className="check-field">
      <input type="checkbox" checked={form.enabled} disabled={busy || deleted}
        onChange={event => update({ enabled: event.target.checked })} /> 启用规则
    </label>
    {form.no_auto_gift
      ? <p className="rg-guidance">保存后该客户购买此商品时不会自动搭赠；停用或删除后恢复通用商品搭赠。</p>
      : <TierFields useResource={useResource} api={api} productId={form.productId}
        tiers={form.tiers} errors={errors} onChange={tiers => update({ tiers })}
        onToggleSplit={index => event => toggle(index, event.target.checked)}
        splitTypesOverride={splitTypes} />}
    {baseline && <label className="check-field">
      <input type="checkbox" checked={deleted} disabled={busy}
        onChange={event => onDelete(event.target.checked)} /> 删除这条客户商品搭赠
    </label>}
    {baseline && <p className="rg-note">系统字段：规则编号 {baseline.id ?? '—'} · 版本 {baseline.version ?? '—'} ·
      修改人 {baseline.updated_by ?? '—'}</p>}
  </section>
}

/* ------------------------------------------------------------------ *
 * 每单位运费（默认折叠）
 * ------------------------------------------------------------------ */

export function FreightPolicySection({ customerId, productId, useResource, value, onChange, onOpenFreightTab, busy,
  refreshKey = 0 }) {
  const [open, setOpen] = useState(false)
  // 精确组合 GET 在选中客户 + 商品后就发出：折叠标题必须能直接给出单价 / 未设规则 / 读取失败。
  const enabled = Boolean(customerId && productId)
  const query = new URLSearchParams({ customer_id: String(customerId ?? ''), product_id: String(productId ?? '') })
  const resource = useResource(enabled ? '/admin/freight?' + query : null, refreshKey)
  const rates = resource.value?.rates
  const exact = Array.isArray(rates) ? (rates.length ? Number(rates[0].unit_cents) : null) : undefined
  useEffect(() => {
    if (!enabled) return
    if (resource.error) onChange({ open: true, value: value.value, error: resource.error, baseline: undefined })
    else if (exact !== undefined) {
      onChange({
        open: true, error: '',
        baseline: exact === null ? null : { unit_cents: exact },
        value: value.baseline === undefined ? (exact === null ? '' : (exact / 100).toFixed(2)) : value.value,
      })
    }
    // value 只在首次读数时回填一次，之后由用户输入主导。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, resource.error, exact])
  const summary = value.error ? '读取失败（展开查看原因）'
    : value.baseline === undefined ? '读取中…'
      : value.baseline === null ? '未设规则'
        : '¥' + (value.baseline.unit_cents / 100).toFixed(2) + '/单位'
  return <section className="card policy-freight">
    <details open={open} onToggle={event => {
      const next = event.currentTarget.open
      setOpen(next)
      onChange({ ...value, open: next })
    }}>
      <summary>每单位运费 <span className="muted">{summary}</span></summary>
      <p className="rg-note">{COPY.freightNote}</p>
      {value.error && <p className="inline-alert error" role="alert">{value.error}
        <button type="button" className="text-button" onClick={() => resource.refresh()}>重试</button></p>}
      <div className="rg-form-grid">
        <Field label="每单位运费（元）" htmlFor="policy-freight" hint="留空或未改动不写；输入 0 会写入有效零价。">
          <input id="policy-freight" type="number" inputMode="decimal" min="0" max="10000" step="0.01"
            value={value.value ?? ''} disabled={busy}
            onChange={event => onChange({ ...value, open: true, value: event.target.value })} />
        </Field>
      </div>
      <button type="button" className="text-button" onClick={onOpenFreightTab}>
        到「客户商品运费」删除规则或采纳手动录入
      </button>
    </details>
  </section>
}

/* ------------------------------------------------------------------ *
 * 规则来源摘要
 * ------------------------------------------------------------------ */

function SourceLine({ title, state, text }) {
  return <div><dt>{title}</dt><dd><span className={'badge source-' + state}>{ruleStateLabel(state)}</span> {text}</dd></div>
}

function ruleStateLabel(state) {
  return { none: '无规则', inactive: '未生效或已停用', active: '生效中', error: '读取失败', loading: '读取中' }[state] ?? ''
}

export function PolicySourceSummary({ categoryState, allRebate, allGift, categoryRule, categoryLabelText }) {
  const giftState = allGift === 'error' ? 'error'
    : allGift === undefined ? 'loading'
      : allGift === null ? 'none'
        : ruleStateText(allGift) === '生效中' ? 'active' : 'inactive'
  const giftText = allGift === 'error' ? '通用搭赠读取失败'
    : allGift === undefined ? '通用搭赠读取中…'
      : allGift === null ? '该商品没有通用搭赠规则'
        : giftTierBrief(allGift) + ' · ' + validityText(allGift) + ' · ' + ruleStateText(allGift)
  return <dl className="rg-source" aria-label="规则来源摘要">
    <SourceLine title="客户类别返利" state={categoryState === 'error' ? 'error' : categoryState === 'loading' ? 'loading'
      : categoryRule ? (ruleStateText(categoryRule) === '生效中' ? 'active' : 'inactive') : 'none'}
    text={categoryState === 'error' ? '客户档案读取失败'
      : categoryState === 'loading' ? '客户档案读取中…'
        : categoryRule ? categoryLabelText + ' · ' + rebateRateText(categoryRule) + ' · ' + validityText(categoryRule) + ' · ' + ruleStateText(categoryRule)
          : (categoryLabelText && categoryLabelText !== '—' ? categoryLabelText + '：' : '') + '无客户类别返利'} />
    <SourceLine title="客户全部商品返利" state={allRebate === undefined ? 'loading'
      : allRebate ? (ruleStateText(allRebate) === '生效中' ? 'active' : 'inactive') : 'none'}
    text={allRebate === undefined ? '读取中…'
      : allRebate ? rebateRateText(allRebate) + ' · ' + validityText(allRebate) + ' · ' + ruleStateText(allRebate)
        : '无客户全部商品返利'} />
    <SourceLine title="商品通用搭赠" state={giftState} text={giftText} />
  </dl>
}

/* ------------------------------------------------------------------ *
 * 客户 + 指定商品联合配置
 * ------------------------------------------------------------------ */

export function ProductPolicyEditor({
  customer, product, rebateRows, giftRows, allGift, categoryRule, categoryState, categoryLabelText,
  allRebate, types, api, useResource, onSaved, onBack, onDirtyChange, onOpenFreightTab, onConflictRefresh,
  refreshKey = 0,
}) {
  const customerKey = String(customer.id)
  const productKey = String(product.id)
  const coordinateRows = (rebateRows ?? []).filter(rule => String(rule.customer_id) === customerKey
    && String(rule.product_id) === productKey)
  const giftBaseline = (giftRows ?? []).find(rule => String(rule.customer_id) === customerKey
    && String(rule.product_id) === productKey) ?? null
  // 200 返回的权威搭赠行立即替换基线；列表刷新后到达的同一条再覆盖一次。
  const [giftBaselineState, setGiftBaselineState] = useState(giftBaseline)
  useEffect(() => {
    if (giftBaseline) setGiftBaselineState(giftBaseline)
  }, [giftBaseline?.id, giftBaseline?.version, giftBaseline?.updated_at])
  const [drafts, setDrafts] = useState(() => coordinateRows.map((rule, index) => rebateDraftFromRule(rule, index)))
  const [deleted, setDeleted] = useState([])
  const [gift, setGift] = useState(() => giftFormFromRule(giftBaseline))
  const [giftDeleted, setGiftDeleted] = useState(false)
  const [freight, setFreight] = useState({ open: false, value: '', baseline: undefined, error: '' })
  const [errors, setErrors] = useState({})
  const [serverError, setServerError] = useState('')
  const [conflict, setConflict] = useState('')
  const [saved, setSaved] = useState('')
  const [busy, setBusy] = useState(false)
  const splitTypes = useGiftSplitTypes(api)
  const unitsState = useProductUnits(api, product.id)
  const unitNames = useUnitNames(api, (rebateRows ?? []).map(rule => rule.product_id))

  function mark() { onDirtyChange?.(true); setSaved('') }

  function changeDraft(index, patch) {
    mark()
    setErrors(current => {
      if (!current['rebates.' + index]) return current
      const next = { ...current }
      delete next['rebates.' + index]
      return next
    })
    if (index < 0 && patch.add) {
      const used = new Set(drafts.map(draft => rebateCoordinate(draft.type_id, draft.unit_id)))
      const typeOptions = types.length ? types : [NORMAL_REBATE_TYPE]
      const type = typeOptions.find(item => !used.has(rebateCoordinate(item.id, ''))) ?? typeOptions[0]
      setDrafts(current => [...current, blankRebateDraft(type.id, current.length)])
      return
    }
    setDrafts(current => current.map((draft, position) => position === index ? { ...draft, ...patch } : draft))
  }

  function deleteDraft(draft) {
    mark()
    setDrafts(current => current.filter(item => item.uid !== draft.uid))
    if (draft.rule) setDeleted(current => [...current, draft.rule])
  }

  function restore(rule) {
    mark()
    setDeleted(current => current.filter(item => item !== rule))
    setDrafts(current => [...current, rebateDraftFromRule(rule, current.length)])
  }

  function save() {
    setBusy(true)
    setErrors({})
    setServerError('')
    setConflict('')
    setSaved('')
    const built = buildPolicyPayload({
      productId: product.id, drafts, deleted, giftBaseline: giftBaselineState, giftDeleted,
      gift: giftDeleted ? null : { ...gift, splitTypes },
      freight, freightBaseline: freight.baseline,
    })
    if (Object.keys(built.errors).length) {
      setErrors(built.errors)
      setBusy(false)
      return
    }
    if (built.empty) {
      setBusy(false)
      onDirtyChange?.(false)
      setSaved('没有需要保存的改动。')
      return
    }
    api('/admin/customer-policies/' + customer.id, built.body, 'PUT').then(response => {
      const merged = applyRebateResponse(drafts, response.rebates ?? [], deleted)
      setDrafts(merged.drafts)
      setDeleted(merged.deleted)
      if (response.freight) {
        const cents = response.freight.unit_cents
        setFreight(current => ({
          ...current,
          baseline: cents === null || cents === undefined ? null : { unit_cents: cents },
          value: cents === null || cents === undefined ? '' : (cents / 100).toFixed(2),
        }))
      }
      if (response.gift !== undefined) {
        // 200 的礼物段是权威行：保存时回填服务端归一化后的档位，删除时恢复未配置表单，
        // 避免下一次保存拿旧表单把刚删除的规则又新增回来。
        setGiftDeleted(false)
        setGiftBaselineState(response.gift)
        setGift(giftFormFromRule(response.gift))
      }
      onDirtyChange?.(false)
      setSaved('设置已保存，已按服务端最新版本更新基线。')
      onSaved?.(response)
    }).catch(error => {
      const mapped = policyPathError(error)
      if (error?.status === 409 || !error?.status) {
        setConflict(error.message + ' 组合内容已在别处变化：请核对下方差异后重新确认，本地输入不会被静默覆盖。')
        onConflictRefresh?.()
      } else if (mapped.key) setErrors(current => ({ ...current, [mapped.key]: mapped.message }))
      else setServerError(error.message)
    }).finally(() => setBusy(false))
  }

  const diffs = conflict ? conflictDiffText(drafts, deleted, giftBaselineState, {
    rebates: coordinateRows.map(rule => ({ type_id: rule.type_id, unit_id: rule.unit_id, ...rule })),
    gift: (giftRows ?? []).find(rule => String(rule.customer_id) === customerKey
      && String(rule.product_id) === productKey) ?? null,
  }) : []

  return <div className="column">
    <section className="card rg-intro">
      <div className="card-title">
        <button type="button" className="text-button" onClick={onBack}>返回客户总览</button>
        <h2>客户 + 指定商品联合配置</h2>
        <p className="muted">客户与商品只在顶部选择一次；返利、搭赠与运费在同一次保存中提交。</p>
      </div>
      <p className="rg-note">{COPY.sourceNote}</p>
      <PolicySourceSummary categoryState={categoryState} categoryRule={categoryRule}
        categoryLabelText={categoryLabelText} allRebate={allRebate} allGift={allGift} />
    </section>

    <RebateLinesEditor drafts={drafts} deleted={deleted} onChange={changeDraft} onDelete={deleteDraft}
      onRestore={restore} units={unitsState.units} types={types} errors={errors} busy={busy} />

    <GiftPolicySection form={{ ...gift, productId: product.id }} baseline={giftBaselineState}
      splitTypes={splitTypes} api={api} useResource={useResource} deleted={giftDeleted} busy={busy}
      onDelete={next => { mark(); setGiftDeleted(next) }}
      error={errors.gift}
      onFormChange={next => { mark(); setGift(next) }} />

    <FreightPolicySection customerId={customer.id} productId={product.id} useResource={useResource}
      value={freight} busy={busy} refreshKey={refreshKey}
      onChange={next => { mark(); setFreight(next) }} onOpenFreightTab={onOpenFreightTab} />

    <section className="card">
      {conflict && <div className="inline-alert error" role="alert">{conflict}
        {diffs.length > 0 && <ul className="rg-diff-list" role="list">
          {diffs.map((line, index) => <li key={index}>{line}</li>)}
        </ul>}
      </div>}
      {errors['rebates'] && <span className="field-error" role="alert">{errors.rebates}</span>}
      {errors.freight && <span className="field-error" role="alert">{errors.freight}</span>}
      {serverError && <p className="inline-alert error" role="alert">{serverError}</p>}
      {saved && <p className="inline-alert success" role="status">{saved}</p>}
      <div className="rg-form-action">
        <button type="button" className="button secondary" disabled={busy} onClick={onBack}>返回</button>
        <button type="button" className="button primary" disabled={busy} onClick={save}>
          {busy ? '正在保存…' : '保存设置'}
        </button>
      </div>
    </section>
  </div>
}

/* ------------------------------------------------------------------ *
 * 按客户配置（默认 Tab）
 * ------------------------------------------------------------------ */

export function CustomerPolicyPanel({
  useResource, api, sessionFetch, identity, initialTarget = null, refreshKey = 0, onDirtyChange = null,
  onOpenFreightTab = null,
}) {
  const [customer, setCustomer] = useState(initialTarget?.customer ?? null)
  const [product, setProduct] = useState(initialTarget?.product ?? null)
  const [mode, setMode] = useState(initialTarget?.product ? 'product' : 'overview')
  const [notice, setNotice] = useState('')
  const [dirty, setDirty] = useState(false)
  const [signal, setSignal] = useState(0)
  // 未保存修改上报给父页：切换页签或离开页面前要能提示。
  useEffect(() => { onDirtyChange?.(dirty) }, [dirty])
  const [syncKey, setSyncKey] = useState(0)

  const rebateCategory = useResource('/admin/rebate-rules?scope=category', signal + refreshKey)
  const rebateAll = useResource('/admin/rebate-rules?scope=customer_all', signal + refreshKey)
  const rebateProduct = useResource('/admin/rebate-rules?scope=customer_product', signal + refreshKey)
  const giftAll = useResource('/admin/gift-rules?scope=all', signal + refreshKey)
  const giftCustomer = useResource('/admin/gift-rules?scope=customer', signal + refreshKey)
  const typesResource = useResource('/admin/rebate-types', signal + refreshKey)
  const categoriesResource = useResource('/catalog?kind=categories', signal + refreshKey)
  const profile = useResource(customer?.id ? '/customers?customer_id=' + customer.id : null, signal + syncKey)

  const types = Array.isArray(typesResource.value) ? typesResource.value : []
  const categories = Array.isArray(categoriesResource.value) ? categoriesResource.value : null
  // 从「通用规则」带商品跳进来时，同一挂载内也要切到这个商品并直接打开联合配置；
  // 带 clearCustomer 的跳转必须重新等用户选客户，不能沿用上一次的客户。
  const jumpNonce = initialTarget?.nonce ?? null
  useEffect(() => {
    if (!jumpNonce) return
    setCustomer(initialTarget.customer ?? null)
    setProduct(initialTarget.product ?? null)
    setMode(initialTarget.product ? 'product' : 'overview')
    setDirty(false)
    setNotice('')
  }, [jumpNonce])
  const customerCategory = Array.isArray(profile.value) ? profile.value[0]?.category : undefined
  const categoryLabelText = categories
    ? (categories.find(choice => String(choice.id) === String(customerCategory))?.label
      ?? String(customerCategory ?? '—'))
    : '客户类别读取中'
  const listResources = [rebateCategory, rebateAll, rebateProduct, giftAll, giftCustomer]
  const loaded = listResources.every(resource => Array.isArray(resource.value))
  const listError = rebateCategory.error || rebateAll.error || rebateProduct.error || giftAll.error || giftCustomer.error

  const refreshAll = useCallback(() => {
    rebateCategory.refresh(); rebateAll.refresh(); rebateProduct.refresh()
    giftAll.refresh(); giftCustomer.refresh(); typesResource.refresh(); categoriesResource.refresh()
    setSyncKey(value => value + 1)
  }, [rebateCategory, rebateAll, rebateProduct, giftAll, giftCustomer, typesResource, categoriesResource])

  const allRules = [
    ...(Array.isArray(rebateAll.value) ? rebateAll.value : []),
    ...(Array.isArray(rebateProduct.value) ? rebateProduct.value : []),
  ]
  const customerGifts = Array.isArray(giftCustomer.value) ? giftCustomer.value : []
  const entries = customerPolicyEntries({ customerId: customer?.id, rebateRows: allRules, giftRows: customerGifts })
  const unitNames = useUnitNames(api, entries.map(entry => entry.product_id).filter(Boolean))
  const filters = useRuleFilters(entries, entry => [
    entry.product_name, entry.product_id, entry.customer_name, entry.type_name, typeNameFor(entry, types),
  ])

  function confirmDiscard() {
    return !dirty || window.confirm('当前联合配置有未保存的修改，继续会丢弃这些输入，确定继续？')
  }

  function pickCustomer(choice) {
    if (!confirmDiscard()) return
    setCustomer(choice)
    // 从「通用规则」带商品跳转时保留商品，直接进入联合配置。
    if (!product) setMode('overview')
    setDirty(false)
    setNotice('')
  }

  function pickProduct(choice) {
    if (!confirmDiscard()) return
    setProduct(choice)
    setMode(choice ? 'product' : 'overview')
    setDirty(false)
    setNotice('')
  }

  function backToOverview() {
    if (!confirmDiscard()) return
    setMode('overview')
    setDirty(false)
  }

  function saved(message) {
    setNotice(message)
    setDirty(false)
    setSignal(value => value + 1)
    setSyncKey(value => value + 1)
  }

  const customerAll = allRules.find(rule => rule.scope === 'customer_all'
    && String(rule.customer_id) === String(customer?.id)) ?? null
  const categoryRule = customerCategory === undefined || customerCategory === null ? null
    : (Array.isArray(rebateCategory.value) ? rebateCategory.value : [])
      .find(rule => String(rule.category) === String(customerCategory)) ?? null
  const allGift = giftAll.error ? 'error'
    : Array.isArray(giftAll.value) && product?.id
      ? giftAll.value.find(rule => String(rule.product_id) === String(product.id)) ?? null
      : giftAll.value === null ? undefined : (product?.id ? null : undefined)
  const categoryState = profile.error ? 'error' : profile.value === null ? 'loading' : 'ready'

  return <div className="column rg-page">
    <section className="card rg-intro">
      <div className="card-title"><h2>按客户配置</h2><p className="muted">{COPY.intro}</p></div>
      <p className="rg-note">{COPY.customerNote}</p>
      <div className="rg-form-grid">
        <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="customers" label="客户" required
            value={customer?.id ?? ''} onChange={pickCustomer} />
        </div>
        {mode !== 'overview' && <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="products" label="销售商品" required
            value={product?.id ?? ''} onChange={pickProduct} />
        </div>}
      </div>
      <div className="rg-form-action">
        <button type="button" className="button secondary" disabled={!customer}
          onClick={() => { if (!confirmDiscard()) return; setMode('all'); setProduct(null); setDirty(false) }}>
          设置全部商品返利</button>
        <button type="button" className="button primary" disabled={!customer}
          onClick={() => { if (!confirmDiscard()) return; setMode('product'); setDirty(false); setNotice('') }}>
          选择商品配置</button>
      </div>
    </section>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    {!customer && <section className="card"><EmptyState title="请先选择客户"
      hint="选客户后默认显示该客户全部返利与搭赠聚合总览，再进入具体范围编辑。" /></section>}
    {customer && mode === 'overview' && <>
      {!loaded && !listError && <section className="card"><p className="rg-loading" role="status">正在读取该客户的规则…</p></section>}
      {listError && <LoadError message={listError} onRetry={refreshAll} />}
      {loaded && <ListFilters id="customer-policy" searchLabel="搜索客户规则"
        searchPlaceholder="商品、种类或客户" searchTip="匹配商品与返利种类；日期按有效期重叠筛选。"
        query={filters.query} onQuery={filters.setQuery}
        range={filters.range} onRange={filters.setRange}
        status={filters.status} onStatus={filters.setStatus}
        total={entries.length} filtered={filters.filtered.length} filtering={filters.filtering}
        chips={filters.chips} onClear={filters.clear} actions={null} />}
      {loaded && !filters.filtered.length && <section className="card"><EmptyState
        title={entries.length ? '没有符合筛选条件的规则' : '该客户暂无返利或搭赠设置'}
        hint={entries.length ? '调整搜索、有效期或状态筛选后再试。' : '可以设置全部商品返利，或选择一个商品做联合配置。'} /></section>}
      {loaded && filters.filtered.length > 0 && <section className="card">
        <div className="table-scroll">
          <table className="rg-table">
            <caption className="visually-hidden">该客户全部返利与搭赠</caption>
            <thead><tr><th scope="col">范围</th><th scope="col">内容</th><th scope="col">状态</th>
              <th scope="col">有效期（首尾包含）</th><th scope="col">操作</th></tr></thead>
            <tbody>{filters.filtered.map(entry => <tr key={entry.entryKey}>
              <td>{entryRange(entry)}</td>
              <td>{entryContent(entry, unitNames, types)}</td>
              <td><StatusBadge enabled={enabledOf(entry)} /></td>
              <td>{validityText(entry)}</td>
              <td><button type="button" className="text-button" onClick={() => {
                if (!confirmDiscard()) return
                if (entry.entryKind === 'all') { setMode('all'); setProduct(null) } else {
                  setProduct({ id: String(entry.product_id), label: entry.product_name ?? String(entry.product_id) })
                  setMode('product')
                }
                setDirty(false)
              }}>编辑</button></td>
            </tr>)}</tbody>
          </table>
        </div>
      </section>}
    </>}
    {customer && mode === 'all' && <AllProductsRebateEditor customer={customer} allRule={customerAll}
      api={api} onBack={backToOverview} onDirtyChange={setDirty}
      onSaved={message => saved(message)} />}
    {customer && mode === 'product' && !product && <section className="card">
      <EmptyState title="请选择要配置的商品" hint="客户已在顶部选定；选商品后同屏编辑返利、搭赠与运费。" />
    </section>}
    {customer && mode === 'product' && product && !loaded && !listError && <section className="card">
      <p className="rg-loading" role="status">正在读取该客户与商品的规则…</p>
    </section>}
    {customer && mode === 'product' && product && loaded && <ProductPolicyEditor
      key={customerKeyOf(customer) + '/' + product.id}
      customer={customer} product={product} rebateRows={Array.isArray(rebateProduct.value) ? rebateProduct.value : []}
      giftRows={customerGifts} allGift={allGift} categoryRule={categoryRule}
      categoryState={categoryState} categoryLabelText={categoryLabelText}
      allRebate={customerAll} types={types} api={api} useResource={useResource}
      onBack={backToOverview} onDirtyChange={setDirty}
      onOpenFreightTab={() => { onOpenFreightTab?.() }}
      onConflictRefresh={refreshAll} refreshKey={refreshKey}
      onSaved={() => saved('客户与商品联合配置已保存。')} />}
  </div>
}

function customerKeyOf(customer) {
  return String(customer?.id ?? '')
}

/* ------------------------------------------------------------------ *
 * 通用规则：客户类别返利 + 通用商品搭赠（并列）
 * ------------------------------------------------------------------ */

export function GeneralPolicyPanel({ useResource, api, sessionFetch, refreshKey = 0, onOpenCustomerPolicy }) {
  const [notice, setNotice] = useState('')
  const [signal, setSignal] = useState(0)
  const boundUseResource = useCallback(
    (path, key = 0, timeout) => useResource(path, key + signal + refreshKey, timeout),
    [useResource, signal, refreshKey])
  const typesResource = boundUseResource('/admin/rebate-types')
  const categoriesResource = boundUseResource('/catalog?kind=categories')
  const categoryOptions = Array.isArray(categoriesResource.value) ? categoriesResource.value : null
  const types = Array.isArray(typesResource.value) ? typesResource.value : []
  return <div className="column">
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    <div className="policy-general-grid">
      <div className="column">
        <CategoryRebatePanel useResource={boundUseResource} api={api} sessionFetch={sessionFetch}
          categoryOptions={categoryOptions} categoryError={categoriesResource.error}
          setNotice={message => { setNotice(message); setSignal(value => value + 1) }} />
      </div>
      <div className="column">
        <GiftAllPanel useResource={boundUseResource} api={api} sessionFetch={sessionFetch}
          setNotice={message => { setNotice(message); setSignal(value => value + 1) }}
          onShowCustomer={() => onOpenCustomerPolicy?.()}
          onOpenCustomerPolicy={(productId, productName) => onOpenCustomerPolicy?.(
            { id: String(productId), label: productName }, { clearCustomer: true })} />
      </div>
    </div>
    <p className="rg-note">当前共有 {types.length} 种返利种类；种类管理与批量导入在页面右上角。</p>
  </div>
}

/* ------------------------------------------------------------------ *
 * 页面：Tab 容器 + 页头动作（返利种类管理 / 批量导入）
 * ------------------------------------------------------------------ */

export function CustomerPoliciesPage({
  useResource, api, sessionFetch, identity, tab: controlledTab = null, onTabChange = null,
  initialTab = 'customer', initialCustomer = null, initialProduct = null, onPolicyDirtyChange = null,
}) {
  const [localTab, setLocalTab] = useState(initialTab)
  const [policyDirty, setPolicyDirty] = useState(false)
  const tab = controlledTab ?? localTab
  const setTab = next => { setLocalTab(next); onTabChange?.(next) }
  const [jumpTarget, setJumpTarget] = useState(() => initialProduct
    ? { customer: initialCustomer ?? null, product: initialProduct, nonce: 1 }
    : { customer: initialCustomer ?? null, product: null, nonce: 0 })
  useEffect(() => {
    if (initialProduct) setJumpTarget({ customer: initialCustomer ?? null, product: initialProduct, nonce: 1 })
  }, [initialProduct?.id])
  const [refreshKey, setRefreshKey] = useState(0)
  const [typesOpen, setTypesOpen] = useState(false)
  const [importKind, setImportKind] = useState('')
  const [freightImportOpen, setFreightImportOpen] = useState(false)
  const [notice, setNotice] = useState('')
  const typesResource = useResource('/admin/rebate-types', refreshKey)
  const types = Array.isArray(typesResource.value) ? typesResource.value : []

  function go(tabKey) {
    if (tabKey !== tab && policyDirty && !window.confirm('当前联合配置有未保存的修改，切换页签会丢弃这些输入，确定继续？')) return
    setTab(tabKey)
    setImportKind('')
    setPolicyDirty(false)
    onPolicyDirtyChange?.(false)
  }

  function imported(message) {
    setRefreshKey(value => value + 1)
    setNotice(message + '，总览、列表与规则来源摘要已刷新。')
  }

  if (identity && identity.can_manage_rules === false) {
    return <section className="card">
      <div className="card-title"><h2>无权维护优惠与规则</h2>
        <p className="muted">只有管理员可以维护返利、搭赠与客户商品运费。</p></div>
    </section>
  }

  return <div className="column rg-page">
    <div className="rg-page-head">
      <Tabs tabs={POLICY_TABS} value={tab} onChange={go} label="优惠与规则" idPrefix="policies"
        activateOnFocus={false} />
      <div className="rg-page-actions">
        <button type="button" className="button secondary" onClick={() => setTypesOpen(true)}>返利种类管理</button>
        <div className="policy-import-menu">
          <label htmlFor="policy-import-kind" className="muted">批量导入</label>
          <select id="policy-import-kind" value={importKind}
            onChange={event => setImportKind(event.target.value)}>
            <option value="">选择类型</option>
            <option value="rebate">返利</option>
            <option value="gift">搭赠</option>
            <option value="freight">运费</option>
          </select>
        </div>
      </div>
    </div>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    {importKind === 'rebate' && <section className="card rg-import-card">
      <PolicyImport kind="rebate-rules" api={api} showNotice={false}
        onImported={() => imported('返利规则已批量导入')} />
    </section>}
    {importKind === 'gift' && <section className="card rg-import-card">
      <PolicyImport kind="gift-rules" api={api} showNotice={false}
        onImported={() => imported('搭赠规则已批量导入')} />
    </section>}
    {importKind === 'freight' && <section className="card rg-import-card">
      <button type="button" className="button secondary" onClick={() => setFreightImportOpen(true)}>
        打开运费批量导入
      </button>
      <FreightImportDialog open={freightImportOpen} onClose={() => setFreightImportOpen(false)}
        api={api} sessionFetch={sessionFetch} onImported={() => imported('运费规则已批量导入')} />
    </section>}
    <div role="tabpanel" id={'policies-panel-' + tab} aria-labelledby={'policies-tab-' + tab}>
      {tab === 'customer' && <CustomerPolicyPanel useResource={useResource}
        api={api} sessionFetch={sessionFetch} identity={identity} refreshKey={refreshKey}
        initialTarget={{ ...jumpTarget }}
        onOpenFreightTab={() => go('freight')}
        onDirtyChange={next => { setPolicyDirty(next); onPolicyDirtyChange?.(next) }} />}
      {tab === 'general' && <GeneralPolicyPanel useResource={useResource}
        api={api} sessionFetch={sessionFetch} refreshKey={refreshKey}
        onOpenCustomerPolicy={(product, options) => {
          setJumpTarget(current => ({
            customer: options?.clearCustomer ? null : current.customer,
            product: product ?? null,
            nonce: current.nonce + 1,
          }))
          setTab('customer')
          setImportKind('')
        }} />}
      {tab === 'freight' && <FreightManagement api={api} sessionFetch={sessionFetch}
        useResource={(path, key = 0, timeout) => useResource(path, key + refreshKey, timeout)} />}
    </div>
    {typesOpen && <Modal title="返利种类管理" description="新增返利种类后，请在「按客户配置 → 指定商品」里填写返利值。"
      onClose={() => { setTypesOpen(false); typesResource.refresh() }}
      footer={<button type="button" className="button secondary" onClick={() => {
        setTypesOpen(false); typesResource.refresh()
      }}>返回规则页</button>}>
      <RebateTypesPanel useResource={useResource} api={api} typesResource={typesResource}
        setNotice={setNotice} />
    </Modal>}
    <p className="rg-note">当前共有 {types.length} 种返利种类。</p>
  </div>
}
