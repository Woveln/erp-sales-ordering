const messages = {
  not_linked: '履约信息待确认',
  pending: '等待首次同步',
  error: '同步异常',
  stale: '数据待更新',
}
const issues = {
  unavailable: '数据源暂不可用',
  incomplete: '本次获取的数据不完整',
  access_denied: '数据源账号权限不足',
  format_changed: '数据源格式变化',
}
const shanghaiTime = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai', dateStyle: 'medium', timeStyle: 'short',
})

export function Fulfillment({ useResource, orderId, refreshKey, staff }) {
  const { value, error, refresh } = useResource('/orders/' + orderId + '/fulfillment', refreshKey)
  return <section className="card">
    <div className="card-title spread"><h2>履约进度</h2>
      <button className="button secondary" onClick={refresh}>刷新进度</button></div>
    {!value && <p className={'inline-alert ' + (error ? 'error' : 'muted')} role={error ? 'alert' : 'status'}>
      {error || '正在读取履约进度…'}</p>}
    {value && <div className="column fulfillment">
      <Section title="生产计划" empty="已核实暂无生产计划" data={value.production} staff={staff} production />
      <Section title="发货记录" empty="已核实暂无发货记录" data={value.shipment} staff={staff} />
    </div>}
  </section>
}

function Section({ title, empty, data, staff, production = false }) {
  return <section className="fulfillment-section">
    <h3>{title}</h3>
    {data.status === 'empty' && <p className="muted">{empty}</p>}
    {data.status in messages && <p className="muted">
      {messages[data.status]}{staff && data.issue ? ' · ' + issues[data.issue] : ''}
      {data.verified_at ? ' · 显示上次核实数据' : ''}
    </p>}
    {data.verified_at && <p className="muted">最近核实时间 {shanghaiTime.format(new Date(data.verified_at))}</p>}
    {data.entries.map((entry, index) => <div className="fulfillment-entry" key={entry.id ?? index}>
      {(staff || !production) && <p>
        {staff && <strong>{entry.number}</strong>}
        {staff && production && <> {entry.title} · {entry.approval_status}
          {entry.preplan_numbers.length > 0 && <> · 预计划 {entry.preplan_numbers.join('、')}</>}</>}
        {!production && <> 发货日期 {entry.shipped_date}</>}
      </p>}
      {entry.lines.length === 0 ? <p className="muted">已关联合同，明细归属待核实</p> :
        <div className="table-scroll" role="region" aria-label={entry.number ? title + ' ' + entry.number : title} tabIndex={0}>
          <table><thead><tr><th scope="col">商品</th><th scope="col">{production ? '计划数量' : '已发数量'}</th>
            {production && <th scope="col">计划交货日</th>}</tr></thead>
          <tbody>{entry.lines.map((line, row) => <tr key={line.id ?? row}>
            <td>{line.product_name}<small>{line.product_code}</small></td>
            <td>{(line.quantity_millis / 1000).toLocaleString('zh-CN')} {line.unit}</td>
            {production && <td>{line.delivery_date ?? '—'}</td>}
          </tr>)}</tbody>
        </table></div>}
    </div>)}
  </section>
}
