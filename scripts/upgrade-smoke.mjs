import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readdirSync, readFileSync } from 'node:fs'
import { DatabaseSync } from 'node:sqlite'

const [, , mode, path] = process.argv
if (mode === 'seed') {
  const db = new DatabaseSync(path)
  db.exec(`CREATE TABLE _sqlx_migrations (version BIGINT PRIMARY KEY, description TEXT NOT NULL,
    installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, success BOOLEAN NOT NULL,
    checksum BLOB NOT NULL, execution_time BIGINT NOT NULL)`)
  const record = db.prepare('INSERT INTO _sqlx_migrations(version,description,success,checksum,execution_time) VALUES(?,?,1,?,0)')
  for (const file of readdirSync('migrations').filter(name => name.endsWith('.sql')).sort().slice(0, 24)) {
    const sql = readFileSync('migrations/' + file)
    db.exec(sql.toString())
    record.run(Number(file.slice(0, 4)), file.slice(5, -4).replaceAll('_', ' '), createHash('sha384').update(sql).digest())
  }
  db.exec(`INSERT INTO customer_product_freight VALUES(1,3,125);
    INSERT INTO accounts(username,role,created_at,created_by) VALUES('mock','admin','2026-01-01','admin');
    INSERT INTO order_number_counters VALUES('20260101',17);
    INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body)
      VALUES('historical','SO-20260101-0017',1,'pending','2026-01-01','{"freight_cents":125}',2000,'{}')`)
  assert.equal(db.prepare('SELECT max(version) AS version FROM _sqlx_migrations').get().version, 24)
  db.close()
} else if (mode === 'check') {
  let cookie = ''
  async function call(method, route, body) {
    const response = await fetch('http://127.0.0.1:3082/api/' + route, {
      method, headers: { 'Content-Type': 'application/json', Cookie: cookie }, body: JSON.stringify(body),
    })
    if (response.headers.has('set-cookie')) cookie = response.headers.get('set-cookie').split(';')[0]
    assert.equal(response.status, method === 'DELETE' ? 204 : 200, route + ' HTTP ' + response.status)
    if (method !== 'DELETE') return response.json()
  }
  assert.deepEqual(await call('GET', 'health'), { status: 'ok' })
  await call('POST', 'auth/login', { username: 'mock', password: 'mock-password' })
  const units = await call('GET', 'products/units?product_id=3')
  assert.equal(units.default_unit_id, 369)
  assert.deepEqual(units.units.map(row => [row.unit_id, row.name]), [[368, '件'], [369, '包']])
  const base = 'admin/freight/1/3/'
  await call('PUT', base + '368', { unit_cents: 180, expected_revision: null })
  const pack = await call('PUT', base + '369', { unit_cents: 11, expected_revision: null })
  await call('DELETE', base + '369?expected_revision=' + pack.revision)
  const { rates } = await call('GET', 'admin/freight?customer_id=1&product_id=3')
  assert.deepEqual(rates.map(row => [row.unit_id, row.unit_cents]), [[368, 180]])
  console.log('3082 健康，默认映射识别件/包，单独删除包价保留件价')
} else if (mode === 'verify') {
  const db = new DatabaseSync(path, { readOnly: true })
  assert.equal(db.prepare('SELECT count(*) AS count FROM _sqlx_migrations WHERE success=1').get().count, 25)
  assert.equal(db.prepare('SELECT last_seq FROM order_number_counters').get().last_seq, 17)
  assert.equal(db.prepare('SELECT unit_cents FROM legacy_customer_product_freight').get().unit_cents, 125)
  assert.equal(db.prepare('SELECT unit_cents FROM freight_rates WHERE unit_id=368').get().unit_cents, 180)
  const order = db.prepare("SELECT * FROM orders WHERE number='SO-20260101-0017'").get()
  assert.equal(order.total_cents, 2000)
  assert.equal(JSON.parse(order.snapshot).freight_cents, 125)
  assert.equal(db.prepare('PRAGMA integrity_check').get().integrity_check, 'ok')
  db.close()
  console.log('/data/data/sales.sqlite 24 → 25，历史单、序号、旧运费、完整性通过，未创建 /data/sales.sqlite')
} else throw new Error('未知验证阶段')
