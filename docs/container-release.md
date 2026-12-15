# 容器镜像发布与运维交接

本文说明版本 Tag 触发的容器镜像构建、GHCR 与 ACR 双仓发布、失败处理，以及移交原点运维部署时需要的 digest、持久卷、备份和回滚信息。CI 只构建和发布镜像，不自动部署生产；合并、正式 Tag、发版与生产变更仍须用户明确确认。

镜像实现见根目录 `Dockerfile`、`.dockerignore`、`.github/workflows/ci.yml`、`scripts/go-image.sh` 和 `scripts/container-smoke.sh`。当前正式入口是 Go 后端镜像（Ubuntu 24.04/glibc、uid 10001、数据目录 `/data`、curl 探活 `/api/health`）。CI 不部署生产；真实服务器变更仍由原点运维按审批执行。

## 构建与验证

PR 和 `main` 在 GitHub 托管的 `ubuntu-24.04` Runner 上运行 Go 检查，以同一份构建产物本地加载、烟测并删除镜像；PR 只读，不推送。版本 Tag 在同一作业验证后保存镜像归档，`image` 任务校验归档和二进制摘要再推 GHCR，`mirror` 复制到 ACR 并逐标签核对 digest。所有官方生命周期检查不安装或调用 Rust、cargo，不恢复或保存 Rust 缓存，不运行冻结对照套件；冻结套件只保留为离线审计工具。

本地复现需要 Go 1.26.x、GCC、Docker BuildKit、Node.js 22。从工作流 `BRIDGE_IMAGE` 指定的镜像按 digest 提取 `/usr/local/bin/zhibang-bridge`，将 `MOCK_TEST_BRIDGE_BIN` 导出为其可执行文件的绝对路径。在仓库根目录依次运行：

```bash
npm --prefix web ci --no-audit --no-fund
bash scripts/ci.sh
bash scripts/go-image.sh
```

- `ci.sh` 构建 React 前端与受控手册产物，运行 Chromium 86、手册隔离、前端、mock 和发布标签规则检查，再调用 `ci-go.sh`。`ci-go.sh` 开启 CGO，以 `-buildvcs=true` 和 `VERSION` 构建 `target/sales-go`，核对 `--version`、真实 `vcs.revision`、`vcs.modified=false`、入口包和 `CGO_ENABLED=1`，执行 gofmt、模块校验、vet 和带竞态检测的 Go 测试。测试包含新库、v16、v24 到 0025 的升级和重启，随后以同一 `target/sales-go` 强制跑完整三层回归并复查 SHA-256。
- `go-image.sh` 复查 Chromium 86 产物及手册隔离。根目录 `.dockerignore` 只放行 `target/sales-go`、`web/dist` 和 `web/private`；`Dockerfile` 把同一二进制装入 Ubuntu 24.04 运行层，提供 glibc、curl、CA 和时区，沿用 uid/gid 10001、`/data` 和健康检查。脚本核对平台、动态库、`--version` 与镜像内外 SHA-256，记录镜像 ID 与 RepoDigests（本地加载未推送时通常为空），再跑 `container-smoke.sh`、故障对照和旧库 24→25 升级烟测。
- 官方检查按 `go.mod`/`go.sum` 哈希恢复 Go 模块下载目录，前端按 `package-lock.json` 恢复 npm 缓存，均关闭工具链自动缓存。仅在 `main` 推送且检查成功、未精确命中时保存一次；PR 不保存。Go 编译缓存和 Docker 镜像层不上传，Tag 才在验证后保存一天期镜像归档并发布。

`scripts/go-parity.sh` 以及冻结 #81 `ebe41598b5a7a537bf97815d7c6229c38e84de70` 对照 Rust `60670bafbef3ebb617911c816660537a56fd2b09` 只用于离线的独立审计。它需要单独的 Rust 工具链和冻结对象，不能由 Actions 或发布脚本调用，也不作为本版本上线门禁。切换与回退仍须按批准窗口停写备份、核验迁移和保留上一版可兼容的镜像 digest。

## 历史版本说明（v1.0.0）

- 本次目标版本为 `v1.0.0`，与 `Cargo.toml` 的本包版本 `1.0.0` 一致；用户已明确要求本次发布并构建 `v1.0.0`，因此本次 Tag、GHCR/ACR 双仓发布及发布所需 PR 合入不再逐项索要授权。
- 该授权只覆盖本次 `v1.0.0`，不是对所有未来版本的长期授权。后续每个正式版本仍需用户逐次确认后才能合并发布改动、创建并推送 Tag。
- 生产部署、生产迁移和真实 ERP 写入不在本次授权内，仍由原点运维在获得确认后按 digest 执行。

## 触发与版本

- 推送版本 Tag（`vX.Y.Z` 或 `vX.Y.Z-预发布`）或在对应标签上手动校验才发布镜像。`main` 上的提交跑检查和依赖预热，PR 只跑检查，两者均不发布镜像、不持有发布凭据。
- Tag 必须与根目录 `VERSION` 严格一致（`v1.0.0` ↔ `VERSION` 内容 `1.0.0`）；格式或版本不一致时工作流在构建前失败。下一可用版本由主理和用户确认，不能仅凭文件递增即创建 Tag。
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

- 只使用两类 Actions 缓存：Go 模块下载目录（键含 `go.mod`、`go.sum` 哈希）和 npm 缓存（键含 `web/package-lock.json` 哈希）。官方 Runner 在检查开始时只读恢复；仅当 `main` 推送、检查成功且没有精确命中时才各自保存一次。PR、Tag 和手动试跑均不写入缓存，不使用 `setup-go` 或 npm 自动缓存，也不上传 Go 编译缓存、依赖层或中间镜像。
- Go 与前端每次从检出源码构建，产物经 `-buildvcs=true` 记录真实修订和干净标记；镜像直接从同一个 `target/sales-go` 构建，没有独立 Rust 或 Docker 依赖预热任务。缓存缺失只增加下载时间，不改变结果或判定。

## 构建产物与失败处理

- 平台固定 `linux/amd64`；运行镜像基于 Ubuntu 24.04，内含启用 CGO 的 Go 二进制（动态链接 glibc）、前端构建产物、静态根外的受控手册产物、`curl`、CA 证书和时区数据；Node、Go 工具链、源码和构建缓存不进入运行镜像。正文/授权/原图位于 `/app/web/private/manual`，只按会话分发，详见[手册交付与缓存检查](help-manual-resources.md)。
- 检查任务用固定 digest 的公开 Bridge 镜像提取 e2e 二进制，`scripts/ci.sh` 全门禁缺 Bridge 时失败，不跳过。
- Tag 推送后立即按 digest 拉回并运行 `scripts/container-smoke.sh` 及 `scripts/upgrade-smoke.sh`：验证 curl/CA、静态资源、`/api/health`、匿名访问 401、非 root（uid 10001）、数据卷可写且重启保留、缺必需配置时报错顺序、种子旧库 24→25、分单位运费及历史单完整性。PR 在推送之前用同一镜像完成检查和烟测，不接触镜像仓库。
- 镜像关闭 provenance 与 SBOM 附加清单：buildx 会额外挂 `application/vnd.oci.empty.v1+json` 引用清单，ACR 会拒收导致同步失败。
- 镜像同步用 manifest 复制（`docker buildx imagetools create --prefer-index=false`）。不加 `--prefer-index=false` 时，单平台源 manifest 会被包成新 index，digest 随之改变；只有尝试按原格式复制并与源 digest 严格相等，交接的 digest 才可用。工作流内逐一比对 ACR 与 GHCR 的 digest，不一致即失败。
- 常见失败处理：
  - Tag 与 `VERSION` 版本不一致：改由主理按 `VERSION` 重新打 Tag，不改动已推送 Tag。
  - `MIRROR_IMAGE`/`MIRROR_USERNAME`/`MIRROR_PASSWORD` 缺失或 ACR 登录失败：补齐 Variables/Secrets 后重跑失败的镜像任务；GHCR 已推送成功时只重跑镜像同步，不重新构建。
  - 构建或检查失败：修复后如确需新版本，经确认提升 `VERSION` 并重新打 Tag，不复用旧 Tag。
- 发布完成后记录：Tag、`VERSION`、提交 SHA、GHCR digest、ACR digest、平台和镜像内外二进制 SHA-256。用
  `docker buildx imagetools inspect ghcr.io/woveln/erp-sales-ordering:<镜像标签>` 核对清单 digest，镜像标签不带 `v`（Git Tag 才带 `v`）。

## 运行契约

以下为容器运行所需的最小事实（来源：`internal/sales/launch.go`、`server.go`、根目录 `Dockerfile` 和 README）：

| 项 | 约定 | 说明 |
| --- | --- | --- |
| 端口 | `3000/tcp` | 镜像默认 `SALES_PORT=3000` 且只做回环映射；命令行 `--port`/`--bind` 优先于环境变量，现场可使用经批准的其他端口（如 3082），健康检查通过 `/tmp/sales-port` 读取实际端口 |
| 数据目录 | `/data` | 镜像默认 `SALES_DB_PATH=/data/sales.sqlite`；以 `--data-root /data` 启动时解析为 `/data/data/sales.sqlite`，命令行优先于环境变量。显式 `--db-path` 优先级更高且与 `--data-root` 互斥。卷挂载到 `/data`，属主需匹配 uid/gid 10001 |
| 前端静态文件 | `/app/web/dist` | `SALES_WEB_DIST=/app/web/dist`，由程序自身托管；不要挂载宿主目录覆盖 |
| 受控手册 | `/app/web/private/manual` | `SALES_MANUAL_ROOT=/app/web/private`，不能静态直出；与主包同版整包交付，缺失/非法手册返回 503，开单不受影响 |
| 健康检查 | `GET /api/health` | 返回 `{"status":"ok"}`；容器 `HEALTHCHECK` 用自带 curl 读取 `/tmp/sales-port` 后请求本机实际端口 |
| 运行用户 | 非 root，uid/gid 10001 | Ubuntu 内已创建 `app` 用户；数据卷需可写 |
| 网络依赖 | `curl`、CA 与 glibc | 访问 zhibang-bridge 的 HTTP/HTTPS 地址，镜像已内置；二进制动态链接 glibc，不使用 musl 静态构建 |
| 数据库迁移 | 启动时自动执行 | 0001–0025 迁移与校验值内嵌在 Go 二进制中，无需挂载 `migrations/`；成功后在 `_sqlx_migrations` 记录版本与 SHA-384 |
| 字段映射 | 内嵌默认 `catalog-fields.json` | 需要覆盖时通过 `--catalog-fields` 或环境变量另行提供 |

其余 `SALES_*`、`ZHIBANG_*` 变量见 [README.md](../README.md) 的环境变量表。生产必须提供 `SALES_ADMIN_PASSWORD_HASH`；智邦模式必须提供 `ZHIBANG_URL`，否则启动失败。

### 单实例约束

会话保存在进程内存，SQLite 为单文件数据库，查询缓存也在进程内。因此本服务只能单实例运行：不要水平扩容，也不要让两个容器同时挂载同一个数据库文件。容器重启会让在线会话失效，需要重新登录。

## 部署交接（原点运维）

发布方每个正式版本向运维提供：

1. Tag 与 `VERSION` 版本；
2. GHCR 与 ACR 的完整引用，包含 `@sha256:` digest；
3. 平台（`linux/amd64`）与本次发布涉及的迁移；
4. 新增/变更的环境变量或卷需求（没有则写“无”）；
5. 已验证范围与未验证范围。

运维按 digest 拉取，停服备份后部署、验证并记录（首次安装无需停服和备份，见下）：

```bash
# 镜像标签不带 v（Git Tag 才带 v）；实际值用发布交接单里的 digest
TAG=1.0.0
STAMP=$(date +%Y%m%d%H%M%S)
podman pull ghcr.io/woveln/erp-sales-ordering@sha256:<digest>

# 升级时先停旧容器，再用唯一留存名保留回滚对象（带时间戳，不要固定 old），不要 rm
podman stop sales-ordering
podman rename sales-ordering "sales-ordering-old-${STAMP}"
# 若生产由 systemd unit / Quadlet 等服务管理器托管，改用其 stop 并保留旧容器，不手工删除

# 一致备份：确认旧进程已退出后做 SQLite 快照；不要假设数据库永无 WAL
mkdir -p /var/backups/sales-ordering
sqlite3 /srv/sales-ordering/data/data/sales.sqlite \
  ".backup '/var/backups/sales-ordering/sales-ordering-before-${TAG}-${STAMP}.sqlite'"
# 宿主机没有 sqlite3 时，改为停服后整目录归档，必须包含 -wal/-shm：
# tar -C /srv/sales-ordering -czf /var/backups/sales-ordering/sales-ordering-before-${TAG}-${STAMP}.tar.gz data

# 用新 digest 启动同名新容器（示例；数据卷挂到 /data）
podman run -d --name sales-ordering --restart=unless-stopped \
  --env-file /etc/sales-ordering/production.env \
  -p 127.0.0.1:3082:3082 \
  -v /srv/sales-ordering/data:/data \
  ghcr.io/woveln/erp-sales-ordering@sha256:<digest> \
  --mode zhibang --port 3082 --data-root /data --bind 0.0.0.0 --insecure-http

# 验证
curl -fsS http://127.0.0.1:3082/api/health
```

示例按现场启动参数覆盖镜像默认端口，命令写在镜像引用之后；`--data-root /data` 对应 `/srv/sales-ordering/data/data/sales.sqlite`，不要另加 `--db-path` 或改成 `/data/sales.sqlite`，否则会打开错误数据库。首次安装没有旧容器和旧数据库，跳过停服、rename 与备份步骤，直接拉取后启动；备份要求只针对升级。若数据库目录里存在 `-wal`/`-shm` 文件，说明有 WAL 状态，必须用 `sqlite3 .backup` 或整目录归档，不能只复制 `sales.sqlite` 主文件。

验证项：健康检查通过；管理员登录正常；抽查订单列表与详情；合同写入能力按发布范围确认（未获真实 ERP 写入授权时不做写入测试）；确认版本 digest 与交接单一致。

### 升级与回滚

- 升级前必须做数据库备份：迁移只前进，没有回退脚本，新版本可能已改动表结构。
- 升级顺序与示例一致：拉取新 digest → 冻结业务和智邦写入 → 停旧容器并改为唯一留存名（`sales-ordering-old-<时间戳>`）→ 确认无进程后备份 → 用新 digest 启动同名新容器 → 完成只读检查后再解冻。
- 首次安装与升级不同：首次没有旧容器和旧库，不需要停服、rename 或备份；从升级开始每次都要备份。
- 冻结期间确认没有新增业务写入，也没有新发起或未确认的智邦写入时，可以恢复旧版。先停止并改名保留新容器，归档新数据库，使用升级前备份恢复到独立卷，再以旧 digest 和恢复卷启动。若已发生新写入或无法确认智邦状态，保留新版卷及日志，按原订单号核对在途合同，使用兼容该迁移及订单语义的版本前向修复。`0022` 的场景与演练见[部署指南](deployment.md#0022-客户商品备注与回退)。
- 迁移 0025 将旧运费整表保留为 `legacy_customer_product_freight`，新表按客户、商品、销售单位存储。旧版 Rust 遇到 0025 库不可直接继续服务，尤其会跨销售单位删除规则；不得用旧 Rust 镜像连接已迁移库。须恢复迁移前备份和旧版工件，或使用兼容 0025 的 Go 版本前向修复。核验方法见[部署指南](deployment.md#0025-运费分销售单位升级与回退)和[运费接口及导入约定](freight-sales-unit-api.md)。
- 旧容器、失败容器和备份文件名都使用版本/时间后缀，不复用固定 `sales-ordering-old`，否则第二次升级会重名冲突；留存容器只作回滚对象，不参与服务发现。
- 记录回滚原因、涉及 digest 与数据库备份路径；生产操作仍按运维既有审批边界执行。

## 不在本文范围

- 自动部署、自动回滚和定时任务；
- 真实智邦 ERP 写入验证；
- 镜像仓库可见性变更与凭据发放；
- 前端/业务功能变更。

以上均需另行授权。
