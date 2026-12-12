import { composeAbortSignals } from './abort-signals.js'

/** A session has one owner. Cancellation is an optimisation; epoch checks are the fence. */
export function createSingleFlight() {
  let current = null
  return task => {
    if (current) return current
    const promise = Promise.resolve().then(task).finally(() => {
      if (current === promise) current = null
    })
    return (current = promise)
  }
}

export const staleSessionError = () => Object.assign(new Error('登录身份已改变，请在当前工作台重试。'), { name: 'AbortError' })
export const permissionFingerprint = identity => JSON.stringify(Object.entries(identity ?? {})
  .filter(([key]) => key === 'role' || key === 'staff' || key.startsWith('can_'))
  .sort(([a], [b]) => a.localeCompare(b)))
export const hasCapability = (identity, capability) => Boolean(identity && capability && identity[capability])

export function createSessionController({ readSession, login: loginRequest, logout: logoutRequest } = {}) {
  let state = { epoch: 0, phase: 'booting', identity: null, refreshFlight: null,
    workspaceId: 0, notice: '', resources: {} }
  const listeners = new Set()
  const checked = new Set()
  let boundaryAbort = null
  let businessAbort = new AbortController()
  const publish = patch => {
    state = { ...state, ...patch }
    listeners.forEach(listener => listener(state))
  }
  const isCurrent = epoch => epoch === state.epoch
  const region = (resource, value) => publish({ resources: { ...state.resources, [resource]: value } })

  function beginBoundary(kind, { notice } = {}) {
    if (kind === 'login' && state.phase !== 'anonymous') return null
    if (kind === 'expired' && !['authenticated', 'booting'].includes(state.phase)) return null
    // Abort before auth transport starts: a late old response must not reach browser Cookie handling.
    businessAbort.abort(staleSessionError())
    businessAbort = new AbortController()
    boundaryAbort?.abort()
    state.refreshFlight?.abort.abort()
    boundaryAbort = new AbortController()
    checked.clear()
    publish({ epoch: state.epoch + 1, phase: { login: 'authenticating', logout: 'signingOut', expired: 'anonymous' }[kind],
      identity: null, refreshFlight: null, resources: {}, notice: kind === 'expired' ? notice ?? '会话已过期，请重新登录。' : '' })
    return { epoch: state.epoch, signal: boundaryAbort.signal }
  }

  async function bootstrap() {
    if (state.phase !== 'booting') return
    const epoch = state.epoch
    const abort = new AbortController()
    boundaryAbort = abort
    try {
      const identity = await readSession({ signal: abort.signal })
      if (!isCurrent(epoch)) return
      publish({ identity, phase: identity ? 'authenticated' : 'anonymous', workspaceId: state.workspaceId + 1 })
    } catch (error) {
      if (!isCurrent(epoch)) return
      publish({ phase: 'anonymous', notice: error.status === 401 ? '' : error.message })
    }
  }

  async function login(credentials) {
    const ticket = beginBoundary('login')
    if (!ticket) return false
    try {
      const identity = await loginRequest(credentials, ticket)
      if (!isCurrent(ticket.epoch)) return false
      publish({ identity, phase: 'authenticated', notice: '', workspaceId: state.workspaceId + 1 })
      return true
    } catch (error) {
      if (isCurrent(ticket.epoch)) publish({ phase: 'anonymous', notice: error.message })
      return false
    }
  }

  async function logout() {
    // Retry is deliberately still signingOut: no login may race an old Set-Cookie.
    if (!['authenticated', 'signingOut'].includes(state.phase) || (state.phase === 'signingOut' && !state.notice)) return false
    const ticket = beginBoundary('logout')
    try {
      await logoutRequest(ticket)
      if (!isCurrent(ticket.epoch)) return false
      publish({ phase: 'anonymous', notice: '' })
      return true
    } catch (error) {
      if (isCurrent(ticket.epoch)) publish({ notice: '退出失败：' + error.message + '，请重试退出。' })
      return false
    }
  }

  function refresh() {
    if (state.phase !== 'authenticated') return Promise.reject(staleSessionError())
    if (state.refreshFlight?.epoch === state.epoch) return state.refreshFlight.promise
    const epoch = state.epoch
    const abort = new AbortController()
    const flight = { epoch, abort, promise: null }
    flight.promise = Promise.resolve().then(() => readSession({ signal: abort.signal })).then(identity => {
      if (!isCurrent(epoch)) throw staleSessionError()
      publish({ identity, notice: '' })
      return identity
    }).catch(error => {
      if (isCurrent(epoch) && error.status === 401) beginBoundary('expired')
      throw error
    }).finally(() => {
      if (isCurrent(epoch) && state.refreshFlight === flight) publish({ refreshFlight: null })
    })
    publish({ refreshFlight: flight })
    return flight.promise
  }

  function forbidden({ epoch, identity, resource, capability }, explicit = false) {
    if (!isCurrent(epoch) || state.phase !== 'authenticated' || !hasCapability(identity, capability)) return Promise.resolve()
    const key = epoch + '/' + permissionFingerprint(identity) + '/' + resource
    if (!explicit && checked.has(key)) return state.refreshFlight?.promise ?? Promise.resolve()
    checked.add(key)
    region(resource, { status: 'checking', capability, epoch, blocked: true })
    return refresh().then(next => {
      if (!isCurrent(epoch)) return
      region(resource, { status: hasCapability(next, capability) ? 'denied' : 'revoked', capability, epoch,
        blocked: hasCapability(next, capability), error: '服务端拒绝了本次请求；权限仍有效，请显式重试。' })
    }).catch(error => {
      if (isCurrent(epoch)) region(resource, { status: 'error', capability, epoch, blocked: true, error: error.message })
    })
  }

  async function retryResource(resource) {
    const current = state.resources[resource]
    if (!current || current.status === 'checking') return
    const epoch = state.epoch
    await forbidden({ epoch, identity: state.identity, resource, capability: current.capability }, true)
    if (isCurrent(epoch) && state.resources[resource]?.status === 'denied') {
      region(resource, { ...state.resources[resource], blocked: false, revision: (current.revision ?? 0) + 1 })
    }
  }

  return {
    getSnapshot: () => state,
    requestTicket: () => ({ epoch: state.epoch, identity: state.identity, signal: businessAbort.signal }),
    subscribe(listener) { listeners.add(listener); return () => listeners.delete(listener) },
    isCurrent, beginBoundary, bootstrap, login, logout, refresh, retryResource,
    handleResponse(status, ticket) {
      if (!isCurrent(ticket.epoch)) return
      if (status === 401) beginBoundary('expired')
      if (status === 403 && ticket.access === 'protected') void forbidden(ticket)
    },
  }
}

/** access/resource/capability are client metadata and never leak into RequestInit.
 * consume keeps cancellation connected until an optional response body reader has finished. */
export function createSessionFetch(controller, transport) {
  return async (path, { access = 'local', resource = path, capability, ...options } = {}, consume = response => response) => {
    const { epoch, identity, signal: epochSignal } = controller.requestTicket()
    const { signal, dispose } = composeAbortSignals(options.signal ? [epochSignal, options.signal] : [epochSignal])
    try {
      const response = await transport(path, { ...options, signal })
      if (!controller.isCurrent(epoch)) throw staleSessionError()
      controller.handleResponse(response.status, { epoch, identity, access, resource, capability })
      if (!controller.isCurrent(epoch)) throw staleSessionError()
      return await consume(response)
    } finally {
      dispose()
    }
  }
}

export const protectedAccess = (resource, capability) => ({ access: 'protected', resource, capability })
export const POLICY_ACCESS = protectedAccess('policies', 'can_manage_rules')
export const PERSONNEL_ACCESS = protectedAccess('personnel', 'can_manage_personnel')
export const SETTINGS_ACCESS = protectedAccess('settings', 'can_manage_settings')
export const reportAccess = page => protectedAccess(page, page === 'rebates' ? 'can_view_rebates' : 'staff')

/** Bind at the page boundary, so exports, deletes and templates share the same semantics. */
const requestBindings = new WeakMap()
function bindRequest(fn, kind, access) {
  if (!fn) return undefined
  let bindings = requestBindings.get(fn)
  if (!bindings) { bindings = new Map(); requestBindings.set(fn, bindings) }
  const key = kind + JSON.stringify(access)
  if (!bindings.has(key)) bindings.set(key, kind === 'api'
    ? (path, data, method, options) => fn(path, data, method, { ...access, ...options })
    : kind === 'useResource' ? (path, version, timeout, options) => fn(path, version, timeout, { ...access, ...options })
      : (path, options) => fn(path, { ...access, ...options }))
  return bindings.get(key)
}
export function protectRequests({ api, useResource, sessionFetch }, access) {
  return { api: bindRequest(api, 'api', access), useResource: bindRequest(useResource, 'useResource', access),
    sessionFetch: bindRequest(sessionFetch, 'fetch', access) }
}
export const protectPolicyRequests = requests => protectRequests(requests, POLICY_ACCESS)
