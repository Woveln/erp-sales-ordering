export const columns = [
  '客户名称', '销售商品名称', '销售单位', '定额返利（元）', '返利比例（%）', '搭赠买入量', '搭赠赠送量', '赠品单位',
  '每单位运费（元）', '客户编号', '销售商品编号', '赠品商品名称', '赠品商品编号', '返利种类', '返利适用范围',
  '客户类别', '返利启用', '返利生效日', '返利截止日', '搭赠适用范围', '自动搭赠安排', '搭赠规则名称', '赠送方式',
  '单订单最多触发次数', '搭赠启用', '搭赠生效日', '搭赠截止日',
]
export const customer = { id: 1, code: 'DEMO-C01', name: '模拟禾川' }
export const otherCustomer = { id: 2, code: 'DEMO-C02', name: '模拟云岭' }
export const product = { id: 3, code: 'DEMO-P01', name: '模拟荞麦点心' }
export const pack = { id: 11, name: '包' }
export const caseUnit = { id: 12, name: '件' }
export const ruleState = { enabled: true, starts_on: null, ends_on: null }
export const packTier = { buy_quantity: 10, buy_unit_id: pack.id, gift_quantity: 1, gift_unit_id: pack.id,
  gift_product_id: product.id, gift_product: product, label: '满 10 包赠 1 包', repeat: false, max_uses: null, split: null }
export const caseTier = { ...packTier, buy_unit_id: caseUnit.id, gift_quantity: 2, gift_unit_id: caseUnit.id,
  label: '满 10 件赠 2 件', repeat: true, max_uses: 3 }
const otherTier = { ...packTier, buy_unit_id: null, label: '保留原拆分档位', buy_quantity: 20, gift_quantity: 2,
  split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] }

export const exampleCsv = '\uFEFF' + [
  columns.join(','),
  ...[
    [customer.name, product.name, '包', '1.25', '', '10', '1', '包', '0.50'],
    [customer.name, product.name, '件', '', '2.5', '10', '2', '件', '1.80'],
    [],
    [otherCustomer.name, product.name, '包', '', '', '', '', '', '0'],
  ].map(values => values.length ? columns.map((_, index) => values[index] ?? '').join(',') : ''),
].join('\r\n')

export function examplePreview({ actor = 'mock-admin', overwrite = true, invalid = false } = {}) {
  const rows = [
    { line: 2, fields: { '定额返利（元）': '1.25', 搭赠买入量: '10', 搭赠赠送量: '1', '每单位运费（元）': '0.50' },
      customer, product, gift_product: product, sale_unit: pack, gift_unit: pack },
    { line: 3, fields: { '返利比例（%）': '2.5', 搭赠买入量: '10', 搭赠赠送量: '2', '每单位运费（元）': '1.80' },
      customer, product, gift_product: product, sale_unit: caseUnit, gift_unit: caseUnit },
    { line: 5, fields: { '每单位运费（元）': '0', ...(invalid ? { 客户名称: otherCustomer.name } : {}) },
      customer: invalid ? null : otherCustomer, product, gift_product: null, sale_unit: pack, gift_unit: null },
  ]
  const impact = { action: 'create', scope: 'customer_product', customer_id: customer.id, product_id: product.id,
    category: null, type_id: null, unit_id: null, rule_id: null, version: null, old_tiers: [], new_tiers: [],
    old_state: null, replaces_entire_group: false }
  const impacts = [
    { ...impact, kind: 'rebate', lines: [2], unit_id: pack.id, type_id: 1,
      new_state: { ...ruleState, per_unit_cents: 125, rate_bps: 0 } },
    { ...impact, kind: 'rebate', lines: [3], unit_id: caseUnit.id, type_id: 1,
      new_state: { ...ruleState, per_unit_cents: null, rate_bps: 250 } },
    { ...impact, kind: 'gift', scope: 'customer', lines: [2, 3], action: 'overwrite', rule_id: 9, version: 2,
      old_state: { ...ruleState, no_auto_gift: false }, new_state: { ...ruleState, no_auto_gift: false },
      old_tiers: [otherTier], new_tiers: [otherTier, packTier, caseTier] },
    { ...impact, kind: 'freight', lines: [2], unit_id: pack.id, new_state: { unit_id: pack.id, unit_cents: 50 } },
    { ...impact, kind: 'freight', lines: [3], unit_id: caseUnit.id, new_state: { unit_id: caseUnit.id, unit_cents: 180 } },
    ...(!invalid ? [{ ...impact, kind: 'freight', lines: [5], unit_id: pack.id, customer_id: otherCustomer.id, new_state: { unit_id: pack.id, unit_cents: 0 } }] : []),
  ]
  const issues = []
  if (invalid) issues.push({ line: 5, field: '客户名称', code: 'ambiguous_customer', message: '客户名称匹配多个档案，请填写客户编号。' })
  if (!overwrite) issues.push({ line: 2, field: '搭赠买入量', code: 'overwrite_required', message: '已有搭赠组，请核对后允许覆盖并重新预检。' })
  return { actor, kind: 'customer-policies', preview_token: issues.length ? null : '模拟预检凭证',
    row_count: rows.length, rows, issues, impacts, count: impacts.length, created: impacts.length - 1, overwritten: 1, unchanged: 0 }
}
