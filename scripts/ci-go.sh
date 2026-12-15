#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export CGO_ENABLED=1 CC=gcc GOTOOLCHAIN=local
mkdir -p target
export SALES_TEST_GO_BIN="$PWD/target/sales-go"
: "${MOCK_TEST_BRIDGE_BIN:?请指定 MOCK_TEST_BRIDGE_BIN 为模拟 Bridge 可执行文件的绝对路径}"
MOCK_TEST_BRIDGE_BIN=$(cd "$(dirname "$MOCK_TEST_BRIDGE_BIN")" && pwd)/$(basename "$MOCK_TEST_BRIDGE_BIN")
export MOCK_TEST_BRIDGE_BIN
test -x "$MOCK_TEST_BRIDGE_BIN"
test -s web/dist/index.html
test -s web/private/manual/authz.json
go version
gcc --version
unformatted=$(gofmt -l assets.go cmd internal)
if [[ -n "$unformatted" ]]; then
  printf '需 gofmt 格式化：\n%s\n' "$unformatted" >&2
  exit 1
fi
go mod download
go mod verify
git diff --exit-code HEAD -- go.mod go.sum
go vet -mod=readonly ./...
candidate_commit=$(git rev-parse HEAD)
version=$(tr -d '[:space:]' < VERSION)
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$ ]] || { echo "VERSION 无效：$version" >&2; exit 1; }
build_root=$PWD
if [[ -n "$(git status --porcelain=v1 --untracked-files=normal)" ]]; then
  if [[ -n ${GITHUB_ACTIONS:-} ]]; then exit 1; fi
  go build -mod=readonly -trimpath -ldflags "-X main.version=$version" -o "$SALES_TEST_GO_BIN" ./cmd/sales
  build_root=''
elif [[ ! -d .git ]]; then
  build_root=$(mktemp -d "$PWD/target/vcs-build.XXXXXX")
  git clone --no-local --shared --quiet "$PWD" "$build_root/src"
  git -C "$build_root/src" checkout --quiet --detach "$candidate_commit"
  build_root=$build_root/src
fi
if [[ -n $build_root ]]; then
  cd "$build_root"
  go build -mod=readonly -trimpath -buildvcs=true -ldflags "-X main.version=$version" -o "$SALES_TEST_GO_BIN" ./cmd/sales
  cd - >/dev/null
fi
test "$("$SALES_TEST_GO_BIN" --version)" = "$version"
go version -m "$SALES_TEST_GO_BIN" | tee target/sales-go.buildinfo
candidate_revision=$(sed -n 's/^[[:space:]]*build[[:space:]]\{1,\}vcs\.revision=//p' target/sales-go.buildinfo | head -1)
candidate_path=$(sed -n 's/^[[:space:]]*path[[:space:]]\{1,\}//p' target/sales-go.buildinfo | head -1)
if [[ -n $build_root ]]; then
  test "$candidate_revision" = "$candidate_commit"
  test "$candidate_revision" = "${GITHUB_SHA:-$candidate_commit}"
  grep -Eq '^[[:space:]]*build[[:space:]]+vcs\.modified=false$' target/sales-go.buildinfo
fi
[[ "$candidate_path" == "github.com/Woveln/erp-sales-ordering/cmd/sales" ]] || { echo "Go 产物入口包不符。" >&2; exit 1; }
grep -Eq '^[[:space:]]*build[[:space:]]+CGO_ENABLED=1$' target/sales-go.buildinfo
shasum -a 256 target/sales-go > target/sales-go.sha256
cat target/sales-go.sha256

# 固定本机 loopback 的 Bridge；所有服务均用本次 Go 产物。
reference=$(mktemp -d "$PWD/target/go-stack.XXXXXX")
cleanup() {
  if [[ -f "$reference/manifest.json" ]]; then
    node mock/e2e-stack.mjs stop "$reference" || true
  fi
  rm -rf "$reference"
}
trap cleanup EXIT
node mock/e2e-stack.mjs start --sales-bin "$SALES_TEST_GO_BIN" --data-dir "$reference"
export CONTRACT_TEST_STACK_MANIFEST="$reference/manifest.json"
bridge=$(node -p 'require(process.env.CONTRACT_TEST_STACK_MANIFEST).bridge')
CATALOG_TEST_BRIDGE_URL="$bridge" CATALOG_TEST_BRIDGE_TOKEN=mock-bridge-token \
  go test -mod=readonly -race -count=1 -v ./... 2>&1 | tee "$reference/go.log"
if grep -q -- '--- SKIP:' "$reference/go.log"; then
  exit 1
fi

unset MOCK_TEST_SALES_URL
MOCK_TEST_SALES_BIN="$SALES_TEST_GO_BIN" MOCK_TEST_REQUIRE_BRIDGE=1 \
  node --test --test-reporter=tap mock/contract-flow.test.mjs | tee "$reference/flow.tap"
if grep -Eq '^# SKIP|^ok .* # SKIP' "$reference/flow.tap"; then
  echo '三层回归不得跳过用例。' >&2
  exit 1
fi
shasum -a 256 -c target/sales-go.sha256
