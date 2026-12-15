import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { CustomerPolicyOverview } from './customer-policy-overview.jsx'
import { FreightManagement } from './freight-management.jsx'
import { PolicyImport } from './policy-import.jsx'
import { combinedPolicyKind } from './policy-import-batch.js'
import { giftSplitEnabledSubmitError, CategoryRebatePanel, EmptyState,
  GiftAllPanel, LoadError, Modal, RebateTypesPanel, Tabs, TierFields,
  toggleSplit, typeNameFor, useGiftSplitTypes, validateGiftForm, validityText, sortedTiers,
} from './rebate-gift-rules.jsx'
import { Field } from './ui.jsx'
import { giftTierBrief, rebateRateText } from './rule-units.js'
import { UnitSelect, useProductUnits } from './rule-units.jsx'
import { createPolicyActionGuard, diffPolicy, reconcilePolicy, policySnapshot, policyDraft, rebateForm, coordinate,
  persistedRebateRule, normalizeRebateDrafts, readGeneralPolicyLists, refreshImportedPolicies } from './policy-editor-state.js'
import { usePolicyEditor } from './use-policy-editor.js'
import { protectPolicyRequests } from './session-refresh.js'
import { rebateLabel, ruleStateText, validatePolicyGift } from './policy-form-helpers.jsx'
import { changeGiftTierQuantity, changeQuickGift, changeQuickRebate, changeQuickRebateMethod, createCustomerPolicyRow, newProductRebate, quickGift, quickRebate,
  productUnitRows, readCustomerPolicyRows, readProductUnitDirectory, rowIsDirty } from './customer-policy-grid.js'
import './customer-policy-details.css'
export { rebateCoordinate, rebateStamp, rebateDraftFromRule, blankRebateDraft, nextRebateRowKey,
  rebateDraftValue, giftFormFromRule, giftPayloadFromForm, giftSignature, parseMoneyCents,
  validateRebateDraft, duplicateRebateCoordinates, buildPolicyPayload, applyRebateResponse,
  policyPathError, rebateLabel, conflictDiffText, policyConflictItems, ruleStateText, customerPolicyEntries,
} from './policy-form-helpers.jsx'

export const POLICY_TABS = [
  { key: 'overview', label: '客户总览' },
  { key: 'customer', label: '按客户配置' },
  { key: 'general', label: '通用规则' },
  { key: 'freight', label: '客户商品运费' },
]
export const NORMAL_REBATE_TYPE = { id: 1, name: '正常返利' }
const COPY = {
  customerNote: '按客户设置优先于客户类别；同一客户与商品下，正常返利与其他种类分别计算后相加。',
  sourceNote: '规则来源按北京时间的当天与闭区间计算，只说明适用条件；最终以试算结果为准。',
  freightNote: '同一客户、商品的各销售单位分别设价。未设按 0 元，留空保留原规则，填写 0 可保存零价。删除规则和采纳手动记录请到「客户商品运费」。',
}

/** The only conflict UI consumes the same reconciliation as adoption and the next diff. */
function PolicyEditorStatus({ editor, localIssues = {} }) {
  const { state } = editor
  const merged = state.latest ? reconcilePolicy(state.baseline, state.draft, state.latest) : null
  return <>
    {['loading', 'rechecking'].includes(state.phase) && <p className="rg-loading" role="status">正在重新读取规则，暂不能编辑或保存…</p>}
    {Object.entries(state.errors).filter(([key]) => !localIssues[key]).map(([key, message]) =>
      <p className="inline-alert error" key={key} role="alert">{message}</p>)}
    {state.phase === 'loadError' && <button type="button" className="button secondary" onClick={editor.reload}>重试完整读取</button>}
    {merged && <div className="inline-alert error" role="alert">
      <p>规则已变化或上次保存结果待核对。已读取最新值，请核对原值、本地输入和最新值。</p>
      <ul className="rg-diff-list">{merged.items.map(item => <li key={item.key}>
        <strong>{{ gift: '客户商品搭赠', remark: '备注' }[item.key] ?? (item.key.startsWith('freight:') ? '运费 · 单位 ' + item.key.slice(8) : '返利 ' + item.key)}</strong>：
        {{ saved: '已落库', pending: '待保存', conflict: '冲突', gone: '服务端已删除', new: '待新增', deleteChanged: '删除最新版本' }[item.kind]}
        {' · '}{item.detail}<details><summary>查看原值、本地输入和最新值</summary>
          <pre>{JSON.stringify({ 原值: item.B, 本地输入: item.D, 最新值: item.S, 冲突字段: item.fields }, null, 2)}</pre></details>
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
      <button type="button" className="text-button" disabled={editor.locked} onClick={() => {
        if (!rowIsDirty(editor.controller) || window.confirm('全部商品返利有未保存的修改，确定返回商品明细？')) onBack()
      }}>返回商品明细</button>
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
      <div className="rg-form-action">
        <button type="submit" className="button primary" disabled={locked}>{state.phase === 'saving' ? '正在保存…' : '保存设置'}</button></div>
    </form></section>
  </div>
}

function PolicyRuleSettings({ prefix, value, onChange, busy, errorId, dateError, children }) {
  return <details className="policy-detail-settings">
    <summary>有效期与启停 <span className="muted">{value.enabled ? '启用' : '停用'} · {validityText(value)}</span></summary>
    <div className="policy-detail-settings-body">
      <div className="policy-detail-dates">
        {[['starts_on', '生效日'], ['ends_on', '截止日（含）']].map(([key, label]) => <Field key={key} label={label} htmlFor={prefix + key}>
          <input id={prefix + key} type="date" value={value[key]} disabled={busy}
            aria-invalid={dateError === key || undefined} aria-describedby={dateError === key ? errorId : undefined}
            onChange={event => onChange({ [key]: event.target.value })} />
        </Field>)}
      </div>
      <label className="check-field"><input type="checkbox" checked={value.enabled} disabled={busy}
        onChange={event => onChange({ enabled: event.target.checked })} /> 启用规则</label>
      {children}
    </div>
  </details>
}

function rebateErrorField(message) {
  if (/截止日/.test(message)) return 'ends_on'
  if (/生效日/.test(message)) return 'starts_on'
  if (/单位无效|种类与销售单位|种类、单位|种类和单位|种类与单位/.test(message)) return 'coordinate'
  return 'value'
}

export function RebateLinesEditor({ drafts, deleted, onChange, onDelete, onRestore, units, types, errors = {}, busy }) {
  const choices = types.length ? types : [NORMAL_REBATE_TYPE]
  const ruleLabel = rule => {
    const unit = units.find(item => String(item.unit_id) === String(rule.unit_id))
    return unit ? typeNameFor(rule, choices) + ' · ' + unit.name : rebateLabel({ ...rule, type_name: typeNameFor(rule, choices) })
  }
  return <section className="policy-detail-section policy-detail-rebates" aria-label="指定商品返利">
    {!drafts.length && !deleted.length && <p className="rg-note">还没有指定商品返利。</p>}
    {drafts.map((draft, index) => {
      const issue = errors['draft:' + draft.uid]
      const issueId = 'policy-rebate-error-' + index
      const field = issue ? rebateErrorField(issue) : null
      return <div className="rg-tier" key={draft.uid}>
        <div className="rg-tier-head"><h3>{ruleLabel(draft.rule ?? draft)}</h3>
          <button type="button" className="text-button danger-text" disabled={busy}
            onClick={() => onDelete(draft)}>{draft.rule ? '删除这条返利' : '移除这行'}</button>
        </div>
        <div className="policy-detail-rebate-fields">
          <Field label="返利种类" htmlFor={'rebate-type-' + index}>
            <select id={'rebate-type-' + index} value={draft.type_id} disabled={!!draft.rule || busy}
              onChange={event => onChange(index, { type_id: event.target.value })}>
              {choices.map(type => <option key={type.id} value={String(type.id)}>{type.name}</option>)}
              {!choices.some(type => String(type.id) === draft.type_id) && <option value={draft.type_id}>{typeNameFor(draft.rule ?? draft, choices)}</option>}
            </select>
          </Field>
          <div data-policy-issue-target={field === 'coordinate' && !draft.rule ? '' : undefined}
            role={field === 'coordinate' ? 'group' : undefined} aria-describedby={field === 'coordinate' ? issueId : undefined}>
            <UnitSelect label="销售单位" value={draft.unit_id} units={units} disabled={!!draft.rule || busy} placeholder="全部单位"
              onChange={unit_id => onChange(index, { unit_id })} />
          </div>
          <Field label="返利方式" htmlFor={'rebate-method-' + index}>
            <select id={'rebate-method-' + index} value={draft.method} disabled={busy}
              onChange={event => onChange(index, { method: event.target.value, value: '' })}>
              <option value="rate">按成交额比例</option><option value="unit">按销售单位定额</option>
            </select>
          </Field>
          <Field label={draft.method === 'unit' ? '每销售单位返利（元）' : '返利比例（%）'} htmlFor={'rebate-value-' + index}>
            <input id={'rebate-value-' + index} type="number" min="0" step="0.01" value={draft.value} disabled={busy}
              aria-invalid={field === 'value' || undefined} aria-describedby={field === 'value' ? issueId : undefined}
              onChange={event => onChange(index, { value: event.target.value })} />
          </Field>
        </div>
        <PolicyRuleSettings prefix={'policy-rebate-' + index + '-'} value={draft} busy={busy}
          errorId={issueId} dateError={field} onChange={patch => onChange(index, patch)}>
          {draft.rule && <p className="rg-note">规则编号 {draft.rule.id} · 版本 {draft.rule.version} · 修改人 {draft.rule.updated_by ?? '—'}</p>}
        </PolicyRuleSettings>
        {issue && <p className="field-error" id={issueId} role="alert" tabIndex={-1} data-policy-issue-message>{issue}</p>}
      </div>
    })}
    {deleted.map(rule => <div key={rule.id} className="policy-detail-actions">
      <span className="rg-note">将删除 {ruleLabel(rule)}</span>
      <button type="button" className="text-button" disabled={busy}
        data-policy-issue-target={errors['deleted:' + rule.id] ? '' : undefined} onClick={() => onRestore(rule)}>撤销删除 {ruleLabel(rule)}</button>
      {errors['deleted:' + rule.id] && <span className="field-error" role="alert">{errors['deleted:' + rule.id]}</span>}
    </div>)}
    <div className="policy-detail-actions"><button type="button" className="button secondary" disabled={busy} onClick={() => onChange(-1, { add: true })}>添加返利</button>
      <details className="policy-detail-settings"><summary>返利适用说明</summary>
        <p className="rg-note">同一返利种类可按销售单位分别设置。已保存的种类与单位锁定；改单位时先删除旧规则，再添加新规则。</p>
        <p className="rg-note">显式 0 是有效返利，会覆盖下层同种类返利；停用或超出有效期后回退下层。</p>
      </details></div>
  </section>
}

export function GiftPolicySection({ form, baseline, splitTypes, api, useResource, onFormChange, onDelete, deleted, busy, error }) {
  const radioName = useId()
  const update = patch => onFormChange({ ...form, ...patch })
  const errors = validateGiftForm({ scope: 'customer', customer: { id: '1' }, product: { id: String(form.productId ?? 1) }, ...form })
  const splitBlock = deleted ? '' : giftSplitEnabledSubmitError(form, splitTypes)
  const dateError = error && /截止日/.test(error) ? 'ends_on' : error && /生效日/.test(error) ? 'starts_on' : null
  return <section className="policy-detail-section policy-detail-gift" aria-label="客户商品搭赠"
    data-policy-empty-gift-error={error && !form.tiers.length && error === errors.tiers ? '' : undefined}>
    {(error || splitBlock) && <p className="inline-alert error" id="policy-gift-error" role="alert" tabIndex={-1}
      data-policy-issue-message>{error || splitBlock}</p>}
    <div className="policy-detail-gift-settings">
      <div className="policy-detail-actions" role="radiogroup" aria-label="自动搭赠安排">
        {[false, true].map(no_auto_gift => <label key={String(no_auto_gift)} className="check-field">
          <input type="radio" name={radioName} checked={form.no_auto_gift === no_auto_gift} disabled={busy || deleted}
            onChange={() => update({ no_auto_gift })} /> {no_auto_gift ? '不自动搭赠' : '按本页档位赠送'}
        </label>)}
      </div>
      <PolicyRuleSettings prefix="policy-gift-" value={form} busy={busy || deleted} onChange={update} dateError={dateError} errorId="policy-gift-error">
        <p className="rg-note">「不自动搭赠」会关闭该客户此商品的自动搭赠；「停用规则」保留原档位并退出计算。</p>
        {baseline && <p className="rg-note">规则编号 {baseline.id} · 版本 {baseline.version} · 修改人 {baseline.updated_by ?? '—'}</p>}
      </PolicyRuleSettings>
    </div>
    {form.no_auto_gift ? <p className="rg-guidance">保存后该客户购买此商品时不会自动搭赠；停用或删除后恢复通用商品搭赠。</p>
      : <TierFields useResource={useResource} api={api} productId={form.productId} tiers={form.tiers} errors={errors} busy={busy || deleted}
        splitTypesOverride={splitTypes} onChange={tiers => update({ tiers })} updateTier={changeGiftTierQuantity}
        onToggleSplit={index => event => update({ tiers: form.tiers.map((tier, i) => i === index
          ? { ...tier, split: toggleSplit(tier, event.target.checked, splitTypes.options[0]?.value ?? '') } : tier) })} />}
    {baseline && <label className="check-field"><input type="checkbox" checked={deleted} disabled={busy}
      data-policy-issue-target={deleted && error ? '' : undefined}
      onChange={event => onDelete(event.target.checked)} /> 删除这条客户商品搭赠</label>}
  </section>
}

function FreightField({ id, name, label, value = '', rate, disabled, issue, prefix, onChange }) {
  const field = prefix + '-freight-' + id
  return <label className="policy-shared-field"><small>元/{name}</small>
    <input id={field} type="text" inputMode="decimal" maxLength={12} aria-label={`${label} ${name} 每单位运费（元）`}
      placeholder="未设" disabled={disabled} value={value} {...gridIssueProps(issue, field + '-error')}
      onChange={event => onChange(event.target.value)}
      onBlur={() => { if (!value.trim() && rate) onChange((rate.unit_cents / 100).toFixed(2)) }} />
    {issue && <small className="field-error" id={field + '-error'} role="alert" data-policy-issue-message>{issue}</small>}
  </label>
}

export function FreightPolicySection({ value, baseline, units = [], errors = {}, changed, readStatus = 'unknown', error = '', onRetry, onChange, onOpenFreightTab, busy }) {
  const known = readStatus === 'success'
  const names = new Map(units.filter(unit => Number.isSafeInteger(unit.unit_id) && unit.unit_id > 0 && unit.name).map(unit => [String(unit.unit_id), unit.name]))
  const ids = [...new Set([...names.keys(), ...Object.keys(baseline ?? {}), ...Object.keys(value ?? {})])]
  return <section className="policy-detail-section" aria-label="每单位运费">
    {error && <p className="inline-alert error" role="alert">{error} <button type="button" className="text-button"
      data-policy-issue-target onClick={onRetry}>重试读取</button></p>}
    {ids.map(id => {
      const rate = baseline?.[id], name = names.get(id) ?? rate?.unit_name ?? `单位 ${id}`
      return <div className="policy-detail-freight-field" key={id}>
        <FreightField {...{ id, name, rate }} prefix="policy" label="详情" value={value?.[id]} disabled={busy || !known || !names.has(id)}
          issue={errors['freight:' + id]} onChange={text => onChange({ ...value, [id]: text })} />
        <small>{rate ? `已保存 ¥${(rate.unit_cents / 100).toFixed(2)}/${name}` : '未设运费'} · ID {id}</small>
      </div>
    })}
    <p className="rg-note">{error ? '当前无法编辑运费' : !known ? '正在读取运费…' : !names.size ? '暂无可用销售单位' : ''}
      {known && changed && '有未保存的运费改动，保存时一并提交'}</p>
    <div className="policy-detail-actions">
      <button type="button" className="text-button" disabled={busy} onClick={onOpenFreightTab}>到「客户商品运费」删除规则或采纳手动录入</button>
      <details className="policy-detail-settings"><summary>运费适用说明</summary><p className="rg-note">{COPY.freightNote}</p></details>
    </div>
  </section>
}

export function PolicySourceSummary({ categoryState, allRebate, allRebateState = null, allGift,
  categoryRule, categoryLabelText, productRebates = [], giftBaseline = null }) {
  const source = (title, rule, status, text) => {
    const phase = status === 'error' || status === 'loading' ? status :
      !rule ? 'none' : ruleStateText(rule) === '生效中' ? 'active' : 'inactive'
    return <div><dt>{title}</dt><dd><span className={'badge source-' + phase}>
      {status === 'error' ? '读取失败' : status === 'loading' ? '读取中' : ruleStateText(rule)}</span> {status === 'error' ? title + '读取失败' : status === 'loading' ? title + '读取中…' : text}</dd></div>
  }
  const blocked = giftBaseline?.no_auto_gift && ruleStateText(giftBaseline) === '生效中'
  return <><dl className="rg-source" aria-label="规则来源摘要">
    {source('客户类别返利', categoryRule, categoryState, categoryRule ? categoryLabelText + ' · ' + rebateRateText(categoryRule) : '无客户类别返利')}
    {source('客户全部商品返利', allRebate, allRebateState, allRebate ? rebateRateText(allRebate) + ' · ' + validityText(allRebate) : '无客户全部商品返利')}
    {productRebates.length > 0 && source('本商品指定返利', productRebates[0], null, productRebates.map(rule => rebateLabel(rule) + '：' + rebateRateText(rule) + ' · ' + ruleStateText(rule)).join('；'))}
    {source('客户商品搭赠', giftBaseline, null, giftBaseline ? giftBaseline.no_auto_gift ? '不自动搭赠（生效时阻断通用档位）' : giftTierBrief(giftBaseline) : '该客户与商品未配置搭赠，通用搭赠照常生效')}
    {source('商品通用搭赠', typeof allGift === 'object' ? allGift : null, allGift === 'error' ? 'error' : allGift === undefined ? 'loading' : null,
      allGift && allGift !== 'error' ? giftTierBrief(allGift) + ' · ' + validityText(allGift) + ' · ' + ruleStateText(allGift) : '该商品没有通用搭赠规则')}
  </dl>
    {blocked && <p className="rg-note">当前客户商品「不自动搭赠」生效，将阻断通用档位。停用或删除后恢复通用搭赠。</p>}
    <details className="policy-detail-settings"><summary>规则适用顺序</summary>
      <div className="policy-detail-settings-body">
        <p className="rg-note">通用搭赠与客户档位分别命中、可叠加。有效的客户「不自动搭赠」会阻断通用档位。</p>
        <p className="rg-note">正常返利按「商品指定单位 → 商品全部单位 → 客户全部商品 → 客户类别」逐层覆盖。生效中的显式 0 会阻断下层同种类返利；停用、未生效或过期后继续向下回退，其他返利种类独立累加。</p>
        <p className="rg-note">{COPY.sourceNote}</p>
      </div>
    </details></>
}

function detailIssueSection(key) {
  if (/^(draft:|deleted:)/.test(key)) return 'rebate'
  if (key === 'gift') return 'gift'
  if (key.startsWith('freight') || key === 'read') return 'freight'
  return null
}

function focusDetailIssue(panel) {
  const target = panel.querySelector('input[aria-invalid="true"]:enabled, select[aria-invalid="true"]:enabled, ' +
    'input[data-policy-issue-target]:enabled, button[data-policy-issue-target]:enabled, [data-policy-issue-target] select:enabled, ' +
    '[data-policy-empty-gift-error] .rg-tier-foot button:enabled') ??
    panel.querySelector('.rg-field .field-error')?.closest('.rg-field')?.querySelector('input:enabled, select:enabled') ??
    panel.querySelector('[data-policy-issue-message]')
  if (!target) return
  const disclosure = target.closest('details')
  if (disclosure) disclosure.open = true
  target.focus({ preventScroll: true })
  target.scrollIntoView({ block: 'nearest' })
}

export function ProductPolicyDetails({ customer, product, editor, locked, splitTypes, sources, types = [], api,
  useResource, onOpenFreightTab, sectionRequest, focusErrors = true }) {
  const unitsState = useProductUnits(api, product.id)
  const { state, diff } = editor
  const B = state.baseline ?? policySnapshot(), D = state.draft ?? policyDraft(B)
  const navId = useId()
  const container = useRef(null)
  const handledErrors = useRef(null)
  const errorSections = Object.keys(state.errors).map(detailIssueSection).filter(Boolean)
  const firstIssue = focusErrors ? errorSections[0] : null
  const [active, setActive] = useState(() => firstIssue ?? sectionRequest?.section ??
    (D.rebates.length || B.rebates.length ? 'rebate' : D.gift.state !== 'absent' ? 'gift' : Object.keys(B.freight ?? {}).length ? 'freight' : 'rebate'))
  const readError = Boolean(state.errors.read)
  useEffect(() => {
    if (!sectionRequest?.section) return
    setActive(sectionRequest.section)
    const tab = document.getElementById(navId + '-tab-' + sectionRequest.section)
    tab?.focus({ preventScroll: true })
    tab?.scrollIntoView({ block: 'nearest' })
  }, [navId, sectionRequest])
  useEffect(() => {
    if (!firstIssue || handledErrors.current === state.errors || (locked && !readError)) return
    if (firstIssue !== active) {
      setActive(firstIssue)
      return
    }
    handledErrors.current = state.errors
    focusDetailIssue(container.current.querySelector('[data-policy-panel="' + firstIssue + '"]'))
  }, [active, firstIssue, locked, readError, state.errors])

  const drafts = D.rebates.map(row => ({ ...row, rule: persistedRebateRule(row, B.rebates) }))
  const { byCoordinate } = normalizeRebateDrafts(B.rebates, D.rebates)
  const deleted = B.rebates.filter(rule => !byCoordinate.has(coordinate(rule)))
  const giftForm = { ...D.gift.form, productId: product.id }
  const giftStatus = D.gift.state === 'absent' ? '未设' : D.gift.state === 'deleted' ? '待删除' :
    giftForm.no_auto_gift ? '不自动搭赠' : giftForm.tiers.length + ' 档'
  const freightStatus = readError ? '读取失败' : state.readStatus.status !== 'success' ? '读取中' :
    diff.body.freights ? '待保存' : !Object.keys(B.freight ?? {}).length ? '未设运费' : `已设 ${Object.keys(B.freight).length} 个单位`
  const sourceError = sources?.categoryState === 'error' || sources?.allRebateState === 'error' || sources?.allGift === 'error'
  const splitError = D.gift.state === 'present' && !splitTypes?.loading && giftSplitEnabledSubmitError(giftForm, splitTypes)
  const tabs = [
    { key: 'rebate', title: '返利', status: drafts.length + ' 条' + (deleted.length ? ' · ' + deleted.length + ' 待删' : ''),
      warning: unitsState.error ? '单位读取失败' : '' },
    { key: 'gift', title: '搭赠', status: giftStatus, warning: splitError ? '拆分需核对' : '' },
    { key: 'freight', title: '运费与来源', status: freightStatus, warning: sourceError ? '来源读取失败' : '' },
  ].map(({ key, title, status, warning }) => ({
    key, label: <><span>{title}</span><small>{status}</small>
      {(errorSections.includes(key) || warning) && <small className="policy-detail-tab-error">{errorSections.includes(key) ? '需处理' : warning}</small>}</>,
  }))
  const change = (index, patch) => editor.edit(next => {
    if (index < 0) {
      const used = new Set(next.rebates.map(coordinate))
      const type = (types.length ? types : [NORMAL_REBATE_TYPE]).find(type => !used.has(coordinate({ type_id: type.id }))) ?? NORMAL_REBATE_TYPE
      next.rebates.push(newProductRebate(next, type.id))
    } else next.rebates[index] = { ...next.rebates[index], ...patch }
    return next
  })
  const panel = key => ({ role: 'tabpanel', id: navId + '-panel-' + key, 'aria-labelledby': navId + '-tab-' + key,
    'data-policy-panel': key, tabIndex: 0, hidden: active !== key, className: 'policy-detail-panel' })
  return <div className="policy-detail-editor" ref={container}>
    <header className="policy-detail-context">
      <strong>{product.label ?? product.name ?? '商品 ' + product.id}</strong>
      <span className="muted">客户 {customer.label ?? customer.id} · 本商品各销售单位行共用此编辑区</span>
    </header>
    <Tabs tabs={tabs} value={active} onChange={setActive} label="本商品优惠设置" idPrefix={navId} />
    <div {...panel('rebate')}>
      {unitsState.error && <p className="field-error" role="alert">销售单位读取失败。{unitsState.error}</p>}
      <RebateLinesEditor drafts={drafts} deleted={deleted} onChange={change} busy={locked} types={types} units={unitsState.units} errors={state.errors}
      onDelete={row => editor.edit(next => ({ ...next, rebates: next.rebates.filter(item => item.uid !== row.uid) }))}
      onRestore={rule => editor.edit(next => ({ ...next, rebates: [...next.rebates, rebateForm(rule)] }))} />
    </div>
    <div {...panel('gift')}>
      {D.gift.state !== 'absent' ? <GiftPolicySection form={giftForm} baseline={B.gift} splitTypes={splitTypes}
        api={api} useResource={useResource} busy={locked} deleted={D.gift.state === 'deleted'} error={state.errors.gift}
        onDelete={value => editor.edit(next => ({ ...next, gift: { ...next.gift, state: value ? 'deleted' : 'present' } }))}
        onFormChange={form => editor.edit(next => ({ ...next, gift: { state: 'present', form } }))} />
        : <div className="policy-detail-actions"><p className="rg-note">尚未配置客户商品搭赠，通用商品搭赠照常生效。</p>
          <button type="button" className="button secondary" disabled={locked}
            onClick={() => editor.edit(next => ({ ...next, gift: { ...next.gift, state: 'present' } }))}>添加搭赠规则</button></div>}
      {D.gift.state === 'present' && !B.gift && <div className="policy-detail-actions"><button type="button" className="text-button" disabled={locked}
        onClick={() => editor.edit(next => ({ ...next, gift: policyDraft(B).gift }))}>移除未保存搭赠</button></div>}
    </div>
    <div {...panel('freight')}>
      <FreightPolicySection baseline={B.freight} readStatus={state.readStatus.status} error={state.errors.read}
        value={D.freight} units={unitsState.units} changed={Boolean(diff.body.freights)} errors={state.errors} busy={locked} onRetry={editor.reload}
        onChange={freight => editor.edit(next => ({ ...next, freight }))}
        onOpenFreightTab={() => onOpenFreightTab?.({ customer_id: customer.id, product_id: product.id })} />
      <section className="policy-detail-section policy-detail-sources"><h3>规则来源</h3>
        <PolicySourceSummary {...sources} productRebates={B.rebates} giftBaseline={B.gift} /></section>
    </div>
  </div>
}

const POLICY_PAGE_SIZE = 20
const rowId = id => 'policy-item-' + id
const presentRule = baseline => baseline.rebates.length > 0 || baseline.gift || Object.keys(baseline.freight ?? {}).length > 0 || baseline.remark != null

function productIdentity(product) {
  const separator = product.detail?.lastIndexOf(' · ') ?? -1
  return {
    code: separator === -1 ? product.code : product.detail.slice(0, separator),
    label: product.label ?? '商品 ' + product.id,
  }
}

async function readProductDetails(api, id, signal, customerId) {
  const get = (path, params) => api(path + '?' + new URLSearchParams(params), undefined, 'GET', { signal })
  const details = await get('/products', { customer_id: customerId, product_id: id })
    .catch(error => {
      if (signal.aborted || error.status === 401 || error.status === 403) throw error
      return []
    })
  if (signal.aborted) return null
  const product = details.find(item => String(item.id) === id)
  return product ? { label: product.name, code: product.code, model: product.model } :
    (await get('/catalog', { kind: 'products', search: id, selected: id })).find(item => String(item.id) === id)
}

function useVisibleProductRecords(api, customerId, ids, read) {
  const [choices, setChoices] = useState(() => new Map())
  const completed = useRef(new Map())
  const [retry, setRetry] = useState(0)
  const key = ids.join(',')
  useEffect(() => {
    if (!key) return
    const controller = new AbortController()
    const remaining = key.split(',').filter(id => !completed.current.has(id))
    async function load() {
      while (remaining.length && !controller.signal.aborted) {
        const id = remaining.shift()
        let choice = null
        try {
          choice = await read(api, id, controller.signal, customerId)
        } catch {}
        if (controller.signal.aborted) return
        completed.current.set(id, choice)
        setChoices(new Map(completed.current))
      }
    }
    const workers = Math.min(3, remaining.length)
    for (let worker = 0; worker < workers; worker += 1) void load()
    return () => controller.abort()
  }, [api, customerId, key, read, retry])
  return { choices, retry: id => {
    completed.current.delete(id)
    setChoices(new Map(completed.current))
    setRetry(value => value + 1)
  } }
}

const pendingDirectory = { status: 'loading', units: new Map(), defaultUnit: null }

function gridSaveIssues(productId, state, diff, directory, expanded) {
  const { baseline, draft, errors } = state
  const local = {}
  if (errors.remark) local.remark = errors.remark
  if (!expanded) for (const [key, message] of Object.entries(errors)) if (key.startsWith('freight:')) local[key] = message
  if (directory.status !== 'ready') return local
  const hasUnit = id => id === '' || directory.units.has(id)
  for (const rule of draft.rebates) {
    const key = 'draft:' + rule.uid
    if (errors[key] && errors[key] === diff.errors[key] && rebateErrorField(errors[key]) === 'value' && hasUnit(rule.unit_id) &&
      quickRebate(draft, baseline, rule.unit_id) === rule) local[key] = errors[key]
  }
  if (errors.gift && draft.gift.state === 'present') {
    const formErrors = validateGiftForm({ scope: 'customer', customer: { id: '1' }, product: { id: productId }, ...draft.gift.form })
    const [key, message] = Object.entries(formErrors)[0] ?? []
    const match = /^tier-(\d+)-(buy_quantity|gift_quantity)$/.exec(key ?? '')
    if (match && message === errors.gift) {
      const tier = draft.gift.form.tiers[Number(match[1])]
      if (hasUnit(tier.buy_unit_id) && (!tier.gift_unit_id || directory.units.has(tier.gift_unit_id)) &&
        quickGift(draft, baseline, productId, tier.buy_unit_id) === tier) local.gift = { unit: tier.buy_unit_id, field: match[2], message }
    }
  }
  return local
}

const gridIssueProps = (message, issueId, hintId) => ({
  'aria-invalid': message ? true : undefined,
  'aria-describedby': message ? [hintId, issueId].filter(Boolean).join(' ') : hintId,
  'data-policy-grid-error': message ? '' : undefined,
})

function PolicyUnitRow({ unit, rows, directory, product, label, state, locked, localIssues, onEdit, onUnitsChange, onOpenGift }) {
  const { id, assigned } = unit
  const { baseline, draft } = state
  const name = directory.units.get(id)
  const known = Boolean(name)
  const scopedLabel = label + ' ' + (id === '' ? '历史单位范围' : name ?? ('单位 ' + id))
  const ready = directory.status === 'ready'
  const unitLocked = locked || !ready || (id !== '' && !known)
  const rebate = quickRebate(draft, baseline, id), gift = quickGift(draft, baseline, product.id, id)
  const emptyRebateDraft = rebate && rebate.persistedId == null && !rebate.value.trim() && draft.rebates.includes(rebate)
  const rebateUnit = '元/' + (id === '' ? '销售单位' : name ?? ('单位 ' + id))
  const rebateCount = draft.rebates.filter(rule => rule.unit_id === id).length
  const rebateDeleted = baseline.rebates.some(rule => String(rule.unit_id ?? '') === id && !draft.rebates.some(row => row.persistedId === rule.id))
  const { form } = draft.gift
  const giftTiers = form.tiers.filter(tier => tier.buy_unit_id === id)
  const giftSummary = draft.gift.state === 'absent' || id === null ? '' : draft.gift.state === 'deleted' ? '规则待删除' :
    form.no_auto_gift ? '不自动搭赠' : !form.enabled || form.starts_on || form.ends_on ? '规则含启停或有效期设置' :
    giftTiers.length ? giftTiers.length + ' 档' + (giftTiers.some(tier => tier.split?.length) ? ' · 含拆分' : '') :
      baseline.gift?.tiers?.some(tier => String(tier.buy_unit_id ?? '') === id) ? '档位待删除' : ''
  const buyName = id === '' ? '任意购买单位' : name ?? ('单位 ' + id)
  const defaultGift = '默认赠品单位' + (directory.defaultUnit ? '（' + directory.units.get(directory.defaultUnit) + '）' : '')
  const giftName = gift?.gift_unit_id ? directory.units.get(gift.gift_unit_id) ?? ('单位 ' + gift.gift_unit_id) : defaultGift
  const giftUnitLocked = unitLocked || (gift?.gift_unit_id && !directory.units.has(gift.gift_unit_id))
  const rebateIssue = localIssues['draft:' + rebate?.uid]
  const giftIssue = localIssues.gift?.unit === id ? localIssues.gift : null
  const issuePrefix = rowId(product.id) + '-unit-' + (id || 'all')
  return <tr role="row" className="policy-unit-row">
    <td role="cell" data-label="销售单位"><div className="policy-grid-value">
      {!assigned && ready ? <select aria-label={label + ' 销售单位' + (name ? '（' + name + '）' : '')}
        value={id ?? ''} disabled={locked} onChange={event => onUnitsChange('replace', id, event.target.value)}>
        {!known && <option value={id ?? ''}>{id === null ? '请选择单位' : '单位 ' + id + '（档案缺失）'}</option>}
        {[...directory.units].map(([key, text]) => <option key={key} value={key}
          disabled={key !== id && rows.some(row => row.id === key)}>{text + (key === directory.defaultUnit ? '（默认）' : '')}</option>)}
      </select> : <span className="policy-unit-name">{id === '' ? '全部 / 任意单位' : id === null ? '待选单位' :
        name ?? ('单位 ' + id + (ready || directory.status === 'missing' ? '（档案缺失）' : ''))}</span>}
      {!assigned && id !== null && <button className="text-button" type="button" disabled={locked}
        aria-label={'移除空单位行 ' + scopedLabel} onClick={() => onUnitsChange('remove', id)}>移除</button>}
    </div></td>
    <td role="cell" data-label="返利">
      {rebate ? <><div className="policy-grid-value"><input type="text" inputMode="decimal" maxLength={12}
        aria-label={scopedLabel + ' 正常返利（' + (rebate.method === 'unit' ? rebateUnit : '%') + '）'}
        {...gridIssueProps(rebateIssue, issuePrefix + '-rebate-error')}
        placeholder="未设" disabled={unitLocked} value={rebate.value}
        onChange={event => { const value = event.target.value; onEdit(next => changeQuickRebate(next, baseline, id, value)) }} />
        <select aria-label={scopedLabel + ' 返利方式'} value={rebate.method} disabled={unitLocked}
          onChange={event => { const method = event.target.value; onEdit(next => changeQuickRebateMethod(next, baseline, id, method)) }}>
          <option value="unit">{rebateUnit}</option><option value="rate">%</option>
        </select></div>
        {emptyRebateDraft && <div>
          <small className="muted">空白暂不保存</small>{' '}
          <button type="button" className="text-button" disabled={locked} aria-label={'移除返利草稿 ' + scopedLabel}
            onClick={() => onEdit(next => ({ ...next, rebates: next.rebates.filter(row => row.uid !== rebate.uid) }))}>移除草稿</button>
        </div>}
        {rebateIssue && <small className="field-error" id={issuePrefix + '-rebate-error'} role="alert">{rebateIssue}</small>}</>
        : <span>{rebateCount ? rebateCount + ' 条 · 详情' : rebateDeleted ? '待删除 · 详情' : '—'}</span>}
    </td>
    <td role="cell" data-label="搭赠">
      {gift ? <div className="policy-grid-gift">
        <div className="policy-grid-value policy-gift-quantity"><span>买</span>
          <input type="text" inputMode="numeric" maxLength={10} aria-label={scopedLabel + ' 搭赠购买数量'}
            {...gridIssueProps(giftIssue?.field === 'buy_quantity' && giftIssue.message, issuePrefix + '-gift-error')}
            placeholder="—" disabled={giftUnitLocked} value={gift.buy_quantity}
            onChange={event => { const value = event.target.value; onEdit(next => changeQuickGift(next, baseline, product, id, 'buy_quantity', value)) }} />
          <span>{buyName}</span></div>
        <div className="policy-grid-value policy-gift-quantity"><span>送</span>
          <input type="text" inputMode="numeric" maxLength={10} aria-label={scopedLabel + ' 搭赠赠送数量'}
            {...gridIssueProps(giftIssue?.field === 'gift_quantity' && giftIssue.message, issuePrefix + '-gift-error')}
            placeholder="—" disabled={giftUnitLocked} value={gift.gift_quantity}
            onChange={event => { const value = event.target.value; onEdit(next => changeQuickGift(next, baseline, product, id, 'gift_quantity', value)) }} />
          <select aria-label={scopedLabel + ' 赠品单位'} value={gift.gift_unit_id} disabled={giftUnitLocked}
            onChange={event => { const value = event.target.value; onEdit(next => changeQuickGift(next, baseline, product, id, 'gift_unit_id', value)) }}>
            <option value="">{defaultGift}</option>
            {[...directory.units].map(([key, text]) => <option key={key} value={key}>{text}</option>)}
            {gift.gift_unit_id && !directory.units.has(gift.gift_unit_id) &&
              <option value={gift.gift_unit_id}>{giftName}{ready ? '（档案缺失）' : ''}</option>}
          </select></div>
        {gift.buy_quantity && gift.gift_quantity && <small className="muted policy-gift-summary">
          {`买${gift.buy_quantity}${buyName}送${gift.gift_quantity}${giftName}`}</small>}
        {giftIssue && <small className="field-error policy-gift-summary" role="alert" id={issuePrefix + '-gift-error'}>{giftIssue.message}</small>}
        {ready && giftUnitLocked && !locked && <button type="button" className="text-button" onClick={onOpenGift}>核对搭赠详情</button>}
      </div> : giftSummary ? <div className="policy-grid-value policy-gift-detail">
        <span>{giftSummary}</span>
        <button type="button" className="text-button" aria-label={scopedLabel + ' 查看搭赠详情'} onClick={onOpenGift}>查看搭赠详情</button>
      </div> : '—'}
    </td>
    <td role="cell" data-label="运费">{id ? <FreightField id={id} name={name ?? `单位 ${id}`} label={label} prefix={rowId(product.id)}
      value={draft.freight[id]} rate={baseline.freight?.[id]} disabled={unitLocked || baseline.freight === undefined}
      issue={localIssues['freight:' + id]} onChange={text => onEdit(next => ({ ...next, freight: { ...next.freight, [id]: text } }))} /> : '—'}</td>
  </tr>
}

export function PolicyGridRow({ product, model, state, busy, expanded, directory = pendingDirectory, preferred = [],
  localIssues = {}, remarkHintId, onToggle, onEdit, onSave, onRemove, onUndo, onUnitsChange, onRetryUnits, onOpenGift }) {
  const { baseline, draft } = state
  const diff = diffPolicy(baseline, draft)
  const locked = busy || state.phase !== 'ready'
  const identity = productIdentity(product)
  const rows = productUnitRows(baseline, draft, preferred, directory.defaultUnit)
  const unused = [...directory.units.keys()].find(id => !rows.some(unit => unit.id === id))
  const statuses = [...baseline.rebates, ...(baseline.gift ? [baseline.gift] : [])].map(rule => ruleStateText(rule))
  const foldedState = statuses.some(status => status !== statuses[0]) ? '状态混合' : statuses[0]
  const status = state.phase === 'conflict' ? '待核对' : state.phase === 'saving' ? '保存中' :
    state.phase === 'rechecking' ? '读取中' : Object.keys(state.errors).length ? '有错误' :
    diff.dirty ? '未保存' : foldedState ?? (Object.keys(baseline.freight ?? {}).length ? '已设运费' : baseline.remark ? '已设备注' : '未设置')
  const label = identity.label
  return <>
    <tr role="row" id={rowId(product.id)} tabIndex={-1} className={'policy-product-row' + (expanded ? ' policy-grid-active' : '')}>
      <td role="cell" colSpan={4}><div className="policy-product-head">
        <div className="policy-grid-name"><strong>{label}</strong>
          {(identity.code || model) && <small className="muted">{[identity.code, model].filter(Boolean).join(' · ')}</small>}
          <div className="policy-product-units">
            {directory.status !== 'ready' && <small className="muted" role="status">
              {directory.status === 'loading' ? '正在读取单位档案…' : directory.status === 'missing' ? '无可用单位档案' : '单位档案读取失败'}
            </small>}
            {directory.status === 'ready' && !directory.defaultUnit && rows.some(unit => unit.id === null) &&
              <small className="muted">档案未提供默认单位，请选择</small>}
            {['missing', 'error'].includes(directory.status) && <button className="text-button" type="button"
              disabled={busy} onClick={onRetryUnits}>重试单位档案</button>}
            {unused && !rows.some(unit => unit.id === null) && <button className="text-button" type="button" disabled={locked}
              onClick={() => onUnitsChange('add', unused)}>＋ 新增单位行</button>}
          </div>
        </div>
        <label className="policy-shared-field"><small>共用备注</small><textarea rows={1} aria-label={label + ' 备注'}
          {...gridIssueProps(localIssues.remark, rowId(product.id) + '-remark-error', remarkHintId)}
          placeholder="未设" disabled={locked} value={draft.remark ?? ''}
          onChange={event => { const remark = event.target.value; onEdit(next => ({ ...next, remark })) }} />
          {localIssues.remark && <small className="field-error" id={rowId(product.id) + '-remark-error'} role="alert">{localIssues.remark}</small>}</label>
        <div className="policy-grid-actions">
          <span className={'badge ' + (Object.keys(state.errors).length || state.latest ? 'source-error' :
            diff.dirty ? 'source-inactive' : ['生效中', '已设运费', '已设备注'].includes(status) ? 'source-active' : 'source-none')}>{status}</span>
          <button type="button" className="text-button" disabled={locked || (diff.empty && !Object.keys(diff.errors).length)} onClick={onSave}
            aria-label={'保存本商品 ' + label}>保存本商品</button>
          <button type="button" className="text-button" aria-expanded={expanded} aria-controls={expanded ? rowId(product.id) + '-details' : undefined}
            aria-label={(expanded ? '收起 ' : '展开 ') + label} onClick={onToggle}>{expanded ? '收起' : '展开详情'}</button>
          {diff.dirty && <button type="button" className="text-button" disabled={locked} onClick={onUndo}>撤销本商品修改</button>}
          {!presentRule(baseline) && !diff.dirty && <button type="button" className="text-button" disabled={locked}
            aria-label={'移除空商品 ' + label} onClick={onRemove}>移除商品</button>}
        </div>
      </div></td>
    </tr>
    {rows.map(unit => <PolicyUnitRow key={unit.id ?? 'pending'}
      {...{ unit, rows, directory, product, label, state, locked, localIssues, onEdit, onUnitsChange, onOpenGift }} />)}
  </>
}

function CustomerPolicyGrid({ customer, initialProduct, api, useResource, guard, pageBusy, refreshKey, editorRefreshKey, types,
  allOpen, onCloseAll, onOpenFreightTab }) {
  const rows = useRef(new Map())
  const loading = useRef(null)
  const pendingProduct = useRef(initialProduct)
  const latestSplit = useRef(null)
  const [loadState, setLoadState] = useState({ loading: true, error: '' })
  const [, setRevision] = useState(0)
  const [sourceRevision, setSourceRevision] = useState(0)
  const [page, setPage] = useState(0)
  const [expanded, setExpanded] = useState(null)
  const [failedSave, setFailedSave] = useState(null)
  const [locate, setLocate] = useState(null)
  const remarkHintId = useId()
  const splitTypes = useGiftSplitTypes(api)
  latestSplit.current = splitTypes
  const sourceKey = refreshKey + sourceRevision
  const rebateCategory = useResource('/admin/rebate-rules?scope=category', sourceKey)
  const rebateAll = useResource('/admin/rebate-rules?scope=customer_all', sourceKey)
  const giftAll = useResource('/admin/gift-rules?scope=all', sourceKey)
  const categories = useResource('/catalog?kind=categories', sourceKey)
  const profile = useResource('/customers?customer_id=' + customer.id, sourceKey)
  function publish() { setRevision(value => value + 1); guard?.changed() }
  function attach(product, baseline) {
    const controller = createCustomerPolicyRow({ api, customerId: customer.id, product, baseline,
      validate: (diff, state) => validatePolicyGift(diff, state.draft, product.id, latestSplit.current) })
    controller.subscribe(publish)
    return { product, controller, preferred: [] }
  }
  const reload = async (refreshSources = true) => {
    loading.current?.abort()
    const request = new AbortController()
    loading.current = request
    setLoadState({ loading: true, error: '' })
    try {
      const result = await readCustomerPolicyRows(api, customer.id, request.signal)
      if (request.signal.aborted) return false
      rows.current.forEach(row => row.controller.dispose())
      const next = new Map([...result].map(([id, row]) => [id, attach(row.product, row.baseline)]))
      const seed = pendingProduct.current
      pendingProduct.current = null
      if (seed && !next.has(String(seed.id))) {
        const product = { ...seed, id: String(seed.id) }
        next.set(product.id, attach(product, policySnapshot({ freight: {}, remark: null })))
      }
      rows.current = next
      setPage(0)
      setExpanded(null)
      if (seed) setLocate(String(seed.id))
      setLoadState({ loading: false, error: '' })
      if (refreshSources) setSourceRevision(value => value + 1)
      publish()
      return true
    } catch (error) {
      if (!request.signal.aborted) setLoadState({ loading: false, error: error.message })
      return false
    }
  }
  const readGrid = useRef(reload)
  readGrid.current = reload
  useEffect(() => {
    const unregister = guard?.register(customer.id + '/grid', {
      dirty: () => [...rows.current.values()].some(row => rowIsDirty(row.controller)),
      reload: () => readGrid.current(),
    })
    return () => { loading.current?.abort(); rows.current.forEach(row => row.controller.dispose()); unregister?.() }
  }, [guard, customer.id])
  useEffect(() => { void readGrid.current(false) }, [editorRefreshKey])

  const items = [...rows.current.values()]
  const count = Math.max(1, Math.ceil(items.length / POLICY_PAGE_SIZE))
  const visiblePage = Math.min(page, count - 1)
  const visible = items.slice(visiblePage * POLICY_PAGE_SIZE, (visiblePage + 1) * POLICY_PAGE_SIZE)
  const ids = visible.map(({ product }) => product.id)
  const { choices: details } = useVisibleProductRecords(api, customer.id, ids, readProductDetails)
  const { choices: directories, retry: retryUnits } = useVisibleProductRecords(api, customer.id, ids, readProductUnitDirectory)
  const blocked = pageBusy || loadState.loading || !!loadState.error
  useEffect(() => {
    if (!failedSave || blocked) return
    setFailedSave(null)
    const group = document.getElementById(rowId(failedSave.id))?.parentElement
    if (!group) return
    const local = group.querySelector('[data-policy-grid-error]:enabled')
    if (local) {
      local.focus({ preventScroll: true })
      local.scrollIntoView({ block: 'nearest' })
    } else if (Object.keys(failedSave.errors).some(detailIssueSection)) {
      setExpanded(current => current?.id === failedSave.id ? current : { id: failedSave.id })
    }
  }, [blocked, failedSave])
  useEffect(() => {
    if (!locate) return
    const index = [...rows.current.keys()].indexOf(locate)
    if (index === -1) return
    const targetPage = Math.floor(index / POLICY_PAGE_SIZE)
    if (visiblePage !== targetPage) { setPage(targetPage); return }
    const target = document.getElementById(rowId(locate))
    target?.focus({ preventScroll: true })
    target?.scrollIntoView({ block: 'nearest' })
    setLocate(null)
  }, [locate, visiblePage, items.length])

  function addProduct(choice) {
    if (!choice || blocked || (guard && guard.getSnapshot().phase !== 'idle')) return
    const product = { ...choice, id: String(choice.id) }
    const existing = rows.current.get(product.id)
    if (existing) existing.product = product
    else rows.current = new Map([[product.id, attach(product, policySnapshot({ freight: {}, remark: null }))], ...rows.current])
    setExpanded(null)
    setLocate(product.id)
    publish()
  }
  async function withLock(phase, operation) {
    const release = guard?.acquire(phase)
    if (guard && !release) return
    try { await operation() } finally { release?.() }
  }
  const retry = () => withLock('reloading', reload)
  const categoryId = profile.value?.[0]?.category
  const categoryRule = rebateCategory.value?.find(rule => String(rule.category) === String(categoryId))
  const categoryLabel = categories.value?.find(row => String(row.id) === String(categoryId))?.label ?? String(categoryId ?? '—')
  const allRebate = rebateAll.value?.find(rule => String(rule.customer_id) === String(customer.id))
  const statusOf = resource => resource.error ? 'error' : resource.value === null ? 'loading' : 'ready'
  const allRebateLabel = rebateAll.error ? '读取失败' : allRebate ? rebateRateText(allRebate) + ' · ' + ruleStateText(allRebate) :
    rebateAll.value ? '未设置' : '读取中'
  return <>
    {allOpen && <AllProductsRebateEditor customer={customer} api={api} guard={guard} refreshKey={editorRefreshKey}
      onBack={onCloseAll} onSaved={rebateAll.refresh} />}
    <section className="card policy-grid-card" aria-labelledby="policy-grid-title">
      <div className="policy-grid-toolbar">
        <div><h2 id="policy-grid-title">商品明细</h2><p className="muted">全部商品返利：{allRebateLabel}　·　{items.length} 项商品</p>
          {visible.length > 0 && <p className="muted">空行可选销售单位。「保存本商品」一次提交所有单位的返利、搭赠、运费和共用备注。</p>}
          {visible.length > 0 && <p id={remarkHintId} className="muted">命中返利或搭赠时，商品备注随开单备注上传至智邦合同表头。清空后保存可移除备注。</p>}
        </div>
        <CatalogSelect useResource={useResource} kind="products" label="添加或定位商品" disabled={blocked} onChange={addProduct} />
      </div>
      {loadState.error && <LoadError message={loadState.error} onRetry={retry} />}
      {loadState.loading && <p className="rg-loading" role="status">正在读取客户商品规则和运费…</p>}
      {!loadState.loading && !loadState.error && !items.length && <EmptyState title="该客户暂无商品设置"
        hint="搜索添加商品后可逐行设置返利、搭赠和运费。" />}
      {visible.length > 0 && <div className="policy-grid-scroll"><table className="policy-grid" role="table" aria-label="客户商品明细">
        <colgroup>{['unit', 'rebate', 'gift', 'freight'].map(column =>
          <col key={column} className={'policy-col-' + column} />)}</colgroup>
        <thead role="rowgroup"><tr role="row">{['销售单位', '返利', '搭赠', '运费'].map(title =>
          <th scope="col" role="columnheader" key={title}>{title}</th>)}</tr></thead>
        {visible.map(row => {
          const { product: original, controller, preferred } = row
          const product = { ...original, ...details.get(original.id), id: original.id }
          const directory = directories.get(original.id) ?? pendingDirectory
          const state = controller.getSnapshot()
          const isOpen = expanded?.id === product.id
          const canEdit = () => !blocked && (!guard || guard.getSnapshot().phase === 'idle')
          const edit = update => {
            if (canEdit()) controller.edit(update)
          }
          const changeUnits = (action, id, replacement) => {
            if (!canEdit() || controller.getSnapshot().phase !== 'ready') return
            const { baseline, draft } = controller.getSnapshot()
            const current = productUnitRows(baseline, draft, preferred, directory.defaultUnit)
            if (action !== 'add' && !current.some(unit => unit.id === id && !unit.assigned)) return
            const chosen = action === 'add' ? id : replacement
            if (action !== 'remove' && (!directory.units.has(chosen) || current.some(unit => unit.id === chosen))) return
            row.preferred = current.filter(unit => !unit.assigned).map(unit => unit.id)
              .flatMap(unit => unit !== id || action === 'add' ? [unit] : action === 'replace' ? [replacement] : [])
            if (action === 'add') row.preferred.push(id)
            if (!row.preferred.length && !current.some(unit => unit.assigned)) row.preferred = [null]
            publish()
          }
          const editor = { state, diff: diffPolicy(state.baseline, state.draft), edit,
            adopt: () => { if (!blocked && (!guard || guard.getSnapshot().phase === 'idle')) controller.adopt() },
            reload: () => withLock('reloading', controller.reload) }
          const save = () => withLock('saving', async () => {
            if (!await controller.save()) {
              const errors = controller.getSnapshot().errors
              if (Object.keys(errors).length) setFailedSave({ id: product.id, errors })
            }
          })
          const localIssues = gridSaveIssues(product.id, state, editor.diff, directory, isOpen)
          const sources = { categoryState: statusOf(profile) === 'ready' ? statusOf(rebateCategory) : statusOf(profile),
            categoryRule, categoryLabelText: categoryLabel, allRebate, allRebateState: statusOf(rebateAll),
            allGift: giftAll.error ? 'error' : giftAll.value?.find(rule => String(rule.product_id) === product.id) ?? (giftAll.value ? null : undefined) }
          const feedback = state.phase !== 'ready' || state.notice || Object.keys(state.errors).length > 0
          return <tbody role="rowgroup" className={'policy-product-group' + (isOpen ? ' policy-product-group-expanded' : '')} key={product.id}>
            <PolicyGridRow product={product} model={product.model} directory={directory} preferred={preferred}
              busy={blocked} state={state} expanded={isOpen} localIssues={localIssues} remarkHintId={remarkHintId} onEdit={edit} onSave={save}
              onToggle={() => setExpanded(isOpen ? null : { id: product.id })}
              onOpenGift={() => setExpanded({ id: product.id, section: 'gift' })}
              onUnitsChange={changeUnits} onRetryUnits={() => retryUnits(product.id)}
              onUndo={() => edit(() => policyDraft(controller.getSnapshot().baseline))}
              onRemove={() => { if (canEdit()) { controller.dispose(); rows.current.delete(product.id); if (isOpen) setExpanded(null); publish() } }} />
            {(feedback || isOpen) && <tr className="policy-grid-extra" role="row"><td role="cell" colSpan={4}>
              <PolicyEditorStatus editor={editor} localIssues={localIssues} />
              {isOpen && <div id={rowId(product.id) + '-details'} className="policy-grid-details">
                <ProductPolicyDetails customer={customer} product={product} editor={editor} locked={blocked || state.phase !== 'ready'}
                  splitTypes={splitTypes} sources={sources} types={types} api={api} useResource={useResource}
                  sectionRequest={expanded} focusErrors={!Object.keys(localIssues).length} onOpenFreightTab={onOpenFreightTab} />
              </div>}
            </td></tr>}
          </tbody>
        })}
      </table></div>}
      {count > 1 && <div className="policy-grid-pagination actions" aria-label="商品分页">
        <button type="button" className="button secondary" disabled={visiblePage === 0} onClick={() => { setExpanded(null); setPage(visiblePage - 1) }}>上一页</button>
        <span>第 {visiblePage + 1} / {count} 页</span>
        <button type="button" className="button secondary" disabled={visiblePage + 1 === count} onClick={() => { setExpanded(null); setPage(visiblePage + 1) }}>下一页</button>
      </div>}
    </section>
  </>
}

export function CustomerPolicyPanel({ useResource, api, initialTarget, refreshKey, editorRefreshKey, types,
  onOpenFreightTab, onReloadTypes, guard, pageBusy }) {
  const [customer, setCustomer] = useState(initialTarget?.customer ?? null)
  const [allOpen, setAllOpen] = useState(false)
  const [seed, setSeed] = useState(initialTarget?.product)
  return <div className="column rg-page">
    <section className="card policy-grid-toolbar">
      <CatalogSelect useResource={useResource} kind="customers" label="客户" required disabled={pageBusy} value={customer?.id ?? ''}
        onChange={async choice => {
          if (choice?.id === customer?.id || (guard && !await guard.guardPolicyAction('切换客户', { discard: false }))) return
          if (customer) setSeed(null)
          setAllOpen(false)
          setCustomer(choice)
        }} />
      <div className="actions">
        <button type="button" className="button secondary" disabled={!customer || pageBusy || allOpen}
          onClick={() => setAllOpen(true)}>设置全部商品返利</button>
        <button type="button" className="button secondary" disabled={!customer || pageBusy}
          onClick={async () => {
            if (await guard?.guardPolicyAction('重新加载', { reload: true })) onReloadTypes?.()
          }}>重新加载</button>
      </div>
    </section>
    {customer ? <CustomerPolicyGrid key={customer.id} customer={customer} initialProduct={seed}
      api={api} useResource={useResource} guard={guard} refreshKey={refreshKey} editorRefreshKey={editorRefreshKey} types={types}
      pageBusy={pageBusy} allOpen={allOpen} onCloseAll={() => setAllOpen(false)} onOpenFreightTab={onOpenFreightTab} />
      : <section className="card"><EmptyState title="请先选择客户" hint="选择客户后可逐行设置商品优惠。" /></section>}
  </div>
}

export function GeneralPolicyPanel({ useResource, api, sessionFetch, refreshKey = 0, onOpenCustomerPolicy, guard = null, importReadBlocked = false }) {
  const [notice, setNotice] = useState(''), [signal, setSignal] = useState(0)
  const [lists, setLists] = useState(null)
  const listRequest = useRef(null)
  const listApi = useRef(api)
  listApi.current = api
  const reload = useCallback(async () => {
    listRequest.current?.abort()
    const request = new AbortController()
    listRequest.current = request
    setLists(null)
    const results = await readGeneralPolicyLists(listApi.current, request.signal)
    if (request.signal.aborted) return false
    setLists(results)
    return results.every(list => list.value !== null)
  }, [])
  useEffect(() => {
    if (!guard) return
    const unregister = guard.register('general-policy-lists', { dirty: () => false, reload })
    void reload()
    return () => { listRequest.current?.abort(); unregister() }
  }, [guard, reload])

  const list = index => guard ? { value: null, error: '', ...lists?.[index], refresh: reload, importReadBlocked } : null
  const boundUseResource = useCallback((path, key = 0, timeout, options) => useResource(path, key + signal + refreshKey, timeout, options), [useResource, signal, refreshKey])
  const types = boundUseResource('/admin/rebate-types')
  const categories = boundUseResource('/catalog?kind=categories')
  return <div className="column">{notice && <p className="inline-alert success" role="status">{notice}</p>}<div className="policy-general-grid">
    <div className="column"><CategoryRebatePanel ruleList={list(0)} useResource={boundUseResource} api={api} sessionFetch={sessionFetch} categoryOptions={categories.value}
      categoryError={categories.error} setNotice={message => { setNotice(message); setSignal(value => value + 1) }} /></div>
    <div className="column"><GiftAllPanel ruleList={list(1)} useResource={boundUseResource} api={api} sessionFetch={sessionFetch} setNotice={message => { setNotice(message); setSignal(value => value + 1) }}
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
  const [notice, setNotice] = useState(''), [freightSeed, setFreightSeed] = useState(null)
  const [importReadError, setImportReadError] = useState('')
  const [target, setTarget] = useState({ customer: initialCustomer, product: initialProduct, nonce: 0 })
  const busy = operation.phase !== 'idle'
  const readBlocked = !!importReadError
  const editingBlocked = busy || readBlocked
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
  const typesResource = useResource(identity?.can_manage_rules === false ? null : '/admin/rebate-types', refreshKey)
  const go = async next => { if (readBlocked || (next !== tab && !await guard.guardPolicyAction('切换页签'))) return; setTab(next) }
  const beforeImport = () => guard.guardPolicyAction('批量导入')
  const imported = async () => {
    setNotice('')
    // Active editors and rule lists complete their reads before the import operation releases its lock.
    const ok = await refreshImportedPolicies(guard, () => setRefreshKey(value => value + 1))
    if (!ok) {
      const message = '导入已写入，当前规则重读失败。请重新读取后再编辑。'
      setImportReadError(message)
      throw new Error(message)
    }
    setImportReadError('')
    setNotice('批量导入完成，已更新规则数据。')
  }
  // A single synchronous latch protects saves, import previews/confirmations, reloads and navigation.
  const guardedApi = async (path, data, method = data === undefined ? 'GET' : 'POST', options) => {
    if (method === 'GET') return api(path, data, method, options)
    if (readBlocked) throw new Error(importReadError)
    if (guard.getSnapshot().phase !== 'idle') throw new Error('另一个规则操作正在进行，请稍后重试。')
    const release = guard.acquire('saving')
    try { return await api(path, data, method, options) } finally { release() }
  }
  if (identity?.can_manage_rules === false) return <section className="card card-body"><h2>无权维护优惠与规则</h2><p>只有管理员可以维护返利、搭赠与客户商品运费。</p></section>
  return <div className="column rg-page"><div className="rg-page-head"><Tabs tabs={POLICY_TABS} value={tab} onChange={go} label="优惠与规则" idPrefix="policies" activateOnFocus={false} />
    <div className="rg-page-actions"><button type="button" className="button secondary" disabled={editingBlocked} onClick={async () => { if (await guard.guardPolicyAction('打开返利种类管理')) setTypesOpen(true) }}>返利种类管理</button>
      <PolicyImport kind={combinedPolicyKind} api={importApi} account={identity?.username} disabled={busy}
        entryDisabled={readBlocked} beforeOpen={beforeImport} beforeCommit={beforeImport} acquire={guard.acquire} onImported={imported} showNotice={false} />
    </div></div>
    {notice && <p className="inline-alert success" role="status">{notice}</p>}
    {importReadError && <p className="inline-alert error" role="alert">{importReadError}
      <button type="button" className="text-button" disabled={busy} onClick={async () => {
        if (!await guard.guardPolicyAction('重试读取规则', { discard: false })) return
        const release = guard.acquire('reloading')
        if (!release) return
        try { await imported() } catch {} finally { release() }
      }}>重试读取规则</button></p>}
    <div role="tabpanel" id={'policies-panel-' + tab} aria-labelledby={'policies-tab-' + tab}>
      {tab === 'overview' && <CustomerPolicyOverview useResource={useResource} refreshKey={refreshKey}
        onOpenCustomerConfig={() => go('customer')} />}
      {tab === 'customer' && <CustomerPolicyPanel key={target.nonce} useResource={useResource} api={api} guard={guard} pageBusy={editingBlocked} refreshKey={refreshKey}
        initialTarget={target} editorRefreshKey={editorRefreshKey} types={typesResource.value ?? []} onReloadTypes={typesResource.refresh}
        onOpenFreightTab={async seed => { if (await guard.guardPolicyAction('打开客户商品运费')) { setFreightSeed(seed); setTab('freight') } }} />}
      {tab === 'general' && <GeneralRegion {...(GeneralRegion === 'fieldset'
        ? { className: 'rg-tier-fieldset', disabled: editingBlocked } : { inert: editingBlocked ? '' : undefined })}>
        <GeneralPolicyPanel useResource={useResource} api={guardedApi} sessionFetch={sessionFetch} refreshKey={refreshKey} guard={guard} importReadBlocked={readBlocked}
        onOpenCustomerPolicy={async (product, options) => { if (!await guard.guardPolicyAction('按客户配置')) return
          setTarget(current => ({ customer: options?.clearCustomer ? null : current.customer, product, nonce: current.nonce + 1 })); setTab('customer') }} />
      </GeneralRegion>}
      {tab === 'freight' && <FreightManagement api={api} sessionFetch={sessionFetch} embedded guard={guard} pageBusy={editingBlocked} initialFilters={freightSeed} refreshKey={editorRefreshKey}
        useResource={(path, key = 0, timeout, options) => useResource(path, key + refreshKey, timeout, options)} />}
    </div>
    {typesOpen && <Modal title="返利种类管理" busy={busy} onClose={() => { if (!busy) { setTypesOpen(false); typesResource.refresh() } }}
      footer={<button type="button" className="button secondary" disabled={busy} onClick={() => { setTypesOpen(false); typesResource.refresh() }}>返回规则页</button>}>
      <RebateTypesPanel useResource={useResource} api={guardedApi} typesResource={typesResource} setNotice={setNotice} /></Modal>}
    <p className="rg-note">当前共有 {typesResource.value?.length ?? 0} 种返利种类。</p>
  </div>
}
