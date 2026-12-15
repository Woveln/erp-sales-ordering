#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export DOCKER_DEFAULT_PLATFORM=linux/amd64
shasum -a 256 -c target/sales-go.sha256
go version -m target/sales-go | tee target/go-image.buildinfo
node --test web/chrome86-artifacts.test.mjs
node scripts/check-manual-package.mjs

image="sales-ordering:go-check-$$"
docker build --platform linux/amd64 --load --provenance=false --sbom=false \
  -f docker/go.Dockerfile -t "$image" .
trap 'docker image rm "$image" >/dev/null' EXIT

test "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$image")" = linux/amd64
binary_sha=$(awk 'NR == 1 {print $1}' target/sales-go.sha256)
image_id=$(docker image inspect --format '{{.Id}}' "$image")
image_digests=$(docker image inspect --format '{{json .RepoDigests}}' "$image")
{
  printf 'image=%s\n' "$image"
  printf 'image_id=%s\n' "$image_id"
  printf 'repo_digests=%s\n' "$image_digests"
  printf 'binary_sha256=%s\n' "$binary_sha"
  printf 'platform=linux/amd64\n'
} | tee target/go-image-provenance.txt
binary=/usr/local/bin/sales-ordering
libraries=$(docker run --rm --entrypoint ldd "$image" "$binary")
printf '%s\n' "$libraries"
[[ "$libraries" == *libc.so.6* && "$libraries" != *'not found'* ]]
sed "s|target/sales-go|$binary|" target/sales-go.sha256 |
  docker run --rm -i --entrypoint sha256sum "$image" -c - | tee target/go-image.sha256
grep -Fqx "$binary: OK" target/go-image.sha256
inside_sha=$(docker run --rm --entrypoint sha256sum "$image" "$binary" | awk 'NR == 1 {print $1}')
[ "$inside_sha" = "$binary_sha" ]
bash scripts/container-smoke.sh "$image"

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  {
    printf '### Go 候选镜像\n'
    printf -- '- 镜像：`%s`\n' "$image"
    printf -- '- 镜像 ID：`%s`\n' "$image_id"
    printf -- '- RepoDigests：`%s`\n' "$image_digests"
    printf -- '- 镜像内 Go SHA-256：`%s`\n' "$binary_sha"
    printf -- '- 平台：`linux/amd64`；容器烟测通过；未推送\n'
  } >>"$GITHUB_STEP_SUMMARY"
fi
