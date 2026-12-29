import { randomUUID } from 'node:crypto'
import { createServer } from 'node:http'
import { pathToFileURL } from 'node:url'
import { DatabaseSync } from 'node:sqlite'

export const paths = {
  login: '/webapi/v3/ov1/login',
  customers: '/sysa/mobilephone/salesmanage/custom/list.asp',
  products: '/sysa/mobilephone/salesmanage/product/billlist.asp',
  contractAdd: '/webapi/v3/sale/contract/add',
  contractList: '/sysa/mobilephone/salesmanage/contract/billlist.asp',
  contractDetail: '/webapi/v3/sales/contract/detail',
  // 老版 WebForms 登录与「合同修改」页保存：Bridge 补写明细业务类型（4102）的唯一通道。
  webLogin: '/sysn/view/init/login.ashx',
  webCheckin: '/SYSA/checkin2.asp',
  contractModify: '/SYSN/view/sales/contract/contract.ashx',
  // 合同新增页（view=Add）：Bridge 从这里解析明细下拉选项，绝不能用修改页代替。
  contractAddPage: '/SYSN/view/sales/contract/contract.ashx',
  shipmentList: '/sysa/mobilephone/storemanage/sent/list.asp',
  shipmentLines: '/sysa/mobilephone/storemanage/sent/moresendlist.asp',
}

export const mockContractFields = {
  rebateAmount: '!B__SysCusmf_0_11001_9001_0',
  giftSummary: '!B__SysCusmf_0_11001_9002_0',
  freightAmount: '!B__SysCusmf_0_11001_9003_0',
  freightMode: '!B__SysCusmf_0_11001_9004_0',
  baseQuantity: 'sysIcusIInheritIdIidI4637',
  // 生产实例 OpenAPI 对合同头 506_0（业务类型）静默忽略：写入返回 200 但详情不回写，
  // mock 同样不保存不回显，常量仅保留供告警路径断言使用。
  businessType: '!B__SysCusmf_0_11001_506_0',
}

const customers = [
  { id: 1, code: 'C001', name: '禾川商贸（模拟）', address: '苏州模拟收货点', category: '经销商', salesperson: '客户销售员甲' },
  { id: 2, code: 'C002', name: '南浦食品（模拟）', address: '上海模拟收货点', category: '零售客户', salesperson: '客户销售员乙' },
]

const products = [
  { id: 1, code: 'DEMO-001', name: '荞麦窝窝头', model: '原味', price: 98, freight: 1.25, stock: 120, auxiliary_unit: '件', unit_id: 7 },
  { id: 2, code: 'DEMO-002', name: '红糖馒头', model: '红糖', price: 86, freight: 5, stock: 80, auxiliary_unit: '袋', unit_id: 8 },
  { id: 3, code: 'DEMO-003', name: '杂粮发糕', model: '杂粮', price: 112, freight: 1.01, stock: 45, auxiliary_unit: '包', unit_id: 9 },
]

const record = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const text = value => typeof value === 'string' ? value.trim() : ''
const compact = value => text(value).slice(0, 120)
const integer = value => /^\d+$/.test(String(value)) && Number.isSafeInteger(Number(value)) ? Number(value) : null
const matches = (query, ...values) => values.some(value => String(value).toLowerCase().includes(query.toLowerCase()))
const legacyFilters = data => new Map((Array.isArray(data) ? data : [])
  .filter(item => record(item) && typeof item.id === 'string')
  .map(item => [item.id, item.val]))

function table(cols, rows, filters) {
  const size = Math.min(100, Math.max(1, integer(filters.get('pagesize')) || 20))
  const page = Math.max(1, integer(filters.get('pageindex')) || 1)
  return {
    header: { status: 0 },
    body: { source: {
      type_: 'table',
      table: {
        cols: cols.map(id => ({ id })),
        rows: rows.slice((page - 1) * size, page * size),
        page: { pageindex: page, pagesize: size, recordcount: rows.length },
      },
    } },
  }
}

function validLine(line) {
  return record(line) && text(line.ProductCode) && text(line.ProductName) && text(line.productUnitName) &&
    text(line.InvoiceTypeName) && line.Discount === 1 && Number.isFinite(line.Concessions) && line.Concessions >= 0 &&
    validQuantity(line.Num) && Number.isFinite(line.Price) && line.Price >= 0
}

function validQuantity(value) {
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) return false
  const scaled = value * 100
  const rounded = Math.round(scaled)
  return Math.abs(scaled - rounded) < 1e-6 && Number.isSafeInteger(rounded) && rounded > 0
}

// Bridge 登录表单把 19 个字段打包进单个 __zbservices_endata 字段：
// 每对 key/value 用 \u0002 连接、对之间用 \u0001 连接，每个值再经 encode_value（随机两位 + 盐 +
// base64 相邻字符互换 + 填充替换）。这里按 zhibang-bridge/src/crypto.rs 的逆过程解码，让 mock 与真实智邦同构。
const WEB_SALT = '2TebEh4m6d7g9z'

function swapPairs(input) {
  const chars = [...input]
  for (let i = 0; i + 1 < chars.length; i += 2) {
    [chars[i], chars[i + 1]] = [chars[i + 1], chars[i]]
  }
  return chars.join('')
}

function decodeWebValue(encoded) {
  if (encoded.length < 2 + WEB_SALT.length) throw new Error('invalid __zbservices_endata value')
  const body = encoded.slice(2 + WEB_SALT.length)
  const restored = body.replace('mss2gdhb', '==').replace('mssgdhb', '=')
  return Buffer.from(swapPairs(restored), 'base64').toString('utf8')
}

function decodeWebForm(text) {
  const raw = new URLSearchParams(text).get('__zbservices_endata')
  if (raw === null) return null
  const form = {}
  for (const pair of raw.split('\u0001')) {
    if (!pair) continue
    const at = pair.indexOf('\u0002')
    if (at < 0) continue
    form[decodeWebValue(pair.slice(0, at))] = decodeWebValue(pair.slice(at + 1))
  }
  return form
}

// 老版「合同修改」页保存协议：列名/单元格用控制字符连接，后端按 Id 回写明细字段。
const LEGACY_FIELD_SEP = '\u0001\u0003'
const LEGACY_ROW_SEP = '\u0002\u0004'
// 合同明细自定义列（单件/合计返利、单件/合计运费、物流公司、运费支付方式）与业务类型：
// 只能经老版「合同修改」页按 dbname 保存，OpenAPI 的 contract/add 会静默忽略。
const BRIDGED_DETAIL_COLUMNS = [
  'AssistUnit', 'AssistNum',
  'sysIcusIInheritIdIidI4955', 'sysIcusIInheritIdIidI4962',
  'sysIcusIInheritIdIidI4092', 'sysIcusIInheritIdIidI4093',
  'sysIcusIInheritIdIidI4090', 'sysIcusIInheritIdIidI4091',
  'sysIcusIInheritIdIidI4023', 'sysIcusIInheritIdIidI4088',
  // 优惠政策 4089 已改为单行文本，与其它自定义明细列一样只能经老版修改页补写。
  'sysIcusIInheritIdIidI4089', 'sysIcusIInheritIdIidI4103',
  mockContractFields.baseQuantity,
]
const BUSINESS_TYPE_COLUMN = 'sysIcusIInheritIdIidI4102'
// 合同新增页（view=Add）里供 Bridge 解析的下拉选项。业务类型是自定义字段，
// 选项由智邦后台配置，dev 实例当前 8 项；Bridge 必须实时解析，不能硬编码。
const BUSINESS_TYPE_OPTIONS = ['正常', '赠送', '样品', '促销', '客情关系', '补损', '市场活动', '展会样品']
const FREIGHT_MODE_OPTIONS = ['公司承担公司自付', '公司承担客户代付', '客户承担公司代付', '客户承担客户自付']
const LEGACY_COLUMNS = [
  'id', 'ord', 'title', 'Order1', 'Unit', 'num1', 'money1', 'IsGift', BUSINESS_TYPE_COLUMN,
  ...BRIDGED_DETAIL_COLUMNS,
]
// 测试钩子：备注含该标记的合同，详情里故意缺 `sysIcusIInheritIdIidI4092` 列，
// 用于验证开单侧落到 `detail_field_missing`（实例不接受某个明细键的场景）。
const DROP_MARKER = 'MOCK-DROP-4092'
const DROPPED_COLUMN = 'sysIcusIInheritIdIidI4092'
// 测试钩子：备注含该标记的合同，详情里把最后一条明细行的 Id 改成与第一条重复，
// 模拟实例数据错乱（重复行 ID）——开单侧配对必须 409 且整单零补写。
const DUP_ID_MARKER = 'MOCK-DUP-ID'
// 智邦升级后 contract/detail 的单位列：`Unit` 是单位 ID，`UnitName` 才是名称。
// mock 默认同时返回旧值（Unit 也填名称）保持既有用例不变；开启升级模式后
// 切成真实回读形状：不再返回发送侧键 productUnitName，Unit 换成与名称不同的 ID。
const UPGRADED_UNIT_IDS = { 箱: '358', 件: '359', 公斤: '360' }
const upgradedUnitId = name => UPGRADED_UNIT_IDS[text(name)] ?? '399'

export function createMock({ user = 'mock', password = 'mock-password', log = console.log,
  contractListJsonText = false, addPageBroken = false, upgradeDetailShape = false,
  ignoreContractCustomer = false, nativeDetailFields = false } = {}) {
  const sessions = new Set()
  const contracts = new Map()
  const webSessions = new Set()
  const pendingSigns = new Set()
  const saveTimestamps = new Map()
  let nextId = 1
  let nextLineId = 1
  // 失败页模式：合同新增页返回不含 PageInitParams 的 HTML，模拟智邦页面结构变化，
  // 供 Bridge 502 upstream_error 与开单侧降级用例使用。
  let addPageIsBroken = addPageBroken
  // 合同详情回读形状开关：模拟智邦升级后的真实详情（Unit=单位 ID、无 productUnitName）。
  let upgradeDetailIsOn = upgradeDetailShape
  // 三层 e2e 用：记录最后一次 contract/add 的原始报文，供测试直接断言
  // 桥接专用明细列没有进 add（mock 会静默丢弃这些键，不能只看回读）。
  let lastContractAdd = null
  let lastDetailSave = null
  let beforeSave = null
  const contractFlow = new Map()
  let pendingDetail = null
  // 累计请求计数：最后一次报文/行数会掩盖重复调用，负例用例必须对计数做差。
  const counters = { addCount: 0, detailFieldsWriteCount: 0, detailReadCount: 0 }
  // 「丢弃下一次成功 add 响应」布防标记（e2e 测试钩子可在观测前重新布防）。
  let dropNextAdd = false
  let delayNextList = false
  let timeoutNextList = false

  // 智邦「设置物流公司」页 + ?jax=zb 列表回调的最小夹具，协议按 zhibang-bridge
  // src/logistics.rs：Bridge 先 GET 页面拿 PageInitParams 的 listview，再 POST 列表回调。
  const LOGISTICS_ROWS = [
    [974, '苏州尹维奇', '', 389, 1],
    [975, '顺丰速运', '91310000SF', 12, 0],
    [976, '京东物流', '91310000JD', 11, 0],
    [977, '自有车队（手动）', '', 3, 0],
    [978, '已停用物流', '', 99, 1],
  ]
  function logisticsPage() {
    return '<html><head><script>window.PageInitParams[0]=' + JSON.stringify({
      title: '设置物流公司',
      listview: { id: 'MainList', viewstate: 'GZ$mock-viewstate-0001', loadstate: 'noload', headers: [], rows: [] },
    }) + ';</script></head><body>物流公司</body></html>'
  }
  function logisticsList(form) {
    const columns = ['id', 'sort1', 'creditCode', 'gate1', 'isStop', 'Stoptxt', 'Stopbtn', 'Stopbtntips', 'delShow', 'detailShow']
    const page = JSON.parse(form.__ListViewPageInfo ?? '{}')
    const pageindex = integer(page.pageindex) ?? 1
    if (pageindex > 1) return { status: 200, body: { headers: [], rows: [], page: { recordcount: 0, pagesize: 500, pageindex, pagecount: 1 } } }
    const rows = LOGISTICS_ROWS.map(([id, name, code, gate1, isStop]) => [
      id, name, code, gate1, isStop, '启用', '停用', '您确定要停用此物流公司吗？', '', 'none',
    ])
    return { status: 200, body: {
      headers: columns.map(dbname => ({ dbname, title: dbname })),
      rows,
      page: { recordcount: rows.length, pagesize: 500, pageindex: 1, pagecount: 1 },
    } }
  }

  // 合同新增页：window.PageInitParams[0] 的字段定义里，下拉字段带 source.options
  // （v → value、n → label）。Bridge 只读这一页解析选项，所以这里刻意保留
  // 表头字段与明细列两级；结构与真实智邦同构，不用修改页冒充。
  function addPage() {
    const option = value => ({ v: value, n: value })
    const field = (dbname, title, options) => ({
      dbname, title, uitype: options ? 'select' : 'text',
      ...(options ? { source: { options: options.map(option) } } : {}),
    })
    const columns = [
      field('Order1', '商品编码'),
      field('productUnitName', '销售单位'),
      field('num1', '数量'),
      field(BUSINESS_TYPE_COLUMN, '业务类型', BUSINESS_TYPE_OPTIONS),
      field('sysIcusIInheritIdIidI4089', '优惠政策'),
    ]
    const page = {
      uistate: 'add', uistatetext: '合同新增',
      groups: [
        { title: '基本信息', fields: [
          field('CompanyName', '客户'), field('HTId', '合同编号'),
          field('!B__SysCusmf_0_11001_3974_0', '运费承担方式', FREIGHT_MODE_OPTIONS),
        ] },
        { title: '商品明细', fields: [
          { dbname: 'contractlist', title: '商品明细', uitype: 'listview', source: { columns } },
        ] },
      ],
      // 修改页同款表头也带一份，方便 Bridge 按表格列定义取 source.options。
      contractlist: {
        id: 'contractlist',
        headers: columns.map(column => ({
          dbname: column.dbname, title: column.title, cansave: true, source: column.source,
        })),
      },
    }
    return '<html><head><script>window.PageInitParams[0]=' + JSON.stringify(page) +
      ';</script></head><body>合同新增</body></html>'
  }

  // 页面结构变化：没有 PageInitParams，Bridge 应返回 upstream_error（HTTP 502）。
  function brokenAddPage() {
    return '<html><head><title>合同新增</title></head><body>' +
      '<div class="error">系统繁忙，请稍后重试</div></body></html>'
  }

  function legacyPage(contract, timestamp) {
    // 详情乱序模式：备注含 MOCK-SHUFFLE-DETAILS 时按行 ID 倒序返回（真实智邦不保证顺序，
    // 三层用例据此验证「按行 ID 配对补写」不依赖详情数组位置）。
    const items = (contract.remark ?? '').includes('MOCK-SHUFFLE-DETAILS')
      ? [...contract.items].sort((a, b) => b.Id - a.Id)
      : contract.items
    const columns = (contract.remark ?? '').includes('MOCK-SKIP-4637')
      ? LEGACY_COLUMNS.filter(dbname => dbname !== mockContractFields.baseQuantity)
      : LEGACY_COLUMNS
    const page = {
      ord: contract.id, tempord: -1, uistate: 'modify', uistatetext: '合同修改',
      savetimestamp: timestamp,
      groups: [
        { fields: [
          { dbname: 'htid', value: contract.number },
          { dbname: 'title', value: contract.title },
        ] },
        { fields: [{ dbname: 'contractlist', uitype: 'listview', value: '' }] },
      ],
      contractlist: {
        id: 'contractlist',
        headers: columns.map(dbname => ({
          dbname,
          cansave: !(dbname === 'sysIcusIInheritIdIidI4955' && contract.remark?.includes('MOCK-SKIP-4955')),
        })),
        rows: items.map(line => [
          line.Id, contract.id, line.ProductName, line.ProductCode,
          line.productUnitName, line.Num, line.Price, '否', line.businessType ?? '',
        ]),
      },
    }
    // 明细行单元格按 dbname 取当前值，让 Bridge 只 patch 传入列、其余列原样回传。
    page.contractlist.rows = items.map(line => columns.map(dbname => {
      if (dbname === BUSINESS_TYPE_COLUMN) return line.businessType ?? ''
      if (dbname === 'AssistUnit' || dbname === 'AssistNum') return line.detail?.[dbname] ?? line[dbname] ?? 0
      if (BRIDGED_DETAIL_COLUMNS.includes(dbname)) return (line.detail ?? {})[dbname] ?? (['sysIcusIInheritIdIidI4091', 'sysIcusIInheritIdIidI4093'].includes(dbname) ? '0' : '')
      return {
        id: line.Id, ord: contract.id, title: line.ProductName, Order1: line.ProductCode,
        Unit: line.productUnitName, num1: line.Num, money1: line.Price, IsGift: '否',
      }[dbname] ?? ''
    }))
    return '<html><head><script>window.PageInitParams[0]=' + JSON.stringify(page) +
      ';</script></head><body>合同修改</body></html>'
  }

  function legacyContractList(form) {
    const raw = form.b_f_sv_contractlist ?? ''
    const blocks = raw.split(LEGACY_ROW_SEP)
    const names = blocks[0].split(LEGACY_FIELD_SEP)
    return blocks.slice(1).filter(Boolean).map(block => {
      const values = block.split(LEGACY_FIELD_SEP)
      return Object.fromEntries(names.map((name, index) => [name, values[index] ?? '']))
    })
  }

  function detailData(contract) {
    return {
      Htid: contract.number, Title: contract.title, CompanyName: contract.customer,
      SeleManName: contract.headerFields.SalesPersonName ?? '',
      CateName: contract.headerFields.SalesPersonName ?? '',
      SpStatus: '无需审批', CurSp: '', FkDays: '0',
      Money1: contract.items.reduce((sum, line) => sum + Math.round(Math.round(line.Price * 100) * Math.round(line.Num * 100) / 100) -
        Math.round(line.Concessions * 100), 0) / 100,
      Intro4: contract.deliveryAddress, Intro5: contract.deliveryWay,
      Intro2: contract.remark,
      InvoiceMode: String(contract.invoiceMode),
      ...contract.policy, ...contract.headerFields,
      // 升级态回读顺序与提交顺序相反（MOCK-SHUFFLE-DETAILS 按 ID 倒序同理），
      // 用于验证按数量/单位配对行 ID；关闭开关恢复提交顺序。
      contractlist: ((contract.remark ?? '').includes('MOCK-SHUFFLE-DETAILS')
        ? [...contract.items].sort((a, b) => b.Id - a.Id)
        : upgradeDetailIsOn ? [...contract.items].reverse() : contract.items)
        .map(({ InvoiceTypeName, ProductType, Points, Concessions, ...line }) => {
        const row = {
          ...line,
          Id: line.Id, Ord: products.find(product => product.code === line.ProductCode)?.id,
          InvoiceType: InvoiceTypeName, Type1: ProductType,
          Title: line.ProductName, Order1: line.ProductCode,
          // 智邦升级后 Unit 是单位 ID，单位名称在 UnitName。默认模式让 Unit 也保留名称，
          // 升级模式切为真实形状：Unit 是与名称不同的单位 ID。
          Unit: upgradeDetailIsOn ? upgradedUnitId(line.productUnitName) : line.productUnitName,
          UnitName: line.productUnitName, num1: line.Num,
          priceAfterTax: line.Price, concessions: String(Concessions),
          ...(line.Price === 0 && Concessions === 0 ? { money1: '0.00', moneyAfterTax: '0.00' } : {}),
          ...(Points === undefined ? {} : { Jf: String(Points) }),
          taxRate: line.TaxRate, isTax: line.IsTax,
          IsGift: [true, 1, '1', '是'].includes(line.IsGift) ? '是' : '否', Intro: line.Intro ?? '',
        }
        // 升级后真实回读不再返回发送侧固定键 productUnitName。
        if (upgradeDetailIsOn) delete row.productUnitName
        return row
      }).map(line => {
        // contract/add 静默忽略明细自定义列；只有老版保存页写过的值才回读得到。
        const row = { ...line,
          sysIcusIInheritIdIidI4088: '', sysIcusIInheritIdIidI4089: '',
          sysIcusIInheritIdIidI4090: '', sysIcusIInheritIdIidI4091: '0',
          sysIcusIInheritIdIidI4092: '', sysIcusIInheritIdIidI4093: '0',
          sysIcusIInheritIdIidI4023: '', sysIcusIInheritIdIidI4103: '',
          sysIcusIInheritIdIidI4955: '', sysIcusIInheritIdIidI4962: '',
          AssistUnit: line.AssistUnit ?? 0, AssistNum: line.AssistNum ?? 0,
          ...(line.detail ?? {}),
          [BUSINESS_TYPE_COLUMN]: line.businessType ?? line.detail?.[BUSINESS_TYPE_COLUMN] ?? '',
          IsGift: '否' }
        if (contract.remark?.includes('MOCK-DROP-4962')) delete row.sysIcusIInheritIdIidI4962
        // 测试钩子：实例不接受该明细列时，详情里整个键都不出现。
        if ((contract.remark ?? '').includes(DROP_MARKER)) delete row[DROPPED_COLUMN]
        return row
      })
      // 测试钩子：备注含 MOCK-DUP-ID 时让两条同五元组克隆赠品行共用同一个 Id
      //（把第二条赠品行的 Id 改成与第一条相同），模拟实例数据错乱。整单校验
      // 仍通过（五元组集合一致），开单侧按唯一正整数 ID 索引核对必须 409 且
      // 零补写，不能取首个同 ID 行蒙混过关。
      .map((row, index, rows) => {
        if (!(contract.remark ?? '').includes(DUP_ID_MARKER)) return row
        const giftPositions = rows
          .map((item, position) => ({ item, position }))
          .filter(({ item }) => item.Order1 === 'DEMO-002'
            && (item.Intro ?? '').includes('搭赠'))
        if (giftPositions.length === 2 && index === giftPositions[1].position) {
          return { ...row, Id: giftPositions[0].item.Id }
        }
        return row
      }),
    }
  }

  function handle({ method, path, headers = {}, body = {}, invalid, query = new URLSearchParams() }) {
    const filters = legacyFilters(body.datas)
    const token = headers['zbapi-token']
    let contractLines = body.contractList
    if (typeof contractLines === 'string') {
      try { contractLines = JSON.parse(contractLines) } catch { contractLines = null }
    }
    let items = Array.isArray(contractLines) ? contractLines : []
    let request
    if (path === paths.login) request = { username: compact(filters.get('user')).replace(/^txt:/, '') }
    if (path === paths.customers || path === paths.products || path === paths.contractList) {
      request = Object.fromEntries(['company', 'telord', 'ords', 'searchKey', 'htbh', 'pagesize', 'pageindex']
        .filter(key => filters.has(key)).map(key => [key, String(filters.get(key)).slice(0, 120)]))
    }
    if (path === paths.contractAdd) request = {
      number: compact(body.HTId),
      customer: compact(body.CompanyName),
      deliveryAddress: compact(body.DeliveryAddress),
      deliveryWay: compact(body.DeliveryWay),
      remark: compact(body.Remark),
      items: items.slice(0, 20).filter(record).map(line => ({
        code: compact(line.ProductCode), unit: compact(line.productUnitName),
        quantity: Number.isFinite(line.Num) ? line.Num : null,
        price: Number.isFinite(line.Price) ? line.Price : null,
        remark: compact(line.Intro),
      })),
      itemCount: items.length,
    }
    if (path === paths.contractAdd) {
      const number = compact(body.HTId)
      contractFlow.set(number, [{ step: 'add', status: null }])
      request = { ...request, number }
    }
    if (path === paths.contractDetail) {
      request = { id: integer(body.ord) }
      counters.detailReadCount += 1
      const contract = [...contracts.values()].find(item => item.id === integer(body.ord))
      if (contract) contractFlow.get(contract.number)?.push({ step: 'detail', status: null, id: contract.id })
    }
    if (path === paths.contractList) {
      const number = compact(filters.get('htbh'))
      if (number && contractFlow.has(number) && filters.get('pagesize') === '1') contractFlow.get(number).push({ step: 'list', status: null })
      request = { number }
    }
    if (path === paths.webLogin) {
      request = { msgid: body.__msgid, user: body.usname, keys: Object.keys(body).length }
    }
    if ([paths.shipmentList, paths.shipmentLines].includes(path)) {
      request = { datatype: filters.get('datatype'), ord: integer(filters.get('ord')) }
    }
    function reply(status, output, extra = {}) {
      const number = request?.number ?? [...contracts.values()].find(item => item.id === request?.id)?.number
      if (number) {
        const flow = contractFlow.get(number)
        const pending = flow?.findLast(entry => entry.status === null &&
          (entry.step !== 'detail' || entry.id === request?.id))
        if (pending) pending.status = status
      }
      const response = { status, body: output, ...extra }
      log(JSON.stringify({
        time: new Date().toISOString(), method, path, status,
        code: output?.Code ?? output?.header?.status,
        message: output?.Msg ?? output?.header?.message,
        request,
      }))
      return response
    }

    const rawReply = (html, extra = {}) => reply(200, null, {
      raw: html, contentType: 'text/html; charset=utf-8', ...extra,
    })

    if (path === '/health' && method === 'GET') return reply(200, { status: 'ok', service: 'zhibang-mock' })

    if (path.toLowerCase() === '/sysa/product/content.asp' && method === 'GET') {
      const units = new Map([
        ['1', [['箱', '1.000000', '是'], ['件', '<div>0.707818929707666667<font> 箱</font></div>', '']]],
        ['2', [['箱', '1.000000', '是'], ['袋', '2箱', '']]],
        ['3', [['箱', '1.000000', ''], ['包', '0.050000 箱', ''], ['件', '1.000000 箱', '是']]],
      ]).get(query.get('ord'))
      if (!units) return rawReply('<script>alert("商品不存在")</script>')
      return rawReply('<table><tr><td>单位分组</td><td>单位</td><td>换算比例</td><td>采购主单位</td><td>停用</td></tr>' +
        units.map(([unit, ratio, main]) => `<tr><td>数量组</td><td>${unit}</td><td>${ratio}</td><td>${main}</td><td></td></tr>`).join('') + '</table>')
    }

    // 老版 WebForms 登录：Bridge 用 ZB_SAVE_USER/ZB_SAVE_PASSWORD 建立独立的 UI 会话。
    if (path === paths.webLogin && method === 'POST') {
      if (body.__msgid !== 'DoLogin') return reply(200, { result: 1, message: '缺少登录参数' })
      if (body.usname !== user || body.password !== password) {
        return reply(200, { result: 4, message: '用户名或密码错误' })
      }
      const sign = randomUUID().replaceAll('-', '') + randomUUID().replaceAll('-', '')
      pendingSigns.add(sign)
      return reply(200, { result: 0, message: sign },
        { headers: { 'Set-Cookie': 'MockLogin=1; Path=/' } })
    }
    if (path === '/SYSN/view/store/sent/ExpressCompany.ashx') {
      const saved = /(?:^|;\s*)MockWebSession=([^;]+)/.exec(String(headers.cookie ?? ''))?.[1]
      if (!saved || !webSessions.has(saved)) return rawReply('<html>请先登录</html>')
      if (method === 'GET' && query.get('jax') !== 'zb') return rawReply(logisticsPage())
      if (method === 'POST' && query.get('jax') === 'zb') { const list = logisticsList(body); return reply(list.status, list.body) }
      return reply(405, { Msg: 'Expected GET or POST' })
    }
    if (path === paths.webCheckin && method === 'POST') {
      if (!pendingSigns.delete(String(body.sign ?? ''))) {
        return rawReply('登录失败：sign 已失效')
      }
      const cookie = randomUUID()
      webSessions.add(cookie)
      return rawReply('登录成功', { headers: { 'Set-Cookie': 'MockWebSession=' + cookie + '; Path=/' } })
    }
    if (path === paths.contractModify) {
      const saved = /(?:^|;\s*)MockWebSession=([^;]+)/.exec(String(headers.cookie ?? ''))?.[1]
      if (!saved || !webSessions.has(saved)) return rawReply('<html>请先登录</html>')
      // 合同新增页不需要 ord；Bridge 用它解析业务类型等下拉选项。
      if (method === 'GET' && query.get('view') === 'Add') {
        return rawReply(addPageIsBroken ? brokenAddPage() : addPage())
      }
      const ord = integer(query.get('ord'))
      const contract = [...contracts.values()].find(item => item.id === ord)
      if (!contract) return reply(404, { Msg: 'Mock contract not found' })
      request = { id: contract.id }
      if (method === 'GET') {
        if (query.get('view') !== 'Modify') return rawReply('<html>不支持的合同页面</html>')
        contractFlow.get(contract.number)?.push({ step: 'patch-page', status: null, id: contract.id })
        const timestamp = 'ZB' + Date.now() + 'S0089'
        saveTimestamps.set(contract.id, timestamp)
        return rawReply(legacyPage(contract, timestamp))
      }
      if (method !== 'POST') return reply(405, { Msg: 'Expected GET or POST' })
      if (body.__cmdtag !== '__cmd_change' || body.__msgid !== 'SysBillSave') {
        return rawReply('<ajaxscript>(app||parent.app).PopMessage("无法保存。")</ajaxscript>')
      }
      const timestamp = saveTimestamps.get(contract.id)
      saveTimestamps.delete(contract.id)
      if (!timestamp || body.__billsavetimestamp !== timestamp) {
        return rawReply('<ajaxscript>(app||parent.app).PopMessage("无法保存，系统检测到重复提交。")</ajaxscript>')
      }
      counters.detailFieldsWriteCount += 1
      contractFlow.get(contract.number)?.push({ step: 'patch', status: null, id: contract.id })
      beforeSave = structuredClone(detailData(contract))
      lastDetailSave = legacyContractList(body).map(row => ({ id: row.id, ...Object.fromEntries(Object.entries(row).filter(([k]) => k.startsWith('sysIcus'))) }))
      for (const row of legacyContractList(body)) {
        const line = contract.items.find(item => String(item.Id) === String(row.id))
        if (!line) {
          return rawReply('<ajaxscript>(app||parent.app).PopMessage("明细行不存在。")</ajaxscript>')
        }
        if (row[BUSINESS_TYPE_COLUMN] !== undefined) {
          line.businessType = row[BUSINESS_TYPE_COLUMN]
        }
        for (const dbname of BRIDGED_DETAIL_COLUMNS) {
          if ((dbname === 'AssistUnit' || dbname === 'AssistNum') && String(line[dbname]) === row[dbname]) continue
          if (row[dbname] !== undefined) {
            line.detail = { ...line.detail, [dbname]: row[dbname] }
          }
        }
      }
      if (contract.remark?.includes('MOCK-EXISTING-4103')) {
        contract.items[0].detail.sysIcusIInheritIdIidI4103 = '99.99'
      }
      if (contract.remark?.includes('MOCK-ZERO-4103')) {
        contract.items[0].detail.sysIcusIInheritIdIidI4103 = '0.00'
      }
      if (contract.remark?.includes('MOCK-RESET-4103')) {
        contract.items[0].detail.sysIcusIInheritIdIidI4103 = ''
      }
      if (contract.remark?.includes('MOCK-RESET-4962')) {
        contract.items[0].detail.sysIcusIInheritIdIidI4962 = '0.01'
      }
      if (contract.remark?.includes('MOCK-BLANK-GIFT-4955')) {
        contract.items.find(item => item.Price === 0).detail.sysIcusIInheritIdIidI4955 = ''
      }
      return rawReply('<ajaxscript>(app||parent.app).PopMessage("保存成功");window.location.href=' +
        '"../../../../SYSN/view/sales/contract/ContractSimpleList.ashx";Bill.HandleCallback();</ajaxscript>')
    }

    if (!Object.values(paths).includes(path)) return reply(404, { Msg: 'Unknown mock endpoint' })
    if (method !== 'POST') return reply(405, { Msg: 'Expected POST' })
    if (invalid) return reply(invalid, { Msg: invalid === 413 ? 'Body too large' : 'Invalid JSON object' })

    if (path === paths.login) {
      if (!/^txt:[A-Za-z0-9]{1,16}$/.test(filters.get('serialnum') ?? '')) {
        return reply(200, { header: { status: 500, message: 'Invalid mock serial number' } })
      }
      if (filters.get('user') !== 'txt:' + user || filters.get('password') !== 'txt:' + password) {
        return reply(200, { header: { status: 1, message: 'Invalid mock credentials' } })
      }
      const session = randomUUID()
      sessions.add(session)
      return reply(200, { header: { status: 0, session } })
    }

    if ([paths.customers, paths.products, paths.contractList, paths.shipmentList, paths.shipmentLines].includes(path)) {
      if (!sessions.has(body.session)) return reply(401, { Code: 400, Msg: 'Invalid mock session' })
      if (body.cmdkey !== 'refresh') return reply(200, { header: { status: 1, message: 'Expected cmdkey=refresh' } })
      const search = text(filters.get('searchKey'))
      if (path === paths.customers) {
        const id = integer(filters.get('telord'))
        const rows = customers.filter(c =>
          (!id || id === c.id) && matches(search, c.id, c.code, c.name)).map(c => [c.id, c.name, c.address, c.category, c.code, c.salesperson])
        const columns = ['customer_id', 'customer_name', 'address', 'customer_category', 'customer_code', 'customer_salesperson', 'ord', 'name', 'sortname', 'khid', 'catename']
        const rowsWithAliases = rows.map(row => [row[0], row[1], row[2], row[3], row[4], row[5], row[0], row[1], row[3], row[4], row[5]])
        return reply(200, table(columns, rowsWithAliases, filters))
      }
      if (path === paths.products) {
        if (process.env.MOCK_DEFAULT_CATALOG === '1') {
          return reply(200, table(['ord', 'cpbh', 'cpname', 'cpxh', 'unit', 'unitname', 'unitjb', 'units', 'unitPrices', 'price2jy'],
            [[3, 'DEMO-003', '模拟商品', '常规', 0, '', 369, '{"368":"件","369":"包"}', '{"368":20,"369":1}', 1]], filters))
        }
        const id = integer(filters.get('company'))
        const ids = text(filters.get('ords')).split(',').filter(Boolean).map(integer)
        const rows = products.filter(p =>
          (!ids.length || ids.includes(p.id)) && matches(search, p.code, p.name))
          .map(p => {
            const price = id === 1 && p.id === 1 ? 92 : p.price
            // 真实智邦商品列表同时返回整数单位键 unitjb、销售单位字典 units 和单位价字典 unitPrices。
            // 这三列让 Bridge 取价镜像与销售单位字典映射可以在联调中真实命中。
            const unitId = p.unit_id
            // 商品 1 提供箱/件两个销售单位，价格分别为橣档价与按件价，供单位下拉与单位计价用例使用。
          const unitNames = p.id === 1 ? { [unitId]: '箱', 6: '件' } : p.id === 2 ? { [unitId]: '箱', 10: '袋' } : { [unitId]: '箱' }
            const unitPriceMap = p.id === 1 ? { [unitId]: price, 6: 9.2 } : { [unitId]: price }
          if (p.id === 2) Object.assign(unitPriceMap, { 10: price / 2 })
            if (p.id === 3) {
              Object.assign(unitNames, { 368: '件', 369: '包' })
              Object.assign(unitPriceMap, { 368: price, 369: 1 })
            }
            const archiveUnitId = unitId + 100
            const archiveUnitNames = Object.fromEntries(
              Object.entries(unitNames).map(([key, value]) => [Number(key) + 100, value]),
            )
            const archiveUnitPrices = Object.fromEntries(
              Object.entries(unitPriceMap).map(([key, value]) => [Number(key) + 100, value]),
            )
            return [p.id, p.code, p.name, p.model, '箱', price,
              p.id === 2 ? 2 : 1, p.id === 2 ? 2 : 1, p.stock, p.auxiliary_unit, p.freight,
              unitId, JSON.stringify(unitNames), JSON.stringify(unitPriceMap), p.id,
              archiveUnitId, JSON.stringify(archiveUnitNames), JSON.stringify(archiveUnitPrices)]
          })
        return reply(200, table(['product_id', 'product_code', 'product_name', 'product_model', 'unit', 'price',
          'minimum_quantity', 'quantity_multiple', 'stock', 'auxiliary_unit', 'freight',
          'unitjb', 'units', 'unitPrices', 'ord',
          'archive_unit_id', 'archive_units', 'archive_unit_prices'], rows, filters))
      }
      if (path === paths.shipmentList) {
        const id = integer(filters.get('ord'))
        if (filters.get('datatype') !== 'contract' || !id) {
          return reply(200, { header: { status: 1, message: 'Expected a contract lookup' } })
        }
        // 合同内部 ID 由 mock 按新增顺序分配，发货夹具跟随实际合同存在性，不再绑定 9001。
        const exists = [...contracts.values()].some(contract => contract.id === id)
        const rows = exists ? [[id * 2, 'MOCK-SHIP-' + id, '2026-12-02 08:00:00']] : []
        return reply(200, table(['shipment_id', 'shipment_number', 'actual_date'], rows, filters))
      }
      if (path === paths.shipmentLines) {
        const id = integer(filters.get('ord'))
        // 发货单 ID = 合同 ID × 2。禾川商贸（模拟）的合同返回归属行 + 一行错配样本，
        // 其他客户的合同只返回错配样本，用于覆盖「发货行不属于该合同」的异常分支。
        const contract = [...contracts.values()].find(item => item.id === Math.floor(id / 2))
        const rows = contract?.customer?.includes('禾川') ? [
          [1, contract.id, 'DEMO-001', '荞麦窝窝头', '箱', '2.500000'],
          [2, contract.id + 1, 'DEMO-002', '其他合同商品', '箱', '1.000000'],
        ] : [[3, (contract?.id ?? Math.floor(id / 2)) + 1, 'DEMO-002', '错配样本', '箱', '1.000000']]
        return reply(200, table(['line_id', 'contract_id', 'product_code', 'product_name', 'unit', 'quantity'], rows, filters))
      }
      const number = text(filters.get('htbh'))
      const titleFilter = text(filters.get('title'))
      const scoped = filters.get('datatype') === 'tel' && !ignoreContractCustomer
      const rows = [...contracts.values()].filter(c =>
        (!scoped || c.customerKey > 0 && c.customerKey === integer(filters.get('ord'))) && c.title.includes(titleFilter) &&
        c.number.includes(number) && matches(search, c.number, c.customer, c.title))
        .map(c => [c.id, c.number, c.customer, c.title])
      // 智邦移动端限制每页 20 条，空表没有列定义。
      const result = table(rows.length ? ['ord', 'htbh', 'CompanyName', 'Title'] : [], rows,
        new Map(filters).set('pagesize', '20'))
      result.body.source.table.page.pagecount = Math.ceil(rows.length / 20)
      return reply(200, result)
    }

    if (!sessions.has(token)) return reply(200, { Code: 400, Msg: 'Invalid mock ZBAPI-Token' })
    if (path === paths.contractAdd) {
      lastContractAdd = body
      counters.addCount += 1
      const number = text(body.HTId)
      const customer = text(body.CompanyName)
      const title = text(body.Title)
      const remark = body.Remark ?? ''
      const validDate = value => /^\d{4}-\d{2}-\d{2}$/.test(text(value))
      const freightCents = body.Extras === undefined ? 0 : Math.round(body.Extras * 100)
      if (items.some(line => !record(line) || ![0, 1, 3, 6, 9, 13].includes(line.TaxRate) || line.IsTax !== 1)) {
        return reply(200, { Code: 4001, Msg: '合同明细税率和是否含税为必填项' })
      }
      if (!number || [...number].length > 50 || !customer || !title ||
          !validDate(body.SignDate) || !validDate(body.BeginDate) ||
          !text(body.SortName) || !text(body.StatusName) || !text(body.Currency) ||
          ![0, 1, 3, 4, 5, 6].includes(body.PaymentStatus) || ![1, 2].includes(body.PaybackMode) ||
          ![1, 2, 3, 4, 5].includes(body.InvoiceStatus) || ![0, 1, 2].includes(body.InvoiceMode) ||
          (contractListJsonText && typeof body.contractList !== 'string') ||
          (body.Extras !== undefined && (typeof body.Extras !== 'number' || !Number.isSafeInteger(freightCents) || freightCents < 0)) ||
          typeof remark !== 'string' || remark.length > 200 ||
          !items.length || items.length > 200 || !items.every(validLine)) {
        return reply(200, { Code: 300, Msg: 'Invalid mock contract fields or lines' })
      }
      if (contracts.has(number)) return reply(200, { Code: 300, Msg: 'Duplicate contract number' })
      // 实测原点智邦 OpenAPI 对明细行自定义字段（sysIcusIInheritIdIidI*）与 IsGift
      // 静默忽略：返回成功但合同详情里这些键全为空。mock 复刻同一行为。
      // 明细行 ID 由 mock 分配：老版修改页保存按 Id 回写业务类型，OpenAPI 详情也按 Id 返回。
      items = items.map(line => ({
        ...Object.fromEntries(Object.entries(line)
          .filter(([key]) => !key.startsWith('sysIcusIInheritIdIidI') && key !== 'IsGift')),
        ...(remark.includes('MOCK-ZERO-AUX') ? { AssistUnit: 0, AssistNum: '0.000000000000' } : {}),
        Id: nextLineId++,
        detail: { ...(nativeDetailFields ? Object.fromEntries(Object.entries(line).filter(([key]) => /^sysIcusIInheritIdIidI\d+$/.test(key) && !key.endsWith('4637'))) : {}), ...(pendingDetail ?? {}),
          ...(remark.includes('MOCK-EXISTING-4103') ? { sysIcusIInheritIdIidI4103: '99.99' } : {}),
          ...(remark.includes('MOCK-ZERO-4103') ? { sysIcusIInheritIdIidI4103: '0.00' } : {}) },
      }))
      // 实测合同头 506_0（业务类型）写入同样被静默忽略：详情不回写，mock 直接丢弃。
      const policy = Object.fromEntries(Object.keys(body)
        .filter(key => key.startsWith('!B__SysCusmf_') && key !== mockContractFields.businessType)
        .map(key => [key, body[key]]))
      const headerFields = Object.fromEntries(Object.entries(body)
        .filter(([key]) => !['HTId', 'Title', 'CompanyName', 'DeliveryAddress', 'DeliveryWay', 'Remark',
          'contractList', 'SignDate', 'BeginDate', 'SortName', 'StatusName', 'Currency',
          'PaymentStatus', 'PaybackMode', 'CKAccModel', 'InvoiceStatus', 'InvoiceMode', 'AutoCreateType'].includes(key)
          && !key.startsWith('!B__SysCusmf_')))
      const owners = customers.filter(entry => entry.name === customer)
      const customerKey = owners.length === 1 ? owners[0].id : null
      contracts.set(number, { id: nextId++, number, customer, customerKey, title, items, policy, headerFields,
        remark,
        invoiceMode: body.InvoiceMode,
        deliveryAddress: text(body.DeliveryAddress), deliveryWay: text(body.DeliveryWay) })
      return reply(200, { Code: 200, Msg: 'Mock contract stored' })
    }

    const contract = [...contracts.values()].find(item => item.id === integer(body.ord))
    if (!contract) return reply(200, { Code: 300, Msg: 'Mock contract not found' })
    return reply(200, { Code: 200, Msg: 'OK', Data: detailData(contract) })
  }
  // e2e 测试钩子：返回最后一次 contract/add 收到的原始报文。
  handle.lastContractAdd = () => lastContractAdd
  handle.contractFlow = number => contractFlow.get(String(number)) ?? []
  handle.beforeSave = () => beforeSave
  handle.lastDetailSave = () => lastDetailSave
  // e2e 测试钩子：预置后续新增合同的服务端人工明细列值（如人工 4637），
  // 用于核对 Bridge 补写其他列时网关表单与详情是否原样保留。
  handle.setPendingDetail = changes => { pendingDetail = changes && Object.keys(changes).length ? { ...changes } : null }
  // e2e 测试钩子：累计调用计数（add/明细补写/详情回读），负例做差断言零写入。
  handle.counters = () => ({ ...counters })
  // e2e 测试钩子：布防「丢弃下一次 contract/add 响应」（确定观测点需在补写前
  // 截获未补写详情；全量运行时首笔断开已被前序用例消费，靠启动时的 env 无法
  // 在观测前布防）。布防后下一次成功 add 响应被断开并延迟回查一行。
  handle.setDropNextAdd = value => { dropNextAdd = value === true }
  handle.consumeDropNextAdd = () => {
    const armed = dropNextAdd
    dropNextAdd = false
    return armed
  }
  handle.setDelayNextList = value => { delayNextList = value === true }
  handle.consumeDelayNextList = () => {
    const armed = delayNextList
    delayNextList = false
    return armed
  }
  handle.setTimeoutNextList = value => { timeoutNextList = value === true }
  handle.consumeTimeoutNextList = () => {
    const armed = timeoutNextList
    timeoutNextList = false
    return armed
  }
  // 页面结构变化模式开关：给三层 e2e 制造 Bridge 502 / 开单侧降级。
  handle.setAddPageBroken = value => { addPageIsBroken = value === true }
  handle.addPageBroken = () => addPageIsBroken
  handle.mutateContractPrice = (number, price) => {
    const contract = contracts.get(number)
    if (!contract || !contract.items.length || !Number.isFinite(price) || price < 0) return false
    contract.items[0] = { ...contract.items[0], Price: price }
    return true
  }
  // e2e 测试钩子：切换合同详情为升级后的真实回读形状。
  handle.setUpgradeDetailShape = value => { upgradeDetailIsOn = value === true }
  handle.upgradeDetailShape = () => upgradeDetailIsOn
  return handle
}

function serve() {
  const port = integer(process.env.MOCK_ZHIBANG_PORT ?? 3095)
  if (port === null || port > 65535) throw new Error('MOCK_ZHIBANG_PORT must be in 0..65535')
  const mock = createMock({ user: process.env.MOCK_ZHIBANG_USER, password: process.env.MOCK_ZHIBANG_PASSWORD,
    contractListJsonText: process.env.MOCK_ZHIBANG_CONTRACT_JSON_TEXT === '1',
    addPageBroken: process.env.MOCK_ZHIBANG_ADD_PAGE_BROKEN === '1',
    upgradeDetailShape: process.env.MOCK_ZHIBANG_UPGRADE_DETAIL_SHAPE === '1',
    nativeDetailFields: process.env.MOCK_ZHIBANG_NATIVE_DETAIL_FIELDS === '1' })
  if (process.env.MOCK_ZHIBANG_DROP_ADD_RESPONSE_ONCE === '1') mock.setDropNextAdd(true)
  let delayedContractNumber = null
  let timeoutListContractNumber = null
  const server = createServer(async (req, res) => {
    const chunks = []
    let bytes = 0
    let invalid
    try {
      for await (const chunk of req) {
        bytes += chunk.length
        if (bytes <= 256 * 1024) chunks.push(chunk)
        else invalid = 413
      }
    } catch {
      if (!res.destroyed) res.end()
      return
    }
    const url = new URL(req.url, 'http://localhost')
    let body = {}
    if (!invalid && req.method === 'POST') {
      const text = Buffer.concat(chunks).toString('utf8')
      const contentType = String(req.headers['content-type'] ?? '')
      if (contentType.includes('application/x-www-form-urlencoded')) {
        body = decodeWebForm(text) ?? Object.fromEntries(new URLSearchParams(text))
      } else {
        try {
          body = JSON.parse(text)
          if (!record(body)) throw new Error('Expected object')
        } catch { invalid = 400; body = {} }
      }
    }
    // e2e 测试钩子：直接查最后一次 contract/add 的原始报文。mock 会静默丢弃
    // 明细自定义列，所以「add 报文里没有桥接列」只能靠这份记录断言。
    if (req.method === 'GET' && url.pathname === '/__test/last-contract-add') {
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ body: mock.lastContractAdd() }))
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/contract-flow') {
      const number = url.searchParams.get('number') ?? ''
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ flow: mock.contractFlow(number).map(({ step, status }) => ({ step, status })) }))
      return
    }
    // e2e 测试钩子：切换合同新增页失败模式（无 PageInitParams），用于 Bridge 502
    // 与开单侧降级用例；GET 不带 on 时只读当前状态。
    if (req.method === 'GET' && url.pathname === '/__test/last-detail-save') {
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ rows: mock.lastDetailSave(), before: mock.beforeSave() }))
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/preset-detail') {
      const column = url.searchParams.get('column') ?? ''
      mock.setPendingDetail(column ? { [column]: url.searchParams.get('value') ?? '' } : null)
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ ok: true }))
      return
    }
    // e2e 测试钩子：累计调用计数。最后一次报文/行数只能看到最近值，
    // 负例用例改对计数做差：首次+重试累计 add、累计 Bridge 补写。
    if (req.method === 'GET' && url.pathname === '/__test/counters') {
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify(mock.counters()))
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/contract-claim') {
      const orderId = url.searchParams.get('order_id') ?? ''
      const dbPath = process.env.MOCK_TEST_SALES_DB_PATH
      if (!dbPath || !orderId) {
        res.writeHead(400, { 'Content-Type': 'application/json; charset=utf-8' })
        res.end(JSON.stringify({ error: 'order_id and isolated sales DB are required' }))
        return
      }
      const db = new DatabaseSync(dbPath, { readOnly: true })
      try {
        const row = db.prepare(`SELECT c.stage,c.conflict_reason,c.add_evidence,c.confirmed_ord,c.observed_ord,c.detail_attempt,c.sticky,
          json_extract(h.detail_json,'$.Outcome.state') AS add_outcome_state,
          json_extract(h.detail_json,'$.Outcome.transport_outcome') AS add_transport_outcome,
          json_extract(h.detail_json,'$.Outcome.http_status') AS add_http_status,
          CASE WHEN json_extract(h.detail_json,'$.Outcome.transport_outcome')<>'ok' THEN 'add_unconfirmed'
            ELSE 'other' END AS add_outcome_class
          FROM contract_claims c LEFT JOIN contract_claim_history h ON h.order_id=c.order_id
            AND h.reason='outcome' AND json_extract(h.detail_json,'$.Kind')='add'
          WHERE c.order_id=? ORDER BY h.revision DESC LIMIT 1`).get(orderId)
        res.writeHead(row ? 200 : 404, { 'Content-Type': 'application/json; charset=utf-8' })
        res.end(JSON.stringify(row ?? { error: 'claim not found' }))
      } finally { db.close() }
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/contract-ledger') {
      const orderId = url.searchParams.get('order_id') ?? ''
      const dbPath = process.env.MOCK_TEST_SALES_DB_PATH
      if (!dbPath || !orderId) {
        res.writeHead(400, { 'Content-Type': 'application/json; charset=utf-8' })
        res.end(JSON.stringify({ error: 'order_id and isolated sales DB are required' }))
        return
      }
      const db = new DatabaseSync(dbPath, { readOnly: true })
      try {
        const writes = db.prepare(`SELECT kind,attempt,state,http_status,transport_outcome FROM contract_write_ledger
          WHERE order_id=? ORDER BY CASE kind WHEN 'add' THEN 1 WHEN 'detail_post' THEN 2 ELSE 3 END,attempt`).all(orderId)
        const outcomes = db.prepare(`SELECT json_extract(detail_json,'$.Kind') AS kind,
          json_extract(detail_json,'$.Outcome.state') AS state,
          json_extract(detail_json,'$.Outcome.http_status') AS http_status
          FROM contract_claim_history WHERE order_id=? AND reason='outcome'
          ORDER BY revision`).all(orderId)
        const events = db.prepare(`SELECT action FROM order_events WHERE order_id=? AND action IN ('approved','returned') ORDER BY id`).all(orderId)
        const claim = db.prepare('SELECT stage,confirmed_ord,observed_ord,conflict_reason FROM contract_claims WHERE order_id=?').get(orderId)
        const linked = db.prepare('SELECT zhibang_id FROM contract_exports WHERE order_id=?').get(orderId)
        res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
        res.end(JSON.stringify({ writes, outcomes, events, claim, linked }))
      } finally { db.close() }
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/drop-next-add') {
      const on = url.searchParams.get('on')
      if (on !== null) mock.setDropNextAdd(on === '1' || on === 'true')
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ armed: on !== null }))
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/delay-next-list') {
      const on = url.searchParams.get('on')
      if (on !== null) mock.setDelayNextList(on === '1' || on === 'true')
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ armed: on !== null }))
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/timeout-next-list') {
      const on = url.searchParams.get('on')
      if (on !== null) mock.setTimeoutNextList(on === '1' || on === 'true')
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ armed: on !== null }))
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/add-page-broken') {
      const on = url.searchParams.get('on')
      if (on !== null) mock.setAddPageBroken(on === '1' || on === 'true')
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ broken: mock.addPageBroken() }))
      return
    }
    // e2e 测试钩子：切换合同详情为智邦升级后的真实回读形状
    //（无 productUnitName、Unit 是单位 ID、UnitName 是单位名称）。
    if (req.method === 'GET' && url.pathname === '/__test/upgrade-detail-shape') {
      const on = url.searchParams.get('on')
      if (on !== null) mock.setUpgradeDetailShape(on === '1' || on === 'true')
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ upgraded: mock.upgradeDetailShape() }))
      return
    }
    if (req.method === 'GET' && url.pathname === '/__test/mutate-contract-price') {
      const number = url.searchParams.get('htbh') ?? ''
      const price = Number(url.searchParams.get('price'))
      const mutated = mock.mutateContractPrice(number, price)
      res.writeHead(mutated ? 200 : 404, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ mutated }))
      return
    }
    const result = mock({
      method: req.method, path: url.pathname,
      headers: req.headers, body, invalid, query: url.searchParams,
    })
    if (req.url === paths.contractAdd && result.body.Code === 200 && mock.consumeDropNextAdd()) {
      delayedContractNumber = body.HTId
      res.destroy()
      return
    }
    if (req.url === paths.contractAdd && result.body.Code === 200 && mock.consumeDelayNextList()) {
      delayedContractNumber = body.HTId
    }
    if (req.url === paths.contractAdd && result.body.Code === 200 && mock.consumeTimeoutNextList()) {
      timeoutListContractNumber = body.HTId
    }
    if (timeoutListContractNumber && req.url === paths.contractList &&
        legacyFilters(body.datas).get('htbh') === timeoutListContractNumber) {
      timeoutListContractNumber = null
      res.writeHead(504, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ error: 'simulated list timeout' }))
      return
    }
    if (delayedContractNumber && req.url === paths.contractList &&
        legacyFilters(body.datas).get('htbh') === delayedContractNumber && result.body.body?.source?.table) {
      delayedContractNumber = null
      result.body.body.source.table.rows = []
      result.body.body.source.table.cols = []
      result.body.body.source.table.page.recordcount = 0
      result.body.body.source.table.page.pagecount = 0
    }
    if (result.raw !== undefined) {
      res.writeHead(result.status, {
        'Content-Type': result.contentType ?? 'text/html; charset=utf-8', ...(result.headers ?? {}),
      })
      res.end(result.raw)
      return
    }
    res.writeHead(result.status, {
      'Content-Type': 'application/json; charset=utf-8', ...(result.headers ?? {}),
    })
    res.end(JSON.stringify(result.body))
  }).listen(port, '127.0.0.1', () => console.log('Mock Zhibang: http://127.0.0.1:' + server.address().port))
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) serve()
