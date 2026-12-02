# 原点销售开单

Rust / Axum 后端与 React 前端。销售人员在同一张开单中填写客户、配送、商品、优惠、票据和合同备注，试算本系统的搭赠、分类返利和运费；具备智邦合同权限的员工确认后直接生成合同。政策维护人员按客户、客户类别和商品维护规则，并可用 CSV 批量导入。

- [Windows 部署指南](docs/deployment-windows.md)
- [Linux 生产部署指南](docs/deployment.md)
- [实施者指南](docs/implementation-guide.md)
- [普通用户使用指南](docs/user-guide.md)
- [系统架构与实施计划](docs/architecture-and-plan.md)
- [智邦模拟联调](docs/zhibang-mock.md)
- [一期完成目标与验收清单](docs/acceptance.md)

## 启动和打包

安装 Rust、Node.js 22、npm 和 curl 后，在项目根目录运行：

```text
cargo xtask run
cargo xtask build
```

`run` 先在 `web/` 构建前端，再以 debug 模式启动本地演示，因此 PATH 中的 `node` 必须能正常运行。服务器部署使用 `cargo xtask run --release`：同样先构建前端，再以发布模式构建并启动；`--release` 由 xtask 处理，不会传给程序。打开 [127.0.0.1:3000](http://127.0.0.1:3000)，用 `admin` / `demo-sales-admin` 登录。演示数据默认使用 `data/demo.sqlite`。

CentOS 7 等 glibc 2.17 的旧系统不能运行 Node 18+ 的官方预编译包（需要 glibc 2.28），表现为 `GLIBC_2.28 not found` 或 `CXXABI_1.3.11 not found`，`npm` 也随之失效。改用 Node 官方 unofficial-builds 的 glibc-217 构建（例如 `node-v22.23.1-linux-x64-glibc-217`）即可，前端可在该机器上直接构建。

`build` 构建前后端，在 `dist/` 输出当前操作系统和架构的 ZIP。用 `cargo xtask build --output 路径` 指定输出目录。发布包包含本机程序和前端资源，解压后可直接启动，智邦模式需要 PATH 中的 curl。

接入真实智邦并沿用 Windows 试用数据：

```text
cargo xtask run --mode zhibang --port 3082 --data-root D:/YdSales/live-trial --insecure-http
```

命令会提示隐藏输入本地管理员密码。若原试用数据已经保存智邦地址和只读账号，启动后会读取原设置。首次接入可在「系统设置 → 智邦连接」配置。其他实例可通过 `--catalog-fields 路径` 提供字段映射。使用 `cargo xtask run --help` 查看全部参数。无人值守运行见 [Windows 部署指南](docs/deployment-windows.md) 和 [Linux 部署指南](docs/deployment.md)。

订单退回后，可在订单详情选择「修改后重新提交」。修改内容会自动更新试算；提交后沿用原单号，修改前的订单快照随本次提交记录保留。

员工可暂存新订单，从「我的草稿」继续编辑。草稿只向保存它的账号显示，恢复后会自动更新试算；审核提交成功时同时移除该版本的草稿。

在 Windows PowerShell 7.4+ 的项目根目录运行 `./mock/start-local.ps1`，可一起启动开单页和模拟智邦。默认地址为 `127.0.0.1:3081` 和 `127.0.0.1:3095`。开单和审核用 `mock / mock-password`，管理员用 `admin / mock-sales-admin`。客户自助用 `customer / mock-sales-customer` 或 `othercustomer / mock-sales-customer`。这些账号仅供本地模拟。

## 演示验收

选择「禾川商贸（演示）」和「荞麦窝窝头」，输入 10 箱。试算应得 2 箱搭赠和 ¥920.00 应付。标准演示保留订单审核；模拟智邦联调账号还可用“开单并生成智邦合同”一次完成开单和合同写入。订单确认返利可在月度返利中查看。自动化模拟验收见 [智邦模拟联调](docs/zhibang-mock.md)。

销售开单覆盖智邦销售开单的实际业务信息，包括开单编号与日期、客户、部门、销售人员、业务类型、收货人及联系方式、收货地址、交付方式、商品明细、仓库库位、出库方式、优惠、票据计划、合同备注与积分。合同备注写入智邦合同原生 `Remark` 字段。客户商品运费由政策维护人员在「客户商品运费」按客户和销售商品维护每单位运费；开单时按数量合计，写入智邦合同的「运杂费」，赠品按零计算。物流公司仍由智邦物流单据处理。库存为智邦档案返回的只读信息。员工确认前可试算；有合同写入权限时提交即创建并核对智邦合同。搭赠和返利继续由本系统规则计算。不会填写智邦旧界面上无计算功能的“政策”“单件返利金额”字段；订单级返利结果仅按已确认的摘要字段映射配置写入。

服务默认监听本机回环地址，正式部署使用 HTTPS 反向代理。确需直接对内网 HTTP 提供服务时，使用 `--bind 0.0.0.0 --insecure-http`（或环境变量 `SALES_BIND=0.0.0.0`、`SALES_COOKIE_SECURE=0`）；该模式会放行非 Secure 的会话 Cookie，只应位于受控内网。普通员工使用本人智邦会话读取档案，并查看自己创建的本地订单。审核岗位由部署配置指定可处理的客户 ID，财务岗位可查看全公司订单、导出返利和登记冲减。本地 `admin` 管理全公司数据。客户订货账号由部署方绑定一个稳定的智邦客户 ID，只能查询该客户的档案、价格、订单与履约信息。岗位配置见[部署指南](docs/deployment.md)。

## 报表和 Excel

订单管理、搭赠查询和月度返利提供 Excel 导出。订单可按客户、操作员及合同状态等条件筛选。搭赠查询与月度返利共用报表表格，支持组合筛选、列头排序、切换每页数量和跳转订单。返利工作簿含客户汇总、各返利种类汇总和返利明细，搭赠工作簿含每条赠品及关联正品。

在「月度返利」选择月份，财务或本地管理员可导出全公司月末汇总。工作簿含客户返利汇总、返利种类汇总、返利明细、搭赠数量汇总和搭赠明细。返利按确认或冲减发生月统计。搭赠按订单审核月统计承诺数量，按客户 ID、赠品 ID 和单位分组。财务核对订单后手工制证。

## 返利、搭赠与运费规则

本地 `admin` 或获授权的智邦政策维护账号可打开「返利与搭赠规则」。智邦账号按本人档案权限选取客户、客户类别、销售商品和赠品。客户商品专属返利可按含税成交额比例或销售单位定额。搭赠支持同品、异品、达标一次、循环赠及每单赠送次数上限。规则可设置启停和有效期，截止日计入有效期。

在「返利与搭赠规则 → 返利种类与政策」可新增「陈列费」等返利种类，按客户和商品分别设置比例或单位定额；比例按分摊整单优惠后的商品成交额计算，已有返利按「正常返利」统计。返利种类与政策、客户类别返利和商品默认搭赠均可下载 CSV 模板批量导入，整批校验，任一行出错时报告行号并撤销该批。

每个组合一条专属规则。有效规则中的零返利或关闭搭赠会覆盖对应默认规则。专属规则未生效、到期、停用或移除后，使用现有默认规则。返利按实售金额或数量计算，赠品与返利计算依据保留在订单快照。规则变化后提交时若发现报价过期，服务端会拒绝旧结果，需更新试算后再提交；已提交的订单按其快照审核。

## 智邦档案

智邦是客户和商品主数据的唯一来源。客户、销售商品、赠品和客户类别均可在表单内输入名称或编码搜索，支持方向键、Enter 和 Esc。服务按智邦会话维护档案快照，默认每 5 分钟分页拉取。开单时的客户和商品查询及试算也按会话在服务内存中缓存，商品价格按客户区分。缓存默认 5 分钟过期，下次查询时从智邦更新。正式提交和重新提交实时核对客户资料和价格。SQLite 保存交易快照和政策规则。

联调时设置下列服务端变量，并使用与演示分开的数据库。业务数据与凭据不写入代码：

| 变量 | 含义 |
| --- | --- |
| SALES_CATALOG | zhibang。默认不配置档案源 |
| SALES_DB_PATH | 本地数据库路径，默认 data/sales.sqlite |
| SALES_WEB_DIST | 前端文件目录，默认 web/dist |
| SALES_PORT | 监听端口，默认 3000 |
| SALES_BIND | 监听地址，默认 127.0.0.1；内网 HTTP 直连可设为 0.0.0.0 |
| ZHIBANG_URL | 可选的智邦服务根地址。未配置时由本地管理员在“系统设置 → 智邦连接”保存，支持 HTTPS 或受控内网 HTTP |
| SALES_ADMIN_PASSWORD_HASH | 本地 `admin` 的 Argon2id 哈希。生产必填 |
| SALES_ORDER_NUMBER_PREFIX | 可选，本系统订单编号前缀 |
| SALES_POLICY_OPERATORS | 可选，逗号分隔的既有智邦登录名，授权维护本系统规则 |
| SALES_ACCOUNT_ACCESS | 可选，按登录名配置审核客户范围、财务岗位和客户订货账号 |
| SALES_COOKIE_SECURE | 非 demo 默认开启。仅本机 HTTP 联调设置为 `0` |
| ZHIBANG_CATALOG_FIELDS | JSON 对象，值为实例实际响应中 source.table.cols 的列 ID |
| ZHIBANG_CATALOG_SYNC_SECONDS | 档案同步间隔及开单查询缓存有效期，默认 300 秒 |
| ZHIBANG_CATALOG_SYNC_USER / ZHIBANG_CATALOG_SYNC_PASSWORD | 可选，专用只读账号，用于给本地管理员同步档案 |
| ZHIBANG_CONTRACT_LIST_FIELDS | 可选，启用合同回查，JSON 对象中的 number、customer、id 对应合同列表中的三个列 ID |
| ZHIBANG_CONTRACT_POLICY_FIELDS | 可选，本系统订单确认返利合计及搭赠摘要映射；不用于智邦旧界面的无计算字段 |
| ZHIBANG_SHIPMENT_FIELDS | 可选，启用发货记录定时同步，JSON 对象为发货列表的列映射 |
| ZHIBANG_SHIPMENT_SYNC_SECONDS / ZHIBANG_SHIPMENT_USER / ZHIBANG_SHIPMENT_PASSWORD | 可选，同步间隔及专用只读账号 |

档案映射支持地址、客户编号、类别、起订量和购买倍数。配置数量列后，后端在试算和提交时检查起订量及倍数。送货和自提保存在订单快照，并使用智邦合同的 `DeliveryWay` 字段。商品成交价以元返回；商品票税信息不从智邦商品档案读取。开单员在订单头填写本单票据类型，合同明细按所选类型提交。服务端通过 curl 的标准输入传递登录和会话数据。

按岗位配置 `manual_order: true` 后，员工可在订单中填写手工含税单价或赠品数量，并提交审批原因。审核时可复核原客户价、成交价和理由。客户端显示成交金额及赠品。搭赠报表可区分自动和手工。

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

已审核订单可预览合同字段、回查合同和人工登记合同编号。启用回查前须在目标实例核对合同列表列 ID 和分页总数 `source.table.page.total`。业务员用自己的智邦会话按已登记合同号回查，未登记时使用本地订单号。当前结果须完整，且合同编号唯一、客户名称与订单快照一致，才显示合同内部 ID。回查是只读操作。

配置回查、必要的合同字段映射和 `ZHIBANG_CONTRACT_WRITE` 后，具备智邦合同权限的员工可在开单确认时直接创建合同。系统先查同号合同，写入后读回检查客户、总额、商品、数量、价格、单据票据类型和已映射业务字段。请求结果不明时再次操作只回查。预览及写入均包含零价赠品行。既有已审核订单仍可在详情补建合同。正式启用前的联调配置见 [部署指南](docs/deployment.md)。

订单详情分别显示生产计划与发货记录，包含最近核实时间。已核实的整批记录可以由管理员导入，发货也可在验证生产列映射后由只读账号定时查询。正式计划自动采集的来源仍待核实。操作与数据契约见[部署指南](docs/deployment.md)和[智邦接口现场记录](docs/zhibang-production-plan-api.md)。
