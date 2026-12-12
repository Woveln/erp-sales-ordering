import { build } from 'esbuild'
import { mkdirSync, rmSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import path from 'node:path'
import { loadManualAssets, manualAssetPaths } from './manual-assets.mjs'
import { loadManualTopics } from './manual-topics.mjs'

const root = path.dirname(fileURLToPath(import.meta.url))
// 每个测试进程一个子目录：--test 会并行跑多个测试文件，互不删除对方产物。
const outdir = path.join(root, '.smoke', String(process.pid))

let built = null

// 用仓库已有的 esbuild 把 JSX 页面打包成可被 node --test 导入的 ESM。
export async function buildPages(entries = ['src/price-schemes.jsx']) {
  if (built) return built
  rmSync(outdir, { recursive: true, force: true })
  mkdirSync(outdir, { recursive: true })
  const registry = await loadManualTopics()
  await build({
    entryPoints: entries.map(entry => path.join(root, entry)),
    outdir,
    outExtension: { '.js': '.mjs' },
    bundle: true,
    format: 'esm',
    jsx: 'automatic',
    define: {
      __MANUAL_ASSETS__: JSON.stringify(manualAssetPaths(await loadManualAssets(registry))),
      __MANUAL_TOPICS__: JSON.stringify(registry.topics),
    },
    logLevel: 'silent',
  })
  built = entries.map(entry => path.join(outdir, path.basename(entry).replace(/\.jsx$/, '.mjs')))
  return built
}

export function stop() {
  rmSync(outdir, { recursive: true, force: true })
}
