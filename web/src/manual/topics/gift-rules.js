export default {
  id: 'gift-rules',
  variants: [{
    key: 'default', title: '搭赠规则',
    intro: '按客户或面向所有客户设置商品搭赠，按门槛生成赠品。',
    steps: [
      {
        key: 'customer', gate: 'manage-rules', title: '设置客户专属搭赠',
        text: '在「优惠与规则 → 按客户配置」选择客户，点「选择商品配置」并选择销售商品。在「客户商品搭赠」填写买入门槛、赠品和双方单位；选择「每满门槛赠一次」时，可限制单订单最多触发次数。点「保存设置」，本次返利、搭赠与运费改动一并保存。',
        image: { stem: 'gift-rules-01-customer', gate: 'rules-admin-image', alt: '客户专属档位：每满10件送2件山禾脆饼，单订单最多触发3次。', width: 1440, height: 900 },
      },
      {
        key: 'general', gate: 'manage-rules', title: '设置通用商品搭赠',
        text: '在「通用规则」找到「面向所有客户的商品搭赠」，新增或编辑销售商品的档位。填写有效期并勾选「启用规则」，点「保存所有客户商品搭赠」。同一规则多档同时达标时，只取买入门槛最高的一档。',
        image: { stem: 'gift-rules-02-general', gate: 'rules-admin-image', alt: '通用搭赠编辑中的两档：买5件送1件青谷米酥，买10件送3件。', width: 1440, height: 900 },
      },
      {
        key: 'block', gate: 'manage-rules', title: '关闭指定客户商品的自动搭赠',
        text: '在客户与指定商品的配置中选择「不自动搭赠」，保持规则启用并保存。该约定生效时，关闭这个客户购买此商品的自动搭赠；停用、删除或超出有效期后，通用档位恢复适用。',
        image: { stem: 'gift-rules-03-block', gate: 'rules-admin-image', alt: '客户商品搭赠已选「不自动搭赠」并启用，保存结果显示在下方。', width: 1440, height: 900 },
      },
    ],
    tips: [
      { title: '分别命中，可叠加', text: '客户专属与通用搭赠分别判断，可同时生成赠品。客户档位未达门槛时，通用档位仍可生效；只有生效中的「不自动搭赠」会阻断。' },
      { title: '按单位判断', text: '购买单位只匹配对应销售行的数量，赠品按所选赠品单位生成，不做单位换算。同品和异品搭赠均可配置。' },
      { title: '停用与期限', text: '取消「启用规则」会保留设置但退出计算；有效期首尾两天均包含。只有正常销售行参与自动搭赠，提交后的订单保留当时的快照。' },
    ],
  }],
}
