export const POLICY_SCHEMA_HEADER = 'X-Policy-Schema'
export const POLICY_SCHEMA_VERSION = '28'

const SEGMENT = '[^/]+'
const FREIGHT_COORDINATE_CUSTOMER = '(?!import/|manual/)[^/]+'
const POLICY_WRITE_ROUTES = [
  ['POST', /^\/admin\/rebate-rules$/],
  ['POST', /^\/admin\/rules\/bulk$/],
  ['DELETE', new RegExp(`^/admin/rebate-rules/${SEGMENT}$`)],
  ['POST', /^\/admin\/gift-rules$/],
  ['DELETE', new RegExp(`^/admin/gift-rules/${SEGMENT}$`)],
  ['PUT', new RegExp(`^/admin/customer-policies/${SEGMENT}$`)],
  ['PUT', new RegExp(`^/admin/freight/${FREIGHT_COORDINATE_CUSTOMER}/${SEGMENT}$`)],
  ['DELETE', new RegExp(`^/admin/freight/${FREIGHT_COORDINATE_CUSTOMER}/${SEGMENT}$`)],
  ['POST', new RegExp(`^/admin/freight/manual/${SEGMENT}/adopt$`)],
  ['POST', new RegExp(`^/admin/rules/${SEGMENT}/${SEGMENT}$`)],
  ['DELETE', new RegExp(`^/admin/rules/${SEGMENT}/${SEGMENT}$`)],
  ['POST', /^\/admin\/default-rules\/category$/],
  ['POST', new RegExp(`^/admin/default-rules/product/${SEGMENT}$`)],
  ['DELETE', new RegExp(`^/admin/default-rules/product/${SEGMENT}$`)],
  ['POST', new RegExp(`^/admin/rebate-policies/${SEGMENT}/${SEGMENT}/${SEGMENT}$`)],
  ['DELETE', new RegExp(`^/admin/rebate-policies/${SEGMENT}/${SEGMENT}/${SEGMENT}$`)],
  ['POST', new RegExp(`^/admin/policy-import/${SEGMENT}$`)],
  ['POST', new RegExp(`^/admin/policy-import/${SEGMENT}/confirm$`)],
  ['POST', /^\/admin\/freight\/import\/confirm$/],
]

const NON_SCHEMA_CONFLICT_CODES = new Set([
  'import_account_mismatch',
  'import_account_required',
  'preview_stale',
  'batch_closed',
])

const SCHEMA_CONFLICT_CODE = /^(?:policy_schema|schema_version|policy_version)(?:$|[_-])/
const SCHEMA_CONFLICT_TEXT = /刷新页面|请刷新|页面版本|页面已过旧|页面已升级|版本已升级|版本已变更|版本过旧|协议版本|X-Policy-Schema/i
const CONCURRENT_CONFLICT_TEXT = /已被其他操作修改|批次号已用于|预检后数据|智邦连接已变更|已有拆分搭赠|重新打开导入|登录账号已变更/
const DEFAULT_SCHEMA_REFRESH_MESSAGE = '当前政策页面版本已过旧，本次修改未保存；请刷新页面加载最新规则界面后再操作。'

export function isPolicyWriteRequest(path, method = 'GET') {
  const normalizedMethod = String(method ?? 'GET').toUpperCase()
  const pathname = String(path ?? '').split(/[?#]/, 1)[0]
  return POLICY_WRITE_ROUTES.some(([expectedMethod, pattern]) =>
    expectedMethod === normalizedMethod && pattern.test(pathname))
}

function mergePolicySchemaHeader(headers) {
  if (typeof Headers === 'function' && headers instanceof Headers) {
    const next = new Headers(headers)
    next.set(POLICY_SCHEMA_HEADER, POLICY_SCHEMA_VERSION)
    return next
  }
  if (Array.isArray(headers)) {
    const next = headers.filter(entry =>
      Array.isArray(entry) && String(entry[0] ?? '').toLowerCase() !== POLICY_SCHEMA_HEADER.toLowerCase())
    next.push([POLICY_SCHEMA_HEADER, POLICY_SCHEMA_VERSION])
    return next
  }
  const next = {}
  if (headers && typeof headers === 'object') {
    for (const [key, value] of Object.entries(headers)) {
      if (key.toLowerCase() !== POLICY_SCHEMA_HEADER.toLowerCase()) next[key] = value
    }
  }
  next[POLICY_SCHEMA_HEADER] = POLICY_SCHEMA_VERSION
  return next
}

export function withPolicySchemaHeader(path, options = {}) {
  const requestOptions = options ?? {}
  if (!isPolicyWriteRequest(path, requestOptions.method)) return requestOptions
  return { ...requestOptions, headers: mergePolicySchemaHeader(requestOptions.headers) }
}

export function isPolicySchemaConflict(error) {
  if (!error || error.status !== 409) return false
  if (error.policySchemaConflict === true) return true
  const code = typeof error.body?.code === 'string' ? error.body.code.trim() : ''
  if (code) {
    if (NON_SCHEMA_CONFLICT_CODES.has(code)) return false
    if (SCHEMA_CONFLICT_CODE.test(code)) return true
  }
  if (error.path) return false
  const text = String(error.body?.error ?? error.body?.message ?? error.message ?? '')
  if (!text || CONCURRENT_CONFLICT_TEXT.test(text)) return false
  return SCHEMA_CONFLICT_TEXT.test(text)
}

export function policySchemaConflictMessage(error) {
  const raw = String(error?.body?.error ?? error?.body?.message ?? error?.message ?? '').trim()
  if (raw && /刷新/.test(raw)) return raw
  if (raw && !/^(?:请求失败|删除失败|保存失败|导入失败|conflict|refresh)/i.test(raw)) {
    return `${raw}；请刷新页面加载最新规则界面后再操作。`
  }
  return DEFAULT_SCHEMA_REFRESH_MESSAGE
}

export async function readPolicyDeleteError(response, fallback) {
  const problem = await response.json().catch(() => null)
  const error = new Error(problem?.error ?? problem?.message ?? `${fallback} (${response.status})`)
  error.status = response.status
  if (response.status === 409) error.body = problem
  if (isPolicySchemaConflict(error)) {
    error.policySchemaConflict = true
    error.message = policySchemaConflictMessage(error)
  }
  return error
}
