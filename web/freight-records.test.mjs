import assert from 'node:assert/strict'
import test from 'node:test'
import { adoptConfirmText, customerDisplayName, manualRecordRow, productDisplayName,
  recordTimeText, unknownName } from './src/freight-records.js'

const money = cents => '¥' + (cents / 100).toFixed(2)

test('#25 运费清单用名称显示，缺失时明确「未知客户/商品（ID）」', () => {
  assert.equal(customerDisplayName({ customer_id: 1, customer_name: '禾川商贸（模拟）' }), '禾川商贸（模拟）')
  assert.equal(customerDisplayName({ customer_id: 123, customer_name: '  ' }), '未知客户（123）')
  assert.equal(customerDisplayName({ customer_id: null }), '未知客户（未知编号）')
  assert.equal(productDisplayName({ product_id: 1, product_name: '荞麦窝窝头', product_code: 'DEMO-001' }),
    '荞麦窝窝头（DEMO-001）')
  assert.equal(productDisplayName({ product_id: 2, product_name: '红糖馒头' }), '红糖馒头')
  assert.equal(productDisplayName({ product_id: 456 }), '未知商品（456）')
  assert.equal(unknownName('商品', 7), '未知商品（7）')
})

test('#25 手动录入记录：时间只到分钟，金额与数量缺字段不猜 0', () => {
  assert.equal(recordTimeText('2026-12-07T06:30:45+08:00'), '2026-12-07 06:30')
  assert.equal(recordTimeText('2026-12-07 06:30:45'), '2026-12-07 06:30')
  assert.equal(recordTimeText(''), '—')
  const row = manualRecordRow({ id: 9, created_at: '2026-12-07T06:30:45+08:00', order_number: 'SO-20261207-0001',
    customer_id: 1, customer_name: '禾川商贸（模拟）', product_id: 2, product_name: '红糖馒头', product_code: 'DEMO-002',
    freight_unit_cents: 120, quantity: 2 })
  assert.deepEqual(row, { id: 9, time: '2026-12-07 06:30', orderNumber: 'SO-20261207-0001',
    customer: '禾川商贸（模拟）', product: '红糖馒头（DEMO-002）', unitCents: 120, quantity: 2 })
  // 缺价格时显示「—」，不能把缺失当成 0.00。
  const missing = manualRecordRow({ id: 10, product_id: 3 })
  assert.equal(missing.unitCents, null)
  assert.equal(missing.quantity, null)
  assert.equal(missing.orderNumber, '—')
  assert.equal(missing.customer, '未知客户（未知编号）')
})

test('#25 「设为规则」二次确认写清客户、商品与金额', () => {
  const text = adoptConfirmText({ id: 9, customer_id: 1, customer_name: '禾川商贸（模拟）',
    product_id: 2, product_name: '红糖馒头', freight_unit_cents: 120 }, money)
  assert.match(text, /禾川商贸（模拟）/)
  assert.match(text, /红糖馒头/)
  assert.match(text, /¥1\.20\/单位/)
  assert.match(text, /覆盖/)
})
