# 销售开单黑盒差分套件

冻结 Rust 基线为 `60670bafbef3ebb617911c816660537a56fd2b09`。每个场景用两套独立的开单服务、SQLite、Bridge、环回记录器与模拟智邦。A、B 使用同一份请求 ID、批次和行键计划，分别验证业务步骤、状态和副作用，完成后才比较。任何前置失败都会中断该场景，后续步骤不计覆盖。只运行可信构建，禁止传入生产配置、凭据或数据。

## 本地自检

在本分支根目录准备 Rust、Node（实测 26.15，需 `node:sqlite`）、Python 3.9+ 标准库、`lsof` 与独立 Bridge 可执行文件。运行器依赖 POSIX 进程组。构建、清单与日志放在本工作树的 `target/` 下，报告文件名不能复用。

```sh
export MOCK_TEST_BRIDGE_BIN=/absolute/path/to/zhibang-bridge
(cd web && npm ci --no-audit --no-fund && node build.mjs)
cargo build --locked --release
node tests/parity/run.mjs self
node tests/parity/run.mjs self --write-matrix
node tests/parity/run.mjs self --only gap-split-shuffled
node tests/parity/run.mjs self --mutations
node --test tests/parity/runner.test.mjs
bash scripts/ci.sh
```

`--bridge-bin` 可覆盖环境变量。`--only` 采用逗号分隔的精确名称，`--no-legacy` 排除旧库。未知、重复、缺值、空集、不可执行产物均失败。`--out` 默认写 `target/parity-<runId>.json`。退出 0 代表所选范围通过，1 表示参数、构建、执行、清理或比较失败。报告中的 `sides` 记录进程、逐步覆盖和 `evidence`。`comparison.counts` 按层遍历所有差异，`paths` 最多给出前 200 项。前置失败时看 `error` 的侧别和步骤。只在成功的完整自检后以 `--write-matrix` 更新 [COVERAGE.md](COVERAGE.md)。仓库 CI 另跑，未自动执行此目录。

## 独立 Go 产物

在单独的干净 Go checkout 中用 Go 1.26+ 构建，输出路径放在 checkout 外。保留 `go version -m` 的 `vcs.revision`、`vcs.modified=false`、`CGO_ENABLED=1` 和入口包信息。候选无参数启动，按 `stack.mjs` 的 `salesServer` 读取环境并自动迁移，监听指定环回端口，`GET /api/health` 就绪。测试库的本地账号散列统一由 Rust 生成。

```sh
CGO_ENABLED=1 go build -buildvcs=true -mod=readonly -o "$candidate" ./cmd/sales
go version -m "$candidate"
```

回到本分支，核实 Git 提交与二进制 SHA256。准备如下 JSON，替换所有占位值。`diagnose` 用本地清单，`compare` 要求从可信 CI 取得清单，将 `origin` 设为 `ci`，并增加 `ciRun`（`https://github.com/Woveln/erp-sales-ordering/actions/runs/<数字>`）。程序检查清单与产物一致性、实际监听 PID 和可执行文件，拒绝同摘要的 Rust 本体、软链和副本。清单来源、签名与构建链仍需独立复核。

```json
{
  "origin": "local",
  "commit": "<候选完整 SHA>",
  "sha256": "<候选摘要>",
  "baseline": "60670bafbef3ebb617911c816660537a56fd2b09",
  "rustSha256": "<target/release/sales-ordering 摘要>",
  "bridgeSha256": "<Bridge 摘要>",
  "mainPackage": "github.com/Woveln/erp-sales-ordering/cmd/sales"
}
```

```sh
node tests/parity/run.mjs diagnose --candidate-bin "$candidate" --candidate-sha "$commit" --manifest "$local_manifest"
node tests/parity/run.mjs diagnose --candidate-bin "$candidate" --candidate-sha "$commit" --manifest "$local_manifest" --mutations
node tests/parity/run.mjs compare --candidate-bin "$candidate" --candidate-sha "$commit" --manifest "$ci_manifest"
```

`fullComparison` 仅表示正式模式在未过滤时完成全套样本并通过。自检、诊断、负例或局部成功都不能据此签发 Go 等价结论。

## 核验范围

- `client.mjs` 核对登录与会话中的用户名、provider、角色、客户及能力。普通员工使用无授权记录的智邦账号，审核财务、智邦管理员、本地管理员和两名客户分别验证权限。保留请求、响应业务头、正文、顺序和类型，口令及动态会话值不写入报告。
- `normalize.mjs` 在创建时绑定服务端单号、草稿版本、预览令牌、合同 ord 及明细 Id，读取只查已有绑定。请求给定的订单 ID、业务键、分和数量保持原值。SQLite 使用只读事务、完整性与外键检查、DDL、主键排序、已知 JSON 列、BLOB 摘要和大整数。时间在检查格式、运行窗口及业务日后比较日期，另核对订单与事件先后关系。
- `scenarios.mjs` 的旧库由同一份关闭的 17 号库复制。首次启动不补种，核对 24 条迁移与校验值、旧规则来源、账号、合同、同码行和手赠，历史金额 8638 分，新单返利 2760 分。二启及冻结 Rust 打开升级副本后再次读取两单。此场景关闭后台发货同步。
- `workbook.py` 解析关系、共享和内联字符串、稀疏坐标、空白、十进制值、公式、样式、冻结、筛选及校验规则。`flows.mjs` 以两个客户的两笔订单逐表核对五个导出入口。`import.mjs` 使用当前账号的无填充 base64url 头，填入真实模板再传原始 XLSX。覆盖坏包、错头、缺头、过期令牌、确认、同批重放、查询、异内容和关闭，核对批次回执、规则及审计。
- `wire.mjs` 记录开单到 Bridge 及 Bridge 到模拟智邦的合同请求、响应和断开。`contracts.mjs` 校验送货、自提、优惠及补写前后明细。审核与直接开单均真实断开新增响应，首次新增和补写增量为 `[1,0]`，同 ID 重放先回查，增量 `[0,1]`，最终关联同一单。

|新增场景|双侧各自必须达到的结果|
|---|---|
|`gap-4637-missing`|先冻结数量 2，同库重启移除映射，审核 409 且零外发。恢复同单成功。另测已映射但 Bridge 跳过，409 且已新增、补写。|
|`gap-split-shuffled`|同码正价 10 和 1、赠送和促销各 1，四个唯一正 Id 逆序回读，逐行核对 4102、4089、4090–4093、4088、4023。|
|`gap-fulfillment-import`|从文件读取 JSON，代入存活合同，生产与发货分别 2500、1750 千分单位。核对两段存储、客户裁剪、重放、旧时间、冲突、错合同和权限。接口收 JSON。|
|`gap-upgrade-shape`|无 `productUnitName`，`Unit` 为数字字符串，`UnitName` 为箱，发送 9、2，回读 2、9，优惠按行 1000、0 分。|
|`gap-header-506`|实际加载旧头映射并提交促销头，预览及新增均无 506_0 和相关漏写提示，明细 4102 仍正常。|
|`gap-cold-bridge`|独立冷 Bridge 首读 502，包含 `upstream_error` 与 `PageInitParams`，热缓存 200。另一个冷实例记录开单端实调 502，用户看到正常和赠送，恢复后有促销。直调仅计依赖验证。|

物流查询成功后，`system_settings` 中 `zhibang_logistics_companies` 的 `value.bridge_url` 必须与本侧开单程序使用的完整网关地址相等，才能替换为统一标记。物流降级时可能没有这条记录。两侧缺行、地址错误、附加路径或查询串仍会失败。复跑时核对报告中的 Bridge 摘要，降级环境无法单独验证成功持久化分支。

`customer-policies` 的每条导入批次按本侧首次确认请求验算 `request_digest`。计算 `SHA256(JSON.stringify([[kind, SHA256(csv), preview_token], overwrite]))`，字符串按 UTF-8 编码，散列用小写十六进制，`overwrite` 缺省为 `false`。错误令牌批次使用实际提交的错误令牌。主动关闭的批次须为空摘要。校验通过后才能用批次标识比较，重放和同批异内容请求不会替换首次请求。

`--mutations` 先逐场验证干净对照，再分别修改 B 侧归一化前的一份观测副本。六个场景共 34 个变异，覆盖业务键、Excel、导入、角色、合同与重试、旧库，逐项匹配预设路径及值或缺项。摘要负例包括全零、单字符篡改、错用其他批次摘要和关闭批次非空。原场景失败会阻塞对应变异。`runner.test.mjs` 另验参数、候选身份、物流端点与路径、单号与行号一致换名、登录或业务前置失败、B 启动中断、信号与超时回收。任意异常不算检出。

## 已知边界

本轮 Rust 自检 22 项含旧库。93 条方法及路径均做匿名探针，67 条有成功，45 条有拒绝或无效输入，17 条仅匿名。管理员 `GET /api/admin/rules` 返回 500，模拟价格刷新返回 502，均单列基线异常。自检只证明这些夹具和断言能运行。

模拟记录器仅覆盖所选接口。变异针对采样后的观察结果，未逐个向业务程序或磁盘注入故障。SQL 和样式结构采取严格比较，等效实现也可能产生差异。草稿、重提和审核主要按确定顺序执行，未覆盖全部竞态、成功的真实价格同步及后台履约恢复。尚需独立核实 CI 产物来源、Go 运行时是否委托 Rust、CLI、部署配置、打包、浏览器、性能、其他平台及获授权的目标实例。
