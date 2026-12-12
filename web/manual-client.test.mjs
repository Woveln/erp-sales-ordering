import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createManualLoader, fetchManualCatalog, narrowManualCatalog, validateManualCatalog } from './src/manual/client.js'
import { manualIdentityKey } from './src/manual/index.js'
import { createSessionController, createSessionFetch } from './src/session-refresh.js'
import { loadManualTopics } from './manual-topics.mjs'
import { loadManualAssets } from './manual-assets.mjs'
import { manualCatalogFixture } from './manual-contract.helper.mjs'
import { browserModes, withMissingBrowserApis } from './browser-capabilities.helper.mjs'

const admin = { username: '沈禾', role: 'admin', staff: true, can_open_order: true, can_manage_rules: true,
  can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true,
  can_use_manual_terms: true, can_submit_contract: true, can_lookup_contract: true }
const staff = { username: '林禾', role: 'staff', staff: true, can_open_order: true }
const customer = { username: '青谷', role: 'customer', staff: false, can_open_order: true }
const registry = await loadManualTopics()
const assets = await loadManualAssets(registry)
const catalog = identity => manualCatalogFixture(identity, registry, assets)
const response = value => ({ ok: true, status: 200, json: async () => value })
const flush = () => new Promise(resolve => setImmediate(resolve))

for (const mode of browserModes) {
  test(`manual loading and account switch (${mode})`, async () => {
    const adminCatalog = catalog(admin), customerCatalog = catalog(customer)
    await withMissingBrowserApis(mode, async () => {
      const session = createSessionController({ readSession: async () => admin, login: async () => customer, logout: async () => {} })
      await session.bootstrap()
      const oldBody = Promise.withResolvers(), reading = Promise.withResolvers()
      let calls = 0, oldSignal
      const loader = createManualLoader({ request: manualRequestOver(session, async (path, { signal }) => {
        assert.equal(path, '/manual')
        if (++calls === 1) return response(adminCatalog)
        if (calls === 3) return response(customerCatalog)
        oldSignal = signal
        return { ok: true, status: 200, json: () => { reading.resolve(); return oldBody.promise } }
      }) })
      await loader.load(admin, session.getSnapshot().epoch)
      assert.equal(loader.getSnapshot().phase, 'ready')
      assert.ok(loader.getSnapshot().catalog.topics.some(topic => topic.id === 'settings'))

      const old = loader.load(admin, session.getSnapshot().epoch)
      await reading.promise
      await session.logout()
      loader.reset()
      assert.equal(oldSignal.aborted, true)
      assert.equal(loader.getSnapshot().catalog, null)
      await session.login({})
      await loader.load(customer, session.getSnapshot().epoch)
      const current = loader.getSnapshot()
      assert.equal(current.phase, 'ready')
      assert.deepEqual(current.catalog.topics.map(topic => topic.id), ['customer-buy', 'customer-orders'])
      assert.deepEqual(current.catalog.images, {})
      oldBody.resolve(adminCatalog)
      await old
      assert.equal(loader.getSnapshot(), current)
    })
  })
}

test('runtime fetch uses the frozen endpoint, same-origin Cookie and no-store', async () => {
  let request
  const result = await fetchManualCatalog(async (url, options) => { request = { url, ...options }; return response(catalog(admin)) })
  assert.equal(request.url, '/api/manual')
  assert.equal(request.credentials, 'same-origin')
  assert.equal(request.cache, 'no-store')
  assert.equal(request.headers.accept, 'application/json')
  assert.ok(request.signal instanceof AbortSignal)
  assert.ok(result.topics.length > 0)
  assert.equal(JSON.stringify(result).includes('"gate"'), false)
})

test('account switch clears content immediately; an old response cannot replace the new identity', async () => {
  const old = Promise.withResolvers(), next = Promise.withResolvers()
  const signals = []
  const pending = [old, next]
  const loader = createManualLoader({ request: (_, { signal }) => { signals.push(signal); return pending.shift().promise } })
  const first = loader.load(admin, 1)
  const second = loader.load(customer, 2)
  assert.equal(signals[0].aborted, true)
  assert.equal(loader.getSnapshot().catalog, null)
  old.resolve(response(catalog(admin)))
  await first
  assert.equal(loader.getSnapshot().phase, 'loading')
  next.resolve(response(catalog(customer)))
  await second
  assert.deepEqual(loader.getSnapshot().catalog.topics.map(topic => topic.id), ['customer-buy', 'customer-orders'])
  assert.deepEqual(loader.getSnapshot().catalog.images, {})
  assert.equal(loader.getSnapshot().key, manualIdentityKey(customer, 2))
})

test('same-role switch, logout and unmount fence delayed response bodies as well as headers', async () => {
  const body = Promise.withResolvers()
  let changes = 0
  const loader = createManualLoader({ request: async () => ({ ok: true, status: 200, json: () => body.promise }), onChange: () => { changes += 1 } })
  const old = loader.load(staff, 1)
  await flush()
  loader.reset()
  assert.equal(loader.getSnapshot().catalog, null)
  body.resolve(catalog(staff))
  await old
  assert.equal(loader.getSnapshot().phase, 'idle')
  const nextBody = Promise.withResolvers()
  const other = createManualLoader({ request: async () => ({ ok: true, status: 200, json: () => nextBody.promise }) })
  const request = other.load({ ...staff, username: '周宁' }, 2)
  await flush()
  other.dispose()
  nextBody.resolve(catalog(staff))
  await request
  assert.equal(other.getSnapshot().phase, 'idle')
  assert.equal(other.getSnapshot().catalog, null)
  assert.equal(changes, 2)
})

test('loss of permissions replaces the active request and does not resurrect a protected variant', async () => {
  const old = Promise.withResolvers()
  let calls = 0
  const readonly = { ...admin, can_manage_rules: false, can_open_order: false, can_manage_settings: false, can_manage_personnel: false }
  const loader = createManualLoader({ request: () => ++calls === 1 ? old.promise : Promise.resolve(response(catalog(readonly))) })
  const first = loader.load(admin, 1)
  await loader.load(readonly, 1)
  const ready = loader.getSnapshot()
  assert.ok(!ready.catalog.topics.some(topic => ['sales-entry', 'drafts', 'settings', 'personnel'].includes(topic.id)))
  assert.equal(ready.catalog.topics.find(topic => topic.id === 'gift-split').key, 'orders')
  old.resolve(response(catalog(admin)))
  await first
  assert.equal(loader.getSnapshot(), ready)
})

test('unknown/contradictory identities make zero requests and have no inline fallback', async () => {
  let requests = 0
  const loader = createManualLoader({ request: async () => { requests += 1; return response(catalog(admin)) } })
  for (const identity of [null, undefined, {}, { role: 'staff', staff: false }, { role: 'alien', staff: true }]) {
    await loader.load(identity)
    assert.equal(loader.getSnapshot().phase, 'empty')
    assert.equal(loader.getSnapshot().catalog, null)
  }
  assert.equal(requests, 0)
})

test('non-200, unreadable JSON, malformed catalog and transport failures close the library without a stale fallback', async () => {
  const failures = [
    ...[401, 403, 404, 503].map(status => async () => ({ ok: false, status, json: async () => ({ error: 'secret upstream path' }) })),
    async () => { throw new Error('secret network detail') },
    async () => ({ ok: true, json: async () => { throw new Error('secret JSON detail') } }),
    async () => response({ version: 1, topics: [], images: { unsafe: '//other.invalid/image.png' } }),
  ]
  for (const failing of failures) {
    let first = true
    const loader = createManualLoader({ request: (...args) => first ? (first = false, Promise.resolve(response(catalog(admin)))) : failing(...args) })
    await loader.load(admin, 1)
    assert.equal(loader.getSnapshot().phase, 'ready')
    const retry = loader.load(admin, 1)
    assert.equal(loader.getSnapshot().catalog, null)
    await retry
    assert.equal(loader.getSnapshot().phase, 'error')
    assert.equal(loader.getSnapshot().catalog, null)
    assert.doesNotMatch(loader.getSnapshot().error, /secret|unsafe|http|\/manual\//)
  }
})

test('runtime contract refuses gate/variants, duplicate IDs, foreign paths and leaked metadata', () => {
  for (const mutate of [
    value => { value.version = 2 },
    value => { Object.setPrototypeOf(value, { version: value.version }); delete value.version },
    value => { value.topics.push(value.topics[0]) },
    value => { value.topics[0].gate = 'internal' },
    value => { value.topics[0].variants = [] },
    value => { value.topics[0].steps[0].url = 'https://other.invalid' },
    value => { value.images.extra = '/manual/extra.000000000000.png' },
    value => { const stem = Object.keys(value.images)[0]; value.images[stem] = '/manual/different.000000000000.png' },
  ]) {
    const value = structuredClone(catalog(admin))
    mutate(value)
    assert.throws(() => validateManualCatalog(value), /手册暂时无法加载/)
  }
})

test('client narrows topic, variant, group and image mappings without importing the full registry', () => {
  const mixed = catalog(admin)
  mixed.topics.push(...catalog(customer).topics)
  const current = narrowManualCatalog(customer, validateManualCatalog(mixed))
  assert.deepEqual(current.topics.map(topic => topic.id), ['customer-buy', 'customer-orders'])
  assert.deepEqual(current.images, {})
  const reduced = narrowManualCatalog(staff, mixed)
  assert.ok(!reduced.topics.some(topic => ['settings', 'personnel', 'rebate-report', 'gift-split'].includes(topic.id)))
  assert.ok(Object.keys(reduced.images).every(stem => reduced.topics.some(topic => topic.steps.some(step => step.image?.stem === stem))))
})

test('real session controller expires on 401 and rejects a post-logout body before it can update the manual', async () => {
  const controller = createSessionController({ readSession: async () => admin, logout: async () => {} })
  await controller.bootstrap()
  let phase = 'ready'
  const request = createSessionFetch(controller, async () => phase === 'expired' ? { ok: false, status: 401 } : response(catalog(admin)))
  const loader = createManualLoader({ request })
  await loader.load(admin, controller.getSnapshot().epoch)
  assert.equal(loader.getSnapshot().phase, 'ready')
  phase = 'expired'
  await loader.load(admin, controller.getSnapshot().epoch)
  assert.equal(controller.getSnapshot().phase, 'anonymous')
  assert.equal(loader.getSnapshot().catalog, null)
  assert.equal(loader.getSnapshot().phase, 'error')
})

// PR66 兼容：旧浏览器没有 AbortSignal.any 时，自动组合仍要释放监听并让退出中断正文。
const withSignalAny = async (any, run) => {
  const descriptor = Object.getOwnPropertyDescriptor(AbortSignal, 'any')
  try {
    if (any === undefined) delete AbortSignal.any
    else Object.defineProperty(AbortSignal, 'any', { configurable: true, writable: true, value: any })
    return await run()
  } finally {
    if (descriptor) Object.defineProperty(AbortSignal, 'any', descriptor)
    else delete AbortSignal.any
  }
}
const { getEventListeners } = await import('node:events')
const hangUntilAbort = signal => new Promise((resolve, reject) => {
  if (signal.aborted) reject(signal.reason)
  else signal.addEventListener('abort', () => reject(signal.reason), { once: true })
})

const manualRequestOver = (session, transport) => {
  const sessionFetch = createSessionFetch(session, transport)
  // 与 main.jsx 的 manualRequest 同形：正文读取留在 consume 内，组合信号才能覆盖到 body。
  return (path, options) => sessionFetch(path.slice('/api'.length), options, async response => {
    if (!response.ok) return response
    const body = await response.json()
    return { ok: true, status: response.status, json: async () => body }
  })
}

test('without AbortSignal.any an aborted manual request rejects instead of waiting for the deadline', () => withSignalAny(undefined, async () => {
  assert.equal(AbortSignal.any, undefined)
  const controller = new AbortController()
  const pending = fetchManualCatalog((path, { signal }) => { controller.abort(signal.reason); return hangUntilAbort(signal) }, { signal: controller.signal })
  await assert.rejects(pending, error => error?.name === 'AbortError' || /手册/.test(error?.message))
  assert.equal(getEventListeners(controller.signal, 'abort').length, 0)
}))

test('a caller abort still rejects as AbortError when AbortSignal.reason is unavailable', async () => {
  const payload = catalog(admin)
  const descriptor = Object.getOwnPropertyDescriptor(AbortSignal.prototype, 'reason')
  delete AbortSignal.prototype.reason
  try {
    const caller = new AbortController()
    const pending = fetchManualCatalog(async () => ({ ok: true, json: async () => {
      caller.abort()
      return payload
    } }), { signal: caller.signal })
    await assert.rejects(pending, { name: 'AbortError' })
  } finally {
    Object.defineProperty(AbortSignal.prototype, 'reason', descriptor)
  }
})

test('without AbortSignal.any logout interrupts a body still streaming and unmount releases listeners', () => withSignalAny(undefined, async () => {
  const session = createSessionController({ readSession: async () => admin, logout: async () => {} })
  await session.bootstrap()
  let started = 0
  const transport = (path, init) => { started += 1; return { ok: true, status: 200, json: () => hangUntilAbort(init.signal) } }
  const epochSignal = session.requestTicket().signal
  const loader = createManualLoader({ request: manualRequestOver(session, transport) })
  const request = loader.load(admin, session.getSnapshot().epoch)
  await flush(); assert.equal(started, 1)
  await session.logout()
  await request
  assert.equal(loader.getSnapshot().catalog, null)
  assert.equal(loader.getSnapshot().phase, 'error')
  assert.equal(getEventListeners(epochSignal, 'abort').length, 0)

  const reloaded = createManualLoader({ request: manualRequestOver(session, transport) })
  const stuck = reloaded.load(admin, 1)
  await flush(); assert.equal(started, 2)
  reloaded.dispose()
  await stuck
  assert.equal(reloaded.getSnapshot().catalog, null)
  assert.equal(getEventListeners(session.requestTicket().signal, 'abort').length, 0)
}))

test('manual deadline stays active through the body and releases timers and listeners on completion', async context => {
  const payload = catalog(admin)
  context.mock.timers.enable({ apis: ['setTimeout'] })
  await withMissingBrowserApis('all six', async () => {
    for (const outcome of ['success', 'failure', 'caller', 'deadline', 'late body']) {
      const caller = new AbortController(), body = Promise.withResolvers(), reading = Promise.withResolvers()
      const callerReason = new Error('caller cancelled')
      let requestSignal
      const pending = fetchManualCatalog(async (path, { signal }) => {
        requestSignal = signal
        return { ok: true, json: () => {
          reading.resolve()
          return ['deadline', 'caller'].includes(outcome) ? hangUntilAbort(signal) : body.promise
        } }
      }, { signal: caller.signal })
      const result = pending.catch(error => error)
      await flush()
      assert.ok(requestSignal)
      await reading.promise
      context.mock.timers.tick(19999)
      assert.equal(requestSignal.aborted, false)
      if (outcome === 'caller') caller.abort(callerReason)
      if (outcome === 'deadline' || outcome === 'late body') {
        context.mock.timers.tick(1)
        assert.equal(requestSignal.reason?.name, 'TimeoutError')
      }
      if (outcome === 'failure') body.reject(new Error('private transport detail'))
      else body.resolve(payload)
      if (outcome === 'success') assert.equal(await result, payload)
      else if (outcome === 'caller') assert.equal(await result, callerReason)
      else assert.equal((await result).message, '手册暂时无法加载，请稍后重试。')
      assert.equal(getEventListeners(caller.signal, 'abort').length, 0)
      context.mock.timers.tick(20000)
      if (outcome === 'success' || outcome === 'failure') assert.equal(requestSignal.aborted, false)
    }
  })
})
