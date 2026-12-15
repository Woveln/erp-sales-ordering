import assert from 'node:assert/strict'
import { dumpDb, workbook } from './normalize.mjs'

const kind = 'customer-policies'
const base = '/api/admin/policy-import/' + kind
const header = username => ({ 'X-Policy-Expected-Account': Buffer.from(username).toString('base64url') })
const tables = ['rebate_rules', 'gift_rules_v2', 'rule_audit', 'customer_product_freight', 'customer_product_freight_audit']

export async function policyImport(client) {
  const account = header('admin')
  const call = (step, path, body, status = 200, headers = account) => client.request(step, 'local', body === undefined ? 'GET' : 'POST', base + path, body, status, headers)
  const before = client.checkpoint('before')
  const template = await call('template', '/template.xlsx')
  const sheet = template.book.sheets.find(item => item.name === '导入表')
  assert.ok(sheet.layout.find(item => item[0] === 'dataValidations')[3].length >= 3)
  assert.equal(Object.keys(sheet.cells).length, 27)
  const columns = (await call('csv', '/template')).body.replace(/^\ufeff/, '').split(/\r?\n/)[0].split(',')
  assert.equal(columns.length, 27)
  const values = ['禾川商贸（模拟）', '荞麦窝窝头', '箱', '', '3', '10', '2', '箱', '0.5']
  const bytes = workbook(template.body, values)
  assert.match((await call('bad-zip', '/parse-xlsx', Buffer.from('not-a-zip'), 400)).body.error, /Excel 文件无效/)
  const { csv } = (await call('parse', '/parse-xlsx', bytes)).body
  assert.ok(csv.includes(values.join(',')), csv)
  const preview = (await call('preview', '/preview', { csv })).body
  assert.deepEqual([preview.actor, preview.kind, preview.row_count, preview.rows.length, preview.impacts.length, preview.created, preview.issues], ['admin', kind, 1, 1, 3, 3, []])
  assert.match(preview.preview_token, /^[a-f0-9]{64}$/)
  const [batch_id, wrong, close] = client.plan
  const confirm = { csv, batch_id, preview_token: preview.preview_token }
  const batch = `/batches/${batch_id}`
  const closing = `/batches/${close}/close`
  for (const [path, data] of [['/template.xlsx'], ['/parse-xlsx', bytes], ['/preview', { csv }], ['/confirm', confirm], [batch], [closing, {}]]) {
    for (const [expected, headers] of [['import_account_required', {}], ['import_account_mismatch', header('mock')]]) {
      assert.equal((await call(expected + path, path, data, 409, headers)).body.code, expected)
    }
  }
  const untouched = client.checkpoint('denied')
  for (const name of [...tables, 'policy_import_batches']) assert.deepEqual(untouched[name], before[name])
  assert.equal((await call('absent', batch, undefined, 404)).body.code, 'batch_pending')
  const tamper = preview.preview_token.replace(/^./, initial => initial === 'a' ? 'b' : 'a')
  client.keys.create('preview', 'tamper', tamper)
  const rejected = (await call('tamper', '/confirm', { csv, batch_id: wrong, preview_token: tamper }, 409)).body
  assert.equal(rejected.code, 'preview_stale')
  const stable = client.checkpoint('rejected')
  for (const name of tables) assert.deepEqual(stable[name], before[name])
  const receipt = (await call('confirm', '/confirm', confirm)).body
  assert.deepEqual(receipt, { actor: 'admin', kind, batch_id, status: 'succeeded', code: 'committed', message: '导入已完成', issues: [], count: 3, created: 3, overwritten: 0, unchanged: 0 })
  const written = client.checkpoint('committed')
  assert.deepEqual(tables.map(name => written[name].length - before[name].length), [1, 1, 2, 1, 1])
  assert.equal(written.customer_product_freight[0].unit_cents, 50)
  assert.deepEqual((await call('replay', '/confirm', confirm)).body, receipt)
  assert.deepEqual((await call('status', batch)).body, receipt)
  assert.match((await call('mismatch', '/confirm', { ...confirm, csv: csv + '\n' }, 409)).body.error, /批次号/)
  assert.deepEqual(dumpDb(client.stack.db), written)
  const closed = (await call('close', closing, {})).body
  assert.equal(closed.code, 'batch_closed')
  assert.deepEqual((await call('close-again', closing, {})).body, closed)
  assert.deepEqual((await call('closed-confirm', '/confirm', { ...confirm, batch_id: close }, 409)).body, closed)
  const after = client.checkpoint('closed')
  for (const name of tables) assert.deepEqual(after[name], written[name])
  assert.equal(after.policy_import_batches.length, 3)
  for (const [id, result] of [[batch_id, receipt], [wrong, rejected], [close, closed]]) {
    const row = after.policy_import_batches.find(item => item.batch_id === id)
    assert.equal(row.actor, 'admin')
    assert.equal(result.batch_id, id)
    assert.deepEqual({ actor: row.actor, ...row.receipt }, result)
  }
  client.evidence.import = { rows: preview.row_count, receipt, closed: closed.code, rejected: rejected.code }
}
