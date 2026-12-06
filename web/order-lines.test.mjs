import assert from 'node:assert/strict'
import test from 'node:test'
import { collectLineErrors, linePriceState, priceSourceClass, priceSourceHint, topLevelErrorText } from './src/order-lines.js'

const items = [
  { product_id: 11 },
  { product_id: 22 },
]

test('collectLineErrors 优先按 index 定位，并用 product_id 核对', () => {
  const { byProduct, unplaced } = collectLineErrors([
    { index: 1, product_id: 22, code: 'unit_price_missing', message: '该单位暂无价格，请改选单位' },
    { index: 0, product_id: 11, code: 'zero_price', message: '零价商品只能作为搭赠' },
  ], items)
  assert.deepEqual(unplaced, [])
  assert.equal(byProduct.get(22).message, '该单位暂无价格，请改选单位')
  assert.equal(byProduct.get(11).code, 'zero_price')
})

test('collectLineErrors 的 index 与 product_id 对不上时按 product_id 回退', () => {
  const { byProduct, unplaced } = collectLineErrors([
    { index: 0, product_id: 22, message: '该单位暂无价格，请改选单位' },
  ], items)
  assert.deepEqual(unplaced, [])
  assert.equal(byProduct.get(22).message, '该单位暂无价格，请改选单位')
})

test('collectLineErrors 把定位不到行的错误留给整单提示', () => {
  const { byProduct, unplaced } = collectLineErrors([
    { index: 9, product_id: 99, message: '订单不可为空' },
    { product_id: 11, message: '   ' },
  ], items)
  assert.equal(byProduct.size, 0)
  assert.deepEqual(unplaced, [{ code: null, message: '订单不可为空' }])
})

test('collectLineErrors 容忍缺失的 line_errors（旧后端契约）', () => {
  assert.deepEqual(collectLineErrors(undefined, items), { byProduct: new Map(), unplaced: [] })
  assert.deepEqual(collectLineErrors(null, []), { byProduct: new Map(), unplaced: [] })
})

test('linePriceState 只认本次试算结果，试算失败不回退默认单位价', () => {
  assert.deepEqual(linePriceState({ quoteReady: true, quoteStatus: 'ready', quoteLine: { price_cents: 1234 } }),
    { pending: false, cents: 1234 })
  assert.deepEqual(linePriceState({ quoteReady: false, quoteStatus: 'error', quoteLine: null }),
    { pending: false, cents: null })
  assert.deepEqual(linePriceState({ quoteReady: false, quoteStatus: 'waiting', quoteLine: null }),
    { pending: true, cents: null })
  assert.deepEqual(linePriceState({ quoteReady: false, quoteStatus: 'loading', quoteLine: null }),
    { pending: true, cents: null })
  assert.deepEqual(linePriceState({ quoteReady: true, quoteStatus: 'ready', quoteLine: { price_cents: null } }),
    { pending: false, cents: null })
})

test('priceSourceHint 把方案名/有效期与回退原因收进悬浮提示', () => {
  assert.equal(priceSourceHint({
    price_source: 'scheme', scheme_title: '2026 年度协议价', effect_from: '2026-01-01', effect_to: '2026-12-31',
  }), '客户专属价 · 2026 年度协议价 · 有效期 2026-01-01 ~ 2026-12-31')
  assert.equal(priceSourceHint({ price_source: 'catalog', price_note: '未命中客户专属价方案' }),
    '档案价 · 未命中客户专属价方案')
  assert.equal(priceSourceHint({ price_source: 'catalog' }), '档案价')
  assert.equal(priceSourceHint(null), '')
})

test('priceSourceClass 只用颜色区分数值来源', () => {
  assert.equal(priceSourceClass({ price_source: 'scheme' }), 'price-scheme')
  assert.equal(priceSourceClass({ price_source: 'catalog' }), 'price-catalog')
  assert.equal(priceSourceClass({ price_source: 'other' }), '')
  assert.equal(priceSourceClass(null), '')
})

test('topLevelErrorText 不重复行级提示，但保留不同原因的订单级错误', () => {
  const line = [{ index: 1, product_id: 22, message: '该单位暂无价格，请改选单位' }]
  // 后端把首条行级 message 同时放在顶层：已就地展示，不再重复。
  assert.equal(topLevelErrorText('该单位暂无价格，请改选单位', line), '')
  // 顶层是另一个原因（订单级）：必须保留，不能被行级提示吞掉。
  assert.equal(topLevelErrorText('该客户已停用，不能开单', line), '该客户已停用，不能开单')
  // 无行级错误时维持旧行为，顶层文案照常显示。
  assert.equal(topLevelErrorText('存在智邦未返回的商品或赠品，请重新选择', []), '存在智邦未返回的商品或赠品，请重新选择')
  assert.equal(topLevelErrorText('  ', line), '')
  assert.equal(topLevelErrorText(undefined, undefined), '')
})
