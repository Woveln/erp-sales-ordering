import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { test } from 'node:test'
import { transform } from 'esbuild'

const dist = new URL('./dist/', import.meta.url)
const target = 'chrome86'

async function assertCompatible(source, loader, sourcefile) {
  assert(source.trim(), `${sourcefile} 不能为空`)
  const normalized = await transform(source, { loader, sourcefile, target: 'esnext' })
  const compatible = await transform(source, { loader, sourcefile, target })
  for (const warning of [...normalized.warnings, ...compatible.warnings]) {
    assert.fail(`${sourcefile}:${warning.location?.line ?? '?'} ${warning.text}`)
  }
  if (normalized.code === compatible.code) return

  const lines = normalized.code.split('\n')
  const lowered = compatible.code.split('\n')
  const index = lines.findIndex((line, index) => line !== lowered[index])
  const detail = index === -1 ? '' : `：${lines[index].trim().slice(0, 160)}`
  assert.fail(`${sourcefile} 仍需针对 ${target} 降级${detail}`)
}

for (const { loader, reference, newerSyntax } of [
  {
    loader: 'js',
    reference: /\bsrc="\/(main\.[a-f0-9]{12}\.js)"/,
    newerSyntax: 'class Example { static { globalThis.value = 42 } }',
  },
  {
    loader: 'css',
    reference: /\bhref="\/(main\.[a-f0-9]{12}\.css)"/,
    newerSyntax: '.dialog { inset: 0 }',
  },
]) {
  test(`${target}：页面引用的 ${loader.toUpperCase()} 产物无需再次降级`, async () => {
    const html = await readFile(new URL('index.html', dist), 'utf8')
    const asset = reference.exec(html)?.[1]
    assert(asset, `index.html 缺少带指纹的 ${loader.toUpperCase()} 入口`)
    await assertCompatible(await readFile(new URL(asset, dist), 'utf8'), loader, asset)
  })

  test(`${target}：${loader.toUpperCase()} 检查拒绝未降级和接受已降级的样例`, async () => {
    const sourcefile = `sample.${loader}`
    await assert.rejects(assertCompatible(newerSyntax, loader, sourcefile), /仍需针对 chrome86 降级/)
    const lowered = await transform(newerSyntax, { loader, sourcefile, target })
    await assertCompatible(lowered.code, loader, sourcefile)
  })
}
