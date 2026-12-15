import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { DatabaseSync } from 'node:sqlite'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

export const digest = data => createHash('sha256').update(data).digest('hex')
export const businessDay = instant => new Date(instant + 28800000).toISOString().slice(0, 10)
export function workbook(bytes, values) {
  const args = ['-I', fileURLToPath(new URL('workbook.py', import.meta.url))]
  if (values) args.push(JSON.stringify(values))
  const result = execFileSync('python3', args, { input: bytes, timeout: 10000, maxBuffer: 33554432 })
  return values ? result : JSON.parse(result)
}

export function* differences(left, right, path = '') {
  if (Object.is(left, right)) return
  if (left && right && typeof left === 'object' && typeof right === 'object' && Array.isArray(left) === Array.isArray(right)) {
    for (const key of new Set([...Object.keys(left), ...Object.keys(right)])) {
      const child = path ? path + '.' + key : key
      if (!Object.hasOwn(left, key) || !Object.hasOwn(right, key)) yield { path: child, missing: Object.hasOwn(left, key) ? 'B' : 'A' }
      else yield* differences(left[key], right[key], child)
    }
    return
  }
  yield { path, left, right }
}

export const difference = (left, right) => differences(left, right).next().value ?? null

const jsonColumns = new Set(['orders.snapshot', 'orders.request_body', 'order_resubmissions.previous_snapshot',
  'order_resubmissions.request_body', 'order_drafts.body', 'contract_exports.submitted_payload', 'fulfillment_snapshots.entries',
  'product_gift_defaults.tiers_json', 'gift_rules_v2.tiers_json', 'legacy_rule_records.payload', 'rule_audit.payload', 'policy_import_batches.receipt'])

export function dumpDb(file) {
  const db = new DatabaseSync(file, { readOnly: true })
  try {
    db.exec('BEGIN')
    assert.equal(db.prepare('PRAGMA integrity_check').get().integrity_check, 'ok')
    assert.deepEqual(db.prepare('PRAGMA foreign_key_check').all(), [])
    const schema = db.prepare(`SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%' ORDER BY type,name`).all()
    const tables = {}
    for (const { type, name } of schema) {
      if (type !== 'table') continue
      assert.match(name, /^\w+$/)
      const columns = db.prepare(`PRAGMA table_xinfo("${name}")`).all()
      const primary = columns.filter(column => column.pk).sort((left, right) => left.pk - right.pk)
      const keys = (primary.length ? primary : columns).map(column => `"${column.name.replaceAll('"', '""')}"`)
      const query = db.prepare(`SELECT * FROM "${name}" ORDER BY ${keys.join(',')}`)
      query.setReadBigInts(true)
      tables[name] = query.all().map(row => Object.fromEntries(Object.entries(row).map(([key, value]) => {
        if (value instanceof Uint8Array) value = { blob: digest(value) }
        if (typeof value === 'bigint') value = Number.isSafeInteger(Number(value)) ? Number(value) : { integer: String(value) }
        if (value !== null && (jsonColumns.has(`${name}.${key}`) || (name === 'system_settings' && key === 'value' && value.startsWith('{')))) value = JSON.parse(value)
        return [key, value]
      })))
    }
    return { schema, ...tables }
  } finally { db.close() }
}

export class Bindings {
  values = new Map()
  labels = new Set()
  create(type, key, value) {
    const label = `<${type}:${key}>`
    assert.ok(value && !this.labels.has(label) && !this.values.has(`${type}:${value}`), `重复 ${label}`)
    this.labels.add(label)
    this.values.set(`${type}:${value}`, label)
  }
  lookup(type, value) {
    const label = this.values.get(`${type}:${value}`)
    assert.ok(label, `未知引用 ${type} ${value}`)
    return label
  }
}

function checkedBatch(row, context, path) {
  const kind = 'customer-policies'
  const base = `/api/admin/policy-import/${kind}`
  const { confirm, tamper, close } = context.requests
  const request = [confirm, tamper].find(item => item.body.batch_id === row.batch_id) ?? close
  assert.equal(row.actor, context.evidence[request.actor].username, `${path}.actor`)
  assert.equal(row.receipt.kind, kind, `${path}.receipt.kind`)
  assert.equal(row.receipt.batch_id, row.batch_id, `${path}.receipt.batch_id`)
  let expected = ''
  if (request === close) {
    assert.equal(request.path, `${base}/batches/${row.batch_id}/close`, `${path}.batch_id`)
    assert.equal(row.receipt.code, 'batch_closed', `${path}.receipt.code`)
  } else {
    assert.equal(request.path, `${base}/confirm`, `${path}.batch_id`)
    const { csv, preview_token, overwrite = false } = request.body
    expected = digest(JSON.stringify([[kind, digest(csv), preview_token], overwrite]))
  }
  assert.equal(row.request_digest, expected, `${path}.request_digest`)
  return { ...row, request_digest: expected ? `<verified:${row.batch_id}>` : '' }
}

export function normalize(value, context, path = '') {
  if (value === null) return value
  if (Array.isArray(value)) return value.map((item, index) => normalize(item, context, `${path}.${index}`))
  if (typeof value === 'object') {
    if (/^\.db\.[^.]+\.policy_import_batches\.\d+$/.test(path)) value = checkedBatch(value, context, path)
    if (/^\.db\.[^.]+\.system_settings\.\d+$/.test(path) && value.key === 'zhibang_logistics_companies') {
      assert.equal(value.value?.bridge_url, context.stack.gateway, `${path}.value.bridge_url`)
      value = { ...value, value: { ...value.value, bridge_url: '<gateway>' } }
    }
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, normalize(item, context, `${path}.${key}`)]))
  }
  if (/\._sqlx_migrations\.\d+\.execution_time$/.test(path)) {
    assert.ok(Number.isSafeInteger(value) && value >= 0)
    return '<duration>'
  }
  const ref = (type, id) => `${typeof id}:${context.keys.lookup(type, id)}`
  if (/^\.wire\.\d+\./.test(path)) {
    if (/\.(ord|Ord)$|\.source\.table\.rows\.\d+\.0$|\.contractlist\.rows\.\d+\.1$/.test(path)) return ref('ord', value)
    if (/\.(row_id|Id)$|\.b_f_sv_contractlist\.\d+\.id$|\.contractlist\.rows\.\d+\.0$/.test(path)) return ref('detail', value)
    if (path.endsWith('.path')) return value.replace(/(\/v1\/contracts\/|[?&]ord=)(\d+)/g, (_, prefix, id) => prefix + ref('ord', id))
    if (path.endsWith('.response') && typeof value === 'string' && value.includes('"uistate":"modify"')) {
      const [, prefix, page, suffix] = value.match(/^([\s\S]*?PageInitParams\[0\]=)(\{.*\})(;[\s\S]*)$/)
      const parsed = JSON.parse(page)
      assert.deepEqual(parsed.contractlist.headers.slice(0, 2).map(item => item.dbname), ['id', 'ord'])
      return { prefix, page: normalize(parsed, context, path + '.page'), suffix }
    }
  }
  if (/\.(zhibang_id|contract_id)$|\.contract_ids\.\d+$|^\.http\.lookup\.body\.id$/.test(path)) {
    if ((context.stack.legacy && value === '198') || value === '9002') return value
    return ref('ord', value)
  }
  if (typeof value !== 'string') return value
  if (/^\.requests\..+\.path$/.test(path) && /^\/api\/order-drafts\/[^/]+\/[0-9a-f-]{36}$/.test(value)) {
    return value.slice(0, value.lastIndexOf('/') + 1) + context.keys.lookup('draft', value.split('/').at(-1))
  }
  if (/\.(events\.\d+\.time|created_at|approved_at|updated_at|installed_on|submitted_at|linked_at|archived_at|deleted_at|fetched_at)$/.test(path)) {
    const date = value.includes(' ') ? value.replace(' ', 'T') + 'Z' : value
    assert.match(date, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|\+08:00)$/)
    const instant = Date.parse(date)
    assert.ok(Number.isFinite(instant), path)
    if (instant < context.start - 1500) return value
    assert.ok(instant <= Date.now() + 1000 && businessDay(instant) === businessDay(context.start), path)
    return `<${businessDay(instant)}>`
  }
  if (/\.accounts\.\d+\.password_hash$/.test(path)) {
    assert.match(value, /^\$argon2id\$/)
    return value === context.stack.hash.customer ? '<seed>' : '<changed>'
  }
  if (path.endsWith('.preview_token')) return context.keys.lookup('preview', value)
  if (path.endsWith('.revision')) return context.keys.lookup('draft', value)
  if (path.endsWith('.session') && path.startsWith('.wire.') && value) return '<mock-session>'
  if (path.endsWith('.url') && value === context.stack.gateway) return '<gateway>'
  if (/^\.wire\.\d+\.response\.error\.message$/.test(path)) return value.replaceAll(context.stack.upstream, '<upstream>')
  if (path.endsWith('.contractList')) return { jsonText: JSON.parse(value) }
  if (/(\.(number|order_number|external_number|zhibang_number|HTId|Htid|Title|b_f_sv_htid|b_f_sv_title|contract_number)$)|^\.wire\.\d+\..*(\.datas\.\d+\.val|\.source\.table\.rows\.\d+\.[13]|\.groups\.0\.fields\.[01]\.value)$|\.cells\.[A-Z]+\d+\.1$/.test(path)) {
    return value.replace(/SO-\d{8}-\d{4,}/g, number => context.keys.lookup('number', number))
  }
  return value
}
