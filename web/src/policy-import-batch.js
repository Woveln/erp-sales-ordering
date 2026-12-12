import { POLICY_ACCESS } from './session-refresh.js'

const batchPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
const countFields = ['count', 'created', 'overwritten', 'unchanged']

export function policyBatchId(crypto = globalThis.crypto) {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

export function policyBatchStorage(account, kind, storage = globalThis.sessionStorage) {
  const key = `policy-import/batch/${encodeURIComponent(account)}/${kind}`
  return {
    read() {
      if (!account) return null
      const batch = storage.getItem(key)
      if (batch !== null && !batchPattern.test(batch)) throw new Error('本页保存的批次号无效。')
      return batch
    },
    save(batch) {
      if (!account || !batchPattern.test(batch)) throw new Error('无法登记当前账号的导入批次。')
      storage.setItem(key, batch)
      if (storage.getItem(key) !== batch) throw new Error('无法保存导入批次号。')
    },
    clear(batch) {
      if (storage.getItem(key) === batch) storage.removeItem(key)
    },
  }
}

export async function readPolicyCsv(file) {
  let buffer
  try { buffer = await file.arrayBuffer() }
  catch { throw new Error('请确认文件仍可读取，然后重新选择文件。') }
  try { return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(buffer) }
  catch { throw new Error('请将文件另存为 CSV UTF-8（逗号分隔），然后重新选择。') }
}

function validCounts(value) {
  return value && countFields.every(field => Number.isInteger(value[field]) && value[field] >= 0)
    && value.count === value.created + value.overwritten + value.unchanged
}

export function canConfirmPolicyPreview(preview) {
  return !!preview?.preview_token && preview.issues.length === 0
}

export async function previewPolicyImport(api, kind, csv) {
  const preview = await api(`/admin/policy-import/${kind}/preview`, { csv }, 'POST', POLICY_ACCESS)
  if (!validCounts(preview) || !Number.isInteger(preview.row_count) || preview.row_count < 0
    || ![preview.issues, preview.rows, preview.impacts].every(Array.isArray)
    || (preview.preview_token !== null && typeof preview.preview_token !== 'string')) {
    throw new Error('服务未返回可用的预检结果，请重试。')
  }
  return preview
}

function checkedReceipt(receipt, kind, batch) {
  if (!validCounts(receipt) || receipt.kind !== kind || receipt.batch_id !== batch || !Array.isArray(receipt.issues)
    || !((receipt.status === 'succeeded' && receipt.code === 'committed')
      || (receipt.status === 'rejected' && receipt.count === 0
        && ['preview_stale', 'batch_closed'].includes(receipt.code)))) {
    throw new Error('服务未返回本批次的终态回执，请按批次号查询。')
  }
  return receipt
}

export async function confirmPolicyImport(api, kind, payload) {
  let receipt
  try {
    receipt = await api(`/admin/policy-import/${kind}/confirm`, payload, 'POST', POLICY_ACCESS)
  } catch (error) {
    if (error.status !== 409 || !['preview_stale', 'batch_closed'].includes(error.body?.code)) throw error
    receipt = error.body
  }
  return checkedReceipt(receipt, kind, payload.batch_id)
}

export async function queryPolicyBatch(api, kind, batch) {
  let receipt
  try {
    receipt = await api(`/admin/policy-import/${kind}/batches/${encodeURIComponent(batch)}`, undefined, 'GET', POLICY_ACCESS)
  } catch (error) {
    if (error.status === 404) return null
    throw error
  }
  return checkedReceipt(receipt, kind, batch)
}

export async function closePolicyBatch(api, kind, batch) {
  const receipt = await api(`/admin/policy-import/${kind}/batches/${encodeURIComponent(batch)}/close`,
    undefined, 'POST', POLICY_ACCESS)
  return checkedReceipt(receipt, kind, batch)
}
