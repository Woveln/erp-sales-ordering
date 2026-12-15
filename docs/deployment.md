# 销售开单生产部署指南

本文以一台能访问智邦的 Linux 内网服务器为例，使用 systemd 托管原生 Go 服务，React 和 API 由同一个服务提供。应用默认监听本机回环地址，可用 `SALES_BIND` 或 `--bind` 调整。员工通过智邦登录，后续档案请求使用员工自己的会话。合同写入、客户入口账号和发货同步分别通过部署配置启用。

## 1. 部署前准备

- 使用 GitHub 私有仓库指定的交付提交，在原生 Linux x86_64 构建机准备固定版本 Go（`.go-version`，当前 1.26.11）、musl 开发工具链（`scripts/toolchain.env`，当前 musl 1.2.4-2）、GCC（竞态测试用）、binutils（`readelf`）、Node.js（`.node-version`，当前 22.24.0）、npm、curl 及 SQLite 命令行；`go-sqlite3` 需要 CGO。生产容器使用固定 digest 的 Ubuntu 24.04 用户空间（CA、时区、curl 与 shell 运维能力），业务程序是静态 musl ELF，运行时不依赖 glibc；Node.js 和编译工具只装在构建机，不进入运行镜像。构建前运行 `scripts/check-toolchain.sh` 核对版本与 `libc.a` 摘要。
- 确认部署主机能访问真实智邦实例。使用获授权的智邦账号验证每个岗位的客户和商品可见范围。智邦链路优先使用 HTTPS。智邦只提供 HTTP 时，将该链路留在受控内网。开单入口使用 HTTPS。
- 向智邦管理员取得真实客户和产品列表响应中的 `source.table.cols[].id` 样本。需要核实商品实际成交价和单位，并确认合同明细如何接收单据票据类型。商品税率不从商品档案读取。模拟服务字段 ID 仅适用于模拟联调。
- 定义业务使用者、入口认证、数据库备份和恢复责任。普通员工可录入和撤回本人未审核订单。审核员与财务通过岗位配置授权，历史订单也按可见客户范围查询。

## 2. 构建与安装

在项目根目录执行：

```bash
(cd web && npm ci --no-audit --no-fund && node build.mjs)
GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc GOTOOLCHAIN=local \
  go build -mod=readonly -trimpath -tags netgo \
  -ldflags "-linkmode external -extldflags -static -X main.version=$(cat VERSION)" \
  -o target/sales-go ./cmd/sales
bash scripts/check-static-elf.sh target/sales-go
target/sales-go --version
```

上述命令与 `scripts/ci-go.sh`、官方 Runner 的发布构建参数一致；`check-static-elf.sh` 确认产物为 ELF64 x86-64 且无动态解释器和动态库依赖。macOS/Windows 上为本地演示构建的原生动态程序不用于生产交付。生成的前端位于 `web/dist`，受控手册与手册原图位于 `web/private`，两者都须与同版本二进制一同交付。版本号以根目录 `VERSION` 为唯一来源，`target/sales-go --version` 应与交付版本一致。如需在检出目录直接运行，用 `target/sales-go --mode zhibang --port 3000 --data-root /var/lib/sales-ordering --bind 0.0.0.0 --insecure-http`。正式托管仍建议按本节安装发布包后交给 systemd。

在目标机创建用户并安装本次发行文件：

```bash
sudo useradd --system --home-dir /var/lib/sales-ordering --shell /usr/sbin/nologin sales-ordering
sudo install -d -m 0755 /opt/sales-ordering /opt/sales-ordering/web
sudo install -m 0755 target/sales-go /opt/sales-ordering/sales-ordering
sudo rm -rf /opt/sales-ordering/web/dist
sudo cp -a web/dist /opt/sales-ordering/web/
sudo rm -rf /opt/sales-ordering/web/private
sudo cp -a web/private /opt/sales-ordering/web/
sudo install -d -m 0750 /etc/sales-ordering
sudo install -m 0600 /dev/null /etc/sales-ordering/production.env
sudoedit /etc/sales-ordering/production.env
```

首次安装执行 `useradd` 和环境文件创建。升级时保留已有账号和环境文件，前端与受控手册按整目录替换 `web/dist`、`web/private`（先删旧目录再复制），避免旧哈希文件残留。`web/private` 不得放进静态根或配置公开 alias；缺失/非法只会关闭手册（503），不影响开单，但必须修复后才可签收。旧公开手册副本及代理缓存清理、按角色资源验证见[受控手册交付](help-manual-resources.md)。不要用上面的空文件命令覆盖既有配置。

本地管理员密码由部署方设置。下例通过标准输入生成 Argon2id 哈希，将输出填入配置文件并限制访问。密码无需写入配置。

```bash
read -rs -p 'Admin password: ' SALES_ADMIN_INPUT
printf '\n'
printf '%s\n' "$SALES_ADMIN_INPUT" | /opt/sales-ordering/sales-ordering hash-admin-password
unset SALES_ADMIN_INPUT
```

环境文件内容如下。尖括号表示必须替换成现场的值。按 systemd EnvironmentFile 的语法填写，字段映射示例中的单引号用于保留 JSON 内部的双引号。

```ini
SALES_CATALOG=zhibang
SALES_PORT=3000
SALES_DB_PATH=/var/lib/sales-ordering/sales.sqlite
SALES_WEB_DIST=/opt/sales-ordering/web/dist
SALES_MANUAL_ROOT=/opt/sales-ordering/web/private
ZHIBANG_URL=http://<bridge 主机>:<端口>
# 可选：Bridge 设置了 ZB_ACCESS_TOKEN 时填写，值须与其一致
ZHIBANG_BRIDGE_TOKEN=<Bridge 访问令牌>
SALES_ADMIN_PASSWORD_HASH='<上一步输出的 Argon2id 哈希串>'
SALES_COOKIE_SECURE=1
# 可选：冷启动重建总时限（正整数秒，默认 60）与刷新失败退避（正整数秒，默认 30）
SALES_CATALOG_REBUILD_TIMEOUT_SECS=60
SALES_CATALOG_REFRESH_BACKOFF_SECS=30
ZHIBANG_CATALOG_FIELDS='{"customer_id":"<客户ID列>","customer_name":"<客户名称列>","address":"<地址列>","product_id":"<商品ID列>","product_code":"<商品编号列>","product_name":"<商品名称列>","unit":"<销售单位列>","price":"<客户含税单价列>","unit_id":"<商品单位ID列>"}'
```

`address` 不再作为新订单的默认收货地址，也不会在未选择客户收货地址时回填到订单或合同；要按客户编码检索，配置 `customer_code`，要在下拉选择客户类别，配置 `customer_category`，值都取实际客户列表列 ID。类别选项由返回的客户类别去重得到。`price` 需以元返回。订单头的票据类型由开单员按本单实际情况填写，并用于合同明细的 `InvoiceTypeName`；本系统不读取或计算商品税率。生产数据库保存交易快照、规则和返利明细。选品和试算使用共享的短期查询缓存，正式提交和重新提交实时核对客户资料和价格。

表单档案快照由所有账号共享一份，经 Bridge 网关身份分页拉取，缓存固定 300 秒；开单查询缓存同样 300 秒，商品查询再按客户区分。缓存到期后接口立即返回上一次快照，并在后台单飞刷新；刷新失败保留旧快照并记日志，默认 30 秒内不重复整拉（`SALES_CATALOG_REFRESH_BACKOFF_SECS` 可调），不影响正在进行的查询。进程刚启动、尚无快照时在后台启动重建，请求只等待有限时间：总时限默认 60 秒（`SALES_CATALOG_REBUILD_TIMEOUT_SECS`，须为正整数秒，仅启动时读取），超时返回 503 和可读错误；前端档案下拉 30 秒超时后提示重试，但客户端断开不会取消后台重建，重试不会从第一页重新整拉。并发冷启动只允许一个任务重建，其余请求立即返回「智邦档案正在加载」而不是排队。商品档案中缺少商品编码的单行会跳过并记汇总 warning，不影响其它客户和商品；商品编码列整体缺失仍按字段映射错误返回 502。鉴权失效时清除快照。客户价与档案可见范围须在启用客户入口前核实。当前以登录名记录操作员，重命名账号时需核对存量订单归属。商品列表返回顺序与智邦商品档案行序一致，不按请求输入顺序重排。

### 角色和客户账号

账号角色写入数据库 `accounts` 表，由管理员登录后在「系统管理 → 人员管理」维护，不再使用 `SALES_ACCOUNT_ACCESS` 或 `SALES_POLICY_OPERATORS` 环境变量。内置 `admin` 账号用 `SALES_ADMIN_PASSWORD_HASH` 设置密码，其余角色如下：

| 角色 | 添加方式 | 权限 |
| --- | --- | --- |
| 管理员 | 在「系统管理 → 人员管理」中添加登录名并选择管理员 | 全部权限：规则、运费、设置、人员、全公司订单与报表 |
| 审核财务 | 在「系统管理 → 人员管理」中添加登录名并选择审核财务 | 查看全公司订单、审核或退回任意订单、返利与搭赠报表、月末汇总导出；不能维护规则、运费、设置或人员 |
| 员工 | 不登记；员工用本人智邦账号登录即按员工处理 | 查看本人订单、创建订单、手工调价和手工赠送 |
| 客户订货 | 在「系统管理 → 人员管理」中添加，填写智邦客户 ID、客户名称和本地密码 | 只能查看绑定客户的订单与可见档案，不能手工调价 |

审核财务和员工账号使用本人智邦凭据；客户账号的本地密码由管理员在人员管理中设置或重置。角色和密码修改后立即生效，删除账号或重置密码会清除该账号的旧会话。销售端在选择客户和商品时使用智邦赋予的数据范围。上线前对照业务账户逐一验证。

### 原点实例已核实的列

```ini
ZHIBANG_CATALOG_FIELDS='{"customer_id":"ord","customer_name":"name","customer_category":"sortname","customer_detail_address":"address","customer_detail_code":"khid","product_id":"ord","product_code":"cpbh","product_name":"cpname","product_model":"cpxh","unit":"unitname","unit_id":"unitjb","unit_names":"units","price":"price2jy","unit_prices":"unitPrices"}'
ZHIBANG_CONTRACT_LIST_FIELDS='{"number":"htid","customer":"khmc","id":"ord"}'
```

本次读取的原点商品列表和商品详情没有返回票种或税率列，业务方也确认智邦商品没有票税信息。因此本系统移除商品级票种、税率读取与维护，订单头由开单员填写本单票据类型，并将该值传入智邦合同明细。`ZHIBANG_CATALOG_FIELDS` 不再配置商品票税列；旧的 `ZHIBANG_CATALOG_INVOICE_TERMS` 和本地已保存票税组合不再使用。客户专价应使用获授权的合成测试数据或测试账套核验。

管理员可在「系统管理 → 智邦设置 → 智邦连接」保存或测试 Bridge 地址。网页配置绑定到当前服务地址，不再保存任何智邦账号或密码。可在「智邦高级设置」维护档案、合同和发货映射、发货同步间隔及订单编号前缀，这些设置保存后重启服务生效。旧库中保存的 `invoice_mode=1`（汇总票据模式）会在启动时自动归一为明细模式，已保存的票种文本按内置票种表规范化。部署环境若在 `ZHIBANG_CONTRACT_WRITE` 里显式配置 `invoice_mode=1`（汇总），同样会在启动时归一为明细模式（原点实例不支持汇总票据模式）。

本版本没有只读档案同步账号，也不再生成或读取 `*.credentials.key`；旧库中已保存的加密同步凭据不会被读取、迁移或报错。恢复备份时只需恢复数据库本身。登录权限、发货同步和服务基础配置由部署环境管理。

## 3. 注册服务

在 `/etc/systemd/system/sales-ordering.service` 写入：

```ini
[Unit]
Description=Sales Ordering
After=network-online.target
Wants=network-online.target

[Service]
User=sales-ordering
Group=sales-ordering
StateDirectory=sales-ordering
StateDirectoryMode=0750
WorkingDirectory=/opt/sales-ordering
EnvironmentFile=/etc/sales-ordering/production.env
ExecStart=/opt/sales-ordering/sales-ordering
Restart=on-failure
RestartSec=3
UMask=0027

[Install]
WantedBy=multi-user.target
```

启动，检查服务、静态页面和档案接口：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now sales-ordering
sudo systemctl status sales-ordering
sudo journalctl -u sales-ordering -n 80 --no-pager
curl -fsS http://127.0.0.1:3000/api/health
curl -fsSI http://127.0.0.1:3000/
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:3000/api/customers
# 合同明细补写通道前置条件：必须为 true
curl -fsS http://<bridge 主机>:<端口>/healthz
```

访问 `/api/customers` 的命令在未登录时应返回 401。Bridge `/healthz` 的 `contract_save.configured` 必须为 `true`，表示已同时配置 `ZB_SAVE_USER` 和 `ZB_SAVE_PASSWORD`（或 `ZB_SAVE_PASSWORD_FILE`）。该端点免鉴权，仅检查凭据是否已配置，不校验令牌或账号是否有合同修改权限。为 `false` 时，`POST /v1/contracts/{ord}/detail-fields` 返回 `config_error`，所有桥接列均无法补写。需要写入 4637 的订单和拆分搭赠订单会返回 409 并暂停关联，其他订单记录补写失败告警后仍可关联。请先补齐 Bridge 凭据并重启。已提交合同的订单按原单号核查后在原订单重试，已关联订单需在智邦手工核对补填。随后通过 HTTPS 页面用获授权的智邦测试账号登录并选品，核对返回的客户价、单位、订单金额和月度返利，并验证开单员填写的单据票据类型进入合同明细。健康检查只表示应用存活，需通过客户查询和商品试算验证智邦实际连通。

## 4. 给内部用户访问

复用已有企业网关或同机反向代理，通过内网 HTTPS 域名将整个站点代理至 `http://127.0.0.1:3000`。认证须覆盖页面、静态资源和 `/api/`。使用 Nginx 时可在已经启用企业认证的 HTTPS 站点中添加：

```nginx
location / {
    proxy_pass http://127.0.0.1:3000;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

此片段依赖已配置的 TLS 与网关认证。网关仅放行受控内部用户。应用内仍按自己的登录和订单归属判断权限。验收时分别用已授权和未授权会话访问页面及 API。智邦端口和应用回环端口不对公网开放。

### 直接对内网 HTTP 开放（不推荐）

没有可用的 HTTPS 网关时，可让应用监听全部网卡，并关闭会话 Cookie 的 Secure 要求：

```ini
SALES_BIND=0.0.0.0
SALES_COOKIE_SECURE=0
```

也可在启动参数中使用 `--bind 0.0.0.0 --insecure-http`。`SALES_BIND` 默认 `127.0.0.1`，只接受 IP 地址。该方式没有 TLS 和网关认证，登录口令、智邦会话和业务数据以明文经过内网，只应在受控网段使用，并用防火墙限制来源。浏览器在非安全上下文中不提供部分加密 API，本项目已兼容 `crypto.randomUUID` 缺失的情况。

## 5. 备份与升级

升级前保留上版二进制、前端构建及数据库备份。SQLite 运行中用 SQLite 的备份命令创建一致副本，下例目录应先创建并限制访问：

```bash
sudo sqlite3 /var/lib/sales-ordering/sales.sqlite \
  ".backup '/受限备份目录/sales-before-release.sqlite'"
```

安装新二进制和新前端后重启。前端产物带内容哈希，升级时整目录替换 `web/dist`。程序启动时自动应用迁移。检查日志、健康、前端页面及档案试算。出现问题时，先按下文确认切换后是否有写入或发起智邦合同请求，再决定恢复备份还是前向修复。

手填明细运费使用的新表 `freight_manual_entries` 只做新增（`CREATE TABLE IF NOT EXISTS`），不修改既有订单、规则与合同表，旧库启动时自动建表。手填记录只在订单提交事务内写入，订单回滚时不留下孤立记录。

迁移 `0021` 为 `rebate_rules` 增加可空的 `unit_id`（为空表示全部单位），并按 `COALESCE(unit_id, 0)` 重建三个唯一索引。旧规则保持原值和原行为。

### 0022 客户商品备注与回退

`0022` 新增 `customer_product_remarks` 表。既有规则、订单快照与合同发送报文不回填。新订单若实际触发客户商品备注，合成文本保存在 `snapshot.contract_remark`，用于审核、预览和合同首次写入。已发起写入的订单继续按 `contract_exports.submitted_payload` 核对；还没有追加备注的历史快照继续使用原开单备注。新合并备注上限为 200 个 UTF-16 单元（含换行）。若历史备注在首次写入时被目标实例拒绝，保留订单原文，先按原单号核对智邦是否已存在合同，再由业务方确认处理；不得截断或盲目重试。

旧二进制遇到已应用 `0022` 的库会报 `VersionMissing(22)`。禁止在该库上直接降级，禁止删除或改写 `_sqlx_migrations`、删除新增表、覆盖新增数据。即便绕过版本检查，旧代码也会忽略新快照中的合同备注，导致未发起的合同丢失本次冻结的内容。

1. **冻结切换，确认无新增写入。** 切换前冻结订单、草稿、规则、审核、重试和定时同步等写入，记录在途合同并保留旧版工件。停止旧服务后用 `.backup` 生成一致的 `0021` 副本。升级后继续冻结，先做只读检查；写入验收使用隔离副本和模拟智邦。确认备份后没有新业务写入、没有新发起或未确认的智邦写入时，可停止新版并归档其数据库，使用升级前备份启动旧版。核对健康、旧订单与在途合同后再解冻。
2. **已发生新写入或无法排除智邦写入。** 冻结进一步写入并对 `0022` 库另做一致备份。保留备注配置、订单快照与 `submitted_payload`，按原订单号和已存报文核对每笔在途合同。使用保留 `0022` 和上述读取、校验语义的新版做前向修复；只回退界面时也须维持后端兼容。恢复旧备份会丢失切换后的订单、配置及写入状态，而且无法撤回智邦合同。

隔离演练使用独立副本、回环端口和虚构数据。先用 `0021` 二进制创建历史订单并备份，在另一份副本上启动新版验证迁移、历史预览和新备注行为。保留升级副本，单独启动 `0021` 二进制确认其拒绝该迁移版本。无写入场景从升级前备份的另一份副本启动旧版。已有写入场景保留新版数据库与 Mock 合同，重启修复版，检查新备注、冻结快照、已存报文和按原单号回查仍可用。

获授权员工在开单确认时可直接创建智邦合同；其他已审核订单仍可由授权人员在订单详情提交。合同读回核对通过后，系统记录合同编号及内部 ID。手工登记入口用于未发起系统写入的订单。正式启用前，用真实测试实例确认必填项、源单号查重、字段映射、赠品写入、合同打印及下游出库发货。

### 0026 客户收货地址选择与独立核对进度

`0026_contract_shipping_progress.sql` 新增独立表 `contract_shipping_progress`，按订单和合同内部 ID 记录设址尝试、租约、核对版本、脱敏原因与明细补写进度；不回填历史订单、不修改既有快照或合同报文。历史已关联合同、未选择地址的订单、旧草稿、自提和旧 Bridge 部署保持原行为，不会因新增表自动初始化收货地址核对或补写合同地址。

销售端读写契约与 Bridge `eceb3ae8225fdf70b9ef5d029bad56bf9896e7e9` 的离线契约对齐，仅用于本地回环合成验证：

- `GET /api/customers/{customer_id}/shipping-addresses` 返回 `customer_id`、`addresses` 和布尔 `shipping_write_enabled`；每个地址含 `address_id`、`address_version`、三态 `is_default`（`true`/`false`/`null`）、`recipient`、`mobile`、`phone`、`address`、`postal_code`。`address_id` 和 `address_version` 为原样不透明串，不做数字或浮点转换；空数组是正常结果，读开关关闭、配置错误、能力缺失或响应异常都不能当作空列表成功。
- 草稿、试算、下单和退回重提接受可选 `shipping_selection {address_id, address_version}`。选中时先按原新增流程创建合同，再由 Bridge 修改同一合同并回读；冻结快照派生现有地址、收件人和收件电话字段。未选或明确留空时完全不调用收货地址接口、不回填客户档案、不自动清除智邦合同地址，仍可正常建单；自提始终清空地址字段并跳过。
- Bridge `GET /v1/contracts/{ord}/shipping-address` 和 `PUT /v1/contracts/{ord}/shipping-address` 只返回五字段快照或整体 `null`，成功响应不回传地址 ID 或版本；销售端不要求或推断 ID。`PUT` 仅发送 `{customer_id, address_id, expected_address_version}`，`customer_id` 与 `ord` 严格保留规范十进制数字串并核对响应身份。错误按 `error.code` 分类：提交前冲突不自动重试，`upstream_rejected`、`upstream_duplicate`、`upstream_uncertain`、`readback_mismatch`、`upstream_timeout` 均保留已建合同并先只读核对。
- 收货地址使用独立进度状态，不回滚已成功的合同、审核或返利。`POST /api/orders/{id}/shipping-address/reconcile` 仅接受整数 `expected_revision`，只核对已有合同，先 GET，绝不新增合同或再次发送设址；缺有效 ID 时只有完整五字段逐项一致才保留待核说明，缺键、脱敏、部分匹配、同 ID 内容变化和人工改址均不冒认，冲突转人工。进程重启、并发重试和超时后都只恢复未完成阶段，合同新增始终最多一次。

Bridge `healthz` 的 `features.shipping_addresses.read_enabled` 与 `write_enabled` 必须同时存在且为布尔值才视为可用；只读时允许明确留空建单，已选地址在提交/审核前被拒绝且零设址写入。真实 Bridge 进程当前两项恒为 `false`，客户列表、合同 GET 和合同 PUT 均返回 `500 config_error`；销售端映射为 `503` 脱敏提示而非空列表。销售端收货地址客户端当前仅允许回环 HTTP(S) 本地模拟地址，生产配置的非回环 Bridge 地址会按不可用 fail-closed，不会连接真实智邦或启用未经证实的补写。真实上游锁、审批窗口、并发原子性和回读时序尚未在目标环境验证，解除限制前不得打开真实设址。

升级前排空所有写入、生成一致备份并记录在途合同。旧二进制不能连接已应用 `0026` 的库；如需回退，停止新版并保留进度表与备份，先按合同号只读核对在途合同，再恢复迁移前一致备份与配套旧版，不得删除 `_sqlx_migrations`、进度表或手工重试设址。

### 0025 运费分销售单位升级与回退

升级前按下节的停写与备份流程保留一致副本。在隔离副本启动新版服务执行 `0025_freight_sales_units.sql`，核对 `_sqlx_migrations` 成功版本 25、`PRAGMA integrity_check` 结果为 `ok`。核对原规则与 `legacy_customer_product_freight` 行数和金额一致，新表 `customer_product_freight` 初始为空，历史订单快照、审计与手填记录不变，旧审计和旧手填的 `unit_id` 为空。不要清表，也不要按默认单位补填旧数据。

前后端同步升级。先核对智邦销售单位字典，再按实际销售单位维护新规则，没有规则的单位运费按 0 计算。用同品不同单位复核订单运费和商品应收。详见[运费接口及导入约定](freight-sales-unit-api.md)。若需回退，停写并核对升级后的新增业务及合同状态，恢复迁移前一致备份与配套旧版前后端。

容器以 `--data-root /data` 启动时实际库为 `/data/data/sales.sqlite`，命令行目录优先于镜像的 `SALES_DB_PATH` 环境变量；显式 `--db-path` 又优先于两者，并与 `--data-root` 互斥。生产升级保持既有启动参数，不额外添加 `--db-path`。升级到 25 后，旧版 Rust 不可继续使用（它会对分单位运费执行跨单位删除），不得仅凭二进制回退连接已迁移库；应停写、核对新增业务和合同影响，再按备份恢复或使用兼容 0025 的 Go 版本前向修复。

### 0024 运费审计与 1.0.19 升级回退

`0024_customer_product_freight_audit.sql` 在 `0023` 的导入批次回执表之后，新增 `customer_product_freight_audit` 运费审计表及 `customer_product_freight_audit_coordinate` 坐标索引。三个触发器 `customer_product_freight_audit_insert`、`customer_product_freight_audit_update`、`customer_product_freight_audit_delete` 分别记录新增、单价变化和删除时的客户、商品与新旧单价；不回填历史审计，不改变既有运费、规则、订单或合同。统一导入将三类规则、审计和批次回执放在同一事务中，失败整批回滚。

升级前先冻结订单、草稿、规则、导入确认、审核、合同重试和定时同步等写入，记录未决合同及导入批次，用原账号查询回执、核对终态；未知状态不能当作未写入。停止旧应用及其自动重启任务，确认没有进程继续写库，再用 SQLite `.backup` 生成一致副本并执行 `PRAGMA integrity_check`。不要在运行中只复制主数据库而遗漏 WAL。保留旧镜像 digest、二进制和前端，数据库备份与同一时点的受限服务配置、密钥和令牌配置一起封存，记录对应关系并限制访问；不要把密钥值写入核验日志。本版本不再使用 `*.credentials.key`，若旧部署还保留旧版恢复所需的该类文件，也一并保留，不能用新生成密钥替换。

在独立备份副本上先演练从 `0023` 到 `0024`，再按批准窗口部署。升级前查询 `_sqlx_migrations`，确认最高成功版本为 `23` 且无失败记录；以新版启动时自动迁移，成功后检查日志、健康和版本，并在升级副本上做只读核验：

```sql
PRAGMA integrity_check;
SELECT version, description, success
FROM _sqlx_migrations ORDER BY version;
SELECT type, name, tbl_name FROM sqlite_master
WHERE name IN (
  'customer_product_freight_audit',
  'customer_product_freight_audit_coordinate',
  'customer_product_freight_audit_insert',
  'customer_product_freight_audit_update',
  'customer_product_freight_audit_delete'
) ORDER BY type, name;
```

应得到 `integrity_check = ok`、最高成功版本 `24`、新增表和索引各一项、三个触发器均绑定 `customer_product_freight`。对照升级前备份核验既有运费、返利、搭赠、批次回执与订单未被迁移改写。新增、变更、删除的触发器及统一导入事务验证只在隔离副本和虚构样例上执行；正式库继续停写，完成核验再解冻。起点更早的库须逐项核对中间迁移，不能将其直接视为本节的 `23→24` 演练。

旧版本不能直接连接已应用 `0024` 的库；SQLx 会拒绝其不认识的迁移版本。禁止删除或改写 `_sqlx_migrations`、删除审计表或触发器来绕过检查，也不能只换旧前端来恢复旧导入行为。

- **没有新增写入且没有未决合同或批次时**，才可停止新版，封存升级后的数据库、日志及对应配置密钥。保持原备份只读，从升级前一致备份复制出独立恢复库，以旧镜像 digest 和对应配置启动，确认不会连接升级库；核验订单、规则、回执和健康后再解冻。
- **已有新增写入、存在未决合同或批次，或无法确认状态时**，继续冻结并保留新版库、配置密钥、审计和回执。按原账号、原批次号查清导入结果，按原订单号和已存报文核对在途合同，完成核账后用兼容 `0024` 的版本前向修复。恢复旧备份会丢失新写入且不能撤销上游合同，不得据未知回执重复提交或直接降级。

## 6. 返利、搭赠与合同字段联调

返利和搭赠的批次导入随前后端同包升级。所有后端实例支持账号核对后再开放新版页面。旧页面的预检、确认、查询和结束请求缺少 `X-Policy-Expected-Account` 时会收到 `409 import_account_required`，请刷新并重新打开导入。已有未决批次需在原标签页用原管理员账号打开同类导入，再查询原批次。账号不符时服务返回 `409 import_account_mismatch`，该请求不会读写批次或修改规则和审计。换号前已被原账号受理的请求仍可能完成，以原账号查到的终态为准。

账号核对无需新增数据库迁移，已存回执由新版服务在返回时附加账号归属。查询得到 `404 batch_pending` 只表示当前未查到终态。运费分单位升级后的接口以 0025 说明为准。

- 规则维护仅管理员可用。管理员需要搜索智邦档案时，客户和商品查询同样经 Bridge 网关身份发出，无需智邦会话。需要在返利规则中按客户类别维护时，在 `ZHIBANG_CATALOG_FIELDS` 中配置 `customer_category`，值取现场客户列表列 ID。旧版本升级后，原客户类别返利、商品默认搭赠、客户商品规则和分种类返利数据由数据库迁移自动迁入统一规则表，并留档在 `legacy_rule_records`；迁移可重复执行，旧表只读保留。
- 原点生物生产实例于 2026-12-01 新增了三个非必填合同头字段（返利金额、搭赠说明、运费参考），又于 2026-12-03 新增「运费承担方式」下拉字段。既有「返利金额」继续沿用原配置。新增字段在一张未保存的新合同表单中可分别录入 `12.34` 元、搭赠说明和运费参考 `19.52` 元，录入后合同总额及优惠后总额仍为 `0.00`。

| 合同头字段 | 智邦配置 | 合同新增 API 键 |
| --- | --- | --- |
| 订单确认返利金额 | 总价，公式留空。API Help 类型为 float | `!B__SysCusmf_0_11001_3972_0` |
| 搭赠说明 | 单行文本，50 字。API Help 类型为 string | `!B__SysCusmf_0_11001_3973_0` |
| 运费参考 | 总价，公式留空。API Help 类型为 float | `!B__SysCusmf_0_11001_510_0` |
| 运费承担方式 | 下拉单选。API Help 类型为 string，选项值即中文文本：公司承担公司自付、公司承担客户代付、客户承担公司代付、客户承担客户自付 | `!B__SysCusmf_0_11001_3974_0` |

原点生物生产实例的合同预览映射如下。其他实例按各自合同新增 Help 配置。

```ini
ZHIBANG_CONTRACT_POLICY_FIELDS='{"rebate_amount":"!B__SysCusmf_0_11001_3972_0","gift_summary":"!B__SysCusmf_0_11001_3973_0","freight_amount":"!B__SysCusmf_0_11001_510_0","freight_mode":"!B__SysCusmf_0_11001_3974_0"}'
```

连接原点智邦 `http://erp.example.invalid:8080` 时，程序内置合同回查和写入配置。合同默认使用产品销售、生效执行中、人民币、自动生成汇总收款计划、明细开票和出库自动开票。原点只支持明细开票和不开票，已有的汇总开票配置会按明细开票提交。原点票据下拉显示票据名称和税率，合同明细传智邦发票类型接口的名称，税率使用独立字段。智邦还会校验销售商品和赠品各自的「可开票据类型」。收到产品不支持的错误时，请在智邦核对报错行的商品档案。选延后开票时改用手动开票计划。其他智邦实例需设置 `ZHIBANG_CONTRACT_LIST_FIELDS` 和 `ZHIBANG_CONTRACT_WRITE`。管理员可在高级设置覆盖内置值或清除合同写入配置，保存后重启服务。除合同分类、状态、币种、收款和开票参数外，`ZHIBANG_CONTRACT_WRITE` 还可配置：

- `header_fields`：部门、销售人员、收货人和收货电话对应的合同头字段键，回查不一致会拒绝关联。合同头业务类型已从产品口径移除：旧配置里的 `business_type` 仍可加载，但不再校验、不再写合同、也不再产生回读告警。
- `detail_fields`：辅助单位、辅助数量、仓库、库位、出库方式和积分对应的合同明细字段键；另支持九个建议性（advisory）键 `business_type`、`discount_policy`、`freight_unit`、`freight_total`、`rebate_unit`、`rebate_total`、`freight_pay_mode`、`logistics_company`（「物流公司」的取值与写入条件见下）。建议性键不参与关联前的严格核对，回读时整行没有该键记 `detail_field_missing`（「智邦合同明细回读缺键…」）、键在但回读为空串记 `detail_field`（「…回读为空串…不算缺键」）、键在但值不一致记 `detail_field`；三类都只告警、不拒绝关联，未配置或本次没写值的键不参与判断。**关键限制：`discount_policy`（4089）、`freight_unit`/`freight_total`/`rebate_unit`/`rebate_total`/`freight_pay_mode` 与 `logistics_company`（4023）这七列桥接专用列绝不能出现在 `contract/add`**——生产实测带上 4090/4091/4092/4093/4088 会让智邦当场返回 `Code 500`「未将对象引用设置到对象的实例。」（NRE，78 字节/23ms），去掉后同一 payload 返回 `Code 200` 成功；代码在 `fill_detail_fields` 末尾按 `BRIDGE_ONLY_DETAIL_KEYS` 统一剔除。`business_type`（4102）可以进 add，但智邦会静默忽略；赠送标记（`gift_flag`/`IsGift`）不再上传，旧配置里的 `gift_flag` 仍可加载但不再映射、不再写报文、也不再告警。这七列在合同新增回查成功后由 Bridge 老版「合同修改」页按页面 dbname 一次批量补写（**行值优先**；未显式传行值时搭赠行「赠送」、正常行「正常」；4089 由快照行文本提供，规则搭赠写规则名、手工赠送写「手工赠送」、正常行写返利类型名，无内容时跳过该列），再按详情行 `Id` 回读核对——**Bridge 须 ≥ 2.0.2**，2.0.1 只支持业务类型一列。4091/4093 在原点实例**不是公式列**（实测写入 999/777 回读仍是 999/777），合计必须由主系统按快照算好写入：4091 = 数量 × 单件运费，4093 = 行返利合计。`number_fields` 仅为旧配置兼容保留，唯一用到它的 4090–4093 已不进 add，因此不再产生可观察效果；真正落库的明细自定义列由 Bridge 按字符串 patch。建议售价、建议总价（智邦原生只读）和实收金额（口径未定，由智邦计算/财务回填）不在配置项内；其它自定义明细键是否真被实例接受，以生产探测矩阵为准，未被接受的键不要配置。出厂默认只配置 `points` 与 `business_type`（4102），七列桥接明细（含 4089、4023）不会默认开启：要写必须在 `ZHIBANG_CONTRACT_WRITE.detail_fields` 里显式加上（示例见下），升级不会自动开始写。写入失败或三态不一致只告警并提示人工补填，不阻断关联。配置了任一 Bridge 补写列（`discount_policy`/`freight_unit`/`freight_total`/`rebate_unit`/`rebate_total`/`freight_pay_mode`/`logistics_company`）却未把 `business_type` 映射到 4102 时，保存新配置会直接报中文配置错误；启动加载旧配置则允许服务先启动、打印中文告警并跳过 Bridge 明细补写，管理员可在设置页补配后重启，避免旧部署升级后进不了设置入口。本地有返利或运费而对应明细列未映射时，提交只落不阻断的 `detail_field` 告警（按单按列去重），文案按实际 `ZHIBANG_CONTRACT_POLICY_FIELDS` 映射说明合同头是否记录（未配置时明确说取决于策略配置），不会拒绝提交。合同预览里桥接列的状态显示「已提交·待补写」而不是「已写入」，是否落库以订单告警为准；非桥接列保持原语义。物流公司 4023 现在有数据源：交付方式=送货时开单页出现「物流公司」下拉，选项实时来自智邦物流公司档案（Bridge `GET /v1/logistics-companies?enabled_only=1`，需 Bridge 提供该接口），整单一个值，映射 `logistics_company` 后按名称写进**每一条**合同明细行。自提不显示、不提交、后端清空；档案不可用（Bridge 未部署、502、从没成功过）时只提示并允许不选，不阻断开单；列表可用时送货必须选择，值不在当前档案内返回 400「物流公司「X」不在智邦当前档案内，请重新选择」。选了值却没映射 `logistics_company` 时提交被拒绝（「智邦合同尚未映射物流公司明细字段」），因此要用该功能必须显式配置 4023，内置默认不开启。**发布顺序：先在 `ZHIBANG_CONTRACT_WRITE.detail_fields` 配好并核实 4023 映射，再升级到提供 `/v1/logistics-companies` 的 Bridge 版本**——Bridge 一升级列表就「可用」、前端随即必选，未配映射时建单/重提会被 400 拒绝（不能再把错误拖到审核阶段）；不要反过来先升 Bridge。详见[智邦合同明细字段适配](zhibang-contract-detail-fields.md)。
- `detail_discount`：合同详情返回的明细优惠字段；有整单优惠时必须配置，以便写入并读回核对。
- `deferred_invoice_status`：延后开票时使用的开票计划。`deferred_invoice_mode` 可单独覆盖延后时的开票类型。
- `detail_total`、`detail_price`、可选 `detail_unit`、`contract_list_json_text`：详情响应字段及明细传输格式。旧配置中的 `detail_tax_rate` 被忽略，不再用于写入或回读。智邦升级后详情明细的 `Unit` 变成单位 ID、单位名称在 `UnitName`，`detail_unit` 应配置 `UnitName`（内置默认已从 `Unit` 改为 `UnitName`）：未配置或配置为默认 `UnitName` 时读 `UnitName`——该键已存在且为字符串时只读它（空串/纯空白直接判不一致返回 409，不回退）；仅当该键缺失或为非字符串（`null`/数字等）且旧实例只有 `Unit` 文本时才回退 `Unit`，不再混入发送侧键 `productUnitName`。显式配置其它自定义键（例如 `SalesUnitLabel`，或旧部署的 `Unit`）时**只读该配置键**：键缺失、`null`、非字符串、空串或纯空白都会让合同提交返回 409「智邦合同商品、单位、数量、单价、票据类型或搭赠备注与订单不一致」，不会回退到 `UnitName` / `productUnitName` / `Unit`；因此升级后的实例不要把 `detail_unit` 继续配成 `Unit`（`Unit` 是单位 ID，会与提交的单位名称不符）。发送侧、回查核对与明细补写配对共用同一套读取口径。

配置校验分两条路径，不要混读：环境变量 `ZHIBANG_CONTRACT_WRITE` 和启动时从数据库读出的旧覆盖值都走**启动加载**。对既有返利/运费等 Bridge 补写列，若缺少 `business_type` 到 4102 的映射，服务仍会启动并打印中文告警；整批补写会跳过，合同预览/订单记录降级 `detail_field` 告警，管理员可进入设置页修复。**常用单位数量 4637 是例外**：启用后要求 `business_type` 映射、4637 固定映射及商品 `product_id=ord`、`unit_id=unitjb`、`unit_names=units` 映射；任一缺失或错误都会使启动配置校验失败，以免该字段静默失效。**「系统管理 → 智邦设置 → 智邦高级设置」的保存接口**也会严格校验，缺少前置条件时返回 400。因而旧环境变量或数据库配置若启用了 4637 但映射不完整，须先修正配置才能启动；一般旧 Bridge 列配置的启动兼容行为不变。

原点实例的 `detail_fields` 示例（要写七列桥接明细 + 业务类型时显式加入下列键；出厂默认只有 `points` 与 `business_type`，改为其他实例时逐个核对键名；七列桥接明细只走 Bridge，不会进 contract/add）：

```json
{
  "detail_fields": {
    "points": "Points",
    "business_type": "sysIcusIInheritIdIidI4102",
    "discount_policy": "sysIcusIInheritIdIidI4089",
    "rebate_unit": "sysIcusIInheritIdIidI4092",
    "rebate_total": "sysIcusIInheritIdIidI4093",
    "freight_unit": "sysIcusIInheritIdIidI4090",
    "freight_total": "sysIcusIInheritIdIidI4091",
    "freight_pay_mode": "sysIcusIInheritIdIidI4088",
    "logistics_company": "sysIcusIInheritIdIidI4023"
  }
}
```

建议售价 `suggestsaleprice`、建议总价 `tpricejy`（公式列）和实收金额 `4103` 不写：前两者智邦只读/自动计算，实收金额由智邦按收款回填，写入会覆盖。

这些合同字段键必须从目标智邦实例的新增接口帮助或实际详情列中核实。开单中有值却未映射的字段会在写入前被拒绝，避免静默遗漏。原点实例已实测明细须以 JSON 文本传入，详情单位名称字段为 `UnitName`（`Unit` 已变为单位 ID）、价格为 `priceAfterTax`、总额为 `Money1`。合同备注使用智邦原生 `Remark` 字段。客户商品运费按商品行、自动搭赠行和手工赠送行的数量与对应单位运费合计；运费大于零时写入智邦「运费参考」自定义字段（`ZHIBANG_CONTRACT_POLICY_FIELDS.freight_amount`，原点实例键 `!B__SysCusmf_0_11001_510_0`），不写原生 `Extras`，也不计入合同金额。开单选择的「运费承担方式」随订单快照保存；未配置策略字段映射时仅在本系统保存和显示，配置后才写入智邦「运费承担方式」自定义字段（`freight_mode`，原点实例键 `!B__SysCusmf_0_11001_3974_0`）。该字段只作信息留痕，不改变合同金额口径。物流公司在开单页选择（仅送货），来自智邦物流公司档案；自提单不写。合同关联前会核对总额、商品、整单优惠及已映射的返利、搭赠、运费和运费承担方式字段；旧合同若曾在 `Extras` 中携带运费，仍按原口径兼容核对。

`ZHIBANG_CONTRACT_POLICY_FIELDS` 可选，用于映射本系统算出的订单确认返利合计、赠送摘要、运费参考和运费承担方式。默认保留在本系统，搭赠商品以独立零价明细写入合同。两个必填键为 `rebate_amount`、`gift_summary`，两个可选键为 `freight_amount`、`freight_mode`，四个键必须互不相同；订单有运费但未配置 `freight_amount` 时提交会被拒绝。已配置本映射但缺少 `freight_mode`，且选择了运费承担方式时也拒绝；整个映射未配置时，承担方式仅保存在本系统，不因此拒绝。旧「政策」和「单件返利金额」字段不用配置。

### 启用常用单位数量（合同明细 4637）

此列默认关闭。启用前确认目标实例的合同明细有数值列 `sysIcusIInheritIdIidI4637`，详情可按明细 `Id` 回读。使用具备以下能力的 Bridge（已核对 2.0.5）并确认 `/healthz` 的 `contract_save.configured=true`。

1. 在「系统管理 → 智邦设置 → 智邦高级设置」核对 `ZHIBANG_CATALOG_FIELDS` 中的 `product_id=ord`、`unit_id=unitjb`、`unit_names=units`，保留原有单位价格等映射。`unitjb` 来自商品列表，指向数量组基本单位。
2. 在现有 `ZHIBANG_CONTRACT_WRITE` 的 `detail_fields` 内加入 `"base_quantity": "sysIcusIInheritIdIidI4637"`，并保留 `"business_type": "sysIcusIInheritIdIidI4102"`。保存后重启服务。通过环境变量配置时也要合并到完整 JSON，并核对是否有数据库覆盖值。显式启用 4637 后，启动和保存都会校验这些映射；环境变量/数据库覆盖若不满足条件，服务不会以该配置启动。
3. 试算含不同商品、同商品多单位和赠品的订单，核对各行合同明细预览。每次试算或创建订单时，每种商品通过 Bridge `GET /v1/raw` 读取一次 `/SYSA/product/content.asp?ord=商品ord` 的数量组。以唯一启用且标为采购主单位的行为目标，只有一个基本单位时可不标记。常用单位数量等于开单数量乘来源倍率再除以采购主单位倍率。每件 20 包、主单位为件时，200 包折合 10 件。档案缺失、标志不明确或结果为循环小数时停止试算。

升级前核对已保存旧基本单位数量的未关联合同。这些订单提交时返回 409，需人工核账，系统不会按新档案重算或用旧值覆盖智邦。

合同回查成功后，由 `POST /v1/contracts/{ord}/detail-fields` 按明细 ID 向 `fields` 写入不带单位的十进制字符串。需要写入 4637 的订单若补写失败（含 Bridge 未配置补写账号）、Bridge 报告跳过此列、合同详情 `Data.contractlist` 同一 ID 的商品、单位或数量发生变化，或 4637 回读缺失、为空或与快照数值不符，系统返回 409 并暂停关联。按原单号核查后在原订单重试，已提交的合同只回查和补写。该 409 严格校验是 4637 的例外；其他一般 Bridge 补写列仍按前述规则告警后关联。若目标实例会截断小数，先确认其字段精度。

历史订单没有此快照值时会提示并跳过 4637。停用前先处理已留存该值的待审核、待核对订单，再删除 `base_quantity` 映射并重启。映射被移除后，这类未完成订单需要恢复映射才可继续写入。

### 搭赠档位拆分（10 送 2 拆 1+1）的映射要求

「优惠与规则」的客户商品搭赠（按客户配置 → 选客户/商品）与通用商品搭赠（通用规则 → 通用商品搭赠）中，单个档位都支持把赠品拆成多段（每段各自数量与业务类型，如 10 送 2 拆成 1 件「赠送」+ 1 件「促销」）。每段仍是规则赠品：0 元、各写自己的 4102（业务类型）、4089（优惠政策）都写档位规则名、运费按段数量计、不计入整单金额与返利/搭赠基数。

- **启用拆分档位的前提**：`ZHIBANG_CONTRACT_WRITE.detail_fields.business_type` 必须映射到 4102 且 `discount_policy` 必须映射到 4089，两列都必须可经 Bridge 补写。拆分订单首次 add 前会检查这两项映射，缺任一项返回 400「拆分搭赠订单需要…」。
- **业务类型选项校验**：拆分段的类型必须是智邦实例当前下拉选项的成员。保存启用状态（含编辑已启用、再次启用、设置未来生效）与命中试算时都用 `business_type_options_for_state` 的真实选项：接受最近一次成功的 `stale` 列表；`degraded`、空列表或请求失败时拒绝启用/试算并提示重试。停用状态只校验结构，历史失效值可原样保存，再启用时重新校验。列表外的类型在试算时返回中文 400 并指到规则，提示管理员修正或停用。
- **回读门槛**：拆分行补写后按同一行 ID 回读，4102 与 4089 必须与计划一致才自动关联；任一不符或目标行丢失返回 409 并保留 submitted 状态，订单停在「待核对」，请按原订单号在智邦核查后重试（重试不会再 add，只走回查+补写）。
- **旧入口限制**：旧「客户商品规则」与「商品默认搭赠」两个入口（含 CSV）只维护未拆分规则；收到 `split` 返回 400，写入/删除命中已有拆分坐标返回 409 并提示转到「优惠与规则」对应范围（按客户配置 → 选商品 → 搭赠，或通用规则 → 通用商品搭赠）操作，CSV 命中同一拆分坐标时整批拒绝、无部分写入；未拆分坐标的普通行不受影响。

独立运费 CSV 必须填写销售单位名称，按客户、商品、单位逐行预检。需要覆盖已有价格时先勾选覆盖。确认时提交原文件内容、相同覆盖选项和预检凭证，任何错误或规则变化都会阻止整批写入。

合同状态、收款计划、开票和预生产参数必须按目标实例策略单独核对。在获授权的测试账套验证合同新增副作用，包括自动收款计划、赠品识别、打印、出库和发货；不得将计划记录表述为已完成收款。现场试写参数及单据记录未随仓库迁移。模拟列名和参数见[模拟联调指南](zhibang-mock.md)。

合同号由本地订单号确定。写入请求发出前持久化请求，超时或连接中断后只能回查同一编号。若列表显示不完整、返回多个同编号合同或详情与订单不符，订单保持待核对。智邦已入库但暂未能读回时，使用「核对写入结果」继续查同一合同。

- 真正启用合同写入前，在授权测试账套验证新增请求和详情读回。搭赠数量以独立商品行及单位为准，行备注展示手工赠送/搭赠及政策。用测试合同核对打印、出库和发货对零价赠品行的处理，以及金额是否按实售商品行计算。
- 月末由财务在「返利与搭赠查询 → 月度返利」选择月份并导出全公司月末汇总，再依据汇总和订单明细手工制证。赠送工作表记录审核承诺数量，需要另行和智邦实际出库、发货核对。

## 7. 履约导入和发货同步

订单详情读取 `GET /api/orders/{order_id}/fulfillment`。员工和客户按订单权限查看，客户响应隐藏智邦内部编号和诊断字段。生产计划和发货分别保存最近一次可靠结果和最近一次尝试。超过 24 小时的成功快照显示待更新，失败时保留上次数据。

在核实合同编号、智邦内部 ID 和业务页面明细后，本地管理员可向相同路径 POST 整批履约快照。人工关联只有合同编号时，第一次成功导入可补齐核实过的智邦内部 ID。同一时间的相同数据可安全重试，迟到的旧快照会被拒绝。一次快照只能覆盖一份合同及一个业务区段。

```json
{
  "contract_number": "EXAMPLE-SO-001",
  "contract_id": "123",
  "source": "正式计划详情核对",
  "observed_at": "2026-12-01T08:00:00+08:00",
  "update": {
    "section": "production",
    "plans": [{
      "id": "45",
      "number": "PLAN-001",
      "title": "示例正式计划",
      "approval_status": "已审批",
      "contract_ids": ["123"],
      "preplan_numbers": ["PRE-001"],
      "lines": [{
        "id": "1",
        "contract_id": "123",
        "product_code": "SAMPLE",
        "product_name": "示例商品",
        "unit": "箱",
        "quantity_millis": 2500,
        "delivery_date": "2026-12-05"
      }]
    }]
  }
}
```

`quantity_millis` 用千分之一销售单位表示，示例为 2.5 箱。只有明确归属当前合同的明细可显示给该订单。发货段用 `{"section":"shipment","shipments":[...]}`，每个发货单提供 `id`、`number`、`shipped_date` 和同结构的 `lines`。完整核实为空时提交空数组。读取不全时提交 `{"section":"failure","failed_section":"production","issue":"incomplete"}`。可用的错误分类为 `unavailable`、`incomplete`、`access_denied` 和 `format_changed`。

使用智邦发货 OpenAPI 时，分别从已验证的列表和明细响应取得列 ID。以下值需替换为实际列 ID。发货读取统一走 zhibang-bridge 网关身份，不再需要智邦账号密码变量。

```ini
ZHIBANG_SHIPMENT_SYNC_SECONDS=900
ZHIBANG_SHIPMENT_FIELDS='{"id":"<发货ID>","number":"<发货编号>","actual_date":"<实发日期>","line_id":"<明细ID>","line_contract_id":"<明细关联合同ID>","product_code":"<产品编号>","product_name":"<产品名称>","unit":"<销售单位>","quantity":"<实发数量>"}'
```

后台每轮处理最多八份已核实关联的合同，每份查询超时 30 秒。管理员也可通过 `POST /api/orders/{order_id}/fulfillment/refresh-shipment` 手动刷新。返回缺少分页总数、实发日期或行归属时记录失败并保留快照。移除 `ZHIBANG_SHIPMENT_FIELDS` 并重启即可关闭自动读取。正式计划继续使用核实后的快照导入，等待能稳定提供正式计划、关联合同和行归属的数据源。

## 通过 zhibang-bridge 接入

zhibang-bridge 是部署在本地的转发服务：`ZB_BASE_URL` 指向智邦本体，并对开单侧暴露兼容别名 `/sysa/mobilephone/{path}` 与 `/webapi/v3/{path}`，响应为智邦原文。本版本只支持经 Bridge 接入：`ZHIBANG_URL` 必须填写 Bridge 地址，字段映射、合同写入配置与回查列保持不变。

```ini
ZHIBANG_URL=http://<bridge 主机>:<端口>
# 可选：Bridge 设置了 ZB_ACCESS_TOKEN 时填写，值须与其一致
ZHIBANG_BRIDGE_TOKEN=<Bridge 访问令牌>
```

Bridge 进程另需配置合同明细补写账号（有智邦合同修改权限的 UI 账号，不要与 `ZB_WEB_USER` 或员工账号共用）：

```ini
ZB_SAVE_USER=<合同修改权限账号>
ZB_SAVE_PASSWORD=<密码>
# 或用 ZB_SAVE_PASSWORD_FILE 指向仅服务账号可读的密码文件
```

配置后补写以 `ZB_SAVE_USER` 身份审计，合同新增仍由开单员工身份完成。上线时用 `GET {Bridge}/healthz` 确认 `contract_save.configured=true`。为 `false` 时，Bridge 补写接口返回 `config_error`，需要写入 4637 的订单和拆分搭赠订单会返回 409 并暂停关联。补齐配置并重启 Bridge 后，按原单号核查并在原订单重试。其他订单记录补写失败告警后仍可关联，需在智邦手工核对补填。

`ZHIBANG_BRIDGE_TOKEN` 用于以 Bridge 网关身份发起读取，必须与 Bridge 的 `ZB_ACCESS_TOKEN` 相同；Bridge 未启用访问令牌时留空。未配置 `ZHIBANG_URL` 且数据库中没有已保存地址时，服务启动会直接报中文错误，不会探测网络。

接入 Bridge 后的行为：

- 客户、商品、合同回查、合同详情与发货读取统一以 Bridge 网关身份（空会话 + Bearer 令牌）发出；员工智邦会话仅在提交合同新增及其回读时以本人身份透传，保留审计归属。
- **网关必须使用独立的智邦账号**：智邦 OpenAPI/移动端会话按账号单会话，同一账号同时供 Bridge 网关与员工开单会互相踢下线。症状是网关读接口被 Bridge 转发回 `{"header":{"status":1,"message":"您的账号已在其它移动设备上登录，请您重新登录。"}}`，开单侧显示「智邦档案查询失败（状态 1）」；员工在开单页登录智邦后，Bridge 的网关会话立即失效，反之 Bridge 刷新会话也会踢掉员工。因此 Bridge 的 `ZB_WEB_USER`/`ZB_API_USER` 必须是专供网关的账号，不要与员工账号相同。
- 合同明细自定义列（4102、4090–4093、4088）写入走 Bridge 2.0.2 的 `POST /v1/contracts/{ord}/detail-fields`（每行带 `fields`，按 dbname patch）：Bridge GET 智邦合同修改页取最新时间戳与页面模型，重建整表表单后保存，再回读合同详情核对。其中 4090–4093/4088 五个桥接专用列**不随 contract/add 提交**（生产实测会触发智邦 NRE），只在 Bridge 补写时写入；4102 仍随 add 提交但会被静默忽略；IsGift（赠送标记）不再上传。该保存会重写整张明细表，因此只在合同刚新增、尚未人工改动时调用；重复提交由 Bridge 自动换时间戳重试。
- **每行业务类型与下拉选项**：业务类型是这一行「是什么」的唯一入口——选「赠送」即按赠品处理（0 元、不计返利、按赠品商品规则计运费），选其它类型按正常销售行；添加商品弹窗和明细表都提供该下拉，选项由 `GET /api/business-type-options`（员工/管理员；客户视图 403）实时从 Bridge 的 `GET /v1/fields/sysIcusIInheritIdIidI4102/options` 读取。该接口需要 Bridge 包含 `/v1/fields`（`zhibang-bridge` 的 `feat/field-options` 及以后）；更旧的 Bridge 返回 404，开单侧自动降级。Bridge 只解析智邦**合同添加页** `contract.ashx?view=Add` 的 `window.PageInitParams[0].source.options`（`v`→value、`n`→label），TTL 300 秒、单飞，失败保留上次好值并标 `stale`；**不要用合同修改页**代替，修改页没有完整选项定义。开单侧进程内缓存成功值 60 秒，失败另做 15 秒负缓存（避免冷启动时并发请求串行重复抓上游；切换 Bridge 地址会清空该缓存），`?refresh=1` 透传 Bridge 供管理员手工刷新。每次真正抓到成功列表（含 Bridge 返回的 stale 旧值）都会把选项写入 `system_settings`（键 `zhibang_business_type_options`），进程重启或切换 Bridge 丢失内存缓存后用它做 stale 校验；Bridge 不可用或页面结构变化时选项接口仍返回 HTTP 200：有成功值/持久化值就返回旧选项 + `fetched_at` + `stale:true`，从没成功过则返回 `{options:[正常,赠送],degraded:true}`，不挡开单。**写入前校验**：试算/提交生成快照前，销售行与 items 赠品行的显式 `business_type` 必须属于最近一次成功的选项列表；旧 `manual_terms.gifts` 在归一化时迁移，保留其原业务类型，不按当前选项重新校验（stale/持久化旧值也按该列表）；从未成功（degraded）时只允许配置的正常/赠送默认值，其它值返回 400 并指明非法值。审核与「补建合同」在首次外部写入前也会对**实际快照**做同一成员校验，旧版本留下的脏快照不会因为绕过试算就写进智邦。客户身份传入的 `business_type` 一律忽略，客户快照与派生合同预览会裁掉该字段。快照行记录 `business_type_verified`（服务端当时校验通过的原值）：审核/补建/退回重提时与该标记一致的历史值原样放行，客户端新改的值仍必须对照当前/持久化选项，历史非法值不会被放行。写入时 `contract/add` 与 Bridge 补写的 4102 都取**行值**（`Line.business_type`，旧快照/未传时正常行「正常」、搭赠行「赠送」）；0 元不等于赠送：只有业务类型「赠送」是赠品并强制价格 0；业务类型「样品」允许 0 元且 `gift=false`；正常/促销 0 元返回可读 400。赠品行始终留在 items/快照行里（`gift=true`、`business_type=赠送`），复制/退回重提随行恢复，不再写 `manual_terms.gifts`（该字段只兼容旧数据：读取时逐条单向展开成 items 赠品行并标 `legacy_gift`，保存后清空，不再按商品/数量吞并 items 行）；默认单位价格缺失/非法仍按原口径拒绝并提示改选单位。合同头业务类型已移除：`header.business_type` 仅保留反序列化兼容，不再校验、不写合同。同一商品允许任意多行，业务类型各行独立（例如正常 + 促销、正常 + 赠送都能同时存在）；不再按商品去重。回读仍按合同详情行 `Id` 逐行核对，不一致落 `detail_field` 告警。`gift_business_type_value` / `normal_business_type_value` 只作为未显式传行值时的默认值；新手工赠品行用 `items[].business_type` 显式带值，旧 `manual_terms.gifts[].business_type` 只在迁移旧数据时读取。
- 商品价格优先取 Bridge 取价镜像 `GET /v1/price-schemes/lookup`，需要在 `ZHIBANG_CATALOG_FIELDS` 中映射整数 `unit_id`（原点实例为 `unitjb`），可选映射 `unit_names`、`unit_prices` 供展示；未命中、方案不在有效期或返回单位与请求不一致时回退智邦档案价；取价接口失败按上游错误中止提交链路，不静默回退。镜像默认 30 分钟刷新，不是实时价。
- 按单位开单：`ZHIBANG_CATALOG_FIELDS` 映射 `unit_id` 后，商品会带出销售单位字典（`unit_names`，原点实例 `units`）与单位价格字典（`unit_prices`，原点实例 `unitPrices`）。开单页每个多单位商品出现单位下拉，改选单位后试算按该单位的价格重算，快照行留档 `unit_id` 与所选单位名；所选单位不在销售单位字典、或该单位无价格时，该行在 `/api/quote` 里降级为 `line_errors`（`unit_unknown` / `unit_price_missing`），其余行照常返回价格与合同明细；前端按行显示「待修复」，提交接口仍整体拒绝并不产生订单。起订量与购买倍数仍按商品默认单位口径校验；客户商品运费按客户、商品和实际销售单位 ID 精确匹配，不跨单位、不自动折算；无匹配按 0，手填含 0 优先。旧版商品级规则保留在 `legacy_customer_product_freight` 供审计，不参与计价或导入。升级前手填记录没有单位，仍保留原单据但不可采纳。独立 CSV 增加 `unit_name`，确认必须带预检返回的 `preview_token`，任一错误整批拒绝。默认单位的客户专属价仅在该单位成交时生效；改选其它单位时先按该单位查客户专属价方案，命中且生效中按方案价成交并标注来源，未命中或方案过期才按该单位档案价成交并标注来源，该单位无价格时试算直接报错。
- 客户价格方案页读取 Bridge 镜像列表与方案明细（`GET /v1/price-schemes` 与 `GET /v1/price-schemes/{id}`），单次最多展示 300 个方案，超出时返回中文错误；明细按 4 路并发抓取，展平结果在服务端缓存 60 秒，页面数据最多滞后 60 秒；管理员可在页面手动触发 Bridge 同步，成功后缓存立即失效。镜像默认 30 分钟刷新，不是实时价；同步失败保留旧镜像，页面仍可查询。手动同步会记录操作人、结果与耗时的审计日志。
- Bridge 自身的鉴权失败会提示核对 `ZHIBANG_BRIDGE_TOKEN`，不会清除本地登录会话；上游转发错误沿用现有提示，且开单侧不会自动重试写操作。
- 回滚：本版本已移除直连智邦模式，无法通过修改环境变量退回直连。确需直连时回退到上一版本并恢复其配置；字段映射与合同写入配置在回退后仍然适用。
- 测试连接：「系统管理 → 智邦设置 → 智邦连接」的“测试连接”请求受鉴权的只读端点 `GET {ZHIBANG_URL}/v1/session`；配置了 `ZHIBANG_BRIDGE_TOKEN` 时由 curl 的 stdin `--config` 通道附加 `Authorization: Bearer`，令牌不进入命令行参数、错误消息或日志。返回 200 表示 Bridge 可达且令牌有效；401/403 表示可达但令牌无效或缺失，页面提示「Bridge 令牌无效或缺失，请核对 ZHIBANG_BRIDGE_TOKEN」；404 表示 Bridge 版本过旧或地址不对，需使用包含 `/v1/session` 的 Bridge 版本（当前 `../zhibang-bridge` 已包含）；连接失败、超时或其它状态按不可达处理。旧版 Bridge 的 `/healthz` 是免鉴权路径，任何令牌都返回 200，无法校验令牌，不能用作连接测试。

参考 [systemd 参数说明](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html) 和 [Nginx 代理模块](https://nginx.org/en/docs/http/ngx_http_proxy_module.html)。

## 本地强制检查

提交或合并前请在仓库根目录运行以下检查；GitHub 官方 Runner 执行同一入口。当前检查不调用 Rust、cargo 或冻结对照套件。

```bash
scripts/ci.sh
```

脚本依次构建前端，检查 Chromium 86 产物、手册包、前端查询串与页面 SSR 冒烟、发布标签、mock 单测，再运行 `scripts/ci-go.sh`：校验原生 Linux x86_64、固定 Go/Node/musl 工具链和 `libc.a` 摘要，以真实 VCS 修订和干净标记构建唯一静态 musl 候选（`-tags netgo`、`-linkmode external -extldflags -static`），核对版本、入口包、buildinfo、无 `-lsqlite3` 与静态 ELF，执行 gofmt、模块校验、vet、GCC 竞态测试、musl 静态非竞态测试、旧库升级和强制三层回归。需要本地 Bridge 二进制时设置 `MOCK_TEST_BRIDGE_BIN`；官方 Runner 从固定 digest 镜像提取。随后运行 `scripts/go-image.sh` 可用同一二进制构建隔离的 `linux/amd64` 镜像、核对内外程序 SHA-256/buildinfo、镜像内无构建工具链，并执行容器烟测、故障对照与 24→25 升级烟测，同时保留 `target/verified.tar` 及摘要供复核。之后在原生 amd64 上运行 `scripts/runtime-network-check.sh sales-ordering:verified`（netgo DNS、HTTPS CA/主机名、时区与随机数）和 `scripts/runtime-compat.sh sales-ordering:verified`（旧正式镜像 clone3=EPERM 负控、ENOSYS 对照、实际 errno、候选受限启动、并发与重启）；macOS、arm64 或模拟架构不能作为运行时兼容通过依据。Rust 冻结对照只作为离线审计工具，不在此门禁中。
