import { Modal } from './rebate-gift-rules.jsx'

// 按需挂载原生 dialog，复用 Modal 的 Escape 关闭与触发按钮焦点恢复。
export function OrderEntryHelp({ onClose }) {
  return <Modal title="开单说明" onClose={onClose} className="order-entry-help"
    footer={<button type="button" className="button primary" onClick={onClose}>知道了</button>}>
    <p>选择客户后添加商品，在添加商品弹窗中填写单位、数量与单价，并预览合同明细。</p>
    <p>价格与搭赠按当前内容实时试算；试算失败时，请处理对应商品提示或点击“重新试算”。选择本单票据类型及税率后才能提交。</p>
    <p>合同金额为商品应收金额，已扣除整单优惠与手工调整，不含运费参考。</p>
    <p>返利、搭赠与规则运费均按商品主单位精确换算计算（如 20 包一件，10 包按半件计费）。员工仍可在普通行按当前销售单位手填运费，填 0 免运费，清空或换单位恢复规则；系统费率不会回填为手填值。同一商品跨仓库或库位合量触发搭赠且出库归属不唯一时，请在自动赠品行明确选择仓库、库位或出库方式（至少填写一项）。运费合计写入智邦合同“运费参考”，不计入合同金额。</p>
    <p>单价与搭赠只在添加商品弹窗里设置；要改价请移除该行后重新添加。手工调整的影响行数和审批原因仍显示在结算区。</p>
    <p>开单日期使用北京时间当日；部门、销售人员和业务类型可在“更多信息”中调整。</p>
  </Modal>
}
