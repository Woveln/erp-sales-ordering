import { useCallback, useEffect, useRef, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { FreightManagement } from './freight-management.jsx'
import { FreightImportDialog } from './freight-import.jsx'
import { PolicyImport } from './policy-import.jsx'
import { blankTier, dateInput, enabledOf, giftSplitEnabledSubmitError, CategoryRebatePanel, EmptyState,
  GiftAllPanel, ListFilters, LoadError, Modal, RebateTypesPanel, StatusBadge, Tabs, TierFields,
  toggleSplit, typeNameFor, useGiftSplitTypes, useRuleFilters, validateGiftForm, validityText, sortedTiers,
} from './rebate-gift-rules.jsx'
import { Field } from './ui.jsx'
import { giftTierBrief, rebateRateText, unitDisplay } from './rule-units.js'
import { UnitSelect, useProductUnits, useUnitNames } from './rule-units.jsx'
import { createPolicyActionGuard, diffPolicy, reconcilePolicy, policySnapshot, policyDraft, rebateForm, coordinate,
  persistedRebateRule, normalizeRebateDrafts, refreshImportedPolicies } from './policy-editor-state.js'
import { usePolicyEditor } from './use-policy-editor.js'
import { protectPolicyRequests } from './session-refresh.js'
import { rebateLabel, ruleStateText, customerPolicyEntries, validatePolicyGift } from './policy-form-helpers.jsx'
export { rebateCoordinate, rebateStamp, rebateDraftFromRule, blankRebateDraft, nextRebateRowKey,
  rebateDraftValue, giftFormFromRule, giftPayloadFromForm, giftSignature, parseMoneyCents,
  validateRebateDraft, duplicateRebateCoordinates, buildPolicyPayload, applyRebateResponse,
  policyPathError, rebateLabel, conflictDiffText, policyConflictItems, ruleStateText, customerPolicyEntries,
} from './policy-form-helpers.jsx'

export const POLICY_TABS = [{ key: 'customer', label: '按客户配置' }, { key: 'general', label: '通用规则' }, { key: 'freight', label: '客户商品运费' }]
export const NORMAL_REBATE_TYPE = { id: 1, name: '正常返利' }
const COPY = {
  intro: '先选客户查看该客户全部返利与搭赠，再按「全部商品」或「指定商品」维护精确设置。',
  customerNote: '按客户设置优先于客户类别；同一客户与商品下，正常返利与其他种类分别计算后相加。',
  sourceNote: '规则来源按北京时间的当天与闭区间计算，只说明适用条件；最终以试算结果为准。',
  freightNote: '运费按客户 × 商品唯一价维护，没有单位维度；空值或未改动不写，明确输入 0 会写入有效零价。删除已有运费和采纳手动记录请到「客户商品运费」。',
}

/** The only conflict UI consumes the same reconciliation as adoption and the next diff. */
function PolicyEditorStatus({ editor }) {
  const { state } = editor
  const merged = state.latest ? reconcilePolicy(state.baseline, state.draft, state.latest) : null
  return <>
    {['loading', 'rechecking'].includes(state.phase) && <p className="rg-loading" role="status">正在重读当前坐标完整基线，暂不能编辑或保存…</p>}
    {Object.entries(state.errors).map(([key, message]) => <p className="inline-alert error" key={key} role="alert">{message}</p>)}
    {state.phase === 'loadError' && <button type="button" className="button secondary" onClick={editor.reload}>重试完整读取</button>}
    {merged && <div className="inline-alert error" role="alert">
      <p>已成功重新读取服务端最新值；本地输入保留，请逐项核对 B（原基线）/ D（本地）/ S（最新）。</p>
      <ul className="rg-diff-list">{merged.items.map(item => <li key={item.key}>
        <strong>{item.key === 'gift' ? '客户商品搭赠' : item.key === 'freight' ? '每单位运费' : '返利 ' + item.key}</strong>：
        {{ saved: '已落库', pending: '待保存', conflict: '冲突', gone: '服务端已删除', new: '待新增', deleteChanged: '删除最新版本' }[item.kind]}
        {' · '}{item.detail}<details><summary>查看 B / D / S 差异</summary>
          <pre>{JSON.stringify({ B: item.B, D: item.D, S: item.S, 冲突字段: item.fields }, null, 2)}</pre></details>
      </li>)}</ul>
      <div className="rg-form-action"><button type="button" className="button secondary" onClick={editor.reload}>重新读取核对</button>
        <button type="button" className="button primary" disabled={state.phase !== 'conflict' || state.readStatus.status !== 'success'}
          onClick={editor.adopt}>采用最新基线并保留输入</button></div>
    </div>}
    {state.notice && <p className="inline-alert success" role="status">{state.notice}</p>}
  </>
}

export function AllProductsRebateEditor({ customer, api, onSaved, onBack, onDirtyChange, onBusyChange,
  guard = null, refreshKey = 0, initialSnapshot = null }) {
  const editor = usePolicyEditor({ customerId: customer.id, api, guard, refreshKey, initial: initialSnapshot,
    onSaved, onDirtyChange, onBusyChange })
  const { state } = editor
  const draft = state.draft?.rebates[0] ?? rebateForm(null)
  const baseline = state.baseline?.rebates[0]
  const deleting = Boolean(baseline && !state.draft?.rebates.length)
  const locked = !editor.ready || Boolean(guard && guard.getSnapshot().phase !== 'idle')
  const change = patch => editor.edit(D => ({ ...D, rebates: [{ ...draft, ...patch }] }))
  return <div className="column">
    <section className="card rg-intro"><div className="card-title">
      <button type="button" className="text-button" disabled={locked} onClick={onBack}>返回客户总览</button>
      <h2>全部商品返利</h2><p className="muted">客户“{customer.label ?? customer.id}”的全部商品使用同一正常返利比例。</p>
    </div><div className="card-body"><p className="rg-note">{COPY.customerNote}</p></div></section>
    <section className="card rg-form-card"><form className="card-body" onSubmit={event => { event.preventDefault(); void editor.save() }} noValidate>
      <PolicyEditorStatus editor={editor} />
      <div className="rg-form-grid">
        <Field label="返利比例（%）" htmlFor="all-rebate-value" hint="0 到 100，可保留两位小数；同类正常返利会覆盖客户类别设置。">
          <input id="all-rebate-value" type="number" min="0" max="100" step="0.01" value={draft.value}
            disabled={locked || deleting} onChange={event => change({ value: event.target.value })} /></Field>
        <Field label="生效日" htmlFor="all-rebate-start" hint="留空表示立即生效。">
          <input id="all-rebate-start" type="date" value={draft.starts_on} disabled={locked || deleting}
            onChange={event => change({ starts_on: event.target.value })} /></Field>
        <Field label="截止日（含）" htmlFor="all-rebate-end" hint="截止当天仍然有效；留空表示长期有效。">
          <input id="all-rebate-end" type="date" value={draft.ends_on} disabled={locked || deleting}
            onChange={event => change({ ends_on: event.target.value })} /></Field>
      </div>
      <label className="check-field"><input type="checkbox" checked={draft.enabled} disabled={locked || deleting}
        onChange={event => change({ enabled: event.target.checked })} /> 启用规则</label>
      {baseline && <label className="check-field"><input type="checkbox" checked={deleting} disabled={locked}
        onChange={event => editor.edit(D => ({ ...D, rebates: event.target.checked ? [] : [rebateForm(baseline)] }))} /> 删除这条全部商品返利</label>}
      <p className="rg-note">全部商品返利只使用正常返利，不区分单位。</p>
      <div className="rg-form-action"><button type="button" className="button secondary" disabled={locked} onClick={onBack}>返回</button>
        <button type="submit" className="button primary" disabled={locked}>{state.phase === 'saving' ? '正在保存…' : '保存设置'}</button></div>
    </form></section>
  </div>
}

export function RebateLinesEditor({ drafts, deleted, onChange, onDelete, onRestore, units, types, errors = {}, busy }) {
  const choices = types.length ? types : [NORMAL_REBATE_TYPE]
  return <section className="card card-body rg-form-card"><div className="rg-tier-head"><h2>指定商品返利</h2>
    <span className="rg-note">同一 (返利种类, 单位) 只保留一条；已存坐标锁定</span></div>
    {!drafts.length && <p className="rg-note">还没有指定商品返利。添加后按覆盖顺序计算。</p>}
    {drafts.map((draft, index) => <div className="rg-tier" key={draft.uid}>
      <div className="rg-tier-head"><h3>{rebateLabel({ ...draft, type_name: typeNameFor(draft, choices) })}</h3>
        <button type="button" className="text-button danger-text" disabled={busy} onClick={() => onDelete(draft)}>{draft.rule ? '删除这条返利' : '移除这行'}</button></div>
      <div className="rg-tier-fields">
        <Field label="返利种类" htmlFor={'rebate-type-' + index}><select id={'rebate-type-' + index} value={draft.type_id} disabled={!!draft.rule || busy}
          onChange={event => onChange(index, { type_id: event.target.value })}>{choices.map(type => <option key={type.id} value={String(type.id)}>{type.name}</option>)}</select></Field>
        <UnitSelect label="单位" value={draft.unit_id} units={units} disabled={!!draft.rule || busy} placeholder="全部单位"
          hint="同种类可并存指定单位；留空表示全部单位。" onChange={unit_id => onChange(index, { unit_id })} />
        <Field label="返利方式" htmlFor={'rebate-method-' + index}><select id={'rebate-method-' + index} value={draft.method} disabled={busy}
          onChange={event => onChange(index, { method: event.target.value })}><option value="rate">按成交额比例</option><option value="unit">按销售单位定额</option></select></Field>
        <Field label={draft.method === 'unit' ? '每销售单位返利（元）' : '返利比例（%）'} htmlFor={'rebate-value-' + index}>
          <input id={'rebate-value-' + index} type="number" min="0" step="0.01" value={draft.value} disabled={busy}
            onChange={event => onChange(index, { value: event.target.value })} /></Field>
        <Field label="生效日" htmlFor={'rebate-start-' + index}><input id={'rebate-start-' + index} type="date" value={draft.starts_on} disabled={busy}
          onChange={event => onChange(index, { starts_on: event.target.value })} /></Field>
        <Field label="截止日（含）" htmlFor={'rebate-end-' + index}><input id={'rebate-end-' + index} type="date" value={draft.ends_on} disabled={busy}
          onChange={event => onChange(index, { ends_on: event.target.value })} /></Field>
      </div><label className="check-field"><input type="checkbox" checked={draft.enabled} disabled={busy}
        onChange={event => onChange(index, { enabled: event.target.checked })} /> 启用这条返利</label>
      {errors['draft:' + draft.uid] && <span className="field-error" role="alert">{errors['draft:' + draft.uid]}</span>}
    </div>)}
    {deleted.map(rule => <p key={rule.id} className="rg-note">将删除：{rebateLabel(rule)}
      <button type="button" className="text-button" disabled={busy} onClick={() => onRestore(rule)}>撤销删除 {rebateLabel(rule)}</button>
      {errors['deleted:' + rule.id] && <span className="field-error">{errors['deleted:' + rule.id]}</span>}</p>)}
    <button type="button" className="button secondary" disabled={busy} onClick={() => onChange(-1, { add: true })}>添加返利</button>
    <p className="rg-note">显式 0 是有效返利，会覆盖下层同种类返利；停用或超出有效期后回退下层。</p>
  </section>
}

export function GiftPolicySection({ form, baseline, splitTypes, api, useResource, onFormChange, onDelete, deleted, busy, error }) {
  const update = patch => onFormChange({ ...form, ...patch })
  const errors = validateGiftForm({ scope: 'customer', customer: { id: '1' }, product: { id: String(form.productId ?? 1) }, ...form })
  const splitBlock = giftSplitEnabledSubmitError(form, splitTypes)
  return <section className="card rg-form-card"><div className="card-title"><h2>客户商品搭赠</h2>
    <p className="muted">一个客户商品只有一条规则；未配置时可选「不自动搭赠」明确阻断通用档位。</p></div>
    <div className="card-body">
    {(error || splitBlock) && <p className="inline-alert error" role="alert">{error || splitBlock}</p>}
    <div className="rg-fieldset"><p className="field-label">自动搭赠安排</p><div className="rg-choices" role="radiogroup" aria-label="自动搭赠安排">
      {[false, true].map(no_auto_gift => <label key={String(no_auto_gift)} className={'rg-choice' + (form.no_auto_gift === no_auto_gift ? ' is-active' : '')}>
        <input type="radio" checked={form.no_auto_gift === no_auto_gift} disabled={busy || deleted} onChange={() => update({ no_auto_gift })} />
        <span><strong>{no_auto_gift ? '不自动搭赠' : '按本页档位赠送'}</strong><small>{no_auto_gift ? '明确关闭该客户商品自动搭赠。' : '与通用商品搭赠分别命中、可叠加。'}</small></span></label>)}
    </div><p className="rg-note">「不自动搭赠」会关闭该客户此商品的自动搭赠；「停用规则」保留原档位并退出计算。</p></div>
    <div className="rg-form-grid rg-date-grid">{[['starts_on', '生效日'], ['ends_on', '截止日（含）']].map(([key, label]) => <Field key={key} label={label} htmlFor={'policy-gift-' + key}>
      <input id={'policy-gift-' + key} type="date" value={form[key]} disabled={busy || deleted} onChange={event => update({ [key]: event.target.value })} /></Field>)}</div>
    <label className="check-field"><input type="checkbox" checked={form.enabled} disabled={busy || deleted} onChange={event => update({ enabled: event.target.checked })} /> 启用规则</label>
    {form.no_auto_gift ? <p className="rg-guidance">保存后该客户购买此商品时不会自动搭赠；停用或删除后恢复通用商品搭赠。</p>
      : <TierFields useResource={useResource} api={api} productId={form.productId} tiers={form.tiers} errors={errors} busy={busy || deleted}
        splitTypesOverride={splitTypes} onChange={tiers => update({ tiers })}
        onToggleSplit={index => event => update({ tiers: form.tiers.map((tier, i) => i === index
          ? { ...tier, split: toggleSplit(tier, event.target.checked, splitTypes.options[0]?.value ?? '') } : tier) })} />}
    {baseline && <label className="check-field"><input type="checkbox" checked={deleted} disabled={busy} onChange={event => onDelete(event.target.checked)} /> 删除这条客户商品搭赠</label>}
    {baseline && <p className="rg-note">系统字段：规则编号 {baseline.id} · 版本 {baseline.version} · 修改人 {baseline.updated_by ?? '—'}</p>}
    </div>
  </section>
}

/** Controlled view: no request, hydration effect or second freight authority. */
export function FreightPolicySection({ value, baseline, readStatus = 'unknown', error = '', onRetry, onChange, onOpenFreightTab, busy }) {
  const [open, setOpen] = useState(false)
  const known = readStatus === 'success'
  const summary = error ? '读取失败（展开查看原因）' : !known ? '读取中…' : baseline == null ? '未设规则' : '¥' + (baseline / 100).toFixed(2) + '/单位'
  return <section className="card policy-freight"><details className="card-details" open={open} onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>每单位运费 <span className="muted">{summary}</span>
      {known && value?.changed && <span className="badge source-inactive">有未保存的运费改动，保存时一并提交</span>}</summary>
    <div className="card-body">
    <p className="rg-note">{COPY.freightNote}</p>
    {error && <p className="inline-alert error" role="alert">{error}<button type="button" className="text-button" onClick={onRetry}>重试</button></p>}
    <Field label="每单位运费（元）" htmlFor="policy-freight" hint="留空或未改动不写；输入 0 会写入有效零价。">
      <input id="policy-freight" type="number" min="0" max="10000" step="0.01" value={value?.value ?? ''} disabled={busy || !known}
        onChange={event => onChange({ value: event.target.value })} /></Field>
    <button type="button" className="text-button" disabled={busy} onClick={onOpenFreightTab}>到「客户商品运费」删除规则或采纳手动录入</button>
    </div>
  </details></section>
}

export function PolicySourceSummary({ categoryState, allRebate, allRebateState = null, allGift,
  categoryRule, categoryLabelText, productRebates = [], giftBaseline = null }) {
  const source = (title, rule, status, text) => <div><dt>{title}</dt><dd><span className={'badge source-' + (status === 'error' ? 'error' : rule ? ruleStateText(rule) === '生效中' ? 'active' : 'inactive' : 'none')}>
    {status === 'error' ? '读取失败' : status === 'loading' ? '读取中' : ruleStateText(rule)}</span> {status === 'error' ? title + '读取失败' : status === 'loading' ? title + '读取中…' : text}</dd></div>
  const blocked = giftBaseline?.no_auto_gift && ruleStateText(giftBaseline) === '生效中'
  return <><dl className="rg-source" aria-label="规则来源摘要">
    {source('客户类别返利', categoryRule, categoryState, categoryRule ? categoryLabelText + ' · ' + rebateRateText(categoryRule) : '无客户类别返利')}
    {source('客户全部商品返利', allRebate, allRebateState, allRebate ? rebateRateText(allRebate) + ' · ' + validityText(allRebate) : '无客户全部商品返利')}
    {productRebates.length > 0 && source('本商品指定返利', productRebates[0], null, productRebates.map(rule => rebateLabel(rule) + '：' + rebateRateText(rule) + ' · ' + ruleStateText(rule)).join('；'))}
    {source('客户商品搭赠', giftBaseline, null, giftBaseline ? giftBaseline.no_auto_gift ? '不自动搭赠（生效时阻断通用档位）' : giftTierBrief(giftBaseline) : '该客户与商品未配置搭赠，通用搭赠照常生效')}
    {source('商品通用搭赠', typeof allGift === 'object' ? allGift : null, allGift === 'error' ? 'error' : allGift === undefined ? 'loading' : null,
      allGift && allGift !== 'error' ? giftTierBrief(allGift) + ' · ' + validityText(allGift) + ' · ' + ruleStateText(allGift) : '该商品没有通用搭赠规则')}
  </dl><p className="rg-note">{blocked ? '当前客户商品「不自动搭赠」生效，将阻断下方通用档位；停用或删除后恢复通用搭赠。'
    : '通用搭赠与客户档位分别命中、可叠加；仅有效的客户「不自动搭赠」会阻断通用档位。'}</p>
    <p className="rg-note">正常返利按「商品指定单位 → 商品全部单位 → 客户全部商品 → 客户类别」逐层覆盖；生效中的显式 0 会阻断下层同种类返利；停用、未生效或过期后继续向下回退，其他返利种类独立累加。最终以试算结果为准。</p></>
}

export function ProductPolicyEditor({ customer, product, allGift, categoryRule, categoryState, categoryLabelText,
  allRebate, allRebateState = null, types = [], api, useResource, onSaved, onBack, onDirtyChange, onBusyChange,
  onOpenFreightTab, guard = null, refreshKey = 0, initialSnapshot = null }) {
  const splitTypes = useGiftSplitTypes(api)
  const unitsState = useProductUnits(api, product.id)
  const sequence = useRef(0)
  const editor = usePolicyEditor({ customerId: customer.id, productId: product.id, api, guard, refreshKey, initial: initialSnapshot,
    onSaved, onDirtyChange, onBusyChange, validate: (diff, state) => validatePolicyGift(diff, state.draft, product.id, splitTypes) })
  const { state, diff } = editor
  const B = state.baseline ?? policySnapshot(), D = state.draft ?? policyDraft(B)
  const locked = !editor.ready || Boolean(guard && guard.getSnapshot().phase !== 'idle')
  const drafts = D.rebates.map(row => ({ ...row, rule: persistedRebateRule(row, B.rebates) }))
  const { byCoordinate } = normalizeRebateDrafts(B.rebates, D.rebates)
  const deleted = B.rebates.filter(rule => !byCoordinate.has(coordinate(rule)))
  const change = (index, patch) => editor.edit(next => {
    if (index < 0) {
      const used = new Set(next.rebates.map(coordinate))
      const type = (types.length ? types : [NORMAL_REBATE_TYPE]).find(type => !used.has(coordinate({ type_id: type.id }))) ?? NORMAL_REBATE_TYPE
      next.rebates.push({ ...rebateForm(null, 'new-row-' + ++sequence.current), type_id: String(type.id) })
    } else next.rebates[index] = { ...next.rebates[index], ...patch }
    return next
  })
  return <div className="column">
    <section className="card rg-intro"><div className="card-title"><button type="button" className="text-button" disabled={locked} onClick={onBack}>返回客户总览</button>
      <h2>客户 + 指定商品联合配置</h2><p className="muted">客户与商品只在顶部选择一次；返利、搭赠与运费在同一次保存中提交。</p></div>
      <div className="card-body"><p className="rg-note">{COPY.sourceNote}</p><PolicySourceSummary categoryState={categoryState} categoryRule={categoryRule} categoryLabelText={categoryLabelText}
        allRebate={allRebate} allRebateState={allRebateState} allGift={allGift} productRebates={B.rebates} giftBaseline={B.gift} /></div></section>
    <RebateLinesEditor drafts={drafts} deleted={deleted} onChange={change} busy={locked} types={types} units={unitsState.units} errors={state.errors}
      onDelete={row => editor.edit(next => ({ ...next, rebates: next.rebates.filter(item => item.uid !== row.uid) }))}
      onRestore={rule => editor.edit(next => ({ ...next, rebates: [...next.rebates, rebateForm(rule)] }))} />
    {D.gift.state !== 'absent' ? <GiftPolicySection form={{ ...D.gift.form, productId: product.id }} baseline={B.gift} splitTypes={splitTypes}
      api={api} useResource={useResource} busy={locked} deleted={D.gift.state === 'deleted'} error={state.errors.gift}
      onDelete={value => editor.edit(next => ({ ...next, gift: { ...next.gift, state: value ? 'deleted' : 'present' } }))}
      onFormChange={form => editor.edit(next => ({ ...next, gift: { state: 'present', form } }))} />
      : <section className="card rg-form-card"><div className="card-title"><h2>客户商品搭赠</h2><p className="muted">该客户与商品尚未配置搭赠；通用商品搭赠照常生效。需要专属档位或明确阻断时再添加。</p></div>
        <div className="card-body"><div className="actions"><button type="button" className="button secondary" disabled={locked} onClick={() => editor.edit(next => ({ ...next, gift: { ...next.gift, state: 'present' } }))}>添加搭赠规则</button></div></div></section>}
    <FreightPolicySection baseline={B.freight} readStatus={state.readStatus.status} error={state.errors.read}
      value={{ ...D.freight, changed: Boolean(diff.body.freight) }} busy={locked} onRetry={editor.reload}
      onChange={freight => editor.edit(next => ({ ...next, freight }))}
      onOpenFreightTab={() => onOpenFreightTab?.({ customer_id: customer.id, product_id: product.id })} />
    <section className="card card-body"><PolicyEditorStatus editor={editor} /><div className="rg-form-action">
      <button type="button" className="button secondary" disabled={locked} onClick={onBack}>返回</button>
      <button type="button" className="button primary" disabled={locked} onClick={editor.save}>{state.phase === 'saving' ? '正在保存…' : '保存设置'}</button>
    </div></section>
  </div>
}

function entryRange(entry) {
  return entry.entryKind === 'all' ? <span className="badge">全部商品</span> : <><span className="rg-name">{entry.product_name ?? '商品 ' + entry.product_id}</span><small>商品 {entry.product_id}</small></>
}
function entryContent(entry, unitNames, types) {
  return entry.entryKind === 'gift' ? entry.no_auto_gift ? <span className="badge cancelled">不自动搭赠</span>
    : <span className="rg-tier-brief"><span className="rg-tier-text">{giftTierBrief(entry, unitNames)}</span>{sortedTiers(entry).some(tier => tier.split?.length) && <span className="badge">含拆分</span>}</span>
    : <>{typeNameFor(entry, types)} · {rebateRateText(entry, unitDisplay(unitNames[entry.product_id], entry.unit_id))}</>
}

export function CustomerPolicyPanel({ useResource, api, initialTarget = null, refreshKey = 0, editorRefreshKey = refreshKey, onDirtyChange,
  onBusyChange, onOpenFreightTab, guard, pageBusy = false, registerReload }) {
  const [customer, setCustomer] = useState(initialTarget?.customer ?? null)
  const [product, setProduct] = useState(initialTarget?.product ?? null)
  const [mode, setMode] = useState(initialTarget?.product ? 'product' : 'overview')
  const [revision, setRevision] = useState(0)
  const key = refreshKey + revision
  // These lists are only overview/source information, never an editor baseline or freshness credential.
  const rebateCategory = useResource('/admin/rebate-rules?scope=category', key)
  const rebateAll = useResource('/admin/rebate-rules?scope=customer_all', key)
  const rebateProduct = useResource('/admin/rebate-rules?scope=customer_product', key)
  const giftAll = useResource('/admin/gift-rules?scope=all', key)
  const giftCustomer = useResource('/admin/gift-rules?scope=customer', key)
  const typesResource = useResource('/admin/rebate-types', key)
  const categories = useResource('/catalog?kind=categories', key)
  const profile = useResource(customer?.id ? '/customers?customer_id=' + customer.id : null, key)
  const resources = [rebateAll, rebateProduct, giftCustomer]
  const entries = customerPolicyEntries({ customerId: customer?.id, rebateRows: [...(rebateAll.value ?? []), ...(rebateProduct.value ?? [])], giftRows: giftCustomer.value ?? [] })
  const types = typesResource.value ?? []
  const unitNames = useUnitNames(api, entries.map(row => row.product_id).filter(Boolean))
  const filters = useRuleFilters(entries, row => [row.product_name, row.customer_name, row.type_name, row.product_id])
  const latest = useRef(null)
  latest.current = { guard }
  useEffect(() => { registerReload?.(() => setRevision(value => value + 1)); return () => registerReload?.(null) }, [registerReload])
  useEffect(() => {
    if (!initialTarget?.nonce) return
    setCustomer(initialTarget.customer ?? null); setProduct(initialTarget.product ?? null)
    setMode(initialTarget.product ? 'product' : 'overview')
  }, [initialTarget?.nonce])
  async function navigate(what, action) {
    if (guard ? !await guard.guardPolicyAction(what) : false) return
    action()
  }
  const categoryId = profile.value?.[0]?.category
  const categoryRule = rebateCategory.value?.find(rule => String(rule.category) === String(categoryId))
  const categoryLabel = categories.value?.find(row => String(row.id) === String(categoryId))?.label ?? String(categoryId ?? '—')
  return <div className="column rg-page"><section className="card rg-intro"><div className="card-title"><h2>按客户配置</h2><p className="muted">{COPY.intro}</p></div>
    <div className="card-body"><p className="rg-note">{COPY.customerNote}</p><div className="rg-form-grid">
      <CatalogSelect useResource={useResource} kind="customers" label="客户" required disabled={pageBusy} value={customer?.id ?? ''}
        onChange={choice => navigate('切换客户', () => { setCustomer(choice); setMode(product ? 'product' : 'overview') })} />
      {mode !== 'overview' && <CatalogSelect useResource={useResource} kind="products" label="销售商品" required disabled={pageBusy} value={product?.id ?? ''}
        onChange={choice => navigate('切换商品', () => { setProduct(choice); setMode(choice ? 'product' : 'overview') })} />}</div>
    <div className="rg-form-action"><button type="button" className="button secondary" disabled={!customer || pageBusy}
      onClick={() => navigate('设置全部商品', () => { setProduct(null); setMode('all') })}>设置全部商品返利</button>
      <button type="button" className="button primary" disabled={!customer || pageBusy} onClick={() => navigate('选择商品配置', () => setMode('product'))}>选择商品配置</button>
      <button type="button" className="button secondary" disabled={pageBusy} onClick={async () => {
        if (!guard || await guard.guardPolicyAction('重新加载', { reload: true })) setRevision(value => value + 1)
      }}>重新加载</button></div></div>
  </section>
    {!customer && <section className="card"><EmptyState title="请先选择客户" hint="选客户后默认显示该客户全部返利与搭赠聚合总览，再进入具体范围编辑。" /></section>}
    {customer && mode === 'overview' && <>
      {resources.some(resource => resource.error) && <LoadError message={resources.find(resource => resource.error).error} onRetry={() => setRevision(value => value + 1)} />}
      {resources.some(resource => resource.value === null) && <p className="rg-loading" role="status">正在读取该客户的规则…</p>}
      <ListFilters id="customer-policy" searchLabel="搜索客户规则" searchPlaceholder="商品、种类或客户" searchTip="匹配商品与返利种类；日期按有效期重叠筛选。"
        query={filters.query} onQuery={filters.setQuery} range={filters.range} onRange={filters.setRange} status={filters.status} onStatus={filters.setStatus}
        total={entries.length} filtered={filters.filtered.length} filtering={filters.filtering} chips={filters.chips} onClear={filters.clear} />
      <section className="card">{!filters.filtered.length ? <EmptyState title="该客户暂无返利或搭赠设置" hint="可以设置全部商品返利，或选择一个商品做联合配置。" />
        : <div className="table-scroll"><table className="rg-table"><caption className="visually-hidden">该客户全部返利与搭赠</caption>
          <thead><tr><th scope="col">范围</th><th scope="col">内容</th><th scope="col">状态</th><th scope="col">有效期（首尾包含）</th><th scope="col">操作</th></tr></thead>
          <tbody>{filters.filtered.map(entry => <tr key={entry.entryKey}><td>{entryRange(entry)}</td><td>{entryContent(entry, unitNames, types)}</td>
            <td><StatusBadge enabled={enabledOf(entry)} /></td><td>{validityText(entry)}</td><td><button type="button" className="text-button" disabled={pageBusy}
              onClick={() => navigate('编辑规则', () => { setMode(entry.entryKind === 'all' ? 'all' : 'product'); setProduct(entry.entryKind === 'all' ? null : { id: String(entry.product_id), label: entry.product_name }) })}>编辑</button></td></tr>)}</tbody>
        </table></div>}</section>
    </>}
    {customer && mode === 'all' && <AllProductsRebateEditor key={customer.id + '/all'} customer={customer} api={api} guard={guard} refreshKey={editorRefreshKey}
      onDirtyChange={onDirtyChange} onBusyChange={onBusyChange} onBack={() => navigate('返回客户总览', () => setMode('overview'))}
      onSaved={() => { rebateAll.refresh(); rebateProduct.refresh(); giftCustomer.refresh() }} />}
    {customer && mode === 'product' && !product && <section className="card"><EmptyState title="请选择要配置的商品" hint="客户已在顶部选定；选商品后同屏编辑返利、搭赠与运费。" /></section>}
    {customer && mode === 'product' && product && <ProductPolicyEditor key={customer.id + '/product/' + product.id} customer={customer} product={product}
      api={api} useResource={useResource} guard={guard} refreshKey={editorRefreshKey} types={types}
      categoryState={profile.error ? 'error' : profile.value === null ? 'loading' : 'ready'} categoryRule={categoryRule} categoryLabelText={categoryLabel}
      allRebate={rebateAll.value?.find(rule => String(rule.customer_id) === String(customer.id)) ?? null} allRebateState={rebateAll.error ? 'error' : rebateAll.value === null ? 'loading' : 'ready'}
      allGift={giftAll.error ? 'error' : giftAll.value?.find(rule => String(rule.product_id) === String(product.id)) ?? (giftAll.value ? null : undefined)}
      onDirtyChange={onDirtyChange} onBusyChange={onBusyChange} onOpenFreightTab={onOpenFreightTab}
      onBack={() => navigate('返回客户总览', () => setMode('overview'))} onSaved={() => { rebateAll.refresh(); rebateProduct.refresh(); giftCustomer.refresh() }} />}
  </div>
}

export function GeneralPolicyPanel({ useResource, api, sessionFetch, refreshKey = 0, onOpenCustomerPolicy }) {
  const [notice, setNotice] = useState(''), [signal, setSignal] = useState(0)
  const boundUseResource = useCallback((path, key = 0, timeout, options) => useResource(path, key + signal + refreshKey, timeout, options), [useResource, signal, refreshKey])
  const types = boundUseResource('/admin/rebate-types')
  const categories = boundUseResource('/catalog?kind=categories')
  return <div className="column">{notice && <p className="inline-alert success" role="status">{notice}</p>}<div className="policy-general-grid">
    <div className="column"><CategoryRebatePanel useResource={boundUseResource} api={api} sessionFetch={sessionFetch} categoryOptions={categories.value}
      categoryError={categories.error} setNotice={message => { setNotice(message); setSignal(value => value + 1) }} /></div>
    <div className="column"><GiftAllPanel useResource={boundUseResource} api={api} sessionFetch={sessionFetch} setNotice={message => { setNotice(message); setSignal(value => value + 1) }}
      onShowCustomer={() => onOpenCustomerPolicy?.()} onOpenCustomerPolicy={(id, name) => onOpenCustomerPolicy?.({ id: String(id), label: name }, { clearCustomer: true })} /></div>
  </div><p className="rg-note">当前共有 {types.value?.length ?? 0} 种返利种类；种类管理与批量导入在页面右上角。</p></div>
}

export function CustomerPoliciesPage({ useResource, api, importApi = api, sessionFetch, identity, tab: controlledTab = null, onTabChange,
  initialTab = 'customer', initialCustomer = null, initialProduct = null, onPolicyDirtyChange, onPolicyBusyChange,
  registerPolicyGuard, retryRevision = 0 }) {
  ;({ useResource, api, sessionFetch } = protectPolicyRequests({ useResource, api, sessionFetch }))
  const [localTab, setLocalTab] = useState(initialTab)
  const tab = controlledTab ?? localTab
  const setTab = next => { setLocalTab(next); onTabChange?.(next) }
  const [guard] = useState(() => createPolicyActionGuard({ confirmDiscard: what => window.confirm('当前规则有未保存的修改，' + what + '会放弃输入并重新读取，确定继续？') }))
  const [operation, setOperation] = useState(guard.getSnapshot)
  const [refreshKey, setRefreshKey] = useState(0), [editorRefreshKey, setEditorRefreshKey] = useState(0)
  const [typesOpen, setTypesOpen] = useState(false)
  const [importKind, setImportKind] = useState(''), [freightOpen, setFreightOpen] = useState(false)
  const [notice, setNotice] = useState(''), [freightSeed, setFreightSeed] = useState(null)
  const [target, setTarget] = useState({ customer: initialCustomer, product: initialProduct, nonce: 0 })
  const busy = operation.phase !== 'idle'
  const GeneralRegion = typeof HTMLElement !== 'undefined' && !('inert' in HTMLElement.prototype) ? 'fieldset' : 'div'
  useEffect(() => {
    registerPolicyGuard?.(guard)
    const unsubscribe = guard.subscribe(next => { setOperation(next); onPolicyDirtyChange?.(next.dirty); onPolicyBusyChange?.(next.phase !== 'idle') })
    return () => { unsubscribe(); registerPolicyGuard?.(null) }
  }, [guard])
  useEffect(() => {
    const beforeUnload = event => { if (guard.getSnapshot().dirty || guard.getSnapshot().phase !== 'idle') { event.preventDefault(); event.returnValue = '' } }
    window.addEventListener('beforeunload', beforeUnload)
    return () => window.removeEventListener('beforeunload', beforeUnload)
  }, [guard])
  const previousRetry = useRef(retryRevision)
  useEffect(() => {
    if (retryRevision !== previousRetry.current) { previousRetry.current = retryRevision; void guard.guardPolicyAction('重新核对').then(ok => {
      if (ok) { setRefreshKey(value => value + 1); setEditorRefreshKey(value => value + 1) }
    }) }
  }, [retryRevision])
  const typesResource = useResource('/admin/rebate-types', refreshKey)
  const go = async next => { if (next !== tab && !await guard.guardPolicyAction('切换页签')) return; setTab(next); setImportKind('') }
  const beforeImport = () => guard.guardPolicyAction('批量导入')
  const imported = async () => {
    // Keep the importing latch until active editors AND the freight list finish their awaited reads.
    const ok = await refreshImportedPolicies(guard, () => setRefreshKey(value => value + 1))
    if (!ok) { setNotice('导入已完成，但当前坐标或运费清单重读失败；输入已锁定，请重试完整读取后再编辑。'); return }
    setNotice('批量导入完成，已重新读取当前坐标；两种编辑范围均使用新版本。')
  }
  // A single synchronous latch protects saves, import previews/confirmations, reloads and navigation.
  const guardedApi = async (path, data, method = data === undefined ? 'GET' : 'POST', options) => {
    if (method === 'GET') return api(path, data, method, options)
    if (guard.getSnapshot().phase !== 'idle') throw new Error('另一个规则操作正在进行，请稍后重试。')
    const release = guard.acquire('saving')
    try { return await api(path, data, method, options) } finally { release() }
  }
  if (identity?.can_manage_rules === false) return <section className="card card-body"><h2>无权维护优惠与规则</h2><p>只有管理员可以维护返利、搭赠与客户商品运费。</p></section>
  return <div className="column rg-page"><div className="rg-page-head"><Tabs tabs={POLICY_TABS} value={tab} onChange={go} label="优惠与规则" idPrefix="policies" activateOnFocus={false} />
    <div className="rg-page-actions"><button type="button" className="button secondary" disabled={busy} onClick={async () => { if (await guard.guardPolicyAction('打开返利种类管理')) setTypesOpen(true) }}>返利种类管理</button>
      <div className="policy-import-menu"><label htmlFor="policy-import-kind" className="muted">批量导入</label><select id="policy-import-kind" value={importKind} disabled={busy} onChange={event => setImportKind(event.target.value)}>
        <option value="">选择类型</option><option value="rebate">返利</option><option value="gift">搭赠</option><option value="freight">运费</option></select></div></div></div>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    {['rebate', 'gift'].includes(importKind) && <section className="card card-body rg-import-card"><PolicyImport kind={importKind + '-rules'} api={importApi} account={identity?.username} disabled={busy}
      beforeOpen={beforeImport} beforeCommit={beforeImport} acquire={guard.acquire} onBusyChange={guard.changed} onImported={imported} showNotice={false} /></section>}
    {importKind === 'freight' && <section className="card card-body rg-import-card"><p className="rg-note">运费导入先预览，确认后写入合法行并逐行报告坏行；不会因个别坏行撤销整批。</p>
      <button type="button" className="button secondary" disabled={busy} onClick={async () => { if (await beforeImport()) setFreightOpen(true) }}>打开运费批量导入</button>
      <FreightImportDialog open={freightOpen} onClose={() => setFreightOpen(false)} api={api} sessionFetch={sessionFetch} disabled={busy}
        beforeCommit={beforeImport} acquire={guard.acquire} onBusyChange={guard.changed} onImported={imported} /></section>}
    <div role="tabpanel" id={'policies-panel-' + tab} aria-labelledby={'policies-tab-' + tab}>
      {tab === 'customer' && <CustomerPolicyPanel useResource={useResource} api={api} guard={guard} pageBusy={busy} refreshKey={refreshKey}
        initialTarget={target} editorRefreshKey={editorRefreshKey} onDirtyChange={guard.changed}
        onOpenFreightTab={async seed => { if (await guard.guardPolicyAction('打开客户商品运费')) { setFreightSeed(seed); setTab('freight'); setImportKind('') } }} />}
      {tab === 'general' && <GeneralRegion {...(GeneralRegion === 'fieldset'
        ? { className: 'rg-tier-fieldset', disabled: busy } : { inert: busy ? '' : undefined })}>
        <GeneralPolicyPanel useResource={useResource} api={guardedApi} sessionFetch={sessionFetch} refreshKey={refreshKey}
        onOpenCustomerPolicy={async (product, options) => { if (!await guard.guardPolicyAction('按客户配置')) return
          setTarget(current => ({ customer: options?.clearCustomer ? null : current.customer, product, nonce: current.nonce + 1 })); setTab('customer') }} />
      </GeneralRegion>}
      {tab === 'freight' && <FreightManagement api={api} sessionFetch={sessionFetch} embedded guard={guard} pageBusy={busy} initialFilters={freightSeed} refreshKey={editorRefreshKey}
        useResource={(path, key = 0, timeout, options) => useResource(path, key + refreshKey, timeout, options)} />}
    </div>
    {typesOpen && <Modal title="返利种类管理" busy={busy} onClose={() => { if (!busy) { setTypesOpen(false); typesResource.refresh() } }}
      footer={<button type="button" className="button secondary" disabled={busy} onClick={() => { setTypesOpen(false); typesResource.refresh() }}>返回规则页</button>}>
      <RebateTypesPanel useResource={useResource} api={guardedApi} typesResource={typesResource} setNotice={setNotice} /></Modal>}
    <p className="rg-note">当前共有 {typesResource.value?.length ?? 0} 种返利种类。</p>
  </div>
}
