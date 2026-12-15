import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { accessSync, constants, mkdtempSync, readFileSync, realpathSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { execFileSync } from 'node:child_process'
import { Stack, hashes, makeLegacyDb, root } from './stack.mjs'
import { Client } from './client.mjs'
import { digest, differences, dumpDb, normalize } from './normalize.mjs'
import { targets, verifyMutations } from './mutations.mjs'
import { ROUTES } from './routes.mjs'
import { scenarios } from './scenarios.mjs'

const baseline = '60670bafbef3ebb617911c816660537a56fd2b09'
const runId = randomUUID()
const abort = new AbortController()
for (const signal of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(signal, () => abort.abort(new Error(signal)))

function parse([mode, ...args]) {
  assert.ok(['self', 'compare', 'diagnose'].includes(mode), '必须明确指定 self、diagnose 或 compare')
  const options = { mode }
  while (args.length) {
    const flag = args.shift()
    assert.match(flag, /^--(out|bridge-bin|only|no-legacy|write-matrix|candidate-bin|manifest|candidate-sha|mutations)$/)
    const key = flag.slice(2)
    assert.ok(!Object.hasOwn(options, key), `重复 ${flag}`)
    if (['no-legacy', 'write-matrix', 'mutations'].includes(key)) options[key] = true
    else {
      const value = args.shift()
      assert.ok(value?.trim() && !value.startsWith('-'), `缺值 ${flag}`)
      options[key] = value
    }
  }
  for (const key of ['candidate-bin', 'manifest', 'candidate-sha']) assert.equal(Boolean(options[key]), mode !== 'self', key)
  if (options.mutations) assert.ok(mode !== 'compare' && !options.only && !options['no-legacy'] && !options['write-matrix'])
  const names = options.mutations ? targets : options.only?.split(',') ?? Object.keys(scenarios)
  assert.equal(new Set(names).size, names.length)
  for (const name of names) assert.ok(Object.hasOwn(scenarios, name), `未知场景 ${name}`)
  options.names = names.filter(name => !(options['no-legacy'] && scenarios[name].legacy))
  assert.ok(options.names.length, '空场景集')
  if (options['write-matrix']) assert.ok(!options.only && !options['no-legacy'] && mode === 'self')
  return options
}

function binary(path) {
  const file = realpathSync(path)
  assert.ok(statSync(file).isFile())
  accessSync(file, constants.X_OK)
  return { file, sha256: digest(readFileSync(file)) }
}

function preflight(options) {
  execFileSync('git', ['diff', '--exit-code', '--quiet', baseline, '--', 'Cargo.toml', 'Cargo.lock', 'src', 'demo', 'migrations', 'mock', 'web'], { cwd: root })
  const main = readFileSync(join(root, 'src/main.rs'), 'utf8').split('fn app_with_manuals(')[1].split('.route_layer(')[0]
  const fulfillment = readFileSync(join(root, 'src/fulfillment.rs'), 'utf8').split('fn routes()')[1].split('\n}')[0]
  const routes = main.split('.route(').slice(1).flatMap(section => {
    const [, path, methods] = section.match(/^\s*"(.+?)",([\s\S]*)/)
    return Array.from(methods.replace('fulfillment::routes()', fulfillment).matchAll(/\b(get|put|post|delete)\(/g), match => match[1].toUpperCase() + ' ' + path)
  })
  assert.deepEqual(routes.sort(), ROUTES.map(route => route.method + ' ' + route.path).sort())
  const rust = binary(join(root, 'target/release/sales-ordering'))
  const bridge = binary(options['bridge-bin'] ?? process.env.MOCK_TEST_BRIDGE_BIN ?? join(root, '../zhibang-bridge/target/debug/zhibang-bridge'))
  accessSync(join(root, 'web/dist/index.html'))
  let candidate = rust
  if (options.mode !== 'self') {
    candidate = binary(options['candidate-bin'])
    assert.notEqual(candidate.sha256, rust.sha256)
    const manifest = JSON.parse(readFileSync(options.manifest))
    assert.match(options['candidate-sha'], /^[a-f0-9]{40}$/)
    assert.equal(manifest.commit, options['candidate-sha'])
    assert.equal(manifest.sha256, candidate.sha256)
    assert.equal(manifest.baseline, baseline)
    assert.equal(manifest.rustSha256, rust.sha256)
    assert.equal(manifest.bridgeSha256, bridge.sha256)
    if (options.mode === 'compare') {
      assert.equal(manifest.origin, 'ci')
      assert.match(manifest.ciRun, /^https:\/\/github\.com\/Woveln\/erp-sales-ordering\/actions\/runs\/\d+$/)
    } else assert.equal(manifest.origin, 'local')
    const build = execFileSync('go', ['version', '-m', candidate.file], { encoding: 'utf8', timeout: 10000 })
    assert.match(build, /: go1\.(?:2[6-9]|[3-9]\d)\b/)
    assert.match(build, /^\s*build\s+CGO_ENABLED=1$/m)
    assert.match(build, /^\s*build\s+vcs.modified=false$/m)
    assert.equal(build.match(/build\s+vcs.revision=(\w+)/)?.[1], manifest.commit)
    assert.equal(build.match(/^\s*path\s+(\S+)$/m)?.[1], manifest.mainPackage)
    assert.equal(manifest.mainPackage, 'github.com/Woveln/erp-sales-ordering/cmd/sales')
    Object.assign(candidate, { build, manifest })
  }
  return { rust, bridge, candidate, baseline }
}

async function run(name, artifacts, hash, dir, mutations) {
  const scenario = scenarios[name]
  const plan = Array.from({ length: 20 }, () => randomUUID())
  const start = Date.now()
  const legacy = scenario.legacy ? join(dir, 'v17.sqlite') : null
  if (legacy) makeLegacyDb(legacy, hash.customer)
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(new Error('场景超时')), 120000)
  const signal = AbortSignal.any([controller.signal, abort.signal])
  const stacks = []
  const result = { name, ok: false, sides: {} }
  let client, side, raw
  try {
    const observations = []
    for (side of ['A', 'B']) {
      const bin = side === 'A' ? artifacts.rust.file : artifacts.candidate.file
      const stack = new Stack({ role: 'admin', ...scenario, dir: join(dir, name + side), signal, legacy, bin,
        ref: artifacts.rust.file, bridgeBin: artifacts.bridge.file, hash })
      stacks.push(stack)
      client = new Client(stack, plan, start)
      result.sides[side] = { processes: stack.processes, coverage: client.coverage, evidence: client.evidence }
      if (legacy) client.before = dumpDb(legacy)
      await stack.boot()
      await scenario.fn(client)
      signal.throwIfAborted()
      client.step = 'final'
      raw = client.finish()
      observations.push(normalize(raw, client))
    }
    const counts = { http: 0, requests: 0, wire: 0, db: 0, coverage: 0 }
    result.comparison = { counts, paths: [] }
    for (const diff of differences(...observations)) {
      counts[diff.path.split('.')[0]]++
      if (result.comparison.paths.length < 200) {
        const entry = { path: diff.path }
        if (diff.missing) entry.missing = diff.missing
        else if (!/password|session|cookie|token/i.test(diff.path) && (diff.path.match(/^http\.(staff|customer|local)(kind|invalid)\.body$/) || (typeof diff.left !== 'object' && typeof diff.right !== 'object'))) {
          entry.left = JSON.stringify(diff.left).slice(0, 200)
          entry.right = JSON.stringify(diff.right).slice(0, 200)
        }
        result.comparison.paths.push(entry)
      }
    }
    if (result.comparison.paths.length) throw new Error('首差 ' + JSON.stringify(result.comparison.paths[0]))
    if (mutations) result.detections = verifyMutations(name, observations[0], raw, client)
    result.ok = true
  } catch (error) {
    result.error = `${side ?? 'compare'} ${client?.step ?? 'boot'} ${error.stack.slice(0, 800)}`
  } finally {
    clearTimeout(timer)
    for (const stack of stacks.reverse()) await stack.stop().catch(error => { result.ok = false; result.cleanup = error.message })
    controller.abort()
  }
  console.log(result.ok ? 'PASS' : 'FAIL', name, result.error ?? '', result.cleanup ?? '')
  return result
}

function matrix(results) {
  return ROUTES.map(route => {
    const hits = results.filter(result => result.ok).flatMap(result => result.sides.A.coverage.filter(hit => hit.method === route.method && hit.path === route.path)
      .map(hit => ({ ...hit, scenario: result.name })))
    const states = filter => [...new Set(hits.filter(filter).map(hit => `${hit.actor}/${hit.status}`))]
    return { ...route, probes: states(hit => hit.scenario === 'unauth-probe'),
      success: states(hit => hit.scenario !== 'unauth-probe' && hit.status < 300),
      denied: states(hit => hit.scenario !== 'unauth-probe' && hit.status >= 400 && hit.status < 500),
      errors: states(hit => hit.status >= 500) }
  })
}

function writeMatrix(report) {
  const lines = ['# 本地 Rust 自对照', '', `运行 ${report.runId}，${report.matrix.length} 条方法及路径。— 表示该列未验证。`, '',
    '|方法和路径|匿名探针|成功|拒绝或无效输入|基线异常|', '|---|---|---|---|---|']
  for (const row of report.matrix) lines.push(`|${row.method} \`${row.path}\`|` + [row.probes, row.success, row.denied, row.errors].map(values => values.join(' ') || '—').join('|') + '|')
  writeFileSync(join(root, 'tests/parity/COVERAGE.md'), lines.join('\n') + '\n')
}

async function main() {
  const options = parse(process.argv.slice(2))
  const output = resolve(options.out ?? join(root, `target/parity-${runId}.json`))
  const report = { runId, mode: options.mode, ok: false, fullComparison: false, results: [] }
  const save = flag => writeFileSync(output, JSON.stringify(report, null, 2), { flag, mode: 0o600 })
  save('wx')
  report.artifacts = preflight(options)
  const dir = mkdtempSync(join(root, 'target/parity-'))
  try {
    const hash = hashes(report.artifacts.rust.file, dir)
    for (const name of options.names) {
      abort.signal.throwIfAborted()
      report.results.push(await run(name, report.artifacts, hash, dir, options.mutations))
      save('w')
    }
    for (const artifact of [report.artifacts.rust, report.artifacts.bridge, report.artifacts.candidate]) assert.equal(binary(artifact.file).sha256, artifact.sha256)
  } finally { rmSync(dir, { recursive: true, force: true }) }
  abort.signal.throwIfAborted()
  report.matrix = matrix(report.results)
  report.ok = report.results.every(result => result.ok)
  report.fullComparison = report.ok && options.mode === 'compare' && !options.only && !options['no-legacy']
  if (report.ok && options['write-matrix']) writeMatrix(report)
  save('w')
  console.log(options.mode, report.results.filter(result => result.ok).length + '/' + report.results.length, output)
  if (!report.ok) process.exitCode = 1
}

main().catch(error => { console.error(error); process.exitCode = 1 })
