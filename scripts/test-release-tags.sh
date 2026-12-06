#!/usr/bin/env bash
# release-tags.sh 的场景验证：正式版、预发布、非法标签、分支手动触发、版本不一致，
# 以及 image/mirror 两个 job 是否共用同一份标签结果。
#
# 用法：scripts/test-release-tags.sh
set -euo pipefail

cd "$(dirname "$0")/.." || exit 1
WORK=$(mktemp -d "${TMPDIR:-/tmp}/release-tags.XXXXXX")
trap 'rm -rf "$WORK"' EXIT

cat >"$WORK/Cargo-stable.toml" <<'TOML'
[package]
name = "sales-ordering"
version = "1.0.0"
edition = "2021"
TOML

cat >"$WORK/Cargo-rc.toml" <<'TOML'
[package]
name = "sales-ordering"
version = "1.1.0-rc.1"
edition = "2021"
TOML

SCRIPT=scripts/release-tags.sh
passed=0

# run <名称> <Cargo 文件> <ref> <ref_type> <event> [sha]
run() {
  local name=$1 cargo=$2 ref=$3 ref_type=$4 event=$5 sha=${6:-}
  OUT="$WORK/out-${name}.txt"
  LOG="$WORK/log-${name}.txt"
  : >"$OUT"
  set +e
  GITHUB_REF="$ref" \
    GITHUB_REF_TYPE="$ref_type" \
    GITHUB_EVENT_NAME="$event" \
    GITHUB_SHA="$sha" \
    GITHUB_OUTPUT="$OUT" \
    bash "$SCRIPT" "$cargo" >"$LOG" 2>&1
  RC=$?
  set -e
}

ok() {
  passed=$((passed + 1))
  printf -- '-- 通过：%s\n' "$1"
}

die() {
  printf '\n!! 失败：%s\n' "$1" >&2
  [ -n "${LOG:-}" ] && [ -f "$LOG" ] && sed 's/^/   /' "$LOG" >&2
  exit 1
}

expect_ok() { [ "$RC" -eq 0 ] || die "$CASE 应成功，实际退出码 ${RC}"; }
expect_fail() {
  [ "$RC" -ne 0 ] || die "$CASE 应失败，实际退出码 0"
  grep -qi "$2" "$LOG" || die "$CASE 失败信息里没有「$2」"
}
tag_present() { grep -qx -- "$2" "$OUT" || die "$CASE 缺少标签 $2"; }
tag_absent() { ! grep -qx -- "$2" "$OUT" || die "$CASE 不应有标签 $2"; }
stable_is() { grep -qx -- "stable=$1" "$OUT" || die "$CASE stable 应为 $1"; }

# 1. 正式版标签：semver 指针 + latest
CASE='正式版 push v1.0.0'
run stable "$WORK/Cargo-stable.toml" refs/tags/v1.0.0 tag push ""
expect_ok
stable_is true
for t in 1.0.0 1.0 1 latest; do tag_present "$CASE" "$t"; done
ok "$CASE → stable=true，标签 1.0.0 / 1.0 / 1 / latest"

# 2. 预发布：只推完整版本，绝不覆盖 latest 或 major 指针
CASE='预发布 push v1.1.0-rc.1'
run prerelease "$WORK/Cargo-rc.toml" refs/tags/v1.1.0-rc.1 tag push ""
expect_ok
stable_is false
tag_present "$CASE" 1.1.0-rc.1
tag_absent "$CASE" latest
tag_absent "$CASE" 1.1
ok "$CASE → stable=false，仅 1.1.0-rc.1"

# 3. QA 复现的非法标签：release（无 v 前缀、非 semver）
CASE='非法标签 push refs/tags/release'
run badtag "$WORK/Cargo-stable.toml" refs/tags/release tag push ""
expect_fail "$CASE" '不是 vX.Y.Z'
ok "$CASE → 构建前失败"

# 4. 手动对 refs/tags/release 触发，此前会 stable=true 覆盖 latest
CASE='非法标签 dispatch refs/tags/release'
run badtag-dispatch "$WORK/Cargo-stable.toml" refs/tags/release tag workflow_dispatch "0123456789abcdef"
expect_fail "$CASE" '不是 vX.Y.Z'
ok "$CASE → 构建前失败，不再启用 latest"

# 5. 合法标签但版本与 Cargo.toml 不一致
CASE='版本不一致 push v1.0.1'
run mismatch "$WORK/Cargo-stable.toml" refs/tags/v1.0.1 tag push ""
expect_fail "$CASE" '不一致'
ok "$CASE → 构建前失败"

# 6. 手动触发合法标签：只出 sha 校验标签，不动 semver 与 latest
CASE='手动触发 v1.0.0'
run dispatch "$WORK/Cargo-stable.toml" refs/tags/v1.0.0 tag workflow_dispatch "0123456789abcdef"
expect_ok
stable_is false
tag_present "$CASE" sha-0123456
tag_absent "$CASE" latest
tag_absent "$CASE" 1.0.0
ok "$CASE → stable=false，仅 sha-0123456"

# 7. 分支手动触发：不出镜像
CASE='分支手动触发'
run branch-dispatch "$WORK/Cargo-stable.toml" refs/heads/main branch workflow_dispatch "0123456789abcdef"
expect_fail "$CASE" '只接受标签引用'
ok "$CASE → 拒绝"

# 8. 分支 push
CASE='分支 push'
run branch-push "$WORK/Cargo-stable.toml" refs/heads/main branch push ""
expect_fail "$CASE" '只接受标签引用'
ok "$CASE → 拒绝"

# 9. 形态非法：缺补丁位、前导零
CASE='非法形态 v1.0'
run short "$WORK/Cargo-stable.toml" refs/tags/v1.0 tag push ""
expect_fail "$CASE" '不是 vX.Y.Z'
CASE='非法形态 v01.0.0'
run leading-zero "$WORK/Cargo-stable.toml" refs/tags/v01.0.0 tag push ""
expect_fail "$CASE" '不是 vX.Y.Z'
ok '非法形态 v1.0 / v01.0.0 → 拒绝'

# 10. image 与 mirror 必须共用同一份标签结果：只调用一次 release-tags.sh，
#     mirror 直接消费 image job 的输出，不允许各算一套。
WF=.github/workflows/ci.yml
calls=$(grep -c 'bash scripts/release-tags.sh' "$WF")
[ "$calls" -eq 1 ] || die "ci.yml 应只调用一次 release-tags.sh，实际 ${calls} 次"
grep -q 'bash scripts/release-tags.sh Cargo.toml' "$WF" || die 'ci.yml 没有调用 release-tags.sh'
grep -q 'TAGS: \${{ needs.image.outputs.tags }}' "$WF" \
  || die 'mirror job 没有复用 image job 的 tags 输出'
if grep -q 'metadata-action' "$WF"; then
  die 'ci.yml 仍在使用 metadata-action，标签规则会与 release-tags.sh 分叉'
fi
ok 'image/mirror 共用同一份标签输出（无重复语义）'

printf '\nrelease-tags 场景验证通过：%s 项\n' "$passed"
