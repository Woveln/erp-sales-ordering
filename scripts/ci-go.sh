#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export CGO_ENABLED=1 CC=gcc GOTOOLCHAIN=local
export SALES_TEST_RUST_BIN="$PWD/target/debug/sales-ordering"
export SALES_TEST_GO_BIN="$PWD/target/sales-go"
test -x "$SALES_TEST_RUST_BIN"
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
if [[ -n "$(git status --porcelain=v1 --untracked-files=normal)" ]]; then
  printf '构建带 VCS 戳的 Go 产物前工作树必须干净。\n' >&2
  exit 1
fi
candidate_commit=$(git rev-parse HEAD)
build_root=$PWD
if [[ ! -d .git ]]; then
  build_root=$(mktemp -d "$PWD/target/vcs-build.XXXXXX")
  git clone --no-local --shared --quiet "$PWD" "$build_root/src"
  git -C "$build_root/src" checkout --quiet --detach "$candidate_commit"
  build_root=$build_root/src
fi
(
  cd "$build_root"
  go build -mod=readonly -trimpath -buildvcs=true -o "$SALES_TEST_GO_BIN" ./cmd/sales
)
go version -m "$SALES_TEST_GO_BIN" | tee target/sales-go.buildinfo
candidate_revision=$(sed -n 's/^[[:space:]]*build[[:space:]]\{1,\}vcs\.revision=//p' target/sales-go.buildinfo | head -1)
candidate_path=$(sed -n 's/^[[:space:]]*path[[:space:]]\{1,\}//p' target/sales-go.buildinfo | head -1)
if [[ "$candidate_revision" != "$candidate_commit" ]]; then
  printf 'Go 产物 VCS 修订 %s 与当前提交 %s 不一致。\n' "$candidate_revision" "$candidate_commit" >&2
  exit 1
fi
if [[ "$candidate_path" != "github.com/Woveln/erp-sales-ordering/cmd/sales" ]]; then
  printf 'Go 产物入口包不符：%s\n' "$candidate_path" >&2
  exit 1
fi
grep -Eq '^[[:space:]]*build[[:space:]]+CGO_ENABLED=1$' target/sales-go.buildinfo
grep -Eq '^[[:space:]]*build[[:space:]]+vcs.modified=false$' target/sales-go.buildinfo
shasum -a 256 target/sales-go > target/sales-go.sha256
cat target/sales-go.sha256

reference=$(mktemp -d "$PWD/target/rust-stack.XXXXXX")
cleanup() {
  if [[ -f "$reference/manifest.json" ]]; then
    node mock/e2e-stack.mjs stop "$reference"
  fi
  rm -rf "$reference"
}
trap cleanup EXIT
node mock/e2e-stack.mjs start --sales-bin "$SALES_TEST_RUST_BIN" --data-dir "$reference"
export CONTRACT_TEST_STACK_MANIFEST="$reference/manifest.json"
bridge=$(node -p 'require(process.env.CONTRACT_TEST_STACK_MANIFEST).bridge')
CATALOG_TEST_BRIDGE_URL="$bridge" CATALOG_TEST_BRIDGE_TOKEN=mock-bridge-token \
  go test -mod=readonly -race -count=1 -v ./...

unset MOCK_TEST_SALES_URL
MOCK_TEST_SALES_BIN="$SALES_TEST_GO_BIN" MOCK_TEST_REQUIRE_BRIDGE=1 \
  node --test mock/contract-flow.test.mjs
shasum -a 256 -c target/sales-go.sha256
