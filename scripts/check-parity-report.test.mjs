import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { EXPECTED_SCENARIOS, REQUIRED_COUNTS, verifyParityReport } from './check-parity-report.mjs'

const checker = fileURLToPath(new URL('./check-parity-report.mjs', import.meta.url))
const candidateSha = '1'.repeat(64)
const rustSha = '2'.repeat(64)
const bridgeSha = '3'.repeat(64)
const revision = '4'.repeat(40)
const baseline = '60670bafbef3ebb617911c816660537a56fd2b09'
const runUrl = 'https://github.com/Woveln/erp-sales-ordering/actions/runs/123'

function fixture(mode = 'compare') {
  return {
    runId: 'fixture',
    mode,
    ok: true,
    fullComparison: mode === 'compare',
    results: EXPECTED_SCENARIOS.map(name => ({
      name,
      ok: true,
      sides: {},
      comparison: {
        counts: Object.fromEntries(REQUIRED_COUNTS.map(key => [key, 0])),
        paths: [],
      },
    })),
    matrix: Array.from({ length: 93 }, (_, index) => ({ index })),
    artifacts: {
      baseline,
      candidate: {
        sha256: candidateSha,
        manifest: {
          origin: mode === 'compare' ? 'ci' : 'local',
          commit: revision,
          sha256: candidateSha,
          baseline,
          rustSha256: rustSha,
          bridgeSha256: bridgeSha,
          mainPackage: 'github.com/Woveln/erp-sales-ordering/cmd/sales',
          ...(mode === 'compare' ? { ciRun: runUrl } : {}),
        },
      },
      rust: { sha256: rustSha },
      bridge: { sha256: bridgeSha },
    },
  }
}

function expectFailure(report, pattern, mode = 'compare') {
  const failures = verifyParityReport(report, {
    mode, candidateSha, rustSha, bridgeSha, revision, runUrl, baseline,
  })
  assert.ok(failures.length, '应拒绝无效报告')
  assert.match(failures.join('\n'), pattern)
}

test('冻结场景清单恰为 22 个唯一名称，必需计数恰为五项', () => {
  assert.equal(EXPECTED_SCENARIOS.length, 22)
  assert.equal(new Set(EXPECTED_SCENARIOS).size, 22)
  assert.deepEqual(REQUIRED_COUNTS, ['http', 'requests', 'wire', 'db', 'coverage'])
})

test('完整 compare 与 diagnose 正例通过', () => {
  for (const mode of ['compare', 'diagnose']) {
    assert.deepEqual(verifyParityReport(fixture(mode), {
      mode, candidateSha, rustSha, bridgeSha, revision, runUrl, baseline,
    }), [])
  }
})

test('重复、缺失、未知和空场景均拒绝', () => {
  const duplicate = fixture()
  duplicate.results[1] = structuredClone(duplicate.results[0])
  expectFailure(duplicate, /重复场景 bridge-retry-drop/)

  const missing = fixture()
  missing.results.pop()
  expectFailure(missing, /results=21[\s\S]*缺少场景 units-mirror/)

  const unknown = fixture()
  unknown.results.at(-1).name = 'not-a-frozen-scenario'
  expectFailure(unknown, /未知场景 not-a-frozen-scenario/)

  const empty = fixture()
  empty.results = []
  expectFailure(empty, /results=0[\s\S]*缺少场景 bridge-retry-drop/)
})

test('五项计数必须存在且严格为数字零', () => {
  for (const key of REQUIRED_COUNTS) {
    const report = fixture()
    report.results[0].comparison.counts[key] = 1
    expectFailure(report, new RegExp(`计数非数字零 ${EXPECTED_SCENARIOS[0]}\\.${key}=1`))
  }
  for (const value of [null, '0', false, undefined, Number.NaN, -0]) {
    const report = fixture()
    report.results[0].comparison.counts.http = value
    expectFailure(report, new RegExp(`计数非数字零 ${EXPECTED_SCENARIOS[0]}\\.http=`))
  }
  const missing = fixture()
  delete missing.results[0].comparison.counts.coverage
  expectFailure(missing, /缺少计数 bridge-retry-drop\.coverage/)

  const empty = fixture()
  empty.results[0].comparison.counts = {}
  expectFailure(empty, /缺少计数 bridge-retry-drop\.http/)

  const extra = fixture()
  extra.results[0].comparison.counts.other = 0
  expectFailure(extra, /未知计数 bridge-retry-drop\.other/)

  const invalid = fixture()
  invalid.results[0].comparison.counts = ['0', '0', '0', '0', '0']
  expectFailure(invalid, /缺少计数字段 bridge-retry-drop/)
})

test('结果错误、差异路径、矩阵和来源摘要异常均拒绝', () => {
  const failed = fixture()
  failed.results[0].ok = false
  expectFailure(failed, /场景未通过 bridge-retry-drop/)

  const error = fixture()
  error.results[0].error = 'boom'
  expectFailure(error, /场景错误 bridge-retry-drop/)

  const cleanup = fixture()
  cleanup.results[0].cleanup = 'leak'
  expectFailure(cleanup, /场景清理错误 bridge-retry-drop/)

  const paths = fixture()
  paths.results[0].comparison.paths.push({ path: 'http.status' })
  expectFailure(paths, /比较差异未清空 bridge-retry-drop/)

  const matrix = fixture()
  matrix.matrix.pop()
  expectFailure(matrix, /matrix=92/)

  const incomplete = fixture()
  incomplete.fullComparison = false
  expectFailure(incomplete, /fullComparison=false/)

  const origin = fixture()
  origin.artifacts.candidate.manifest.origin = 'local'
  expectFailure(origin, /origin/)

  const ciRun = fixture()
  ciRun.artifacts.candidate.manifest.ciRun = runUrl + '/extra'
  expectFailure(ciRun, /ciRun/)

  const candidate = fixture()
  candidate.artifacts.candidate.sha256 = '5'.repeat(64)
  expectFailure(candidate, /candidate sha/)

  const manifest = fixture()
  manifest.artifacts.candidate.manifest.rustSha256 = '6'.repeat(64)
  expectFailure(manifest, /candidate manifest rust sha/)
})

test('命令行正例成功并输出唯一场景数，无效报告非零退出', () => {
  const directory = mkdtempSync(join(tmpdir(), 'parity-report-check-'))
  try {
    const args = [
      candidateSha, rustSha, bridgeSha, revision, runUrl, baseline,
    ]
    const run = report => {
      const file = join(directory, 'report.json')
      writeFileSync(file, JSON.stringify(report))
      return spawnSync(process.execPath, [checker, file, 'compare', ...args], { encoding: 'utf8' })
    }
    const good = run(fixture())
    assert.equal(good.status, 0, good.stderr)
    assert.match(good.stdout, /^parity compare: 22\/22 unique scenarios, fullComparison=true, runId=fixture\n$/)

    const duplicate = fixture()
    duplicate.results[1] = structuredClone(duplicate.results[0])
    const repeated = run(duplicate)
    assert.equal(repeated.status, 1)
    assert.match(repeated.stderr, /重复场景 bridge-retry-drop/)

    const emptyCounts = fixture()
    emptyCounts.results[0].comparison.counts = {}
    const empty = run(emptyCounts)
    assert.equal(empty.status, 1)
    assert.match(empty.stderr, /缺少计数 bridge-retry-drop\.http/)

    const invalidType = fixture()
    invalidType.results[0].comparison.counts.db = '0'
    const typed = run(invalidType)
    assert.equal(typed.status, 1)
    assert.match(typed.stderr, /计数非数字零 bridge-retry-drop\.db=0/)
  } finally {
    rmSync(directory, { recursive: true, force: true })
  }
})
