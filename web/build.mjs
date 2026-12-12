import { build } from 'esbuild'
import { createHash } from 'node:crypto'
import { mkdir, readFile, readdir, realpath, rename, rm, writeFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import path from 'node:path'
import { loadManualAssets } from './manual-assets.mjs'
import { loadManualTopics, manualPrivateArtifacts } from './manual-topics.mjs'

const root = fileURLToPath(new URL('.', import.meta.url))
const dist = path.join(root, 'dist')
const inside = (parent, child) => {
  const relative = path.relative(parent, child)
  return relative === '' || (!relative.startsWith('..' + path.sep) && relative !== '..' && !path.isAbsolute(relative))
}
const privateIndex = process.argv.indexOf('--manual-private')
if (privateIndex > -1 && (!process.argv[privateIndex + 1] || process.argv[privateIndex + 1].startsWith('--')))
  throw new Error('--manual-private 需要输出目录')
const privateTarget = privateIndex > -1 ? path.resolve(process.argv[privateIndex + 1]) : path.join(root, 'private')
if (inside(dist, privateTarget) || [root, path.join(root, 'src'), path.join(root, 'assets')].includes(privateTarget))
  throw new Error('手册私有产物不得位于公开静态目录或源码目录')

// 页脚版本与 Cargo.toml 同源。
const cargoUrl = new URL('../Cargo.toml', import.meta.url)
let cargo
try { cargo = await readFile(cargoUrl, 'utf8') }
catch (error) { throw new Error(`读不到 ${cargoUrl.pathname} 里的版本号（${error.code ?? error.message}）。构建上下文必须包含 Cargo.toml。`, { cause: error }) }
const version = /^version\s*=\s*"([^"]+)"/m.exec(cargo)?.[1]
if (!version) throw new Error('Cargo.toml 里没有版本号，无法写入页脚。')

await mkdir(dist, { recursive: true })
await mkdir(privateTarget, { recursive: true })
const privateRoot = await realpath(privateTarget)
if (inside(await realpath(dist), privateRoot)) throw new Error('手册私有目录不能通过符号链接指向公开静态目录')

// 先撤除旧公开副本，包括曾内联正文的主包与源码映射；失败也不继续暴露旧包。
await rm(path.join(dist, 'manual'), { recursive: true, force: true })
for (const file of await readdir(dist)) {
  if (/^main(?:\.[0-9a-f]+)?\.(?:js|css)(?:\.map)?$/.test(file) || file.endsWith('.map'))
    await rm(path.join(dist, file), { force: true })
}
const registry = await loadManualTopics({ final: process.argv.includes('--manual-final') })
const assets = await loadManualAssets(registry)
const artifacts = await manualPrivateArtifacts(registry, assets)

// 每次完整替换受控目录，淘汰旧 hash；与 SALES_WEB_DIST 同级，S 的镜像/离线包直接消费。
const staging = path.join(privateRoot, 'manual.next-' + process.pid)
await rm(staging, { recursive: true, force: true })
await mkdir(staging, { recursive: true })
try {
  for (const [name, body] of Object.entries(artifacts)) await writeFile(path.join(staging, path.basename(name)), body)
  for (const asset of assets) await writeFile(path.join(staging, asset.filename), asset.content)
  await rm(path.join(privateRoot, 'manual'), { recursive: true, force: true })
  await rename(staging, path.join(privateRoot, 'manual'))
} finally { await rm(staging, { recursive: true, force: true }) }

// 公共包只含外壳和客户端，绝不 define/import 正文、alt、stem 映射或图片表。
await build({
  absWorkingDir: root,
  entryPoints: ['src/main.jsx'], bundle: true, jsx: 'automatic', minify: true, sourcemap: false,
  target: 'chrome86',
  define: { __APP_VERSION__: JSON.stringify(version) },
  outfile: path.join(dist, 'main.js'),
})
async function fingerprint(stem, extension) {
  const source = path.join(dist, stem + '.' + extension)
  const content = await readFile(source)
  const hash = createHash('sha256').update(content).digest('hex').slice(0, 12)
  const target = stem + '.' + hash + '.' + extension
  await rename(source, path.join(dist, target))
  return target
}
const script = await fingerprint('main', 'js')
const stylesheet = await fingerprint('main', 'css')
const html = (await readFile(new URL('index.html', import.meta.url), 'utf8'))
  .replace('/main.js', '/' + script).replace('/main.css', '/' + stylesheet)
await writeFile(path.join(dist, 'index.html'), html)
