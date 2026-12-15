#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

mode=${1:?用法: scripts/go-parity.sh compare|diagnose}
case "$mode" in
  compare|diagnose) ;;
  *)
    printf '未知模式：%s（只允许 compare 或 diagnose）\n' "$mode" >&2
    exit 2
    ;;
esac

baseline=60670bafbef3ebb617911c816660537a56fd2b09
frozen=ebe41598b5a7a537bf97815d7c6229c38e84de70
main_package=github.com/Woveln/erp-sales-ordering/cmd/sales
repo_root=$PWD

sha256_file() {
  shasum -a 256 "$1" | awk '{print $1}'
}

for tool in git go node python3 lsof; do
  command -v "$tool" >/dev/null 2>&1 || {
    printf '冻结差分缺少命令：%s\n' "$tool" >&2
    exit 1
  }
done

bridge=${MOCK_TEST_BRIDGE_BIN:-}
[[ -n "$bridge" && -x "$bridge" ]] || {
  printf '请用 MOCK_TEST_BRIDGE_BIN 指定可执行的 Bridge。\n' >&2
  exit 1
}
bridge=$(cd "$(dirname "$bridge")" && pwd -P)/$(basename "$bridge")

run_url=
checksum_file=
if [[ "$mode" == compare ]]; then
  [[ "${GITHUB_ACTIONS:-}" == true ]] || {
    printf 'compare 只能在 GitHub Actions 中运行。\n' >&2
    exit 1
  }
  [[ "${GITHUB_REPOSITORY:-}" == Woveln/erp-sales-ordering ]] || {
    printf 'GITHUB_REPOSITORY 不符：%s\n' "${GITHUB_REPOSITORY:-}" >&2
    exit 1
  }
  [[ "${GITHUB_SERVER_URL:-}" == https://github.com ]] || {
    printf 'GITHUB_SERVER_URL 不符：%s\n' "${GITHUB_SERVER_URL:-}" >&2
    exit 1
  }
  [[ "${GITHUB_RUN_ID:-}" =~ ^[0-9]+$ ]] || {
    printf 'GITHUB_RUN_ID 无效：%s\n' "${GITHUB_RUN_ID:-}" >&2
    exit 1
  }
  run_url="https://github.com/Woveln/erp-sales-ordering/actions/runs/${GITHUB_RUN_ID}"
  candidate="$repo_root/target/sales-go"
  checksum_file="$repo_root/target/sales-go.sha256"
  test -s "$checksum_file"
  shasum -a 256 -c "$checksum_file"
  candidate_checksum=$(awk 'NR == 1 {print $1}' "$checksum_file")
  [[ "$candidate_checksum" =~ ^[a-f0-9]{64}$ ]] || {
    printf 'Go 候选摘要文件无效：%s\n' "$checksum_file" >&2
    exit 1
  }
else
  candidate=${SALES_TEST_GO_BIN:-$repo_root/target/sales-go}
fi
[[ -x "$candidate" ]] || {
  printf '找不到可执行的 Go 候选：%s\n' "$candidate" >&2
  exit 1
}
candidate=$(cd "$(dirname "$candidate")" && pwd -P)/$(basename "$candidate")

go version -m "$candidate" > target/parity-candidate.buildinfo
revision=$(sed -n 's/^[[:space:]]*build[[:space:]]\{1,\}vcs\.revision=//p' target/parity-candidate.buildinfo | head -1)
candidate_path=$(sed -n 's/^[[:space:]]*path[[:space:]]\{1,\}//p' target/parity-candidate.buildinfo | head -1)
head=$(git rev-parse HEAD)
if [[ "$mode" == compare && "${GITHUB_SHA:-}" != "$head" ]]; then
  printf 'GITHUB_SHA %s 与检出提交 %s 不一致。\n' "${GITHUB_SHA:-}" "$head" >&2
  exit 1
fi
[[ "$revision" =~ ^[a-f0-9]{40}$ ]] || {
  printf 'Go 候选缺少真实 vcs.revision。\n' >&2
  exit 1
}
[[ "$revision" == "$head" ]] || {
  printf 'Go 候选 VCS 修订 %s 与检出提交 %s 不一致。\n' "$revision" "$head" >&2
  exit 1
}
[[ "$candidate_path" == "$main_package" ]] || {
  printf 'Go 候选入口包不符：%s\n' "$candidate_path" >&2
  exit 1
}
grep -Eq '^[[:space:]]*build[[:space:]]+CGO_ENABLED=1$' target/parity-candidate.buildinfo
grep -Eq '^[[:space:]]*build[[:space:]]+vcs.modified=false$' target/parity-candidate.buildinfo

parents=$(git cat-file -p "$head" | sed -n '/^$/q; s/^parent //p')
if [[ "$mode" == compare && "$GITHUB_EVENT_NAME" == pull_request ]]; then
  merge_base=$(printf '%s\n' "$parents" | head -1)
  [[ "$PR_HEAD_SHA" =~ ^[a-f0-9]{40}$ && "$PR_BASE_SHA" =~ ^[a-f0-9]{40}$ &&
     "$parents" == "$merge_base"$'\n'"$PR_HEAD_SHA" ]] || {
    printf '合并提交 %s 的父项与 PR head %s 不符。\n' "$head" "$PR_HEAD_SHA" >&2
    exit 1
  }
  if [[ "$merge_base" != "$PR_BASE_SHA" ]]; then
    git fetch --no-tags origin "$merge_base"
    git merge-base --is-ancestor "$PR_BASE_SHA" "$merge_base" || {
      printf 'PR base %s 并非合并提交第一父项 %s 的祖先。\n' "$PR_BASE_SHA" "$merge_base" >&2
      exit 1
    }
  fi
fi

ensure_commit() {
  local commit=$1
  if git cat-file -e "${commit}^{commit}" 2>/dev/null; then
    return
  fi
  if git fetch --no-tags --depth=1 origin "$commit" &&
    git cat-file -e "${commit}^{commit}" 2>/dev/null; then
    return
  fi
  if [[ "$commit" == "$frozen" ]] &&
    git fetch --no-tags --depth=1 origin refs/pull/81/head &&
    git cat-file -e "${commit}^{commit}" 2>/dev/null; then
    return
  fi
  printf '无法取得冻结对照所需提交：%s\n' "$commit" >&2
  return 1
}
ensure_commit "$baseline"
ensure_commit "$frozen"

worktree=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/sales-parity81.XXXXXX")
cleanup() {
  rm -rf "$worktree"
}
trap cleanup EXIT

git init --quiet "$worktree"
git -C "$worktree" fetch --no-tags --depth=1 "$repo_root" "$baseline"
git -C "$worktree" fetch --no-tags --depth=1 "$repo_root" "$frozen"
git -C "$worktree" checkout --quiet --detach "$frozen"
suite_commit=$(git -C "$worktree" rev-parse HEAD)
[[ "$suite_commit" == "$frozen" ]] || {
  printf '冻结套件提交不符：%s\n' "$suite_commit" >&2
  exit 1
}
unexpected=$(git -C "$worktree" diff --name-only "$baseline" "$frozen" | awk '!/^tests\/parity\//')
if [[ -n "$unexpected" ]]; then
  printf '冻结提交相对 Rust 基线存在 tests/parity 以外的差异：\n%s\n' "$unexpected" >&2
  exit 1
fi
git -C "$worktree" diff --exit-code --quiet "$baseline" -- Cargo.toml Cargo.lock src demo migrations mock web
if [[ -n "$(git -C "$worktree" status --porcelain=v1 --untracked-files=normal)" ]]; then
  printf '冻结套件检出不是干净工作树。\n' >&2
  exit 1
fi

if git diff --quiet "$frozen" HEAD -- web Cargo.toml &&
  test -s web/dist/index.html &&
  test -d web/private; then
  cp -a web/dist "$worktree/web/dist"
  cp -a web/private "$worktree/web/private"
else
  if cmp -s web/package.json "$worktree/web/package.json" &&
    cmp -s web/package-lock.json "$worktree/web/package-lock.json"; then
    ln -s "$PWD/web/node_modules" "$worktree/web/node_modules"
  else
    (cd "$worktree/web" && npm ci --no-audit --no-fund)
  fi
  (cd "$worktree/web" && node build.mjs)
fi
(
  cd "$worktree"
  cargo build --locked --release --package sales-ordering --bin sales-ordering
)

rust_bin="$worktree/target/release/sales-ordering"
test -x "$rust_bin"
test -s "$worktree/web/dist/index.html"

candidate_sha=$(sha256_file "$candidate")
if [[ "$mode" == compare && "$candidate_sha" != "$candidate_checksum" ]]; then
  printf 'Go 候选摘要 %s 与构建产物摘要 %s 不一致。\n' "$candidate_sha" "$candidate_checksum" >&2
  exit 1
fi
rust_sha=$(sha256_file "$rust_bin")
bridge_sha=$(sha256_file "$bridge")

key="${GITHUB_RUN_ID:-local}-${GITHUB_RUN_ATTEMPT:-0}-$(date +%s)-$$"
manifest="$PWD/target/parity-manifest-${mode}-${key}.json"
provenance="$PWD/target/parity-provenance-${mode}-${key}.txt"
report="$PWD/target/parity-${mode}-${key}.json"
umask 077
if [[ "$mode" == compare ]]; then
  cat >"$manifest" <<EOF
{
  "origin": "ci",
  "commit": "$revision",
  "sha256": "$candidate_sha",
  "baseline": "$baseline",
  "rustSha256": "$rust_sha",
  "bridgeSha256": "$bridge_sha",
  "mainPackage": "$main_package",
  "ciRun": "$run_url"
}
EOF
else
  cat >"$manifest" <<EOF
{
  "origin": "local",
  "commit": "$revision",
  "sha256": "$candidate_sha",
  "baseline": "$baseline",
  "rustSha256": "$rust_sha",
  "bridgeSha256": "$bridge_sha",
  "mainPackage": "$main_package"
}
EOF
fi

{
  printf 'mode=%s\n' "$mode"
  printf 'candidate=%s\n' "$candidate"
  printf 'candidate_sha256=%s\n' "$candidate_sha"
  printf 'candidate_revision=%s\n' "$revision"
  printf 'detached_head=%s\n' "$head"
  printf 'detached_parents=%s\n' "${parents//$'\n'/,}"
  printf 'pr_head=%s\n' "${PR_HEAD_SHA:-}"
  printf 'pr_base=%s\n' "${PR_BASE_SHA:-}"
  printf 'baseline=%s\n' "$baseline"
  printf 'frozen_suite=%s\n' "$frozen"
  printf 'rust=%s\n' "$rust_bin"
  printf 'rust_sha256=%s\n' "$rust_sha"
  printf 'bridge=%s\n' "$bridge"
  printf 'bridge_sha256=%s\n' "$bridge_sha"
  printf 'ci_run=%s\n' "$run_url"
  printf 'manifest=%s\n' "$manifest"
} | tee "$provenance"
printf -- '--- 清单 ---\n'
cat "$manifest"

start=$(date +%s)
(
  cd "$worktree"
  node tests/parity/run.mjs "$mode" \
    --candidate-bin "$candidate" \
    --candidate-sha "$revision" \
    --manifest "$manifest" \
    --bridge-bin "$bridge" \
    --out "$report"
)
elapsed=$(( $(date +%s) - start ))
if [[ "$mode" == compare ]]; then
  shasum -a 256 -c "$checksum_file"
  [[ "$(sha256_file "$candidate")" == "$candidate_checksum" ]] || {
    printf '冻结差分期间 Go 候选摘要发生变化。\n' >&2
    exit 1
  }
fi

node - "$report" "$mode" "$candidate_sha" "$rust_sha" "$bridge_sha" "$revision" "$run_url" "$baseline" <<'NODE'
const fs = require('node:fs')
const [file, mode, candidateSha, rustSha, bridgeSha, revision, runUrl, baseline] = process.argv.slice(2)
const report = JSON.parse(fs.readFileSync(file, 'utf8'))
const failures = []
if (report.mode !== mode) failures.push(`mode ${report.mode}`)
if (!report.ok) failures.push('ok=false')
if (mode === 'compare' && report.fullComparison !== true) failures.push('fullComparison!=true')
if (report.results.length !== 22) failures.push(`results=${report.results.length}`)
if (report.matrix.length !== 93) failures.push(`matrix=${report.matrix.length}`)
for (const result of report.results) {
  if (!result.ok || result.error || result.cleanup) failures.push(`scenario ${result.name}`)
  const counts = result.comparison?.counts
  if (!counts || Object.values(counts).some(value => value !== 0)) failures.push(`comparison ${result.name}`)
}
const artifacts = report.artifacts
if (artifacts.candidate.sha256 !== candidateSha) failures.push('candidate sha')
if (artifacts.candidate.manifest.commit !== revision) failures.push('candidate revision')
if (artifacts.rust.sha256 !== rustSha) failures.push('rust sha')
if (artifacts.bridge.sha256 !== bridgeSha) failures.push('bridge sha')
if (artifacts.baseline !== baseline) failures.push('baseline')
if (mode === 'compare') {
  if (artifacts.candidate.manifest.origin !== 'ci') failures.push('origin')
  if (artifacts.candidate.manifest.ciRun !== runUrl) failures.push('ciRun')
}
if (failures.length) {
  console.error('正式结果校验失败：' + failures.join(', '))
  process.exit(1)
}
console.log(`parity ${mode}: ${report.results.length}/22, fullComparison=${report.fullComparison}, runId=${report.runId}`)
NODE

manifest_sha=$(sha256_file "$manifest")
report_sha=$(sha256_file "$report")
printf 'manifest_sha256=%s\n' "$manifest_sha"
printf 'report_sha256=%s\n' "$report_sha"
printf 'elapsed_seconds=%s\n' "$elapsed"

if [[ "$mode" == compare && -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  {
    printf '### Go #81 冻结差分\n'
    printf -- '- 候选提交（清单/`vcs.revision`）：`%s`\n' "$revision"
    printf -- '- PR head/base：`%s` / `%s`\n' "${PR_HEAD_SHA:-—}" "${PR_BASE_SHA:-—}"
    printf -- '- 冻结套件：`%s`；Rust 基线：`%s`\n' "$frozen" "$baseline"
    printf -- '- 结果：`22` 项全部通过，`fullComparison=true`\n'
    printf -- '- SHA-256：候选 `%s`，Rust `%s`，Bridge `%s`\n' "$candidate_sha" "$rust_sha" "$bridge_sha"
    printf -- '- 运行：%s\n' "$run_url"
  } >>"$GITHUB_STEP_SUMMARY"
fi
