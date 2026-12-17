#!/usr/bin/env bash
# 本地提交检查：前端构建与隔离、Go 格式/vet/竞态/迁移、三层回归。
# Go 程序须带真实 VCS 修订和干净标记；外部 Bridge 由 MOCK_TEST_BRIDGE_BIN 指定。
set -euo pipefail
cd "$(dirname "$0")/.."

step() { printf '\n== %s\n' "$1"; }
step '安装前端依赖'
if [ ! -d web/node_modules ]; then
  npm --prefix web ci --no-audit --no-fund
fi
step 'cd web && node build.mjs'
(cd web && node build.mjs)
step 'Chromium 86 与手册受控产物'
node --test --test-reporter=dot web/chrome86-artifacts.test.mjs
node scripts/check-manual-package.mjs
node --test --test-reporter=dot scripts/check-manual-package.test.mjs web/manual.test.mjs web/manual-client.test.mjs
step '前端查询串、行级提示、运费和页面冒烟'
node --test --test-reporter=dot web/shipping-selection.test.mjs web/query.test.mjs web/pages-smoke.test.mjs web/order-lines.test.mjs web/order-discount.test.mjs web/orders-inline.test.mjs web/sidebar-state.test.mjs web/freight-records.test.mjs web/freight-import.test.mjs web/rule-units.test.mjs web/policy-xlsx.test.mjs web/customer-policy-details.test.mjs web/customer-policy-grid.test.mjs web/policy-editor-state.test.mjs web/session-refresh.test.mjs web/customer-policy-overview.test.mjs web/policy-schema.test.mjs web/mixed-warehouse-roles.test.mjs
step 'mock 服务与发布标签规则'
node --test --test-reporter=dot mock/zhibang.test.mjs
bash scripts/test-release-tags.sh
bash scripts/test-smoke-fail-path.sh
step '运行时草稿并发与宿主校验回归'
node --test --test-reporter=dot scripts/runtime-drafts.test.mjs
step 'Go 检查、迁移和三层回归'
bash scripts/ci-go.sh
printf '\n== 全部检查通过\n'
