import { createHash } from 'node:crypto'
import { readFile, readdir } from 'node:fs/promises'
import { inflateSync } from 'node:zlib'
import { loadManualTopics } from './manual-topics.mjs'

export async function loadManualAssets(registry) {
  const { images } = registry ?? await loadManualTopics()
  const directory = new URL('./assets/manual/', import.meta.url)
  const files = (await readdir(directory)).filter(file => file.endsWith('.png')).sort()
  const expected = new Map(images.map(image => [image.stem + '.png', image]))
  for (const file of files) if (!expected.has(file)) throw new Error('未引用的手册图片：' + file)
  for (const file of expected.keys()) if (!files.includes(file)) throw new Error('缺少手册图片：' + file)
  return Promise.all(files.map(async file => {
    const content = await readFile(new URL(file, directory))
    const image = expected.get(file)
    const signature = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10])
    if (!content.subarray(0, 8).equals(signature) || content.toString('ascii', 12, 16) !== 'IHDR'
      || content.readUInt32BE(16) !== image.width || content.readUInt32BE(20) !== image.height)
      throw new Error('手册图片尺寸或格式不符：' + file)
    const compressed = []
    for (let offset = 8; offset < content.length;) {
      const length = content.readUInt32BE(offset)
      const type = content.toString('ascii', offset + 4, offset + 8)
      if (offset + length + 12 > content.length) throw new Error('手册图片不完整：' + file)
      if (type === 'IDAT') compressed.push(content.subarray(offset + 8, offset + 8 + length))
      offset += length + 12
    }
    if (!inflateSync(Buffer.concat(compressed)).length) throw new Error('手册图片无内容：' + file)
    const stem = file.slice(0, -4)
    const hash = createHash('sha256').update(content).digest('hex').slice(0, 12)
    return { stem, content, filename: `${stem}.${hash}.png` }
  }))
}

export function manualAssetPaths(assets) {
  return Object.fromEntries(assets.map(({ stem, filename }) => [stem, '/manual/' + filename]))
}
