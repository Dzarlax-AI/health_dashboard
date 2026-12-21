#!/bin/sh
# make test-insight: the fast check for an insight wording, prompt,
# presentation or screen experiment. Builds and vets, then runs
# make test-db-insight-light.
#
# With READINESS_TEST_DSN or PGHOST set it uses that database. Otherwise it
# keeps one local Homebrew PostgreSQL 18 cluster in INSIGHT_PG_DIR (default
# ~/.cache/health-insight-pg; PG_BIN overrides the binaries), starts it on
# INSIGHT_PG_PORT (default 55439) if it is not running, creates a fresh
# database for this run, drops it afterwards and stops a cluster it started.
#
# Not a substitute for the full suites when a change leaves the light layer
# (scripts/insight-light-paths.sh).

set -eu

started=$(date +%s)
echo "== build and vet"
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go vet ./internal/ai/... ./internal/insight/... ./internal/conclusion/... \
	./internal/copylint/... ./internal/screens/... ./internal/ui/... ./internal/notify/... \
	./internal/storage/... ./cmd/internal/insightprobe/...

if [ -z "${READINESS_TEST_DSN:-}" ] && [ -z "${PGHOST:-}" ]; then
	PG_BIN=${PG_BIN:-/opt/homebrew/opt/postgresql@18/bin}
	dir=${INSIGHT_PG_DIR:-$HOME/.cache/health-insight-pg}
	port=${INSIGHT_PG_PORT:-55439}
	db="insight_$$"
	[ -x "$PG_BIN/pg_ctl" ] || { echo "no PostgreSQL 18 at $PG_BIN; set PG_BIN or READINESS_TEST_DSN" >&2; exit 2; }
	# A cluster on an external drive (INSIGHT_PG_DIR=/Volumes/<drive>/...)
	# needs that drive: without it the path would land in an empty mount
	# point on the internal disk.
	case "$dir" in
		/Volumes/*)
			volume=$(printf '%s\n' "$dir" | cut -d/ -f1-3)
			mount | grep -Fq " on $volume (" ||
				{ echo "$volume is not mounted; connect it or unset INSIGHT_PG_DIR" >&2; exit 2; }
			;;
	esac

	if [ ! -f "$dir/data/PG_VERSION" ]; then
		echo "== creating local PostgreSQL 18 cluster in $dir"
		mkdir -p "$dir"
		LC_ALL=en_US.UTF-8 "$PG_BIN/initdb" -D "$dir/data" -U postgres --auth=trust >/dev/null
	fi
	ours=false
	if ! "$PG_BIN/pg_ctl" -D "$dir/data" status >/dev/null 2>&1; then
		LC_ALL=en_US.UTF-8 "$PG_BIN/pg_ctl" -D "$dir/data" -l "$dir/server.log" -w \
			-o "-p $port -k '$dir' -c fsync=off -c synchronous_commit=off -c full_page_writes=off" start >/dev/null
		ours=true
	fi
	psql() { "$PG_BIN/psql" -h 127.0.0.1 -p "$port" -U postgres -qX -v ON_ERROR_STOP=1 "$@"; }
	created=false
	finish() {
		if [ "$created" = true ]; then
			psql -d postgres -c "DROP DATABASE IF EXISTS $db WITH (FORCE)" >/dev/null 2>&1 || true
		fi
		if [ "$ours" = true ]; then
			"$PG_BIN/pg_ctl" -D "$dir/data" -m fast stop >/dev/null 2>&1 || true
		fi
	}
	trap finish EXIT INT TERM

	echo "== database $db on 127.0.0.1:$port"
	psql -d postgres -c "CREATE DATABASE $db"
	created=true
	psql -d "$db" \
		-c "CREATE TABLE public.health_test_metadata(key text primary key, value text not null)" \
		-c "INSERT INTO public.health_test_metadata VALUES ('disposable_database','true')"
	READINESS_TEST_DSN="postgres://postgres@127.0.0.1:$port/$db?sslmode=disable"
	export READINESS_TEST_DSN
fi

echo "== insight DB lane"
make --no-print-directory test-db-insight-light
echo "== insight checks passed in $(( $(date +%s) - started )) s"
