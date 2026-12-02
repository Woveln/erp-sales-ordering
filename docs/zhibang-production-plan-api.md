# 智邦 ERP 接口说明 · 生产计划读取

核对日期 2026-12-01，原点生物（生产）实例。

## 结论

当前实例的 OpenAPI Help 没有列出「生产计划列表」「生产计划详情」或「预生产计划列表」的独立 API。自动化测试账号已打开正式生产计划列表、计划详情和预生产计划列表。正式计划支持导出选中单据，导出列设置含商品、单位、数量、交货日期和关联预计划。列设置未提供合同编号、合同内部 ID、计划内部 ID 或行 ID。单份计划详情有独立的关联合同区块，查看的样本属于计划型生产，该区块为空。预计划可按来源单据检索，首次打开时测试账号当前筛选下无可用样本。

智邦有文档化的「获取派工列表」API，适合获取已派工任务的开完工日期、产品、数量和执行状态。要同步包括未派工的计划，应接正式计划数据源。本地已实现经核实的生产计划快照导入与查询。ERP 合同详情显示出库、发货和是否赠品列。已发货明细业务页支持按合同／换货单编号筛选，列含实发日期、商品编号、单位和数量。

## 1. 原点实例现场核对

以下路径以原点智邦实例为基址。业务页面可通过已登录的浏览器访问。应用层 JSON 的请求方法、参数、返回结构，以及 OpenAPI 会话能否访问业务页，均需另行验证。

| 对象 | 已验证的页面地址 | 可观察数据 |
| --- | --- | --- |
| 正式生产计划列表 | `/SYSN/view/produceV2/ManuPlans/ManuPlansList.ashx` | 计划主题、编号、生产类型、物料分析状态、审批状态、添加人员和日期。支持按计划编号、主题、关联预计划等条件查询。界面有分页和导出 |
| 正式生产计划详情 | `/SYSN/view/produceV2/ManuPlans/ManuPlansAdd.ashx?ord=<详情按钮带出的内部ID>&view=details` | 产品名称和编号、型号、单位、数量、已分析量、BOM、交货日期、分析状态、关联预计划。另有关联合同区块和子级单据导航 |
| 预生产计划列表 | `/SYSN/view/produceV2/ManuPlansPre/ManuPlansPreList.ashx` | 预计划编号和主题、来源单据、审批状态、生产计划生成状态。可按来源单据检索，状态区分未生成、部分生成和生成完毕 |
| 待生产计划列表 | 生产 → 生产计划 → 待生产计划列表 | 已看到独立入口。内容、地址和数据口径未验证 |

正式计划详情的 `ord` 来自列表的「详情」操作。用销售合同号回查时，先核对来源单据和关联预计划，再结合正式计划详情的关联合同区块确认对应关系。保留一份合同关联多张计划的可能性。详情明细中的「交货日期」与派工 API 的「计划开工期／完工期」是不同字段。

实例 Help 的生产目录列有物料清单、设备、工序、工艺路线、派工、工序汇报、工序质检、领料、生产质检和物料登记。是否存在当前版本另行授权或由实施方提供的计划接口，仍需智邦确认。

## 2. 已找到的文档化生产 API

**获取派工列表** · HTTP POST

```text
/webapi/api/ZBServices/webapi/Produce/WorkAssign/Handler/WorkAssignsHandler/GetWorkAssigns
```

请求外层为 `Token`、`Datas`。`Token` 使用智邦登录返回的 session。按实例示例可传下列结构。分页字段在参数表标为整数，示例使用字符串，联调时核对实际兼容性。

```json
{
  "Token": "<session>",
  "Datas": {
    "PageNumber": "1",
    "PageSize": "20",
    "Code": "",
    "Title": "",
    "StartTime": "2026-12-01",
    "EndTime": "2026-12-01",
    "SearchType": 0
  }
}
```

| 项目 | 文档说明 |
| --- | --- |
| 条件 | `Code`、`Title` 模糊检索。文档给出 `StartTime`、`EndTime`，实际日期过滤口径待确认 |
| 返回外层 | `flag`、`code`、`msg`、`datas`，最多返回 50 条。状态码表列 200 为成功，成功示例给出 0，需实测 |
| 主要字段 | `ID`、`Code`、`Title`、`ProductCode`、`UnitName`、`NumMake`、`DateStart`、`DateEnd`、`DateDelivery`、`ProduceStatus`、`SPStatus` |
| 明细 | `WorkAssignItems` 所需物料，`WorkAssignWFPs` 工序执行 |
| 关联限制 | 返回文档未列生产计划 ID 或销售合同号，派工与合同、正式计划之间的稳定关联键待联调 |

本次读取了真实实例的接口文档，派工 POST 未发送。部署权限、可返回数据范围及实际响应仍需使用有派工查询权限的对接账号验证。

## 3. 当前项目涉及的其他智邦 API

| 用途 | HTTP 请求 | 关键约定 |
| --- | --- | --- |
| 登录 | `POST /webapi/v3/ov1/login` | `datas` 提交用户、密码和 `serialnum`，成功从 `header.session` 取会话 |
| 客户列表 | `POST /sysa/mobilephone/salesmanage/custom/list.asp` | 旧版会话和表格协议，现有适配器已有实现 |
| 商品列表 | `POST /sysa/mobilephone/salesmanage/product/billlist.asp` | 旧版会话和表格协议，现有适配器已有实现 |
| 新增合同 | `POST /webapi/v3/sale/contract/add` | 合同头与 `contractList` 明细，按配置带 `ZBAPI-Token`，已有 mock 联调 |
| 合同列表 | `POST /sysa/mobilephone/salesmanage/contract/billlist.asp` | JSON 包含 `session`、`cmdkey=refresh` 和 `datas`，可按 `htbh` 模糊查合同号，再精确匹配 |
| 合同详情 | `POST /webapi/v3/sales/contract/detail` | `ord` 是合同内部 ID。已有设计记录显示能读合同的预计划相关信息、合同明细和履约数量。实际预计划字段和关联 ID 需用样本核对 |
| 发货列表 | `POST /sysa/mobilephone/storemanage/sent/list.asp` | 旧版 `session`、`cmdkey=refresh`、`datas`。文档说明 `datatype=contract` 时 `ord` 对应合同内部 ID。无 OpenAPI 会话时，现场返回 HTTP 200 和业务状态 15 |
| 发货产品明细 | `POST /sysa/mobilephone/storemanage/sent/moresendlist.asp` | 用发货 ID 作 `ord`，支持分页。适配要求经实测的实发日期、发货 ID 和可确认合同归属的明细 ID 等列 |
| 发货详情 | `POST /sysa/mobilephone/storemanage/sent/detail.asp` | `ord` 为发货单标识。实例 Help 使用旧版会话协议 |

合同详情适合作为按销售单看进度的入口。若只展示「合同是否转预计划」，先核对合同详情能否读到预计划状态或编号。若需要展示「正式计划号、计划数量和交货日」，需要接到正式计划详情的数据源。

## 4. 接入和验收

1. 向智邦确认当前实例能否开通「正式生产计划列表及详情」与「预生产计划查询」，取得对应凭证形式、业务权限、示例请求和返回。
2. 如果实施方仅提供网页或导出，先核对导出文件是计划头还是头与明细，以及能否获得稳定的计划 ID、行 ID 和合同关联。确认具备这些字段后，再决定是否用导出做同步。
3. 用一份已知合同做只读对照，核对合同号、预计划号、正式计划 ID、计划编号、产品编码、数量、单位、交货日期和审批状态。至少覆盖未转计划、部分转计划、同一合同关联多张计划。
4. 若做增量同步，确认时间字段是新增还是最后修改，明确分页排序和取消、终止记录的可见性。生产计划明细以稳定 ID 去重。若接口只能查询派工，将它用于执行进度。
5. 本地 mock 等真实接口契约确认后再补齐列表和详情，覆盖分页、空结果、权限不足以及一对多关联。现有合同模拟可用于构造关联测试场景。

可发给智邦实施的需求描述：

> 我们需要对接当前部署实例的正式生产计划单。请提供生产计划列表和详情、预生产计划列表或按来源合同查询的接口文档，以及开通方式。需要读取计划内部 ID、编号、审批状态、来源合同或关联预计划、明细产品编码、数量、单位和交货日期。请同时说明分页、最后修改时间过滤、终止记录可见性，并提供脱敏请求和响应示例。

## 资料

- [原点实例 OpenAPI Help](http://erp.example.invalid:8080/sysn/view/OpenApi/help.ashx)
- [原点实例「获取派工列表」接口文档](http://erp.example.invalid:8080/webapi/apiHelper/produce/WorkAssigns/GetWorkAssigns)
- [销售开单系统一期设计与智邦对接规格](../sales-ordering-zhibang-design.md)
- 项目 `README.md`、`src/catalog.rs`、`docs/zhibang-mock.md`
- [智邦官网生产型 ERP](https://www.zbintel.com/product-center/introduction_erp_2.shtml)
- [智邦官网服务流程与系统对接](https://info.zbintel.com/service-center/services2.shtml)
