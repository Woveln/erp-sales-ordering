import assert from 'node:assert/strict'
import test from 'node:test'
import {
  addSplitRow, blankSplit, removeSplitRowAt, splitPayload, splitQuantityTotal, splitToForm,
  updateSplitRowAt, validateTierSplit,
} from './src/gift-split.js'

test('赠品拆分 payload：数量转整数、类型 trim、空名称用 null 表示沿用档位名', () => {
  assert.deepEqual(splitPayload([
    { quantity: '1', business_type: ' 赠送 ', label: ' 名A ' },
    { quantity: 1, business_type: '促销', label: '   ' },
  ]), [
    { quantity: 1, business_type: '赠送', label: '名A' },
    { quantity: 1, business_type: '促销', label: null },
  ])
  assert.deepEqual(splitPayload(undefined), [])
  assert.deepEqual(splitToForm([{ quantity: 2, business_type: '赠送', label: null }]),
    [{ quantity: '2', business_type: '赠送', label: '' }])
  assert.equal(blankSplit().business_type, '')
  assert.equal(blankSplit('赠送').business_type, '赠送')
  assert.equal(splitQuantityTotal([{ quantity: '1' }, { quantity: 2 }, { quantity: '' }]), 3)
})

test('赠品拆分校验：合计必须等于赠送数量，逐行校验数量/类型/名称', () => {
  const errors = {}
  validateTierSplit([
    { quantity: '1', business_type: '赠送', label: '名A' },
    { quantity: '1', business_type: '促销', label: '名B' },
  ], '2', 'tier-0-', errors)
  assert.deepEqual(errors, {})

  const mismatch = {}
  validateTierSplit([{ quantity: '1', business_type: '赠送' }], '2', 'tier-0-', mismatch)
  assert.match(mismatch['tier-0-split-total'], /合计 1.*赠送数量 2/)

  const emptyType = {}
  validateTierSplit([{ quantity: '1', business_type: '  ' }], '1', 'tier-0-', emptyType)
  assert.match(emptyType['tier-0-split-0-business_type'], /请选择业务类型/)

  const badQuantity = {}
  validateTierSplit([{ quantity: '0', business_type: '赠送' }], '1', 'tier-0-', badQuantity)
  assert.match(badQuantity['tier-0-split-0-quantity'], /1 到 100000/)

  const longLabel = {}
  validateTierSplit([{ quantity: '1', business_type: '赠送', label: 'x'.repeat(121) }], '1',
    'tier-0-', longLabel)
  assert.match(longLabel['tier-0-split-0-label'], /最多 120/)

  const tooMany = {}
  validateTierSplit(Array.from({ length: 11 }, () => ({ quantity: '1', business_type: '赠送' })),
    '11', 'tier-0-', tooMany)
  assert.match(tooMany['tier-0-split'], /最多 10 行/)
})

test('未填拆分时不产生任何拆分错误（保持旧界面原行为）', () => {
  const errors = {}
  validateTierSplit(undefined, '2', 'tier-0-', errors)
  assert.deepEqual(errors, {})
})

test('拆分编辑器增删行与编辑回显：最多 10 行，删除/修改只影响目标行', () => {
  let rows = []
  rows = addSplitRow(rows, '赠送')
  assert.equal(rows.length, 1)
  assert.equal(rows[0].business_type, '赠送')
  rows = updateSplitRowAt(rows, 0, 'quantity', '1')
  rows = updateSplitRowAt(rows, 0, 'business_type', '促销')
  rows = updateSplitRowAt(rows, 0, 'label', '名B')
  rows = addSplitRow(rows)
  rows = updateSplitRowAt(rows, 1, 'quantity', '1')
  assert.deepEqual(splitToForm(rows), [
    { quantity: '1', business_type: '促销', label: '名B' },
    { quantity: '1', business_type: '', label: '' },
  ])
  assert.deepEqual(splitPayload(rows), [
    { quantity: 1, business_type: '促销', label: '名B' },
    { quantity: 1, business_type: '', label: null },
  ])
  rows = removeSplitRowAt(rows, 0)
  assert.equal(rows.length, 1)
  assert.equal(rows[0].business_type, '')
  const full = Array.from({ length: 10 }, () => blankSplit())
  assert.equal(addSplitRow(full).length, 10)
})
