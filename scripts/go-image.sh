#!/usr/bin/env bash
# 将唯一静态候选装入固定基础镜像，核对镜像内外程序、运行限制与升级，并保留
# 可供本地或现场隔离验收的 target/verified.tar 归档。此脚本不重新编译 Go 程序。
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/toolchain.env

mkdir -p target
bash scripts/check-toolchain.sh
export DOCKER_DEFAULT_PLATFORM=linux/amd64
shasum -a 256 -c target/sales-go.sha256
go version -m target/sales-go | tee target/go-image.buildinfo
cmp -s target/sales-go.buildinfo target/go-image.buildinfo ||
  { echo '镜像构建前 Go buildinfo 与候选记录不一致。' >&2; exit 1; }
bash scripts/check-static-elf.sh target/sales-go
node --test web/chrome86-artifacts.test.mjs
node scripts/check-manual-package.mjs

commit=$(git rev-parse HEAD)
version=$(tr -d '[:space:]' < VERSION)
grep -Fq "ARG UBUNTU_IMAGE=$UBUNTU_IMAGE" Dockerfile ||
  { echo 'Dockerfile 默认基础镜像与 scripts/toolchain.env 不一致。' >&2; exit 1; }

image=sales-ordering:verified
binary=/usr/local/bin/sales-ordering
docker build --platform linux/amd64 --load --provenance=false --sbom=false \
  --build-arg "UBUNTU_IMAGE=$UBUNTU_IMAGE" \
  --label "org.opencontainers.image.source=https://github.com/Woveln/erp-sales-ordering" \
  --label "org.opencontainers.image.version=$version" \
  --label "org.opencontainers.image.revision=$commit" \
  --label "org.opencontainers.image.base.name=$UBUNTU_IMAGE" \
  -t "$image" .

test "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$image")" = linux/amd64
test "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.base.name"}}' "$image")" = "$UBUNTU_IMAGE"
test "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")" = "$commit"
test "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$image")" = "$version"

binary_sha=$(awk 'NR == 1 {print $1}' target/sales-go.sha256)
image_id=$(docker image inspect --format '{{.Id}}' "$image")

docker run --rm --network none --user 0:0 --entrypoint sha256sum "$image" "$binary" |
  tee target/go-image.sha256
inside_sha=$(awk 'NR == 1 {print $1}' target/go-image.sha256)
[ "$inside_sha" = "$binary_sha" ] ||
  { echo '镜像内程序 SHA-256 与候选不符。' >&2; exit 1; }
test "$(docker run --rm --network none "$image" --version)" = "$version"

extract=$(mktemp -d "$PWD/target/image-extract.XXXXXX")
container=$(docker create --network none --entrypoint /usr/bin/true "$image")
cleanup_extract() {
  docker rm -f "$container" >/dev/null 2>&1 || true
  rm -rf "$extract"
}
trap cleanup_extract EXIT
docker cp "$container:$binary" "$extract/sales-ordering" >/dev/null
bash scripts/check-static-elf.sh "$extract/sales-ordering"
go version -m "$extract/sales-ordering" > target/go-image-extracted.buildinfo
tail -n +2 target/sales-go.buildinfo > "$extract/candidate.buildinfo"
tail -n +2 target/go-image-extracted.buildinfo > "$extract/extracted.buildinfo"
cmp -s "$extract/candidate.buildinfo" "$extract/extracted.buildinfo" ||
  { echo '从镜像提取的程序 buildinfo 与候选不符。' >&2; exit 1; }
[ "$(shasum -a 256 "$extract/sales-ordering" | awk 'NR == 1 {print $1}')" = "$binary_sha" ]
docker run --rm --network none --entrypoint sh "$image" -c \
  '! command -v go >/dev/null 2>&1 && ! command -v gcc >/dev/null 2>&1 && ! command -v musl-gcc >/dev/null 2>&1' ||
  { echo '运行镜像内出现构建工具链。' >&2; exit 1; }

bash scripts/container-smoke.sh "$image"
SMOKE_FAILTEST_IMAGE="$image" bash scripts/test-smoke-fail-path.sh
bash scripts/upgrade-smoke.sh "$image"

shasum -a 256 -c target/sales-go.sha256
archive=target/verified.tar
docker save "$image" -o "$archive"
shasum -a 256 "$archive" > target/verified.tar.sha256
shasum -a 256 -c target/verified.tar.sha256
archive_sha=$(awk 'NR == 1 {print $1}' target/verified.tar.sha256)

{
  printf 'image=%s\n' "$image"
  printf 'image_id=%s\n' "$image_id"
  printf 'archive=%s\n' "$archive"
  printf 'archive_sha256=%s\n' "$archive_sha"
  printf 'commit=%s\n' "$commit"
  printf 'version=%s\n' "$version"
  printf 'platform=linux/amd64\n'
  printf 'base_image=%s\n' "$UBUNTU_IMAGE"
  printf 'binary_sha256=%s\n' "$binary_sha"
  printf 'go_version=go%s\n' "$GO_VERSION"
  printf 'musl_version=%s\n' "$MUSL_VERSION"
  printf 'musl_libc_a_sha256=%s\n' "$MUSL_LIBC_A_SHA256"
} | tee target/verified-provenance.txt

bash scripts/test-image-gates.sh

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  {
    printf '### Go 静态 musl 候选镜像\n'
    printf -- '- 提交：`%s`\n' "$commit"
    printf -- '- 镜像：`%s`（`%s`）\n' "$image" "$image_id"
    printf -- '- 归档：`%s`（SHA-256 `%s`）\n' "$archive" "$archive_sha"
    printf -- '- 镜像内静态程序 SHA-256：`%s`\n' "$binary_sha"
    printf -- '- 基础镜像：`%s`；工具链 Go %s / musl %s\n' "$UBUNTU_IMAGE" "$GO_VERSION" "$MUSL_VERSION"
    printf -- '- 平台：`linux/amd64`；静态 ELF、镜像内外摘要、容器烟测与升级烟测通过\n'
  } >>"$GITHUB_STEP_SUMMARY"
fi
