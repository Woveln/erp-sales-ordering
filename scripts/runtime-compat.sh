#!/usr/bin/env bash
# 原生 linux/amd64 上的旧 Podman/libseccomp 兼容门禁。
# 覆核旧正式镜像负控（clone3=EPERM 时 pthread_create 失败）、ENOSYS 对照、
# 实际 errno，并在官方默认拒绝型白名单上仅注入 errno，验证候选镜像在
# clone3=EPERM 与 getrandom=ENOSYS 组合限制下的 CLI、健康、运维命令、
# 并发草稿写入与重启后逐份详情读取。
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

command -v node >/dev/null 2>&1 || fail "缺少 node，无法生成 seccomp 配置并校验响应"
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
  *) fail "容器引擎宿主架构为 ${daemon_arch}，不是原生 x86_64；模拟架构不得运行此门禁" ;;
esac
[ "$daemon_os" = "linux" ] ||
  fail "容器引擎宿主系统为 ${daemon_os}，不是原生 Linux"

if ! "$engine" image inspect "$candidate" >/dev/null 2>&1; then
  "$engine" pull "$candidate" >/dev/null ||
    fail "无法获取候选镜像 $candidate"
fi
if ! "$engine" image inspect "$old_image" >/dev/null 2>&1; then
  "$engine" pull "$old_image" >/dev/null ||
    fail "无法获取旧正式镜像 ${old_image}（负控不可跳过）"
fi

for label_image in "候选:$candidate" "旧正式:$old_image"; do
  label=${label_image%%:*}
  image=${label_image#*:}
  arch=$("$engine" image inspect -f '{{.Os}}/{{.Architecture}}' "$image")
  [ "$arch" = "linux/amd64" ] || fail "$label 镜像架构 ${arch}，不是 linux/amd64"
done

candidate_id=$("$engine" image inspect -f '{{.Id}}' "$candidate")
[[ "$candidate_id" == sha256:* ]] || fail "候选镜像配置 ID 无效：$candidate_id"
candidate_binary_sha=$("$engine" run --rm --network none --user 0:0 \
  --entrypoint sha256sum "$candidate_id" /usr/local/bin/sales-ordering | awk 'NR == 1 {print $1}')

for artifact in target/sales-go.sha256 target/verified-provenance.txt \
  target/verified.tar.sha256 target/verified.tar; do
  [ -f "$artifact" ] || fail "缺少与候选同一制品的 $artifact"
done
expected_binary_sha=$(awk 'NR == 1 {print $1}' target/sales-go.sha256)
[ -n "$expected_binary_sha" ] || fail "target/sales-go.sha256 为空"
[ "$candidate_binary_sha" = "$expected_binary_sha" ] ||
  fail "候选镜像内程序 SHA-256 与 target/sales-go.sha256 不符"

provenance=target/verified-provenance.txt
provenance_value() {
  sed -n "s/^$1=//p" "$provenance" | head -n 1
}
archive_sha=$(awk 'NR == 1 {print $1}' target/verified.tar.sha256)
[ -n "$archive_sha" ] || fail "target/verified.tar.sha256 为空"
actual_archive_sha=$(node --input-type=module -e \
  'import { createHash } from "node:crypto"; import { readFileSync } from "node:fs"; process.stdout.write(createHash("sha256").update(readFileSync(process.argv[1])).digest("hex"))' \
  "$PWD/target/verified.tar")
[ "$actual_archive_sha" = "$archive_sha" ] ||
  fail "target/verified.tar 的 SHA-256 与 target/verified.tar.sha256 不符"
[ "$(provenance_value archive_sha256)" = "$archive_sha" ] ||
  fail "归档 provenance 的 archive_sha256 与 target/verified.tar.sha256 不符"
[ "$(provenance_value image_id)" = "$candidate_id" ] ||
  fail "归档 provenance 的 image_id 与候选镜像配置 ID 不符"
[ "$(provenance_value binary_sha256)" = "$candidate_binary_sha" ] ||
  fail "归档 provenance 的 binary_sha256 与候选镜像内程序 SHA-256 不符"
[ "$(provenance_value version)" = "$version" ] ||
  fail "归档 provenance 的 version 与 VERSION 不符"
[ "$(provenance_value platform)" = "linux/amd64" ] ||
  fail "归档 provenance 的 platform 不是 linux/amd64"

actual_old_id=$("$engine" image inspect -f '{{.Id}}' "$old_image")
[ "$actual_old_id" = "$old_image_id" ] ||
  fail "旧正式镜像配置 ID 不符：实际 ${actual_old_id}，期望 $old_image_id"
old_label_revision=$("$engine" image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$old_image")
old_label_version=$("$engine" image inspect -f '{{index .Config.Labels "org.opencontainers.image.version"}}' "$old_image")
[ "$old_label_revision" = "6e76a4b1dbe3bc0ecc9da696b89724d15e338444" ] ||
  fail "旧正式镜像 revision 标签不符：$old_label_revision"
[ "$old_label_version" = "1.0.23" ] || fail "旧正式镜像 version 标签不符：$old_label_version"
old_inside_sha=$("$engine" run --rm --network none --user 0:0 --entrypoint sha256sum "$old_image_id" /usr/local/bin/sales-ordering | awk 'NR == 1 {print $1}')
[ "$old_inside_sha" = "$old_binary_sha" ] ||
  fail "旧正式镜像内置程序 SHA-256 不符：实际 ${old_inside_sha}，期望 $old_binary_sha"
echo "[provenance] candidate_id=$candidate_id binary_sha256=$candidate_binary_sha archive_sha256=$archive_sha old_id=$actual_old_id old_binary_sha256=$old_inside_sha"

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
echo "[profile] 官方默认 seccomp 基线摘要与拒绝策略已校验，仅注入 clone3=1/38 与 getrandom=38 errno"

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
    -v "$probe:/probe:ro" --entrypoint /probe "$candidate_id" "$syscall"
}

expect_probe() {
  local profile=$1 syscall=$2 expected=$3 out rc
  set +e
  out=$(run_probe "$profile" "$syscall" 2>&1)
  rc=$?
  set -e
  if [ "$rc" -ne "$expected" ]; then
    fail "探针 $profile $syscall 退出码为 ${rc}，期望 ${expected}（输出：${out}）"
  fi
  if ! grep -Eq "^${syscall} errno=${expected}([^0-9]|$)" <<<"$out"; then
    fail "探针 $profile $syscall 未报告完整 errno=${expected}（输出：${out}）"
  fi
  printf '[probe] profile=%s syscall=%s errno=%s\n' "$profile" "$syscall" "$expected"
}

expect_probe eperm.json clone3 1
expect_probe enosys.json clone3 38
expect_probe oldkernel.json clone3 1
expect_probe oldkernel.json getrandom 38

run_cli() {
  local image=$1 profile=$2
  shift 2
  if [ "$profile" = default ]; then
    "$engine" run --rm --network none --cap-drop=ALL \
      --security-opt no-new-privileges:true --read-only "$image" "$@"
  else
    "$engine" run --rm --network none --cap-drop=ALL \
      --security-opt no-new-privileges:true --read-only \
      --security-opt "seccomp=$work/$profile" "$image" "$@"
  fi
}

set +e
old_default_out=$(run_cli "$old_image_id" default --help 2>&1)
old_default_rc=$?
candidate_default_out=$(run_cli "$candidate_id" default --help 2>&1)
candidate_default_rc=$?
set -e
[ "$old_default_rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$old_default_out" ||
  fail "旧正式镜像在默认限制下 --help 失败（exit=${old_default_rc}）：${old_default_out}"
[ "$candidate_default_rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$candidate_default_out" ||
  fail "候选镜像在默认限制下 --help 失败（exit=${candidate_default_rc}）：${candidate_default_out}"
echo "[baseline] 旧正式与候选在 Docker 默认 seccomp 限制下 --help 均为 exit=0"

set +e
old_out=$(run_cli "$old_image_id" eperm.json --help 2>&1)
old_rc=$?
set -e
if [ "$old_rc" -eq 0 ] || ! grep -Fq 'pthread_create failed' <<<"$old_out" || ! grep -Fq 'Operation not permitted' <<<"$old_out"; then
  fail "旧正式摘要负控未复现（exit=${old_rc}）。过滤未生效或镜像不是目标 v1.0.23。输出：${old_out}"
fi
echo "[negative-control] 旧 v1.0.23 在 clone3=EPERM 下复现 Go cgo pthread_create EPERM（exit=${old_rc}）"

set +e
old_enosys_out=$(run_cli "$old_image_id" enosys.json --help 2>&1)
old_enosys_rc=$?
set -e
[ "$old_enosys_rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$old_enosys_out" ||
  fail "旧正式镜像 ENOSYS 对照失败（exit=${old_enosys_rc}）：${old_enosys_out}"
echo "[control] 旧 v1.0.23 在 clone3=ENOSYS 下 glibc 回退 clone 成功（exit=0）"

check_candidate_cli() {
  local profile=$1 want_version=$2 out rc
  set +e
  out=$(run_cli "$candidate_id" "$profile" --help 2>&1)
  rc=$?
  set -e
  [ "$rc" -eq 0 ] && grep -Fq '用法：sales-go' <<<"$out" ||
    fail "候选镜像在 $profile 下 --help 失败（exit=${rc}）：${out}"
  set +e
  out=$(run_cli "$candidate_id" "$profile" --version 2>&1)
  rc=$?
  set -e
  [ "$rc" -eq 0 ] && [ "$out" = "$want_version" ] ||
    fail "候选镜像在 $profile 下 --version 失败（exit=${rc}，输出=${out}，期望=${want_version}）"
  printf '[candidate-cli] profile=%s help=0 version=%s\n' "$profile" "$want_version"
}

check_candidate_cli eperm.json "$version"
check_candidate_cli oldkernel.json "$version"

"$engine" volume create "$volume" >/dev/null
"$engine" run -d --name "$name" --network none \
  --cap-drop=ALL --read-only --tmpfs /tmp:rw,nosuid,nodev,size=16m \
  --security-opt no-new-privileges:true \
  --security-opt "seccomp=$work/oldkernel.json" \
  -e SALES_CATALOG=demo -e SALES_PORT=3000 -e TZ=Asia/Shanghai \
  -v "$volume:/data" "$candidate_id" >/dev/null || fail "候选受限容器启动命令失败"

health_ok() {
  "$engine" exec "$name" sh -ec '
    code=$(curl -sS --connect-timeout 2 --max-time 5 -o /tmp/runtime-health -w "%{http_code}" http://127.0.0.1:3000/api/health) || exit 1
    [ "$code" = 200 ] || exit 1
    grep -Eq "\"status\"[[:space:]]*:[[:space:]]*\"ok\"" /tmp/runtime-health
  ' >/dev/null 2>&1 || return 1
}

wait_health() {
  local label=$1 attempt running
  for attempt in $(seq 1 120); do
    if health_ok; then return 0; fi
    running=$("$engine" inspect -f '{{.State.Running}}' "$name" 2>/dev/null || true)
    if [ "$running" != "true" ]; then
      "$engine" logs "$name" >&2 || true
      fail "${label}期间候选容器提前退出"
    fi
    [ "$attempt" -eq 120 ] && fail "$label 60 秒内 /api/health 未返回 HTTP 200 与 status=ok"
    sleep 0.5
  done
}

wait_health "启动"

uid=$("$engine" exec "$name" id -u) || fail "无法读取受限容器进程 UID"
[ "$uid" = "10001" ] || fail "进程不是 uid 10001（实际 ${uid}）"
"$engine" exec "$name" sh -ec 'test "$(date +%z)" = +0800' ||
  fail "TZ=Asia/Shanghai 未得到 +0800"
"$engine" exec "$name" sh -ec \
  'test -s /etc/ssl/certs/ca-certificates.crt && curl --version >/dev/null && test -s /app/web/dist/index.html && test -s /app/web/private/manual/authz.json && test -d /app/web/private/manual' ||
  fail "运维命令、CA、静态资源或受控手册检查失败"

hc_kind=$("$engine" image inspect -f '{{index .Config.Healthcheck.Test 0}}' "$candidate_id")
hc_cmd=$("$engine" image inspect -f '{{index .Config.Healthcheck.Test 1}}' "$candidate_id")
[ "$hc_kind" = "CMD-SHELL" ] && [ -n "$hc_cmd" ] || fail "镜像缺少真实 HEALTHCHECK 命令"
"$engine" exec "$name" sh -c "$hc_cmd" >/dev/null || fail "真实 HEALTHCHECK 命令在受限容器内失败"
if ! "$engine" exec "$name" curl -fsS http://127.0.0.1:3000/ | grep -q 'id="root"'; then
  fail "登录页静态资源不可用"
fi

check_anonymous_401() {
  local path=$1 out rc
  set +e
  out=$("$engine" exec "$name" curl -sS --max-time 10 -o /dev/null -w '%{http_code}' \
    "http://127.0.0.1:3000$path" 2>&1)
  rc=$?
  set -e
  [ "$rc" -eq 0 ] && [ "$out" = 401 ] ||
    fail "匿名 $path 不是精确 401（exit=${rc}，状态=${out}）"
}
check_anonymous_401 /api/customers
check_anonymous_401 /api/manual
echo "[candidate] oldkernel 组合限制下健康返回 200+status=ok、真实 HEALTHCHECK、静态页、匿名两项 401 与运维命令正常"

set +e
hash1=$(printf 'runtime-compat-password\n' | "$engine" exec -i "$name" /usr/local/bin/sales-ordering hash-admin-password)
hash1_rc=$?
hash2=$(printf 'runtime-compat-password\n' | "$engine" exec -i "$name" /usr/local/bin/sales-ordering hash-admin-password)
hash2_rc=$?
set -e
[ "$hash1_rc" -eq 0 ] && [ "$hash2_rc" -eq 0 ] || fail "受限容器 hash-admin-password 执行失败"
[[ "$hash1" == \$argon2id\$* && "$hash2" == \$argon2id\$* && "$hash1" != "$hash2" ]] ||
  fail "oldkernel 组合限制下 Argon2id 随机盐生成异常"
echo "[candidate] oldkernel 组合限制下 hash-admin-password 随机盐正常"

if ! "$engine" exec -i "$name" sh -s -- write < scripts/runtime-drafts.sh |
  node scripts/check-runtime-drafts.mjs write; then
  fail "受限容器并发登录/SQLite 草稿写入与严格校验失败"
fi
"$engine" exec "$name" test -s /data/sales.sqlite || fail "受限容器未写入 SQLite 数据库"
running=$("$engine" inspect -f '{{.State.Running}}' "$name" 2>/dev/null || true)
[ "$running" = "true" ] || fail "并发写入后容器已退出"
echo "[candidate] 12 路并发互异会话写入/回读、精确列表与 SQLite 数据库非空校验通过"

container_id_before=$("$engine" inspect -f '{{.Id}}' "$name" 2>/dev/null) ||
  fail "重启前无法读取受限容器 ID"
started_before=$("$engine" inspect -f '{{.State.StartedAt}}' "$name" 2>/dev/null) ||
  fail "重启前无法读取容器 StartedAt"
"$engine" restart "$name" >/dev/null || fail "受限候选容器重启命令失败"
wait_health "重启后"
container_id_after=$("$engine" inspect -f '{{.Id}}' "$name" 2>/dev/null) ||
  fail "重启后无法读取受限容器 ID"
started_after=$("$engine" inspect -f '{{.State.StartedAt}}' "$name" 2>/dev/null) ||
  fail "重启后无法读取容器 StartedAt"
[ -n "$started_before" ] && [ -n "$started_after" ] || fail "重启前后 StartedAt 为空"
[ "$container_id_after" = "$container_id_before" ] ||
  fail "重启后容器 ID 变化，不是同一容器"
[ "$started_after" != "$started_before" ] ||
  fail "重启后 StartedAt 未变化，重启未实际发生（${started_before}）"

if ! "$engine" exec -i "$name" sh -s -- read < scripts/runtime-drafts.sh |
  node scripts/check-runtime-drafts.mjs read; then
  fail "受限候选重启后草稿读取与严格校验失败"
fi
"$engine" exec "$name" test -s /data/sales.sqlite || fail "重启后 SQLite 数据库丢失"
running=$("$engine" inspect -f '{{.State.Running}}' "$name" 2>/dev/null || true)
[ "$running" = "true" ] || fail "重启读取后容器已退出"
echo "[candidate] 同一受限容器与专卷重启后 StartedAt 已变化、健康恢复，全新登录查列表并逐份详情通过（零 PUT）"

printf 'RUNTIME-COMPAT-OK candidate=%s candidate_id=%s candidate_binary_sha256=%s old=%s old_id=%s old_binary_sha256=%s archive_sha256=%s\n' \
  "$candidate" "$candidate_id" "$candidate_binary_sha" "$old_image" "$actual_old_id" "$old_inside_sha" "$archive_sha"
