import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  canPreviewImport, importLineNumber, importResultErrors, importResultText, importRowCustomer,
  importRowPrice, importRowProduct, importRowSkipNote, importRowSkipped, importSkipNote,
  importStatusClass, importStatusLabel, importSummaryText,
} from './src/freight-import.js'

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
