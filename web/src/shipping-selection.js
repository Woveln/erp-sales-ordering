const REQUIRED_FIELDS = ['address_id', 'address_version', 'is_default', 'recipient', 'mobile', 'phone', 'address', 'postal_code']
const TEXT_FIELDS = ['recipient', 'mobile', 'phone', 'address', 'postal_code']
const READ_ONLY_NOTICE = '当前仅可读取客户地址，暂不能自动写入智邦合同；请留空下单，请经办人在智邦手工核对和设置收货地址，或待设址能力启用后再选。'

function own(object, key) {
  return Object.prototype.hasOwnProperty.call(object, key)
}

function shippingField(view, key) {
  if (view && typeof view === 'object' && own(view, key)) return view[key]
  if (view?.order && typeof view.order === 'object' && own(view.order, key)) return view.order[key]
  return undefined
}

function rawIdentity(value) {
  if (typeof value === 'string') return value
  if (typeof value === 'number' && Number.isSafeInteger(value)) return String(value)
  return ''
}

function sameIdentity(actual, expected) {
  if (typeof actual === 'string') return typeof expected === 'string' && actual === expected
  if (typeof actual === 'number' && Number.isSafeInteger(actual) && typeof expected === 'string') {
    return expected !== '' && !/^0\d/.test(expected) && String(actual) === expected
  }
  return false
}

function normalizeAddressRow(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { error: '地址列表中存在格式无效的记录' }
  }
  for (const field of REQUIRED_FIELDS) {
    if (!own(raw, field)) return { error: '地址列表缺少字段：' + field }
  }
  if (typeof raw.address_id !== 'string' || raw.address_id === '') {
    return { error: '地址编号无效，请联系管理员核对智邦客户地址' }
  }
  if (typeof raw.address_version !== 'string' || raw.address_version === '') {
    return { error: '地址版本无效，请联系管理员核对智邦客户地址' }
  }
  if (![true, false, null].includes(raw.is_default)) {
    return { error: '地址默认状态不明确，请稍后重试' }
  }
  const address = { address_id: raw.address_id, address_version: raw.address_version, is_default: raw.is_default }
  for (const field of TEXT_FIELDS) {
    if (raw[field] !== null && typeof raw[field] !== 'string') {
      return { error: '地址字段格式无效：' + field }
    }
    address[field] = raw[field]
  }
  return { address }
}

export function shippingAddressesPath(customerId) {
  const raw = rawIdentity(customerId)
  if (!raw) return null
  return '/customers/' + encodeURIComponent(raw) + '/shipping-addresses'
}

export function normalizeShippingAddresses(payload, expectedCustomerId) {
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) {
    return { ok: false, code: 'invalid_payload', error: '客户收货地址列表格式无效' }
  }
  if (own(payload, 'ok') && payload.ok !== true) {
    return { ok: false, code: 'invalid_payload', error: '客户收货地址列表格式无效' }
  }
  if (own(payload, 'shipping_write_enabled') && typeof payload.shipping_write_enabled !== 'boolean') {
    return { ok: false, code: 'invalid_payload', error: '客户收货地址能力标识无效' }
  }
  const expected = rawIdentity(expectedCustomerId)
  if (!expected || !sameIdentity(payload.customer_id, expected)) {
    return { ok: false, code: 'customer_mismatch', error: '收货地址列表与所选客户不一致，请重新选择客户' }
  }
  if (!Array.isArray(payload.addresses)) {
    return { ok: false, code: 'invalid_addresses', error: '客户收货地址列表格式无效' }
  }
  const seen = new Set()
  const addresses = []
  for (const raw of payload.addresses) {
    const normalized = normalizeAddressRow(raw)
    if (normalized.error) return { ok: false, code: 'invalid_address', error: normalized.error }
    if (seen.has(normalized.address.address_id)) {
      return { ok: false, code: 'duplicate_address_id', error: '客户收货地址编号重复，请到智邦核对后再试' }
    }
    seen.add(normalized.address.address_id)
    addresses.push(normalized.address)
  }
  return {
    ok: true,
    customerId: rawIdentity(payload.customer_id),
    addresses,
    writeEnabled: payload.shipping_write_enabled === true,
  }
}

export function defaultShippingAddressStatus(addresses = []) {
  const list = Array.isArray(addresses) ? addresses : []
  if (!list.length) return 'none'
  if (list.some(row => row?.is_default !== true && row?.is_default !== false)) return 'unknown'
  const defaults = list.filter(row => row?.is_default === true)
  if (defaults.length === 1) return 'unique'
  if (defaults.length > 1) return 'ambiguous'
  return 'none'
}

export function normalizeShippingSelection(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  if (typeof value.address_id !== 'string' || value.address_id === '') return null
  if (typeof value.address_version !== 'string' || value.address_version === '') return null
  return { address_id: value.address_id, address_version: value.address_version }
}

export function shippingSelectionForRow(row) {
  return normalizeShippingSelection(row)
}

export function defaultShippingSelection(addresses = []) {
  if (defaultShippingAddressStatus(addresses) !== 'unique') return null
  return shippingSelectionForRow(addresses.find(row => row.is_default === true))
}

export function matchShippingSelection(addresses = [], selection = null) {
  const wanted = normalizeShippingSelection(selection)
  if (!wanted || !Array.isArray(addresses)) return null
  return addresses.find(row => row?.address_id === wanted.address_id
    && row?.address_version === wanted.address_version) ?? null
}

export function savedShippingSelection(...sources) {
  return savedShippingSelectionState(...sources).selection
}

export function savedShippingSelectionState(...sources) {
  for (const source of sources) {
    if (!source || typeof source !== 'object' || Array.isArray(source)) continue
    if (own(source, 'shipping_selection')) {
      if (source.shipping_selection === null) return { selection: null, invalid: false, explicitBlank: true }
      if (source.shipping_selection === undefined) continue
      const selection = normalizeShippingSelection(source.shipping_selection)
      return selection
        ? { selection, invalid: false, explicitBlank: false }
        : { selection: null, invalid: true, explicitBlank: false }
    }
    const address = source.shipping_address
    if (address && typeof address === 'object' && !Array.isArray(address)
      && (own(address, 'address_id') || own(address, 'address_version'))) {
      const selection = normalizeShippingSelection(address)
      return selection
        ? { selection, invalid: false, explicitBlank: false }
        : { selection: null, invalid: true, explicitBlank: false }
    }
    if (own(source, 'address_id') || own(source, 'address_version')) {
      const selection = normalizeShippingSelection(source)
      return selection
        ? { selection, invalid: false, explicitBlank: false }
        : { selection: null, invalid: true, explicitBlank: false }
    }
  }
  return { selection: null, invalid: false, explicitBlank: false }
}

export function shippingSnapshot(snapshot) {
  const value = snapshot?.shipping_address
  return value && typeof value === 'object' && !Array.isArray(value) ? value : null
}

export function historicalShippingAddress(snapshot, draft) {
  const structured = shippingSnapshot(snapshot) ?? shippingSnapshot(draft)
  if (structured) {
    return {
      recipient: typeof structured.recipient === 'string' ? structured.recipient : '',
      mobile: typeof structured.mobile === 'string' ? structured.mobile : '',
      phone: typeof structured.phone === 'string' ? structured.phone : '',
      address: typeof structured.address === 'string' ? structured.address : '',
      postal_code: typeof structured.postal_code === 'string' ? structured.postal_code : '',
    }
  }
  const header = snapshot?.header ?? draft?.header ?? {}
  const address = typeof snapshot?.address === 'string' ? snapshot.address
    : typeof draft?.address === 'string' ? draft.address : ''
  const recipient = typeof header.recipient === 'string' ? header.recipient : ''
  const phone = typeof header.recipient_phone === 'string' ? header.recipient_phone : ''
  if (!address && !recipient && !phone) return null
  return { recipient, mobile: '', phone, address, postal_code: '' }
}

export function resolveInitialShippingSelection({
  mode = 'new', delivery = true, addresses = [], saved = null, invalidSelection = false,
  allowAutoSelect = true,
} = {}) {
  if (!delivery) return { selection: null, notice: '', tone: '' }
  const savedSelection = normalizeShippingSelection(saved)
  const matched = matchShippingSelection(addresses, savedSelection)
  if (mode === 'conflict') {
    return {
      selection: savedSelection,
      invalid: invalidSelection && !savedSelection,
      conflict: true,
      notice: '收货地址已变化，请重新选择，或明确选择留空下单',
      tone: 'error',
    }
  }
  if (mode === 'restore') {
    if (invalidSelection && !savedSelection) {
      return {
        selection: null,
        invalid: true,
        notice: '原收货地址选择信息不完整，请重新选择或明确留空下单',
        tone: 'error',
      }
    }
    if (matched) {
      return { selection: shippingSelectionForRow(matched), invalid: false, notice: '', tone: '' }
    }
    if (savedSelection) {
      return {
        selection: savedSelection,
        invalid: false,
        notice: '原收货地址已变更或不可用，请重新选择，或明确选择留空下单',
        tone: 'error',
      }
    }
    return {
      selection: null,
      invalid: false,
      notice: '原单未保存收货地址编号，可留空下单或重新选择',
      tone: 'hint',
    }
  }
  if (mode === 'repeated') {
    if (savedSelection && !matched) {
      return {
        selection: null,
        invalid: false,
        notice: '原收货地址已变更或不可用，请重新选择，或确认留空下单',
        tone: 'hint',
      }
    }
    return {
      selection: null,
      invalid: false,
      notice: '复制单请重新确认收货地址，也可留空下单',
      tone: 'hint',
    }
  }
  const status = defaultShippingAddressStatus(addresses)
  if (status === 'unique') {
    if (!allowAutoSelect) {
      return { selection: null, invalid: false, notice: READ_ONLY_NOTICE, tone: 'hint' }
    }
    return { selection: defaultShippingSelection(addresses), invalid: false, notice: '', tone: '' }
  }
  if (status === 'ambiguous' || status === 'unknown') {
    return {
      selection: null,
      invalid: false,
      notice: '客户地址未提供唯一明确的默认地址，请手动选择',
      tone: 'hint',
    }
  }
  return { selection: null, invalid: false, notice: '', tone: '' }
}

export function shippingSelectionState({
  delivery = false, addresses = [], selection = null, loading = false,
  loaded = false, error = '', notice = '', tone = '', explicitBlank = false,
  conflict = false, invalidSelection = false, writeDisabled = false,
} = {}) {
  if (!delivery) {
    return {
      state: 'not_required', row: null, selected: false, required: false,
      blockReason: '', notice: '', tone: '',
    }
  }
  const row = matchShippingSelection(addresses, selection)
  if (conflict) {
    const text = error
      ? '收货地址已变化，请重新选择或明确选择留空下单。重新读取客户地址失败：' + error
      : (notice || '收货地址已变化，请重新选择或明确选择留空下单')
    return {
      state: 'conflict', row: null, selected: false, required: false,
      blockReason: text, notice: text, tone: 'error',
    }
  }
  if (invalidSelection && !row) {
    const text = notice || '原收货地址选择信息不完整，请重新选择或明确留空下单'
    return {
      state: 'stale', row: null, selected: false, required: false,
      blockReason: text, notice: text, tone: 'error',
    }
  }
  if (selection && !row) {
    if (loading && !loaded && addresses.length === 0) {
      const text = '正在确认所选收货地址，请稍候'
      return { state: 'loading', row: null, selected: false, required: false, blockReason: text, notice: text, tone: '' }
    }
    if (error) {
      const text = '暂时无法确认所选收货地址：' + error
      return {
        state: 'error', row: null, selected: false, required: false,
        blockReason: text, notice: text, tone: 'error',
      }
    }
    const text = notice || '所选收货地址已变更或不可用，请重新选择或明确留空下单'
    return {
      state: 'stale', row: null, selected: false, required: false,
      blockReason: text, notice: text, tone: tone || 'error',
    }
  }
  if (error) {
    const text = notice || error
    return { state: 'error', row: null, selected: false, required: false, blockReason: '', notice: text, tone: 'error' }
  }
  if (!row) {
    if (loading && !loaded) {
      const text = notice || '正在读取客户收货地址…'
      return {
        state: 'loading', row: null, selected: false, required: false,
        blockReason: explicitBlank ? '' : '正在读取客户收货地址，请稍候',
        notice: text, tone: '',
      }
    }
    if (loaded && addresses.length === 0) {
      const text = notice || '该客户在智邦未维护收货地址，可留空下单，请经办人在智邦手工核对和设置'
      return {
        state: 'empty', row: null, selected: false, required: false,
        blockReason: '', notice: text, tone: tone || 'hint',
      }
    }
    if (explicitBlank) {
      const text = writeDisabled && addresses.length > 0
        ? READ_ONLY_NOTICE
        : notice || '未选择收货地址，本单收货地址将留空；不会写入或清除智邦合同地址，请经办人在智邦手工核对和设置。'
      return {
        state: 'optional', row: null, selected: false, required: false,
        blockReason: '', notice: text, tone: tone || 'hint',
      }
    }
    if (loaded) {
      const text = writeDisabled && addresses.length > 0
        ? READ_ONLY_NOTICE
        : notice || '未选择收货地址，本单收货地址将留空；不会写入或清除智邦合同地址，请经办人在智邦手工核对和设置。'
      return {
        state: 'optional', row: null, selected: false, required: false,
        blockReason: '', notice: text, tone: tone || 'hint',
      }
    }
    const text = notice || ''
    return {
      state: 'idle', row: null, selected: false, required: false,
      blockReason: '', notice: text, tone: tone || '',
    }
  }
  if (writeDisabled) {
    return {
      state: 'read_only', row, selected: true, required: false,
      blockReason: READ_ONLY_NOTICE, notice: READ_ONLY_NOTICE, tone: 'hint',
    }
  }
  return { state: 'selected', row, selected: true, required: false, blockReason: '', notice: '', tone: '' }
}

export function shippingSelectionInput(delivery, row) {
  if (!delivery || !row) {
    return { shipping_selection: undefined, address: '', recipient: '', recipient_phone: '' }
  }
  return {
    shipping_selection: shippingSelectionForRow(row),
    address: row.address ?? '',
    recipient: row.recipient ?? '',
    recipient_phone: row.mobile || row.phone || '',
  }
}

export function shippingSelectionBody(delivery, selection, row) {
  const normalized = delivery ? normalizeShippingSelection(selection) : null
  const derived = shippingSelectionInput(delivery, row)
  return {
    shipping_selection: normalized ?? undefined,
    address: derived.address,
    recipient: derived.recipient,
    recipient_phone: derived.recipient_phone,
  }
}

export function shippingPhoneLines(row) {
  if (!row) return []
  const lines = []
  if (row.mobile) lines.push({ label: '手机', value: row.mobile })
  if (row.phone) lines.push({ label: '电话', value: row.phone })
  return lines
}

export function shippingAddressLoadError(error) {
  if (!error) return { kind: 'read_failed', message: '' }
  if (error.name === 'AbortError') return { kind: 'aborted', message: '' }
  const status = error.status
  const body = error.body && typeof error.body === 'object' ? error.body : {}
  const code = String(body.code ?? body.error?.code ?? error.code ?? '')
  if (status === 401) {
    return { kind: 'auth', message: '登录状态已失效，请重新登录后再读取收货地址，或留空下单。' }
  }
  if (status === 403) {
    return { kind: 'forbidden', message: '当前账号无权读取该客户的收货地址，可留空下单；如需核对请联系业务员或管理员。' }
  }
  if (status === 404) {
    return { kind: 'not_found', message: '未找到该客户或无权查看其收货地址，可留空下单。' }
  }
  if (['shipping_address_unavailable', 'shipping_addresses_unavailable', 'shipping_address_disabled',
    'shipping_addresses_disabled', 'feature_disabled', 'not_configured', 'config_error'].includes(code) || status === 501) {
    return {
      kind: 'unavailable',
      message: '智邦收货地址读取暂不可用（功能未启用、配置异常或旧版 Bridge 不支持），可重试或留空下单；不带地址不会写入或清除智邦合同地址。',
    }
  }
  if (status === 502 || status === 503 || status === 504) {
    return {
      kind: 'read_failed',
      message: '暂时无法读取智邦客户收货地址，可重试或留空下单；不带地址不会写入或清除智邦合同地址。',
    }
  }
  if (code === 'customer_mismatch') {
    return { kind: 'invalid', message: '收货地址列表与所选客户不一致，请重新选择客户，或留空开单。' }
  }
  if (code === 'duplicate_address_id') {
    return { kind: 'invalid', message: '客户收货地址编号重复，请到智邦核对后再试；当前也可留空开单。' }
  }
  if (code.startsWith('invalid_') || code === 'invalid_address') {
    return { kind: 'invalid', message: '客户收货地址列表格式不完整或无效，请到智邦核对地址资料，或重试、留空开单。' }
  }
  return {
    kind: 'read_failed',
    message: '客户收货地址读取失败，可重试或留空下单；不带地址不会写入或清除智邦合同地址。',
  }
}

export function shippingAddressChanged(error) {
  if (!error || error.status !== 409) return false
  const body = error.body ?? {}
  return body.code === 'address_changed'
    || body.error_code === 'address_changed'
    || body.error === 'address_changed'
    || body.error?.code === 'address_changed'
    || body.error?.error?.code === 'address_changed'
    || body.detail?.code === 'address_changed'
}

export function shippingReconcilePath(orderId) {
  if (orderId == null) return null
  if (typeof orderId === 'number' && !Number.isSafeInteger(orderId)) return null
  if (String(orderId) === '') return null
  return '/orders/' + encodeURIComponent(String(orderId)) + '/shipping-address/reconcile'
}

export function shippingReconcileInput(view) {
  const revision = shippingField(view, 'shipping_revision')
  return Number.isInteger(revision) ? { expected_revision: revision } : null
}

export function shippingReconcileErrorText(error) {
  if (!error) return '暂时无法完成收货地址核对，请稍后重试；不要重复建单。'
  if (error.status === 401) return '登录状态已失效，请重新登录后再核对。'
  if (error.status === 403) return '当前账号无权核对这张订单的收货地址。'
  const body = error.body && typeof error.body === 'object' ? error.body : {}
  const code = String(body.code ?? body.error?.code ?? error.code ?? '')
  if (code === 'shipping_progress_changed') {
    return '订单进度已更新，已刷新最新状态，请核对后再操作。'
  }
  if (code === 'no_shipping_progress') {
    return '这张订单没有可核对的收货地址进度，不会自动初始化补址，无需重复核对。'
  }
  if (code === 'no_contract') {
    return '尚未找到已关联的智邦合同，暂时无法核对收货地址，无需重复建单。'
  }
  if (code === 'config_error') {
    return '当前暂不能自动核对智邦合同收货地址（功能未启用或配置不可用）。本单已创建，请到智邦核对合同收货地址，无需重复建单。'
  }
  if (code === 'shipping_read_failed' || [502, 503, 504].includes(error.status)) {
    return '暂时无法读取智邦合同收货地址，订单状态已保留，可稍后重试只读核对。'
  }
  if (error.status === 404) return '未找到可核对的智邦合同收货地址记录，无需重复建单。'
  return '暂时无法完成收货地址核对，请稍后重试；不要重复建单。'
}

function pendingVerificationDetail(reason) {
  if (reason === 'set_failed') {
    return '智邦合同已创建，但收货地址写入未完成。请到智邦核对合同及收货地址，如需补录请在智邦处理；无需重复建单，地址状态不影响审核与返利。'
  }
  if (['set_unknown', 'set_pending', 'set_in_progress'].includes(reason)) {
    return '智邦合同已创建，收货地址尚未确认。请到智邦核对合同及收货地址；无需重复建单，地址状态不影响审核与返利。'
  }
  if (reason === 'content_match') {
    return '智邦合同回读的收件信息与所选地址一致，但缺少地址编号，仅标记待核对；不会自动重写。请到智邦核对，无需重复建单。'
  }
  if (reason === 'incomplete_snapshot') {
    return '合同已创建，但所选地址快照信息不完整，无法自动核对。请到智邦核对收货地址，无需重复建单。'
  }
  if (['not_set', 'address_changed', 'source_version_changed'].includes(reason)) {
    return '智邦合同已创建，所选收货地址尚未写入或已变化。请到智邦核对合同收货地址后人工处理，无需重复建单。'
  }
  if (reason === 'contract_locked') {
    return '智邦合同的收货地址暂无法确认。请到智邦核对合同及收货地址；本单已创建，无需重复建单，地址状态不影响审核与返利。'
  }
  if (reason === 'read_failed') {
    return '暂时无法读取智邦合同收货地址，本单已创建。请稍后只读核对，或到智邦核对；无需重复建单。'
  }
  if (['content_mismatch', 'address_id_mismatch', 'contract_modified', 'contract_identity_mismatch'].includes(reason)) {
    return '智邦合同中的收货信息与所选记录可能不一致，不会自动覆盖。请到智邦核对合同及收货地址；本单已创建，无需重复建单。'
  }
  return '合同已创建，请到智邦核对合同收货地址；无需重复提交或重新建单，地址状态不影响审核与返利。'
}

function conflictDetail(reason) {
  if (reason === 'set_failed') {
    return '智邦合同已创建，但收货地址写入未完成。请到智邦核对合同及收货地址，如需补录请在智邦处理；无需重复建单，地址状态不影响审核与返利。'
  }
  if (reason === 'contract_locked') {
    return '智邦合同的收货地址暂无法确认。请到智邦核对合同及收货地址；本单已创建，无需重复建单，地址状态不影响审核与返利。'
  }
  if (['content_mismatch', 'address_id_mismatch', 'contract_modified'].includes(reason)) {
    return '智邦合同中已有不同或部分人工填写的收货信息，系统不会覆盖。请到智邦核对合同收货地址；本单已创建，请勿重复建单。'
  }
  if (reason === 'contract_identity_mismatch') {
    return '智邦合同客户或编号与所选记录不一致，需人工核对。请到智邦核对合同及收货地址；本单已创建，请勿重复建单。'
  }
  if (reason === 'read_failed') {
    return '暂时无法读取智邦合同收货地址，本单已创建。请稍后重试只读核对或到智邦核对，无需重复建单。'
  }
  if (reason === 'address_changed') {
    return '所选收货地址已变化，智邦合同已创建。请到智邦核对合同收货地址；无需重复建单。'
  }
  return '智邦合同收货地址存在差异，需人工核对，不会自动覆盖。请到智邦核对合同及收货地址；本单已创建，请勿重复建单。'
}

export function shippingStatusMeta(view, { staff = false, lookup = null, identity } = {}) {
  const status = shippingField(view, 'shipping_status')
  const rawActions = shippingField(view, 'shipping_actions')
  const actions = Array.isArray(rawActions) ? rawActions : []
  if (!status) {
    return {
      recognized: false, status: '', label: '', detail: '', tone: '', reason: null, canReconcile: false,
    }
  }
  const rawReasonValue = shippingField(view, 'shipping_reason')
  const rawReason = typeof rawReasonValue === 'string' ? rawReasonValue : null
  const reason = staff ? rawReason : null
  const manual = ['manual_address', 'manual_drift'].includes(reason)
  const manualDetail = canReadManualShipping(identity, view)
    ? (reason === 'manual_drift' ? '现址与上次核对结果不同。' : '') + '请读取合同收货地址核对，不要重复提交。'
    : '请联系有权限的经办人核对收货地址。'
  const checkedShipping = staff && view?.order?.state === 'pending' && ['conflict', 'pending_verification'].includes(status)
    && lookup?.read_only === true && lookup.ownership === 'receipt_bound' ? lookup.shipping : null
  if (checkedShipping === 'readback_mismatch') {
    return {
      recognized: true, status, label: '收货地址冲突，请人工核对', detail: conflictDetail('content_mismatch'),
      tone: 'error', reason: checkedShipping, canReconcile: false,
    }
  }
  if (['address_matches_only', 'baseline_matches'].includes(checkedShipping)) {
    return {
      recognized: true, status, label: '回查地址一致，订单待审核',
      detail: (lookup.shipping === 'address_matches_only' ? '保存结果仍未确认。' : '')
        + '请财务核对原合同，不要重复建单或写入地址。',
      tone: 'warning', reason, canReconcile: false,
    }
  }
  const canReconcile = Boolean(staff && ['pending_verification', 'conflict'].includes(status)
    && actions.includes('reconcile') && Number.isInteger(shippingField(view, 'shipping_revision')))
  switch (status) {
    case 'not_required':
      return {
        recognized: true, status, label: '自提（无需收货地址）',
        detail: staff ? '本单为自提，无需选择、写入或核对收货地址。'
          : '本单为自提，无需收货地址。',
        tone: 'neutral', reason, canReconcile: false,
      }
    case 'not_selected': {
      const historical = typeof view?.snapshot?.address === 'string' && view.snapshot.address.trim() !== ''
      return {
        recognized: true, status, label: '未选择收货地址',
        detail: staff
          ? (historical
            ? '本单为历史收货信息或未关联客户地址，不会自动补写、修改或清除智邦合同地址。'
            : '本单未选择客户收货地址，不会写入或清除智邦合同地址。送货请经办人在智邦手工核对和设置。')
          : (historical ? '本单使用历史收货信息，如需调整请联系业务员。' : '本单未选择收货地址，如需补充请联系业务员。'),
        tone: 'neutral', reason, canReconcile: false,
      }
    }
    case 'pending_contract':
      return {
        recognized: true, status, label: '待创建智邦合同',
        detail: staff
          ? '已选择客户收货地址，待智邦合同创建后核对；地址状态不影响订单审核与返利。'
          : '已选择收货地址，订单正在处理中。',
        tone: 'warning', reason, canReconcile: false,
      }
    case 'pending_verification':
      return {
        recognized: true, status, label: '合同已创建，收货地址待核对',
        detail: staff
          ? (manual ? manualDetail : pendingVerificationDetail(rawReason))
          : '订单已创建，收货信息待核对；请保留订单号并联系业务员，无需重复下单。',
        tone: 'warning', reason, canReconcile,
      }
    case 'conflict':
      if (view?.order?.state === 'pending' && !['readback_mismatch', 'content_mismatch', 'address_id_mismatch', 'contract_modified',
        'contract_identity_mismatch', 'shipping_conflict', 'write_conflict', 'address_changed', 'set_rejected',
        'set_failed', 'contract_locked'].includes(rawReason)) {
        return {
          recognized: true, status, label: '收货地址待核实',
          detail: staff ? '保存结果尚未确认，请核对原合同，不要重复建单或写入地址。'
            : '请保留订单号并联系业务员，无需重复下单。',
          tone: 'warning', reason, canReconcile,
        }
      }
      return {
        recognized: true, status, label: '收货地址冲突，请人工核对',
        detail: staff
          ? (manual ? manualDetail : conflictDetail(rawReason))
          : '收货信息需人工核对；请保留订单号并联系业务员，无需重复下单。',
        tone: 'error', reason, canReconcile,
      }
    case 'verified':
      return {
        recognized: true, status, label: '收货地址已核对',
        detail: staff
          ? '智邦合同收货信息与所选地址一致，已核对，无需重复写入。'
          : '订单收货信息已确认。',
        tone: 'success', reason, canReconcile: false,
      }
    default:
      return {
        recognized: true, status: String(status), label: '收货地址状态待核对',
        detail: staff
          ? '请到智邦核对合同及收货地址；本单已创建，请勿重复建单。'
          : '收货信息待确认；请保留订单号并联系业务员，无需重复下单。',
        tone: 'warning', reason, canReconcile: false,
      }
  }
}

export function shippingReconcileResultText(view, { staff = true } = {}) {
  const meta = shippingStatusMeta(view, { staff })
  if (!meta.recognized) return '已完成收货地址只读核对。'
  if (meta.status === 'verified') return '收货地址已核对。'
  if (meta.status === 'conflict') return '只读核对完成：收货地址冲突，请人工核对。'
  if (meta.status === 'pending_verification') return '只读核对完成：合同已创建，收货地址待核对。'
  return '只读核对完成：' + meta.label + '。'
}

export function shippingWriteUnavailable(error) {
  if (!error) return false
  const body = error.body && typeof error.body === 'object' ? error.body : {}
  const code = String(body.code ?? body.error?.code ?? error.code ?? '')
  if (['shipping_write_disabled', 'shipping_address_write_disabled', 'shipping_write_unavailable',
    'write_disabled'].includes(code)) return true
  const text = String(body.error?.message ?? body.message ?? body.error ?? error.message ?? '')
  return /不能自动写入|暂不能写入|未启用.{0,8}设址|设址能力|收货地址.{0,12}(配置|写入).{0,8}(未启用|不可用)|shipping_write/i.test(text)
}

export function shippingAddressServiceUnavailable(error) {
  if (!error) return false
  const body = error.body && typeof error.body === 'object' ? error.body : {}
  const code = String(body.code ?? body.error?.code ?? error.code ?? '')
  return ['shipping_address_unavailable', 'shipping_addresses_unavailable', 'shipping_address_disabled',
    'shipping_addresses_disabled', 'feature_disabled', 'not_configured', 'config_error'].includes(code)
}

export function shippingWriteUnavailableText() {
  return '当前暂不能自动写入智邦合同收货地址（设址能力未启用或不可用）。请改用留空开单，已保留当前地址选择；请经办人在智邦手工核对和设置收货地址，或待设址能力启用后再选。'
}

export function shippingAddressServiceUnavailableText() {
  return '暂时无法读取或核对所选收货地址（功能未启用或配置不可用）。请重新读取地址或改用留空；若原单已生成，请保留原单，不要重复建单。'
}

export function shippingSubmissionErrorText(error) {
  if (!error) return ''
  const body = error.body && typeof error.body === 'object' ? error.body : {}
  const code = String(body.code ?? body.error?.code ?? error.code ?? '')
  if (code === 'state_conflict') {
    return '当前单据状态已变化，请先刷新订单状态后再处理；不要重复提交。'
  }
  if (code === 'address_conflict') {
    return '智邦合同已有不同或部分人工填写的收货信息，系统不会覆盖。请到订单列表或智邦核对原合同，不要重复建单。'
  }
  if (code === 'address_changed') {
    return '所选收货地址已变化，请按原单号核对；退回后重新选择或明确留空提交，不要重复建单。'
  }
  if (['shipping_write_disabled', 'shipping_address_write_disabled', 'shipping_write_unavailable'].includes(code)) {
    return '当前未启用收货地址自动设址，请清除收货地址并留空提交，请经办人在智邦手工核对和设置；不要重复建单。'
  }
  if (['shipping_address_unavailable', 'shipping_addresses_unavailable', 'feature_disabled',
    'not_configured', 'config_error'].includes(code)) {
    return '暂时无法核对收货地址（功能未启用或配置不可用）。请稍后重试；如仍未恢复，请清除收货地址并留空提交，请经办人在智邦手工核对和设置；不要重复建单。'
  }
  if (['upstream_duplicate', 'shipping_contract_pending_verification', 'contract_locked', 'set_unknown', 'set_failed'].includes(code)) {
    return '智邦合同提交结果暂待核对，请先到订单列表或原单详情查看，不要重复提交或重新建单。'
  }
  return ''
}

export function shippingCustomerKey(value) {
  return rawIdentity(value)
}
export const shippingDeadline = '收货地址仅供查询。合同生成后，请经办人在智邦核对并设置收货地址。'
export function canReadManualShipping(identity, { order, snapshot, can_manage_contract } = {}) {
  return Boolean(identity?.staff && identity.can_submit_contract && can_manage_contract &&
    order?.state === 'approved' && snapshot?.delivery_method === 'delivery' &&
    order.zhibang_id && order.zhibang_number)
}

export function manualConflictMessage(result) {
  if (result.pending) return '修改结果待核对，请勿重复提交。'
  if (result.verified) return '已核对现址，无需重复提交。'
  if (!result.writable) return '合同现址只读，请联系有权限的经办人。'
  if (!result.addresses?.length) return '该客户暂无可选地址。'
  return '合同或地址已变化，请核对现址并重新选择。'
}
