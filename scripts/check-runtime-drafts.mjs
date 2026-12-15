#!/usr/bin/env node
// 校验 runtime-drafts.sh 输出的阶段正文；只接收 kind、序号与单行 base64，
// 不接触 cookie、令牌或原始响应头。失败信息不包含响应正文。
import process from 'node:process'

const phase = process.argv[2]
if (phase !== 'write' && phase !== 'read') {
  console.error('runtime-drafts-checker: 用法: check-runtime-drafts.mjs write|read')
  process.exit(2)
}

function fail(message) {
  console.error(`runtime-drafts-checker[${phase}]: ${message}`)
  process.exit(1)
}

const expectedCounts =
  phase === 'write'
    ? { login: 12, save: 12, get: 12, list: 1 }
    : { login: 1, save: 0, get: 12, list: 1 }

function draftId(index) {
  return `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`
}

function customer(index) {
  return `runtime-${index}`
}

function remark(index) {
  return `runtime-concurrency-${index}`
}

function isPlainObject(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

const expected = new Map()
function expect(kind, index) {
  expected.set(`${kind}:${index}`, { kind, index })
}

if (phase === 'write') {
  for (let index = 1; index <= 12; index += 1) {
    expect('login', index)
    expect('save', index)
    expect('get', index)
  }
  expect('list', 0)
} else {
  expect('login', 0)
  expect('list', 0)
  for (let index = 1; index <= 12; index += 1) expect('get', index)
}

const chunks = []
for await (const chunk of process.stdin) chunks.push(chunk)
const raw = Buffer.concat(chunks).toString('utf8')
if (raw === '' || !raw.endsWith('\n')) fail('output empty or truncated')
if (raw.includes('\r')) fail('unexpected carriage return')

const lines = raw.slice(0, -1).split('\n')
const seen = new Set()
const parsed = new Map()
const base64Pattern = /^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/
const linePattern = /^([a-z]+) (0|[1-9][0-9]*) ([A-Za-z0-9+/=]+)$/
const utf8 = new TextDecoder('utf-8', { fatal: true })

for (let lineNumber = 1; lineNumber <= lines.length; lineNumber += 1) {
  const line = lines[lineNumber - 1]
  if (line === '') fail(`line ${lineNumber}: blank line`)
  const matched = linePattern.exec(line)
  if (!matched) fail(`line ${lineNumber}: malformed record`)
  const [, kind, indexText, encoded] = matched
  const index = Number(indexText)
  if (!['login', 'save', 'get', 'list'].includes(kind)) {
    fail(`line ${lineNumber}: unexpected kind ${kind}`)
  }
  if (!Number.isSafeInteger(index)) fail(`line ${lineNumber}: invalid index`)
  const key = `${kind}:${index}`
  if (seen.has(key)) fail(`duplicate ${kind} ${index}`)
  if (!expected.has(key)) fail(`unexpected ${kind} ${index}`)
  seen.add(key)

  if (!base64Pattern.test(encoded)) fail(`${kind} ${index}: malformed base64`)
  let bytes
  try {
    bytes = Buffer.from(encoded, 'base64')
  } catch {
    fail(`${kind} ${index}: malformed base64`)
  }
  if (bytes.toString('base64') !== encoded) fail(`${kind} ${index}: non-canonical base64`)

  let text
  try {
    text = utf8.decode(bytes)
  } catch {
    fail(`${kind} ${index}: invalid UTF-8 JSON`)
  }
  let value
  try {
    value = JSON.parse(text)
  } catch {
    fail(`${kind} ${index}: invalid JSON`)
  }
  parsed.set(key, value)
}

for (const [key, entry] of expected) {
  if (!seen.has(key)) fail(`missing ${entry.kind} ${entry.index}`)
}

function checkLogin(value, index) {
  if (!isPlainObject(value)) fail(`login ${index}: expected object`)
  if (value.username !== 'admin') fail(`login ${index}: username mismatch`)
  if (value.role !== 'admin') fail(`login ${index}: role mismatch`)
}

function checkDetail(value, index, label) {
  if (!isPlainObject(value)) fail(`${label} ${index}: expected object`)
  if (value.id !== draftId(index)) fail(`${label} ${index}: id mismatch`)
  if (value.customer_name !== customer(index)) {
    fail(`${label} ${index}: customer_name mismatch`)
  }
  if (value.item_count !== 0) fail(`${label} ${index}: item_count mismatch`)
  if (!isPlainObject(value.draft)) fail(`${label} ${index}: draft missing`)
  if (value.draft.customer_name !== customer(index)) {
    fail(`${label} ${index}: draft.customer_name mismatch`)
  }
  if (value.draft.remark !== remark(index)) {
    fail(`${label} ${index}: draft.remark mismatch`)
  }
  if (!Array.isArray(value.draft.items)) fail(`${label} ${index}: draft.items not array`)
  if (value.draft.items.length !== 0) fail(`${label} ${index}: draft.items not empty`)
}

function checkList(value) {
  if (!Array.isArray(value)) fail('list: expected array')
  if (value.length !== 12) fail(`list: expected 12 items, got ${value.length}`)
  const remaining = new Map()
  for (let index = 1; index <= 12; index += 1) {
    remaining.set(draftId(index), index)
  }
  for (const row of value) {
    if (!isPlainObject(row)) fail('list: row not object')
    if (typeof row.id !== 'string' || !remaining.has(row.id)) {
      fail('list: unknown or duplicate id')
    }
    const index = remaining.get(row.id)
    if (row.customer_name !== customer(index)) {
      fail(`list: customer_name mismatch for ${index}`)
    }
    if (row.item_count !== 0) fail(`list: item_count mismatch for ${index}`)
    remaining.delete(row.id)
  }
  if (remaining.size !== 0) fail('list: missing ids')
}

if (phase === 'write') {
  for (let index = 1; index <= 12; index += 1) {
    checkLogin(parsed.get(`login:${index}`), index)
    checkDetail(parsed.get(`save:${index}`), index, 'save')
    checkDetail(parsed.get(`get:${index}`), index, 'get')
  }
  checkList(parsed.get('list:0'))
} else {
  checkLogin(parsed.get('login:0'), 0)
  checkList(parsed.get('list:0'))
  for (let index = 1; index <= 12; index += 1) {
    checkDetail(parsed.get(`get:${index}`), index, 'get')
  }
}

console.log(
  `RUNTIME-DRAFTS-OK phase=${phase} login=${expectedCounts.login} save=${expectedCounts.save} get=${expectedCounts.get} list=${expectedCounts.list}`,
)
