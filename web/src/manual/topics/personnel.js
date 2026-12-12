export default {
  id: 'personnel',
  variants: [{
    key: 'default',
    title: '人员与账号',
    intro: '在「系统管理 → 人员管理」添加人员、绑定客户并维护登录账号。',
    steps: [
      {
        key: 'role',
        title: '添加管理员或审核人员',
        text: '在「添加人员」选择「管理员成员」或「审核 / 财务」，填入与智邦一致的登录账号，点击对应添加按钮；保存后，账号会出现在列表中。销售员工直接使用智邦账号，无需重复添加。',
        gate: 'manage-personnel',
        image: {
          stem: 'personnel-01-role',
          alt: '添加人员选择审核 / 财务，智邦登录账号填写周宁',
          width: 1440,
          height: 900,
          gate: 'rules-maintenance-image',
        },
      },
      {
        key: 'bind',
        title: '绑定客户订货账号',
        text: '选择「客户订货账号」，填写登录账号并选中要绑定的客户，例如「青谷门店」。设置 8 到 128 位登录密码后点击「添加客户账号」；列表会记录绑定客户，客户只查看本客户的订单。',
        gate: 'manage-personnel',
        image: {
          stem: 'personnel-02-bind',
          alt: '客户订货账号已绑定青谷门店，登录密码栏留空',
          width: 1440,
          height: 900,
          gate: 'rules-maintenance-image',
        },
      },
      {
        key: 'list',
        title: '筛选并核对账号',
        text: '在「搜索账号」输入账号、客户名称或添加人，或点击角色筛选；账号列表随即缩小范围，可核对角色、绑定客户和添加时间。搜索只过滤当前账号列表，不检索智邦档案。',
        gate: 'manage-personnel',
        image: {
          stem: 'personnel-03-list',
          alt: '客户账号筛选显示青谷门店账号及重置密码、删除入口',
          width: 1440,
          height: 900,
          gate: 'rules-maintenance-image',
        },
      },
      {
        key: 'reset',
        title: '重置客户登录密码',
        text: '仅客户账号提供「重置密码」。点击后填写两次相同的新密码，再点击「保存新密码」；新密码立即生效，旧密码随即失效。客户忘记密码时由管理员处理，不需要重新创建账号。',
        gate: 'manage-personnel',
      },
      {
        key: 'delete',
        title: '删除不再使用的账号',
        text: '在对应账号行点击「删除」，核对账号和角色后确认；删除后该账号现有登录会话立即失效，操作不可撤销。内置 admin 和当前登录账号不能删除，内置 admin 也不在此重置密码。',
        gate: 'manage-personnel',
      },
    ],
    tips: [
      {
        title: '按职责分配角色',
        text: '管理员可维护人员、规则和设置；审核 / 财务可查看全公司订单、审核并查看返利报表；销售员工按本人权限开单和查单；客户账号仅绑定一个客户。不要为查单或审核直接授予管理员角色。',
      },
      {
        title: '保护登录信息',
        text: '通过约定的安全方式交付客户登录信息，不在订单备注或截图中保存密码。账号添加后立即生效，交付前先核对角色与绑定客户。',
      },
    ],
  }],
}
