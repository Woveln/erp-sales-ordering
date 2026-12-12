import { useEffect, useState } from 'react'
import { protectRequests, SETTINGS_ACCESS } from './session-refresh.js'

// 连接测试打 Bridge 的受鉴权端点 GET /v1/session，三态文案：令牌有效 / 令牌无效
// 或缺失 / 连接失败或 Bridge 版本过旧（旧版只有免鉴权的 /healthz，无法校验令牌）。
// 旧后端没有 token_valid 字段时按令牌有效处理，避免误报。
export function connectionTestText(testResult) {
  if (testResult.reachable && testResult.token_valid === false) {
    return `Bridge 令牌无效或缺失，请核对 ZHIBANG_BRIDGE_TOKEN（Bridge 返回 HTTP ${testResult.http_status}）。`
  }
  if (testResult.reachable) return `连接可达，Bridge 令牌有效（HTTP ${testResult.http_status}）。`
  return `连接失败或 Bridge 版本过旧（HTTP ${testResult.http_status}）；请确认 Bridge 已包含 /v1/session 端点。`
}

export function ZhibangSettings({ useResource, api }) {
  ;({ api, useResource } = protectRequests({ api, useResource }, SETTINGS_ACCESS))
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
        <p className="muted">设置 zhibang-bridge 的服务地址；客户、商品、价格和合同请求都经它转发到智邦。</p>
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
      {testResult && <p className={'inline-alert ' + (testResult.reachable && testResult.token_valid !== false ? 'success' : 'error')} role="status">
        {connectionTestText(testResult)}
      </p>}
    </section>
    <AdvancedSettings useResource={useResource} api={api} />
  </div>
}

const advancedPath = '/admin/zhibang-settings/advanced'
const advancedFields = [
  ['ZHIBANG_CATALOG_FIELDS', '客户及商品字段映射', 'json', true],
  ['ZHIBANG_CONTRACT_LIST_FIELDS', '合同回查字段映射', 'json'],
  ['ZHIBANG_CONTRACT_POLICY_FIELDS', '合同返利、搭赠与运费字段映射', 'json'],
  ['ZHIBANG_CONTRACT_WRITE', '合同写入参数及详情字段映射', 'json'],
  ['ZHIBANG_SHIPMENT_FIELDS', '发货字段映射', 'json'],
  ['ZHIBANG_SHIPMENT_SYNC_SECONDS', '发货同步间隔（秒）', 'seconds'],
  ['SALES_ORDER_NUMBER_PREFIX', '订单编号前缀', 'text'],
]

function AdvancedSettings({ useResource, api }) {
  ;({ api, useResource } = protectRequests({ api, useResource }, SETTINGS_ACCESS))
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
    <details className="card-details">
      <summary className="card-title"><h2>智邦高级设置</h2></summary>
      <p className="muted settings-description">连接原点智邦时可直接沿用内置合同默认值。若需调整，选「使用网页设置」，保存后重启开单服务。返利及搭赠摘要字段映射可选。</p>
      <form onSubmit={save}>
        <fieldset disabled={busy || !resource.value}>
          <div className="settings-fields settings-advanced-fields">
            {advancedFields.map(([key, label, kind, required]) => {
              const inherited = !Object.prototype.hasOwnProperty.call(overrides, key)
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
