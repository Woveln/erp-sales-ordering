// 客户政策总览：一次聚合响应的去重、搜索、状态判断与展示文案。
// 规则有效性按北京时间的自然日判断，起始日和截止日均包含。

export const POLICY_OVERVIEW_PATH = '/admin/customer-policy-overview'

export const POLICY_STATE_LABELS = Object.freeze({
  active: '生效中',
  upcoming: '未生效',
  expired: '已到期',
  disabled: '已停用',
})

const STATE_ORDER = ['active', 'upcoming', 'expired', 'disabled']

function list(value) {
  return Array.isArray(value) ? value : []
}

function text(value) {
  if (value === null || value === undefined) return ''
  return String(value).trim()
}

function idText(value) {
  if (value === null || value === undefined || value === '') return ''
  return String(value)
}

function dateOnly(value) {
  const valueText = text(value)
  return /^\d{4}-\d{2}-\d{2}$/.test(valueText.slice(0, 10)) ? valueText.slice(0, 10) : ''
}

function quantityText(value) {
  return text(value) || '—'
}

function percentText(bps) {
  if (bps === null || bps === undefined || bps === '') return '—'
  const value = Number(bps)
  if (!Number.isFinite(value)) return '—'
  return (value / 100).toFixed(2).replace(/\.?0+$/, '') + '%'
}

export function shanghaiToday(now = new Date()) {
  return new Intl.DateTimeFormat('sv-SE', {
    timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit',
  }).format(now)
}

export function policyState(rule, today = shanghaiToday()) {
  if (!rule) return 'none'
  if (rule.enabled === false || rule.enabled === 0) return 'disabled'
  const starts = dateOnly(rule.starts_on)
  const ends = dateOnly(rule.ends_on)
  if (ends && ends < today) return 'expired'
  if (starts && starts > today) return 'upcoming'
  return 'active'
}

export function policyStateText(rule, today = shanghaiToday()) {
  return POLICY_STATE_LABELS[policyState(rule, today)] ?? '—'
}

export function ruleDateRange(rule) {
  const starts = dateOnly(rule?.starts_on)
  const ends = dateOnly(rule?.ends_on)
  if (!starts && !ends) return '长期有效'
  if (starts && ends) return starts + ' 至 ' + ends
  return starts ? starts + ' 起' : '至 ' + ends
}

export function customerLabel(customer) {
  const id = idText(customer?.id ?? customer?.customer_id)
  if (customer?.name_missing === true) return id ? '未知客户（' + id + '）' : '未知客户'
  const name = text(customer?.name) || text(customer?.customer_name)
  if (name) return name
  return id ? '未知客户（' + id + '）' : '未知客户'
}

export function customerCode(customer) {
  return text(customer?.code) || text(customer?.customer_code)
}

export function customerIdText(customer) {
  return idText(customer?.id ?? customer?.customer_id)
}

export function rebateProductLabel(rule) {
  if (rule?.scope === 'customer_all') return '全部商品'
  const id = idText(rule?.product_id)
  if (rule?.product_missing === true) return id ? '未知商品（' + id + '）' : '未知商品'
  const name = text(rule?.product_name)
  if (name) return name
  return id ? '未知商品（' + id + '）' : '未知商品'
}

export function productCode(rule) {
  return text(rule?.product_code)
}

export function giftProductLabel(rule) {
  const id = idText(rule?.product_id)
  if (rule?.product_missing === true) return id ? '未知商品（' + id + '）' : '未知商品'
  const name = text(rule?.product_name)
  if (name) return name
  return id ? '未知商品（' + id + '）' : '未知商品'
}

export function rebateTypeLabel(rule) {
  const id = idText(rule?.type_id ?? (rule?.type && typeof rule.type === 'object' ? rule.type.id : ''))
  if (rule?.type_missing === true) return id ? '未知返利种类（' + id + '）' : '未知返利种类'
  const embedded = rule?.type && typeof rule.type === 'object' ? rule.type : null
  const name = text(rule?.type_name) || text(rule?.rebate_type_name) ||
    text(typeof rule?.type === 'string' ? rule.type : embedded?.name)
  if (name) return name
  if (id === '1') return '正常返利'
  return id ? '未知返利种类（' + id + '）' : '未知返利种类'
}

export function unitLabel(unitId, unitName, emptyLabel = '未指定单位', missing = false) {
  const id = idText(unitId)
  if (!id) return emptyLabel
  if (missing) return '未知单位（' + id + '）'
  return text(unitName) || '未知单位（' + id + '）'
}

export function rebateUnitLabel(rule) {
  if (rule?.unit_id === null || rule?.unit_id === undefined || rule?.unit_id === '') {
    return rule?.scope === 'customer_all' ? '不区分单位' : '全部单位'
  }
  return unitLabel(rule.unit_id, rule.unit_name, '未知单位', rule.unit_name_missing === true)
}

export function rebateAmountText(rule) {
  const unit = rule?.unit_id === null || rule?.unit_id === undefined || rule?.unit_id === ''
    ? '' : unitLabel(rule.unit_id, rule.unit_name, '未知单位', rule.unit_name_missing === true)
  if (rule?.per_unit_cents !== null && rule?.per_unit_cents !== undefined && rule?.per_unit_cents !== '') {
    const value = Number(rule.per_unit_cents)
    if (!Number.isFinite(value)) return '未设置返利值'
    return '¥' + (value / 100).toFixed(2) + '/' + (unit || (rule?.scope === 'customer_all' ? '不区分单位' : '全部单位'))
  }
  if (rule?.rate_bps !== null && rule?.rate_bps !== undefined && rule?.rate_bps !== '') {
    const value = percentText(rule.rate_bps)
    return value + (unit ? '（' + unit + '）' : '')
  }
  return '未设置返利值'
}

export function rebateValueLabel(rule) {
  const unit = rule?.unit_id === null || rule?.unit_id === undefined || rule?.unit_id === ''
    ? '' : unitLabel(rule.unit_id, rule.unit_name, '未知单位', rule.unit_name_missing === true)
  if (rule?.per_unit_cents !== null && rule?.per_unit_cents !== undefined && rule?.per_unit_cents !== '') {
    const value = Number(rule.per_unit_cents)
    if (!Number.isFinite(value)) return '未设置返利值'
    const scope = unit || (rule?.scope === 'customer_all' ? '不区分单位' : '全部单位')
    return '按销售单位定额 ¥' + (value / 100).toFixed(2) + ' / ' + scope
  }
  if (rule?.rate_bps !== null && rule?.rate_bps !== undefined && rule?.rate_bps !== '') {
    const scope = unit ? '仅 ' + unit : (rule?.scope === 'customer_all' ? '不区分单位' : '全部单位')
    return '按成交额 ' + percentText(rule.rate_bps) + '（' + scope + '）'
  }
  return '未设置返利值'
}

export function giftTierBuyUnit(tier) {
  return unitLabel(tier?.buy_unit_id, tier?.buy_unit_name, '任意销售单位', tier?.buy_unit_name_missing === true)
}

export function giftTierGiftUnit(tier) {
  return unitLabel(tier?.gift_unit_id, tier?.gift_unit_name, '默认单位', tier?.gift_unit_name_missing === true)
}

export function giftTierBuyText(tier) {
  return '买 ' + quantityText(tier?.buy_quantity) + ' ' + giftTierBuyUnit(tier)
}

export function giftTierGiftProductLabel(tier, rule) {
  const id = idText(tier?.gift_product_id)
  if (tier?.gift_product_missing === true) return id ? '未知商品（' + id + '）' : '未知商品'
  const name = text(tier?.gift_product_name)
  if (name) return name
  if (id && id === idText(rule?.product_id)) {
    const sameProduct = giftProductLabel(rule)
    if (sameProduct !== '未知商品' && !sameProduct.startsWith('未知商品（')) return sameProduct
  }
  return id ? '未知商品（' + id + '）' : '未知商品'
}

export function giftTierGiftProductCode(tier, rule) {
  const code = text(tier?.gift_product_code)
  if (code) return code
  return idText(tier?.gift_product_id) === idText(rule?.product_id) ? productCode(rule) : ''
}

export function giftTierGiftText(tier, rule) {
  return giftTierGiftProductLabel(tier, rule) + ' ' + quantityText(tier?.gift_quantity) + ' ' + giftTierGiftUnit(tier)
}

export function giftTierBusinessTypes(tier) {
  const split = list(tier?.split)
  if (!split.length) return '未拆分'
  return split.map(segment =>
    quantityText(segment?.quantity) + ' × ' + (text(segment?.business_type) || '未知业务类型')).join('；')
}

export function giftTierModeText(tier) {
  if (!tier?.repeat) return '达标只赠一次'
  const max = text(tier?.max_uses)
  return '每满门槛赠一次，' + (max ? '每单最多 ' + max + ' 次' : '不限次数')
}

export function sortGiftTiers(tiers) {
  return list(tiers).filter(tier => tier && typeof tier === 'object').sort((left, right) => {
    const quantityOrder = Number(left?.buy_quantity) - Number(right?.buy_quantity)
    if (quantityOrder) return quantityOrder
    const unitOrder = giftTierBuyUnit(left).localeCompare(giftTierBuyUnit(right))
    if (unitOrder) return unitOrder
    return giftTierGiftProductLabel(left).localeCompare(giftTierGiftProductLabel(right))
  })
}

export function policyStateCounts(rules, today = shanghaiToday()) {
  const counts = { active: 0, upcoming: 0, expired: 0, disabled: 0 }
  for (const rule of list(rules)) {
    const state = policyState(rule, today)
    if (state in counts) counts[state] += 1
  }
  return STATE_ORDER.filter(state => counts[state] > 0)
    .map(state => ({ state, label: POLICY_STATE_LABELS[state], count: counts[state] }))
}

export function summarizeRebates(rules, today = shanghaiToday()) {
  const rows = list(rules)
  const previews = rows.slice(0, 2).map(rule => {
    const product = rule?.scope === 'customer_all' ? '全部商品' : rebateProductLabel(rule)
    return product + ' ' + rebateTypeLabel(rule) + ' ' + rebateAmountText(rule)
  })
  return {
    count: rows.length,
    states: policyStateCounts(rows, today),
    preview: rows.length
      ? previews.join('；') + (rows.length > 2 ? ' 等 ' + rows.length + ' 条' : '')
      : '未设置',
  }
}

function giftRuleBrief(rule) {
  const product = giftProductLabel(rule)
  if (rule?.tiers_invalid === true) return product + ' 搭赠档位异常，需核对'
  if (rule?.no_auto_gift) return product + ' 不自动搭赠'
  const tiers = sortGiftTiers(rule?.tiers)
  if (!tiers.length) return product + ' 未设置档位'
  const first = tiers[0]
  return product + ' ' + tiers.length + ' 档（' + giftTierBuyText(first) + ' 送 ' +
    quantityText(first?.gift_quantity) + ' ' + giftTierGiftUnit(first) + '）'
}

export function summarizeGifts(rules, today = shanghaiToday()) {
  const rows = list(rules)
  const invalidCount = rows.reduce((count, rule) => count + (rule?.tiers_invalid === true ? 1 : 0), 0)
  const previews = rows.slice(0, 2).map(giftRuleBrief)
  return {
    count: rows.length,
    invalidCount,
    states: policyStateCounts(rows, today),
    preview: rows.length
      ? previews.join('；') + (rows.length > 2 ? ' 等 ' + rows.length + ' 条' : '')
      : '未设置',
  }
}

function searchableText(customer, today = shanghaiToday()) {
  const values = [customer.label, customer.code, customer.id]
  for (const rule of customer.rebate_rules) {
    values.push(rule.scope, rule.product_id, rule.product_name, rule.product_code,
      rule.unit_id, rule.unit_name, rule.type_id, rule.type_name, rule.rebate_type_name,
      rebateProductLabel(rule), rebateTypeLabel(rule), rebateUnitLabel(rule),
      rebateValueLabel(rule), rebateAmountText(rule), ruleDateRange(rule),
      POLICY_STATE_LABELS[policyState(rule, today)] ?? '')
  }
  for (const rule of customer.gift_rules) {
    values.push(rule.product_id, rule.product_name, rule.product_code,
      giftProductLabel(rule), productCode(rule), ruleDateRange(rule),
      POLICY_STATE_LABELS[policyState(rule, today)] ?? '',
      rule.no_auto_gift ? '不自动搭赠' : '自动搭赠', rule.tiers_invalid ? '搭赠档位异常' : '')
    if (rule.tiers_invalid === true || rule.no_auto_gift === true) continue
    for (const tier of list(rule.tiers)) {
      if (!tier || typeof tier !== 'object') continue
      values.push(tier.label, tier.buy_unit_id, tier.buy_unit_name, tier.gift_product_id,
        tier.gift_product_name, tier.gift_product_code, tier.gift_unit_id, tier.gift_unit_name,
        giftTierBuyText(tier), giftTierGiftProductLabel(tier, rule), giftTierGiftProductCode(tier, rule),
        quantityText(tier.gift_quantity), giftTierGiftUnit(tier), giftTierBusinessTypes(tier),
        giftTierModeText(tier))
      for (const segment of list(tier.split)) {
        if (segment && typeof segment === 'object') values.push(segment.business_type)
      }
    }
  }
  return values.filter(value => value !== null && value !== undefined && value !== '')
    .map(value => text(value).normalize('NFKC').toLowerCase()).join(' ')
}

export function filterPolicyCustomers(customers, query, today = shanghaiToday()) {
  const terms = text(query).normalize('NFKC').toLowerCase().split(/\s+/).filter(Boolean)
  if (!terms.length) return [...list(customers)]
  return list(customers).filter(customer => {
    const haystack = searchableText(customer, today)
    return terms.every(term => haystack.includes(term))
  })
}

function ruleIdentity(rule) {
  return rule?.id === null || rule?.id === undefined || rule?.id === '' ? '' : String(rule.id)
}

export function normalizePolicyOverview(payload) {
  if (!payload || typeof payload !== 'object' || !Array.isArray(payload.customers)) {
    return { customers: [], error: '客户政策总览返回格式不正确，请重试。' }
  }
  const customers = new Map()
  const seen = new Map()
  const addRule = (customer, kind, rule) => {
    if (!rule || typeof rule !== 'object') return
    const seenKey = customer.key + '|' + kind
    if (!seen.has(seenKey)) seen.set(seenKey, new Set())
    const ids = seen.get(seenKey)
    const id = ruleIdentity(rule)
    if (id) {
      if (ids.has(id)) return
      ids.add(id)
    }
    customer[kind].push(rule)
  }
  for (const raw of payload.customers) {
    if (!raw || typeof raw !== 'object') continue
    const rawId = raw.id ?? raw.customer_id
    const id = idText(rawId)
    const name = customerLabel(raw)
    const code = customerCode(raw)
    const key = id ? 'id:' + id : 'name:' + name + '|' + code
    let customer = customers.get(key)
    if (!customer) {
      customer = {
        key,
        id: rawId === undefined || rawId === '' ? null : rawId,
        label: name,
        code,
        rebate_rules: [],
        gift_rules: [],
      }
      customers.set(key, customer)
    } else {
      if (customer.label.startsWith('未知客户') && !name.startsWith('未知客户')) customer.label = name
      if (!customer.code && code) customer.code = code
    }
    const rebates = list(raw.rebate_rules ?? raw.rebates)
    for (const rule of rebates) {
      if (rule?.scope === 'customer_all' || rule?.scope === 'customer_product') addRule(customer, 'rebate_rules', rule)
    }
    const gifts = list(raw.gift_rules ?? raw.gifts)
    for (const rule of gifts) {
      if (rule?.scope === 'customer') addRule(customer, 'gift_rules', rule)
    }
  }
  const result = [...customers.values()].filter(customer => customer.rebate_rules.length || customer.gift_rules.length)
  for (const customer of result) {
    customer.rebate_rules.sort((left, right) => {
      const leftAll = left.scope === 'customer_all' ? 0 : 1
      const rightAll = right.scope === 'customer_all' ? 0 : 1
      return leftAll - rightAll ||
        rebateProductLabel(left).localeCompare(rebateProductLabel(right)) ||
        rebateTypeLabel(left).localeCompare(rebateTypeLabel(right)) ||
        rebateUnitLabel(left).localeCompare(rebateUnitLabel(right)) ||
        idText(left.id).localeCompare(idText(right.id))
    })
    customer.gift_rules.sort((left, right) =>
      giftProductLabel(left).localeCompare(giftProductLabel(right)) ||
      idText(left.id).localeCompare(idText(right.id)))
  }
  result.sort((left, right) =>
    left.label.localeCompare(right.label) ||
    left.code.localeCompare(right.code) ||
    idText(left.id).localeCompare(idText(right.id)))
  return { customers: result, error: '' }
}

export { dateOnly, quantityText }
