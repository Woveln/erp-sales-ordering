import { renderToString } from 'react-dom/server'
import { FreightPolicySection, ProductPolicyDetails, RebateLinesEditor } from './src/customer-policies.jsx'
import { createPolicyState, diffPolicy, rebateForm } from './src/policy-editor-state.js'

const noop = () => {}
const product = { id: '701', label: '燕麦脆片（模拟）' }
const customer = { id: '70', label: '青松商贸（模拟）' }
const types = [{ id: 1, name: '正常返利' }]
const units = [{ unit_id: 10, name: '包' }, { unit_id: 11, name: '件' }]
const splitTypes = { options: [{ value: '赠送' }, { value: '促销' }], ready: true }

export const rebate = { id: 103, scope: 'customer_product', type_id: 1, unit_id: 11,
  per_unit_cents: 120, enabled: true, version: 2, ends_on: '2027-01-31' }
export const gift = { id: 301, enabled: true, version: 3, tiers: [{
  buy_quantity: 10, buy_unit_id: 10, gift_product_id: 702, gift_product_name: '试吃碗（模拟）',
  gift_quantity: 2, gift_unit_id: 11, label: '买十赠二', repeat: true, max_uses: 3,
  split: [{ quantity: 1, business_type: '赠送' }, { quantity: 1, business_type: '促销' }],
}] }

export function renderDetails({ baseline = {}, errors = {}, locked = false, sources = {}, editDraft = noop } = {}) {
  const state = createPolicyState('70/product/701', 0, { rebates: [], gift: null, freight: null, ...baseline })
  state.errors = errors
  editDraft(state.draft)
  const editor = { state, diff: diffPolicy(state.baseline, state.draft), edit: noop, reload: noop }
  return renderToString(<ProductPolicyDetails product={product} customer={customer} editor={editor}
    locked={locked} api={async () => ({ units })} types={types} splitTypes={splitTypes} sources={{ allGift: null, ...sources }}
    useResource={() => ({ value: [], error: '', refresh: noop })} onOpenFreightTab={noop} />)
}

export function renderRebates() {
  const persisted = { ...rebateForm(rebate), rule: rebate }
  const staged = { ...rebateForm(null, 'new'), unit_id: '10' }
  return renderToString(<RebateLinesEditor drafts={[persisted, staged]} deleted={[]} types={types} units={units}
    onChange={noop} onDelete={noop} onRestore={noop} />)
}

export function renderFailedFreight() {
  return renderToString(<FreightPolicySection value={{ value: '2' }} readStatus="error" error="模拟运费读取失败"
    onRetry={noop} onChange={noop} onOpenFreightTab={noop} />)
}
