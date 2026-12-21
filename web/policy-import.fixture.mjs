export const columns = [
  '客户名称', '销售商品名称', '定额返利（元）', '返利比例（%）', '搭赠买入量',
  '每单位运费（元）', '客户编号', '销售商品编号', '赠品商品名称', '赠品商品编号', '返利种类', '返利适用范围',
  '客户类别', '返利启用', '返利生效日', '返利截止日', '搭赠适用范围', '自动搭赠安排', '搭赠规则名称', '赠送方式',
  '单订单最多触发次数', '搭赠启用', '搭赠生效日', '搭赠截止日',
  ...Array.from({ length: 10 }, (_, index) => [`拆分${index + 1}数量`, `拆分${index + 1}业务类型`]).flat(),
]
export const customer = { id: 1, code: 'DEMO-C01', name: '模拟禾川' }
export const otherCustomer = { id: 2, code: 'DEMO-C02', name: '模拟云岭' }
export const product = { id: 3, code: 'DEMO-P01', name: '模拟荞麦点心', main_unit_name: '件' }
export const ruleState = { enabled: true, starts_on: null, ends_on: null }
export const packTier = { buy_quantity: 10, gift_quantity: 1,
  gift_product_id: product.id, gift_product: product, label: '满 10 件赠 1 件', repeat: false, max_uses: null, split: null }
export const caseTier = { ...packTier, buy_quantity: 15, gift_quantity: 2,
  label: '满 15 件赠 2 件', repeat: true, max_uses: 3 }
const otherTier = { ...packTier, label: '保留原拆分档位', buy_quantity: 20, gift_quantity: 2,
  split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }] }

export const exampleCsv = '\uFEFF' + [
  columns.join(','),
  ...[
    { 客户名称: customer.name, 销售商品名称: product.name, '定额返利（元）': '1.25', 搭赠买入量: '10', 拆分1数量: '1', 拆分1业务类型: '赠送', '每单位运费（元）': '1.80' },
    { 客户名称: customer.name, 销售商品名称: product.name, '返利比例（%）': '2.5', 搭赠买入量: '15', 拆分1数量: '2', 拆分1业务类型: '赠送', '每单位运费（元）': '1.80', 返利种类: '陈列费' },
    null,
    { 客户名称: otherCustomer.name, 销售商品名称: product.name, '每单位运费（元）': '0' },
  ].map(values => values ? columns.map(name => values[name] ?? '').join(',') : ''),
].join('\r\n')

export function examplePreview({ actor = 'mock-admin', overwrite = true, invalid = false } = {}) {
  const rows = [
    { line: 2, fields: { '定额返利（元）': '1.25', 搭赠买入量: '10', 拆分1数量: '1', 拆分1业务类型: '赠送', '每单位运费（元）': '1.80' },
      customer, product, gift_product: product },
    { line: 3, fields: { '返利比例（%）': '2.5', 搭赠买入量: '15', 拆分1数量: '2', 拆分1业务类型: '赠送', '每单位运费（元）': '1.80' },
      customer, product, gift_product: product },
    { line: 5, fields: { '每单位运费（元）': '0', ...(invalid ? { 客户名称: otherCustomer.name } : {}) },
      customer: invalid ? null : otherCustomer, product, gift_product: null },
  ]
  const impact = { action: 'create', scope: 'customer_product', customer_id: customer.id, product_id: product.id,
    category: null, type_id: null, rule_id: null, version: null, old_tiers: [], new_tiers: [],
    old_state: null, replaces_entire_group: false }
  const impacts = [
    { ...impact, kind: 'rebate', lines: [2], type_id: 1,
      new_state: { ...ruleState, per_unit_cents: 125, rate_bps: 0 } },
    { ...impact, kind: 'rebate', lines: [3], type_id: 2,
      new_state: { ...ruleState, per_unit_cents: null, rate_bps: 250 } },
    { ...impact, kind: 'gift', scope: 'customer', lines: [2, 3], action: 'overwrite', rule_id: 9, version: 2,
      old_state: { ...ruleState, no_auto_gift: false }, new_state: { ...ruleState, no_auto_gift: false },
      old_tiers: structuredClone([otherTier]), new_tiers: structuredClone([otherTier, packTier, caseTier]) },
    { ...impact, kind: 'freight', lines: [2, 3], new_state: { unit_cents: 180 } },
    ...(!invalid ? [{ ...impact, kind: 'freight', lines: [5], customer_id: otherCustomer.id, new_state: { unit_cents: 0 } }] : []),
  ]
  const issues = []
  if (invalid) issues.push({ line: 5, field: '客户名称', code: 'ambiguous_customer', message: '客户名称匹配多个档案，请填写客户编号。' })
  if (!overwrite) issues.push({ line: 2, field: '搭赠买入量', code: 'overwrite_required', message: '已有搭赠组，请核对后允许覆盖并重新预检。' })
  return { actor, kind: 'customer-policies', preview_token: issues.length ? null : '模拟预检凭证',
    row_count: rows.length, rows, issues, impacts, count: impacts.length, created: impacts.length - 1, overwritten: 1, unchanged: 0 }
}
