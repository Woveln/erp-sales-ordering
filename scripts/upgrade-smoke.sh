#!/usr/bin/env bash
# 使用已验证镜像验证：合成 0024 升级到 0027、重启保留、历史数据、旧运费归档、
# 件价 180 / 包价 11 删除包价保留件价、0026/0027 表不回填，以及空库首次迁移与重启。
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/toolchain.env

image=${1:?缺少开单镜像}
bridge=${BRIDGE_IMAGE:?缺少固定 Bridge 镜像}
name="sales-upgrade-$$-$RANDOM"
empty_name="sales-empty-$$-$RANDOM"
dir=$(mktemp -d "$PWD/target/upgrade.XXXXXX")

cleanup() {
  docker rm -f "$name" "$name-bridge" "$name-mock" "$empty_name" >/dev/null 2>&1 || true
  docker volume rm "$name" "$name-empty" >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT

wait_health() {
  local container=$1 port=$2
  for attempt in $(seq 1 120); do
    if docker exec "$container" curl -fsS "http://127.0.0.1:${port}/api/health" >/dev/null 2>&1; then
      return 0
    fi
    if [ "$(docker inspect -f '{{.State.Running}}' "$container" 2>/dev/null)" != "true" ]; then
      docker logs "$container" >&2 || true
      echo "${container} 在健康检查前退出" >&2
      return 1
    fi
    sleep 0.5
  done
  docker logs "$container" >&2 || true
  echo "${container} 在 60 秒内未就绪" >&2
  return 1
}

docker volume create "$name" >/dev/null
docker run -d --name "$name-mock" --network none -v "$name:/data" \
  -v "$PWD/mock:/mock:ro" -v "$PWD/migrations:/migrations:ro" \
  -e MOCK_DEFAULT_CATALOG=1 "$NODE_IMAGE" node /mock/zhibang.mjs >/dev/null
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
wait_health "$name" 3082
for attempt in $(seq 1 100); do
  if docker exec "$name" curl -fsS http://127.0.0.1:3095/health >/dev/null 2>&1 &&
    docker exec "$name" curl -fsS http://127.0.0.1:3096/healthz >/dev/null 2>&1; then
    break
  fi
  [ "$attempt" -eq 100 ] && { echo '模拟智邦或 Bridge 未就绪。' >&2; exit 1; }
  sleep 0.2
done
docker exec "$name" sh -ec 'test "$(cat /tmp/sales-port)" = 3082 && test "$(date +%z)" = +0800 && test ! -e /data/sales.sqlite && test -s /app/web/private/manual/authz.json && test -s /app/web/dist/index.html'

docker exec -i "$name-mock" node --input-type=module - pre /data/data/sales.sqlite /migrations \
  < scripts/upgrade-smoke.mjs
docker exec -i "$name-mock" node --input-type=module - check \
  < scripts/upgrade-smoke.mjs

docker restart "$name" >/dev/null
wait_health "$name" 3082
docker exec -i "$name-mock" node --input-type=module - after-restart \
  < scripts/upgrade-smoke.mjs

docker stop "$name" >/dev/null
docker exec "$name-mock" test ! -e /data/sales.sqlite
docker cp "$name:/data/data/sales.sqlite" "$dir/upgraded.sqlite"
node scripts/upgrade-smoke.mjs verify "$dir/upgraded.sqlite"

# 空库首次建表，再重启已升级到 0027 的同一数据卷。
docker volume create "$name-empty" >/dev/null
docker run -d --name "$empty_name" --network none -v "$name-empty:/data" \
  -e SALES_PORT=3083 -e TZ=Asia/Shanghai \
  "$image" --mode demo --port 3083 --bind 127.0.0.1 --data-root /data >/dev/null
wait_health "$empty_name" 3083
docker exec "$empty_name" sh -ec 'test ! -e /data/sales.sqlite && test -s /data/data/sales.sqlite'
docker restart "$empty_name" >/dev/null
wait_health "$empty_name" 3083
docker exec "$empty_name" sh -ec 'test ! -e /data/sales.sqlite && test -s /data/data/sales.sqlite'
docker stop "$empty_name" >/dev/null
docker cp "$empty_name:/data/data/sales.sqlite" "$dir/empty.sqlite"
node scripts/upgrade-smoke.mjs empty "$dir/empty.sqlite"
