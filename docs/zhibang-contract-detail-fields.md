# 智邦合同明细字段适配（第四轮）

本文记录原点销售开单对智邦合同**明细级自定义字段**的适配结论：字段清单、实测限制、配置方法与本系统的兜底策略。字段键以原点生物生产实例（`http://erp.example.invalid:8080`）实测为准；其他实例请以该实例在线 OpenAPI 帮助页（`http://<智邦主机>:<端口>/sysn/view/OpenApi/help.ashx`）实时生成的字段表为准，不要照抄本文键名。

## 明细自定义字段清单

智邦明细自定义字段的键名格式为 `sysIcusIInheritIdIidI<id>`（上传）与 `!B__SysCusmf_0_11001_<id>_0`（详情返回/配置映射），另有内置 `IsGift` 键。

| 本系统逻辑键 | 逻辑含义 | 原点实例键 | 智邦控件 | 可选值 |
| --- | --- | --- | --- | --- |
| `business_type` | 业务类型 | `!B__SysCusmf_0_11001_4102_0` | 下拉 | 正常、赠送、样品、促销、客情关系、补损、市场活动、展会样品 |
| `gift_flag` | 赠品标记 | `IsGift`（内置） | 内置 | 是、否 |
| `discount_policy` | 优惠政策 | `!B__SysCusmf_0_11001_4089_0` | 下拉 | 无、10送1、10送2、15送1、20送1 |
| `freight_unit` | 单件运费 | `!B__SysCusmf_0_11001_4090_0` | 数值 | — |
| `freight_total` | 合计运费 | `!B__SysCusmf_0_11001_4091_0` | 公式（数量×单件运费） | — |
| `rebate_unit` | 单件返利 | `!B__SysCusmf_0_11001_4092_0` | 数值 | — |
| `rebate_total` | 合计返利 | `!B__SysCusmf_0_11001_4093_0` | 公式 | — |
| `freight_pay_mode` | 运费支付方式 | `!B__SysCusmf_0_11001_4088_0` | 下拉 | 公司承担公司自付、公司承担客户代付、客户承担公司代付、客户承担客户自付（与合同头 `freight_mode`（键 `…3974_0`）一致） |
| `logistics_company` | 物流公司 | `!B__SysCusmf_0_11001_4023_0` | 文本 | 本地快照暂无数据源，映射保留但暂不写值 |
| （无映射） | 业务类型第二处 | `!B__SysCusmf_0_11001_4103_0` | 下拉 | 详情返回但网格不显示，仅核对参考 |

## 实测结论：明细级写入被 OpenAPI 静默忽略

在生产实例实测（2026-12，第四轮验收期间）：

1. `POST /webapi/v3/sale/contract/add` 报文的明细行携带 `sysIcusIInheritIdIidI4102`（业务类型）或 `IsGift` 时，接口返回 `Code 200`（成功），但随后 `contract/detail` 回查：4102 全部为空、`IsGift` 全部为「否」——**上传值被静默忽略，无任何错误提示**。
2. 用中文别名键（如「业务类型」）上传时报 `Code 500`。
3. 旧版 mobile 合同新增接口同样写不进明细自定义字段。
4. `approve`/`edit` 类接口只能审批或编辑既有字段，不能补写明细自定义字段。
5. Web 表单复刻（模拟浏览器提交）不被采纳。
6. 合同详情对 `4088–4103` 与 `IsGift` 的返回为固定空值/「否」，即使该行是零价赠品行。

结论：**当前实例明细级自定义字段实际不可写**，配置映射后写入动作本身不报错，但回查永远为空。本系统据此设计了「建议性（advisory）映射 + 回查告警」机制，不阻断开单链路。

## 配置示例

在 `ZHIBANG_CONTRACT_WRITE` 的 `detail_fields` 中配置建议性键（与严格键并列；原点实例示例，仅供现场按实际帮助页核对后使用）：

```json
{
  "detail_fields": {
    "auxiliary_unit": "AssistUnitName",
    "auxiliary_quantity": "AssistNum",
    "warehouse": "WarehouseName",
    "storage_location": "LocationName",
    "outbound_method": "DeliveryMethod",
    "points": "Points",
    "business_type": "!B__SysCusmf_0_11001_4102_0",
    "gift_flag": "IsGift",
    "discount_policy": "!B__SysCusmf_0_11001_4089_0",
    "freight_unit": "!B__SysCusmf_0_11001_4090_0",
    "freight_total": "!B__SysCusmf_0_11001_4091_0",
    "rebate_unit": "!B__SysCusmf_0_11001_4092_0",
    "rebate_total": "!B__SysCusmf_0_11001_4093_0",
    "freight_pay_mode": "!B__SysCusmf_0_11001_4088_0",
    "logistics_company": "!B__SysCusmf_0_11001_4023_0"
  }
}
```

配套可选值（不在 `detail_fields` 内，位于 `ZHIBANG_CONTRACT_WRITE` 顶层）：

- `gift_business_type_value`：赠送行写入 `business_type` 键的文本，默认「赠送」。
- `normal_business_type_value`：非赠送行写入文本，默认「正常」。
- `gift_intro_prefix`：搭赠行 `Intro` 前缀，默认「搭赠」。

注意：

- 建议性键与严格键**不得使用同一个智邦键**，同一智邦键也不得映射到两个逻辑键；保存配置时重复会被明确拒绝（错误信息指明冲突的两个逻辑键）。
- 内置默认配置（`zhibang-contract-defaults.json`）的建议性映射**留空**：原点实例明细级写不进去，默认不产生无意义的写入与告警。
- `freight_pay_mode` 写入的是订单快照的运费承担方式文本，必须与智邦实例下拉文本完全一致才能在界面上显示；不一致时智邦通常静默丢弃（见上）。

## 写入语义与回查告警

- 严格键（辅助单位、辅助数量、仓库、库位、出库方式、积分）语义不变：关联前严格核对，回查不一致**拒绝关联**。
- 建议性键（上表九个逻辑键）写入合同报文；关联前核对到「报文有值、回查为空」时**不拒绝关联**，改为在 `contract_write_notes` 表记录告警（`kind=detail_field`），订单详情与合同预览显示「智邦未回写明细字段：<名称>（<键>）」。
- 合同预览接口（`contract-preview`）同时返回 `detail_status`：每行本地口径（业务类型、数量、单价、金额、运费、返利）与每个已映射明细字段的智邦回写状态（已写入 / 未写入 / 未映射）。

## 限制与兜底

明细级字段当前写不进，可写兜底为合同头 + 备注 + 明细 Intro：

| 想表达的信息 | 实际落点 | 说明 |
| --- | --- | --- |
| 业务类型（正常/赠送） | 明细 `Intro` 前缀 + 合同头 `gift_summary`（键 `…3973_0`） | 赠品行 Intro 写「搭赠｜<政策>」（前缀可用 `gift_intro_prefix` 配置），搭赠摘要写「搭赠 N 行，数量及政策见赠品明细」 |
| 返利合计 | 合同头 `rebate_amount`（键 `…3972_0`） | 订单确认返利，元 |
| 搭赠摘要 | 合同头 `gift_summary`（键 `…3973_0`） | — |
| 运费参考 | 合同头 `freight_amount`（键 `…510_0`） | 不计入合同金额，不写原生 `Extras` |
| 运费承担方式 | 合同头 `freight_mode`（键 `…3974_0`） | 信息留痕，不改变金额口径 |
| 订单备注 | 智邦原生 `Remark` | — |
| 搭赠政策（行级） | 明细 `Intro` | 唯一可落地的行级文本通道 |

本系统合同金额、返利、运费口径不受影响：金额一律整数分，快照为准；智邦合同金额只含商品应收。
