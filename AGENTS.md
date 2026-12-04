# AGENTS.md

本文件面向在本仓库工作的自动化代理和开发者。先读本文件和 [README.md](README.md)，再按任务查阅 `docs/`。

## 项目概览

原点销售开单：Rust / Axum 后端 + React（无构建框架，`node build.mjs` 打包）前端，为智邦 ERP 提供销售开单、搭赠/返利试算、审核和合同写入。生产环境通过本地 SQLite 保存订单快照、规则和账号，客户/商品等主数据来自智邦。

## 常用命令

在项目根目录运行：

- `cargo xtask run`：构建前端并以 debug 启动本地演示，默认 <http://127.0.0.1:3000>，账号 `admin` / `demo-sales-admin`。
- `cargo xtask build`：构建前后端，产物 ZIP 输出到 `dist/`。
- `cargo fmt --check`：格式检查。
- `cargo test`：全部 Rust 测试。
- `cargo clippy --all-targets`：静态检查；当前基线有 4 条既有 warning（`src/catalog.rs` needless_borrow、`src/policy_import.rs:625`/`:645` explicit_auto_deref、`src/tests.rs:216` err_expect），不要新增。
- `cd web && node build.mjs`：只构建前端，验证 JSX 编译。
- `node --test mock/zhibang.test.mjs`：智邦模拟服务单元测试。
- `cd web && node --test query.test.mjs pages-smoke.test.mjs`：前端查询串与页面 SSR 渲染冒烟（页面缺 import 会在这里失败，而不是上线白屏）。
- `MOCK_TEST_REQUIRE_BRIDGE=1 node --test mock/contract-flow.test.mjs`：强制三层端到端；bridge 二进制缺失或环境起不来时直接失败，不再跳过。
- `scripts/ci.sh`：本地强制检查，依次跑格式、clippy（warning 数不得超过 4 条既有基线）、Rust 测试、前端构建与 SSR 冒烟、mock 单测、强制三层 e2e；任一步失败立即非零退出并打印失败步骤。
- Windows 本地联调：`./mock/start-local.ps1`，同时启动开单页和模拟智邦。

提交前在仓库根目录运行 `scripts/ci.sh`。该脚本覆盖 `cargo fmt --check`、`cargo clippy --all-targets`、`cargo test`、前端构建、前端 SSR 冒烟、mock 单测和 `MOCK_TEST_REQUIRE_BRIDGE=1` 的三层 e2e；不能运行全量脚本时，至少跑 `cargo fmt --check`、`cargo test` 和前端构建，改动涉及模拟接口或页面组件时再补对应 Node 测试。

## 代码地图

- `src/main.rs`：HTTP 路由、请求校验、订单/试算/审核/查询等主要业务和 SQL。
- `src/catalog.rs`：智邦档案适配、字段映射、合同 payload 组装和策略字段填充。
- `src/contract_write.rs`：智邦合同写入、回查、字段核对。
- `src/reports.rs`：订单、搭赠、返利查询与 Excel 导出。
- `src/freight.rs`：客户商品运费规则。
- `src/rules.rs`、`src/rebate_gift_rules.rs`、`src/rebate_types.rs`：返利/搭赠规则与计算。
- `src/fulfillment.rs`：生产计划与发货记录。
- `src/accounts.rs`、`src/auth.rs`：账号、角色和会话。
- `web/src/main.jsx`：前端主界面、开单、订单管理、弹窗和查询。
- `web/src/ui.jsx`、`web/src/ui.css`：通用组件与样式。
- `mock/zhibang.mjs`：本地智邦模拟服务。
- `migrations/`：SQLite 迁移。

## 智邦 OpenAPI 文档

- 原点生物生产实例在线文档：<http://erp.example.invalid:8080/sysn/view/OpenApi/help.ashx>
- 其他实例：`http://<智邦主机>:<端口>/sysn/view/OpenApi/help.ashx`
- 该页面由智邦按当前实例实时生成，会随实例版本和自定义字段的修改自动更新。新增、改名或删除自定义字段后刷新页面，即可看到新的 `!B__SysCusmf_...` 键及接口参数；不要把旧字段表当成永久事实，也不要在代码或文档里复制一份会过期的完整字段清单。
- 查字段时优先核对「新增合同」接口帮助和实际合同详情返回；配置映射以目标实例的实际响应为准。
- 现场接口记录见 [docs/zhibang-production-plan-api.md](docs/zhibang-production-plan-api.md)，部署与字段映射见 [docs/deployment.md](docs/deployment.md)。

## 关键业务约定

- 金额一律使用整数分存储和传输；展示层再格式化为元。不要用浮点数累加金额。
- 订单提交后保存快照，审核和合同写入都以快照为准，不按当前规则重算历史订单。
- `orders.total_cents` / 合同金额是商品应收，不含运费；运费在快照的 `freight_cents` 中单独记录。
- 运费只写入智邦合同「运费参考」自定义字段（`ZHIBANG_CONTRACT_POLICY_FIELDS.freight_amount`，原点实例键 `!B__SysCusmf_0_11001_510_0`），不写原生 `Extras`，也不计入合同金额。
- 运费承担方式随订单快照保存，只作信息留痕，不改变合同金额口径。未配置合同策略字段映射时仅在本系统保存和显示；配置了映射时写入智邦「运费承担方式」自定义字段（`freight_mode`，原点实例键 `!B__SysCusmf_0_11001_3974_0`）。选项值必须与智邦实例下拉文本一致：公司承担公司自付、公司承担客户代付、客户承担公司代付、客户承担客户自付。
- 合同策略字段当前为四个键：`rebate_amount`、`gift_summary`、`freight_amount`、`freight_mode`，四者必须互不相同。有运费但未映射 `freight_amount` 时应拒绝提交；已配置合同策略字段但缺少 `freight_mode`，且开单选择了承担方式时，也应拒绝提交，不能静默丢字段。未配置整个策略字段映射时，承担方式不写合同，不因此拒绝提交。
- 搭赠商品也要按赠品商品 ID 的客户运费 × 数量计运费；自动搭赠和手工搭赠一致。
- 客户价格方案页是只读镜像查询：金额解析失败的单行显示空价并带原因，不整页报错；方案数上限 300，分页参数越界返回中文错误；页面价格不是实时价（镜像默认 30 分钟刷新，服务端展平结果缓存 60 秒，手动同步后立即失效），下单一律以试算结果为准。
- 销售单位与取价：商品按 `unit_id`/`unit_names`/`unit_prices` 三列暴露销售单位字典；客户专属价方案按单位命中，改选其它单位时按该单位档案价成交。正常行成交价必须大于 0，所选单位无价格时直接拒绝并提示改选单位，不静默按 0 元下单。
- 日期区间筛选使用严格的 `YYYY-MM-DD`，闭区间；数据库 `created_at` 是带 `+08:00` 的 RFC3339，筛选按 `substr(created_at, 1, 10)` 取本地日期，不要用 SQLite `date()` 转 UTC。
- 智邦合同新增接口没有出库状态/发货状态入参；`mZt1`/`mZt2` 只在合同详情中只读返回。不要试图通过合同新增字段伪造履约状态。
- 合同提交不确定时先按订单号/合同号回查，确认上游没有合同后再决定是否重试；不要盲目重复写入。

## 修改约定

- 用户未明确要求时不要 `git commit`、不要改写历史提交。
- 不把智邦凭据、生产客户数据、数据库文件或导出的业务数据写进代码、测试、日志或文档。
- 改后端接口时同步检查前端调用、mock、测试和 `docs/user-guide.md` / `docs/deployment.md` 等相关说明。
- 改前端交互时复用 `web/src/ui.jsx` 的现有组件和 `ui.css` 的样式变量/类，保持现有中文文案风格。
- 新增数据库字段或表时写迁移，并验证旧库可迁移；不要只改测试库。
- 不引入新依赖，除非确有需要且已说明理由。
