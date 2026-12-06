#!/usr/bin/env bash
# 计算镜像发布标签与 stable 标志，是 image 与 mirror 两个 job 共用的唯一规则来源。
#
# 用法：GITHUB_REF / GITHUB_REF_TYPE / GITHUB_EVENT_NAME / GITHUB_SHA 由 Actions 注入，
#       scripts/release-tags.sh [Cargo.toml 路径]
#
# 规则（Issue #2 QA P2：手动对 refs/tags/release 触发时曾跳过版本校验却置 stable=true）：
#   - 只有 push / workflow_dispatch 两种事件允许出镜像；其余事件直接失败。
#   - 引用必须是标签，且严格匹配 vX.Y.Z 或 vX.Y.Z-预发布；分支触发一律失败。
#   - 标签版本必须与 Cargo.toml 的 [package] version 完全一致；不一致在构建前失败。
#   - 正式版（push + 无预发布后缀）：version、major.minor、major、latest，stable=true。
#   - 预发布（push + 带 -后缀）：只推 version，绝不推 latest，stable=false。
#   - workflow_dispatch（手动校验构建，无论标签是否正式）：只推 sha-<短 SHA>，stable=false。
#     手动触发的目的只是复现构建结果，不能改写 latest 或既有 semver 指针。
#
# 输出：写到 $GITHUB_OUTPUT（若设置）并打印到 stdout：
#   stable=true|false
#   version=<Cargo 版本>
#   tags<<RELEASE_TAGS / 逐行标签 / RELEASE_TAGS
set -euo pipefail

cargo_toml="${1:-Cargo.toml}"
ref="${GITHUB_REF:-}"
ref_type="${GITHUB_REF_TYPE:-}"
event="${GITHUB_EVENT_NAME:-}"
sha="${GITHUB_SHA:-}"

fail() {
  echo "release-tags: $*" >&2
  exit 1
}

case "$event" in
  push | workflow_dispatch) ;;
  *) fail "只支持 push 或 workflow_dispatch 事件，当前为「${event}」" ;;
esac

[ "$ref_type" = "tag" ] ||
  fail "镜像发布只接受标签引用，当前 ref_type=「${ref_type}」ref=「${ref}」；分支手动触发不会发布镜像"

case "$ref" in
  refs/tags/*) ;;
  *) fail "引用「${ref}」不是标签（refs/tags/...）" ;;
esac
tag="${ref#refs/tags/}"

tag_pattern='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$'
printf '%s' "$tag" | grep -Eq "$tag_pattern" ||
  fail "标签「${tag}」不是 vX.Y.Z 或 vX.Y.Z-预发布 格式，拒绝发布"

[ -f "$cargo_toml" ] || fail "找不到 $cargo_toml"

# 只取 [package] 段的 version，避免误读依赖里的版本行。
version=$(awk '
  /^\[package\]/ { inpkg = 1; next }
  /^\[/ { inpkg = 0 }
  inpkg && /^[[:space:]]*version[[:space:]]*=/ {
    if (match($0, /"[^"]*"/)) {
      print substr($0, RSTART + 1, RLENGTH - 2)
      exit
    }
  }
' "$cargo_toml")
[ -n "$version" ] || fail "无法从 ${cargo_toml} 的 [package] 段读取版本"

[ "v${version}" = "$tag" ] ||
  fail "标签「${tag}」与 ${cargo_toml} 版本「v${version}」不一致，拒绝发布"

prerelease=''
case "$version" in
  *-*) prerelease="${version#*-}" ;;
esac

major="${version%%.*}"
minor="${version#*.}"
minor="${minor%%.*}"

tags=()
if [ "$event" = "workflow_dispatch" ]; then
  [ -n "$sha" ] || fail "手动触发缺少 GITHUB_SHA，无法生成 sha- 标签"
  stable=false
  tags=("sha-$(printf '%s' "$sha" | cut -c1-7)")
elif [ -n "$prerelease" ]; then
  stable=false
  tags=("${version}")
else
  stable=true
  tags=("${version}" "${major}.${minor}" "${major}" "latest")
fi

{
  printf 'stable=%s\n' "$stable"
  printf 'version=%s\n' "$version"
  printf 'tags<<RELEASE_TAGS\n'
  printf '%s\n' "${tags[@]}"
  printf 'RELEASE_TAGS\n'
} | tee -a "${GITHUB_OUTPUT:-/dev/null}" >/dev/null
printf 'stable=%s version=%s tags=%s\n' "$stable" "$version" "${tags[*]}"
