# 智邦合同明细字段适配（第四轮）

本文记录原点销售开单对智邦合同**明细级自定义字段**的适配结论：字段清单、实测限制、配置方法与本系统的兜底策略。字段键以原点生物生产实例（`http://erp.example.invalid:8080`）实测为准；其他实例请以该实例在线 OpenAPI 帮助页（`http://<智邦主机>:<端口>/sysn/view/OpenApi/help.ashx`）实时生成的字段表为准，不要照抄本文键名。

## 键名形态区分（重要）

智邦合同自定义字段在**合同头**与**合同明细**两处的键名形态不同，配置映射前必须先区分：

| 位置 | 键名形态 | 原点实例示例 | 出现位置 |
| --- | --- | --- | --- |
| 合同头 | `!B__SysCusmf_0_11001_<id>_0` | `…510_0`（运费参考）、`…3972_0`（订单确认返利金额）、`…3973_0`（搭赠说明）、`…3974_0`（运费承担方式） | `contract/add` 报文顶层与 `contract/detail` 的 `Data` 顶层 |
| 合同明细 | `sysIcusIInheritIdIidI<id>` | `sysIcusIInheritIdIidI4102`（业务类型）、`sysIcusIInheritIdIidI4091`（合计运费）等 | `contract/add` 报文明细行与 `contract/detail` 的 `Data.contractlist[i]` |
| 合同明细（内置） | `IsGift` | 是否赠品，取值「是」/「否」 | 明细行内置键，不是自定义字段，详情只读返回 |

**查法**：对已有合同执行 `POST /webapi/v3/sales/contract/detail`（报文 `{"ord": <合同ID>}`），看 `Data` 顶层与 `Data.contractlist[0]` 各自出现哪些键——合同头自定义键只出现在顶层，明细自定义键只出现在明细行里。不要把合同头的 `!B__SysCusmf_…` 键配置到明细映射上：生产实例不存在该形态的明细键，配置后写入不被接受、回查永远不一致。

## 明细自定义字段清单

| 本系统逻辑键 | 逻辑含义 | 原点实例键 | 智邦控件 | 可选值 |
| --- | --- | --- | --- | --- |
| `business_type` | 业务类型 | `sysIcusIInheritIdIidI4102` | 下拉 | 正常、赠送、样品、促销、客情关系、补损、市场活动、展会样品 |
| `gift_flag` | 赠品标记 | `IsGift`（内置） | 内置 | 是、否 |
| `discount_policy` | 优惠政策 | `sysIcusIInheritIdIidI4089` | 下拉 | 无、10送1、10送2、15送1、20送1 |
| `freight_unit` | 单件运费 | `sysIcusIInheritIdIidI4090` | 数值 | — |
| `freight_total` | 合计运费 | `sysIcusIInheritIdIidI4091` | 公式（数量×单件运费） | — |
| `rebate_unit` | 单件返利 | `sysIcusIInheritIdIidI4092` | 数值 | — |
| `rebate_total` | 合计返利 | `sysIcusIInheritIdIidI4093` | 公式 | — |
| `freight_pay_mode` | 运费支付方式 | `sysIcusIInheritIdIidI4088` | 下拉 | 公司承担公司自付、公司承担客户代付、客户承担公司代付、客户承担客户自付（与合同头 `freight_mode`（键 `…3974_0`）一致） |
| `logistics_company` | 物流公司 | `sysIcusIInheritIdIidI4023` | 文本 | 本地快照暂无数据源，映射保留但暂不写值 |
| （无映射） | 业务类型第二处 | `sysIcusIInheritIdIidI4103` | 下拉 | 详情返回但网格不显示，仅核对参考 |

## 实测结论：明细级写入被 OpenAPI 静默忽略

在生产实例实测（2026-12，第四轮验收期间）：

1. `POST /webapi/v3/sale/contract/add` 报文的明细行携带 `sysIcusIInheritIdIidI4102`（业务类型）或 `IsGift` 时，接口返回 `Code 200`（成功），但随后 `contract/detail` 回查：4102 全部为空、`IsGift` 全部为「否」——**上传值被静默忽略，无任何错误提示**。
2. 用中文别名键（如「业务类型」）上传时报 `Code 500`。
3. 旧版 mobile 合同新增接口同样写不进明细自定义字段。
4. `approve`/`edit` 类接口只能审批或编辑既有字段，不能补写明细自定义字段。
5. Web 表单复刻（模拟浏览器提交）不被采纳。
6. 合同详情对 `4088–4103` 与 `IsGift` 的返回为固定空字符串/「否」，即使该行是零价赠品行。
7. 合同头 `…506_0`（业务类型）同样不可写：`contract/add` 顶层携带时返回 `Code 200`，但 `contract/detail` 的 `Data` 顶层不回写该键——写入被静默忽略。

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
    "business_type": "sysIcusIInheritIdIidI4102",
    "gift_flag": "IsGift",
    "discount_policy": "sysIcusIInheritIdIidI4089",
    "freight_unit": "sysIcusIInheritIdIidI4090",
    "freight_total": "sysIcusIInheritIdIidI4091",
    "rebate_unit": "sysIcusIInheritIdIidI4092",
    "rebate_total": "sysIcusIInheritIdIidI4093",
    "freight_pay_mode": "sysIcusIInheritIdIidI4088",
    "logistics_company": "sysIcusIInheritIdIidI4023"
  }
}
```

配套可选值（不在 `detail_fields` 内，位于 `ZHIBANG_CONTRACT_WRITE` 顶层）：

- `gift_business_type_value`：赠送行写入 `business_type` 键的文本，默认「赠送」。
- `normal_business_type_value`：非赠送行写入文本，默认「正常」。
- `gift_intro_prefix`：搭赠行 `Intro` 前缀，默认「搭赠」。

注意：

- 建议性键与严格键**不得使用同一个智邦键**，同一智邦键也不得映射到两个逻辑键；保存配置时重复会被明确拒绝（错误信息指明冲突的两个逻辑键）。
- 明细映射的值必须是 `sysIcusIInheritIdIidI<id>` 形态（`gift_flag` 用内置 `IsGift`）；合同头形态的 `!B__SysCusmf_…` 键属于 `header_fields` 与 `ZHIBANG_CONTRACT_POLICY_FIELDS`，不要混用。
- 内置默认配置（`zhibang-contract-defaults.json`）的建议性映射**留空**：原点实例明细级写不进去，默认不产生无意义的写入与告警。
- 内置默认配置的 `header_fields` 只映射销售人员（`SeleManName`）：原点实例合同头业务类型（`…506_0`）实测不回写，默认配置已不再发送该键；若其他实例确认支持，可配置 `header_fields.business_type`，本系统仅做建议性核对与告警。

## 写入语义与回查告警

- 建议性键随合同报文明细行提交，但**不参与关联前的严格核对**（严格键语义不变：回查不一致仍拒绝关联）。
- 合同头建议性键：`header_fields.business_type` 为建议性映射——写入后回查缺失或不一致只记录告警（`kind=header_field`，文案「智邦未回写合同头字段：业务类型（<键>）」），不拒绝关联；未映射时不发送也不告警。
- 提交回查后，建议性键回查值与写入值不一致（含详情固定空值）时，订单记录告警（`contract_write_notes` 表，`kind=detail_field`），并在订单详情与合同预览显示「智邦未回写明细字段：<名称>（<键>）」；合同仍正常关联。
- 合同预览每行展示「本地口径」（业务类型、数量、单价、金额、运费、返利）与每个已映射明细字段的智邦回写状态（已写入/未写入/未映射）。

## 限制与兜底

明细级当前写不进去，生产可用的兜底口径全部在合同头与明细内置列：

| 兜底位置 | 内容 | 键 |
| --- | --- | --- |
| 明细 `Intro` | 搭赠行前缀（`gift_intro_prefix` 默认「搭赠」）+ 政策文本 | 内置 |
| 合同头 | 订单确认返利金额 | `!B__SysCusmf_0_11001_3972_0` |
| 合同头 | 搭赠说明 | `!B__SysCusmf_0_11001_3973_0` |
| 合同头 | 运费参考 | `!B__SysCusmf_0_11001_510_0` |
| 合同头 | 运费承担方式 | `!B__SysCusmf_0_11001_3974_0` |
| 合同头 | 备注（整单备注） | 原生 `Remark` |

待智邦 OpenAPI 支持明细自定义字段写入后，只需按实际键名配置 `detail_fields` 建议性键即可生效，本系统代码无需改动；届时回查不再为空，告警自然消失。
