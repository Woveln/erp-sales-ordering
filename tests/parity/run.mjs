// 黑盒差分运行器：同一场景在参照栈(A)与候选栈(B)顺序执行，归一化后逐项比对。
// 退出码：0=全部一致；1=存在差异或运行错误；2=--inject-diff 负例模式下成功检出故意差异。
//
// 用法（仓库根目录）：
//   node tests/parity/run.mjs                     # Rust 自对照（双侧同为参照二进制）
//   node tests/parity/run.mjs --inject-diff       # 故意改一侧一个字段，验证检出能力（期望检出）
//   node tests/parity/run.mjs --candidate-bin /path/to/go-binary --ref-bin target/debug/sales-ordering
//   node tests/parity/run.mjs --only quote-basic,contract-write
//   node tests/parity/run.mjs --no-legacy
// 前置：cargo build（开单）+ cd web && npm ci && node build.mjs + Bridge 二进制（见 README）。
import { join, resolve, dirname } from 'node:path'
import { fileURLToPath } from 'node:url'
import { writeFileSync } from 'node:fs'
import { SCENARIOS, LEGACY_SCENARIOS, Client } from './scenarios.mjs'
import { ROUTES } from './routes.mjs'
import { Normalizer, normalizeHttp } from './normalize.mjs'
import { startStack, dumpDb, preflight, root } from './stack.mjs'

function args(argv) {
  const o = { _: [] }
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i]
    if (!a.startsWith('--')) { o._.push(a); continue }
    const k = a.slice(2)
    if (k === 'inject-diff' || k === 'no-legacy' || k === 'write-matrix' || k === 'keep-stack') o[k] = true
    else o[k] = argv[++i]
  }
  return o
}
const opts = args(process.argv.slice(2))
const refBin = resolve(opts['ref-bin'] ?? join(root, 'target/debug', process.platform === 'win32' ? 'sales-ordering.exe' : 'sales-ordering'))
const candidateBin = resolve(opts['candidate-bin'] ?? refBin)
const bridgeBin = resolve(opts['bridge-bin'] ?? process.env.MOCK_TEST_BRIDGE_BIN
  ?? join(root, '..', 'zhibang-bridge', 'target/debug', process.platform === 'win32' ? 'zhibang-bridge.exe' : 'zhibang-bridge'))
const only = opts.only ? new Set(opts.only.split(',')) : null
const outPath = resolve(opts.out ?? '/tmp/opencode/parity-results.json')

function firstDiff(a, b, path = '') {
  if (JSON.stringify(a) === JSON.stringify(b)) return null
  if (typeof a !== 'object' || typeof b !== 'object' || a === null || b === null) return `${path}: ${JSON.stringify(a)} != ${JSON.stringify(b)}`
  const keys = [...new Set([...Object.keys(a), ...Object.keys(b)])].sort()
  for (const k of keys) {
    const d = firstDiff(a[k], b[k], path ? path + '.' + k : k)
    if (d) return d
  }
  return path + ': (shape)'
}

async function runScenarioOnSide(scenario, stack, { inject = false } = {}) {
  const normalizer = new Normalizer()
  const client = new Client(stack)
  if (inject) {
    const orig = client.raw.bind(client)
    client.raw = async (...a) => {
      const r = await orig(...a)
      if (r.body && typeof r.body === 'object' && typeof r.body.total_cents === 'number') r.body.total_cents += 1
      return r
    }
  }
  const timeout = new Promise((_, rej) => setTimeout(() => rej(new Error('场景超时 240s')), 240_000))
  const result = await Promise.race([scenario.fn(client), timeout])
  const [counters, lastAdd, lastDetail] = await Promise.all([
    stack.mockState.counters(), stack.mockState.lastContractAdd(), stack.mockState.lastDetailSave(),
  ])
  return {
    result: normalizer.value(result),
    dbMain: dumpDb(normalizer, stack.mainDb),
    dbMirror: dumpDb(normalizer, stack.mirrorDb),
    mock: {
      counters: normalizer.value(counters),
      lastContractAdd: normalizer.value(lastAdd),
      lastDetailSave: normalizer.value(lastDetail),
    },
  }
}

async function runGroup(label, scenarios, makeOpts) {
  const results = []
  console.log(`\n== ${label} ==`)
  const A = await startStack({ label: label + '-ref', salesBin: refBin, refBin, bridgeBin, ...makeOpts })
  const B = await startStack({ label: label + '-cand', salesBin: candidateBin, refBin, bridgeBin, ...makeOpts })
  console.log(`A(参照) sales=${A.sales} dir=${A.dir}`)
  console.log(`B(候选) sales=${B.sales} dir=${B.dir}`)
  try {
    for (const scenario of scenarios) {
      if (only && !only.has(scenario.name)) continue
      const t0 = Date.now()
      let ra, rb, err = null
      try { ra = await runScenarioOnSide(scenario, A) } catch (e) { err = 'A: ' + e.stack.split('\n').slice(0, 3).join(' | ') }
      if (!err) {
        try { rb = await runScenarioOnSide(scenario, B, { inject: !!opts['inject-diff'] }) } catch (e) { err = 'B: ' + e.message }
      }
      const ms = Date.now() - t0
      if (err) { results.push({ name: scenario.name, ok: false, error: err, ms }); console.log(`FAIL ${scenario.name} (${ms}ms) ${err}`); continue }
      const diffs = []
      for (const part of ['result', 'dbMain', 'dbMirror', 'mock']) {
        const d = firstDiff(ra[part], rb[part], part)
        if (d) diffs.push(d)
      }
      const ok = diffs.length === 0
      results.push({ name: scenario.name, ok, ms, diffs: diffs.slice(0, 5) })
      console.log(`${ok ? 'PASS' : 'FAIL'} ${scenario.name} (${ms}ms)${ok ? '' : '\n  ' + diffs.slice(0, 3).join('\n  ')}`)
    }
  } finally {
    if (!opts['keep-stack']) { A.stop(); B.stop() }
  }
  return results
}

preflight({ salesBin: candidateBin, refBin, bridgeBin })
const all = []
all.push(...await runGroup('main', SCENARIOS, {}))
if (!opts['no-legacy']) all.push(...await runGroup('legacy', LEGACY_SCENARIOS, { legacyUntil: 17 }))

const failed = all.filter(r => !r.ok)
const matrix = ROUTES.map(r => ({
  ...r, level: r.coveredBy && all.some(s => s.name === r.coveredBy) ? '场景' : '探针',
}))
const summary = {
  refBin, candidateBin, bridgeBin, selfCompare: candidateBin === refBin, injectDiff: !!opts['inject-diff'],
  total: all.length, passed: all.filter(r => r.ok).length, failed: failed.map(f => f.name),
  results: all, routesTotal: ROUTES.length,
  routesByScenario: matrix.filter(m => m.level === '场景').length,
}
writeFileSync(outPath, JSON.stringify(summary, null, 2))
if (opts['write-matrix']) {
  const lines = ['# 覆盖矩阵（由 run.mjs --write-matrix 生成，勿手改）', '',
    `基线路由 ${matrix.length} 条；场景级 ${summary.routesByScenario} 条；其余由未登录探针逐条比对（状态码+归一化体）。`, '',
    '| 方法 | 路径 | guard | 覆盖场景 | 级别 |', '|---|---|---|---|---|']
  for (const m of matrix) lines.push(`| ${m.method} | \`${m.path}\` | ${m.guard} | ${m.coveredBy ?? '-'} | ${m.level} |`)
  lines.push('', '## 场景清单', '', ...all.map(s => `- ${s.ok ? 'PASS' : 'FAIL'} \`${s.name}\``))
  writeFileSync(join(dirname(fileURLToPath(import.meta.url)), 'COVERAGE.md'), lines.join('\n') + '\n')
  console.log('已写 COVERAGE.md')
}
console.log(`\n合计 ${summary.passed}/${summary.total} 通过；结果：${outPath}`)
if (opts['inject-diff']) {
  const detected = failed.length > 0
  console.log(detected ? '故意差异已检出（检出能力 OK）' : '!! 故意差异未被检出，检出器失效')
  process.exit(detected ? 2 : 1)
}
process.exit(failed.length ? 1 : 0)
