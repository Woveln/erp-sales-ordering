# 原点销售开单

解压后，在发布包目录运行。Windows 使用 `sales-ordering.exe`，macOS 和 Linux 使用 `sales-ordering`。

```text
./sales-ordering --mode demo
./sales-ordering --mode zhibang --port 3082 --data-root /path/to/sales-data --insecure-http
```

演示模式使用 `admin` / `demo-sales-admin`。智邦模式在交互终端提示输入本地管理员密码。智邦模式必须经 zhibang-bridge 接入：启动前把 `ZHIBANG_URL` 设为 Bridge 地址（或在「系统设置 → 智邦连接」保存），并让 `ZHIBANG_BRIDGE_TOKEN` 与 Bridge 的 `ZB_ACCESS_TOKEN` 一致；两者都没有地址时服务启动失败。已有试用环境请继续使用原数据目录。接入其他实例时，可用 `--catalog-fields 路径` 指定现场核对过的字段映射。

发布包已包含前端文件与受控手册。必须完整保留 `web/dist/` 和静态根外的 `web/private/manual/`，不得把私有目录复制到网站静态根；只由程序按当前登录身份分发正文与原图。默认私有根是 `SALES_WEB_DIST` 同级的 `private`，可用 `SALES_MANUAL_ROOT` 覆盖。缺失或非法产物仅使手册返回 503，不影响开单；发布前必须补齐，禁止回退旧公开手册包。升级请整体替换两个目录并清除旧公开副本与代理缓存。详细检查与缓存边界见源码仓库 `docs/help-manual-resources.md`。

运行时无需 Rust 或 Node.js。智邦模式需要 PATH 中的 curl。服务仅监听本机回环地址。生产部署请保留安全 Cookie，并使用 HTTPS 入口。备份数据时保留数据库本身即可；本版本不再生成或读取 `sales.credentials.key`。
