import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { copyFileSync, existsSync, mkdtempSync, readFileSync, rmSync, symlinkSync } from 'node:fs'
import { createServer } from 'node:net'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { root } from './stack.mjs'
import { Bindings, difference, normalize } from './normalize.mjs'

function invoke(args, env = {}, preload = []) {
  const result = spawnSync(process.execPath, [...preload, 'tests/parity/run.mjs', ...args], {
    cwd: root, encoding: 'utf8', timeout: 45000, env: { ...process.env, ...env },
  })
  assert.ifError(result.error)
  assert.equal(result.status, 1, result.stdout + result.stderr)
  return result.stdout + result.stderr
}

test('拒绝未知、缺值、重复、空集和歧义参数', () => {
  for (const [args, expected] of [
    ['--only nosuch --no-legacy --candidate-bin=/missing', /必须明确/],
    ['self --candidate-bin=/missing', /candidate-bin=/], ['compare', /candidate-bin/],
    ['self --only', /缺值/], ['self extra', /extra/], ['self --foo', /--foo/],
    ['self --only health-session,nosuch', /未知场景 nosuch/], ['self --only nosuch', /未知场景 nosuch/],
    ['self --only legacy-db-migration --no-legacy', /空场景集/], ['self --no-legacy --no-legacy', /重复/],
  ]) assert.match(invoke(args.split(' ')), expected)
})

test('拒绝坏路径、Rust 本体、软链和同摘要副本', context => {
  const dir = mkdtempSync(join(root, 'target/identity-'))
  context.after(() => rmSync(dir, { recursive: true }))
  const rust = join(root, 'target/release/sales-ordering')
  const link = join(dir, 'link'), copy = join(dir, 'copy')
  symlinkSync(rust, link)
  copyFileSync(rust, copy)
  for (const [index, candidate] of [join(dir, 'missing'), rust, link, copy].entries()) {
    const output = join(dir, `report-${index}`)
    const message = invoke(['compare', '--candidate-bin', candidate, '--candidate-sha', '0'.repeat(40), '--manifest', 'unused', '--out', output])
    assert.match(message, index ? /not to be strictly equal|notStrictEqual/ : /ENOENT.*missing/)
    assert.deepEqual(JSON.parse(readFileSync(output)).results, [])
  }
})

for (const [fault, expected] of [['interrupt', /B startup interrupted/], ['signal', /SIGTERM/], ['timeout', /场景超时/]]) {
  test(`B 启动故障回收两侧资源 ${fault}`, async context => {
    const dir = mkdtempSync(join(root, 'target/cleanup-'))
    context.after(() => rmSync(dir, { recursive: true }))
    const trace = join(dir, 'trace'), output = join(dir, 'report')
    const message = invoke(['self', '--only', 'manual-static', '--out', output],
      { PARITY_FAULT: fault, PARITY_TRACE: trace }, ['--import', './tests/parity/fault.mjs'])
    assert.match(message, expected)
    assert.equal(JSON.parse(readFileSync(output)).ok, false)
    const processes = readFileSync(trace, 'utf8').trim().split('\n').map(line => JSON.parse(line))
    assert.deepEqual(processes.map(item => item.name), ['mock', 'bridge', 'sales', 'mock', 'bridge'])
    for (const item of processes) {
      assert.equal(existsSync(dirname(item.dir)), false)
      assert.throws(() => process.kill(-item.pid, 0), { code: 'ESRCH' })
      const server = createServer()
      await new Promise((accept, reject) => server.once('error', reject).listen(item.port, '127.0.0.1', accept))
      await new Promise(accept => server.close(accept))
    }
  })
}

test('生成单号双向绑定，业务键、缺字段和数组顺序保留', () => {
  function sample(number) {
    const keys = new Bindings()
    keys.create('number', 'order', number)
    assert.throws(() => keys.create('number', 'duplicate', number))
    assert.throws(() => keys.create('number', 'order', 'other'))
    assert.throws(() => keys.lookup('number', 'unknown'))
    return normalize({ number, external_number: number, customer_id: 1, lines: [1, 2] }, { keys })
  }
  const original = sample('SO-20261215-0001'), renamed = sample('SO-20261215-0032')
  assert.equal(difference(original, renamed), null)
  renamed.lines.reverse()
  assert.equal(difference(original, renamed).path, 'lines.0')
  delete renamed.customer_id
  assert.equal(difference(original, renamed).path, 'customer_id')
})

test('两端分别拒绝前置失败，严格匹配步骤、原始状态和注入次数', context => {
  const dir = mkdtempSync(join(root, 'target/preconditions-'))
  context.after(() => rmSync(dir, { recursive: true }))
  for (const [name, step, status] of [['policy-import', 'template', 409], ['health-session', 'login-staff-5', 401], ['bridge-retry-drop', 'approve-read', 404]]) {
    const args = ['self', '--only', name, '--out']
    const clean = spawnSync(process.execPath, ['tests/parity/run.mjs', ...args, join(dir, name)], { cwd: root, timeout: 45000, encoding: 'utf8' })
    assert.ifError(clean.error)
    assert.equal(clean.status, 0, clean.stdout + clean.stderr)
    for (const side of ['A', 'B']) {
      const output = join(dir, name + side), trace = output + '-trace'
      invoke([...args, output], { PARITY_STEP: step, PARITY_SIDE: side, PARITY_STATUS: String(status), PARITY_TRACE: trace }, ['--import', './tests/parity/fault.mjs'])
      assert.equal(readFileSync(trace, 'utf8'), JSON.stringify([step, 200]) + '\n')
      const report = JSON.parse(readFileSync(output))
      assert.equal(report.results.length, 1)
      const [result] = report.results
      assert.equal(result.name, name)
      assert.equal(result.ok, false)
      assert.equal(result.cleanup, undefined)
      assert.match(result.error, new RegExp(`^${side} ${step} AssertionError .*${step} .*expected 200, got ${status} `))
    }
  }
})

test('合同与行的编号一致换名不影响比较，引用类型必须一致', () => {
  const sample = (ord, detail) => {
    const keys = new Bindings()
    keys.create('ord', 'order', ord)
    keys.create('detail', 'order/line', detail)
    return normalize({ http: { read: { body: { order: { zhibang_id: String(ord) } } } },
      wire: [{ path: `/v1/contracts/${ord}/detail-fields`, body: { rows: [{ row_id: detail }] } }] }, { keys, stack: {} })
  }
  assert.deepEqual(sample(1, 2), sample(88, 99))
  assert.equal(difference(sample(1, 2), sample(1, '2')).path, 'wire.0.body.rows.0.row_id')
})

test('物流持久化仅允许本侧实际端点，其他设置与外发路径保留原值', () => {
  const first = 'http://127.0.0.1:51101'
  const second = 'http://127.0.0.1:51102'
  const sample = (gateway, bridge_url = gateway, key = 'zhibang_logistics_companies') => normalize({
    db: { final: { system_settings: [{ key, value: { bridge_url } }] } },
  }, { stack: { gateway } })
  assert.deepEqual(sample(first), sample(second))
  for (const wrong of [second, first + '/wrong', first + '?', 'http://localhost:51101', '', null]) {
    assert.throws(() => sample(first, wrong), {
      code: 'ERR_ASSERTION', operator: 'strictEqual', message: /^\.db\.final\.system_settings\.0\.value\.bridge_url(?:\n|$)/,
      actual: wrong, expected: first,
    })
  }
  assert.equal(difference(sample(first, first, 'other'), sample(second, second, 'other')).path, 'db.final.system_settings.0.value.bridge_url')
  const wire = path => normalize({ wire: [{ path }] }, { stack: { gateway: first } })
  assert.equal(difference(wire('/options?'), wire('/options')).path, 'wire.0.path')
})
