#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
image=${1:?缺少开单镜像}
bridge=${BRIDGE_IMAGE:?缺少固定 Bridge 镜像}
name="sales-upgrade-$$-$RANDOM"
dir=$(mktemp -d "$PWD/target/upgrade.XXXXXX")
cleanup() {
  docker rm -f "$name" "$name-bridge" "$name-mock" >/dev/null 2>&1 || true
  docker volume rm "$name" >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT
docker volume create "$name" >/dev/null
docker run -d --name "$name-mock" --network none -v "$name:/data" \
  -v "$PWD/mock:/mock:ro" -e MOCK_DEFAULT_CATALOG=1 node:22-bookworm-slim node /mock/zhibang.mjs >/dev/null
node scripts/upgrade-smoke.mjs seed "$dir/sales.sqlite"
docker exec "$name-mock" mkdir -p /data/data
docker cp "$dir/sales.sqlite" "$name-mock:/data/data/sales.sqlite"
docker exec "$name-mock" chown -R 10001:10001 /data
docker run -d --name "$name-bridge" --network "container:$name-mock" \
  -e ZB_BIND=127.0.0.1:3096 -e ZB_BASE_URL=http://127.0.0.1:3095 -e ZB_STATE_DIR=/tmp/bridge \
  -e ZB_WEB_USER=mock -e ZB_WEB_PASSWORD=mock-password -e ZB_API_USER=mock -e ZB_API_PASSWORD=mock-password \
  -e ZB_ACCESS_TOKEN=mock-bridge-token "$bridge" >/dev/null
hash=$(printf 'mock-sales-admin\n' | docker run --rm -i "$image" hash-admin-password)
docker run -d --name "$name" --network "container:$name-mock" -v "$name:/data" \
  -e SALES_ADMIN_PASSWORD_HASH="$hash" -e SALES_PORT=3000 -e SALES_DB_PATH=/data/sales.sqlite \
  -e SALES_WEB_DIST=/app/web/dist -e SALES_MANUAL_ROOT=/app/web/private -e TZ=Asia/Shanghai \
  -e ZHIBANG_URL=http://127.0.0.1:3096 -e ZHIBANG_BRIDGE_TOKEN=mock-bridge-token \
  "$image" --mode zhibang --port 3082 --data-root /data --bind 0.0.0.0 --insecure-http >/dev/null
for attempt in {1..50}; do
  if docker exec "$name" curl -fsS http://127.0.0.1:3082/api/health 2>/dev/null && \
    docker exec "$name" curl -fsS http://127.0.0.1:3096/healthz >/dev/null 2>&1; then break; fi
  sleep 0.3
done
docker exec "$name" sh -ec 'test "$(cat /tmp/sales-port)" = 3082 && test "$(date +%z)" = +0800 && test ! -e /data/sales.sqlite && test -s /app/web/private/manual/authz.json && test -s /app/web/dist/index.html'
docker exec -i "$name-mock" node --input-type=module - check < scripts/upgrade-smoke.mjs
docker stop "$name" >/dev/null
docker exec "$name-mock" test ! -e /data/sales.sqlite
docker cp "$name:/data/data/sales.sqlite" "$dir/upgraded.sqlite"
node scripts/upgrade-smoke.mjs verify "$dir/upgraded.sqlite"
