import { build } from 'esbuild'
import { createHash } from 'node:crypto'
import { mkdir, readFile, readdir, rename, rm, writeFile } from 'node:fs/promises'
import { loadManualAssets, manualAssetPaths } from './manual-assets.mjs'
import { loadManualTopics } from './manual-topics.mjs'

// 页脚显示的版本号与 Cargo.toml 同源，避免两处手改不一致。
const cargoUrl = new URL('../Cargo.toml', import.meta.url)
let cargo
try {
  cargo = await readFile(cargoUrl, 'utf8')
} catch (error) {
  throw new Error(`读不到 ${cargoUrl.pathname} 里的版本号（${error.code ?? error.message}）。构建上下文里必须有仓库根的 Cargo.toml，Dockerfile 的 web 阶段别忘了 COPY 它。`)
}
const version = /^version\s*=\s*"([^"]+)"/m.exec(cargo)?.[1]
if (!version) throw new Error('Cargo.toml 里没有找到 version = "x.y.z"，无法写入页脚版本号。')

// 产物名带内容哈希：入口 HTML 始终 no-cache，哈希资源可以长期缓存。
// 否则客户浏览器会按启发式缓存复用旧 main.js（见 Issue #6）。
const HASH_LENGTH = 12

await mkdir('dist/manual', { recursive: true })
const registry = await loadManualTopics({ final: process.argv.includes('--manual-final') })
const manualAssets = await loadManualAssets(registry)
for (const asset of manualAssets) await writeFile('dist/manual/' + asset.filename, asset.content)
const currentManualFiles = new Set(manualAssets.map(asset => asset.filename))
for (const file of await readdir('dist/manual')) {
  if (file.endsWith('.png') && !currentManualFiles.has(file)) await rm('dist/manual/' + file, { force: true })
}

await build({
  entryPoints: ['src/main.jsx'],
  bundle: true,
  jsx: 'automatic',
  minify: true,
  define: {
    __APP_VERSION__: JSON.stringify(version),
    __MANUAL_ASSETS__: JSON.stringify(manualAssetPaths(manualAssets)),
    __MANUAL_TOPICS__: JSON.stringify(registry.topics),
  },
  outfile: 'dist/main.js',
})

// esbuild 会把 src/main.jsx 引入的 CSS 输出到 outfile 同目录的 main.css。
async function fingerprint(stem, extension) {
  const source = 'dist/' + stem + '.' + extension
  const content = await readFile(source)
  const hash = createHash('sha256').update(content).digest('hex').slice(0, HASH_LENGTH)
  const target = stem + '.' + hash + '.' + extension
  await rename(source, 'dist/' + target)
  return target
}

const script = await fingerprint('main', 'js')
const stylesheet = await fingerprint('main', 'css')

// 只改写入口引用，保证 index.html 与本次哈希产物一一对应。
const html = (await readFile('index.html', 'utf8'))
  .replace('/main.js', '/' + script)
  .replace('/main.css', '/' + stylesheet)
await writeFile('dist/index.html', html)

// 清理旧名产物（main.js/main.css）与上一版哈希产物，避免 dist 无限增长。
for (const file of await readdir('dist')) {
  if (file === 'index.html' || file === script || file === stylesheet) continue
  if (/^main(\.[0-9a-f]+)?\.(js|css)$/.test(file)) await rm('dist/' + file, { force: true })
}
