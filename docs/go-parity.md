# Go 迁移与验收表

v1.0.23 起由原生 Go 后端提供生产入口，React、HTTP 契约、SQLite 迁移历史与资源布局沿用原实现。行为基线为 GitHub `60670bafbef3ebb617911c816660537a56fd2b09`（v1.0.22）；Rust 源码保留作离线对照，不进入 Actions 或发布。v1.0.24 起发布候选统一在原生 Linux x86_64 上以固定工具链（`.go-version` 的 Go 1.26.11 与 `scripts/toolchain.env` 的 musl 1.2.4-2）构建：`GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc -tags netgo` 与外部静态链接 `-linkmode external -extldflags -static`，运行时不依赖 glibc；`go-sqlite3` 仍经 CGO 静态编译进程序，执行同一份 SQLite 脚本、触发器和 JSON 函数，`x/crypto` 复用 Argon2id PHC 格式，`x/term` 在交互启动时关闭密码回显，`x/net/html` 解析数量组页面。

## 本地启动与回归

从工作树根目录执行。演示实例绑定回环随机端口，使用全新临时库。构建前端会生成公开资源及私有手册。

```sh
(cd web && npm ci --no-audit --no-fund && node build.mjs)
mkdir -p target
# 本机演示可用原生工具链；发布候选必须使用下方静态 musl 参数：
CGO_ENABLED=1 go build -mod=readonly -o target/sales-go ./cmd/sales
target/sales-go --mode demo --port 0 --insecure-http --db-path "$(mktemp -d "$PWD/target/demo.XXXXXX")/sales.sqlite"
```

指定本地 `MOCK_TEST_BRIDGE_BIN` 后运行 `bash scripts/ci.sh`：构建前端与受控手册产物，运行 Chromium 86、前端、mock 和发布标签检查，再调用 `scripts/ci-go.sh` 完成工具链校验、gofmt、模块校验、vet、GCC 竞态测试、静态 musl 非竞态测试、迁移重启及强制三层回归，并用同一候选构建 `target/sales-go`。静态 musl 构建参数固定为 `GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc -tags netgo` 与 `-linkmode external -extldflags -static`，构建前由 `scripts/check-toolchain.sh` 核对版本、`libc.a` 摘要与原生 linux/x86_64 架构。官方 Runner 执行同一入口，此外还会运行 `scripts/go-image.sh`、`scripts/runtime-network-check.sh` 与 `scripts/runtime-compat.sh`。只跑 `go test ./...` 会跳过需要外部二进制和栈清单的用例。`bash scripts/go-parity.sh diagnose` 是单独的历史差分审计，需要 Rust 工具链与冻结对象，不在 CI 或发布中运行。

Orca 的 linked worktree 使用 `.git` 文件，而 Go 的 VCS 戳只识别 `.git` 目录；`scripts/ci-go.sh` 会在这种干净本地工作树中用同提交的临时普通 clone 构建候选，官方 checkout 直接在干净工作树以 `-buildvcs=true` 构建并核对 `vcs.revision`、`vcs.modified=false`。工作树有未提交的已跟踪或未忽略文件时，官方 Runner 直接拒绝；本地只生成不带 VCS 戳的候选并打印警告，仅用于本地验证、不得发布。版本取自根目录 `VERSION`，通过 `-X main.version` 写入二进制，`target/sales-go --version` 必须与文件一致。

|验收入口|检查范围|
|---|---|
|`TestDocumentedRoutes`|下表与实际路由注册一致，路径覆盖不代表每种业务组合均已验证。|
|`TestBinaryOrderRejections`|用冻结 Rust 样本 `testdata/order-errors.json` 对 Go 实际进程发送原始 HTTP。检查试算、建单、直接开合同、退回重提的首错及下标，空配送方式和显式 `remark:null` 均应 422。对比每次拒绝前后的 12 张业务表、单号、Bridge 提交与补写、模拟新增次数。合法重提保留单号，合法直开仅新增一次。141 收货地址契约的两项有意变化（`OrderInput` 新增 `shipping_selection`；试算不再回填客户档案地址）由 `testdata/order-errors-shipping-141.json` 具名覆盖 12 条，其余 192 条仍逐字对照冻结样本。|
|`TestBinaryOrderRejections` 手工调价|四条路径分别提交 `prices` 中的 `[1,100]`、`[1,100,null]` 和带有效行键的 `[1,100,"sale"]`。核对 10 件商品单价 100 分、合计 1000 分，重复提交不重复取号、记账或新增合同。缺必填项返回 422，多余元素返回 400。|
|`TestBinaryConnectionProbe`|用实际 Bridge 的会话计数区分已登录与未登录。匿名、客户、管理员分别验证地址缺失、错误类型、空串和可达性，确认缺失时不外发。|
|`TestBinaryReceiptReplay`|检查 Go 的回执字节、同请求重试、异内容冲突，确保不重复新增订单、取号或记账。|
|`TestBinaryUpgradeRestart`|用 Go 二进制在隔离副本验证新库、v16、v24 升级到 0026、重启和历史数据保留；0025 保留旧运费表但不推断旧规则单位，0026 新增独立收货地址进度表，正常服务可继续升级使用。冻结 Rust 回退只由离线审计覆盖，不能把旧 Rust 用于 0025 库。|

`extract_schema.go` 按 Rust DTO 区分必填、默认和可空字段。`extract.go` 依原始顺序验证已知字段和数组元素，过滤允许忽略的字段后再交给业务解码。`extract_query.go` 按路由和原查询顺序处理参数。历史快照、导入、Bridge 响应仍用原有解码流程。提取失败返回纯文本，业务校验保留中文 JSON 与行级错误。管理员旧接口 `GET /api/admin/rules` 的基线 SQL 引用了缺失的 `rebate_bps` 列，原版与候选均返回数据库错误 500，现有 React 使用新的规则接口。

按原 Rust 结构体的字段定义，数组中的结构体只有声明了默认值的字段才能省略，包括结构体整体声明的默认值。可空字段允许显式 `null` 和对象键缺失。手工价 `Price.row_key` 有默认值，手工赠品 `Gift.source_product_id` 在数组中须给出第三项，允许为 `null`。订单输入和 `expected` 快照都遵循这套规则，缺少必填项和多余元素不放宽。

官方 Linux/amd64 Runner 只在 `scripts/ci-go.sh` 构建一次 `target/sales-go`，使用外部静态链接和 `-tags netgo`；要求 `go version -m` 的 `vcs.revision` 等于检出提交、`vcs.modified=false`、`CGO_ENABLED=1`、`GOARCH=amd64`、`GOOS=linux`、`GOAMD64=v1`、`-tags=netgo`、`-trimpath=true` 且入口包为 `cmd/sales`，记录 `target/sales-go.buildinfo`、`target/sales-go.link.txt` 与 `target/sales-go.sha256`，并以 `readelf` 拒绝任何动态解释器或 `DT_NEEDED` 依赖。同一个二进制依次用于 GCC 竞态与静态 musl 非竞态测试、三层回归、容器烟测、升级烟测、默认隔离网络与旧正式负控/ENOSYS 对照、候选镜像；不重复编译。`scripts/ci-go.sh`、`scripts/go-image.sh`、`scripts/runtime-compat.sh` 与 `scripts/verify-image-archive.sh` 各自复核 SHA-256 或 buildinfo，镜像内程序与归档摘要再核对一次，PR 不推镜像。

`scripts/go-parity.sh` 是保留的离线审计入口（基线 `60670bafbef3ebb617911c816660537a56fd2b09`、冻结 #81 `ebe41598b5a7a537bf97815d7c6229c38e84de70`）。正式模式曾由 GitHub Actions 调用，但在本版本已从 CI、发布和缓存链路移除；脚本中的 Actions 校验只属于历史审计。需要时在隔离环境由审计人员显式运行：单独获取两个固定提交、核对除 `tests/parity/` 外无差异、构建冻结 Rust 源码并运行 22 项 `compare` 或本地 `diagnose`，来源与摘要必须真实。升级与回退判断以当前 Go 的实际迁移结果和正式运维流程为准，不用旧 Rust 对照结果替代新版本验收。

## 客户商品运费按销售单位（0025）

Go 直接执行 `migrations/0025_freight_sales_units.sql`，无需更改 Rust 源码。旧 `customer_product_freight` 整表保留为 `legacy_customer_product_freight`，不复制、不推断单位、不参与新列表或计价；旧审计与手填记录保留，新增的 `unit_id` 可空。旧手填记录只供历史单据回看，采纳返回 400；新订单手填记录保存实际销售单位。

- 规则接口：`GET /api/admin/freight` 支持 `unit_id`；`PUT,DELETE /api/admin/freight/{customer_id}/{product_id}/{unit_id}`。写入在同一 `BEGIN IMMEDIATE` 事务中按 `expected_revision` 核对当前版本，写后读回金额和版本。删除必须带正整数 `expected_revision`。相同金额保存返回当前版本回执，不新增无意义审计行。
- 采纳与联合保存：`POST /api/admin/freight/manual/{id}/adopt` 必须带 `expected_revision`。`PUT /api/admin/customer-policies/{customer_id}` 的 `freights` 可含同一商品多个销售单位；核对单位不重复、目录单位有效、版本与金额基线一致，整批事务失败回滚并返回 `freights.N` 路径。
- CSV 与联合模板：独立运费 CSV 固定六列，单位必须唯一匹配具体销售单位；同客户、商品、单位重复报错。预检凭证绑定操作者、文件、覆盖选项、档案与当前规则版本，确认时重新解析并核对，任一变化整批拒绝。联合导入的运费坐标包含单位，同坐标同金额合并、不同金额报错，预检 `new_state` 含 `unit_id` 与 `unit_cents`。
- 计价：试算按行实际 `unit_id` 精确查规则；无规则按 0，手填含显式 0 优先，不按换算率折算。正常行、自动搭赠和手工赠送使用各自实际单位；修改规则不回写旧快照，合同金额只含商品应收，快照 `freight_cents` 与合同运费参考一致。

对应回归位于 `internal/sales/freight_sales_test.go`，并在 `policy_test.go`、`import_batch_test.go`、`integration_test.go` 中覆盖单条版本/同价回执、采纳、列表筛选、组合保存整批回滚、并发保存、直接 CSV 预检改动与旧库升级；`TestBundledSQLiteRuntimeContract` 核对静态 SQLite 版本、`THREADSAFE=1`、JSON、外键、`busy_timeout`、事务回滚与锁竞争恢复，`scripts/upgrade-smoke.mjs` 核对 1–26 迁移 SHA-384、完整性、历史单、旧运费归档、删包保件、0026 进度表不回填与重启。日常先跑 `go vet ./...`、`go test -race ./...`；完整静态 musl 非竞态、三层、镜像与运行时门禁使用 `scripts/ci.sh`、`scripts/go-image.sh`、`scripts/runtime-network-check.sh`、`scripts/runtime-compat.sh`。旧 Rust 冻结套件仅作离线对照；它不能覆盖 0025，也不能作为回退到 Rust 的依据。

## 客户收货地址选择（0026）

Go 直接执行 `migrations/0026_contract_shipping_progress.sql`，新增独立收货地址进度表，不回填旧订单。`GET /api/customers/{customer_id}/shipping-addresses` 返回 `customer_id`、`addresses` 与 `shipping_write_enabled`，每个地址固定含 `address_id`、`address_version`、三态 `is_default`、`recipient`、`mobile`、`phone`、`address`、`postal_code`；路径客户 ID 严格规范十进制，原串 ID 不转数字。草稿、试算、下单和退回重提接受 `shipping_selection {address_id, address_version}`，未选时不回填客户档案、不调用收货地址接口，自提清空地址字段。

Bridge 契约参考 `eceb3ae8225fdf70b9ef5d029bad56bf9896e7e9` 的 `docs/API.md` 和 `docs/SHIPPING-ADDRESSES.md`：列表成功为 `ok:true,customer_id,addresses`；合同 GET/PUT 成功为 `ok:true,ord,customer_id,shipping_address`（五字段对象或整体 `null`，不回传地址 ID/版本）；错误信封固定 `{ok:false,error:{code,message,hint}}`。销售端按 `error.code` 区分提交前拒绝与已尝试提交，`upstream_rejected`、`upstream_duplicate`、`upstream_uncertain`、`readback_mismatch`、`upstream_timeout` 均保留已建合同、只做只读核对，不自动重试或再次新增；缺少 ID 的内容匹配仅提示待核，不推断或重写。

收货地址核对独立于合同、审核与返利。`POST /api/orders/{id}/shipping-address/reconcile` 只接受整数 `expected_revision`，只 GET 已有合同，冲突或超时保留进度并使普通冲突动作暂停；进程重启和并发重试只恢复未完成阶段，合同新增最多一次。能力探测严格 fail-closed：真实 Bridge 当前读写能力恒为 `false` 且列表/合同 GET/PUT 返回 `500 config_error`，销售端映射为 `503` 而非空列表；未选或只读时仍可留空建单，已选不得误标成功。销售端收货地址客户端当前仅允许回环地址，真实上游审批窗口、锁与原子写入未验证前不得启用。

对应回归位于 `internal/sales/shipping_test.go`、`shipping_flow_test.go`、`shipping_regression_test.go` 和 `shipping_bridge_live_test.go`，覆盖直开、财审、草稿恢复与退回重提、默认后清空、无地址零调用、人工改址、同 ID 内容变化、超时只读核对、重启恢复、并发防重复新增、归属与脱敏、旧 Bridge 能力缺失/错误类型/探测超时及真实本地 Bridge 默认关闭能力。全部使用回环合成数据，不连接生产或真实智邦。

## 对接约定

所有实现位于 `internal/sales` 包。主干负责 `go.mod`、`go.sum`、`shared.go`、`modules.go`、启动与最终注册。每组提供形如 `func RegisterCatalog(app *App, routes Routes) error` 的注册函数，填充 `routes["GET /api/..."] = handler`，各 handler 由主干统一包鉴权、错误处理和 no-store。`Handler` 返回 error 或返回 `JSON(w,200,data)` / `NoContent(w)`。业务权限由各 handler 检查。`Object` 统一原 Rust JSON 字段名，金额用 int64，Decode 保留 json.Number，读用 Int、Str、Obj、Objects。模块私有符号和文件名用对应前缀。主干提供 `OpenDB(path string) (*sql.DB,error)`，测试使用 `t.TempDir()`。

|组|注册与接口|范围与验收点|
|---|---|---|
|A `catalog_`|RegisterCatalog，赋值 app.Catalog|客户、商品、单位、目录、报价镜像、业务类型和物流（含持久化缓存）、智邦设置及高级配置，不含 admin/members。Settings 已按优先级合并含默认 JSON。Customer 未找到返回 nil，Products 带方案价，UnitScheme 返回命中方案或 nil，Bridge 返回原响应。目录冷启动限时、过期单飞、失败退避、手动刷新、网关身份。|
|B `contract_`|RegisterContract，赋值 app.Contract，提供 StartShipment(ctx context.Context,app *App)|合同预览、查询、补建、链接、发货与履约，含 catalog.rs 中合同组装、base_quantity、invoice-options、映射验证、提交重试与回读。Submit 传非 nil revision 表示审核并提交。Validate 在保存前检查快照，AttachDetail 原地补预览。覆盖 4102/4637/4089/4023、物流、金额、历史快照、结果不明只回查。|
|C `policy_`|RegisterPolicy，赋值 app.Policy|全部规则、新旧接口、种类、组合保存、政策备注、运费。Resolve 在传入事务内统一返回规则命中、类型、运费、备注。RecordFreight 与订单同事务。验证版本冲突、拆分、跨客户和历史规则迁移。|
|D `import_`|RegisterImport|policy-import 全部端点及运费导入，CSV、XLSX、预检、批次确认、回执、关闭、版本并发与失败整批回滚。|
|E `report_`|RegisterReport，提供 (*App).Static(next http.Handler) http.Handler|报表、订单导出、月结、手册、静态 fallback 及其缓存。验证别名、日期和角色。手册路由由主干传入已登录身份，静态由主干转发原 URI。|
|主干|RegisterCore|账号会话与 admin/members、试算、草稿、订单、sales-contracts、动作与退回重提、流水与事件、行错误和报价过期、权限裁剪、审计。|

主干优先执行 CLI `hash-admin-password`、`-h`、`--help`。其余 CLI `--mode`、`--port`、`--bind`、`--db-path` 或 `--data-root`、`--web-dist`、`--catalog-fields`、`--zhibang-url`、`--admin-password-file`、`--insecure-http` 按 `src/launch.rs` 验证。复用 `migrations/0001` 至 `0026`、`_sqlx_migrations` SHA-384 和 `demo/seed.sql`，验证新建、旧库、重复启动、回退、异常历史。独立库、独立端口，禁止直连生产。

环境变量按组核对：主干 `SALES_CATALOG`、`SALES_DB_PATH`、`SALES_WEB_DIST`、`SALES_BIND`、`SALES_PORT`、`SALES_ADMIN_PASSWORD_HASH`、`SALES_COOKIE_SECURE`、`SALES_ORDER_NUMBER_PREFIX`。A `SALES_CATALOG_REBUILD_TIMEOUT_SECS`、`SALES_CATALOG_REFRESH_BACKOFF_SECS`、`ZHIBANG_URL`、`ZHIBANG_CATALOG_FIELDS`、`ZHIBANG_BRIDGE_TOKEN`。B `ZHIBANG_CONTRACT_LIST_FIELDS`、`ZHIBANG_CONTRACT_POLICY_FIELDS`、`ZHIBANG_CONTRACT_WRITE`、`ZHIBANG_SHIPMENT_FIELDS`、`ZHIBANG_SHIPMENT_SYNC_SECONDS`。E `SALES_MANUAL_ROOT`。

## 路由清单

按 `src/main.rs` 的 `app_with_manuals` 与 `src/fulfillment.rs` 的 `routes` 清点，Rust 基线共 93 个方法与路径组合；Go 另增 1 个客户政策总览只读聚合端点和 2 个收货地址路由，下表共 96 个。Go 的 `/manual/{filename...}` 同时覆盖 Rust 的 `/manual/` 和 `/manual/{*filename}`。下表用于核对注册范围，单列的别名也须通过相同权限检查。GET 隐含 HEAD。静态目录在路由之外处理。

|模块|方法|路径|
|---|---|---|
|主干|GET|`/api/health`|
|主干|POST|`/api/auth/login`|
|主干|GET|`/api/auth/session`|
|主干|POST|`/api/auth/logout`|
|主干|GET,POST|`/api/personnel/accounts`|
|主干|DELETE|`/api/personnel/accounts/{username}`|
|主干|POST|`/api/personnel/accounts/{username}/password`|
|主干|GET,POST,DELETE|`/api/admin/members`|
|主干|POST|`/api/quote`|
|主干|POST|`/api/sales-contracts`|
|主干|GET|`/api/order-drafts`|
|主干|GET,PUT|`/api/order-drafts/{id}`|
|主干|DELETE|`/api/order-drafts/{id}/{revision}`|
|主干|GET,POST|`/api/orders`|
|主干|GET,DELETE|`/api/orders/{id}`|
|主干|POST|`/api/orders/{id}/actions`|
|主干|POST|`/api/orders/{id}/resubmit`|
|A|GET|`/api/customers`|
|A|GET|`/api/customers/{customer_id}/shipping-addresses`|
|A|GET|`/api/products`|
|A|GET|`/api/products/units`|
|A|GET|`/api/catalog`|
|A|GET|`/api/business-type-options`|
|A|GET|`/api/logistics-companies`|
|A|GET|`/api/price-schemes`|
|A|POST|`/api/price-schemes/refresh`|
|A|GET,PUT|`/api/admin/zhibang-settings`|
|A|POST|`/api/admin/zhibang-settings/test`|
|A|GET,PUT|`/api/admin/zhibang-settings/advanced`|
|B|GET|`/api/invoice-options`|
|B|GET,POST|`/api/orders/{id}/fulfillment`|
|B|POST|`/api/orders/{id}/fulfillment/refresh-shipment`|
|B|GET|`/api/orders/{id}/contract-preview`|
|B|GET|`/api/orders/{id}/contract-lookup`|
|B|POST|`/api/orders/{id}/contract-submit`|
|B|POST|`/api/orders/{id}/contract-link`|
|B|POST|`/api/orders/{id}/shipping-address/reconcile`|
|C|GET|`/api/rebate-types`|
|C|GET|`/api/admin/rules`|
|C|POST,DELETE|`/api/admin/rules/{customer_id}/{product_id}`|
|C|GET|`/api/admin/default-rules`|
|C|POST|`/api/admin/default-rules/category`|
|C|POST,DELETE|`/api/admin/default-rules/product/{product_id}`|
|C|GET|`/api/admin/freight`|
|C|GET|`/api/admin/freight/manual`|
|C|POST|`/api/admin/freight/manual/{id}/adopt`|
|C|PUT,DELETE|`/api/admin/freight/{customer_id}/{product_id}/{unit_id}`|
|C|GET,POST|`/api/admin/rebate-types`|
|C|GET,POST|`/api/admin/rebate-rules`|
|C|DELETE|`/api/admin/rebate-rules/{id}`|
|C|GET,POST|`/api/admin/gift-rules`|
|C|DELETE|`/api/admin/gift-rules/{id}`|
|C|GET|`/api/admin/customer-policy-overview`|
|C|GET,PUT|`/api/admin/customer-policies/{customer_id}`|
|C|GET|`/api/admin/rebate-policies`|
|C|POST,DELETE|`/api/admin/rebate-policies/{customer_id}/{product_id}/{kind}`|
|D|GET|`/api/admin/freight/import/template`|
|D|POST|`/api/admin/freight/import/preview`|
|D|POST|`/api/admin/freight/import/confirm`|
|D|POST|`/api/admin/policy-import/{kind}`|
|D|POST|`/api/admin/policy-import/{kind}/preview`|
|D|GET|`/api/admin/policy-import/customer-policies/template.xlsx`|
|D|POST|`/api/admin/policy-import/customer-policies/parse-xlsx`|
|D|GET|`/api/admin/policy-import/customer-policies/template`|
|D|POST|`/api/admin/policy-import/{kind}/confirm`|
|D|GET|`/api/admin/policy-import/{kind}/batches/{batch_id}`|
|D|POST|`/api/admin/policy-import/{kind}/batches/{batch_id}/close`|
|E|GET|`/api/manual`|
|E|GET|`/manual`|
|E|GET|`/manual/`|
|E|GET|`/manual/{*filename}`|
|E|GET|`/api/orders/export`|
|E|GET|`/api/gifts`|
|E|GET|`/api/gifts/export`|
|E|GET|`/api/reports/gifts`|
|E|GET|`/api/reports/gifts/export`|
|E|GET|`/api/rebates`|
|E|GET|`/api/rebates/export`|
|E|GET|`/api/month-end/export`|
