# Go 迁移与验收表

基线为 GitHub `60670bafbef3ebb617911c816660537a56fd2b09`。Go 候选已接入下表各模块，保留 Rust、React 和原发布入口。草稿版仅用于隔离验收。Go 1.26+，开启 CGO 并安装本机 C 编译器。`go-sqlite3` 用于执行同一份 SQLite 脚本、触发器和 JSON 函数，`x/crypto` 复用 Argon2id PHC 格式，`x/term` 在交互启动时关闭密码回显，`x/net/html` 解析数量组页面。

## 本地启动与回归

从工作树根目录执行。演示实例绑定回环随机端口，使用全新临时库。构建前端会生成公开资源及私有手册。

```sh
(cd web && npm ci --no-audit --no-fund && node build.mjs)
mkdir -p target
CGO_ENABLED=1 go build -mod=readonly -o target/sales-go ./cmd/sales
target/sales-go --mode demo --port 0 --insecure-http --db-path "$(mktemp -d "$PWD/target/demo.XXXXXX")/sales.sqlite"
```

指定本地 `MOCK_TEST_BRIDGE_BIN` 后，依次执行 `bash scripts/ci.sh` 和 `bash scripts/ci-go.sh`。前者构建 Rust 基线与前端并验证模拟栈，后者运行 gofmt、模块校验、vet、竞态检查、双栈及 Go 三层回归。只跑 `go test ./...` 会跳过需要外部二进制和栈清单的用例。

Orca 的 linked worktree 使用 `.git` 文件，而 Go 的 VCS 戳只识别 `.git` 目录；`scripts/ci-go.sh` 会在这种本地工作树中用同提交的临时普通 clone 构建候选，官方 checkout 仍直接在干净工作树构建。工作树有未提交的已跟踪或未忽略文件时脚本会拒绝构建，避免产生名不副实的 `vcs.modified=false`。

|验收入口|检查范围|
|---|---|
|`TestDocumentedRoutes`|下表与实际路由注册一致，路径覆盖不代表每种业务组合均已验证。|
|`TestBinaryOrderRejections`|对两端发送原始 HTTP。检查试算、建单、直接开合同、退回重提的首错及下标，空配送方式和显式 `remark:null` 均应 422。对比每次拒绝前后的 12 张业务表、单号、Bridge 提交与补写、模拟新增次数。合法重提保留单号，合法直开仅新增一次。|
|`TestBinaryOrderRejections` 手工调价|四条路径分别提交 `prices` 中的 `[1,100]`、`[1,100,null]` 和带有效行键的 `[1,100,"sale"]`。核对 10 件商品单价 100 分、合计 1000 分，重复提交不重复取号、记账或新增合同。缺必填项返回 422，多余元素返回 400。|
|`TestBinaryConnectionProbe`|用实际 Bridge 的会话计数区分已登录与未登录。匿名、客户、管理员分别验证地址缺失、错误类型、空串和可达性，确认缺失时不外发。|
|`TestBinaryReceiptReplay`、`TestBinaryRollback`|在隔离副本上顺序切换 Rust 和 Go，检查历史迁移、回执字节、重试、冲突、运费记录和单号。回退时先停写、备份并关闭实例，再让旧程序打开副本验证，不能同时以两套服务写同一库。|

`extract_schema.go` 按 Rust DTO 区分必填、默认和可空字段。`extract.go` 依原始顺序验证已知字段和数组元素，过滤允许忽略的字段后再交给业务解码。`extract_query.go` 按路由和原查询顺序处理参数。历史快照、导入、Bridge 响应仍用原有解码流程。提取失败返回纯文本，业务校验保留中文 JSON 与行级错误。管理员旧接口 `GET /api/admin/rules` 的基线 SQL 引用了缺失的 `rebate_bps` 列，原版与候选均返回数据库错误 500，现有 React 使用新的规则接口。

Rust 结构体按数组提交时，尾部只有声明了 `serde(default)` 的字段才能省略，包括结构体整体声明的默认值。`Option` 允许显式 `null` 和对象键缺失。手工价 `Price.row_key` 有默认值，手工赠品 `Gift.source_product_id` 在数组中须给出第三项，允许为 `null`。订单输入和 `expected` 快照都遵循这套规则。

官方 Linux/amd64 Runner 只在 `scripts/ci-go.sh` 构建一次 `target/sales-go`，使用 `-buildvcs=true`，并要求 `go version -m` 的 `vcs.revision` 等于检出提交、`vcs.modified=false`、`CGO_ENABLED=1` 且入口包为 `cmd/sales`。同一个二进制依次用于 Go 三层回归、冻结 #81 正式 `compare` 和候选镜像，不重复编译或上传产物；`scripts/ci-go.sh`、`scripts/go-parity.sh` 与 `scripts/go-image.sh` 各自复核 SHA-256，正式 `compare` 另将 `target/sales-go.sha256`、清单和 `go version -m` 绑定到同一提交并在结束时再次核对，镜像内用真实 SHA-256 再次核对同一摘要，PR 不推镜像。

`scripts/go-parity.sh compare` 只在 GitHub Actions 中接受正式模式。它在 `RUNNER_TEMP` 取得 Rust 基线 `60670bafbef3ebb617911c816660537a56fd2b09` 和冻结提交 `ebe41598b5a7a537bf97815d7c6229c38e84de70` 的对象，建立独立临时仓库并检出冻结提交；不向共享仓库注册 worktree，退出时只删除自己创建的目录。脚本先核对两个提交之间除 `tests/parity/` 外没有文件差异（其中 Rust、迁移、模拟、前端及锁文件必须一致），再用冻结源码构建 Rust release；前端源码与该冻结树一致时复用主工作树刚构建的静态产物，否则在冻结树重新构建。随后读取实际 Bridge 摘要，写出 `origin=ci`、当前 run URL、候选提交与三份摘要的清单，并在日志中打印清单。清单提交取 `git rev-parse HEAD` 并和 `GITHUB_SHA`、Go 的 `vcs.revision` 交叉核对；PR 事件下它是 GitHub 生成的合并提交，要求恰有两个父项且第二父项等于 PR head，日志同时记录实际父项与 PR base，不假设事件 base 一定是合并提交的直接父项。最后运行完整的 22 项 `compare`，要求 `fullComparison=true`、全部 22 项及所有差异计数为零、93 条路由矩阵存在，报告和清单只在 runner 的 `target/` 留存，不上传。

事件中的 PR base 必须等于合并提交第一父项或为其祖先。若主分支在创建 PR 后有更新，脚本会获取第一父项的历史并验证祖先关系。最终报告必须恰含冻结套件的 22 个唯一场景，每项 `http`、`requests`、`wire`、`db`、`coverage` 均严格为数字零，比较路径为空且 93 条路由矩阵完整；重复、缺项、未知、空集、非零、无效类型及清单摘要错配均失败。冻结差分只在涉及 Go、Rust、迁移、模拟、前端、内嵌默认配置或相关构建与 CI 脚本时运行。纯文档等无关改动不增加这一步的等待。本地只能运行 `diagnose`，其清单来源为 `local`，不能替代官方 `compare`。

## 客户商品运费按销售单位（0025）

Go 直接执行 `migrations/0025_freight_sales_units.sql`，无需更改 Rust 源码。旧 `customer_product_freight` 整表保留为 `legacy_customer_product_freight`，不复制、不推断单位、不参与新列表或计价；旧审计与手填记录保留，新增的 `unit_id` 可空。旧手填记录只供历史单据回看，采纳返回 400；新订单手填记录保存实际销售单位。

- 规则接口：`GET /api/admin/freight` 支持 `unit_id`；`PUT,DELETE /api/admin/freight/{customer_id}/{product_id}/{unit_id}`。写入在同一 `BEGIN IMMEDIATE` 事务中按 `expected_revision` 核对当前版本，写后读回金额和版本。删除必须带正整数 `expected_revision`。相同金额保存返回当前版本回执，不新增无意义审计行。
- 采纳与联合保存：`POST /api/admin/freight/manual/{id}/adopt` 必须带 `expected_revision`。`PUT /api/admin/customer-policies/{customer_id}` 的 `freights` 可含同一商品多个销售单位；核对单位不重复、目录单位有效、版本与金额基线一致，整批事务失败回滚并返回 `freights.N` 路径。
- CSV 与联合模板：独立运费 CSV 固定六列，单位必须唯一匹配具体销售单位；同客户、商品、单位重复报错。预检凭证绑定操作者、文件、覆盖选项、档案与当前规则版本，确认时重新解析并核对，任一变化整批拒绝。联合导入的运费坐标包含单位，同坐标同金额合并、不同金额报错，预检 `new_state` 含 `unit_id` 与 `unit_cents`。
- 计价：试算按行实际 `unit_id` 精确查规则；无规则按 0，手填含显式 0 优先，不按换算率折算。正常行、自动搭赠和手工赠送使用各自实际单位；修改规则不回写旧快照，合同金额只含商品应收，快照 `freight_cents` 与合同运费参考一致。

对应回归位于 `internal/sales/freight_sales_test.go`，并在 `policy_test.go`、`import_batch_test.go`、`integration_test.go` 中覆盖单条版本/同价回执、采纳、列表筛选、组合保存整批回滚、并发保存、直接 CSV 预检改动与旧库升级。日常先跑 `go vet ./...`、`go test -race ./...`；完整三层使用 `scripts/ci-go.sh`。冻结套件仍从独立临时树运行，不与新增功能验收合并成一次通过结论。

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

主干优先执行 CLI `hash-admin-password`、`-h`、`--help`。其余 CLI `--mode`、`--port`、`--bind`、`--db-path` 或 `--data-root`、`--web-dist`、`--catalog-fields`、`--zhibang-url`、`--admin-password-file`、`--insecure-http` 按 `src/launch.rs` 验证。复用 `migrations/0001` 至 `0025`、`_sqlx_migrations` SHA-384 和 `demo/seed.sql`，验证新建、旧库、重复启动、回退、异常历史。独立库、独立端口，禁止直连生产。

环境变量按组核对：主干 `SALES_CATALOG`、`SALES_DB_PATH`、`SALES_WEB_DIST`、`SALES_BIND`、`SALES_PORT`、`SALES_ADMIN_PASSWORD_HASH`、`SALES_COOKIE_SECURE`、`SALES_ORDER_NUMBER_PREFIX`。A `SALES_CATALOG_REBUILD_TIMEOUT_SECS`、`SALES_CATALOG_REFRESH_BACKOFF_SECS`、`ZHIBANG_URL`、`ZHIBANG_CATALOG_FIELDS`、`ZHIBANG_BRIDGE_TOKEN`。B `ZHIBANG_CONTRACT_LIST_FIELDS`、`ZHIBANG_CONTRACT_POLICY_FIELDS`、`ZHIBANG_CONTRACT_WRITE`、`ZHIBANG_SHIPMENT_FIELDS`、`ZHIBANG_SHIPMENT_SYNC_SECONDS`。E `SALES_MANUAL_ROOT`。

## 路由清单

按 `src/main.rs` 的 `app_with_manuals` 与 `src/fulfillment.rs` 的 `routes` 清点，共 93 个方法与路径组合。Go 的 `/manual/{filename...}` 同时覆盖 Rust 的 `/manual/` 和 `/manual/{*filename}`。下表用于核对注册范围，单列的别名也须通过相同权限检查。GET 隐含 HEAD。静态目录在路由之外处理。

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
