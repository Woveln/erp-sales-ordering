import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createMock, mockContractFields, paths } from './zhibang.mjs'

test('mock logs requests without credentials and models catalog, contracts and duplicates', () => {
  const logs = []
  const handle = createMock({ log: entry => logs.push(JSON.parse(entry)), contractListJsonText: true })
  const post = (path, body, headers) => handle({ path, body, headers, method: 'POST' })
  const fields = values => Object.entries(values).map(([id, val]) => ({ id, val }))

  assert.equal(post(paths.customers, { cmdkey: 'refresh' }).status, 401)
  const login = post(paths.login, {
    datas: fields({ user: 'txt:mock', password: 'txt:mock-password', serialnum: 'txt:testserial' }),
  })
  assert.equal(login.body.header.status, 0)
  const session = login.body.header.session
  const list = (path, filters) => post(path, { session, cmdkey: 'refresh', datas: fields(filters) })
  assert.deepEqual(list(paths.customers, { telord: '2' }).body.body.source.table.rows.map(r => r[0]), [2])
  assert.equal(list(paths.products, { company: '1', ords: '1' }).body.body.source.table.rows[0][5], 92)
  assert.equal(list(paths.products, { company: '2', ords: '1' }).body.body.source.table.rows[0][5], 98)
  assert.equal(list(paths.products, { searchKey: '发糕' }).body.body.source.table.page.recordcount, 1)

  const row = { ProductCode: 'DEMO-001', ProductName: '荞麦窝窝头', productUnitName: '箱',
    InvoiceTypeName: '增值税专用发票', Discount: 1, Concessions: 0, TaxRate: 13, IsTax: 1 }
  const contract = { HTId: 'MOCK-01', Title: '模拟合同', CompanyName: '禾川商贸（模拟）',
    SignDate: '2026-12-01', BeginDate: '2026-12-01', Currency: '人民币', SortName: '产品销售', StatusName: '生效执行中',
    PaymentStatus: 1, PaybackMode: 1, InvoiceStatus: 2, InvoiceMode: 0,
    [mockContractFields.rebateAmount]: 18.4,
    [mockContractFields.giftSummary]: '搭赠 1 行，数量及政策见赠品明细',
    [mockContractFields.freightAmount]: 19.52,
    contractList: [{ ...row, Num: 10, Price: 92 }, { ...row, Num: 2, Price: 0, Intro: '搭赠' }] }
  const headers = { 'zbapi-token': session }
  assert.equal(post(paths.contractAdd, contract).body.Code, 400)
  assert.equal(post(paths.contractAdd, contract, headers).body.Code, 300)
  contract.contractList = JSON.stringify(contract.contractList)
  const missingTax = JSON.parse(contract.contractList)
  delete missingTax[0].TaxRate
  assert.equal(post(paths.contractAdd, { ...contract, contractList: JSON.stringify(missingTax) }, headers).body.Code, 4001)
  const missingDiscount = JSON.parse(contract.contractList)
  delete missingDiscount[0].Discount
  assert.equal(post(paths.contractAdd, { ...contract, contractList: JSON.stringify(missingDiscount) }, headers).body.Code, 300)
  assert.equal(post(paths.contractAdd, contract, headers).body.Code, 200)
  assert.equal(post(paths.contractAdd, contract, headers).body.Code, 300)
  const listRow = list(paths.contractList, { htbh: 'MOCK-01' }).body.body.source.table.rows[0]
  for (const owner of [1, 2, 1, 2]) {
    const scoped = list(paths.contractList, { htbh: 'MOCK-0', pagesize: 50, pageindex: 1, datatype: 'tel', ord: owner })
    assert.deepEqual(scoped.body.body.source.table.rows, owner === 1 ? [listRow] : [])
  }
  const detail = post(paths.contractDetail, { ord: listRow[0] }, headers)
  assert.equal(detail.body.Data.Htid, 'MOCK-01')
  for (const field of Object.values(mockContractFields)) {
    assert.equal(detail.body.Data[field], contract[field])
  }
  assert.deepEqual(detail.body.Data.contractlist.map(line => line.num1), [10, 2])
  // 升级后的详情同时返回单位 ID/名称两列；Unit 保留旧值，UnitName 供默认配置回读。
  assert.equal(detail.body.Data.contractlist[0].Unit, '箱')
  assert.equal(detail.body.Data.contractlist[0].UnitName, '箱')
  assert.equal(detail.body.Data.contractlist[1].Intro, '搭赠')
  assert.equal(detail.body.Data.contractlist[0].sysIcusIInheritIdIidI4090, '')
  assert.equal(detail.body.Data.contractlist[1].IsGift, '否')
  // 实测：合同头 506_0（业务类型）写入同样被静默忽略——add 成功但详情不回写。
  const withHeaderType = { ...contract, HTId: 'MOCK-02', [mockContractFields.businessType]: '正常' }
  assert.equal(post(paths.contractAdd, withHeaderType, headers).body.Code, 200)
  const headerTypeDetail = post(paths.contractDetail,
    { ord: list(paths.contractList, { htbh: 'MOCK-02' }).body.body.source.table.rows[0][0] }, headers)
  assert.equal(headerTypeDetail.body.Data[mockContractFields.businessType], undefined)
  // 明细自定义字段与 IsGift 被 OpenAPI 静默忽略：上传值不回显。
  assert.equal(logs.find(log => log.path === paths.contractAdd && log.code === 200).request.items[1].quantity, 2)
  const logOutput = JSON.stringify(logs)
  assert(!logOutput.includes('mock-password'))
  assert(!logOutput.includes(session))
})

test('legacy contract modify page saves detail business type by row id', () => {
  const handle = createMock({ log: () => {} })
  const post = (path, body, headers) => handle({ path, body, headers, method: 'POST' })
  const fields = values => Object.entries(values).map(([id, val]) => ({ id, val }))

  const login = post(paths.login, {
    datas: fields({ user: 'txt:mock', password: 'txt:mock-password', serialnum: 'txt:testserial' }),
  })
  const session = login.body.header.session
  const headers = { 'zbapi-token': session }
  const row = { ProductCode: 'DEMO-001', ProductName: '荞麦窝窝头', productUnitName: '箱',
    InvoiceTypeName: '增值税专用发票', Discount: 1, Concessions: 0, TaxRate: 13, IsTax: 1 }
  post(paths.contractAdd, {
    HTId: 'MOCK-LEGACY', Title: '模拟合同', CompanyName: '禾川商贸（模拟）',
    SignDate: '2026-12-01', BeginDate: '2026-12-01', Currency: '人民币', SortName: '产品销售',
    StatusName: '生效执行中', PaymentStatus: 1, PaybackMode: 1, InvoiceStatus: 2, InvoiceMode: 0,
    contractList: JSON.stringify([{ ...row, Num: 10, Price: 92 }, { ...row, Num: 2, Price: 0 }]),
  }, headers)
  const list = post(paths.contractList, {
    session, cmdkey: 'refresh', datas: fields({ htbh: 'MOCK-LEGACY' }),
  })
  const ord = list.body.body.source.table.rows[0][0]
  const detail = post(paths.contractDetail, { ord }, headers).body.Data
  const lineIds = detail.contractlist.map(line => line.Id)
  assert.equal(detail.contractlist[0].sysIcusIInheritIdIidI4102, '')

  // UI 登录 → 打开修改页拿时间戳 → 提交老版 bill save。
  const webLogin = post(paths.webLogin, { usname: 'mock', password: 'mock-password', __msgid: 'DoLogin' })
  assert.equal(webLogin.body.result, 0)
  const checkin = post(paths.webCheckin, { sign: webLogin.body.message })
  assert.match(checkin.raw, /登录成功/)
  const cookie = checkin.headers['Set-Cookie'].split(';')[0]
  const page = handle({
    method: 'GET', path: paths.contractModify, headers: { cookie },
    query: new URLSearchParams({ view: 'Modify', ord: String(ord) }),
  })
  const timestamp = /"savetimestamp":"([^"]+)"/.exec(page.raw)[1]
  assert.match(page.raw, /window\.PageInitParams\[0\]=/)
  const sep = '\u0001\u0003'
  const rowSep = '\u0002\u0004'
  const names = ['id', 'sysIcusIInheritIdIidI4102']
  const table = names.join(sep) + rowSep +
    [[lineIds[0], '正常'], [lineIds[1], '赠送']].map(values => values.join(sep)).join(rowSep)
  const save = form => handle({
    method: 'POST', path: paths.contractModify, headers: { cookie }, body: form,
    query: new URLSearchParams({ view: 'Modify', ord: String(ord) }),
  })
  assert.match(save({
    __cmdtag: '__cmd_change', __msgid: 'SysBillSave', __billsavetimestamp: timestamp,
    b_f_sv_contractlist: table,
  }).raw, /保存成功/)
  const saved = post(paths.contractDetail, { ord }, headers).body.Data
  assert.deepEqual(saved.contractlist.map(line => line.sysIcusIInheritIdIidI4102), ['正常', '赠送'])

  // 同一时间戳重放：服务端判定重复提交。
  assert.match(save({
    __cmdtag: '__cmd_change', __msgid: 'SysBillSave', __billsavetimestamp: timestamp,
    b_f_sv_contractlist: table,
  }).raw, /重复提交/)
})

// 合同新增页（view=Add）：Bridge 从这里实时解析业务类型下拉，选项不能写死在开单侧。
test('contract add page exposes dropdown options and supports a broken-page mode', () => {
  const handle = createMock({ log: () => {} })
  const post = (path, body, headers) => handle({ path, body, headers, method: 'POST' })
  const webLogin = post(paths.webLogin, { usname: 'mock', password: 'mock-password', __msgid: 'DoLogin' })
  assert.equal(webLogin.body.result, 0)
  const checkin = post(paths.webCheckin, { sign: webLogin.body.message })
  const cookie = checkin.headers['Set-Cookie'].split(';')[0]
  const openAddPage = () => handle({
    method: 'GET', path: paths.contractAddPage, headers: { cookie },
    query: new URLSearchParams({ view: 'Add' }),
  })

  const page = openAddPage()
  assert.match(page.raw, /window\.PageInitParams\[0\]=/)
  const marker = 'window.PageInitParams[0]='
  const start = page.raw.indexOf(marker) + marker.length
  const parsed = JSON.parse(page.raw.slice(start, page.raw.indexOf(';</script>', start)))
  const business = parsed.contractlist.headers.find(row => row.dbname === 'sysIcusIInheritIdIidI4102')
  assert.deepEqual(business.source.options.map(option => [option.v, option.n]),
    [['正常', '正常'], ['赠送', '赠送'], ['样品', '样品'], ['促销', '促销'],
      ['客情关系', '客情关系'], ['补损', '补损'], ['市场活动', '市场活动'], ['展会样品', '展会样品']])
  const freightMode = parsed.groups[0].fields.find(row => row.dbname === '!B__SysCusmf_0_11001_3974_0')
  assert.equal(freightMode.source.options.length, 4)
  const policy = parsed.contractlist.headers.find(row => row.dbname === 'sysIcusIInheritIdIidI4089')
  // 优惠政策已改为单行文本，不再有下拉选项。
  assert.equal(policy.source, undefined)
  const policyColumn = parsed.groups[1].fields[0].source.columns
    .find(column => column.dbname === 'sysIcusIInheritIdIidI4089')
  assert.equal(policyColumn.uitype, 'text')
  assert.equal(policyColumn.source, undefined)

  // 页面结构变化：没有 PageInitParams，Bridge 应报 upstream_error / 502。
  handle.setAddPageBroken(true)
  const broken = openAddPage()
  assert.equal(broken.status, 200)
  assert.doesNotMatch(broken.raw, /PageInitParams/)
  handle.setAddPageBroken(false)
  assert.match(openAddPage().raw, /window\.PageInitParams\[0\]=/)
})

// 智邦升级后的真实回读形状：contract/detail 明细不再返回发送侧固定键
// productUnitName，Unit 是单位 ID，单位名称只在 UnitName。开关默认关闭，
// 不影响既有三层用例；专门夹具供升级态 e2e 使用。
test('upgraded contract detail shape drops productUnitName and uses unit ids', () => {
  const handle = createMock({ log: () => {}, upgradeDetailShape: true })
  const post = (path, body, headers) => handle({ path, body, headers, method: 'POST' })
  const fields = values => Object.entries(values).map(([id, val]) => ({ id, val }))
  const login = post(paths.login, {
    datas: fields({ user: 'txt:mock', password: 'txt:mock-password', serialnum: 'txt:upgraded' }),
  })
  const session = login.body.header.session
  const headers = { 'zbapi-token': session }
  const row = { ProductCode: 'DEMO-001', ProductName: '荞麦窝窝头', productUnitName: '箱',
    InvoiceTypeName: '增值税专用发票', Discount: 1, Concessions: 0, TaxRate: 13, IsTax: 1 }
  const contract = { HTId: 'MOCK-UP-01', Title: '升级形状合同', CompanyName: '禾川商贸（模拟）',
    SignDate: '2026-12-01', BeginDate: '2026-12-01', Currency: '人民币', SortName: '产品销售',
    StatusName: '生效执行中', PaymentStatus: 1, PaybackMode: 1, InvoiceStatus: 2, InvoiceMode: 0,
    contractList: [{ ...row, Num: 10, Price: 92 }, { ...row, Num: 2, Price: 0, Intro: '搭赠' }] }
  assert.equal(post(paths.contractAdd, contract, headers).body.Code, 200)
  const ord = post(paths.contractList, { session, cmdkey: 'refresh',
    datas: fields({ htbh: 'MOCK-UP-01' }) }).body.body.source.table.rows[0][0]
  const detail = post(paths.contractDetail, { ord }, headers).body.Data
  assert.deepEqual(detail.contractlist.map(line => line.Unit), ['358', '358'])
  assert.deepEqual(detail.contractlist.map(line => line.UnitName), ['箱', '箱'])
  // 升级态详情顺序与提交相反（提交为 Num 10、2，回读为 2、10）。
  assert.deepEqual(detail.contractlist.map(line => line.num1), [2, 10])
  assert(detail.contractlist.every(line => !Object.hasOwn(line, 'productUnitName')))
  // 关闭开关恢复默认夹具形状：Unit 和 UnitName 都是名称，productUnitName 仍在。
  handle.setUpgradeDetailShape(false)
  const legacy = post(paths.contractDetail, { ord }, headers).body.Data
  assert.equal(legacy.contractlist[0].Unit, '箱')
  assert.equal(legacy.contractlist[0].UnitName, '箱')
  assert.equal(legacy.contractlist[0].productUnitName, '箱')
  assert.equal(legacy.contractlist[0].num1, 10)
  assert.equal(handle.upgradeDetailShape(), false)
})
