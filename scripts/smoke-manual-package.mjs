#!/usr/bin/env node
// 解压离线包后运行：只启动本机登录替身和隔离库，不连接 Bridge/ERP，不创建合同。
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createServer, request as httpRequest } from 'node:http'
import { once } from 'node:events'
import { cp, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { dirname, join, resolve } from 'node:path'
import { MANUAL_STATIC_CASES, checkManualPackage } from './check-manual-package.mjs'
import { narrowManualCatalog, validateManualCatalog } from '../web/src/manual/client.js'

const root = resolve(process.argv[2] ?? '')
assert(process.argv[2], '用法：node scripts/smoke-manual-package.mjs <解压后的包目录> [--baseline-bin <旧版程序>]')
assert(process.argv[3] === undefined || (process.argv[3] === '--baseline-bin' && process.argv[4] && process.argv.length === 5), '未知烟测参数')
const baselineBin = process.argv[4] && resolve(process.argv[4])
const checked = await checkManualPackage(root)
// 故意在静态根埋入旧哨兵，检查任何编码别名都不会让 ServeDir 直出。
const sentinel = 'REAL_MANUAL_SENTINEL'
const evidenceRoot = resolve('target/manual-offline-smoke')
await mkdir(evidenceRoot, { recursive: true })
const work = await mkdtemp(join(evidenceRoot, 'run-'))
const password = 'isolated-manual-smoke-password'
const passwordFile = join(work, 'password.txt')
await writeFile(passwordFile, password, { mode: 0o600 })
const upstream = createServer(async (request, response) => {
  for await (const _ of request) { /* 不记录登录请求或口令。 */ }
  response.setHeader('content-type', 'application/json')
  if (request.url === '/webapi/v3/ov1/login') {
    response.end(JSON.stringify({ header: { status: 0, session: 'local-manual-smoke-session' }, body: {} }))
  } else {
    response.writeHead(404)
    response.end('{}')
  }
})
upstream.listen(0, '127.0.0.1')
await once(upstream, 'listening')
const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !/^(SALES_|ZHIBANG_)/.test(key)))
env.SALES_MANUAL_ROOT = join(root, 'web/private')
// 哨兵放进本轮工作区并把 webDist 指到包含哨兵的副本，保持解压包只读。
await cp(join(root, 'web/dist'), join(work, 'static'), { recursive: true })
for (const vector of MANUAL_STATIC_CASES.filter(vector => vector.file)) {
  const file = join(work, 'static', vector.file)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, sentinel)
}
const servers = []
async function startServer(binary, label) {
  const child = spawn(binary, [
    '--mode', 'zhibang', '--port', '0', '--db-path', join(work, label + '.sqlite'),
    '--web-dist', join(work, 'static'), '--insecure-http', '--admin-password-file', passwordFile,
    '--zhibang-url', 'http://127.0.0.1:' + upstream.address().port,
  ], { cwd: root, env, stdio: ['ignore', 'pipe', 'pipe'] })
  const server = { child, label, output: '' }
  servers.push(server)
  child.stdout.on('data', chunk => { server.output += chunk.toString() })
  child.stderr.on('data', chunk => { server.output += chunk.toString() })
  server.base = await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(label + ' 启动超时')), 20_000)
    child.once('error', error => { clearTimeout(timer); reject(error) })
    child.once('exit', code => { clearTimeout(timer); reject(new Error(label + ' 提前退出：' + code)) })
    child.stdout.on('data', () => {
      const match = /Sales ordering: (http:\/\/127\.0\.0\.1:\d+)/.exec(server.output)
      if (match) { clearTimeout(timer); resolve(match[1]) }
    })
  })
  return server
}
// 不使用 fetch/URL.pathname：WHATWG URL 会先折叠 /./ 和编码点段，掩盖服务端行为。
async function rawRequest(base, path, method, headers = {}, body) {
  return new Promise((resolve, reject) => {
    const req = httpRequest(base, { path, method, headers }, response => {
      const chunks = []
      response.on('data', chunk => chunks.push(chunk))
      response.on('error', reject)
      response.on('end', () => {
        const resultHeaders = new Headers()
        for (let i = 0; i < response.rawHeaders.length; i += 2) resultHeaders.append(response.rawHeaders[i], response.rawHeaders[i + 1])
        resolve(new Response(method === 'HEAD' || [204, 304].includes(response.statusCode) ? null : Buffer.concat(chunks), {
          status: response.statusCode, headers: resultHeaders,
        }))
      })
    })
    req.on('error', reject)
    req.setTimeout(15_000, () => req.destroy(new Error('请求超时：' + method + ' ' + path)))
    req.end(body)
  })
}
const results = []
const baselineResults = []
const staticResults = []
try {
  if (baselineBin) {
    const baseline = await startServer(baselineBin, 'baseline')
    for (const vector of MANUAL_STATIC_CASES) {
      for (const method of ['GET', 'HEAD']) {
        const response = await rawRequest(baseline.base, vector.path, method)
        const text = await response.text()
        if (vector.oldLeaks) {
          assert.equal(response.status, 200, '旧版未真实读出哨兵：' + method + ' ' + vector.name)
          assert.equal(response.headers.get('content-length'), String(Buffer.byteLength(sentinel)))
          assert.equal(text, method === 'GET' ? sentinel : '')
        }
        baselineResults.push({ name: vector.name, path: vector.path, method, status: response.status, sentinelRead: text.includes(sentinel) })
      }
    }
  }
  const { base } = await startServer(join(root, 'sales-ordering' + (process.platform === 'win32' ? '.exe' : '')), 'fixed')
  async function request(path, cookie, { method = 'GET', body, status, conditional = false, manual = false } = {}) {
    const headers = {}
    if (cookie) headers.cookie = cookie
    if (body) headers['content-type'] = 'application/json'
    if (conditional) Object.assign(headers, { 'if-none-match': '*', 'if-modified-since': 'Wed, 01 Jan 2031 00:00:00 GMT', range: 'bytes=0-3' })
    const response = await rawRequest(base, path, method, headers, body ? JSON.stringify(body) : undefined)
    const text = await response.clone().text()
    assert(!text.includes(sentinel), `响应泄露静态手册哨兵：${method} ${path}`)
    assert.equal(response.status, status ?? 200, `${method} ${path}`)
    if (manual) {
      assert.equal(response.headers.get('cache-control'), 'private, no-store')
      assert.equal(response.headers.get('vary'), 'Cookie')
      assert.equal(response.headers.get('etag'), null)
      assert.equal(response.headers.get('last-modified'), null)
    }
    return response
  }
  async function login(username) {
    const response = await request('/api/auth/login', null, { method: 'POST', body: { username, password } })
    const identity = await response.json()
    return { identity, cookie: response.headers.get('set-cookie').split(';')[0] }
  }
  await request('/api/health')
  await request('/api/manual', null, { status: 401, manual: true })
  const admin = await login('admin')
  await request('/api/personnel/accounts', admin.cookie, { method: 'POST', status: 201,
    body: { username: 'manual-smoke-customer', role: 'customer', customer_id: 1, customer_name: '虚构客户', password } })
  await request('/api/personnel/accounts', admin.cookie, { method: 'POST', status: 201,
    body: { username: 'manual-smoke-finance', role: 'review_finance' } })
  const sessions = { admin, staff: await login('manual-smoke-staff'), finance: await login('manual-smoke-finance'), customer: await login('manual-smoke-customer') }
  const catalogs = {}
  for (const [role, session] of Object.entries(sessions)) {
    const response = await request('/api/manual', session.cookie, { manual: true })
    const data = validateManualCatalog(await response.json())
    assert.deepEqual(narrowManualCatalog(session.identity, data), data, 'Rust响应与前端二次收窄契约一致：' + role)
    assert.equal(data.version, 1)
    assert(data.topics.length > 0)
    assert(!JSON.stringify(data).includes('"gate"'))
    if (role === 'customer') {
      assert.deepEqual(data.topics.map(topic => topic.id), ['customer-buy', 'customer-orders'])
      assert.deepEqual(data.images, {})
      assert(!/智邦|搭赠|返利|管理员|优惠与规则|合同|ERP|Bridge/i.test(JSON.stringify(data)))
    } else if (role === 'staff') {
      assert(data.topics.every(topic => !['personnel', 'settings', 'rebate-rules', 'gift-rules', 'freight', 'imports', 'rebate-report'].includes(topic.id)))
    }
    const references = new Set(data.topics.flatMap(topic => topic.steps.filter(step => step.image).map(step => step.image.stem)))
    assert.deepEqual([...references].sort(), Object.keys(data.images).sort())
    catalogs[role] = data
    results.push({ role, topicIds: data.topics.map(topic => topic.id), imageStems: [...references].sort(), identity: {
      role: session.identity.role, staff: session.identity.staff, can_open_order: session.identity.can_open_order,
      can_submit_contract: session.identity.can_submit_contract, can_lookup_contract: session.identity.can_lookup_contract,
    } })
  }
  const index = JSON.parse(await readFile(join(root, 'web/private/manual/assets.json'), 'utf8'))
  for (const [stem, url] of Object.entries(index.images)) {
    await request(url, null, { status: 403, manual: true })
    for (const [role, session] of Object.entries(sessions)) {
      const allowed = Object.hasOwn(catalogs[role].images, stem)
      for (const method of ['GET', 'HEAD']) {
        const response = await request(url, session.cookie, { status: allowed ? 200 : 403, method, conditional: true, manual: true })
        if (allowed) {
          assert.equal(response.headers.get('content-type'), 'image/png')
          if (method === 'GET') assert.deepEqual(Buffer.from(await response.arrayBuffer()), await readFile(join(root, 'web/private', url)))
        }
      }
    }
  }
  const staticCases = [...MANUAL_STATIC_CASES, ...[
    '/manual/authz.json', '/manual/assets.json', '/manual/old.000000000000.png', '/manual/orders-01-filter.png',
  ].map(path => ({ name: path, path }))]
  for (const vector of staticCases) {
    for (const method of ['GET', 'HEAD']) {
      for (const cookie of [null, admin.cookie]) {
        for (const conditional of [false, true]) {
          const response = await request(vector.path, cookie, { status: 403, method, manual: true, conditional })
          assert.equal(await response.text(), '', '拒绝响应不得带哨兵或静态正文')
          staticResults.push({ name: vector.name, path: vector.path, method, authenticated: !!cookie, conditional,
            status: response.status, cacheControl: response.headers.get('cache-control'), sentinelRead: false })
        }
      }
    }
  }
  const html = await readFile(join(root, 'web/dist/index.html'), 'utf8')
  const assets = [...html.matchAll(/(?:src|href)="(\/main\.[a-f0-9]{12}\.(?:js|css))"/g)].map(match => match[1])
  assert.equal(assets.length, 2, '首页须包含哈希 JS/CSS')
  for (const path of ['/', '/index.html', ...assets]) {
    for (const method of ['GET', 'HEAD']) {
      const response = await request(path, null, { status: 200, method })
      assert.equal(response.headers.get('cache-control'), assets.includes(path) ? 'public, max-age=31536000, immutable' : 'no-cache, must-revalidate')
      if (method === 'GET') assert.deepEqual(Buffer.from(await response.arrayBuffer()), await readFile(join(root, 'web/dist', path === '/' ? 'index.html' : path)))
    }
  }
  await request('/index.html?literal=%ff%00%25', null, { status: 200 })
  await request('/api/health?literal=%ff%00%25', null, { status: 200 })
  for (const path of ['/api/orders/customer%2F100%25', '/api/orders/%2e%2e']) {
    await request(path, null, { status: 401 })
    const response = await request(path, sessions.staff.cookie, { status: 404 })
    assert.equal(response.headers.get('cache-control'), 'no-store')
    assert.equal((await response.json()).error, '订单不存在')
  }
  await request('/api/health', null, { status: 200 })
  await request('/api/auth/logout', sessions.staff.cookie, { method: 'POST', status: 204 })
  await request('/api/manual', sessions.staff.cookie, { status: 401, manual: true })
  for (const url of Object.values(index.images)) {
    await request(url, sessions.staff.cookie, { status: 403, manual: true, conditional: true })
    await request(url, sessions.customer.cookie, { status: 403, manual: true, conditional: true })
  }
  await writeFile(join(work, 'evidence.json'), JSON.stringify({
    packageRoot: root, platform: process.platform + '/' + process.arch,
    scope: '离线包正常会话与本机登录替身；非完整Bridge链路，不连接目标ERP',
    topics: checked.topics, images: checked.images, results,
    staticRoot: join(work, 'static'), baselineBin, baselineResults, staticResults,
    checks: ['匿名401/403', 'Rust响应通过F真实客户端schema及二次授权收窄', '按角色正文与alt裁剪', 'GET/HEAD原图与映射一致', '原图逐字节匹配', '条件/Range请求不能绕过授权', '旧hash、私有索引与任意深层/字面%编码静态别名403且无哨兵', '退出及同机切客户拒绝旧URL', 'private,no-store,Vary:Cookie且无验证缓存头'],
  }, null, 2) + '\n')
  console.log(`离线包手册烟测通过：4 角色，${checked.images} 原图，证据 ${join(work, 'evidence.json')}`)
} finally {
  for (const server of servers) {
    server.child.kill('SIGTERM')
    if (server.child.exitCode === null && server.child.signalCode === null) await once(server.child, 'exit')
    await writeFile(join(work, server.label + '.log'), server.output)
  }
  await new Promise(resolve => upstream.close(resolve))
  await rm(passwordFile, { force: true })
}
