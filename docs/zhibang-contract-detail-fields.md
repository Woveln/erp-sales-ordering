# 智邦合同明细字段适配（第四轮）

本文记录原点销售开单对智邦合同**明细级自定义字段**的适配结论：字段清单、实测限制、配置方法与本系统的兜底策略。字段键以原点生物生产实例（`http://erp.example.invalid:8080`）实测为准；其他实例请以该实例在线 OpenAPI 帮助页（`http://<智邦主机>:<端口>/sysn/view/OpenApi/help.ashx`）实时生成的字段表为准，不要照抄本文键名。

## 键名形态区分（重要）

智邦合同自定义字段在**合同头**与**合同明细**两处的键名形态不同，配置映射前必须先区分：

| 位置 | 键名形态 | 原点实例示例 | 出现位置 |
| --- | --- | --- | --- |
| 合同头 | `!B__SysCusmf_0_11001_<id>_0` | `…510_0`（运费参考）、`…3972_0`（订单确认返利金额）、`…3973_0`（搭赠说明）、`…3974_0`（运费承担方式） | `contract/add` 报文顶层与 `contract/detail` 的 `Data` 顶层 |
| 合同明细 | `sysIcusIInheritIdIidI<id>` | `sysIcusIInheritIdIidI4102`（业务类型）、`sysIcusIInheritIdIidI4091`（合计运费）等 | `contract/add` 报文明细行与 `contract/detail` 的 `Data.contractlist[i]` |
| 合同明细（内置） | `IsGift` | 是否赠品，取值「是」/「否」 | 明细行内置键，不是自定义字段；详情只读返回，本系统不再上传 |

**查法**：对已有合同执行 `POST /webapi/v3/sales/contract/detail`（报文 `{"ord": <合同ID>}`），看 `Data` 顶层与 `Data.contractlist[0]` 各自出现哪些键——合同头自定义键只出现在顶层，明细自定义键只出现在明细行里。不要把合同头的 `!B__SysCusmf_…` 键配置到明细映射上：生产实例不存在该形态的明细键，配置后写入不被接受、回查永远不一致。

## 明细自定义字段清单

| 本系统逻辑键 | 逻辑含义 | 原点实例键 | 智邦控件 | 可选值 |
| --- | --- | --- | --- | --- |
| `business_type` | 业务类型 | `sysIcusIInheritIdIidI4102` | 下拉 | 正常、赠送、样品、促销、客情关系、补损、市场活动、展会样品 |
| `discount_policy` | 优惠政策 | `sysIcusIInheritIdIidI4089` | 单行文本（原下拉已改为文本） | — |
| `freight_unit` | 单件运费 | `sysIcusIInheritIdIidI4090` | 数值 | — |
| `freight_total` | 合计运费 | `sysIcusIInheritIdIidI4091` | 数值（**不是公式列**，由本系统按快照写全） | — |
| `rebate_unit` | 单件返利 | `sysIcusIInheritIdIidI4092` | 数值 | — |
| `rebate_total` | 合计返利 | `sysIcusIInheritIdIidI4093` | 数值（**不是公式列**，由本系统按快照写全） | — |
| `freight_pay_mode` | 运费支付方式 | `sysIcusIInheritIdIidI4088` | 下拉 | 公司承担公司自付、公司承担客户代付、客户承担公司代付、客户承担客户自付（与合同头 `freight_mode`（键 `…3974_0`）一致） |
| `logistics_company` | 物流公司 | `sysIcusIInheritIdIidI4023` | 单行文本（max 50，无选项） | 整单一个值，取开单页所选智邦物流公司档案名称；送货单才写，每行同值；自提清空 |
| （无映射，本系统不写） | 实收金额 | `sysIcusIInheritIdIidI4103` | 数值 | 由智邦按收款回填，写入会覆盖；不在配置项内 |

## 每行业务类型：选项实时取智邦，写入/回读按行值

业务类型是**行级**字段，也是这一行「是什么」的唯一入口：选「赠送」即按赠品处理（0 元、不计返利、按赠品商品规则计运费），「样品」允许 0 元但仍是正常销售行（`gift=false`，不进赠品查询/Excel），其它类型按正常销售行且成交价需大于 0；同一张合同里正常行可以是「促销」、赠品行可以是「赠送」，同一商品也允许任意多行业务类型组合（例如「A 正常销售 + A 促销」「A 正常销售 + A 赠送」）。实现分五部分：

1. **选项来源**：Bridge `GET {ZHIBANG_URL}/v1/fields/sysIcusIInheritIdIidI4102/options`（Bearer `ZHIBANG_BRIDGE_TOKEN`）返回 `{ok:true,label,options:[{value,label}],fetched_at,stale}`。Bridge 内部只 GET 智邦**合同添加页** `/SYSN/view/sales/contract/contract.ashx?view=Add`，解析 `window.PageInitParams[0]` 里的字段定义（`source.options` 的 `v`/`n`），TTL 300 秒、单飞、失败保留上次好值并标 `stale:true`。**绝不能用“合同修改”页代替添加页**：修改页只含已保存行的当前值，没有完整下拉定义。`field_not_found`（404）表示 dbname 不存在或不是下拉，`upstream_error`（502）表示添加页结构变化/会话失效，401 是 Bridge 令牌错误。
2. **开单侧接口**：`GET /api/business-type-options`，员工与管理员可调（客户视图返回 403）。本进程内缓存成功值 60 秒、无成功值失败 15 秒；`?refresh=1` 透传给 Bridge，供管理员手工刷新；切换 Bridge 地址会清空缓存。真正抓到成功列表时会把它持久化到 `system_settings`（`zhibang_business_type_options`），进程重启/切 Bridge 丢失内存缓存后继续作为 stale 校验依据。降级规则（HTTP 一律 200，绝不用 5xx 挡开单）：
   - 有上次成功值：返回上次选项 + `fetched_at` + `stale:true`（Bridge 自己也返回 stale 时同样透出）；
   - 从没成功过（桥未部署、404、502、页面结构变化、鉴权失败等）：返回 `{"options":[{"value":"正常","label":"正常"},{"value":"赠送","label":"赠送"}],"degraded":true}`。
3. **写入前校验**：试算/提交生成快照前，销售行与 items 赠品行的 `items[].business_type` 必须属于**最近一次成功的智邦选项列表**；旧 `manual_terms.gifts[].business_type` 在迁移时原样保留，不重新校验（Bridge 返回 `stale:true` 时仍按上次成功列表；进程重启后用 `system_settings` 持久化的列表）；从没成功过（`degraded`）时只允许配置的正常/赠送默认值，其它值返回 400，提示「当前无法校验业务类型选项，请稍后重试或选择正常/赠送」并带出非法值；保存/启用搭赠规则时复用同一校验并指出档位与拆分行，避免存下命中后才失败的配置；停用规则只保存结构，重新启用才要求通过当前有效选项。列表外的短文本同样 400，不能进入 add 报文或快照。**审核与「补建合同」**不经过试算，也会在首次外部写入前对实际快照行做同一校验，旧版本留下的脏快照同样被 400 拦截。快照行的 `business_type_verified` 记录服务端校验通过的原值：审核/补建/退回重提时与该标记一致的历史值原样放行（选项服务暂时不可用也不改变历史业务语义），新改的值仍对照当前/持久化选项，历史非法值不会被放行。客户身份传入的该字段一律忽略，客户快照与派生合同预览会裁掉它。
4. **写入与回读**：开单输入 `Item.business_type` 随快照写入 `Line.business_type`（缺省不落字段，兼容老快照）；合同 `contract/add` 的 4102 与 Bridge 补写都取**行值**，未传时正常行回退 `normal_business_type_value`（默认「正常」）、搭赠行回退 `gift_business_type_value`（默认「赠送」）。0 元本身不再触发赠送：正常/促销 0 元由后端返回可读 400（只针对订单输入行；拆分派生的赠品行按各自业务类型写 4102，不受这条限制）；「样品」0 元保持 `gift=false`；「赠送」强制价格 0。同一商品允许任意多行，业务类型各行独立，不再按商品去重。搭赠档位可通过 `tiers_json` 里的可选 `split` 把一份赠品拆成多行（每行 `quantity`/`business_type`/可选 `label`，合计等于档位赠送数量）：每行生成独立赠品行，`Line.business_type` 取该行配置，4102 逐行写入；4089 取该行 `label`，缺省用档位名称。拆分业务类型与普通行同一口径校验：值不在最近成功列表内、或选项服务降级（从未抓到成功列表）且不是配置的正常/赠送默认值时，保存/启用规则与订单试算都会直接 400（不静默回退成「赠送」）；编辑器只展示后端有效选项，历史不可用值标出需改选。回读核对按合同详情行 `Id` 与快照行配对：按商品编码+单位+数量+价格分组，同键多行再用已往返的 `Intro` 精确消歧；首次提交时若同键同备注但写回内容不同，会在 `Intro` 末尾追加「〔开单行 NNN〕」行号标记（写入冻结报文，重试沿用，不重新生成），配对时先按完整 `Intro` 匹配。行标记受能力开关 `detail_intro_marker_max_utf8_bytes` 控制：不配置即禁用，需要区分的同键多行在 add 前返回可操作的 400；启用前必须用脱敏字段契约或授权测试实例证明完整后缀和原备注能往返，且配置值是实测的保守 UTF-8 字节容量（本地另有 200 字符备注上限，只是本地限制，不代表智邦行 `Intro` 实测容量）；隔离 Mock 已显式启用并造了截断/缺后缀负例。仍无法区分且写回内容不同则返回明确冲突，不按详情返回顺序猜行，也不按商品编码单键回退；4102 与行值不一致仍记 `detail_field` 告警（不阻断关联）；Bridge 补写失败则记「明细自定义列写入失败」并提示人工补填。 已发起合同写入但本地尚未关联时，订单详情可先回查智邦合同：已提交未关联订单的回查返回 `recovery` 结果（`manual_confirmation_available`/`automatic_reconcile_available`/`blocked` 与远端 ID），前端只在 `manual_confirmation_available` 且待审核订单满足审核权限时展示确认；待审核订单确认需 `can_review`，已审核订单沿用合同管理权限。只有查到唯一同号同客合同、操作者显式确认远端 ID、订单修订一致且按冻结逐行计划证明逐行严格字段一致后才允许「核对合同并完成审核」。该恢复入口只回查和关联，不触发 `contract/add`、不自动补写明细也不重复记账，补写提示与待核对行写入 `contract_write_notes`，需在智邦合同详情人工补填。
5. **赠品行保留在 items**：新增商品时选业务类型「赠送」或把正常行改成「赠送」，该行仍作为 items 行提交（快照 `gift=true`、`business_type=赠送`、`price_cents=0`、不计返利、运费按赠品商品规则），不再写 `manual_terms.gifts`；同一商品的正常行和多条赠品行按 `row_key` 各自独立。旧草稿/旧订单里的 `manual_terms.gifts` 继续兼容读取、展示和移除，但只用于旧数据：读取时逐条单向展开成 items 赠品行（补 `legacy-gift-N` 行标识，`legacy_gift=true`，保留原业务类型/政策/来源），items 行原样保留，二者不按商品/数量互相吞并；草稿/订单保存后旧 gifts 清空，快照只剩 items 一种表示。

本地 mock 智邦的 `contract.ashx?view=Add` 已返回同构的 `PageInitParams[0]`（4102 8 个选项、4089 单行文本、合同头 `…3974_0` 4 个选项），并支持 `GET /__test/add-page-broken?on=1` 切到无 `PageInitParams` 的失败页，供 Bridge 502 与开单侧降级用例使用。开单侧按设计兼容两种 Bridge：`feat/field-options` 及之后的 Bridge 提供 `/v1/fields` 时，三层 e2e 会实测 8 个选项、404 `field_not_found`、502 `upstream_error` 与 stale 回退；更旧的 Bridge 没有该路由时，开单侧退回上面的 `degraded` 两项兜底，仍不影响开单与写路径。部署前建议用 `GET {Bridge}/v1/fields/sysIcusIInheritIdIidI4102/options` 确认该路由可用。


## 实测结论：4102/4089/IsGift 被静默忽略，五个金额列会让智邦 NRE 拒单（IsGift 已停传）

在生产实例实测（2026-12，第四轮验收期间）：

1. `POST /webapi/v3/sale/contract/add` 报文的明细行携带 `sysIcusIInheritIdIidI4102`（业务类型）、`sysIcusIInheritIdIidI4089`（优惠政策，智邦已改为单行文本）或 `IsGift` 时，接口返回 `Code 200`（成功），但随后 `contract/detail` 回查：4102 全部为空、4089 全部为空串、`IsGift` 全部为「否」——**上传值被静默忽略，无任何错误提示**。因此本系统已停止上传 `IsGift`（赠送由业务类型 4102 表达）；4102 仍保留在 add 报文里（被智邦静默忽略，真正落库依赖 Bridge 补写），4089 已与五个金额列一样从 add 报文剔除、只能经 Bridge「合同修改」页补写。
2. 用中文别名键（如「业务类型」）上传时报 `Code 500`。
3. 旧版 mobile 合同新增接口同样写不进明细自定义字段；`/webapi/v3/sales/contract/detail/edit` 与 `detail/add` 在生产实例返回 `Code 500`，不可用。
4. `approve`/`edit` 类 OpenAPI 只能审批或编辑既有字段，不能补写明细自定义字段。
5. 合同详情对 `4088–4103` 与 `IsGift` 的返回为固定空字符串/「否」，即使该行是零价赠品行。
6. 合同头 `…506_0`（业务类型）同样不可写：`contract/add` 顶层携带时返回 `Code 200`，但 `contract/detail` 的 `Data` 顶层不回写该键——写入被静默忽略。合同头业务类型已从本系统产品口径移除，不再展示、校验或写入。
7. **生产事故复现（2026-12）**：把 `detail_fields` 配成 `freight_unit=sysIcusIInheritIdIidI4090`、`freight_total=4091`、`rebate_unit=4092`、`rebate_total=4093`、`freight_pay_mode=4088` 后，含返利/运费的订单在 `contract/add` 被智邦**当场拒绝**：响应 78 字节、耗时 23ms，正文 `{"Code":500,"Msg":"未将对象引用设置到对象的实例。","Data":null}`（NRE）。同一 payload 去掉这五个明细键、保留合同头 `3974`（运费承担方式）后返回 `{"Code":200,"Msg":"保存成功"}`，合同正常创建。4102 留在 add 里仍被静默忽略，安全；`IsGift` 已不再上传。

结论：**这五个金额/方式列绝不能出现在 `contract/add`**。它们不是“被忽略”，而是会让智邦抛 NRE；主系统在 `fill_detail_fields` 末尾按 `BRIDGE_ONLY_DETAIL_KEYS` 统一剔除，add 报文只保留 4102、`Points` 等既有键；`IsGift` 不再上传。4089 虽然会被静默忽略而不会 NRE，但同样只能经 Bridge 落库，因此与五列一并从 add 报文剔除。唯一可行补写通道是老版 WebForms「合同修改」页保存（见下一节），Bridge 2.0.2 起支持一次按 dbname 批量 patch：业务类型（4102）、单件/合计返利（4092/4093）、单件/合计运费（4090/4091）、运费支付方式（4088）、优惠政策（4089）；物流公司（4023）由支持 `/v1/logistics-companies` 的 Bridge 版本一并补写。

合计列（4091/4093）在原点实例**不是公式列**：生产实测故意写 999/777，回读仍是 999/777，智邦不会按「数量 × 单件」重算。因此主系统必须按快照算好再经 Bridge 写入：4091 = 数量 × 单件运费，4093 = 行返利合计；不能只写单件值等智邦自己算。返利两列（4092/4093）只要映射就**每行都写**：无返利规则的行和赠品行写 `0.00`，单件返利 = 行返利 ÷ 数量（数量为 0 时写 `0.00`，不做除零），不拿空值占位。写入后回读三态（缺键/回读为空/值不一致）只告警，不阻断开单链路；桥接列（4102、4089、4090–4093、4088、4023）按合同详情行 `Id` 对照 Bridge 请求核对（它们已不在 add 报文里）。

## 补写通道：Bridge 老版「合同修改」页（明细自定义列，Bridge ≥ 2.0.2）

实测（2026-12-06）确认：智邦 UI 的合同修改页 `/SYSN/view/sales/contract/contract.ashx?view=Modify&ord=<合同ID>`
保存时提交全部表头字段 + `b_f_sv_contractlist` 控制字符表格，服务端会按行 `Id` 回写 4102。
OpenAPI 帮助里 4102 标记 `canimport=false`，因此 `contract/add` 永远忽略它。

集成方式（`zhibang-bridge` 为唯一智邦通道）：

1. Bridge 增加 `POST /v1/contracts/{ord}/detail-fields`：GET 修改页取最新 `__billsavetimestamp` 与页面模型，重建全部表单参数（含表格串）后保存；重复提交会自动换时间戳重试。
2. Bridge 需要**有合同修改权限的 UI 账号**：`ZB_SAVE_USER` / `ZB_SAVE_PASSWORD`（支持 `ZB_SAVE_PASSWORD_FILE`）。未配置时该路由返回 `config_error`，主系统把「明细业务类型写入失败」写入告警，不阻断合同关联。
3. 主系统在合同新增并回查成功后：按合同详情行 `Id` 匹配快照行（商品编码+单位+数量+价格；同键多行用冻结的 `Intro` 行标记消歧，不再按商品编码单键回退），一次调用补写所有已映射的明细列——业务类型（**行值优先**：`Line.business_type`；未传时搭赠行回退 `gift_business_type_value`、正常行回退 `normal_business_type_value`）、优惠政策（**行值**：规则搭赠行写规则名、手工赠送行写「手工赠送」、正常行写该行命中的返利类型名并用英文逗号拼接；无内容时跳过该列，不拿空串覆盖页面旧值）、单件/合计返利（映射后**每行都写**，无返利/赠品行写 `0.00`，单件 = 行返利 ÷ 数量，数量为 0 时 `0.00`）、单件/合计运费（金额按整数分换算成两位小数文本）、运费支付方式（快照值）、物流公司（整单快照值 trim 后的名称，**每行同一个值**；自提单没有值，不写该列）。其中运费/返利四列、运费支付方式、优惠政策与物流公司**不随 `contract/add` 提交**：`fill_detail_fields` 按 `BRIDGE_ONLY_DETAIL_KEYS` 把它们从 add 报文中剔除，只在这里补写。
4. Bridge 2.0.2 的 `fields` 只 patch 传入的 dbname，其余列按页面当前值回传；列不在可保存列中时跳过并在 `report.notes` 说明，不让整个保存失败。Bridge 的 `validate_updates` 要求每行 `business_type` 非空，因此只要配置了任一 Bridge 补写列（`discount_policy`/`freight_unit`/`freight_total`/`rebate_unit`/`rebate_total`/`freight_pay_mode`/`logistics_company`），就必须同时把 `business_type` 映射到 `sysIcusIInheritIdIidI4102`；只有保存接口才直接报中文配置错误；环境变量或数据库旧覆盖值走启动加载，允许启动、打警告并跳过 Bridge 明细补写，不会等到提交合同才由 Bridge 拒掉整批。未映射业务类型时不再回传页面值，因为页面值为空时整批补写必被拒绝。
5. 回读后重做三态核对：与提交一致只说明补写请求成功，预览里桥接列仍标「已提交·待补写」（回读结果看订单告警）；缺键/回读为空/值不一致分别写 `contract_write_notes`（`detail_field_missing`/`detail_field`），提示「请在智邦合同详情手工核对/补填」。桥接列按详情行 `Id` 对照本次 Bridge 请求核对——它们不在 add 报文里，不能再用 add payload 判断本次写了什么。
6. 写入者审计是 `ZB_SAVE_USER`，不是开单员工；合同新增仍由员工身份完成。

启用 4102 的配置（`ZHIBANG_CONTRACT_WRITE`，最小配置只配这一项；七列见下方「明细自定义列」示例，按需显式追加）：

```json
{
  "detail_fields": {
    "points": "Points",
    "business_type": "sysIcusIInheritIdIidI4102"
  },
  "gift_business_type_value": "赠送",
  "normal_business_type_value": "正常"
}
```

注意：Bridge 的保存页会重写整张合同明细表；主系统只在合同刚新增、尚未人工改动时调用，避免覆盖智邦侧同时进行的修改。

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

- `gift_business_type_value`：赠送行**未显式传行值**时写入 `business_type` 键的文本，默认「赠送」；自动搭赠行默认走它。新手工赠品行在 `items[].business_type` 显式带值；旧 `manual_terms.gifts[].business_type` 只在迁移旧数据时读取。
- `normal_business_type_value`：非赠送行未显式传行值时写入文本，默认「正常」。
- `gift_intro_prefix`：**规则搭赠行** `Intro` 前缀，默认「搭赠」；手工赠送行固定以「手工赠送」开头，不受该配置影响。

注意：

- `number_fields` 仅为旧配置兼容而保留：它历史上只影响合同新增报文里的 JSON 类型，而唯一用到它的 4090–4093 金额列现在只走 Bridge、不再进 add，因此该配置已不产生可观察效果。真正落库的明细自定义列由 Bridge 按字符串 patch，**不经过 number_fields**；原点实例实测 moneybox 列原样提交字符串，因此默认配置也不声明 `number_fields`。
- 建议性键与严格键**不得使用同一个智邦键**，同一智邦键也不得映射到两个逻辑键；保存配置时重复会被明确拒绝（错误信息指明冲突的两个逻辑键）。
- **配置 Bridge 补写列的前置条件**：只要 `detail_fields` 里出现 `discount_policy`、`freight_unit`、`freight_total`、`rebate_unit`、`rebate_total`、`freight_pay_mode` 中任意一个，`business_type` 就必须映射到 `sysIcusIInheritIdIidI4102`（映射到别的键也算未映射）。**只有「智邦高级设置」保存接口**才严格校验并拒绝缺前置条件的新配置，错误文案会指出需要补 `detail_fields.business_type`；**环境变量 `ZHIBANG_CONTRACT_WRITE` 与数据库里已有的旧覆盖值都走启动加载路径**，即使缺前置条件也允许服务先启动，打印中文告警并跳过 Bridge 明细补写（合同头与原生列照常写入），合同预览/订单会落降级告警、桥接列显示「未补写」，管理员可从设置页补配后重启，避免旧部署升级后连设置入口都进不去。这是有意收紧：Bridge 合同修改页要求每行业务类型非空，缺它时整批补写会被拒绝，六列一列都写不进去。两者都不配置则仍然允许（只写报文原生列）。
- 明细映射的值必须是 `sysIcusIInheritIdIidI<id>` 形态；合同头形态的 `!B__SysCusmf_…` 键属于 `header_fields` 与 `ZHIBANG_CONTRACT_POLICY_FIELDS`，不要混用。旧配置里的 `gift_flag` 仍可加载，但已停用，不再映射、不再写报文、也不再告警。
- 内置默认配置（`zhibang-contract-defaults.json`）只配置 `points` 与业务类型（4102）。优惠政策（4089）、单件/合计返利（4092/4093）、单件/合计运费（4090/4091）、运费支付方式（4088）和物流公司（4023）要写必须显式配置：出厂默认不开，升级不会自动开始往客户 ERP 写。返利两列（4092/4093）一旦映射就每行都写：无返利规则的行、赠品行写 `0.00`，不拿空值占位；单件返利 = 行返利 ÷ 数量，数量为 0 时写 `0.00`。运费两列无运费的行仍不写 4090/4091，未选承担方式不写 4088（都不拿 `0.00` 占位）。
- 内置默认配置的 `header_fields` 只映射销售人员（`SeleManName`）。合同头业务类型已从产品口径移除：旧配置里的 `header_fields.business_type` 仍可加载，但不再写入、不再校验、也不再告警。

## 写入语义与回查告警

- 建议性键随合同报文明细行提交，但**不参与关联前的严格核对**（严格键语义不变：回查不一致仍拒绝关联）。
- 明细自定义列（业务类型、优惠政策、返利/运费四列、运费支付方式）例外：业务类型（4102）仍随 add 报文提交但被智邦忽略；优惠政策（4089）与五列桥接专用列**不提交**，统一在合同新增成功后由 Bridge 老版修改页按**每行值**补写；补写请求成功、回读一致只代表这一列已落库，**合同预览里的桥接列仍固定显示「已提交·待补写」**，不拿「已写入」冒充回读结论；Bridge 失败或三态不一致照常记录告警并提示人工补填。
- 非桥接的明细键（如仓库、积分等严格列）保持原有语义：报文带上就显示「已写入/未写入」，不改成「待补写」。赠送标记 `IsGift` 已停传，不再出现于预览或回读告警。
- 合同头业务类型已移除：`header_fields.business_type` 旧配置可加载，但不再发送、不再产生 `kind=header_field` 告警。
- **未映射明细列的告警（不阻断提交）**：本地某行有返利（`line_rebate_cents` 有值）但 `rebate_unit`/`rebate_total` 未映射，或该行运费大于 0 但 `freight_unit`/`freight_total` 未映射时，提交会在订单上落一条 `kind=detail_field` 告警，按单按列去重（每单每列最多一条，不按行刷屏）。告警按实际 `ZHIBANG_CONTRACT_POLICY_FIELDS` 映射输出：配了返利合计或运费参考才说「已写入智邦合同头并在本系统记录」，未配置则说「仅在本系统记录，合同头是否记录取决于合同策略字段配置」，不写成数据丢失，也不无条件保证合同头留痕。只缺单件或合计其中一列时，文案只说明另一列已映射、补写/落库结果以订单回读告警为准，不保证它已成功写入。开单页每行预览用 `contract_detail.mapped` 区分「未映射」（显示「未配置」）与「已映射但本行无值」（显示「无值」）。
- 其余建议性明细键回查时区分三种告警，均只记录不拒绝关联：
  - `kind=detail_field_missing`：回读的明细行里**根本没有这个键**——文案「智邦合同明细回读缺键：<名称>（<键>）——该明细行里没有这一列，请核对键名是否属于该实例」。
  - `kind=detail_field`（回读为空串）：我们写入非空值、回读是空串——键已被实例接受，只是值没落库（页面未填或保存未落库），文案「智邦合同明细回读为空串：<名称>（<键>）——键已存在但值为空…不算缺键」。
  - `kind=detail_field`（值不一致）：键存在、值非空但与提交不一致，文案「智邦已回写明细字段但值与提交不一致：<名称>（<键>）」。
  - 我们没配置或本次没写值的键（报文中没有该键，或值为空）不参与判断。依据智邦 `contract/detail` 的 `Data.contractlist.List`：未填列是「键在、值为空串」，所以**空串不能算缺键**，也不能报成「实例不接受该键」；只有整行都没有这个键才是 `detail_field_missing`。数值列回读是字符串，按数值等价比较。
  - 订单详情与合同预览同样显示上述告警。
- 合同预览每行展示「本地口径」（业务类型、数量、单价、金额、运费、返利）与每个已映射明细字段的智邦回写状态：非桥接列是「已写入/未写入/未映射」，Bridge 补写列（4102、4089、4090–4093、4088、4023）是「已提交·待补写」——后者只表示报文已交给 Bridge，是否落库看订单告警；启动加载的旧配置因缺少 4102 映射而跳过 Bridge 补写时，这些列显示「未补写」。

## 限制与兜底

明细级自 Bridge 2.0.2 起可补写 4102、4089、4090–4093、4088；物流公司（4023，单行文本 max 50）需 Bridge 同时提供物流公司档案列表（`GET /v1/logistics-companies?enabled_only=1`）。优惠政策（4089）在原点实例已是单行文本，由本系统按行生成内容：规则搭赠行写规则名、手工赠送行写「手工赠送」、正常销售行写该行触发的返利类型名（多个用英文逗号拼接、去重），无返利则留空。**内置默认配置不映射 4089**；原点生产需在 `ZHIBANG_CONTRACT_WRITE.detail_fields` 显式加 `"discount_policy": "sysIcusIInheritIdIidI4089"`，否则只在本系统快照/预览留痕，不写智邦。生产可用的兜底口径仍在合同头与明细内置列：

| 兜底位置 | 内容 | 键 |
| --- | --- | --- |
| 明细 `Intro` | 手工赠送行固定「手工赠送」；规则搭赠行前缀（`gift_intro_prefix` 默认「搭赠」）+ 政策文本 | 内置 |
| 明细 优惠政策（需显式映射） | 赠品行写规则名或「手工赠送」；正常行写返利类型名（英文逗号去重） | `sysIcusIInheritIdIidI4089` |
| 合同头 | 订单确认返利金额 | `!B__SysCusmf_0_11001_3972_0` |
| 合同头 | 赠送说明（手工赠送/搭赠分别计数） | `!B__SysCusmf_0_11001_3973_0` |
| 合同头 | 运费参考 | `!B__SysCusmf_0_11001_510_0` |
| 合同头 | 运费承担方式 | `!B__SysCusmf_0_11001_3974_0` |
| 合同头 | 备注（整单备注） | 原生 `Remark` |

**实收金额（`sysIcusIInheritIdIidI4103`）不在配置项内**：其口径（按合同金额、含税或财务调整）尚未确认，默认由智邦计算/财务回填，本系统不写。**建议售价（`suggestsaleprice`）与建议总价（`tpricejy`）是智邦原生只读列**，也不写入。

`contract/add` 的接口帮助中 `contractList` 只列出原生列，未列出上述自定义明细键。**生产实测已经确认：4090/4091/4092/4093/4088 这五列写进 add 会让智邦抛 NRE，必须只走 Bridge；4102 与 4089 可以进 add 但会被静默忽略（4089 现已同样只走 Bridge），IsGift 已不再上传。物流公司（4023）同样只经 Bridge 补写，`fill_detail_fields` 会把它从 add 报文剔除。** 其它建议性键能否真正写进智邦，以目标实例的实际探测结果为准（生产标记测试合同的回读矩阵）。**探测显示不被接受的键不要配置**；已配置但未被接受的键只会产生 `detail_field_missing` 告警，不会影响合同关联。

自定义明细列（4089/4090/4091/4092/4093/4088/4023）经 Bridge 2.0.2 老版「合同修改」页按页面 dbname 一次批量补写，其余建议性键只需按实际键名配置 `detail_fields` 即可生效，代码无需改动。目标实例不认某列时，Bridge 会跳过并在响应 `report.notes` 说明，本系统把它合并进合同明细告警，便于发现列名写错。
