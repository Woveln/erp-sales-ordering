import { randomUUID } from 'node:crypto'
import { createServer } from 'node:http'
import { pathToFileURL } from 'node:url'

export const paths = {
  login: '/webapi/v3/ov1/login',
  customers: '/sysa/mobilephone/salesmanage/custom/list.asp',
  products: '/sysa/mobilephone/salesmanage/product/billlist.asp',
  contractAdd: '/webapi/v3/sale/contract/add',
  contractList: '/sysa/mobilephone/salesmanage/contract/billlist.asp',
  contractDetail: '/webapi/v3/sales/contract/detail',
  shipmentList: '/sysa/mobilephone/storemanage/sent/list.asp',
  shipmentLines: '/sysa/mobilephone/storemanage/sent/moresendlist.asp',
}

export const mockContractFields = {
  rebateAmount: '!B__SysCusmf_0_11001_9001_0',
  giftSummary: '!B__SysCusmf_0_11001_9002_0',
  freightAmount: '!B__SysCusmf_0_11001_9003_0',
  freightMode: '!B__SysCusmf_0_11001_9004_0',
  // 生产实例 OpenAPI 对合同头 506_0（业务类型）静默忽略：写入返回 200 但详情不回写，
  // mock 同样不保存不回显，常量仅保留供告警路径断言使用。
  businessType: '!B__SysCusmf_0_11001_506_0',
}

const customers = [
  { id: 1, code: 'C001', name: '禾川商贸（模拟）', address: '苏州模拟收货点', category: '经销商' },
  { id: 2, code: 'C002', name: '南浦食品（模拟）', address: '上海模拟收货点', category: '零售客户' },
]

const products = [
  { id: 1, code: 'DEMO-001', name: '荞麦窝窝头', model: '原味', price: 98, freight: 1.25, stock: 120, auxiliary_unit: '袋', unit_id: 7 },
  { id: 2, code: 'DEMO-002', name: '红糖馒头', model: '红糖', price: 86, freight: 5, stock: 80, auxiliary_unit: '袋', unit_id: 8 },
  { id: 3, code: 'DEMO-003', name: '杂粮发糕', model: '杂粮', price: 112, freight: 1.01, stock: 45, auxiliary_unit: '块', unit_id: 9 },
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
    Number.isSafeInteger(line.Num) && line.Num > 0 && Number.isFinite(line.Price) && line.Price >= 0
}

export function createMock({ user = 'mock', password = 'mock-password', log = console.log,
  contractListJsonText = false } = {}) {
  const sessions = new Set()
  const contracts = new Map()
  let nextId = 1

  function handle({ method, path, headers = {}, body = {}, invalid }) {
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
    if (path === paths.contractDetail) request = { id: integer(body.ord) }
    if ([paths.shipmentList, paths.shipmentLines].includes(path)) {
      request = { datatype: filters.get('datatype'), ord: integer(filters.get('ord')) }
    }
    function reply(status, output) {
      const response = { status, body: output }
      log(JSON.stringify({
        time: new Date().toISOString(), method, path, status,
        code: output.Code ?? output.header?.status,
        message: output.Msg ?? output.header?.message,
        request,
      }))
      return response
    }

    if (path === '/health' && method === 'GET') return reply(200, { status: 'ok', service: 'zhibang-mock' })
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
          (!id || id === c.id) && matches(search, c.id, c.code, c.name)).map(c => [c.id, c.name, c.address, c.category, c.code])
        return reply(200, table(['customer_id', 'customer_name', 'address', 'customer_category', 'customer_code'], rows, filters))
      }
      if (path === paths.products) {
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
            const unitNames = p.id === 1 ? { [unitId]: '箱', 6: '件' } : { [unitId]: '箱' }
            const unitPriceMap = p.id === 1 ? { [unitId]: price, 6: 9.2 } : { [unitId]: price }
            return [p.id, p.code, p.name, p.model, '箱', price,
              p.id === 2 ? 2 : 1, p.id === 2 ? 2 : 1, p.stock, p.auxiliary_unit, p.freight,
              unitId, JSON.stringify(unitNames), JSON.stringify(unitPriceMap)]
          })
        return reply(200, table(['product_id', 'product_code', 'product_name', 'product_model', 'unit', 'price',
          'minimum_quantity', 'quantity_multiple', 'stock', 'auxiliary_unit', 'freight',
          'unitjb', 'units', 'unitPrices'], rows, filters))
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
      const rows = [...contracts.values()].filter(c =>
        c.number.includes(number) && matches(search, c.number, c.customer, c.title))
        .map(c => [c.id, c.number, c.customer, c.title])
      return reply(200, table(['ord', 'htbh', 'CompanyName', 'Title'], rows, filters))
    }

    if (!sessions.has(token)) return reply(200, { Code: 400, Msg: 'Invalid mock ZBAPI-Token' })
    if (path === paths.contractAdd) {
      const number = text(body.HTId)
      const customer = text(body.CompanyName)
      const title = text(body.Title)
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
          !items.length || items.length > 200 || !items.every(validLine)) {
        return reply(200, { Code: 300, Msg: 'Invalid mock contract fields or lines' })
      }
      if (contracts.has(number)) return reply(200, { Code: 300, Msg: 'Duplicate contract number' })
      // 实测原点智邦 OpenAPI 对明细行自定义字段（sysIcusIInheritIdIidI*）与 IsGift
      // 静默忽略：返回成功但合同详情里这些键全为空。mock 复刻同一行为。
      items = items.map(line => Object.fromEntries(Object.entries(line)
        .filter(([key]) => !key.startsWith('sysIcusIInheritIdIidI') && key !== 'IsGift')))
      // 实测合同头 506_0（业务类型）写入同样被静默忽略：详情不回写，mock 直接丢弃。
      const policy = Object.fromEntries(Object.keys(body)
        .filter(key => key.startsWith('!B__SysCusmf_') && key !== mockContractFields.businessType)
        .map(key => [key, body[key]]))
      const headerFields = Object.fromEntries(Object.entries(body)
        .filter(([key]) => !['HTId', 'Title', 'CompanyName', 'DeliveryAddress', 'DeliveryWay', 'Remark',
          'contractList', 'SignDate', 'BeginDate', 'SortName', 'StatusName', 'Currency',
          'PaymentStatus', 'PaybackMode', 'CKAccModel', 'InvoiceStatus', 'InvoiceMode', 'AutoCreateType'].includes(key)
          && !key.startsWith('!B__SysCusmf_')))
      contracts.set(number, { id: nextId++, number, customer, title, items, policy, headerFields,
        remark: text(body.Remark),
        invoiceMode: body.InvoiceMode,
        deliveryAddress: text(body.DeliveryAddress), deliveryWay: text(body.DeliveryWay) })
      return reply(200, { Code: 200, Msg: 'Mock contract stored' })
    }

    const contract = [...contracts.values()].find(item => item.id === integer(body.ord))
    if (!contract) return reply(200, { Code: 300, Msg: 'Mock contract not found' })
    return reply(200, {
      Code: 200, Msg: 'OK', Data: {
        Htid: contract.number, Title: contract.title, CompanyName: contract.customer,
        Money1: contract.items.reduce((sum, line) => sum + Math.round(line.Price * 100) * line.Num -
          Math.round(line.Concessions * 100), 0) / 100,
        Intro4: contract.deliveryAddress, Intro5: contract.deliveryWay,
        Intro2: contract.remark,
        InvoiceMode: String(contract.invoiceMode),
        ...contract.policy, ...contract.headerFields,
        contractlist: contract.items.map(({ InvoiceTypeName, ProductType, Points, Concessions, ...line }) => ({
          ...line,
          InvoiceType: InvoiceTypeName, Type1: ProductType,
          Title: line.ProductName, Order1: line.ProductCode, Unit: line.productUnitName, num1: line.Num,
          priceAfterTax: line.Price, concessions: String(Concessions),
          ...(Points === undefined ? {} : { Jf: String(Points) }),
          taxRate: line.TaxRate, isTax: line.IsTax,
          IsGift: [true, 1, '1', '是'].includes(line.IsGift) ? '是' : '否', Intro: line.Intro ?? '',
        })).map(line => ({ ...line,
          // 生产实测：明细自定义字段键为 sysIcusIInheritIdIidI<id>，contract/add 静默忽略后
          // 详情固定返回空字符串；IsGift 为内置键，固定「否」。
          sysIcusIInheritIdIidI4088: '',
          sysIcusIInheritIdIidI4089: '',
          sysIcusIInheritIdIidI4090: '',
          sysIcusIInheritIdIidI4091: '',
          sysIcusIInheritIdIidI4092: '',
          sysIcusIInheritIdIidI4093: '',
          sysIcusIInheritIdIidI4023: '',
          sysIcusIInheritIdIidI4102: '',
          sysIcusIInheritIdIidI4103: '', IsGift: '否' })),
      },
    })
  }
  return handle
}

function serve() {
  const port = integer(process.env.MOCK_ZHIBANG_PORT ?? 3095)
  if (port === null || port > 65535) throw new Error('MOCK_ZHIBANG_PORT must be in 0..65535')
  const mock = createMock({ user: process.env.MOCK_ZHIBANG_USER, password: process.env.MOCK_ZHIBANG_PASSWORD,
    contractListJsonText: process.env.MOCK_ZHIBANG_CONTRACT_JSON_TEXT === '1' })
  let dropAddResponse = process.env.MOCK_ZHIBANG_DROP_ADD_RESPONSE_ONCE === '1'
  let delayedContractNumber = null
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
    let body = {}
    if (!invalid && req.method === 'POST') {
      try {
        body = JSON.parse(Buffer.concat(chunks).toString('utf8'))
        if (!record(body)) throw new Error('Expected object')
      } catch { invalid = 400; body = {} }
    }
    const result = mock({
      method: req.method, path: new URL(req.url, 'http://localhost').pathname,
      headers: req.headers, body, invalid,
    })
    if (dropAddResponse && req.url === paths.contractAdd && result.body.Code === 200) {
      dropAddResponse = false
      delayedContractNumber = body.HTId
      res.destroy()
      return
    }
    if (delayedContractNumber && req.url === paths.contractList &&
        legacyFilters(body.datas).get('htbh') === delayedContractNumber && result.body.body?.source?.table) {
      delayedContractNumber = null
      result.body.body.source.table.rows = []
      result.body.body.source.table.cols = []
      result.body.body.source.table.page.recordcount = 0
    }
    res.writeHead(result.status, { 'Content-Type': 'application/json; charset=utf-8' })
    res.end(JSON.stringify(result.body))
  }).listen(port, '127.0.0.1', () => console.log('Mock Zhibang: http://127.0.0.1:' + server.address().port))
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) serve()
