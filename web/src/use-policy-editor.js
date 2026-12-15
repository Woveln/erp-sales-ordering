import { useEffect, useRef, useState } from 'react'
import { POLICY_ACCESS } from './session-refresh.js'
import { isFreightRule } from './freight-records.js'
import { createPolicyEditor, diffPolicy, policySnapshot } from './policy-editor-state.js'

export function isPolicyRemark(row, customerId, productId = null) {
  return String(row?.customer_id) === String(customerId) && Number.isSafeInteger(row.product_id) && row.product_id > 0 &&
    (productId == null || String(row.product_id) === String(productId)) &&
    typeof row.remark === 'string' && row.remark.length <= 200 && row.remark.trim() === row.remark && row.remark !== '' &&
    typeof row.version === 'string' && row.version !== ''
}

export async function readPolicyRemarks(api, customerId, productId, signal) {
  const suffix = productId == null ? '' : '?' + new URLSearchParams({ product_id: productId })
  const remarks = await api('/admin/customer-policies/' + customerId + suffix, undefined, 'GET', { ...POLICY_ACCESS, signal })
  if (!Array.isArray(remarks) || !remarks.every(row => isPolicyRemark(row, customerId, productId)) ||
    new Set(remarks.map(row => row.product_id)).size !== remarks.length) throw new Error('备注读取结果不完整或坐标不匹配，请重试。')
  return remarks
}

export async function readPolicyFreight(api, customerId, productId, signal) {
  const rates = [], seen = new Set()
  let offset = 0
  do {
    const query = new URLSearchParams({ customer_id: customerId, ...(productId != null && { product_id: productId }), offset })
    const page = await api('/admin/freight?' + query, undefined, 'GET', { ...POLICY_ACCESS, signal })
    if (signal?.aborted || !Array.isArray(page?.rates) || (page.next_offset != null &&
      (!Number.isSafeInteger(page.next_offset) || page.next_offset <= offset))) throw new Error('运费清单读取结果不完整，请重试。')
    for (const rate of page.rates) {
      const key = `${rate?.product_id}/${rate?.unit_id}`
      if (!isFreightRule(rate) || String(rate.customer_id) !== String(customerId) || seen.has(key) ||
        (productId != null && String(rate.product_id) !== String(productId))) throw new Error('运费清单读取结果不完整或坐标不匹配，请重试。')
      seen.add(key)
      rates.push(rate)
    }
    offset = page.next_offset
  } while (offset != null)
  return rates
}

/** One read publishes one complete snapshot; auxiliary source lists cannot hydrate editors. */
export async function readPolicySnapshot(api, customerId, productId, { signal } = {}) {
  const options = { ...POLICY_ACCESS, signal }
  const all = productId == null
  const rebates = api('/admin/rebate-rules?scope=' + (all ? 'customer_all' : 'customer_product'), undefined, 'GET', options)
  const gifts = all ? Promise.resolve([]) : api('/admin/gift-rules?scope=customer', undefined, 'GET', options)
  const freight = all ? [] : readPolicyFreight(api, customerId, productId, signal)
  const [rows, giftRows, rates, remarks] = await Promise.all([rebates, gifts, freight,
    all ? [] : readPolicyRemarks(api, customerId, productId, signal)])
  if (!Array.isArray(rows) || !Array.isArray(giftRows)) throw new Error('规则读取结果不完整，请重试。')
  const matches = row => String(row.customer_id) === String(customerId) && (all || String(row.product_id) === String(productId))
  return policySnapshot({ rebates: rows.filter(matches), gift: giftRows.find(matches) ?? null,
    freight: all ? undefined : Object.fromEntries(rates.map(rate => [rate.unit_id, rate])),
    remark: all ? undefined : remarks[0] ?? null })
}

export function usePolicyEditor({ customerId, productId = null, api, initial = null, refreshKey = 0,
  guard = null, validate, onSaved, onDirtyChange, onBusyChange }) {
  const latest = useRef(null)
  latest.current = { api, validate, onSaved, onDirtyChange, onBusyChange }
  const contextKey = customerId + '/' + (productId == null ? 'all' : 'product/' + productId)
  const [controller] = useState(() => createPolicyEditor({ contextKey, initial,
    read: ticket => readPolicySnapshot(latest.current.api, customerId, productId, ticket),
    write: body => latest.current.api('/admin/customer-policies/' + customerId,
      { product_id: productId == null ? null : Number(productId), ...body }, 'PUT', POLICY_ACCESS),
    validate: (diff, state) => latest.current.validate?.(diff, state) ?? {},
  }))
  const [state, setState] = useState(controller.getSnapshot)
  const first = useRef(true)
  useEffect(() => {
    const unsubscribe = controller.subscribe(next => {
      setState(next)
      latest.current.onDirtyChange?.(diffPolicy(next.baseline, next.draft).dirty)
      latest.current.onBusyChange?.(['saving', 'rechecking', 'loading'].includes(next.phase))
      guard?.changed()
    })
    const unregister = guard?.register(contextKey, {
      dirty: () => { const s = controller.getSnapshot(); return diffPolicy(s.baseline, s.draft).dirty },
      reload: () => controller.reload({ discard: true }),
    })
    return () => { unsubscribe(); unregister?.(); controller.dispose() }
  }, [controller, guard, contextKey])
  useEffect(() => {
    // refreshKey is an explicit discard/reload generation (including import success), not a list reference.
    void controller.reload({ discard: !first.current })
    first.current = false
  }, [controller, refreshKey])
  const diff = diffPolicy(state.baseline, state.draft)
  const ready = state.phase === 'ready' && state.readStatus.status === 'success'
  // A page latch held by another action also freezes edits; page navigation and reload use this snapshot.
  const locked = ['loading', 'rechecking', 'saving'].includes(state.phase) || Boolean(guard && guard.getSnapshot().phase !== 'idle')
  return { state, diff, ready, locked, controller,
    edit(update) { if (!locked) controller.edit(update) },
    adopt: controller.adopt,
    async reload() {
      const release = guard?.acquire('reloading')
      if (guard && !release) return false
      try { return await controller.reload() } finally { release?.() }
    },
    async save() {
      const release = guard?.acquire('saving')
      if (guard && !release) return false
      try {
        const saved = await controller.save()
        if (saved) latest.current.onSaved?.()
        return saved
      } finally { release?.() }
    },
  }
}
