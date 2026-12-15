#!/bin/sh
# 受限容器内执行固定 demo 草稿写入或重启后只读回验。
# 用法：docker exec -i <容器> sh -s -- write|read < scripts/runtime-drafts.sh
# 容器只负责传输；每阶段全部成功后按固定顺序输出 kind、序号和 base64 正文，
# 由宿主 scripts/check-runtime-drafts.mjs 做严格语义校验。禁止输出 cookie、令牌、
# 原始响应头、口令或响应正文到日志。
phase=${1:-}
case "$phase" in
  write|read) ;;
  *)
    printf 'runtime-drafts: 用法: runtime-drafts.sh write|read\n' >&2
    exit 2
    ;;
esac

umask 077
work=$(mktemp -d /tmp/sales-runtime-drafts.XXXXXX) || {
  printf 'runtime-drafts[%s] work 0 mktemp=failed\n' "$phase" >&2
  exit 1
}
chmod 700 "$work" || {
  rm -rf "$work"
  printf 'runtime-drafts[%s] work 0 chmod=failed\n' "$phase" >&2
  exit 1
}
trap 'rm -rf "$work"' 0
trap 'exit 1' HUP INT TERM

base=http://127.0.0.1:3000
origin=$base

die() {
  printf 'runtime-drafts[%s] %s %s %s\n' "$phase" "$1" "$2" "$3" >&2
  exit 1
}

request() {
  op=$1
  idx=$2
  out=$3
  shift 3
  code=$(curl -sS --connect-timeout 5 --max-time 20 --max-redirs 0 \
    -o "$out" -w '%{http_code}' "$@" 2>"$work/curl.$op.$idx.err")
  rc=$?
  [ "$rc" -eq 0 ] || die "$op" "$idx" "curl=$rc"
  [ "$code" = 200 ] || die "$op" "$idx" "http=$code"
}

login_session() {
  idx=$1
  headers="$work/headers.$idx"
  clean="$work/headers.clean.$idx"
  request login "$idx" "$work/login.$idx" \
    -D "$headers" \
    -H 'Content-Type: application/json' \
    -H "Origin: $origin" \
    --data '{"username":"admin","password":"demo-sales-admin"}' \
    "$base/api/auth/login"
  tr -d '\r' < "$headers" > "$clean" || die login "$idx" headers=unreadable

  count=$(grep -ci '^set-cookie:' "$clean" 2>/dev/null || true)
  [ -n "$count" ] || die login "$idx" headers=unreadable
  [ "$count" -eq 0 ] && die login "$idx" cookie=missing
  [ "$count" -eq 1 ] || die login "$idx" cookie=duplicate

  line=$(grep -i '^set-cookie:' "$clean" 2>/dev/null | head -n 1)
  [ -n "$line" ] || die login "$idx" cookie=missing
  hits=$(printf '%s\n' "$line" | grep -oi 'sales_session=' | wc -l | tr -d '[:space:]')
  [ "$hits" = 1 ] || die login "$idx" cookie=duplicate

  pair=${line#*:}
  pair=$(printf '%s' "$pair" | sed 's/^[[:space:]]*//')
  [ -n "$pair" ] || die login "$idx" cookie=invalid
  name=${pair%%=*}
  rest=${pair#*=}
  token=${rest%%;*}
  [ "$name" = sales_session ] || die login "$idx" cookie=invalid
  [ "$pair" != "$rest" ] || die login "$idx" cookie=invalid

  token=$(printf '%s' "$token" | tr 'A-F' 'a-f')
  printf '%s\n' "$token" |
    grep -Eq '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' ||
    die login "$idx" cookie=invalid

  printf '%s\n' "$token" > "$work/token.$idx" ||
    die login "$idx" token=write-failed
  printf 'Set-Cookie: sales_session=%s\n' "$token" > "$work/cookie.$idx" ||
    die login "$idx" cookie=write-failed
}

worker() {
  idx=$1
  id=$(printf '00000000-0000-4000-8000-%012d' "$idx") || die worker "$idx" id=failed
  login_session "$idx"
  request save "$idx" "$work/save.$idx" \
    -b "$work/cookie.$idx" \
    -X PUT \
    -H 'Content-Type: application/json' \
    -H "Origin: $origin" \
    --data "{\"revision\":null,\"draft\":{\"customer_name\":\"runtime-$idx\",\"address\":\"\",\"remark\":\"runtime-concurrency-$idx\",\"items\":[]}}" \
    "$base/api/order-drafts/$id"
  request get "$idx" "$work/get.$idx" \
    -b "$work/cookie.$idx" \
    -H "Origin: $origin" \
    "$base/api/order-drafts/$id"
}

emit() {
  kind=$1
  idx=$2
  file=$3
  encoded=$(base64 -w0 < "$file")
  rc=$?
  [ "$rc" -eq 0 ] || die output "$idx" "encode=$rc"
  [ -n "$encoded" ] || die output "$idx" encode=empty
  printf '%s %s %s\n' "$kind" "$idx" "$encoded"
}

if [ "$phase" = write ]; then
  pids=""
  i=1
  while [ "$i" -le 12 ]; do
    ( worker "$i" ) &
    pids="$pids $!"
    i=$((i + 1))
  done
  rc=0
  for pid in $pids; do
    if ! wait "$pid"; then rc=1; fi
  done
  [ "$rc" -eq 0 ] || die wait 0 failed

  unique=$(for f in "$work"/token.*; do cat "$f" || exit 1; done |
    sort -u | wc -l | tr -d '[:space:]') || die tokens 0 unreadable
  [ "$unique" = 12 ] || die tokens 0 duplicate

  request list 0 "$work/list" \
    -b "$work/cookie.1" \
    -H "Origin: $origin" \
    "$base/api/order-drafts"

  i=1
  while [ "$i" -le 12 ]; do
    emit login "$i" "$work/login.$i"
    i=$((i + 1))
  done
  i=1
  while [ "$i" -le 12 ]; do
    emit save "$i" "$work/save.$i"
    i=$((i + 1))
  done
  i=1
  while [ "$i" -le 12 ]; do
    emit get "$i" "$work/get.$i"
    i=$((i + 1))
  done
  emit list 0 "$work/list"
else
  login_session 0
  request list 0 "$work/list" \
    -b "$work/cookie.0" \
    -H "Origin: $origin" \
    "$base/api/order-drafts"
  i=1
  while [ "$i" -le 12 ]; do
    id=$(printf '00000000-0000-4000-8000-%012d' "$i") ||
      die worker "$i" id=failed
    request get "$i" "$work/get.$i" \
      -b "$work/cookie.0" \
      -H "Origin: $origin" \
      "$base/api/order-drafts/$id"
    i=$((i + 1))
  done

  emit login 0 "$work/login.0"
  emit list 0 "$work/list"
  i=1
  while [ "$i" -le 12 ]; do
    emit get "$i" "$work/get.$i"
    i=$((i + 1))
  done
fi
