import { useState } from 'react'

export function ReportTable({ label, rows, columns, sort, onSort, rowKey, detail, emptyMessage }) {
  const [page, setPage] = useState(0)
  const [size, setSize] = useState(25)
  const [expanded, setExpanded] = useState(null)
  const pageCount = Math.max(1, Math.ceil(rows.length / size))
  const current = Math.min(page, pageCount - 1)
  const start = current * size
  const onPage = next => { setPage(next); setExpanded(null) }
  return <>
    <div className="report-grid table-scroll" role="region" aria-label={label} tabIndex={0}>
      <table>
        <thead><tr>{detail && <th scope="col" aria-label="明细" />}{columns.map(col => {
          const active = col.key === sort.key
          return <th scope="col" className={col.numeric ? 'numeric' : undefined} key={col.key}
            aria-sort={col.sortable && active ? (sort.direction === 'asc' ? 'ascending' : 'descending') : undefined}>
            {col.sortable
              ? <button className="column-sort" onClick={() => onSort(col.key)}>{col.label}
                  <span aria-hidden="true" className={active ? 'sort-active' : ''}>{active ? (sort.direction === 'asc' ? '↑' : '↓') : '↕'}</span>
                </button>
              : col.label}
          </th>
        })}</tr></thead>
        <tbody>
          {rows.length === 0 && <tr><td className="report-empty" colSpan={columns.length + (detail ? 1 : 0)}>{emptyMessage}</td></tr>}
          {rows.slice(start, start + size).map((row, index) => {
            const key = rowKey(row, start + index)
            const open = expanded === key
            return <Row key={key} row={row} columns={columns} detail={detail} open={open}
              toggle={() => setExpanded(open ? null : key)} />
          })}
        </tbody>
      </table>
    </div>
    <div className="report-footer">
      <span role="status">{rows.length ? (start + 1) + '–' + Math.min(start + size, rows.length) + ' / ' + rows.length + ' 条' : '0 条'}</span>
      <div><label>每页<select value={size} onChange={e => { setSize(Number(e.target.value)); onPage(0) }}>
        <option value={25}>25 条</option><option value={50}>50 条</option><option value={100}>100 条</option>
      </select></label>
        <button className="button secondary" onClick={() => onPage(current - 1)} disabled={current === 0}>上一页</button>
        <span>{current + 1} / {pageCount}</span>
        <button className="button secondary" onClick={() => onPage(current + 1)} disabled={current + 1 >= pageCount}>下一页</button>
      </div>
    </div>
  </>
}

function Row({ row, columns, detail, open, toggle }) {
  return <>
    <tr className="report-row">
      {detail && <td className="detail-toggle"><button type="button" className="text-button" aria-expanded={open}
        aria-label={open ? '收起返利明细' : '展开返利明细'} onClick={toggle}>{open ? '−' : '+'}</button></td>}
      {columns.map(col => <td key={col.key} className={col.numeric ? 'numeric' : undefined}>{col.render(row)}</td>)}
    </tr>
    {detail && open && <tr className="report-detail-row"><td colSpan={columns.length + 1}>{detail(row)}</td></tr>}
  </>
}
