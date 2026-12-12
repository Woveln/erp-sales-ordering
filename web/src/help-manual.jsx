import { useEffect, useId, useRef, useState } from 'react'
import { Modal } from './rebate-gift-rules.jsx'
import { manualGroupsFor, manualIdentityKey, resolveManualTopic } from './manual/index.js'
import { createManualLoader, manualImageFromCatalog, manualMayLoad, narrowManualCatalog } from './manual/client.js'
export { MANUAL_TOPICS, manualAudience, manualTopicsFor } from './manual/index.js'

export const manualImageSource = (stem, catalog) => manualImageFromCatalog(catalog, stem)
const missingImageText = '示意图暂不可用，按上方文字步骤操作即可。'
const emptyCatalog = { topics: [], images: {} }

export function HelpManual({ identity, sessionEpoch = '', initialTopicId = null, request }) {
  return <ManualRequest key={manualIdentityKey(identity, sessionEpoch)} identity={identity} sessionEpoch={sessionEpoch}
    initialTopicId={initialTopicId} request={request} />
}

function ManualContact() {
  return <section className="card manual-contact"><h2>使用帮助</h2>
    <p>当前没有可显示的内容。如需帮助，请联系对应业务员。</p></section>
}

function ManualRequest({ identity, sessionEpoch, initialTopicId, request }) {
  const [resource, setResource] = useState({ phase: 'loading', catalog: null, error: '' })
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const loader = createManualLoader({ request, onChange: setResource })
    void loader.load(identity, sessionEpoch)
    return () => loader.dispose()
  }, [request, attempt])
  if (!manualMayLoad(identity)) return <ManualContact />
  if (resource.phase === 'error') return <section className="card manual-contact"><h2>使用帮助</h2>
    <p role="alert">{resource.error}</p><button type="button" className="button secondary"
      onClick={() => setAttempt(value => value + 1)}>重新加载</button></section>
  if (resource.phase !== 'ready') return <section className="card manual-contact" aria-busy="true"><h2>使用帮助</h2>
    <p role="status">正在加载使用说明…</p></section>
  return <ManualContent identity={identity} initialTopicId={initialTopicId} catalog={resource.catalog} />
}

export function ManualContent({ identity, initialTopicId, catalog = emptyCatalog }) {
  const id = useId()
  const safeCatalog = narrowManualCatalog(identity, catalog)
  const topics = safeCatalog.topics
  const groups = manualGroupsFor(identity, topics)
  const [selectedId, setSelectedId] = useState(initialTopicId)
  const [directoryOpen, setDirectoryOpen] = useState(false)
  const [previewStem, setPreviewStem] = useState(null)
  const article = useRef(null)
  const heading = useRef(null)
  const moved = useRef(false)
  const topic = resolveManualTopic(selectedId, topics, identity)
  const preview = topic?.steps.find(step => step.image?.stem === previewStem)
  useEffect(() => {
    if (!moved.current) return
    article.current?.scrollTo({ top: 0 })
    heading.current?.scrollIntoView({ block: 'start' })
    heading.current?.focus({ preventScroll: true })
    moved.current = false
  }, [selectedId])
  if (!topic) return <ManualContact />
  function selectTopic(next) {
    setPreviewStem(null)
    setDirectoryOpen(false)
    moved.current = true
    if (next === selectedId) { heading.current?.focus(); moved.current = false }
    setSelectedId(next)
  }
  return <div className="help-manual">
    <section className="card manual-topics">
      <h2 className="manual-directory-title">专题手册</h2>
      <button type="button" className="manual-directory-toggle" aria-expanded={directoryOpen}
        aria-controls={id + '-directory'} onClick={() => setDirectoryOpen(value => !value)}>
        <span>专题目录</span><span>{topic.title}</span><span aria-hidden="true">{directoryOpen ? '−' : '+'}</span>
      </button>
      <nav id={id + '-directory'} className={'manual-directory' + (directoryOpen ? ' is-open' : '')} aria-label="专题手册">
        {groups.map(group => <section className="manual-topic-group" key={group.key}>
          {groups.length > 1 && <h3>{group.title}</h3>}
          <div className="manual-topic-options" role="group" aria-label={group.title}>
            {group.topics.map(item => <button type="button" className="manual-topic-button" key={item.id}
              aria-pressed={item.id === topic.id} aria-controls={id + '-content'} onClick={() => selectTopic(item.id)}>
              <span>{item.title}</span><span className="manual-topic-count">{item.steps.length} 步</span>
            </button>)}
          </div>
        </section>)}
      </nav>
    </section>

    <article className="manual-article" id={id + '-content'} ref={article}>
      <header className="manual-intro">
        <h2 ref={heading} tabIndex={-1}>{topic.title}</h2><p>{topic.intro}</p>
      </header>
      <ol className="manual-steps" role="list">
        {topic.steps.map((step, index) => <li className="card manual-step" key={step.key}>
          <div className="manual-step-copy">
            <h3><span className="manual-step-number">步骤 {index + 1}</span><span aria-hidden="true"> · </span>{step.title}</h3>
            <p>{step.text}</p>
          </div>
          {step.image && <ManualFigure key={step.image.stem} image={step.image} catalog={safeCatalog}
            eager={index === topic.steps.findIndex(item => item.image)} onPreview={() => setPreviewStem(step.image.stem)} />}
        </li>)}
      </ol>
      {topic.tips?.length > 0 && <section className="manual-tips">
        <h3>实用提示</h3><ul className="manual-tip-list" role="list">
          {topic.tips.map(tip => <li className="card manual-tip" key={tip.title}><h4>{tip.title}</h4><p>{tip.text}</p></li>)}
        </ul>
      </section>}
      {topic.contact && <p className="card manual-contact">{topic.contact}</p>}
      <p className="manual-session-note">使用右上角的「退出登录」结束使用；登录状态失效后，请重新登录。如需帮助，请联系对应业务员。</p>
    </article>
    {preview && <ManualImagePreview key={preview.image.stem} step={preview} catalog={safeCatalog} onClose={() => setPreviewStem(null)} />}
  </div>
}

function ManualFigure({ image, catalog, eager, onPreview }) {
  const src = manualImageSource(image.stem, catalog)
  const [failed, setFailed] = useState(false)
  return <figure className="manual-figure">{src && !failed
    ? <button type="button" className="manual-image-button" aria-haspopup="dialog"
        aria-label={'点击查看大图：' + image.alt} onClick={onPreview}>
        <img src={src} alt={image.alt} width={image.width} height={image.height}
          loading={eager ? 'eager' : 'lazy'} decoding="async" onError={() => setFailed(true)} />
        <span className="manual-image-hint">点击查看大图</span>
      </button>
    : <p className="manual-image-missing" role="note">{missingImageText}</p>}</figure>
}

export function ManualImagePreview({ step, catalog, onClose }) {
  const [original, setOriginal] = useState(false)
  const [failed, setFailed] = useState(false)
  const src = manualImageSource(step.image.stem, catalog)
  return <Modal title={step.title} description="可滚动查看完整画面，按 Esc 或点击关闭按钮返回。"
    className="manual-preview" onClose={onClose}
    footer={<><button type="button" className="button secondary" aria-pressed={!original}
      onClick={() => setOriginal(false)}>适合宽度</button>
      <button type="button" className="button secondary" aria-pressed={original}
        onClick={() => setOriginal(true)}>原始尺寸</button>
      <button type="button" className="button secondary" onClick={onClose}>返回手册</button></>}>
    <div className="manual-preview-scroll" tabIndex={0} role="region" aria-label="大图内容，可滚动查看">
      {src && !failed ? <img src={src} alt={step.image.alt} width={step.image.width} height={step.image.height}
        className={'manual-preview-image' + (original ? ' is-original' : '')} onError={() => setFailed(true)} />
        : <p className="manual-image-missing" role="note">{missingImageText}</p>}
    </div>
  </Modal>
}
