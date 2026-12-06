#!/usr/bin/env bash
# release-tags.sh 的场景验证：正式版、预发布、非法标签、分支手动触发、版本不一致、
# 完整引用前缀（GHCR/ACR），以及 image/mirror 两个 job 是否共用同一份标签规则。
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
GHCR=ghcr.io/example/erp-sales-ordering
ACR=crpi-example.cn-hangzhou.personal.cr.aliyuncs.com/team/erp-sales-ordering
passed=0

# run <名称> <Cargo 文件> <ref> <ref_type> <event> [sha] [repo]
run() {
  local name=$1 cargo=$2 ref=$3 ref_type=$4 event=$5 sha=${6:-} repo=${7:-}
  OUT="$WORK/out-${name}.txt"
  LOG="$WORK/log-${name}.txt"
  : >"$OUT"
  # Bash 3.2 + set -u 下空数组展开会报 unbound，这里分成两条分支调用。
  set +e
  if [ -n "$repo" ]; then
    GITHUB_REF="$ref" \
      GITHUB_REF_TYPE="$ref_type" \
      GITHUB_EVENT_NAME="$event" \
      GITHUB_SHA="$sha" \
      GITHUB_OUTPUT="$OUT" \
      bash "$SCRIPT" --repo "$repo" "$cargo" >"$LOG" 2>&1
  else
    GITHUB_REF="$ref" \
      GITHUB_REF_TYPE="$ref_type" \
      GITHUB_EVENT_NAME="$event" \
      GITHUB_SHA="$sha" \
      GITHUB_OUTPUT="$OUT" \
      bash "$SCRIPT" "$cargo" >"$LOG" 2>&1
  fi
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

# 10. 完整引用：GHCR 必须逐行带仓库前缀（QA P1：短名会被推到 Docker Hub library/）
CASE='GHCR 完整引用 push v1.0.0'
run refs-ghcr "$WORK/Cargo-stable.toml" refs/tags/v1.0.0 tag push "" "$GHCR"
expect_ok
stable_is true
for t in 1.0.0 1.0 1 latest; do tag_present "$CASE" "${GHCR}:${t}"; done
tag_absent "$CASE" 1.0.0
tag_absent "$CASE" latest
ok "$CASE → ${GHCR}:1.0.0 / :1.0 / :1 / :latest"

# 11. ACR 侧同样输出完整引用，且短标签列表与 GHCR 完全一致
CASE='ACR 完整引用 push v1.0.0'
ghcr_suffixes=$(sed -n 's/^suffixes=//p' "$WORK/out-refs-ghcr.txt")
run refs-acr "$WORK/Cargo-stable.toml" refs/tags/v1.0.0 tag push "" "$ACR"
expect_ok
acr_suffixes=$(sed -n 's/^suffixes=//p' "$WORK/out-refs-acr.txt")
[ "$ghcr_suffixes" = "$acr_suffixes" ] || die "$CASE 与 GHCR 的短标签不一致：$ghcr_suffixes vs $acr_suffixes"
for t in 1.0.0 1.0 1 latest; do tag_present "$CASE" "${ACR}:${t}"; done
ok "$CASE → ${ACR}:* 且短标签与 GHCR 一致"

# 12. 预发布与手动触发在完整引用下同样只出对应标签
CASE='完整引用 预发布 v1.1.0-rc.1'
run refs-rc "$WORK/Cargo-rc.toml" refs/tags/v1.1.0-rc.1 tag push "" "$GHCR"
expect_ok
tag_present "$CASE" "${GHCR}:1.1.0-rc.1"
tag_absent "$CASE" "${GHCR}:latest"
CASE='完整引用 手动触发 v1.0.0'
run refs-dispatch "$WORK/Cargo-stable.toml" refs/tags/v1.0.0 tag workflow_dispatch "0123456789abcdef" "$GHCR"
expect_ok
tag_present "$CASE" "${GHCR}:sha-0123456"
tag_absent "$CASE" "${GHCR}:latest"
tag_absent "$CASE" "${GHCR}:1.0.0"
ok '完整引用下预发布 / 手动触发的标签范围不变'

# 13. image 与 mirror 的标签必须来自同一份规则：各自调用 --repo，短标签逐项比对，
#     copy 阶段直接用完整 ACR 引用，不允许再拿短名拼 MIRROR_IMAGE。
WF=.github/workflows/ci.yml
[ "$(grep -c 'bash scripts/release-tags.sh --repo' "$WF")" -eq 2 ] \
  || die 'ci.yml 应分别以 IMAGE 与 MIRROR_IMAGE 调用 release-tags.sh 各一次'
grep -q 'bash scripts/release-tags.sh --repo "${IMAGE}" Cargo.toml' "$WF" \
  || die 'image job 没有用 IMAGE 生成完整引用'
grep -q 'bash scripts/release-tags.sh --repo "${MIRROR_IMAGE}" Cargo.toml' "$WF" \
  || die 'mirror job 没有用 MIRROR_IMAGE 生成完整引用'
grep -q 'tags: \${{ steps.flags.outputs.tags }}' "$WF" \
  || die 'build-push-action 没有使用完整 GHCR 引用'
grep -q 'source_ref="${IMAGE}@${SOURCE_DIGEST}"' "$WF" \
  || die '镜像复制没有按 GHCR digest 取源'
grep -q 'docker buildx imagetools create --prefer-index=false -t "${target}" "${source_ref}"' "$WF" \
  || die '镜像复制没有按 digest 使用完整 ACR 引用'
grep -q 'TARGETS: \${{ steps.mirror.outputs.tags }}' "$WF" \
  || die 'mirror 复制阶段没有使用完整 ACR 引用列表'
if grep -q '"\${MIRROR_IMAGE}:\${tag}"' "$WF"; then
  die 'ci.yml 仍在用短标签拼 ACR 引用'
fi
if grep -q 'metadata-action' "$WF"; then
  die 'ci.yml 仍在使用 metadata-action，标签规则会与 release-tags.sh 分叉'
fi
ok 'image/mirror 标签同源（完整引用）且无重复语义'

# 14. 工作流接线：执行仓库脚本/读 Cargo.toml 的 job 必须先 actions/checkout。
#     PR 事件下 mirror 会被跳过，Actions 仍显示成功，所以这里用结构断言守住。
CASE='工作流接线检查（ci.yml）'
command -v ruby >/dev/null 2>&1 || die "$CASE 需要 Ruby 标准库 yaml，当前环境没有 ruby"
ruby scripts/check-workflow-checkout.rb "$WF" >"$WORK/wiring.log" 2>&1 \
  || die "$CASE 未通过：$(cat "$WORK/wiring.log")"
ok "$CASE → 执行脚本的步骤之前都有 actions/checkout"

CASE='工作流接线检查（负向：故意缺 checkout）'
cat >"$WORK/ci-broken.yml" <<'YAML'
jobs:
  mirror:
    steps:
      - name: 计算 ACR 标签（完整引用）
        run: bash scripts/release-tags.sh --repo example Cargo.toml
YAML
if ruby scripts/check-workflow-checkout.rb "$WORK/ci-broken.yml" >"$WORK/wiring-bad.log" 2>&1; then
  die "$CASE 应失败，实际通过"
fi
grep -q '没有 actions/checkout' "$WORK/wiring-bad.log" \
  || die "$CASE 的失败信息不明确"
ok "$CASE → 缺 checkout 的 job 被拦下"

printf '\nrelease-tags 场景验证通过：%s 项\n' "$passed"
