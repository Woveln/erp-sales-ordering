# 容器镜像发布与运维交接

本文说明版本 Tag 触发的容器镜像构建、GHCR 与 ACR 双仓发布、失败处理，以及移交原点运维部署时需要的 digest、持久卷、备份和回滚信息。CI 只构建和发布镜像，不自动部署生产；合并、正式 Tag、发版与生产变更仍须用户明确确认。

镜像实现见根目录 `Dockerfile`、`.dockerignore`、`.github/workflows/ci.yml`、`scripts/go-image.sh` 和 `scripts/container-smoke.sh`。当前正式入口是 Go 后端镜像：Ubuntu 24.04 提供 CA、时区、curl 与 shell 运维能力，业务程序是启用 CGO 的静态 musl ELF 并使用 Go 原生 `netgo` 解析器，运行时不依赖 glibc 或动态加载器；沿用 uid/gid 10001、数据目录 `/data` 和 curl 探活 `/api/health`。CI 不部署生产；真实服务器变更仍由原点运维按审批执行。

## 构建与验证

PR、`main` 和版本 Tag 都在 GitHub 托管的 `ubuntu-24.04` Runner 上运行同一套门禁，且仅接受原生 Linux x86_64：构建与运行时兼容判定不以 macOS、arm64 或模拟架构结果为依据。PR 只读、不推送，并上传 14 天保留的候选镜像制品；版本 Tag 复用同一份已验证归档推送 GHCR，`mirror` 原样复制到 ACR 并逐标签核对 digest。所有官方生命周期检查不安装或调用 Rust、cargo，不恢复或保存 Rust 缓存，不运行冻结对照套件；冻结套件只保留为离线审计工具。

工具链固定值集中在 `.go-version`（Go 1.26.11）、`.node-version`（Node.js 22.24.0）和 `scripts/toolchain.env`（musl 1.2.4-2、`libc.a` SHA-256、Ubuntu 24.04 基础镜像 digest）。`scripts/check-toolchain.sh` 在构建前校验原生 Linux x86_64、Go/Node/musl 版本与 `libc.a` 摘要，并写出 `target/toolchain.txt`；`Dockerfile` 的默认 `UBUNTU_IMAGE` 必须与 `scripts/toolchain.env` 一致。

本地复现需要原生 Linux x86_64（或使用同一固定工具链镜像）、对应版本的 Go、Node.js、musl 开发包、binutils、Docker BuildKit 与 npm。从工作流 `BRIDGE_IMAGE` 指定的镜像按 digest 提取 `/usr/local/bin/zhibang-bridge`，将 `MOCK_TEST_BRIDGE_BIN` 导出为其可执行文件的绝对路径；如需覆盖容器引擎或已加载的旧正式镜像，另设置 `ENGINE` 或 `OLD_IMAGE`，严格归档 buildinfo 核对时设置 `REQUIRE_BUILDINFO=1`。在仓库根目录依次运行：

```bash
npm --prefix web ci --no-audit --no-fund
bash scripts/ci.sh
bash scripts/go-image.sh
bash scripts/runtime-network-check.sh sales-ordering:verified
bash scripts/runtime-compat.sh sales-ordering:verified
node --test scripts/runtime-drafts.test.mjs
```

`node --test scripts/runtime-drafts.test.mjs` 不需要 Docker：它用 Node 内置回环 HTTP mock 驱动同一份 `scripts/runtime-drafts.sh` 与宿主校验器，覆盖并发屏障、状态码/断流、cookie 与令牌复用、列表与草稿语义反例、输出截断及隔离副本的兼容门禁负向自测；`scripts/ci.sh` 也会执行该回归。

- `ci.sh` 构建 React 前端与受控手册产物，运行 Chromium 86、手册隔离、前端、mock、运行时草稿回归和发布标签规则检查，再调用 `ci-go.sh`。`ci-go.sh` 固定 `GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc GOTOOLCHAIN=local`，只执行一次生产候选构建：`go build -mod=readonly -trimpath -tags netgo -ldflags "-linkmode external -extldflags -static -X main.version=$version"`。脚本核对 `--version`、入口包、`CGO_ENABLED=1`、`GOARCH=amd64`、`GOOS=linux`、`GOAMD64=v1`、`-tags=netgo`、`-trimpath=true`、内置 go-sqlite3 版本、干净提交的 `vcs.revision` 与 `vcs.modified=false`，禁止 `-lsqlite3`，并用 `readelf` 确认 ELF64 x86-64 且无 `PT_INTERP`、无 `DT_NEEDED`；构建日志与链接摘要保存在 `target/sales-go.link.txt`，buildinfo 保存在 `target/sales-go.buildinfo`。随后分别用 GCC 跑 `-race`、用 musl-gcc 跑同参数静态非竞态测试，再用同一 `target/sales-go` 强制跑完整三层回归并复查 SHA-256。官方 Runner 的脏检出直接失败；本地脏工作树只生成不带 VCS 戳的本地候选并打印警告，不得用于发布。
- `go-image.sh` 复查 Chromium 86 产物及手册隔离，不再断言动态 `libc.so.6`，改为静态 ELF 门禁。根目录 `.dockerignore` 只放行 `target/sales-go`、`web/dist` 和 `web/private`；`Dockerfile` 把同一二进制装入固定 digest 的 Ubuntu 24.04 运行层，保留 uid/gid 10001、`/data`、CA、时区、curl 和真实 `HEALTHCHECK`。脚本核对平台、标签、用户、入口、镜像内外程序 SHA-256 与 `go version -m`（忽略仅反映参数路径的首行），确认镜像内不存在 Go、GCC 或 musl-gcc，不重新编译；再跑 `container-smoke.sh`、故障对照和旧库 24→25 升级烟测，始终保存 `target/verified.tar`、`target/verified.tar.sha256` 和 `target/verified-provenance.txt`。随后 `test-image-gates.sh` 验证动态 ELF、非 x86-64 ELF、错误归档摘要、损坏归档、错误镜像配置 ID 和错误程序 SHA-256 都会被拒绝。
- 官方检查按 `.go-version`、`scripts/toolchain.env`、`go.mod`/`go.sum` 哈希恢复 Go 模块下载目录，前端按 `.node-version`、`package-lock.json` 恢复 npm 缓存，均关闭工具链自动缓存。仅在 `main` 推送且检查成功、未精确命中时保存一次；PR 不保存。Go 编译缓存和 Docker 镜像层不上传，Tag 只复用检查任务上传的同一候选归档。

`scripts/go-parity.sh` 以及冻结 #81 `ebe41598b5a7a537bf97815d7c6229c38e84de70` 对照 Rust `60670bafbef3ebb617911c816660537a56fd2b09` 只用于离线的独立审计。它需要单独的 Rust 工具链和冻结对象，不能由 Actions 或发布脚本调用，也不作为本版本上线门禁。切换与回退仍须按批准窗口停写备份、核验迁移和保留上一版可兼容的镜像 digest。

## 旧内核与旧 Podman 兼容门禁

v1.0.23 的动态 glibc 程序在旧 Podman/libseccomp 默认过滤下，未知的 `clone3` 系统调用返回 `EPERM` 而非 `ENOSYS`；glibc 2.39 的 `pthread_create` 只在 `ENOSYS` 时回退到传统 `clone`，遇 `EPERM` 直接中止，Go cgo 运行时在进程早期触发该路径，导致 `--help`、`--version` 也以退出码 2 失败并报 `runtime/cgo: pthread_create failed: Operation not permitted`。v1.0.24 改为静态 musl 外链并启用 `netgo`：线程创建使用传统 `clone` 系统调用，不经过 glibc 与动态加载器，DNS 由 Go 解析器处理。SQLite 仍通过 CGO 编译内置 go-sqlite3，驱动、版本与业务语义保持不变。

- `scripts/runtime-network-check.sh <候选镜像>` 使用隔离的本地 DNS/HTTPS 模拟器验证 `netgo` 行为：短名加搜索域、FQDN、`/etc/hosts`、IP 直连、NXDOMAIN 与解析超时；HTTPS 验证挂载私有 CA 后正确证书通过、未知 CA 与错误主机名被拒绝；同时验证 `TZ=Asia/Shanghai` 为 `+0800`、SQLite 草稿时间为 `+08:00`，以及登录令牌与草稿修订随机数每次不同。全过程 `--network none` 或仅连接本地模拟容器，不访问外网。
- `scripts/runtime-compat.sh <候选镜像>` 只允许在原生 Linux x86_64 宿主与原生 x86_64 容器引擎上运行，模拟架构或被翻译层吞掉 `clone3` errno 的环境直接失败，不产生假绿。脚本先解析候选镜像配置 ID 并按该 ID 运行所有容器，同时核对 `target/sales-go.sha256`、`target/verified.tar` 摘要和 `target/verified-provenance.txt` 的 `image_id`、`archive_sha256`、`binary_sha256`、`version`、`platform`；再核对旧正式镜像的配置 ID `sha256:a2b35079…`、revision/version 标签和内置程序 SHA-256 `074aa739…`。门禁以 Docker 官方默认拒绝型 seccomp 白名单 JSON（摘要固定为 `f559976b…`）为基线，只把 `clone3` 的 errno 改为 1（EPERM）或 38（ENOSYS），并在同一份 `oldkernel.json` 中另加 `getrandom=ENOSYS`；白名单本身不放宽。C 探针逐格核验退出码和完整 errno 字段：`eperm.json` 的 `clone3=1`、`enosys.json` 的 `clone3=38`、`oldkernel.json` 的 `clone3=1` 与 `getrandom=38`。旧正式镜像须在默认限制下 `--help` 成功、在 `clone3=EPERM` 下非零退出并同时报 `pthread_create failed` 与 `Operation not permitted`、在 `ENOSYS` 对照下成功带用法；候选镜像须在 `eperm.json` 与 `oldkernel.json` 两组配置下分别通过 `--help`（含用法）与 `--version`（等于 `VERSION`）。候选在组合限制 `oldkernel.json` 下以无网络、只读根、cap-drop ALL、no-new-privileges、uid 10001、tmpfs 和新临时卷启动，健康检查必须返回精确 HTTP 200 且 `status=ok`；真实 `HEALTHCHECK`、静态页、匿名 `/api/customers` 与 `/api/manual` 精确 401、运维命令、`hash-admin-password` 随机盐均须通过。随后容器内 `scripts/runtime-drafts.sh write` 以 12 个后台子进程各自登录、PUT、GET，严格校验 12 个互异会话、37 份响应（12 登录 + 12 保存 + 12 详情 + 1 列表）及 SQLite 非空；宿主 `scripts/check-runtime-drafts.mjs` 校验完整 JSON 语义。实际重启同一容器与专卷后须确认容器 ID 不变、`StartedAt` 已改变、健康恢复，再由 `runtime-drafts.sh read` 全新登录一次并只读查列表和逐份 GET 12 份详情（14 份响应、零 PUT），严禁重新写入。需要旧镜像时可用 `OLD_IMAGE` 指定已加载的同一旧正式镜像。
- 现代原生 amd64 CI 跑的是完整单变量对照：上面的四个 errno 格、默认双成功、旧版三对照、两组候选 CLI 以及 `oldkernel.json` 组合限制下的启动/健康/并发/重启全链。注意 CI 使用的 Docker 官方默认白名单允许 `clone3`，所以脚本中 `[baseline]` 的旧正式 `--help` 成功只描述该现代基线，不能当作真实旧 Podman 1.6.4 的现场默认结果，也不可把该成功当作现场前提。
- 真实旧 Podman 1.6.4 准入必须另行获得授权，在隔离的同环境（相同旧内核、Podman/libseccomp、真实旧默认过滤、SELinux、原 UID、拟用卷属主与权限、原资源限制、专用临时卷、独立端口、禁外联）上验证同一发布制品，并记录现场内核/引擎版本、双版本身份、实际 errno、命令与输出。官方原生 amd64 CI 对同一制品的完整注入矩阵（四个 errno 探针格、默认双成功、旧版 EPERM 负控与 ENOSYS 对照、候选两组 CLI 及 `oldkernel.json` 组合限制全链）是必须的旧版因果对照；它只证明同一程序在注入条件下的因果行为，不替代现场真实旧环境实测。候选的 `commit`、`version`、`archive_sha256`、`image_id`、`binary_sha256` 必须与官方 CI 的 `verified-image` 及 `verified-provenance.txt` 逐项一致，旧 v1.0.23 的摘要/配置 ID/程序 SHA-256 必须与固定值一致，任何重新编译或漂移都使既有证据失效。真实旧 Podman 默认过滤下旧 v1.0.23 会失败并报 `pthread_create failed`/`Operation not permitted`，且旧 libseccomp 无法注入 `ENOSYS`，现场实际 errno 仍为 `EPERM`；必须保留失败与实际 errno 记录，不得记为 ENOSYS 注入成功，现场也不重复强制注入或直接套用现代 `scripts/runtime-compat.sh`。现场必须在原隔离不放宽（不切 unconfined、不增加能力、不改只读根/网络/默认 seccomp）的前提下，核对双版本身份与实际 errno，复现旧版 `pthread_create` EPERM 负控，并按拟用 UID、卷属主/权限与资源限制实测候选（与官方 CI 的镜像默认 UID 10001 和脚本临时卷结果分开记录），验证 CLI、健康（含按同镜像原 `HEALTHCHECK` 命令在容器内实际执行并核对退出码与顶层健康；旧引擎 `inspect` 无 `Healthcheck` 元数据或不能证明自动调度时，记录自动调度未证实并使用外部探活，不得宣称自动调度已验）、手册权限、模拟开单重试、并发写入与重启读取、升级恢复及上一可启动回滚版本；证据缺失、身份/摘要漂移、负控未复现、候选失败或无法确认原隔离时一律暂缓准入，不得放宽限制或静默跳过。
- 局限：现代 CI 门禁在较新内核上用 Docker 默认 seccomp 仅注入目标 errno，不等于真实 Podman 1.6.4、旧内核、SELinux、原 UID 与资源限制的完整现场环境；也不替代对其它未知 syscall 缺项的实测。静态链接后 musl/Go 的安全更新必须重新构建并重新发布镜像，不能替换动态库；源码当前不加载 SQLite 外部扩展，静态 musl 下也不支持 `dlopen` 扩展。`netgo` 不覆盖 `nsswitch` 的特殊 NSS 模块；现场若依赖非标准 NSS，需另行验证。真实旧机准入仍须按后续“验收制品与现场复核”另行授权执行。

## 版本说明（v1.0.33）

- 客户总览支持批量删除返利与搭赠规则，操作前可预览删除数量，并需明确确认后执行。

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
- PR 检查只运行只读任务，使用 GitHub 自动提供的 `GITHUB_TOKEN`（无 `packages: write`），不引用 `MIRROR_*`。镜像构建与 ACR 同步只在版本 Tag（或针对版本 Tag 的手动触发且未勾选 `dry_run`）中运行，PR、`main` 和分支手动试跑不发布。仓库级 Secrets 对所有工作流配置可见，不能理解为只对某个事件可见；因此发布任务必须限定为非 PR 事件，并按 job 授予最小权限、仅在镜像与同步步骤注入凭据。
- 仓库为私有，GHCR 包默认也是私有；部署机拉取需要只读凭据（例如 `read:packages` 的令牌）。ACR 侧可见性由运维确认真实拉取方式，任何令牌都不进入部署日志和群聊。

### 镜像构建缓存

- 只使用两类 Actions 缓存：Go 模块下载目录（键含 `.go-version`、`scripts/toolchain.env`、`go.mod`、`go.sum` 哈希）和 npm 缓存（键含 `.node-version`、`web/package-lock.json` 哈希）。官方 Runner 在检查开始时只读恢复；仅当 `main` 推送、检查成功且没有精确命中时才各自保存一次。PR、Tag 和手动试跑均不写入缓存，不使用 `setup-go` 或 npm 自动缓存，也不上传 Go 编译缓存、依赖层或中间镜像。
- Go 与前端每次从检出源码构建，产物经 `-buildvcs=true` 记录真实修订和干净标记；镜像直接从同一个 `target/sales-go` 构建，没有独立 Rust 或 Docker 依赖预热任务。缓存缺失只增加下载时间，不改变结果或判定。

## 构建产物与失败处理

- 平台固定 `linux/amd64`；运行镜像基于固定 digest 的 Ubuntu 24.04，内含启用 CGO 的静态 musl Go 二进制（无动态解释器与动态库依赖，`-tags netgo`）、前端构建产物、静态根外的受控手册产物、`curl`、CA 证书和时区数据；Node、Go 工具链、musl 工具链、源码和构建缓存不进入运行镜像。正文/授权/原图位于 `/app/web/private/manual`，只按会话分发，详见[手册交付与缓存检查](help-manual-resources.md)。
- 检查任务用固定 digest 的公开 Bridge 镜像提取 e2e 二进制，`scripts/ci.sh` 全门禁缺 Bridge 时失败，不跳过。
- 检查任务依次运行 `container-smoke.sh` 与 `upgrade-smoke.sh`：验证 curl/CA、静态资源、`/api/health`、匿名访问 401、非 root（uid 10001）、数据卷可写且重启保留、缺必需配置时报错顺序；升级烟测逐条核对 1–33 迁移 SHA-384 与成功标记、`integrity_check`、`foreign_key_check`、序号 17、历史金额 2000 与快照运费 125、旧运费 125 归档到 `legacy_customer_product_freight`、新表初空、旧审计/手工记录 `unit_id IS NULL`、件 368 设 180 与包 369 设 11 后删除包价只保留件价 180、升级库重启回读，以及空库首次建表与重启（确认未误建 `/data/sales.sqlite`，实际文件为 `/data/data/sales.sqlite`）。`TestBundledSQLiteRuntimeContract` 另行核对 SQLite 3.55.0、`THREADSAFE=1`、JSON、外键、5000ms `busy_timeout`、事务回滚和锁竞争恢复。
- 推送前 `image` 任务校验检查任务上传的同一 `verified-image` 归档：先核对归档、镜像配置 ID、revision/version/base 标签、平台、用户、入口、镜像内外二进制 SHA-256、静态 ELF、buildinfo 与缺失构建工具链，再按原样推送，不重新构建。推送后核对 manifest digest 与 media type，按 digest 拉回并运行 `container-smoke.sh`；`mirror` 复用同一 digest 与 media type 复制到 ACR，任一仓库漂移即失败。
- 镜像关闭 provenance 与 SBOM 附加清单：buildx 会额外挂 `application/vnd.oci.empty.v1+json` 引用清单，ACR 会拒收导致同步失败。
- 镜像同步用 manifest 复制（`docker buildx imagetools create --prefer-index=false`）。不加 `--prefer-index=false` 时，单平台源 manifest 会被包成新 index，digest 随之改变；只有尝试按原格式复制并与源 digest 严格相等，交接的 digest 才可用。工作流内逐一比对 ACR 与 GHCR 的 digest，不一致即失败。
- 常见失败处理：
  - Tag 与 `VERSION` 版本不一致：改由主理按 `VERSION` 重新打 Tag，不改动已推送 Tag。
  - `MIRROR_IMAGE`/`MIRROR_USERNAME`/`MIRROR_PASSWORD` 缺失或 ACR 登录失败：补齐 Variables/Secrets 后重跑失败的镜像任务；GHCR 已推送成功时只重跑镜像同步，不重新构建。
  - 构建或检查失败：修复后如确需新版本，经确认提升 `VERSION` 并重新打 Tag，不复用旧 Tag。
- 发布完成后记录：Tag、`VERSION`、提交 SHA、GHCR digest、ACR digest、平台和镜像内外二进制 SHA-256。用
  `docker buildx imagetools inspect ghcr.io/woveln/erp-sales-ordering:<镜像标签>` 核对清单 digest，镜像标签不带 `v`（Git Tag 才带 `v`）。

## 验收制品与现场复核

`check` 任务在 PR、`main`、Tag 和手动触发时都会上传名为 `verified-image` 的 artifact，保留 14 天，包含 `verified.tar`、`verified.tar.sha256`、`verified-provenance.txt`、`sales-go.sha256`、`sales-go.buildinfo`、`sales-go.link.txt`、`toolchain.txt`、`runtime-network.txt` 与 `runtime-compat.txt`。`image` 任务只校验并原样推送同一个已加载镜像，不重新构建。`runtime-compat.txt` 只记录脱敏的阶段结论、errno、CLI、负控与并发结果，不包含 cookie、会话令牌、口令、原始响应头或响应正文；草稿响应正文只在容器与宿主校验器之间经管道传输，不写入日志或制品。现场要复核候选时也必须使用这组文件，不得用本机重新编译的二进制替代。

1. 从同一次工作流运行下载并解压 `verified-image`，把压缩包内文件放到仓库根目录的 `target/` 下（`verified.tar.sha256` 记录的路径是 `target/verified.tar`），从 `target/verified-provenance.txt` 抄录 `commit`、`version`、`archive_sha256`、`image_id` 与 `binary_sha256`。
2. 在仓库根目录校验归档摘要：`sha256sum -c target/verified.tar.sha256`。
3. 在原生 Linux x86_64 主机（有 Docker 或 Podman、binutils、bash；严格 buildinfo 比对另需 Go 1.26.11）执行：

```bash
REQUIRE_BUILDINFO=1 bash scripts/verify-image-archive.sh \
  target/verified.tar <archive_sha256> <image_id> <binary_sha256> <commit> <version> sales-ordering:verified
```

该脚本核对归档 SHA-256、tar 完整性、加载后的镜像配置 ID、平台 `linux/amd64`、revision/version/base 标签、运行用户 `10001:10001`、入口、镜像内外程序 SHA-256、`--version`、静态 ELF、Go buildinfo、镜像内无 Go/GCC/musl-gcc，以及 `target/sales-go.buildinfo` 与镜像内提取程序的稳定内容（忽略仅记录路径的首行）一致。默认使用 `docker`，可通过 `ENGINE=podman` 切换；脚本内置检查项已在 CI 的原生 amd64 Docker 上实测，旧 Podman 引擎需按实际支持的参数等价执行并留存命令与输出。
4. 另行获得授权后，先确认官方原生 amd64 CI 已对同一候选制品通过完整注入矩阵，并保留该次运行的 `verified-image` 与 `runtime-compat.txt`：候选的 `commit`、`version`、`archive_sha256`、`image_id`、`binary_sha256` 必须与 `target/verified-provenance.txt` 和现场加载内容逐项一致；旧 v1.0.23 必须为摘要 `ghcr.io/woveln/erp-sales-ordering@sha256:8409ae1761586611df343b6660ad49096de75712394f83df694d0d49d0f310d7`、配置 ID `sha256:a2b35079ab8b3f1ce309fc4f8299853b031463fea623108a69cc1a635c35e464`、内置程序 SHA-256 `074aa7393db641009be55be0b8ce6b2938635be3b7315e28481d3bdc21791226`（revision `6e76a4b1dbe3bc0ecc9da696b89724d15e338444`、version `1.0.23` 标签）。这份同一制品的完整注入矩阵（CI 现代 Docker 默认基线、四格 errno 探针、旧版 `clone3=EPERM` 负控与 `clone3=ENOSYS` 对照、候选 `eperm.json`/`oldkernel.json` CLI 及 `oldkernel.json` 组合限制全链）是必须的旧版因果对照；例如 v1.0.24 的 Tag 运行 `49642876299` 已验证 commit `18c319bc…`、version `1.0.24`、`archive_sha256=cf19d1a3…`、`image_id=sha256:2d2a6f83…`、`binary_sha256=f5114c90…` 的同一归档通过该矩阵，其它制品不得移用该记录。随后在隔离的原生 amd64 旧环境（相同旧内核、Podman/libseccomp、真实旧默认过滤、SELinux、原 UID 即拟用运行 UID、拟用卷属主与权限、原资源限制、专用临时卷、独立端口、禁外联）加载并核对双版本身份；现场不加载现代 CI 的注入 profile、不重复强制注入、不切 unconfined、不放宽任何原隔离。

    现场用等价探针在真实旧默认过滤下实测并保留实际 errno（旧 libseccomp 无法注入 `ENOSYS`，现场仍为 `EPERM`，不得记为 ENOSYS 注入成功）；旧 v1.0.23 必须在真实旧默认下复现 `pthread_create` EPERM 非零退出并同时报 `pthread_create failed` 与 `Operation not permitted`，保留完整失败记录。随后在原始隔离与拟用 UID/卷权限/资源限制下启动候选，该证据必须与官方 CI 按镜像默认 UID 10001 和脚本临时卷所得结果分开记录：验证 CLI `--help`/`--version`、健康返回精确 HTTP 200 且 `status=ok`、同镜像原 `HEALTHCHECK` 命令的容器内实际执行（旧引擎 `inspect` 无 `Healthcheck` 元数据或不能证明自动调度时，按原命令 `curl -fsS "http://127.0.0.1:$(cat /tmp/sales-port)/api/health"` 在容器内执行，核对退出码和顶层 `/api/health` 响应，记录自动调度未证实并改用外部探活，不得宣称自动调度已验）、静态页、匿名 `/api/customers` 与 `/api/manual` 精确 401、运维命令、手册授权、权限与按角色分发、模拟开单重试、并发登录/写入/回读，以及同一容器和专卷重启后健康恢复并只读回读（零重写）；同时演练升级恢复，并实际启动保留的上一可启动回滚版本，确认其在该旧环境可启动且能读取恢复后的数据（旧 v1.0.23 在旧默认过滤下失败，不能默认当作可启动回滚版本）。现代 `scripts/runtime-compat.sh` 的 `[baseline]` 默认双成功和 seccomp profile 注入前提只适用于现代 CI，不能直接套用到现场旧 Podman；现场按等价断言执行并留存命令与输出，非标准 NSS 与备份恢复演练按第 5 项补验。若官方 CI 完整矩阵证据缺失、候选或旧版身份/摘要漂移、现场实际 errno 缺失或与预期不符、旧版未复现 `pthread_create` EPERM、无法确认原隔离未放宽或拟用 UID/卷权限/资源限制、候选任一受限/健康/并发/重启/手册/模拟重试/升级恢复/回滚启动检查失败，均记录缺证并暂缓准入，不能放宽限制、切换 unconfined 或静默跳过。
5. 现场隔离准入还应覆盖真实 `HEALTHCHECK` 命令、静态页、匿名 401、手册授权与按角色分发、模拟开单重试、重启和备份恢复演练；如依赖非标准 NSS，另验对应解析。归档只是候选验收制品，生产部署必须按 Tag 发布后记录的 GHCR/ACR digest 引用，不按 `latest` 或本地归档标签部署。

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
| 网络依赖 | `curl`、CA 与 Go `netgo` 解析器 | 访问 zhibang-bridge 的 HTTP/HTTPS 地址，镜像已内置 CA 与 curl 供探活/连接测试；业务进程为静态 musl ELF，不依赖 glibc 或动态加载器，DNS 走 Go 解析器 |
| 数据库迁移 | 启动时自动执行 | 0001–0033 迁移与校验值内嵌在 Go 二进制中，无需挂载 `migrations/`；成功后在 `_sqlx_migrations` 记录版本与 SHA-384 |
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
- 迁移 0025 曾将旧运费整表保留为 `legacy_customer_product_freight`，迁移 0028 将活动规则统一到客户与商品主单位坐标。旧版 Rust 遇到 0025 库不可直接继续服务，尤其会跨销售单位删除规则；不得用旧 Rust 镜像连接已迁移库。须恢复迁移前备份和旧版工件，或使用兼容当前数据库的 Go 版本前向修复。核验方法见[部署指南](deployment.md#0025-历史运费单位升级与回退)和[运费接口及导入约定](freight-sales-unit-api.md)。
- 旧容器、失败容器和备份文件名都使用版本/时间后缀，不复用固定 `sales-ordering-old`，否则第二次升级会重名冲突；留存容器只作回滚对象，不参与服务发现。
- 记录回滚原因、涉及 digest 与数据库备份路径；生产操作仍按运维既有审批边界执行。

## 不在本文范围

- 自动部署、自动回滚和定时任务；
- 真实智邦 ERP 写入验证；
- 镜像仓库可见性变更与凭据发放；
- 前端/业务功能变更。

以上均需另行授权。
