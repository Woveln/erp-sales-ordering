# 容器镜像发布与运维交接

本文说明版本 Tag 触发的容器镜像构建、GHCR 与 ACR 双仓发布、失败处理，以及移交原点运维部署时需要的 digest、持久卷、备份和回滚信息。CI 只构建和发布镜像，不自动部署生产；合并、正式 Tag、发版与生产变更仍须用户明确确认。

镜像实现见 Issue #2（`Dockerfile`、`.dockerignore`、`.github/workflows/ci.yml`、`scripts/container-smoke.sh`）。本文的运行契约已按 Issue #2 当前 Dockerfile 对齐（alpine 运行镜像、uid 10001、数据目录 `/data`、curl 探活 `/api/health`）；本地容器烟测由 Issue #2 执行并以其结果为准，本文不把尚未发生的结果写成已实测，真实服务器部署仍由原点运维另行验证。

## Go 候选镜像验证

下文的发布流程仍适用于根目录 `Dockerfile` 构建的 Rust 镜像。迁移期间，PR 和 `main` 的 `check` 还会在 GitHub 托管的 `ubuntu-24.04` x64 Runner 上本地加载、烟测并删除 Go 候选镜像。这个步骤只使用原有只读权限，不推送镜像。版本 Tag 继续使用原发布流程。

本地复现需要 Linux amd64、Ubuntu 24.04、Go 1.26.x、GCC、Docker BuildKit、Node.js 22 和原 Rust 工具链。从工作流 `BRIDGE_IMAGE` 指定的镜像按 digest 提取 `/usr/local/bin/zhibang-bridge`，将 `MOCK_TEST_BRIDGE_BIN` 导出为其可执行文件的绝对路径；冻结差分另需 `lsof`、Python 3 和可用的 git 对象访问。在仓库根目录依次运行以下命令。

```bash
npm --prefix web ci --no-audit --no-fund
bash scripts/ci.sh
bash scripts/ci-go.sh
bash scripts/go-parity.sh diagnose
bash scripts/go-image.sh
```

- `ci-go.sh` 复用 Rust 基准、前端资源及 Bridge。开启 CGO，以 `-buildvcs=true` 构建 `target/sales-go` 并核对真实 `vcs.revision`、`vcs.modified=false` 和入口包，执行格式检查、模块校验、vet 和带竞态检测的测试。单独启动 Rust 参考栈核对目录及合同，用两个二进制验证新库和 v16 库双向升级与回退。随后通过 `MOCK_TEST_SALES_BIN` 指定本次构建的 `target/sales-go`，强制跑托管三层测试。`--sales-bin` 优先于该变量，两者均未指定时沿用 Rust 默认路径。
- `go-parity.sh` 用同一 `target/sales-go` 运行冻结 #81 套件。它在 `RUNNER_TEMP` 创建仅含两个固定提交对象的独立临时仓库，核对 Rust 基线 `60670ba` 与套件提交 `ebe4159` 除 `tests/parity/` 外无差异，并检出冻结提交；不注册共享 worktree，退出只清理自建目录。脚本用冻结源码构建 Rust release；前端源码一致时复用主工作树产物，否则在冻结树重建，并生成候选/Rust/Bridge 摘要清单及日志，要求 22 项全通过。官方 job 运行 `compare`，额外复核 `target/sales-go.sha256`、清单摘要及结束时产物未变，清单带 `origin=ci` 和当前 run URL；PR 事件下的候选提交是 GitHub 合并提交，脚本从 `vcs.revision` 读取并与 `GITHUB_SHA`、检出 HEAD 核对，要求两个父项中的第二父项等于 PR head 并记录实际父项与 PR base，不伪造戳记。本地只能运行 `diagnose`，其清单来源为 `local`。
- `go-image.sh` 复查 Chromium 86 产物及手册隔离。`docker/go.Dockerfile` 的专用忽略文件只放行该二进制、`web/dist` 与 `web/private`。Ubuntu 24.04 运行层提供 glibc、curl 和 CA，沿用 uid/gid 10001、`/data` 和健康检查。脚本核对平台、动态库及镜像内外 SHA-256，记录镜像 ID 与 RepoDigests（本地加载未推送时通常为空），再跑完整 `container-smoke.sh`。
- Go 只按 `go.mod` 与 `go.sum` 的组合哈希恢复模块下载目录，关闭 `setup-go` 自动缓存。仅在 `main` 推送且检查成功、未精确命中时保存一次。源码变化会重新构建程序，编译缓存和候选镜像层均不上传。

后续获准切换时，将 Go 验证扩展到版本 Tag，把同次通过烟测的单平台镜像连同校验值交给发布任务，核验后按 `release-tags.sh` 生成的标签推送。保留版本校验、GHCR 按 digest 拉回烟测、ACR `--prefer-index=false` 复制及逐标签 digest 比对。切换前完成旧库备份和回退演练，保留上一版 Rust 镜像 digest。

## 本次发布（v1.0.0）

- 本次目标版本为 `v1.0.0`，与 `Cargo.toml` 的本包版本 `1.0.0` 一致；用户已明确要求本次发布并构建 `v1.0.0`，因此本次 Tag、GHCR/ACR 双仓发布及发布所需 PR 合入不再逐项索要授权。
- 该授权只覆盖本次 `v1.0.0`，不是对所有未来版本的长期授权。后续每个正式版本仍需用户逐次确认后才能合并发布改动、创建并推送 Tag。
- 生产部署、生产迁移和真实 ERP 写入不在本次授权内，仍由原点运维在获得确认后按 digest 执行。

## 触发与版本

- 推送版本 Tag（`vX.Y.Z` 或 `vX.Y.Z-预发布`）或在对应标签上手动校验才发布镜像。`main` 上的提交跑检查和依赖预热，PR 只跑检查，两者均不发布镜像、不持有发布凭据。
- Tag 必须与 `Cargo.toml` 的 `version` 严格一致（`v1.0.0` ↔ `version = "1.0.0"`）；格式或版本不一致时工作流在构建前失败。
- 正式版本产出 `X.Y.Z`、`X.Y`、`X` 和 `latest`；预发布（如 `v0.2.0-rc.1`）只产出自己的版本标签，不更新 `latest`，也不覆盖主次版本别名。判定依据是 Tag 名是否含 `-`。
- 本次 `v1.0.0` 已获用户明确授权；后续版本 Tag 仍由主理在用户逐次确认后创建并推送。不移动、不删除已发布 Tag。发布后在任何环境都按 digest 引用，不按 `latest` 部署。

## 镜像仓库

| 仓库 | 地址 | 用途 |
| --- | --- | --- |
| GHCR | `ghcr.io/woveln/erp-sales-ordering` | 主仓库，随 GitHub 仓库一起维护 |
| ACR | `${{ vars.MIRROR_IMAGE }}`，形如 `<ACR 域名>/woveln/erp-sales-ordering` | 国内拉取镜像源，内容与 GHCR 同 digest |

两个仓库都是发布必需目标：任一仓库未配置、登录失败或推送失败，发布即失败，不降级为只推一个仓库。

### Variables 与 Secrets

| 名称 | 类型 | 必需 | 说明 |
| --- | --- | --- | --- |
| `MIRROR_IMAGE` | Repository variable | 是 | ACR 侧镜像地址（含命名空间与镜像名，不带 Tag） |
| `MIRROR_USERNAME` | Repository secret | 是 | ACR 登录用户名 |
| `MIRROR_PASSWORD` | Repository secret | 是 | ACR 登录密码或访问令牌 |
| `GITHUB_TOKEN` | 自动提供 | 是 | 登录 GHCR 并推送，需要工作流 `packages: write` 权限 |

- 敏感值只放在 GitHub Secrets，不写进仓库、文档、Issue、PR、日志或镜像层。
- PR 检查只运行只读任务，使用 GitHub 自动提供的 `GITHUB_TOKEN`（无 `packages: write`），不引用 `MIRROR_*`。镜像构建与 ACR 同步只在版本 Tag 或手动 `workflow_dispatch` 校验构建中运行。仓库级 Secrets 对所有工作流配置可见，不能理解为只对某个事件可见；因此发布任务必须限定为非 PR 事件，并按 job 授予最小权限、仅在镜像与同步步骤注入凭据。
- 仓库为私有，GHCR 包默认也是私有；部署机拉取需要只读凭据（例如 `read:packages` 的令牌）。ACR 侧可见性由运维确认真实拉取方式，任何令牌都不进入部署日志和群聊。

### 镜像构建缓存

- GitHub 托管 Runner 按引用隔离缓存，两个不同的 Tag 不能互读，即便 BuildKit 的 `scope` 相同。`main` 推送时，`docker-deps` 只查键，精确命中无需下载。未命中才构建 `rust-deps`，将该阶段的 BuildKit 本地导出保存一次，含基础层和工具链，不含前端和最终应用。检查任务的 npm、Rust 缓存也只在 `main` 推送时保存。
- `docker/normalize-manifests.sh` 同时供工作流和 Docker 使用，仅在副本中统一 `Cargo.toml`、`Cargo.lock` 的本包版本。键还覆盖 Dockerfile、上下文过滤规则、归一脚本和 xtask 输入。依赖阶段编译空入口后清除本包产物，`builder` 重新复制真实清单、锁文件和源码并执行锁定构建。仅改源码或本包版本可以复用依赖。基础镜像更新可能让 BuildKit 重编，此时可调整键前缀重新预热。
- Tag 从默认分支 `main` 只读恢复缓存。缓存被淘汰、预热尚未完成或缺失时，镜像任务和普通 `docker build` 均可从头构建。发布仍先过全量门禁，随后按 GHCR digest 拉回烟测并逐标签核对 ACR digest。
- 分支手动试跑用 `gh workflow run ci.yml --ref <分支> -f dry_run=true`。可在该分支未命中时写一份依赖缓存。检查任务仍只读拉取 Bridge，独立的只读镜像任务本地加载并烟测，不执行发布和 ACR 同步。第二次试跑应看到预热的编译和保存步骤跳过，镜像构建命中依赖层、仅编译真实版本本包。该选项仅用于分支，在 Tag 上选中只跑检查。

## 构建产物与失败处理

- 平台固定 `linux/amd64`；运行镜像基于 alpine，只含 musl 静态二进制、前端构建产物、静态根外的受控手册产物、`curl` 与 CA 证书（访问 zhibang-bridge 需要）；Node、Rust 源码和构建缓存不进入运行镜像。web 构建阶段运行受控产物检查，正文/授权/原图位于 `/app/web/private/manual`，只按会话分发，详见[手册交付与缓存检查](help-manual-resources.md)。
- 检查任务用固定 digest 的公开 Bridge 镜像提取 e2e 二进制，`scripts/ci.sh` 全门禁缺 Bridge 时失败，不跳过。
- 镜像推送后立即拉回并运行 `scripts/container-smoke.sh`：验证 curl/CA、静态资源、`/api/health`、匿名访问 401、非 root（uid 10001）、数据卷可写且重启保留、缺必需配置时拒绝启动。
- 镜像关闭 provenance 与 SBOM 附加清单：buildx 会额外挂 `application/vnd.oci.empty.v1+json` 引用清单，ACR 会拒收导致同步失败。
- 镜像同步用 manifest 复制（`docker buildx imagetools create --prefer-index=false`）。不加 `--prefer-index=false` 时，单平台源 manifest 会被包成新 index，digest 随之改变；只有尝试按原格式复制并与源 digest 严格相等，交接的 digest 才可用。工作流内逐一比对 ACR 与 GHCR 的 digest，不一致即失败。
- 常见失败处理：
  - Tag 与 `Cargo.toml` 版本不一致：改由主理按 Cargo 版本重新打 Tag，不改动已推送 Tag。
  - `MIRROR_IMAGE`/`MIRROR_USERNAME`/`MIRROR_PASSWORD` 缺失或 ACR 登录失败：补齐 Variables/Secrets 后重跑失败的镜像任务；GHCR 已推送成功时只重跑镜像同步，不重新构建。
  - 构建或检查失败：修复后提升 `Cargo.toml` 版本并重新打 Tag，不复用旧 Tag。
- 发布完成后记录：Tag、`Cargo.toml` 版本、提交 SHA、GHCR digest、ACR digest、平台。用
  `docker buildx imagetools inspect ghcr.io/woveln/erp-sales-ordering:<镜像标签>` 核对清单 digest，镜像标签是 `1.0.0`（Git Tag 才是 `v1.0.0`）。

## 运行契约

以下为容器运行所需的最小事实（来源：`src/launch.rs`、`src/main.rs`、README 环境变量表）：

| 项 | 约定 | 说明 |
| --- | --- | --- |
| 端口 | `3000/tcp` | `SALES_PORT=3000`；镜像内 `SALES_BIND=0.0.0.0`，宿主机只映射回环地址，由 HTTPS 反代对外 |
| 数据目录 | `/data` | `SALES_DB_PATH=/data/sales.sqlite`；卷挂载到 `/data`，属主需匹配 uid/gid 10001 |
| 前端静态文件 | `/app/web/dist` | `SALES_WEB_DIST=/app/web/dist`，由程序自身托管；不要挂载宿主目录覆盖 |
| 受控手册 | `/app/web/private/manual` | `SALES_MANUAL_ROOT=/app/web/private`，不能静态直出；与主包同版整包交付，缺失/非法手册返回 503，开单不受影响 |
| 健康检查 | `GET /api/health` | 镜像 `HEALTHCHECK` 用自带 curl 请求 `http://127.0.0.1:3000/api/health`，返回 `{"status":"ok"}` |
| 运行用户 | 非 root，uid/gid 10001 | alpine 内已创建 `app` 用户；数据卷需可写 |
| 网络依赖 | `curl` 与 CA 证书 | 访问 zhibang-bridge 的 HTTP/HTTPS 地址，镜像已内置；静态二进制本身不依赖 glibc |
| 数据库迁移 | 启动时自动执行 | 迁移内嵌在二进制中（`sqlx::migrate!()`），无需挂载 `migrations/` |
| 字段映射 | 内嵌默认 `catalog-fields.json` | 需要覆盖时通过 `--catalog-fields` 或环境变量另行提供 |

其余 `SALES_*`、`ZHIBANG_*` 变量见 [README.md](../README.md) 的环境变量表。生产必须提供 `SALES_ADMIN_PASSWORD_HASH`；智邦模式必须提供 `ZHIBANG_URL`，否则启动失败。

### 单实例约束

会话保存在进程内存（`src/auth.rs`），SQLite 为单文件数据库，查询缓存也在进程内。因此本服务只能单实例运行：不要水平扩容，也不要让两个容器同时挂载同一个数据库文件。容器重启会让在线会话失效，需要重新登录。

## 部署交接（原点运维）

发布方每个正式版本向运维提供：

1. Tag 与 `Cargo.toml` 版本；
2. GHCR 与 ACR 的完整引用，包含 `@sha256:` digest；
3. 平台（`linux/amd64`）与本次发布涉及的迁移；
4. 新增/变更的环境变量或卷需求（没有则写“无”）；
5. 已验证范围与未验证范围。

运维按 digest 拉取，停服备份后部署、验证并记录（首次安装无需停服和备份，见下）：

```bash
# 镜像标签是 1.0.0（Git Tag 才是 v1.0.0）；实际值用发布交接单里的 digest
TAG=1.0.0
STAMP=$(date +%Y%m%d%H%M%S)
podman pull ghcr.io/woveln/erp-sales-ordering@sha256:<digest>

# 升级时先停旧容器，再用唯一留存名保留回滚对象（带时间戳，不要固定 old），不要 rm
podman stop sales-ordering
podman rename sales-ordering "sales-ordering-old-${STAMP}"
# 若生产由 systemd unit / Quadlet 等服务管理器托管，改用其 stop 并保留旧容器，不手工删除

# 一致备份：确认旧进程已退出后做 SQLite 快照；不要假设数据库永无 WAL
mkdir -p /var/backups/sales-ordering
sqlite3 /srv/sales-ordering/data/sales.sqlite \
  ".backup '/var/backups/sales-ordering/sales-ordering-before-${TAG}-${STAMP}.sqlite'"
# 宿主机没有 sqlite3 时，改为停服后整目录归档，必须包含 -wal/-shm：
# tar -C /srv/sales-ordering -czf /var/backups/sales-ordering/sales-ordering-before-${TAG}-${STAMP}.tar.gz data

# 用新 digest 启动同名新容器（示例；数据卷挂到 /data）
podman run -d --name sales-ordering --restart=unless-stopped \
  --env-file /etc/sales-ordering/production.env \
  -p 127.0.0.1:3000:3000 \
  -v /srv/sales-ordering/data:/data \
  ghcr.io/woveln/erp-sales-ordering@sha256:<digest>

# 验证
curl -fsS http://127.0.0.1:3000/api/health
```

首次安装没有旧容器和旧数据库，跳过停服、rename 与备份步骤，直接拉取后启动；备份要求只针对升级。若数据库目录里存在 `-wal`/`-shm` 文件，说明有 WAL 状态，必须用 `sqlite3 .backup` 或整目录归档，不能只复制 `sales.sqlite` 主文件。

验证项：健康检查通过；管理员登录正常；抽查订单列表与详情；合同写入能力按发布范围确认（未获真实 ERP 写入授权时不做写入测试）；确认版本 digest 与交接单一致。

### 升级与回滚

- 升级前必须做数据库备份：迁移只前进，没有回退脚本，新版本可能已改动表结构。
- 升级顺序与示例一致：拉取新 digest → 冻结业务和智邦写入 → 停旧容器并改为唯一留存名（`sales-ordering-old-<时间戳>`）→ 确认无进程后备份 → 用新 digest 启动同名新容器 → 完成只读检查后再解冻。
- 首次安装与升级不同：首次没有旧容器和旧库，不需要停服、rename 或备份；从升级开始每次都要备份。
- 冻结期间确认没有新增业务写入，也没有新发起或未确认的智邦写入时，可以恢复旧版。先停止并改名保留新容器，归档新数据库，使用升级前备份恢复到独立卷，再以旧 digest 和恢复卷启动。若已发生新写入或无法确认智邦状态，保留新版卷及日志，按原订单号核对在途合同，使用兼容该迁移及订单语义的版本前向修复。`0022` 的场景与演练见[部署指南](deployment.md#0022-客户商品备注与回退)。
- 旧容器、失败容器和备份文件名都使用版本/时间后缀，不复用固定 `sales-ordering-old`，否则第二次升级会重名冲突；留存容器只作回滚对象，不参与服务发现。
- 记录回滚原因、涉及 digest 与数据库备份路径；生产操作仍按运维既有审批边界执行。

## 不在本文范围

- 自动部署、自动回滚和定时任务；
- 真实智邦 ERP 写入验证；
- 镜像仓库可见性变更与凭据发放；
- 前端/业务功能变更。

以上均需另行授权。
