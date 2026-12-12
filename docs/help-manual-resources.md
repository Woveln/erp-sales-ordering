# 内置手册受控交付与权限检查

## 边界与契约

本项只调整手册读取、资源分发和交付，不改变业务权限、登录机制、金额或数据库。前端共享代码与内容由 F 集成，服务端和离线包/镜像由 S 接入；权限以 `web/manual-authz.json` 的声明为唯一来源，Node 与 Rust 同读其中 `navigation`、`gates`、`sharedCases`。专题只有已到位部分时允许阶段构建，不代表 15 专题及全部镜头已通过最终发布验收；最终集成仍需 `cd web && node build.mjs --manual-final`。

- `GET /api/manual` 使用既有 `Identity` 提取器，每次请求读取当前账号角色并生成同 `/api/auth/session` 的能力，不接受客户端传回的角色、专题或图片列表。未登录 401；有效会话且产物不可用 503；其余返回 `{version,topics,images}`。
- `topics` 仅含当前可见专题、选中变体和可见步骤/提示。`image.gate` 可以独立去掉图片与 alt，但保留原权限可见的步骤文字。返回字段白名单不包含 gate、其它变体、未授权正文或完整资源表。
- `GET/HEAD /manual/<stem>.<sha256前12位>.png` 重新计算同一会话的可见集合，严格匹配当前返回步骤中的图和当前 URL；匿名、越权、旧哈希、私有 JSON、旧无哈希 URL 都返回 403。缺失/非法产物使有效会话返回 503。
- 上述成功与失败响应一律 `Cache-Control: private, no-store`、`Vary: Cookie`、`X-Content-Type-Options: nosniff`，不发 ETag/Last-Modified；条件请求与 Range 不跳过授权，不返回可复用的 304。按用户裁剪结果不进全局缓存。
- 静态守卫只包裹 Axum 实际选中的 `ServeDir` fallback，不对已匹配 `/api` 的路径参数或查询串做静态解码校验。静态路径仅允许 `/` 与 ASCII 字母、数字、`-_.`，段尾不得为 `.`，第一个非空段不得为 `manual`（不区分大小写）；拒绝任意层 `%`、字面 `%`、编码分隔符/点号、NUL、非法 UTF-8、反斜杠和 Windows 文件别名，均返回上述私有头的空 403，不依赖有限次重复解码。正常首页及哈希 JS/CSS 不受影响；授权 `/manual/` 图片路由独立匹配和鉴权，非规范图片路径同样空 403，不会进入静态服务。
- 正文与 PNG 在启动时作为一个只读版本加载，先核对声明、版本、引用、路径、哈希、PNG 尺寸和孤图；产物缺失/非法只关闭手册，开单及 `/api/health` 仍可用。修复资源后重启服务。发布检查必须失败，不能把 503 当作发布成功。

## 产物路径与构建

默认构建：

```text
cd web && node build.mjs
```

输出：

```text
web/dist/index.html
web/dist/main.<hash>.js
web/dist/main.<hash>.css
web/private/manual/authz.json
web/private/manual/topics.json
web/private/manual/assets.json
web/private/manual/<stem>.<hash12>.png
```

公共 JS 只有手册外壳/请求器/安全提示，不内联正文、alt 或 stem 映射，不带 sourcemap。重建删除 `web/dist/manual`、旧主包和旧 map，私有目录也淘汰旧哈希。`node build.mjs --manual-private <dir>` 只覆盖私有根，不可指到静态根内。

服务端默认取 `SALES_WEB_DIST` 同级的 `private`（通常 `web/private`）；必要时设置 `SALES_MANUAL_ROOT`，它指向含 `manual/` 的根，不能位于静态目录内。生成目录被 Git 和 Docker 构建上下文忽略，不提交私有生成物、账号、库、截图证据或凭据。

- `cargo xtask run`：先构建并检查公开/私有产物，再启动服务。
- `cargo xtask build`：先构建、检查再生成 ZIP，归档包含 `web/private/manual/` 的三份 JSON 与全部当前哈希 PNG。解压后完整保留目录，运行时不需要 Node。
- Docker web 阶段同样检查产物；runtime 分别复制 `/app/web/dist` 与 `/app/web/private`，后者由 `SALES_MANUAL_ROOT=/app/web/private` 指向，不在公开静态根内。禁止将 `/app/web/private` 映射成站点静态目录。

## 部署与缓存升级

必须整体替换 `web/dist` **和** `web/private`，不可只拷贝 JS 或合并增量目录。源代码安装、ZIP 和镜像应来自同一构建 SHA；不要以宿主挂载覆盖镜像内的旧/新资源。运行账户只需读取私有目录，目录由部署方维护，不能让网页用户写入。

反向代理须将 `/api/manual`、`/manual` 与 `/manual/` 交给应用，不得对 `/manual/` 配静态 alias、`try_files` 或 CDN 公共回源缓存。若站点有共享 `proxy_cache`，在手册专用 location 设置 `proxy_cache off`，保留 Cookie/缓存响应头，禁止 `proxy_ignore_headers Cache-Control`。示意（并入既有 HTTPS/认证配置）：

```nginx
location = /api/manual {
    proxy_pass http://127.0.0.1:3000;
    proxy_cache off;
    proxy_set_header Host $host;
}
location = /manual {
    proxy_pass http://127.0.0.1:3000;
    proxy_cache off;
    proxy_set_header Host $host;
}
location ^~ /manual/ {
    proxy_pass http://127.0.0.1:3000;
    proxy_cache off;
    proxy_set_header Host $host;
}
```

升级前旧公开 JS 和 PNG 可能已由浏览器/代理下载，新的授权无法追回已落盘副本。部署方须清除站点/CDN/代理旧缓存，停止提供旧哈希主包与 `/manual/` 静态副本，刷新入口并验证匿名直取旧 URL 拒绝；必要时按既有客户端运维流程清理旧浏览器站点缓存。不要宣称能撤销用户已保存的图片。新响应的 no-store 防止此后跨角色缓存；退出/同机换号时前端立即卸载正文预览、丢弃过时请求，服务端旧会话或新客户会话请求旧图均拒绝。

## 检查与证据

```text
cargo test manual::
node scripts/check-manual-package.mjs
node --test scripts/check-manual-package.test.mjs web/manual.test.mjs web/manual-client.test.mjs
MOCK_TEST_BRIDGE_BIN=<本机Bridge可执行文件> bash scripts/ci.sh
cargo xtask build --output dist/manual-check
# 将 ZIP 解压至隔离目录后：
node scripts/check-manual-package.mjs <解压包根>
node scripts/smoke-manual-package.mjs <解压包根>
# 需要旧版对照时，额外传入由旧 SHA 构建的程序：
node scripts/smoke-manual-package.mjs <解压包根> --baseline-bin <旧版程序>
```

`check-manual-package.mjs` 不依赖源码或第三方 Node 包，可检查解压包：私有产物齐全、索引与每个 SHA/尺寸/PNG 解压一致、无孤图旧图，静态根仅本次 index/JS/CSS，公共包不含手册正文、alt、stem 或旧编译全量变量。负向测试注入旧公开目录、旧哈希、坏图、缺索引、正文内联与 map，必须失败。xtask、Dockerfile 与 CI 均调用检查，任一失败不能出交付包。

`smoke-manual-package.mjs` 只对指定解压包启动本机临时服务、隔离 SQLite 和只提供登录响应的本机替身，不连真实 ERP、不修改合同。通过正常登录与人员 API 准备管理员、员工、审核财务、客户，逐图核对目录/alt/映射、GET/HEAD、条件请求、字节、退出和换号，结果写在当前 worktree `target/manual-offline-smoke/`。这是离线包分发检查，不冒充完整 Bridge 业务链或真机签收。

`scripts/manual-static-vectors.json` 固定 Rust、Node 与离线 HTTP 测试共同使用的路径及落盘哨兵位置，含 8/9/12/64 层编码、字面编码目录、含 `%` 文件名和非法路径。离线烟测使用原始 HTTP request-target，避免 `fetch` 预先消除点段；在同一个 `SALES_WEB_DIST` 副本中放置全部哨兵，`--baseline-bin` 必须真实读出标记的旧版泄露向量，再验证新版匿名/授权、GET/HEAD、普通/条件及 Range 请求全部 403 且无哨兵，记录逐项状态与缓存头。正常首页/哈希资源字节、API 和授权手册正文/原图同时回归；解压包保持只读。

Rust HTTP 测试另覆盖同根哨兵在未守卫 ServeDir 中确实可读、静态拒绝与业务 API 编码参数隔离、角色即时撤回、失效会话、缺产物安全关闭及未知/循环 gate 拒绝。跨端测试按冻结声明检查全部身份的 gate/页签/完整目录与 gift-split 子集；Node `manual.test.mjs` 同读同一份用例。

镜像实建和运行验证使用 `docker build -t <本地临时标签> .` 与 `bash scripts/container-smoke.sh <本地临时标签>`。本机没有可用 daemon 时只记录 Dockerfile/ignore 的结构核对，不把离线 ZIP 通过写成镜像实测通过。最终还需 F 的 15 专题/全部镜头、真实设备 1440/390、实际代理缓存策略及目标实例签收；无生产变更或发版授权时停在本地提交/PR。
