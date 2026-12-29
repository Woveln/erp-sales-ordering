// 三层本地联调栈：开单服务 → zhibang-bridge → mock/zhibang.mjs。
//
// 用法：
//   node mock/e2e-stack.mjs start [--data-dir DIR] [--mock-port N] [--bridge-port N]
//                                 [--target-dir DIR] [--sales-bin PATH] [--bridge-bin PATH]
//                                 [--drop-first-contract-response]
//   node mock/e2e-stack.mjs stop <data-dir>
//
// start 拉起四个进程（mock、临时 bridge、开单服务主实例、映射整数单位键的取价镜像实例）后
// 打印一行 JSON 并退出，子进程留在后台运行；stop 依据 manifest.json 结束它们。
// bridge 二进制默认按同级仓库约定取 ../zhibang-bridge/target/debug/zhibang-bridge，
// 可用 MOCK_TEST_BRIDGE_BIN 覆盖；找不到时直接报错退出（不允许静默跳过）。
import { spawn, spawnSync } from 'node:child_process'
import { closeSync, existsSync, mkdirSync, openSync, readFileSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:net'
import { dirname, isAbsolute, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { DatabaseSync } from 'node:sqlite'
import { randomUUID } from 'node:crypto'
import { mockContractFields } from './zhibang.mjs'

const mockFile = fileURLToPath(import.meta.url)
const root = resolve(dirname(mockFile), '..')
const exe = process.platform === 'win32' ? '.exe' : ''
const MOCK_USER = 'mock'
const MOCK_PASSWORD = 'mock-password'
const ADMIN_PASSWORD = 'mock-sales-admin'
const CUSTOMER_PASSWORD = 'mock-sales-customer'
const BRIDGE_TOKEN = 'mock-bridge-token'

// 预置的取价镜像：客户 1 / 商品 1 / 单位 7 = 12345.67 元。来源与字段见任务书，
// bridge 启动后从磁盘载入；刷新失败时保留该镜像（bridge 只在成功时替换）。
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
      // 单位 6（件）另有 150 元方案：让改选单位也能命中客户专属价，覆盖生产件价场景。
      product_id: 1, product_name: '模拟商品1', product_code: 'P001', product_model: 'M1',
      unit_id: 6, unit_name: '件', units: [{ unit_id: 7, unit_name: '盒' }, { unit_id: 6, unit_name: '件' }],
      purchase_price: null, suggested_price: null, sale_price: null, price: '150', remark: '',
    }],
    fetched_at: '2026-12-03T22:00:00Z',
  }],
}

const CATALOG_FIELDS = {
  customer_id: 'customer_id', customer_name: 'customer_name', customer_code: 'customer_code',
  customer_salesperson: 'customer_salesperson',
  address: 'address', customer_category: 'customer_category',
  product_id: 'product_id', product_code: 'product_code', product_name: 'product_name',
  product_model: 'product_model', product_stock: 'stock',
  product_auxiliary_unit: 'auxiliary_unit', unit: 'unit', price: 'price',
  unit_id: 'archive_unit_id', unit_names: 'archive_units', unit_prices: 'archive_unit_prices',
  minimum_quantity: 'minimum_quantity', quantity_multiple: 'quantity_multiple',
}
// 取价镜像要求商品档案映射整数单位键；另带销售单位字典让单位名/单位价也走真实列。
const MIRROR_CATALOG_FIELDS = {
  ...CATALOG_FIELDS, customer_category: 'sortname', product_id: 'ord', unit_id: 'unitjb', unit_names: 'units', unit_prices: 'unitPrices',
}
const CONTRACT_LIST_FIELDS = { number: 'htbh', customer: 'CompanyName', id: 'ord' }
const CONTRACT_POLICY_FIELDS = {
  rebate_amount: '!B__SysCusmf_0_11001_9001_0',
  gift_summary: '!B__SysCusmf_0_11001_9002_0',
  freight_amount: '!B__SysCusmf_0_11001_9003_0',
  freight_mode: '!B__SysCusmf_0_11001_9004_0',
}
const CONTRACT_WRITE = {
  sort_name: '产品销售', status_name: '生效执行中', currency: '人民币',
  payment_status: 0, payback_mode: 1, invoice_status: 3, invoice_mode: 0,
  deferred_invoice_mode: 1, detail_total: 'Money1', detail_price: 'priceAfterTax',
  // mock 智邦只认自己的票据类型；真实部署换成原点实例的票种表。
  invoice_options: ['模拟票据', '模拟业务票据', '单据专用票据'].map(name => ({
    name, label: name + ' 13.00%', api_name: name, rate: 13,
  })),
  detail_unit: 'UnitName', detail_discount: 'Concessions',
  header_fields: {
    department: 'DepartmentName',
    salesperson: 'SalesPersonName', recipient: 'DeliveryRecipient',
    recipient_phone: 'DeliveryPhone',
  },
  detail_fields: {
    auxiliary_unit: 'AssistUnit', auxiliary_quantity: 'AssistNum',
    warehouse: 'WarehouseName', storage_location: 'LocationName',
    outbound_method: 'DeliveryMethod', points: 'Points',
    // 建议性（advisory）键：模拟原点实例真实明细键名 sysIcusIInheritIdIidI<id>，
    // 回查为空即触发回查告警。
    business_type: 'sysIcusIInheritIdIidI4102',
    freight_unit: 'sysIcusIInheritIdIidI4090', freight_total: 'sysIcusIInheritIdIidI4091',
    rebate_unit: 'sysIcusIInheritIdIidI4092', rebate_total: 'sysIcusIInheritIdIidI4093',
    discount_policy: 'sysIcusIInheritIdIidI4089',
    freight_pay_mode: 'sysIcusIInheritIdIidI4088',
    logistics_company: 'sysIcusIInheritIdIidI4023',
    discounted_unit_price: 'sysIcusIInheritIdIidI4955',
    discounted_total: 'sysIcusIInheritIdIidI4962',
    receipt_amount: 'sysIcusIInheritIdIidI4103',
  },
  contract_list_json_text: true,
}
const SHIPMENT_FIELDS = {
  id: 'shipment_id', number: 'shipment_number', actual_date: 'actual_date',
  line_id: 'line_id', line_contract_id: 'contract_id', product_code: 'product_code',
  product_name: 'product_name', unit: 'unit', quantity: 'quantity',
}

function flags(argv) {
  const values = { _: [] }
  for (let index = 0; index < argv.length; index++) {
    const token = argv[index]
    if (!token.startsWith('--')) { values._.push(token); continue }
    const name = token.slice(2)
    const next = argv[index + 1]
    if (next === undefined || next.startsWith('--')) values[name] = true
    else { values[name] = next; index++ }
  }
  return values
}

function freePort() {
  return new Promise((resolvePort, reject) => {
    const server = createServer()
    server.on('error', reject)
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address()
      server.close(() => resolvePort(port))
    })
  })
}

async function waitFor(label, probe, timeoutMs = 60000) {
  const deadline = Date.now() + timeoutMs
  let last
  while (Date.now() < deadline) {
    try {
      const value = await probe()
      if (value) return value
    } catch (error) { last = error }
    await new Promise(done => setTimeout(done, 150))
  }
  throw new Error(label + ' 未就绪' + (last ? '：' + last.message : ''))
}

async function healthy(base, path) {
  const response = await fetch(base + path, { signal: AbortSignal.timeout(3000) })
  if (!response.ok) throw new Error(base + path + ' 返回 HTTP ' + response.status)
  return await response.json()
}

function salesUrl(log, label) {
  if (!existsSync(log)) return null
  const match = /Sales ordering: (http:\/\/\S+)/.exec(readFileSync(log, 'utf8'))
  if (!match) return null
  return { url: match[1], label }
}

function run(bin, args, input) {
  const result = spawnSync(bin, args, { input, encoding: 'utf8' })
  if (result.status !== 0) throw new Error(bin + ' ' + args.join(' ') + ' 失败：' + (result.stderr || result.stdout))
  return result.stdout.trim()
}

function startMock(port, log, errorLog, dropFirstResponse, dbPath) {
  const env = {
    ...process.env,
    MOCK_ZHIBANG_PORT: String(port), MOCK_ZHIBANG_USER: MOCK_USER,
    MOCK_ZHIBANG_PASSWORD: MOCK_PASSWORD, MOCK_ZHIBANG_CONTRACT_JSON_TEXT: '1',
    // 默认合同详情保持旧形状；升级态回读夹具由 e2e 用例经 /__test/upgrade-detail-shape 开启。
    MOCK_ZHIBANG_UPGRADE_DETAIL_SHAPE: '0',
    MOCK_ZHIBANG_NATIVE_DETAIL_FIELDS: process.env.MOCK_ZHIBANG_NATIVE_DETAIL_FIELDS ?? '0',
    MOCK_ZHIBANG_DROP_ADD_RESPONSE_ONCE: dropFirstResponse ? '1' : '0',
    MOCK_TEST_SALES_DB_PATH: dbPath,
  }
  const child = spawn(process.execPath, [join(root, 'mock/zhibang.mjs')], {
    cwd: root, env, detached: true, stdio: ['ignore', openFd(log), openFd(errorLog)], windowsHide: true,
  })
  child.unref()
  return child.pid
}

function startBridge(bin, port, mockBase, stateDir, log, errorLog, extraEnv = {}) {
  const env = {
    ...process.env,
    ZB_BIND: '127.0.0.1:' + port, ZB_BASE_URL: mockBase, ZB_STATE_DIR: stateDir,
    ZB_WEB_USER: MOCK_USER, ZB_WEB_PASSWORD: MOCK_PASSWORD,
    ZB_API_USER: MOCK_USER, ZB_API_PASSWORD: MOCK_PASSWORD,
    // 合同明细业务类型（4102）只能走老版「合同修改」页保存，Bridge 需独立 UI 写入账号。
    ZB_SAVE_USER: MOCK_USER, ZB_SAVE_PASSWORD: MOCK_PASSWORD,
    ZB_ACCESS_TOKEN: BRIDGE_TOKEN, ZB_SCHEME_SYNC_SECONDS: '3600',
    ...extraEnv,
  }
  const child = spawn(bin, [], {
    cwd: root, env, detached: true, stdio: ['ignore', openFd(log), openFd(errorLog)], windowsHide: true,
  })
  child.unref()
  return child.pid
}

function startSales(bin, options) {
  const catalogFields = options.catalogFields
  const env = {
    ...process.env,
    SALES_PORT: String(options.salesPort ?? 0), SALES_DB_PATH: options.db, SALES_WEB_DIST: join(root, 'web/dist'),
    SALES_CATALOG: 'zhibang', SALES_COOKIE_SECURE: '0',
    ...(options.orderNumberPrefix && { SALES_ORDER_NUMBER_PREFIX: options.orderNumberPrefix }),
    SALES_ADMIN_PASSWORD_HASH: options.adminHash,
    ZHIBANG_URL: options.bridgeBase, ZHIBANG_BRIDGE_TOKEN: BRIDGE_TOKEN,
    ZHIBANG_CATALOG_FIELDS: JSON.stringify(options.catalogFields),
    MOCK_DEFAULT_CATALOG: catalogFields.customer_id === 'ord' && catalogFields.customer_salesperson === 'catename' ? '1' : '0',
    ZHIBANG_CONTRACT_LIST_FIELDS: JSON.stringify(CONTRACT_LIST_FIELDS),
    ZHIBANG_CONTRACT_POLICY_FIELDS: JSON.stringify(CONTRACT_POLICY_FIELDS),
    ZHIBANG_CONTRACT_WRITE: JSON.stringify(options.contractWrite ?? CONTRACT_WRITE),
    ZHIBANG_SHIPMENT_FIELDS: JSON.stringify(SHIPMENT_FIELDS),
    ZHIBANG_SHIPMENT_SYNC_SECONDS: '3600',
    ...(options.extraEnv ?? {}),
  }
  const child = spawn(bin, [], {
    cwd: root, env, detached: true,
    stdio: ['ignore', openFd(options.log), openFd(options.errorLog)], windowsHide: true,
  })
  child.unref()
  return child.pid
}

// 子进程的 stdout/stderr 追加写入日志文件，避免父进程退出后管道失效。
function openFd(path) {
  return openSync(path, 'a')
}

async function start(options) {
  const runDir = options.dataDir ? resolve(options.dataDir) : join(root, 'data/mock-run-' + randomUUID())
  mkdirSync(runDir, { recursive: true })
  const log = name => join(runDir, name + '.log')
  const errorLog = name => join(runDir, name + '-error.log')

  const bridgeBin = options.bridgeBin ?? process.env.MOCK_TEST_BRIDGE_BIN ??
    join(root, '..', 'zhibang-bridge', 'target', 'debug', 'zhibang-bridge' + exe)
  if (!existsSync(bridgeBin)) {
    throw new Error('找不到 zhibang-bridge 二进制：' + bridgeBin +
      '。请先构建（cargo build）或用 MOCK_TEST_BRIDGE_BIN 指定路径。')
  }
  const salesBin = options.salesBin ?? process.env.MOCK_TEST_SALES_BIN ??
    join(root, options.targetDir ?? 'target', 'sales-go' + exe)
  if (!existsSync(salesBin)) {
    throw new Error('找不到开单服务二进制：' + salesBin + '。请先构建（go build -o target/sales-go ./cmd/sales），或用 --sales-bin 指定。')
  }
  if (!existsSync(join(root, 'web/dist/index.html'))) {
    throw new Error('缺少前端产物 web/dist，请先运行 cd web && node build.mjs。')
  }

  const adminHash = run(salesBin, ['hash-admin-password'], ADMIN_PASSWORD + '\n')
  const customerHash = run(salesBin, ['hash-admin-password'], CUSTOMER_PASSWORD + '\n')

  const mockPort = Number(options.mockPort) > 0 ? Number(options.mockPort) : await freePort()
  const bridgePort = Number(options.bridgePort) > 0 ? Number(options.bridgePort) : await freePort()
  const mockBase = 'http://127.0.0.1:' + mockPort
  const bridgeBase = 'http://127.0.0.1:' + bridgePort

  const started = {}
  try {
    started.mock = startMock(mockPort, log('mock'), errorLog('mock'), options.dropFirstResponse === true, join(runDir, 'sales.sqlite'))
    await waitFor('mock', async () => (await healthy(mockBase, '/health')).status === 'ok')

    const stateDir = join(runDir, 'bridge-state')
    mkdirSync(stateDir, { recursive: true })
    writeFileSync(join(stateDir, 'price-schemes.json'), JSON.stringify(PRICE_SCHEMES, null, 2))
    started.bridge = startBridge(bridgeBin, bridgePort, mockBase, stateDir, log('bridge'), errorLog('bridge'))
    await waitFor('bridge', async () => (await healthy(bridgeBase, '/healthz')))

    // 冷启动 Bridge：不预置任何字段选项成功值，用于验证「合同添加页结构变化且
    // 没有上次好值」时 Bridge 返回 502 upstream_error（主 Bridge 已有缓存只能测 stale）。
    const coldBridgePort = await freePort()
    const coldBridgeBase = 'http://127.0.0.1:' + coldBridgePort
    const coldStateDir = join(runDir, 'cold-bridge-state')
    mkdirSync(coldStateDir, { recursive: true })
    started.coldBridge = startBridge(bridgeBin, coldBridgePort, mockBase, coldStateDir,
      log('cold-bridge'), errorLog('cold-bridge'), { ZB_FIELD_OPTIONS_TTL_SECONDS: '0' })
    await waitFor('cold bridge', async () => (await healthy(coldBridgeBase, '/healthz')))

    const salesDb = join(runDir, 'sales.sqlite')
    const mirrorDb = join(runDir, 'mirror.sqlite')
    const positiveEnv = {
      ...(options.exclusiveWindow ? { SALES_CONTRACT_EXCLUSIVE_WINDOW: 'exclusive' } : {}),
      ...(options.upstreamUniqueHtid ? { SALES_CONTRACT_UPSTREAM_UNIQUE_HTID: 'unique' } : {}),
    }
    const salesOptions = (label, db, catalogFields) => ({
      db, catalogFields, adminHash, bridgeBase, log: log(label), errorLog: errorLog(label),
      salesPort: label === 'sales' ? options.salesPort : 0,
      extraEnv: positiveEnv,
    })
    const mainOptions = salesOptions('sales', salesDb, CATALOG_FIELDS)
    if (options.recordPort) mainOptions.bridgeBase = 'http://127.0.0.1:' + Number(options.recordPort)
    started.sales = startSales(salesBin, mainOptions)
    started.mirror = startSales(salesBin, {
      ...salesOptions('mirror', mirrorDb, MIRROR_CATALOG_FIELDS),
      orderNumberPrefix: 'MIRROR-',
      contractWrite: {
        ...CONTRACT_WRITE,
        detail_fields: { ...CONTRACT_WRITE.detail_fields, base_quantity: mockContractFields.baseQuantity },
      },
    })
    // 头业务类型实例：保留旧配置映射 506_0，用于验证合同头业务类型不再写入、也不告警。
    const headerTypeDb = join(runDir, 'header-type.sqlite')
    const headerTypeWrite = {
      ...CONTRACT_WRITE,
      detail_fields: {
        ...CONTRACT_WRITE.detail_fields,
      },
      header_fields: {
        ...CONTRACT_WRITE.header_fields,
        business_type: '!B__SysCusmf_0_11001_506_0',
      },
    }
    started.headerType = startSales(salesBin, {
      db: headerTypeDb, catalogFields: CATALOG_FIELDS, adminHash, bridgeBase,
      log: log('header-type'), errorLog: errorLog('header-type'), salesPort: 0,
      contractWrite: headerTypeWrite, orderNumberPrefix: 'HEAD-',
      extraEnv: positiveEnv,
    })
    let defaultSalesBase = null
    let defaultBaseSalesBase = null
    let nonExclusiveSalesBase = null
    if (options.withDefaultSales) {
      const defaultDb = join(runDir, 'default-sales.sqlite')
      const defaultBaseDb = join(runDir, 'default-base-sales.sqlite')
      const nonExclusiveDb = join(runDir, 'non-exclusive-sales.sqlite')
      started.defaultSales = startSales(salesBin, {
        db: defaultDb, catalogFields: CATALOG_FIELDS, adminHash, bridgeBase,
        log: log('default-sales'), errorLog: errorLog('default-sales'), salesPort: 0,
        orderNumberPrefix: 'DEF-',
      })
      started.defaultBaseSales = startSales(salesBin, {
        db: defaultBaseDb, catalogFields: MIRROR_CATALOG_FIELDS, adminHash, bridgeBase,
        log: log('default-base-sales'), errorLog: errorLog('default-base-sales'), salesPort: 0,
        orderNumberPrefix: 'DEFBASE-',
        contractWrite: {
          ...CONTRACT_WRITE,
          detail_fields: { ...CONTRACT_WRITE.detail_fields, base_quantity: mockContractFields.baseQuantity },
        },
      })
      started.nonExclusiveSales = startSales(salesBin, {
        db: nonExclusiveDb, catalogFields: CATALOG_FIELDS, adminHash, bridgeBase,
        log: log('non-exclusive-sales'), errorLog: errorLog('non-exclusive-sales'), salesPort: 0,
        orderNumberPrefix: 'NONEX-',
        extraEnv: { SALES_CONTRACT_EXCLUSIVE_WINDOW: 'non_exclusive', SALES_CONTRACT_UPSTREAM_UNIQUE_HTID: 'unique' },
      })
      const waitSales = label => waitFor(label, async () => {
        const parsed = salesUrl(log(label), label)
        if (!parsed) return null
        await healthy(parsed.url, '/api/health')
        return parsed.url
      })
      defaultSalesBase = await waitSales('default-sales')
      defaultBaseSalesBase = await waitSales('default-base-sales')
      nonExclusiveSalesBase = await waitSales('non-exclusive-sales')
      seed(defaultDb, adminHash, customerHash)
      seed(defaultBaseDb, adminHash, customerHash)
      seed(nonExclusiveDb, adminHash, customerHash)
    }
    const salesBase = await waitFor('sales', async () => {
      const parsed = salesUrl(log('sales'), 'sales')
      if (!parsed) return null
      await healthy(parsed.url, '/api/health')
      return parsed.url
    })
    const mirrorBase = await waitFor('mirror', async () => {
      const parsed = salesUrl(log('mirror'), 'mirror')
      if (!parsed) return null
      await healthy(parsed.url, '/api/health')
      return parsed.url
    })
    const headerTypeBase = await waitFor('header-type', async () => {
      const parsed = salesUrl(log('header-type'), 'header-type')
      if (!parsed) return null
      await healthy(parsed.url, '/api/health')
      return parsed.url
    })

    seed(salesDb, adminHash, customerHash)
    seed(mirrorDb, adminHash, customerHash)
    seed(headerTypeDb, adminHash, customerHash)

    const manifest = {
      data_dir: runDir, sales: salesBase, mirror: mirrorBase,
      header_type_sales: headerTypeBase,
      ...(defaultSalesBase ? {
        default_sales: defaultSalesBase,
        default_base_sales: defaultBaseSalesBase,
        non_exclusive_sales: nonExclusiveSalesBase,
      } : {}),
      mock: mockBase, bridge: bridgeBase, cold_bridge: coldBridgeBase,
      log: log('mock'), bridge_log: log('bridge'), cold_bridge_log: log('cold-bridge'),
      sales_log: log('sales'), mirror_log: log('mirror'),
      pids: started,
    }
    writeFileSync(join(runDir, 'manifest.json'), JSON.stringify(manifest, null, 2))
    return manifest
  } catch (error) {
    for (const pid of Object.values(started)) kill(pid)
    throw error
  }
}

// 往开单服务库里写账号（新权限模型：角色与客户绑定在 accounts 表）并灌演示规则。
function seed(dbPath, adminHash, customerHash) {
  const db = new DatabaseSync(dbPath)
  try {
    const insert = db.prepare(
      'INSERT OR IGNORE INTO accounts(username,role,customer_id,customer_name,password_hash,created_at,created_by) VALUES(?,?,?,?,?,?,?)')
    const now = new Date().toISOString()
    insert.run('mock', 'admin', null, null, null, now, 'system')
    insert.run('customer', 'customer', 1, '禾川商贸（模拟）', customerHash, now, 'system')
    insert.run('othercustomer', 'customer', 2, '南浦食品（模拟）', customerHash, now, 'system')
    db.exec(readFileSync(join(root, 'demo/seed.sql'), 'utf8'))
  } finally {
    db.close()
  }
}

function kill(pid) {
  if (!pid) return
  try {
    if (process.platform === 'win32') spawnSync('taskkill', ['/pid', String(pid), '/t', '/f'])
    else process.kill(pid, 'SIGTERM')
  } catch { /* 进程可能已退出 */ }
}

async function stop(dataDir) {
  const dir = resolve(dataDir)
  const manifest = JSON.parse(readFileSync(join(dir, 'manifest.json'), 'utf8'))
  for (const pid of Object.values(manifest.pids)) kill(pid)
  return { stopped: dir, pids: manifest.pids }
}

const args = flags(process.argv.slice(2))
const command = args._[0] ?? 'start'
try {
  if (command === 'start') {
    const manifest = await start({
      dataDir: args['data-dir'], mockPort: args['mock-port'], bridgePort: args['bridge-port'],
      salesPort: args['sales-port'],
      recordPort: args['record-port'],
      targetDir: args['target-dir'], salesBin: args['sales-bin'], bridgeBin: args['bridge-bin'],
      dropFirstResponse: args['drop-first-contract-response'] === true || process.env.MOCK_TEST_DROP_FIRST_CONTRACT_RESPONSE === '1',
      exclusiveWindow: args['exclusive-window'] === true,
      upstreamUniqueHtid: args['upstream-unique-htid'] === true,
      withDefaultSales: args['with-default-sales'] === true,
    })
    console.log(JSON.stringify(manifest))
  } else if (command === 'stop') {
    console.log(JSON.stringify(await stop(args._[1] ?? args['data-dir'])))
  } else {
    throw new Error('未知命令：' + command)
  }
} catch (error) {
  console.error('e2e-stack: ' + error.message)
  process.exit(1)
}
