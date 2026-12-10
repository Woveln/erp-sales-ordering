// 架构门禁（定稿 §1 删除清单 / §4 唯一构造与 transport 白名单）：
// 1) 旧的行构造、逐列集合核对、宽泛删 Intro 恢复函数必须彻底消失；
// 2) HTTP 传输只允许 catalog（含 catalog/shipment.rs）直接拼智邦端点，
//    contract_plan 只能处理纯数据，contract_write 通过 catalog 访问；
// 3) contractList 序列化为字符串只允许发生在 HTTP 线边界的 write_payload。
import test from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

const root = new URL('..', import.meta.url).pathname
const sources = []
for (const name of readdirSync(join(root, 'src'), { withFileTypes: true })) {
  if (name.isFile() && name.name.endsWith('.rs')) sources.push(`src/${name.name}`)
}
for (const name of readdirSync(join(root, 'src/catalog'), { withFileTypes: true })) {
  if (name.isFile() && name.name.endsWith('.rs')) sources.push(`src/catalog/${name.name}`)
}
const text = file => readFileSync(join(root, file), 'utf8')

const removed = [
  'detail_row_matches', 'snapshot_identity_key', 'line_strict_signature',
  'detail_row_updates', 'business_type_updates', 'verify_recovery',
  'equivalent_values', 'line_signatures', 'discount_signatures',
  'plan_from_frozen_payload', 'build_contract_write_plan',
]

test('removed design paths stay deleted', () => {
  for (const file of sources) {
    const body = text(file)
    for (const symbol of removed) {
      assert.equal(body.includes(symbol), false, `${file} 仍引用旧路径 ${symbol}`)
    }
  }
})

test('transport endpoints only live in the catalog adapter', () => {
  const offenders = sources.filter(file => !file.startsWith('src/catalog') && file !== 'src/tests.rs' &&
    /\/(webapi|sysa|sysn)\//i.test(text(file)))
  assert.deepEqual(offenders, [], '传输端点只允许出现在 src/catalog*')
})

test('only the HTTP boundary serializes contractList into a string', () => {
  const serializers = sources.filter(file => text(file).includes('to_string(&payload["contractList"])'))
  assert.deepEqual(serializers, ['src/contract_write.rs'])
})
