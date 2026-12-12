import assert from 'node:assert/strict'
import { test } from 'node:test'
import { cp, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { join, resolve } from 'node:path'
import { MANUAL_ALIAS_VECTORS, assertManualAliasVectors, checkManualPackage } from './check-manual-package.mjs'

test('多重百分号与分隔符编码向量都固定为拒绝，非法编码不抛错', () => {
  assertManualAliasVectors()
  assert.equal(MANUAL_ALIAS_VECTORS.length, 15)
  for (const path of ['/%zzmanual/topics.json', '/%ffmanual/topics.json', '/%00manual/topics.json']) {
    assert.doesNotThrow(() => assertManualAliasVectors())
  }
})

// CI 在实际构建后运行；每个负向样本独占 target/ 临时目录，不改原构建产物。
test('手册包正向与旧公开副本、正文泄露、旧哈希、坏图和缺索引反向门禁', async () => {
  const root = resolve(import.meta.dirname, '..')
  const good = await checkManualPackage(root)
  assert(good.images > 0)
  const target = join(root, 'target/manual-package-tests')
  await mkdir(target, { recursive: true })
  const temporary = await mkdtemp(join(target, 'check-'))
  try {
    async function sample(mutate, message) {
      const copy = await mkdtemp(join(temporary, 'bad-'))
      await cp(join(root, 'web/dist'), join(copy, 'web/dist'), { recursive: true })
      await cp(join(root, 'web/private'), join(copy, 'web/private'), { recursive: true })
      await mutate(copy)
      await assert.rejects(() => checkManualPackage(copy), message)
    }
    await sample(async copy => {
      await mkdir(join(copy, 'web/dist/manual'))
      await writeFile(join(copy, 'web/dist/manual/old.png'), 'stale')
    }, /静态根/)
    await sample(async copy => {
      await writeFile(join(copy, 'web/private/manual/old.000000000000.png'), 'stale')
    }, /残留旧图/)
    await sample(async copy => {
      const index = JSON.parse(await readFile(join(copy, 'web/private/manual/assets.json'), 'utf8'))
      const url = Object.values(index.images)[0]
      await writeFile(join(copy, 'web/private', url), 'bad bytes')
    }, /./)
    await sample(async copy => {
      await rm(join(copy, 'web/private/manual/authz.json'))
    }, /ENOENT/)
    await sample(async copy => {
      const doc = JSON.parse(await readFile(join(copy, 'web/private/manual/topics.json'), 'utf8'))
      const text = doc.topics.flatMap(topic => topic.variants.flatMap(variant => variant.steps.map(step => step.text)))
        .find(text => text.length >= 18)
      assert(text)
      const js = good.files.find(file => file.endsWith('.js'))
      await writeFile(join(copy, js), 'fetch("/api/manual");' + JSON.stringify(text))
    }, /公共包泄露/)
    await sample(async copy => {
      await writeFile(join(copy, 'web/dist/main.000000000000.js.map'), '{}')
    }, /静态根/)
  } finally { await rm(temporary, { recursive: true, force: true }) }
})
