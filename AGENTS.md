# AGENTS.md

本文件是人和任意 agent 进入本仓库的入口，也说明 Orca worktree 编排在本仓库怎么用。先读本文件、[README.md](README.md) 和 [CONTRIBUTING.md](CONTRIBUTING.md)，再按任务查阅 `docs/`。

## 项目概览

原点销售开单：Rust / Axum 后端 + React（无构建框架，`node build.mjs` 打包）前端，为智邦 ERP 提供销售开单、搭赠/返利试算、审核和合同写入。生产环境通过本地 SQLite 保存订单快照、规则和账号，客户/商品等主数据来自智邦。

## Bridge 依赖边界

本仓库通过 `ZHIBANG_URL` 只访问 `zhibang-bridge`，不直接访问智邦。当前必须保留并联调的 Bridge 能力包括健康与会话、客户/商品/合同转发、字段选项、物流公司、价格方案、合同地址读写与提交账本、明细字段写入、完成提交、地址观察和 `/v1/raw` 排障读取。

Bridge 是独立仓库和独立发布单元。不要把两个仓库直接改成 monorepo，也不要在销售端复制 Bridge 代码。跨仓修改时，各自在独立 worktree 建分支和 PR，再用固定 Bridge tag/commit 做本地联调。删除 Bridge 接口前必须证明销售端无调用、Bridge 测试和文档无依赖、兼容策略已记录，并完成销售端全量测试和三层联调。

本地联调顺序是先启动 Bridge，再把 `ZHIBANG_URL` 指向 Bridge，最后启动销售端。生产凭据只通过受管环境注入，不写入仓库、日志或测试。

## 工作区与编排

任务由 Orca worker 在独立 worktree 里完成：**一个任务 = 一个 worktree + 一个分支 + 一个 PR**。

- 新建 worktree 用 Orca（`orca worktree create`，或由调度方/主理创建），工作区路径由 Orca 管理，通常在仓库目录之外。**不要**在主仓库里自己 `git worktree add` —— 旧的 `target/agent-worktrees/<名字>` 约定已废弃，不要再新增或往里面提交。
- 主工作区保持 `main`、干净：不在主工作区里开发、不提交、不跑会写文件或改数据库的脚本。
- 只写自己的 worktree 和分支。不动别人的工作区：不 `pull`/`reset`/`clean`/`stash` 别人的改动，不覆盖未提交内容，不在别人的分支上提交。
- 每个 worktree 用自己的端口、数据库和 `target/` 构建产物，互不共享：`SALES_PORT` 换空闲端口，`SALES_DB_PATH` 指向本 worktree 内的独立 SQLite 文件，Cargo 构建产物落在本 worktree 的 `target/`。不要连别人的库、也不要共用同一个 `data/`。
- 开工前先用 `git status --short` 只读核对当前 worktree 状态，再动手。
- 分支从最新 `main` 切出，命名与提交规则见 [CONTRIBUTING.md](CONTRIBUTING.md)；改动只通过 PR 合入，合并由用户本人操作。

## 新建 worktree 的自动初始化

仓库根目录的 [`orca.yaml`](orca.yaml) 定义了新 worktree 的初始化脚本，Orca 每次新建 worktree 时自动执行（仓库设置 `setupRunPolicy=run-by-default`）。

- `scripts.setup` 只做「环境自检 + 装依赖 + 预热」：设定 `set -euo pipefail`、幂等可重复，**不**启动服务、**不**跑完整构建、**不**跑 `cargo test`，通常几分钟内完成。
- 环境自检项：`node`（要求 Node.js 22+）、`npm`、`rustc` ≥ 1.85（edition 2024）与 `cargo`、`curl`。缺哪个就打印中文提示（缺什么、装什么版本）并非零退出，不会在环境不全时继续装依赖。
- 依赖准备：`cd web` 后按 lockfile 执行 `npm ci --no-audit --no-fund`（无 `web/package-lock.json` 时 `npm install --no-audit --no-fund`）；在根目录执行 `cargo fetch --locked`（无 `Cargo.lock` 时 `cargo fetch`），不修改 `Cargo.lock`。
- 脚本在**新 worktree 根目录**用 shell 执行，可用 `ORCA_ROOT_PATH`（主仓库路径）、`ORCA_WORKTREE_PATH`（新 worktree 绝对路径）、`ORCA_WORKSPACE_NAME`。脚本里不写本机绝对路径，macOS / Linux 的 bash 都要能跑。
- `setupAgentStartupPolicy: wait-for-setup`：agent 等初始化结束（成功或失败）后再启动，避免依赖还没装好就开始跑命令；初始化失败时 Orca 不会启动 agent，先看 Setup 终端的报错。
- 三层 e2e 需要的 zhibang-bridge 二进制不在自动安装范围内：脚本只检查 `MOCK_TEST_BRIDGE_BIN` 或 `<主仓库>/../zhibang-bridge/target/debug/zhibang-bridge` 并打印提示，缺失不会让初始化失败。

初始化失败（或想手动确认）时，按脚本打印的提示补齐缺的工具，然后在 worktree 根目录重跑等价命令：

```text
cd web && npm ci --no-audit --no-fund
cargo fetch --locked
```

没有 `web/package-lock.json` 时用 `npm install --no-audit --no-fund`；没有 `Cargo.lock` 时用 `cargo fetch`。Orca 里也可以对这个仓库/worktree 重新执行 setup（等同于重跑 `orca.yaml` 的 `scripts.setup`）。

## 构建缓存（kache）

一个任务一个 worktree，每个 worktree 又有自己的 `target/`，依赖和 crate 会被重复全量编译。kache 把 Rust / C / C++ 的编译产物做成内容寻址缓存，按输入内容命中，跨 worktree、跨 checkout 复用；本仓库是 bin crate，kache 在 macOS / Linux 默认也会缓存 Rust 可执行文件和 build script 的运行结果，所以同样有收益（sccache 不缓存可执行文件和链接器产物）。

安装是**机器级一次性配置**，不写进仓库，CI 也不使用：

```text
# 方式一：从 kache 的 GitHub release 下载 kache-<target-triple>.tar.gz，
#         解压后把 kache 和 kache-engine 两个文件一起放进 ~/.local/bin。
# 方式二：需要 rustc >= 1.95
cargo install kache --locked

kache init          # 写入用户级 ~/.cargo/config.toml（[build] rustc-wrapper = "kache" 等），不改仓库
kache doctor --probe
```

- `kache init` 会改用户级 `~/.cargo/config.toml`（以及 C/C++ 的 `[env]`），**不改本仓库**：执行后 `git status` 应保持干净。不想装登录服务或改 shell 时用 `kache init --no-shell --no-service`。
- `kache doctor --probe` 会做一次真实编译来验证链路，只在安装/排查时手动跑；`orca.yaml` 的 `scripts.setup` 只跑不做编译的 `kache doctor`。
- 缓存目录默认在用户缓存区（macOS `~/Library/Caches/kache`），在 APFS 上用 reflink + hardlink 复用，默认按磁盘 5% 给预算；守护进程按需启动。

怎么确认在工作：

- `kache stats`：命中率、节省的编译时间、缓存占用。第一次跑通常是全 miss，属于「填充缓存」，不代表配置有问题。
- `kache explain`：某个 crate 或最近一次构建为什么没命中（输入变了、来自另一个 checkout 等）。
- `kache monitor`：实时看构建与缓存命中情况。

临时不用 kache：在命令前用空 wrapper 覆盖用户配置，例如 `RUSTC_WRAPPER= cargo test`；要长期关掉就改 `kache init` 写进 `~/.cargo/config.toml` 的配置。

卸载 kache 时记得同时删掉 `~/.cargo/config.toml` 里的 `[build] rustc-wrapper`：配置还在、`kache` 却不在 PATH 时，cargo 连 `cargo fetch` 都会报 `could not execute process \`kache ...\``（此时用 `RUSTC_WRAPPER= cargo fetch` 可以临时绕过）。

CI 与门禁：

- `.github/workflows/ci.yml` 不使用 kache，跑在 GitHub runner 上，本地缓存不会影响 CI 结论。要在 CI 里启用需要另开 Issue，在 workflow 里安装并配置 `kache sync` 远端。
- 缓存只影响编译速度，不影响产物语义：`Cargo.lock`、`target/` 的内容和测试结果口径都不变，`scripts/ci.sh` 的门禁也不变。

## 常用命令

在 worktree 根目录运行：

- 初始化（等价于 `orca.yaml` 的 `scripts.setup`）：`cd web && npm ci --no-audit --no-fund`，然后回到根目录 `cargo fetch --locked`。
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

提交前在 worktree 根目录运行 `scripts/ci.sh`。该脚本覆盖 `cargo fmt --check`、`cargo clippy --all-targets`、`cargo test`、前端构建、前端 SSR 冒烟、mock 单测和 `MOCK_TEST_REQUIRE_BRIDGE=1` 的三层 e2e；不能运行全量脚本时，至少跑 `cargo fmt --check`、`cargo test` 和前端构建，改动涉及模拟接口或页面组件时再补对应 Node 测试，并把没跑的原因写进 PR。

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
- 自动搭赠按触发它的正常销售商品主单位运费和赠品数量计费；手工赠送按赠品商品默认运费计费。员工在正常销售行手填运费后，成功保存订单会将其按冻结单位比例精确换算并更新该客户、该商品的主单位默认费率，无需审批；多条同商品正常行有效主单位费率不一致时试算拒绝。
- 客户价格方案页是只读镜像查询：金额解析失败的单行显示空价并带原因，不整页报错；支持分页查询，不按方案总数拒绝，分页参数越界返回中文错误；页面价格不是实时价（镜像默认 30 分钟刷新，服务端展平结果缓存 60 秒，手动同步后立即失效），下单一律以试算结果为准。
- 销售单位与取价：商品按 `unit_id`/`unit_names`/`unit_prices` 三列暴露销售单位字典；客户专属价方案按单位命中，改选其它单位时按该单位档案价成交。0 元不等于赠送：只有业务类型「赠送」是赠品；业务类型「样品」允许 0 元且仍是正常行；正常/促销 0 元直接返回可读 400；所选单位没有价格（null）仍拒绝并提示改选单位。
- 赠送只由行级业务类型（智邦 4102）表达：业务类型选「赠送」即按赠品处理并强制成交价 0；0 元本身不再触发赠送（样品可 0 元且 `gift=false`）。独立的赠送标记 `gift_flag` / 智邦 `IsGift` 不再上传，合同头业务类型不再展示、校验或写入。同一单允许同一商品任意多行（如「A 正常销售 + A 促销」「A 正常销售 + A 赠品」），业务类型各行独立，不再按商品去重；新赠品保留在 items/快照行（按 row_key 区分），manual_terms.gifts 只兼容旧数据：读取旧快照时把每条旧 gift 单向展开成 items 赠品行（补 legacy-gift-N 行标识，快照行标 legacy_gift），不再按商品/数量吞并 items 行；草稿/订单保存后旧 gifts 清空，只留 items 一种表示。
- 赠品展示区分「手工赠送」与「搭赠」：快照/明细行 `gift=true` 且 `rule_source == "manual"` 是手工赠送（含旧 `manual_terms.gifts` 迁移行），界面标签、合同明细 `Intro` 前缀用「手工赠送」；规则自动产生的赠品行 `rule_source` 为规则来源，标签和 `Intro` 用「搭赠」。两者 4102 仍都写「赠送」，统计口径与金额不变；合同 `gift_summary` 分别计数后再拼一句话。
- 日期区间筛选使用严格的 `YYYY-MM-DD`，闭区间；数据库 `created_at` 是带 `+08:00` 的 RFC3339，筛选按 `substr(created_at, 1, 10)` 取本地日期，不要用 SQLite `date()` 转 UTC。
- 智邦合同新增接口没有出库状态/发货状态入参；`mZt1`/`mZt2` 只在合同详情中只读返回。不要试图通过合同新增字段伪造履约状态。
- 合同提交不确定时先按订单号/合同号回查，确认上游没有合同后再决定是否重试；不要盲目重复写入。

## 修改约定

- 只能在 PR 里改：分支推自己的 worktree 分支，不直接推 `main`。作者不得自审、自 Approve，合并只能由用户本人操作。
- 除任务明确要求提交或开 PR 外，不要自行 `git commit`，不要改写历史提交。
- 提交前按 [CONTRIBUTING.md](CONTRIBUTING.md) 在 worktree 根目录跑 `scripts/ci.sh`；跑不了全量的按该文件列出的最小集合执行，并在 PR 的「测试记录」里写明原因，不得把未跑的检查写成已通过。
- 不把智邦凭据、生产客户数据、数据库文件或导出的业务数据写进代码、测试、日志或文档。
- 改后端接口时同步检查前端调用、mock、测试和 `docs/user-guide.md` / `docs/deployment.md` 等相关说明。
- 改前端交互时复用 `web/src/ui.jsx` 的现有组件和 `ui.css` 的样式变量/类，保持现有中文文案风格。
- 新增数据库字段或表时写迁移，并验证旧库可迁移；不要只改测试库。
- 不引入新依赖，除非确有需要且已说明理由。
