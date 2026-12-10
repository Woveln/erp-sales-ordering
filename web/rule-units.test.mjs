import assert from 'node:assert/strict'
import test from 'node:test'
import {
  clearTierBuyUnits, giftTierBrief, giftTierLine, rebateCoordKey, rebateFormKey, rebateRateText,
  rebateRuleKey, unitDisplay, unitIdValue, unitNameOf,
} from './src/rule-units.js'

const buyUnits = [{ unit_id: 368, name: '箱' }, { unit_id: 369, name: '包' }]
const giftUnits = [{ unit_id: 500, name: '包' }]

test('#59 unitIdValue 只接受正整数，空值与非法值一律 null', () => {
  assert.equal(unitIdValue(''), null)
  assert.equal(unitIdValue(null), null)
  assert.equal(unitIdValue(undefined), null)
  assert.equal(unitIdValue('abc'), null)
  assert.equal(unitIdValue('368'), 368)
  assert.equal(unitIdValue(369), 369)
})

test('#59 unitDisplay 未指定单位返回空串，档案缺失给可读兜底', () => {
  assert.equal(unitDisplay(buyUnits, null), '')
  assert.equal(unitNameOf(buyUnits, '368'), '箱')
  assert.equal(unitDisplay(buyUnits, 369), '包')
  assert.equal(unitDisplay(buyUnits, 999), '单位 999')
})

test('#59 档位摘要带单位：买 10 箱 送 2 包', () => {
  assert.equal(giftTierLine({ buy_quantity: 10, buy_unit_id: 368, gift_quantity: 2, gift_unit_id: 500 },
    buyUnits, giftUnits), '买 10 箱 送 2 包')
})

test('拆分的档位摘要按行展示业务类型、数量与名称', () => {
  assert.equal(giftTierLine({
    buy_quantity: 10, buy_unit_id: 368, gift_quantity: 2, gift_unit_id: 500,
    split: [
      { quantity: 1, business_type: '赠送', label: '名A' },
      { quantity: 1, business_type: '促销', label: null },
    ],
  }, buyUnits, giftUnits), '买 10 箱 送 2 包（赠送 1 名A、促销 1）')
  // 旧档位没有 split：摘要保持原样，不出现空括号。
  assert.equal(giftTierLine({ buy_quantity: 10, gift_quantity: 2, split: [] }, buyUnits, giftUnits),
    '买 10 送 2')
})

test('#59 任一侧未指定单位时该侧退回买 N / 送 N，不出现空括号', () => {
  assert.equal(giftTierLine({ buy_quantity: 10, buy_unit_id: null, gift_quantity: 2, gift_unit_id: 500 },
    buyUnits, giftUnits), '买 10 送 2 包')
  assert.equal(giftTierLine({ buy_quantity: 10, buy_unit_id: 368, gift_quantity: 2, gift_unit_id: null },
    buyUnits, giftUnits), '买 10 箱 送 2')
  assert.equal(giftTierLine({ buy_quantity: 10, buy_unit_id: null, gift_quantity: 2, gift_unit_id: null },
    buyUnits, giftUnits), '买 10 送 2')
  const fallback = giftTierLine({ buy_quantity: 10, buy_unit_id: 999, gift_quantity: 2, gift_unit_id: null },
    buyUnits, giftUnits)
  assert.match(fallback, /买 10 单位 999 送 2/)
  assert.doesNotMatch(fallback, /undefined|\(\)/)
})

test('#59 数量缺失时用占位符，不拼出空串', () => {
  assert.equal(giftTierLine({ buy_quantity: '', buy_unit_id: null, gift_quantity: null, gift_unit_id: null }),
    '买 — 送 —')
})

test('#59 规则摘要按档位排序、最多展示三档', () => {
  const rule = {
    product_id: 2,
    tiers: [
      { buy_quantity: 30, buy_unit_id: 368, gift_product_id: 3, gift_quantity: 6, gift_unit_id: 500 },
      { buy_quantity: 10, buy_unit_id: 368, gift_product_id: 3, gift_quantity: 2, gift_unit_id: 500 },
      { buy_quantity: 20, buy_unit_id: 369, gift_product_id: 3, gift_quantity: 4, gift_unit_id: 500 },
      { buy_quantity: 40, buy_unit_id: 369, gift_product_id: 3, gift_quantity: 8, gift_unit_id: 500 },
    ],
  }
  const brief = giftTierBrief(rule, { 2: buyUnits, 3: giftUnits })
  assert.match(brief, /^4 档 · 买 10 箱 送 2 包、买 20 包 送 4 包、买 30 箱 送 6 包 等$/)
  assert.equal(giftTierBrief({ product_id: 2, tiers: [] }, {}), '未设置档位')
  assert.equal(giftTierBrief({ product_id: 2, no_auto_gift: true }, {}), '不自动搭赠')
})

test('#59 返利展示：按件带单位，比例也带单位，未指定单位写全部单位', () => {
  assert.equal(rebateRateText({ per_unit_cents: 500, rate_bps: null }, '件'), '¥5.00 / 件')
  assert.equal(rebateRateText({ per_unit_cents: 500, rate_bps: null }), '¥5.00 / 销售单位（全部单位）')
  // 比例返利也要标单位，否则「只算件」和「全部单位」在列表里看不出区别。
  assert.equal(rebateRateText({ per_unit_cents: null, rate_bps: 500 }, '件'), '5%（仅 件）')
  assert.equal(rebateRateText({ per_unit_cents: null, rate_bps: 550 }, '件'), '5.5%（仅 件）')
  assert.equal(rebateRateText({ per_unit_cents: null, rate_bps: 500 }), '5%')
  assert.equal(rebateRateText({ per_unit_cents: null, rate_bps: null }), '—')
  assert.equal(rebateRateText(null), '—')
})

test('#33 返利判重按单位区分：同客户同商品不同单位可各存一条', () => {
  const base = { scope: 'customer_product', customerId: 1, productId: 1, typeId: 1 }
  const pieceKey = rebateCoordKey('customer_product', { ...base, unitId: 7 })
  const boxKey = rebateCoordKey('customer_product', { ...base, unitId: 8 })
  const allKey = rebateCoordKey('customer_product', { ...base, unitId: 0 })
  assert.notEqual(pieceKey, boxKey)
  assert.notEqual(pieceKey, allKey)

  // 已有「件」规则时，再建「箱」规则不能命中判重；同单位同门槛才判重。
  const rows = [{ id: 1, scope: 'customer_product', customer_id: 1, product_id: 1, type_id: 1, unit_id: 7 }]
  const asForm = unitId => ({ scope: 'customer_product', customer: { id: 1 }, product: { id: 1 }, type: 1, unit_id: unitId })
  const duplicate = (form) => rows.find(rule => rebateRuleKey(rule) === rebateFormKey(form))
  assert.equal(duplicate(asForm(7))?.id, 1)
  assert.equal(duplicate(asForm(8)), undefined)
  assert.equal(duplicate(asForm('')), undefined)
})

test('#33 换销售商品后档位购买单位必须清空', () => {
  const tiers = [{ buy_unit_id: 7, buy_quantity: 10 }, { buy_unit_id: '368', buy_quantity: 20 }]
  assert.deepEqual(clearTierBuyUnits(tiers).map(t => t.buy_unit_id), ['', ''])
  // 不动数量，只清单位；空输入也要安全。
  assert.deepEqual(clearTierBuyUnits(tiers)[0].buy_quantity, 10)
  assert.deepEqual(clearTierBuyUnits(undefined), [])
})
