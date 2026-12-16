import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readdirSync, readFileSync } from 'node:fs'
import { DatabaseSync } from 'node:sqlite'

const [, , mode, path, migrationsDir = 'migrations'] = process.argv
const migrationFiles = readdirSync(migrationsDir).filter(name => name.endsWith('.sql')).sort()

function migrationDigest(file) {
  return createHash('sha384').update(readFileSync(migrationsDir + '/' + file)).digest()
}

function verifyMigrations(db, expectedMax) {
  const rows = db.prepare('SELECT version, description, success, checksum FROM _sqlx_migrations ORDER BY version').all()
  assert.equal(rows.length, expectedMax, '_sqlx_migrations 条数')
  for (let version = 1; version <= expectedMax; version++) {
    const row = rows[version - 1]
    const file = migrationFiles.find(name => Number(name.slice(0, 4)) === version)
    assert.ok(file, `缺少迁移文件 ${version}`)
    assert.equal(row.version, version, `迁移版本 ${version}`)
    assert.equal(row.success, 1, `迁移 ${version} 未成功`)
    assert.deepEqual(Buffer.from(row.checksum), migrationDigest(file), `迁移 ${version} SHA-384`)
    assert.equal(row.description, file.slice(5, -4).replaceAll('_', ' '), `迁移 ${version} 描述`)
  }
}

function verifyIntegrity(db) {
  assert.equal(db.prepare('PRAGMA integrity_check').get().integrity_check, 'ok')
  assert.deepEqual(db.prepare('PRAGMA foreign_key_check').all(), [])
}

function verifyHistorical(db) {
  assert.equal(db.prepare("SELECT last_seq FROM order_number_counters WHERE day='20260101'").get().last_seq, 17)
  const order = db.prepare("SELECT * FROM orders WHERE number='SO-20260101-0017'").get()
  assert.equal(order.total_cents, 2000)
  assert.equal(JSON.parse(order.snapshot).freight_cents, 125)
  assert.equal(db.prepare('SELECT unit_cents FROM legacy_customer_product_freight WHERE customer_id=1 AND product_id=3').get().unit_cents, 125)
}

if (mode === 'seed') {
  const db = new DatabaseSync(path)
  db.exec(`CREATE TABLE _sqlx_migrations (version BIGINT PRIMARY KEY, description TEXT NOT NULL,
    installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, success BOOLEAN NOT NULL,
    checksum BLOB NOT NULL, execution_time BIGINT NOT NULL)`)
  const record = db.prepare('INSERT INTO _sqlx_migrations(version,description,success,checksum,execution_time) VALUES(?,?,1,?,0)')
  for (const file of migrationFiles.filter(name => Number(name.slice(0, 4)) <= 24)) {
    const sql = readFileSync(migrationsDir + '/' + file)
    db.exec(sql.toString())
    record.run(Number(file.slice(0, 4)), file.slice(5, -4).replaceAll('_', ' '), migrationDigest(file))
  }
  db.exec(`INSERT INTO customer_product_freight VALUES(1,3,125);
    INSERT INTO accounts(username,role,created_at,created_by) VALUES('mock','admin','2026-01-01','admin');
    INSERT INTO order_number_counters VALUES('20260101',17);
    INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body)
      VALUES('historical','SO-20260101-0017',1,'pending','2026-01-01T00:00:00+08:00','{"freight_cents":125}',2000,'{}');
    INSERT INTO freight_manual_entries(order_id,order_number,customer_id,product_id,unit_cents,quantity,created_at,created_by)
      VALUES('historical','SO-20260101-0017',1,3,125,2,'2026-01-01T00:00:00+08:00','sales');`)
  verifyMigrations(db, 24)
  db.close()
} else if (mode === 'pre') {
  const db = new DatabaseSync(path, { readOnly: true })
  verifyMigrations(db, 27)
  verifyIntegrity(db)
  verifyHistorical(db)
  assert.equal(db.prepare('SELECT count(*) AS count FROM customer_product_freight').get().count, 0, '新运费表升级后应初空')
  assert.equal(db.prepare('SELECT count(*) AS count FROM customer_product_freight_audit WHERE unit_id IS NULL').get().count, 1)
  assert.equal(db.prepare('SELECT count(*) AS count FROM freight_manual_entries WHERE unit_id IS NULL').get().count, 1)
  assert.equal(db.prepare('SELECT count(*) AS count FROM contract_shipping_progress').get().count, 0, '0026 收货地址进度表不应回填历史订单')
  for (const table of ['contract_claims', 'contract_claim_history', 'contract_detail_progress', 'contract_shipping_attempts']) {
    assert.equal(db.prepare('SELECT count(*) AS count FROM ' + table).get().count, 0, '0027 恢复凭证表不应回填历史订单：' + table)
  }
  db.close()
  console.log('升级后初始状态：1–27 校验和一致，旧价 125 归档，新表空，0026 进度表与 0027 恢复凭证未回填，旧审计与手填单位均为 NULL')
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
  console.log('3082 健康，默认映射识别件/包，设件 180、包 11 后单独删除包价，仅保留件价 180')
} else if (mode === 'after-restart') {
  let cookie = ''
  async function call(method, route, body) {
    const response = await fetch('http://127.0.0.1:3082/api/' + route, {
      method, headers: { 'Content-Type': 'application/json', Cookie: cookie }, body: JSON.stringify(body),
    })
    if (response.headers.has('set-cookie')) cookie = response.headers.get('set-cookie').split(';')[0]
    assert.equal(response.status, 200, route + ' HTTP ' + response.status)
    return response.json()
  }
  await call('POST', 'auth/login', { username: 'mock', password: 'mock-password' })
  const { rates } = await call('GET', 'admin/freight?customer_id=1&product_id=3')
  assert.deepEqual(rates.map(row => [row.unit_id, row.unit_cents]), [[368, 180]])
  console.log('升级库重启后件价 180 保留，已删除的包价未复活')
} else if (mode === 'verify') {
  const db = new DatabaseSync(path, { readOnly: true })
  verifyMigrations(db, 27)
  verifyIntegrity(db)
  verifyHistorical(db)
  assert.deepEqual(
    db.prepare('SELECT unit_id,unit_cents FROM customer_product_freight ORDER BY unit_id').all()
      .map(row => [row.unit_id, row.unit_cents]),
    [[368, 180]])
  assert.equal(db.prepare('SELECT count(*) AS count FROM customer_product_freight_audit WHERE unit_id IS NULL').get().count, 1)
  assert.equal(db.prepare('SELECT count(*) AS count FROM customer_product_freight_audit WHERE unit_id=368 AND new_unit_cents=180').get().count, 1)
  assert.equal(db.prepare('SELECT count(*) AS count FROM customer_product_freight_audit WHERE unit_id=369').get().count, 2)
  assert.equal(db.prepare('SELECT count(*) AS count FROM freight_manual_entries WHERE unit_id IS NULL').get().count, 1)
  assert.equal(db.prepare('SELECT count(*) AS count FROM contract_shipping_progress').get().count, 0, '升级库重启后不应自动初始化收货地址进度')
  assert.equal(db.prepare('SELECT count(*) AS count FROM contract_claims').get().count, 0, '升级库重启后不应自动补写合同归属凭证')
  db.close()
  console.log('/data/data/sales.sqlite 24 → 27 并重启：迁移校验和、完整性、外键、历史单、序号、旧运费和审计全部通过')
} else if (mode === 'empty') {
  const db = new DatabaseSync(path, { readOnly: true })
  verifyMigrations(db, 27)
  verifyIntegrity(db)
  assert.equal(db.prepare('SELECT count(*) AS count FROM _sqlx_migrations WHERE version=26 AND success=1').get().count, 1)
  assert.equal(db.prepare('SELECT count(*) AS count FROM _sqlx_migrations WHERE version=27 AND success=1').get().count, 1)
  assert.equal(db.prepare('SELECT count(*) AS count FROM contract_shipping_progress').get().count, 0)
  assert.equal(db.prepare('SELECT count(*) AS count FROM contract_claims').get().count, 0)
  db.close()
  console.log('空库首次启动并重启：0001–0027 全部成功、校验和及完整性通过')
} else {
  throw new Error('未知验证阶段：' + mode)
}
