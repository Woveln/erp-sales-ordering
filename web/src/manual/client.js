import { MANUAL_CATALOG, MANUAL_VERSION, manualAudience, manualGateAllows, manualIdentityKey, manualTopicPage } from './index.js'
import { canSeeNavItem, pageTabs, navigationPages } from '../navigation.js'
import { composeAbortSignals } from '../abort-signals.js'

export const MANUAL_ENDPOINT = '/api/manual'
const object = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const text = value => typeof value === 'string' && value.trim().length > 0
const token = value => typeof value === 'string' && /^[a-z][a-z0-9-]*$/.test(value)
const imagePath = (stem, url) => token(stem) && typeof url === 'string'
  && url.startsWith('/manual/' + stem + '.') && /^[a-z0-9-]+\.[0-9a-f]{12}\.png$/.test(url.slice(8))
const failure = () => new Error('手册暂时无法加载，请稍后重试。')
const shape = (value, allowed, required = allowed) => object(value)
  && Object.keys(value).every(key => allowed.includes(key)) && required.every(key => Object.prototype.hasOwnProperty.call(value, key))
const requireValue = value => { if (!value) throw failure() }

/** 只接受接口白名单字段；不接受全量变体、gate 或任意 URL，不回退公共旧正文。 */
export function validateManualCatalog(payload) {
  requireValue(shape(payload, ['version', 'topics', 'images']) && payload.version === MANUAL_VERSION
    && Array.isArray(payload.topics) && object(payload.images))
  const seen = new Set()
  const referenced = new Set()
  for (const topic of payload.topics) {
    requireValue(shape(topic, ['id', 'page', 'key', 'title', 'intro', 'steps', 'tips', 'contact'], ['id', 'page', 'key', 'title', 'intro', 'steps'])
      && MANUAL_CATALOG.some(entry => entry.id === topic.id) && !seen.has(topic.id)
      && token(topic.page) && token(topic.key) && text(topic.title) && text(topic.intro)
      && Array.isArray(topic.steps) && topic.steps.length > 0)
    seen.add(topic.id)
    const keys = new Set()
    for (const step of topic.steps) {
      requireValue(shape(step, ['key', 'title', 'text', 'image'], ['key', 'title', 'text'])
        && token(step.key) && !keys.has(step.key) && text(step.title) && text(step.text))
      keys.add(step.key)
      if (step.image === undefined) continue
      const image = step.image
      requireValue(shape(image, ['stem', 'alt', 'width', 'height']) && token(image.stem)
        && image.stem.startsWith(topic.id + '-') && text(image.alt) && image.width === 1440 && [900, 1160].includes(image.height))
      referenced.add(image.stem)
    }
    if (topic.tips !== undefined) requireValue(Array.isArray(topic.tips)
      && topic.tips.every(tip => shape(tip, ['title', 'text']) && text(tip.title) && text(tip.text)))
    if (topic.contact !== undefined) requireValue(text(topic.contact))
  }
  // 缺映射可给文字占位，但不接受游离映射或 stem 与 URL 不相符的路径。
  for (const [stem, url] of Object.entries(payload.images)) requireValue(referenced.has(stem) && imagePath(stem, url))
  return payload
}

/** 服务端已按当前身份剪裁；客户端再次核对专题、分组、选中变体与实际引用图片。 */
export function narrowManualCatalog(identity, catalog) {
  const audience = manualAudience(identity)
  if (audience === 'unknown') return { version: MANUAL_VERSION, topics: [], images: {} }
  const topics = MANUAL_CATALOG.flatMap(entry => {
    if ((audience === 'customer') !== entry.id.startsWith('customer-') || !manualGateAllows(entry.gate, identity)) return []
    const page = manualTopicPage(entry.id, identity)
    if (!canSeeNavItem(page, identity) || entry.tabs?.some(key => !pageTabs(page, identity).some(tab => tab.key === key))) return []
    const source = catalog.topics.find(topic => topic.id === entry.id)
    const key = entry.id === 'gift-split' ? manualGateAllows('manage-rules', identity) ? 'rules'
      : manualGateAllows('open-order', identity) ? 'sales' : 'orders' : 'default'
    if (!source || source.page !== page || source.key !== key) return []
    return [{ ...source, steps: source.steps.map(step => {
      if (audience !== 'customer') return step
      const { image, ...copy } = step
      return copy
    }) }]
  }).sort((a, b) => navigationPages.findIndex(page => page.key === a.page) - navigationPages.findIndex(page => page.key === b.page))
  const images = Object.fromEntries(topics.flatMap(topic => topic.steps.flatMap(step => {
    const stem = step.image?.stem
    return stem && imagePath(stem, catalog.images[stem]) ? [[stem, catalog.images[stem]]] : []
  })))
  return { version: catalog.version, topics, images }
}

export const manualImageFromCatalog = (catalog, stem) => imagePath(stem, catalog?.images?.[stem]) ? catalog.images[stem] : null
export const manualMayLoad = identity => manualAudience(identity) !== 'unknown'

export async function fetchManualCatalog(request = globalThis.fetch, { signal } = {}) {
  const deadline = new AbortController()
  const composed = composeAbortSignals(signal ? [signal, deadline.signal] : [deadline.signal])
  const timer = setTimeout(() => deadline.abort(new DOMException('手册请求超时', 'TimeoutError')), 20000)
  try {
    const response = await request(MANUAL_ENDPOINT, { credentials: 'same-origin', cache: 'no-store',
      headers: { accept: 'application/json' }, signal: composed.signal })
    if (!response.ok) throw failure()
    const result = validateManualCatalog(await response.json())
    // 包括读取响应体期间退出、切号或截止的情况。
    if (signal?.aborted || deadline.signal.aborted) throw failure()
    return result
  } catch {
    if (signal?.aborted) throw 'reason' in signal ? signal.reason : new DOMException('手册请求已取消', 'AbortError')
    // 不把上游错误体、路径、身份或旧响应细节输出到手册区域。
    throw failure()
  } finally {
    clearTimeout(timer)
    composed.dispose()
  }
}

/** 每个手册实例一份，不跨账号缓存；取消只是优化，序号才是迟到响应的硬边界。 */
export function createManualLoader({ request, onChange = () => {} } = {}) {
  let revision = 0
  let abort = null
  let state = { phase: 'idle', key: '', catalog: null, error: '' }
  const publish = patch => { state = { ...state, ...patch }; onChange(state) }
  const cancel = () => { revision += 1; abort?.abort(); abort = null }
  return {
    getSnapshot: () => state,
    reset() { cancel(); publish({ phase: 'idle', key: '', catalog: null, error: '' }) },
    dispose() { cancel(); state = { phase: 'idle', key: '', catalog: null, error: '' } },
    async load(identity, sessionEpoch = '') {
      cancel()
      const current = revision
      const key = manualIdentityKey(identity, sessionEpoch)
      if (!manualMayLoad(identity)) { publish({ phase: 'empty', key, catalog: null, error: '' }); return }
      abort = new AbortController()
      const signal = abort.signal
      publish({ phase: 'loading', key, catalog: null, error: '' })
      try {
        const catalog = await fetchManualCatalog(request, { signal })
        if (current !== revision || signal.aborted) return
        publish({ phase: 'ready', key, catalog: narrowManualCatalog(identity, catalog), error: '' })
      } catch {
        if (current !== revision || signal.aborted) return
        publish({ phase: 'error', key, catalog: null, error: failure().message })
      }
    },
  }
}
