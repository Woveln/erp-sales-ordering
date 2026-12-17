import { POLICY_ACCESS, staleSessionError } from './session-refresh.js'

const batchPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
const countFields = ['count', 'created', 'overwritten', 'unchanged']
const rejectedCodes = ['preview_stale', 'batch_closed']
export const combinedPolicyKind = 'customer-policies'
export const COMBINED_POLICY_COLUMNS = [
  '客户名称', '销售商品名称', '定额返利（元）', '返利比例（%）', '搭赠买入量', '搭赠赠送量',
  '每单位运费（元）', '客户编号', '销售商品编号', '赠品商品名称', '赠品商品编号', '返利种类', '返利适用范围',
  '客户类别', '返利启用', '返利生效日', '返利截止日', '搭赠适用范围', '自动搭赠安排', '搭赠规则名称', '赠送方式',
  '单订单最多触发次数', '搭赠启用', '搭赠生效日', '搭赠截止日',
  ...Array.from({ length: 10 }, (_, index) => [`拆分${index + 1}数量`, `拆分${index + 1}业务类型`]).flat(),
]
const COMBINED_POLICY_COLUMN_SET = new Set(COMBINED_POLICY_COLUMNS)
const LEGACY_UNIT_KEYS = ['unit_id', 'unit_name', 'sale_unit', 'gift_unit',
  'buy_unit_id', 'gift_unit_id', 'buy_unit_name', 'gift_unit_name']
const LEGACY_FIELD_COLUMNS = ['销售单位', '赠品单位']
const combinedTemplatePath = `/admin/policy-import/${combinedPolicyKind}/template`
const combinedXlsxTemplatePath = combinedTemplatePath + '.xlsx'
const combinedXlsxParsePath = `/admin/policy-import/${combinedPolicyKind}/parse-xlsx`
export const policyCsvMaxBytes = 512 * 1024
export const policyXlsxMaxBytes = 2 * 1024 * 1024
export const policyXlsxMime = 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'
const accountChanged = '登录账号已变更。请在本标签页重新登录原账号，再打开批量导入查询批次。尚未确认的文件请重新预检。'

export function isPolicyBatchQuery(path) {
  return /^\/admin\/policy-import\/(?:customer-policies|rebate-rules|gift-rules)\/batches\/[^/]+$/.test(path)
}

export function createPolicyImportApi({ api, sessionFetch, controller, epoch, account }) {
  function expireAccount() {
    controller.beginBoundary('expired', { notice: accountChanged })
    throw staleSessionError()
  }
  function checkPageSession() {
    const active = controller.getSnapshot()
    if (active.epoch !== epoch || active.phase !== 'authenticated') throw staleSessionError()
    if (active.identity?.username !== account) expireAccount()
    if (active.identity?.can_manage_rules !== true) throw staleSessionError()
  }
  async function verifySession() {
    let identity
    try {
      identity = await sessionFetch('/auth/session', { cache: 'no-store' }, response => response.ok ? response.json() : null)
    } catch {
      checkPageSession()
      throw new Error('暂无法核对登录账号。恢复连接后请查询原批次，尚未确认的文件请重新预检。')
    }
    checkPageSession()
    if (typeof identity?.username === 'string' && identity.username !== account) expireAccount()
    if (identity?.username !== account || identity.can_manage_rules !== true) {
      throw new Error('无法核对登录账号或规则维护权限，请在本标签页重新登录原账号。')
    }
  }
  return async (...args) => {
    checkPageSession()
    let result
    let failure
    try {
      const [path, data, method, options] = args
      const template = [combinedTemplatePath, combinedXlsxTemplatePath].includes(path) && method === 'GET'
      const parseXlsx = path === combinedXlsxParsePath && method === 'POST'
      result = template || parseXlsx
        ? await sessionFetch(path, { ...options, method, ...(parseXlsx ? { body: data } : {}) }, async response => {
          if (!response.ok) {
            const problem = await response.json().catch(() => null)
            throw Object.assign(new Error(problem?.error ?? problem?.message ?? `请求失败（${response.status}）`),
              { status: response.status, body: problem })
          }
          return parseXlsx ? response.json() : path === combinedXlsxTemplatePath ? response.blob() : response.text()
        })
        : await api(...args)
    }
    catch (error) { failure = error }
    checkPageSession()
    if (failure?.status === 409 && failure.body?.code === 'import_account_mismatch') expireAccount()
    if (failure?.status !== 403) await verifySession()
    checkPageSession()
    if (failure) throw failure
    return result
  }
}

function batchOptions(account) {
  if (!account) throw new Error('请在本标签页登录原账号后重新打开导入。')
  const bytes = new TextEncoder().encode(account)
  const encoded = btoa(Array.from(bytes, byte => String.fromCharCode(byte)).join(''))
    .replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
  return { ...POLICY_ACCESS, cache: 'no-store', headers: { 'X-Policy-Expected-Account': encoded } }
}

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
      if (storage.getItem(key) !== null) throw new Error('请先核对本页已有的导入批次。')
      storage.setItem(key, batch)
      if (storage.getItem(key) !== batch) throw new Error('无法保存导入批次号。')
    },
    clear(batch) {
      if (storage.getItem(key) !== batch) return false
      storage.removeItem(key)
      if (storage.getItem(key) === batch) throw new Error('无法清除本页记录的批次号。')
      return true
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

function belongsTo(value, account, kind) {
  return value?.actor === account && value?.kind === kind
}

const isPlainObject = value => value != null && typeof value === 'object' && !Array.isArray(value)
const hasNoLegacyUnitKeys = value => !value || (typeof value === 'object'
  && !LEGACY_UNIT_KEYS.some(key => Object.prototype.hasOwnProperty.call(value, key)))
const isOptionalDate = value => value === null || value === undefined || typeof value === 'string'
const isRuleWindowState = state => isPlainObject(state) && hasNoLegacyUnitKeys(state)
  && typeof state.enabled === 'boolean' && isOptionalDate(state.starts_on) && isOptionalDate(state.ends_on)
const isValidCents = value => Number.isSafeInteger(value) && value >= 0 && value <= 1_000_000
const isRebateState = state => isRuleWindowState(state)
  && Number.isSafeInteger(state.rate_bps) && state.rate_bps >= 0 && state.rate_bps <= 10000
  && (state.per_unit_cents === null || isValidCents(state.per_unit_cents))
const isGiftState = state => isRuleWindowState(state) && typeof state.no_auto_gift === 'boolean'
const isFreightState = state => isPlainObject(state) && hasNoLegacyUnitKeys(state) && isValidCents(state.unit_cents)
const isValidGiftTier = tier => isPlainObject(tier) && hasNoLegacyUnitKeys(tier)
  && Number.isSafeInteger(tier.buy_quantity) && tier.buy_quantity >= 1
  && Number.isSafeInteger(tier.gift_quantity) && tier.gift_quantity >= 1
  && Number.isSafeInteger(tier.gift_product_id) && tier.gift_product_id >= 1
  && typeof tier.repeat === 'boolean'
  && (tier.max_uses === null || tier.max_uses === undefined || (Number.isSafeInteger(tier.max_uses) && tier.max_uses >= 1))
  && (tier.split == null || (Array.isArray(tier.split) && tier.split.every(segment => isPlainObject(segment)
    && hasNoLegacyUnitKeys(segment) && Number.isSafeInteger(segment.quantity) && segment.quantity >= 1
    && typeof segment.business_type === 'string')))

export function isValidCombinedPolicyHeader(csv) {
  if (typeof csv !== 'string') return false
  const firstLine = csv.replace(/^\uFEFF/, '').split(/\r?\n/, 1)[0] ?? ''
  const columns = firstLine.split(',')
  return columns.length === COMBINED_POLICY_COLUMNS.length
    && COMBINED_POLICY_COLUMNS.every((name, index) => columns[index] === name)
}

function validPreviewNoLegacyUnits(preview) {
  return hasNoLegacyUnitKeys(preview)
    && preview.rows.every(row => isPlainObject(row) && hasNoLegacyUnitKeys(row)
      && (!isPlainObject(row.fields) || !LEGACY_FIELD_COLUMNS.some(key => Object.prototype.hasOwnProperty.call(row.fields, key))))
    && preview.impacts.every(impact => isPlainObject(impact) && hasNoLegacyUnitKeys(impact)
      && hasNoLegacyUnitKeys(impact.old_state) && hasNoLegacyUnitKeys(impact.new_state)
      && [impact.old_tiers, impact.new_tiers].every(tiers => !Array.isArray(tiers) || tiers.every(hasNoLegacyUnitKeys)))
}

function validCombinedPreview(preview, overwrite) {
  const lines = new Set(preview.rows.map(row => row?.line))
  return hasNoLegacyUnitKeys(preview)
    && lines.size === preview.rows.length
    && preview.rows.every(row => isPlainObject(row) && Number.isSafeInteger(row.line) && row.line >= 2
      && hasNoLegacyUnitKeys(row)
      && (row.legacy_source === undefined || (isPlainObject(row.legacy_source)
        && [27, 31, 47].includes(row.legacy_source.width) && typeof row.legacy_source.sale === 'string'
        && typeof row.legacy_source.gift === 'string' && Object.keys(row.legacy_source).length === 3))
      && isPlainObject(row.fields)
      && Object.keys(row.fields).every(key => COMBINED_POLICY_COLUMN_SET.has(key) && typeof row.fields[key] === 'string'))
    && preview.impacts.every(impact => isPlainObject(impact) && hasNoLegacyUnitKeys(impact)
      && ['rebate', 'gift', 'freight'].includes(impact.kind)
      && ['create', 'overwrite', 'unchanged'].includes(impact.action)
      && Array.isArray(impact.lines) && impact.lines.length > 0 && impact.lines.every(line => lines.has(line))
      && (impact.kind !== 'rebate' || (isRebateState(impact.new_state) && (impact.old_state === null || isRebateState(impact.old_state))))
      && (impact.kind !== 'freight' || (isFreightState(impact.new_state) && (impact.old_state === null || isFreightState(impact.old_state))))
      && (impact.kind !== 'gift' || (isGiftState(impact.new_state) && (impact.old_state === null || isGiftState(impact.old_state))
        && [impact.old_tiers, impact.new_tiers].every(tiers => Array.isArray(tiers) && tiers.every(isValidGiftTier)))))
    && (!preview.preview_token || (preview.issues.length === 0 && (overwrite || preview.overwritten === 0)))
}

export async function readCombinedPolicyTemplate(api, account) {
  const template = await api(combinedTemplatePath, undefined, 'GET', batchOptions(account))
  if (typeof template !== 'string' || !template.trim()) throw new Error('服务未返回可用的 CSV 模板。')
  if (!isValidCombinedPolicyHeader(template)) throw new Error('服务返回的 CSV 模板表头不是当前 45 列格式，请确认页面与服务版本一致后重试。')
  return template.startsWith('\uFEFF') ? template : '\uFEFF' + template
}

export async function readCombinedPolicyXlsxTemplate(api, account) {
  const template = await api(combinedXlsxTemplatePath, undefined, 'GET', batchOptions(account))
  if (!(template instanceof Blob) || !template.size) throw new Error('服务未返回可用的 Excel 模板。')
  return template
}

export function isPolicyXlsx(file) {
  return /\.xlsx$/i.test(file?.name ?? '')
}

export function policyFileError(file) {
  if (!/\.(xlsx|csv)$/i.test(file?.name ?? '')) return '请选择 .xlsx 或 .csv 文件；旧版 .xls 请先另存为 .xlsx。'
  if (file.size > (isPolicyXlsx(file) ? policyXlsxMaxBytes : policyCsvMaxBytes)) {
    return isPolicyXlsx(file) ? 'Excel 文件超过 2 MB，请拆分后重试。' : 'CSV 内容超过 512 KB，请拆分后重试。'
  }
  return ''
}

export async function readCombinedPolicyFile(api, account, file, current = () => true) {
  const problem = policyFileError(file)
  if (problem) throw new Error(problem)
  let csv
  if (isPolicyXlsx(file)) {
    let bytes
    try { bytes = await file.arrayBuffer() }
    catch { throw new Error('请确认文件仍可读取，然后重新选择文件。') }
    if (!current()) throw staleSessionError()
    if (bytes.byteLength > policyXlsxMaxBytes) throw new Error('Excel 文件超过 2 MB，请拆分后重试。')
    const options = batchOptions(account)
    const result = await api(combinedXlsxParsePath, bytes, 'POST', {
      ...options, headers: { ...options.headers, 'Content-Type': policyXlsxMime },
    })
    if (!current()) throw staleSessionError()
    if (typeof result?.csv !== 'string' || !result.csv.trim()) throw new Error('服务未返回可用的导入表内容，请重新选择文件并预检。')
    csv = result.csv
  } else {
    csv = await readPolicyCsv(file)
  }
  if (!current()) throw staleSessionError()
  if (new TextEncoder().encode(csv).length > policyCsvMaxBytes) throw new Error('CSV 内容超过 512 KB，请拆分后重试。')
  return csv
}

export async function previewPolicyImport(api, account, kind, csv, overwrite) {
  const payload = kind === combinedPolicyKind ? { csv, overwrite: overwrite === true } : { csv }
  const preview = await api(`/admin/policy-import/${kind}/preview`, payload, 'POST', batchOptions(account))
  if (!belongsTo(preview, account, kind) || !validCounts(preview) || !Number.isInteger(preview.row_count) || preview.row_count < 0
    || ![preview.issues, preview.rows, preview.impacts].every(Array.isArray)
    || (preview.preview_token !== null && typeof preview.preview_token !== 'string')
    || !validPreviewNoLegacyUnits(preview)
    || (kind === combinedPolicyKind && !validCombinedPreview(preview, payload.overwrite))) {
    throw new Error('无法核对本账号的预检结果。请确认页面与服务版本一致后重新预检。')
  }
  return preview
}

function checkedReceipt(receipt, account, kind, batch) {
  if (!belongsTo(receipt, account, kind) || !validCounts(receipt) || receipt.batch_id !== batch || !Array.isArray(receipt.issues)
    || !((receipt.status === 'succeeded' && receipt.code === 'committed')
      || (receipt.status === 'rejected' && receipt.count === 0 && rejectedCodes.includes(receipt.code)))) {
    throw new Error('无法核对本账号、本批次的终态回执。请确认页面与服务版本一致后按原批次号查询。')
  }
  return receipt
}

export async function confirmPolicyImport(api, account, kind, payload) {
  let receipt
  try {
    receipt = await api(`/admin/policy-import/${kind}/confirm`, payload, 'POST', batchOptions(account))
  } catch (error) {
    if (error.status !== 409 || !rejectedCodes.includes(error.body?.code)) throw error
    receipt = error.body
  }
  return checkedReceipt(receipt, account, kind, payload.batch_id)
}

export async function queryPolicyBatch(api, account, kind, batch) {
  let receipt
  try {
    receipt = await api(`/admin/policy-import/${kind}/batches/${encodeURIComponent(batch)}`, undefined, 'GET', batchOptions(account))
  } catch (error) {
    if (error.status === 404) {
      const pending = error.body
      if (pending?.code === 'batch_pending' && belongsTo(pending, account, kind)
        && pending.batch_id === batch && typeof pending.error === 'string') return null
      throw new Error('无法核对本账号的批次状态。请确认页面与服务版本一致后按原批次号查询。')
    }
    throw error
  }
  return checkedReceipt(receipt, account, kind, batch)
}

export async function closePolicyBatch(api, account, kind, batch) {
  const receipt = await api(`/admin/policy-import/${kind}/batches/${encodeURIComponent(batch)}/close`,
    undefined, 'POST', batchOptions(account))
  return checkedReceipt(receipt, account, kind, batch)
}
