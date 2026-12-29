import { after, before, test } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import { mkdirSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { build } from 'esbuild'

const root = path.dirname(fileURLToPath(import.meta.url))
const outdir = path.join(root, '.smoke', `mixed-warehouse-roles-${process.pid}`)

const CUSTOMER_CONFLICT_MSG = '同一商品的出库信息不一致。若本次无需指定出库信息，请清除该商品的出库信息后重新试算。需保留不同出库安排，请联系业务员。'
const STALE_GIFT_409_MSG = '搭赠归属已变化或已失效，请重新试算并确认后再提交'
const customerProfileDelays = new Map()
const customerProfileFailures = new Set()
let customerProfilesEnabled = false

const reactShimSource = `
export const Fragment = Symbol.for('test.fragment')

const runtime = {
  instances: new Map(),
  activeInstance: null,
  hookIndex: 0,
  idCounter: 0,
  pendingEffects: [],
  onDirty: null,
}

export function __resetRuntime(onDirty) {
  for (const instance of runtime.instances.values()) {
    for (const effect of instance.effects) {
      if (typeof effect?.cleanup === 'function') {
        try { effect.cleanup() } catch {}
      }
    }
  }
  runtime.instances.clear()
  runtime.activeInstance = null
  runtime.hookIndex = 0
  runtime.idCounter = 0
  runtime.pendingEffects = []
  runtime.onDirty = onDirty
}

function depsChanged(prev, next) {
  if (!prev || !next) return true
  if (prev.length !== next.length) return true
  for (let i = 0; i < prev.length; i++) {
    if (!Object.is(prev[i], next[i])) return true
  }
  return false
}

export function useState(initial) {
  const instance = runtime.activeInstance
  const index = runtime.hookIndex++
  if (!(index in instance.hooks)) {
    instance.hooks[index] = typeof initial === 'function' ? initial() : initial
  }
  const setState = update => {
    const prev = instance.hooks[index]
    const next = typeof update === 'function' ? update(prev) : update
    if (!Object.is(prev, next)) {
      instance.hooks[index] = next
      runtime.onDirty?.()
    }
  }
  return [instance.hooks[index], setState]
}

export function useRef(initial) {
  const instance = runtime.activeInstance
  const index = runtime.hookIndex++
  if (!(index in instance.hooks)) {
    instance.hooks[index] = { current: initial }
  }
  return instance.hooks[index]
}

export function useMemo(factory, deps) {
  const instance = runtime.activeInstance
  const index = runtime.hookIndex++
  const prev = instance.hooks[index]
  if (!prev || depsChanged(prev.deps, deps)) {
    const value = factory()
    instance.hooks[index] = { value, deps }
    return value
  }
  return prev.value
}

export function useCallback(fn, deps) {
  return useMemo(() => fn, deps)
}

export function useId() {
  const instance = runtime.activeInstance
  const index = runtime.hookIndex++
  if (!(index in instance.hooks)) {
    instance.hooks[index] = 'test-id-' + (++runtime.idCounter)
  }
  return instance.hooks[index]
}

export function useEffect(callback, deps) {
  const instance = runtime.activeInstance
  const index = runtime.hookIndex++
  const prev = instance.effects[index]
  if (!prev || depsChanged(prev.deps, deps)) {
    runtime.pendingEffects.push({ instance, index, callback, deps })
  }
}

export const useLayoutEffect = useEffect

export function createElement(type, props, ...children) {
  const merged = { ...(props ?? {}) }
  if (children.length === 1) merged.children = children[0]
  else if (children.length > 1) merged.children = children
  return { $$el: true, type, key: props?.key ?? null, props: merged }
}

export function jsx(type, props, key) {
  return { $$el: true, type, key: key ?? props?.key ?? null, props: props ?? {} }
}

export const jsxs = jsx

export function cloneElement(element, props, ...children) {
  const merged = { ...(element?.props ?? {}), ...(props ?? {}) }
  if (children.length > 0) merged.children = children.length === 1 ? children[0] : children
  return { ...(element ?? {}), key: props?.key ?? element?.key ?? null, props: merged }
}

export function createRoot() {
  return { render() {}, unmount() {} }
}

export function __renderTree(element) {
  const visited = new Set()
  function renderNode(node, pathKey) {
    if (node == null || typeof node === 'boolean') return null
    if (typeof node === 'string' || typeof node === 'number') return String(node)
    if (Array.isArray(node)) {
      return node.map((child, index) => {
        const keyPart = child && typeof child === 'object' && child.key != null ? 'k:' + String(child.key) : 'i:' + index
        return renderNode(child, pathKey + '/' + keyPart)
      })
    }
    if (!node.$$el) return node
    if (node.type === Fragment) {
      return renderNode(node.props?.children, pathKey + '/F')
    }
    if (typeof node.type === 'function') {
      const instanceKey = pathKey + ':' + (node.type.name || 'Anon') + ':' + (node.key ?? '')
      visited.add(instanceKey)
      let instance = runtime.instances.get(instanceKey)
      if (!instance || instance.type !== node.type) {
        if (instance) {
          for (const effect of instance.effects) {
            if (typeof effect?.cleanup === 'function') {
              try { effect.cleanup() } catch {}
            }
          }
        }
        instance = { key: instanceKey, type: node.type, hooks: [], effects: [] }
        runtime.instances.set(instanceKey, instance)
      }
      const prevInstance = runtime.activeInstance
      const prevHookIndex = runtime.hookIndex
      runtime.activeInstance = instance
      runtime.hookIndex = 0
      let output
      try {
        output = node.type(node.props)
      } finally {
        runtime.activeInstance = prevInstance
        runtime.hookIndex = prevHookIndex
      }
      return renderNode(output, instanceKey)
    }
    const renderedChildren = renderNode(node.props?.children, pathKey + '/' + String(node.type))
    return { $$host: true, type: node.type, key: node.key, props: { ...node.props, children: renderedChildren } }
  }
  const tree = renderNode(element, 'root')
  for (const [key, instance] of [...runtime.instances.entries()]) {
    if (!visited.has(key)) {
      for (const effect of instance.effects) {
        if (typeof effect?.cleanup === 'function') {
          try { effect.cleanup() } catch {}
        }
      }
      runtime.instances.delete(key)
    }
  }
  const queued = runtime.pendingEffects.splice(0, runtime.pendingEffects.length)
  for (const entry of queued) {
    if (!runtime.instances.has(entry.instance.key)) continue
    const prev = entry.instance.effects[entry.index]
    if (typeof prev?.cleanup === 'function') {
      try { prev.cleanup() } catch {}
    }
    const cleanup = entry.callback()
    entry.instance.effects[entry.index] = { deps: entry.deps, cleanup }
  }
  return tree
}

export default {
  Fragment, createElement, cloneElement, createRoot, useState, useRef, useMemo, useCallback, useId, useEffect, useLayoutEffect,
}
`

let mainModule = null
let reactShim = null

function textOf(node) {
  if (node == null || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (node.$$host) return textOf(node.props?.children)
  return ''
}

function findAll(node, predicate, out = []) {
  if (node == null || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const item of node) findAll(item, predicate, out)
    return out
  }
  if (node.$$host) {
    if (predicate(node)) out.push(node)
    findAll(node.props?.children, predicate, out)
  }
  return out
}

function mountComponent(Component, props) {
  let dirty = false
  let tree = null
  reactShim.__resetRuntime(() => { dirty = true })
  const render = () => {
    dirty = false
    tree = reactShim.__renderTree(reactShim.createElement(Component, props))
    return tree
  }
  const flush = async (rounds = 8) => {
    for (let i = 0; i < rounds; i++) {
      if (dirty || !tree) render()
      await Promise.resolve()
      if (!dirty) break
    }
    if (dirty) render()
    return tree
  }
  const waitFor = async (predicate, timeoutMs = 4000) => {
    const start = Date.now()
    while (Date.now() - start < timeoutMs) {
      await flush(6)
      const value = predicate(tree)
      if (value) return value
      await new Promise(resolve => setTimeout(resolve, 15))
    }
    await flush(6)
    throw new Error(`waitFor timed out after ${timeoutMs}ms. Current text: ${textOf(tree).slice(0, 600)}`)
  }
  const findButton = (pattern, rootNode = tree) => findAll(rootNode, node => node.type === 'button' && (pattern instanceof RegExp ? pattern.test(textOf(node)) : textOf(node).includes(pattern)))
  const findInput = (pattern, rootNode = tree) => findAll(rootNode, node => node.type === 'input' && (pattern instanceof RegExp ? pattern.test(String(node.props?.['aria-label'] ?? '')) : String(node.props?.['aria-label'] ?? '').includes(pattern)))
  const findSelect = (pattern, rootNode = tree) => findAll(rootNode, node => node.type === 'select' && (pattern instanceof RegExp ? pattern.test(String(node.props?.['aria-label'] ?? '')) : String(node.props?.['aria-label'] ?? '').includes(pattern)))
  const clickButton = async pattern => {
    await flush()
    const matches = findButton(pattern)
    assert.ok(matches.length > 0, `button not found: ${pattern}`)
    const btn = matches[0]
    assert.ok(!btn.props.disabled, `button is disabled: ${textOf(btn)} (title=${btn.props.title ?? ''})`)
    btn.props.onClick?.({ preventDefault() {}, stopPropagation() {} })
    await flush()
  }
  const changeInput = async (pattern, value) => {
    await flush()
    const matches = findInput(pattern)
    assert.ok(matches.length > 0, `input not found: ${pattern}`)
    matches[0].props.onChange?.({ target: { value } })
    await flush()
  }
  render()
  return {
    get tree() { return tree },
    updateProps(next) { Object.assign(props, next); render() },
    text: () => textOf(tree),
    findAll: (pred, rootNode = tree) => findAll(rootNode, pred),
    findButton,
    findInput,
    findSelect,
    clickButton,
    changeInput,
    flush,
    waitFor,
    unmount: () => reactShim.__resetRuntime(null),
  }
}

function mountEditor(props) {
  return mountComponent(mainModule.OrderEditor, props)
}

const PRODUCTS = {
  1: {
    id: 1, code: 'DEMO-001', name: '餐盒 A', unit: '箱', price_cents: 1000,
    units: [{ unit_id: 10, name: '箱', price_cents: 1000, ratio_to_main: '1' }],
  },
  2: {
    id: 2, code: 'DEMO-002', name: '餐盒 B', unit: '箱', price_cents: 2000,
    units: [{ unit_id: 20, name: '箱', price_cents: 2000, ratio_to_main: '1' }],
  },
  3: {
    id: 3, code: 'DEMO-003', name: '纸杯 C', unit: '包', price_cents: 500,
    units: [
      { unit_id: 30, name: '包', price_cents: 500, ratio_to_main: '0.05' },
      { unit_id: 31, name: '件', price_cents: 10000, ratio_to_main: '1' },
    ],
  },
}

function createContractServer() {
  let role = 'customer'
  let shippingSelectionEnabled = false
  let injectSubmit409Once = false
  let normalBusinessType = '正常'
  let giftBusinessType = '赠送'
  let businessTypeOptions = ['正常', '赠送', '促销', '样品']
  let heldQuoteQueue = []
  let heldSubmitQueue = []
  let nextOrderId = 100
  const ordersByRequestId = new Map()
  const orderViews = new Map()
  const resubmitReceipts = new Map()
  const drafts = new Map()
  const log = []

  function hasOutboundConflict(lines) {
    if (lines.length < 2) return false
    const norm = line => [
      String(line.warehouse ?? '').trim(),
      String(line.storage_location ?? '').trim(),
      String(line.outbound_method ?? '').trim(),
    ]
    const first = norm(lines[0])
    return lines.slice(1).some(line => {
      const current = norm(line)
      return current[0] !== first[0] || current[1] !== first[1] || current[2] !== first[2]
    })
  }

  function calculate(body, { isSubmit = false } = {}) {
    const items = Array.isArray(body.items) ? body.items : []
    if (role === 'customer') {
      if (body.manual_terms != null) {
        return { status: 403, body: { error: '当前账号无权执行此操作' } }
      }
      if (items.some(item => item.freight_unit_cents != null)) {
        return { status: 403, body: { error: '客户账号不能手填运费' } }
      }
    }

    const lines = []
    let totalCents = 0
    let freightCents = 0
    const normalByProduct = new Map()

    for (let index = 0; index < items.length; index++) {
      const item = items[index]
      const product = PRODUCTS[Number(item.product_id)]
      assert.ok(product, `unknown product_id ${item.product_id}`)
      const unitObj = product.units.find(u => u.unit_id === item.unit_id) ?? product.units[0]
      const qty = Number(item.quantity)
      const businessType = String(item.business_type ?? normalBusinessType).trim() || normalBusinessType
      const isGift = businessType === giftBusinessType
      const priceCents = isGift ? 0 : unitObj.price_cents
      let lineFreight = 0
      let freightSource = 'none'
      let freightUnitCents = null
      if (item.freight_unit_cents != null) {
        freightUnitCents = Number(item.freight_unit_cents)
        lineFreight = freightUnitCents * qty
        freightSource = 'manual'
      } else if (product.id === 1) {
        lineFreight = 400 * qty
        freightSource = 'rule'
      } else if (product.id === 3) {
        lineFreight = unitObj.name === '包' ? Math.round((qty / 20) * 300) : qty * 300
        freightSource = 'rule'
      }
      totalCents += priceCents * qty
      freightCents += lineFreight

      const baseLine = {
        row_key: item.row_key,
        product_id: product.id,
        code: product.code,
        name: product.name,
        unit_id: unitObj.unit_id,
        unit: unitObj.name,
        quantity: qty,
        price_cents: priceCents,
        discount_cents: 0,
        price_source: 'scheme',
        business_type: businessType,
        gift: isGift,
        freight_cents: lineFreight,
        freight_source: freightSource,
        ...(freightUnitCents != null ? { freight_unit_cents: freightUnitCents } : {}),
        warehouse: String(item.warehouse ?? '').trim(),
        storage_location: String(item.storage_location ?? '').trim(),
        outbound_method: String(item.outbound_method ?? '').trim(),
        note: String(item.note ?? ''),
        points: Number(item.points ?? 0),
      }
      if (role === 'staff') {
        baseLine.rule_source = isGift ? 'manual' : ''
        baseLine.contract_detail = {
          configured: true,
          business_type: businessType,
          rebate_unit_cents: 0,
          rebate_total_cents: 0,
          freight_unit_cents: freightUnitCents,
          freight_total_cents: lineFreight,
          mapped: ['business_type', 'freight_total_cents'],
        }
      }
      lines.push(baseLine)

      if (businessType === normalBusinessType && !item.legacy_gift) {
        if (!normalByProduct.has(product.id)) normalByProduct.set(product.id, [])
        normalByProduct.get(product.id).push({ item, index, product })
      }
    }

    const providedGiftDetails = Array.isArray(body.manual_terms?.gift_details) ? body.manual_terms.gift_details : []
    const detailByKey = new Map()
    for (const detail of providedGiftDetails) {
      if (detail?.row_key) detailByKey.set(String(detail.row_key), detail)
    }

    const activeConflictingKeys = new Set()
    const customerConflictErrors = []
    let autoGiftSeq = 0
    const usedRowKeys = new Set(lines.map(l => l.row_key).filter(Boolean))

    for (const [productId, entries] of normalByProduct.entries()) {
      const totalQty = entries.reduce((sum, entry) => sum + Number(entry.item.quantity), 0)
      if ((productId === 1 || productId === 2) && totalQty >= 10) {
        const conflict = hasOutboundConflict(entries.map(entry => entry.item))
        if (role === 'customer' && conflict) {
          for (const entry of entries) {
            customerConflictErrors.push({
              index: entry.index,
              product_id: productId,
              product_name: entry.product.name,
              code: 'gift_assignment_conflict',
              message: CUSTOMER_CONFLICT_MSG,
            })
          }
          continue
        }
        const segments = productId === 1
          ? [{ seg: 0, businessType: giftBusinessType, qty: 1 }, { seg: 1, businessType: '促销', qty: 1 }]
          : [{ seg: 0, businessType: giftBusinessType, qty: 1 }]
        for (const segment of segments) {
          const staffKey = `gift-${productId}-${productId}-s${segment.seg}`
          const product = PRODUCTS[productId]
          const lineFreight = productId === 1 ? 400 * segment.qty : 0
          freightCents += lineFreight

          if (role === 'customer') {
            autoGiftSeq++
            let customerKey = `auto-gift-${autoGiftSeq}`
            while (usedRowKeys.has(customerKey)) {
              autoGiftSeq++
              customerKey = `auto-gift-${autoGiftSeq}`
            }
            usedRowKeys.add(customerKey)
            const first = entries[0].item
            lines.push({
              row_key: customerKey,
              product_id: product.id,
              code: product.code,
              name: product.name,
              unit_id: product.units[0].unit_id,
              unit: product.units[0].name,
              quantity: segment.qty,
              price_cents: 0,
              discount_cents: 0,
              business_type: segment.businessType,
              gift: true,
              freight_cents: lineFreight,
              freight_source: lineFreight > 0 ? 'rule' : 'none',
              warehouse: String(first.warehouse ?? '').trim(),
              storage_location: String(first.storage_location ?? '').trim(),
              outbound_method: String(first.outbound_method ?? '').trim(),
              note: '搭赠',
              points: 0,
            })
          } else {
            let warehouse = ''
            let storageLocation = ''
            let outboundMethod = ''
            let requiresAssignment = false
            if (conflict) {
              activeConflictingKeys.add(staffKey)
              const matched = detailByKey.get(staffKey)
              const w = String(matched?.warehouse ?? '').trim()
              const s = String(matched?.storage_location ?? '').trim()
              const o = String(matched?.outbound_method ?? '').trim()
              if (w || s || o) {
                warehouse = w
                storageLocation = s
                outboundMethod = o
              } else {
                requiresAssignment = true
              }
            } else {
              const first = entries[0].item
              warehouse = String(first.warehouse ?? '').trim()
              storageLocation = String(first.storage_location ?? '').trim()
              outboundMethod = String(first.outbound_method ?? '').trim()
            }
            lines.push({
              row_key: staffKey,
              product_id: product.id,
              source_product_id: productId,
              source_row_keys: entries.map(entry => entry.item.row_key),
              code: product.code,
              name: product.name,
              unit_id: product.units[0].unit_id,
              unit: product.units[0].name,
              quantity: segment.qty,
              price_cents: 0,
              discount_cents: 0,
              business_type: segment.businessType,
              gift: true,
              rule_source: 'customer_gift_rule',
              policy: '买 10 箱赠 2 箱',
              requires_gift_assignment: requiresAssignment,
              freight_cents: lineFreight,
              freight_source: lineFreight > 0 ? 'rule' : 'none',
              warehouse,
              storage_location: storageLocation,
              outbound_method: outboundMethod,
              note: '买 10 箱赠 2 箱',
              points: 0,
              contract_detail: {
                configured: true,
                business_type: segment.businessType,
                rebate_unit_cents: 0,
                rebate_total_cents: 0,
                freight_total_cents: lineFreight,
                mapped: ['business_type', 'freight_total_cents'],
              },
            })
          }
        }
      }
    }

    if (customerConflictErrors.length > 0) {
      return {
        status: 400,
        body: { error: CUSTOMER_CONFLICT_MSG, line_errors: customerConflictErrors },
      }
    }

    if (role === 'staff' && isSubmit) {
      for (const detail of providedGiftDetails) {
        const key = String(detail?.row_key ?? '').trim()
        const w = String(detail?.warehouse ?? '').trim()
        const s = String(detail?.storage_location ?? '').trim()
        const o = String(detail?.outbound_method ?? '').trim()
        if (!key || (!w && !s && !o) || !activeConflictingKeys.has(key)) {
          return { status: 409, body: { error: STALE_GIFT_409_MSG } }
        }
      }
      if (lines.some(line => line.requires_gift_assignment)) {
        return { status: 400, body: { error: '同一商品存在不同仓库、货位或出库方式，请明确选择搭赠行归属后再提交' } }
      }
    }

    const snapshot = {
      customer_id: Number(body.customer_id),
      customer_name: '禾川商贸（模拟）',
      header: body.header,
      address: body.address ?? '',
      delivery_method: body.delivery_method ?? 'delivery',
      freight_mode: body.freight_mode ?? '',
      total_cents: totalCents,
      discount_cents: 0,
      freight_cents: freightCents,
      lines,
      ...(role === 'staff' ? { rebate_cents: 0, rebate_by_type: {} } : {}),
    }
    return { status: 200, body: snapshot }
  }

  const server = http.createServer(async (req, res) => {
    const chunks = []
    for await (const chunk of req) chunks.push(chunk)
    const rawBody = Buffer.concat(chunks).toString('utf8')
    const jsonBody = rawBody ? JSON.parse(rawBody) : undefined
    const url = new URL(req.url, 'http://127.0.0.1')
    log.push({ method: req.method, path: url.pathname, query: url.search, body: jsonBody })

    const send = (status, payload) => {
      res.writeHead(status, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(payload))
    }

    if (req.method === 'GET' && url.pathname === '/api/invoice-options') {
      return send(200, { options: [{ name: '专票 13%', rate: 13 }] })
    }
    if (req.method === 'POST' && url.pathname === '/api/sales-contracts') {
      return send(200, { order: { id: 91, number: 'SO-DEMO-91' } })
    }
    if (req.method === 'GET' && url.pathname.endsWith('/shipping-addresses')) {
      const customer_id = url.pathname.split('/')[3]
      if (customer_id === '3') return send(403, { error: '无权读取' })
      return send(200, { ok: true, customer_id, shipping_write_enabled: true,
        shipping_selection_enabled: shippingSelectionEnabled,
        addresses: customer_id === '1' ? [{ address_id: 'one', address_version: '1', is_default: true,
          recipient: '合成收件甲', address: '合成路', mobile: '13800000000', phone: null, postal_code: '000000' }] : [] })
    }
    if (req.method === 'GET' && url.pathname === '/api/customers') {
      if (!customerProfilesEnabled) {
        const record = { id: 1, name: '禾川商贸（模拟）', address: '杭州模拟地址 1 号' }
        return send(200, [record])
      }
      const id = url.searchParams.get('customer_id') ?? '1'
      const delay = customerProfileDelays.get(id)
      if (delay) await new Promise(resolve => setTimeout(resolve, delay))
      if (customerProfileFailures.has(id)) return send(503, { error: 'profile unavailable' })
      const record = id === '2'
        ? { id: 2, name: '南浦食品（模拟）', salesperson: '客户销售员乙', address: '上海模拟地址' }
        : { id: 1, name: '禾川商贸（模拟）', salesperson: '客户销售员甲', address: '杭州模拟地址 1 号' }
      return send(200, [record])
    }
    if (req.method === 'GET' && url.pathname.startsWith('/api/customers/')) {
      return send(200, { id: 1, name: '禾川商贸（模拟）', address: '杭州模拟地址 1 号' })
    }
    if (req.method === 'GET' && (url.pathname === '/api/catalog/business-types' || url.pathname === '/api/business-type-options')) {
      return send(200, { options: businessTypeOptions })
    }
    if (req.method === 'GET' && (url.pathname === '/api/catalog/logistics-companies' || url.pathname === '/api/logistics-companies')) {
      return send(200, { options: ['顺丰物流'] })
    }
    if (req.method === 'GET' && url.pathname === '/api/catalog') {
      if (url.searchParams.get('kind') === 'products') {
        return send(200, Object.values(PRODUCTS).map(p => ({ id: String(p.id), label: p.name, detail: p.code })))
      }
      return send(200, [
        { id: '1', label: '合成客户甲', salesperson: '客户销售员甲' },
        { id: '2', label: '合成客户乙', salesperson: '客户销售员乙' },
      ])
    }
    if (req.method === 'GET' && url.pathname === '/api/rebate-types') {
      return send(200, [])
    }
    if (req.method === 'GET' && url.pathname === '/api/products') {
      const productId = Number(url.searchParams.get('product_id'))
      return send(200, PRODUCTS[productId] ? [PRODUCTS[productId]] : Object.values(PRODUCTS))
    }
    if (req.method === 'POST' && url.pathname === '/api/quote') {
      if (jsonBody?.header?.date === '') return send(400, { error: '开单日期格式须为 YYYY-MM-DD' })
      const result = calculate(jsonBody, { isSubmit: false })
      if (heldQuoteQueue.length > 0) {
        const gate = heldQuoteQueue.shift()
        gate.markArrived(jsonBody, result)
        await gate.waitRelease
      }
      return send(result.status, result.body)
    }
    if (req.method === 'GET' && url.pathname === '/api/orders/93/contract-preview') {
      return send(200, { contract: {}, local_policy_summary: { order_rebate_cents: 344 }, detail_status: [],
        pending_verification: [], contract_write_notes: ['智邦合同明细未映射合计返利列：请配置 rebate_total'] })
    }
    if (req.method === 'GET' && url.pathname === '/api/orders/94/contract-lookup') {
      return send(200, { read_only: true, ownership: 'receipt_bound', number: 'SO-94',
        shipping: orderViews.get(94).lookupShipping })
    }
    if (req.method === 'GET' && /^\/api\/orders\/\d+$/.test(url.pathname)) {
      const id = Number(url.pathname.split('/').pop())
      const stored = orderViews.get(id)
      if (!stored) return send(404, { error: '订单不存在' })
      return send(200, stored)
    }
    if (req.method === 'POST' && /^\/api\/orders\/\d+\/actions$/.test(url.pathname)) {
      const id = Number(url.pathname.split('/')[3])
      const stored = orderViews.get(id)
      if (!stored) return send(404, { error: '订单不存在' })
      if (jsonBody === 'cancel') {
        const updated = {
          ...stored,
          order: { ...stored.order, state: 'cancelled' },
          can_edit: false,
          returned_privilege_blocked: false,
        }
        orderViews.set(id, updated)
        return send(200, updated)
      }
      return send(200, stored)
    }
    if (req.method === 'POST' && url.pathname === '/api/orders') {
      if (heldSubmitQueue.length > 0) {
        const gate = heldSubmitQueue.shift()
        gate.markArrived(jsonBody)
        await gate.waitRelease
      }
      if (injectSubmit409Once) {
        injectSubmit409Once = false
        return send(409, { error: STALE_GIFT_409_MSG })
      }
      const calc = calculate(jsonBody, { isSubmit: true })
      if (calc.status !== 200) return send(calc.status, calc.body)
      if (JSON.stringify(jsonBody.expected) !== JSON.stringify(calc.body)) {
        return send(409, { error: '订单资料已变化，请重新试算' })
      }
      if (ordersByRequestId.has(jsonBody.request_id)) {
        return send(200, ordersByRequestId.get(jsonBody.request_id))
      }
      const id = ++nextOrderId
      const record = {
        order: { id, number: `SO-20261217-${id}`, state: 'pending', customer_id: jsonBody.customer_id, return_revision: 0 },
        snapshot: calc.body,
      }
      ordersByRequestId.set(jsonBody.request_id, record)
      return send(200, record)
    }
    if (req.method === 'POST' && /^\/api\/orders\/\d+\/resubmit$/.test(url.pathname)) {
      const id = Number(url.pathname.split('/')[3])
      const stored = orderViews.get(id)
      const receiptKey = `${id}:${jsonBody?.input?.request_id ?? ''}`
      const bodySig = JSON.stringify(jsonBody)
      if (jsonBody?.input?.request_id && resubmitReceipts.has(receiptKey)) {
        const prior = resubmitReceipts.get(receiptKey)
        if (prior.bodySig !== bodySig) {
          return send(409, { error: '同一请求标识已用于其它重提内容，请刷新后重试' })
        }
        return send(200, stored ?? prior.response)
      }
      if (stored) {
        if (stored.order.state !== 'returned' || Number(jsonBody.return_revision) !== Number(stored.order.return_revision)) {
          return send(409, { error: '退回版本已变化，请刷新页面后重试' })
        }
        if (stored.serverEnforcePrivilege403) {
          return send(403, { error: '此退回订单包含超出当前账号权限的手工成交条件，请联系管理员处理' })
        }
      }
      const inputBody = jsonBody.input
      const calc = calculate(inputBody, { isSubmit: true })
      if (calc.status !== 200) return send(calc.status, calc.body)
      if (JSON.stringify(inputBody.expected) !== JSON.stringify(calc.body)) {
        return send(409, { error: '订单资料已变化，请重新试算' })
      }
      const nextRecord = {
        order: { id, number: stored?.order?.number ?? `SO-RET-${String(id).padStart(3, '0')}`, state: 'pending', return_revision: jsonBody.return_revision + 1 },
        snapshot: calc.body,
        can_edit: false,
        returned_privilege_blocked: false,
      }
      if (stored) orderViews.set(id, nextRecord)
      if (jsonBody?.input?.request_id) {
        resubmitReceipts.set(receiptKey, { bodySig, response: nextRecord })
      }
      return send(200, nextRecord)
    }
    if (req.method === 'PUT' && url.pathname.startsWith('/api/order-drafts/')) {
      const id = url.pathname.slice('/api/order-drafts/'.length)
      const details = jsonBody?.draft?.manual_terms?.gift_details ?? []
      for (const detail of details) {
        for (const field of ['warehouse', 'storage_location', 'outbound_method']) {
          if ([...String(detail?.[field] ?? '')].length > 100) {
            return send(400, { error: '赠品归属字段不能超过 100 字' })
          }
        }
      }
      const revision = (drafts.get(id)?.revision ?? 0) + 1
      const entry = { id, revision, draft: jsonBody.draft }
      drafts.set(id, entry)
      return send(200, entry)
    }
    return send(404, { error: `not found: ${req.method} ${url.pathname}` })
  })

  return {
    server,
    log,
    setRole(next) { role = next },
    setShippingSelection(enabled) { shippingSelectionEnabled = enabled },
    setBusinessTypes({ normal = '正常', gift = '赠送', options = ['正常', '赠送', '促销', '样品'] } = {}) {
      normalBusinessType = normal
      giftBusinessType = gift
      businessTypeOptions = options
    },
    setOrderView(id, view) { orderViews.set(Number(id), view) },
    getOrderView(id) { return orderViews.get(Number(id)) },
    clearOrders() { orderViews.clear(); resubmitReceipts.clear() },
    holdNextQuote() {
      let resolveArrived
      let release
      const arrived = new Promise(resolve => { resolveArrived = resolve })
      const waitRelease = new Promise(resolve => { release = resolve })
      heldQuoteQueue.push({
        markArrived: (body, result) => resolveArrived({ body, result }),
        waitRelease,
      })
      return { arrived, release }
    },
    holdNextSubmit() {
      let resolveArrived
      let release
      const arrived = new Promise(resolve => { resolveArrived = resolve })
      const waitRelease = new Promise(resolve => { release = resolve })
      heldSubmitQueue.push({ markArrived: resolveArrived, waitRelease })
      return { arrived, release }
    },
    inject409Once() { injectSubmit409Once = true },
    clearLog() { log.length = 0 },
  }
}

let contractServer = null
let baseUrl = ''
let controlledBeijingDate = ''
let intervalCallbacks = []
let windowListeners = new Map()
const originalFetch = globalThis.fetch
const originalWindow = globalThis.window
const originalDateTimeFormat = Intl.DateTimeFormat

before(async () => {
  rmSync(outdir, { recursive: true, force: true })
  mkdirSync(outdir, { recursive: true })
  const shimPath = path.join(outdir, 'react-shim.mjs')
  writeFileSync(shimPath, reactShimSource, 'utf8')
  await build({
    entryPoints: [path.join(root, 'src/main.jsx')],
    outfile: path.join(outdir, 'main.mjs'),
    bundle: true,
    format: 'esm',
    jsx: 'automatic',
    loader: { '.css': 'empty' },
    define: { __APP_VERSION__: '"1.0.24"' },
    plugins: [{
      name: 'test-react-shim',
      setup(buildApi) {
        const shimHref = pathToFileURL(shimPath).href
        buildApi.onResolve({ filter: /^react(\/jsx-runtime)?$/ }, () => ({ path: shimHref, external: true }))
        buildApi.onResolve({ filter: /^react-dom\/client$/ }, () => ({ path: shimHref, external: true }))
      },
    }],
    logLevel: 'silent',
  })
  reactShim = await import(pathToFileURL(shimPath).href)
  mainModule = await import(pathToFileURL(path.join(outdir, 'main.mjs')).href)

  contractServer = createContractServer()
  await new Promise(resolve => contractServer.server.listen(0, '127.0.0.1', resolve))
  const address = contractServer.server.address()
  baseUrl = `http://127.0.0.1:${address.port}`

  Intl.DateTimeFormat = class extends originalDateTimeFormat {
    constructor(locale, options) {
      super(locale, options)
      this.dateOptions = options
    }
    format(value) {
      if (controlledBeijingDate && this.dateOptions?.timeZone === 'Asia/Shanghai' && this.dateOptions?.day) return controlledBeijingDate
      return super.format(value)
    }
  }
  globalThis.window = {
    setTimeout: (fn, ms, ...args) => globalThis.setTimeout(fn, ms > 30 ? 25 : ms, ...args),
    clearTimeout: id => globalThis.clearTimeout(id),
    setInterval: fn => { intervalCallbacks.push(fn); return intervalCallbacks.length },
    clearInterval: id => { intervalCallbacks[id - 1] = null },
    addEventListener: (name, fn) => windowListeners.set(name, fn),
    removeEventListener: name => windowListeners.delete(name),
    confirm: () => true,
  }
  globalThis.fetch = (input, init) => {
    const url = typeof input === 'string' && input.startsWith('/') ? baseUrl + input : input
    return originalFetch(url, init)
  }
})

after(async () => {
  globalThis.fetch = originalFetch
  Intl.DateTimeFormat = originalDateTimeFormat
  controlledBeijingDate = ''
  intervalCallbacks = []
  windowListeners.clear()
  if (originalWindow === undefined) delete globalThis.window
  else globalThis.window = originalWindow
  if (contractServer) await new Promise(resolve => contractServer.server.close(resolve))
  rmSync(outdir, { recursive: true, force: true })
})

test('开单日期无效时禁用提交并守住键盘/退回入口，恢复有效日期重新试算', async () => {
  contractServer.setRole('customer')
  contractServer.clearLog()
  let saved = null
  const returned = {
    order: { id: 81, number: 'SO-RET-081', customer_id: 1, return_revision: 1, remark: '' },
    snapshot: { customer_name: '禾川商贸（模拟）', header: baseHeader(), lines: [
      { row_key: 'returned-line', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10,
        unit: '箱', quantity: 2, price_cents: 1000, business_type: '正常' },
    ], address: '', delivery_method: 'pickup', total_cents: 2000, freight_cents: 0 },
  }
  contractServer.setOrderView(81, returned)
  const editor = mountEditor({ returned, canDraft: false, canManual: false, canReadStaffOptions: false,
    username: 'customer', onSaved: value => { saved = value } })
  try {
    await editor.waitFor(() => !editor.findButton(/重新提交审核/)[0]?.props.disabled)
    const quotesBeforeInvalid = contractServer.log.filter(entry => entry.path === '/api/quote').length
    const dateInput = editor.findInput('开单日期')[0]
    dateInput.props.onChange({ target: { value: '' } })
    await editor.flush()
    const submit = editor.findButton(/重新提交审核/)[0]
    assert.equal(submit.props.disabled, true)
    assert.match(String(submit.props.title), /有效的开单日期/)
    assert.equal(contractServer.log.filter(entry => entry.path === '/api/quote').length, quotesBeforeInvalid, 'empty date sends no quote request')
    submit.props.onClick?.()
    await editor.flush()
    assert.equal(contractServer.log.filter(entry => entry.path.endsWith('/resubmit')).length, 0)
    assert.match(editor.text(), /请选择有效的开单日期/)
    editor.findInput('开单日期')[0].props.onChange({ target: { value: '2026-02-30' } })
    await editor.flush()
    assert.equal(editor.findButton(/重新提交审核/)[0].props.disabled, true, 'impossible calendar date stays blocked')
    editor.findButton(/重新提交审核/)[0].props.onClick?.()
    await editor.flush()
    assert.equal(contractServer.log.filter(entry => entry.path === '/api/quote' && entry.body.header.date === '2026-02-30').length, 0)
    assert.equal(contractServer.log.filter(entry => entry.path.endsWith('/resubmit')).length, 0)

    const staleQuote = contractServer.holdNextQuote()
    editor.findInput('开单日期')[0].props.onChange({ target: { value: '2026-12-30' } })
    await editor.flush()
    const staleRequest = await staleQuote.arrived
    assert.equal(staleRequest.body.header.date, '2026-12-30')
    editor.findInput('开单日期')[0].props.onChange({ target: { value: '' } })
    await editor.flush()
    staleQuote.release()
    await new Promise(resolve => setTimeout(resolve, 30))
    await editor.flush()
    assert.equal(editor.findButton(/重新提交审核/)[0].props.disabled, true, 'late quote cannot re-enable submit for an empty date')
    assert.equal(contractServer.log.filter(entry => entry.path.endsWith('/resubmit')).length, 0)

    editor.findInput('开单日期')[0].props.onChange({ target: { value: '2026-12-31' } })
    await editor.waitFor(() => !editor.findButton(/重新提交审核/)[0]?.props.disabled)
    assert.equal(contractServer.log.filter(entry => entry.path === '/api/quote').at(-1).body.header.date, '2026-12-31')
    await editor.clickButton(/重新提交审核/)
    await editor.waitFor(() => contractServer.log.some(entry => entry.path.endsWith('/resubmit')))
    const resubmit = contractServer.log.find(entry => entry.path.endsWith('/resubmit'))
    assert.equal(resubmit.body.input.header.date, '2026-12-31')
  } finally {
    editor.unmount()
  }
})

test('自动开单跨午夜聚焦在提交期间冻结日期，提交完成后同步并重新试算', async () => {
  contractServer.setRole('customer')
  contractServer.clearLog()
  controlledBeijingDate = '2026-12-29'
  let saved = null
  const editor = mountEditor({ repeated: {
    order: { id: 77, number: 'SO-REPEAT-077', customer_id: 1, remark: '' },
    snapshot: { customer_name: '禾川商贸（模拟）', header: baseHeader(), lines: [
      { row_key: 'repeat-line', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10,
        unit: '箱', quantity: 2, price_cents: 1000, business_type: '正常' },
    ], address: '', delivery_method: 'pickup', total_cents: 2000, freight_cents: 0 },
  }, canDraft: false, canManual: false, canReadStaffOptions: false,
    username: 'customer', onSaved: value => { saved = value } })
  try {
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)
    assert.equal(editor.findInput('开单日期')[0].props.value, '2026-12-29')
    const quoteAtStart = contractServer.log.filter(entry => entry.path === '/api/quote').at(-1)
    assert.equal(quoteAtStart.body.header.date, '2026-12-29')

    const delayedSubmit = contractServer.holdNextSubmit()
    const submitButton = editor.findButton(/提交审核/)[0]
    submitButton.props.onClick?.()
    const submitRequest = await delayedSubmit.arrived
    assert.equal(submitRequest.header.date, '2026-12-29')
    assert.equal(submitRequest.expected.header.date, '2026-12-29')
    controlledBeijingDate = '2026-12-30'
    intervalCallbacks.filter(Boolean).forEach(callback => callback())
    windowListeners.get('focus')?.()
    await editor.flush()
    assert.equal(editor.findInput('开单日期')[0].props.value, '2026-12-29', 'interval and focus must not change in-flight date')
    delayedSubmit.release()
    await editor.waitFor(() => saved !== null)
    await editor.flush()
    assert.equal(saved.snapshot.header.date, '2026-12-29')
    assert.equal(editor.findInput('开单日期')[0].props.value, '2026-12-30', 'after completion automatic mode catches up')
    assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true, 'new date requires its own quote')
    await editor.waitFor(() => contractServer.log.filter(entry => entry.path === '/api/quote').some(entry => entry.body.header.date === '2026-12-30'))
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)
  } finally {
    editor.unmount()
    controlledBeijingDate = ''
  }
})

test('自动开单在提交前已跨午夜时刷新日期和旧试算，第一次按键提交不发单', async () => {
  contractServer.setRole('customer')
  contractServer.clearLog()
  controlledBeijingDate = '2026-12-29'
  const repeated = {
    order: { id: 78, number: 'SO-REPEAT-078', customer_id: 1, remark: '' },
    snapshot: { customer_name: '禾川商贸（模拟）', header: baseHeader(), lines: [
      { row_key: 'repeat-line', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10,
        unit: '箱', quantity: 2, price_cents: 1000, business_type: '正常' },
    ], address: '', delivery_method: 'pickup', total_cents: 2000, freight_cents: 0 },
  }
  const editor = mountEditor({ repeated, canDraft: false, canManual: false, canReadStaffOptions: false, username: 'customer' })
  try {
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)
    controlledBeijingDate = '2026-12-30'
    intervalCallbacks.filter(Boolean).forEach(callback => callback())
    await editor.flush()
    const quotesBefore = contractServer.log.filter(entry => entry.path === '/api/quote').length
    const submit = editor.findButton(/提交审核/)[0]
    submit.props.onClick?.()
    await editor.flush()
    assert.equal(editor.findInput('开单日期')[0].props.value, '2026-12-30')
    assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true)
    assert.match(editor.text(), /正在根据当前开单内容更新价格与搭赠/)
    assert.equal(contractServer.log.filter(entry => entry.path === '/api/orders').length, 0)
    await editor.waitFor(() => contractServer.log.filter(entry => entry.path === '/api/quote').length > quotesBefore)
    assert.equal(contractServer.log.filter(entry => entry.path === '/api/quote').at(-1).body.header.date, '2026-12-30')
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)
  } finally {
    editor.unmount()
    controlledBeijingDate = ''
  }
})

test('订单详情按权限显示未映射提示，字段预览展开和收起不重复', async () => {
  const note = '智邦合同明细未映射合计返利列'
  for (const [identity, manage, notes, count] of [
    [{ staff: true, can_submit_contract: true }, true, [note, note], 1],
    [{ staff: true, can_lookup_contract: true, role: 'review_finance' }, true, [note], 1],
    [{ staff: true, can_lookup_contract: true }, true, [], 0],
    [{ staff: true }, true, [note], 0],
    [{ staff: true, can_lookup_contract: true }, false, [note], 0],
    [{ staff: false }, false, [note], 0],
  ]) {
    contractServer.setRole(identity.staff ? 'staff' : 'customer')
    contractServer.setOrderView(93, { order: { id: 93, number: 'SO-093', state: 'approved', zhibang_number: 'SO-093' },
      snapshot: { header: baseHeader(), lines: [], total_cents: 4000, freight_cents: 0 },
      can_manage_contract: manage, contract_write_notes: notes })
    const detail = mountComponent(mainModule.OrderDetail, { id: 93, identity, onBack() {} })
    try {
      await detail.waitFor(() => detail.text().includes('SO-093'))
      const occurrences = () => detail.text().split(note).length - 1
      assert.equal(occurrences(), count)
      const button = detail.findButton(/查看字段预览/)[0]
      if (count) {
        button.props.onClick()
        await detail.waitFor(() => detail.text().includes('rebate_total'))
        assert.equal(occurrences(), 1)
        detail.findButton(/收起字段预览/)[0].props.onClick()
        await detail.flush()
        assert.equal(occurrences(), 1)
        assert.doesNotMatch(detail.text(), /rebate_total/)
      } else if (notes.length) assert.equal(button, undefined)
    } finally {
      detail.unmount()
    }
  }
})

function baseHeader() {
  return {
    date: '2026-12-17',
    department: '',
    salesperson: 'customer',
    recipient: '',
    recipient_phone: '',
    discount_mode: 'amount',
    discount_value: 0,
    invoice_plan: 'immediate',
    invoice_type: '专票 13%',
    invoice_tax_rate: 13,
  }
}

test('客户混仓 5+5 A/B 试算即提示、取消保留原出库、确认仅清冲突商品、无 contract_detail 可提交与同 request_id 重放', async () => {
  contractServer.setRole('customer')
  contractServer.clearLog()
  let savedOrder = null

  const repeated = {
    order: { id: 50, number: 'SO-STAFF-50', customer_id: 1, remark: '' },
    snapshot: {
      customer_name: '禾川商贸（模拟）',
      header: baseHeader(),
      address: '杭州模拟地址 1 号',
      delivery_method: 'delivery',
      freight_mode: '公司承担公司自付',
      logistics_company: '顺丰物流',
      manual_terms: {
        reason: '员工特批',
        prices: [{ row_key: 'r1', product_id: 1, price_cents: 800 }],
        gifts: [{ product_id: 2, quantity: 1 }],
        gift_details: [{ row_key: 'gift-1-1-s0', warehouse: 'D仓' }],
      },
      lines: [
        { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 800, business_type: '促销', freight_source: 'manual', freight_unit_cents: 0, warehouse: 'A仓', storage_location: 'A1', outbound_method: '配送' },
        { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', freight_source: 'manual', freight_unit_cents: 150, warehouse: 'B仓', storage_location: 'A1', outbound_method: '配送' },
        { row_key: 'r3', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 2, price_cents: 2000, business_type: '正常', freight_source: 'none', warehouse: 'C仓', storage_location: 'C1', outbound_method: '冷链' },
        { row_key: 'gift-1-1-s0', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 1, price_cents: 0, gift: true, line_origin: 'rule_gift', business_type: '赠送', rule_source: 'customer_gift_rule' },
        { row_key: 'gift-1-1-s1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 1, price_cents: 0, gift: true, line_origin: 'rule_gift', business_type: '促销', rule_source: 'customer_gift_rule' },
        { row_key: 'manual-g1', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 1, price_cents: 0, gift: true, line_origin: 'manual_gift', business_type: '赠送', rule_source: 'manual' },
      ],
    },
  }

  const editor = mountEditor({
    customerId: 1,
    repeated,
    canDraft: false,
    canManual: false,
    canReadStaffOptions: false,
    username: 'customer',
    onSaved: saved => { savedOrder = saved },
  })
  try {
    await editor.waitFor(() => editor.text().includes(CUSTOMER_CONFLICT_MSG))
    const firstQuote = contractServer.log.find(entry => entry.path === '/api/quote')
    assert.ok(firstQuote, 'should issue initial quote')
    assert.equal(firstQuote.body.manual_terms, undefined, 'customer must never send manual_terms')
    assert.equal(firstQuote.body.logistics_company, undefined, 'customer must not send staff logistics_company')
    assert.equal(firstQuote.body.items.length, 3, 'customer repeat restores only 3 purchased lines, excluding all gifts')
    assert.ok(firstQuote.body.items.every(item => item.business_type === '正常'), 'customer strips staff business_type override')
    assert.ok(firstQuote.body.items.every(item => item.freight_unit_cents === undefined), 'customer strips staff manual freight including 0')
    assert.deepEqual(firstQuote.body.items.map(item => item.warehouse), ['A仓', 'B仓', 'C仓'], 'historical outbound preserved on first quote')

    assert.match(editor.text(), /餐盒 A（第 1、2 行）/)
    assert.match(editor.text(), /出库信息冲突/)
    assert.doesNotMatch(editor.text(), /待修复/)
    const submitBefore = editor.findButton(/提交审核/)[0]
    assert.equal(submitBefore.props.disabled, true, 'submit disabled while conflict exists')

    const quoteCountBeforeCancel = contractServer.log.filter(e => e.path === '/api/quote').length
    await editor.clickButton(/清除此商品出库信息/)
    assert.match(editor.text(), /确认清除「餐盒 A」本次编辑中全部普通行的出库信息/)
    await editor.clickButton(/取消，保留原出库信息/)
    assert.doesNotMatch(editor.text(), /确认清除并重新试算/)
    assert.equal(contractServer.log.filter(e => e.path === '/api/quote').length, quoteCountBeforeCancel)

    await editor.clickButton(/清除此商品出库信息/)
    await editor.clickButton(/确认清除并重新试算/)
    await editor.waitFor(() => {
      const btn = editor.findButton(/提交审核/)[0]
      return btn && !btn.props.disabled
    })

    const quotes = contractServer.log.filter(e => e.path === '/api/quote')
    const afterClearQuote = quotes[quotes.length - 1]
    assert.deepEqual(afterClearQuote.body.items.map(item => [item.product_id, item.warehouse, item.storage_location, item.outbound_method]), [
      [1, '', '', ''],
      [1, '', '', ''],
      [2, 'C仓', 'C1', '冷链'],
    ], 'clearing product 1 keeps product 2 historical outbound intact')

    assert.match(editor.text(), /搭赠/)
    assert.match(editor.text(), /¥140\.00/)
    assert.doesNotMatch(editor.text(), /合同明细字段未配置|将写入智邦合同|写入合同|拆分档位/)

    await editor.clickButton(/提交审核/)
    await editor.waitFor(() => savedOrder !== null)
    const orderReq = contractServer.log.find(e => e.method === 'POST' && e.path === '/api/orders')
    assert.ok(orderReq, 'POST /api/orders should be sent')
    assert.equal(orderReq.body.shipping_selection, null)
    assert.equal(orderReq.body.address, '')
    assert.ok(orderReq.body.expected.lines.every(line => line.contract_detail === undefined), 'customer expected has no contract_detail')
    assert.ok(orderReq.body.expected.lines.filter(l => l.gift).every(line => line.row_key.startsWith('auto-gift-') && line.note === '搭赠'))
    assert.equal(savedOrder.order.state, 'pending')

    const replay = await originalFetch(`${baseUrl}/api/orders`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(orderReq.body),
    })
    assert.equal(replay.status, 200)
    const replayedOrder = await replay.json()
    assert.equal(replayedOrder.order.id, savedOrder.order.id)
  } finally {
    editor.unmount()
  }
})

test('客户同仓 5+5 A/A 可提交、混仓 4+4 无赠不误拦、仅库位不同与空/非空 5+5 试算即拦', async () => {
  contractServer.setRole('customer')

  {
    contractServer.clearLog()
    let saved = null
    const editor = mountEditor({
      customerId: 1,
      repeated: {
        order: { id: 51, number: 'SO-51', customer_id: 1, remark: '' },
        snapshot: {
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          lines: [
            { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', warehouse: 'A仓' },
            { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', warehouse: 'A仓' },
          ],
        },
      },
      canDraft: false, canManual: false, canReadStaffOptions: false, username: 'customer',
      onSaved: value => { saved = value },
    })
    try {
      await editor.waitFor(() => {
        const btn = editor.findButton(/提交审核/)[0]
        return btn && !btn.props.disabled
      })
      assert.match(editor.text(), /已原样沿用原订单的出库信息/)
      await editor.clickButton(/提交审核/)
      await editor.waitFor(() => saved !== null)
      assert.equal(saved.snapshot.lines.filter(line => line.gift).length, 2)
    } finally {
      editor.unmount()
    }
  }

  {
    contractServer.clearLog()
    let saved = null
    const editor = mountEditor({
      customerId: 1,
      repeated: {
        order: { id: 52, number: 'SO-52', customer_id: 1, remark: '' },
        snapshot: {
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          lines: [
            { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 4, price_cents: 1000, business_type: '正常', warehouse: 'A仓' },
            { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 4, price_cents: 1000, business_type: '正常', warehouse: 'B仓' },
          ],
        },
      },
      canDraft: false, canManual: false, canReadStaffOptions: false, username: 'customer',
      onSaved: value => { saved = value },
    })
    try {
      await editor.waitFor(() => {
        const btn = editor.findButton(/提交审核/)[0]
        return btn && !btn.props.disabled
      })
      await editor.clickButton(/提交审核/)
      await editor.waitFor(() => saved !== null)
      assert.equal(saved.snapshot.lines.filter(line => line.gift).length, 0)
    } finally {
      editor.unmount()
    }
  }

  for (const pair of [
    [{ warehouse: 'A仓', storage_location: 'L1' }, { warehouse: 'A仓', storage_location: 'L2' }],
    [{ warehouse: '', storage_location: '' }, { warehouse: 'A仓', storage_location: '' }],
  ]) {
    const editor = mountEditor({
      customerId: 1,
      repeated: {
        order: { id: 53, number: 'SO-53', customer_id: 1, remark: '' },
        snapshot: {
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          lines: [
            { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', ...pair[0] },
            { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', ...pair[1] },
          ],
        },
      },
      canDraft: false, canManual: false, canReadStaffOptions: false, username: 'customer',
      onSaved: () => {},
    })
    try {
      await editor.waitFor(() => editor.text().includes(CUSTOMER_CONFLICT_MSG))
      assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true)
    } finally {
      editor.unmount()
    }
  }
})

test('客户退回单含权限外手工成交条件时提示管理员并阻断重提；干净本人退回单保留原 return_revision 重提', async () => {
  contractServer.setRole('customer')

  {
    contractServer.clearLog()
    const editor = mountEditor({
      customerId: 1,
      returned: {
        order: { id: 88, number: 'SO-RET-088', customer_id: 1, remark: '', return_revision: 3 },
        snapshot: {
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          lines: [
            { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', freight_source: 'manual', freight_unit_cents: 0 },
          ],
        },
      },
      canDraft: false, canManual: false, canReadStaffOptions: false, username: 'customer',
      onSaved: () => { throw new Error('must not save') },
    })
    try {
      await editor.waitFor(() => editor.text().includes('超出当前账号权限的手工成交条件'))
      const btn = editor.findButton(/重新提交审核/)[0]
      assert.equal(btn.props.disabled, true)
      assert.equal(contractServer.log.some(e => e.path.endsWith('/resubmit')), false)
    } finally {
      editor.unmount()
    }
  }

  {
    contractServer.clearLog()
    let saved = null
    const editor = mountEditor({
      customerId: 1,
      returned: {
        order: { id: 88, number: 'SO-RET-088', customer_id: 1, remark: '', return_revision: 3 },
        snapshot: {
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          lines: [
            { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', warehouse: 'A仓' },
            { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', warehouse: 'A仓' },
          ],
        },
      },
      canDraft: false, canManual: false, canReadStaffOptions: false, username: 'customer',
      onSaved: value => { saved = value },
    })
    try {
      await editor.waitFor(() => {
        const btn = editor.findButton(/重新提交审核/)[0]
        return btn && !btn.props.disabled
      })
      await editor.clickButton(/重新提交审核/)
      await editor.waitFor(() => saved !== null)
      const req = contractServer.log.find(e => e.path === '/api/orders/88/resubmit')
      assert.ok(req)
      assert.equal(req.body.return_revision, 3)
    } finally {
      editor.unmount()
    }
  }
})

test('员工 A/B 指定赠品 D 后保持同行键换仓成 A/C：立即失效 D 且后续试算请求绝不带回 D，保留无关商品 Z，重新确认 E 后可提交', async () => {
  contractServer.setRole('staff')
  contractServer.clearLog()
  let saved = null

  const draftEntry = {
    id: 'draft-ab-ac',
    revision: 1,
    draft: {
      customer_id: 1,
      customer_name: '禾川商贸（模拟）',
      header: baseHeader(),
      address: '杭州模拟地址 1 号',
      delivery_method: 'delivery',
      logistics_company: '顺丰物流',
      items: [
        { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'A仓' },
        { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'B仓' },
        { row_key: 'r3', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'X仓' },
        { row_key: 'r4', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'Y仓' },
      ],
    },
  }

  const editor = mountEditor({
    draftEntry,
    canDraft: true,
    canManual: true,
    canReadStaffOptions: true,
    username: 'admin',
    onSaved: value => { saved = value },
  })
  try {
    await editor.waitFor(() => editor.findButton(/确认赠品归属/).length === 3)
    assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true)

    const whInputs1 = editor.findInput(/餐盒 A赠品仓库/)
    assert.equal(whInputs1.length, 2)
    whInputs1[0].props.onChange({ target: { value: 'D仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => contractServer.log.some(e => e.path === '/api/quote' && e.body.manual_terms?.gift_details?.some(d => d.row_key === 'gift-1-1-s0' && d.warehouse === 'D仓')))

    await editor.waitFor(() => editor.findInput(/餐盒 A赠品仓库/).length >= 1)
    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'D仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => contractServer.log.some(e => e.path === '/api/quote' && e.body.manual_terms?.gift_details?.some(d => d.row_key === 'gift-1-1-s1' && d.warehouse === 'D仓')))

    await editor.waitFor(() => editor.findInput(/餐盒 B赠品仓库/).length === 1)
    editor.findInput(/餐盒 B赠品仓库/)[0].props.onChange({ target: { value: 'Z仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()

    await editor.waitFor(() => {
      const btn = editor.findButton(/提交审核/)[0]
      return btn && !btn.props.disabled
    })

    const detailToggles = editor.findAll(n => n.type === 'button' && n.props?.['aria-controls'] === 'line-detail-r2')
    assert.equal(detailToggles.length, 1)
    detailToggles[0].props.onClick()
    await editor.flush()

    const r2WarehouseInputs = editor.findAll(n => n.type === 'input' && n.props?.['aria-label'] === '餐盒 A仓库')
    assert.equal(r2WarehouseInputs.length, 1)
    assert.equal(r2WarehouseInputs[0].props.value, 'B仓')

    const quotesBeforeChange = contractServer.log.filter(e => e.path === '/api/quote').length
    r2WarehouseInputs[0].props.onChange({ target: { value: 'C仓' } })

    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeChange && editor.findButton(/确认赠品归属/).length === 2)
    const afterChangeQuotes = contractServer.log.filter(e => e.path === '/api/quote').slice(quotesBeforeChange)
    for (const req of afterChangeQuotes) {
      const details = req.body.manual_terms?.gift_details ?? []
      assert.equal(details.some(d => d.row_key.startsWith('gift-1-') || d.warehouse === 'D仓'), false, 'request after A/B -> A/C must NEVER carry stale D仓')
      assert.deepEqual(details, [{ row_key: 'gift-2-2-s0', warehouse: 'Z仓', storage_location: '', outbound_method: '' }], 'unrelated product 2 attribution Z仓 must stay intact')
      const r2Item = req.body.items.find(item => item.row_key === 'r2')
      assert.equal(r2Item.warehouse, 'C仓')
    }
    assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true, 'submit must be blocked until re-confirmed')

    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'E仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => editor.findButton(/确认赠品归属/).length === 1)

    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'E仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => {
      const btn = editor.findButton(/提交审核/)[0]
      return btn && !btn.props.disabled
    })

    await editor.clickButton(/提交审核/)
    await editor.waitFor(() => saved !== null)
    const submitted = contractServer.log.find(e => e.method === 'POST' && e.path === '/api/orders')
    assert.ok(submitted)
    const submittedDetails = submitted.body.manual_terms.gift_details
    assert.ok(submittedDetails.every(d => d.warehouse !== 'D仓'))
    assert.equal(submittedDetails.find(d => d.row_key === 'gift-1-1-s0').warehouse, 'E仓')
    assert.equal(submittedDetails.find(d => d.row_key === 'gift-1-1-s1').warehouse, 'E仓')
    assert.equal(submittedDetails.find(d => d.row_key === 'gift-2-2-s0').warehouse, 'Z仓')
  } finally {
    editor.unmount()
  }
})

for (const direct of [true, false]) test(`员工明确选址后提交${direct ? '直开' : '财审'}订单`, async () => {
  contractServer.setRole('staff')
  contractServer.clearLog()
  contractServer.setShippingSelection(true)
  let saved = null
  const editor = mountEditor({
    canSubmitContract: direct, canReadStaffOptions: true, username: 'admin',
    onSaved: value => { saved = value },
    draftEntry: { id: '22222222-2222-4222-8222-222222222222', revision: 1, draft: {
      customer_id: 1, customer_name: '合成客户', delivery_method: 'delivery', logistics_company: '顺丰物流',
      header: baseHeader(), items: [{ row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10,
        unit: '箱', quantity: 10, business_type: '正常', warehouse: 'A仓' }],
    } },
  })
  try {
    const option = () => editor.findAll(node => node.type === 'input' && node.props.value === 'one')[0]
    await editor.waitFor(() => option())
    assert.equal(option().props.checked, false)
    option().props.onChange()
    const action = direct ? /开单并生成智邦合同/ : /提交审核/
    await editor.waitFor(() => option().props.checked && !editor.findButton(action)[0].props.disabled)
    await editor.clickButton(action)
    await editor.waitFor(() => saved !== null)
    const path = direct ? '/api/sales-contracts' : '/api/orders'
    const { body } = contractServer.log.find(entry => entry.method === 'POST' && entry.path === path)
    assert.deepEqual(body.shipping_selection, { address_id: 'one', address_version: '1' })
  } finally {
    contractServer.setShippingSelection(false)
    editor.unmount()
  }
})

test('直开合同不提交客户默认地址或旧草稿收货信息', async () => {
  contractServer.setRole('staff')
  contractServer.clearLog()
  let saved = null
  const editor = mountEditor({
    canSubmitContract: true, canReadStaffOptions: true, username: 'admin',
    onSaved: value => { saved = value },
    draftEntry: { id: '22222222-2222-4222-8222-222222222222', revision: 1, draft: {
      customer_id: 1, customer_name: '合成客户', delivery_method: 'delivery', logistics_company: '顺丰物流',
      header: { ...baseHeader(), recipient: '旧收件人', recipient_phone: '123456' }, address: '旧地址',
      items: [{ row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10,
        unit: '箱', quantity: 10, business_type: '正常', warehouse: 'A仓' }],
    } },
  })
  try {
    await editor.waitFor(() => editor.text().includes('合成收件甲') && !editor.findButton(/开单并生成智邦合同/)[0].props.disabled)
    await editor.clickButton(/开单并生成智邦合同/)
    await editor.waitFor(() => saved !== null)
    const { body } = contractServer.log.find(entry => entry.path === '/api/sales-contracts')
    assert.deepEqual([body.shipping_selection, body.address, body.header.recipient, body.header.recipient_phone], [null, '', '', ''])
  } finally {
    editor.unmount()
  }
})

test('员工从下拉切换客户后清空选址，切回也不恢复旧选择', async () => {
  contractServer.setRole('staff')
  contractServer.setShippingSelection(true)
  const editor = mountEditor({ canReadStaffOptions: true })
  const pick = async label => {
    editor.findAll(node => node.props?.role === 'combobox')[0].props.onFocus()
    const option = () => editor.findAll(node => node.props?.role === 'option' && textOf(node).includes(label))[0]
    await editor.waitFor(option)
    option().props.onClick()
    await editor.flush()
  }
  const address = () => editor.findAll(node => node.type === 'input' && node.props.value === 'one')[0]
  try {
    await pick('合成客户甲')
    await editor.waitFor(address)
    address().props.onChange()
    await editor.waitFor(() => address().props.checked)
    await pick('合成客户乙')
    assert.doesNotMatch(editor.text(), /合成收件甲/)
    await editor.waitFor(() => editor.text().includes('未维护收货地址'))
    await pick('合成客户甲')
    await editor.waitFor(address)
    assert.equal(address().props.checked, false)
  } finally {
    contractServer.setShippingSelection(false)
    editor.unmount()
  }
})

test('待审核订单保存结果未知时地址待核实，只读回查一致后再回查未确认不误报差异', async () => {
  contractServer.setRole('staff')
  contractServer.clearLog()
  const view = {
    order: { id: 94, number: 'SO-94', customer_id: 1, state: 'pending', shipping_status: 'conflict' },
    can_manage_contract: true, lookupShipping: 'address_matches_only',
    snapshot: { lines: [], header: baseHeader(), delivery_method: 'delivery', total_cents: 0 },
  }
  contractServer.setOrderView(94, view)
  const detail = mountComponent(mainModule.OrderDetail, { id: 94, identity: { staff: true, can_lookup_contract: true } })
  try {
    await detail.waitFor(() => detail.text().includes('核对原合同'))
    assert.match(detail.text(), /收货地址待核实/)
    assert.doesNotMatch(detail.text(), /存在差异|收货地址冲突/)
    await detail.clickButton(/核对原合同/)
    await detail.waitFor(() => detail.text().includes('回查地址一致，订单待审核'))
    assert.match(detail.text(), /保存结果仍未确认/)
    assert.doesNotMatch(detail.text(), /存在差异|收货地址冲突/)
    contractServer.setOrderView(94, { ...view, lookupShipping: 'unconfirmed' })
    await detail.clickButton(/核对原合同/)
    await detail.waitFor(() => detail.text().includes('创建回执已核对') && detail.text().includes('收货地址待核实'))
    assert.doesNotMatch(detail.text(), /回查地址一致/)
    contractServer.setOrderView(94, { ...view, lookupShipping: 'readback_mismatch' })
    await detail.clickButton(/核对原合同/)
    await detail.waitFor(() => detail.text().includes('收货地址冲突，请人工核对'))
    assert.doesNotMatch(detail.text(), /回查地址一致|收货地址待核实/)
    assert.equal(contractServer.log.filter(entry => entry.method !== 'GET').length, 0)
  } finally {
    detail.unmount()
  }
})

test('切换客户时只读默认地址不带入空列表或无权客户', async () => {
  contractServer.setRole('customer')
  const editor = mountEditor({ customerId: 1 })
  try {
    await editor.waitFor(() => editor.text().includes('合成收件甲'))
    editor.updateProps({ customerId: 2 })
    assert.doesNotMatch(editor.text(), /合成收件甲/)
    await editor.waitFor(() => editor.text().includes('暂无收货地址'))
    editor.updateProps({ customerId: 3 })
    await editor.waitFor(() => editor.text().includes('无权读取'))
    assert.doesNotMatch(editor.text(), /合成收件甲/)
  } finally {
    editor.unmount()
  }
})

test('员工开单选客、换客、清空与迟到资料响应只应用当前客户销售人员', async () => {
  contractServer.setRole('staff')
  customerProfilesEnabled = true
  customerProfileDelays.clear()
  customerProfileFailures.clear()
  const editor = mountEditor({ canDraft: true, canManual: true, canReadStaffOptions: true, username: 'admin' })
  const customerChooser = () => editor.findAll(node => node.type === 'input' && node.props.role === 'combobox')[0]
  const salespersonInput = () => editor.findAll(node => node.type === 'input' && node.props.value !== undefined && !node.props.role && node.props.maxLength === 100).at(-1)
  const select = async id => {
    await editor.flush()
    const chooser = customerChooser()
    chooser.props.onFocus?.()
    await editor.flush()
    await editor.waitFor(() => editor.findAll(node => node.type === 'li').length > 0)
    const match = editor.findAll(node => node.type === 'li' && textOf(node).includes(id === '1' ? '合成客户甲' : '合成客户乙'))[0]
    assert.ok(match, 'customer option should be rendered')
    match.props.onClick?.({ preventDefault() {} })
    await editor.flush()
  }
  try {
    await select('1')
    await editor.waitFor(() => salespersonInput()?.props.value === '客户销售员甲')
    await select('2')
    await editor.waitFor(() => salespersonInput()?.props.value === '客户销售员乙')

    customerProfileDelays.set('1', 260)
    customerProfileDelays.set('2', 20)
    await select('1')
    await select('2')
    await editor.waitFor(() => salespersonInput()?.props.value === '客户销售员乙')
    await new Promise(resolve => setTimeout(resolve, 300))
    await editor.flush()
    assert.equal(salespersonInput().props.value, '客户销售员乙', 'late profile response from old customer must not overwrite current customer')

    const clear = editor.findButton('清除订货客户')[0] ?? editor.findButton('清除客户')[0] ?? editor.findAll(node => node.type === 'button' && node.props['aria-label']?.includes('清除订货客户'))[0]
    assert.ok(clear)
    clear.props.onClick?.({ preventDefault() {} })
    await editor.flush()
    await editor.waitFor(() => salespersonInput()?.props.value === '')
    assert.notEqual(salespersonInput().props.value, 'admin')

    customerProfileDelays.clear()
    customerProfileFailures.add('2')
    await select('1')
    await editor.waitFor(() => salespersonInput()?.props.value === '客户销售员甲')
    await select('2')
    await editor.waitFor(() => /profile unavailable/.test(editor.text()))
    assert.equal(salespersonInput().props.value, '')
    assert.notEqual(salespersonInput().props.value, 'admin')
  } finally {
    customerProfilesEnabled = false
    customerProfileDelays.clear()
    customerProfileFailures.clear()
    editor.unmount()
  }
})

test('员工三字段全空归属草稿恢复后单次试算 200 立即退出计算中，可继续提交与存草稿（不发仅空条款）', async () => {
  contractServer.setRole('staff')
  contractServer.clearLog()
  let saved = null

  const editor = mountEditor({
    draftEntry: {
      id: '11111111-1111-4111-8111-111111111111',
      revision: 1,
      draft: {
        shipping_selection: { address_id: 'old', address_version: '1' },
        customer_id: 1,
        customer_name: '禾川商贸（模拟）',
        header: baseHeader(),
        address: '杭州模拟地址 1 号',
        delivery_method: 'delivery',
        logistics_company: '顺丰物流',
        items: [
          { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 10, business_type: '正常', warehouse: 'A仓' },
        ],
        manual_terms: {
          reason: '',
          prices: [],
          gifts: [],
          gift_details: [{ row_key: 'gift-2-stale-empty-s0', warehouse: '', storage_location: '', outbound_method: '' }],
        },
      },
    },
    canDraft: true,
    canManual: true,
    canReadStaffOptions: true,
    username: 'admin',
    onSaved: value => { saved = value },
  })
  try {
    await editor.waitFor(() => {
      const btn = editor.findButton(/提交审核/)[0]
      return btn && !btn.props.disabled
    })
    const quotes = contractServer.log.filter(e => e.path === '/api/quote')
    assert.equal(quotes.length, 1, 'should settle on single 200 quote without looping or getting stuck')
    assert.equal(quotes[0].body.manual_terms, undefined, 'empty-only gift_details must not be sent')
    assert.equal(quotes[0].body.shipping_selection, null)
    assert.match(editor.text(), /旧草稿含收货信息/)
    const originalConfirm = window.confirm
    try {
      window.confirm = () => false
      await editor.clickButton(/保存草稿/)
      await editor.clickButton(/提交审核/)
      assert.equal(contractServer.log.some(e => e.method === 'PUT' || e.path === '/api/orders'), false)
    } finally {
      window.confirm = originalConfirm
    }
    assert.doesNotMatch(editor.text(), /正在根据当前开单内容更新价格与搭赠/)
    assert.doesNotMatch(editor.text(), /计算中/)
    assert.match(editor.text(), /¥100\.00/)

    await editor.clickButton(/保存草稿/)
    await editor.waitFor(() => editor.text().includes('草稿已保存'))
    const putDraft = contractServer.log.find(e => e.method === 'PUT' && e.path.startsWith('/api/order-drafts/'))
    assert.equal(putDraft.body.draft.manual_terms, undefined)
    assert.equal(putDraft.body.draft.shipping_selection, null)
    assert.equal(putDraft.body.draft.address, '')
    assert.doesNotMatch(editor.text(), /旧草稿含收货信息/)

    await editor.clickButton(/提交审核/)
    await editor.waitFor(() => saved !== null)
    assert.equal(saved.order.state, 'pending')
  } finally {
    editor.unmount()
  }
})

test('员工过期有效 D 同仓裁剪重算收敛、消失 101 码点不卡死、仍冲突 101 码点拦提交/存草稿并可修复、409 归属过期保提示并重算', async () => {
  contractServer.setRole('staff')

  {
    contractServer.clearLog()
    let saved = null
    const editor = mountEditor({
      draftEntry: {
        id: 'draft-stale-d',
        revision: 1,
        draft: {
          customer_id: 1,
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          logistics_company: '顺丰物流',
          items: [
            { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'A仓' },
            { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'A仓' },
          ],
          manual_terms: {
            reason: '',
            prices: [],
            gifts: [],
            gift_details: [{ row_key: 'gift-1-1-s0', warehouse: 'D仓', storage_location: '', outbound_method: '' }],
          },
        },
      },
      canDraft: true, canManual: true, canReadStaffOptions: true, username: 'admin',
      onSaved: value => { saved = value },
    })
    try {
      await editor.waitFor(() => {
        const btn = editor.findButton(/提交审核/)[0]
        return btn && !btn.props.disabled
      })
      const quotes = contractServer.log.filter(e => e.path === '/api/quote')
      assert.equal(quotes.length, 2)
      assert.equal(quotes[0].body.manual_terms.gift_details[0].warehouse, 'D仓')
      assert.equal(quotes[1].body.manual_terms, undefined)

      contractServer.inject409Once()
      const quotesBefore409 = contractServer.log.filter(e => e.path === '/api/quote').length
      await editor.clickButton(/提交审核/)
      await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBefore409 && editor.text().includes(STALE_GIFT_409_MSG))
      assert.match(editor.text(), new RegExp(STALE_GIFT_409_MSG))

      await editor.waitFor(() => !editor.findButton(/提交审核/)[0].props.disabled)
      await editor.clickButton(/提交审核/)
      await editor.waitFor(() => saved !== null)
    } finally {
      editor.unmount()
    }
  }

  {
    contractServer.clearLog()
    const editor = mountEditor({
      draftEntry: {
        id: 'draft-legacy-101-gone',
        revision: 1,
        draft: {
          customer_id: 1,
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          logistics_company: '顺丰物流',
          items: [
            { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 10, business_type: '正常', warehouse: 'A仓' },
          ],
          manual_terms: {
            reason: '',
            prices: [],
            gifts: [],
            gift_details: [{ row_key: 'gift-99-gone-s0', warehouse: '仓'.repeat(101), storage_location: '', outbound_method: '' }],
          },
        },
      },
      canDraft: true, canManual: true, canReadStaffOptions: true, username: 'admin',
      onSaved: () => {},
    })
    try {
      await editor.waitFor(() => !editor.findButton(/提交审核/)[0].props.disabled)
      assert.equal(contractServer.log.filter(e => e.path === '/api/quote').length, 1)
    } finally {
      editor.unmount()
    }
  }

  {
    contractServer.clearLog()
    const editor = mountEditor({
      draftEntry: {
        id: 'draft-legacy-101-active',
        revision: 1,
        draft: {
          customer_id: 1,
          customer_name: '禾川商贸（模拟）',
          header: baseHeader(),
          address: '杭州模拟地址 1 号',
          delivery_method: 'delivery',
          logistics_company: '顺丰物流',
          items: [
            { row_key: 'r3', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'X仓' },
            { row_key: 'r4', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'Y仓' },
          ],
          manual_terms: {
            reason: '',
            prices: [],
            gifts: [],
            gift_details: [{ row_key: 'gift-2-2-s0', warehouse: '仓'.repeat(101), storage_location: '', outbound_method: '' }],
          },
        },
      },
      canDraft: true, canManual: true, canReadStaffOptions: true, username: 'admin',
      onSaved: () => {},
    })
    try {
      await editor.waitFor(() => editor.text().includes('仓库不可超过 100 字（当前 101 字）'))
      await editor.waitFor(() => editor.findAll(n => n.type === 'button' && n.props?.['aria-controls'] === 'line-detail-gift-0').length > 0)
      assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true)
      assert.equal(editor.findButton(/保存草稿/)[0].props.disabled, true)
      const giftToggle = editor.findAll(n => n.type === 'button' && n.props?.['aria-controls'] === 'line-detail-gift-0')[0]
      giftToggle.props.onClick()
      await editor.flush()
      editor.findInput(/餐盒 B赠品仓库/)[0].props.onChange({ target: { value: 'Z仓' } })
      await editor.flush()
      editor.findButton(/确认赠品归属/)[0].props.onClick()
      await editor.waitFor(() => !editor.findButton(/提交审核/)[0].props.disabled && !editor.findButton(/保存草稿/)[0].props.disabled)
    } finally {
      editor.unmount()
    }
  }
})

test('正控：员工 20 包/件每件 3 元开 10 包自动 1.50 元，手填 0 改量保持 0，清空恢复 1.50 元', async () => {
  contractServer.setRole('staff')
  contractServer.clearLog()

  const editor = mountEditor({
    draftEntry: {
      id: 'draft-freight-pos',
      revision: 1,
      draft: {
        customer_id: 1,
        customer_name: '禾川商贸（模拟）',
        header: baseHeader(),
        address: '杭州模拟地址 1 号',
        delivery_method: 'delivery',
        logistics_company: '顺丰物流',
        items: [
          { row_key: 'r-cup', product_id: 3, code: 'DEMO-003', name: '纸杯 C', unit_id: 30, unit: '包', quantity: 10, business_type: '正常' },
        ],
      },
    },
    canDraft: true, canManual: true, canReadStaffOptions: true, username: 'admin',
    onSaved: () => {},
  })
  try {
    await editor.waitFor(() => editor.text().includes('¥1.50'))

    await editor.changeInput(/纸杯 C运费/, '0')
    await editor.waitFor(() => contractServer.log.some(e => e.path === '/api/quote' && e.body.items[0]?.freight_unit_cents === 0))
    await editor.changeInput(/纸杯 C数量/, '12')
    await editor.waitFor(() => contractServer.log.some(e => e.path === '/api/quote' && e.body.items[0]?.quantity === 12 && e.body.items[0]?.freight_unit_cents === 0))
    assert.match(editor.text(), /¥0\.00/)

    await editor.changeInput(/纸杯 C数量/, '10')
    await editor.changeInput(/纸杯 C运费/, '')
    await editor.waitFor(() => {
      const quotes = contractServer.log.filter(e => e.path === '/api/quote')
      const last = quotes[quotes.length - 1]
      return last && last.body.items[0]?.quantity === 10 && last.body.items[0]?.freight_unit_cents === undefined && editor.text().includes('¥1.50')
    })
  } finally {
    editor.unmount()
  }
})

test('P1 端到端：二次退回脱敏 40 元手调价订单，详情/回调/编辑器统一认顶层 returned_privilege_blocked，403 提示刷新联系管理员，保留取消与再次订购及普通重提重放/409', async () => {
  contractServer.setRole('customer')
  contractServer.setBusinessTypes()
  contractServer.clearOrders()
  contractServer.clearLog()

  const customerIdentity = {
    username: 'customer',
    staff: false,
    can_open_order: true,
    can_use_manual_terms: false,
    customer_id: 1,
  }

  // 二次退回脱敏 GET：表面为 catalog + rule 运费，无 manual_terms/catalog_price_cents，但顶层 returned_privilege_blocked=true。
  const secondReturnBlockedView = {
    order: { id: 88, number: 'SO-RET-088', customer_id: 1, state: 'returned', return_revision: 2, remark: '' },
    can_edit: true,
    can_review: false,
    can_delete: false,
    returned_privilege_blocked: true,
    serverEnforcePrivilege403: true,
    snapshot: {
      customer_name: '禾川商贸（模拟）',
      header: baseHeader(),
      address: '杭州模拟地址 1 号',
      delivery_method: 'delivery',
      total_cents: 4000,
      discount_cents: 0,
      freight_cents: 2000,
      lines: [
        { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 800, discount_cents: 0, price_source: 'catalog', freight_source: 'rule', freight_cents: 2000, gift: false, business_type: '正常' },
      ],
    },
  }
  contractServer.setOrderView(88, secondReturnBlockedView)

  // 1) 真实 OrderDetail：停用「修改后重新提交」并明示提示；强制调用回调也阻断；保留「再次订购」和「取消订单」。
  let editTriggered = 0
  let repeatPayload = null
  const detail = mountComponent(mainModule.OrderDetail, {
    id: 88,
    identity: customerIdentity,
    onBack: () => {},
    onEditReturned: () => { editTriggered++ },
    onRepeat: payload => { repeatPayload = payload },
  })
  try {
    await detail.waitFor(() => detail.text().includes('SO-RET-088'))
    const editBtn = detail.findButton(/修改后重新提交/)[0]
    assert.ok(editBtn, 'detail renders disabled resubmit button')
    assert.equal(editBtn.props.disabled, true, 'resubmit button must be disabled when returned_privilege_blocked=true')
    assert.match(String(editBtn.props.title ?? ''), /超出当前账号权限的手工成交条件/)
    assert.match(detail.text(), /超出当前账号权限的手工成交条件.*管理员/)

    // 绕过 disabled 直接调用 onClick 仍不触发 onEditReturned。
    editBtn.props.onClick?.()
    await detail.flush()
    assert.equal(editTriggered, 0, 'blocked detail button must not trigger onEditReturned')

    // 再次订购仍可用。
    const repeatBtn = detail.findButton(/再次订购/)[0]
    assert.ok(repeatBtn && !repeatBtn.props.disabled, '再次订购 must remain enabled')
    repeatBtn.props.onClick()
    await detail.flush()
    assert.equal(repeatPayload?.order?.id, 88)

    // 取消订单仍可用（依赖 can_edit）。
    const cancelBtn = detail.findButton(/取消订单/)[0]
    assert.ok(cancelBtn && !cancelBtn.props.disabled, '取消订单 must remain enabled')
    cancelBtn.props.onClick()
    await detail.waitFor(() => contractServer.getOrderView(88)?.order?.state === 'cancelled')
    assert.ok(contractServer.log.some(e => e.method === 'POST' && e.path === '/api/orders/88/actions' && e.body === 'cancel'))
  } finally {
    detail.unmount()
  }

  // 2) OrderDialog 回调守卫：即便子层误调用 onEditReturned，OrderDialog 也拒绝进入编辑器。
  contractServer.setOrderView(88, secondReturnBlockedView)
  let dialogEditTriggered = 0
  const dialog = mountComponent(mainModule.OrderDialog, {
    id: 88,
    identity: customerIdentity,
    onClose: () => {},
    onEditReturned: () => { dialogEditTriggered++ },
    onRepeat: () => {},
  })
  try {
    await dialog.waitFor(() => dialog.text().includes('SO-RET-088'))
    const editBtn = dialog.findButton(/修改后重新提交/)[0]
    assert.equal(editBtn.props.disabled, true)
    editBtn.props.onClick?.()
    await dialog.flush()
    assert.equal(dialogEditTriggered, 0)
  } finally {
    dialog.unmount()
  }

  // 3) 再次订购作为独立新单不受退回越权限制，可正常清员工条款并按新单提交 200。
  {
    contractServer.clearLog()
    let repeatedSaved = null
    const repeatEditor = mountEditor({
      customerId: 1,
      repeated: repeatPayload,
      canDraft: false,
      canManual: false,
      canReadStaffOptions: false,
      username: 'customer',
      onSaved: value => { repeatedSaved = value },
    })
    try {
      await repeatEditor.waitFor(() => !repeatEditor.findButton(/提交审核/)[0]?.props.disabled)
      await repeatEditor.clickButton(/提交审核/)
      await repeatEditor.waitFor(() => repeatedSaved !== null)
      assert.equal(repeatedSaved.order.state, 'pending')
    } finally {
      repeatEditor.unmount()
    }
  }

  // 4) 直接注入脱敏二次退回 GET（returned_privilege_blocked=true）到 OrderEditor：按钮禁用且零 /resubmit 请求。
  {
    contractServer.clearLog()
    const editor = mountEditor({
      customerId: 1,
      returned: secondReturnBlockedView,
      canDraft: false,
      canManual: false,
      canReadStaffOptions: false,
      username: 'customer',
      onSaved: () => { throw new Error('must not save blocked return') },
    })
    try {
      await editor.waitFor(() => editor.text().includes('超出当前账号权限的手工成交条件'))
      const submitBtn = editor.findButton(/重新提交审核/)[0]
      assert.equal(submitBtn.props.disabled, true)
      submitBtn.props.onClick?.()
      await editor.flush()
      assert.equal(contractServer.log.filter(e => e.path.endsWith('/resubmit')).length, 0)
    } finally {
      editor.unmount()
    }
  }

  // 5) 绕过 UI / 陈旧页面（returned_privilege_blocked=false）直打 /resubmit 收到后端 403：提示刷新并联系管理员、不自动重试、后端原单仍 4000 分不变。
  {
    contractServer.setOrderView(88, secondReturnBlockedView)
    contractServer.clearLog()
    const staleClientView = { ...secondReturnBlockedView, returned_privilege_blocked: false }
    const editor = mountEditor({
      customerId: 1,
      returned: staleClientView,
      canDraft: false,
      canManual: false,
      canReadStaffOptions: false,
      username: 'customer',
      onSaved: () => { throw new Error('must not save on 403') },
    })
    try {
      await editor.waitFor(() => !editor.findButton(/重新提交审核/)[0]?.props.disabled)
      await editor.clickButton(/重新提交审核/)
      await editor.waitFor(() => editor.text().includes('刷新') && editor.text().includes('管理员'))
      assert.equal(contractServer.log.filter(e => e.path === '/api/orders/88/resubmit').length, 1, 'must not auto-retry 403')
      assert.equal(contractServer.getOrderView(88).snapshot.total_cents, 4000, 'backend order total stays 4000 cents')
      assert.equal(contractServer.getOrderView(88).order.state, 'returned')
    } finally {
      editor.unmount()
    }
  }

  // 6) 旧后端缺失 returned_privilege_blocked 字段且仅有 catalog_price_cents 原价证据时，兼容回退同样在详情与编辑器阻断。
  {
    const legacyPriceDiffView = {
      order: { id: 89, number: 'SO-RET-089', customer_id: 1, state: 'returned', return_revision: 1, remark: '' },
      can_edit: true,
      snapshot: {
        customer_name: '禾川商贸（模拟）',
        header: baseHeader(),
        address: '杭州模拟地址 1 号',
        delivery_method: 'delivery',
        total_cents: 4000,
        discount_cents: 0,
        freight_cents: 0,
        lines: [
          { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 800, catalog_price_cents: 9200, discount_cents: 0, price_source: 'catalog', freight_source: 'rule', gift: false, business_type: '正常' },
        ],
      },
    }
    contractServer.setOrderView(89, legacyPriceDiffView)
    const legacyDetail = mountComponent(mainModule.OrderDetail, {
      id: 89,
      identity: customerIdentity,
      onBack: () => {},
      onEditReturned: () => { throw new Error('legacy blocked must not enter editor') },
      onRepeat: () => {},
    })
    try {
      await legacyDetail.waitFor(() => legacyDetail.text().includes('SO-RET-089'))
      assert.equal(legacyDetail.findButton(/修改后重新提交/)[0].props.disabled, true)
    } finally {
      legacyDetail.unmount()
    }
  }

  // 7) 仅含自动赠品 gift_details 的客户混仓退回单（returned_privilege_blocked=false）：不按手工越权误拦，走混仓冲突确认流且不回传员工归属。
  {
    contractServer.clearLog()
    let saved = null
    const giftDetailsOnlyReturned = {
      order: { id: 90, number: 'SO-RET-090', customer_id: 1, state: 'returned', return_revision: 1, remark: '' },
      can_edit: true,
      returned_privilege_blocked: false,
      snapshot: {
        customer_name: '禾川商贸（模拟）',
        header: baseHeader(),
        address: '杭州模拟地址 1 号',
        delivery_method: 'delivery',
        manual_terms: { reason: '', prices: [], gifts: [], gift_details: [{ row_key: 'gift-1-1-s0', warehouse: 'D仓' }] },
        lines: [
          { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', warehouse: 'A仓' },
          { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, business_type: '正常', warehouse: 'B仓' },
        ],
      },
    }
    contractServer.setOrderView(90, giftDetailsOnlyReturned)
    const editor = mountEditor({
      customerId: 1,
      returned: giftDetailsOnlyReturned,
      canDraft: false,
      canManual: false,
      canReadStaffOptions: false,
      username: 'customer',
      onSaved: value => { saved = value },
    })
    try {
      await editor.waitFor(() => editor.text().includes(CUSTOMER_CONFLICT_MSG))
      assert.doesNotMatch(editor.text(), /超出当前账号权限的手工成交条件/)
      const firstQuote = contractServer.log.find(e => e.path === '/api/quote')
      assert.equal(firstQuote.body.manual_terms, undefined, 'customer must not echo staff gift_details')
      await editor.clickButton(/清除此商品出库信息/)
      await editor.clickButton(/确认清除并重新试算/)
      await editor.waitFor(() => !editor.findButton(/重新提交审核/)[0]?.props.disabled)
      await editor.clickButton(/重新提交审核/)
      await editor.waitFor(() => saved !== null)
      assert.equal(saved.order.state, 'pending')
    } finally {
      editor.unmount()
    }
  }

  // 8) 普通客户退回单（returned_privilege_blocked=false）成功重提 200、同单同体幂等重放 200、同 ID 改版本 409、新 ID 旧版本 409。
  {
    contractServer.clearLog()
    const normalReturned = {
      order: { id: 91, number: 'SO-RET-091', customer_id: 1, state: 'returned', return_revision: 1, remark: '' },
      can_edit: true,
      returned_privilege_blocked: false,
      snapshot: {
        customer_name: '禾川商贸（模拟）',
        header: baseHeader(),
        address: '杭州模拟地址 1 号',
        delivery_method: 'delivery',
        total_cents: 5000,
        discount_cents: 0,
        freight_cents: 2000,
        lines: [
          { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, price_cents: 1000, price_source: 'scheme', freight_source: 'rule', business_type: '正常' },
        ],
      },
    }
    contractServer.setOrderView(91, normalReturned)
    let saved = null
    const editor = mountEditor({
      customerId: 1,
      returned: normalReturned,
      canDraft: false,
      canManual: false,
      canReadStaffOptions: false,
      username: 'customer',
      onSaved: value => { saved = value },
    })
    try {
      await editor.waitFor(() => !editor.findButton(/重新提交审核/)[0]?.props.disabled)
      await editor.clickButton(/重新提交审核/)
      await editor.waitFor(() => saved !== null)
      const resubmitReq = contractServer.log.find(e => e.path === '/api/orders/91/resubmit')
      assert.ok(resubmitReq)

      // 同单同体幂等重放 200。
      const replaySame = await originalFetch(`${baseUrl}/api/orders/91/resubmit`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(resubmitReq.body),
      })
      assert.equal(replaySame.status, 200)

      // 同 request_id 改版本 -> 409。
      const conflictReuse = await originalFetch(`${baseUrl}/api/orders/91/resubmit`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...resubmitReq.body, return_revision: 99 }),
      })
      assert.equal(conflictReuse.status, 409)

      // 新 request_id 旧版本 -> 409。
      const conflictStale = await originalFetch(`${baseUrl}/api/orders/91/resubmit`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          ...resubmitReq.body,
          input: { ...resubmitReq.body.input, request_id: 'fresh-stale-req-id' },
        }),
      })
      assert.equal(conflictStale.status, 409)
    } finally {
      editor.unmount()
    }
  }
})

test('P2 端到端（默认类型）：新增同品来源 C 首次预览仅发 Z，取消仍保留 D/D/Z，预览样品与手赠不清正常段，确认后首请求仅发 Z 且重新确认后可提交', async () => {
  contractServer.setRole('staff')
  contractServer.setBusinessTypes()
  contractServer.clearLog()
  let saved = null

  const editor = mountEditor({
    draftEntry: {
      id: 'draft-p2-preview',
      revision: 1,
      draft: {
        customer_id: 1,
        customer_name: '禾川商贸（模拟）',
        header: baseHeader(),
        address: '杭州模拟地址 1 号',
        delivery_method: 'delivery',
        logistics_company: '顺丰物流',
        items: [
          { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'A仓' },
          { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'B仓' },
          { row_key: 'r3', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'X仓' },
          { row_key: 'r4', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '正常', warehouse: 'Y仓' },
        ],
        manual_terms: {
          reason: '',
          prices: [],
          gifts: [],
          gift_details: [
            { row_key: 'gift-1-1-s0', warehouse: 'D仓', storage_location: '', outbound_method: '' },
            { row_key: 'gift-1-1-s1', warehouse: 'D仓', storage_location: '', outbound_method: '' },
            { row_key: 'gift-2-2-s0', warehouse: 'Z仓', storage_location: '', outbound_method: '' },
          ],
        },
      },
    },
    canDraft: true,
    canManual: true,
    canReadStaffOptions: true,
    username: 'admin',
    onSaved: value => { saved = value },
  })

  function findLineDialog() {
    return editor.findAll(n => n.type === 'dialog' && String(n.props?.className ?? '').includes('line-dialog'))[0]
  }
  function findDialogLabeledControl(dialogNode, labelPrefix, controlType) {
    const labels = editor.findAll(n => n.type === 'label' && textOf(n).startsWith(labelPrefix), dialogNode)
    assert.ok(labels.length > 0, `label not found in dialog: ${labelPrefix}`)
    const controls = editor.findAll(n => n.type === controlType, labels[0])
    assert.ok(controls.length > 0, `${controlType} not found under label: ${labelPrefix}`)
    return controls[0]
  }
  async function openDialogAndPickProduct1() {
    await editor.clickButton(/添加商品/)
    const dlg = findLineDialog()
    const combo = editor.findAll(n => n.type === 'input' && n.props?.role === 'combobox', dlg)[0]
    assert.ok(combo, 'CatalogSelect combobox found')
    combo.props.onFocus()
    await editor.waitFor(() => editor.findAll(n => n.type === 'li' && n.props?.role === 'option' && textOf(n).includes('餐盒 A'), findLineDialog()).length > 0)
    const option = editor.findAll(n => n.type === 'li' && n.props?.role === 'option' && textOf(n).includes('餐盒 A'), findLineDialog())[0]
    option.props.onClick()
    await editor.waitFor(() => !findDialogLabeledControl(findLineDialog(), '数量', 'input').props.disabled)
  }
  async function closeLineDialog() {
    const dlg = findLineDialog()
    dlg.props.onClose?.()
    await editor.flush()
  }

  try {
    // 初始就绪：D/D/Z 均已生效。
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)
    const initialQuotes = contractServer.log.filter(e => e.path === '/api/quote')
    assert.deepEqual(
      initialQuotes[initialQuotes.length - 1].body.manual_terms.gift_details.map(d => [d.row_key, d.warehouse]),
      [['gift-1-1-s0', 'D仓'], ['gift-1-1-s1', 'D仓'], ['gift-2-2-s0', 'Z仓']],
    )

    // 1) 打开弹窗新增同品 1、仓库 C：首个预览请求即只发 Z，绝不发 D。
    const quotesBeforePreview = contractServer.log.filter(e => e.path === '/api/quote').length
    await openDialogAndPickProduct1()
    findDialogLabeledControl(findLineDialog(), '仓库', 'input').props.onChange({ target: { value: 'C仓' } })
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforePreview)
    const previewReq = contractServer.log.filter(e => e.path === '/api/quote')[quotesBeforePreview]
    assert.equal(previewReq.body.items.length, 5)
    assert.equal(previewReq.body.items[4].warehouse, 'C仓')
    assert.deepEqual(
      previewReq.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]) ?? [],
      [['gift-2-2-s0', 'Z仓']],
      'first preview of adding C must send ONLY Z and never D',
    )

    // 2) 在弹窗里切到「样品」再切到「赠送」：均属非来源行，预览应保留 D/D/Z。
    const quotesBeforeSample = contractServer.log.filter(e => e.path === '/api/quote').length
    findDialogLabeledControl(findLineDialog(), '业务类型', 'select').props.onChange({ target: { value: '样品' } })
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeSample)
    const samplePreview = contractServer.log.filter(e => e.path === '/api/quote').at(-1)
    assert.deepEqual(
      samplePreview.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]),
      [['gift-1-1-s0', 'D仓'], ['gift-1-1-s1', 'D仓'], ['gift-2-2-s0', 'Z仓']],
      'previewing 样品 must keep D/D/Z intact',
    )
    const quotesBeforeGift = contractServer.log.filter(e => e.path === '/api/quote').length
    findDialogLabeledControl(findLineDialog(), '业务类型', 'select').props.onChange({ target: { value: '赠送' } })
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeGift)
    const giftPreview = contractServer.log.filter(e => e.path === '/api/quote').at(-1)
    assert.deepEqual(
      giftPreview.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]),
      [['gift-1-1-s0', 'D仓'], ['gift-1-1-s1', 'D仓'], ['gift-2-2-s0', 'Z仓']],
      'previewing manual 赠送 must keep D/D/Z intact',
    )

    // 3) 取消关闭弹窗：父状态仍保持 D/D/Z 无副作用（改备注触发一次主试算直接核对发出内容）。
    await closeLineDialog()
    const quotesBeforeCancelVerify = contractServer.log.filter(e => e.path === '/api/quote').length
    const remarkArea = editor.findAll(n => n.type === 'textarea' && n.props?.['aria-label'] === '订单备注')[0]
    remarkArea.props.onChange({ target: { value: '取消弹窗后核对' } })
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeCancelVerify)
    const afterCancelQuote = contractServer.log.filter(e => e.path === '/api/quote').at(-1)
    assert.equal(afterCancelQuote.body.items.length, 4)
    assert.deepEqual(
      afterCancelQuote.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]),
      [['gift-1-1-s0', 'D仓'], ['gift-1-1-s1', 'D仓'], ['gift-2-2-s0', 'Z仓']],
      'canceling dialog must leave parent state D/D/Z untouched',
    )

    // 4) 重新打开弹窗确认加入商品 1 仓库 C：确认后的首个试算请求仅发 Z，重新确认 E 后提交 200。
    await openDialogAndPickProduct1()
    findDialogLabeledControl(findLineDialog(), '仓库', 'input').props.onChange({ target: { value: 'C仓' } })
    await editor.flush()
    const quotesBeforeConfirm = contractServer.log.filter(e => e.path === '/api/quote').length
    const confirmBtn = editor.findButton(/加入明细/, findLineDialog())[0]
    confirmBtn.props.onClick()
    await closeLineDialog()
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeConfirm && editor.findButton(/确认赠品归属/).length === 2)
    const postConfirmQuotes = contractServer.log.filter(e => e.path === '/api/quote').slice(quotesBeforeConfirm)
    assert.ok(postConfirmQuotes.length >= 1)
    for (const req of postConfirmQuotes) {
      assert.deepEqual(
        req.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]) ?? [],
        [['gift-2-2-s0', 'Z仓']],
        'first post-confirm quote must send ONLY Z',
      )
    }
    assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true)

    // 重新确认两段为 E仓 后提交成功。
    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'E仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => editor.findButton(/确认赠品归属/).length === 1)
    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'E仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)

    await editor.clickButton(/提交审核/)
    await editor.waitFor(() => saved !== null)
    const orderReq = contractServer.log.find(e => e.method === 'POST' && e.path === '/api/orders')
    assert.deepEqual(
      orderReq.body.manual_terms.gift_details.map(d => [d.row_key, d.warehouse]).sort(),
      [['gift-1-1-s0', 'E仓'], ['gift-1-1-s1', 'E仓'], ['gift-2-2-s0', 'Z仓']],
    )
  } finally {
    editor.unmount()
  }
})

test('P2 端到端（自定义 normal_business_type/gift_business_type + 迟返不复活）：常规销售/赠品下同键换仓、迟到旧响应、弹窗预览与资格切换全通过', async () => {
  contractServer.setRole('staff')
  contractServer.setBusinessTypes({
    normal: '常规销售',
    gift: '赠品',
    options: ['常规销售', '赠品', '促销', '样品'],
  })
  contractServer.clearLog()
  let saved = null

  const editor = mountEditor({
    draftEntry: {
      id: 'draft-p2-custom',
      revision: 1,
      draft: {
        customer_id: 1,
        customer_name: '禾川商贸（模拟）',
        header: baseHeader(),
        address: '杭州模拟地址 1 号',
        delivery_method: 'delivery',
        logistics_company: '顺丰物流',
        items: [
          { row_key: 'r1', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '常规销售', warehouse: 'A仓' },
          { row_key: 'r2', product_id: 1, code: 'DEMO-001', name: '餐盒 A', unit_id: 10, unit: '箱', quantity: 5, business_type: '常规销售', warehouse: 'B仓' },
          { row_key: 'r3', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '常规销售', warehouse: 'X仓' },
          { row_key: 'r4', product_id: 2, code: 'DEMO-002', name: '餐盒 B', unit_id: 20, unit: '箱', quantity: 5, business_type: '常规销售', warehouse: 'Y仓' },
        ],
        manual_terms: {
          reason: '',
          prices: [],
          gifts: [],
          gift_details: [
            { row_key: 'gift-1-1-s0', warehouse: 'D仓', storage_location: '', outbound_method: '' },
            { row_key: 'gift-1-1-s1', warehouse: 'D仓', storage_location: '', outbound_method: '' },
            { row_key: 'gift-2-2-s0', warehouse: 'Z仓', storage_location: '', outbound_method: '' },
          ],
        },
      },
    },
    canDraft: true,
    canManual: true,
    canReadStaffOptions: true,
    username: 'admin',
    normalBusinessType: '常规销售',
    giftBusinessType: '赠品',
    onSaved: value => { saved = value },
  })

  function findLineDialog() {
    return editor.findAll(n => n.type === 'dialog' && String(n.props?.className ?? '').includes('line-dialog'))[0]
  }
  function findDialogLabeledControl(dialogNode, labelPrefix, controlType) {
    const labels = editor.findAll(n => n.type === 'label' && textOf(n).startsWith(labelPrefix), dialogNode)
    const controls = editor.findAll(n => n.type === controlType, labels[0])
    return controls[0]
  }
  async function openDialogAndPickProduct1() {
    await editor.clickButton(/添加商品/)
    const combo = editor.findAll(n => n.type === 'input' && n.props?.role === 'combobox', findLineDialog())[0]
    combo.props.onFocus()
    await editor.waitFor(() => editor.findAll(n => n.type === 'li' && n.props?.role === 'option' && textOf(n).includes('餐盒 A'), findLineDialog()).length > 0)
    editor.findAll(n => n.type === 'li' && n.props?.role === 'option' && textOf(n).includes('餐盒 A'), findLineDialog())[0].props.onClick()
    await editor.waitFor(() => !findDialogLabeledControl(findLineDialog(), '数量', 'input').props.disabled)
  }

  try {
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)

    // 1) 迟返乱序保护：卡住带 D/D/Z 的旧试算，同时把 r2 从 B仓 改成 C仓（自定义「常规销售」同行键换仓），
    // 新试算先返且仅带 Z，随后放行旧试算响应，旧 D 绝不能复活。
    const gate = contractServer.holdNextQuote()
    const remarkArea = editor.findAll(n => n.type === 'textarea' && n.props?.['aria-label'] === '订单备注')[0]
    remarkArea.props.onChange({ target: { value: '先发一条慢响应' } })
    await editor.flush()
    const held = await gate.arrived
    assert.ok(held.body.manual_terms.gift_details.some(d => d.warehouse === 'D仓'), 'held earlier request carried D')

    const detailToggle = editor.findAll(n => n.type === 'button' && n.props?.['aria-controls'] === 'line-detail-r2')[0]
    detailToggle.props.onClick()
    await editor.flush()
    const quotesBeforeAC = contractServer.log.filter(e => e.path === '/api/quote').length
    editor.findAll(n => n.type === 'input' && n.props?.['aria-label'] === '餐盒 A仓库')[0].props.onChange({ target: { value: 'C仓' } })

    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeAC && editor.findButton(/确认赠品归属/).length === 2)
    const acReq = contractServer.log.filter(e => e.path === '/api/quote').at(-1)
    assert.deepEqual(
      acReq.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]),
      [['gift-2-2-s0', 'Z仓']],
      'custom normal_business_type same-key B->C must immediately invalidate D and keep Z',
    )

    // 放行迟到旧响应，确认不会复活 D 或放开提交。
    gate.release()
    await editor.waitFor(() => editor.findAll(n => n.type === 'input' && n.props?.['aria-label'] === '餐盒 A仓库')[0]?.props?.value === 'C仓')
    await new Promise(resolve => setTimeout(resolve, 60))
    await editor.flush(6)
    assert.equal(editor.findButton(/确认赠品归属/).length, 2, 'late response must not resurrect stale D')
    assert.equal(editor.findButton(/提交审核/)[0].props.disabled, true)

    // 重新确认 E仓 后，再测自定义类型下弹窗默认「常规销售」新增 W仓 预览仅 Z、切「赠品」保留 E/E/Z、取消保留 E/E/Z、确认仅 Z。
    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'E仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => editor.findButton(/确认赠品归属/).length === 1)
    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'E仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)

    const quotesBeforeCustomPreview = contractServer.log.filter(e => e.path === '/api/quote').length
    await openDialogAndPickProduct1()
    assert.equal(findDialogLabeledControl(findLineDialog(), '业务类型', 'select').props.value, '常规销售')
    findDialogLabeledControl(findLineDialog(), '仓库', 'input').props.onChange({ target: { value: 'W仓' } })
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeCustomPreview)
    const customPreviewReq = contractServer.log.filter(e => e.path === '/api/quote')[quotesBeforeCustomPreview]
    assert.equal(customPreviewReq.body.items[4].business_type, '常规销售')
    assert.deepEqual(
      customPreviewReq.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]),
      [['gift-2-2-s0', 'Z仓']],
      'custom normal type add-line preview must send ONLY Z',
    )

    // 切自定义「赠品」预览：保留 E/E/Z。
    const quotesBeforeCustomGift = contractServer.log.filter(e => e.path === '/api/quote').length
    findDialogLabeledControl(findLineDialog(), '业务类型', 'select').props.onChange({ target: { value: '赠品' } })
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeCustomGift)
    const customGiftPreview = contractServer.log.filter(e => e.path === '/api/quote').at(-1)
    assert.equal(customGiftPreview.body.items[4].business_type, '赠品')
    assert.deepEqual(
      customGiftPreview.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]).sort(),
      [['gift-1-1-s0', 'E仓'], ['gift-1-1-s1', 'E仓'], ['gift-2-2-s0', 'Z仓']].sort(),
    )

    // 切回「常规销售」并确认加入，再重新确认 F仓 并提交 200。
    findDialogLabeledControl(findLineDialog(), '业务类型', 'select').props.onChange({ target: { value: '常规销售' } })
    await editor.flush()
    const quotesBeforeCustomConfirm = contractServer.log.filter(e => e.path === '/api/quote').length
    editor.findButton(/加入明细/, findLineDialog())[0].props.onClick()
    findLineDialog().props.onClose?.()
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeCustomConfirm && editor.findButton(/确认赠品归属/).length === 2)
    assert.deepEqual(
      contractServer.log.filter(e => e.path === '/api/quote')[quotesBeforeCustomConfirm].body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]),
      [['gift-2-2-s0', 'Z仓']],
    )

    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'F仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => editor.findButton(/确认赠品归属/).length === 1)
    editor.findInput(/餐盒 A赠品仓库/)[0].props.onChange({ target: { value: 'F仓' } })
    await editor.flush()
    editor.findButton(/确认赠品归属/)[0].props.onClick()
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)

    // 在主表把第 2 行业务类型从「常规销售」切成「样品」（资格变化），立即清商品 1 的 F/F、保留商品 2 的 Z。
    const quotesBeforeElig = contractServer.log.filter(e => e.path === '/api/quote').length
    const p1TypeSelects = editor.findSelect(/餐盒 A业务类型/)
    assert.equal(p1TypeSelects.length, 3)
    p1TypeSelects[1].props.onChange({ target: { value: '样品' } })
    await editor.waitFor(() => contractServer.log.filter(e => e.path === '/api/quote').length > quotesBeforeElig && editor.findButton(/确认赠品归属/).length === 0)
    const eligReq = contractServer.log.filter(e => e.path === '/api/quote')[quotesBeforeElig]
    assert.equal(eligReq.body.items[1].business_type, '样品')
    assert.deepEqual(
      eligReq.body.manual_terms?.gift_details?.map(d => [d.row_key, d.warehouse]),
      [['gift-2-2-s0', 'Z仓']],
      'switching row eligibility 常规销售->样品 must immediately invalidate F and keep Z',
    )

    // 商品 1 合格总数量降为 6 不再触发赠品；商品 2 的 Z 仍已确认，直接提交 200 且只带 Z。
    await editor.waitFor(() => !editor.findButton(/提交审核/)[0]?.props.disabled)
    await editor.clickButton(/提交审核/)
    await editor.waitFor(() => saved !== null)
    const submitted = contractServer.log.find(e => e.method === 'POST' && e.path === '/api/orders')
    assert.deepEqual(
      submitted.body.manual_terms.gift_details.map(d => [d.row_key, d.warehouse]),
      [['gift-2-2-s0', 'Z仓']],
    )
  } finally {
    contractServer.setBusinessTypes()
    editor.unmount()
  }
})
