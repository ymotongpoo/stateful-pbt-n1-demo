#!/bin/bash
# Start or stop the PostgreSQL that the demo uses. usage: ./db.sh up|down|dsn
# The image is pinned by digest: PostgreSQL 18.1 on Alpine.
set -euo pipefail
image='postgres:18.1-alpine@sha256:aa6eb304ddb6dd26df23d05db4e5cb05af8951cda3e0dc57731b771e0ef4ab29'
name=stateful-pbt-n1-demo
case "${1:-}" in
up)
  docker run -d --name "$name" -e POSTGRES_HOST_AUTH_METHOD=trust -p 127.0.0.1::5432 "$image" >/dev/null
  for _ in $(seq 1 150); do
    if docker exec "$name" pg_isready -U postgres >/dev/null 2>&1 && docker exec "$name" psql -U postgres -c 'SELECT 1' >/dev/null 2>&1; then break; fi
    sleep .2
  done
  "$0" dsn;;
dsn)
  port=$(docker port "$name" 5432/tcp | head -1 | cut -d: -f2)
  echo "postgres://postgres@127.0.0.1:$port/postgres?sslmode=disable";;
down)
  docker rm -fv "$name" >/dev/null;;
*)
  echo "usage: $0 up|down|dsn" >&2; exit 2;;
esac
