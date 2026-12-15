#!/usr/bin/env bash
# 发布门禁负向自测：动态 ELF、错误架构 ELF、错误归档 SHA、损坏归档、错误镜像配置 ID
# 与错误程序 SHA-256 都必须被拒绝，防止门禁静默通过。需在 go-image.sh 生成 target/verified.tar 后运行。
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/toolchain.env

fail() {
  printf '门禁负向自测失败：%s\n' "$*" >&2
  exit 1
}

expect_reject() {
  local label=$1 pattern=$2
  shift 2
  set +e
  out=$("$@" 2>&1)
  rc=$?
  set -e
  [ "$rc" -ne 0 ] || fail "$label 未被拒绝"
  grep -Eq "$pattern" <<<"$out" || fail "$label 输出不符合预期：$out"
  printf -- '-- 通过：%s 被拒绝（exit=%s）\n' "$label" "$rc"
}

work=$(mktemp -d "${TMPDIR:-/tmp}/sales-gate-neg.XXXXXX")
cleanup() {
  rm -rf "$work"
}
trap cleanup EXIT

if [ -x /bin/true ]; then
  expect_reject "动态 x86-64 ELF" 'PT_INTERP|DT_NEEDED|动态' \
    bash scripts/check-static-elf.sh /bin/true
else
  fail "缺少 /bin/true，无法验证动态 ELF 拒绝"
fi

mkdir -p "$work/arm64"
printf 'package main\n\nfunc main() {}\n' >"$work/arm64/main.go"
(
  cd "$work/arm64"
  GO111MODULE=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -o "$work/arm64.elf" main.go
)
expect_reject "非 x86-64 ELF" '不是 x86-64' \
  bash scripts/check-static-elf.sh "$work/arm64.elf"

archive=target/verified.tar
archive_sha=$(awk 'NR == 1 {print $1}' target/verified.tar.sha256)
image_id=$(sed -n 's/^image_id=//p' target/verified-provenance.txt)
binary_sha=$(awk 'NR == 1 {print $1}' target/sales-go.sha256)
version=$(tr -d '[:space:]' < VERSION)
commit=$(sed -n 's/^commit=//p' target/verified-provenance.txt)
zero=0000000000000000000000000000000000000000000000000000000000000000

expect_reject "错误归档 SHA-256" '归档 SHA-256 不符' \
  env REQUIRE_BUILDINFO=0 bash scripts/verify-image-archive.sh \
  "$archive" "$zero" "$image_id" "$binary_sha" "$commit" "$version"

printf 'not-a-valid-image-archive\n' >"$work/broken.tar"
broken_sha=$(sha256sum "$work/broken.tar" | awk 'NR == 1 {print $1}')
expect_reject "损坏镜像归档" '归档损坏|不是有效 tar|failed to load' \
  env REQUIRE_BUILDINFO=0 bash scripts/verify-image-archive.sh \
  "$work/broken.tar" "$broken_sha" "$image_id" "$binary_sha" "$commit" "$version"

expect_reject "错误镜像配置 ID" '镜像配置 ID 不符' \
  env REQUIRE_BUILDINFO=0 bash scripts/verify-image-archive.sh \
  "$archive" "$archive_sha" "sha256:$zero" "$binary_sha" "$commit" "$version"

expect_reject "错误程序 SHA-256" '镜像内程序 SHA-256 不符' \
  env REQUIRE_BUILDINFO=0 bash scripts/verify-image-archive.sh \
  "$archive" "$archive_sha" "$image_id" "$zero" "$commit" "$version"

echo "门禁负向自测通过"
