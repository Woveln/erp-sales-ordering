# 智邦模拟联调

此服务与开单系统的内置 demo 不同。demo 由应用直接提供演示档案。智邦模拟服务是独立 HTTP 进程，可以观察销售系统发出的真实 HTTP 请求。模拟合同和会话保存在模拟进程内存中，重启后清空。

## 一键启动三层联调环境

在 Windows PowerShell 7.4+ 的项目根目录运行：

```powershell
./mock/start-local.ps1
```

脚本会拉起三层链路：销售开单 → 本地 zhibang-bridge → 模拟智邦，并另起一个映射了单位 ID 的镜像实例用于验证 Bridge 取价镜像。开单页默认 [127.0.0.1:3081](http://127.0.0.1:3081/)，模拟智邦、Bridge 和镜像实例的端口自动分配。脚本最后输出一行 JSON，包含 `sales`、`mirror`、`mock`、`bridge` 地址和 `data_dir`；停止时对该目录执行 `node mock/e2e-stack.mjs stop <data_dir>`。

用 `mock / mock-password` 开单、审核和提交合同，用 `admin / mock-sales-admin` 查看全公司月末报表。启动脚本每次创建独立数据库，模拟合同保存在本次模拟进程内存中。

用禾川商贸选择荞麦窝窝头 10 箱，试算为 ¥920.00，赠 2 箱，订单返利 ¥18.40。合同权限已启用的模拟员工可直接点「开单并生成智邦合同」，确认订单和合同号、内部 ID 及已核对状态。

要运行带断线的写入测试，启动时加 `-DropFirstContractResponse`。端到端测试默认自行拉起临时三层环境：在项目根目录直接运行 `node --test mock/zhibang.test.mjs mock/contract-flow.test.mjs` 即可。需要复用已有环境时，把脚本输出的开单、镜像、模拟、Bridge 地址和模拟日志路径分别设到 `MOCK_TEST_SALES_URL`、`MOCK_TEST_MIRROR_SALES_URL`、`MOCK_TEST_ZHIBANG_URL`、`MOCK_TEST_BRIDGE_URL`、`MOCK_TEST_LOG`。Bridge 二进制默认取 `../zhibang-bridge/target/debug/zhibang-bridge`，可用 `MOCK_TEST_BRIDGE_BIN` 覆盖；二进制缺失时测试会明确跳过并打印原因，不会静默通过。设置 `MOCK_TEST_REQUIRE_BRIDGE=1` 后改为强制模式：环境拉不起来（Bridge 二进制缺失、端口占用、启动失败等）会直接报测试失败并打印构建路径与排查提示，不再跳过；`scripts/ci.sh` 最后一步就是用该模式强制跑通三层 e2e。

## 启动模拟智邦

从项目根目录另开一个终端执行：

```powershell
node mock/zhibang.mjs
```

默认监听 [127.0.0.1:3095](http://127.0.0.1:3095/health)，账号 `mock`、密码 `mock-password` 仅用于这套本机模拟服务。可用 `MOCK_ZHIBANG_PORT`、`MOCK_ZHIBANG_USER`、`MOCK_ZHIBANG_PASSWORD` 覆盖。终端会逐条打印时间、路径、HTTP 状态、业务码和请求摘要。档案查询记录筛选参数，合同新增记录合同号、客户、商品编码、单位、数量、单价及行备注。日志不会记录密码或会话令牌。

## 手工启动三层链路（可选）

一键脚本已包含下列步骤，需要分步排查时再手工执行。三层指：销售开单 → 本地 zhibang-bridge → 模拟智邦。销售开单只认识 Bridge，不再直连模拟智邦。

第 1 步，启动模拟智邦（另开终端）：

```powershell
node mock/zhibang.mjs
```

第 2 步，启动 zhibang-bridge（另开终端）：

```powershell
$env:ZB_BIND = '127.0.0.1:3096'
$env:ZB_BASE_URL = 'http://127.0.0.1:3095'
$env:ZB_STATE_DIR = 'data/zhibang-bridge-state'
$env:ZB_WEB_USER = 'mock'
$env:ZB_WEB_PASSWORD = 'mock-password'
$env:ZB_API_USER = 'mock'
$env:ZB_API_PASSWORD = 'mock-password'
$env:ZB_ACCESS_TOKEN = 'mock-bridge-token'
$env:ZB_SCHEME_SYNC_SECONDS = '3600'
../zhibang-bridge/target/debug/zhibang-bridge
```

Bridge 访问模拟智邦时使用 `mock / mock-password`，并对外要求同一个 `ZB_ACCESS_TOKEN`。取价镜像的方案数据保存在 `ZB_STATE_DIR`；一键脚本会自动预置模拟方案，手工启动时若没有方案，商品价格会回退到智邦档案价。

第 3 步，启动销售开单（另开终端）。首次运行需要先构建前端，已构建可跳过前两行：

```powershell
npm.cmd --prefix web ci
npm.cmd --prefix web run build

$env:SALES_CATALOG = 'zhibang'
$env:SALES_DB_PATH = 'data/zhibang-mock.sqlite'
$env:SALES_PORT = '3081'
$env:ZHIBANG_URL = 'http://127.0.0.1:3096'
$env:ZHIBANG_BRIDGE_TOKEN = 'mock-bridge-token'
$env:SALES_COOKIE_SECURE = '0' # 仅用于回环地址 HTTP 联调
$adminPassword = Read-Host '设置本地 admin 测试密码（至少 8 个字符）' -MaskInput
$env:SALES_ADMIN_PASSWORD_HASH = ($adminPassword | cargo run --quiet -- hash-admin-password)
Remove-Variable adminPassword
$env:ZHIBANG_CATALOG_FIELDS = '{"customer_id":"customer_id","customer_name":"customer_name","customer_code":"customer_code","address":"address","customer_category":"customer_category","product_id":"product_id","product_code":"product_code","product_name":"product_name","product_model":"product_model","product_stock":"stock","product_auxiliary_unit":"auxiliary_unit","unit":"unit","price":"price","minimum_quantity":"minimum_quantity","quantity_multiple":"quantity_multiple","unit_id":"unitjb","unit_names":"units","unit_prices":"unitPrices"}'
# 最后三列是模拟商品档案的单位 ID 和单位展示列，供 Bridge 取价镜像使用。
# 真实实例按自己的列名映射，unit_id 必须是整数单位 ID。
$env:ZHIBANG_CONTRACT_LIST_FIELDS = '{"number":"htbh","customer":"CompanyName","id":"ord"}'
$env:ZHIBANG_CONTRACT_POLICY_FIELDS = '{"rebate_amount":"!B__SysCusmf_0_11001_9001_0","gift_summary":"!B__SysCusmf_0_11001_9002_0","freight_amount":"!B__SysCusmf_0_11001_9003_0","freight_mode":"!B__SysCusmf_0_11001_9004_0"}'
$env:ZHIBANG_CONTRACT_WRITE = '{"sort_name":"产品销售","status_name":"生效执行中","currency":"人民币","payment_status":0,"payback_mode":1,"invoice_status":3,"invoice_mode":0,"deferred_invoice_mode":1,"detail_total":"Money1","detail_price":"priceAfterTax","detail_unit":"UnitName","detail_discount":"Concessions","header_fields":{"department":"DepartmentName","salesperson":"SalesPersonName","recipient":"DeliveryRecipient","recipient_phone":"DeliveryPhone"},"detail_fields":{"auxiliary_unit":"AssistUnitName","auxiliary_quantity":"AssistNum","warehouse":"WarehouseName","storage_location":"LocationName","outbound_method":"DeliveryMethod","points":"Points"},"contract_list_json_text":true}'
# 需要维护规则时，启动管理员登录后在「系统管理 → 人员管理」把 mock 账号设为管理员，
# 不再通过 SALES_POLICY_OPERATORS 或 SALES_ACCOUNT_ACCESS 环境变量授权。
cargo run
```

在 [销售开单联调页](http://127.0.0.1:3081/) 用 `mock` / `mock-password` 登录，再选客户和商品，试算价格、折扣、搭赠及返利。具备合同权限的员工提交后会直接生成智邦模拟合同。`admin` 是本地管理员，可以通过 Bridge 网关身份查看模拟档案，但没有智邦员工会话，不能提交智邦合同。销售开单经 Bridge 请求客户和产品列表；模拟终端与 Bridge 日志应显示登录、`custom/list.asp`、`product/billlist.asp`、合同新增和详情回读。选「禾川商贸（模拟）」和「荞麦窝窝头」10 箱按档案价应付 ¥920，换到另一客户同商品 10 箱应付 ¥980；镜像实例映射了单位 ID 时，已预置取价方案的客户 1 / 商品 1 优先使用镜像价。

示例中的部门、收货人、电话及商品明细字段键是 Mock 返回字段，只能用于本机模拟。部署到真实智邦时，必须替换为该实例合同新增 Help 中确认的字段键。模拟用例覆盖整单优惠、延后开票、仓库库位、辅助数量、出库方式、原生合同备注和积分读回；合同头业务类型与赠送标记 IsGift 不再由本系统上传。客户商品运费的用例核对规则修改后的订单快照，以及「运费参考」自定义字段（`!B__SysCusmf_0_11001_9003_0`）、「运费承担方式」自定义字段（`!B__SysCusmf_0_11001_9004_0`）和合同金额（`Money1`，只含商品应收）的回读；运费不再写入 `Extras`。

如需搭赠和返利演示，在销售开单首次启动、数据库完成迁移之后，从项目根目录的另一终端执行以下命令。仅用于上面专用的模拟数据库，需要 Node.js 22.13+：

```powershell
node --no-warnings --input-type=module -e "import { DatabaseSync } from 'node:sqlite'; import { readFileSync } from 'node:fs'; const db = new DatabaseSync('data/zhibang-mock.sqlite'); db.exec(readFileSync('demo/seed.sql', 'utf8')); db.close()"
```

改动规则后页面会自动更新试算；禾川买 10 箱会赠 2 箱，开单并生成合同后本月返利新增 ¥18.40。

## 直接测试模拟合同 API

下例用于单独测试模拟服务。开单系统优先使用开单确认时的「开单并生成智邦合同」入口；既有已审核订单也可在详情中补建合同。

```powershell
$base = 'http://127.0.0.1:3095'
function Post-Mock([string]$path, $payload, [hashtable]$headers = @{}) {
    Invoke-RestMethod -Uri ($base + $path) -Method Post -Headers $headers `
      -ContentType 'application/json; charset=utf-8' -Body ($payload | ConvertTo-Json -Depth 10)
}
$login = Post-Mock '/webapi/v3/ov1/login' @{
  datas = @(@{ id='user'; val='txt:mock' }, @{ id='password'; val='txt:mock-password' }, @{ id='serialnum'; val='txt:test001' })
}
$token = $login.header.session
$headers = @{ 'ZBAPI-Token'=$token }
$contract = @{
  HTId='MOCK-001'; Title='模拟开单'; CompanyName='禾川商贸（模拟）'
  SignDate='2026-12-01'; BeginDate='2026-12-01'; Currency='人民币'; SortName='产品销售'; StatusName='生效执行中'
  PaymentStatus=1; PaybackMode=1; InvoiceStatus=2; InvoiceMode=0
  '!B__SysCusmf_0_11001_9001_0'=18.40
  '!B__SysCusmf_0_11001_9002_0'='搭赠 1 行，数量及政策见赠品明细'
  contractList=@(
    @{ ProductCode='DEMO-001'; ProductName='荞麦窝窝头'; productUnitName='箱'; InvoiceTypeName='开单员填写的本单票据类型'; Num=10; Price=92; Discount=1; Concessions=0 },
    @{ ProductCode='DEMO-001'; ProductName='荞麦窝窝头'; productUnitName='箱'; InvoiceTypeName='开单员填写的本单票据类型'; Num=2; Price=0; Discount=1; Concessions=0; Intro='搭赠｜满10箱赠2箱' }
  )
}
$contract.contractList = ConvertTo-Json -InputObject $contract.contractList -Compress -Depth 10
Post-Mock '/webapi/v3/sale/contract/add' $contract $headers
$result = Post-Mock '/sysa/mobilephone/salesmanage/contract/billlist.asp' @{
  session=$token; cmdkey='refresh'; datas=@(@{ id='htbh'; val='MOCK-001' })
}
$id = $result.body.source.table.rows[0][0]
Post-Mock '/webapi/v3/sales/contract/detail' @{ ord=$id } $headers | ConvertTo-Json -Depth 10
```

再次发送同一合同号，模拟服务返回业务码 300。更换合同号可以继续测试。抓包和正式调试以真实 Help 及测试实例响应为准。模拟服务涵盖健康、登录、客户列表、产品列表、合同新增、合同列表和合同详情。它的最低字段约束及同号拒绝是测试约定，不能用于推断智邦的实际校验、幂等、赠品或打印行为。

自动验收：

```powershell
node --test mock/zhibang.test.mjs
```

