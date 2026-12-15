#!/usr/bin/env bash
# 校验 CI 保存的镜像归档并加载，核对归档 SHA-256、镜像配置 ID、平台、标签、
# 镜像内外程序 SHA-256、--version 以及内置程序的静态 ELF 属性。
# 用法：verify-image-archive.sh <归档> <归档SHA256> <镜像配置ID> <程序SHA256> <提交SHA> <版本> [镜像标签]
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/toolchain.env

archive=${1:?缺少镜像归档}
expected_archive=${2:?缺少归档 SHA-256}
expected_image_id=${3:?缺少镜像配置 ID}
expected_binary=${4:?缺少程序 SHA-256}
expected_revision=${5:?缺少提交 SHA}
expected_version=${6:?缺少版本}
tag=${7:-sales-ordering:verified}
engine=${ENGINE:-docker}

fail() {
  printf '镜像归档校验失败：%s\n' "$*" >&2
  exit 1
}

command -v "$engine" >/dev/null 2>&1 || fail "找不到容器引擎 $engine"
command -v readelf >/dev/null 2>&1 || fail "缺少 readelf（binutils）"
[ -f "$archive" ] || fail "找不到归档 $archive"

actual_archive=$(sha256sum "$archive" | awk 'NR == 1 {print $1}')
[ "$actual_archive" = "$expected_archive" ] ||
  fail "归档 SHA-256 不符：实际 $actual_archive，期望 $expected_archive"
tar -tf "$archive" >/dev/null 2>&1 || fail "归档损坏或不是有效 tar：$archive"

"$engine" load -i "$archive" >/dev/null
if ! "$engine" image inspect "$tag" >/dev/null 2>&1; then
  fail "归档加载后缺少标签 $tag"
fi
actual_image_id=$("$engine" image inspect -f '{{.Id}}' "$tag")
[ "$actual_image_id" = "$expected_image_id" ] ||
  fail "镜像配置 ID 不符：实际 $actual_image_id，期望 $expected_image_id"
platform=$("$engine" image inspect -f '{{.Os}}/{{.Architecture}}' "$tag")
[ "$platform" = "linux/amd64" ] || fail "镜像平台不符：$platform"
actual_revision=$("$engine" image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$tag")
[ "$actual_revision" = "$expected_revision" ] ||
  fail "镜像 revision 标签不符：实际 $actual_revision，期望 $expected_revision"
actual_version=$("$engine" image inspect -f '{{index .Config.Labels "org.opencontainers.image.version"}}' "$tag")
[ "$actual_version" = "$expected_version" ] ||
  fail "镜像 version 标签不符：实际 $actual_version，期望 $expected_version"
actual_base=$("$engine" image inspect -f '{{index .Config.Labels "org.opencontainers.image.base.name"}}' "$tag")
[ "$actual_base" = "$UBUNTU_IMAGE" ] ||
  fail "镜像基础镜像标签不符：实际 $actual_base，期望 $UBUNTU_IMAGE"
actual_user=$("$engine" image inspect -f '{{.Config.User}}' "$tag")
[ "$actual_user" = "10001:10001" ] ||
  fail "镜像运行用户不符：实际 $actual_user，期望 10001:10001"
actual_entrypoint=$("$engine" image inspect -f '{{json .Config.Entrypoint}}' "$tag")
[ "$actual_entrypoint" = '["/usr/local/bin/sales-ordering"]' ] ||
  fail "镜像入口不符：$actual_entrypoint"

actual_binary=$("$engine" run --rm --network none --entrypoint sha256sum "$tag" /usr/local/bin/sales-ordering | awk 'NR == 1 {print $1}')
[ "$actual_binary" = "$expected_binary" ] ||
  fail "镜像内程序 SHA-256 不符：实际 $actual_binary，期望 $expected_binary"
reported_version=$("$engine" run --rm --network none "$tag" --version)
[ "$reported_version" = "$expected_version" ] ||
  fail "镜像内程序 --version 不符：实际 $reported_version，期望 $expected_version"

work=$(mktemp -d "${TMPDIR:-/tmp}/sales-image-check.XXXXXX")
cleanup() {
  if [ -n "${cid:-}" ]; then "$engine" rm -f "$cid" >/dev/null 2>&1 || true; fi
  rm -rf "$work"
}
trap cleanup EXIT
cid=$("$engine" create "$tag" /bin/true)
"$engine" cp "$cid:/usr/local/bin/sales-ordering" "$work/sales-go" >/dev/null
bash scripts/check-static-elf.sh "$work/sales-go"
if [ "${REQUIRE_BUILDINFO:-0}" = 1 ]; then
  command -v go >/dev/null 2>&1 || fail "缺少 Go，无法核对镜像内 buildinfo"
  go version -m "$work/sales-go" > "$work/sales-go.buildinfo"
  for expected in \
    $'\tbuild\tCGO_ENABLED=1' $'\tbuild\tGOARCH=amd64' $'\tbuild\tGOOS=linux' \
    $'\tbuild\tGOAMD64=v1' $'\tbuild\t-tags=netgo' $'\tbuild\t-trimpath=true'; do
    grep -Fqx "$expected" "$work/sales-go.buildinfo" ||
      fail "镜像内 buildinfo 缺少：$expected"
  done
  [ -f target/sales-go.buildinfo ] || fail "缺少构件 buildinfo 记录"
  tail -n +2 target/sales-go.buildinfo > "$work/candidate.buildinfo"
  tail -n +2 "$work/sales-go.buildinfo" > "$work/extracted.buildinfo"
  cmp -s "$work/candidate.buildinfo" "$work/extracted.buildinfo" ||
    fail "镜像内 Go buildinfo 与构建记录不一致"
fi
"$engine" run --rm --network none --entrypoint sh "$tag" -c \
  '! command -v go >/dev/null 2>&1 && ! command -v gcc >/dev/null 2>&1 && ! command -v musl-gcc >/dev/null 2>&1' ||
  fail "运行镜像内出现构建工具链"

printf '镜像归档校验通过：archive_sha256=%s image_id=%s binary_sha256=%s revision=%s version=%s base_image=%s user=%s platform=%s tag=%s\n' \
  "$actual_archive" "$actual_image_id" "$actual_binary" "$actual_revision" "$actual_version" "$actual_base" "$actual_user" "$platform" "$tag"
