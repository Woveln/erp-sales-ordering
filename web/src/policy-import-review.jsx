import { useState } from 'react'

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

export function PolicyImportIssues({ issues }) {
  if (!issues.length) return null
  return <section className="policy-import-review-section">
    <h3>需要修正的内容（{issues.length} 项）</h3>
    <p className="muted">行号按 CSV 原文件计算，包含表头。修正后请重新选择文件并预检。</p>
    <ReviewPage items={issues} label="修正问题">{page => <ul className="policy-import-issues">
      {page.map((issue, index) => <li key={index}>
        <strong>{issue.line == null ? '整个文件' : `第 ${issue.line} 行`}</strong>
        {issue.field && <span>{issue.field}</span>}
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
