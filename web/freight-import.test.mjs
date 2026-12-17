import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  canConfirmFreight, canPreviewImport, createFreightImportOperation, importLineNumber, importResultErrors, importResultText, importRowCustomer,
  importRowPrice, importRowProduct, importRowSkipNote, importRowSkipped, importSkipNote,
  importStatusClass, importStatusLabel, importSummaryText, FREIGHT_IMPORT_COLUMNS,
  isValidFreightHeader, isValidFreightPreview,
} from './src/freight-import.js'

import { createPolicyActionGuard } from './src/policy-editor-state.js'

test('独立运费导入严格核对 5 列表头、整数单价并拒绝旧单位字段', () => {
  assert.deepEqual(FREIGHT_IMPORT_COLUMNS, ['customer_code', 'customer_name', 'product_code', 'product_name', 'unit_price'])
  assert.equal(isValidFreightHeader('customer_code,customer_name,product_code,product_name,unit_price\r\nC1,,P1,,1.20\r\n'), true)
  assert.equal(isValidFreightHeader('\uFEFFcustomer_code,customer_name,product_code,product_name,unit_price\n'), true)
  for (const badHeader of [
    'customer_code,customer_name,product_code,product_name,unit_name,unit_price\n',
    'customer_name,customer_code,product_code,product_name,unit_price\n',
    'customer_code,product_code,unit_price\n',
    '',
  ]) assert.equal(isValidFreightHeader(badHeader), false)

  const preview = { preview_token: '预览', summary: { total: 1, error: 0 }, rows: [{ status: 'new', unit_price_cents: 120 }] }
  assert.equal(isValidFreightPreview(preview), true)
  assert.equal(canConfirmFreight(preview), true)
  assert.equal(isValidFreightPreview({ summary: { total: 1, error: 1 }, rows: [{ status: 'error', unit_price_cents: null }] }), true)
  for (const patch of [
    { preview_token: '' },
    { unit_id: null },
    { rows: [{ status: 'new' }] },
    { rows: [{ status: 'new', unit_price_cents: null }] },
    { rows: [{ status: 'new', unit_price_cents: '120' }] },
    { rows: [{ status: 'new', unit_price_cents: -1 }] },
    { rows: [{ status: 'new', unit_price_cents: 1000001 }] },
    { rows: [{ status: 'new', unit_price_cents: 120, unit_id: null }] },
    { rows: [{ status: 'new', unit_price_cents: 120, unit_id: 369 }] },
    { rows: [{ status: 'new', unit_price_cents: 120, unit_name: '包' }] },
    { rows: [{ status: 'new', unit_price_cents: 120, unit_name: null }] },
    { rows: [{ status: 'new', unit_name: '包' }] },
    { rows: [{ status: 'error', unit_price_cents: null }] },
    { summary: { total: 1, error: 1 } },
  ]) assert.equal(canConfirmFreight({ ...preview, ...patch }), false)
  assert.equal(isValidFreightPreview({ summary: { total: 1, error: 0 }, rows: [{ status: 'new', unit_name: '包' }] }), false)
  assert.equal(isValidFreightPreview({ summary: { total: 1, error: 1 }, rows: [{ status: 'error', unit_name: '包' }] }), false)
})
const deferred = () => { let resolve, reject; const promise = new Promise((yes, no) => { resolve = yes; reject = no }); return { promise, resolve, reject } }
const flush = async () => { for (let i = 0; i < 10; i++) await Promise.resolve() }

for (const route of ['initial preview', 'overwrite preview', 'confirmation']) test('P2-1 ' + route + ' holds page latch and prevents concurrent save/navigation', async () => {
  const guard = createPolicyActionGuard(), gate = deferred(), busy = []
  const operation = createFreightImportOperation({ canRun: () => true, beforeCommit: () => guard.guardPolicyAction('运费操作'),
    acquire: guard.acquire, onBusyChange: value => busy.push(value) })
  let requests = 0
  const phase = route === 'confirmation' ? 'importing' : 'previewing'
  const run = () => operation.run(phase, async () => { requests++; await gate.promise; return true })
  const a = run(), b = run()
  await flush()
  assert.equal(requests, 1); assert.equal(operation.isPending(), true)
  assert.equal(guard.getSnapshot().phase, phase)
  assert.equal(guard.acquire('saving'), null)
  assert.equal(await guard.guardPolicyAction('切换导入类型'), false)
  assert.equal(guard.canLeave('leave'), false)
  gate.resolve()
  assert.equal(await a, true); assert.equal(await b, false)
  assert.deepEqual(busy, [true, false]); assert.equal(operation.isPending(), false)
  assert.equal(guard.getSnapshot().phase, 'idle')
})

test('P2-1 preview refuses dirty cancellation, releases latch after failure and rechecks after guard await', async () => {
  let allowed = false, requests = 0, runnable = true
  const guard = createPolicyActionGuard({ confirmDiscard: () => allowed })
  guard.register('editor', { dirty: () => true, reload: async () => true })
  const operation = createFreightImportOperation({ canRun: () => runnable, beforeCommit: () => guard.guardPolicyAction('preview'),
    acquire: guard.acquire, onBusyChange: () => {} })
  assert.equal(await operation.run('previewing', () => requests++), false); assert.equal(requests, 0)
  allowed = true
  await assert.rejects(operation.run('previewing', async () => { throw new Error('preview failed') }), /preview failed/)
  assert.equal(guard.getSnapshot().phase, 'idle'); assert.equal(operation.isPending(), false)
  const gate = deferred()
  const afterAwait = createFreightImportOperation({ canRun: () => runnable, beforeCommit: () => gate.promise,
    acquire: guard.acquire, onBusyChange: () => {} })
  const pending = afterAwait.run('previewing', () => requests++)
  runnable = false; gate.resolve(true)
  assert.equal(await pending, false); assert.equal(requests, 0)
})

test('导入状态映射：五种状态各有中文标签与 badge 类，未知状态不崩', () => {
  const cases = [['new', '新增'], ['update', '更新'], ['unchanged', '无变化'], ['conflict', '冲突'], ['error', '错误']]
  for (const [status, label] of cases) {
    assert.equal(importStatusLabel(status), label)
    assert.equal(importStatusClass(status), 'badge freight-' + status)
  }
  assert.equal(importStatusLabel('weird'), '未知状态')
  assert.equal(importStatusClass(undefined), 'badge freight-unknown')
  assert.equal(importStatusLabel(undefined), '未知状态')
})

test('客户/商品名称缺失时用编号兜底，读到空白也算缺失', () => {
  assert.equal(importRowCustomer({ customer_code: 'KH001', customer_name: '禾川商贸（模拟）' }), '禾川商贸（模拟） · KH001')
  assert.equal(importRowCustomer({ customer_code: 'KH001', customer_name: null }), '未知客户（KH001）')
  assert.equal(importRowCustomer({ customer_code: 'KH001', customer_name: '   ' }), '未知客户（KH001）')
  assert.equal(importRowCustomer({}), '未知客户')
  assert.equal(importRowProduct({ product_code: 'DEMO-002', product_name: null }), '未知商品（DEMO-002）')
  // 名称与编号都在时两者一起展示，只填名称的导入行也能看到对应编号。
  assert.equal(importRowProduct({ product_code: 'DEMO-001', product_name: '荞麦窝窝头' }), '荞麦窝窝头 · DEMO-001')
  assert.equal(importRowProduct({ product_code: '' }), '未知商品')
})

test('单价按整数分展示，缺值显示破折号而不是 0.00', () => {
  assert.equal(importRowPrice(125), '¥1.25')
  assert.equal(importRowPrice(0), '¥0.00')
  assert.equal(importRowPrice(123456), '¥1234.56')
  assert.equal(importRowPrice(null), '—')
  assert.equal(importRowPrice(undefined), '—')
  assert.equal(importRowPrice(Number.NaN), '—')
})

test('行号来自后端 line 字段，缺省显示破折号', () => {
  assert.equal(importLineNumber({ line: 3 }), '第 3 行')
  assert.equal(importLineNumber({ line: 0 }), '—')
  assert.equal(importLineNumber({}), '—')
})

test('预览摘要把五种状态的计数都列出来', () => {
  const text = importSummaryText({ total: 10, new: 3, update: 2, unchanged: 1, conflict: 3, error: 1 })
  assert.equal(text, '共 10 行：新增 3、更新 2、无变化 1、冲突 3、错误 1')
  assert.equal(importSummaryText(null), '')
})

test('未勾选覆盖时提示冲突行会跳过，勾选后提示会覆盖', () => {
  assert.match(importSkipNote(false, { conflict: 2 }), /会被跳过/)
  assert.match(importSkipNote(false, { conflict: 2 }), /冲突的 2 行/)
  assert.match(importSkipNote(true, { conflict: 1, update: 1 }), /1 行会覆盖/)
  // 勾选后重算的预览把冲突行算成「更新」，文案必须跟着更新数走。
  assert.match(importSkipNote(true, { conflict: 0, update: 2 }), /2 行会覆盖/)
  assert.match(importSkipNote(true, { conflict: 0, update: 0 }), /有冲突的行会被覆盖/)
  assert.match(importSkipNote(false, { conflict: 0 }), /有冲突的行会被跳过/)
  assert.equal(importRowSkipNote(), '未勾选覆盖，确认时会跳过')
  assert.equal(importRowSkipped({ status: 'conflict' }, false), true)
  assert.equal(importRowSkipped({ status: 'conflict' }, true), false)
  assert.equal(importRowSkipped({ status: 'new' }, false), false)
})

test('确认结果摘要与错误清单', () => {
  assert.equal(importResultText({ created: 3, updated: 2, skipped: 4 }),
    '导入完成：新增 3 条，更新 2 条，跳过 4 条。')
  assert.deepEqual(importResultErrors({ errors: [{ line: 7, message: '商品编号不存在' }] }),
    [{ line: 7, message: '商品编号不存在' }])
  assert.deepEqual(importResultErrors({}), [])
  assert.equal(importResultText(null), '')
})

test('空白内容不能预览', () => {
  assert.equal(canPreviewImport(''), false)
  assert.equal(canPreviewImport('   \n '), false)
  assert.equal(canPreviewImport('customer_code,customer_name,product_code,product_name,unit_price'), true)
})
