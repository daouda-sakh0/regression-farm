#!/usr/bin/env bash
# Run a command with FARM_DB_URL pointing at the in-cluster Postgres (port-forward).
set -euo pipefail
kubectl -n farm-system port-forward svc/postgres 15432:5432 >/dev/null 2>&1 &
PF=$!
trap 'kill $PF 2>/dev/null || true' EXIT
for i in $(seq 1 20); do (echo > /dev/tcp/127.0.0.1/15432) 2>/dev/null && break; sleep 0.5; done
export FARM_DB_URL="postgres://farm:farm@127.0.0.1:15432/farm?sslmode=disable"
"$@"
