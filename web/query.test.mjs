import { test } from 'node:test'
import assert from 'node:assert/strict'
import { buildPages, stop } from './pages-smoke.helper.mjs'

// JSX 源码需先经 esbuild 打包才能被 node 导入；先构建再动态导入。
const [priceSchemesModule] = await buildPages(['src/price-schemes.jsx'])
const { buildSchemeQuery } = await import(priceSchemesModule)

test('buildSchemeQuery 丢弃未填写的筛选，不发送 undefined', () => {
  const query = buildSchemeQuery({ query: undefined, only_active: undefined }, 1)
  assert.equal(query, 'page=1&page_size=50')
})

test('buildSchemeQuery 保留有效筛选并正确编码中文', () => {
  const query = buildSchemeQuery({ query: '禾川', only_active: 'true' }, 3)
  assert.equal(query, 'query=' + encodeURIComponent('禾川') + '&only_active=true&page=3&page_size=50')
})

test('buildSchemeQuery 忽略 null 与空字符串筛选项', () => {
  const query = buildSchemeQuery({ query: null, only_active: '' }, 2)
  assert.equal(query, 'page=2&page_size=50')
})

process.on('exit', () => { try { stop() } catch {} })
