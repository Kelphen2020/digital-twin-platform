#!/bin/bash
# bench.sh — reproducible performance baseline for the /overview endpoint.
#
#   ./scripts/bench.sh [events] [port]
#
# Spins up a throwaway PostgreSQL container, seeds `events` rows (default 200000
# spread over 30 days), starts the API against it, then measures:
#   1. /overview latency for each window (1h / 24h / 7d)
#   2. ingest throughput + latency via scripts/load.py
#   3. the raw SQL plan of the histogram query (EXPLAIN ANALYZE)
#
# Everything is torn down afterwards unless KEEP=1 is set.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
EVENTS="${1:-200000}"
PORT="${2:-18099}"
NAME="dtp-bench-pg"
PGPORT="${BENCH_PG_PORT:-55450}"
PGURL="postgres://twin:twin@127.0.0.1:$PGPORT/twin?sslmode=disable"
IMAGE="${POSTGIS_IMAGE:-docker.m.daocloud.io/postgis/postgis:16-3.4}"
GO="${GO:-$ROOT/../.toolchains/go/bin/go}"
[ -x "$GO" ] || GO="$(command -v go)"

cleanup() {
  [ "${KEEP:-0}" = "1" ] && { echo "KEEP=1: leaving container $NAME and API on :$PORT"; return; }
  lsof -ti tcp:"$PORT" 2>/dev/null | xargs -r kill 2>/dev/null
  docker rm -f "$NAME" >/dev/null 2>&1
}
trap cleanup EXIT

command -v docker >/dev/null 2>&1 || { echo "docker is required" >&2; exit 1; }
docker ps >/dev/null 2>&1 || { echo "docker daemon is not running" >&2; exit 1; }

echo "== 1/5 starting PostgreSQL ($IMAGE)"
docker rm -f "$NAME" >/dev/null 2>&1
docker run -d --name "$NAME" -e POSTGRES_USER=twin -e POSTGRES_PASSWORD=twin -e POSTGRES_DB=twin \
  -p "127.0.0.1:$PGPORT:5432" "$IMAGE" >/dev/null || exit 1
for _ in $(seq 1 90); do
  docker exec "$NAME" psql -U twin -d twin -tAc 'SELECT 1' >/dev/null 2>&1 && break
  sleep 2
done
sleep 4

echo "== 2/5 building API and applying migrations"
( cd "$ROOT/services/api" && "$GO" build -o bin/api ./cmd/server ) || exit 1
( cd "$ROOT/services/api" && PORT=18098 AUTH_MODE=on JWT_SECRET=bench DATABASE_URL="$PGURL" \
    timeout 20 ./bin/api >/tmp/bench-migrate.log 2>&1 )
echo "   migrations applied"

echo "== 3/5 seeding $EVENTS events (30 days, tenant=default)"
START=$(date +%s)
docker exec -i "$NAME" psql -U twin -d twin -q <<SQL
INSERT INTO events (id, camera_id, camera_code, camera_name, type, severity, confidence,
                    x, y, z, occurred_at, status, payload, tenant_id)
SELECT 'evt_bench_' || g, 'cam_001', 'CAM-001', '东门入口',
       (ARRAY['intrusion','loitering','crowd'])[1 + (g % 3)],
       (ARRAY['info','warn','critical'])[1 + (g % 3)],
       0.9, 0, 0, 0,
       now() - (g % 30) * interval '1 day' - (g % 1440) * interval '1 minute',
       'new', '{}'::jsonb, 'default'
FROM generate_series(1, $EVENTS) g;
VACUUM (ANALYZE) events;
SQL
echo "   seeded in $(( $(date +%s) - START ))s"
ROWS=$(docker exec "$NAME" psql -U twin -d twin -tAc 'SELECT count(*) FROM events' | tr -d ' ')
echo "   events rows: $ROWS"

echo "== 4/5 starting API on :$PORT against the seeded database"
( cd "$ROOT/services/api" && nohup env PORT="$PORT" AUTH_MODE=on JWT_SECRET=bench \
    DATABASE_URL="$PGURL" REPLICA_ID=bench ./bin/api >/tmp/bench-api.log 2>&1 & )
for _ in $(seq 1 40); do
  curl -sf "http://127.0.0.1:$PORT/api/health" 2>/dev/null | grep -q '"status":"ok"' && break
  sleep 1
done
TOKEN=$(curl -s -X POST "http://127.0.0.1:$PORT/api/auth/login" -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"Admin@123456"}' | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])' 2>/dev/null)
[ -n "$TOKEN" ] || { echo "login failed" >&2; exit 1; }

echo
echo "== /overview latency (5 samples each, seconds)"
for w in 1h 24h 7d; do
  printf '  window=%-4s ' "$w"
  for _ in 1 2 3 4 5; do
    curl -s -o /dev/null -w '%{time_total} ' \
      "http://127.0.0.1:$PORT/api/tenants/default/overview?window=$w" \
      -H "Authorization: Bearer $TOKEN"
  done
  echo
done

echo
echo "== ingest throughput (200 QPS x 5s)"
API_TOKEN="$TOKEN" python3 "$ROOT/scripts/load.py" --api-base "http://127.0.0.1:$PORT" \
  --qps 200 --duration 5 2>&1 | grep -E 'achieved|latency|accepted|RESULT'

echo
echo "== histogram SQL plan (24h window)"
docker exec "$NAME" psql -U twin -d twin -tAc \
  "EXPLAIN (ANALYZE) SELECT date_bin(make_interval(secs => 3600), occurred_at, now() - interval '24 hours') AS b, count(*) FROM events WHERE tenant_id='default' AND occurred_at >= now() - interval '24 hours' AND occurred_at <= now() GROUP BY b" \
  2>/dev/null | grep -E 'Scan|Execution Time'

echo
echo "== 5/5 done"
