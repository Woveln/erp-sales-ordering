#!/usr/bin/env bash
# 原生 linux/amd64 上的旧 Podman/libseccomp 兼容门禁。
# 覆核旧正式镜像负控（clone3=EPERM 时 pthread_create 失败）、ENOSYS 对照、
# 实际 errno，并在默认限制上叠加 clone3=EPERM 与 getrandom=ENOSYS 启动候选镜像，
# 验证 --help/--version、健康检查、运维命令、随机数、并发生成草稿与持久化。
# 用法：scripts/runtime-compat.sh <候选镜像>；可用 OLD_IMAGE 指定已加载的旧正式镜像。
# 该门禁要求原生 amd64 宿主与原生 amd64 容器引擎；模拟架构会吞掉 clone3 errno，直接判失败。
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/toolchain.env

candidate=${1:?用法: runtime-compat.sh <候选镜像>}
engine=${ENGINE:-docker}
old_image=${OLD_IMAGE:-ghcr.io/woveln/erp-sales-ordering@sha256:8409ae1761586611df343b6660ad49096de75712394f83df694d0d49d0f310d7}
old_image_id=sha256:a2b35079ab8b3f1ce309fc4f8299853b031463fea623108a69cc1a635c35e464
old_binary_sha=074aa7393db641009be55be0b8ce6b2938635be3b7315e28481d3bdc21791226
version=$(tr -d '[:space:]' < VERSION)

mkdir -p target
bash scripts/check-toolchain.sh >/dev/null

fail() {
  printf '\n运行时兼容门禁失败：%s\n' "$*" >&2
  exit 1
}

command -v "$engine" >/dev/null 2>&1 || fail "找不到容器引擎 $engine"
[ "$(uname -s)" = Linux ] || fail "必须在原生 Linux x86_64 上运行（当前 $(uname -s) $(uname -m)）"
[ "$(uname -m)" = x86_64 ] ||
  fail "必须在原生 linux/amd64 上运行（当前 $(uname -m)）；模拟层会吞掉 clone3 errno，不能作为通过依据"
engine_name=$(basename "$engine")
if [ "$engine_name" = "podman" ]; then
  daemon_arch=$("$engine" info --format '{{.Host.Arch}}')
  daemon_os=$("$engine" info --format '{{.Host.OS}}')
else
  daemon_arch=$("$engine" info --format '{{.Architecture}}')
  daemon_os=$("$engine" info --format '{{.OSType}}')
fi
case "$daemon_arch" in
  x86_64|amd64) ;;
  *) fail "容器引擎宿主架构为 $daemon_arch，不是原生 x86_64；模拟架构不得运行此门禁" ;;
esac
[ "$daemon_os" = "linux" ] ||
  fail "容器引擎宿主系统为 $daemon_os，不是原生 Linux"

if ! "$engine" image inspect "$candidate" >/dev/null 2>&1; then
  "$engine" pull "$candidate" >/dev/null ||
    fail "无法获取候选镜像 $candidate"
fi
if ! "$engine" image inspect "$old_image" >/dev/null 2>&1; then
  "$engine" pull "$old_image" >/dev/null ||
    fail "无法获取旧正式镜像 $old_image（负控不可跳过）"
fi

for label_image in "候选:$candidate" "旧正式:$old_image"; do
  label=${label_image%%:*}
  image=${label_image#*:}
  arch=$("$engine" image inspect -f '{{.Os}}/{{.Architecture}}' "$image")
  [ "$arch" = "linux/amd64" ] || fail "$label 镜像架构 $arch，不是 linux/amd64"
done

actual_old_id=$("$engine" image inspect -f '{{.Id}}' "$old_image")
[ "$actual_old_id" = "$old_image_id" ] ||
  fail "旧正式镜像配置 ID 不符：实际 $actual_old_id，期望 $old_image_id"
old_label_revision=$("$engine" image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$old_image")
old_label_version=$("$engine" image inspect -f '{{index .Config.Labels "org.opencontainers.image.version"}}' "$old_image")
[ "$old_label_revision" = "6e76a4b1dbe3bc0ecc9da696b89724d15e338444" ] ||
  fail "旧正式镜像 revision 标签不符：$old_label_revision"
[ "$old_label_version" = "1.0.23" ] || fail "旧正式镜像 version 标签不符：$old_label_version"
old_inside_sha=$("$engine" run --rm --network none --user 0:0 --entrypoint sha256sum "$old_image" /usr/local/bin/sales-ordering | awk 'NR == 1 {print $1}')
[ "$old_inside_sha" = "$old_binary_sha" ] ||
  fail "旧正式镜像内置程序 SHA-256 不符：实际 $old_inside_sha，期望 $old_binary_sha"

candidate_id=$("$engine" image inspect -f '{{.Id}}' "$candidate")
candidate_binary_sha=$("$engine" run --rm --network none --user 0:0 --entrypoint sha256sum "$candidate" /usr/local/bin/sales-ordering | awk 'NR == 1 {print $1}')
if [ -f target/sales-go.sha256 ]; then
  expected_binary_sha=$(awk 'NR == 1 {print $1}' target/sales-go.sha256)
  [ "$candidate_binary_sha" = "$expected_binary_sha" ] ||
    fail "候选镜像内程序 SHA-256 与 target/sales-go.sha256 不符"
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/sales-runtime-compat.XXXXXX")
chmod 0755 "$work"
name="sales-runtime-$$-$RANDOM"
volume="sales-runtime-vol-$$-$RANDOM"
cleanup() {
  "$engine" rm -f "$name" >/dev/null 2>&1 || true
  "$engine" volume rm "$volume" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# 以 Docker 官方默认拒绝型白名单为基线，只把 clone3 的 errno 从 38 改为 1；
# oldkernel 再显式模拟旧内核不存在 getrandom 时返回 ENOSYS。绝不放宽白名单。
node scripts/make-seccomp-profile.mjs scripts/docker-default-seccomp.json \
  "$work/eperm.json" 1
node scripts/make-seccomp-profile.mjs scripts/docker-default-seccomp.json \
  "$work/enosys.json" 38
node scripts/make-seccomp-profile.mjs scripts/docker-default-seccomp.json \
  "$work/oldkernel.json" 1 getrandom-enosys
echo "[profile] 官方默认 seccomp 基线摘要与拒绝策略已校验，仅注入 clone3/getrandom errno"

probe="$work/syscall-probe"
if command -v musl-gcc >/dev/null 2>&1; then
  musl-gcc -O2 -static -o "$probe" scripts/syscall_probe.c
elif command -v gcc >/dev/null 2>&1; then
  gcc -O2 -static -o "$probe" scripts/syscall_probe.c
else
  fail "缺少 C 编译器，无法构建 syscall 实际 errno 探针"
fi

run_probe() {
  local profile=$1 syscall=$2
  "$engine" run --rm --network none --user 0:0 \
    --cap-drop=ALL --security-opt no-new-privileges:true --read-only \
    --security-opt "seccomp=$work/$profile" \
    -v "$probe:/probe:ro" --entrypoint /probe "$candidate" "$syscall"
}

set +e
probe_out=$(run_probe eperm.json clone3 2>&1); probe_rc=$?
set -e
[ "$probe_rc" -eq 1 ] && grep -Fq 'clone3 errno=1' <<<"$probe_out" ||
  fail "clone3=EPERM 过滤未生效（exit=$probe_rc，输出：$probe_out）"
set +e
probe_out=$(run_probe enosys.json clone3 2>&1); probe_rc=$?
set -e
[ "$probe_rc" -eq 38 ] && grep -Fq 'clone3 errno=38' <<<"$probe_out" ||
  fail "clone3=ENOSYS 对照过滤未生效（exit=$probe_rc，输出：$probe_out）"
set +e
probe_out=$(run_probe oldkernel.json getrandom 2>&1); probe_rc=$?
set -e
[ "$probe_rc" -eq 38 ] && grep -Fq 'getrandom errno=38' <<<"$probe_out" ||
  fail "getrandom=ENOSYS 过滤未生效（exit=$probe_rc，输出：$probe_out）"
echo "[probe] clone3 EPERM 实际 errno=1；ENOSYS 实际 errno=38；getrandom ENOSYS 实际 errno=38"

set +e
old_default_out=$("$engine" run --rm --network none --cap-drop=ALL \
  --security-opt no-new-privileges:true --read-only "$old_image" --help 2>&1); old_default_rc=$?
candidate_default_out=$("$engine" run --rm --network none --cap-drop=ALL \
  --security-opt no-new-privileges:true --read-only "$candidate" --help 2>&1); candidate_default_rc=$?
set -e
[ "$old_default_rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$old_default_out" ||
  fail "旧正式镜像在默认限制下 --help 失败（exit=$old_default_rc）：$old_default_out"
[ "$candidate_default_rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$candidate_default_out" ||
  fail "候选镜像在默认限制下 --help 失败（exit=$candidate_default_rc）：$candidate_default_out"
echo "[baseline] 旧正式与候选在 Docker 默认 seccomp 限制下 --help 均为 exit=0"

set +e
old_out=$("$engine" run --rm --network none --cap-drop=ALL \
  --security-opt no-new-privileges:true --read-only --security-opt "seccomp=$work/eperm.json" \
  "$old_image" --help 2>&1); old_rc=$?
set -e
if [ "$old_rc" -eq 0 ] || ! grep -Fq 'pthread_create failed' <<<"$old_out" || ! grep -Fq 'Operation not permitted' <<<"$old_out"; then
  fail "旧正式摘要负控未复现（exit=$old_rc）。过滤未生效或镜像不是目标 v1.0.23。输出：$old_out"
fi
echo "[negative-control] 旧 v1.0.23 在 clone3=EPERM 下复现 Go cgo pthread_create EPERM（exit=$old_rc）"

set +e
old_enosys_out=$("$engine" run --rm --network none --cap-drop=ALL \
  --security-opt no-new-privileges:true --read-only --security-opt "seccomp=$work/enosys.json" \
  "$old_image" --help 2>&1); old_enosys_rc=$?
set -e
[ "$old_enosys_rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$old_enosys_out" ||
  fail "旧正式镜像 ENOSYS 对照失败（exit=$old_enosys_rc）：$old_enosys_out"
echo "[control] 旧 v1.0.23 在 clone3=ENOSYS 下 glibc 回退 clone 成功（exit=0）"

set +e
cand_out=$("$engine" run --rm --network none --cap-drop=ALL \
  --security-opt no-new-privileges:true --read-only --security-opt "seccomp=$work/eperm.json" \
  "$candidate" --help 2>&1); cand_rc=$?
set -e
[ "$cand_rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$cand_out" ||
  fail "候选镜像在 clone3=EPERM 下 --help 失败（exit=$cand_rc）：$cand_out"
cand_version=$("$engine" run --rm --network none --cap-drop=ALL \
  --security-opt no-new-privileges:true --read-only --security-opt "seccomp=$work/eperm.json" \
  "$candidate" --version)
[ "$cand_version" = "$version" ] || fail "候选镜像在 clone3=EPERM 下 --version 为 $cand_version，期望 $version"
echo "[candidate] 候选镜像在 clone3=EPERM 下 --help 与 --version 正常"

"$engine" volume create "$volume" >/dev/null
"$engine" run -d --name "$name" --network none \
  --cap-drop=ALL --read-only --tmpfs /tmp:rw,nosuid,nodev,size=16m \
  --security-opt no-new-privileges:true \
  --security-opt "seccomp=$work/oldkernel.json" \
  -e SALES_CATALOG=demo -e SALES_PORT=3000 -e TZ=Asia/Shanghai \
  -v "$volume:/data" "$candidate" >/dev/null

for attempt in $(seq 1 120); do
  if "$engine" exec "$name" curl -fsS http://127.0.0.1:3000/api/health >/dev/null 2>&1; then
    break
  fi
  if [ "$("$engine" inspect -f '{{.State.Running}}' "$name" 2>/dev/null)" != "true" ]; then
    "$engine" logs "$name" >&2 || true
    fail "候选容器在健康检查前退出（受限启动失败）"
  fi
  [ "$attempt" -eq 120 ] && fail "60 秒内 /api/health 未就绪"
  sleep 0.5
done

[ "$("$engine" exec "$name" id -u)" = "10001" ] || fail "进程不是 uid 10001"
"$engine" exec "$name" sh -ec 'test "$(date +%z)" = +0800' || fail "TZ=Asia/Shanghai 未得到 +0800"
"$engine" exec "$name" sh -ec 'test -s /etc/ssl/certs/ca-certificates.crt && curl --version >/dev/null && test -s /app/web/dist/index.html && test -s /app/web/private/manual/authz.json && test -d /app/web/private/manual' ||
  fail "运维命令、CA、静态资源或受控手册检查失败"

hc_kind=$("$engine" image inspect -f '{{index .Config.Healthcheck.Test 0}}' "$candidate")
hc_cmd=$("$engine" image inspect -f '{{index .Config.Healthcheck.Test 1}}' "$candidate")
[ "$hc_kind" = "CMD-SHELL" ] && [ -n "$hc_cmd" ] || fail "镜像缺少真实 HEALTHCHECK 命令"
"$engine" exec "$name" sh -c "$hc_cmd" || fail "真实 HEALTHCHECK 命令在受限容器内失败"
"$engine" exec "$name" curl -fsS http://127.0.0.1:3000/ | grep -q 'id="root"' || fail "登录页静态资源不可用"
[ "$("$engine" exec "$name" curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:3000/api/customers)" = 401 ] ||
  fail "匿名 /api/customers 不是 401"
[ "$("$engine" exec "$name" curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:3000/api/manual)" = 401 ] ||
  fail "匿名 /api/manual 不是 401"
echo "[candidate] getrandom=ENOSYS + clone3=EPERM 下健康、HEALTHCHECK、静态页、匿名 401 与运维命令正常"

hash1=$(printf 'runtime-compat-password\n' | "$engine" exec -i "$name" /usr/local/bin/sales-ordering hash-admin-password)
hash2=$(printf 'runtime-compat-password\n' | "$engine" exec -i "$name" /usr/local/bin/sales-ordering hash-admin-password)
[[ "$hash1" == \$argon2id\$* && "$hash2" == \$argon2id\$* && "$hash1" != "$hash2" ]] ||
  fail "getrandom=ENOSYS 下 Argon2id 随机盐生成异常"
echo "[candidate] getrandom=ENOSYS 下 hash-admin-password 随机盐正常"

cat >"$work/concurrent.sh" <<'SH'
#!/bin/sh
set -eu
umask 077
work=$(mktemp -d /tmp/sales-concurrent.XXXXXX) || exit 1
trap 'rm -rf "$work"' 0
pids=""
i=1
while [ "$i" -le 12 ]; do
  (
    id=$(printf '00000000-0000-4000-8000-%012d' "$i")
    headers="$work/headers$i"
    code=$(curl -sS --max-time 20 -o "$work/login$i" -D "$headers" -w '%{http_code}' \
      -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' \
      --data '{"username":"admin","password":"demo-sales-admin"}' \
      http://127.0.0.1:3000/api/auth/login) || exit 1
    [ "$code" = 200 ] || { echo "login $i HTTP $code" >&2; exit 1; }
    token=$(tr -d '\r' < "$headers" |
      sed -n 's/^[Ss]et-[Cc]ookie: sales_session=\([^;]*\).*/\1/p' | tail -n 1)
    printf '%s\n' "$token" |
      grep -Eq '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$' ||
      { echo "login $i missing valid sales_session cookie" >&2; exit 1; }
    printf '%s\n' "$token" >"$work/token$i"
    printf 'Set-Cookie: sales_session=%s\n' "$token" >"$work/cookie$i"
    code=$(curl -sS --max-time 20 -o "$work/save$i" -w '%{http_code}' -b "$work/cookie$i" \
      -X PUT -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' \
      --data "{\"revision\":null,\"draft\":{\"customer_name\":\"runtime-$i\",\"address\":\"\",\"remark\":\"runtime-concurrency-$i\",\"items\":[]}}" \
      "http://127.0.0.1:3000/api/order-drafts/$id") || exit 1
    [ "$code" = 200 ] || { echo "save $i HTTP $code" >&2; exit 1; }
    code=$(curl -sS --max-time 20 -o "$work/get$i" -w '%{http_code}' -b "$work/cookie$i" \
      "http://127.0.0.1:3000/api/order-drafts/$id") || exit 1
    [ "$code" = 200 ] || { echo "get $i HTTP $code" >&2; exit 1; }
    grep -q "runtime-concurrency-$i" "$work/get$i" || { echo "draft $i content missing" >&2; exit 1; }
  ) &
  pids="$pids $!"
  i=$((i + 1))
done
rc=0
for pid in $pids; do wait "$pid" || rc=1; done
[ "$rc" = 0 ] || exit "$rc"
total=$(cat "$work"/token* | wc -l | tr -d ' ')
unique=$(cat "$work"/token* | sort -u | wc -l | tr -d ' ')
[ "$total" = 12 ] && [ "$unique" = 12 ] ||
  { echo "concurrent session tokens invalid or duplicated: total=$total unique=$unique" >&2; exit 1; }
curl -sS --max-time 20 -b "$work/cookie1" http://127.0.0.1:3000/api/order-drafts >"$work/list"
count=$(grep -o '"item_count"' "$work/list" | wc -l | tr -d ' ')
[ "$count" = 12 ] || { echo "draft list count=$count" >&2; exit 1; }
n=1
while [ "$n" -le 12 ]; do
  hits=$(grep -Fo "\"customer_name\":\"runtime-$n\"" "$work/list" | wc -l | tr -d ' ')
  [ "$hits" = 1 ] || { echo "draft list runtime-$n hits=$hits" >&2; exit 1; }
  n=$((n + 1))
done
SH
"$engine" exec -i "$name" sh -s <"$work/concurrent.sh" || fail "受限容器并发登录/SQLite 草稿读写失败"
"$engine" exec "$name" test -s /data/sales.sqlite || fail "受限容器未写入 SQLite 数据库"
[ "$("$engine" inspect -f '{{.State.Running}}' "$name")" = "true" ] || fail "并发后容器已退出"
echo "[candidate] 12 路并发互异登录会话、SQLite 草稿精确集合写入与读取通过"

"$engine" restart "$name" >/dev/null
for attempt in $(seq 1 120); do
  if "$engine" exec "$name" curl -fsS http://127.0.0.1:3000/api/health >/dev/null 2>&1; then
    break
  fi
  if [ "$("$engine" inspect -f '{{.State.Running}}' "$name" 2>/dev/null)" != "true" ]; then
    "$engine" logs "$name" >&2 || true
    fail "受限候选重启后提前退出"
  fi
  [ "$attempt" -eq 120 ] && fail "受限候选重启后 60 秒内未恢复"
  sleep 0.5
done
cat >"$work/persisted.sh" <<'SH'
#!/bin/sh
set -eu
umask 077
work=$(mktemp -d /tmp/sales-persisted.XXXXXX)
trap 'rm -rf "$work"' 0
code=$(curl -sS --max-time 20 -o "$work/login" -D "$work/headers" -w '%{http_code}' \
  -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' \
  --data '{"username":"admin","password":"demo-sales-admin"}' \
  http://127.0.0.1:3000/api/auth/login)
[ "$code" = 200 ] || { echo "restart login HTTP $code" >&2; exit 1; }
token=$(tr -d '\r' < "$work/headers" |
  sed -n 's/^[Ss]et-[Cc]ookie: sales_session=\([^;]*\).*/\1/p' | tail -n 1)
printf '%s\n' "$token" |
  grep -Eq '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$' ||
  { echo "restart login missing valid sales_session cookie" >&2; exit 1; }
printf 'Set-Cookie: sales_session=%s\n' "$token" >"$work/cookie"
curl -sS --max-time 20 -b "$work/cookie" http://127.0.0.1:3000/api/order-drafts >"$work/list"
count=$(grep -o '"item_count"' "$work/list" | wc -l | tr -d ' ')
[ "$count" = 12 ] || { echo "restart draft list count=$count" >&2; exit 1; }
n=1
while [ "$n" -le 12 ]; do
  hits=$(grep -Fo "\"customer_name\":\"runtime-$n\"" "$work/list" | wc -l | tr -d ' ')
  [ "$hits" = 1 ] || { echo "restart draft list runtime-$n hits=$hits" >&2; exit 1; }
  n=$((n + 1))
done
SH
"$engine" exec -i "$name" sh -s <"$work/persisted.sh" ||
  fail "受限候选重启后登录或 12 份 SQLite 草稿读取失败"
echo "[candidate] 受限配置重启后重新登录，12 份草稿仍在"

printf 'RUNTIME-COMPAT-OK candidate=%s candidate_id=%s candidate_binary_sha256=%s old=%s old_id=%s old_binary_sha256=%s\n' \
  "$candidate" "$candidate_id" "$candidate_binary_sha" "$old_image" "$actual_old_id" "$old_inside_sha"
