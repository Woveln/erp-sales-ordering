# 原点销售开单

解压后，在发布包目录运行。Windows 使用 `sales-ordering.exe`，macOS 和 Linux 使用 `sales-ordering`。

```text
./sales-ordering --mode demo
./sales-ordering --mode zhibang --port 3082 --data-root /path/to/sales-data --insecure-http
```

演示模式使用 `admin` / `demo-sales-admin`。智邦模式在交互终端提示输入本地管理员密码。已有试用环境请继续使用原数据目录。以管理员登录后，在「系统设置 → 智邦连接」配置智邦地址和只读档案同步账号。接入其他实例时，可用 `--catalog-fields 路径` 指定现场核对过的字段映射。

发布包已包含前端文件，运行时无需 Rust 或 Node.js。智邦模式需要 PATH 中的 curl。服务仅监听本机回环地址。生产部署请保留安全 Cookie，并使用 HTTPS 入口。备份数据时一并保留数据库旁的 `sales.credentials.key`（如已生成）。
