# 参与开发

本仓库以 GitHub Issues 为任务主记录，按「Issue → 独立 worktree/分支 → PR → 独立审阅 → 获批合并」推进。本文写给开发者与自动化代理，业务与部署细节见 [README.md](README.md)、[实施者指南](docs/implementation-guide.md) 和 [容器镜像发布与运维交接](docs/container-release.md)。

## 开始前

- 需要按 `.go-version` 固定的 Go（1.26.11）、GCC 等 C 编译器（原生 SQLite 需要 CGO）、Node.js（按 `.node-version` 固定为 22.24.0）、npm 和 `curl`；正式候选另需原生 Linux x86_64 与 `scripts/toolchain.env` 固定的 musl 1.2.4-2 工具链，先运行 `scripts/check-toolchain.sh`。提交前运行 [scripts/ci.sh](scripts/ci.sh)，发布与运行时门禁见 [docs/container-release.md](docs/container-release.md)。
- 先读 [AGENTS.md](AGENTS.md) 与相关文档，再动代码。
- 不要直接在主工作区开发，也不要在别人的 worktree 或分支上写入。

## 任务与 worktree（Orca 编排）

任务从 Issue 开始，在 Orca 新建的 worktree 里完成：由调度方创建，或自己执行 `orca worktree create --name <任务简称>`。一个任务 = 一个 worktree + 一个分支 + 一个 PR；工作区路径由 Orca 管理，通常在仓库目录之外，不再使用主仓库里的 `target/agent-worktrees/<名字>`（该约定已废弃）。

- 新 worktree 的依赖由仓库根目录 `orca.yaml` 的 `scripts.setup` 自动安装。所需依赖为 `web/` 的 npm 包、Go 模块及本机 C 编译器；缺少工具时请安装后重跑 `npm --prefix web ci --no-audit --no-fund` 和 `go mod download`。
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

提交前在仓库根目录运行 `scripts/ci.sh`，它构建前端，覆盖 Chromium 86 受控产物、手册隔离、前端查询串与页面 SSR 冒烟、发布标签规则、mock 单测、Go 格式与模块校验、vet、GCC 竞态测试、静态 musl 非竞态测试、旧库升级和强制三层 e2e；正式候选只由 `scripts/ci-go.sh` 构建一次并固定 `GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc -tags netgo` 与 `-linkmode external -extldflags -static`。需要本地 Bridge 二进制时设置 `MOCK_TEST_BRIDGE_BIN`，CI 使用固定的公开 Bridge 镜像。镜像与发布候选还需运行 `scripts/go-image.sh`（静态 ELF、镜像内外 SHA/buildinfo、容器与升级烟测），并在原生 amd64 上运行 `scripts/runtime-network-check.sh` 与 `scripts/runtime-compat.sh`；PR/main 上传 14 天保留的 `verified-image` 制品供复核，`runtime-compat.sh` 在 macOS、arm64 或模拟架构上会直接拒绝而非跳过。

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

版本 Tag 由主理在用户确认后创建，格式 `vX.Y.Z`，必须与根目录 `VERSION` 一致。Tag 复用已通过检查的同一 Go 二进制和 `linux/amd64` 镜像，发布 GHCR 与 ACR 两个仓库；运维按 digest 部署。完整规则、需要的 Variables/Secrets、失败处理、持久卷与回滚见 [容器镜像发布与运维交接](docs/container-release.md)。
