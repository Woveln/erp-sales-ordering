import { useMemo, useRef, useState } from 'react'
import { EmptyState, LoadError, Modal } from './rebate-gift-rules.jsx'
import { SearchField } from './ui.jsx'
import {
  POLICY_OVERVIEW_PATH, POLICY_STATE_LABELS, customerCode, customerIdText, filterPolicyCustomers,
  giftProductLabel, giftTierBusinessTypes, giftTierBuyText, giftTierGiftProductCode,
  giftTierGiftProductLabel, giftTierGiftUnit, giftTierModeText, normalizePolicyOverview,
  policyState, productCode, quantityText, rebateProductLabel, rebateTypeLabel, rebateUnitLabel,
  rebateValueLabel, ruleDateRange, shanghaiToday, sortGiftTiers, summarizeGifts, summarizeRebates,
} from './customer-policy-overview.js'
import { POLICY_ACCESS } from './session-refresh.js'
import './customer-policy-overview.css'

const STATE_CLASS = {
  active: 'approved',
  upcoming: 'pending',
  expired: 'returned',
  disabled: 'cancelled',
}

function LifecycleBadge({ rule, today }) {
  const state = policyState(rule, today)
  return <span className={'badge ' + (STATE_CLASS[state] ?? 'cancelled')}>
    {POLICY_STATE_LABELS[state] ?? '—'}
  </span>
}

function PolicySummaryBadges({ states, invalidCount = 0 }) {
  if (!states.length && !invalidCount) return null
  return <div className="policy-overview-summary-badges">
    {states.map(item => <span key={item.state} className={'badge ' + (STATE_CLASS[item.state] ?? 'cancelled')}>
      {item.label} {item.count}
    </span>)}
    {invalidCount > 0 && <span className="badge returned policy-overview-invalid-badge">
      {'搭赠档位异常 ' + invalidCount + ' 条'}
    </span>}
  </div>
}

function SummaryCell({ kind, rules, today }) {
  const summary = kind === 'gift' ? summarizeGifts(rules, today) : summarizeRebates(rules, today)
  if (!summary.count) return <span className="policy-overview-unset">未设置</span>
  return <div className="policy-overview-summary">
    <PolicySummaryBadges states={summary.states}
      invalidCount={kind === 'gift' ? summary.invalidCount : 0} />
    <span className="policy-overview-summary-text">{summary.preview}</span>
  </div>
}

function CustomerMeta({ customer }) {
  const parts = []
  if (customerCode(customer)) parts.push('编码 ' + customerCode(customer))
  if (customerIdText(customer)) parts.push('ID ' + customerIdText(customer))
  return parts.length ? <small>{parts.join(' · ')}</small> : null
}

function RebateDetailTable({ rules, today }) {
  if (!rules.length) return <p className="rg-note">未设置返利规则。</p>
  return <div className="table-scroll" tabIndex={0} role="region" aria-label="客户返利规则详情">
    <table className="rg-table policy-overview-detail-table">
      <thead>
        <tr>
          <th scope="col">商品与范围</th>
          <th scope="col">返利种类</th>
          <th scope="col">计量口径</th>
          <th scope="col">返利</th>
          <th scope="col">有效期</th>
          <th scope="col">状态</th>
        </tr>
      </thead>
      <tbody>
        {rules.map((rule, index) => <tr key={'rebate-' + (rule.id ?? index)}>
          <td>
            <span className="rg-name">{rebateProductLabel(rule)}</span>
            {rule.scope !== 'customer_all' && productCode(rule) && <small>{productCode(rule)}</small>}
          </td>
          <td>{rebateTypeLabel(rule)}</td>
          <td>{rebateUnitLabel(rule)}</td>
          <td>{rebateValueLabel(rule)}</td>
          <td>{ruleDateRange(rule)}</td>
          <td><LifecycleBadge rule={rule} today={today} /></td>
        </tr>)}
      </tbody>
    </table>
  </div>
}

function GiftTierTable({ rule, tiers }) {
  if (!tiers.length) return <p className="rg-note">规则未包含搭赠档位。</p>
  return <div className="table-scroll" tabIndex={0} role="region" aria-label={giftProductLabel(rule) + '搭赠档位'}>
    <table className="rg-table policy-overview-detail-table policy-overview-tier-table">
      <thead>
        <tr>
          <th scope="col">档位</th>
          <th scope="col">购买条件</th>
          <th scope="col">赠送内容</th>
          <th scope="col">业务类型</th>
          <th scope="col">赠送方式</th>
        </tr>
      </thead>
      <tbody>
        {tiers.map((tier, index) => {
          const giftCode = giftTierGiftProductCode(tier, rule)
          return <tr key={'tier-' + (tier.label ?? index) + '-' + index}>
            <td>
              <span className="rg-name">{tier.label || '档位 ' + (index + 1)}</span>
              {tier.label && <small>档位 {index + 1}</small>}
            </td>
            <td>{giftTierBuyText(tier)}</td>
            <td>
              <span>{giftTierGiftProductLabel(tier, rule)}</span>
              <small>{[
                giftCode ? '编码 ' + giftCode : '',
                quantityText(tier.gift_quantity) + ' ' + giftTierGiftUnit(tier),
              ].filter(Boolean).join(' · ')}</small>
            </td>
            <td>{giftTierBusinessTypes(tier)}</td>
            <td>{giftTierModeText(tier)}</td>
          </tr>
        })}
      </tbody>
    </table>
  </div>
}

function GiftRuleDetail({ rule, today }) {
  const invalid = rule.tiers_invalid === true
  const blocked = rule.no_auto_gift === true
  const tiers = invalid || blocked ? [] : sortGiftTiers(rule.tiers)
  const code = productCode(rule)
  return <article className="policy-overview-gift-rule">
    <header className="policy-overview-gift-head">
      <div>
        <h4>{giftProductLabel(rule)}</h4>
        {code && <small>商品编码 {code}</small>}
      </div>
      <div className="policy-overview-gift-badges">
        {invalid && <span className="badge returned">搭赠档位异常</span>}
        <LifecycleBadge rule={rule} today={today} />
      </div>
    </header>
    <div className="policy-overview-gift-meta">
      <span>有效期：{ruleDateRange(rule)}</span>
      {invalid
        ? <span>原阻断设置：{blocked ? '不自动搭赠' : '未开启'}</span>
        : <span>{blocked ? '设置：不自动搭赠' : tiers.length ? '赠送安排：按 ' + tiers.length + ' 个档位赠送' : '设置：未设置档位'}</span>}
    </div>
    {invalid && <p className="inline-alert error policy-overview-gift-warning" role="status">
      搭赠档位异常，需核对：该规则的档位内容异常，已隐藏档位及赠送承诺；原阻断设置照常保留显示，请联系管理员在「按客户配置」核对、重新保存或修复该规则。
    </p>}
    {!invalid && (blocked
      ? <p className="rg-note">有效期间内，该客户购买此商品不自动搭赠；停用、未生效或过期后恢复通用搭赠。</p>
      : tiers.length ? <GiftTierTable rule={rule} tiers={tiers} />
        : <p className="rg-note">规则未包含搭赠档位。</p>)}
  </article>
}

export function PolicyOverviewDetailDialog({ customer, today = shanghaiToday(), onClose = () => {} }) {
  const code = customerCode(customer)
  const id = customerIdText(customer)
  const rebateSummary = summarizeRebates(customer.rebate_rules, today)
  const giftSummary = summarizeGifts(customer.gift_rules, today)
  const description = [
    customer.label,
    code ? '编码 ' + code : '',
    id ? 'ID ' + id : '',
  ].filter(Boolean).join(' · ')
  return <Modal title="客户政策详情" description={description || undefined} onClose={onClose}
    className="policy-overview-detail-dialog"
    footer={<button type="button" className="button secondary" onClick={onClose}>关闭</button>}>
    <div className="policy-overview-detail-summary">
      <div>
        <span className="policy-overview-detail-label">返利规则</span>
        <strong>{rebateSummary.count} 条</strong>
        <PolicySummaryBadges states={rebateSummary.states} />
      </div>
      <div>
        <span className="policy-overview-detail-label">搭赠规则</span>
        <strong>{giftSummary.count} 条</strong>
        <PolicySummaryBadges states={giftSummary.states} invalidCount={giftSummary.invalidCount} />
      </div>
    </div>
    <section className="policy-overview-detail-section" aria-label="返利规则">
      <div className="policy-overview-section-head">
        <h3>返利</h3>
        <p className="rg-note">按客户、商品与返利种类列示；定额按商品主单位精确换算，比例按分摊整单优惠后成交额计算。</p>
      </div>
      <RebateDetailTable rules={customer.rebate_rules} today={today} />
    </section>
    <section className="policy-overview-detail-section" aria-label="搭赠规则">
      <div className="policy-overview-section-head">
        <h3>搭赠</h3>
        <p className="rg-note">档位按商品主单位合量判断，赠品按赠品自身主单位生成；拆分档位分别显示各段业务类型。</p>
      </div>
      {customer.gift_rules.length
        ? customer.gift_rules.map((rule, index) =>
          <GiftRuleDetail key={'gift-' + (rule.id ?? index)} rule={rule} today={today} />)
        : <p className="rg-note">未设置搭赠规则。</p>}
    </section>
  </Modal>
}

export function CustomerPolicyOverview({ useResource, refreshKey = 0, sessionFetch, initialQuery = '', onOpenCustomerConfig = null }) {
  const resource = useResource(POLICY_OVERVIEW_PATH, refreshKey)
  const [query, setQuery] = useState(initialQuery)
  const [selectedKey, setSelectedKey] = useState(null)
  const [checked, setChecked] = useState([])
  const [deleting, setDeleting] = useState(false)
  const [kinds, setKinds] = useState(['rebate', 'gift'])
  const [preview, setPreview] = useState(null)
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)
  const lock = useRef(false)
  async function run(action) {
    if (lock.current) return
    lock.current = true
    setBusy(true)
    setMessage('')
    try {
      const response = await sessionFetch('/admin/rules/bulk', { method: 'POST', ...POLICY_ACCESS,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ action, customer_ids: checked, kinds, ...(action === 'delete' ? { expected: preview.rules } : {}) }) })
      const data = await response.json()
      if (!response.ok) throw new Error(data.error || data.message || '操作失败')
      if (action === 'preview') setPreview(data)
      else {
        setMessage('已删除 ' + data.changed + ' 条客户专属规则。')
        setChecked([])
        setDeleting(false)
        setPreview(null)
        resource.refresh()
      }
    } catch (error) { setMessage(error.message); setPreview(null) }
    finally { lock.current = false; setBusy(false) }
  }
  const today = shanghaiToday()
  const parsed = useMemo(() => normalizePolicyOverview(resource.value), [resource.value])
  const customers = parsed.error ? [] : parsed.customers
  const filtered = useMemo(() => filterPolicyCustomers(customers, query, today), [customers, query, today])

  if (resource.error) return <LoadError message={resource.error} onRetry={resource.refresh} />
  if (resource.value === null || resource.value === undefined) {
    return <section className="card card-body">
      <p className="rg-loading" role="status">正在读取客户政策总览…</p>
    </section>
  }
  if (parsed.error) return <LoadError message={parsed.error} onRetry={resource.refresh} />

  const selected = customers.find(customer => customer.key === selectedKey) ?? null
  const searching = Boolean(String(query).trim())
  const open = (event, key) => {
    event.stopPropagation()
    setSelectedKey(key)
  }

  return <div className="column policy-overview">
    <section className="card">
      <div className="card-title spread">
        <div>
          <h2>客户政策总览</h2>
          <p>按客户汇总已设置的返利与搭赠；仅运费不列入，规则状态按北京时间判断。</p>
        </div>
        <div className="rg-form-action">
          <span role="status">已选 {checked.length} 个客户（含筛选外选择）</span>
          <button type="button" className="button secondary" disabled={!checked.length || busy} onClick={() => setChecked([])}>清空选择</button>
          <button type="button" className="button danger" disabled={!sessionFetch || !checked.length || checked.length > 500 || busy}
            onClick={() => { setDeleting(true); setPreview(null); setMessage('') }}>批量删除</button>
          <button type="button" className="button secondary" onClick={resource.refresh}>刷新</button>
        </div>
      </div>
    </section>
    {message && !deleting && <p role="status">{message}</p>}
    <section className="card filter-card">
      <div className="filter-panel">
        <div className="policy-overview-search-row">
          <SearchField id="policy-overview-search" label="搜索客户与政策" value={query} onChange={setQuery}
            placeholder="客户名称、编码、商品或返利种类"
            tip="可输入客户名称、编码、ID、商品名称或编码、返利种类、赠品、业务类型或异常标记；多个关键字用空格分隔。" />
          {searching && <button type="button" className="text-button" onClick={() => setQuery('')}>清除搜索</button>}
        </div>
        <div className="rg-result">
          <p className="result-summary" role="status">
            {searching ? '筛选结果' : '客户总数'} <strong>{filtered.length}</strong>{searching ? <> · 全部 <strong>{customers.length}</strong></> : null}
          </p>
        </div>
      </div>
    </section>
    {!customers.length
      ? <section className="card">
        <EmptyState title="暂无客户返利或搭赠规则"
          hint="客户专属返利或搭赠保存后会显示在这里；仅设置运费的客户不列入。"
          actionLabel={onOpenCustomerConfig ? '按客户配置' : undefined} onAction={onOpenCustomerConfig || undefined} />
      </section>
      : !filtered.length
        ? <section className="card">
          <EmptyState title="没有匹配的客户" hint="换一个客户名称、编码、商品或政策关键字。"
            actionLabel="清除搜索" onAction={() => setQuery('')} />
        </section>
        : <section className="card">
          <div className="table-scroll" tabIndex={0} role="region" aria-label="客户政策列表">
            <table className="rg-table policy-overview-table">
              <thead>
                <tr>
                  <th scope="col"><input type="checkbox" aria-label="选择当前筛选结果" disabled={busy || filtered.length > 500}
                    checked={filtered.length > 0 && filtered.every(c => checked.includes(Number(c.customer_id ?? c.id)))}
                    onChange={event => setChecked(event.target.checked ? filtered.map(c => Number(c.customer_id ?? c.id)) : [])} /> 客户</th>
                  <th scope="col">返利摘要</th>
                  <th scope="col">搭赠摘要</th>
                  <th scope="col">详情</th>
                </tr>
              </thead>
              <tbody>
                {filtered.map(customer => <tr key={customer.key} className="policy-overview-row"
                  onClick={() => setSelectedKey(customer.key)}>
                  <td>
                    <input type="checkbox" aria-label={'选择客户' + customer.label} disabled={busy}
                      checked={checked.includes(Number(customer.customer_id ?? customer.id))}
                      onClick={event => event.stopPropagation()}
                      onChange={event => { const id = Number(customer.customer_id ?? customer.id); setChecked(current => event.target.checked ? [...current, id] : current.filter(value => value !== id)) }} />
                    <button type="button" className="policy-overview-customer"
                      aria-label={'查看' + customer.label + '的返利与搭赠详情'}
                      onClick={event => open(event, customer.key)}>{customer.label}</button>
                    <CustomerMeta customer={customer} />
                  </td>
                  <td><SummaryCell kind="rebate" rules={customer.rebate_rules} today={today} /></td>
                  <td><SummaryCell kind="gift" rules={customer.gift_rules} today={today} /></td>
                  <td className="rg-actions-cell"><span className="policy-overview-open" aria-hidden="true">查看详情</span></td>
                </tr>)}
              </tbody>
            </table>
          </div>
        </section>}
    {checked.length > 500 && <p role="alert">一次最多选择 500 个客户，请减少选择。</p>}
    {deleting && <Modal title="批量删除客户规则" onClose={() => { if (!busy) setDeleting(false) }}
      footer={<><button type="button" className="button secondary" disabled={busy} onClick={() => setDeleting(false)}>取消</button>
        <button type="button" className="button danger" disabled={busy || !kinds.length || (preview && !preview.changed)}
          onClick={() => run(preview ? 'delete' : 'preview')}>{busy ? '正在处理…' : preview ? '确认永久删除' : '预览删除条数'}</button></>}>
      <p>已选 {checked.length} 个客户，将删除其全部对应类型的客户专属规则，包含启用、停用与过期规则。</p>
      {[['rebate', '删除返利'], ['gift', '删除搭赠']].map(([kind, label]) => <label className="check-field" key={kind}>
        <input type="checkbox" checked={kinds.includes(kind)} disabled={busy}
          onChange={event => { setKinds(current => event.target.checked ? [...current, kind] : current.filter(value => value !== kind)); setPreview(null) }} />{label}</label>)}
      {!kinds.length && <p role="alert">请至少选择一类规则。</p>}
      {preview && <p role="status">实际匹配返利 {preview.counts.rebate} 条、搭赠 {preview.counts.gift} 条，共 {preview.changed} 条。{!preview.changed && '无匹配规则，请调整客户或类型。'}</p>}
      <p>删除不可撤销，后续试算按剩余规则及通用、类别设置计算。历史订单快照保留。默认赠品、运费和其他客户数据各自按原设置使用。</p>
      {message && <p className="inline-alert error" role="alert">{message}</p>}
    </Modal>}
    {selected && <PolicyOverviewDetailDialog customer={selected} today={today}
      onClose={() => setSelectedKey(null)} />}
  </div>
}
