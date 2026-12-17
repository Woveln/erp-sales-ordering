import assert from 'node:assert/strict'
import test from 'node:test'
import {
  giftTierBrief, giftTierLine, rebateCoordKey, rebateFormKey, rebateRateText,
  rebateRuleKey, unitDisplay, unitIdValue, unitNameOf,
} from './src/rule-units.js'

const units = [{ unit_id: 368, name: '件' }, { unit_id: 369, name: '包' }]

test('unitIdValue 与 unitDisplay 保留供订单侧使用', () => {
  assert.equal(unitIdValue(''), null)
  assert.equal(unitIdValue('368'), 368)
  assert.equal(unitNameOf(units, '368'), '件')
  assert.equal(unitDisplay(units, 999), '单位 999')
})

test('搭赠档位摘要固定使用商品主单位，缺省回退「主单位」', () => {
  assert.equal(giftTierLine({ buy_quantity: 10, gift_quantity: 2 }, '件', '件'), '买 10 件 送 2 件')
  assert.equal(giftTierLine({ buy_quantity: 10, gift_quantity: 2 }), '买 10 主单位 送 2 主单位')
  assert.equal(giftTierLine({ buy_quantity: '', gift_quantity: null }), '买 — 主单位 送 — 主单位')
})

test('规则摘要按门槛排序且最多展示三档', () => {
  const rule = {
    product_id: 2, main_unit_name: '件',
    tiers: [
      { buy_quantity: 30, gift_quantity: 6 },
      { buy_quantity: 10, gift_quantity: 2 },
      { buy_quantity: 20, gift_quantity: 4 },
      { buy_quantity: 40, gift_quantity: 8 },
    ],
  }
  assert.equal(giftTierBrief(rule), '4 档 · 买 10 件 送 2 主单位、买 20 件 送 4 主单位、买 30 件 送 6 主单位 等')
  assert.equal(giftTierBrief({ product_id: 2, tiers: [] }), '未设置档位')
  assert.equal(giftTierBrief({ product_id: 2, no_auto_gift: true }), '不自动搭赠')
})

test('返利展示按商品主单位定额或成交额比例，不带单位维度', () => {
  assert.equal(rebateRateText({ per_unit_cents: 500, main_unit_name: '件' }), '¥5.00 / 件')
  assert.equal(rebateRateText({ per_unit_cents: 500 }), '¥5.00 / 主单位')
  assert.equal(rebateRateText({ rate_bps: 550 }), '5.5%')
  assert.equal(rebateRateText(null), '—')
})

test('返利坐标按客户、商品和返利种类唯一，不区分单位', () => {
  const key1 = rebateCoordKey('customer_product', { customerId: 1, productId: 1, typeId: 1 })
  const key2 = rebateCoordKey('customer_product', { customerId: 1, productId: 1, typeId: 2 })
  assert.notEqual(key1, key2)
  const row = { id: 1, scope: 'customer_product', customer_id: 1, product_id: 1, type_id: 1 }
  assert.equal(rebateRuleKey(row), rebateFormKey({ scope: 'customer_product', customer: { id: 1 }, product: { id: 1 }, type: 1 }))
})
