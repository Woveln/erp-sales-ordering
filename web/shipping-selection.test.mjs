import assert from 'node:assert/strict'
import test from 'node:test'
import { canReadManualShipping, manualConflictMessage } from './src/shipping-selection.js'

test('手动读取现址仅限有权员工管理的已关联合同送货单', () => {
  const user = { staff: true, can_submit_contract: true }
  const order = { state: 'approved', zhibang_id: '71', zhibang_number: 'fixture' }
  const view = { order, snapshot: { delivery_method: 'delivery' }, can_manage_contract: true }
  assert.equal(canReadManualShipping(user, view), true)
  for (const change of [{staff:false}, {can_submit_contract:false}]) {
    assert.equal(canReadManualShipping({...user,...change}, view), false)
  }
  for (const change of [{can_manage_contract:false}, {snapshot:{delivery_method:'pickup'}},
    {order:{...order,state:'pending'}}, {order:{...order,zhibang_id:null}}, {order:{...order,zhibang_number:null}}]) {
    assert.equal(canReadManualShipping(user, {...view,...change}), false)
  }
})
import {
  defaultShippingAddressStatus, defaultShippingSelection, historicalShippingAddress,
  matchShippingSelection, normalizeShippingAddresses, normalizeShippingSelection,
  resolveInitialShippingSelection, savedShippingSelection, savedShippingSelectionState,
  shippingAddressChanged, shippingAddressLoadError, shippingAddressesPath, shippingCustomerKey,
  shippingPhoneLines, shippingReconcileErrorText, shippingReconcileInput, shippingReconcilePath,
  shippingReconcileResultText, shippingSelectionBody, shippingSelectionForRow, shippingSelectionInput,
  shippingSelectionState, shippingSnapshot, shippingStatusMeta, shippingSubmissionErrorText,
  shippingAddressServiceUnavailable, shippingAddressServiceUnavailableText, shippingWriteUnavailable,
  shippingWriteUnavailableText,
} from './src/shipping-selection.js'

const address = (id, version, patch = {}) => ({
  address_id: id,
  address_version: version,
  is_default: false,
  recipient: '合成收件人',
  mobile: '13800000000',
  phone: null,
  address: '合成省合成市合成路 1 号',
  postal_code: '000000',
  ...patch,
})

const listPayload = (addresses, patch = {}) => ({
  ok: true,
  customer_id: '0012345678901234567890',
  shipping_write_enabled: true,
  addresses,
  ...patch,
})

test('客户、地址和合同标识保留原始字符串，不经过浮点或补零改写', () => {
  assert.equal(shippingAddressesPath('0012345678901234567890'),
    '/customers/0012345678901234567890/shipping-addresses')
  assert.equal(shippingAddressesPath('客户/甲'), '/customers/%E5%AE%A2%E6%88%B7%2F%E7%94%B2/shipping-addresses')
  assert.equal(shippingAddressesPath(''), null)
  assert.equal(shippingAddressesPath(null), null)
  assert.equal(shippingAddressesPath(9007199254740992), null)
  assert.equal(shippingCustomerKey('000123'), '000123')
  assert.equal(shippingCustomerKey(12), '12')
  assert.equal(shippingReconcilePath('ord/001'), '/orders/ord%2F001/shipping-address/reconcile')
  assert.equal(shippingReconcilePath('000123'), '/orders/000123/shipping-address/reconcile')
  assert.equal(shippingReconcilePath(''), null)
  assert.equal(shippingReconcilePath(9007199254740992), null)
})

test('地址列表严格校验客户归属、原始字段、三态默认和写能力布尔', () => {
  const payload = listPayload([address('sa_001', 'v1_001', { is_default: true, phone: '0512-00000000' })])
  const normalized = normalizeShippingAddresses(payload, '0012345678901234567890')
  assert.equal(normalized.ok, true)
  assert.equal(normalized.customerId, '0012345678901234567890')
  assert.equal(normalized.writeEnabled, true)
  assert.equal(normalized.addresses[0].address_id, 'sa_001')
  assert.equal(normalized.addresses[0].address_version, 'v1_001')
  assert.equal(normalized.addresses[0].phone, '0512-00000000')
  assert.equal(normalized.addresses[0].postal_code, '000000')

  const empty = normalizeShippingAddresses(listPayload([]), '0012345678901234567890')
  assert.equal(empty.ok, true)
  assert.deepEqual(empty.addresses, [])
  assert.equal(empty.writeEnabled, true)

  const noCapability = normalizeShippingAddresses({
    ok: true, customer_id: '0012345678901234567890', addresses: [],
  }, '0012345678901234567890')
  assert.equal(noCapability.ok, true)
  assert.equal(noCapability.writeEnabled, false)
  const readOnly = normalizeShippingAddresses(listPayload([], { shipping_write_enabled: false }),
    '0012345678901234567890')
  assert.equal(readOnly.writeEnabled, false)
  assert.equal(normalizeShippingAddresses(listPayload([], { shipping_write_enabled: 'true' }),
    '0012345678901234567890').code, 'invalid_payload')
  assert.equal(normalizeShippingAddresses(listPayload([], { ok: false }),
    '0012345678901234567890').code, 'invalid_payload')

  assert.equal(normalizeShippingAddresses(listPayload([address('sa_001', 'v1_001')], { customer_id: '1' }), '01').code,
    'customer_mismatch')
  assert.equal(normalizeShippingAddresses(listPayload([address('sa_001', 'v1_001')], { customer_id: 1 }), '1').ok, true)
  assert.equal(normalizeShippingAddresses(listPayload([address('sa_001', 'v1_001')], { customer_id: 1 }), '01').code,
    'customer_mismatch')
  assert.equal(normalizeShippingAddresses(listPayload([address('sa_001', 'v1_001')],
    { customer_id: 9007199254740992 }), '9007199254740992').code, 'customer_mismatch')
  assert.equal(normalizeShippingAddresses(listPayload([address('sa_001', 'v1_001')],
    { customer_id: '002' }), '0012345678901234567890').code, 'customer_mismatch')

  assert.equal(normalizeShippingAddresses(listPayload({}), '0012345678901234567890').code, 'invalid_addresses')
  assert.equal(normalizeShippingAddresses(listPayload([
    address('sa_001', 'v1_001'), address('sa_001', 'v1_002'),
  ]), '0012345678901234567890').code, 'duplicate_address_id')
  assert.equal(normalizeShippingAddresses(listPayload([
    address('sa_001', 'v1_001', { is_default: null }),
  ]), '0012345678901234567890').ok, true)
  assert.equal(normalizeShippingAddresses(listPayload([
    address('sa_001', 'v1_001', { is_default: 'true' }),
  ]), '0012345678901234567890').code, 'invalid_address')
  assert.equal(normalizeShippingAddresses(listPayload([
    address('sa_001', 'v1_001', { address_id: 12 }),
  ]), '0012345678901234567890').code, 'invalid_address')
  assert.equal(normalizeShippingAddresses(listPayload([
    address('sa_001', 'v1_001', { address_version: 2 }),
  ]), '0012345678901234567890').code, 'invalid_address')
  assert.equal(normalizeShippingAddresses(listPayload([
    address('sa_001', 'v1_001', { mobile: 13800000000 }),
  ]), '0012345678901234567890').code, 'invalid_address')
  const missing = { ...address('sa_001', 'v1_001') }
  delete missing.postal_code
  assert.equal(normalizeShippingAddresses(listPayload([missing]), '0012345678901234567890').code,
    'invalid_address')
  assert.equal(normalizeShippingAddresses(listPayload([]), '').code, 'customer_mismatch')
})

test('仅完整列表中恰有一个明确默认项时才自动预选', () => {
  const rows = [address('A', '1', { is_default: true }), address('B', '1')]
  assert.equal(defaultShippingAddressStatus(rows), 'unique')
  assert.deepEqual(defaultShippingSelection(rows), { address_id: 'A', address_version: '1' })
  assert.equal(defaultShippingAddressStatus([address('A', '1')]), 'none')
  assert.equal(defaultShippingSelection([address('A', '1'), address('B', '2')]), null)
  assert.equal(defaultShippingAddressStatus([address('A', '1', { is_default: true }),
    address('B', '1', { is_default: true })]), 'ambiguous')
  assert.equal(defaultShippingAddressStatus([address('A', '1', { is_default: true }),
    address('B', '1', { is_default: null })]), 'unknown')
  assert.equal(defaultShippingAddressStatus([address('A', '1', { is_default: null })]), 'unknown')
  assert.equal(defaultShippingSelection([address('A', '1', { is_default: null })]), null)
  assert.equal(defaultShippingSelection([address('A', '1', { is_default: true }),
    address('B', '1', { is_default: true })]), null)
  assert.equal(defaultShippingSelection([]), null)
})

test('保存的草稿选择保留原串，并区分未选与明确留空', () => {
  assert.deepEqual(savedShippingSelection({ shipping_selection: { address_id: '001', address_version: '0002' } }),
    { address_id: '001', address_version: '0002' })
  assert.deepEqual(savedShippingSelection({ shipping_address: { address_id: 'A', address_version: '7' } }),
    { address_id: 'A', address_version: '7' })
  assert.equal(savedShippingSelection({ shipping_selection: { address_id: 1, address_version: '7' } }), null)
  assert.deepEqual(savedShippingSelectionState({ shipping_selection: null }),
    { selection: null, invalid: false, explicitBlank: true })
  assert.deepEqual(savedShippingSelectionState({ shipping_selection: undefined }),
    { selection: null, invalid: false, explicitBlank: false })
  assert.deepEqual(savedShippingSelectionState({ shipping_selection: { address_id: 'A', address_version: '1' } }),
    { selection: { address_id: 'A', address_version: '1' }, invalid: false, explicitBlank: false })
  assert.deepEqual(savedShippingSelectionState({ shipping_selection: { address_id: 'A' } }),
    { selection: null, invalid: true, explicitBlank: false })
})

test('草稿恢复只认同 ID 同版本，失效保留原选择且不套用新默认', () => {
  const addresses = [address('A', '2', { is_default: true }), address('B', '1')]
  assert.deepEqual(resolveInitialShippingSelection({
    mode: 'restore', addresses, saved: { address_id: 'A', address_version: '2' },
  }).selection, { address_id: 'A', address_version: '2' })

  const stale = resolveInitialShippingSelection({
    mode: 'restore', addresses, saved: { address_id: 'A', address_version: '1' },
  })
  assert.deepEqual(stale.selection, { address_id: 'A', address_version: '1' })
  assert.match(stale.notice, /原收货地址已变更/)
  assert.match(stale.notice, /留空/)
  assert.equal(resolveInitialShippingSelection({ mode: 'restore', addresses }).selection, null)
  assert.match(resolveInitialShippingSelection({ mode: 'restore', addresses }).notice, /原单未保存收货地址编号/)
  const malformed = resolveInitialShippingSelection({ mode: 'restore', addresses, invalidSelection: true })
  assert.equal(malformed.invalid, true)
  assert.match(malformed.notice, /不完整/)
})

test('新单只在写能力可用且默认唯一时预选，复制、冲突和自提不猜', () => {
  const unique = [address('A', '1', { is_default: true }), address('B', '1')]
  assert.deepEqual(resolveInitialShippingSelection({ mode: 'new', addresses: unique }).selection,
    { address_id: 'A', address_version: '1' })
  const readOnly = resolveInitialShippingSelection({
    mode: 'new', addresses: unique, allowAutoSelect: false,
  })
  assert.equal(readOnly.selection, null)
  assert.match(readOnly.notice, /暂不能自动写入/)

  const uncertain = resolveInitialShippingSelection({
    mode: 'new',
    addresses: [address('A', '1', { is_default: true }), address('B', '1', { is_default: null })],
  })
  assert.equal(uncertain.selection, null)
  assert.match(uncertain.notice, /未提供唯一明确/)

  const conflict = resolveInitialShippingSelection({
    mode: 'conflict', addresses: unique, saved: { address_id: 'A', address_version: 'old' },
  })
  assert.deepEqual(conflict.selection, { address_id: 'A', address_version: 'old' })
  assert.match(conflict.notice, /收货地址已变化/)
  assert.match(conflict.notice, /留空/)

  const repeated = resolveInitialShippingSelection({
    mode: 'repeated', addresses: unique, saved: { address_id: 'A', address_version: '1' },
  })
  assert.equal(repeated.selection, null)
  assert.match(repeated.notice, /复制单请重新确认/)
  assert.equal(resolveInitialShippingSelection({ mode: 'new', delivery: false, addresses: unique }).selection, null)
})

test('选择状态区分加载、空列表、失败、可空、读能力限制与过期', () => {
  const addresses = [address('A', '1'), address('B', '2')]
  assert.equal(shippingSelectionState({ delivery: false, addresses }).blockReason, '')
  assert.equal(shippingSelectionState({ delivery: true, loading: true }).state, 'loading')
  assert.match(shippingSelectionState({ delivery: true, loading: true }).blockReason, /正在读取/)
  assert.equal(shippingSelectionState({ delivery: true, loading: true, explicitBlank: true }).blockReason, '')

  const failed = shippingSelectionState({
    delivery: true, error: '暂时无法读取智邦客户收货地址，可重试或留空下单；不带地址不会写入或清除智邦合同地址。',
  })
  assert.equal(failed.state, 'error')
  assert.equal(failed.blockReason, '')
  assert.match(failed.notice, /暂时无法读取智邦客户收货地址/)
  assert.match(failed.notice, /留空下单/)
  const explicitFailed = shippingSelectionState({ delivery: true, error: '读取失败', explicitBlank: true })
  assert.equal(explicitFailed.blockReason, '')

  const empty = shippingSelectionState({ delivery: true, loaded: true, addresses: [] })
  assert.equal(empty.state, 'empty')
  assert.equal(empty.blockReason, '')
  assert.match(empty.notice, /可留空下单/)
  const optional = shippingSelectionState({ delivery: true, loaded: true, addresses })
  assert.equal(optional.state, 'optional')
  assert.equal(optional.blockReason, '')
  assert.match(optional.notice, /不会写入或清除智邦合同地址/)

  const stale = shippingSelectionState({
    delivery: true, loaded: true, addresses, selection: { address_id: 'A', address_version: '9' },
  })
  assert.equal(stale.state, 'stale')
  assert.match(stale.blockReason, /重新选择或明确留空/)
  const selected = shippingSelectionState({
    delivery: true, loaded: true, addresses, selection: { address_id: 'B', address_version: '2' },
  })
  assert.equal(selected.state, 'selected')
  assert.equal(selected.row.address_id, 'B')
  assert.equal(selected.blockReason, '')

  const readOnly = shippingSelectionState({
    delivery: true, loaded: true, addresses, selection: { address_id: 'B', address_version: '2' },
    writeDisabled: true,
  })
  assert.equal(readOnly.state, 'read_only')
  assert.equal(readOnly.selected, true)
  assert.match(readOnly.blockReason, /暂不能自动写入/)
  assert.match(readOnly.notice, /留空下单/)

  const readOnlyBlank = shippingSelectionState({
    delivery: true, loaded: true, addresses, selection: null, writeDisabled: true, explicitBlank: true,
  })
  assert.equal(readOnlyBlank.blockReason, '')
  assert.match(readOnlyBlank.notice, /暂不能自动写入/)
})

test('提交体只从有效选择派生，自提和留空不回填客户档案地址', () => {
  const row = address('A', '9', {
    recipient: '张三', mobile: '13811112222', phone: '0512-1234',
    address: '苏州合成路 1 号', postal_code: '215000',
  })
  assert.deepEqual(shippingSelectionInput(true, row), {
    shipping_selection: { address_id: 'A', address_version: '9' },
    address: '苏州合成路 1 号',
    recipient: '张三',
    recipient_phone: '13811112222',
  })
  assert.equal(shippingSelectionInput(true, address('B', '1', {
    mobile: null, phone: '0512-1234',
  })).recipient_phone, '0512-1234')
  assert.deepEqual(shippingSelectionInput(true, null), {
    shipping_selection: undefined, address: '', recipient: '', recipient_phone: '',
  })
  assert.deepEqual(shippingSelectionInput(false, row), {
    shipping_selection: undefined, address: '', recipient: '', recipient_phone: '',
  })

  const stale = shippingSelectionBody(true, { address_id: 'A', address_version: '1' }, null)
  assert.deepEqual(stale.shipping_selection, { address_id: 'A', address_version: '1' })
  assert.equal(stale.address, '')
  assert.equal(stale.recipient, '')
  assert.equal(stale.recipient_phone, '')
  const pickup = shippingSelectionBody(false, { address_id: 'A', address_version: '1' }, row)
  assert.equal(pickup.shipping_selection, undefined)
  assert.equal(pickup.address, '')
  assert.deepEqual(shippingPhoneLines(row), [
    { label: '手机', value: '13811112222' },
    { label: '电话', value: '0512-1234' },
  ])
  assert.deepEqual(shippingPhoneLines({ mobile: null, phone: '0512-1234' }),
    [{ label: '电话', value: '0512-1234' }])
})

test('历史收货信息兼容结构化快照和旧自由文本，但仅作提示', () => {
  assert.deepEqual(shippingSnapshot({ shipping_address: { address_id: 'A', address: '合成地址' } }),
    { address_id: 'A', address: '合成地址' })
  assert.equal(shippingSnapshot({ address: '历史自由文本' }), null)
  assert.equal(shippingSnapshot(null), null)
  assert.deepEqual(historicalShippingAddress({
    shipping_address: { recipient: '旧收件人', mobile: null, phone: '0512-1', address: '旧地址', postal_code: null },
  }), { recipient: '旧收件人', mobile: '', phone: '0512-1', address: '旧地址', postal_code: '' })
  assert.deepEqual(historicalShippingAddress({
    address: '旧自由地址', header: { recipient: '旧人', recipient_phone: '1380' },
  }), { recipient: '旧人', mobile: '', phone: '1380', address: '旧自由地址', postal_code: '' })
  assert.equal(historicalShippingAddress({}, {}), null)
})

test('读取错误映射为脱敏中文提示，不直显上游原始错误', () => {
  const secret = new Error('UPSTREAM RAW SECRET 192.168.2.49')
  for (const status of [502, 503, 504]) {
    const mapped = shippingAddressLoadError(Object.assign(secret, { status }))
    assert.equal(mapped.kind, 'read_failed')
    assert.doesNotMatch(mapped.message, /UPSTREAM|192\.168|SECRET/)
    assert.match(mapped.message, /留空下单/)
  }
  assert.match(shippingAddressLoadError({ status: 401 }).message, /登录/)
  assert.match(shippingAddressLoadError({ status: 403 }).message, /无权/)
  assert.match(shippingAddressLoadError({ status: 404 }).message, /未找到/)
  assert.equal(shippingAddressLoadError({ name: 'AbortError' }).kind, 'aborted')
  const unavailable = shippingAddressLoadError({ status: 503, body: { code: 'shipping_address_unavailable' } })
  assert.equal(unavailable.kind, 'unavailable')
  assert.match(unavailable.message, /旧版 Bridge|功能未启用/)
  assert.equal(shippingAddressLoadError({ code: 'customer_mismatch' }).kind, 'invalid')
  assert.equal(shippingAddressLoadError({ code: 'duplicate_address_id' }).kind, 'invalid')
  assert.equal(shippingAddressLoadError({ code: 'invalid_address' }).kind, 'invalid')
  const config = shippingAddressLoadError({ status: 500, body: { code: 'config_error' } })
  assert.equal(config.kind, 'unavailable')
  assert.match(config.message, /配置异常|功能未启用/)
  assert.match(config.message, /留空下单/)
  assert.equal(shippingAddressLoadError(null).message, '')
})

test('只有明确的 409 address_changed 才触发重新确认', () => {
  assert.equal(shippingAddressChanged({ status: 409, body: { code: 'address_changed' } }), true)
  assert.equal(shippingAddressChanged({ status: 409, body: { code: 'address_changed' } }), true)
  assert.equal(shippingAddressChanged({ status: 409, body: { error: { code: 'address_changed' } } }), true)
  assert.equal(shippingAddressChanged({ status: 409, body: { code: 'state_conflict' } }), false)
  assert.equal(shippingAddressChanged({ status: 409, body: { code: 'address_conflict' } }), false)
  assert.equal(shippingAddressChanged({ status: 400, body: { code: 'address_changed' } }), false)
  assert.equal(shippingAddressChanged(new Error('conflict')), false)
})

test('核对请求严格携带整数版本，无进度旧单不初始化', () => {
  assert.deepEqual(shippingReconcileInput({ shipping_revision: 2 }), { expected_revision: 2 })
  assert.deepEqual(shippingReconcileInput({ order: { shipping_revision: 2 } }), { expected_revision: 2 })
  assert.deepEqual(shippingReconcileInput({ shipping_revision: 0 }), { expected_revision: 0 })
  assert.deepEqual(shippingReconcileInput({ order: { shipping_revision: 0 } }), { expected_revision: 0 })
  assert.equal(shippingReconcileInput({ shipping_revision: null }), null)
  assert.equal(shippingReconcileInput({ order: { shipping_revision: null } }), null)
  assert.equal(shippingReconcileInput({ shipping_revision: null, order: { shipping_revision: 3 } }), null)
  assert.equal(shippingReconcileInput({}), null)
  assert.equal(shippingReconcileInput({ shipping_revision: '2' }), null)
  assert.equal(shippingReconcileInput({ shipping_revision: 2.5 }), null)
  assert.equal(shippingReconcileInput(null), null)
})

test('核对错误提示按状态脱敏，不引导重建或重发', () => {
  const raw = { message: 'Bridge upstream 192.168.2.49 secret', code: 'upstream_duplicate' }
  const cases = [
    { status: 401 },
    { status: 403 },
    { status: 409, code: 'shipping_progress_changed' },
    { status: 409, code: 'no_shipping_progress' },
    { status: 409, code: 'no_contract' },
    { status: 502, code: 'shipping_read_failed' },
    { status: 503, code: 'shipping_read_failed' },
    raw,
  ]
  for (const error of cases) {
    const text = shippingReconcileErrorText(error)
    assert.doesNotMatch(text, /192\.168|Bridge upstream|secret|upstream_duplicate/)
    assert.doesNotMatch(text, /审批锁定|重新提交|反审/)
  }
  assert.match(shippingReconcileErrorText({ status: 409, code: 'shipping_progress_changed' }), /已刷新最新状态/)
  assert.match(shippingReconcileErrorText({ status: 409, code: 'no_shipping_progress' }), /不会自动初始化补址/)
  assert.match(shippingReconcileErrorText({ status: 409, code: 'no_contract' }), /无需重复建单/)
  assert.match(shippingReconcileErrorText({ status: 503 }), /状态已保留/)
  const config = shippingReconcileErrorText({ status: 500, body: { code: 'config_error' } })
  assert.match(config, /功能未启用或配置不可用/)
  assert.match(config, /请到智邦核对/)
  assert.match(config, /无需重复建单/)
  assert.doesNotMatch(config, /锁定|反审|重新提交/)
})

test('收货状态文案区分已建待核对、冲突和已核对，客户不暴露原因或运营提示', () => {
  const base = { order: { number: 'SO-SHIP-001' }, snapshot: { address: '合成地址' } }
  const pending = shippingStatusMeta({
    ...base, shipping_status: 'pending_verification', shipping_reason: 'content_mismatch',
    shipping_actions: ['reconcile'], shipping_revision: 3,
  }, { staff: true })
  assert.equal(pending.label, '合同已创建，收货地址待核对')
  assert.equal(pending.canReconcile, true)
  assert.equal(pending.reason, 'content_mismatch')
  assert.match(pending.detail, /不会自动覆盖/)

  const contentMatch = shippingStatusMeta({
    ...base, shipping_status: 'pending_verification', shipping_reason: 'content_match',
    shipping_actions: ['reconcile'], shipping_revision: 3,
  }, { staff: true })
  assert.match(contentMatch.detail, /缺少地址编号/)
  assert.match(contentMatch.detail, /不会自动重写/)
  assert.doesNotMatch(contentMatch.detail, /失败|重发/)

  const locked = shippingStatusMeta({
    ...base, shipping_status: 'pending_verification', shipping_reason: 'contract_locked',
    shipping_actions: ['reconcile'], shipping_revision: 2,
  }, { staff: true })
  assert.doesNotMatch(locked.detail, /锁定|受控|反审|重新提交/)
  assert.match(locked.detail, /无需重复建单/)

  const duplicate = shippingStatusMeta({
    ...base, shipping_status: 'pending_verification', shipping_reason: 'upstream_duplicate',
    shipping_actions: ['reconcile'], shipping_revision: 2,
  }, { staff: true })
  assert.doesNotMatch(duplicate.detail, /锁定|反审|重新提交/)
  assert.match(duplicate.detail, /无需重复提交或重新建单/)

  const conflict = shippingStatusMeta({
    order: { number: 'SO-SHIP-001' },
    snapshot: { address: '合成地址', header: { recipient: '合成联系人', recipient_phone: '13800000000' } },
    shipping_status: 'conflict', shipping_reason: 'content_mismatch',
    shipping_actions: ['reconcile'], shipping_revision: 4,
  }, { staff: true })
  assert.equal(conflict.label, '收货地址冲突，请人工核对')
  for (const shipping_reason of ['readback_mismatch', 'shipping_conflict', 'content_mismatch', 'write_conflict', 'write_unconfirmed']) {
    const meta = shippingStatusMeta({ order: { state: 'pending', shipping_status: 'conflict', shipping_reason } }, { staff: true })
    assert.equal(meta.label, shipping_reason === 'write_unconfirmed' ? '收货地址待核实' : '收货地址冲突，请人工核对')
  }
  assert.match(conflict.detail, /部分人工填写/)
  assert.match(conflict.detail, /不会覆盖/)
  assert.doesNotMatch(conflict.detail, /合成联系人|13800000000/)
  assert.equal(shippingStatusMeta({ ...base, shipping_status: 'verified',
    shipping_actions: ['reconcile'], shipping_revision: 5 }, { staff: true }).canReconcile, false)
  assert.equal(shippingStatusMeta({ ...base, shipping_status: 'conflict',
    shipping_actions: ['reconcile'], shipping_revision: null }, { staff: true }).canReconcile, false)
  assert.equal(shippingStatusMeta({ ...base, shipping_status: 'conflict',
    shipping_actions: [], shipping_revision: 4 }, { staff: true }).canReconcile, false)

  const customerPending = shippingStatusMeta({
    ...base, shipping_status: 'pending_verification', shipping_reason: 'content_mismatch',
    shipping_actions: ['reconcile'], shipping_revision: 3,
  }, { staff: false })
  assert.equal(customerPending.label, '合同已创建，收货地址待核对')
  assert.equal(customerPending.reason, null)
  assert.equal(customerPending.canReconcile, false)
  assert.doesNotMatch(customerPending.detail, /智邦|覆盖|content_mismatch/)
  const customerConflict = shippingStatusMeta({
    ...base, shipping_status: 'conflict', shipping_reason: 'content_mismatch',
    shipping_actions: ['reconcile'], shipping_revision: 3,
  }, { staff: false })
  assert.equal(customerConflict.reason, null)
  assert.equal(customerConflict.canReconcile, false)
  assert.doesNotMatch(customerConflict.detail, /智邦|人工填写|覆盖/)
  const historical = shippingStatusMeta({ ...base, shipping_status: 'not_selected' }, { staff: false })
  assert.equal(historical.reason, null)
  assert.doesNotMatch(historical.detail, /智邦|档案/)

  const nested = shippingStatusMeta({
    ...base,
    order: {
      number: 'SO-SHIP-001',
      shipping_status: 'pending_verification', shipping_reason: 'upstream_duplicate',
      shipping_actions: ['reconcile'], shipping_revision: 5,
    },
  }, { staff: true })
  assert.equal(nested.label, '合同已创建，收货地址待核对')
  assert.equal(nested.reason, 'upstream_duplicate')
  assert.equal(nested.canReconcile, true)
  assert.match(nested.detail, /无需重复提交或重新建单/)
  assert.doesNotMatch(nested.detail, /锁定|反审|重新提交/)

  const customerNested = shippingStatusMeta({
    ...base,
    shipping_reason: null, shipping_actions: [], shipping_revision: null,
    order: {
      shipping_status: 'conflict', shipping_reason: 'content_mismatch',
      shipping_actions: ['reconcile'], shipping_revision: 5,
    },
  }, { staff: false })
  assert.equal(customerNested.status, 'conflict')
  assert.equal(customerNested.reason, null)
  assert.equal(customerNested.canReconcile, false)
  assert.doesNotMatch(customerNested.detail, /智邦|content_mismatch/)
})

test('未选、自提、待建合同、已核对以及未知状态都有稳定文案', () => {
  assert.equal(shippingStatusMeta({ shipping_status: 'not_required' }, { staff: true }).label, '自提（无需收货地址）')
  assert.equal(shippingStatusMeta({ shipping_status: 'pending_contract' }, { staff: true }).label, '待创建智邦合同')
  assert.equal(shippingStatusMeta({ shipping_status: 'verified', shipping_reason: 'verified' }, { staff: true }).label,
    '收货地址已核对')
  assert.equal(shippingStatusMeta({ shipping_status: 'verified' }, { staff: false }).reason, null)
  const unrecognized = shippingStatusMeta({}, { staff: true })
  assert.equal(unrecognized.recognized, false)
  assert.equal(unrecognized.canReconcile, false)
  const unknown = shippingStatusMeta({ shipping_status: 'future_state' }, { staff: true })
  assert.equal(unknown.recognized, true)
  assert.equal(unknown.canReconcile, false)
  assert.match(unknown.detail, /请勿重复建单/)
  assert.equal(shippingReconcileResultText({ shipping_status: 'verified' }), '收货地址已核对。')
  assert.match(shippingReconcileResultText({ shipping_status: 'conflict' }), /只读核对完成/)
  assert.match(shippingReconcileResultText({ shipping_status: 'pending_verification' }), /待核对/)
})

test('能力不可用与 409 state_conflict 分开识别，不误报审批锁定', () => {
  assert.equal(shippingWriteUnavailable({ body: { code: 'shipping_write_unavailable' } }), true)
  assert.equal(shippingWriteUnavailable({ body: { code: 'shipping_address_write_disabled' } }), true)
  assert.equal(shippingWriteUnavailable({ body: { code: 'shipping_address_unavailable' } }), false)
  assert.equal(shippingWriteUnavailable({ body: { message: '收货地址写入配置未启用' } }), true)
  assert.equal(shippingWriteUnavailable({ status: 409, body: { code: 'state_conflict' } }), false)
  assert.equal(shippingWriteUnavailable({ body: { code: 'config_error' } }), false)
  assert.equal(shippingWriteUnavailable(null), false)
  assert.equal(shippingAddressServiceUnavailable({ body: { code: 'shipping_address_unavailable' } }), true)
  assert.equal(shippingAddressServiceUnavailable({ body: { code: 'config_error' } }), true)
  assert.equal(shippingAddressServiceUnavailable({ body: { code: 'shipping_write_unavailable' } }), false)
  assert.equal(shippingAddressServiceUnavailable({ status: 409, body: { code: 'state_conflict' } }), false)
  const text = shippingWriteUnavailableText()
  assert.match(text, /暂不能自动写入/)
  assert.match(text, /留空/)
  assert.match(text, /请经办人在智邦手工核对和设置/)
  assert.doesNotMatch(text, /锁定|反审|重新提交/)
  const serviceText = shippingAddressServiceUnavailableText()
  assert.match(serviceText, /留空|保留原单/)
  assert.doesNotMatch(serviceText, /锁定|反审|重新提交/)
})

test('提交前状态冲突、地址人工冲突与待核对 409 给出不同提示', () => {
  const state = shippingSubmissionErrorText({ status: 409, body: { code: 'state_conflict' } })
  const address = shippingSubmissionErrorText({ status: 409, body: { code: 'address_conflict' } })
  const duplicate = shippingSubmissionErrorText({ status: 409, body: { code: 'upstream_duplicate' } })
  const changed = shippingSubmissionErrorText({ status: 409, body: { code: 'address_changed' } })
  assert.match(state, /当前单据状态已变化/)
  assert.doesNotMatch(state, /锁定|收货信息|重建/)
  assert.match(address, /部分人工填写/)
  assert.match(address, /不会覆盖/)
  assert.doesNotMatch(address, /锁定|反审|重新提交/)
  assert.match(duplicate, /待核对/)
  assert.match(duplicate, /不要重复提交或重新建单/)
  assert.doesNotMatch(duplicate, /锁定|反审/)
  assert.match(changed, /已变化/)
  assert.match(changed, /不要重复建单/)
  assert.doesNotMatch(changed, /锁定|反审|自动重试/)
  const writeDisabled = shippingSubmissionErrorText({ status: 503, body: { code: 'shipping_write_unavailable' } })
  assert.match(writeDisabled, /未启用收货地址自动设址/)
  assert.match(writeDisabled, /留空/)
  assert.doesNotMatch(writeDisabled, /锁定|反审|重新提交/)
  const readUnavailable = shippingSubmissionErrorText({ status: 503, body: { code: 'shipping_address_unavailable' } })
  assert.match(readUnavailable, /功能未启用或配置不可用/)
  assert.doesNotMatch(readUnavailable, /锁定|反审|重新提交/)
  assert.equal(shippingSubmissionErrorText({ body: { code: 'other' } }), '')
  assert.equal(shippingSubmissionErrorText(null), '')
})

test('地址行匹配严格按 address_id 与 address_version 原串，不猜大小写或空格', () => {
  const rows = [address('Abc ', 'v 1')]
  const selection = normalizeShippingSelection({ address_id: 'Abc ', address_version: 'v 1' })
  assert.deepEqual(shippingSelectionForRow(rows[0]), { address_id: 'Abc ', address_version: 'v 1' })
  assert.equal(matchShippingSelection(rows, selection), rows[0])
  assert.equal(matchShippingSelection(rows, { address_id: 'abc', address_version: 'v 1' }), null)
  assert.equal(matchShippingSelection(rows, { address_id: 'Abc ', address_version: 'v1' }), null)
  assert.equal(normalizeShippingSelection({ address_id: 'A', address_version: '1', extra: true }).address_id, 'A')
})
test('合同补录和换址按最近核对结果显示，不开放旧核对操作', () => {
  for (const [shipping_status, label] of Object.entries({
    verified: '收货地址已核对', pending_verification: '合同已创建，收货地址待核对',
    conflict: '收货地址冲突，请人工核对', not_selected: '未选择收货地址', not_required: '自提（无需收货地址）',
  })) {
    const view = { order: { state: 'approved', shipping_status, shipping_reason: 'manual_address' } }
    const meta = shippingStatusMeta(view, { staff: true })
    assert.equal(meta.label, label)
    assert.equal(meta.canReconcile, false)
    if (['conflict', 'pending_verification'].includes(shipping_status)) {
      assert.match(meta.detail, /联系有权限/)
      Object.assign(view.order, { zhibang_id: '7', zhibang_number: 'Z' })
      Object.assign(view, { can_manage_contract: true, snapshot: { delivery_method: 'delivery' } })
      for (const can_submit_contract of [true, false]) {
        const identity = { staff: true, can_submit_contract }
        const result = shippingStatusMeta(view, { staff: true, identity })
        assert.match(result.detail, can_submit_contract ? /读取合同收货地址/ : /联系有权限/)
        assert.doesNotMatch(result.detail, /重新选择/)
      }
    }
    assert.equal(shippingStatusMeta(view).reason, null)
  }
})

test('冲突回读仅可写且有候选时提示重新选址', () => {
  for (const result of [{ pending: true }, { verified: true }, { writable: false }, { writable: true, addresses: [] }]) {
    assert.doesNotMatch(manualConflictMessage(result), /重新选择/)
  }
  assert.match(manualConflictMessage({ writable: true, addresses: [{}] }), /重新选择/)
})
