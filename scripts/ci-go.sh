#!/usr/bin/env bash
# 在原生 linux/amd64 上构建唯一的静态 musl 候选，并以同一制品完成竞态、
# musl 非竞态与三层回归。生产候选只执行一次 go build。
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/toolchain.env

mkdir -p target
bash scripts/check-toolchain.sh

export GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=musl-gcc GOTOOLCHAIN=local
export SALES_TEST_GO_BIN="$PWD/target/sales-go"
: "${MOCK_TEST_BRIDGE_BIN:?请指定 MOCK_TEST_BRIDGE_BIN 为模拟 Bridge 可执行文件的绝对路径}"
MOCK_TEST_BRIDGE_BIN=$(cd "$(dirname "$MOCK_TEST_BRIDGE_BIN")" && pwd)/$(basename "$MOCK_TEST_BRIDGE_BIN")
export MOCK_TEST_BRIDGE_BIN
test -x "$MOCK_TEST_BRIDGE_BIN"
test -s web/dist/index.html
test -s web/private/manual/authz.json
gcc --version | head -1
musl-gcc --version | head -1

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
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$ ]] ||
  { echo "VERSION 无效：$version" >&2; exit 1; }

build_info=target/sales-go.buildinfo
build_log="$PWD/target/sales-go.build.log"
link_summary=target/sales-go.link.txt
build_dir=$PWD
buildvcs=false
require_clean_vcs=false
if [[ -n "$(git status --porcelain=v1 --untracked-files=normal)" ]]; then
  if [[ -n ${GITHUB_ACTIONS:-} ]]; then
    echo '官方 Runner 必须从干净检出构建候选。' >&2
    exit 1
  fi
  echo '本地工作树含未提交改动：仅生成无 VCS 戳的本地候选，不用于发布。' >&2
elif [[ -d .git ]]; then
  buildvcs=true
  require_clean_vcs=true
else
  snapshot=$(mktemp -d "$PWD/target/vcs-build.XXXXXX")
  git clone --no-local --shared --quiet "$PWD" "$snapshot/src"
  git -C "$snapshot/src" checkout --quiet --detach "$candidate_commit"
  build_dir=$snapshot/src
  buildvcs=true
  require_clean_vcs=true
fi

(
  cd "$build_dir"
  go build -x -mod=readonly -trimpath -buildvcs="$buildvcs" -tags netgo \
    -ldflags "-linkmode external -extldflags -static -X main.version=$version" \
    -o "$SALES_TEST_GO_BIN" ./cmd/sales
) >"$build_log" 2>&1 || {
  tail -n 120 "$build_log" >&2
  exit 1
}

test "$("$SALES_TEST_GO_BIN" --version)" = "$version"
go version -m target/sales-go | tee "$build_info"
bash scripts/check-static-elf.sh target/sales-go

link_preview=$(mktemp "$PWD/target/sales-go.link.XXXXXX")
(
  cd "$build_dir"
  go build -n -mod=readonly -trimpath -buildvcs="$buildvcs" -tags netgo \
    -ldflags "-linkmode external -extldflags -static -X main.version=$version" \
    ./cmd/sales
) >"$link_preview" 2>&1 || {
  tail -n 80 "$link_preview" >&2
  rm -f "$link_preview"
  exit 1
}
link_command=$(grep -F -- '-linkmode external -extldflags -static' "$link_preview" |
  grep -F '/link ' | tail -1 || true)
if [[ -z "$link_command" ]] || ! grep -Fq -- '-extld=musl-gcc' <<<"$link_command"; then
  echo '未从链接记录确认 musl-gcc 外部静态链接。' >&2
  tail -n 40 "$link_preview" >&2
  rm -f "$link_preview"
  exit 1
fi
logged_link=$(grep -F -- '-linkmode external -extldflags -static' "$build_log" |
  grep -F '/link ' | tail -1 || true)
if [[ -n "$logged_link" ]]; then
  if ! grep -Fq -- '-extld=musl-gcc' <<<"$logged_link"; then
    echo '实际构建日志的链接命令未使用 musl-gcc。' >&2
    rm -f "$link_preview"
    exit 1
  fi
  link_source=build-log
  link_record=$logged_link
else
  link_source=go-build-n-cache-hit
  link_record=$link_command
fi

candidate_path=$(sed -n 's/^[[:space:]]*path[[:space:]]\{1,\}//p' "$build_info" | head -1)
candidate_revision=$(sed -n 's/^[[:space:]]*build[[:space:]]\{1,\}vcs\.revision=//p' "$build_info" | head -1)
sqlite_version=$(go list -m -f '{{.Version}}' github.com/mattn/go-sqlite3)
[[ "$candidate_path" == "github.com/Woveln/erp-sales-ordering/cmd/sales" ]] ||
  { echo "Go 产物入口包不符。" >&2; exit 1; }
grep -Eq '^[[:space:]]*build[[:space:]]+CGO_ENABLED=1$' "$build_info"
grep -Eq '^[[:space:]]*build[[:space:]]+GOARCH=amd64$' "$build_info"
grep -Eq '^[[:space:]]*build[[:space:]]+GOOS=linux$' "$build_info"
grep -Eq '^[[:space:]]*build[[:space:]]+GOAMD64=v1$' "$build_info"
grep -Eq '^[[:space:]]*build[[:space:]]+-tags=netgo$' "$build_info"
grep -Eq '^[[:space:]]*build[[:space:]]+-trimpath=true$' "$build_info"
grep -Eq "^[[:space:]]*dep[[:space:]]+github\.com/mattn/go-sqlite3[[:space:]]+${sqlite_version}([[:space:]]|$)" "$build_info"
if grep -q -- '-lsqlite3' "$build_log"; then
  echo '构建日志出现系统 libsqlite3 链接，拒绝替换内置静态 SQLite。' >&2
  exit 1
fi
if [[ $require_clean_vcs == true ]]; then
  test "$candidate_revision" = "$candidate_commit"
  if [[ -n ${GITHUB_SHA:-} ]]; then
    test "$candidate_revision" = "$GITHUB_SHA"
  fi
  grep -Eq '^[[:space:]]*build[[:space:]]+vcs\.modified=false$' "$build_info"
fi
{
  printf 'build_mode=%s\n' "$(if [[ $buildvcs == true ]]; then echo clean-vcs; else echo local-uncommitted; fi)"
  printf 'GOOS=linux\nGOARCH=amd64\nGOAMD64=v1\nCGO_ENABLED=1\nCC=musl-gcc\nTAGS=netgo\n'
  printf 'LDFLAGS=-linkmode external -extldflags -static -X main.version=%s\n' "$version"
  printf 'sqlite_driver_version=%s\n' "$sqlite_version"
  printf 'link_source=%s\n' "$link_source"
  printf 'link_command=%s\n' "$link_record"
  printf 'musl_gcc_compile_lines=%s\n' "$(grep -c 'musl-gcc' "$build_log" || true)"
  grep 'musl-gcc' "$build_log" | tail -n 3 || true
} >"$link_summary"
rm -f "$link_preview"
grep -Fq -- '-extld=musl-gcc' <<<"$link_record" ||
  { echo '链接记录未确认 musl-gcc 外部链接器。' >&2; exit 1; }
grep -Fq -- '-linkmode external' <<<"$link_record" ||
  { echo '链接记录未确认外部链接模式。' >&2; exit 1; }
grep -Fq -- '-extldflags -static' <<<"$link_record" ||
  { echo '链接记录未确认静态链接参数。' >&2; exit 1; }

shasum -a 256 target/sales-go > target/sales-go.sha256
cat target/sales-go.sha256

# 固定本机 loopback 的 Bridge；所有服务均用本次唯一 Go 产物。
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

export CATALOG_TEST_BRIDGE_URL="$bridge" CATALOG_TEST_BRIDGE_TOKEN=mock-bridge-token
run_suite() {
  local name=$1 log="$reference/$1.log" started=$SECONDS
  shift
  echo "开始 $name"
  if ! "$@" >"$log" 2>&1 || grep -Eq -- '--- SKIP:|^# SKIP|^ok .* # SKIP' "$log"; then
    grep -E -- '--- (FAIL|SKIP):|^not ok| # SKIP' "$log" | head -40 >&2 || true
    if grep -q -- '--- FAIL: TestContractMockParity' "$log"; then
      echo "TestContractMockParity failure context:" >&2
      awk '/--- FAIL: TestContractMockParity/{start=NR-20} NR>=start && NR<=start+120{print}' "$log" >&2 || true
    fi
    tail -80 "$log" >&2
    return 1
  fi
  echo "$name 通过，用时 $((SECONDS-started)) 秒"
}
# Daily and manual runs exercise the entire suite with both toolchains.
if [[ ${CI_SCOPE:-full} == core ]]; then
  cases='^Test(ConfiguredLANBridge|ContractMockParity|VerifiedContractDirectReplay|ShippingSimulatedBridgeReadWriteUnavailable|ShippingCapabilitiesListFailClosedAndStrictIDs|ApprovalEvidence|WiringApprovalOverlap|SplitGiftHistoryPrivacyAndManualZero)$'
  run_suite core go test -mod=readonly -count=1 -tags netgo -trimpath \
    -ldflags "-linkmode external -extldflags -static" -v -run "$cases" ./internal/sales
  for required in ConfiguredLANBridge VerifiedContractDirectReplay ContractMockParity WiringApprovalOverlap; do
    grep -q "^--- PASS: Test$required " "$reference/core.log" || { echo "缺少关键回归 $required" >&2; exit 1; }
  done
else
  run_suite race env CC=gcc go test -mod=readonly -race -count=1 -v ./...
  run_suite musl go test -mod=readonly -count=1 -tags netgo \
    -ldflags "-linkmode external -extldflags -static" -v ./...
fi
unset MOCK_TEST_SALES_URL
run_suite flow env MOCK_TEST_SALES_BIN="$SALES_TEST_GO_BIN" MOCK_TEST_REQUIRE_BRIDGE=1 \
  node --test --test-reporter=tap mock/contract-flow.test.mjs
shasum -a 256 -c target/sales-go.sha256
