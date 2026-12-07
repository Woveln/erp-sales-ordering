import assert from 'node:assert/strict'
import test from 'node:test'
import { giftTierBrief, giftTierLine, rebateRateText, unitDisplay, unitIdValue, unitNameOf } from './src/rule-units.js'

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

test('#59 返利展示：按件带单位，未指定单位写全部单位，比例沿用百分比', () => {
  assert.equal(rebateRateText({ per_unit_cents: 500, rate_bps: null }, '件'), '¥5.00 / 件')
  assert.equal(rebateRateText({ per_unit_cents: 500, rate_bps: null }), '¥5.00 / 销售单位（全部单位）')
  assert.equal(rebateRateText({ per_unit_cents: null, rate_bps: 500 }, '件'), '5%')
  assert.equal(rebateRateText({ per_unit_cents: null, rate_bps: 550 }, '件'), '5.5%')
  assert.equal(rebateRateText({ per_unit_cents: null, rate_bps: null }), '—')
  assert.equal(rebateRateText(null), '—')
})
