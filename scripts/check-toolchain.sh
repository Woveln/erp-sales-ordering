#!/usr/bin/env bash
# 核对本地与官方 Runner 使用同一套可复现构建工具链。
# 仅支持原生 Linux x86_64；模拟层会在运行时兼容门禁中吞掉 clone3 errno，不能作为构建依据。
set -euo pipefail
source scripts/toolchain.env

mkdir -p target

fail() {
  printf '构建工具链不符：%s\n' "$*" >&2
  exit 1
}

[ "$(uname -s)" = Linux ] || fail "必须在 Linux 上构建（当前 $(uname -s)）"
[ "$(uname -m)" = x86_64 ] || fail "必须在原生 linux/amd64 上构建（当前 $(uname -m)）"
for tool in go node musl-gcc readelf git dpkg-query; do
  command -v "$tool" >/dev/null 2>&1 || fail "缺少 $tool"
done

go_line=$(go version)
[[ "$go_line" == "go version go$GO_VERSION linux/amd64" ]] ||
  fail "Go 版本应为 go$GO_VERSION linux/amd64，实际：$go_line"
node_line=$(node --version)
[ "$node_line" = "v$NODE_VERSION" ] ||
  fail "Node.js 版本应为 v$NODE_VERSION，实际：$node_line"

for package in musl musl-dev musl-tools; do
  actual=$(dpkg-query -W -f='${Version}' "$package")
  [ "$actual" = "$MUSL_VERSION" ] ||
    fail "$package 版本应为 $MUSL_VERSION，实际：$actual"
done

libc_a=/usr/lib/x86_64-linux-musl/libc.a
[ -s "$libc_a" ] || fail "找不到静态 musl libc：$libc_a"
actual_musl=$(sha256sum "$libc_a" | awk 'NR == 1 {print $1}')
[ "$actual_musl" = "$MUSL_LIBC_A_SHA256" ] ||
  fail "musl libc.a SHA-256 不符：实际 $actual_musl，期望 $MUSL_LIBC_A_SHA256"

gcc_line=$(musl-gcc --version | head -1)
readelf_line=$(readelf --version | head -1)

{
  printf 'platform=linux/amd64\n'
  printf 'go=%s\n' "$go_line"
  printf 'node=%s\n' "$node_line"
  printf 'musl=%s\n' "$MUSL_VERSION"
  printf 'musl_libc_a_sha256=%s\n' "$actual_musl"
  printf 'musl_gcc=%s\n' "$gcc_line"
  printf 'readelf=%s\n' "$readelf_line"
} | tee target/toolchain.txt
