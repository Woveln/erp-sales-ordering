import { createHash } from 'node:crypto'
import { readFile, readdir } from 'node:fs/promises'

// 浏览器构建与页面渲染共用同一份内容指纹，不依赖机器路径或修改时间。
export async function loadManualAssets() {
  const directory = new URL('./assets/manual/', import.meta.url)
  const files = (await readdir(directory)).filter(file => file.endsWith('.png')).sort()
  return Promise.all(files.map(async file => {
    const content = await readFile(new URL(file, directory))
    const stem = file.slice(0, -4)
    const hash = createHash('sha256').update(content).digest('hex').slice(0, 12)
    return { stem, content, filename: `${stem}.${hash}.png` }
  }))
}

export function manualAssetPaths(assets) {
  return Object.fromEntries(assets.map(({ stem, filename }) => [stem, '/manual/' + filename]))
}
