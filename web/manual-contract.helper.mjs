// Node 检查使用的契约响应，不被浏览器入口导入。
import { MANUAL_VERSION, manualTopicsFor } from './src/manual/index.js'
import { manualAssetPaths } from './manual-assets.mjs'

export function manualCatalogFixture(identity, registry, assets = []) {
  const imagePaths = manualAssetPaths(assets)
  const topics = manualTopicsFor(identity, registry.topics).map(topic => ({
    id: topic.id, page: topic.page, key: topic.key, title: topic.title, intro: topic.intro,
    steps: topic.steps.map(step => ({ key: step.key, title: step.title, text: step.text,
      ...(step.image ? { image: { stem: step.image.stem, alt: step.image.alt, width: step.image.width, height: step.image.height } } : {}) })),
    ...(topic.tips ? { tips: topic.tips.map(tip => ({ title: tip.title, text: tip.text })) } : {}),
    ...(topic.contact ? { contact: topic.contact } : {}),
  }))
  const images = Object.fromEntries(topics.flatMap(topic => topic.steps.flatMap(step => {
    const stem = step.image?.stem
    return stem && imagePaths[stem] ? [[stem, imagePaths[stem]]] : []
  })))
  return { version: MANUAL_VERSION, topics, images }
}
