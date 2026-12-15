#!/usr/bin/env bash
# 检查发布的 Go 二进制是静态 linux/amd64 ELF，不依赖动态解释器或 libc。
# 用法：scripts/check-static-elf.sh <二进制路径>
set -euo pipefail

binary=${1:?用法: check-static-elf.sh <二进制路径>}
command -v readelf >/dev/null 2>&1 || { echo "缺少 readelf（binutils）" >&2; exit 2; }
[ -s "$binary" ] || { echo "二进制不存在或为空：$binary" >&2; exit 1; }

fail() {
  printf '静态 ELF 检查失败：%s\n' "$*" >&2
  exit 1
}

header=$(readelf -h "$binary") || fail "readelf -h 无法解析 $binary"
programs=$(readelf -l "$binary") || fail "readelf -l 无法解析 $binary"
dynamic=$(readelf -d "$binary") || fail "readelf -d 无法解析 $binary"

grep -Eq 'Class:[[:space:]]+ELF64' <<<"$header" || fail "不是 ELF64"
grep -Eq 'Machine:[[:space:]]+Advanced Micro Devices X86-64' <<<"$header" \
  || fail "不是 x86-64 架构"
if grep -Eq '^[[:space:]]*INTERP[[:space:]]' <<<"$programs"; then
  fail "存在 PT_INTERP 动态解释器"
fi
if grep -Eq '\(NEEDED\)' <<<"$dynamic"; then
  fail "存在 DT_NEEDED 动态库依赖"
fi

printf '静态 ELF64 x86-64 检查通过：%s\n' "$binary"
