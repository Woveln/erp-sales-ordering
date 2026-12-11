import { useId, useState } from 'react'
import { Modal } from './rebate-gift-rules.jsx'

const assets = typeof __MANUAL_ASSETS__ === 'undefined' ? {} : __MANUAL_ASSETS__
// 图片地址只取自构建期的内容指纹映射；缺失时返回 null，由页面给出可读占位，
// 不猜测可能 404 的裸路径。
export const manualImageSource = stem => assets[stem] ?? null

const missingImageText = '示意图暂不可用，按上方文字步骤操作即可。'

const images = {
  entry: { stem: 'gift-split-01-entry', alt: '优惠与规则页的「按客户配置」与「通用规则 → 通用商品搭赠」入口', width: 1440, height: 900 },
  config: { stem: 'gift-split-02-config', alt: '联合配置页档位勾选拆分赠品行，两段各填 1 件并分别选择赠送和促销', width: 1440, height: 1160 },
  saved: { stem: 'gift-split-03-saved', alt: '按客户配置总览或通用商品搭赠列表显示买 10 送 2 档位及含拆分标识', width: 1440, height: 900 },
  order: { stem: 'gift-split-04-order', alt: '开单商品明细自动带出赠送和促销两行赠品，合同金额只含销售商品', width: 1440, height: 900 },
  detail: { stem: 'gift-split-05-detail', alt: '订单详情显示合同已核对，两行赠品各自保留业务类型、备注与赠送政策', width: 1440, height: 900 },
}

const orderStep = {
  title: '开单自动带出两行赠品',
  text: '在「开销售单」选好客户，添加正常销售商品并达到门槛，例如本例「买 10 送 2」：赠品实际行数按配置的拆分段数和命中规则生成，本例 2 行分别显示「赠送」与「促销」，均为 0 元且不计入合同金额与返利；核对无误后点击提交。',
  image: images.order,
}
const detailStep = {
  title: '查看订单详情与核对状态',
  text: '点击「开单并生成智邦合同」提交（或经审核通过）后，在订单详情可查看合同已核对状态，两行赠品分别记录各自业务类型、备注与赠送政策。',
  image: images.detail,
}

// 新专题追加一项，并为相应账号提供内容；未提供的角色不会出现在专题列表中。
export const MANUAL_TOPICS = [
  {
    id: 'gift-split',
    audiences: {
      manager: {
        title: '搭赠档位拆分赠品行',
        intro: '支持把单档搭赠（如「买 10 送 2」）按数量拆成多行赠品，分别指定业务类型（如 1 件「赠送」+ 1 件「促销」）。',
        steps: [
          {
            title: '进入优惠与规则',
            text: '左侧点击「优惠与规则」。客户专属规则：在「按客户配置」选客户，点「选择商品配置」选销售商品，再到下方搭赠区点「添加搭赠规则」或编辑已有档位；所有客户通用规则：切到「通用规则 → 通用商品搭赠」，点新增或编辑。两个范围不要混用。',
            image: images.entry,
          },
          {
            title: '勾选「拆分赠品行」并设置各段',
            text: '在档位右上角勾选「拆分赠品行」，按需添加 2–10 段，填写数量和业务类型。例如买 10 送 2，拆为段 1「1 件赠送」+ 段 2「1 件促销」。各段数量合计须等于每档赠送数量，确认后保存。',
            image: images.config,
          },
          {
            title: '确认「含拆分」标识',
            text: '保存后，「按客户配置」总览与「通用规则 → 通用商品搭赠」列表都会显示档位与「含拆分」徽标，便于区分普通单行规则与拆行规则。',
            image: images.saved,
          },
          orderStep,
          detailStep,
        ],
        tips: [
          { title: '选项同步', text: '业务类型下拉实时取自智邦配置；暂时加载失败可点「重试」。历史选用的类型已停用时，可先停用规则保存，或更换有效类型后再启用。' },
          { title: '维护入口', text: '已有拆分规则的客户或商品，请统一在「优惠与规则」对应范围编辑；旧单条入口和 CSV 只会在命中同一拆分坐标时拦截并提示，普通未拆分规则仍可照常导入。' },
          { title: '恢复单行', text: '取消勾选「拆分赠品行」并保存，即可恢复普通单行搭赠。' },
        ],
      },
      staff: {
        title: '搭赠拆分赠品行（开单查看）',
        intro: '管理员在搭赠规则中开启拆行后，开单达到门槛时，系统会自动按段生成多行赠品。',
        steps: [
          { ...orderStep, title: '开单查看自动拆出的赠品行' },
          { ...detailStep, title: '订单详情核对每行赠品与合同状态' },
        ],
      },
    },
  },
  {
    id: 'customer-guide',
    audiences: {
      customer: {
        title: '客户自助使用说明',
        intro: '从选购商品到查看进度，两步了解日常订货。',
        steps: [
          { title: '选择商品并提交订单', text: '在「商品订购」选择商品与数量，核对信息后提交订单。' },
          { title: '查看订单进度与商品明细', text: '在「我的订单」随时查看订单进度与商品明细。' },
        ],
        contact: '如有价格或订单疑问，请联系对应业务员。',
      },
    },
  },
]

export function manualAudience(identity = {}) {
  if (!identity?.staff) return 'customer'
  return identity.can_manage_rules ? 'manager' : 'staff'
}

export function manualTopicsFor(identity) {
  const audience = manualAudience(identity)
  return MANUAL_TOPICS.flatMap(topic => topic.audiences[audience]
    ? [{ id: topic.id, ...topic.audiences[audience] }] : [])
}

export function HelpManual({ identity }) {
  // 账号权限变化时重建专题状态，避免先前打开的大图留在另一类账号的页面上。
  return <ManualLibrary key={manualAudience(identity)} topics={manualTopicsFor(identity)} />
}

function ManualLibrary({ topics }) {
  const id = useId()
  const [selectedId, setSelectedId] = useState(topics[0]?.id)
  const [previewStem, setPreviewStem] = useState(null)
  const topic = topics.find(item => item.id === selectedId) ?? topics[0]
  const preview = topic?.steps.find(step => step.image?.stem === previewStem)
  const closePreview = () => setPreviewStem(null)
  if (!topic) return null

  return <div className="help-manual">
    <section className="card manual-topics">
      <h2>专题手册</h2>
      <div className="manual-topic-options" role="group" aria-label="选择专题手册">
        {topics.map(item => <button type="button" className="manual-topic-button" key={item.id}
          aria-pressed={item.id === topic.id} aria-controls={id + '-content'}
          onClick={() => { setSelectedId(item.id); closePreview() }}>
          <span>{item.title}</span><span className="manual-topic-count">{item.steps.length} 步</span>
        </button>)}
      </div>
    </section>

    <article className="manual-article" id={id + '-content'}>
      <header className="manual-intro">
        <h2>{topic.title}</h2>
        <p>{topic.intro}</p>
      </header>
      <ol className="manual-steps" role="list">
        {topic.steps.map((step, index) => <li className="card manual-step" key={step.title}>
          <div className="manual-step-copy">
            <h3><span className="manual-step-number">步骤 {index + 1}</span><span aria-hidden="true"> · </span>{step.title}</h3>
            <p>{step.text}</p>
          </div>
          {step.image && <ManualFigure image={step.image} eager={index === 0}
            onPreview={() => setPreviewStem(step.image.stem)} />}
        </li>)}
      </ol>
      {topic.tips && <section className="manual-tips">
        <h3>实用提示</h3>
        <ul className="manual-tip-list" role="list">
          {topic.tips.map(tip => <li className="card manual-tip" key={tip.title}>
            <h4>{tip.title}</h4><p>{tip.text}</p>
          </li>)}
        </ul>
      </section>}
      {topic.contact && <p className="card manual-contact">{topic.contact}</p>}
    </article>

    {preview && <ManualImagePreview step={preview} onClose={closePreview} />}
  </div>
}

// 列表与预览共用同一份地址解析：没有映射时只给占位，不产出坏链。
function ManualFigure({ image, eager, onPreview }) {
  const src = manualImageSource(image.stem)
  return <figure className="manual-figure">{src
    ? <button type="button" className="manual-image-button" aria-haspopup="dialog"
        aria-label={'查看大图：' + image.alt} onClick={onPreview}>
        <img src={src} alt={image.alt} width={image.width} height={image.height}
          loading={eager ? 'eager' : 'lazy'} decoding="async" />
        <span className="manual-image-hint">点击查看大图</span>
      </button>
    : <p className="manual-image-missing" role="note">{missingImageText}</p>}</figure>
}

export function ManualImagePreview({ step, onClose }) {
  const src = manualImageSource(step.image.stem)
  return <Modal title={step.title} description="可滚动查看完整画面，按 Esc 或点击关闭按钮返回。"
    className="manual-preview" onClose={onClose}
    footer={<button type="button" className="button secondary" onClick={onClose}>返回手册</button>}>
    <div className="manual-preview-scroll" tabIndex={0} role="region" aria-label="大图内容，可滚动查看">
      {src
        ? <img src={src} alt={step.image.alt} width={step.image.width}
            height={step.image.height} className="manual-preview-image" />
        : <p className="manual-image-missing" role="note">{missingImageText}</p>}
    </div>
  </Modal>
}
