import { mkdirSync, readFileSync, writeFileSync, readdirSync, copyFileSync, realpathSync } from 'node:fs'
import { spawn, execFileSync } from 'node:child_process'
import { createServer } from 'node:net'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { DatabaseSync } from 'node:sqlite'
import { createHash } from 'node:crypto'
import { setTimeout as delay } from 'node:timers/promises'
import assert from 'node:assert/strict'
import { recorder } from './wire.mjs'

export const root = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..')
export const MOCK_USER = 'mock', MOCK_PASSWORD = 'mock-password'
export const ADMIN_PASSWORD = 'mock-sales-admin', CUSTOMER_PASSWORD = 'mock-sales-customer'
const BRIDGE_TOKEN = 'mock-bridge-token'

// 与 mock/e2e-stack.mjs 相同的合成夹具（镜像方案/字段映射），改那边需同步这里。
const PRICE_SCHEMES = {
  refreshed_at: '2026-12-03T22:00:00Z',
  schemes: [{
    id: 9001, title: '模拟方案', is_tax: false, customer_dimension: 1, ladder_price: false,
    effect_time: '', effect_from: null, effect_to: null, order_index: 1,
    creator: 'mock', created_at: '2026-12-01', remark: '',
    customers: [{ customer_id: 1, customer_name: '禾川商贸（模拟）', customer_code: 'C001', contact: '张三' }],
    items: [{
      product_id: 1, product_name: '模拟商品1', product_code: 'P001', product_model: 'M1',
      unit_id: 7, unit_name: '盒', units: [{ unit_id: 7, unit_name: '盒' }, { unit_id: 6, unit_name: '件' }],
      purchase_price: null, suggested_price: null, sale_price: null, price: '12345.67', remark: '',
    }, {
      product_id: 1, product_name: '模拟商品1', product_code: 'P001', product_model: 'M1',
      unit_id: 6, unit_name: '件', units: [{ unit_id: 7, unit_name: '盒' }, { unit_id: 6, unit_name: '件' }],
      purchase_price: null, suggested_price: null, sale_price: null, price: '150', remark: '',
    }],
    fetched_at: '2026-12-03T22:00:00Z',
  }],
}
const CATALOG_FIELDS = {
  customer_id: 'customer_id', customer_name: 'customer_name', customer_code: 'customer_code',
  address: 'address', customer_category: 'customer_category',
  product_id: 'product_id', product_code: 'product_code', product_name: 'product_name',
  product_model: 'product_model', product_stock: 'stock',
  product_auxiliary_unit: 'auxiliary_unit', unit: 'unit', price: 'price',
  minimum_quantity: 'minimum_quantity', quantity_multiple: 'quantity_multiple',
}
const MIRROR_CATALOG_FIELDS = { ...CATALOG_FIELDS, product_id: 'ord', unit_id: 'unitjb', unit_names: 'units', unit_prices: 'unitPrices' }
const CONTRACT_LIST_FIELDS = { number: 'htbh', customer: 'CompanyName', id: 'ord' }
const CONTRACT_POLICY_FIELDS = {
  rebate_amount: '!B__SysCusmf_0_11001_9001_0', gift_summary: '!B__SysCusmf_0_11001_9002_0',
  freight_amount: '!B__SysCusmf_0_11001_9003_0', freight_mode: '!B__SysCusmf_0_11001_9004_0',
}
const CONTRACT_WRITE = {
  sort_name: '产品销售', status_name: '生效执行中', currency: '人民币',
  payment_status: 0, payback_mode: 1, invoice_status: 3, invoice_mode: 0,
  deferred_invoice_mode: 1, detail_total: 'Money1', detail_price: 'priceAfterTax',
  invoice_options: ['模拟票据', '模拟业务票据', '单据专用票据'].map(name => ({ name, label: name + ' 13.00%', api_name: name, rate: 13 })),
  detail_unit: 'UnitName', detail_discount: 'Concessions',
  header_fields: {
    department: 'DepartmentName', salesperson: 'SalesPersonName',
    recipient: 'DeliveryRecipient', recipient_phone: 'DeliveryPhone',
  },
  detail_fields: {
    auxiliary_unit: 'AssistUnitName', auxiliary_quantity: 'AssistNum',
    warehouse: 'WarehouseName', storage_location: 'LocationName',
    outbound_method: 'DeliveryMethod', points: 'Points',
    business_type: 'sysIcusIInheritIdIidI4102',
    freight_unit: 'sysIcusIInheritIdIidI4090', freight_total: 'sysIcusIInheritIdIidI4091',
    rebate_unit: 'sysIcusIInheritIdIidI4092', rebate_total: 'sysIcusIInheritIdIidI4093',
    discount_policy: 'sysIcusIInheritIdIidI4089',
    freight_pay_mode: 'sysIcusIInheritIdIidI4088',
    logistics_company: 'sysIcusIInheritIdIidI4023',
  },
  contract_list_json_text: true,
}
const SHIPMENT_FIELDS = {
  id: 'shipment_id', number: 'shipment_number', actual_date: 'actual_date',
  line_id: 'line_id', line_contract_id: 'contract_id', product_code: 'product_code',
  product_name: 'product_name', unit: 'unit', quantity: 'quantity',
}

export function makeLegacyDb(dbPath, customerHash, until = 17) {
  const files = readdirSync(join(root, 'migrations')).filter(f => f.endsWith('.sql')).sort()
  const db = new DatabaseSync(dbPath)
  try {
    db.exec('PRAGMA foreign_keys=ON')
    db.exec(`CREATE TABLE IF NOT EXISTS _sqlx_migrations (
      version BIGINT PRIMARY KEY, description TEXT NOT NULL, installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
      success BOOLEAN NOT NULL, checksum BLOB NOT NULL, execution_time BIGINT NOT NULL)`)
    for (const f of files.slice(0, until)) db.exec(readFileSync(join(root, 'migrations', f), 'utf8'))
    const ins = db.prepare('INSERT INTO _sqlx_migrations(version,description,success,checksum,execution_time) VALUES(?,?,?,?,?)')
    for (const f of files.slice(0, until)) {
      const m = /^(\d+)_(.+)\.sql$/.exec(f)
      const bytes = readFileSync(join(root, 'migrations', f))
      ins.run(BigInt(m[1]), m[2].replaceAll('_', ' '), 1, createHash('sha384').update(bytes).digest(), 0)
    }
    db.exec(`INSERT INTO customer_product_rules(customer_id,product_id,rebate_bps,gift_product_id,buy_quantity,gift_quantity,label,updated_at,enabled,repeat_gift)
      VALUES(1,1,300,2,5,1,'旧规则买5赠1','2026-01-01T00:00:00+08:00',1,1)`)
    db.exec(`INSERT INTO customer_category_rebates(category,rate_bps,enabled,updated_at) VALUES('经销商',250,1,'2026-01-01T00:00:00+08:00')`)
    db.exec(`INSERT INTO product_gift_defaults(product_id,enabled,tiers_json,updated_at)
      VALUES(1,1,'[{"buy_quantity":7,"gift_product_id":1,"gift_quantity":3,"label":"旧七赠三","repeat":true,"max_uses":null}]','2026-01-01T00:00:00+08:00')`)
    historicalOrder(db, customerHash)
  } finally { db.close() }
}

function seed(dbPath, role, customerHash) {
  const db = new DatabaseSync(dbPath)
  try {
    const ins = db.prepare('INSERT OR IGNORE INTO accounts(username,role,customer_id,customer_name,password_hash,created_at,created_by) VALUES(?,?,?,?,?,?,?)')
    const now = '2026-01-01T01:01:01+08:00'
    if (role !== 'staff') ins.run('mock', role, null, null, null, now, 'system')
    ins.run('customer', 'customer', 1, '禾川商贸（模拟）', customerHash, now, 'system')
    ins.run('othercustomer', 'customer', 2, '南浦食品（模拟）', customerHash, now, 'system')
    db.exec(readFileSync(join(root, 'demo/seed.sql'), 'utf8'))
  } finally { db.close() }
}

export const historyId = 'e84290bf-6514-4898-b4f0-475488a3aa00'
function historicalOrder(db, hash) {
  const date = '2025-04-07T12:00:00+08:00'
  const number = 'OLD-20250407-0031'
  const manual_terms = { reason: '历史手工赠送', prices: [], gifts: [{ product_id: 1, quantity: 2, source_product_id: 1 }] }
  const items = [{ product_id: 1, quantity: 3 }, { product_id: 1, quantity: 4 }]
  const request = { request_id: historyId, customer_id: 1, manual_terms, items }
  const lines = [...items, ...manual_terms.gifts].map((item, index) => ({
    ...item, code: 'DEMO-001', name: '历史商品', unit: '箱', price_cents: index === 2 ? 0 : 1234,
    gift: index === 2, ...(index === 2 ? { rule_source: 'manual' } : {}),
  }))
  const snapshot = { customer_name: '历史客户', zhibang_name: '历史客户', address: '旧址', rebate_bps: 0, total_cents: 8638, manual_terms, lines }
  db.prepare(`INSERT INTO orders(id,number,customer_id,state,created_at,approved_at,snapshot,total_cents,request_body,created_by)
    VALUES(?,?,1,'approved',?,?,?,8638,?,'mock')`).run(historyId, number, date, date, JSON.stringify(snapshot), JSON.stringify(request))
  db.prepare(`INSERT INTO contract_exports(order_id,external_number,zhibang_number,zhibang_id,linked_at) VALUES(?,?,?,'198',?)`).run(historyId, number, number, date)
  db.prepare(`INSERT INTO accounts VALUES('customer','customer',1,'历史客户',?,?,'historical')`).run(hash, date)
  db.prepare(`INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,'mock','approved',?)`).run(historyId, date)
}

const host = '127.0.0.1'
const local = port => `http://${host}:${port}`
const environment = dir => ({ PATH: '/usr/bin:/bin:/usr/sbin:/sbin', HOME: dir, TMPDIR: dir, TZ: 'Asia/Shanghai', LANG: 'en_US.UTF-8' })

export function hashes(bin, dir) {
  const hash = password => execFileSync(bin, ['hash-admin-password'], {
    input: password + '\n', encoding: 'utf8', env: environment(dir), cwd: dir, timeout: 15000,
  }).trim()
  return { admin: hash(ADMIN_PASSWORD), customer: hash(CUSTOMER_PASSWORD) }
}

async function bind(port = 0) {
  const server = createServer()
  await new Promise((accept, reject) => server.once('error', reject).listen(port, host, accept))
  const result = server.address().port
  await new Promise(accept => server.close(accept))
  return result
}

function verifyProcess(pid, port, bin) {
  const info = (...args) => execFileSync('lsof', ['-nP', '-a', '-p', String(pid), ...args], { encoding: 'utf8', timeout: 5000 })
  assert.match(info(`-iTCP:${port}`, '-sTCP:LISTEN', '-Fn'), new RegExp(`\nn127\\.0\\.0\\.1:${port}\\s*$`))
  assert.ok(info('-d', 'txt', '-Fn').split('\n').includes('n' + realpathSync(bin)), `进程与产物不符 ${pid}`)
}

function terminate(pid, signal) {
  try { process.kill(-pid, signal) } catch (error) { if (error.code !== 'ESRCH') throw error }
}

export class Stack {
  resources = []
  events = []
  processes = []
  constructor(options) {
    Object.assign(this, options)
    mkdirSync(this.dir)
    this.db = join(this.dir, 'sales.sqlite')
  }

  async start(name, bin, args, vars, health) {
    const dir = join(this.dir, name + '-' + this.processes.length)
    mkdirSync(dir)
    const port = await bind()
    this.signal.throwIfAborted()
    const child = spawn(bin, args, { cwd: dir, env: { ...environment(dir), ...vars(port) }, stdio: 'ignore', detached: true })
    let exited = false, failure
    const closed = new Promise(accept => {
      child.once('error', error => { failure = error })
      child.once('close', () => { exited = true; accept() })
    })
    const stop = async () => {
      if (!child.pid) return
      terminate(child.pid, 'SIGTERM')
      const timer = setTimeout(() => terminate(child.pid, 'SIGKILL'), 2500)
      try { await closed } finally { clearTimeout(timer) }
      terminate(child.pid, 'SIGKILL')
      await bind(port)
    }
    this.resources.push(stop)
    const url = local(port)
    for (let attempt = 0; attempt < 200; attempt++) {
      this.signal.throwIfAborted()
      if (failure || exited) throw failure ?? new Error(`${name} 提前退出 ${child.exitCode}`)
      const response = await fetch(url + health, { redirect: 'error', signal: AbortSignal.any([this.signal, AbortSignal.timeout(1500)]) }).catch(() => null)
      if (response?.ok && await response.json()) {
        verifyProcess(child.pid, port, bin)
        this.processes.push({ name, pid: child.pid, port, bin })
        return url
      }
      await delay(50, null, { signal: this.signal })
    }
    throw new Error(`${name} 启动超时`)
  }

  async bridgeServer(name, cold) {
    const state = join(this.dir, name + '-state')
    mkdirSync(state)
    if (!cold) writeFileSync(join(state, 'price-schemes.json'), JSON.stringify(PRICE_SCHEMES))
    else assert.deepEqual(readdirSync(state), [])
    return this.start(name, this.bridgeBin, [], port => ({
      ZB_BIND: `${host}:${port}`, ZB_BASE_URL: this.upstream, ZB_STATE_DIR: state,
      ZB_WEB_USER: MOCK_USER, ZB_WEB_PASSWORD: MOCK_PASSWORD, ZB_API_USER: MOCK_USER, ZB_API_PASSWORD: MOCK_PASSWORD,
      ZB_SAVE_USER: MOCK_USER, ZB_SAVE_PASSWORD: MOCK_PASSWORD, ZB_ACCESS_TOKEN: BRIDGE_TOKEN, ZB_SCHEME_SYNC_SECONDS: '3600',
    }), '/healthz')
  }

  async boot() {
    this.mock = await this.start('mock', process.execPath, [join(root, 'mock/zhibang.mjs')], port => ({
      MOCK_ZHIBANG_PORT: String(port), MOCK_ZHIBANG_USER: MOCK_USER, MOCK_ZHIBANG_PASSWORD: MOCK_PASSWORD, MOCK_ZHIBANG_CONTRACT_JSON_TEXT: '1',
    }), '/health')
    this.upstream = await recorder(this, 'mock', this.mock)
    this.bridge = await this.bridgeServer('bridge', false)
    const endpoint = this.coldSales ? await this.bridgeServer('cold-sales', true) : this.bridge
    this.gateway = await recorder(this, 'sales', endpoint)
    if (this.legacy) copyFileSync(this.legacy, this.db)
    await this.salesServer()
    if (!this.legacy) seed(this.db, this.role, this.hash.customer)
  }

  async salesServer(mapped = this.mirror, bin = this.bin, db = this.db) {
    this.mapping = structuredClone(CONTRACT_WRITE)
    if (mapped) this.mapping.detail_fields.base_quantity = 'sysIcusIInheritIdIidI4637'
    if (this.header) this.mapping.header_fields.business_type = '!B__SysCusmf_0_11001_506_0'
    this.sales = await this.start('sales', bin, [], port => ({
      SALES_BIND: host, SALES_PORT: String(port), SALES_DB_PATH: db, SALES_WEB_DIST: join(root, 'web/dist'),
      SALES_CATALOG: 'zhibang', SALES_COOKIE_SECURE: '0', SALES_ADMIN_PASSWORD_HASH: this.hash.admin,
      SALES_MANUAL_ROOT: join(root, 'web/private'), ZHIBANG_URL: this.gateway, ZHIBANG_BRIDGE_TOKEN: BRIDGE_TOKEN,
      ZHIBANG_CATALOG_FIELDS: JSON.stringify(this.mirror ? MIRROR_CATALOG_FIELDS : CATALOG_FIELDS),
      ZHIBANG_CONTRACT_LIST_FIELDS: JSON.stringify(CONTRACT_LIST_FIELDS), ZHIBANG_CONTRACT_POLICY_FIELDS: JSON.stringify(CONTRACT_POLICY_FIELDS),
      ZHIBANG_CONTRACT_WRITE: JSON.stringify(this.mapping),
      ...(!this.legacy && { ZHIBANG_SHIPMENT_FIELDS: JSON.stringify(SHIPMENT_FIELDS), ZHIBANG_SHIPMENT_SYNC_SECONDS: '3600' }),
    }), '/api/health')
    this.db = db
  }

  async restart(mapped, bin, rollback = false) {
    await this.resources.pop()()
    let db = this.db
    if (rollback) {
      db = join(this.dir, 'rollback.sqlite')
      copyFileSync(this.db, db)
    }
    await this.salesServer(mapped, bin, db)
  }

  async hook(path, enabled) {
    const response = await fetch(`${this.mock}/__test/${path}` + (enabled === undefined ? '' : `?on=${Number(enabled)}`), { signal: this.signal, redirect: 'error' })
    assert.equal(response.status, 200)
    return response.json()
  }

  async stop() {
    const errors = []
    while (this.resources.length) await this.resources.pop()().catch(error => errors.push(error))
    if (errors.length) throw new AggregateError(errors, errors.map(error => error.message).join(', '))
  }
}
