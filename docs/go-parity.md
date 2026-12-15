# Go 迁移与验收表

基线为 GitHub `60670bafbef3ebb617911c816660537a56fd2b09`，保留 Rust 和 React 原版。当前为迁移中，表内各组须独立验收，禁止用草稿版切生产。Go 1.26+，开启 CGO 并安装本机 C 编译器，用 `go build -o target/sales-go ./cmd/sales`，从根目录运行。`go-sqlite3` 用于执行同一份 SQLite 脚本、触发器和 JSON 函数，`x/crypto` 复用 Argon2id PHC 格式，`x/term` 在交互启动时关闭密码回显。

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

主干优先执行 CLI `hash-admin-password`、`-h`、`--help`。其余 CLI `--mode`、`--port`、`--bind`、`--db-path` 或 `--data-root`、`--web-dist`、`--catalog-fields`、`--zhibang-url`、`--admin-password-file`、`--insecure-http` 按 `src/launch.rs` 验证。复用 `migrations/0001` 至 `0024`、`_sqlx_migrations` SHA-384 和 `demo/seed.sql`，验证新建、旧库、重复启动、回退、异常历史。独立库、独立端口，禁止直连生产。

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
|C|PUT,DELETE|`/api/admin/freight/{customer_id}/{product_id}`|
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
