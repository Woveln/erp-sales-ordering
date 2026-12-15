# Rust→Go 黑盒差分契约套件（tests/parity）

基线：`60670bafbef3ebb617911c816660537a56fd2b09`（v1.0.22）。本目录是唯一可写范围，
不改任何业务代码。目的：为 Go 等价重写冻结可重复的黑盒行为——双实例同输入，
比对 HTTP 响应、SQLite 副作用、mock 外发载荷三层。基线自对照通过只证明套件自洽，
**不证明 Go 等价**；Go 二进制未到位前结论栏只能写「待对照」。

## 结构

| 文件 | 作用 |
|---|---|
| `run.mjs` | 运行器：双栈同场景顺序执行、归一化比对、退出码语义见文件头 |
| `scenarios.mjs` | 场景函数（两侧各跑一遍）：登录会话、未登录探针、档案、试算、单位/镜像、草稿、订单生命周期、金额/返利/搭赠/运费、政策导入、人员设置、合同写入(4089/4023)、Bridge 掉响应重试、报表导出、价格方案 |
| `stack.mjs` | 每侧独立栈：mock 智邦 + 独立 zhibang-bridge + 主实例 + 镜像实例（`unitjb` 整数单位键 + 4637 映射）；旧库场景可把主库预置到第 17 号迁移再启动 |
| `routes.mjs` | 全路由枚举（抄自基线 `src/main.rs::app_with_manuals` + `fulfillment::routes`），含 guard 与覆盖场景标注 |
| `normalize.mjs` | 归一化：RFC3339/SQLite 时间戳、UUID、单号、智邦 ID、哈希、迁移耗时；XLSX 按语义摘要比对（工作表名、冻结、筛选、单元格类型+值），不比主题/元数据/样式排布——Go 标准库手写 OOXML 与 rust_xlsxwriter 必然不同构，契约是单元格语义 |
| `COVERAGE.md` | `run.mjs --write-matrix` 生成的覆盖矩阵（勿手改） |

## 运行

前置（仓库根目录，本机一次性）：

```text
cargo build
cd web && npm ci --no-audit --no-fund && node build.mjs && cd ..
# Bridge 二进制默认取 ../zhibang-bridge/target/debug/zhibang-bridge，
# 或 MOCK_TEST_BRIDGE_BIN 指定；缺失时运行器直接报错，不静默跳过。
```

Rust 自对照（双侧同为参照二进制，期望全 PASS）：

```text
node tests/parity/run.mjs --write-matrix
```

故意差异负例（在候选侧把 `total_cents` 全部 +1，期望被检出，退出码 2）：

```text
node tests/parity/run.mjs --inject-diff --only quote-basic
```

子集/旧库开关：`--only a,b`、`--no-legacy`；结果 JSON 默认写 `/tmp/opencode/parity-results.json`
（可用 `--out` 改）；`--keep-stack` 保留双栈目录与日志排查。

## Go 二进制接入方法（待 Go 可用时执行）

公共约定见本仓分支 `oveln/go-backend-parity@3be39c64804a9ea29e2e356b44c31ef888294189`
的 `docs/go-parity.md`（Go 1.26+、CGO 构建：从根目录
`go build -o target/sales-go ./cmd/sales`）。本套件只引用该约定、不引入实现代码，
仍以基线 `60670ba` 为唯一行为基准保持独立；约定中的分组（A catalog / B contract /
C policy / D import / E report / 主干核心）与本套件场景一一对应，接入时按组看
COVERAGE.md 定位未过场景。接入方若变更启动契约，须同时更新本节与 `stack.mjs`
的环境构造并双跑自对照复验。

1. 构建 Go 二进制（`./cmd/sales` 产物即可），能按下列环境契约启动：
   - 必备环境变量：`SALES_PORT`、`SALES_DB_PATH`、`SALES_WEB_DIST`、`SALES_MANUAL_ROOT`、
     `SALES_CATALOG=zhibang`、
     `SALES_COOKIE_SECURE=0`、`SALES_ADMIN_PASSWORD_HASH`（argon2 哈希，与参照二进制
     `hash-admin-password` 子命令输出同格式）、`ZHIBANG_URL`、`ZHIBANG_BRIDGE_TOKEN`、
     `ZHIBANG_CATALOG_FIELDS`、`ZHIBANG_CONTRACT_LIST_FIELDS`、`ZHIBANG_CONTRACT_POLICY_FIELDS`、
     `ZHIBANG_CONTRACT_WRITE`、`ZHIBANG_SHIPMENT_FIELDS`、`ZHIBANG_SHIPMENT_SYNC_SECONDS`
     （逐项取值由 `stack.mjs` 给出，Go 端不得另定默认值）。
   - 子命令契约：被当作参照计算哈希时须支持 `hash-admin-password`（读 stdin 一行密码，stdout 输出哈希）；
     作为候选时哈希由参照二进制提供，故非硬性要求，但真实部署脚本可能依赖它。
   - 就绪信号：仅 `GET /api/health` → 200 `{"status":"ok"}`（运行器按 `SALES_PORT` 轮询，不解析启动日志）。
   - 数据库：须能对空文件执行与基线相同的 SQLite 迁移链（0001–0024）并能打开旧库继续迁移；
     表/列/约束以 `migrations/` 为准，`_sqlx_migrations` 表的内容（版本+校验和）在快照比对内。
2. 运行对照：

```text
node tests/parity/run.mjs --candidate-bin target/sales-go --ref-bin target/debug/sales-ordering
```

3. 结论口径：全 PASS 只能写「在 tests/parity 覆盖范围内与基线黑盒等价」；
   不在覆盖面内的行为（见缺口）仍需单独立项证明。不得以自对照结果宣称 Go 等价。

## 覆盖要点（逐项对应任务枚举）

- 全路由：`routes.mjs` 枚举 + 未登录探针逐条比对 + 场景级覆盖（见 COVERAGE.md）。
- 权限：admin/staff(customer=mock)/customer/othercustomer/reviewer 登录后会话形状；
  未登录、客户试算 403、非管理员规则 403、草稿私有 404、他人订单 404 等反例。
- 异常：错误密码、坏商品/客户、数量 0、手工条款无原因、过期试算 409、状态机非法动作、
  导入坏表头/坏 kind、删除不存在实体、未知 API、静态穿越路径。
- 旧库与新库：新库全迁移（每场景比对全表快照含 `_sqlx_migrations`）；
  旧库预置至 0017（含 `customer_product_rules`/`customer_category_rebates`/`product_gift_defaults`
  旧行）后启动自动迁移并试算比对。
- 生命周期并发幂等：草稿 revision 并发（200/409 集合）、提交重放幂等、退回重提并发与过期 revision 409、
  approve 并发×3、重复 approve/contract-submit 不重复建单（mock counters 比对）。
- 金额/返利/搭赠/运费：演示种子规则试算（10 箱档位、返利 bps）、手工价/手工赠品、
  运费规则 PUT/DELETE 后试算含运费、整单折扣的合同金额与返利、导出工作簿内容哈希。
- 导入导出：运费导入模板/预览坏表、政策导入模板 CSV→preview→direct import、XLSX 模板与 parse-xlsx 垃圾输入、
  订单/赠品/返利/月末导出（状态+类型+单元格语义摘要）。
- 分阶段导入账号头：`X-Policy-Expected-Account`（base64url-nopad 用户名）覆盖缺失 409
  `import_account_required`、错配 409 `import_account_mismatch`（且不写批次）、正确头走通
  preview→confirm→回放幂等→批次查询/关闭全链路（镜像实例，含预检令牌篡改反例）。
- 单位：镜像实例单位 7（盒，专属价）/单位 6（件价）/无单位/坏单位试算；主实例同请求对照。
- 4637：镜像合同写入配置 `base_quantity→sysIcusIInheritIdIidI4637`，外发 `last-contract-add`/`last-detail-save` 与单号/行 ID 归一后逐字比对；主实例无 4637 映射的跳过行为由探针+详情比对覆盖。
- 4089：优惠政策文本经 Bridge 补写（赠品行规则名/手工赠送、正常行返利类型名），`last-detail-save` 快照比对。
- 物流 4023：送货单 `logistics_company=顺丰速运` 逐行写入、预览与外发比对；自提单清空不写。
- Bridge 重试：mock `drop-next-add` 掉首次 contract/add 响应，验证回查不重复建单（counters + 详情比对）。

## 已知缺口（未覆盖，不在等价结论内）

- 合同头业务类型旧映射（506_0）实例、冷启动 Bridge 字段选项 502 路径：基线
  `mock/e2e-stack.mjs` 有 header-type/cold-bridge 实例，本套件未复刻，矩阵另行立项。
- 拆分搭赠行 4102/4089 乱序配对、升级态回读形状（Unit=单位 ID）、4637 缺映射时的 409 中止路径：
  mock 已支持开关（`__test/upgrade-detail-shape` 等），套件未逐一场景化。
- `ZHIBANG_CONTRACT_WRITE` 其它字段映射组合（如缺 `freight_mode` 映射拒绝提交、缺 4023 映射拒绝）：
  当前固定全量映射，仅自提清空一例。
- 发货导入（fulfillment POST 导入文件）、价格方案 refresh 的真实上游同步内容：仅状态/形状比对。
- xlsx 只在单元格语义层比对：样式、主题、列宽、数据校验等纯呈现属性允许 Go 侧自由实现，不在等价面内。
- Windows 平台：路径/进程清理在 win32 有分支但未实测。
