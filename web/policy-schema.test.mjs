import { after, before, test } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import { mkdirSync, rmSync } from 'node:fs'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { build } from 'esbuild'
import {
  POLICY_SCHEMA_HEADER, POLICY_SCHEMA_VERSION, isPolicySchemaConflict,
  isPolicyWriteRequest, policySchemaConflictMessage, readPolicyDeleteError, withPolicySchemaHeader,
} from './src/policy-schema.js'
import { createPolicyEditor, policySnapshot } from './src/policy-editor-state.js'
import { createSessionController, createSessionFetch, POLICY_ACCESS, protectPolicyRequests } from './src/session-refresh.js'
import { confirmPolicyImport, createPolicyImportApi, previewPolicyImport, queryPolicyBatch, closePolicyBatch } from './src/policy-import-batch.js'
import { loadManualTopics } from './manual-topics.mjs'
import { manualTopicsFor } from './src/manual/index.js'

const root = path.dirname(fileURLToPath(import.meta.url))
const outdir = path.join(root, '.smoke', `policy-schema-${process.pid}`)
let mainModule = null
let importModule = null

const POLICY_WRITE_CASES = [
  ['POST', '/admin/rebate-rules'],
  ['POST', '/admin/rules/bulk'],
  ['DELETE', '/admin/rebate-rules/12'],
  ['POST', '/admin/gift-rules'],
  ['DELETE', '/admin/gift-rules/34'],
  ['PUT', '/admin/customer-policies/100'],
  ['PUT', '/admin/freight/100/10'],
  ['DELETE', '/admin/freight/100/10?expected_revision=3'],
  ['POST', '/admin/freight/manual/7/adopt'],
  ['POST', '/admin/rules/100/10'],
  ['DELETE', '/admin/rules/100/10'],
  ['POST', '/admin/default-rules/category'],
  ['POST', '/admin/default-rules/product/10'],
  ['DELETE', '/admin/default-rules/product/10'],
  ['POST', '/admin/rebate-policies/100/10/1'],
  ['DELETE', '/admin/rebate-policies/100/10/1'],
  ['POST', '/admin/policy-import/category'],
  ['POST', '/admin/policy-import/product'],
  ['POST', '/admin/policy-import/rebate'],
  ['POST', '/admin/policy-import/customer-policies/confirm'],
  ['POST', '/admin/policy-import/rebate-rules/confirm'],
  ['POST', '/admin/policy-import/gift-rules/confirm'],
  ['POST', '/admin/freight/import/confirm'],
]

const NON_POLICY_CASES = [
  ['GET', '/admin/rebate-rules'],
  ['GET', '/admin/rebate-rules?scope=category'],
  ['GET', '/admin/gift-rules?scope=all'],
  ['GET', '/admin/customer-policy-overview'],
  ['GET', '/admin/customer-policies/100'],
  ['GET', '/admin/freight?offset=0'],
  ['GET', '/admin/freight/manual'],
  ['GET', '/admin/rules'],
  ['GET', '/admin/default-rules'],
  ['GET', '/admin/rebate-policies'],
  ['GET', '/admin/rebate-types'],
  ['POST', '/admin/rebate-types'],
  ['GET', '/admin/policy-import/customer-policies/template'],
  ['GET', '/admin/policy-import/customer-policies/template.xlsx'],
  ['POST', '/admin/policy-import/customer-policies/parse-xlsx'],
  ['POST', '/admin/policy-import/customer-policies/preview'],
  ['POST', '/admin/policy-import/rebate-rules/preview'],
  ['POST', '/admin/policy-import/gift-rules/preview'],
  ['GET', '/admin/policy-import/customer-policies/batches/11111111-1111-4111-8111-111111111111'],
  ['POST', '/admin/policy-import/customer-policies/batches/11111111-1111-4111-8111-111111111111/close'],
  ['GET', '/admin/freight/import/template'],
  ['POST', '/admin/freight/import/preview'],
  ['PUT', '/admin/freight/import/confirm'],
  ['PUT', '/admin/freight/manual/1'],
  ['POST', '/quote'],
  ['POST', '/orders'],
  ['DELETE', '/orders/42'],
  ['POST', '/orders/42/actions'],
  ['POST', '/orders/42/resubmit'],
  ['POST', '/sales-contracts'],
  ['POST', '/drafts'],
  ['PUT', '/drafts/9'],
  ['DELETE', '/drafts/9'],
  ['PUT', '/admin/zhibang-settings'],
  ['POST', '/admin/zhibang-settings/test'],
  ['POST', '/admin/users'],
  ['POST', '/auth/login'],
  ['POST', '/auth/logout'],
  ['POST', '/price-schemes/refresh'],
]

before(async () => {
  rmSync(outdir, { recursive: true, force: true })
  mkdirSync(outdir, { recursive: true })
  await build({
    entryPoints: [path.join(root, 'src/main.jsx'), path.join(root, 'src/policy-import.jsx')],
    outdir,
    outExtension: { '.js': '.mjs' },
    bundle: true,
    format: 'esm',
    jsx: 'automatic',
    loader: { '.css': 'empty' },
    define: { __APP_VERSION__: '"1.0.24"' },
    logLevel: 'silent',
  })
  mainModule = await import(pathToFileURL(path.join(outdir, 'main.mjs')).href)
  importModule = await import(pathToFileURL(path.join(outdir, 'policy-import.mjs')).href)
})

after(() => {
  rmSync(outdir, { recursive: true, force: true })
})

test('政策写路径判定精确覆盖全部写入口，绝不命中读接口、预览、关闭、返利种类及订单草稿', () => {
  for (const [method, target] of POLICY_WRITE_CASES) {
    assert.equal(isPolicyWriteRequest(target, method), true, `${method} ${target} 应附带协议头`)
    assert.equal(isPolicyWriteRequest(target, method.toLowerCase()), true, `小写 ${method} ${target} 应附带协议头`)
  }
  for (const [method, target] of NON_POLICY_CASES) {
    assert.equal(isPolicyWriteRequest(target, method), false, `${method} ${target} 不得附带协议头`)
  }
})

test('withPolicySchemaHeader 合并并去重协议头，保留 Content-Type 与 X-Policy-Expected-Account', () => {
  const plain = {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      'X-Policy-Expected-Account': 'YWRtaW4',
      'x-policy-schema': '999',
    },
  }
  const mergedPlain = withPolicySchemaHeader('/admin/policy-import/customer-policies/confirm', plain)
  assert.deepEqual(mergedPlain.headers, {
    'Content-Type': 'application/json',
    'X-Policy-Expected-Account': 'YWRtaW4',
    [POLICY_SCHEMA_HEADER]: POLICY_SCHEMA_VERSION,
  })
  assert.equal(plain.headers['x-policy-schema'], '999')

  const headerObj = new Headers({ 'Content-Type': 'application/json', 'x-policy-schema': '1' })
  const mergedHeaders = withPolicySchemaHeader('/admin/rebate-rules/5', { method: 'DELETE', headers: headerObj })
  assert.ok(mergedHeaders.headers instanceof Headers)
  assert.equal(mergedHeaders.headers.get(POLICY_SCHEMA_HEADER), POLICY_SCHEMA_VERSION)
  assert.equal(mergedHeaders.headers.get('Content-Type'), 'application/json')
  assert.equal(headerObj.get('x-policy-schema'), '1')

  const pairMerged = withPolicySchemaHeader('/admin/rules/100/10', {
    method: 'DELETE',
    headers: [['X-Custom', '1'], ['x-policy-schema', 'old']],
  })
  assert.deepEqual(pairMerged.headers, [['X-Custom', '1'], [POLICY_SCHEMA_HEADER, POLICY_SCHEMA_VERSION]])

  const untouched = { method: 'POST', headers: { 'Content-Type': 'application/json' } }
  assert.equal(withPolicySchemaHeader('/admin/rebate-types', untouched), untouched)
})

test('真实 main.jsx sessionFetch/api 与回环围栏联测：新包全写路由附单一头 28、无关请求零附头、旧包全拒 409', async () => {
  const seen = []
  let writes = 0
  const server = http.createServer((req, res) => {
    const relativePath = req.url.startsWith('/api') ? req.url.slice('/api'.length) : req.url
    const rawSchemaValues = []
    for (let index = 0; index < req.rawHeaders.length; index += 2) {
      if (req.rawHeaders[index].toLowerCase() === 'x-policy-schema') rawSchemaValues.push(req.rawHeaders[index + 1])
    }
    seen.push({
      method: req.method,
      path: relativePath,
      schemaValues: rawSchemaValues,
      contentType: req.headers['content-type'] ?? null,
      expectedAccount: req.headers['x-policy-expected-account'] ?? null,
    })
    if (isPolicyWriteRequest(relativePath, req.method)) {
      if (rawSchemaValues.length !== 1 || rawSchemaValues[0] !== POLICY_SCHEMA_VERSION) {
        res.writeHead(409, { 'Content-Type': 'application/json; charset=utf-8' })
        res.end(JSON.stringify({ code: 'policy_schema_mismatch', error: '规则页面版本已过旧，请刷新页面后再试。' }))
        return
      }
      writes += 1
      if (req.method === 'DELETE') {
        res.writeHead(204)
        res.end()
        return
      }
      if (relativePath.endsWith('/confirm') && relativePath.startsWith('/admin/policy-import/')) {
        res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
        res.end(JSON.stringify({
          actor: 'admin', kind: 'customer-policies', batch_id: '11111111-1111-4111-8111-111111111111',
          status: 'succeeded', code: 'committed', count: 1, created: 1, overwritten: 0, unchanged: 0, issues: [],
        }))
        return
      }
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ ok: true }))
      return
    }
    if (relativePath === '/auth/session') {
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ username: 'admin', role: 'admin', staff: true, can_manage_rules: true }))
      return
    }
    if (relativePath.endsWith('/preview')) {
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({
        actor: 'admin', kind: 'customer-policies', row_count: 0, count: 0, created: 0, overwritten: 0, unchanged: 0,
        preview_token: 'a'.repeat(64), issues: [], rows: [], impacts: [],
      }))
      return
    }
    if (relativePath.includes('/batches/')) {
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({
        actor: 'admin', kind: 'customer-policies', batch_id: '11111111-1111-4111-8111-111111111111',
        status: 'rejected', code: 'batch_closed', count: 0, created: 0, overwritten: 0, unchanged: 0, issues: [],
      }))
      return
    }
    res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
    res.end(JSON.stringify({ ok: true }))
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const { port } = server.address()
  const baseUrl = `http://127.0.0.1:${port}`
  const nativeFetch = globalThis.fetch
  globalThis.fetch = (url, init) => nativeFetch(typeof url === 'string' && url.startsWith('/') ? baseUrl + url : url, init)
  try {
    const protectedClients = protectPolicyRequests({ api: mainModule.api, sessionFetch: mainModule.sessionFetch })
    // 1. 直接删除（裸 sessionFetch DELETE）、直接 POST、组合 PUT、兼容 POST/DELETE、独立运费、直导、运费确认
    for (const [method, target] of POLICY_WRITE_CASES) {
      if (target.endsWith('/confirm') && target.startsWith('/admin/policy-import/')) continue
      if (method === 'DELETE' && !target.startsWith('/admin/freight/') && !target.startsWith('/admin/default-rules/')) {
        const response = await protectedClients.sessionFetch(target, { method: 'DELETE' })
        assert.equal(response.status, 204, `裸 DELETE ${target} 应携带协议头并成功`)
      } else {
        await protectedClients.api(target, method === 'DELETE' ? undefined : { sample: true }, method)
      }
    }

    // 2. 经 createPolicyImportApi 透传 preview / confirm / batch query / batch close
    const controller = createSessionController({
      readSession: async () => ({ username: 'admin', role: 'admin', staff: true, can_manage_rules: true }),
    })
    await controller.bootstrap()
    const epoch = controller.getSnapshot().epoch
    const importApi = createPolicyImportApi({
      api: mainModule.api,
      sessionFetch: mainModule.sessionFetch,
      controller,
      epoch,
      account: 'admin',
    })
    await previewPolicyImport(importApi, 'admin', 'customer-policies', 'csv', false)
    await confirmPolicyImport(importApi, 'admin', 'customer-policies', {
      csv: 'csv', preview_token: 'a'.repeat(64), batch_id: '11111111-1111-4111-8111-111111111111', overwrite: false,
    })
    await queryPolicyBatch(importApi, 'admin', 'customer-policies', '11111111-1111-4111-8111-111111111111')
    await closePolicyBatch(importApi, 'admin', 'customer-policies', '11111111-1111-4111-8111-111111111111')

    // 3. 无关请求（含返利种类字典、运费预览、开单、草稿、设置）绝不附带协议头
    for (const [method, target] of [
      ['POST', '/admin/rebate-types'],
      ['POST', '/admin/freight/import/preview'],
      ['POST', '/quote'],
      ['POST', '/orders'],
      ['PUT', '/drafts/9'],
      ['DELETE', '/drafts/9'],
      ['PUT', '/admin/zhibang-settings'],
    ]) {
      await mainModule.api(target, method === 'DELETE' ? undefined : { ok: true }, method)
    }

    // 验证全部记录：政策写请求均为唯一精确 28，其余请求均无 X-Policy-Schema
    const confirmEntry = seen.find(entry => entry.path === '/admin/policy-import/customer-policies/confirm')
    assert.ok(confirmEntry, '应发出统一导入确认请求')
    assert.deepEqual(confirmEntry.schemaValues, [POLICY_SCHEMA_VERSION])
    assert.equal(confirmEntry.contentType, 'application/json')
    assert.equal(confirmEntry.expectedAccount, 'YWRtaW4')

    for (const entry of seen) {
      if (isPolicyWriteRequest(entry.path, entry.method)) {
        assert.deepEqual(entry.schemaValues, [POLICY_SCHEMA_VERSION], `${entry.method} ${entry.path} 须携带唯一 28`)
      } else {
        assert.deepEqual(entry.schemaValues, [], `${entry.method} ${entry.path} 不得携带 X-Policy-Schema`)
      }
    }

    // 4. 对照旧包请求（不带 X-Policy-Schema）打到同一围栏全部 409 且零写入
    const writesBeforeOld = writes
    for (const [method, target] of POLICY_WRITE_CASES) {
      const response = await nativeFetch(`${baseUrl}/api${target}`, {
        method,
        ...(method === 'DELETE' ? {} : {
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ sample: true }),
        }),
      })
      assert.equal(response.status, 409, `旧包 ${method} ${target} 应被围栏 409 拒绝`)
      const payload = await response.json()
      assert.equal(payload.code, 'policy_schema_mismatch')
      assert.match(payload.error, /刷新/)
    }
    assert.equal(writes, writesBeforeOld, '旧包 409 拒绝期间不得产生任何写入')
  } finally {
    globalThis.fetch = nativeFetch
    await new Promise(resolve => server.close(resolve))
  }
})

test('旧版本 409 冲突明确提示刷新且保留草稿、不自动重读重试，一般并发 409 保持原 B/D/S 逻辑', async () => {
  const baseline = policySnapshot({
    rebates: [{ id: 10, type_id: 1, rate_bps: 300, per_unit_cents: null, enabled: true, starts_on: null, ends_on: null, version: 1, updated_at: '2026-12-17T00:00:00Z' }],
    gift: null,
    freight: {},
    remark: null,
  })

  // A. 旧版本 409（带 code 或中文刷新文案）
  for (const staleError of [
    Object.assign(new Error('schema mismatch'), { status: 409, body: { code: 'policy_schema_mismatch', error: 'schema mismatch' } }),
    Object.assign(new Error('规则页面版本已过旧，请刷新页面后重试'), { status: 409, body: { error: '规则页面版本已过旧，请刷新页面后重试' } }),
  ]) {
    let readCount = 0
    let writeCount = 0
    const editor = createPolicyEditor({
      contextKey: '1/product/2',
      initial: baseline,
      read: async () => { readCount += 1; return baseline },
      write: async () => { writeCount += 1; throw staleError },
    })
    editor.edit(draft => ({
      ...draft,
      rebates: draft.rebates.map(row => ({ ...row, value: '4.50' })),
    }))
    const saved = await editor.save()
    assert.equal(saved, false)
    assert.equal(writeCount, 1, '旧版本冲突不得自动重试')
    assert.equal(readCount, 0, '旧版本冲突不得自动重读清空错误')
    const snapshot = editor.getSnapshot()
    assert.equal(snapshot.phase, 'ready')
    assert.equal(snapshot.latest, null)
    assert.equal(snapshot.draft.rebates[0].value, '4.50', '本地未保存草稿必须保留')
    assert.match(snapshot.errors.server, /刷新/, '必须明确提示刷新页面')
  }

  // B. 一般并发冲突 409 仍走原 B/D/S 重读流程
  let concurrentReads = 0
  const latest = policySnapshot({
    rebates: [{ id: 10, type_id: 1, rate_bps: 500, per_unit_cents: null, enabled: true, starts_on: null, ends_on: null, version: 2, updated_at: '2026-12-17T00:05:00Z' }],
    gift: null,
    freight: {},
    remark: null,
  })
  const concurrentEditor = createPolicyEditor({
    contextKey: '1/product/2',
    initial: baseline,
    read: async () => { concurrentReads += 1; return latest },
    write: async () => {
      throw Object.assign(new Error('返利规则已被其他操作修改，请重新读取后再保存'), { status: 409, path: 'rebates.0' })
    },
  })
  concurrentEditor.edit(draft => ({
    ...draft,
    rebates: draft.rebates.map(row => ({ ...row, value: '4.50' })),
  }))
  assert.equal(await concurrentEditor.save(), false)
  assert.equal(concurrentReads, 1)
  assert.equal(concurrentEditor.getSnapshot().phase, 'conflict')
  assert.equal(concurrentEditor.getSnapshot().draft.rebates[0].value, '4.50')
  assert.equal(concurrentEditor.getSnapshot().latest.rebates[0].rate_bps, 500)
})

test('旧版本 409 识别不误伤导入账号冲突、批次终态回执和删除辅助错误', async () => {
  assert.equal(isPolicySchemaConflict({ status: 409, body: { code: 'import_account_mismatch', error: '请刷新页面' } }), false)
  assert.equal(isPolicySchemaConflict({ status: 409, body: { code: 'import_account_required', error: '请刷新页面' } }), false)
  assert.equal(isPolicySchemaConflict({ status: 409, body: { code: 'preview_stale', error: '请刷新页面' } }), false)
  assert.equal(isPolicySchemaConflict({ status: 409, body: { code: 'batch_closed', error: '请刷新页面' } }), false)
  assert.equal(isPolicySchemaConflict({ status: 409, message: '版本冲突' }), false)
  assert.equal(isPolicySchemaConflict({ status: 409, path: 'remark', message: '客户商品备注已被其他操作修改，请重新读取后再保存' }), false)
  assert.equal(isPolicySchemaConflict({ status: 409, body: { code: 'policy_schema_mismatch', error: 'stale' } }), true)
  assert.match(policySchemaConflictMessage({ status: 409, body: { code: 'policy_schema_mismatch', error: 'stale' } }), /刷新/)

  const directFeedback = importModule.importRequestError(Object.assign(new Error('schema stale'), {
    status: 409,
    body: { code: 'policy_schema_mismatch', error: '页面版本已过旧，请刷新页面后重试' },
  }))
  assert.equal(directFeedback.type, 'rejected')
  assert.match(directFeedback.title + directFeedback.message + directFeedback.help, /刷新/)

  const deleteError = await readPolicyDeleteError({
    status: 409,
    json: async () => ({ code: 'policy_schema_mismatch', error: 'stale' }),
  }, '删除失败')
  assert.equal(deleteError.status, 409)
  assert.equal(deleteError.policySchemaConflict, true)
  assert.match(deleteError.message, /刷新/)

  const nonJsonDeleteError = await readPolicyDeleteError({
    status: 409,
    json: async () => { throw new Error('not json') },
  }, '删除失败')
  assert.equal(nonJsonDeleteError.status, 409)
  assert.match(nonJsonDeleteError.message, /删除失败 \(409\)/)
})

test('createSessionFetch 透传合并后的政策协议头且剥离客户端权限元数据', async () => {
  const calls = []
  const controller = createSessionController({
    readSession: async () => ({ username: 'admin', role: 'admin', staff: true, can_manage_rules: true }),
  })
  await controller.bootstrap()
  const sessionFetch = createSessionFetch(controller, async (url, init) => {
    calls.push({ url, init })
    return { status: 204, ok: true }
  })
  const options = withPolicySchemaHeader('/admin/gift-rules/9', {
    method: 'DELETE',
    ...POLICY_ACCESS,
    headers: { 'X-Policy-Expected-Account': 'YWRtaW4' },
  })
  await sessionFetch('/admin/gift-rules/9', options)
  assert.equal(calls.length, 1)
  assert.equal(calls[0].init.access, undefined)
  assert.equal(calls[0].init.resource, undefined)
  assert.equal(calls[0].init.capability, undefined)
  assert.deepEqual(calls[0].init.headers, {
    'X-Policy-Expected-Account': 'YWRtaW4',
    [POLICY_SCHEMA_HEADER]: POLICY_SCHEMA_VERSION,
  })
})

test('升级说明与手册明确重置三类规则且不承诺迁移保留，历史版本不再夹带跨版本清空承诺', async () => {
  const guide = await readFile(new URL('../docs/user-guide.md', import.meta.url), 'utf8')
  const idx0028 = guide.indexOf('## 本次主单位升级说明（迁移 0028）')
  const idx1024 = guide.indexOf('## 1.0.24 更新说明')
  const idx1023 = guide.indexOf('## 1.0.23 更新说明')
  assert.ok(idx0028 > 0 && idx0028 < idx1024 && idx1024 < idx1023, '迁移 0028 升级说明应单列在 1.0.24/1.0.23 之前')
  const section0028 = guide.slice(idx0028, idx1024)
  assert.match(section0028, /清空全部返利规则、搭赠规则及客户商品运费.*停用、过期及通用规则/)
  assert.match(section0028, /不承诺迁移保留/)
  assert.match(section0028, /返利种类、审计记录和已提交订单快照保留/)
  assert.match(section0028, /44 列政策、5 列运费模板/)
  assert.match(section0028, /刷新/)
  const section1023 = guide.slice(idx1023, guide.indexOf('## 新建销售订单'))
  assert.doesNotMatch(section1023, /自本版起/)

  const registry = await loadManualTopics({ final: true })
  const adminTopics = manualTopicsFor({
    role: 'admin', staff: true, username: 'admin', can_open_order: true,
    can_manage_rules: true, can_view_rebates: true, can_manage_personnel: true, can_manage_settings: true,
  }, registry.topics)
  for (const id of ['rebate-rules', 'gift-rules', 'freight', 'imports']) {
    const text = JSON.stringify(adminTopics.find(topic => topic.id === id))
    assert.match(text, /清空全部原有返利规则、搭赠规则与客户商品运费/, `${id} 手册应明确升级重置三类配置`)
    assert.match(text, /不承诺迁移保留/, `${id} 手册不得承诺迁移保留旧配置`)
  }
})
