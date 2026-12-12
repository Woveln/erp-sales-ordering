#!/usr/bin/env node
// 构建机检查：无第三方依赖，也可对解压后的离线包执行，不需要专题源码。
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { lstat, readFile, readdir, realpath } from 'node:fs/promises'
import { dirname, join, relative, resolve, sep } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { inflateSync } from 'node:zlib'

export const MANUAL_ALIAS_VECTORS = Object.freeze([
  '/manual/topics.json',
  '/%6danual/topics.json',
  '/%6DANUAL/topics.json',
  '/%256danual/topics.json',
  '/%256danual%2ftopics.json',
  '/%256danual/%74opics.json',
  '/%256danual/topics%2ejson',
  '/%25256danual/topics.json',
  '/%25252fmanual/topics.json',
  '/%252f%252fmanual/topics.json',
  '/%6danual%5ctopics.json',
  '/%256danual%255ctopics.json',
  '/%252525252525256danual/topics.json',
  '//manual/topics.json',
  '/./manual/topics.json',
])

function decodedManualAlias(path) {
  try {
    let current = path
    for (let depth = 0; depth < 8; depth++) {
      const decoded = decodeURIComponent(current)
      if (decoded === current) break
      current = decoded
      if (current.includes('\0')) return false
    }
    return current.split(/[\\/]/).find(part => part && part !== '.')?.toLowerCase() === 'manual'
  } catch {
    return false
  }
}

export function assertManualAliasVectors() {
  for (const path of MANUAL_ALIAS_VECTORS) assert(decodedManualAlias(path), '别名向量未固定：' + path)
  for (const path of ['/', '/index.html', '/main.0123456789ab.js', '/favicon.ico', '/api/manual', '/manualish/topics.json']) {
    assert(!decodedManualAlias(path), '正常路径误判：' + path)
  }
}

export async function checkManualPackage(root) {
  root = resolve(root)
  const web = await realpath(join(root, 'web/dist'))
  const privateRoot = await realpath(join(root, 'web/private'))
  assert(!privateRoot.startsWith(web + sep) && privateRoot !== web, '私有手册位于静态根内')
  const directory = join(privateRoot, 'manual')
  assert(!(await lstat(directory)).isSymbolicLink(), '私有手册目录不得为符号链接')
  const json = async name => {
    const path = join(directory, name)
    assert((await lstat(path)).isFile(), '私有索引必须为普通文件：' + name)
    return JSON.parse(await readFile(path, 'utf8'))
  }
  const [authz, document, index] = await Promise.all(['authz.json', 'topics.json', 'assets.json'].map(json))
  assert.equal(authz.version, 1)
  assert.equal(document.version, authz.version)
  assert.equal(index.version, authz.version)
  assert(authz.navigation?.length && authz.sharedCases?.length, '缺少导航声明或跨端授权用例')
  const ids = new Set()
  const used = new Set()
  const privateText = []
  for (const topic of document.topics) {
    assert(!ids.has(topic.id), '重复专题：' + topic.id)
    ids.add(topic.id)
    const rule = authz.topics.find(rule => rule.id === topic.id)
    assert(rule && authz.gates[rule.gate], '未知专题或授权：' + topic.id)
    assert.deepEqual(topic.variants.map(variant => variant.key).sort(), [...rule.variants].sort())
    for (const variant of topic.variants) {
      privateText.push(variant.intro)
      for (const part of [...variant.steps, ...(variant.tips ?? [])]) {
        assert(part.gate === undefined || authz.gates[part.gate], '未知文字授权')
        privateText.push(part.text)
        if (!part.image) continue
        const image = part.image
        assert(rule.audience !== 'customer', '客户专题不能带图')
        assert(/^[a-z0-9-]+$/.test(image.stem) && image.stem.startsWith(topic.id + '-'), '图片归属错误')
        assert(image.gate === undefined || authz.gates[image.gate], '未知图片授权')
        const expectedGate = authz.shotGates[image.stem]
        if (expectedGate) assert.equal(image.gate ?? part.gate, expectedGate, '镜头授权漂移：' + image.stem)
        privateText.push(image.alt)
        used.add(image.stem)
        const path = index.images[image.stem]
        assert.match(path, new RegExp('^/manual/' + image.stem + '\\.[a-f0-9]{12}\\.png$'))
        const file = join(directory, path.slice('/manual/'.length))
        assert((await lstat(file)).isFile(), '原图不得为符号链接')
        const bytes = await readFile(file)
        const hash = createHash('sha256').update(bytes).digest('hex').slice(0, 12)
        assert.equal(path, '/manual/' + image.stem + '.' + hash + '.png')
        assert(bytes.subarray(0, 8).equals(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10])))
        assert.equal(bytes.readUInt32BE(16), image.width)
        assert.equal(bytes.readUInt32BE(20), image.height)
        const compressed = []
        for (let offset = 8; offset < bytes.length;) {
          const size = bytes.readUInt32BE(offset)
          assert(offset + size + 12 <= bytes.length, '不完整PNG')
          if (bytes.toString('ascii', offset + 4, offset + 8) === 'IDAT') compressed.push(bytes.subarray(offset + 8, offset + 8 + size))
          offset += size + 12
        }
        assert(inflateSync(Buffer.concat(compressed)).length > 0, '原图无法解压')
      }
    }
  }
  assert(document.topics.length > 0, '手册正文为空')
  assert.deepEqual([...used].sort(), Object.keys(index.images).sort(), '存在孤图或缺图')
  assert.deepEqual((await readdir(directory)).sort(), [
    'authz.json', 'topics.json', 'assets.json', ...Object.values(index.images).map(path => path.slice('/manual/'.length)),
  ].sort(), '私有目录残留旧图或文件')
  const files = await readdir(web)
  const html = await readFile(join(web, 'index.html'), 'utf8')
  const js = /\bsrc="\/(main\.[a-f0-9]{12}\.js)"/.exec(html)?.[1]
  const css = /\bhref="\/(main\.[a-f0-9]{12}\.css)"/.exec(html)?.[1]
  assert(js && css, '入口缺少当前哈希JS/CSS')
  assert.deepEqual(files.sort(), ['index.html', js, css].sort(), '静态根含旧主包、source map、公开手册或额外文件')
  assertManualAliasVectors()
  const bundle = await readFile(join(web, js), 'utf8')
  assert(bundle.includes('/api/manual'), '公共包没有按身份加载手册')
  assert(!bundle.includes('__MANUAL_TOPICS__') && !bundle.includes('__MANUAL_ASSETS__'), '公共包残留全量手册编译变量')
  for (const stem of used) assert(!bundle.includes(stem), '公共包泄露图片stem：' + stem)
  for (const text of privateText) {
    // 完整正文而非业务页共有的短标签；同时扫描JSON转义以防重新内联。
    if (typeof text !== 'string' || text.length < 18) continue
    assert(!bundle.includes(text) && !bundle.includes(JSON.stringify(text).slice(1, -1)), '公共包泄露手册正文或alt')
  }
  return { topics: document.topics.length, images: used.size, sharedCases: authz.sharedCases.length,
    files: [join('web/dist', js), join('web/dist', css), 'web/dist/index.html',
      ...(await readdir(directory)).map(file => join('web/private/manual', file))], root }
}

if (import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    const result = await checkManualPackage(process.argv[2] ?? dirname(dirname(fileURLToPath(import.meta.url))))
    console.log(`手册受控产物检查通过：${result.topics} 专题，${result.images} 原图，${result.sharedCases} 跨端用例；私有目录 ${relative(result.root, join(result.root, 'web/private/manual'))}`)
  } catch (error) {
    console.error('手册受控产物检查失败：' + error.message)
    process.exitCode = 1
  }
}
