const order = {
  key: 'order', gate: 'open-order', title: '开单查看自动拆出的赠品行',
  text: '在「开销售单」选择客户，添加正常销售商品并达到门槛。本例买 10 送 2，生成 1 件「赠送」与 1 件「促销」；两行都是规则赠品，均为 0 元，不计入商品应收与返利。核对数量与结算后，再按页面提供的提交入口操作。',
  image: { stem: 'gift-split-04-order', alt: '普通员工试算：10件正常销售、两条各1件的搭赠，业务类型分别为赠送与促销，物流公司禾途配送，商品应收1000元、返利20元、运费参考22元。', width: 1440, height: 900 },
}
const detail = {
  key: 'detail', title: '订单详情核对每行赠品与合同状态',
  text: '打开订单详情，逐行查看数量、业务类型、备注与赠送政策。已提交订单以保存的快照为准；合同结果不明确时先核对原单，不重复开单。',
  image: { stem: 'gift-split-05-detail', gate: 'open-order', alt: '同一笔订单SO-20261212-0004已审核、智邦合同2已核对，两条搭赠各1件、单价0元，分别保留赠送和促销类型，物流公司禾途配送。', width: 1440, height: 900 },
}
const submitTips = [
  { title: '提交新订单', gate: 'submit-contract', text: '核对本人的新单后，点「开单并生成智邦合同」。结果不明确时先核对原单，不重复开单。' },
  { title: '提交新订单', gate: 'submit-review', text: '核对本人的新单后，点「提交审核」。后续在订单详情查看处理结果，不重复开单。' },
]
export default {
  id: 'gift-split',
  variants: [
    {
      key: 'rules', title: '搭赠档位拆分赠品行',
      intro: '把一档搭赠按数量拆成多行赠品，每段分别保留数量与业务类型。',
      steps: [
        { key: 'entry', gate: 'manage-rules', title: '进入优惠与规则',
          text: '打开「优惠与规则」，在「按客户配置」选客户并定位商品，每商品一行且按商品主单位生效。点「展开详情」进入「搭赠」分区维护档位；面向所有客户时在「通用规则」维护。',
          image: { stem: 'gift-split-01-entry', gate: 'rules-admin-image', alt: '按客户配置商品列表展示主单位策略入口与共用备注。', width: 1440, height: 900 } },
        { key: 'config', gate: 'manage-rules', title: '设置赠品段明细',
          text: '按商品主单位填买量。单段「赠送」按原单行处理，其他业务类型保留单行；多段各填正整数数量与业务类型，数量总和派生赠送量。客户专属规则点「保存本商品」，通用规则点「保存所有客户商品搭赠」。',
          image: { stem: 'gift-split-02-config', gate: 'rules-admin-image', alt: '搭赠档位编辑两段赠品明细，分别填写数量、赠送与促销业务类型。', width: 1440, height: 1160 } },
        { key: 'saved', gate: 'manage-rules', title: '确认「含拆分」标识',
          text: '看到「设置已保存」后，核对商品行的搭赠摘要显示「含拆分」。展开详情可核对各段数量与业务类型，已提交订单保留当时快照。',
          image: { stem: 'gift-split-03-saved', gate: 'rules-admin-image', alt: '保存后商品搭赠摘要标为含拆分并保留商品备注。', width: 1440, height: 900 } },
        order, detail,
      ],
      tips: [
        { title: '选项同步', text: '业务类型选项读取失败时点击「重试」。旧值已停用时，可先停用规则保存，或更换有效类型后再启用。' },
        { title: '维护入口', text: '在「优惠与规则」页头点「批量导入」下载 44 列模板，在 Y 至 AR 列维护拆分段；单段表示原单行，多段按业务类型分别生成赠品行。空白拆分列不清除已有多段拆分，命中受保护拆分按提示在规则页维护。未涉及的旧档位保留。' },
        { title: '保留原单行搭赠', text: '保留一个「赠送」段即可恢复原单行搭赠。' },
        ...submitTips,
      ],
    },
    { key: 'sales', title: '搭赠拆分赠品行（开单查看）', intro: '达到已配置的搭赠门槛后，查看系统生成的多行赠品。', steps: [order, detail], tips: submitTips },
    { key: 'orders', title: '搭赠拆分赠品行（订单查看）', intro: '从订单快照逐行查看已经保存的赠品结果。', steps: [detail] },
  ],
}
