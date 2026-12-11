import { useCallback, useEffect, useRef, useState } from 'react'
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

export function blankRebateDraft(typeId = 1, index = 0, uid = null) {
  return { ...rebateDraftFromRule(null, index), type_id: String(typeId || 1),
    ...(uid ? { uid } : {}) }
}

/** 编辑行键单调递增：新增/删除后再添加也不复用仍存在的行键。 */
export function nextRebateRowKey(sequence) {
  return 'new-row-' + Number(sequence)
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
 * 返回 { body, errors, targets, empty }：
 * - errors 以稳定行键为键（draft:<uid> / deleted:<id>）或以字段键（gift / freight）保存；
 * - targets 按 `rebates.N` 请求顺序记录 {kind:'draft', uid} 或 {kind:'deleted', id}，
 *   服务器 400 的 `rebates.N` 据此映射回行，不能直接拿 N 当下标。
 */
export function buildPolicyPayload({
  productId = null, drafts = [], deleted = [], gift = null, giftBaseline = null,
  freight = null, freightBaseline = undefined, giftDeleted = false,
}) {
  const errors = {}
  // 全表有效坐标预查重复：有金额的行即使本次未改动，也不允许同坐标另一行提交。
  const validDrafts = drafts.filter(draft => String(draft.value ?? '').trim())
  const duplicates = duplicateRebateCoordinates(validDrafts)
  // 只提交有改动的返利行：未改动的既有行、以及新加但还没填金额的空行都不发、也不阻塞其它字段。
  const pending = drafts.map((draft, index) => ({ draft, index }))
    .filter(({ draft }) => !(!draft.rule && !String(draft.value ?? '').trim()))
    .filter(({ draft }) => draft.rule ? !sameRebate(draft, draft.rule) : true)
  const rebates = []
  const targets = []
  pending.forEach(({ draft }) => {
    const key = rebateCoordinate(draft.type_id, draft.unit_id)
    if (duplicates.has(key)) {
      errors['draft:' + draft.uid] = '同一返利种类与单位只能设置一条，请删除重复行。'
      return
    }
    const rowErrors = validateRebateDraft(draft)
    if (Object.keys(rowErrors).length) {
      errors['draft:' + draft.uid] = Object.values(rowErrors)[0]
      return
    }
    rebates.push({
      type_id: Number(draft.type_id),
      unit_id: unitIdValue(draft.unit_id),
      op: 'save',
      expected: rebateStamp(draft.rule),
      value: rebateDraftValue(draft),
    })
    targets.push({ kind: 'draft', uid: draft.uid })
  })
  deleted.forEach(rule => {
    if (!rule || rule.id === null || rule.id === undefined) {
      errors['deleted:' + (rule?.id ?? 'missing')] = '这条返利没有可删除的基线版本，请刷新后重试。'
      return
    }
    const key = rebateCoordinate(rule.type_id ?? 1, rule.unit_id)
    if (pending.some(({ draft }) => rebateCoordinate(draft.type_id, draft.unit_id) === key)) {
      errors['deleted:' + rule.id] = '同一种类与单位仍在编辑列表中，不能同时删除。'
      return
    }
    rebates.push({
      type_id: Number(rule.type_id ?? 1),
      unit_id: rule.unit_id === null || rule.unit_id === undefined ? null : Number(rule.unit_id),
      op: 'delete',
      expected: rebateStamp(rule),
    })
    targets.push({ kind: 'deleted', id: rule.id })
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
  if (freight && !freight.error) {
    const cents = parseMoneyCents(freight.value)
    if (Number.isNaN(cents)) errors.freight = '请填写最多两位小数的每单位运费。'
    else if (cents !== null && (cents < 0 || cents > 1_000_000)) errors.freight = '每单位运费须为 0 至 10000 元。'
    // 折叠只影响显示：只要基线读取成功且金额确实变化（0 也算），就随同一次保存提交。
    else if (cents !== null && freightBaseline !== undefined) {
      const stored = freightBaseline?.unit_cents ?? null
      if (stored !== cents) freightOp = { expected_unit_cents: stored, unit_cents: cents }
    }
  }

  const body = { product_id: productId === null || productId === undefined || productId === '' ? null : Number(productId) }
  if (rebates.length) body.rebates = rebates
  if (giftOp) body.gift = giftOp
  if (freightOp) body.freight = freightOp
  return { body, errors, targets, empty: !rebates.length && !giftOp && !freightOp }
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

/**
 * 409 / 断线后的逐项核对：用当前最新服务端行对比本地表单，区分「已落库」「仍需提交」
 * 与「服务端已被改动」。只读计算，不修改任何表单，供用户确认后再采用基线。
 */
export function policyConflictItems({ drafts = [], deleted = [], gift = null, giftBaseline = null,
  giftDeleted = false, freight = null, freightBaseline = undefined,
  serverRebates = [], serverGift = null, serverFreight = undefined }) {
  const items = []
  const findServer = row => (serverRebates ?? [])
    .find(rule => rebateCoordinate(rule.type_id, rule.unit_id) === rebateCoordinate(row.type_id, row.unit_id))
  ;(drafts ?? []).forEach(draft => {
    const filled = String(draft.value ?? '').trim()
    if (!draft.rule && !filled) return
    const changed = !draft.rule || !sameRebate(draft, draft.rule)
    if (!changed) return
    const server = findServer(draft)
    const label = rebateLabel({ ...draft, type_name: typeNameFor(draft, []) })
    if (!server) {
      items.push({ key: 'draft:' + draft.uid, label, state: draft.rule ? 'gone' : 'new',
        detail: draft.rule ? '服务端已没有这条规则，本次基线失效；再次保存会按新规则创建。' : '新规则尚未落库。' })
    } else if (sameRebate(draft, server)) {
      items.push({ key: 'draft:' + draft.uid, label, state: 'saved', detail: '服务端已是本次输入的值。' })
    } else {
      items.push({ key: 'draft:' + draft.uid, label, state: 'conflict',
        detail: '服务端最新 v' + (server.version ?? '—') + '：' + rebateRateText(server) + '，与本地输入不同。' })
    }
  })
  ;(deleted ?? []).forEach(rule => {
    const server = findServer(rule)
    const label = rebateLabel(rule)
    if (!server) items.push({ key: 'deleted:' + rule.id, label, state: 'saved', detail: '服务端已删除。' })
    else if (Number(server.version) === Number(rule.version) && server.updated_at === rule.updated_at) {
      items.push({ key: 'deleted:' + rule.id, label, state: 'pending', detail: '仍待按当前版本删除。' })
    } else {
      items.push({ key: 'deleted:' + rule.id, label, state: 'conflict',
        detail: '服务端规则已变为 v' + (server.version ?? '—') + '，删除前需采用最新基线。' })
    }
  })
  if (gift && (giftDeleted || !giftBaseline || giftSignature(gift) !== giftSignature(giftFormFromRule(giftBaseline)))) {
    if (giftDeleted) {
      if (!serverGift) items.push({ key: 'gift', label: '客户商品搭赠', state: 'saved', detail: '服务端已删除。' })
      else if (giftBaseline && Number(serverGift.version) === Number(giftBaseline.version)
        && serverGift.updated_at === giftBaseline.updated_at) {
        items.push({ key: 'gift', label: '客户商品搭赠', state: 'pending', detail: '仍待按当前版本删除。' })
      } else {
        items.push({ key: 'gift', label: '客户商品搭赠', state: 'conflict',
          detail: '服务端搭赠已变为 v' + (serverGift.version ?? '—') + '，删除前需采用最新基线。' })
      }
    } else if (!serverGift) {
      items.push({ key: 'gift', label: '客户商品搭赠', state: giftBaseline ? 'gone' : 'new',
        detail: giftBaseline ? '服务端已没有这条搭赠规则。' : '新搭赠规则尚未落库。' })
    } else if (giftSignature(gift) === giftSignature(giftFormFromRule(serverGift))) {
      items.push({ key: 'gift', label: '客户商品搭赠', state: 'saved', detail: '服务端已是本次输入的值。' })
    } else {
      items.push({ key: 'gift', label: '客户商品搭赠', state: 'conflict',
        detail: '服务端搭赠已变为 v' + (serverGift.version ?? '—') + '，与本地输入不同。' })
    }
  }
  if (freight && !freight.error && freightBaseline !== undefined) {
    const cents = parseMoneyCents(freight.value)
    const stored = freightBaseline?.unit_cents ?? null
    if (cents !== null && !Number.isNaN(cents) && stored !== cents) {
      if (serverFreight === undefined) {
        items.push({ key: 'freight', label: '每单位运费', state: 'pending', detail: '正在核对服务端最新金额。' })
      } else if ((serverFreight ?? null) === cents) {
        items.push({ key: 'freight', label: '每单位运费', state: 'saved', detail: '服务端已是本次输入的金额。' })
      } else {
        items.push({ key: 'freight', label: '每单位运费', state: 'conflict',
          detail: '服务端最新 ¥' + ((serverFreight ?? 0) / 100).toFixed(2) + '/单位，与本地输入不同。' })
      }
    }
  }
  return items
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

export function AllProductsRebateEditor({ customer, allRule, api, onSaved, onBack, onDirtyChange,
  onConflictRefresh, onBusyChange, serverReady = true }) {
  const [draft, setDraft] = useState(() => allRule
    ? rebateDraftFromRule(allRule)
    : { ...rebateDraftFromRule(null), type_id: '1', unit_id: '', method: 'rate', rule: null })
  const [deleting, setDeleting] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [pathError, setPathError] = useState('')
  const [conflict, setConflict] = useState('')
  const [saved, setSaved] = useState('')
  const saveSequence = useRef(0)
  const alive = useRef(true)
  useEffect(() => { onBusyChange?.(busy) }, [busy])
  useEffect(() => {
    alive.current = true
    return () => { alive.current = false; saveSequence.current += 1 }
  }, [])

  function change(patch) {
    setDraft(current => ({ ...current, ...patch }))
    setPathError('')
    setSaved('')
    onDirtyChange?.(true)
  }

  function save() {
    if (!serverReady) {
      setError('客户全部商品返利尚未读取成功，暂不能保存；请先重新读取核对。')
      return
    }
    const token = ++saveSequence.current
    setBusy(true)
    setError('')
    setPathError('')
    setConflict('')
    setSaved('')
    const built = buildPolicyPayload({
      productId: null,
      drafts: deleting ? [] : [draft],
      deleted: deleting && draft.rule ? [draft.rule] : [],
    })
    if (Object.keys(built.errors).length) {
      setPathError(Object.values(built.errors)[0])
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
      if (!alive.current || token !== saveSequence.current) return
      const savedRule = (response?.rebates ?? []).find(item => rebateCoordinate(item.type_id, item.unit_id)
        === rebateCoordinate(draft.type_id, draft.unit_id))?.rule
      setDraft(current => savedRule
        ? { ...rebateDraftFromRule(savedRule), uid: current.uid }
        : { ...rebateDraftFromRule(null), uid: current.uid, type_id: '1', unit_id: '', method: 'rate' })
      setDeleting(false)
      onDirtyChange?.(false)
      setSaved(deleting ? '全部商品返利已删除。' : '全部商品返利已保存。')
      onSaved?.(response)
    }).catch(err => {
      if (!alive.current || token !== saveSequence.current) return
      const mapped = policyPathError(err)
      if (err?.status === 409 || !err?.status) {
        setConflict(err.message + ' 已重新读取该客户全部商品返利：本地输入保留，核对后可采用最新基线再保存。')
        onConflictRefresh?.()
      } else if (mapped.key) setPathError(mapped.message)
      else setError(err.message)
    }).finally(() => {
      if (alive.current && token === saveSequence.current) setBusy(false)
    })
  }

  function adoptBaseline() {
    const latest = allRule ?? null
    if (deleting && !latest) {
      setDraft({ ...rebateDraftFromRule(null), type_id: '1', unit_id: '', method: 'rate', rule: null })
      setDeleting(false)
      onDirtyChange?.(false)
      setSaved('服务端已删除这条全部商品返利，已同步基线。')
    } else {
      const next = latest
        ? { ...rebateDraftFromRule(latest), uid: draft.uid, value: draft.value,
          enabled: draft.enabled, starts_on: draft.starts_on, ends_on: draft.ends_on }
        : { ...draft, rule: null }
      setDraft(next)
      const same = latest && !deleting && sameRebate(next, latest)
      onDirtyChange?.(!same)
      setSaved(latest
        ? (same ? '服务端已是本地输入的值，已同步基线。' : '已采用服务端最新基线并保留输入；请核对后再次保存。')
        : '服务端暂无这条规则，可再次保存按新增提交。')
    }
    setConflict('')
    setError('')
  }

  const serverDiff = conflict ? (() => {
    if (!allRule) return '服务端已没有该客户全部商品返利。'
    if (deleting) return '服务端仍是 v' + allRule.version + '，删除前需采用最新基线。'
    return '服务端最新 v' + allRule.version + '：' + rebateRateText(allRule) + '，与本地输入不同。'
  })() : ''

  return <div className="column">
    <section className="card rg-intro">
      <div className="card-title">
        <button type="button" className="text-button" onClick={onBack} disabled={busy}>返回客户总览</button>
        <h2>全部商品返利</h2>
        <p className="muted">客户“{customer.label ?? customer.id}”的全部商品使用同一正常返利比例。</p>
      </div>
      <p className="rg-note">{COPY.customerNote}</p>
    </section>
    <section className="card rg-form-card">
      <form className="rg-form" onSubmit={event => { event.preventDefault(); save() }} noValidate>
        {!serverReady && <p className="inline-alert error" role="alert">客户全部商品返利尚未读取成功，暂不能新建或覆盖。</p>}
        {pathError && <p className="inline-alert error" role="alert">{pathError}</p>}
        {conflict && <div className="inline-alert error" role="alert">{conflict}
          <p className="rg-diff-list">{serverDiff}</p>
          <div className="rg-form-action">
            <button type="button" className="button secondary" disabled={busy}
              onClick={() => onConflictRefresh?.()}>重新读取核对</button>
            <button type="button" className="button primary" disabled={busy || !serverReady}
              onClick={adoptBaseline}>采用最新基线并保留输入</button>
          </div>
        </div>}
        {error && <p className="inline-alert error" role="alert">{error}</p>}
        <div className="rg-form-grid">
          <Field label="返利比例（%）" htmlFor="all-rebate-value"
            hint="0 到 100，可保留两位小数；同类正常返利会覆盖客户类别设置。">
            <input id="all-rebate-value" type="number" inputMode="decimal" min="0" max="100" step="0.01"
              value={draft.value} disabled={deleting || busy || !serverReady}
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
        {draft.rule && <label className="check-field">
          <input type="checkbox" checked={deleting} disabled={busy}
            onChange={event => { setDeleting(event.target.checked); onDirtyChange?.(true) }} /> 删除这条全部商品返利
        </label>}
        <p className="rg-note">全部商品返利只使用正常返利，不区分单位。</p>
        {saved && <p className="inline-alert success" role="status">{saved}</p>}
        <div className="rg-form-action">
          <button type="button" className="button secondary" disabled={busy} onClick={onBack}>返回</button>
          <button type="submit" className="button primary" disabled={busy || !serverReady}>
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
      const rowError = errors['draft:' + draft.uid]
      return <div className="rg-tier" key={draft.uid}>
        <div className="rg-tier-head">
          <h3>{rebateLabel({ ...draft, type_name: typeNameFor(draft, typeOptions) })}</h3>
          <button type="button" className="text-button danger-text" disabled={busy}
            onClick={() => onDelete(draft)}>{locked ? '删除这条返利' : '移除这行'}</button>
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
          <Field label="截止日（含）" htmlFor={'rebate-end-' + index} hint="截止当天仍然有效；留空表示长期有效。">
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
      将删除：{deleted.map(rule => <span key={rule.id}>
        {rebateLabel(rule)}
        {errors['deleted:' + rule.id] && <span className="field-error" role="alert">
          {' '}{errors['deleted:' + rule.id]}</span>}
        <button type="button" className="text-button" onClick={() => onRestore(rule)}>撤销删除 {rebateLabel(rule)}</button>
      </span>)}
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
          <span><strong>按本页档位赠送</strong><small>与通用商品搭赠分别命中、可叠加；仅本页「不自动搭赠」会阻断通用档位。</small></span>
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
        splitTypesOverride={splitTypes} busy={busy} />}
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

export function FreightPolicySection({ customerId, productId, useResource, value, onChange,
  onHydrate, onServerValue, onSectionError, onReadOk, onOpenFreightTab, busy, refreshKey = 0 }) {
  const [open, setOpen] = useState(false)
  // 精确组合 GET 在选中客户 + 商品后就发出：折叠标题必须能直接给出单价 / 未设规则 / 读取失败。
  const enabled = Boolean(customerId && productId)
  const query = new URLSearchParams({ customer_id: String(customerId ?? ''), product_id: String(productId ?? '') })
  const resource = useResource(enabled ? '/admin/freight?' + query : null, refreshKey)
  const rates = resource.value?.rates
  const exact = Array.isArray(rates) ? (rates.length ? Number(rates[0].unit_cents) : null) : undefined
  useEffect(() => {
    if (!enabled) return
    if (resource.error) { onSectionError?.(resource.error); return }
    if (exact === undefined) return
    onReadOk?.()
    onServerValue?.(exact)
    // 只在首次成功读数时水合基线/输入；之后服务端变化不覆盖本地表单，由冲突核对显式处理。
    if (value.baseline === undefined) {
      onHydrate?.({ baseline: exact === null ? null : { unit_cents: exact },
        value: exact === null ? '' : (exact / 100).toFixed(2) })
    }
    // 水合与折叠/展开不标脏；回调每次渲染都会新建，故只依赖读取结果。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, resource.error, exact])
  const parsed = parseMoneyCents(value.value)
  const stored = value.baseline?.unit_cents ?? null
  const changed = value.baseline !== undefined && !value.error && parsed !== null
    && !Number.isNaN(parsed) && parsed !== stored
  const summary = value.error ? '读取失败（展开查看原因）'
    : value.baseline === undefined ? '读取中…'
      : value.baseline === null ? '未设规则'
        : '¥' + (value.baseline.unit_cents / 100).toFixed(2) + '/单位'
  return <section className="card policy-freight">
    <details open={open} onToggle={event => setOpen(event.currentTarget.open)}>
      <summary>每单位运费 <span className="muted">{summary}</span>
        {changed && <span className="badge source-inactive">有未保存的运费改动，保存时一并提交</span>}</summary>
      <p className="rg-note">{COPY.freightNote}</p>
      {value.error && <p className="inline-alert error" role="alert">{value.error}
        <button type="button" className="text-button" onClick={() => resource.refresh()}>重试</button></p>}
      <div className="rg-form-grid">
        <Field label="每单位运费（元）" htmlFor="policy-freight" hint="留空或未改动不写；输入 0 会写入有效零价。">
          <input id="policy-freight" type="number" inputMode="decimal" min="0" max="10000" step="0.01"
            value={value.value ?? ''} disabled={busy}
            onChange={event => onChange({ ...value, value: event.target.value })} />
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

export function PolicySourceSummary({ categoryState, allRebate, allRebateState = null, allGift,
  categoryRule, categoryLabelText, productRebates = [], giftBaseline = null }) {
  const giftState = allGift === 'error' ? 'error'
    : allGift === undefined ? 'loading'
      : allGift === null ? 'none'
        : ruleStateText(allGift) === '生效中' ? 'active' : 'inactive'
  const giftText = allGift === 'error' ? '通用搭赠读取失败'
    : allGift === undefined ? '通用搭赠读取中…'
      : allGift === null ? '该商品没有通用搭赠规则'
        : giftTierBrief(allGift) + ' · ' + validityText(allGift) + ' · ' + ruleStateText(allGift)
  const rebateState = allRebateState === 'error' ? 'error' : allRebateState === 'loading'
    ? 'loading' : allRebate === undefined ? 'loading'
      : allRebate ? (ruleStateText(allRebate) === '生效中' ? 'active' : 'inactive') : 'none'
  const rebateText = allRebateState === 'error' ? '客户全部商品返利读取失败'
    : allRebateState === 'loading' || allRebate === undefined ? '客户全部商品返利读取中…'
      : allRebate ? rebateRateText(allRebate) + ' · ' + validityText(allRebate) + ' · ' + ruleStateText(allRebate)
        : '无客户全部商品返利'
  const blocked = giftBaseline ? ruleStateText(giftBaseline) === '生效中' && Boolean(giftBaseline.no_auto_gift) : false
  return <>
    <dl className="rg-source" aria-label="规则来源摘要">
      <SourceLine title="客户类别返利" state={categoryState === 'error' ? 'error' : categoryState === 'loading' ? 'loading'
        : categoryRule ? (ruleStateText(categoryRule) === '生效中' ? 'active' : 'inactive') : 'none'}
      text={categoryState === 'error' ? '客户档案读取失败'
        : categoryState === 'loading' ? '客户档案读取中…'
          : categoryRule ? categoryLabelText + ' · ' + rebateRateText(categoryRule) + ' · ' + validityText(categoryRule) + ' · ' + ruleStateText(categoryRule)
            : (categoryLabelText && categoryLabelText !== '—' ? categoryLabelText + '：' : '') + '无客户类别返利'} />
      <SourceLine title="客户全部商品返利" state={rebateState} text={rebateText} />
      {productRebates.length > 0 && <SourceLine title="本商品指定返利"
        state={productRebates.some(rule => ruleStateText(rule) === '生效中') ? 'active' : 'inactive'}
        text={productRebates.map(rule => rebateLabel(rule) + '：' + rebateRateText(rule)
          + ' · ' + ruleStateText(rule)).join('；')} />}
      <SourceLine title="客户商品搭赠" state={giftBaseline
        ? (ruleStateText(giftBaseline) === '生效中' ? 'active' : 'inactive') : 'none'}
        text={giftBaseline
          ? (giftBaseline.no_auto_gift ? '不自动搭赠（生效时阻断通用档位）' : giftTierBrief(giftBaseline))
            + ' · ' + validityText(giftBaseline) + ' · ' + ruleStateText(giftBaseline)
          : '该客户与商品未配置搭赠，通用搭赠照常生效'} />
      <SourceLine title="商品通用搭赠" state={giftState} text={giftText} />
    </dl>
    <p className="rg-note">{blocked
      ? '当前客户商品「不自动搭赠」生效，将阻断下方通用档位；停用或删除后恢复通用搭赠。'
      : allGift && !giftBaseline ? '客户商品未配置搭赠时，通用商品搭赠照常生效；如要阻断需明确选择「不自动搭赠」。'
        : '通用搭赠与客户档位分别命中、可叠加；仅有效的客户「不自动搭赠」会阻断通用档位。'}</p>
    <p className="rg-note">正常返利按「商品指定单位 → 商品全部单位 → 客户全部商品 → 客户类别」逐层覆盖；显式 0 或停用规则会阻断下层同种类返利，其他返利种类独立累加。最终以试算结果为准。</p>
  </>
}

/* ------------------------------------------------------------------ *
 * 客户 + 指定商品联合配置
 * ------------------------------------------------------------------ */

export function ProductPolicyEditor({
  customer, product, rebateRows, giftRows, allGift, categoryRule, categoryState, categoryLabelText,
  allRebate, allRebateState = null, types, api, useResource, onSaved, onBack, onDirtyChange,
  onOpenFreightTab, onConflictRefresh, refreshKey = 0, hydrateNonce = 0, onBusyChange = null,
}) {
  const customerKey = String(customer.id)
  const productKey = String(product.id)
  const coordinateRows = (rebateRows ?? []).filter(rule => String(rule.customer_id) === customerKey
    && String(rule.product_id) === productKey)
  const latestGift = (giftRows ?? []).find(rule => String(rule.customer_id) === customerKey
    && String(rule.product_id) === productKey) ?? null
  const [giftBaselineState, setGiftBaselineState] = useState(latestGift)
  const rowSequence = useRef(0)
  const [drafts, setDrafts] = useState(() => coordinateRows.map((rule, index) => rebateDraftFromRule(rule, index)))
  const [deleted, setDeleted] = useState([])
  const [gift, setGift] = useState(() => giftFormFromRule(latestGift))
  const [giftExpanded, setGiftExpanded] = useState(Boolean(latestGift))
  const [giftDeleted, setGiftDeleted] = useState(false)
  const [freight, setFreight] = useState({ value: '', baseline: undefined, error: '' })
  const [serverFreight, setServerFreight] = useState(undefined)
  const [conflictNonce, setConflictNonce] = useState(0)
  const [errors, setErrors] = useState({})
  const [serverError, setServerError] = useState('')
  const [conflict, setConflict] = useState('')
  const [saved, setSaved] = useState('')
  const [busy, setBusy] = useState(false)
  const [rechecking, setRechecking] = useState(false)
  const [freightRechecking, setFreightRechecking] = useState(false)
  const saveSequence = useRef(0)
  const alive = useRef(true)
  const splitTypes = useGiftSplitTypes(api)
  const unitsState = useProductUnits(api, product.id)
  const unitNames = useUnitNames(api, (rebateRows ?? []).map(rule => rule.product_id))

  useEffect(() => {
    alive.current = true
    return () => { alive.current = false; saveSequence.current += 1 }
  }, [])
  useEffect(() => { onBusyChange?.(busy) }, [busy])
  // 导入/显式刷新后的水合：只在数据已重新就绪时重建表单；409/断线刷新不走这里。
  const hydrated = useRef(hydrateNonce)
  useEffect(() => {
    if (hydrateNonce === hydrated.current) return
    hydrated.current = hydrateNonce
    setDrafts(coordinateRows.map((rule, index) => rebateDraftFromRule(rule, index)))
    setDeleted([])
    setGiftBaselineState(latestGift)
    setGift(giftFormFromRule(latestGift))
    setGiftExpanded(Boolean(latestGift))
    setGiftDeleted(false)
    setFreight({ value: '', baseline: undefined, error: '' })
    setServerFreight(undefined)
    setErrors({})
    setServerError('')
    setConflict('')
    setSaved('')
    rowSequence.current = 0
    onDirtyChange?.(false)
    // 仅在导入等显式刷新代次变化时执行。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hydrateNonce])

  // 409/断线后先等父页按原坐标重读完成，再允许“采用最新基线”，不能用刷新前的旧值覆盖。
  useEffect(() => { setRechecking(false) }, [rebateRows, giftRows])

  function mark() { onDirtyChange?.(true); setSaved('') }

  function clearRowError(key) {
    setErrors(current => {
      if (!current[key]) return current
      const next = { ...current }
      delete next[key]
      return next
    })
  }

  function changeDraft(index, patch) {
    mark()
    if (index < 0 && patch.add) {
      const used = new Set(drafts.map(draft => rebateCoordinate(draft.type_id, draft.unit_id)))
      const typeOptions = types.length ? types : [NORMAL_REBATE_TYPE]
      const type = typeOptions.find(item => !used.has(rebateCoordinate(item.id, ''))) ?? typeOptions[0]
      rowSequence.current += 1
      const uid = nextRebateRowKey(rowSequence.current)
      setDrafts(current => [...current, blankRebateDraft(type.id, current.length, uid)])
      return
    }
    const draft = drafts[index]
    if (draft) clearRowError('draft:' + draft.uid)
    setDrafts(current => current.map((item, position) => position === index ? { ...item, ...patch } : item))
  }

  function deleteDraft(draft) {
    mark()
    clearRowError('draft:' + draft.uid)
    setDrafts(current => current.filter(item => item.uid !== draft.uid))
    // 只有已持久化的行才产生删除操作；未保存的新行直接移除即可。
    if (draft.rule) setDeleted(current => [...current, draft.rule])
  }

  function restore(rule) {
    mark()
    rowSequence.current += 1
    setDeleted(current => current.filter(item => item !== rule))
    setDrafts(current => [...current, { ...rebateDraftFromRule(rule, current.length),
      uid: nextRebateRowKey(rowSequence.current) }])
  }

  function addGift() {
    mark()
    setGiftExpanded(true)
    setGift(giftFormFromRule(null))
    setGiftDeleted(false)
  }

  function save() {
    const token = ++saveSequence.current
    setBusy(true)
    setErrors({})
    setServerError('')
    setConflict('')
    setSaved('')
    const built = buildPolicyPayload({
      productId: product.id, drafts, deleted, giftBaseline: giftBaselineState, giftDeleted,
      gift: giftDeleted || !giftExpanded ? null : { ...gift, splitTypes },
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
      if (!alive.current || token !== saveSequence.current) return
      const merged = applyRebateResponse(drafts, response.rebates ?? [], deleted)
      setDrafts(merged.drafts)
      setDeleted(merged.deleted)
      if (response.freight) {
        const cents = response.freight.unit_cents
        setFreight(current => ({
          ...current,
          baseline: cents === null || cents === undefined ? null : { unit_cents: cents },
          value: cents === null || cents === undefined ? '' : (cents / 100).toFixed(2),
          error: '',
        }))
        setServerFreight(cents)
      }
      if (response.gift !== undefined) {
        // 200 的搭赠段是权威行：保存时回填服务端归一化后的档位，删除时恢复未配置入口，
        // 避免下一次保存拿旧表单把刚删除的规则又新增回来。
        setGiftDeleted(false)
        setGiftBaselineState(response.gift)
        setGift(giftFormFromRule(response.gift))
        setGiftExpanded(Boolean(response.gift))
      }
      setErrors({})
      onDirtyChange?.(false)
      setSaved('设置已保存，已按服务端最新版本更新基线。')
      onSaved?.(response)
    }).catch(error => {
      if (!alive.current || token !== saveSequence.current) return
      const mapped = policyPathError(error)
      if (error?.status === 409 || !error?.status) {
        setConflict(error.message + ' 已重新读取服务端最新值：本地输入保留，请逐项核对后采用最新基线或再次保存。')
        // 列表刷新覆盖返利/搭赠；运费需要按原客户×商品坐标再发一次精确读取。
        setRechecking(true)
        setFreightRechecking(true)
        setConflictNonce(value => value + 1)
        onConflictRefresh?.()
      } else if (mapped.key.startsWith('rebates.')) {
        const target = built.targets[Number(mapped.key.split('.')[1])]
        if (target?.kind === 'draft') setErrors(current => ({ ...current, ['draft:' + target.uid]: mapped.message }))
        else if (target?.kind === 'deleted') {
          setErrors(current => ({ ...current, ['deleted:' + target.id]: mapped.message }))
        } else setServerError(mapped.message)
      } else if (mapped.key) setErrors(current => ({ ...current, [mapped.key]: mapped.message }))
      else setServerError(error.message)
    }).finally(() => {
      if (alive.current && token === saveSequence.current) setBusy(false)
    })
  }

  const conflicts = conflict ? policyConflictItems({
    drafts, deleted, gift, giftBaseline: giftBaselineState, giftDeleted, freight,
    freightBaseline: freight.baseline, serverRebates: coordinateRows,
    serverGift: latestGift, serverFreight,
  }) : []

  function adoptBaselines() {
    const latestByCoordinate = new Map(coordinateRows.map(rule =>
      [rebateCoordinate(rule.type_id, rule.unit_id), rule]))
    const adoptedDrafts = drafts.map(draft => ({
      ...draft,
      rule: latestByCoordinate.get(rebateCoordinate(draft.type_id, draft.unit_id)) ?? null,
    }))
    const adoptedDeleted = deleted
      .map(rule => latestByCoordinate.get(rebateCoordinate(rule.type_id ?? 1, rule.unit_id)) ?? null)
      .filter(Boolean)
    setDrafts(adoptedDrafts)
    setDeleted(adoptedDeleted)
    let adoptedGiftBaseline = latestGift
    let adoptedGiftDeleted = giftDeleted
    if (giftDeleted && !latestGift) {
      adoptedGiftDeleted = false
      adoptedGiftBaseline = null
      setGiftDeleted(false)
      setGiftExpanded(false)
      setGift(giftFormFromRule(null))
    }
    setGiftBaselineState(adoptedGiftBaseline)
    const adoptedFreight = serverFreight === undefined ? freight.baseline
      : (serverFreight === null ? null : { unit_cents: serverFreight })
    if (serverFreight !== undefined) setFreight(current => ({ ...current, baseline: adoptedFreight, error: '' }))
    setConflict('')
    setErrors({})
    setServerError('')
    const residual = policyConflictItems({
      drafts: adoptedDrafts, deleted: adoptedDeleted, gift, giftBaseline: adoptedGiftBaseline,
      giftDeleted: adoptedGiftDeleted, freight, freightBaseline: adoptedFreight,
      serverRebates: coordinateRows, serverGift: latestGift, serverFreight,
    }).some(item => item.state !== 'saved')
    const pendingDelete = adoptedDeleted.some(rule =>
      latestByCoordinate.get(rebateCoordinate(rule.type_id ?? 1, rule.unit_id)))
    const giftPending = adoptedGiftDeleted && Boolean(latestGift)
    const pending = residual || pendingDelete || giftPending
    onDirtyChange?.(pending)
    setSaved(pending
      ? '已采用服务端最新基线并保留本地输入；请核对差异后再次保存。'
      : '服务端已包含本次全部变更，已同步基线。')
  }

  return <div className="column">
    <section className="card rg-intro">
      <div className="card-title">
        <button type="button" className="text-button" onClick={onBack} disabled={busy}>返回客户总览</button>
        <h2>客户 + 指定商品联合配置</h2>
        <p className="muted">客户与商品只在顶部选择一次；返利、搭赠与运费在同一次保存中提交。</p>
      </div>
      <p className="rg-note">{COPY.sourceNote}</p>
      <PolicySourceSummary categoryState={categoryState} categoryRule={categoryRule}
        categoryLabelText={categoryLabelText} allRebate={allRebate} allRebateState={allRebateState}
        allGift={allGift} productRebates={coordinateRows} giftBaseline={latestGift} />
    </section>

    <RebateLinesEditor drafts={drafts} deleted={deleted} onChange={changeDraft} onDelete={deleteDraft}
      onRestore={restore} units={unitsState.units} types={types} errors={errors} busy={busy} />

    {giftExpanded ? <GiftPolicySection form={{ ...gift, productId: product.id }} baseline={giftBaselineState}
      splitTypes={splitTypes} api={api} useResource={useResource} deleted={giftDeleted} busy={busy}
      onDelete={next => { mark(); setGiftDeleted(next) }}
      error={errors.gift}
      onFormChange={next => { mark(); setGift(next) }} /> : <section className="card rg-form-card">
        <div className="card-title"><h2>客户商品搭赠</h2>
          <p className="muted">该客户与商品尚未配置搭赠；通用商品搭赠照常生效。需要专属档位或明确阻断时再添加。</p></div>
        <div className="rg-form-action">
          <button type="button" className="button secondary" disabled={busy} onClick={addGift}>
            添加搭赠规则</button>
        </div>
      </section>}

    <FreightPolicySection customerId={customer.id} productId={product.id} useResource={useResource}
      value={freight} busy={busy} refreshKey={refreshKey + conflictNonce}
      onHydrate={next => setFreight(current => ({ ...current, ...next, error: '' }))}
      onServerValue={cents => { setServerFreight(cents); setFreightRechecking(false) }}
      onSectionError={message => setFreight(current => ({ ...current, error: message }))}
      onReadOk={() => setFreight(current => current.error ? { ...current, error: '' } : current)}
      onChange={next => { mark(); setFreight(next) }}
      onOpenFreightTab={() => onOpenFreightTab?.({ customer_id: customer.id, product_id: product.id })} />

    <section className="card">
      {conflict && <div className="inline-alert error" role="alert">{conflict}
        {conflicts.length > 0 ? <ul className="rg-diff-list" role="list">
          {conflicts.map(item => <li key={item.key}>
            <strong>{item.label}</strong>：
            {{ saved: '已落库', pending: '待保存', conflict: '与本地不同', gone: '服务端已删除', new: '待新增' }[item.state]}
            {' · '}{item.detail}
          </li>)}
        </ul> : <p className="muted">服务端与本地当前没有可见差异。</p>}
        <div className="rg-form-action">
          <button type="button" className="button secondary" disabled={busy}
            onClick={() => onConflictRefresh?.()}>重新读取核对</button>
          <button type="button" className="button primary"
            disabled={busy || rechecking || freightRechecking}
            onClick={adoptBaselines}>{rechecking || freightRechecking
              ? '正在重读最新基线…' : '采用最新基线并保留输入'}</button>
        </div>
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
  onBusyChange = null, onOpenFreightTab = null,
}) {
  const [customer, setCustomer] = useState(initialTarget?.customer ?? null)
  const [product, setProduct] = useState(initialTarget?.product ?? null)
  const [mode, setMode] = useState(initialTarget?.product ? 'product' : 'overview')
  const [notice, setNotice] = useState('')
  const [dirty, setDirty] = useState(false)
  const [editorBusy, setEditorBusy] = useState(false)
  const [hydrateNonce, setHydrateNonce] = useState(0)
  const pendingHydrate = useRef(false)
  const [signal, setSignal] = useState(0)
  // 未保存修改与保存中状态上报给父页：切换页签/离开页面前要能提示，保存期间锁住选择器。
  useEffect(() => { onDirtyChange?.(dirty) }, [dirty])
  useEffect(() => { onBusyChange?.(editorBusy) }, [editorBusy])
  const [syncKey, setSyncKey] = useState(0)

  const rebateCategory = useResource('/admin/rebate-rules?scope=category', signal + refreshKey)
  const rebateAll = useResource('/admin/rebate-rules?scope=customer_all', signal + refreshKey)
  const rebateProduct = useResource('/admin/rebate-rules?scope=customer_product', signal + refreshKey)
  const giftAll = useResource('/admin/gift-rules?scope=all', signal + refreshKey)
  const giftCustomer = useResource('/admin/gift-rules?scope=customer', signal + refreshKey)
  const typesResource = useResource('/admin/rebate-types', signal + refreshKey)
  const categoriesResource = useResource('/catalog?kind=categories', signal + refreshKey)
  const profile = useResource(customer?.id ? '/customers?customer_id=' + customer.id : null, signal + syncKey)

  const listResources = [rebateCategory, rebateAll, rebateProduct, giftAll, giftCustomer]
  const loaded = listResources.every(resource => Array.isArray(resource.value))
  const listError = listResources.map(resource => resource.error).find(Boolean) || ''
  const customerKey = customerKeyOf(customer)
  // 成功读出过的列表快照：刷新期间保持编辑器挂载，避免 409/断线/保存后刷新把本地表单销毁。
  const [stable, setStable] = useState(null)
  useEffect(() => {
    if (!loaded || !customerKey) return
    setStable({
      key: customerKey,
      rebateCategory: rebateCategory.value ?? [],
      rebateAll: rebateAll.value ?? [],
      rebateProduct: rebateProduct.value ?? [],
      giftAll: giftAll.value ?? [],
      giftCustomer: giftCustomer.value ?? [],
      types: Array.isArray(typesResource.value) ? typesResource.value : [],
      categories: Array.isArray(categoriesResource.value) ? categoriesResource.value : null,
    })
  }, [loaded, customerKey, rebateCategory.value, rebateAll.value, rebateProduct.value,
    giftAll.value, giftCustomer.value, typesResource.value, categoriesResource.value])
  const current = loaded ? {
    rebateCategory: rebateCategory.value ?? [],
    rebateAll: rebateAll.value ?? [],
    rebateProduct: rebateProduct.value ?? [],
    giftAll: giftAll.value ?? [],
    giftCustomer: giftCustomer.value ?? [],
    types: Array.isArray(typesResource.value) ? typesResource.value : [],
    categories: Array.isArray(categoriesResource.value) ? categoriesResource.value : null,
  } : null
  const data = current ?? (stable?.key === customerKey ? stable : null)
  const types = data?.types ?? []
  const categories = data?.categories ?? null

  // 导入/页头刷新后，等数据真正就绪再以新基线水合；409/断线刷新不触发。
  const initialRefreshKey = useRef(refreshKey)
  useEffect(() => {
    if (refreshKey !== initialRefreshKey.current) pendingHydrate.current = true
  }, [refreshKey])
  useEffect(() => {
    if (!pendingHydrate.current || !loaded) return
    pendingHydrate.current = false
    setHydrateNonce(value => value + 1)
    setDirty(false)
    onDirtyChange?.(false)
  }, [loaded, refreshKey])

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
  const categoryState = profile.error ? 'error' : profile.value === null ? 'loading' : 'ready'

  const refreshAll = useCallback(() => {
    rebateCategory.refresh(); rebateAll.refresh(); rebateProduct.refresh()
    giftAll.refresh(); giftCustomer.refresh(); typesResource.refresh(); categoriesResource.refresh()
    setSyncKey(value => value + 1)
  }, [rebateCategory, rebateAll, rebateProduct, giftAll, giftCustomer, typesResource, categoriesResource])

  const allRules = [...(data?.rebateAll ?? []), ...(data?.rebateProduct ?? [])]
  const customerGifts = data?.giftCustomer ?? []
  const entries = customerPolicyEntries({ customerId: customer?.id, rebateRows: allRules, giftRows: customerGifts })
  const unitNames = useUnitNames(api, entries.map(entry => entry.product_id).filter(Boolean))
  const filters = useRuleFilters(entries, entry => [
    entry.product_name, entry.product_id, entry.customer_name, entry.type_name, typeNameFor(entry, types),
  ])

  function confirmDiscard() {
    return !dirty || window.confirm('当前联合配置有未保存的修改，继续会丢弃这些输入，确定继续？')
  }

  function pickCustomer(choice) {
    if (editorBusy || !confirmDiscard()) return
    setCustomer(choice)
    if (!product) setMode('overview')
    setDirty(false)
    setNotice('')
  }

  function pickProduct(choice) {
    if (editorBusy || !confirmDiscard()) return
    setProduct(choice)
    setMode(choice ? 'product' : 'overview')
    setDirty(false)
    setNotice('')
  }

  function backToOverview() {
    if (editorBusy || !confirmDiscard()) return
    setMode('overview')
    setDirty(false)
  }

  function saved(message) {
    setNotice(message)
    setDirty(false)
    setSignal(value => value + 1)
    setSyncKey(value => value + 1)
  }

  const listsRefreshing = listResources.some(resource => resource.value === null && !resource.error)
  const customerAllReady = Boolean(data && Array.isArray(data.rebateAll))
  const rebateAllError = rebateAll.error
  const customerAll = (data?.rebateAll ?? []).find(rule => rule.scope === 'customer_all'
    && String(rule.customer_id) === String(customer?.id)) ?? null
  const categoryRule = customerCategory === undefined || customerCategory === null ? null
    : (data?.rebateCategory ?? []).find(rule => String(rule.category) === String(customerCategory)) ?? null
  const giftAllValue = data?.giftAll
  const giftAllState = giftAll.error ? 'error' : !data ? 'loading' : 'ready'
  const allGift = giftAll.error ? 'error'
    : giftAllValue && product?.id
      ? giftAllValue.find(rule => String(rule.product_id) === String(product.id)) ?? null
      : giftAllValue ? (product?.id ? null : undefined) : undefined
  const allRebateState = rebateAll.error ? 'error' : !data ? 'loading' : 'ready'
  const productRows = data?.rebateProduct ?? []
  const latestGift = product?.id
    ? customerGifts.find(rule => String(rule.customer_id) === customerKey
      && String(rule.product_id) === String(product.id)) ?? null
    : null
  const productRebates = product?.id ? productRows.filter(rule => String(rule.customer_id) === customerKey
    && String(rule.product_id) === String(product.id)) : []

  const openAllProducts = () => {
    if (editorBusy || !customerAllReady || !confirmDiscard()) return
    setMode('all'); setProduct(null); setDirty(false); setNotice('')
  }
  const openProductConfig = () => {
    if (editorBusy || !confirmDiscard()) return
    setMode('product'); setDirty(false); setNotice('')
  }

  return <div className="column rg-page">
    <section className="card rg-intro">
      <div className="card-title"><h2>按客户配置</h2><p className="muted">{COPY.intro}</p></div>
      <p className="rg-note">{COPY.customerNote}</p>
      <div className="rg-form-grid">
        <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="customers" label="客户" required
            disabled={editorBusy} value={customer?.id ?? ''} onChange={pickCustomer} />
        </div>
        {mode !== 'overview' && <div className="rg-field">
          <CatalogSelect useResource={useResource} kind="products" label="销售商品" required
            disabled={editorBusy} value={product?.id ?? ''} onChange={pickProduct} />
        </div>}
      </div>
      <div className="rg-form-action">
        <button type="button" className="button secondary" disabled={!customer || !customerAllReady || editorBusy}
          onClick={openAllProducts}>设置全部商品返利</button>
        <button type="button" className="button primary" disabled={!customer || editorBusy}
          onClick={openProductConfig}>选择商品配置</button>
      </div>
      {customer && rebateAllError && <p className="inline-alert error" role="alert">
        客户全部商品返利读取失败：{rebateAllError}
        <button type="button" className="text-button" onClick={refreshAll}>重试</button>
      </p>}
      {customer && !customerAllReady && !rebateAllError && <p className="rg-loading" role="status">
        正在读取客户全部商品返利，成功后才能新建或覆盖…
      </p>}
    </section>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    {!customer && <section className="card"><EmptyState title="请先选择客户"
      hint="选客户后默认显示该客户全部返利与搭赠聚合总览，再进入具体范围编辑。" /></section>}
    {customer && mode === 'overview' && <>
      {!data && !listError && <section className="card"><p className="rg-loading" role="status">正在读取该客户的规则…</p></section>}
      {!data && listError && <LoadError message={listError} onRetry={refreshAll} />}
      {data && listError && <p className="inline-alert error" role="alert">
        刷新失败，仍显示上次成功读取的数据：{listError}
        <button type="button" className="text-button" onClick={refreshAll}>重试</button>
      </p>}
      {data && <ListFilters id="customer-policy" searchLabel="搜索客户规则"
        searchPlaceholder="商品、种类或客户" searchTip="匹配商品与返利种类；日期按有效期重叠筛选。"
        query={filters.query} onQuery={filters.setQuery}
        range={filters.range} onRange={filters.setRange}
        status={filters.status} onStatus={filters.setStatus}
        total={entries.length} filtered={filters.filtered.length} filtering={filters.filtering}
        chips={filters.chips} onClear={filters.clear} actions={null} />}
      {data && !filters.filtered.length && <section className="card"><EmptyState
        title={entries.length ? '没有符合筛选条件的规则' : '该客户暂无返利或搭赠设置'}
        hint={entries.length ? '调整搜索、有效期或状态筛选后再试。' : '可以设置全部商品返利，或选择一个商品做联合配置。'} /></section>}
      {data && filters.filtered.length > 0 && <section className="card">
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
              <td><button type="button" className="text-button" disabled={editorBusy} onClick={() => {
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
      serverReady={customerAllReady && !listsRefreshing} api={api} onBack={backToOverview} onDirtyChange={setDirty}
      onBusyChange={setEditorBusy} onConflictRefresh={refreshAll}
      onSaved={message => saved(typeof message === 'string' ? message : '全部商品返利已保存。')} />}
    {customer && mode === 'product' && !product && <section className="card">
      <EmptyState title="请选择要配置的商品" hint="客户已在顶部选定；选商品后同屏编辑返利、搭赠与运费。" />
    </section>}
    {customer && mode === 'product' && product && !data && !listError && <section className="card">
      <p className="rg-loading" role="status">正在读取该客户与商品的规则…</p>
    </section>}
    {customer && mode === 'product' && product && !data && listError && <LoadError
      message={'读取该客户与商品的规则失败：' + listError} onRetry={refreshAll} />}
    {customer && mode === 'product' && product && data && <>
      {listError && <p className="inline-alert error" role="alert">
        刷新失败，表单保留上次成功读取的基线：{listError}
        <button type="button" className="text-button" onClick={refreshAll}>重试</button>
      </p>}
      <ProductPolicyEditor
        key={customerKey + '/' + product.id}
        customer={customer} product={product}
        rebateRows={data.rebateProduct} giftRows={data.giftCustomer}
        allGift={allGift} categoryRule={categoryRule} categoryState={categoryState}
        categoryLabelText={categoryLabelText} allRebate={customerAll}
        allRebateState={allRebateState} types={types} api={api} useResource={useResource}
        onBack={backToOverview} onDirtyChange={setDirty} onBusyChange={setEditorBusy}
        onOpenFreightTab={seed => { if (!editorBusy) onOpenFreightTab?.(seed) }}
        onConflictRefresh={refreshAll} refreshKey={refreshKey} hydrateNonce={hydrateNonce}
        onSaved={() => saved('客户与商品联合配置已保存。')} />
    </>}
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
  onPolicyBusyChange = null,
}) {
  const [localTab, setLocalTab] = useState(initialTab)
  const [policyDirty, setPolicyDirty] = useState(false)
  const [policyBusy, setPolicyBusy] = useState(false)
  const [freightSeed, setFreightSeed] = useState(null)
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

  function confirmDiscardForNavigation(what) {
    if (!policyDirty) return true
    return window.confirm('当前联合配置有未保存的修改，' + what + '会丢弃这些输入，确定继续？')
  }

  function go(tabKey) {
    if (policyBusy) return
    if (tabKey !== tab && !confirmDiscardForNavigation('切换页签')) return
    setTab(tabKey)
    setImportKind('')
    setPolicyDirty(false)
    onPolicyDirtyChange?.(false)
  }

  function chooseImport(kind) {
    if (policyBusy) return
    if (kind && !confirmDiscardForNavigation('批量导入')) return
    setImportKind(kind)
    if (kind === 'freight') setFreightImportOpen(true)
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
        <button type="button" className="button secondary" disabled={policyBusy}
          onClick={() => setTypesOpen(true)}>返利种类管理</button>
        <div className="policy-import-menu">
          <label htmlFor="policy-import-kind" className="muted">批量导入</label>
          <select id="policy-import-kind" value={importKind} disabled={policyBusy}
            onChange={event => chooseImport(event.target.value)}>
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
      <p className="rg-note">运费导入先预览，确认后写入合法行并逐行报告坏行；不会因个别坏行撤销整批。</p>
      <button type="button" className="button secondary" disabled={policyBusy}
        onClick={() => { if (confirmDiscardForNavigation('打开运费导入')) setFreightImportOpen(true) }}>
        打开运费批量导入
      </button>
      <FreightImportDialog open={freightImportOpen} onClose={() => setFreightImportOpen(false)}
        api={api} sessionFetch={sessionFetch} onImported={() => imported('运费规则已批量导入')} />
    </section>}
    <div role="tabpanel" id={'policies-panel-' + tab} aria-labelledby={'policies-tab-' + tab}>
      {tab === 'customer' && <CustomerPolicyPanel useResource={useResource}
        api={api} sessionFetch={sessionFetch} identity={identity} refreshKey={refreshKey}
        initialTarget={{ ...jumpTarget }}
        onOpenFreightTab={seed => {
          if (!confirmDiscardForNavigation('打开「客户商品运费」')) return
          setFreightSeed(seed ?? null)
          setTab('freight')
          setImportKind('')
          setPolicyDirty(false)
          onPolicyDirtyChange?.(false)
        }}
        onDirtyChange={next => { setPolicyDirty(next); onPolicyDirtyChange?.(next) }}
        onBusyChange={next => { setPolicyBusy(next); onPolicyBusyChange?.(next) }} />}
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
      {tab === 'freight' && <FreightManagement api={api} sessionFetch={sessionFetch} embedded
        initialFilters={freightSeed}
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
