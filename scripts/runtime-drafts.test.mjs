import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import path from 'node:path'
import process from 'node:process'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const draftsScriptPath = path.join(root, 'scripts/runtime-drafts.sh')
const checkerPath = path.join(root, 'scripts/check-runtime-drafts.mjs')
const compatScriptPath = path.join(root, 'scripts/runtime-compat.sh')
const baseVersion = readFileSync(path.join(root, 'VERSION'), 'utf8').trim()

const OLD_IMAGE_ID = 'sha256:a2b35079ab8b3f1ce309fc4f8299853b031463fea623108a69cc1a635c35e464'
const OLD_BINARY_SHA = '074aa7393db641009be55be0b8ce6b2938635be3b7315e28481d3bdc21791226'
const OLD_REVISION = '6e76a4b1dbe3bc0ecc9da696b89724d15e338444'

function draftId(index) {
  return `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`
}

function customer(index) {
  return `runtime-${index}`
}

function remark(index) {
  return `runtime-concurrency-${index}`
}

function uniqueToken(number) {
  return `11111111-1111-4111-8111-${String(number).padStart(12, '0')}`
}

function createBarrier(count, timeoutMs) {
  let arrived = 0
  const waiters = []
  return () =>
    new Promise((resolve) => {
      arrived += 1
      if (arrived >= count) {
        for (const waiter of waiters) waiter.release(true)
        waiters.length = 0
        resolve(true)
        return
      }
      let settled = false
      const waiter = {
        release(value) {
          if (settled) return
          settled = true
          clearTimeout(timer)
          resolve(value)
        },
      }
      const timer = setTimeout(() => waiter.release(false), timeoutMs)
      waiters.push(waiter)
    })
}

function readRequestBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = []
    req.on('data', (chunk) => chunks.push(chunk))
    req.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')))
    req.on('error', reject)
  })
}

function parseSessionCookie(req) {
  const header = req.headers.cookie
  if (typeof header !== 'string') return null
  const matches = header
    .split(';')
    .map((part) => part.trim())
    .filter((part) => part.startsWith('sales_session='))
  if (matches.length !== 1) return null
  const token = matches[0].slice('sales_session='.length).toLowerCase()
  if (
    !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(token)
  ) {
    return null
  }
  return token
}

function makeSummary(index) {
  return {
    id: draftId(index),
    revision: `revision-${index}`,
    updated_at: '2026-12-16T12:00:00+08:00',
    customer_name: customer(index),
    item_count: 0,
    note: 'line1\nline2 "quoted" 中文',
  }
}

function makeDetail(index) {
  return {
    id: draftId(index),
    revision: `revision-${index}`,
    updated_at: '2026-12-16T12:00:00+08:00',
    customer_name: customer(index),
    item_count: 0,
    note: 'line1\nline2 "quoted" 中文',
    draft: {
      order_number: `DRAFT-${index}`,
      header: { note: 'a\tb', extra: [1, 2] },
      customer_id: null,
      customer_name: customer(index),
      address: '',
      delivery_method: null,
      remark: remark(index),
      items: [],
    },
  }
}

function evalFault(spec, index) {
  if (!spec) return null
  if (typeof spec === 'function') return spec(index)
  if (spec.index !== undefined) {
    const indices = Array.isArray(spec.index) ? spec.index : [spec.index]
    if (!indices.includes(index)) return null
  }
  return spec
}

function applyListFault(rows, fault) {
  const copy = rows.map((row) => ({ ...row }))
  switch (fault.kind) {
    case 'count11':
      return { body: copy.slice(0, 11) }
    case 'count13':
      return { body: [...copy, { ...copy[0] }] }
    case 'duplicateId':
      copy[1].id = copy[0].id
      return { body: copy }
    case 'unknownId':
      copy[0].id = draftId(99)
      return { body: copy }
    case 'swapIds': {
      const first = copy[0].id
      copy[0].id = copy[1].id
      copy[1].id = first
      return { body: copy }
    }
    case 'objectWrapper':
      return { body: { items: copy } }
    case 'rowArray':
      copy[0] = [copy[0]]
      return { body: copy }
    case 'trailingGarbage':
      return { raw: `${JSON.stringify(copy)}x` }
    case 'stringCount':
      copy[0].item_count = '0'
      return { body: copy }
    default:
      throw new Error(`unknown list fault ${fault.kind}`)
  }
}

async function createMock(options = {}) {
  const stats = {
    phase: options.readPhase ? 'read' : 'write',
    write: { login: 0, put: 0, get: 0, list: 0 },
    read: { login: 0, put: 0, get: 0, list: 0 },
    loginTotal: 0,
    putTotal: 0,
    getTotal: 0,
    listTotal: 0,
    concurrentLogin: 0,
    concurrentPut: 0,
    maxConcurrentLogin: 0,
    maxConcurrentPut: 0,
    redirectHits: 0,
  }
  const issuedTokens = new Set()
  const tokenDraft = new Map()
  const drafts = new Map()
  if (options.readPhase) {
    for (let index = 1; index <= 12; index += 1) {
      drafts.set(draftId(index), makeDetail(index))
    }
  }
  const indexById = new Map()
  for (let index = 1; index <= 12; index += 1) {
    indexById.set(draftId(index), index)
  }
  const loginBarrier =
    options.barrier === 'login'
      ? createBarrier(12, options.barrierTimeout ?? 3000)
      : null
  const putBarrier =
    options.barrier === 'put'
      ? createBarrier(12, options.barrierTimeout ?? 3000)
      : null

  function loginBody() {
    const body = {
      username: 'admin',
      role: 'admin',
      provider: 'local',
      staff: true,
      note: 'line1\nline2 "quoted" 中文',
    }
    return options.loginMutate ? options.loginMutate(body) : body
  }

  function sendJson(res, status, value, extra = {}) {
    if (res.destroyed || res.writableEnded) return
    const body =
      extra.raw !== undefined
        ? extra.raw
        : JSON.stringify(value, null, extra.pretty ? 2 : 0)
    res.writeHead(status, {
      'Content-Type': 'application/json',
      ...(extra.headers ?? {}),
    })
    res.end(body)
  }

  function redirectHeaders(pathname, url, fault) {
    if (fault?.status !== 302) return {}
    const target = new URL(pathname, `http://127.0.0.1:${port}`)
    target.searchParams.set('__redirected', '1')
    void url
    return { Location: `${target.pathname}${target.search}` }
  }

  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url, `http://127.0.0.1:${port}`)
      const pathname = url.pathname
      const method = req.method
      const bodyText = method === 'POST' || method === 'PUT' ? await readRequestBody(req) : ''
      void bodyText
      const bypass = url.searchParams.get('__redirected') === '1'
      const phase = stats.phase

      if (pathname === '/api/health' && method === 'GET') {
        const health = options.health ?? { status: 200, body: { status: 'ok' } }
        sendJson(res, health.status, health.body, { pretty: health.pretty })
        return
      }
      if (pathname === '/' && method === 'GET') {
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
        res.end('<!doctype html><div id="root"></div>')
        return
      }
      if ((pathname === '/api/customers' || pathname === '/api/manual') && method === 'GET') {
        const token = parseSessionCookie(req)
        if (!token || !issuedTokens.has(token)) {
          sendJson(res, 401, {})
          return
        }
        sendJson(res, 200, {})
        return
      }
      if (pathname === '/api/auth/login' && method === 'POST') {
        if (bypass) stats.redirectHits += 1
        stats.loginTotal += 1
        const loginNumber = stats.loginTotal
        stats[phase].login += 1
        stats.concurrentLogin += 1
        stats.maxConcurrentLogin = Math.max(stats.maxConcurrentLogin, stats.concurrentLogin)
        if (loginBarrier && !bypass) {
          const released = await loginBarrier()
          stats.concurrentLogin -= 1
          if (!released) {
            sendJson(res, 500, loginBody(), { pretty: options.pretty })
            return
          }
        } else {
          stats.concurrentLogin -= 1
        }
        const fault = bypass || !options.loginFault ? null : options.loginFault(loginNumber)
        if (fault?.destroy) {
          res.destroy()
          return
        }
        const status = fault?.status ?? 200
        if (status !== 200) {
          sendJson(res, status, loginBody(), {
            pretty: options.pretty,
            headers: redirectHeaders(pathname, url, fault),
          })
          return
        }
        const token = options.tokenFor ? options.tokenFor(loginNumber) : uniqueToken(loginNumber)
        const cookieMode = fault?.cookie ?? 'normal'
        const headers = {}
        if (cookieMode === 'missing') {
          // 不发送 Set-Cookie。
        } else if (cookieMode === 'invalid') {
          headers['Set-Cookie'] =
            'sales_session=bad-cookie; Path=/; HttpOnly; SameSite=Strict; Secure'
        } else {
          issuedTokens.add(token.toLowerCase())
          const cookie = `sales_session=${token}; Path=/; HttpOnly; SameSite=Strict; Secure`
          headers['Set-Cookie'] = cookieMode === 'duplicate' ? [cookie, cookie] : cookie
        }
        sendJson(res, 200, loginBody(), { pretty: options.pretty, headers })
        return
      }
      if (pathname === '/api/order-drafts' && method === 'GET') {
        const token = parseSessionCookie(req)
        if (!token || !issuedTokens.has(token)) {
          sendJson(res, 401, {})
          return
        }
        stats[phase].list += 1
        stats.listTotal += 1
        const fault = bypass
          ? null
          : (phase === 'write' ? options.listWrite : options.listRead) ?? options.listFault
        if (bypass) stats.redirectHits += 1
        if (fault?.destroy) {
          res.destroy()
          return
        }
        let rows = []
        for (let index = 1; index <= 12; index += 1) rows.push(makeSummary(index))
        if (options.pretty) rows.reverse()
        if (fault?.status && fault.status !== 200) {
          sendJson(res, fault.status, rows, {
            pretty: options.pretty,
            headers: redirectHeaders(pathname, url, fault),
          })
          return
        }
        let response = { body: rows }
        if (fault) response = applyListFault(rows, fault)
        sendJson(res, 200, response.body, {
          pretty: options.pretty,
          raw: response.raw,
        })
        if (phase === 'write' && !options.readPhase) stats.phase = 'read'
        return
      }
      if (pathname.startsWith('/api/order-drafts/')) {
        const token = parseSessionCookie(req)
        if (!token || !issuedTokens.has(token)) {
          sendJson(res, 401, {})
          return
        }
        const id = decodeURIComponent(pathname.slice('/api/order-drafts/'.length))
        const index = indexById.get(id)
        if (method === 'PUT') {
          stats[phase].put += 1
          stats.putTotal += 1
          stats.concurrentPut += 1
          stats.maxConcurrentPut = Math.max(stats.maxConcurrentPut, stats.concurrentPut)
          if (putBarrier && !bypass) {
            const released = await putBarrier()
            stats.concurrentPut -= 1
            if (!released) {
              sendJson(res, 500, index ? makeDetail(index) : {}, { pretty: options.pretty })
              return
            }
          } else {
            stats.concurrentPut -= 1
          }
          if (bypass) stats.redirectHits += 1
          if (options.tokenReuseReject) {
            const bound = tokenDraft.get(token)
            if (bound && bound !== id) {
              sendJson(res, 401, {})
              return
            }
            tokenDraft.set(token, id)
          }
          if (index === undefined) {
            sendJson(res, 404, {})
            return
          }
          const fault = bypass ? null : evalFault(options.saveFault, index)
          if (fault?.destroy) {
            res.destroy()
            return
          }
          if (fault?.status && fault.status !== 200) {
            sendJson(res, fault.status, makeDetail(index), {
              pretty: options.pretty,
              headers: redirectHeaders(pathname, url, fault),
            })
            return
          }
          drafts.set(id, makeDetail(index))
          if (fault?.body !== undefined) {
            sendJson(res, 200, fault.body, { pretty: options.pretty })
            return
          }
          let detail = makeDetail(index)
          if (fault?.mutate) detail = fault.mutate(detail, index, phase)
          sendJson(res, 200, detail, { pretty: options.pretty })
          return
        }
        if (method === 'GET') {
          stats[phase].get += 1
          stats.getTotal += 1
          if (bypass) stats.redirectHits += 1
          if (options.tokenReuseReject) {
            const bound = tokenDraft.get(token)
            if (bound && bound !== id) {
              sendJson(res, 401, {})
              return
            }
          }
          if (index === undefined) {
            sendJson(res, 404, {})
            return
          }
          const fault = bypass
            ? null
            : evalFault(phase === 'write' ? options.getWriteFault : options.getReadFault, index)
          if (fault?.destroy) {
            res.destroy()
            return
          }
          if (fault?.status && fault.status !== 200) {
            sendJson(res, fault.status, makeDetail(index), {
              pretty: options.pretty,
              headers: redirectHeaders(pathname, url, fault),
            })
            return
          }
          if (fault?.body !== undefined) {
            sendJson(res, 200, fault.body, { pretty: options.pretty })
            return
          }
          if (!drafts.has(id)) {
            sendJson(res, 404, {})
            return
          }
          let detail = makeDetail(index)
          if (fault?.mutate) detail = fault.mutate(detail, index, phase)
          sendJson(res, 200, detail, { pretty: options.pretty })
          return
        }
      }
      sendJson(res, 404, {})
    } catch (error) {
      if (!res.headersSent) {
        res.writeHead(500, { 'Content-Type': 'application/json' })
        res.end('{}')
      }
      void error
    }
  })

  let port = 0
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  port = server.address().port
  return {
    port,
    stats,
    issuedTokens,
    async close() {
      server.closeAllConnections?.()
      await new Promise((resolve) => server.close(resolve))
    },
  }
}

async function withServer(options, fn) {
  const mock = await createMock(options)
  try {
    return await fn(mock)
  } finally {
    await mock.close()
  }
}

function scriptText(port, mutate) {
  let text = readFileSync(draftsScriptPath, 'utf8').replaceAll(
    '127.0.0.1:3000',
    `127.0.0.1:${port}`,
  )
  if (mutate) text = mutate(text)
  return text
}

function runPipeline({ phase, text }) {
  return new Promise((resolve, reject) => {
    const sh = spawn('sh', ['-s', '--', phase], {
      cwd: root,
      stdio: ['pipe', 'pipe', 'pipe'],
    })
    const checker = spawn(process.execPath, [checkerPath, phase], {
      cwd: root,
      stdio: ['pipe', 'pipe', 'pipe'],
    })
    let scriptOut = ''
    let scriptErr = ''
    let checkerOut = ''
    let checkerErr = ''
    sh.stdout.on('data', (chunk) => {
      scriptOut += chunk.toString('utf8')
    })
    sh.stderr.on('data', (chunk) => {
      scriptErr += chunk.toString('utf8')
    })
    checker.stdout.on('data', (chunk) => {
      checkerOut += chunk.toString('utf8')
    })
    checker.stderr.on('data', (chunk) => {
      checkerErr += chunk.toString('utf8')
    })
    sh.stdout.pipe(checker.stdin)
    sh.stdin.on('error', () => {})
    checker.stdin.on('error', () => {})
    sh.on('error', reject)
    checker.on('error', reject)
    let pending = 2
    let shCode = null
    let checkerCode = null
    function finish() {
      pending -= 1
      if (pending === 0) {
        resolve({
          shCode,
          checkerCode,
          scriptOut,
          scriptErr,
          checkerOut,
          checkerErr,
          combined: `${scriptOut}${scriptErr}${checkerOut}${checkerErr}`,
        })
      }
    }
    sh.on('close', (code) => {
      shCode = code ?? 128
      finish()
    })
    checker.on('close', (code) => {
      checkerCode = code ?? 128
      finish()
    })
    sh.stdin.end(text)
  })
}

function runChecker(phase, input) {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [checkerPath, phase], {
      cwd: root,
      stdio: ['pipe', 'pipe', 'pipe'],
    })
    let stdout = ''
    let stderr = ''
    child.stdout.on('data', (chunk) => {
      stdout += chunk.toString('utf8')
    })
    child.stderr.on('data', (chunk) => {
      stderr += chunk.toString('utf8')
    })
    child.on('error', reject)
    child.on('close', (code) => resolve({ code: code ?? 128, stdout, stderr }))
    child.stdin.on('error', () => {})
    child.stdin.end(input)
  })
}

function assertPipelineFailed(result) {
  assert.ok(
    result.shCode !== 0 || result.checkerCode !== 0,
    `pipeline 应失败，实际 sh=${result.shCode} checker=${result.checkerCode}\n${result.combined}`,
  )
}

function assertNoSecrets(result, mock) {
  for (const token of mock.issuedTokens) {
    assert.ok(!result.combined.includes(token), `输出不应含会话令牌 ${token}`)
  }
  assert.ok(!result.combined.includes('demo-sales-admin'), '输出不应含演示口令')
  assert.ok(!result.combined.includes('sales_session='), '输出不应含 cookie 值')
}

async function expectWriteFailure(options, pattern, asserts) {
  await withServer(options, async (mock) => {
    const result = await runPipeline({ phase: 'write', text: scriptText(mock.port) })
    assertPipelineFailed(result)
    assert.match(result.combined, pattern)
    asserts?.(mock, result)
    assertNoSecrets(result, mock)
  })
}

async function expectReadFailure(options, pattern, asserts) {
  await withServer({ readPhase: true, ...options }, async (mock) => {
    const result = await runPipeline({ phase: 'read', text: scriptText(mock.port) })
    assertPipelineFailed(result)
    assert.match(result.combined, pattern)
    asserts?.(mock, result)
    assertNoSecrets(result, mock)
  })
}

test('两阶段正常：并发写入 37 份、重启后 14 份且零 PUT，乱序/多行/转义/额外字段通过', async () => {
  await withServer({ pretty: true }, async (mock) => {
    const write = await runPipeline({ phase: 'write', text: scriptText(mock.port) })
    assert.equal(write.shCode, 0, write.scriptErr)
    assert.equal(write.checkerCode, 0, write.checkerErr)
    assert.equal(write.scriptOut.trimEnd().split('\n').length, 37)
    assert.match(
      write.checkerOut,
      /RUNTIME-DRAFTS-OK phase=write login=12 save=12 get=12 list=1/,
    )
    assert.deepEqual(mock.stats.write, { login: 12, put: 12, get: 12, list: 1 })
    assert.equal(mock.stats.redirectHits, 0)
    assertNoSecrets(write, mock)

    const read = await runPipeline({ phase: 'read', text: scriptText(mock.port) })
    assert.equal(read.shCode, 0, read.scriptErr)
    assert.equal(read.checkerCode, 0, read.checkerErr)
    assert.equal(read.scriptOut.trimEnd().split('\n').length, 14)
    assert.match(
      read.checkerOut,
      /RUNTIME-DRAFTS-OK phase=read login=1 save=0 get=12 list=1/,
    )
    assert.deepEqual(mock.stats.read, { login: 1, put: 0, get: 12, list: 1 })
    assert.equal(mock.stats.read.put, 0)
    assertNoSecrets(read, mock)
  })
})

for (const barrier of ['login', 'put']) {
  test(`并发屏障 ${barrier}：12 路同时到达通过，串行化失败`, async () => {
    await withServer({ barrier, barrierTimeout: 3000 }, async (mock) => {
      const write = await runPipeline({ phase: 'write', text: scriptText(mock.port) })
      assert.equal(write.shCode, 0, write.scriptErr)
      assert.equal(write.checkerCode, 0, write.checkerErr)
      const max = barrier === 'login' ? mock.stats.maxConcurrentLogin : mock.stats.maxConcurrentPut
      assert.equal(max, 12)
    })
    await withServer({ barrier, barrierTimeout: 1000 }, async (mock) => {
      const serialized = scriptText(mock.port, (text) =>
        text.replace(
          'while [ "$i" -le 12 ]; do\n    ( worker "$i" ) &',
          'while [ "$i" -le 1 ]; do\n    ( worker "$i" )',
        ),
      )
      assert.notEqual(
        serialized,
        scriptText(mock.port),
        '串行化副本必须实际改写 worker 循环',
      )
      const result = await runPipeline({ phase: 'write', text: serialized })
      assertPipelineFailed(result)
      assert.match(
        result.combined,
        barrier === 'login'
          ? /runtime-drafts\[write\] login \d+ http=500/
          : /runtime-drafts\[write\] save \d+ http=500/,
      )
      assert.equal(
        barrier === 'login' ? mock.stats.maxConcurrentLogin : mock.stats.maxConcurrentPut,
        1,
      )
      assertNoSecrets(result, mock)
    })
  })
}

for (const status of [302, 401, 500]) {
  for (const operation of ['login', 'save', 'get', 'list']) {
    test(`写入阶段 ${operation} 返回 HTTP ${status} 且保留正确正文时拒绝`, async () => {
      const options = {}
      if (operation === 'login') {
        options.loginFault = () => ({ status })
      } else if (operation === 'list') {
        options.listWrite = { status }
      } else if (operation === 'save') {
        options.saveFault = { status }
      } else {
        options.getWriteFault = { status }
      }
      await expectWriteFailure(
        options,
        new RegExp(`runtime-drafts\\[write\\] ${operation} \\d+ http=${status}`),
        operation === 'login'
          ? (mock) => assert.equal(mock.stats.write.put, 0)
          : operation === 'list'
            ? (mock) => assert.equal(mock.stats.write.put, 12)
            : undefined,
      )
    })
  }
  for (const operation of ['login', 'list', 'get']) {
    test(`读取阶段 ${operation} 返回 HTTP ${status} 且保留正确正文时拒绝`, async () => {
      const options = {}
      if (operation === 'login') {
        options.loginFault = () => ({ status })
      } else if (operation === 'list') {
        options.listRead = { status }
      } else {
        options.getReadFault = { index: 12, status }
      }
      await expectReadFailure(
        options,
        new RegExp(`runtime-drafts\\[read\\] ${operation} (?:12|0) http=${status}`),
        operation === 'get' ? (mock) => assert.equal(mock.stats.read.get, 12) : undefined,
      )
    })
  }
}

for (const operation of ['login', 'save', 'get', 'list']) {
  test(`写入阶段 ${operation} 断流时拒绝`, async () => {
    const options = {}
    if (operation === 'login') options.loginFault = () => ({ destroy: true })
    else if (operation === 'save') options.saveFault = { destroy: true }
    else if (operation === 'get') options.getWriteFault = { destroy: true }
    else options.listWrite = { destroy: true }
    await expectWriteFailure(
      options,
      new RegExp(`runtime-drafts\\[write\\] ${operation} \\d+ curl=\\d+`),
    )
  })
}

test('读取阶段第 12 份详情断流时拒绝', async () => {
  await expectReadFailure(
    { getReadFault: { index: 12, destroy: true } },
    /runtime-drafts\[read\] get 12 curl=\d+/,
    (mock) => assert.equal(mock.stats.read.get, 12),
  )
})

test('缺失 Set-Cookie：单个子进程失败并汇总退出', async () => {
  await expectWriteFailure(
    { loginFault: (n) => (n === 1 ? { cookie: 'missing' } : null) },
    /runtime-drafts\[write\] login \d+ cookie=missing/,
    (mock) => assert.equal(mock.stats.write.put, 11),
  )
})

test('畸形 session Cookie：单个子进程失败', async () => {
  await expectWriteFailure(
    { loginFault: (n) => (n === 1 ? { cookie: 'invalid' } : null) },
    /runtime-drafts\[write\] login \d+ cookie=invalid/,
    (mock) => assert.equal(mock.stats.write.put, 11),
  )
})

test('重复 Set-Cookie：单个子进程失败', async () => {
  await expectWriteFailure(
    { loginFault: (n) => (n === 1 ? { cookie: 'duplicate' } : null) },
    /runtime-drafts\[write\] login \d+ cookie=duplicate/,
    (mock) => assert.equal(mock.stats.write.put, 11),
  )
})

test('两个会话复用同一令牌：门禁发现并非 12 个互异会话', async () => {
  const reused = uniqueToken(900)
  await expectWriteFailure(
    { tokenFor: (n) => (n <= 2 ? reused : uniqueToken(n)) },
    /runtime-drafts\[write\] tokens 0 duplicate/,
    (mock) => assert.ok(mock.issuedTokens.has(reused)),
  )
})

test('跨路复用令牌被服务端拒绝：对应子进程失败且不泄漏令牌', async () => {
  const reused = uniqueToken(901)
  await expectWriteFailure(
    {
      tokenFor: (n) => (n <= 2 ? reused : uniqueToken(n)),
      tokenReuseReject: true,
    },
    /runtime-drafts\[write\] save \d+ http=401/,
    (mock) => {
      assert.equal(mock.stats.write.put, 12)
      assert.equal(mock.stats.write.get, 11)
    },
  )
})

for (const fault of [
  { kind: 'count11', pattern: /list: expected 12 items, got 11/ },
  { kind: 'count13', pattern: /list: expected 12 items, got 13/ },
  { kind: 'duplicateId', pattern: /list: unknown or duplicate id/ },
  { kind: 'unknownId', pattern: /list: unknown or duplicate id/ },
  { kind: 'swapIds', pattern: /list: customer_name mismatch/ },
  { kind: 'objectWrapper', pattern: /list: expected array/ },
  { kind: 'rowArray', pattern: /list: row not object/ },
  { kind: 'trailingGarbage', pattern: /list 0: invalid JSON/ },
  { kind: 'stringCount', pattern: /list: item_count mismatch/ },
]) {
  test(`列表反例 ${fault.kind}：写入与读取两阶段均拒绝`, async () => {
    await withServer({ listWrite: { kind: fault.kind } }, async (mock) => {
      const result = await runPipeline({ phase: 'write', text: scriptText(mock.port) })
      assertPipelineFailed(result)
      assert.match(result.checkerErr, fault.pattern)
      assert.equal(result.scriptOut.trimEnd().split('\n').length, 37)
      assertNoSecrets(result, mock)
    })
    await withServer({ readPhase: true, listRead: { kind: fault.kind } }, async (mock) => {
      const result = await runPipeline({ phase: 'read', text: scriptText(mock.port) })
      assertPipelineFailed(result)
      assert.match(result.checkerErr, fault.pattern)
      assert.equal(result.scriptOut.trimEnd().split('\n').length, 14)
      assertNoSecrets(result, mock)
    })
  })
}

test('PUT 空对象：保存阶段拒绝', async () => {
  await expectWriteFailure({ saveFault: { body: {} } }, /save 1: id mismatch/)
})

for (const variant of [
  {
    name: 'ID 错误',
    mutate: (detail, index) => ({ ...detail, id: draftId(index === 12 ? 1 : index + 1) }),
    pattern: /save 1: id mismatch/,
  },
  {
    name: '顶层客户错误',
    mutate: (detail) => ({ ...detail, customer_name: 'runtime-99' }),
    pattern: /save 1: customer_name mismatch/,
  },
  {
    name: '嵌套客户错误',
    mutate: (detail) => {
      detail.draft.customer_name = 'runtime-99'
      return detail
    },
    pattern: /save 1: draft.customer_name mismatch/,
  },
  {
    name: '顶层计数错误',
    mutate: (detail) => ({ ...detail, item_count: 10 }),
    pattern: /save 1: item_count mismatch/,
  },
  {
    name: '非空 items',
    mutate: (detail) => {
      detail.draft.items = [{ product_id: 1 }]
      return detail
    },
    pattern: /save 1: draft.items not empty/,
  },
]) {
  test(`PUT 响应${variant.name}：保存阶段拒绝`, async () => {
    await expectWriteFailure(
      { saveFault: { mutate: variant.mutate } },
      variant.pattern,
    )
  })
}

for (const variant of [
  {
    name: '详情 ID 错误',
    mutate: (detail, index) => ({ ...detail, id: draftId(index === 12 ? 1 : index + 1) }),
    pattern: /get 1: id mismatch/,
  },
  {
    name: '详情顶层客户错误',
    mutate: (detail) => ({ ...detail, customer_name: 'runtime-99' }),
    pattern: /get 1: customer_name mismatch/,
  },
  {
    name: '详情嵌套客户错误',
    mutate: (detail) => {
      detail.draft.customer_name = 'runtime-10'
      return detail
    },
    pattern: /get 1: draft.customer_name mismatch/,
  },
  {
    name: '详情计数错误',
    mutate: (detail) => ({ ...detail, item_count: 12 }),
    pattern: /get 1: item_count mismatch/,
  },
  {
    name: '仅旁字段含正确备注',
    mutate: (detail) => ({
      ...detail,
      remark: remark(1),
      draft: { ...detail.draft, note: remark(1), remark: 'wrong-remark' },
    }),
    pattern: /get 1: draft.remark mismatch/,
  },
  {
    name: '序号 1 的备注变为 10',
    mutate: (detail) => ({
      ...detail,
      echo: remark(1),
      draft: { ...detail.draft, remark: 'runtime-concurrency-10' },
    }),
    pattern: /get 1: draft.remark mismatch/,
  },
  {
    name: '序号 1 的备注变为 12',
    mutate: (detail) => ({
      ...detail,
      echo: remark(1),
      draft: { ...detail.draft, remark: 'runtime-concurrency-12' },
    }),
    pattern: /get 1: draft.remark mismatch/,
  },
]) {
  test(`写入阶段${variant.name}：读取详情拒绝`, async () => {
    await expectWriteFailure(
      { getWriteFault: { mutate: variant.mutate } },
      variant.pattern,
    )
  })
  test(`读取阶段${variant.name}：详情拒绝`, async () => {
    await expectReadFailure(
      { getReadFault: { mutate: variant.mutate } },
      variant.pattern,
      (mock) => assert.equal(mock.stats.read.get, 12),
    )
  })
}

test('重启后第 12 份详情丢失：读取阶段拒绝且已请求完全部 12 份', async () => {
  await expectReadFailure(
    { getReadFault: { index: 12, body: {} } },
    /get 12: id mismatch/,
    (mock) => assert.equal(mock.stats.read.get, 12),
  )
})

test('登录响应 username/role 非 admin：宿主校验拒绝', async () => {
  for (const [field, value, pattern] of [
    ['username', 'demo', /login 1: username mismatch/],
    ['role', 'staff', /login 1: role mismatch/],
  ]) {
    await withServer(
      { loginMutate: (body) => ({ ...body, [field]: value }) },
      async (mock) => {
        const result = await runPipeline({ phase: 'write', text: scriptText(mock.port) })
        assertPipelineFailed(result)
        assert.equal(result.shCode, 0)
        assert.match(result.checkerErr, pattern)
        assertNoSecrets(result, mock)
      },
    )
  }
})

test('阶段输出漏一份、重复序号、截断、缺尾换行与畸形记录均被拒绝', async () => {
  await withServer({}, async (mock) => {
    const normal = await runPipeline({ phase: 'write', text: scriptText(mock.port) })
    assert.equal(normal.shCode, 0)
    assert.equal(normal.checkerCode, 0)
    const lines = normal.scriptOut.trimEnd().split('\n')
    assert.equal(lines.length, 37)

    const missing = lines.filter((line) => !line.startsWith('save 7 ')).join('\n') + '\n'
    const missingResult = await runChecker('write', missing)
    assert.notEqual(missingResult.code, 0)
    assert.match(missingResult.stderr, /missing save 7/)

    const duplicate = [lines[0], ...lines].join('\n') + '\n'
    const duplicateResult = await runChecker('write', duplicate)
    assert.notEqual(duplicateResult.code, 0)
    assert.match(duplicateResult.stderr, /duplicate login 1/)

    const truncated = normal.scriptOut.slice(0, Math.floor(normal.scriptOut.length / 2))
    const truncatedResult = await runChecker('write', truncated)
    assert.notEqual(truncatedResult.code, 0)

    const noNewline = normal.scriptOut.slice(0, -1)
    const noNewlineResult = await runChecker('write', noNewline)
    assert.notEqual(noNewlineResult.code, 0)
    assert.match(noNewlineResult.stderr, /truncated/)

    const extra = [...lines, `save 13 ${lines[1].split(' ')[2]}`].join('\n') + '\n'
    const extraResult = await runChecker('write', extra)
    assert.notEqual(extraResult.code, 0)
    assert.match(extraResult.stderr, /unexpected save 13/)

    const badKind = lines.map((line, i) => (i === 0 ? line.replace(/^login /, 'bogus ') : line)).join('\n') + '\n'
    const badKindResult = await runChecker('write', badKind)
    assert.notEqual(badKindResult.code, 0)
    assert.match(badKindResult.stderr, /unexpected kind|unexpected bogus/)

    const badBase64 = [lines[0].replace(/ ([A-Za-z0-9+/=]+)$/, ' ***'), ...lines.slice(1)].join('\n') + '\n'
    const badBase64Result = await runChecker('write', badBase64)
    assert.notEqual(badBase64Result.code, 0)
    assert.match(badBase64Result.stderr, /malformed record|malformed base64/)

    const badJson = [
      lines[0].replace(/ [A-Za-z0-9+/=]+$/, ' ' + Buffer.from('not-json').toString('base64')),
      ...lines.slice(1),
    ].join('\n') + '\n'
    const badJsonResult = await runChecker('write', badJson)
    assert.notEqual(badJsonResult.code, 0)
    assert.match(badJsonResult.stderr, /invalid JSON/)

    const readWithSave = await runChecker(
      'read',
      `save 1 ${Buffer.from('{}').toString('base64')}\n`,
    )
    assert.notEqual(readWithSave.code, 0)
    assert.match(readWithSave.stderr, /unexpected save 1/)
  })
})

const fakeEngineSource = String.raw`#!/usr/bin/env node
import { spawnSync } from 'node:child_process'
import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import process from 'node:process'

const argv = process.argv.slice(2)
const cfg = {
  oldId: process.env.FAKE_OLD_ID,
  oldBinary: process.env.FAKE_OLD_BINARY,
  oldRevision: process.env.FAKE_OLD_REVISION || '6e76a4b1dbe3bc0ecc9da696b89724d15e338444',
  oldVersion: process.env.FAKE_OLD_VERSION || '1.0.23',
  candidateId: process.env.FAKE_CANDIDATE_ID,
  candidateBinary: process.env.FAKE_CANDIDATE_BINARY,
  candidateRef: process.env.FAKE_CANDIDATE_REF || 'sales-ordering:verified',
  oldRef: process.env.FAKE_OLD_REF || '',
  version: process.env.FAKE_VERSION || '',
  mockPort: process.env.FAKE_MOCK_PORT || '',
  noRestart: process.env.FAKE_NO_RESTART === '1',
  stateDir: process.env.FAKE_ENGINE_DIR || '',
  logFile: process.env.FAKE_ENGINE_LOG || '',
}

function logInvocation() {
  if (!cfg.logFile) return
  mkdirSync(path.dirname(cfg.logFile), { recursive: true })
  appendFileSync(cfg.logFile, JSON.stringify(argv) + '\n')
}
logInvocation()

function fail(message, code) {
  process.stderr.write('fake-engine: ' + message + '\n')
  process.exit(code === undefined ? 1 : code)
}
function out(text) {
  process.stdout.write(text)
}
function statePath() {
  return path.join(cfg.stateDir, 'state.json')
}
function loadState() {
  try {
    return JSON.parse(readFileSync(statePath(), 'utf8'))
  } catch {
    return { container: null, saltCounter: 0, restartCounter: 0 }
  }
}
function saveState(state) {
  mkdirSync(cfg.stateDir, { recursive: true })
  writeFileSync(statePath(), JSON.stringify(state))
}
function imageKind(ref) {
  if (ref === cfg.oldId || (cfg.oldRef && ref === cfg.oldRef)) return 'old'
  if (ref === cfg.candidateId || ref === cfg.candidateRef) return 'candidate'
  return null
}
function parseInspect(rest) {
  let format = ''
  let ref = ''
  for (let index = 0; index < rest.length; index += 1) {
    const arg = rest[index]
    if (arg === '-f' || arg === '--format') {
      format = rest[index + 1] || ''
      index += 1
    } else if (!arg.startsWith('-')) {
      ref = arg
    }
  }
  return { format, ref }
}
function inspectValue(ref, format) {
  const kind = imageKind(ref)
  if (!format) return { code: 0, text: '' }
  if (format === '{{.Os}}/{{.Architecture}}') return { code: 0, text: 'linux/amd64\n' }
  if (format === '{{.Id}}') {
    if (kind === 'old') return { code: 0, text: cfg.oldId + '\n' }
    if (kind === 'candidate') return { code: 0, text: cfg.candidateId + '\n' }
    const state = loadState()
    if (state.container && state.container.name === ref) {
      return { code: 0, text: state.container.id + '\n' }
    }
    return { code: 1, text: '' }
  }
  if (format.indexOf('org.opencontainers.image.revision') !== -1) {
    if (kind === 'old') return { code: 0, text: cfg.oldRevision + '\n' }
    if (kind === 'candidate') return { code: 0, text: 'candidate-revision\n' }
    return { code: 1, text: '' }
  }
  if (format.indexOf('org.opencontainers.image.version') !== -1) {
    if (kind === 'old') return { code: 0, text: cfg.oldVersion + '\n' }
    if (kind === 'candidate') return { code: 0, text: cfg.version + '\n' }
    return { code: 1, text: '' }
  }
  if (format.indexOf('Healthcheck.Test 0') !== -1) return { code: 0, text: 'CMD-SHELL\n' }
  if (format.indexOf('Healthcheck.Test 1') !== -1) {
    return { code: 0, text: 'curl -fsS "http://127.0.0.1:$(cat /tmp/sales-port)/api/health"\n' }
  }
  if (format === '{{.State.Running}}') {
    const state = loadState()
    return { code: 0, text: (state.container && state.container.running ? 'true' : 'false') + '\n' }
  }
  if (format === '{{.State.StartedAt}}') {
    const state = loadState()
    if (!state.container) return { code: 1, text: '' }
    return { code: 0, text: state.container.startedAt + '\n' }
  }
  return { code: 1, text: '' }
}

function replacePort(text) {
  return text
    .split('$(cat /tmp/sales-port)')
    .join(cfg.mockPort)
    .split('127.0.0.1:3000')
    .join('127.0.0.1:' + cfg.mockPort)
}

function handleExec(args) {
  let index = 0
  while (index < args.length && args[index].startsWith('-')) index += 1
  const container = args[index]
  const rest = args.slice(index + 1)
  const state = loadState()
  if (!state.container || state.container.name !== container) {
    fail('unknown container ' + container)
  }
  if (rest[0] === 'id' && rest[1] === '-u') {
    out('10001\n')
    process.exit(0)
  }
  if (rest[0] === 'test') process.exit(0)
  if (rest[0] === 'sh') {
    if (rest.indexOf('-s') !== -1) {
      const phase = rest[rest.length - 1]
      const input = replacePort(readFileSync(0, 'utf8'))
      const result = spawnSync('sh', ['-s', '--', phase], {
        input,
        stdio: ['pipe', 'inherit', 'inherit'],
        cwd: process.cwd(),
        env: process.env,
      })
      process.exit(result.status === null ? 1 : result.status)
    }
    const joined = rest.slice(1).join(' ')
    if (joined.indexOf('/api/health') !== -1) {
      const shellArgs = rest.slice(1).map((arg) => replacePort(arg))
      const result = spawnSync('sh', shellArgs, { stdio: 'inherit', env: process.env })
      process.exit(result.status === null ? 1 : result.status)
    }
    if (joined.indexOf('date +%z') !== -1 || joined.indexOf('/etc/ssl/certs') !== -1 || joined.indexOf('/app/web') !== -1) {
      process.exit(0)
    }
    fail('unsupported sh exec ' + joined)
  }
  if (rest[0] === 'curl') {
    const curlArgs = rest.slice(1).map((arg) => replacePort(arg))
    const result = spawnSync('curl', curlArgs, { stdio: 'inherit', env: process.env })
    process.exit(result.status === null ? 1 : result.status)
  }
  if (rest[0] === '/usr/local/bin/sales-ordering' && rest[1] === 'hash-admin-password') {
    state.saltCounter = (state.saltCounter || 0) + 1
    saveState(state)
    const digest = Buffer.from('digest-' + state.saltCounter).toString('base64').replace(/=+$/, '')
    out('$argon2id$v=19$m=19456,t=2,p=1$c2FsdA$' + digest + '\n')
    process.exit(0)
  }
  fail('unsupported exec ' + rest.join(' '))
}

function handleRun(args) {
  const valueOptions = new Set([
    '--network', '--user', '--cap-drop', '--security-opt', '--entrypoint',
    '-v', '--tmpfs', '--name', '-e', '--env',
  ])
  const opts = { security: [], entrypoint: '', name: '', volumes: [], detached: false }
  let image = ''
  let imageIndex = -1
  for (let index = 0; index < args.length; index += 1) {
    const arg = args[index]
    if (arg === '--rm' || arg === '--read-only') continue
    if (arg === '-d' || arg === '--detach') {
      opts.detached = true
      continue
    }
    if (valueOptions.has(arg)) {
      const value = args[index + 1] || ''
      if (arg === '--security-opt') opts.security.push(value)
      else if (arg === '--entrypoint') opts.entrypoint = value
      else if (arg === '--name') opts.name = value
      else if (arg === '-v') opts.volumes.push(value)
      index += 1
      continue
    }
    if (arg.startsWith('-')) continue
    image = arg
    imageIndex = index
    break
  }
  if (!image) fail('run missing image')
  const rest = args.slice(imageIndex + 1)
  const kind = imageKind(image)
  if (!kind) fail('unknown image ' + image)
  if (opts.detached || opts.name) {
    if (kind !== 'candidate') fail('service must run candidate image')
    const state = loadState()
    state.container = {
      id: 'container-1',
      name: opts.name,
      startedAt: '2026-01-01T00:00:00.000000000Z',
      running: true,
    }
    saveState(state)
    out('container-1\n')
    process.exit(0)
  }
  if (opts.entrypoint === 'sha256sum') {
    const sha = kind === 'old' ? cfg.oldBinary : cfg.candidateBinary
    out(sha + '  /usr/local/bin/sales-ordering\n')
    process.exit(0)
  }
  if (opts.entrypoint === '/probe') {
    const syscall = rest[0]
    const security = opts.security.find((value) => value.startsWith('seccomp=')) || ''
    const profilePath = security.slice('seccomp='.length)
    const profile = JSON.parse(readFileSync(profilePath, 'utf8'))
    let errno = 0
    const rules = Array.isArray(profile.syscalls) ? profile.syscalls : []
    for (const rule of rules) {
      if (rule && rule.action === 'SCMP_ACT_ERRNO' && Array.isArray(rule.names) && rule.names.indexOf(syscall) !== -1) {
        errno = rule.errnoRet
        break
      }
    }
    if (errno === 0) {
      out(syscall + ' ok rc=16\n')
      process.exit(0)
    }
    out(syscall + ' errno=' + errno + ' (fake)\n')
    process.exit(errno)
  }
  if (rest[0] === '--help' || rest[0] === '--version') {
    const security = opts.security.find((value) => value.startsWith('seccomp=')) || ''
    const profileName = security ? path.basename(security.slice('seccomp='.length)) : 'default'
    if (kind === 'old') {
      if (profileName === 'eperm.json') {
        out('runtime/cgo: pthread_create failed: Operation not permitted\n')
        process.exit(2)
      }
      out('用法：sales-go [选项]\n')
      process.exit(0)
    }
    if (rest[0] === '--help') {
      out('用法：sales-go [选项]\n')
      process.exit(0)
    }
    out(cfg.version + '\n')
    process.exit(0)
  }
  fail('unsupported run for ' + kind + ': ' + rest.join(' '))
}

if (argv[0] === 'info') {
  const formatIndex = argv.indexOf('--format')
  const format = formatIndex >= 0 ? argv[formatIndex + 1] : ''
  if (format === '{{.Architecture}}' || format === '{{.Host.Arch}}') {
    out('amd64\n')
    process.exit(0)
  }
  if (format === '{{.OSType}}' || format === '{{.Host.OS}}') {
    out('linux\n')
    process.exit(0)
  }
  fail('unsupported info format ' + format)
}
if (argv[0] === 'image' && argv[1] === 'inspect') {
  const { format, ref } = parseInspect(argv.slice(2))
  const result = inspectValue(ref, format)
  if (result.code !== 0) process.exit(result.code)
  out(result.text)
  process.exit(0)
}
if (argv[0] === 'inspect') {
  const { format, ref } = parseInspect(argv.slice(1))
  const result = inspectValue(ref, format)
  if (result.code !== 0) process.exit(result.code)
  out(result.text)
  process.exit(0)
}
if (argv[0] === 'pull') process.exit(0)
if (argv[0] === 'run') handleRun(argv.slice(1))
if (argv[0] === 'exec') handleExec(argv.slice(1))
if (argv[0] === 'restart') {
  const state = loadState()
  if (!state.container) fail('restart missing container')
  if (!cfg.noRestart) {
    state.restartCounter = (state.restartCounter || 0) + 1
    state.container.startedAt = '2026-01-01T00:00:0' + state.restartCounter + '.000000000Z'
    saveState(state)
  }
  out(state.container.name + '\n')
  process.exit(0)
}
if (argv[0] === 'volume') process.exit(0)
if (argv[0] === 'rm') process.exit(0)
if (argv[0] === 'logs') process.exit(0)
fail('unsupported command ' + argv.join(' '))
`

function sha256(buffer) {
  return createHash('sha256').update(buffer).digest('hex')
}

async function createCompatEnvironment(options = {}) {
  const dir = mkdtempSync(path.join(tmpdir(), 'sales-compat-test.'))
  const bin = path.join(dir, 'bin')
  mkdirSync(bin, { recursive: true })
  mkdirSync(path.join(dir, 'scripts'), { recursive: true })
  mkdirSync(path.join(dir, 'target'), { recursive: true })

  const candidateId = options.candidateId ?? `sha256:${'a'.repeat(64)}`
  const candidateSha = options.candidateSha ?? 'b'.repeat(64)
  const archiveContent = options.archiveContent ?? 'fake verified archive for compatibility gate\n'
  const archiveSha = sha256(Buffer.from(archiveContent))

  for (const file of [
    'VERSION',
    '.go-version',
    '.node-version',
    'scripts/runtime-drafts.sh',
    'scripts/check-runtime-drafts.mjs',
    'scripts/make-seccomp-profile.mjs',
    'scripts/docker-default-seccomp.json',
    'scripts/syscall_probe.c',
    'scripts/toolchain.env',
  ]) {
    mkdirSync(path.dirname(path.join(dir, file)), { recursive: true })
    writeFileSync(path.join(dir, file), readFileSync(path.join(root, file)))
  }
  let compat = readFileSync(compatScriptPath, 'utf8')
  if (options.mutate) compat = options.mutate(compat)
  writeFileSync(path.join(dir, 'scripts/runtime-compat.sh'), compat, { mode: 0o755 })
  writeFileSync(path.join(dir, 'scripts/check-toolchain.sh'), '#!/usr/bin/env bash\nexit 0\n', {
    mode: 0o755,
  })
  writeFileSync(
    path.join(bin, 'uname'),
    '#!/bin/sh\ncase "$1" in\n  -s) echo Linux ;;\n  -m) echo x86_64 ;;\n  *) exec /usr/bin/uname "$@" ;;\nesac\n',
    { mode: 0o755 },
  )
  writeFileSync(
    path.join(bin, 'musl-gcc'),
    '#!/bin/sh\nout=\nwhile [ $# -gt 0 ]; do\n  if [ "$1" = -o ]; then out=$2; shift 2; else shift; fi\ndone\n[ -n "$out" ] || exit 1\nprintf \'#!/bin/sh\\nexit 0\\n\' > "$out"\nchmod +x "$out"\n',
    { mode: 0o755 },
  )
  writeFileSync(path.join(bin, 'fake-docker'), fakeEngineSource, { mode: 0o755 })

  writeFileSync(path.join(dir, 'target/sales-go.sha256'), `${candidateSha}  target/sales-go\n`)
  writeFileSync(path.join(dir, 'target/verified.tar'), archiveContent)
  writeFileSync(
    path.join(dir, 'target/verified.tar.sha256'),
    `${archiveSha}  target/verified.tar\n`,
  )
  let provenance = [
    'image=sales-ordering:verified',
    `image_id=${candidateId}`,
    'archive=target/verified.tar',
    `archive_sha256=${archiveSha}`,
    `commit=${'c'.repeat(40)}`,
    `version=${baseVersion}`,
    'platform=linux/amd64',
    `binary_sha256=${candidateSha}`,
    '',
  ].join('\n')
  if (options.provenanceMutate) provenance = options.provenanceMutate(provenance)
  writeFileSync(path.join(dir, 'target/verified-provenance.txt'), provenance)

  const mock = await createMock(options.mockOptions ?? {})
  const engineLog = path.join(dir, 'fake-engine.log')
  const engineDir = path.join(dir, 'fake-engine-state')
  const env = {
    ...process.env,
    PATH: `${bin}:${process.env.PATH}`,
    ENGINE: 'fake-docker',
    FAKE_OLD_ID: OLD_IMAGE_ID,
    FAKE_OLD_BINARY: OLD_BINARY_SHA,
    FAKE_OLD_REVISION: OLD_REVISION,
    FAKE_OLD_VERSION: '1.0.23',
    FAKE_OLD_REF:
      'ghcr.io/woveln/erp-sales-ordering@sha256:8409ae1761586611df343b6660ad49096de75712394f83df694d0d49d0f310d7',
    FAKE_CANDIDATE_ID: candidateId,
    FAKE_CANDIDATE_BINARY: candidateSha,
    FAKE_CANDIDATE_REF: options.candidateRef ?? 'sales-ordering:verified',
    FAKE_VERSION: baseVersion,
    FAKE_MOCK_PORT: String(mock.port),
    FAKE_ENGINE_DIR: engineDir,
    FAKE_ENGINE_LOG: engineLog,
    ...(options.env ?? {}),
  }
  if (options.oldImage) env.OLD_IMAGE = options.oldImage
  return {
    dir,
    env,
    mock,
    engineLog,
    candidateId,
    candidateSha,
    archiveSha,
    async run() {
      return new Promise((resolve, reject) => {
        const child = spawn(
          'bash',
          ['scripts/runtime-compat.sh', options.candidateRef ?? 'sales-ordering:verified'],
          { cwd: dir, env, stdio: ['ignore', 'pipe', 'pipe'] },
        )
        let stdout = ''
        let stderr = ''
        child.stdout.on('data', (chunk) => {
          stdout += chunk.toString('utf8')
        })
        child.stderr.on('data', (chunk) => {
          stderr += chunk.toString('utf8')
        })
        child.on('error', reject)
        child.on('close', (code) => {
          resolve({
            code: code ?? 128,
            stdout,
            stderr,
            combined: `${stdout}${stderr}`,
          })
        })
      })
    },
    async cleanup() {
      await mock.close()
      rmSync(dir, { recursive: true, force: true })
    },
  }
}

async function withCompatEnvironment(options, fn) {
  const environment = await createCompatEnvironment(options)
  try {
    return await fn(environment)
  } finally {
    await environment.cleanup()
  }
}

test('隔离副本完整兼容门禁：四个 errno 格、两组候选 CLI、旧版三对照、两阶段与最终标志齐全', async () => {
  await withCompatEnvironment({}, async (environment) => {
    const result = await environment.run()
    assert.equal(result.code, 0, result.combined)
    assert.match(result.stdout, /\[probe\] profile=eperm\.json syscall=clone3 errno=1/)
    assert.match(result.stdout, /\[probe\] profile=enosys\.json syscall=clone3 errno=38/)
    assert.match(result.stdout, /\[probe\] profile=oldkernel\.json syscall=clone3 errno=1/)
    assert.match(result.stdout, /\[probe\] profile=oldkernel\.json syscall=getrandom errno=38/)
    assert.match(result.stdout, /\[candidate-cli\] profile=eperm\.json help=0 version=/)
    assert.match(result.stdout, /\[candidate-cli\] profile=oldkernel\.json help=0 version=/)
    assert.match(result.stdout, /\[baseline\]/)
    assert.match(result.stdout, /\[negative-control\]/)
    assert.match(result.stdout, /\[control\]/)
    assert.match(result.stdout, /RUNTIME-DRAFTS-OK phase=write login=12 save=12 get=12 list=1/)
    assert.match(result.stdout, /RUNTIME-DRAFTS-OK phase=read login=1 save=0 get=12 list=1/)
    assert.match(
      result.stdout,
      new RegExp(`archive_sha256=${environment.archiveSha}`),
    )
    const finalLines = result.stdout.trimEnd().split('\n')
    assert.match(finalLines[finalLines.length - 1], /^RUNTIME-COMPAT-OK /)
    assert.equal((result.stdout.match(/RUNTIME-COMPAT-OK/g) || []).length, 1)
    assert.deepEqual(environment.mock.stats.write, { login: 12, put: 12, get: 12, list: 1 })
    assert.deepEqual(environment.mock.stats.read, { login: 1, put: 0, get: 12, list: 1 })
    assert.equal(environment.mock.stats.read.put, 0)

    const log = readFileSync(environment.engineLog, 'utf8')
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line))
    const runCalls = log.filter((args) => args[0] === 'run')
    const service = runCalls.find((args) => args.includes('-d'))
    assert.ok(service, '缺少候选服务容器启动命令')
    assert.equal(service[service.indexOf('--network') + 1], 'none')
    assert.ok(service.includes('--read-only'))
    assert.ok(service.includes('--cap-drop=ALL'))
    assert.ok(service.includes('no-new-privileges:true'))
    assert.ok(service.includes(environment.candidateId))
    assert.ok(
      service.some(
        (arg) => typeof arg === 'string' && arg.startsWith('seccomp=') && arg.endsWith('/oldkernel.json'),
      ),
    )
    assert.ok(!service.includes('--privileged'))
    for (const args of runCalls) {
      assert.ok(!args.includes('sales-ordering:verified'), '运行容器必须使用解析后的镜像 ID')
      assert.ok(!args.some((arg) => typeof arg === 'string' && arg.includes('unconfined')))
    }
  })
})

for (const mutation of [
  {
    name: '旧正式镜像 ID 错误',
    mutate: (text) =>
      text.replace(
        `old_image_id=${OLD_IMAGE_ID}`,
        `old_image_id=sha256:${'f'.repeat(64)}`,
      ),
    pattern: /旧正式镜像配置 ID 不符/,
  },
  {
    name: '组合 clone3 探针误用 enosys 期望',
    mutate: (text) =>
      text.replace(
        'expect_probe oldkernel.json clone3 1',
        'expect_probe oldkernel.json clone3 38',
      ),
    pattern: /探针 oldkernel\.json clone3 退出码为 1/,
  },
  {
    name: '组合 getrandom 探针误用 eperm 期望',
    mutate: (text) =>
      text.replace(
        'expect_probe oldkernel.json getrandom 38',
        'expect_probe oldkernel.json getrandom 1',
      ),
    pattern: /探针 oldkernel\.json getrandom 退出码为 38/,
  },
  {
    name: '仅组合 version 期望改错',
    mutate: (text) =>
      text.replace(
        'check_candidate_cli oldkernel.json "$version"',
        'check_candidate_cli oldkernel.json "0.0.0"',
      ),
    pattern: /候选镜像在 oldkernel\.json 下 --version 失败/,
  },
]) {
  test(`隔离副本负向自测：${mutation.name}`, async () => {
    await withCompatEnvironment({ mutate: mutation.mutate }, async (environment) => {
      const result = await environment.run()
      assert.notEqual(result.code, 0, result.combined)
      assert.match(result.combined, mutation.pattern)
      assert.ok(!result.stdout.includes('RUNTIME-COMPAT-OK'), '失败时不得打印最终标志')
      assert.equal((result.stdout.match(/RUNTIME-COMPAT-OK/g) || []).length, 0)
    })
  })
}

test('隔离副本负向自测：重启未发生（StartedAt 未变化）时拒绝', async () => {
  await withCompatEnvironment({ env: { FAKE_NO_RESTART: '1' } }, async (environment) => {
    const result = await environment.run()
    assert.notEqual(result.code, 0, result.combined)
    assert.match(result.combined, /StartedAt 未变化/)
    assert.ok(!result.stdout.includes('RUNTIME-COMPAT-OK'))
  })
})

test('隔离副本负向自测：归档摘要与 provenance 不一致时拒绝', async () => {
  await withCompatEnvironment(
    {
      provenanceMutate: (text) =>
        text.replace(/^archive_sha256=.*$/m, `archive_sha256=${'0'.repeat(64)}`),
    },
    async (environment) => {
      const result = await environment.run()
      assert.notEqual(result.code, 0, result.combined)
      assert.match(result.combined, /归档 provenance 的 archive_sha256/)
      assert.ok(!result.stdout.includes('RUNTIME-COMPAT-OK'))
    },
  )
})
