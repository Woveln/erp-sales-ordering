#!/usr/bin/env bash
# 容器烟测：对已构建好的镜像做最小可运行性验证。
#
# 用法：scripts/container-smoke.sh <image-ref>
#
# 覆盖（Issue #2「容器烟测」）：
#   1. 运行镜像里 curl 可用、CA 证书可读（程序用它访问 zhibang-bridge）；
#   2. 前端静态资源由程序自身托管：/ 返回页面，页面引用的 main.<hash>.js / main.<hash>.css 可取，
#      旧的无哈希入口 /main.js、/main.css 必须 404（否则浏览器会长期缓存旧包，见 Issue #6）；
#   3. /api/health 返回 ok，且匿名访问业务接口被拒（401）；
#   4. 非 root 运行（uid 10001），数据目录可写，重启后数据仍在；
#   5. 缺少必需配置（SALES_CATALOG=zhibang 但无 ZHIBANG_URL）时拒绝启动并以非零码退出；
#   6. 镜像里没有源码/工具链/秘密；手册正文/原图在静态根外并经会话授权。
#
# 只在本机或 CI 用隔离数据卷运行，不接触真实智邦、不写生产数据。
set -euo pipefail

IMAGE="${1:-}"
if [ -z "$IMAGE" ]; then
  echo "用法：scripts/container-smoke.sh <image-ref>" >&2
  exit 2
fi

command -v docker >/dev/null 2>&1 || { echo "缺少 docker 命令" >&2; exit 1; }

SUFFIX="$$-$RANDOM"
WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/sales-smoke.XXXXXX")
APP_CONTAINER="sales-smoke-app-${SUFFIX}"
BROKEN_CONTAINER="sales-smoke-broken-${SUFFIX}"
VOLUME="sales-smoke-data-${SUFFIX}"

cleanup() {
  docker rm -f "$APP_CONTAINER" "$BROKEN_CONTAINER" >/dev/null 2>&1 || true
  docker volume rm "$VOLUME" "${VOLUME}-broken" >/dev/null 2>&1 || true
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

# 失败路径必须稳定返回非零：日志输出本身出错（容器已被删、docker 不可用等）不能改变结果，
# 所以 docker 调用一律 `|| true`，并且 exit 1 是最后一条语句（2026-12 QA 在 macOS Bash 3.2
# 下复现过故障对照仍退出 0 的假通过）。
fail() {
  printf '\n烟测失败：%s\n' "$*" >&2
  if [ -n "${APP_CONTAINER:-}" ]; then
    printf -- '--- 容器日志（%s）---\n' "$APP_CONTAINER" >&2
    docker logs "$APP_CONTAINER" >&2 2>&1 || true
  fi
  exit 1
}

# 自测入口：用一个必然失败的断言走同一条 fail 路径，供 scripts/test-smoke-fail-path.sh 断言退出码。
if [ "${SMOKE_SELF_TEST:-}" = "fail" ]; then
  fail '自测：这是故意触发的失败（用于验证失败路径退出码）'
fi

# 宿主机映射端口是随机的，容器重启后可能重新分配，所以每次都重新解析（OrbStack 会换端口）。
resolve_port() {
  local mapping
  mapping=$(docker port "$APP_CONTAINER" 3000/tcp) || fail "容器没有映射 3000 端口"
  HOST_PORT="${mapping##*:}"
}

# demo 模式自带种子数据，不依赖智邦服务，用来验证「能起来 + 静态资源 + 鉴权」。
start_app() {
  docker run -d \
    --name "$APP_CONTAINER" \
    -e SALES_CATALOG=demo \
    -e SALES_PORT=3000 \
    -v "${VOLUME}:/data" \
    -p "127.0.0.1::3000" \
    "$IMAGE" >/dev/null
  resolve_port
  local i
  for i in $(seq 1 120); do
    if curl -fsS "http://127.0.0.1:${HOST_PORT}/api/health" >/dev/null 2>&1; then
      return 0
    fi
    if [ "$(docker inspect -f '{{.State.Running}}' "$APP_CONTAINER" 2>/dev/null)" != "true" ]; then
      fail "容器在健康检查通过前退出"
    fi
    sleep 0.5
  done
  fail "60 秒内 /api/health 未就绪"
}

http_status() {
  curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:${HOST_PORT}$1"
}

echo "== 1. 启动容器并等待 /api/health =="
start_app
echo "   已就绪：http://127.0.0.1:${HOST_PORT}/api/health"

echo "== 2. 运行环境：curl / CA / 非 root =="
docker exec "$APP_CONTAINER" curl --version >/dev/null || fail "镜像内缺少 curl"
docker exec "$APP_CONTAINER" sh -c 'test -s /etc/ssl/certs/ca-certificates.crt' \
  || fail "镜像内缺少 CA 证书包"
APP_UID=$(docker exec "$APP_CONTAINER" id -u)
[ "$APP_UID" = "10001" ] || fail "进程不是以 uid 10001 运行，实际 uid=${APP_UID}"
if docker exec "$APP_CONTAINER" sh -c 'command -v node cargo rustc' >/dev/null 2>&1; then
  fail "运行镜像里出现了构建工具链"
fi

echo "== 3. 静态资源由程序自身托管（产物带内容哈希） =="
[ "$(http_status /)" = "200" ] || fail "GET / 不是 200"
page="$(curl -sS "http://127.0.0.1:${HOST_PORT}/")"
printf '%s' "$page" | grep -q 'id="root"' || fail "GET / 不是开单页面"
js_asset="$(printf '%s' "$page" | grep -oE 'main\.[0-9a-f]{12}\.js' | head -n 1)"
css_asset="$(printf '%s' "$page" | grep -oE 'main\.[0-9a-f]{12}\.css' | head -n 1)"
[ -n "$js_asset" ] || fail "GET / 页面里没有带内容哈希的 main.<hash>.js"
[ -n "$css_asset" ] || fail "GET / 页面里没有带内容哈希的 main.<hash>.css"
[ "$(http_status "/${js_asset}")" = "200" ] || fail "GET /${js_asset} 不是 200"
[ "$(http_status "/${css_asset}")" = "200" ] || fail "GET /${css_asset} 不是 200"
# 拿到的是入口页，必须每次回源；带哈希的产物才可长期缓存。
cache_header() {
  curl -sS -D - -o /dev/null "http://127.0.0.1:${HOST_PORT}$1" |
    tr -d '\r' | awk 'tolower($1) == "cache-control:" { print tolower($0); exit }'
}
case "$(cache_header /)" in
  *no-cache*) ;;
  *) fail "GET / 的 Cache-Control 应含 no-cache，实际：$(cache_header /)" ;;
esac
case "$(cache_header "/${js_asset}")" in
  *immutable*) ;;
  *) fail "GET /${js_asset} 的 Cache-Control 应含 immutable" ;;
esac
# 旧的无哈希入口不再提供：留着会让客户浏览器继续跑旧前端（Issue #6 的根因）。
[ "$(http_status /main.js)" = "404" ] || fail "GET /main.js 应返回 404（无哈希旧入口不该继续提供）"
[ "$(http_status /main.css)" = "404" ] || fail "GET /main.css 应返回 404（无哈希旧入口不该继续提供）"

echo "== 4. 鉴权与业务写入（隔离演示库，不接智邦） =="
[ "$(http_status /api/customers)" = "401" ] || fail "匿名 /api/customers 不是 401"
[ "$(http_status /api/manual)" = "401" ] || fail "匿名 /api/manual 不是 401"
[ "$(http_status /manual/topics.json)" = "403" ] || fail "私有手册索引不应直出"
docker exec "$APP_CONTAINER" sh -c 'test -s /app/web/private/manual/authz.json && test -s /app/web/private/manual/topics.json && test -s /app/web/private/manual/assets.json && test ! -e /app/web/dist/manual' \
  || fail "镜像缺少私有手册，或静态根仍有公开副本"

# 通过真实业务 API 写入一条可识别的开单草稿：鉴权、草稿归属和 SQLite 落盘都和线上同一条路径，
# 后续用它断言数据内容（而不只是数据库大小/健康检查）在重启和换容器后仍然保留。
SMOKE_MARKER="smoke-${SUFFIX}-$(date +%s)"
SMOKE_DRAFT_ID=$(printf '00000000-0000-4000-8000-%012d' $((RANDOM * 32768 + RANDOM)))
COOKIE_JAR="${WORK_DIR}/cookies.txt"

login() {
  local code
  : >"$COOKIE_JAR"
  code=$(curl -sS -o "${WORK_DIR}/login.json" -w '%{http_code}' -c "$COOKIE_JAR" \
    -H 'Content-Type: application/json' \
    -H "Origin: http://127.0.0.1:${HOST_PORT}" \
    --data '{"username":"admin","password":"demo-sales-admin"}' \
    "http://127.0.0.1:${HOST_PORT}/api/auth/login")
  [ "$code" = "200" ] || fail "管理员登录失败（HTTP ${code}）"
}

save_draft() {
  local code
  code=$(curl -sS -o "${WORK_DIR}/save.json" -w '%{http_code}' -b "$COOKIE_JAR" -c "$COOKIE_JAR" \
    -X PUT -H 'Content-Type: application/json' \
    -H "Origin: http://127.0.0.1:${HOST_PORT}" \
    --data "{\"revision\":null,\"draft\":{\"customer_name\":\"容器烟测客户 ${SMOKE_MARKER}\",\"address\":\"隔离测试地址\",\"remark\":\"${SMOKE_MARKER}\",\"items\":[]}}" \
    "http://127.0.0.1:${HOST_PORT}/api/order-drafts/${SMOKE_DRAFT_ID}")
  [ "$code" = "200" ] || fail "保存草稿失败（HTTP ${code}）：$(cat "${WORK_DIR}/save.json")"
}

assert_draft() {
  local stage=$1 code id
  id="$SMOKE_DRAFT_ID"
  # 故障对照：SMOKE_FAULT=draft-404 时故意读一个不存在的草稿，用来验证失败路径退出码。
  if [ "${SMOKE_FAULT:-}" = "draft-404" ]; then
    id="00000000-0000-4000-8000-ffffffffffff"
  fi
  login
  code=$(curl -sS -o "${WORK_DIR}/get.json" -w '%{http_code}' -b "$COOKIE_JAR" \
    "http://127.0.0.1:${HOST_PORT}/api/order-drafts/${id}")
  [ "$code" = "200" ] || fail "${stage}：读取草稿失败（HTTP ${code}）"
  grep -q "${SMOKE_MARKER}" "${WORK_DIR}/get.json" || {
    cat "${WORK_DIR}/get.json" >&2
    fail "${stage}：草稿内容丢失"
  }
  grep -q "${SMOKE_DRAFT_ID}" "${WORK_DIR}/get.json" || fail "${stage}：草稿 ID 与写入时不一致"
}

login
# 用真实会话读取当前裁剪目录；匿名不能借同一哈希 URL 读原图。
manual_code=$(curl -sS -o "${WORK_DIR}/manual.json" -w '%{http_code}' -b "$COOKIE_JAR" \
  "http://127.0.0.1:${HOST_PORT}/api/manual")
[ "$manual_code" = "200" ] || fail "镜像内手册不可用（HTTP ${manual_code}）"
manual_images=$(grep -oE '/manual/[a-z0-9-]+\.[0-9a-f]{12}\.png' "${WORK_DIR}/manual.json" || true)
manual_image=${manual_images%%$'\n'*}
[ -n "$manual_image" ] || fail "当前手册目录没有可核对的哈希图片"
[ "$(http_status "$manual_image")" = "403" ] || fail "匿名能读取手册原图"
manual_code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$COOKIE_JAR" \
  "http://127.0.0.1:${HOST_PORT}${manual_image}")
[ "$manual_code" = "200" ] || fail "登录后可见手册原图不可用"
case "$(cache_header "$manual_image")" in
  *private*no-store*) ;;
  *) fail "手册拒绝响应缺少 private,no-store" ;;
esac
save_draft
assert_draft "初始写入后"
echo "   已写入草稿 ${SMOKE_DRAFT_ID}，标记 ${SMOKE_MARKER}"

echo "== 5. 重启与同卷重建容器后业务数据保留 =="
docker exec "$APP_CONTAINER" sh -c 'test -s /data/sales.sqlite' || fail "/data 下没有数据库文件"
BEFORE=$(docker exec "$APP_CONTAINER" sh -c 'wc -c < /data/sales.sqlite')
docker restart "$APP_CONTAINER" >/dev/null
for i in $(seq 1 120); do
  resolve_port
  curl -fsS "http://127.0.0.1:${HOST_PORT}/api/health" >/dev/null 2>&1 && break
  [ "$i" = "120" ] && fail "重启后 60 秒内未恢复"
  sleep 0.5
done
AFTER=$(docker exec "$APP_CONTAINER" sh -c 'wc -c < /data/sales.sqlite')
[ -n "$BEFORE" ] && [ -n "$AFTER" ] || fail "读取数据库大小失败"
echo "   重启前后数据库字节数：${BEFORE} → ${AFTER}"
assert_draft "docker restart 后"

docker rm -f "$APP_CONTAINER" >/dev/null
start_app
assert_draft "同卷删除并重建容器后"
echo "   同一数据卷新建容器后草稿 ${SMOKE_DRAFT_ID} 内容与 ID 均保留"

echo "== 6. 缺少必需配置时拒绝启动 =="
set +e
# 启动顺序（src/main.rs:2162-2173）：先 Catalog::configure 校验智邦地址，再 Auth::configure 校验口令哈希，
# 所以只给 SALES_CATALOG=zhibang 就能稳定命中「智邦地址未配置」这条失败路径。
BROKEN_OUTPUT=$(docker run --rm --name "$BROKEN_CONTAINER" \
  -e SALES_CATALOG=zhibang \
  -v "${VOLUME}-broken:/data" \
  "$IMAGE" 2>&1)
BROKEN_RC=$?
set -e
[ "$BROKEN_RC" -ne 0 ] || fail "缺少 ZHIBANG_URL 时容器却启动成功"
printf '%s' "$BROKEN_OUTPUT" | grep -q '智邦地址未配置' \
  || { printf '%s\n' "$BROKEN_OUTPUT" >&2; fail "缺配置退出时没有给出明确原因"; }
echo "   退出码 ${BROKEN_RC}，原因：智邦地址未配置"

echo "== 7. 镜像内不含源码与秘密 =="
if docker run --rm --entrypoint sh "$IMAGE" -c 'test -e /app/src || test -e /app/Cargo.toml'; then
  fail "镜像里带上了源码"
fi
if docker run --rm --entrypoint sh "$IMAGE" -c 'env' | grep -Eq 'ZHIBANG_BRIDGE_TOKEN=./|SALES_ADMIN_PASSWORD_HASH=./'; then
  fail "镜像默认环境里带上了秘密类变量"
fi

echo "容器烟测通过：$IMAGE"
