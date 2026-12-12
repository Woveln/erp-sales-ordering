import test from 'node:test'
import assert from 'node:assert/strict'
import { getEventListeners } from 'node:events'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { composeAbortSignals } from './src/abort-signals.js'
import { browserModes, withMissingBrowserApis } from './browser-capabilities.helper.mjs'
import { createPolicyImportApi, isPolicyBatchQuery } from './src/policy-import-batch.js'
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

const policyBatchPath = '/admin/policy-import/rebate-rules/batches/11111111-1111-4111-8111-111111111111'

for (const [name, path, status] of [
  ['preview', '/admin/policy-import/rebate-rules/preview'],
  ['confirm', '/admin/policy-import/gift-rules/confirm', 409],
  ['统一预检', '/admin/policy-import/customer-policies/preview'],
  ['统一确认', '/admin/policy-import/customer-policies/confirm'],
  ['统一未决', policyBatchPath.replace('/rebate-rules/', '/customer-policies/'), 404],
  ['pending', policyBatchPath, 404],
  ['close', policyBatchPath + '/close'],
  ['error', '/admin/policy-import/rebate-rules/confirm', 413],
]) test(`导入 ${name} 迟到响应检测另一标签换号，无需退出另一页`, async () => {
  const delayed = deferred()
  const controller = await authenticated({ logout: async () => assert.fail('must not log out another tab') })
  const epoch = controller.getSnapshot().epoch
  let actualIdentity = admin
  let verified = 0
  const request = createPolicyImportApi({
    controller, epoch, account: admin.username,
    api: requestedPath => { assert.equal(requestedPath, path); return delayed.promise },
    sessionFetch: (target, options, consume) => {
      assert.deepEqual([target, options], ['/auth/session', { cache: 'no-store' }])
      verified++
      return consume({ ok: true, json: async () => actualIdentity })
    },
  })
  const pending = assert.rejects(request(path), { name: 'AbortError' })
  actualIdentity = { ...admin, username: 'other-admin' }
  if (status) delayed.reject(Object.assign(new Error('old result'), { status, body: {} }))
  else delayed.resolve({ actor: admin.username })
  await pending
  assert.equal(verified, 1)
  const snapshot = controller.getSnapshot()
  assert.equal(snapshot.phase, 'anonymous')
  assert.match(snapshot.notice, /登录账号已变更.*本标签页重新登录原账号/)
  assert.ok(snapshot.epoch > epoch)
})

test('导入账号不符立即进入本地登录，刷新提示与权限失败保留各自路径', async () => {
  for (const [status, code] of [[409, 'import_account_mismatch'], [409, 'import_account_required'], [403, undefined]]) {
    const controller = await authenticated()
    const error = Object.assign(new Error('原错误'), { status, body: { code } })
    let verified = 0
    const request = createPolicyImportApi({
      controller, epoch: controller.getSnapshot().epoch, account: admin.username,
      api: async () => { throw error },
      sessionFetch: (path, options, consume) => {
        verified++
        return consume({ ok: true, json: async () => admin })
      },
    })
    if (code === 'import_account_mismatch') {
      await assert.rejects(request(policyBatchPath), { name: 'AbortError' })
      assert.equal(controller.getSnapshot().phase, 'anonymous')
    } else {
      await assert.rejects(request(policyBatchPath), reason => reason === error)
      assert.equal(controller.getSnapshot().phase, 'authenticated')
    }
    assert.equal(verified, Number(code === 'import_account_required'))
  }
})

test('账号复查单独读取且不更新页面身份，查询失败及同账号重登拦截旧结果', async () => {
  const controller = await authenticated()
  const epoch = controller.getSnapshot().epoch
  const delayed = deferred()
  const request = createPolicyImportApi({
    controller, epoch, account: admin.username, api: async () => ({ actor: admin.username }),
    sessionFetch: (...args) => {
      assert.deepEqual(args.slice(0, 2), ['/auth/session', { cache: 'no-store' }])
      return delayed.promise
    },
  })
  const failed = assert.rejects(request(policyBatchPath), /暂无法核对登录账号/)
  await flush()
  delayed.reject(new TypeError('offline'))
  await failed
  assert.equal(controller.getSnapshot().identity, admin)
  const old = deferred()
  const late = createPolicyImportApi({
    controller, epoch, account: admin.username, api: () => old.promise,
    sessionFetch: () => assert.fail('old epoch must not read a new session'),
  })
  const rejected = assert.rejects(late(policyBatchPath), { name: 'AbortError' })
  await controller.logout()
  await controller.login(admin)
  old.resolve({ actor: admin.username })
  await rejected
  await assert.rejects(late(policyBatchPath), { name: 'AbortError' })
  assert.equal(controller.getSnapshot().identity.username, admin.username)
  assert.equal(isPolicyBatchQuery(policyBatchPath), true)
  assert.equal(isPolicyBatchQuery(policyBatchPath.replace('/rebate-rules/', '/customer-policies/')), true)
  assert.equal(isPolicyBatchQuery(policyBatchPath + '/close'), false)
  assert.equal(isPolicyBatchQuery('/admin/policy-import/category/batches/id'), false)
})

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

// Run real callers with the browser capability removed, not a global polyfill.
const nativeAny = AbortSignal.any
async function withSignalAny(any, task) {
  const descriptor = Object.getOwnPropertyDescriptor(AbortSignal, 'any')
  Object.defineProperty(AbortSignal, 'any', { ...descriptor, value: any })
  try { return await task() } finally { Object.defineProperty(AbortSignal, 'any', descriptor) }
}
const abortable = (path, { signal }) => new Promise((resolve, reject) => {
  if (signal.aborted) reject(signal.reason)
  else signal.addEventListener('abort', () => reject(signal.reason), { once: true })
})

for (const mode of browserModes) {
  test(`catalog and option response bodies reach the active session (${mode})`, () => withMissingBrowserApis(mode, async () => {
    const session = await authenticated(), caller = new AbortController()
    const fetch = createSessionFetch(session, async (path, { signal }) => ({
      status: 200, json: async () => { assert.equal(signal.aborted, false); return { path } },
    }))
    for (const path of ['/customers', '/products', '/logistics-companies', '/invoice-options', '/business-type-options']) {
      const result = await fetch(path, { access: 'optional', signal: caller.signal }, response => response.json())
      assert.deepEqual(result, { path })
    }
    assert.equal(getEventListeners(session.requestTicket().signal, 'abort').length, 0)
    assert.equal(getEventListeners(caller.signal, 'abort').length, 0)
  }))
}

for (const [mode, any] of [['native', nativeAny], ['fallback', undefined]]) {
  test('abort compatibility ' + mode + ': logistics, invoice and business options reach transport', () => withSignalAny(any, async () => {
    const c = await authenticated(), seen = []
    const fetch = createSessionFetch(c, async (path, { signal }) => {
      assert.equal(signal.aborted, false); seen.push(path); return { status: 200 }
    })
    for (const path of ['/logistics-companies', '/invoice-options', '/business-type-options']) {
      assert.equal((await fetch(path, { access: 'optional', signal: new AbortController().signal })).status, 200)
    }
    assert.equal(seen.length, 3)
    assert.equal(AbortSignal.any, any, 'no global polyfill or mutation')
  }))

  test('abort compatibility ' + mode + ': caller, session and timeout cancel with first reason', () => withSignalAny(any, async () => {
    for (const source of ['caller', 'session', 'timeout']) {
      const c = await authenticated(), caller = new AbortController(), deadline = new AbortController()
      const resource = composeAbortSignals([deadline.signal, caller.signal])
      let observed
      const pending = createSessionFetch(c, (path, init) => {
        observed = init.signal; return abortable(path, init)
      })('/products', { signal: resource.signal }).catch(error => error)
      const reason = new DOMException(source, source === 'timeout' ? 'TimeoutError' : 'AbortError')
      if (source === 'session') await c.logout()
      else if (source === 'caller') caller.abort(reason)
      else {
        const timer = setTimeout(() => deadline.abort(reason), 1)
        try { assert.equal(await pending, reason) } finally { clearTimeout(timer) }
      }
      assert.equal(observed.aborted, true)
      const first = observed.reason
      assert.equal(await pending, first)
      if (source !== 'session') assert.equal(first, reason)
      caller.abort(new Error('later caller')); deadline.abort(new Error('later timeout'))
      await c.logout()
      assert.equal(observed.reason, first)
      resource.dispose()
    }
  }))

  test('abort compatibility ' + mode + ': already-aborted inputs use array order and never abort sources', () => withSignalAny(any, async () => {
    const a = new AbortController(), b = new AbortController(), live = new AbortController()
    b.abort(new Error('earlier in time')); a.abort(new Error('first in array'))
    const combined = composeAbortSignals([live.signal, a.signal, b.signal])
    assert.equal(combined.signal.aborted, true)
    assert.equal(combined.signal.reason, a.signal.reason)
    assert.equal(live.signal.aborted, false)
    combined.dispose()
    const c = await authenticated()
    assert.equal(await createSessionFetch(c, abortable)('/cancelled', { signal: b.signal }).catch(error => error), b.signal.reason)
    assert.equal(c.requestTicket().signal.aborted, false)
  }))

  test('abort compatibility ' + mode + ': session abort still reaches a pending response body', () => withSignalAny(any, async () => {
    const c = await authenticated(), caller = new AbortController(), reading = deferred()
    let observed
    const pending = createSessionFetch(c, async (path, init) => {
      observed = init.signal
      return { status: 200, json: () => { reading.resolve(); return abortable(path, init) } }
    })('/products', { signal: caller.signal }, response => response.json()).catch(error => error)
    await reading.promise
    assert.equal(observed.aborted, false)
    await c.logout()
    assert.equal(observed.aborted, true)
    assert.equal((await pending).name, 'AbortError')
  }))
}

test('real useResource hook without AbortSignal.any keeps caller/unmount/timeout cancellation and cleans up', () => withSignalAny(undefined, async () => {
  const source = readFileSync(new URL('./src/main.jsx', import.meta.url), 'utf8')
  const hookSource = source.slice(source.indexOf('function useResource('), source.indexOf('\nexport function OrderEditor('))
  for (const outcome of ['success', 'failure', 'caller', 'timeout', 'unmount', 'before-debounce']) {
    const c = await authenticated(), caller = new AbortController(), timers = new Map(), updates = [], signals = []
    const failure = new Error('read failed'), gate = deferred()
    let effect, nextTimer = 0
    const fetch = createSessionFetch(c, (path, init) => {
      signals.push(init.signal)
      return ['success', 'failure'].includes(outcome) ? gate.promise : abortable(path, init)
    })
    // Run the unchanged production hook with a deterministic effect/timer harness, not a copied helper.
    const useResource = runInNewContext(hookSource + '\nuseResource', {
      useState: () => [null, value => updates.push(value)],
      useEffect: fn => { effect = fn }, AbortController, AbortSignal, composeAbortSignals,
      api: (path, data, method, options) => fetch(path, options, response => response.json()),
      resourceErrorMessage: error => error.message,
      setTimeout: (fn, ms) => { const id = ++nextTimer; timers.set(id, { fn, ms }); return id },
      clearTimeout: id => timers.delete(id),
    })
    useResource('/invoice-options', 0, 30000, { signal: caller.signal })
    const cleanup = effect()
    const fire = ms => [...timers.values()].find(timer => timer.ms === ms).fn()
    if (outcome === 'before-debounce') {
      cleanup(); assert.equal(timers.size, 0); assert.equal(signals.length, 0)
    } else {
      fire(140)
      if (outcome === 'success') gate.resolve({ status: 200, json: async () => ({ options: ['模拟票据'] }) })
      if (outcome === 'failure') gate.reject(failure)
      if (outcome === 'caller') caller.abort(new Error('caller cancelled'))
      if (outcome === 'timeout') fire(30000)
      if (outcome === 'unmount') cleanup()
      await flush()
      if (outcome === 'success') assert.ok(updates.some(value => value?.options?.[0] === '模拟票据'))
      if (outcome === 'failure') assert.ok(updates.includes(failure.message))
      if (['caller', 'timeout', 'unmount'].includes(outcome)) assert.equal(signals[0].aborted, true)
      cleanup()
    }
    assert.equal(getEventListeners(caller.signal, 'abort').length, 0)
    assert.equal(getEventListeners(c.requestTicket().signal, 'abort').length, 0)
    assert.equal(timers.size, 0)
  }
}))

test('fallback listeners are removed on success, rejection, body failure, abort and explicit disposal', () => withSignalAny(undefined, async () => {
  const c = await authenticated(), epoch = c.requestTicket().signal, caller = new AbortController()
  const count = signal => getEventListeners(signal, 'abort').length
  for (const outcome of ['success', 'rejection', 'sync throw', 'body failure']) {
    const gate = deferred(), failure = new Error(outcome)
    const request = createSessionFetch(c, () => {
      if (outcome === 'sync throw') throw failure
      return gate.promise
    })('/options', { signal: caller.signal }, response => {
      if (outcome === 'body failure') throw failure
      return response
    })
    if (outcome !== 'sync throw') { assert.equal(count(epoch), 1); assert.equal(count(caller.signal), 1) }
    if (outcome === 'rejection') gate.reject(failure)
    else gate.resolve({ status: 200 })
    if (outcome === 'success') await request
    else await assert.rejects(request, error => error === failure)
    assert.equal(count(epoch), 0); assert.equal(count(caller.signal), 0)
  }
  const a = new AbortController(), b = new AbortController()
  const combined = composeAbortSignals([a.signal, b.signal, a.signal])
  assert.equal(count(a.signal), 1); assert.equal(count(b.signal), 1)
  a.abort(new Error('first'))
  assert.equal(count(a.signal), 0); assert.equal(count(b.signal), 0)
  const first = combined.signal.reason
  b.abort(new Error('second'))
  assert.equal(combined.signal.reason, first)
  combined.dispose(); combined.dispose()
  const live = new AbortController(), other = new AbortController()
  const disposed = composeAbortSignals([live.signal, other.signal])
  disposed.dispose(); disposed.dispose()
  assert.equal(count(live.signal), 0); assert.equal(count(other.signal), 0)
  live.abort()
  assert.equal(disposed.signal.aborted, false)
}))

test('native composition is preferred and native errors are not swallowed', async () => {
  const a = new AbortController(), b = new AbortController(), inputs = [a.signal, b.signal]
  let calls = 0, result
  await withSignalAny(function (signals) {
    calls++; assert.equal(this, AbortSignal); assert.equal(signals, inputs)
    return (result = nativeAny.call(this, signals))
  }, () => {
    const composed = composeAbortSignals(inputs)
    assert.equal(composed.signal, result); composed.dispose()
  })
  assert.equal(calls, 1)
  const failure = new Error('native failure')
  await withSignalAny(() => { throw failure }, async () => {
    assert.throws(() => composeAbortSignals(inputs), error => error === failure)
    await assert.rejects(createSessionFetch(await authenticated(), async () => ({ status: 200 }))('/options', { signal: a.signal }), error => error === failure)
  })
})

test('existing single-flight keeps promise identity and clears on both outcomes', async () => {
  const run = createSingleFlight(), gate = deferred(); let calls = 0
  const first = run(() => { calls++; return gate.promise })
  assert.equal(first, run(() => { throw new Error('must not run') }))
  await flush(); assert.equal(calls, 1)
  gate.reject(new Error('offline')); await assert.rejects(first)
  assert.equal(await run(async () => ++calls), 2)
})
