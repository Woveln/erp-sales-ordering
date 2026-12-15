import assert from 'node:assert/strict'
import { difference, normalize } from './normalize.mjs'

export const targets = ['reports-exports', 'policy-import', 'health-session', 'contract-write', 'bridge-retry-drop', 'legacy-db-migration']

export function verifyMutations(name, reference, candidate, client) {
  const results = []
  const change = (path, original, replacement, expected = original, changed = replacement) => {
    const copy = structuredClone(candidate)
    const parts = path.split('.')
    const key = parts.pop()
    const parent = parts.reduce((object, part) => object[part], copy)
    assert.equal(parent[key], original, path)
    assert.notEqual(original, replacement)
    if (replacement === undefined) delete parent[key]
    else parent[key] = replacement
    const raw = difference(candidate, copy)
    assert.equal(raw.path, path)
    const diff = difference(reference, normalize(copy, client))
    const wanted = replacement === undefined ? { path, missing: 'B' } : { path, left: expected, right: changed }
    assert.deepEqual(diff, wanted)
    results.push({ scenario: name, ...diff })
  }
  const { http, db, wire } = candidate
  const edit = (mutate, expected) => {
    const copy = structuredClone(candidate)
    mutate(copy)
    assert.equal(difference(candidate, copy).path, expected.path)
    const diff = difference(reference, normalize(copy, client))
    assert.deepEqual(diff, expected)
    results.push({ scenario: name, ...diff })
  }
  if (name === 'reports-exports') {
    change('http.admin-orders.body.0.order.customer_id', 2, 98765)
    change('http.admin-orders.body.0.order.total_cents', 196000, 196001)
    const events = db.final.order_events
    change('db.final.order_events.0.order_id', client.plan[0], events[1].order_id)
    const cells = http['export-orders'].body.sheets[0].cells
    const numbers = [...client.orders.values()].map(order => order.number)
    assert.deepEqual([cells.A4[1], cells.A5[1]], numbers.toReversed())
    const path = 'http.export-orders.body.sheets.0.cells.A4.1'
    for (const swap of [false, true]) {
      edit(copy => {
        const rows = copy.http['export-orders'].body.sheets[0].cells
        rows.A4[1] = numbers[0]
        if (swap) rows.A5[1] = numbers[1]
      }, { path, left: '<number:sale-1>', right: '<number:sale-0>' })
    }
    edit(copy => {
      const rows = copy.http['export-orders'].body.sheets[0].cells
      rows.Z4 = rows.G4
      delete rows.G4
    }, { path: 'http.export-orders.body.sheets.0.cells.G4', missing: 'B' })
    edit(copy => {
      const [first, second] = copy.db.final.order_events
      const id = first.order_id
      first.order_id = second.order_id
      second.order_id = id
    }, { path: 'db.final.order_events.0.order_id', left: client.plan[0], right: client.plan[1] })
    change('http.export-orders.body.sheets.0.cells.G4.1', '1960', '1960.01')
    change('http.export-orders.body.sheets.0.cells.G4.0', 'n', 's')
  }
  if (name === 'policy-import') {
    const batches = db.final.policy_import_batches
    const invalidDigest = (code, replacement) => {
      const position = batches.findIndex(row => row.receipt.code === code)
      assert.ok(position >= 0)
      const path = `db.final.policy_import_batches.${position}.request_digest`
      const copy = structuredClone(candidate)
      copy.db.final.policy_import_batches[position].request_digest = replacement
      const expected = batches[position].request_digest
      assert.deepEqual(difference(candidate, copy), { path, left: expected, right: replacement })
      assert.throws(() => normalize(copy, client), {
        code: 'ERR_ASSERTION', operator: 'strictEqual', actual: replacement, expected,
        message: new RegExp(`^\\.db\\.final\\.policy_import_batches\\.${position}\\.request_digest(?:\\n|$)`),
      })
      results.push({ scenario: name, path, code, left: expected, right: replacement })
    }
    const committed = batches.find(row => row.receipt.code === 'committed').request_digest
    invalidDigest('committed', '0'.repeat(64))
    invalidDigest('committed', committed.replace(/^./, initial => initial === 'f' ? 'e' : 'f'))
    invalidDigest('preview_stale', committed)
    invalidDigest('batch_closed', committed)
    change('http.confirm.body.batch_id', client.plan[0], 'wrong')
    change('http.replay.body.message', '导入已完成', undefined)
    change('http.import_account_mismatch/confirm.status', 409, 200)
    edit(copy => copy.db.closed.rule_audit.push(copy.db.closed.rule_audit[0]), { path: `db.closed.rule_audit.${db.closed.rule_audit.length}`, missing: 'A' })
    const layout = http.template.body.sheets[0].layout
    const index = layout.findIndex(item => item[0] === 'dataValidations')
    change(`http.template.body.sheets.0.layout.${index}.3.0.0`, 'dataValidation', undefined)
  }
  if (name === 'health-session') {
    change('http.session-staff-6.body.role', 'staff', 'admin')
    change('http.login-staff-5.status', 200, 401)
  }
  if (name === 'contract-write') {
    const index = wire.findIndex(event => event.path === '/v1/contracts/1/detail-fields')
    change(`wire.${index}.body.rows.0.fields.sysIcusIInheritIdIidI4023`, '顺丰速运', '')
    const ids = client.evidence.delivery.rows.map(row => `number:<detail:${client.plan[0]}/${row.key}>`)
    change(`wire.${index}.body.rows.0.row_id`, 1, 2, ids[0], ids[1])
    change(`wire.${index}.body.rows.1.business_type`, '赠送', '正常')
    edit(copy => copy.wire.push(copy.wire.find(event => event.body?.HTId)), { path: `wire.${wire.length}`, missing: 'A' })
    edit(copy => {
      const [patch] = copy.wire.splice(index, 1)
      copy.wire.splice(index - 1, 0, patch)
    }, { path: `wire.${index - 1}.layer`, left: 'mock', right: 'sales' })
  }
  if (name === 'bridge-retry-drop') {
    const index = wire.findIndex(event => event.disconnected)
    change(`wire.${index}.disconnected`, true, false)
    change('http.approve-read.status', 200, 404)
    edit(copy => delete copy.http['login-finance-0'], { path: 'http.login-finance-0', missing: 'B' })
    change('http.approve-read.body.order.zhibang_id', '1', '2', `string:<ord:${client.plan[0]}>`, `string:<ord:${client.plan[1]}>`)
  }
  if (name === 'legacy-db-migration') {
    const migrated = db.migrated
    change('db.migrated.orders.0.total_cents', 8638, 8639)
    change('db.migrated._sqlx_migrations.23.version', 24, 23)
    const index = migrated.schema.findIndex(row => row.name === 'accounts_customer_id')
    assert.ok(index >= 0)
    edit(copy => delete copy.db.migrated.schema[index], { path: `db.migrated.schema.${index}`, missing: 'B' })
    edit(copy => copy.db.migrated.orders.pop(), { path: 'db.migrated.orders.0', missing: 'B' })
    change('db.migrated.order_events.0.order_id', migrated.orders[0].id, 'unknown')
  }
  assert.ok(results.length || !targets.includes(name))
  return results
}
