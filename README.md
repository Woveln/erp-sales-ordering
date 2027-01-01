# 原点销售开单

Go 后端与 React 前端。销售人员在同一张开单中填写客户、配送、商品、优惠、票据和合同备注，试算本系统的搭赠、分类返利和运费；具备智邦合同权限的员工确认后直接生成合同。管理员在「系统管理 → 人员管理」为账号分配管理员、审核财务、员工或客户角色，并按客户、客户类别、商品和商品主单位维护规则，可用 Excel 或 CSV 批量导入。

- [Windows 部署指南](docs/deployment-windows.md)
- [Linux 生产部署指南](docs/deployment.md)
- [实施者指南](docs/implementation-guide.md)
- [普通用户使用指南](docs/user-guide.md)
- [系统架构与实施计划](docs/architecture-and-plan.md)
- [智邦模拟联调](docs/zhibang-mock.md)
- [一期完成目标与验收清单](docs/acceptance.md)
- [容器镜像发布与运维交接](docs/container-release.md)
- [与智邦 Bridge 的接口契约、版本兼容与联调协议](docs/bridge-integration-protocol.md)
- [参与开发](CONTRIBUTING.md)
- [开发与自动化代理约定](AGENTS.md)

## 启动和打包

安装 Go 1.26（按 `.go-version` 固定为 1.26.11）、GCC 等 C 编译器（`go-sqlite3` 需要 CGO）、Node.js 22（按 `.node-version` 固定为 22.24.0）、npm 和 curl。正式发布候选统一在原生 Linux x86_64 上使用 musl 工具链（`scripts/toolchain.env` 固定 musl 1.2.4-2）静态构建，并与官方 Runner 使用同一组参数。在项目根目录运行：

```bash
(cd web && npm ci --no-audit --no-fund && node build.mjs)
# 本机演示可用原生工具链：
CGO_ENABLED=1 go build -mod=readonly -trimpath \
  -ldflags "-X main.version=$(cat VERSION)" -o target/sales-go ./cmd/sales
# 与 CI/发布一致（原生 Linux x86_64；构建前运行 bash scripts/check-toolchain.sh）：
GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc GOTOOLCHAIN=local \
  go build -mod=readonly -trimpath -tags netgo \
  -ldflags "-linkmode external -extldflags -static -X main.version=$(cat VERSION)" \
  -o target/sales-go ./cmd/sales
bash scripts/check-static-elf.sh target/sales-go
# macOS/Windows 本机演示使用第一段原生构建；Linux 上静态构建同样可启动本地演示
target/sales-go --mode demo --port 0 --insecure-http \
  --db-path "$(mktemp -d "$PWD/target/demo.XXXXXX")/sales.sqlite"
```

先构建前端和 Go 程序。启动后终端会打印实际地址和随机端口，用 `admin` / `demo-sales-admin` 登录。`demo` 模式和独立临时库只用于本地演示，正式环境使用独立数据目录和智邦模式；macOS/Windows 上按原生工具链构建的动态程序也不用于生产交付。发布候选为启用 CGO 的静态 musl ELF（Go `netgo` 解析器），完整构建、镜像、升级和运行时兼容门禁见[容器镜像发布与运维交接](docs/container-release.md)。

版本号只在根目录 `VERSION` 维护。程序 `--version`、页面页脚、发布标签和容器比对都读取同一版本。

版本发布使用 `vX.Y.Z` Tag（须与 `VERSION` 一致），官方 `ubuntu-24.04` Runner 在原生 linux/amd64 上运行 Go、竞态、静态 musl、三层、镜像、默认隔离网络和旧正式负控/ENOSYS 对照检查，复用同一候选归档构建并推送 `linux/amd64` 镜像，Tag 同时发布到 GHCR 与 ACR；CI 不部署生产。镜像所需的 Variables/Secrets、运行契约、验收制品、持久卷、备份与回滚流程见[容器镜像发布与运维交接](docs/container-release.md)，协作与评审流程见[参与开发](CONTRIBUTING.md)。

接入真实智邦并沿用 Windows 试用数据：

```bash
target/sales-go --mode zhibang --port 3082 --data-root /path/to/live-trial --insecure-http
```

命令会提示隐藏输入本地管理员密码，无人值守时使用 `--admin-password-file` 或既有的哈希配置。以 `--data-root` 启动时数据库是 `<目录>/data/sales.sqlite`；显式 `--db-path` 优先于 `SALES_DB_PATH`，两者不能同时给。`ZHIBANG_URL` 必须指向 zhibang-bridge 的服务地址，未配置且数据库中没有已保存地址时服务启动即报错，不会探测网络。其他实例可通过 `--catalog-fields 路径` 提供字段映射。使用 `target/sales-go --help` 查看全部参数。无人值守运行和现场参数见 [Linux 部署指南](docs/deployment.md)。

订单退回后，可在订单详情选择「修改后重新提交」。修改内容会自动更新试算；提交后沿用原单号，修改前的订单快照随本次提交记录保留。

员工可在开销售单页右上角「草稿箱」暂存新订单并继续编辑。草稿只向保存它的账号显示，恢复后会自动更新试算；审核提交成功时同时移除该版本的草稿。

在 Windows PowerShell 7.4+ 的项目根目录运行 `./mock/start-local.ps1`，可一起启动开单页、取价镜像、模拟智邦和本地 zhibang-bridge（三层链路）。开单页默认 `127.0.0.1:3081`，其余端口自动分配；脚本最后输出本次的 `sales`、`mirror`、`mock`、`bridge` 地址和 `data_dir`。开单和审核用 `mock / mock-password`，管理员用 `admin / mock-sales-admin`。客户自助用 `customer / mock-sales-customer` 或 `othercustomer / mock-sales-customer`。这些账号仅供本地模拟。

## 演示验收

选择「禾川商贸（演示）」和「荞麦窝窝头」，输入 10 箱。试算应得 2 箱搭赠和 ¥920.00 应付。标准演示保留订单审核；模拟智邦联调账号还可用“开单并生成智邦合同”一次完成开单和合同写入。订单确认返利可在「返利与搭赠查询 → 月度返利」中查看。自动化模拟验收见 [智邦模拟联调](docs/zhibang-mock.md)。

销售开单覆盖智邦销售开单的实际业务信息，包括开单编号与日期、客户、部门、销售人员、收货人及联系方式、收货地址、交付方式、运费承担方式、商品明细（行级业务类型）、仓库库位、出库方式、优惠、票据计划、合同备注与积分。合同备注写入智邦合同原生 `Remark` 字段。客户商品运费由管理员在「优惠与规则 → 客户商品运费」按客户和销售商品主单位维护；正常行可按所选销售单位手填运费，成功保存后按订单冻结比例换算并更新主单位默认费率，无需审批。自动搭赠按触发它的正常销售商品有效费率和赠品数量计费，手工赠送按赠品商品默认费率计费。同商品多条正常行的有效主单位费率必须一致，运费合计显示在订单结算。智邦合同金额只含商品应收，运费不计入合同总额；运费合计写入智邦「运费参考」自定义字段（`ZHIBANG_CONTRACT_POLICY_FIELDS` 的 `freight_amount`，原点实例键 `!B__SysCusmf_0_11001_510_0`），不写原生 `Extras`。开单选择的运费承担方式随订单快照保存；未配置合同策略字段映射时仅在本系统保存和显示，配置后才写入智邦「运费承担方式」自定义字段（`freight_mode`，原点实例键 `!B__SysCusmf_0_11001_3974_0`），仅作信息留痕，不改变合同金额口径。送货单在开单页选择整单「物流公司」（选项来自智邦物流公司档案），写入智邦合同明细每行 4023 自定义字段，不写合同表头；自提单不显示、不提交。库存为智邦档案返回的只读信息。员工确认前可试算；有合同写入权限时提交即创建并核对智邦合同。搭赠和返利继续由本系统规则计算。不会填写智邦旧界面上无计算功能的“政策”“单件返利金额”字段；订单级返利结果仅按已确认的摘要字段映射配置写入。

服务默认监听本机回环地址，正式部署使用 HTTPS 反向代理。确需直接对内网 HTTP 提供服务时，使用 `--bind 0.0.0.0 --insecure-http`（或环境变量 `SALES_BIND=0.0.0.0`、`SALES_COOKIE_SECURE=0`）；该模式会放行非 Secure 的会话 Cookie，只应位于受控内网。系统使用四类角色：`admin`（内置 `admin` 与人员管理中授予管理员的账号）拥有全部权限；`review_finance` 可查看全公司订单、审核或退回任意订单并查看返利与搭赠报表，但不能维护规则、运费、设置或人员；在智邦认证但未登记角色的账号是员工，只能开单并查看自己创建的订单，可手工调价与搭赠；客户账号由管理员绑定客户 ID、使用本地密码登录，只能查看本客户的档案、价格、订单与履约信息。员工、审核财务和客户账号在「系统管理 → 人员管理」维护，角色写入本地 `accounts` 表，修改立即生效，无需重启。

## 报表和 Excel

订单管理、「返利与搭赠查询」的搭赠查询和月度返利提供 Excel 导出。订单可按客户、操作员及合同状态等条件筛选。赠品查询与月度返利共用报表表格，支持组合筛选、列头排序、切换每页数量和跳转订单。返利工作簿含客户汇总、各返利种类汇总和返利明细，搭赠工作簿含每条赠品及关联正品。

在「返利与搭赠查询 → 月度返利」选择月份，财务或本地管理员可导出全公司月末汇总。工作簿含客户返利汇总、返利种类汇总、返利明细、赠送数量汇总和赠送明细。返利按确认或冲减发生月统计。赠送按订单审核月统计承诺数量，按客户 ID、赠品 ID 和单位分组，手工赠送与规则搭赠都计入。财务核对订单后手工制证。

## 返利、搭赠与运费规则

管理员可在「优惠与规则」维护统一规则模型：按客户配置先选客户查看该客户全部返利与搭赠总览，并可在客户配置页对该客户全部返利/搭赠规则按启用状态、有效期和关键词筛选预览、显式选择后批量停用或删除（最多 500 条）；再进「全部商品」或「客户 + 指定商品」联合编辑；通用规则并列客户类别返利与通用商品搭赠；客户商品运费保留原列表与手动录入采纳。客户指定商品可按返利种类分别设置多行，同种类可并存指定单位，返利方式支持含税成交额比例或销售单位定额；客户商品搭赠与通用商品搭赠都支持同品、异品、达标一次、循环赠及每单赠送次数上限，客户商品规则可选择「不自动搭赠」阻断通用档位。规则可设置启停和有效期，截止日计入有效期。同一业务坐标保存即覆盖并递增版本，旧版本写入规则审计表。计算优先级为：客户指定商品（按种类）> 客户全部商品（仅正常返利）> 客户类别（仅正常返利）> 无；显式零返利有效并阻断下层，停用或不在有效期内的规则继续向下回退；客户商品搭赠与所有客户通用搭赠按规则各自生成赠品行，同一规则内取最高档；「不自动搭赠」仍阻断通用档位，规则未达门槛时通用档位照常生效。

在「优惠与规则」页头右侧的「返利种类管理」可新增「陈列费」等返利种类，按客户和商品分别设置比例或单位定额。比例按分摊整单优惠后的商品成交额计算，已有返利按「正常返利」统计。「批量导入」首选带下拉选项的 Excel 模板，仅读取「导入表」，示例页不写入；原 CSV 文件和粘贴内容仍可使用。模板保留销售单位列以兼容历史返利输入，当前客户商品运费按采购主单位设置，不逐销售单位建立多条费率。正常行手填值在订单成功保存后按冻结比例更新主单位默认费率；自动搭赠继承来源正常销售商品的有效费率，手工赠送按赠品商品默认值。同商品正常行有效费率不一致时试算拒绝。预检显示错误行及覆盖范围，任一错误阻止整批确认。确认后按批次查回执。模板与操作详见[普通用户使用指南](docs/user-guide.md#用同一份-excel-或-csv-批量导入)。搭赠拆分档位可在「按客户配置」的客户商品搭赠或「通用规则 → 通用商品搭赠」维护，保存后在对应列表显示「含拆分」。

每个业务坐标只保留一条当前规则，保存即覆盖。有效规则中的零返利或「不自动搭赠」会覆盖对应下层规则；规则未生效、到期或停用后，使用下层有效规则。返利按实售金额或数量计算，赠品与返利计算依据保留在订单快照。规则变化后提交时若发现报价过期，服务端会拒绝旧结果，需更新试算后再提交；已提交的订单按其快照审核。

升级到本版本时，数据库迁移会自动把 `customer_category_rebates`、`rebate_rates`、`customer_product_rules`、`customer_product_rebates`、`product_gift_defaults` 和 `gift_rules` 中的数据迁入统一规则表，并把每行原始内容留档到 `legacy_rule_records`（含被覆盖、被阻断和同门槛未采用的说明）。迁移可重复执行且不产生重复规则；旧表只读保留，计算与导出只使用新表。历史订单快照不回写。

## 智邦档案

智邦是客户和商品主数据的唯一来源。客户、销售商品、赠品和客户类别均可在表单内输入名称或编码搜索，支持方向键、Enter 和 Esc。服务通过 zhibang-bridge 以网关身份维护一份共享档案快照，快照和开单查询缓存均为 5 分钟；快照过期后先返回旧数据，再由后台单飞刷新，刷新失败保留旧数据并在退避窗口内不重复整拉。进程刚启动、尚无快照时后台重建，请求等待总时限（默认 60 秒）后返回可读的 503；前端档案下拉 30 秒超时后提示重试，后台任务不会因客户端断开而取消。正式提交和重新提交实时核对客户资料和价格。SQLite 保存交易快照和政策规则。

联调时设置下列服务端变量，并使用与演示分开的数据库。业务数据与凭据不写入代码：

| 变量 | 含义 |
| --- | --- |
| SALES_CATALOG | zhibang。默认不配置档案源 |
| SALES_CATALOG_REBUILD_TIMEOUT_SECS | 档案冷启动重建总时限（正整数秒），默认 60；仅启动时读取 |
| SALES_CATALOG_REFRESH_BACKOFF_SECS | 档案后台刷新失败后的最小重试间隔（正整数秒），默认 30 |
| SALES_DB_PATH | 本地数据库路径，默认 data/sales.sqlite |
| SALES_WEB_DIST | 前端文件目录，默认 web/dist |
| SALES_PORT | 监听端口，默认 3000 |
| SALES_BIND | 监听地址，默认 127.0.0.1；内网 HTTP 直连可设为 0.0.0.0 |
| ZHIBANG_URL | zhibang-bridge 服务地址，如 `http://127.0.0.1:3096`。生产必须配置，或由本地管理员在“系统管理 → 智邦设置 → 智邦连接”保存；两者都没有时启动失败。Bridge 自己通过 ZB_BASE_URL 指向智邦本体，本服务不直连智邦 |
| SALES_ADMIN_PASSWORD_HASH | 本地 `admin` 的 Argon2id 哈希。生产必填 |
| SALES_ORDER_NUMBER_PREFIX | 可选，本系统订单编号前缀，默认 `SO-`。订单编号由系统生成，形如 `SO-20261203-0001`：前缀 + 北京日期 + 短横线 + 4 位当日流水，按北京时间自然日从 0001 起递增；客户端请求体中的 `order_number` 不再生效 |
| SALES_COOKIE_SECURE | 非 demo 默认开启。仅本机 HTTP 联调设置为 `0` |
| ZHIBANG_CATALOG_FIELDS | JSON 对象，值为实例实际响应中 source.table.cols 的列 ID。需要 Bridge 取价镜像时须映射整数 `unit_id`（商品单位 ID），可选 `unit_names`、`unit_prices` 供展示 |
| ZHIBANG_CONTRACT_LIST_FIELDS | 可选，启用合同回查，JSON 对象中的 number、customer、id 对应合同列表中的三个列 ID |
| ZHIBANG_CONTRACT_POLICY_FIELDS | 可选，JSON 对象，四个键：`rebate_amount`（订单确认返利合计，原点 `!B__SysCusmf_0_11001_3972_0`）、`gift_summary`（赠送摘要，原点 `!B__SysCusmf_0_11001_3973_0`）、`freight_amount`（运费参考，原点 `!B__SysCusmf_0_11001_510_0`）、`freight_mode`（运费承担方式，原点 `!B__SysCusmf_0_11001_3974_0`）。四键须互不相同；订单有运费但未配置 `freight_amount` 时提交会被拒绝。已配置本映射但缺少 `freight_mode`，且开单选择了运费承担方式时也会拒绝；整个映射未配置时，承担方式仅保存在本系统，不因此拒绝。不用于智邦旧界面的无计算字段 |
| ZHIBANG_BRIDGE_TOKEN | zhibang-bridge 的访问令牌，须与 Bridge 的 `ZB_ACCESS_TOKEN` 一致；Bridge 未启用访问令牌时留空。所有经 Bridge 的请求统一带上 Authorization: Bearer 头（经 curl 标准输入传递，不进命令行与日志） |
| ZHIBANG_SHIPMENT_FIELDS | 可选，启用发货记录定时同步，JSON 对象为发货列表的列映射 |
| ZHIBANG_SHIPMENT_SYNC_SECONDS | 可选，发货记录同步间隔，默认 900 秒 |

账号角色与客户绑定不再通过环境变量配置，统一在「系统管理 → 人员管理」写入本地 `accounts` 表；员工与审核财务账号仍需使用本人智邦账号认证，客户账号使用管理员设置的本地密码。

档案映射支持地址、客户编号、类别、起订量和购买倍数。配置数量列后，后端在试算和提交时检查起订量及倍数。送货和自提保存在订单快照，并使用智邦合同的 `DeliveryWay` 字段。商品成交价以元返回；商品票税信息不从智邦商品档案读取。开单员在订单头填写本单票据类型，合同明细按所选类型提交。服务端通过 curl 的标准输入传递登录和会话数据。客户/商品档案、合同回查、合同详情和发货记录等读取统一以 Bridge 网关身份（空会话 + `ZHIBANG_BRIDGE_TOKEN`）发出，员工智邦会话只用于提交合同新增及其回读。Bridge 取价镜像可用时商品价格优先取自“GET /v1/price-schemes/lookup”，需要商品档案映射整数 `unit_id`；未命中、方案不在有效期或返回单位不一致时回退档案价，取价接口故障时中止而不静默回退。

除客户账号外的员工可在“添加商品”弹窗里填写成交单价（与该行试算默认价不同即为手工调价）或把该行设为搭赠，并填写审批原因；结算区只显示手工调整摘要和本次原因。管理员和审核财务可复核原客户价、成交价和理由。客户端显示成交金额及赠品。搭赠报表可区分自动和手工。

智邦接口字段以目标实例的 OpenAPI Help 为准。原点生物生产实例的在线文档为 <http://erp.example.invalid:8080/sysn/view/OpenApi/help.ashx>；其他实例把主机和端口换成对应的智邦地址，路径同为 `/sysn/view/OpenApi/help.ashx`。该页面由智邦按当前实例实时生成，会随版本和自定义字段的修改自动更新：在智邦新增、改名或删除自定义字段后刷新页面，即可看到新的 `!B__SysCusmf_...` 字段键和接口参数，不需要另行维护静态字段表。配置字段映射时，应以该页和合同详情的实际返回为准。

已从本实例的帮助文档核对：

| 用途 | 路径 |
| --- | --- |
| 登录 | POST /webapi/v3/ov1/login |
| 客户列表 | POST /sysa/mobilephone/salesmanage/custom/list.asp |
| 产品列表 | POST /sysa/mobilephone/salesmanage/product/billlist.asp |
| 产品详情 | POST /sysa/mobilephone/salesmanage/product/billservice.asp |
| 合同新增（模拟联调已验证） | POST /webapi/v3/sale/contract/add |
| 合同列表（现场待联调） | POST /sysa/mobilephone/salesmanage/contract/billlist.asp |
| 合同详情（待联调） | POST /webapi/v3/sales/contract/detail |

列表采用 session、cmdkey=refresh 和 datas。客户端可按名称或编码搜索，最多显示首批 50 条匹配。部署实例已实测客户列表、精确客户详情、商品列表、合同列表和合同详情。部署字段和剩余票价验证见[部署指南](docs/deployment.md)及[一期验收清单](docs/acceptance.md)。

## 智邦合同

已审核订单可预览合同字段、回查合同和人工登记合同编号。启用回查前须在目标实例核对合同列表列 ID 和分页总数 `source.table.page.total`。合同回查以 Bridge 网关身份发出，按已登记合同号；未登记时使用本地订单号。当前结果须完整，且合同编号唯一、客户名称与订单快照一致，才显示合同内部 ID。回查是只读操作。

配置回查、必要的合同字段映射和 `ZHIBANG_CONTRACT_WRITE` 后，具备智邦合同权限的员工可在开单确认时直接创建合同。系统先查同号合同，写入后读回检查客户、总额、商品、数量、价格、单据票据类型和已映射业务字段。请求结果不明时再次操作只回查。预览及写入均包含零价赠品行。既有已审核订单仍可在详情补建合同。正式启用前的联调配置见 [部署指南](docs/deployment.md)。

订单详情分别显示生产计划与发货记录，包含最近核实时间。已核实的整批记录可以由管理员导入，发货也可在配置 `ZHIBANG_SHIPMENT_FIELDS` 后由网关身份定时查询。正式计划自动采集的来源仍待核实。操作与数据契约见[部署指南](docs/deployment.md)和[智邦接口现场记录](docs/zhibang-production-plan-api.md)。
