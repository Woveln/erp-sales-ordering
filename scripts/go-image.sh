#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export DOCKER_DEFAULT_PLATFORM=linux/amd64
shasum -a 256 -c target/sales-go.sha256
node --test web/chrome86-artifacts.test.mjs
node scripts/check-manual-package.mjs

image="sales-ordering:go-check-$$"
docker build --platform linux/amd64 --load --provenance=false --sbom=false \
  -f docker/go.Dockerfile -t "$image" .
trap 'docker image rm "$image" >/dev/null' EXIT

test "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$image")" = linux/amd64
binary=/usr/local/bin/sales-ordering
libraries=$(docker run --rm --entrypoint ldd "$image" "$binary")
printf '%s\n' "$libraries"
[[ "$libraries" == *libc.so.6* && "$libraries" != *'not found'* ]]
sed "s|target/sales-go|$binary|" target/sales-go.sha256 |
  docker run --rm -i --entrypoint sha256sum "$image" -c -
bash scripts/container-smoke.sh "$image"
