import { useEffect, useState } from 'react'

export function ZhibangSettings({ useResource, api }) {
  const resource = useResource('/admin/zhibang-settings')
  const [url, setUrl] = useState('')
  const [connection, setConnection] = useState(null)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')
  const [testResult, setTestResult] = useState(null)

  useEffect(() => {
    if (resource.value) {
      setConnection(resource.value)
      setUrl(resource.value.url ?? '')
    }
  }, [resource.value])

  async function save(event) {
    event.preventDefault()
    setBusy(true)
    setError('')
    setMessage('')
    setTestResult(null)
    try {
      const saved = await api('/admin/zhibang-settings', { url }, 'PUT')
      setConnection(saved)
      setUrl(saved.url ?? '')
      setMessage('智邦地址已保存，之后的档案、价格和合同请求会使用新地址。')
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  async function test() {
    setBusy(true)
    setError('')
    setMessage('')
    setTestResult(null)
    try {
      const result = await api('/admin/zhibang-settings/test', { url })
      setTestResult(result)
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return <div className="column settings-page">
    <section className="card rule-form">
      <div className="card-title">
        <h2>智邦连接</h2>
        <p className="muted">设置智邦服务地址和管理员读取客户、商品档案使用的账号。</p>
      </div>
      {resource.error && <p className="inline-alert error" role="alert">{resource.error}</p>}
      <form onSubmit={save}>
        <fieldset disabled={busy || !resource.value}>
          <div className="settings-fields">
            <label>智邦服务根地址
              <input type="url" required maxLength="500" value={url}
                placeholder="例如 https://erp.example.internal:2022"
                onChange={event => { setUrl(event.target.value); setTestResult(null); setMessage(''); setError('') }} />
              <small>填写协议、主机和端口，不要填写 /webapi/... 接口路径、查询参数或账号密码。</small>
            </label>
          </div>
          <div className="rule-actions">
            <button className="button primary" type="submit">保存地址</button>
            <button className="button secondary" type="button" onClick={test}>测试连接</button>
          </div>
        </fieldset>
      </form>
      {message && <p className="inline-alert success" role="status">{message}</p>}
      {error && <p className="inline-alert error" role="alert">{error}</p>}
      {testResult && <p className={'inline-alert ' + (testResult.reachable ? 'success' : 'error')} role="status">
        {testResult.reachable
          ? `连接可达，登录接口返回 HTTP ${testResult.http_status}。`
          : `连接未通过测试，登录接口返回 HTTP ${testResult.http_status}。`}
      </p>}
      {connection && <SyncAccount key={connection.url} api={api} connection={connection} />}
    </section>
    <AdminMembers useResource={useResource} api={api} />
    <AdvancedSettings useResource={useResource} api={api} />
  </div>
}

function AdminMembers({ useResource, api }) {
  const path = '/admin/members'
  const resource = useResource(path)
  const [username, setUsername] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')

  async function change(member, remove) {
    if (remove && !window.confirm(`移除 ${member} 的管理员权限？`)) return
    setBusy(true)
    setError('')
    setMessage('')
    try {
      await api(path, { username: member }, remove ? 'DELETE' : 'POST')
      if (!remove) setUsername('')
      setMessage(remove ? '管理员权限已移除。' : '已添加管理员。成员可刷新页面查看设置入口。')
      resource.refresh()
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return <section className="card rule-form">
    <div className="card-title"><h2>管理员成员</h2>
      <p className="muted">成员用自己的智邦账号登录，可管理全部订单、规则、报表和系统设置。</p></div>
    <form onSubmit={event => { event.preventDefault(); change(username.trim(), false) }}>
      <fieldset disabled={busy || !resource.value}>
        <div className="settings-fields settings-pair">
          <label>智邦登录账号<input required maxLength={200} value={username}
            onChange={event => setUsername(event.target.value)} /></label>
        </div>
        <div className="rule-actions">
          <button className="button primary" type="submit" disabled={!username.trim()}>添加管理员</button>
        </div>
      </fieldset>
    </form>
    {(resource.error || error) && <p className="inline-alert error" role="alert">{resource.error || error}</p>}
    {message && <p className="inline-alert success" role="status">{message}</p>}
    <div className="table-scroll"><table>
      <thead><tr><th>账号</th><th>操作</th></tr></thead>
      <tbody>
        <tr><td>admin</td><td>内置管理员</td></tr>
        {resource.value?.map(member => <tr key={member}>
          <td>{member}</td>
          <td><button type="button" className="text-button danger-text" disabled={busy}
            onClick={() => change(member, true)}>移除</button></td>
        </tr>)}
      </tbody>
    </table></div>
  </section>
}

const syncPath = '/admin/zhibang-settings/sync-account'

function SyncAccount({ api, connection }) {
  const [account, setAccount] = useState(connection.sync_account)
  const [username, setUsername] = useState(connection.sync_account?.username ?? '')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')

  async function run(save) {
    setBusy(true)
    setMessage('')
    setError('')
    try {
      if (save) {
        const saved = await api(syncPath, { username, password }, 'PUT')
        setAccount(saved)
        setUsername(saved.username)
        setPassword('')
        setMessage('账号已保存，管理员现在可以读取客户和商品档案。')
      } else {
        await api(syncPath + '/test', {})
        setMessage('已验证该账号能读取客户和商品档案。')
      }
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return <section className="settings-subsection">
    <div className="card-title">
      <h3>只读档案同步账号</h3>
      <p className="muted">{!connection.url
        ? '请先保存智邦服务地址。'
        : '填写智邦的专用只读账号。保存时会验证客户和商品档案的读取权限。'}</p>
    </div>
    <form onSubmit={event => { event.preventDefault(); run(true) }}>
      <fieldset disabled={busy || !connection.url}>
        <div className="settings-fields settings-pair">
          <label>智邦账号
            <input required maxLength="160" autoComplete="off" value={username}
              onChange={event => setUsername(event.target.value)} />
          </label>
          <label>智邦密码
            <input type="password" required maxLength="512" autoComplete="new-password" value={password}
              placeholder={account ? '输入密码以更新账号' : ''}
              onChange={event => setPassword(event.target.value)} />
          </label>
        </div>
        <div className="rule-actions">
          <button className="button primary" type="submit">保存同步账号</button>
          <button className="button secondary" type="button" disabled={!account}
            onClick={() => run(false)}>测试已保存账号</button>
        </div>
      </fieldset>
    </form>
    {error && <p className="inline-alert error" role="alert">{error}</p>}
    {message && <p className="inline-alert success" role="status">{message}</p>}
    {account && <p className="muted settings-source">
      当前账号 {account.username} · {account.source === 'database' ? '网页设置' : '服务器启动配置'}
    </p>}
  </section>
}

const advancedPath = '/admin/zhibang-settings/advanced'
const advancedFields = [
  ['ZHIBANG_CATALOG_FIELDS', '客户及商品字段映射', 'json', true],
  ['ZHIBANG_CATALOG_SYNC_SECONDS', '档案同步及查询缓存时间（秒）', 'seconds'],
  ['ZHIBANG_CONTRACT_LIST_FIELDS', '合同回查字段映射', 'json'],
  ['ZHIBANG_CONTRACT_POLICY_FIELDS', '合同返利及搭赠字段映射', 'json'],
  ['ZHIBANG_CONTRACT_WRITE', '合同写入参数及详情字段映射', 'json'],
  ['ZHIBANG_SHIPMENT_FIELDS', '发货字段映射', 'json'],
  ['ZHIBANG_SHIPMENT_SYNC_SECONDS', '发货同步间隔（秒）', 'seconds'],
  ['SALES_ORDER_NUMBER_PREFIX', '订单编号前缀', 'text'],
]

function AdvancedSettings({ useResource, api }) {
  const resource = useResource(advancedPath)
  const [overrides, setOverrides] = useState({})
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')

  useEffect(() => {
    if (resource.value) setOverrides(resource.value.overrides)
  }, [resource.value])

  function edit(key, value) {
    const next = { ...overrides }
    if (value === undefined) delete next[key]
    else next[key] = value
    setOverrides(next)
    setMessage('')
    setError('')
  }

  async function save(event) {
    event.preventDefault()
    setBusy(true)
    setMessage('')
    setError('')
    try {
      const saved = await api(advancedPath, overrides, 'PUT')
      setOverrides(saved.overrides)
      setMessage('高级设置已保存，重启开单服务后生效。')
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return <section className="card rule-form">
    <details>
      <summary className="card-title"><h2>智邦高级设置</h2></summary>
      <p className="muted settings-description">连接原点智邦时可直接沿用内置合同默认值。若需调整，选「使用网页设置」，保存后重启开单服务。返利及搭赠摘要字段映射可选。</p>
      <form onSubmit={save}>
        <fieldset disabled={busy || !resource.value}>
          <div className="settings-fields settings-advanced-fields">
            {advancedFields.map(([key, label, kind, required]) => {
              const inherited = !Object.hasOwn(overrides, key)
              const disabled = overrides[key] === null
              const env = resource.value?.environment[key] ?? ''
              const value = inherited ? env : overrides[key] ?? ''
              return <div key={key} className="settings-advanced-field">
                <label>{label}
                  {kind === 'json'
                    ? <textarea rows="3" maxLength="16384" required value={value} disabled={inherited || disabled}
                      onChange={event => edit(key, event.target.value)} />
                    : <input type={kind === 'seconds' ? 'number' : 'text'} required value={value}
                      disabled={inherited || disabled} onChange={event => edit(key, event.target.value)} />}
                </label>
                <label>配置方式
                  <select aria-label={label + '配置方式'} value={inherited ? 'inherit' : disabled ? 'off' : 'custom'}
                    onChange={event => edit(key, event.target.value === 'inherit' ? undefined :
                      event.target.value === 'off' ? null : env)}>
                    <option value="inherit">使用默认或启动配置</option>
                    <option value="custom">使用网页设置</option>
                    {!required && <option value="off">清除该项配置</option>}
                  </select>
                </label>
              </div>
            })}
          </div>
          <div className="rule-actions">
            <button className="button primary" type="submit">保存高级设置</button>
          </div>
        </fieldset>
      </form>
      {(resource.error || error) && <p className="inline-alert error" role="alert">{resource.error || error}</p>}
      {message && <p className="inline-alert success" role="status">{message}</p>}
    </details>
  </section>
}
