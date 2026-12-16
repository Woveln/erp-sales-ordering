import { Fragment, useId, useState } from 'react'
import { giftTierLine, rebateRateText, unitDisplay } from './rule-units.js'

const scopes = {
  category: '客户类别', customer_all: '客户全部商品', customer_product: '客户指定商品',
  all: '所有客户', customer: '指定客户',
}
const actions = { create: '新增', overwrite: '覆盖', unchanged: '未变' }
const pageSize = 20

function ArchiveName({ match, fallback }) {
  return match ? <>{match.name}{match.code && <span className="muted">（{match.code}）</span>}</>
    : fallback != null ? `档案 ID ${fallback}` : '—'
}

function ReviewPage({ items, label, children }) {
  const [page, setPage] = useState(0)
  const last = Math.max(0, Math.ceil(items.length / pageSize) - 1)
  const current = Math.min(page, last)
  return <>
    {children(items.slice(current * pageSize, (current + 1) * pageSize))}
    {last > 0 && <div className="policy-import-pager" role="group" aria-label={`${label}翻页`}>
      <button className="button secondary" type="button" disabled={current === 0} onClick={() => setPage(current - 1)}>上一页</button>
      <span className="muted" role="status">第 {current + 1} / {last + 1} 页</span>
      <button className="button secondary" type="button" disabled={current === last} onClick={() => setPage(current + 1)}>下一页</button>
    </div>}
  </>
}

export function PolicyImportIssues({ issues, pasted = false, excel = false }) {
  if (!issues.length) return null
  return <section className="policy-import-review-section">
    <h3>需要修正的内容（{issues.length} 项）</h3>
    <p className="muted">{excel === null ? '行号按原文件计算，包含表头；请按提示的列名定位。' : excel ? '行号按 Excel「导入表」计算，包含第 1 行表头与空行；按提示的列名定位。' : '行号按 CSV 原文件计算，包含表头。'}修正后请{pasted && excel === false ? '更新 CSV 内容并预检' : '重新选择文件并预检'}。</p>
    <ReviewPage items={issues} label="修正问题">{page => <ul className="policy-import-issues">
      {page.map((issue, index) => <li key={index}>
        <strong>{issue.line == null ? '整个文件' : `第 ${issue.line} 行`}</strong>
        {issue.field && <span>{issue.field}{excel ? '列' : ''}</span>}
        <p>{issue.message}</p>
      </li>)}
    </ul>}</ReviewPage>
  </section>
}

export function PolicyImportCounts({ result, unit }) {
  return <dl className="policy-import-counts">
    {[['合计', 'count'], ['新增', 'created'], ['覆盖', 'overwritten'], ['未变', 'unchanged']].map(([label, key]) =>
      <div key={key}><dt>{label}</dt><dd>{result[key]} {unit}</dd></div>)}
  </dl>
}

function TierList({ title, tiers, gifts }) {
  return <div className="policy-import-tier-list">
    <h4>{title}（{tiers.length} 档）</h4>
    {tiers.length === 0 ? <p className="muted">无档位</p> : <ul>
      {tiers.map((tier, index) => {
        const gift = tier.gift_product?.id === tier.gift_product_id ? tier.gift_product : gifts.get(tier.gift_product_id)
        return <li key={index}>
          <strong>{tier.label}</strong>
          <p>买入 {tier.buy_quantity}，赠 {gift ? <ArchiveName match={gift} /> : `档案未找到（ID ${tier.gift_product_id}）`} × {tier.gift_quantity}</p>
          <p className="muted">{tier.repeat ? '每满门槛赠一次' : '达标只赠一次'}{tier.max_uses != null && `，每单最多 ${tier.max_uses} 次`}
            {tier.buy_unit_id != null && `，买入单位 ID ${tier.buy_unit_id}`}
            {tier.gift_unit_id != null && `，赠品单位 ID ${tier.gift_unit_id}`}</p>
        </li>
      })}
    </ul>}
  </div>
}

function RuleState({ title, state }) {
  return <div>
    <h4>{title}</h4>
    {state ? <dl>
      <div><dt>启停状态</dt><dd>{state.enabled ? '启用' : '停用'}</dd></div>
      <div><dt>生效日</dt><dd>{state.starts_on ?? '不限'}</dd></div>
      <div><dt>截止日</dt><dd>{state.ends_on ?? '不限'}</dd></div>
    </dl> : <p className="muted">无现有规则</p>}
  </div>
}

function ImpactList({ impacts, rows, isGift, partial }) {
  if (!impacts.length) return null
  const rowsByLine = new Map(rows.map(row => [row.line, row]))
  const gifts = new Map(rows.flatMap(({ product, gift_product }) =>
    [product, gift_product].filter(Boolean).map(match => [match.id, match])))
  return <section className="policy-import-review-section">
    <h3>规则变更明细</h3>
    <ReviewPage items={impacts} label="规则变更">{page => <ul className="policy-import-review-list">
      {page.map((impact, index) => {
        const row = rowsByLine.get(impact.lines[0])
        const fields = row?.fields ?? {}
        return <li key={index}>
          <div className="policy-import-review-line">
            <strong className={`policy-import-action policy-import-action-${impact.action}`}>{actions[impact.action]}</strong>
            <strong>{scopes[impact.scope]}</strong>
            <span className="muted">CSV {impact.lines.join('、')} 行</span>
          </div>
          <dl className="policy-import-coordinate">
            {impact.category && <div><dt>客户类别</dt><dd>{impact.category}</dd></div>}
            {impact.customer_id != null && <div><dt>客户</dt><dd><ArchiveName match={row?.customer} fallback={impact.customer_id} /></dd></div>}
            {impact.product_id != null && <div><dt>销售商品</dt><dd><ArchiveName match={row?.product} fallback={impact.product_id} /></dd></div>}
            {!isGift && fields['返利种类'] && <div><dt>返利</dt><dd>{fields['返利种类']} · {fields['返利方式']} · {fields['返利值']}</dd></div>}
            {isGift && fields['自动搭赠安排'] && <div><dt>自动搭赠</dt><dd>{fields['自动搭赠安排']}</dd></div>}
          </dl>
          {impact.new_state && <div className="policy-import-state-compare" role="group" aria-label="启停与有效期对照">
            <RuleState title="现有规则" state={impact.old_state} />
            <RuleState title="文件规则" state={impact.new_state} />
          </div>}
          {impact.replaces_entire_group && <p className="policy-import-overwrite">
            {partial ? '该坐标的覆盖将整组替换旧档位。' : '确认后整组替换旧档位。'}文件中缺少的旧档位也会移除。
          </p>}
          {isGift && (impact.old_tiers.length > 0 || impact.new_tiers.length > 0) && <details className="policy-import-details">
            <summary>{impact.replaces_entire_group ? '核对旧档位与文件档位' : '查看搭赠档位'}</summary>
            <div className="policy-import-tier-compare">
              <TierList title="现有档位" tiers={impact.old_tiers} gifts={gifts} />
              <TierList title="文件档位" tiers={impact.new_tiers} gifts={gifts} />
            </div>
          </details>}
        </li>
      })}
    </ul>}</ReviewPage>
  </section>
}

function MatchedRows({ rows }) {
  if (!rows.length) return null
  return <details className="policy-import-details">
    <summary>逐行核对客户、商品和赠品（{rows.length} 行）</summary>
    <div className="policy-import-matches">
      <ReviewPage items={rows} label="档案匹配">{page => <ul className="policy-import-review-list">
        {page.map(row => <li key={row.line}>
          <strong>第 {row.line} 行</strong>
          <dl className="policy-import-coordinate">
            <div><dt>客户</dt><dd><ArchiveName match={row.customer} /></dd></div>
            <div><dt>销售商品</dt><dd><ArchiveName match={row.product} /></dd></div>
            {('赠品商品编号' in row.fields || row.gift_product) &&
              <div><dt>赠品</dt><dd><ArchiveName match={row.gift_product} /></dd></div>}
          </dl>
        </li>)}
      </ul>}</ReviewPage>
    </div>
  </details>
}

export function PolicyImportReview({ preview, unit }) {
  const failed = preview.issues.length > 0
  return <>
    <p className={`inline-alert ${failed ? 'error' : ''}`} role={failed ? 'alert' : 'status'}>
      {failed ? '发现需要修正的内容，整批禁止确认。以下影响统计仅供核对。'
        : preview.preview_token ? `已预检 ${preview.row_count} 行，请核对本批规则范围和变更。`
          : '服务未返回确认凭证，请重新预检。'}
    </p>
    <PolicyImportIssues issues={preview.issues} />
    <PolicyImportCounts result={preview} unit={unit} />
    <ImpactList impacts={preview.impacts} rows={preview.rows} isGift={unit === '组'} partial={failed} />
    <MatchedRows rows={preview.rows} />
  </>
}

function ChangeValue({ label, value }) {
  if (value == null) return null
  return <div><strong>{label}</strong>{Array.isArray(value)
    ? <ul>{value.map((line, index) => <li key={index}>{line}</li>)}</ul>
    : <>　{value}</>}</div>
}

function CustomerPolicyImportRow({ row }) {
  const [expanded, setExpanded] = useState(false)
  const detailsId = useId()
  const { line, customer, product, unit, rebate, gift, freight, policyScopes, giftTargetChange, replacesWithSameProduct,
    actions: rowActions, issues, details } = row
  return <>
    <tr>
      <th scope="row" className="policy-import-line">{line}</th>
      <td>{customer || '—'}</td>
      <td>{product || '—'}</td>
      <td>{unit || '—'}</td>
      <td><PolicyScope text={policyScopes.rebate} />{rebate || '—'}</td>
      <td><PolicyScope text={policyScopes.gift} />{gift || '—'}
        {giftTargetChange && <div className="policy-import-target-change">
          <div>原赠品：{giftTargetChange.before}</div><div>新赠品：{giftTargetChange.after}</div>
        </div>}
        {replacesWithSameProduct && <strong className="policy-import-overwrite">异品将替换为同品</strong>}
      </td>
      <td><PolicyScope text={policyScopes.freight} />{freight || '—'}</td>
      <td>
        <div className="policy-import-row-actions">
          {issues.length > 0 && <strong className="policy-import-overwrite">需修正</strong>}
          {rowActions.map(action => <span key={action} className={`policy-import-action policy-import-action-${action}`}>{actions[action]}</span>)}
          {!issues.length && !rowActions.length && <span className="muted">待核对</span>}
          {details.length > 0 && <button type="button" className="text-button"
            aria-label={`第 ${line} 行变更详情`} aria-expanded={expanded} aria-controls={expanded ? detailsId : undefined}
            onClick={() => setExpanded(!expanded)}>{expanded ? '收起' : '详情'}</button>}
        </div>
        {issues.length > 0 && <ul className="policy-import-row-issues">
          {issues.map((issue, index) => <li key={index}>{issue.field && <strong>{issue.field}　</strong>}{issue.message}</li>)}
        </ul>}
      </td>
    </tr>
    {expanded && <tr id={detailsId} className="policy-import-row-detail"><td colSpan={8}>
      <dl>{details.map((detail, index) => <Fragment key={index}>
        <dt>{detail.label}</dt>
        <dd><ChangeValue label="现有值" value={detail.before} />
          <ChangeValue label="导入后" value={detail.after} />
          {detail.note && <p className="muted">{detail.note}</p>}</dd>
      </Fragment>)}</dl>
    </td></tr>}
  </>
}

function PolicyScope({ text }) {
  return text ? <small className="policy-import-scope muted">{text}</small> : null
}

function archiveLabel(match, name, code) {
  if (match) return match.code ? `${match.name}（${match.code}）` : match.name
  return [name, code].filter(Boolean).join(' · ')
}

const yuan = cents => Number.isInteger(cents) ? `¥${(cents / 100).toFixed(2)}` : '—'
const days = state => `${state.enabled ? '启用' : '停用'} · ${state.starts_on ?? '不限'} 至 ${state.ends_on ?? '不限'}`
const unitEntry = unit => unit?.id != null ? [{ unit_id: unit.id, name: unit.name }] : []

function giftTierText(tier, product, units) {
  const buyUnits = tier.buy_unit_name ? unitEntry({ id: tier.buy_unit_id, name: tier.buy_unit_name }) : units.get(product?.id)
  const giftUnits = tier.gift_unit_name ? unitEntry({ id: tier.gift_unit_id, name: tier.gift_unit_name }) : units.get(tier.gift_product_id)
  const target = ' · ' + giftArchiveText(tier, product)
  const split = Array.isArray(tier.split) && tier.split.length
    ? ' · 拆分 ' + tier.split.map(segment => `${segment.quantity}×${segment.business_type}`).join('、')
    : ''
  return giftTierLine(tier, buyUnits, giftUnits) + target + split
}

function giftArchiveText(tier, product) {
  return archiveLabel(tier.gift_product ?? (tier.gift_product_id === product?.id ? product : null)) ||
    `赠品 ID ${tier.gift_product_id}`
}

function giftTargetText(tier, product, units) {
  const giftUnit = tier.gift_unit_name || unitDisplay(units.get(tier.gift_product_id), tier.gift_unit_id) || '默认单位'
  return `${giftArchiveText(tier, product)} · ${giftUnit}`
}

function giftStateText(state, tiers, product, units) {
  if (!state) return '无现有规则'
  if (state.no_auto_gift) return [`不自动搭赠 · ${days(state)}`]
  return [days(state), ...tiers.map(tier => {
    const repeat = tier.repeat ? `循环赠${tier.max_uses == null ? '，不限次数' : `，每单最多 ${tier.max_uses} 次`}` : '达标赠一次'
    const split = tier.split?.length ? ' · 拆分 ' + tier.split.map(segment => `${segment.quantity}×${segment.business_type}`).join('、') : ''
    return `${tier.label} · ${giftTierText(tier, product, units)} · ${repeat}${split}` +
      (tier.buy_unit_id == null ? ' · 全部买入单位' : '') + (tier.gift_unit_id == null ? ' · 默认赠品单位' : '')
  })]
}

function splitFieldsText(fields) {
  const firstQuantity = fields['拆分1数量']
  const firstType = fields['拆分1业务类型']
  const secondQuantity = fields['拆分2数量']
  const secondType = fields['拆分2业务类型']
  if (!firstQuantity && !firstType && !secondQuantity && !secondType) return ''
  const first = [firstQuantity, firstType].filter(Boolean).join('×') || '—'
  const second = [secondQuantity, secondType].filter(Boolean).join('×')
  return ` · 拆分 ${[first, second].filter(Boolean).join('、')}`
}

export function combinedReviewRows(preview, excel = false) {
  const units = new Map(), impacts = new Map(), issues = new Map()
  const add = (map, key, values) => {
    const existing = map.get(key)
    if (existing) existing.push(...values)
    else map.set(key, values)
  }
  for (const row of preview.rows) {
    add(units, row.product?.id, unitEntry(row.sale_unit))
    add(units, row.gift_product?.id ?? row.product?.id, unitEntry(row.gift_unit))
  }
  for (const impact of preview.impacts) {
    for (const line of impact.lines) add(impacts, line, [impact])
  }
  for (const issue of preview.issues) add(issues, issue.line, [issue])
  return preview.rows.map(row => {
    const fields = row.fields
    const changes = impacts.get(row.line) ?? []
    const detail = []
    const policyScopes = {}
    let giftTargetChange = null
    let replacesWithSameProduct = false
    const unit = row.sale_unit?.name || fields['销售单位']
    const type = fields['返利种类'] || '正常返利'
    const cells = {
      rebate: fields['定额返利（元）'] ? `${fields['定额返利（元）']} 元`
        : fields['返利比例（%）'] ? `${fields['返利比例（%）']}%` : '',
      gift: fields['搭赠买入量'] || fields['搭赠赠送量']
        ? `买 ${fields['搭赠买入量'] || '—'} 送 ${fields['搭赠赠送量'] || '—'} ${row.gift_unit?.name || fields['赠品单位'] || ''}`.trim()
        : fields['自动搭赠安排'],
      freight: fields['每单位运费（元）'] && `${fields['每单位运费（元）']} 元`,
    }
    for (const change of changes) {
      const { old_state: before, new_state: after } = change
      const scope = scopes[change.scope] ?? ''
      const lines = change.lines.length > 1 ? `涉及 ${excel ? 'Excel「导入表」' : 'CSV'} 第 ${change.lines.join('、')} 行。` : ''
      if (change.kind === 'rebate') {
        const rebateUnit = change.unit_id != null ? unit : ''
        const rate = rebateRateText(after, rebateUnit)
        const previous = rebateRateText(before, rebateUnit)
        cells.rebate = before && previous !== rate ? `${previous} → ${rate}` : rate
        const describe = state => state ? `${rebateRateText(state, rebateUnit)} · ${days(state)}` : '无现有规则'
        policyScopes.rebate = [scope, change.category, type,
          change.scope === 'customer_product' && change.unit_id == null && '全部单位'].filter(Boolean).join(' · ')
        detail.push({ label: `返利 · ${type}`, before: describe(before), after: describe(after),
          note: [scope, change.category, change.scope === 'customer_product' && (rebateUnit || '全部单位')].filter(Boolean).join(' · ') })
      } else if (change.kind === 'gift') {
        const matchesTier = tier => (tier.buy_unit_id ?? null) === (row.sale_unit?.id ?? null) &&
          tier.buy_quantity === Number(fields['搭赠买入量'])
        const tier = change.new_tiers.find(matchesTier)
        const previous = change.old_tiers.find(matchesTier)
        policyScopes.gift = scope
        if (after?.no_auto_gift) cells.gift = '不自动搭赠'
        else if (tier) {
          cells.gift = giftTierText(tier, row.product, units)
          const productChanged = previous && previous.gift_product_id !== tier.gift_product_id
          if (previous && (productChanged || (previous.gift_unit_id ?? null) !== (tier.gift_unit_id ?? null))) {
            giftTargetChange = { before: giftTargetText(previous, row.product, units),
              after: giftTargetText(tier, row.product, units) }
            replacesWithSameProduct = productChanged && tier.gift_product_id === change.product_id
          } else if (tier.gift_unit_id == null) {
            cells.gift += ' · 默认单位'
          }
        }
        if (!after?.no_auto_gift && !tier?.split?.length) cells.gift += splitFieldsText(fields)
        detail.push({ label: '搭赠', before: giftStateText(before, change.old_tiers, row.product, units),
          after: giftStateText(after, change.new_tiers, row.product, units),
          note: `${scope} · ${change.replaces_entire_group ? '作用于整个搭赠组。' : '按单位与买入量合并，保留未涉及档位。'}${lines}` })
      } else if (change.kind === 'freight') {
        cells.freight = yuan(after?.unit_cents)
        policyScopes.freight = `${unit || '销售单位'}（${after?.unit_id ?? '待核对'}）`
        detail.push({ label: '每单位运费', before: before ? yuan(before.unit_cents) : '无现有规则',
          after: cells.freight, note: `仅适用${policyScopes.freight}。${lines}` })
      }
    }
    const actions = [...new Set(changes.map(change => change.action))]
    return { line: row.line, unit, actions, issues: issues.get(row.line) ?? [], details: detail,
      policyScopes, giftTargetChange, replacesWithSameProduct, ...cells,
      customer: archiveLabel(row.customer, fields['客户名称'], fields['客户编号']) ||
        (fields['客户类别'] ? `类别 · ${fields['客户类别']}` : fields['搭赠适用范围'] === '所有客户' ? '所有客户' : ''),
      product: archiveLabel(row.product, fields['销售商品名称'], fields['销售商品编号']) ||
        (['客户全部商品', '客户类别'].includes(fields['返利适用范围']) ? '全部商品' : '') }
  })
}

export function CustomerPolicyImportReview({ preview, excel = false, rows = combinedReviewRows(preview, excel), overwriteChanged = false }) {
  const { row_count: rowCount, issues } = preview
  const displayed = new Set(rows.map(row => row.line))
  const ready = !!preview.preview_token
  return <>
    <p className={`inline-alert ${issues.length ? 'error' : ''}`} role={issues.length ? 'alert' : 'status'}>
      {overwriteChanged ? '覆盖选项已变更，请重新预检。'
        : issues.length ? `发现 ${issues.length} 项问题，修正后请重新预检。当前整批不可确认。`
          : ready ? `已预检 ${rowCount} 行，请核对变更及覆盖范围。`
            : '服务未返回确认凭证，请重新预检。'}
    </p>
    <PolicyImportIssues pasted excel={excel} issues={issues.filter(issue => !displayed.has(issue.line))} />
    <p className="muted policy-import-summary">共核对 {preview.count} 个规则坐标 · 新增 {preview.created} · 覆盖 {preview.overwritten} · 未变 {preview.unchanged}。搭赠按组、运费按客户、商品和销售单位计数。</p>
    <section className="policy-import-review-section">
      <div className="policy-import-table-head"><h3>预检明细</h3>
        <p className="muted">{excel ? '行号对应 Excel「导入表」，包含第 1 行表头和空行。错误按该行及提示的列名修正。' : '行号包含 CSV 表头。'}整类未填写时显示 —，原规则保留。<span className="policy-import-scroll-hint">横向滑动可查看所有列。</span></p></div>
      <ReviewPage items={rows} label="预检明细">{page => <div className="table-scroll policy-import-table" role="region"
        aria-label={`按 ${excel ? 'Excel「导入表」' : 'CSV'} 行核对规则，可横向滚动`} tabIndex={0}>
        <table aria-label="导入预检明细"><thead><tr>
          {['行号', '客户', '销售商品', '销售单位', '返利', '搭赠', '每单位运费', '状态'].map(column =>
            <th key={column} scope="col">{column}</th>)}
        </tr></thead><tbody>
          {page.map(row => <CustomerPolicyImportRow key={row.line} row={row} />)}
          {page.length === 0 && <tr><td className="report-empty" colSpan={8}>没有可核对的数据行。</td></tr>}
        </tbody></table>
      </div>}</ReviewPage>
    </section>
  </>
}
