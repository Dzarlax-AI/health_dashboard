#!/usr/bin/env bash
# insight_day end-to-end: Go receipt writer -> real dbt worker -> Go exact reader and renderer.
# Needs a disposable PostgreSQL (INSIGHT_E2E_PG, default postgres://postgres@127.0.0.1:55435/postgres)
# and a Python 3.12 venv with experiments/dbt_metrics/requirements.lock (INSIGHT_E2E_PYTHON).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
PG="${INSIGHT_E2E_PG:-postgres://postgres@127.0.0.1:55435/postgres}"
PY="${INSIGHT_E2E_PYTHON:-python3}"
case "$PY" in */*) PY="$(cd "$(dirname "$PY")" && pwd)/$(basename "$PY")" ;; esac  # a path is resolved before any cd
DIR="$(mktemp -d)"
trap 'rm -rf "$DIR"' EXIT
cd "$ROOT"
case "$PG" in
  *sslmode=*) GO_DSN="$PG" ;;
  *\?*) GO_DSN="$PG&sslmode=disable" ;;
  *) GO_DSN="$PG?sslmode=disable" ;;
esac
export INSIGHT_E2E_DIR="$DIR" HEALTH_DB_TESTS=1 READINESS_TEST_DSN="$GO_DSN" INSIGHT_TEST_DSN="$PG"
go test -count=1 -run 'TestInsightE2EWriteReceipt' ./internal/storage/
(cd experiments/dbt_metrics/scripts && "$PY" run_insight_e2e_local.py)
go test -count=1 -run 'TestInsightE2EReadPublished' ./internal/storage/
echo "PASS insight_day end-to-end"
