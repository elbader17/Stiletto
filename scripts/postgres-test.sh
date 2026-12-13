#!/bin/sh
# Exercise the same engine tests against a disposable PostgreSQL instance.
set -eu
container=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17-alpine)
trap 'docker rm -f "$container" >/dev/null 2>&1 || true' EXIT
for attempt in $(seq 1 60); do
    if docker exec "$container" pg_isready -q -U postgres; then break; fi
    sleep 1
done
port=$(docker port "$container" 5432/tcp | cut -d: -f2)
STILETTO_TEST_POSTGRES="postgres://postgres@127.0.0.1:$port/postgres?sslmode=disable" go test -count=1 ./internal/core ./internal/store
