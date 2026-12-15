// 双实例栈启动器：每侧独立 mock 智邦 + 独立 zhibang-bridge + 主/镜像两个开单实例。
// 环境契约（Go 候选二进制必须满足，见 README「Go 接入」）：
//   SALES_PORT / SALES_DB_PATH / SALES_WEB_DIST / SALES_CATALOG=zhibang / SALES_COOKIE_SECURE=0
//   SALES_ADMIN_PASSWORD_HASH / ZHIBANG_URL / ZHIBANG_BRIDGE_TOKEN
//   ZHIBANG_CATALOG_FIELDS / ZHIBANG_CONTRACT_LIST_FIELDS / ZHIBANG_CONTRACT_POLICY_FIELDS
//   ZHIBANG_CONTRACT_WRITE / ZHIBANG_SHIPMENT_FIELDS / ZHIBANG_SHIPMENT_SYNC_SECONDS
// 就绪判定只用 GET /api/health（候选端给任意已占用端口号即可，不解析启动日志）。
import { existsSync, mkdirSync, readFileSync, writeFileSync, readdirSync } from 'node:fs'
import { spawn, spawnSync } from 'node:child_process'
import { createServer } from 'node:net'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { DatabaseSync } from 'node:sqlite'
import { randomUUID, createHash } from 'node:crypto'
import { Normalizer } from './normalize.mjs'

export const root = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..')
const exe = process.platform === 'win32' ? '.exe' : ''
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

export function freePort() {
  return new Promise((res, rej) => {
    const s = createServer(); s.on('error', rej)
    s.listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => res(p)) })
  })
}
async function waitFor(label, probe, timeoutMs = 90000) {
  const deadline = Date.now() + timeoutMs; let last
  while (Date.now() < deadline) {
    try { const v = await probe(); if (v) return v } catch (e) { last = e }
    await new Promise(r => setTimeout(r, 200))
  }
  throw new Error(label + ' 未就绪：' + (last?.message ?? ''))
}
async function healthy(base, path) {
  const r = await fetch(base + path, { signal: AbortSignal.timeout(3000) })
  if (!r.ok) throw new Error(base + path + ' HTTP ' + r.status)
  return await r.json()
}
function hashWith(bin, password) {
  const r = spawnSync(bin, ['hash-admin-password'], { input: password + '\n', encoding: 'utf8' })
  if (r.status !== 0) throw new Error('hash-admin-password 失败（候选二进制须兼容该子命令或由 --ref-bin 提供）: ' + (r.stderr || r.stdout))
  return r.stdout.trim()
}
import { openSync } from 'node:fs'
function startProc(bin, args, env, dir, name) {
  const out = openSync(join(dir, name + '.log'), 'a'), err = openSync(join(dir, name + '-error.log'), 'a')
  const child = spawn(bin, args, { cwd: root, env, detached: true, stdio: ['ignore', out, err], windowsHide: true })
  child.unref()
  return child.pid
}
function kill(pid) {
  if (!pid) return
  try {
    if (process.platform === 'win32') spawnSync('taskkill', ['/pid', String(pid), '/t', '/f'])
    else process.kill(pid, 'SIGTERM')
  } catch { /* 已退出 */ }
}

// legacyUntil=N：先把主库建到第 N 个迁移并灌旧表行，服务启动时再跑完剩余迁移。
function makeLegacyDb(dbPath, until) {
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
      VALUES(1,1,'[{"buy_quantity":10,"gift_product_id":1,"gift_quantity":2,"label":"买 10 箱赠 2 箱","repeat":true,"max_uses":null}]','2026-01-01T00:00:00+08:00')`)
  } finally { db.close() }
}

function seed(dbPath, adminHash, customerHash) {
  const db = new DatabaseSync(dbPath)
  try {
    const ins = db.prepare('INSERT OR IGNORE INTO accounts(username,role,customer_id,customer_name,password_hash,created_at,created_by) VALUES(?,?,?,?,?,?,?)')
    const now = new Date().toISOString()
    ins.run('mock', 'admin', null, null, null, now, 'system')
    ins.run('customer', 'customer', 1, '禾川商贸（模拟）', customerHash, now, 'system')
    ins.run('othercustomer', 'customer', 2, '南浦食品（模拟）', customerHash, now, 'system')
    db.exec(readFileSync(join(root, 'demo/seed.sql'), 'utf8'))
  } finally { db.close() }
}

export async function startStack({ label, salesBin, refBin, bridgeBin, dir, legacyUntil = 0 }) {
  dir = dir ?? join(root, 'data', 'parity-' + label + '-' + randomUUID().slice(0, 8))
  mkdirSync(dir, { recursive: true })
  const adminHash = hashWith(refBin, ADMIN_PASSWORD)
  const customerHash = hashWith(refBin, CUSTOMER_PASSWORD)
  const mockPort = await freePort(), bridgePort = await freePort()
  const mockBase = 'http://127.0.0.1:' + mockPort, bridgeBase = 'http://127.0.0.1:' + bridgePort
  const pids = {}
  const baseEnv = { ...process.env }
  try {
    pids.mock = startProc(process.execPath, [join(root, 'mock/zhibang.mjs')], {
      ...baseEnv, MOCK_ZHIBANG_PORT: String(mockPort), MOCK_ZHIBANG_USER: MOCK_USER,
      MOCK_ZHIBANG_PASSWORD: MOCK_PASSWORD, MOCK_ZHIBANG_CONTRACT_JSON_TEXT: '1',
      MOCK_ZHIBANG_UPGRADE_DETAIL_SHAPE: '0', MOCK_ZHIBANG_DROP_ADD_RESPONSE_ONCE: '0',
    }, dir, 'mock')
    await waitFor('mock', async () => (await healthy(mockBase, '/health')).status === 'ok')
    const stateDir = join(dir, 'bridge-state'); mkdirSync(stateDir, { recursive: true })
    writeFileSync(join(stateDir, 'price-schemes.json'), JSON.stringify(PRICE_SCHEMES, null, 2))
    pids.bridge = startProc(bridgeBin, [], {
      ...baseEnv, ZB_BIND: '127.0.0.1:' + bridgePort, ZB_BASE_URL: mockBase, ZB_STATE_DIR: stateDir,
      ZB_WEB_USER: MOCK_USER, ZB_WEB_PASSWORD: MOCK_PASSWORD,
      ZB_API_USER: MOCK_USER, ZB_API_PASSWORD: MOCK_PASSWORD,
      ZB_SAVE_USER: MOCK_USER, ZB_SAVE_PASSWORD: MOCK_PASSWORD,
      ZB_ACCESS_TOKEN: BRIDGE_TOKEN, ZB_SCHEME_SYNC_SECONDS: '3600',
    }, dir, 'bridge')
    await waitFor('bridge', async () => await healthy(bridgeBase, '/healthz'))
    const startSales = async (name, db, catalogFields, contractWrite, extraEnv = {}) => {
      const port = await freePort()
      const env = {
        ...baseEnv, SALES_PORT: String(port), SALES_DB_PATH: db, SALES_WEB_DIST: join(root, 'web/dist'),
        SALES_CATALOG: 'zhibang', SALES_COOKIE_SECURE: '0', SALES_ADMIN_PASSWORD_HASH: adminHash,
        // E 组约定变量：显式指向与 Rust 默认一致的 web/private，避免 Go 侧默认路径漂移
        SALES_MANUAL_ROOT: join(root, 'web/private'),
        ZHIBANG_URL: bridgeBase, ZHIBANG_BRIDGE_TOKEN: BRIDGE_TOKEN,
        ZHIBANG_CATALOG_FIELDS: JSON.stringify(catalogFields),
        ZHIBANG_CONTRACT_LIST_FIELDS: JSON.stringify(CONTRACT_LIST_FIELDS),
        ZHIBANG_CONTRACT_POLICY_FIELDS: JSON.stringify(CONTRACT_POLICY_FIELDS),
        ZHIBANG_CONTRACT_WRITE: JSON.stringify(contractWrite),
        ZHIBANG_SHIPMENT_FIELDS: JSON.stringify(SHIPMENT_FIELDS),
        ZHIBANG_SHIPMENT_SYNC_SECONDS: '3600', ...extraEnv,
      }
      pids[name] = startProc(salesBin, [], env, dir, name)
      const url = 'http://127.0.0.1:' + port
      await waitFor(name, async () => await healthy(url, '/api/health'))
      return url
    }
    const mainDb = join(dir, 'sales.sqlite'), mirrorDb = join(dir, 'mirror.sqlite')
    if (legacyUntil > 0) makeLegacyDb(mainDb, legacyUntil)
    const sales = await startSales('sales', mainDb, CATALOG_FIELDS, CONTRACT_WRITE)
    seed(mainDb, adminHash, customerHash)
    const mirrorWrite = { ...CONTRACT_WRITE, detail_fields: { ...CONTRACT_WRITE.detail_fields, base_quantity: 'sysIcusIInheritIdIidI4637' } }
    const mirror = await startSales('mirror', mirrorDb, MIRROR_CATALOG_FIELDS, mirrorWrite, { SALES_ORDER_NUMBER_PREFIX: 'MIRROR-' })
    seed(mirrorDb, adminHash, customerHash)
    const mockGet = async p => (await (await fetch(mockBase + p)).json())
    return {
      label, sales, mirror, mock: mockBase, bridge: bridgeBase, dir, mainDb, mirrorDb, pids,
      mockState: {
        counters: () => mockGet('/__test/counters'),
        lastContractAdd: () => mockGet('/__test/last-contract-add'),
        lastDetailSave: () => mockGet('/__test/last-detail-save'),
        setDropNextAdd: on => mockGet('/__test/drop-next-add?on=' + (on ? '1' : '0')),
        setAddPageBroken: on => mockGet('/__test/add-page-broken?on=' + (on ? '1' : '0')),
        setUpgradeDetailShape: on => mockGet('/__test/upgrade-detail-shape?on=' + (on ? '1' : '0')),
      },
      stop() { for (const pid of Object.values(pids)) kill(pid) },
    }
  } catch (e) {
    for (const pid of Object.values(pids)) kill(pid)
    throw e
  }
}

// SQLite 副作用快照：全部用户表（含 _sqlx_migrations），行按归一化 JSON 排序。
export function dumpDb(normalizer, dbPath) {
  const db = new DatabaseSync(dbPath, { readOnly: true })
  try {
    const tables = db.prepare("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name").all().map(r => r.name)
    const out = {}
    for (const t of tables) {
      let rows
      try { rows = db.prepare(`SELECT * FROM "${t}"`).all() } catch { rows = [{ '<unreadable>': t }] }
      // 先按预归一排序键排序再归一：保证 <DYN:n> 映射顺序跨侧确定
      // （排序键须抹掉随机盐哈希/时间戳等每侧不同的原值，否则行序与编号漂移）
      const sortKey = row => JSON.stringify(row, (k, v) => {
        if (/(password|hash|token|secret)/i.test(k)) return '<X>'
        if (typeof v === 'string' && /^\d{4}-\d{2}-\d{2}/.test(v) && /(at$|time|_on$)/i.test(k)) return '<T>'
        if (typeof v === 'string') return v
          .replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi, '<U>')
          .replace(/\b(?:SO|MIRROR|HEAD)(?:-[A-Z]+)?-\d{6,}-\d{3,}\b/g, '<N>')
        return v
      })
      rows.sort((a, b) => sortKey(a) < sortKey(b) ? -1 : 1)
      const norm = rows.map(row => {
        const o = {}
        for (const k of Object.keys(row).sort()) {
          let v = row[k]
          if (typeof v === 'bigint') v = Number(v)
          if (k === 'execution_time') v = '<DUR>' // _sqlx_migrations 迁移耗时非业务值
          if (Buffer.isBuffer(v)) v = '<BLOB:' + v.length + '>'
          o[k] = normalizer.value(v, k)
          if (typeof o[k] === 'string') o[k] = normalizer.text(o[k])
        }
        return o
      })
      norm.sort((a, b) => JSON.stringify(a) < JSON.stringify(b) ? -1 : 1)
      out[t] = norm
    }
    return out
  } finally { db.close() }
}

export function preflight({ salesBin, refBin, bridgeBin }) {
  const missing = []
  if (!existsSync(salesBin)) missing.push(`开单二进制不存在：${salesBin}（先在仓库根目录 cargo build，或用 --sales-bin/--candidate-bin 指定）`)
  if (!existsSync(refBin)) missing.push(`参照二进制不存在：${refBin}（先 cargo build，或用 --ref-bin 指定）`)
  if (!existsSync(bridgeBin)) missing.push(`Bridge 不存在：${bridgeBin}（先在 ../zhibang-bridge cargo build，或用 MOCK_TEST_BRIDGE_BIN 指定）`)
  if (!existsSync(join(root, 'web/dist/index.html'))) missing.push('缺少 web/dist/index.html（先 cd web && npm ci && node build.mjs）')
  if (missing.length) throw new Error('parity 前置检查失败：\n' + missing.map(m => ' - ' + m).join('\n'))
}
