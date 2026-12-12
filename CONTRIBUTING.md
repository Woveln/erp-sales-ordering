# 参与开发

本仓库以 GitHub Issues 为任务主记录，按「Issue → 独立 worktree/分支 → PR → 独立审阅 → 获批合并」推进。本文写给开发者与自动化代理，业务与部署细节见 [README.md](README.md)、[实施者指南](docs/implementation-guide.md) 和 [容器镜像发布与运维交接](docs/container-release.md)。

## 开始前

- 需要 Rust（edition 2024，rustc ≥ 1.85）、Node.js 22、npm 和 `curl`；提交前运行 [scripts/ci.sh](scripts/ci.sh)。
- 先读 [AGENTS.md](AGENTS.md) 与相关文档，再动代码。
- 不要直接在主工作区开发，也不要在别人的 worktree 或分支上写入。

## 任务与 worktree（Orca 编排）

任务从 Issue 开始，在 Orca 新建的 worktree 里完成：由调度方创建，或自己执行 `orca worktree create --name <任务简称>`。一个任务 = 一个 worktree + 一个分支 + 一个 PR；工作区路径由 Orca 管理，通常在仓库目录之外，不再使用主仓库里的 `target/agent-worktrees/<名字>`（该约定已废弃）。

- 新 worktree 的依赖由仓库根目录 `orca.yaml` 的 `scripts.setup` 自动安装（web 依赖 + `cargo fetch`）；缺工具时按 [AGENTS.md](AGENTS.md) 的环境自检提示补齐，初始化失败可在 worktree 根目录重跑等价的 `npm ci` / `cargo fetch`。
- 只写自己的 worktree 和分支；不同成员不共用可写目录并发改文件。每个 worktree 用自己的端口、数据库和 `target/` 构建产物。
- 不动别人的工作区：不 `pull`/`reset`/`clean`/`stash` 他人改动，不覆盖未提交内容。
- 开工前用 `git status --short` 只读核对；rebase/合并到最新 `main` 由本人或主理协调。

## Issue

- 群内需求由开单主理整理成 Issue；也可以由用户在 GitHub 直接创建后通知团队。团队不自动监听 Issue。
- 创建 Issue 用 `.github/ISSUE_TEMPLATE/` 中的模板，至少写清：问题/目标、范围、角色与复现条件、唯一负责人、可核验的验收条件、测试要求、迁移/兼容/回滚风险、关联 Issue。
- 实施前把 Issue 编号、负责人、状态、PR 与阻塞同步到群任务板；没有编号时写“待建 Issue”，不得虚构。
- 一个 Issue 一个唯一负责人；需要多人协作时拆成子 Issue 或由主理转派。

## 分支与提交

- 分支名：`feat/...`、`fix/...`、`chore/...`、`docs/...`、`test/...`，从最新的 `main` 切出（Orca 新建 worktree 默认基于 `main`）。
- 提交信息使用中文简述，加类型前缀，例如 `fix: 报价失效时拒绝旧试算提交`；一次提交只做一件事。
- 不直接推 `main`，不改写已共享历史，不强推他人分支。
- 只有用户明确要求时才对客户环境、生产服务或远端做写操作。

## PR 与独立审阅

- PR 关联 Issue（`Closes #N`），并按 `.github/pull_request_template.md` 填写：变更范围、交互变化、金额/权限/客户隔离影响、测试记录（分别列已跑/未跑）、迁移/兼容/回滚、未覆盖环境、脱敏截图。
- 作者不得自审、自 Approve；由另一名成员独立审阅。多个 Bot 或共用账号不等于多个 GitHub 身份，不得冒充独立账号 Approve，也不得绕过分支保护。
- 合并、发布 Tag、发版与生产部署须按当前授权确认；未确认时停在 PR。
- PR 的普通检查不持有发布凭据；镜像构建与发布只在版本 Tag 触发，见 [容器镜像发布与运维交接](docs/container-release.md)。

## 测试门禁

提交前在仓库根目录运行 `scripts/ci.sh`，它覆盖格式检查、clippy（warning 不得超过 4 条既有基线）、Rust 测试、前端构建与 Chromium 86 兼容检查、前端查询串与页面 SSR 冒烟、mock 单测和强制三层 e2e。

- 本机若装有 kache（见 [AGENTS.md](AGENTS.md) 的「构建缓存（kache）」），`scripts/ci.sh` 里的 Rust 编译会走缓存：首次跑在填充缓存，之后的 worktree 更容易命中；首次慢不等于门禁变严，缓存未命中也不影响检查结果。
- 只改前端时至少运行：`cd web && npm ci && node build.mjs` 与 `cd web && node --test query.test.mjs pages-smoke.test.mjs`。
- 三层 e2e 需要 `../zhibang-bridge` 的二进制，或用 `MOCK_TEST_BRIDGE_BIN` 指定；缺环境时 CI 直接失败，不用跳过代替通过。
- 跑不了的检查如实写进 PR 的“未跑及原因”，不要宣称未执行的验收通过。

### 浏览器兼容性

360 极速模式的最低内核目标为 Chromium 86。`web/build.mjs` 对最终浏览器 JS、打包进来的依赖和 CSS 使用 esbuild 的 `chrome86` 目标。构建脚本、手册打包工具和测试在 Node.js 上运行。

在仓库根目录执行 `node web/build.mjs && node --test web/chrome86-artifacts.test.mjs`。检查从 `web/dist/index.html` 读取带指纹的 JS/CSS 入口，以 esbuild 比较产物规范化前后的目标降级差异，并验证能拒绝未降级的语法样例。版本 Tag 复用同一套 CI，镜像构建也检查实际进入镜像的前端产物。

esbuild 只处理它识别的语法和 CSS 转换。浏览器运行时 API 由现有前端用例模拟缺失后验证，新增 API 需核对 Chromium 86 支持情况，并为受影响流程补充回归用例。Node 测试无法覆盖 360 客户端的真实解析、DOM 行为、样式布局和兼容模式，现场验收需使用目标内核。

## 数据与安全

- 不把智邦凭据、生产客户数据、数据库文件、导出业务数据或内网地址写进代码、测试、日志、文档、Issue 或 PR。
- 截图和示例使用演示或 Mock 数据并注明“模拟”；确需现场信息时先脱敏。
- 凭据只走 GitHub Secrets 或受控安全机制，不写进仓库、镜像层或日志。
- 普通联调使用隔离库和 Mock；真实 ERP 写入与生产变更另行授权。

## 发布

版本 Tag 由主理在用户确认后创建，格式 `vX.Y.Z`，必须与 `Cargo.toml` 的 `version` 一致。Tag 触发最小镜像构建并发布 GHCR 与 ACR 两个仓库；运维按 digest 部署。完整规则、需要的 Variables/Secrets、失败处理、持久卷与回滚见 [容器镜像发布与运维交接](docs/container-release.md)。
