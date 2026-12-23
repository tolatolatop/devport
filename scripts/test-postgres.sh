#!/usr/bin/env bash
set -euo pipefail
export POSTGRES_PASSWORD
POSTGRES_PASSWORD="$(openssl rand -hex 24)"
container=$(docker run --rm -d --pull never -e POSTGRES_PASSWORD -e POSTGRES_DB=devport_test -p 127.0.0.1::5432 postgres:17-alpine)
trap 'docker stop --time 5 "$container" >/dev/null' EXIT
for i in {1..60}; do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d devport_test >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done
addr=$(docker port "$container" 5432/tcp | head -1)
export DP_TEST_DATABASE_URL="postgres://postgres:$POSTGRES_PASSWORD@$addr/devport_test?sslmode=disable"
"${GO:-go}" test -v -count=1 -run '^TestPostgresReplicas$' .
if [[ "${DP_TEST_BENCH:-0}" == 1 ]]; then
  "${GO:-go}" test -run '^$' -bench '^BenchmarkAppAuthorization$' -benchmem -count=2 .
fi
