import { useEffect, useId, useRef, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { Field, InfoTip, SearchField, Tooltip } from './ui.jsx'

const roleMeta = {
  admin: { label: '管理员', badge: 'role-admin' },
  review_finance: { label: '审核 / 财务', badge: 'role-review' },
  customer: { label: '客户账号', badge: 'role-customer' },
  staff: { label: '销售员工', badge: 'role-staff' },
}

const roleOptions = [
  { value: 'admin', label: '管理员成员', submit: '添加管理员',
    hint: '拥有全部权限：订单、审核、规则、报表、人员与系统设置。' },
  { value: 'review_finance', label: '审核 / 财务', submit: '添加审核 / 财务',
    hint: '可查看全公司订单、审核订单并查看返利报表。' },
  { value: 'customer', label: '客户订货账号', submit: '添加客户账号',
    hint: '绑定一个客户档案，由管理员设置密码；登录后只看到自己的订单。' },
]

const roleFilters = [
  ['all', '全部'],
  ['admin', '管理员'],
  ['review_finance', '审核财务'],
  ['customer', '客户账号'],
]

const roleLabel = role => roleMeta[role]?.label ?? role ?? '—'

// 与 main.jsx 的 date() 一致：只展示到自然日。
const shortDate = value => value?.slice(0, 10) ?? '—'

import { protectRequests, PERSONNEL_ACCESS } from './session-refresh.js'

function CloseButton({ label, onClick }) {
  return <Tooltip content="关闭弹窗" align="end">
    <button type="button" className="icon-button personnel-dialog-close" aria-label={label} onClick={onClick}>
      <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7"
        strokeLinecap="round" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18" /></svg>
    </button>
  </Tooltip>
}

function useDialog() {
  const ref = useRef(null)
  useEffect(() => {
    const node = ref.current
    if (!node) return undefined
    node.showModal()
    const onClose = () => {}
    node.addEventListener('close', onClose)
    return () => {
      node.removeEventListener('close', onClose)
      if (node.open) node.close()
    }
  }, [])
  const close = () => ref.current?.close()
  return { ref, close }
}

/**
 * 删除确认：原生 <dialog>，Esc、背景点击与关闭按钮都能退出。
 * 说明文字固定展示“删除后会话立即失效，不可撤销”。
 */
function DeleteAccountDialog({ account, api, onClose, onDone }) {
  ;({ api } = protectRequests({ api }, PERSONNEL_ACCESS))
  const titleId = useId()
  const dialog = useDialog()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function confirm() {
    setBusy(true)
    setError('')
    try {
      await api('/personnel/accounts/' + encodeURIComponent(account.username), undefined, 'DELETE')
      onDone(account)
    } catch (err) {
      setError(err.message)
      setBusy(false)
    }
  }
  return <dialog className="personnel-dialog" ref={dialog.ref} aria-labelledby={titleId}
    onClose={onClose}
    onCancel={event => { if (busy) event.preventDefault() }}
    onClick={event => { if (event.target === event.currentTarget && !busy) dialog.close() }}>
    <header className="personnel-dialog-head">
      <h2 id={titleId}>删除账号</h2>
      <CloseButton label="关闭删除确认" onClick={() => { if (!busy) dialog.close() }} />
    </header>
    <div className="personnel-dialog-body">
      <p>确定删除账号 <strong>{account.username}</strong>（{roleLabel(account.role)}）？</p>
      <p className="personnel-dialog-note">删除后该账号现有登录会话立即失效，操作不可撤销。</p>
      {error && <p className="inline-alert error" role="alert">{error}</p>}
    </div>
    <footer className="personnel-dialog-foot">
      <button type="button" className="button secondary" disabled={busy} onClick={dialog.close}>取消</button>
      <button type="button" className="button danger" disabled={busy} onClick={confirm}>
        {busy ? '正在删除…' : '删除账号'}
      </button>
    </footer>
  </dialog>
}

/** 重置密码：仅客户账号可用，两个输入校验一致且 8-128 位。 */
function ResetPasswordDialog({ account, api, onClose, onDone }) {
  ;({ api } = protectRequests({ api }, PERSONNEL_ACCESS))
  const titleId = useId()
  const base = useId()
  const passwordId = base + '-password'
  const confirmId = base + '-confirm'
  const dialog = useDialog()
  const passwordRef = useRef(null)
  const [password, setPassword] = useState('')
  const [confirmation, setConfirmation] = useState('')
  const [show, setShow] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    passwordRef.current?.focus()
  }, [])
  async function submit(event) {
    event.preventDefault()
    setError('')
    if (password.length < 8 || password.length > 128) return setError('新密码需为 8 到 128 位。')
    if (password !== confirmation) return setError('两次输入的密码不一致，请重新确认。')
    setBusy(true)
    try {
      await api('/personnel/accounts/' + encodeURIComponent(account.username) + '/password', { password })
      onDone(account)
    } catch (err) {
      setError(err.message)
      setBusy(false)
    }
  }
  return <dialog className="personnel-dialog" ref={dialog.ref} aria-labelledby={titleId}
    onClose={onClose}
    onCancel={event => { if (busy) event.preventDefault() }}
    onClick={event => { if (event.target === event.currentTarget && !busy) dialog.close() }}>
    <header className="personnel-dialog-head">
      <h2 id={titleId}>重置客户登录密码</h2>
      <CloseButton label="关闭重置密码" onClick={() => { if (!busy) dialog.close() }} />
    </header>
    <form id={base + '-form'} className="personnel-dialog-body" onSubmit={submit} noValidate>
      <p className="personnel-dialog-note">账号 <strong>{account.username}</strong>（{account.customer_name ?? '客户账号'}）
        的新密码保存后立即生效，旧密码随即失效。</p>
      <Field label="新密码" htmlFor={passwordId} hint="8 到 128 位，建议包含字母与数字。">
        <span className="password-control">
          <input id={passwordId} ref={passwordRef} type={show ? 'text' : 'password'} required
            minLength={8} maxLength={128} autoComplete="new-password" value={password}
            aria-invalid={(password.length > 0 && password.length < 8) || undefined}
            onChange={event => { setPassword(event.target.value); setError('') }} />
          <button type="button" className="text-button password-toggle"
            aria-label={show ? '隐藏密码' : '显示密码'} aria-pressed={show}
            onClick={() => setShow(value => !value)}>{show ? '隐藏' : '显示'}</button>
        </span>
      </Field>
      <Field label="确认新密码" htmlFor={confirmId}
        hint={confirmation && confirmation !== password ? '两次输入的密码不一致。' : '再输入一次以确认。'}>
        <input id={confirmId} type={show ? 'text' : 'password'} required autoComplete="new-password"
          value={confirmation} onChange={event => { setConfirmation(event.target.value); setError('') }} />
      </Field>
      {error && <p className="inline-alert error" role="alert">{error}</p>}
    </form>
    <footer className="personnel-dialog-foot">
      <button type="button" className="button secondary" disabled={busy} onClick={dialog.close}>取消</button>
      <button type="submit" form={base + '-form'} className="button primary" disabled={busy}>
        {busy ? '正在保存…' : '保存新密码'}
      </button>
    </footer>
  </dialog>
}

export function PersonnelPage({ api, useResource, identity }) {
  ;({ api, useResource } = protectRequests({ api, useResource }, PERSONNEL_ACCESS))
  const resource = useResource('/personnel/accounts')
  const accounts = resource.value?.accounts ?? []
  const [query, setQuery] = useState('')
  const [roleFilter, setRoleFilter] = useState('all')
  const [role, setRole] = useState('admin')
  const [username, setUsername] = useState('')
  const [customer, setCustomer] = useState(null)
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState('')
  const [notice, setNotice] = useState('')
  const [deleting, setDeleting] = useState(null)
  const [resetting, setResetting] = useState(null)

  const search = query.trim().toLowerCase()
  const filtered = accounts.filter(account =>
    (roleFilter === 'all' || account.role === roleFilter) &&
    (!search || [account.username, account.customer_name, account.created_by]
      .some(value => value?.toLowerCase().includes(search))))
  const counts = accounts.reduce((all, account) => {
    all[account.role] = (all[account.role] ?? 0) + 1
    return all
  }, {})
  const filtering = Boolean(search) || roleFilter !== 'all'

  function resetForm() {
    setUsername('')
    setCustomer(null)
    setPassword('')
    setShowPassword(false)
  }

  async function create(event) {
    event.preventDefault()
    setFormError('')
    setNotice('')
    const name = username.trim()
    if (!name) return setFormError('请输入登录账号。')
    if (role === 'customer' && !customer?.id) return setFormError('请选择要绑定的客户档案。')
    if (role === 'customer' && (password.length < 8 || password.length > 128)) {
      return setFormError('客户登录密码需为 8 到 128 位。')
    }
    const body = role === 'customer'
      ? { role, username: name, customer_id: customer.id, customer_name: customer.label, password }
      : { role, username: name }
    setBusy(true)
    try {
      await api('/personnel/accounts', body)
      resetForm()
      setNotice(`已添加${roleLabel(role)}账号：${name}`)
      resource.refresh()
    } catch (err) {
      setFormError(err.message)
    } finally {
      setBusy(false)
    }
  }

  const submitLabel = roleOptions.find(option => option.value === role)?.submit ?? '添加人员'

  return <div className="column personnel-page">
    <section className="card personnel-intro">
      <h2>角色与权限</h2>
      <p className="muted">管理员拥有全部权限；审核 / 财务可查看全部订单、审核并查看报表；销售员工直接使用智邦账号，无需添加；客户订货账号绑定客户并由管理员设置密码。</p>
      <p className="personnel-intro-note"><strong>{identity.role === 'admin' ? '当前登录为管理员' : '当前登录：' + roleLabel(identity.role)}</strong>，
        内置 admin 账号不能删除，也不能重置密码。</p>
    </section>

    <section className="card filter-card personnel-toolbar">
      <div className="filter-panel">
        <div className="personnel-toolbar-row">
          <SearchField id="personnel-search" label="搜索账号" value={query} onChange={setQuery}
            placeholder="账号、客户名称或添加人" tip="只在已加载的账号列表中过滤，不查询智邦档案。" />
          <div className="role-filter" role="group" aria-label="按角色筛选">
            {roleFilters.map(([value, label]) => <button type="button" key={value} className="chip-button"
              aria-pressed={roleFilter === value} onClick={() => setRoleFilter(value)}>{label}</button>)}
          </div>
        </div>
        <div className="result-bar">
          <span>{filtering ? '筛选结果' : '账号总数'} <strong>{filtered.length}</strong> 个</span>
          <span className="result-divider" aria-hidden="true">|</span>
          <span>管理员 <strong>{counts.admin ?? 0}</strong> · 审核财务 <strong>{counts.review_finance ?? 0}</strong> · 客户账号 <strong>{counts.customer ?? 0}</strong></span>
          <span className="result-divider" aria-hidden="true">|</span>
          <span className="muted">销售员工沿用智邦账号，不在此列表中</span>
        </div>
      </div>
    </section>

    <section className="card personnel-form-card">
      <div className="card-title">
        <h2>添加人员</h2>
        <p className="muted">新增的管理员与审核 / 财务使用智邦登录账号；客户账号由管理员在此创建并设置密码。</p>
      </div>
      <form className="personnel-form" onSubmit={create} noValidate>
        <fieldset className="personnel-role-field" disabled={busy}>
          <legend className="field-label">账号类型
            <InfoTip label="账号类型说明">角色决定登录后的权限；角色不同，需要填写的字段也不同。</InfoTip>
          </legend>
          <div className="role-picker">
            {roleOptions.map(option => <label key={option.value}
              className={'role-option' + (role === option.value ? ' is-active' : '')}>
              <input type="radio" name="personnel-role" value={option.value} checked={role === option.value}
                onChange={() => { setRole(option.value); setFormError(''); setNotice('') }} />
              <span className="role-option-body">
                <span className="role-option-title">{option.label}</span>
                <span className="role-option-hint">{option.hint}</span>
              </span>
            </label>)}
          </div>
        </fieldset>
        <div className="form-grid personnel-form-grid">
          <Field label={role === 'customer' ? '登录账号' : '智邦登录账号'} htmlFor="personnel-username"
            hint={role === 'customer' ? '由管理员自定义，1 到 200 位。' : '须与智邦登录名完全一致。'}
            tip={role === 'customer' ? '客户用这个账号登录本系统，不会同步智邦档案。' : '员工直接用自己的智邦账号登录，无需重复添加；这里只为管理员或审核 / 财务提权。'}
            tipLabel="登录账号说明">
            <input id="personnel-username" required maxLength={200} value={username} autoComplete="off"
              placeholder={role === 'customer' ? '例如 chengdu-kehu' : '例如 zhangsan'}
              onChange={event => { setUsername(event.target.value); setFormError('') }} />
          </Field>
          {role === 'customer' && <CatalogSelect useResource={useResource} kind="customers" label="绑定客户" required
            value={customer?.id ?? ''}
            onChange={choice => { setCustomer(choice ? { id: choice.id, label: choice.label } : null); setFormError('') }} />}
          {role === 'customer' && <Field label="登录密码" htmlFor="personnel-password" hint="8 到 128 位；客户忘记密码时由管理员重置。">
            <span className="password-control">
              <input id="personnel-password" type={showPassword ? 'text' : 'password'} required minLength={8}
                maxLength={128} autoComplete="new-password" value={password}
                aria-invalid={(password.length > 0 && password.length < 8) || undefined}
                onChange={event => { setPassword(event.target.value); setFormError('') }} />
              <button type="button" className="text-button password-toggle"
                aria-label={showPassword ? '隐藏密码' : '显示密码'} aria-pressed={showPassword}
                onClick={() => setShowPassword(value => !value)}>{showPassword ? '隐藏' : '显示'}</button>
            </span>
          </Field>}
        </div>
        {formError && <p className="inline-alert error" role="alert">{formError}</p>}
        {notice && <p className="inline-alert success" role="status">{notice}</p>}
        <div className="personnel-form-actions">
          <p className="muted">提交后立即生效，新账号可直接登录。</p>
          <button type="submit" className="button primary" disabled={busy}>{busy ? '正在保存…' : submitLabel}</button>
        </div>
      </form>
    </section>

    <section className="card personnel-accounts">
      <div className="card-title spread">
        <h2>账号列表</h2>
        <button type="button" className="button secondary" disabled={!resource.value}
          onClick={resource.refresh}>刷新列表</button>
      </div>
      {resource.error && <div className="personnel-load-error">
        <p className="inline-alert error" role="alert">{resource.error}</p>
        <button type="button" className="button secondary" onClick={resource.refresh}>重试</button>
      </div>}
      {!resource.value && !resource.error && <p className="inline-alert muted" role="status">正在读取账号列表…</p>}
      {resource.value && !filtered.length && <div className="empty" role="status">
        <p>{accounts.length ? '没有符合筛选条件的账号，可清空搜索或切换角色。' : '还没有添加管理员或客户账号。'}</p>
        {filtering && <button type="button" className="button secondary"
          onClick={() => { setQuery(''); setRoleFilter('all') }}>清空筛选</button>}
      </div>}
      {filtered.length > 0 && <div className="table-scroll personnel-table-scroll" role="region" aria-label="账号列表" tabIndex={0}>
        <table className="account-table">
          <thead><tr>
            <th scope="col">账号</th><th scope="col">角色</th><th scope="col">绑定客户</th>
            <th scope="col">添加人</th><th scope="col">添加时间</th><th scope="col">操作</th>
          </tr></thead>
          <tbody>
            {filtered.map(account => <tr key={account.username}>
              <td className="account-name">
                <span>{account.username}</span>
                {account.builtin && <span className="badge builtin">内置</span>}
                {account.username === identity.username && <span className="badge current">当前</span>}
              </td>
              <td><span className={'badge ' + (roleMeta[account.role]?.badge ?? '')}>{roleLabel(account.role)}</span></td>
              <td className="account-customer">{account.customer_name ?? '—'}</td>
              <td>{account.builtin ? '系统内置' : (account.created_by ?? '—')}</td>
              <td className="account-date">{shortDate(account.created_at)}</td>
              <td className="account-actions">
                {account.builtin ? <span className="muted">不可操作</span> : <>
                  {account.role === 'customer' && <button type="button" className="text-button"
                    onClick={() => setResetting(account)}>重置密码</button>}
                  {account.username === identity.username
                    ? <span className="account-self">
                      <button type="button" className="text-button danger-text" disabled>删除</button>
                      <span className="muted account-self-note">不能删除当前登录账号</span>
                    </span>
                    : <button type="button" className="text-button danger-text"
                      onClick={() => setDeleting(account)}>删除</button>}
                </>}
              </td>
            </tr>)}
          </tbody>
        </table>
      </div>}
    </section>

    {deleting && <DeleteAccountDialog account={deleting} api={api}
      onClose={() => setDeleting(null)}
      onDone={account => {
        setDeleting(null)
        setNotice(`已删除账号：${account.username}`)
        resource.refresh()
      }} />}
    {resetting && <ResetPasswordDialog account={resetting} api={api}
      onClose={() => setResetting(null)}
      onDone={account => {
        setResetting(null)
        setNotice(`已重置账号密码：${account.username}`)
      }} />}
  </div>
}
