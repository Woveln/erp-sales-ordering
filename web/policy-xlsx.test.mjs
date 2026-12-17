import test from 'node:test'
import assert from 'node:assert/strict'
import {
  createPolicyImportApi, policyFileError, policyCsvMaxBytes, policyXlsxMaxBytes, policyXlsxMime,
  readCombinedPolicyFile, readCombinedPolicyTemplate, readCombinedPolicyXlsxTemplate,
  previewPolicyImport, confirmPolicyImport, queryPolicyBatch,
} from './src/policy-import-batch.js'
import { createSessionController, createSessionFetch, POLICY_ACCESS } from './src/session-refresh.js'
import { exampleCsv, examplePreview } from './policy-import.fixture.mjs'
import { withMissingBrowserApis } from './browser-capabilities.helper.mjs'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import * as batchApi from './src/policy-import-batch.js'
import { isPolicySchemaConflict, policySchemaConflictMessage } from './src/policy-schema.js'

const actor = '模拟管理员'
const identity = { username: actor, can_manage_rules: true }
const base = '/admin/policy-import/customer-policies'
const headers = { 'X-Policy-Expected-Account': Buffer.from(actor).toString('base64url') }
const jsonResponse = body => ({ ok: true, status: 200, json: async () => body })
const deferred = () => {
  let resolve
  const promise = new Promise(yes => { resolve = yes })
  return { promise, resolve }
}
const file = (name, size = 4, read = async () => Uint8Array.of(80, 75, 3, 4).buffer) => ({ name, size, arrayBuffer: read })

async function sessionApi(transport) {
  const controller = createSessionController({ readSession: async () => identity })
  await controller.bootstrap()
  const request = createPolicyImportApi({
    controller, epoch: controller.getSnapshot().epoch, account: actor,
    api: () => assert.fail('Excel must use sessionFetch, without JSON serialization'),
    sessionFetch: createSessionFetch(controller, (path, options) => path === '/auth/session'
      ? Promise.resolve(jsonResponse(identity)) : transport(path, options)),
  })
  return { request, controller }
}

test('Excel template downloads binary with existing expected-account and protected session metadata', async () => {
  const bytes = Uint8Array.of(80, 75, 3, 4, 255, 0)
  const { request } = await sessionApi(async (path, options) => {
    assert.equal(path, base + '/template.xlsx')
    assert.equal(options.method, 'GET')
    assert.equal(options.cache, 'no-store')
    assert.deepEqual(options.headers, headers)
    assert.equal(options.access, undefined)
    assert.equal(options.body, undefined)
    return new Response(bytes, { headers: { 'Content-Type': policyXlsxMime } })
  })
  assert.deepEqual(new Uint8Array(await (await readCombinedPolicyXlsxTemplate(request, actor)).arrayBuffer()), bytes)
  await assert.rejects(readCombinedPolicyXlsxTemplate(async () => new Blob(), actor), /Excel 模板/)
  await assert.rejects(readCombinedPolicyXlsxTemplate(async () => '<html>Login</html>', actor), /Excel 模板/)
})

test('旧表单位只供核对，仍拒绝规则中的旧单位字段', async () => {
  const preview = structuredClone(examplePreview({ actor }))
  const read = () => previewPolicyImport(async () => preview, actor, 'customer-policies', exampleCsv, true)
  preview.rows[0].legacy_source = { width: 27, sale: '全部单位', gift: '' }
  assert.equal((await read()).rows[0].legacy_source.sale, '全部单位')
  preview.impacts[0].unit_id = 1
  await assert.rejects(read, /无法核对/)
  delete preview.impacts[0].unit_id
  preview.rows[0].legacy_source.width = 29
  await assert.rejects(read, /无法核对/)
})

test('Excel upload sends original bytes and passes returned CSV unchanged into preview and confirm', async () => {
  const bytes = Uint8Array.of(80, 75, 3, 4, 0, 255).buffer
  const { request } = await sessionApi(async (path, options) => {
    assert.equal(path, base + '/parse-xlsx')
    assert.equal(options.method, 'POST')
    assert.equal(options.body, bytes)
    assert.deepEqual(options.headers, { ...headers, 'Content-Type': policyXlsxMime })
    return Response.json({ csv: exampleCsv })
  })
  const csv = await readCombinedPolicyFile(request, actor, file('模拟政策.XLSX', 6, async () => bytes))
  assert.equal(csv, exampleCsv)
  const preview = await previewPolicyImport(async (path, body) => {
    assert.equal(path, base + '/preview')
    assert.deepEqual(body, { csv: exampleCsv, overwrite: true })
    return examplePreview({ actor })
  }, actor, 'customer-policies', csv, true)
  assert.deepEqual(preview.rows.map(row => row.line), [2, 3, 5])
  const batchId = '11111111-1111-4111-8111-111111111111'
  const payload = { csv, preview_token: preview.preview_token, batch_id: batchId, overwrite: true }
  const receipt = { actor, kind: 'customer-policies', batch_id: batchId, status: 'succeeded', code: 'committed',
    issues: [], count: 5, created: 4, overwritten: 1, unchanged: 0 }
  await assert.rejects(confirmPolicyImport(async (path, body) => {
    assert.deepEqual(body, payload)
    throw new TypeError('offline after commit')
  }, actor, 'customer-policies', payload), /offline/)
  assert.deepEqual(await queryPolicyBatch(async (path, body, method) => {
    assert.equal(path, base + '/batches/' + batchId)
    assert.equal(body, undefined)
    assert.equal(method, 'GET')
    return receipt
  }, actor, 'customer-policies', batchId), receipt)
})

test('CSV upload and BOM download remain compatible without Excel requests', async () => {
  const csvFile = Object.assign(new Blob([exampleCsv]), { name: '旧模板.csv' })
  assert.equal(await readCombinedPolicyFile(() => assert.fail('CSV is local'), actor, csvFile), exampleCsv)
  assert.equal(await readCombinedPolicyTemplate(async (path, body, method, options) => {
    assert.deepEqual([path, body, method, options], [base + '/template', undefined, 'GET', {
      ...POLICY_ACCESS, cache: 'no-store', headers,
    }])
    return exampleCsv
  }, actor), exampleCsv)
})

test('file limits use raw XLSX 2 MiB and UTF-8 CSV 512 KiB, accepting exact boundaries', async () => {
  assert.equal(policyXlsxMaxBytes, 2097152)
  assert.equal(policyCsvMaxBytes, 524288)
  for (const [name, limit] of [['模拟.xlsx', policyXlsxMaxBytes], ['模拟.csv', policyCsvMaxBytes]]) {
    assert.equal(policyFileError(file(name, limit)), '')
    assert.match(policyFileError(file(name, limit + 1)), /超过/)
    await assert.rejects(readCombinedPolicyFile(() => assert.fail('must reject before upload'), actor, file(name, limit + 1)), /超过/)
  }
  for (const name of ['旧模板.xls', '文件.zip', '文件.xlsx.exe']) assert.match(policyFileError(file(name)), /请选择 .xlsx 或 .csv/)
  const read = async csv => readCombinedPolicyFile(async () => ({ csv }), actor, file('政策.xlsx'))
  assert.equal((await read('a'.repeat(policyCsvMaxBytes))).length, policyCsvMaxBytes)
  await assert.rejects(read('a'.repeat(policyCsvMaxBytes + 1)), /CSV 内容超过 512 KB/)
  await assert.rejects(read('中'.repeat(Math.ceil(policyCsvMaxBytes / 3))), /CSV 内容超过 512 KB/)
  for (const result of [null, {}, { csv: null }, { csv: '' }, { csv: '  ' }]) {
    await assert.rejects(readCombinedPolicyFile(async () => result, actor, file('政策.xlsx')), /未返回可用的导入表/)
  }
})

test('late file reading and conversion are fenced when selection becomes stale', async () => {
  for (const delayAt of ['read', 'parse']) {
    const delayed = deferred()
    let current = true
    let parses = 0
    const old = readCombinedPolicyFile(async () => {
      parses++
      return delayAt === 'parse' ? delayed.promise : { csv: '旧文件' }
    }, actor, file('旧政策.xlsx', 4, () => delayAt === 'read' ? delayed.promise : Promise.resolve(new ArrayBuffer(4))), () => current)
    await Promise.resolve()
    current = false
    delayed.resolve(delayAt === 'read' ? new ArrayBuffer(4) : { csv: '旧文件' })
    await assert.rejects(old, { name: 'AbortError' })
    assert.equal(parses, Number(delayAt === 'parse'))
    assert.equal(await readCombinedPolicyFile(async () => ({ csv: '新文件' }), actor, file('新政策.xlsx')), '新文件')
  }
})

for (const path of ['/template.xlsx', '/parse-xlsx']) {
  const method = path === '/template.xlsx' ? 'GET' : 'POST'
  test(`${path} preserves Excel cell diagnostics and handles required/mismatched accounts`, async () => {
    for (const [status, body] of [
      [400, { error: 'Excel 第 3 行第 5 列（返利比例（%））：不支持公式' }],
      [413, { message: 'Excel 文件超过 2 MB' }],
      [409, { code: 'import_account_required', error: '缺少预检账号' }],
      [409, { code: 'import_account_mismatch', error: '账号变化' }],
    ]) {
      const { request, controller } = await sessionApi(async () => Response.json(body, { status }))
      await assert.rejects(request(base + path, undefined, method), error => {
        if (body.code === 'import_account_mismatch') return error.name === 'AbortError'
        assert.equal(error.message, body.error ?? body.message)
        assert.equal(error.status, status)
        return true
      })
      assert.equal(controller.getSnapshot().phase, body.code === 'import_account_mismatch' ? 'anonymous' : 'authenticated')
    }
  })

  test(`${path} drops late binary/CSV after another tab switches identity, or connection is lost`, async () => {
    for (const offline of [false, true]) {
      const delayed = deferred()
      const controller = createSessionController({ readSession: async () => identity })
      await controller.bootstrap()
      const request = createPolicyImportApi({
        controller, epoch: controller.getSnapshot().epoch, account: actor,
        api: () => assert.fail('unexpected API'),
        sessionFetch: async (target, options, consume) => {
          if (target === '/auth/session') {
            if (offline) throw new TypeError('offline')
            return consume(Response.json({ ...identity, username: '另一管理员' }))
          }
          await delayed.promise
          return consume(method === 'GET' ? new Response(new Blob(['xlsx'])) : Response.json({ csv: exampleCsv }))
        },
      })
      const pending = request(base + path, undefined, method)
      delayed.resolve()
      if (offline) await assert.rejects(pending, /暂无法核对登录账号/)
      else await assert.rejects(pending, { name: 'AbortError' })
    }
  })

  test(`${path} uses existing 401/403 session and capability boundaries`, async () => {
    for (const status of [401, 403]) {
      const { request, controller } = await sessionApi(async () => Response.json({ error: '拒绝访问' }, { status }))
      await assert.rejects(request(base + path, undefined, method, POLICY_ACCESS), error =>
        status === 401 ? error.name === 'AbortError' : error.status === 403)
      assert.equal(controller.getSnapshot().phase, status === 401 ? 'anonymous' : 'authenticated')
      if (status === 403) assert.equal(controller.getSnapshot().resources.policies.blocked, true)
    }
  })
}

test('Excel transport works without modern AbortSignal helpers or Object.hasOwn', () => withMissingBrowserApis('all six', async () => {
  const { request } = await sessionApi(async () => jsonResponse({ csv: exampleCsv }))
  assert.equal(await readCombinedPolicyFile(request, actor, file('模拟.xlsx')), exampleCsv)
}))

function importHarness(api, onImported = async () => {}, initiallyOpen = true) {
  const source = readFileSync(new URL('./src/policy-import.jsx', import.meta.url), 'utf8')
  const start = source.indexOf('function ReviewedPolicyImport(')
  const end = source.indexOf('\n  return <div>', start)
  const states = [], refs = []
  let stateIndex, refIndex
  const component = runInNewContext(source.slice(start, end) + `
    return { open, selectFile, previewFile, confirmFile, checkBatch, retryBatch, setOverwrite, resetDialog,
      downloadCombinedTemplate, refreshRules, refreshFailed, run, file, review, batch, receipt, receiptExcel, feedback, sourceReady, ready, busy }
  }; ReviewedPolicyImport`, {
    ...batchApi, isPolicySchemaConflict, policySchemaConflictMessage, TextEncoder, console,
    maxFileBytes: policyCsvMaxBytes, importKinds: {}, combinedConfig: { countUnit: '项' },
    combinedReviewRows: () => [], downloadTemplate: () => {},
    useId: () => 'test-import', useEffect: () => {}, useMemo: calculate => calculate(),
    useState: initial => {
      const index = stateIndex++
      if (!(index in states)) states[index] = initial
      return [states[index], value => { states[index] = typeof value === 'function' ? value(states[index]) : value }]
    },
    useRef: initial => {
      const index = refIndex++
      return refs[index] ?? (refs[index] = { current: initial })
    },
  })
  const render = () => {
    stateIndex = refIndex = 0
    return component({ kind: 'customer-policies', account: actor, api, onImported })
  }
  render()
  refs[0].current = { open: initiallyOpen, showModal() { this.open = true } }
  return render
}

test('actual import component resets old preview on reselection and keeps one batch through failed confirmation', async () => {
  const storage = new Map()
  globalThis.sessionStorage = {
    getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value), removeItem: key => storage.delete(key),
  }
  let parses = 0, confirms = 0, reads = 0, commitPayload
  const csvs = [exampleCsv, exampleCsv.replace('1.25', '2.25')]
  const gate = deferred()
  const receipt = { actor, kind: 'customer-policies', status: 'succeeded', code: 'committed', issues: [],
    count: 5, created: 4, overwritten: 1, unchanged: 0 }
  try {
    const render = importHarness(async (path, body) => {
      if (path.endsWith('/parse-xlsx')) return { csv: csvs[Math.min(parses++, 1)] }
      if (path.endsWith('/preview')) return examplePreview({ actor, overwrite: body.overwrite })
      if (path.endsWith('/confirm')) {
        confirms++
        commitPayload = body
        await gate.promise
        throw new TypeError('offline')
      }
      assert.match(path, /\/batches\//)
      return { ...receipt, batch_id: commitPayload.batch_id }
    }, async () => { if (++reads === 1) throw new Error('read failed') })
    render().selectFile(file('旧.xlsx'))
    render().setOverwrite(true)
    await render().previewFile()
    assert.equal(render().ready, true)
    render().selectFile(file('新.xlsx'))
    assert.equal(render().review, null)
    assert.equal(render().ready, false)
    await render().confirmFile()
    assert.equal(confirms, 0)
    await render().previewFile()
    assert.equal(render().review.csv, csvs[1])
    render().setOverwrite(false)
    assert.equal(render().ready, false)
    await render().previewFile()
    assert.equal(render().ready, false)
    render().setOverwrite(true)
    await render().previewFile()
    const pending = render().confirmFile()
    await Promise.resolve()
    await render().confirmFile()
    render().selectFile(file('不能替换.xlsx'))
    assert.equal(render().file.name, '新.xlsx')
    assert.equal(confirms, 1)
    gate.resolve()
    await pending
    assert.equal(render().batch.id, commitPayload.batch_id)
    assert.equal(render().feedback, 'offline')
    await render().checkBatch()
    assert.equal(render().receipt.status, 'succeeded')
    assert.equal(confirms, 1)
    assert.equal(reads, 1)
    assert.equal(render().refreshFailed, true)
    await render().run('重新读取', render().refreshRules)
    assert.equal(render().refreshFailed, false)
    assert.equal(reads, 2)
    assert.equal(confirms, 1)
    assert.equal(storage.size, 0)
  } finally {
    delete globalThis.sessionStorage
  }
})

test('actual import component clears new batch on schema-conflict 409 without retrying and keeps file/review', async () => {
  const storage = new Map()
  globalThis.sessionStorage = {
    getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value), removeItem: key => storage.delete(key),
  }
  let confirms = 0, reads = 0
  try {
    const render = importHarness(async (path, body) => {
      if (path.endsWith('/parse-xlsx')) return { csv: exampleCsv }
      if (path.endsWith('/preview')) return examplePreview({ actor, overwrite: body.overwrite })
      if (path.endsWith('/confirm')) {
        confirms++
        throw Object.assign(new Error('政策配置已升级，请刷新页面后重试'), {
          status: 409,
          body: { error: '政策配置已升级，请刷新页面后重试' },
        })
      }
      assert.fail(`unexpected API call: ${path}`)
    }, async () => { reads++ })
    render().selectFile(file('旧页.xlsx'))
    render().setOverwrite(true)
    await render().previewFile()
    assert.equal(render().ready, true)
    await render().confirmFile()
    assert.equal(confirms, 1)
    assert.equal(reads, 0)
    assert.equal(render().batch, null)
    assert.equal(storage.size, 0)
    assert.equal(render().file.name, '旧页.xlsx')
    assert.equal(render().review.csv, exampleCsv)
    assert.match(render().feedback, /政策配置已升级.*刷新页面/)
  } finally {
    delete globalThis.sessionStorage
  }
})

test('actual import component blocks oversize, rejects parse errors without preview, and discards closed-dialog results', async () => {
  let calls = 0
  const delayed = deferred()
  const render = importHarness(async path => {
    calls++
    assert.equal(path, base + '/parse-xlsx')
    if (calls === 1) throw new Error('Excel 第 3 行第 5 列（返利比例（%））：不支持公式')
    return delayed.promise
  })
  render().selectFile(file('过大.xlsx', policyXlsxMaxBytes + 1))
  assert.equal(render().sourceReady, false)
  await render().previewFile()
  assert.equal(calls, 0)
  render().selectFile(file('公式.xlsx'))
  assert.equal(render().sourceReady, true)
  await render().previewFile()
  assert.match(render().feedback, /Excel 第 3 行第 5 列（返利比例（%））/)
  assert.equal(render().review, null)
  render().selectFile(file('等待.xlsx'))
  const pending = render().previewFile()
  await Promise.resolve()
  render().resetDialog()
  delayed.resolve({ csv: exampleCsv })
  await pending
  assert.equal(render().review, null)
  assert.equal(render().file, null)
  assert.equal(render().ready, false)
})

test('preview_stale receipts keep known Excel/CSV source and use unknown source after refresh and batch lookup', async () => {
  const storage = new Map()
  globalThis.sessionStorage = {
    getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value), removeItem: key => storage.delete(key),
  }
  const rejected = id => ({ actor, kind: 'customer-policies', batch_id: id, status: 'rejected', code: 'preview_stale',
    issues: [{ line: 3, field: '销售单位', message: '预检已失效' }], count: 0, created: 0, overwritten: 0, unchanged: 0 })
  try {
    for (const excel of [true, false]) {
      const render = importHarness(async (path, body) => {
        if (path.endsWith('/parse-xlsx')) return { csv: exampleCsv }
        if (path.endsWith('/preview')) return examplePreview({ actor })
        assert.equal(path, base + '/confirm')
        return rejected(body.batch_id)
      })
      render().selectFile(excel ? file('模拟.xlsx') : Object.assign(new Blob([exampleCsv]), { name: '模拟.csv' }))
      render().setOverwrite(true)
      await render().previewFile()
      await render().confirmFile()
      assert.equal(render().receipt.code, 'preview_stale')
      assert.equal(render().receiptExcel, excel)
      assert.equal(storage.size, 0)
    }
    const id = '11111111-1111-4111-8111-111111111111'
    batchApi.policyBatchStorage(actor, 'customer-policies').save(id)
    const refreshed = importHarness(async path => {
      assert.equal(path, base + '/batches/' + id)
      return rejected(id)
    }, async () => {}, false)
    await refreshed().open()
    assert.equal(refreshed().batch.id, id)
    await refreshed().checkBatch()
    assert.equal(refreshed().receipt.code, 'preview_stale')
    assert.equal(refreshed().receiptExcel, null)
    assert.equal(storage.size, 0)
  } finally {
    delete globalThis.sessionStorage
  }
})
