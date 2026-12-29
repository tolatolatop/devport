#!/usr/bin/env bash
set -euo pipefail

password="$(openssl rand -hex 24)"
case "${1:-}" in
  postgres)
    export POSTGRES_PASSWORD="$password"
    container=$(docker run --rm -d --pull never -e POSTGRES_PASSWORD -e POSTGRES_DB=devport_test -p 127.0.0.1::5432 postgres:17-alpine)
    port=5432
    ready=(pg_isready -h 127.0.0.1 -U postgres -d devport_test)
    ;;
  mysql)
    export MYSQL_PASSWORD="$password"
    container=$(docker run --rm -d --pull never -e MYSQL_RANDOM_ROOT_PASSWORD=yes -e MYSQL_DATABASE=devport_test -e MYSQL_USER=devport -e MYSQL_PASSWORD -p 127.0.0.1::3306 mysql:5.7)
    port=3306
    ready=(sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" mysql -h 127.0.0.1 -u devport devport_test -e "SELECT 1"')
    ;;
  *)
    echo "usage: $0 postgres|mysql [browser]" >&2
    exit 2
    ;;
esac
trap 'docker stop --time 5 "$container" >/dev/null' EXIT
for i in {1..90}; do
  if docker exec "$container" "${ready[@]}" >/dev/null 2>&1; then
    break
  fi
  if [[ "$i" == 90 ]]; then
    echo "Timed out waiting for $1" >&2
    exit 1
  fi
  sleep 0.5
done

addr=$(docker port "$container" "$port/tcp" | head -1)
if [[ "$1" == mysql ]]; then
  export DP_TEST_DATABASE_URL="mysql://devport:$password@$addr/devport_test"
else
  export DP_TEST_DATABASE_URL="postgres://postgres:$password@$addr/devport_test?sslmode=disable"
fi
if [[ "${2:-}" == browser ]]; then
  node scripts/browser-test.cjs "$1"
  exit 0
fi
"${GO:-go}" test -v -count=1 -run '^TestDatabaseReplicas$' ./internal/app
if [[ "${DP_TEST_BENCH:-0}" == 1 ]]; then
  "${GO:-go}" test -run '^$' -bench '^BenchmarkAppAuthorization$' -benchmem -count=2 ./internal/app
fi
