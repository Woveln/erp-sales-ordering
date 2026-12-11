import { useState } from 'react'
import { SearchField } from './ui.jsx'

const schemePath = '/price-schemes'

// 组装查询串：剔除 null/undefined 筛选项，避免把 "undefined" 当关键字发给后端。
export function buildSchemeQuery(filters, page) {
  const clean = {}
  for (const [key, value] of Object.entries(filters ?? {})) {
    if (value !== undefined && value !== null && value !== '') clean[key] = value
  }
  return new URLSearchParams({ ...clean, page, page_size: 50 }).toString()
}
const yuan = cents => ((cents ?? 0) / 100).toFixed(2)

export function PriceSchemes({ identity, useResource, api }) {
  const [filters, setFilters] = useState({})
  const [page, setPage] = useState(1)
  const [refresh, setRefresh] = useState(0)
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')
  const { value: data, error: listError } = useResource(`${schemePath}?${buildSchemeQuery(filters, page)}`, refresh)
  const isAdmin = identity.role === 'admin'

  function filter(next) {
    setFilters(current => ({ ...current, ...next }))
    setPage(1)
  }

  async function synchronize() {
    setBusy(true)
    setNotice('')
    setError('')
    try {
      const result = await api(schemePath + '/refresh', {})
      const sync = result.sync ?? {}
      setNotice(`同步完成：解析 ${sync.parsed ?? 0} 个方案，跳过 ${sync.skipped ?? 0} 条，用时 ${sync.duration_ms ?? 0} 毫秒。`)
      setPage(1)
      setRefresh(value => value + 1)
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  const emptyText = listError || (data?.demo
    ? '演示模式没有接入智邦，没有可显示的价格方案。'
    : data
      ? '没有符合条件的价格方案。镜像不是实时价，默认每 30 分钟自动刷新，页面数据最多滞后 60 秒。'
      : '正在读取价格方案…')

  return <div className="column">
    <section className="card">
      <div className="card-title">
        <h2>客户价格方案</h2>
        <p className="muted">只读查询智邦客户价格方案镜像，下单取价仍以智邦实时返回为准。</p>
        {data?.refreshed_at && <p className="muted">镜像更新时间：{data.refreshed_at.replace('T', ' ').replace('Z', ' UTC')}</p>}
      </div>
      <div className="card-body"><div className="report-fields">
        <SearchField label="关键字" placeholder="客户名称 / 编号 / 商品名称 / 编号 / 型号"
          value={filters.query ?? ''} onChange={value => filter({ query: value || undefined })} />
        <label className="check-field"><input type="checkbox" checked={filters.only_active === 'true'}
          onChange={event => filter({ only_active: event.target.checked ? 'true' : undefined })} />仅看生效中</label>
      </div>
      {isAdmin && <div className="rule-actions">
        <button className="button secondary" type="button" disabled={busy} onClick={synchronize}>立即同步</button>
        {notice && <p className="inline-alert success" role="status">{notice}</p>}
        {error && <p className="inline-alert error" role="alert">{error}</p>}
      </div>}
      {error && !isAdmin && <p className="inline-alert error" role="alert">{error}</p>}
      </div>
      <div className="table-scroll" role="region" aria-label="客户价格方案" tabIndex={0}>
        <table><thead><tr>
          <th scope="col">客户</th>
          <th scope="col">商品</th>
          <th scope="col">单位</th>
          <th scope="col" className="numeric">方案价（元）</th>
          <th scope="col">方案标题</th>
          <th scope="col">有效期</th>
          <th scope="col" className="numeric">重要指数</th>
          <th scope="col">阶梯价</th>
          <th scope="col">更新时间</th>
        </tr></thead>
        <tbody>{!data?.rows?.length && <tr><td colSpan={9} className="report-empty">{emptyText}</td></tr>}
          {data?.rows?.map(row => <tr key={row.row_key}>
            <td>{row.customer_name}{row.customer_code && <small className="muted"> · {row.customer_code}</small>}</td>
            <td>{row.product_name}<small className="muted"> · {row.product_code}{row.product_model ? ` · ${row.product_model}` : ''}</small></td>
            <td>{row.unit_name ?? row.unit_id}</td>
            <td className="numeric">
              {row.price_cents != null ? yuan(row.price_cents) : <span className="error">—</span>}
              <small className="muted"> · {row.price ?? '无价格'}</small>
              {row.parse_error && <div className="error">{row.parse_error}</div>}
            </td>
            <td>{row.scheme_title}</td>
            <td>{[row.effect_from, row.effect_to].filter(Boolean).join(' ~ ') || '不限'}</td>
            <td className="numeric">{row.order_index}</td>
            <td>{row.ladder_price ? '阶梯价' : '一口价'}</td>
            <td>{row.refreshed_at?.replace('T', ' ').replace('Z', '')}</td>
          </tr>)}
        </tbody></table>
      </div>
      {data && data.total > 0 && <div className="card-body">
        <p className="muted" role="status">共 {data.total} 行，第 {data.page}/{Math.max(1, Math.ceil(data.total / data.page_size))} 页</p>
        <div className="actions">
        <button className="button secondary" type="button" disabled={data.page <= 1}
          onClick={() => setPage(value => value - 1)}>上一页</button>
        <button className="button secondary" type="button" disabled={data.page * data.page_size >= data.total}
          onClick={() => setPage(value => value + 1)}>下一页</button>
        </div>
      </div>}
    </section>
  </div>
}
