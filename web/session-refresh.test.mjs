import test from 'node:test'
import assert from 'node:assert/strict'
import { createSessionController, createSessionFetch, createSingleFlight, permissionFingerprint, POLICY_ACCESS,
  PERSONNEL_ACCESS, SETTINGS_ACCESS, protectRequests } from './src/session-refresh.js'
const deferred = () => { let resolve, reject; const promise = new Promise((yes, no) => { resolve = yes; reject = no }); return { promise, resolve, reject } }
const flush = async () => { for (let i = 0; i < 10; i++) await Promise.resolve() }
const admin = { username: 'admin', staff: true, can_manage_rules: true, can_manage_personnel: true, can_manage_settings: true }
const customer = { username: 'customer', staff: false, can_manage_rules: false }
async function authenticated(overrides = {}) {
  const c = createSessionController({ readSession: async () => admin, login: async value => ({ ...admin, ...value }), logout: async () => {}, ...overrides })
  await c.bootstrap()
  return c
}

test('P1-A local/optional 403 never refresh; metadata is not RequestInit', async () => {
  let reads = 0, requests = 0
  const c = await authenticated({ readSession: async () => { reads++; return customer } })
  const fetch = createSessionFetch(c, async (path, init) => { requests++; assert.equal(init.access, undefined); assert.equal(init.resource, undefined); assert.equal(init.capability, undefined); return { status: 403 } })
  for (const access of ['local', 'optional', undefined]) {
    await fetch('/business-type-options', { access, resource: 'orders', capability: 'staff', method: 'GET' })
    await fetch('/logistics-companies', { access })
  }
  await flush()
  assert.equal(reads, 1); assert.equal(requests, 6); assert.deepEqual(c.getSnapshot().resources, {})
})

test('P1-A protected parallel 403 share flight, stable permission fingerprint prevents loops', async () => {
  const gate = deferred(); let reads = 0
  const c = await authenticated({ readSession: () => ++reads === 1 ? Promise.resolve(admin) : gate.promise })
  const fetch = createSessionFetch(c, async () => ({ status: 403 }))
  await Promise.all(Array.from({ length: 8 }, () => fetch('/admin/rules', POLICY_ACCESS)))
  await flush(); assert.equal(reads, 2); assert.equal(c.getSnapshot().resources.policies.blocked, true)
  const instance = c.getSnapshot().workspaceId
  gate.resolve({ ...admin }); await flush()
  assert.equal(c.getSnapshot().resources.policies.status, 'denied')
  assert.equal(c.getSnapshot().workspaceId, instance)
  for (let i = 0; i < 5; i++) await fetch('/admin/rules', POLICY_ACCESS)
  await flush(); assert.equal(reads, 2)
  assert.equal(permissionFingerprint(admin), permissionFingerprint({ ...admin }))
})

test('protected 403 checks only when initiating identity claims capability', async () => {
  let reads = 0
  const c = await authenticated({ readSession: async () => { reads++; return customer } })
  await createSessionFetch(c, async () => ({ status: 403 }))('/admin/rules', POLICY_ACCESS)
  await flush(); assert.equal(reads, 1); assert.deepEqual(c.getSnapshot().resources, {})
})

test('permission revoked locks named area first, then confirms revocation without remounting other pages', async () => {
  const gate = deferred(); let reads = 0
  const c = await authenticated({ readSession: () => ++reads === 1 ? Promise.resolve(admin) : gate.promise })
  await createSessionFetch(c, async () => ({ status: 403 }))('/personnel/accounts', PERSONNEL_ACCESS)
  assert.equal(c.getSnapshot().resources.personnel.blocked, true)
  assert.equal(c.getSnapshot().resources.policies, undefined)
  gate.resolve({ ...admin, can_manage_personnel: false }); await flush()
  assert.equal(c.getSnapshot().identity.can_manage_personnel, false)
  assert.equal(c.getSnapshot().resources.personnel.status, 'revoked')
})

test('refresh failure retains mask; only explicit retry checks again and permits explicit read', async () => {
  let reads = 0
  const c = await authenticated({ readSession: async () => { if (++reads === 2) throw new Error('offline'); return admin } })
  const fetch = createSessionFetch(c, async () => ({ status: 403 }))
  await fetch('/admin/settings', SETTINGS_ACCESS); await flush()
  assert.equal(c.getSnapshot().resources.settings.status, 'error')
  assert.equal(c.getSnapshot().resources.settings.blocked, true)
  await fetch('/admin/settings', SETTINGS_ACCESS); await flush(); assert.equal(reads, 2)
  await c.retryResource('settings')
  assert.equal(reads, 3); assert.equal(c.getSnapshot().resources.settings.blocked, false)
  assert.equal(c.getSnapshot().resources.settings.revision, 1)
})

for (const result of ['success', 'failure', '401']) test('P1-B old bootstrap ' + result + ' cannot commit after a newer login', async () => {
  const old = deferred()
  const c = createSessionController({ readSession: () => old.promise, login: async () => admin })
  const bootstrap = c.bootstrap()
  c.beginBoundary('expired')
  await c.login({ username: 'admin' })
  if (result === 'success') old.resolve(customer)
  else old.reject(Object.assign(new Error('old error'), { status: result === '401' ? 401 : 503 }))
  await bootstrap
  assert.equal(c.getSnapshot().identity, admin); assert.equal(c.getSnapshot().notice, '')
  assert.equal(c.getSnapshot().phase, 'authenticated')
})

for (const result of ['success', 'failure', '401']) test('P1-B old refresh ' + result + '/finally cannot clear the new epoch flight', async () => {
  const old = deferred(), next = deferred(); let reads = 0
  const c = await authenticated({ readSession: () => ++reads === 1 ? Promise.resolve(customer) : reads === 2 ? old.promise : next.promise })
  const oldFlight = c.refresh().catch(() => null); await flush()
  const epoch = c.getSnapshot().epoch
  await c.logout(); await c.login(admin)
  assert.ok(c.getSnapshot().epoch > epoch)
  const newFlight = c.refresh(); await flush()
  assert.notEqual(oldFlight, newFlight)
  if (result === 'success') old.resolve(customer)
  else old.reject(Object.assign(new Error('old failure'), { status: result === '401' ? 401 : 500 }))
  await oldFlight
  assert.equal(c.getSnapshot().refreshFlight.promise, newFlight)
  assert.equal(c.getSnapshot().identity.username, 'admin'); assert.equal(c.getSnapshot().notice, '')
  next.resolve(admin); await newFlight
  assert.equal(c.getSnapshot().refreshFlight, null)
})

test('logout starts boundary synchronously, serialises login and retries failed exit', async () => {
  const gate = deferred(); let logouts = 0, logins = 0
  const c = await authenticated({ logout: () => { logouts++; return gate.promise }, login: async () => { logins++; return admin } })
  const epoch = c.getSnapshot().epoch, pending = c.logout()
  assert.equal(c.getSnapshot().epoch, epoch + 1); assert.equal(c.getSnapshot().phase, 'signingOut')
  assert.equal(await c.login({}), false); assert.equal(await c.logout(), false)
  gate.reject(new Error('offline')); assert.equal(await pending, false)
  assert.equal(c.getSnapshot().phase, 'signingOut'); assert.equal(c.getSnapshot().identity, null)
  assert.equal(await c.login({}), false)
  const retry = c.logout(); assert.equal(logouts, 2); await retry
  assert.equal(logins, 0)
})

test('same username login establishes a new workspace; routine refresh does not', async () => {
  const c = await authenticated(), instance = c.getSnapshot().workspaceId
  await c.refresh(); assert.equal(c.getSnapshot().workspaceId, instance)
  await c.logout(); await c.login({ username: 'admin' })
  assert.ok(c.getSnapshot().workspaceId > instance)
})

test('old business 401/403 events and delayed fetch responses are fenced at epoch', async () => {
  const c = await authenticated(), gate = deferred()
  const epoch = c.getSnapshot().epoch
  const request = createSessionFetch(c, () => gate.promise)('/orders', POLICY_ACCESS).catch(error => error)
  await c.logout(); await c.login(admin)
  c.handleResponse(401, { epoch, access: 'local' })
  c.handleResponse(403, { epoch, access: 'protected', identity: admin, ...POLICY_ACCESS })
  gate.resolve({ status: 401 })
  assert.equal((await request).name, 'AbortError')
  assert.equal(c.getSnapshot().identity.username, 'admin'); assert.deepEqual(c.getSnapshot().resources, {})
})

test('P1-2 logout immediately aborts every in-flight business transport before exit/login resolves', async () => {
  const exit = deferred(), signals = []
  const c = await authenticated({ logout: () => exit.promise })
  const fetch = createSessionFetch(c, (path, { signal }) => {
    signals.push(signal)
    return new Promise((resolve, reject) => signal.addEventListener('abort', () => reject(signal.reason), { once: true }))
  })
  const pending = ['/quote', '/orders', '/reports/export'].map(path => fetch(path).catch(error => error))
  const leaving = c.logout()
  assert.ok(signals.every(signal => signal.aborted), 'abort is synchronous, not a stale-response check')
  assert.equal(c.getSnapshot().phase, 'signingOut')
  assert.ok((await Promise.all(pending)).every(error => error.name === 'AbortError'))
  exit.resolve(); await leaving; await c.login(admin)
  assert.equal(c.requestTicket().signal.aborted, false)
  assert.equal(c.getSnapshot().identity.username, 'admin')
})

test('P1-2 login and expiration rotate the business signal; a normal permission refresh does not', async () => {
  const c = await authenticated()
  const signals = []
  const fetch = createSessionFetch(c, async (path, init) => { signals.push(init.signal); return { status: 200 } })
  await fetch('/orders'); await c.refresh()
  assert.equal(signals[0].aborted, false)
  c.beginBoundary('expired')
  assert.equal(signals[0].aborted, true)
  await fetch('/anonymous-pending')
  const duringAnonymous = signals[1]
  await c.login(admin)
  assert.equal(duringAnonymous.aborted, true)
  await fetch('/new-orders')
  assert.equal(signals[2].aborted, false)
  assert.notEqual(signals[2], signals[0])
})

test('P1-2 re-login aborts an already-issued anonymous-generation request before new login completes', async () => {
  const loginGate = deferred()
  const c = await authenticated({ login: () => loginGate.promise })
  await c.logout()
  let signal
  const pending = createSessionFetch(c, (path, init) => {
    signal = init.signal
    return new Promise((resolve, reject) => signal.addEventListener('abort', () => reject(signal.reason), { once: true }))
  })('/old-generation').catch(error => error)
  const login = c.login(admin)
  assert.equal(c.getSnapshot().phase, 'authenticating')
  assert.equal(signal.aborted, true)
  assert.equal((await pending).name, 'AbortError')
  loginGate.resolve(admin); assert.equal(await login, true)
  assert.equal(c.requestTicket().signal.aborted, false)
})

test('P1-2 caller abort and epoch abort are combined without cancelling unrelated current requests', async () => {
  const c = await authenticated(), caller = new AbortController(), signals = []
  const fetch = createSessionFetch(c, (path, { signal }) => {
    signals.push(signal)
    return new Promise((resolve, reject) => {
      if (signal.aborted) reject(signal.reason)
      else signal.addEventListener('abort', () => reject(signal.reason), { once: true })
    })
  })
  const a = fetch('/with-caller', { signal: caller.signal }).catch(error => error)
  const b = fetch('/without-caller').catch(error => error)
  const reason = new DOMException('caller cancelled', 'AbortError')
  caller.abort(reason)
  assert.equal(signals[0].aborted, true); assert.equal(signals[1].aborted, false)
  assert.equal(await a, reason)
  await c.logout()
  assert.equal(signals[1].aborted, true); assert.equal((await b).name, 'AbortError')
  await c.login(admin)
  const cancelled = fetch('/already-aborted', { signal: caller.signal }).catch(error => error)
  assert.equal(await cancelled, reason)
  assert.equal(c.requestTicket().signal.aborted, false)
})

test('current valid 401 expires session; login 401 is only a login error', async () => {
  const c = await authenticated({ login: async () => { throw Object.assign(new Error('密码错误'), { status: 401 }) } })
  await assert.rejects(createSessionFetch(c, async () => ({ status: 401 }))('/orders'), { name: 'AbortError' })
  assert.equal(c.getSnapshot().phase, 'anonymous')
  await c.login({}); assert.equal(c.getSnapshot().phase, 'anonymous')
  assert.equal(c.getSnapshot().notice, '密码错误')
})

test('resource binding covers GET, DELETE, export and templates without silently classifying business denials', async () => {
  const options = []
  const api = (...args) => options.push(args[3]), fetch = (...args) => options.push(args[1])
  const protectedCalls = protectRequests({ api, sessionFetch: fetch }, POLICY_ACCESS)
  protectedCalls.api('/rules', undefined, 'GET')
  protectedCalls.api('/rules/1', undefined, 'DELETE')
  protectedCalls.sessionFetch('/rules/export'); protectedCalls.sessionFetch('/freight/import/template')
  assert.equal(options.length, 4); assert.ok(options.every(option => option.access === 'protected'))
  protectedCalls.api('/object', undefined, 'GET', { access: 'local' }); assert.equal(options[4].access, 'local')
  assert.equal(protectRequests({ api }, POLICY_ACCESS).api, protectedCalls.api)
})

test('existing single-flight keeps promise identity and clears on both outcomes', async () => {
  const run = createSingleFlight(), gate = deferred(); let calls = 0
  const first = run(() => { calls++; return gate.promise })
  assert.equal(first, run(() => { throw new Error('must not run') }))
  await flush(); assert.equal(calls, 1)
  gate.reject(new Error('offline')); await assert.rejects(first)
  assert.equal(await run(async () => ++calls), 2)
})
