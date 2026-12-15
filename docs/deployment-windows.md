# 原点销售开单 Windows 部署指南

> 当前正式发布入口是 Go 后端的 `linux/amd64` 容器镜像，见[容器镜像发布与运维交接](container-release.md)。本文保留 Windows 原生部署与旧版 Rust 构建流程作历史参考，不代表当前 Go 发布包已提供 Windows 构建或已完成 Windows 验收。

本文用于在 Windows Server 内网主机上构建、安装、运行和维护原点销售开单。系统由 Rust 服务提供 React 页面和 API，订单、规则与返利数据保存在 SQLite。智邦地址及服务账号由服务器进程使用，员工的智邦登录仍由员工在开单页面完成。

本文使用 WinSW 将应用注册为 Windows 服务，并使用 WinSW v2 的 YAML 配置传入环境变量。WinSW 是独立的 Windows 服务包装器，不属于本项目代码。生产使用前应从 WinSW 官方发布页取得固定版本的 x64 程序，并核验发布校验值。示例按 WinSW v2.14.2 写法编写。目标服务器及其反向代理仍需由实施人员在现场验证。[WinSW 发布页](https://github.com/winsw/winsw/releases) · [WinSW v2 安装说明](https://winsw.github.io/v2/doc/installation/) · [WinSW v2 YAML 配置](https://winsw.github.io/v2/doc/yamlConfigFile/)

## 1. 运行结构

```mermaid
flowchart LR
    U[员工或客户浏览器] -->|内网 HTTPS| P[企业网关或 IIS 反向代理]
    P -->|本机 HTTP| S[WinSW Windows 服务<br/>Rust API 与 React 页面]
    S --> D[(SQLite 数据库)]
    S --> Z[智邦适配器]
    Z -->|档案、客户价、合同查询和获准的合同写入| E[智邦 ERP]
    E -->|应用读取的履约信息| Z
```

应用只监听 `127.0.0.1`，Windows 服务默认端口为 `3000`。员工电脑应通过内网 HTTPS 网关访问。不要直接把 3000 端口开放给局域网或互联网。

## 2. 部署前准备

准备一台可访问目标智邦实例的 Windows Server，并确认：

- 服务器到智邦的网络和 DNS 可用。智邦优先使用 HTTPS。智邦只支持 HTTP 时，访问链路必须限制在受控内网。
- 内部用户访问销售开单的 HTTPS 域名、证书和访问控制已准备好。可使用现有企业网关，或由 Windows 管理员配置带 URL Rewrite 和 Application Request Routing 的 IIS 反向代理。
- 已取得目标智邦实例的客户、商品、合同列表和合同详情字段映射，并核实客户成交价、商品单位及合同明细接收单据票据类型的方式。生产实例的示例映射见[生产部署指南](deployment.md)，字段名需要按现场 Help 和真实响应确认。
- 已确认合同分类、状态、收款和开票计划设置，以及智邦新增合同可能产生的自动记录。真实合同测试会在智邦创建业务记录。
- 若在当前主机进行构建，该 Windows 主机需要受支持的 Rust 工具链、Node.js 22、npm 和 PowerShell 7.4+。若用单独的构建机，生产服务器只需发布文件、WinSW、`curl.exe` 和 PowerShell 管理工具。
- 应用运行账户的 `PATH` 能找到 `curl.exe`。应用使用它访问智邦。可在管理员 PowerShell 中检查 `Get-Command curl.exe`，并确认服务账户继承的系统 PATH 包含该程序所在目录。
- 已确定 Windows 服务运行账户、数据备份目录、日志保留时间和维护责任人。

源代码仓库不需要放在服务器上。也可以在受控 Windows 构建机生成发布文件，再将发布文件安全复制到服务器。

## 3. 在 Windows 构建发布文件

在项目根目录用 PowerShell 执行：

```powershell
cargo xtask build
```

解压 `dist/` 下生成的 Windows ZIP。部署所需文件如下：

| 文件或目录 | 用途 |
| --- | --- |
| `target\release\sales-ordering.exe` | 后端服务程序 |
| `web\dist\` | React 页面文件 |
| `web\private\manual\` | 会话授权后分发的手册正文、索引与原图，不可放进静态根 |
| WinSW x64 程序及对应 YAML 配置 | Windows 服务启动和管理 |
| 智邦实例配置 | 服务器环境变量，仅由授权实施人员维护 |

运行时不需要 Node.js 或 Rust 工具链，但需要 `curl.exe`。服务使用的数据库和日志目录必须位于持久化数据盘，不能放到临时构建目录。

## 4. 创建安装目录和运行账户

以下目录用于示例部署。正式部署时可按企业标准调整，但应用文件、服务配置、数据库和日志要分别设置访问权限。

```powershell
$installRoot = 'C:\Program Files\YdSales'
$appRoot = Join-Path $installRoot 'app'
$serviceRoot = Join-Path $installRoot 'service'
$dataRoot = 'C:\ProgramData\YdSales'
$webRoot = Join-Path $appRoot 'web\dist'

New-Item -ItemType Directory -Force -Path $appRoot, $webRoot, $serviceRoot,
    (Join-Path $dataRoot 'data'), (Join-Path $dataRoot 'logs'),
    (Join-Path $dataRoot 'backup') | Out-Null

Copy-Item '.\target\release\sales-ordering.exe' (Join-Path $appRoot 'sales-ordering.exe') -Force
Copy-Item '.\web\dist\*' $webRoot -Recurse -Force
Copy-Item '.\web\private' (Join-Path $appRoot 'web\private') -Recurse -Force
```

升级应先删除旧 `web\dist` 与 `web\private` 再整目录复制，不合并保留旧哈希文件。默认私有根是 `SALES_WEB_DIST` 同级的 `private`，可用 `SALES_MANUAL_ROOT` 显式指定；不要给 IIS 配置指向私有目录的静态 alias。缺失/非法产物使手册返回 503（开单不受影响），仍须补齐才可交付。代理缓存与旧公开副本清理、权限烟测见[受控手册交付](help-manual-resources.md)。

建议创建专用的本地 Windows 服务账号，例如 `svc-sales-ordering`。通过 Windows“计算机管理”创建后，在 WinSW 服务安装完成时从 `services.msc` 的“登录”选项卡指定该账号。按组织要求授予“作为服务登录”权限。

权限按以下范围设置：

| 位置 | 服务账号权限 | 管理员权限 |
| --- | --- | --- |
| `C:\Program Files\YdSales\app` | 读取和执行 | 完全控制 |
| `C:\Program Files\YdSales\service` | 读取 WinSW 程序和配置 | 完全控制 |
| `C:\ProgramData\YdSales\data` | 修改和写入 | 完全控制 |
| `C:\ProgramData\YdSales\logs` | 修改和写入 | 完全控制 |
| `C:\ProgramData\YdSales\backup` | 按备份工作需要授权 | 完全控制 |

服务配置可能包含 Bridge 访问令牌或岗位密码哈希。不要让普通 Windows 用户读取配置目录。应用程序目录也不要授予服务账号写入权限。

以下权限命令只适用于上面新建的专用部署目录。执行前确认服务账号已经创建，且路径确实是本项目的专用目录：

```powershell
$serviceAccount = "$env:COMPUTERNAME\svc-sales-ordering"
icacls $appRoot /grant:r "${serviceAccount}:(OI)(CI)RX"

icacls $serviceRoot /inheritance:r
icacls $serviceRoot /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' "${serviceAccount}:(OI)(CI)RX"

foreach ($path in @((Join-Path $dataRoot 'data'), (Join-Path $dataRoot 'logs'))) {
    icacls $path /inheritance:r
    icacls $path /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' "${serviceAccount}:(OI)(CI)M"
}

icacls (Join-Path $dataRoot 'backup') /inheritance:r
icacls (Join-Path $dataRoot 'backup') /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F'
```

## 5. 配置智邦和本地管理员

应用不读取 `.env` 文件。Windows 服务启动时必须把每个设置作为环境变量传给程序。WinSW v2 YAML 配置支持在 `env` 节点中逐项设置环境变量。JSON 映射用 YAML 单引号字符串可以避免转义其中的双引号。完整字段含义见[生产部署指南](deployment.md)和 [README](../README.md)。[WinSW v2 YAML 配置](https://winsw.github.io/v2/doc/yamlConfigFile/)

使用程序生成本地管理员密码哈希。密码通过隐藏输入读取，并从标准输入传给程序：

```powershell
$securePassword = Read-Host '输入本地管理员密码' -AsSecureString
$passwordPointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($securePassword)
try {
    $plainPassword = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($passwordPointer)
    $plainPassword | & 'C:\Program Files\YdSales\app\sales-ordering.exe' hash-admin-password
    if ($LASTEXITCODE -ne 0) { throw '生成管理员密码哈希失败' }
}
finally {
    [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($passwordPointer)
    Remove-Variable plainPassword -ErrorAction SilentlyContinue
    Remove-Variable securePassword -ErrorAction SilentlyContinue
}
```

将程序输出的哈希填入服务配置。不要把明文密码写入 YAML、脚本、命令行参数或聊天记录。环境配置文件本身仍须限制读取权限。

### 创建 WinSW YAML 配置

把已核验的 WinSW x64 发布文件复制到 `C:\Program Files\YdSales\service`，并命名为 `SalesOrderingService.exe`。在同一目录创建 `SalesOrderingService.yml`。下面的字段 ID 是占位文字，须替换为目标智邦实例的实际 `source.table.cols[].id`。

下载后可用 PowerShell 核验，并与 WinSW 官方发布页公布的校验值对照：

```powershell
Get-FileHash '.\WinSW-x64.exe' -Algorithm SHA256
```

```yaml
id: SalesOrdering
name: 原点销售开单
description: 销售开单与智邦合同服务
executable: 'C:\Program Files\YdSales\app\sales-ordering.exe'
workingdirectory: 'C:\Program Files\YdSales\app'
startmode: Automatic
logPath: 'C:\ProgramData\YdSales\logs'
log:
  mode: roll
env:
  - name: SALES_CATALOG
    value: zhibang
  - name: SALES_PORT
    value: '3000'
  - name: SALES_DB_PATH
    value: 'C:\ProgramData\YdSales\data\sales.sqlite'
  - name: SALES_WEB_DIST
    value: 'C:\Program Files\YdSales\app\web\dist'
  - name: SALES_COOKIE_SECURE
    value: '1'
  # 智邦地址指向本地 zhibang-bridge。未配置时服务启动失败；
  # 也可以先由管理员在网页“系统管理 → 智邦设置 → 智邦连接”保存。
  - name: ZHIBANG_URL
    value: 'http://127.0.0.1:3096'
  # 可选：Bridge 设置了 ZB_ACCESS_TOKEN 时填写，值须与其一致
  - name: ZHIBANG_BRIDGE_TOKEN
    value: '与 Bridge 的 ZB_ACCESS_TOKEN 相同'
  - name: SALES_ADMIN_PASSWORD_HASH
    value: '替换为程序生成的Argon2id哈希'
  - name: ZHIBANG_CATALOG_FIELDS
    value: '{"customer_id":"现场客户ID列","customer_name":"现场客户名称列","product_id":"现场商品ID列","product_code":"现场商品编码列","product_name":"现场商品名称列","unit":"现场销售单位列","price":"现场客户含税单价列","unit_id":"现场商品单位ID列"}'

  # 合同查询、返利搭赠字段和合同写入配置须经该实例验收后分别加入
```

`SALES_CATALOG=zhibang`、`ZHIBANG_URL` 和 `ZHIBANG_CATALOG_FIELDS` 是生产连接的基础配置：`ZHIBANG_URL` 必须指向 zhibang-bridge 服务地址，也可先由管理员在网页保存；两者都没有时服务启动失败。所有档案、合同回查和发货读取以 Bridge 网关身份发出，`ZHIBANG_BRIDGE_TOKEN` 须与 Bridge 的 `ZB_ACCESS_TOKEN` 相同，未启用访问令牌时留空。需要 Bridge 取价镜像时，`ZHIBANG_CATALOG_FIELDS` 还必须映射整数 `unit_id`。合同写入还需要按该实例设置 `ZHIBANG_CONTRACT_LIST_FIELDS`、`ZHIBANG_CONTRACT_POLICY_FIELDS` 和 `ZHIBANG_CONTRACT_WRITE`。未设置合同写入配置时，员工不能通过本系统新增智邦合同。

账号角色和客户绑定不再通过环境变量配置：管理员登录后在「系统管理 → 人员管理」添加账号并选择管理员、审核财务或客户订货角色，角色写入数据库 `accounts` 表，修改立即生效。未登记的员工使用本人智邦账号登录后按员工权限运行。后台档案读取使用 Bridge 网关身份，不在开单侧使用智邦连接账号；普通员工仍使用本人智邦账号登录应用，该会话只用于提交合同。不要把员工个人密码放进 WinSW 配置。

修改服务 YAML 后，通过 WinSW 重启服务即可读取新的环境变量。每次修改后检查 YAML 结构，并再次验证客户、商品、单位和价格映射。

## 6. 最简试运行方式

在项目根目录启动试运行：

```text
cargo xtask run --mode zhibang --port 3082 --data-root D:/YdSales/live-trial --insecure-http
```

需要按发布模式试运行时，加 `--release`：xtask 会先构建前端，再编译并启动发布版。

程序提示隐藏输入本地管理员密码。打开页面后以本地 `admin` 登录，在「系统管理 → 智邦设置 → 智邦连接」保存 zhibang-bridge 的服务地址；如需取价镜像，确认商品档案映射了整数 `unit_id`。使用发布包时，在解压目录直接执行等效命令：

```text
./sales-ordering.exe --mode zhibang --port 3082 --data-root D:/YdSales/live-trial --insecure-http
```

`--insecure-http` 用于本机 HTTP 试用。正式入口使用 HTTPS。

关闭 PowerShell 窗口会停止应用。需要开机自动启动、崩溃自动重启或无人值守运行时，再使用下一节的 WinSW 服务方式。

## 7. 安装并启动 Windows 服务

以管理员身份打开 PowerShell，进入服务目录后安装服务：

```powershell
Set-Location 'C:\Program Files\YdSales\service'
& '.\SalesOrderingService.exe' install
```

在 `services.msc` 中打开“原点销售开单”，设置服务登录账号及其密码，然后启动服务。也可以用命令管理：

```powershell
& '.\SalesOrderingService.exe' start
& '.\SalesOrderingService.exe' status
& '.\SalesOrderingService.exe' restart
& '.\SalesOrderingService.exe' stopwait
```

WinSW 会把应用标准输出和错误输出写入 `C:\ProgramData\YdSales\logs`。同时查看 Windows“事件查看器 → Windows 日志 → 应用程序”中的服务启动错误。WinSW 的服务注册、状态和日志方式详见官方说明。[WinSW v2 日志说明](https://winsw.github.io/v2/doc/loggingAndErrorReporting/)

WinSW 2.x 的停止流程会终止服务进程。升级或维护前应安排停机窗口并提醒用户保存订单。使用 `stopwait` 并确认服务状态为 `Stopped` 后再替换文件或做离线操作。日常数据库备份仍应使用 SQLite Online Backup 功能。

## 8. 验证本机服务和智邦连接

先确认服务状态与本机健康检查：

```powershell
& 'C:\Program Files\YdSales\service\SalesOrderingService.exe' status
curl.exe -fsS 'http://127.0.0.1:3000/api/health'
curl.exe -sS -o NUL -w '%{http_code}\n' 'http://127.0.0.1:3000/api/customers'
```

健康检查应返回 `ok`。未登录的客户接口应返回 HTTP `401`。随后从 HTTPS 入口用获授权的员工智邦账号登录，在页面中搜索客户和商品，选择有有效客户成交价的商品并试算。单看健康检查不能证明智邦连接、字段映射或客户价格正确。

在浏览器中用员工账号检查智邦登录、档案读取和试算。合同写入配置尚未完成验收前，不要进行生产合同写入。获批的生产测试必须使用业务方指定的测试客户和商品，并逐项核对创建合同后的收款计划、开票、生产计划及合同详情。

## 9. 配置 HTTPS 内部访问

企业网关或 IIS 反向代理应把 HTTPS 根路径整体转发至 `http://127.0.0.1:3000`，涵盖页面文件与 `/api/` 路径。反向代理应传递原始 Host，并设置 `X-Forwarded-Proto`。本应用没有直接终止 TLS 的配置项，因此 TLS 由反向代理负责。

应用端口只绑定回环地址。Windows Defender 防火墙不需要为 3000 端口新增入站放行规则。智邦服务器仍须从部署主机可达。IIS 的 ARR、URL Rewrite、证书和企业认证由 Windows 或网络管理员按组织标准配置。

## 10. 备份、升级和恢复

### 备份

SQLite 运行时应使用 SQLite Online Backup 功能生成一致备份，不要在服务运行期间直接复制主数据库文件。安装与版本匹配的 `sqlite3.exe` 后创建备份：

```powershell
$sqlite = 'C:\Tools\sqlite3.exe'
$database = 'C:\ProgramData\YdSales\data\sales.sqlite'
$backup = 'C:\ProgramData\YdSales\backup\sales-before-release.sqlite'
& $sqlite $database ".backup '$backup'"
if ($LASTEXITCODE -ne 0) { throw 'SQLite 备份失败' }
```

确认备份文件存在且大小非零。定期把加密备份复制到受控的独立存储，并在隔离位置进行恢复演练。备份中含客户订单和返利信息，按企业数据访问规则保管。

### 升级

1. 记录当前发行版本并完成 SQLite 在线备份。
2. 用 WinSW `stopwait` 停止服务，确认状态为停止。
3. 备份当前 `sales-ordering.exe`、`web\dist` 和 WinSW YAML。
4. 将已验收的新 `sales-ordering.exe` 与新 `web\dist` 部署到对应目录。不要覆盖服务 YAML、数据库或现场配置。
5. 通过 WinSW 启动服务，检查服务状态、日志、健康检查、员工登录、智邦档案读取和试算。
6. 发现迁移或启动问题时，停止服务并由负责人决定是否恢复数据库备份及旧版程序。恢复备份会丢失该备份之后的订单变更，须先得到业务负责人确认。

应用启动时自动运行 SQLite 迁移。不要同时运行多个指向同一个生产数据库的应用实例。

## 11. 日常服务管理

| 操作 | 方式 |
| --- | --- |
| 查看服务状态 | WinSW `status` 命令或 Windows“服务”管理器 |
| 查看启动错误 | `C:\ProgramData\YdSales\logs` 和事件查看器“应用程序”日志 |
| 修改智邦根地址或档案映射 | 修改受限访问的 WinSW YAML，执行服务重启，再做档案与报价验证 |
| 修改员工角色、审核财务授权或客户账号 | 管理员在「系统管理 → 人员管理」修改，立即生效，无需重启服务 |
| 修改规则 | 使用应用中的「优惠与规则」页面，由管理员操作 |
| 备份业务数据 | 使用 SQLite Online Backup，并核实备份结果 |
| 变更 HTTPS 域名、证书或入口认证 | 由企业网关或 IIS 管理员处理 |

员工个人智邦账号由员工登录时提供，只用于提交合同及其回读。后台档案读取使用 Bridge 网关身份，WinSW YAML 中的 `ZHIBANG_BRIDGE_TOKEN` 与 Bridge 的 `ZB_ACCESS_TOKEN` 一致，可能属于敏感凭据；必须限制 YAML 读取权限，并遵守企业密码轮换制度。

## 12. 故障排查

| 现象 | 检查方法 |
| --- | --- |
| 服务立即停止 | 查看 WinSW 日志和事件查看器。检查 WinSW YAML、安装目录权限、`SALES_CATALOG` 和必填环境变量 |
| 页面无法打开 | 检查服务状态与 `127.0.0.1:3000/api/health`。再检查 HTTPS 代理、网关认证和证书 |
| 提示智邦不可用 | 在部署主机检查 DNS、路由、目标端口、HTTPS 证书信任和 `curl.exe`。核对 `ZHIBANG_URL` 是 zhibang-bridge 地址、Bridge 进程正常，且地址不带接口路径或查询参数 |
| 客户或商品搜不到 | 核对智邦账号数据权限、列 ID 映射、分页响应及返回字段。不要用模拟环境的列名覆盖生产配置 |
| 商品价格不正确 | 核对客户专价来源、价格单位、销售单位字典及实际商品样本。确认前不要提交订单 |
| HTTPS 页面能开但登录失败 | 核对服务时间、智邦账号状态、验证码要求、访问地址和 `SALES_COOKIE_SECURE=1` |
| HTTPS 证书在管理员测试时有效，但服务账号报连接错误 | 确认内部 CA 证书已安装到 Windows“本地计算机”证书存储，并核对服务账号可访问的系统 PATH 和网络 |
| 日志或数据库写入失败 | 检查服务账号在 `ProgramData\YdSales\data` 和 `logs` 的写入权限及磁盘空间 |

如果无法定位问题，提供服务状态、发生时间、订单号和错误文字给管理员。不要提供智邦密码、会话令牌或完整生产配置。

## 相关资料

- [普通用户使用指南](user-guide.md)
- [实施者指南](implementation-guide.md)
- [Linux 生产部署指南](deployment.md)
- [智邦模拟联调指南](zhibang-mock.md)
- [一期完成目标与验收清单](acceptance.md)
- [WinSW v2 发布与安装](https://github.com/winsw/winsw/releases) · [WinSW v2 YAML 配置](https://winsw.github.io/v2/doc/yamlConfigFile/) · [WinSW v2 日志](https://winsw.github.io/v2/doc/loggingAndErrorReporting/)
