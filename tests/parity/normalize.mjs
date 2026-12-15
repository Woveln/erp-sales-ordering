// 差分归一化：严格限定动态值，业务值一律原样比较。
// - 时间：RFC3339/ISO 时间戳、SQLite CURRENT_TIMESTAMP 形状 -> <TIME>
// - 日期型业务字段（2026-12-02、effect_from 等）不归一，逐字比较
// - 动态 ID：订单号、UUID、智邦合同号、会话/令牌、密码哈希 -> 按首次出现顺序映射 <DYN:n>
//   （同一侧同一值始终映射到同一占位符，跨侧顺序一致即等价）
// - 数字：整数 ID 类字段不直接抹平，而是走上面的映射；金额/数量原样
// - 对象键排序后比较；数组顺序保留（顺序本身是契约）
import { createHash } from 'node:crypto'
import { inflateRawSync } from 'node:zlib'

const TIME_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?$/
const SQLITE_TIME_RE = /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(\.\d+)?$/
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const ORDER_NO_RE = /^(SO|MIRROR-|HEAD-)?\d{8,}(-.+)?$/
const HASH_RE = /^\$argon2/
const TOKENISH_RE = /^[A-Za-z0-9_-]{32,}$/

export class Normalizer {
  constructor() { this.map = new Map(); this.seq = 0 }
  dyn(value) {
    const key = String(value)
    if (!this.map.has(key)) this.map.set(key, `<DYN:${++this.seq}>`)
    return this.map.get(key)
  }
  // 自由文本内嵌单号（Title「销售合同 SO-…」、payload JSON 字符串）按值映射
  dynInText(s) {
    return s.replace(/\b(?:SO|MIRROR|HEAD)(?:-[A-Z]+)?-\d{6,}-\d{3,}\b/g, m => this.dyn(m))
      .replace(/\b(?:SO|MIRROR|HEAD)-\d{8,}\b/g, m => this.dyn(m))
  }
  // keyHint 让敏感字段即使偶然短小也强制归一（password_hash、session、token…）
  value(v, keyHint = '') {
    if (v === null || v === undefined) return v === undefined ? null : null
    const idKey = /^(id|ord|htid)$/i.test(keyHint) || /(_id|_no|number)$/i.test(keyHint)
    if (typeof v === 'number') {
      if (idKey && Number.isInteger(v) && v > 0) return this.dyn('num:' + v)
      return v
    }
    if (typeof v === 'string') {
      if (TIME_RE.test(v) || SQLITE_TIME_RE.test(v)) return '<TIME>'
      if (HASH_RE.test(v)) return '<HASH>'
      // 导入批次 request_digest 由每进程随机密钥+预检令牌派生，同二进制跨进程不可复现
      if (/_digest$/i.test(keyHint) && /^[0-9a-f]{32,}$/i.test(v)) return '<DIGEST>'
      if (/(password|token|session|secret|cookie)/i.test(keyHint)) return '<SECRET>'
      if (UUID_RE.test(v)) return this.dyn(v)
      if (idKey && v !== '' && !/^\d{4}-\d{2}-\d{2}/.test(v)) return this.dyn(v)
      if (/(_no$|number$|order_no)/i.test(keyHint) && ORDER_NO_RE.test(v)) return this.dyn(v)
      if (/zhibang_(id|number)/.test(keyHint)) return this.dyn(v)
      if (/^request_id$/.test(keyHint)) return this.dyn(v)
      if (/url/i.test(keyHint)) return this.dynInText(v.replace(/(127\.0\.0\.1|localhost):\d+/g, '<ADDR>'))
      return this.dynInText(v)
    }
    if (typeof v === 'boolean') return v
    if (Array.isArray(v)) return v.map(x => this.value(x, keyHint))
    if (typeof v === 'object') {
      const out = {}
      for (const k of Object.keys(v).sort()) out[k] = this.value(v[k], k)
      return out
    }
    return String(v)
  }
  // 长令牌型字符串（出现在 Intro/Remark 等自由文本里时逐个替换）
  text(s) {
    if (typeof s !== 'string') return s
    return this.dynInText(s.replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi, m => this.dyn(m)))
      .replace(/\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?/g, '<TIME>')
  }
}

// HTTP 结果归一：只比 状态码 / content-type 类别 / 业务体。
// Cookie、Set-Cookie、Date、ETag 等易变头不进比较面（登录成功由 body 字段证明）。
export function normalizeHttp(normalizer, result) {
  const headers = result.headers ?? {}
  return {
    status: result.status,
    contentType: String(headers['content-type'] ?? '').split(';')[0].trim(),
    body: result.body instanceof Uint8Array || Buffer.isBuffer(result.body)
      ? { bytes: result.body.length, sha256: createHash('sha256').update(result.body).digest('hex') }
      : normalizer.value(result.body),
  }
}

// XLSX 语义摘要：只比 工作表名 + 冻结窗格 + 自动筛选 + 单元格(坐标,类型,值)。
// 不比主题/XML 元数据/样式排布/sharedStrings 去重计数——Go 侧用标准库手写 OOXML
// 与 rust_xlsxwriter 的包结构必然不同，契约是单元格语义而非字节。
export function xlsxDigest(buffer) {
  const entries = new Map(unzipEntries(buffer).map(([n, d]) => [n.replace(/^\//, ''), d]))
  const dec = name => entries.has(name) ? new TextDecoder('utf-8', { fatal: true }).decode(entries.get(name)) : null
  const xmlUnescape = s => s.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"')
    .replace(/&apos;/g, "'").replace(/&#x([0-9a-f]+);/gi, (m, h) => String.fromCodePoint(parseInt(h, 16)))
    .replace(/&#(\d+);/g, (m, d) => String.fromCodePoint(Number(d))).replace(/&amp;/g, '&')
  const sharedText = dec('xl/sharedStrings.xml')
  const shared = sharedText
    ? [...sharedText.matchAll(/<si>(.*?)<\/si>/gs)].map(m => xmlUnescape([...m[1].matchAll(/<t[^>]*>(.*?)<\/t>/gs)].map(t => t[1]).join('')))
    : []
  const workbook = dec('xl/workbook.xml') ?? ''
  const relsText = dec('xl/_rels/workbook.xml.rels') ?? ''
  const rels = new Map([...relsText.matchAll(/<Relationship\b[^>]*>/g)].map(m => {
    const id = /Id="([^"]*)"/.exec(m[0])?.[1]; const target = /Target="([^"]*)"/.exec(m[0])?.[1]
    return [id, target]
  }))
  const sheets = []
  for (const m of workbook.matchAll(/<sheet\b[^>]*>/g)) {
    const name = xmlUnescape(/name="([^"]*)"/.exec(m[0])?.[1] ?? '')
    const rid = /r:id="([^"]*)"/.exec(m[0])?.[1]
    let target = rels.get(rid) ?? 'worksheets/sheet1.xml'
    target = target.startsWith('/') ? target.slice(1) : ('xl/' + target.replace(/^\.\//, ''))
    if (!entries.has(target) && entries.has(target.replace('xl/xl/', 'xl/'))) target = target.replace('xl/xl/', 'xl/')
    const text = dec(target) ?? ''
    const pane = /<pane\b([^>]*)\/>/.exec(text)?.[1] ?? ''
    const frozen = /state="frozen"/.test(pane)
      ? [(/xSplit="([^"]*)"/.exec(pane)?.[1] ?? ''), (/ySplit="([^"]*)"/.exec(pane)?.[1] ?? ''), (/topLeftCell="([^"]*)"/.exec(pane)?.[1] ?? '')].join('|')
      : null
    const filter = /<autoFilter\b[^>]*ref="([^"]*)"/.exec(text)?.[1] ?? null
    const cells = []
    let rowIdx = 0
    for (const rm of text.matchAll(/<row\b([^>]*)>(.*?)<\/row>/gs)) {
      rowIdx++
      const rowNum = /r="(\d+)"/.exec(rm[1])?.[1] ?? String(rowIdx)
      let col = 0
      for (const cm of rm[2].matchAll(/<c\b([^>]*?)(?:\/>|>(.*?)<\/c>)/gs)) {
        col++
        const attrs = cm[1], inner = cm[2] ?? ''
        const coord = /r="([A-Z]+)(\d+)"/.exec(attrs)
        const coordStr = coord ? coord[0].slice(2) : (colLetter(col) + rowNum)
        const t = /t="([^"]*)"/.exec(attrs)?.[1] ?? 'n'
        const f = /<f[^>]*>(.*?)<\/f>/.exec(inner)?.[1]
        const vText = /<v>(.*?)<\/v>/.exec(inner)?.[1]
        const isText = [...inner.matchAll(/<t[^>]*>(.*?)<\/t>/gs)].map(x => x[1]).join('')
        let type, value
        if (t === 's') { type = 's'; value = normalizeText(shared[Number(vText)] ?? '') }
        else if (t === 'inlineStr') { type = 's'; value = normalizeText(xmlUnescape(isText)) }
        else if (t === 'str') { type = 's'; value = normalizeText(xmlUnescape(vText ?? '')) }
        else if (t === 'b') { type = 'b'; value = vText === '1' ? 'true' : 'false' }
        else if (t === 'e') { type = 'e'; value = vText ?? '' }
        else { type = 'n'; value = /^-?\d+$/.test(vText ?? '') ? String(Number(vText)) : String(Number(vText)) }
        cells.push([coordStr, type, value, ...(f !== undefined ? ['f=' + normalizeText(xmlUnescape(f))] : [])])
      }
    }
    cells.sort((a, b2) => coordKey(a[0]) - coordKey(b2[0]))
    sheets.push({ name, frozen, filter, cells })
  }
  return sheets
}
function colLetter(n) { let s = ''; while (n > 0) { n--; s = String.fromCharCode(65 + (n % 26)) + s; n = Math.floor(n / 26) } return s }
function coordKey(c) { const m = /^([A-Z]+)(\d+)$/.exec(c); if (!m) return 0; let col = 0; for (const ch of m[1]) col = col * 26 + (ch.charCodeAt(0) - 64); return Number(m[2]) * 10000 + col }

export function normalizeText(s) {
  return s
    .replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi, '<UUID>')
    .replace(/\b(?:SO|MIRROR|HEAD)(?:-[A-Z]+)?-\d{6,}-\d{3,}\b/g, '<ORDNO>')
    .replace(/\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?/g, '<TIME>')
    .replace(/\b\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(\.\d+)?\b/g, '<TIME>')
    .replace(/<dcterms:created[^>]*>[^<]*<\/[^>]+>/g, '<dcterms:created><TIME></dcterms:created>')
    .replace(/<dcterms:modified[^>]*>[^<]*<\/[^>]+>/g, '<dcterms:modified><TIME></dcterms:modified>')
}

// 极简 ZIP 读取（service 侧导出的 xlsx 为当前环境常规 ZIP；不依赖系统 unzip/python）。
function unzipEntries(buffer) {
  const buf = Buffer.isBuffer(buffer) ? buffer : Buffer.from(buffer)
  let eocd = -1
  for (let i = buf.length - 22; i >= 0; i--) {
    if (buf.readUInt32LE(i) === 0x06054b50) { eocd = i; break }
  }
  if (eocd < 0) throw new Error('不是 ZIP 文件')
  const count = buf.readUInt16LE(eocd + 10)
  let off = buf.readUInt32LE(eocd + 16)
  const out = []
  for (let n = 0; n < count; n++) {
    if (buf.readUInt32LE(off) !== 0x02014b50) break
    const method = buf.readUInt16LE(off + 10)
    const csize = buf.readUInt32LE(off + 20)
    const nameLen = buf.readUInt16LE(off + 28)
    const extraLen = buf.readUInt16LE(off + 30)
    const commentLen = buf.readUInt16LE(off + 32)
    const localOff = buf.readUInt32LE(off + 42)
    const name = buf.subarray(off + 46, off + 46 + nameLen).toString('utf8')
    const lNameLen = buf.readUInt16LE(localOff + 26)
    const lExtraLen = buf.readUInt16LE(localOff + 28)
    const start = localOff + 30 + lNameLen + lExtraLen
    const raw = buf.subarray(start, start + csize)
    let data = raw
    if (method === 8) {
      // 同步解压在调用处通过 node:zlib 注入，避免本文件顶层依赖差异
      data = inflateRawSync(raw)
    } else if (method !== 0) throw new Error('未知 ZIP 方法 ' + method)
    out.push([name, Buffer.from(data)])
    off += 46 + nameLen + extraLen + commentLen
  }
  return out
}
