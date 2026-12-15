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
go build -mod=readonly -trimpath -buildvcs=false -o "$SALES_TEST_GO_BIN" ./cmd/sales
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
