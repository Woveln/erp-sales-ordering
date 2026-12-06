#!/usr/bin/env bash
# 验证容器烟测的失败路径确实非零退出（不启动任何容器）。
#
# 背景：2026-12 QA 在 macOS 默认 Bash 3.2 下用故障对照复现出「断言失败但脚本退出 0」，
# 原因是 fail() 里输出 `docker logs` 失败后退出码被吞掉。这里用两条路径守住回归：
#   1. SMOKE_SELF_TEST=fail：直接调用同一条 fail()；
#   2. SMOKE_FAULT=draft-404：容器起来后让草稿读取 404，走真实断言失败路径（需要镜像参数且
#      只在调用方显式提供 IMAGE 时执行，本地由 scripts/ci.sh 之外的容器烟测覆盖）。
set -u

cd "$(dirname "$0")/.." || exit 1
failures=0

check_nonzero() {
  local label=$1
  shift
  "$@" >/dev/null 2>&1
  local rc=$?
  if [ "$rc" -eq 0 ]; then
    printf '!! %s：期望非零退出，实际 0\n' "$label" >&2
    failures=$((failures + 1))
  else
    printf -- '-- 通过：%s 退出码 %s\n' "$label" "$rc"
  fi
}

# 用当前 shell 与系统自带 Bash（macOS 上是 3.2）各跑一次，覆盖 QA 的复现环境。
check_nonzero 'SMOKE_SELF_TEST=fail（当前 bash）' \
  env SMOKE_SELF_TEST=fail bash scripts/container-smoke.sh smoke-self-test
if [ -x /bin/bash ]; then
  check_nonzero 'SMOKE_SELF_TEST=fail（/bin/bash）' \
    env SMOKE_SELF_TEST=fail /bin/bash scripts/container-smoke.sh smoke-self-test
fi

if [ -n "${SMOKE_FAILTEST_IMAGE:-}" ]; then
  check_nonzero 'SMOKE_FAULT=draft-404（真实镜像）' \
    env SMOKE_FAULT=draft-404 bash scripts/container-smoke.sh "$SMOKE_FAILTEST_IMAGE"
else
  printf -- '-- 跳过：未设置 SMOKE_FAILTEST_IMAGE，未跑 draft-404 故障对照\n'
fi

[ "$failures" -eq 0 ] || exit 1
printf '\n失败路径自测通过\n'
