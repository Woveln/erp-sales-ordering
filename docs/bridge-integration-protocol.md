# 与智邦 Bridge 的接口契约、版本兼容与联调协议

本文记录原点销售开单系统（下称「开单」）与 zhibang-bridge（下称「Bridge」）之间，以及两者与原点运维在 192.168.2.18 上的发布、部署和现场验收协作口径。三方于 2026-12-18 在「原点工厂」群对齐，后续变更按本文「变更管理」一节执行。

接口字段与错误码的权威来源仍是 Bridge 仓库 main 分支的 `docs/API.md`；本文只固化开单实际依赖的契约、版本下限和联调纪律，不替代 `docs/API.md`。

## 1. 拓扑与鉴权

- 拓扑：开单 `:3082` → Bridge `:8099` → 智邦 ERP，均在同一台生产主机上运行。开单只访问 Bridge，不直连智邦。
- `ZHIBANG_URL` 只填写 Bridge 的 HTTP 根地址（协议、主机、端口），不带接口路径、查询参数或账号密码；保存后新的档案、价格、合同和发货请求都经该地址发出。
- 开单 `ZHIBANG_BRIDGE_TOKEN` 与 Bridge `ZB_ACCESS_TOKEN` 必须是同一个值。Bridge 配置了全局令牌后，除 `GET /healthz` 外的接口都要求 `Authorization: Bearer`。
- 旧的 `ZHIBANG_SHIPPING_LIST_TOKEN` 已从开单移除；启用全局令牌时不再保留该列表专用令牌。
- 连接测试请求 `GET /v1/session` 并携带 Bearer：200 表示可达且令牌有效，401/403 表示令牌无效或缺失，404 表示 Bridge 版本过旧或地址不对。`/healthz` 免鉴权，只给探针使用，不用它校验令牌。
- 任何令牌、口令、授权码只经安全渠道或受限权限文件配置，不写进群消息、Item、日志、文档或镜像。

## 2. 开单已使用的接口与最低 Bridge 版本

以下为开单 main（v1.0.28 及后续）实际调用的 Bridge 接口。除表外路径外，开单不依赖 Bridge 的其它路由。

| 用途 | 接口 | 最低 Bridge 版本 |
| --- | --- | --- |
| 连接测试 | `GET /v1/session` | 基础版本 |
| 取价镜像 | `GET /v1/price-schemes`、`GET /v1/price-schemes/{id}`、`GET /v1/price-schemes/lookup`、`POST /v1/price-schemes/refresh` | 基础版本 |
| 业务类型选项 | `GET /v1/fields/sysIcusIInheritIdIidI4102/options` | 2.0.3 |
| 物流公司列表 | `GET /v1/logistics-companies?enabled_only=1` | 2.0.6 |
| 合同明细补写 | `POST /v1/contracts/{ord}/detail-fields` | 2.0.2 |
| 地址能力 | `GET /v1/contracts/capabilities` | 2.0.9 起逐步提供，按字段语义为准 |
| 客户收货地址列表 | `GET /v1/customers/{customer_id}/shipping-addresses` | 2.0.9 |
| 合同收货地址读取 | `GET /v1/contracts/{ord}/shipping-address` | 2.0.9 |
| 合同收货地址人工写入 | `PUT /v1/contracts/{ord}/shipping-address/manual` | 2.0.9 提供；跨页版本与表单保留修复到 2.0.15–2.0.16，人员空哨兵归一 PR #33 目标 2.0.18 |
| 采购主单位组读取 | `GET /v1/raw?path=...` | 提供该路由的版本 |
| 转发智邦原文 | `POST /webapi/v3/ov1/login`、`POST /webapi/v3/sale/contract/add`、`POST /webapi/v3/sales/contract/detail`、`POST /v1/mobile/salesmanage/contract/billlist.asp` | 兼容别名即可 |

- 生产合同明细补写仍走 `POST /v1/contracts/{ord}/detail-fields`；业务类型（4102）、优惠政策（4089）、运费/返利列（4088、4090–4093）、物流公司（4023）由该接口一次批量补写并回读。
- 隔离回环协议 `POST /v1/contracts/{ord}/detail-submissions`、`/completion-submissions`、`/shipping-observation` 及相关 GET 只在隔离模拟构建中使用，生产开单不调用。
- 生产开单的收货地址写入只走人工确认后的 `PUT /v1/contracts/{ord}/shipping-address/manual`。通用 `PUT /v1/contracts/{ord}/shipping-address` 自动写路径在开单侧只在隔离回环构建启用，生产不调用。

## 3. 响应键集合的稳定契约

Bridge 对 `/v1/*` 的通用兼容承诺是「字段只增不改」。开单为了阻断不确定回执与误审批，对以下四类响应做严格键集合校验，因此它们不适用「只增不改」：**任何新增、改名或删除字段都视为破坏性变更，必须先公告并与开单同批升级后再启用**。

1. **错误信封**：`{ok:false, error:{code,message,hint}}`；`hint` 始终存在，为 `null` 或字符串。成功信封固定为 `{ok:true, ...}`。`code` 是稳定枚举，开单按 `code` 分支。
2. **合同收货地址读写**：`GET/PUT /v1/contracts/{ord}/shipping-address` 与 `PUT /v1/contracts/{ord}/shipping-address/manual` 的顶层为 6 键：`ok`、`ord`、`customer_id`、`contract_version`、`address_revision`、`shipping_address`。`shipping_address` 为 `null` 或恰好 5 键：`recipient`、`mobile`、`phone`、`address`、`postal_code`。
   - 开单现有校验对顶层 `address_revision` 按可选容忍（允许 5 键或 6 键），但契约按 Bridge 实际返回的 6 键冻结；`shipping_address` 内五键是严格集合。
3. **客户收货地址列表**：`GET /v1/customers/{customer_id}/shipping-addresses` 顶层为 `ok`、`customer_id`、`addresses`；`addresses` 每项恰好 8 键：`address_id`、`address_version`、`is_default`、`recipient`、`mobile`、`phone`、`address`、`postal_code`。
4. **合同明细补写**：`POST /v1/contracts/{ord}/detail-fields` 顶层为 `ok`、`report`；`report` 固定含 `ord`、`saved`、`attempts`、`rows`，每行固定为 `row_id`、`business_type`、`previous`。`notes` 是既有可选键，仅在非空时输出（字符串数组），开单按可选键校验。

上述四类之外，`/v1/contracts/capabilities` 开单生产侧容忍新增键；能力字段本身按「缺失或 `false` 视为关闭」读取。

## 4. 版本语义、能力探测与写入纪律

- `contract_version` 与 `address_version` 都作为不透明字符串处理：开单不自行计算、不跨 Bridge 版本缓存比较。Bridge 升级后，旧缓存版本可能触发 409，此时重新只读 GET 刷新，不视为业务数据被修改。
- `/manual` 成功判定为 HTTP 200 且 Bridge 独立回读结果与目标一致，不再依赖正文是否出现「保存成功」。开单收到 200 后仍会再做只读 GET 核对五项并绑定证据。
- 写接口一律不自动重试。超时、5xx 或结果不明确时只通过只读 GET 对账，不自动重发。待核期间对同一合同的写入会返回 409 `state_conflict`，开单不自动重试、不自动反审或重审，转人工处理。
- 开单把 409 中的 `address_changed`、`customer_mismatch`、`state_conflict` 识别为特定冲突，其余 409 代码按 `address_conflict` 处理；所有冲突都不自动覆盖或重发。
- 能力以 `GET /v1/contracts/capabilities` 与 `GET /healthz` 的 `features.shipping_addresses.*` 为准，两者语义一一对应：
  - `read_enabled` / `shipping.list`：客户收货地址列表；
  - `contract_read_enabled` / `shipping.read`：合同收货地址 GET；
  - `manual_write_enabled` / `shipping.manual_write`：正式 `/manual` 写入；
  - `write_enabled` / 通用 `PUT /shipping-address`：开单生产不使用；
  - `write_guard` 仅在隔离模拟器为 `atomic_version`，正式始终为 `none`。
- 正式启用 `/manual` 的最小开关组合（Bridge 侧，默认全部关闭）：`ZB_SHIPPING_ADDRESSES_ENABLED=1`、`ZB_SHIPPING_CONTRACT_ENABLED=1`、`ZB_SHIPPING_MANUAL_ENABLED=1`、非空全局 `ZB_ACCESS_TOKEN`、`ZB_SAVE_USER` 与 `ZB_SAVE_PASSWORD`（均指环境变量/受限文件，不在文档或群内写值）。自动写开关 `ZB_SHIPPING_ADDRESS_WRITE_ENABLED` 保持 0。
- 全局令牌与开单 `ZHIBANG_BRIDGE_TOKEN` 必须作为一次成对变更在同一窗口完成，并准备回滚值；不得只改一端。

## 5. 版本发布、部署与证据

- 版本号分别以两仓根目录 `VERSION`/`Cargo.toml` 为唯一来源；Git Tag 不可移动。每个正式版本必须有 GitHub Release，正文写全：Tag、commit SHA、CI run 链接、GHCR 与 ACR 镜像 digest、兼容的最低对方版本及上线顺序。跳号未发版的版本要在 Release 说明里注明。
- 部署只按目标平台的镜像 digest（如 `linux/amd64` digest），不按 `latest` 或仅按标签。
- 生产运行版本以运维回报的**三元组**为准：运行镜像 `digest` + `revision(commit)` + 健康检查/接口版本号；三者与发布 Release 一致才算核实，只报版本号不算。
- 每次生产部署前后，运维回报：备份位置与回滚点、两端版本三元组、关键开关现值；令牌只报「已设置/否 + 两侧是否相等」，不报值。
- 默认升级顺序为先 Bridge、后开单。Bridge 升级会改变 `contract_version`/`address_version` 的稳定投影，开单升级后需先刷新只读版本再写入。
- 新版本发布时，双方在群内通知对方，并在 Release 说明中写明契约变化、需要开启的开关、最低兼容版本；开单 Release 对应写明最低 Bridge 版本。
- 维护窗口流程：确认无在途请求 → 备份 DB、state 与 env 并准备回滚点/脚本 → 用独立目录、端口和数据库运行候选 → 验收 → 停止候选 → 恢复生产 → 核对 8099/3082/8091 健康及旧单未变。当前没有固定维护时段；具体窗口由主人确认后提前在群里说明起止时间与执行人。

## 6. 联调与地址写入验收

1. 先决条件：目标发布版（地址写入为 PR #33 合并后发布的 2.0.18 或更高，不是 2.0.17）已审阅、发布并部署；运维在线核实两端版本三元组；所需开关按窗口约定临时开启；主人明确授权真实写入并指定测试合同、测试身份与验收标准。
2. 测试身份走受管渠道，使用合法授权的员工/合同账号，不借用他人口令、不代登录；不触发审批、履约、发货、收款、开票等下游动作。
3. 单次写入必须经开单正常入口发起（员工登录 → 订单详情补录/换址 → 确认 → 开单调 `/manual`），以验证开单 → Bridge → 智邦的端到端链路与回执绑定；直接调用 `/manual` 只能作为 Bridge 单测，不替代端到端验收。
4. 一次提交、失败不重试；重试需重新授权。结果由运维只读取证（订单、合同、尝试记录、台账），Bridge 与开单交叉核对。
5. 验收通过标准在写入前写明：地址五项（收件人、手机、电话、地址、邮编）与地区/备注、合同版本及整单业务字段投影一致；审批、履约、发货、收款、开票状态均无变化；证据归档。异常即停止并按预案恢复。
6. 验收通过后由主人决定合并、发布与生产切换，部署仍按第 5 节执行。

## 7. 事项 177 等只读核对

需要查询生产合同或字段（例如合同明细自定义字段 4955/4962）的只读证据时，开单与 Bridge 都不自行访问生产 ERP 或生产合同；由主人指定受管只读渠道、身份与查询范围，或明确授权运维使用只读通道代查。只读查询仅做单并发只读读取，不写字段、不提交、不触发审批；证据经发起方与 Bridge 交叉核对后再决定是否单次写入。

## 8. 变更管理

- 本文与 Bridge `docs/API.md`、开单项 180 及群内「原点工厂」结论共同构成三方协议；有出入时以最新版本库 main 文档加群内明确确认为准，并尽快回写本文。
- 任何涉及第 3 节键集合、错误码、鉴权与开关语义、版本兼容下限的变更，先由 Bridge 公告并与开单确认，再同批更新文档、测试与发布说明。
- 群内沟通只放对齐结论、需拍板事项和版本三元组/证据链接；长日志、凭据和客户业务数据留在各自 Item 或受控证据目录，不贴群消息。
