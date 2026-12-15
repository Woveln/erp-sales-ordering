import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

export const EXPECTED_SCENARIOS = Object.freeze([
  'bridge-retry-drop',
  'catalog-reads',
  'contract-write',
  'draft-lifecycle',
  'gap-4637-missing',
  'gap-cold-bridge',
  'gap-fulfillment-import',
  'gap-header-506',
  'gap-split-shuffled',
  'gap-upgrade-shape',
  'health-session',
  'legacy-db-migration',
  'manual-static',
  'money-rules-admin',
  'order-lifecycle',
  'personnel-settings',
  'policy-import',
  'price-schemes',
  'quote-basic',
  'reports-exports',
  'unauth-probe',
  'units-mirror',
])

export const REQUIRED_COUNTS = Object.freeze(['http', 'requests', 'wire', 'db', 'coverage'])
export const MATRIX_LENGTH = 93
const mainPackage = 'github.com/Woveln/erp-sales-ordering/cmd/sales'

const plainObject = value => value !== null && typeof value === 'object' && !Array.isArray(value)

export function verifyParityReport(report, expected) {
  const failures = []
  if (!plainObject(report)) return ['报告不是 JSON 对象']
  if (report.mode !== expected.mode) failures.push(`mode ${String(report.mode)}`)
  if (report.ok !== true) failures.push('ok!=true')
  if (report.fullComparison !== (expected.mode === 'compare')) failures.push(`fullComparison=${String(report.fullComparison)}`)

  const seen = new Set()
  const results = Array.isArray(report.results) ? report.results : null
  if (!results) failures.push('results 不是数组')
  else {
    if (results.length !== EXPECTED_SCENARIOS.length) failures.push(`results=${results.length}`)
    for (const [index, result] of results.entries()) {
      if (!plainObject(result)) {
        failures.push(`结果 ${index} 不是对象`)
        continue
      }
      const name = result.name
      if (typeof name !== 'string' || !name) failures.push(`结果 ${index} 缺少场景名`)
      else if (seen.has(name)) failures.push(`重复场景 ${name}`)
      else if (!EXPECTED_SCENARIOS.includes(name)) failures.push(`未知场景 ${name}`)
      else seen.add(name)

      if (result.ok !== true) failures.push(`场景未通过 ${String(name)}`)
      if (Object.hasOwn(result, 'error')) failures.push(`场景错误 ${String(name)}`)
      if (Object.hasOwn(result, 'cleanup')) failures.push(`场景清理错误 ${String(name)}`)

      const comparison = result.comparison
      if (!plainObject(comparison)) failures.push(`缺少比较结果 ${String(name)}`)
      else {
        const counts = comparison.counts
        if (!plainObject(counts)) failures.push(`缺少计数字段 ${String(name)}`)
        else {
          for (const key of REQUIRED_COUNTS) {
            if (!Object.hasOwn(counts, key)) failures.push(`缺少计数 ${String(name)}.${key}`)
            else if (typeof counts[key] !== 'number' || !Object.is(counts[key], 0)) {
              failures.push(`计数非数字零 ${String(name)}.${key}=${String(counts[key])}`)
            }
          }
          for (const key of Object.keys(counts)) {
            if (!REQUIRED_COUNTS.includes(key)) failures.push(`未知计数 ${String(name)}.${key}`)
          }
        }
        if (!Array.isArray(comparison.paths) || comparison.paths.length !== 0) {
          failures.push(`比较差异未清空 ${String(name)}`)
        }
      }
    }
    for (const name of EXPECTED_SCENARIOS) {
      if (!seen.has(name)) failures.push(`缺少场景 ${name}`)
    }
  }

  if (!Array.isArray(report.matrix) || report.matrix.length !== MATRIX_LENGTH) {
    failures.push(`matrix=${Array.isArray(report.matrix) ? report.matrix.length : 'not-array'}`)
  }

  const artifacts = plainObject(report.artifacts) ? report.artifacts : {}
  for (const key of ['candidate', 'rust', 'bridge']) {
    if (!plainObject(artifacts[key])) failures.push(`artifacts.${key} 不是对象`)
  }
  const candidate = plainObject(artifacts.candidate) ? artifacts.candidate : {}
  const rust = plainObject(artifacts.rust) ? artifacts.rust : {}
  const bridge = plainObject(artifacts.bridge) ? artifacts.bridge : {}
  if (candidate.sha256 !== expected.candidateSha) failures.push('candidate sha')
  if (rust.sha256 !== expected.rustSha) failures.push('rust sha')
  if (bridge.sha256 !== expected.bridgeSha) failures.push('bridge sha')
  if (artifacts.baseline !== expected.baseline) failures.push('baseline')

  const manifest = plainObject(candidate.manifest) ? candidate.manifest : {}
  if (manifest.commit !== expected.revision) failures.push('candidate revision')
  if (manifest.sha256 !== expected.candidateSha) failures.push('candidate manifest sha')
  if (manifest.baseline !== expected.baseline) failures.push('candidate manifest baseline')
  if (manifest.rustSha256 !== expected.rustSha) failures.push('candidate manifest rust sha')
  if (manifest.bridgeSha256 !== expected.bridgeSha) failures.push('candidate manifest bridge sha')
  if (manifest.mainPackage !== mainPackage) failures.push('candidate mainPackage')
  if (expected.mode === 'compare') {
    if (manifest.origin !== 'ci') failures.push('origin')
    if (manifest.ciRun !== expected.runUrl) failures.push('ciRun')
  } else if (manifest.origin !== 'local') failures.push('origin')

  return failures
}

function main() {
  const [file, mode, candidateSha, rustSha, bridgeSha, revision, runUrl, baseline] = process.argv.slice(2)
  if (!file || !mode) {
    console.error('用法：check-parity-report.mjs <报告> <compare|diagnose> ...')
    process.exitCode = 2
    return
  }
  let report
  try {
    report = JSON.parse(readFileSync(file, 'utf8'))
  } catch (error) {
    console.error(`正式结果校验失败：无法读取报告（${error.message}）`)
    process.exitCode = 1
    return
  }
  const failures = verifyParityReport(report, { mode, candidateSha, rustSha, bridgeSha, revision, runUrl, baseline })
  if (failures.length) {
    console.error(`正式结果校验失败：${failures.join(', ')}`)
    process.exitCode = 1
    return
  }
  console.log(`parity ${mode}: ${report.results.length}/22 unique scenarios, fullComparison=${report.fullComparison}, runId=${report.runId}`)
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main()
