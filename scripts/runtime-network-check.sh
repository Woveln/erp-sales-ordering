#!/usr/bin/env bash
# 用真实候选镜像验证 netgo DNS、HTTPS CA/主机名校验与北京时间：
# - 短名 + 搜索域、FQDN、/etc/hosts、IP、NXDOMAIN、DNS 超时；
# - 私有 CA 挂载后正确证书通过、未知 CA 拒绝、错误主机名拒绝；
# - TZ=Asia/Shanghai 为 +0800，候选写入的 SQLite 时间为 +08:00；
# - 会话令牌与草稿修订随机数不同。
# 用法：scripts/runtime-network-check.sh <候选镜像>
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/toolchain.env

candidate=${1:?用法: runtime-network-check.sh <候选镜像>}
engine=${ENGINE:-docker}
version=$(tr -d '[:space:]' < VERSION)

mkdir -p target
bash scripts/check-toolchain.sh

fail() {
  printf '\n网络/时区核验失败：%s\n' "$*" >&2
  exit 1
}

command -v "$engine" >/dev/null 2>&1 || fail "找不到容器引擎 $engine"
command -v go >/dev/null 2>&1 || fail "缺少 Go 工具链"
command -v musl-gcc >/dev/null 2>&1 || fail "缺少 musl-gcc，无法构建隔离模拟器"
if ! "$engine" image inspect "$candidate" >/dev/null 2>&1; then
  "$engine" pull "$candidate" >/dev/null || fail "无法获取候选镜像 $candidate"
fi
arch=$("$engine" image inspect -f '{{.Os}}/{{.Architecture}}' "$candidate")
[ "$arch" = linux/amd64 ] || fail "候选镜像架构 $arch，不是 linux/amd64"

mkdir -p target
work=$(mktemp -d "$PWD/target/runtime-network.XXXXXX")
chmod 0755 "$work"
helper_name="sales-net-helper-$$-$RANDOM"
candidate_name="sales-net-cand-$$-$RANDOM"
volume="sales-net-vol-$$-$RANDOM"
cleanup() {
  "$engine" rm -f "$candidate_name" "$helper_name" >/dev/null 2>&1 || true
  "$engine" volume rm "$volume" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc GOTOOLCHAIN=local \
  go build -mod=readonly -trimpath -tags netgo \
  -ldflags "-linkmode external -extldflags -static" \
  -o "$work/runtime-mock" ./internal/runtimemock
chmod 0755 "$work/runtime-mock"

printf 'net-test-password\n' >"$work/admin-pass"
chmod 0644 "$work/admin-pass"
cat >"$work/resolv.conf" <<'EOF'
search test.local
nameserver 127.0.0.1
options timeout:1 attempts:1
EOF
cat >"$work/hosts" <<'EOF'
127.0.0.1 localhost hostbridge
::1 localhost ip6-localhost ip6-loopback
EOF
chmod 0644 "$work/resolv.conf" "$work/hosts"

"$engine" run -d --name "$helper_name" --network none --user 0:0 \
  -v "$work:/check" --entrypoint /check/runtime-mock "$candidate" \
  -dir /check -ready /check/ready \
  -dns-addr 127.0.0.1:53 -dns-log /check/dns.log \
  -tls-valid 127.0.0.1:8443 -tls-wrong 127.0.0.1:8444 -tls-unknown 127.0.0.1:8445 >/dev/null

for attempt in $(seq 1 100); do
  [ -f "$work/ready" ] && break
  if [ "$("$engine" inspect -f '{{.State.Running}}' "$helper_name" 2>/dev/null)" != "true" ]; then
    "$engine" logs "$helper_name" >&2 || true
    fail "本地 DNS/HTTPS 模拟器提前退出"
  fi
  [ "$attempt" -eq 100 ] && fail "本地 DNS/HTTPS 模拟器未就绪"
  sleep 0.1
done

"$engine" run --rm --entrypoint cat "$candidate" /etc/ssl/certs/ca-certificates.crt >"$work/ca-bundle.crt"
cat "$work/ca.pem" >>"$work/ca-bundle.crt"

"$engine" volume create "$volume" >/dev/null
"$engine" run -d --name "$candidate_name" --network "container:$helper_name" \
  --cap-drop=ALL --read-only --tmpfs /tmp:rw,nosuid,nodev,size=16m \
  --security-opt no-new-privileges:true \
  -v "$work/resolv.conf:/etc/resolv.conf:ro" \
  -v "$work/hosts:/etc/hosts:ro" \
  -v "$work/ca-bundle.crt:/etc/ssl/certs/ca-certificates.crt:ro" \
  -v "$work/admin-pass:/check/admin-pass:ro" \
  -v "$volume:/data" \
  -e TZ=Asia/Shanghai -e ZHIBANG_URL=https://bridge:8443 \
  -e ZHIBANG_BRIDGE_TOKEN=mock-bridge-token \
  "$candidate" --mode zhibang --port 3088 --bind 127.0.0.1 --db-path /data/sales.sqlite \
  --insecure-http --admin-password-file /check/admin-pass >/dev/null

for attempt in $(seq 1 120); do
  if "$engine" exec "$candidate_name" curl -fsS http://127.0.0.1:3088/api/health >/dev/null 2>&1; then
    break
  fi
  if [ "$("$engine" inspect -f '{{.State.Running}}' "$candidate_name" 2>/dev/null)" != "true" ]; then
    "$engine" logs "$candidate_name" >&2 || true
    fail "候选容器在自定义 DNS/TLS 环境中提前退出"
  fi
  [ "$attempt" -eq 120 ] && fail "候选容器 60 秒内未就绪"
  sleep 0.5
done

cat >"$work/check.sh" <<'SH'
#!/bin/sh
set -eu
base=http://127.0.0.1:3088
jar=/tmp/network-check-cookies
body=/tmp/network-check-body
[ "$(date +%z)" = +0800 ] || { echo "TZ 不是 +0800: $(date +%z)" >&2; exit 1; }
login_code=$(curl -sS --max-time 15 -o /tmp/login-body -w '%{http_code}' -D /tmp/login-head -c "$jar" \
  -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3088' \
  --data '{"username":"admin","password":"net-test-password"}' "$base/api/auth/login")
[ "$login_code" = 200 ] || { echo "管理员登录失败：$login_code $(cat /tmp/login-body)" >&2; exit 1; }

probe() {
  label=$1 url=$2 want=$3
  code=$(curl -sS --max-time 20 -o "$body" -w '%{http_code}' -b "$jar" \
    -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3088' \
    --data "{\"url\":\"$url\"}" "$base/api/admin/zhibang-settings/test")
  [ "$code" = "$want" ] || { echo "$label 期望 HTTP $want，实际 $code：$(cat "$body")" >&2; exit 1; }
  echo "PROBE OK $label HTTP $code"
}
probe short-search https://bridge:8443 200
probe fqdn         https://bridge.test.local:8443 200
probe hosts        https://hostbridge:8443 200
probe ip-literal   https://127.0.0.1:8443 200
probe nxdomain     https://missing.test.local:8443 502
start=$(date +%s)
probe timeout      https://timeout.test.local:8443 502
elapsed=$(( $(date +%s) - start ))
[ "$elapsed" -ge 1 ] || { echo "DNS 超时请求未等待解析超时（${elapsed}s）" >&2; exit 1; }
echo "PROBE OK timeout elapsed=${elapsed}s"
probe unknown-ca   https://bridge.test.local:8445 502
probe wrong-host   https://bridge.test.local:8444 502

token1=$(curl -sS --max-time 15 -D - -o /dev/null -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3088' \
  --data '{"username":"admin","password":"net-test-password"}' "$base/api/auth/login" | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: sales_session=\([^;]*\).*/\1/p')
token2=$(curl -sS --max-time 15 -D - -o /dev/null -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3088' \
  --data '{"username":"admin","password":"net-test-password"}' "$base/api/auth/login" | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: sales_session=\([^;]*\).*/\1/p')
[ -n "$token1" ] && [ -n "$token2" ] && [ "$token1" != "$token2" ] || { echo "会话令牌随机数异常" >&2; exit 1; }

save_draft() {
  id=$1
  code=$(curl -sS --max-time 15 -o "$body" -w '%{http_code}' -b "$jar" -c "$jar" \
    -X PUT -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3088' \
    --data "{\"revision\":null,\"draft\":{\"customer_name\":\"$id\",\"address\":\"\",\"remark\":\"tz-check\",\"items\":[]}}" \
    "$base/api/order-drafts/$id")
  [ "$code" = 200 ] || { echo "保存草稿失败：$code $(cat "$body")" >&2; exit 1; }
}
save_draft 00000000-0000-4000-8000-000000000001
stamp1=$(sed -n 's/.*"updated_at":"\([^"]*\)".*/\1/p' "$body")
rev1=$(sed -n 's/.*"revision":"\([^"]*\)".*/\1/p' "$body")
save_draft 00000000-0000-4000-8000-000000000002
stamp2=$(sed -n 's/.*"updated_at":"\([^"]*\)".*/\1/p' "$body")
rev2=$(sed -n 's/.*"revision":"\([^"]*\)".*/\1/p' "$body")
today=$(date +%F)
case "$stamp1" in *+08:00) ;; *) echo "草稿时间不是 +08:00：$stamp1" >&2; exit 1 ;; esac
[ "${stamp1%%T*}" = "$today" ] || { echo "草稿日期与北京时间不一致：$stamp1 vs $today" >&2; exit 1; }
[ -n "$rev1" ] && [ -n "$rev2" ] && [ "$rev1" != "$rev2" ] || { echo "草稿修订随机数异常" >&2; exit 1; }
echo "PROBE OK token-and-draft-randomness stamp=$stamp1"
SH
"$engine" exec -i "$candidate_name" sh -s <"$work/check.sh"

dns_log="$work/dns.log"
[ -s "$dns_log" ] || fail "没有记录到 DNS 查询"
grep -qx 'bridge.test.local. 1' "$dns_log" || { cat "$dns_log" >&2; fail "短名/搜索域或 FQDN 未解析到 bridge.test.local."; }
grep -qx 'missing.test.local. 1' "$dns_log" || fail "NXDOMAIN 查询未到达 DNS"
grep -qx 'timeout.test.local. 1' "$dns_log" || fail "超时查询未到达 DNS"
if grep -q '^bridge\. ' "$dns_log"; then
  cat "$dns_log" >&2
  fail "短名未使用搜索域，直接查询了 bridge."
fi
if grep -q 'hostbridge' "$dns_log"; then
  cat "$dns_log" >&2
  fail "/etc/hosts 条目 hostbridge 不应再查询 DNS"
fi
[ "$(grep -c '^bridge\.test\.local\. 1$' "$dns_log")" -ge 2 ] ||
  fail "短名与 FQDN 应各触发 bridge.test.local. 解析"
echo "[network] DNS 短名+搜索域、FQDN、hosts、IP、NXDOMAIN、超时实际行为通过"
echo "[network] HTTPS 私有 CA 挂载成功，未知 CA 与错误主机均被拒绝；TZ=Asia/Shanghai 与 SQLite 时间为 +08:00"
