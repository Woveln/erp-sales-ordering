import assert from 'node:assert/strict'
import test from 'node:test'
import { parseOrderDiscount } from './src/order-discount.js'

test('优惠金额按整数分精确转换，空值和零沿用无优惠', () => {
  for (const raw of ['', ' ', '0', '0.00']) assert.deepEqual(parseOrderDiscount(raw), { value: 0, error: '' })
  assert.deepEqual(parseOrderDiscount('12.34'), { value: 1234, error: '' })
  assert.deepEqual(parseOrderDiscount('0.01'), { value: 1, error: '' })
  assert.deepEqual(parseOrderDiscount(' 95.5 ', 'rate'), { value: 9550, error: '' })
  assert.deepEqual(parseOrderDiscount('100.00', 'rate'), { value: 10000, error: '' })
})

test('非法输入不得退化为零优惠，包括负值、超精度、非数字和指数', () => {
  for (const raw of ['-1', '0.001', 'abc', '1e2', 'NaN', 'Infinity', '1,000', '.5', '1.', '1000000000']) {
    const result = parseOrderDiscount(raw)
    assert.equal(result.value, null, raw)
    assert.ok(result.error, raw)
  }
})

test('折扣比例范围独立于金额，超额金额仍交由服务端按商品应收校验', () => {
  for (const raw of ['100.01', '101', '-0.01']) {
    assert.equal(parseOrderDiscount(raw, 'rate').value, null)
  }
  assert.deepEqual(parseOrderDiscount('100.01', 'amount'), { value: 10001, error: '' })
  assert.deepEqual(parseOrderDiscount('999999999.99'), { value: 99999999999, error: '' })
})
