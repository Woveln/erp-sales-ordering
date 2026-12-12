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
          text: '打开「优惠与规则」，在「按客户配置」选客户，用「添加或定位商品」找到商品。同一商品可按「件」「包」等销售单位分行。点商品的「展开详情」，进入「搭赠」分区添加或编辑档位。面向所有客户时，从「通用规则」的商品搭赠区新增或编辑。',
          image: { stem: 'gift-split-01-entry', gate: 'rules-admin-image', alt: '禾川商贸的荞麦窝窝头按件、包分行，展开区显示本商品共用运费、备注和规则来源。', width: 1440, height: 900 } },
        { key: 'config', gate: 'manage-rules', title: '勾选「拆分赠品行」并设置各段',
          text: '为档位选择购买单位和赠品单位，再勾选「拆分赠品行」。添加 2–10 段并填正整数数量，合计须等于本档赠送数量。图中买 3 件送 2 包，拆为 1 包赠送与 1 包促销。客户专属规则点「保存本商品」，通用规则点「保存所有客户商品搭赠」。',
          image: { stem: 'gift-split-02-config', gate: 'rules-admin-image', alt: '买 3 件送 2 包的档位已勾选拆分赠品行，段 1 为 1 包赠送，段 2 为 1 包促销。', width: 1440, height: 1160 } },
        { key: 'saved', gate: 'manage-rules', title: '确认「含拆分」标识',
          text: '看到「设置已保存」后，核对同一商品组内对应购买单位行的搭赠摘要。图中「件」行显示「含拆分」。有启停或有效期设置时，可从「查看搭赠详情」核对各段数量与业务类型。已提交的订单仍使用当时保存的明细。',
          image: { stem: 'gift-split-03-saved', gate: 'rules-admin-image', alt: '保存后荞麦窝窝头的件行标为含拆分，包行显示买 2 包送 3 件，共用备注保留已保存的说明。', width: 1440, height: 900 } },
        order, detail,
      ],
      tips: [
        { title: '选项同步', text: '业务类型选项读取失败时点击「重试」。旧值已停用时，可先停用规则保存，或更换有效类型后再启用。' },
        { title: '维护入口', text: '在「优惠与规则」页头点「批量导入」，首选「下载 Excel 模板」，在「导入表」按购买单位和门槛更新普通档位。原 CSV 仍可使用。文件命中已有拆分的档位时，预检会提示到对应配置维护。未涉及的旧档位保留。' },
        { title: '恢复单行', text: '取消勾选「拆分赠品行」并保存，恢复普通单行搭赠。' },
        ...submitTips,
      ],
    },
    { key: 'sales', title: '搭赠拆分赠品行（开单查看）', intro: '达到已配置的搭赠门槛后，查看系统生成的多行赠品。', steps: [order, detail], tips: submitTips },
    { key: 'orders', title: '搭赠拆分赠品行（订单查看）', intro: '从订单快照逐行查看已经保存的赠品结果。', steps: [detail] },
  ],
}
