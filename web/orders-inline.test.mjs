import { test } from 'node:test'
import assert from 'node:assert/strict'
import { snapshotMoney, snapshotLineTotal, shouldToggleOrderRow, rebateSnapshotLabel } from './src/orders-inline.js'

test('快照金额区分0与缺失，拒绝不安全整数', () => {
  assert.equal(snapshotMoney(0), '¥0.00')
  for (const value of [null, undefined, '', NaN, Number.MAX_SAFE_INTEGER + 1]) assert.equal(snapshotMoney(value), '—')
  assert.equal(snapshotLineTotal({ price_cents: 1234, quantity: 10, discount_cents: 340 }), 12000)
  assert.equal(snapshotLineTotal({ price_cents: 0, quantity: 3, discount_cents: 0 }), 0)
  assert.equal(snapshotLineTotal({ price_cents: 100, quantity: 2 }), null)
})
test('订单非交互区域可展开，按钮和操作容器阻止展开', () => {
  assert.equal(shouldToggleOrderRow({ closest: () => null }), true)
  for (const tag of ['button', 'a', 'input', 'select', 'textarea', 'label', 'summary', '[role="button"]', '[data-order-action]']) {
    assert.equal(shouldToggleOrderRow({ closest: selector => selector.includes(tag) ? {} : null }), false)
  }
})
test('不同审核状态说明返利的快照口径', () => {
  assert.match(rebateSnapshotLabel('pending'), /预计/)
  assert.match(rebateSnapshotLabel('approved'), /确认/)
  assert.match(rebateSnapshotLabel('returned'), /不计作确认/)
  assert.match(rebateSnapshotLabel('cancelled'), /快照/)
})
