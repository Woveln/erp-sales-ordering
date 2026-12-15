#!/usr/bin/env bash
# 本地强制检查：格式、clippy warning 基线、Rust 测试、前端构建与 SSR 冒烟、
# mock 单测、以及必须真正跑起来的三层端到端（MOCK_TEST_REQUIRE_BRIDGE=1）。
#
# 当前 Forgejo 实例没有 CI runner（has_actions=true 但 runners=[]），提交前在仓库根目录
# 运行本脚本；将来接入 runner 时直接调用它即可，不需要再复制一份检查步骤。
#
# 用法：scripts/ci.sh（可在任意目录调用，脚本会切到仓库根目录）。
# 行为：每步打印「== 步骤名」与结果；任一步失败立即非零退出并打印失败步骤。
set -u -o pipefail

cd "$(dirname "$0")/.." || exit 1
CLIPPY_BASELINE=4
WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/sales-ci.XXXXXX")
trap 'rm -rf "$WORK_DIR"' EXIT

step() { printf '\n== %s\n' "$1"; }
ok() { printf -- '-- 通过：%s\n' "$1"; }
fail() { printf '\n!! 失败步骤：%s\n' "$1" >&2; exit 1; }

# 只数 clippy 的 warning 明细行，排除 cargo 的「generated N warnings」汇总行。
count_clippy_warnings() {
  awk '/^warning:/ && $0 !~ /generated [0-9]+ warnings?/' "$1" | wc -l | tr -d ' '
}

step 'cargo fmt --check'
cargo fmt --check || fail 'cargo fmt --check'
ok 'cargo fmt --check'

step "cargo clippy --all-targets（既有 warning 基线 ${CLIPPY_BASELINE} 条，新增即失败）"
cargo clippy --all-targets 2>&1 | tee "$WORK_DIR/clippy.log"
status=${PIPESTATUS[0]}
[ "$status" -eq 0 ] || fail "cargo clippy --all-targets（退出码 ${status}）"
warnings=$(count_clippy_warnings "$WORK_DIR/clippy.log")
printf -- '-- clippy warning 数：%s（基线 %s）\n' "$warnings" "$CLIPPY_BASELINE"
[ "$warnings" -le "$CLIPPY_BASELINE" ] ||
  fail "cargo clippy --all-targets（warning 数 ${warnings} 超过基线 ${CLIPPY_BASELINE}）"
ok 'cargo clippy --all-targets'

step 'cargo test'
cargo test || fail 'cargo test'
ok 'cargo test'

step 'cd web && node build.mjs'
( cd web && node build.mjs ) || fail 'cd web && node build.mjs'
ok 'cd web && node build.mjs'

step 'node --test web/chrome86-artifacts.test.mjs（浏览器产物兼容性）'
node --test web/chrome86-artifacts.test.mjs || fail 'Chromium 86 前端产物'
ok 'Chromium 86 前端产物'

step 'node scripts/check-manual-package.mjs（私有正文/原图与公共包隔离）'
node scripts/check-manual-package.mjs || fail '手册受控产物与公共包隔离'
node --test scripts/check-manual-package.test.mjs web/manual.test.mjs web/manual-client.test.mjs || fail '手册产物负向、授权漂移与身份时序用例'
ok '手册受控产物与授权漂移用例'

step 'node --test scripts/check-parity-report.test.mjs（正式差分结果守门）'
node --test scripts/check-parity-report.test.mjs || fail '正式差分结果守门'
ok '正式差分结果守门'

step 'node --test web/query.test.mjs web/pages-smoke.test.mjs web/order-lines.test.mjs web/order-discount.test.mjs web/orders-inline.test.mjs web/sidebar-state.test.mjs web/freight-records.test.mjs web/freight-import.test.mjs web/rule-units.test.mjs web/policy-xlsx.test.mjs'
node --test web/query.test.mjs web/pages-smoke.test.mjs web/order-lines.test.mjs web/order-discount.test.mjs web/orders-inline.test.mjs web/sidebar-state.test.mjs web/freight-records.test.mjs web/freight-import.test.mjs web/rule-units.test.mjs web/policy-xlsx.test.mjs || fail '前端查询串、行级提示与页面 SSR 冒烟'
ok '前端查询串、行级提示与页面 SSR 冒烟'

step 'node --test mock/zhibang.test.mjs'
node --test mock/zhibang.test.mjs || fail 'mock/zhibang.test.mjs'
ok 'mock/zhibang.test.mjs'

step 'bash scripts/test-release-tags.sh（发布标签规则场景）'
bash scripts/test-release-tags.sh || fail '发布标签规则场景验证'
ok '发布标签规则场景验证'

step 'bash scripts/test-smoke-fail-path.sh（烟测失败路径）'
bash scripts/test-smoke-fail-path.sh || fail '烟测失败路径自测'
ok '烟测失败路径自测'

step 'cargo build'
cargo build || fail 'cargo build'
ok 'cargo build'

step 'MOCK_TEST_REQUIRE_BRIDGE=1 node --test mock/contract-flow.test.mjs'
MOCK_TEST_REQUIRE_BRIDGE=1 node --test mock/contract-flow.test.mjs ||
  fail '强制三层 e2e（MOCK_TEST_REQUIRE_BRIDGE=1）'
ok '强制三层 e2e（MOCK_TEST_REQUIRE_BRIDGE=1）'

printf '\n== 全部检查通过\n'
