#!/usr/bin/env bash
# Disposable local stand for end-to-end checks: PostgreSQL 18, the synthetic
# "review" profile, the Go server and the Vite dev server of THIS worktree.
# Usage and limits: SKILL.md next to this file.
#
#   stand.sh up        start everything that is not running, print URLs
#   stand.sh restart   rebuild the Go server and restart it (data is kept)
#   stand.sh worker    also run the dbt worker (load, Health monitor cards, findings)
#   stand.sh status    what is running
#   stand.sh logs      last lines of the server and web logs
#   stand.sh api PATH [curl args]   call the backend as the review profile
#   stand.sh psql [psql args]       query the stand database (schema health_review)
#   stand.sh down      stop everything and delete the data
#
# Every process runs with a clean environment, so keys, tokens and DSNs of the
# calling shell never reach the stand, and it listens on 127.0.0.1 only.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)"
ID="$(printf '%s' "$ROOT" | shasum | cut -c1-10)"
DIR="$HOME/.cache/health-verify/$ID"
PG_BIN="${PG_BIN:-/opt/homebrew/opt/postgresql@18/bin}"
DB=health_verify
USERNAME=review
SCHEMA=health_review
PASSWORD=review-local-only # the default of cmd/seed_review_tenant

die() { echo "stand: $*" >&2; exit 1; }
CLEAN=(env -i HOME="$HOME" PATH="$PATH" TMPDIR="${TMPDIR:-/tmp}" LC_ALL=en_US.UTF-8)
clean() { "${CLEAN[@]}" "$@"; }
# Runs in the background with a clean environment; $! must be the process
# itself, not a wrapping shell, so this expands CLEAN instead of calling clean.
spawn() { # name dir command...
	local name="$1" dir="$2"; shift 2
	pushd "$dir" >/dev/null
	"${CLEAN[@]}" nohup "$@" </dev/null >"$DIR/$name.log" 2>&1 &
	echo $! >"$DIR/$name.pid"
	popd >/dev/null
}

free_port() {
	python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'
}

load() {
	[ -f "$DIR/ports" ] || return 1
	# shellcheck disable=SC1091
	. "$DIR/ports"
	DSN="postgres://postgres@127.0.0.1:$PG_PORT/$DB?sslmode=disable"
	API="http://127.0.0.1:$API_PORT"
	WEB="http://127.0.0.1:$WEB_PORT"
}

# A pid file counts only while that pid still runs the command we started, so a
# reused pid is never killed.
alive() { # name pattern
	local pid
	pid="$(cat "$DIR/$1.pid" 2>/dev/null)" || return 1
	ps -p "$pid" -o command= 2>/dev/null | grep -Fq -- "$2"
}
server_up() { alive server "$DIR/server"; }
worker_up() { alive worker "tenant_aggregate_worker.py"; }
web_up() { alive web "vite"; }
pg_up() { "$PG_BIN/pg_ctl" -D "$DIR/pg" status >/dev/null 2>&1; }

stop() { # name pattern
	if alive "$1" "$2"; then
		local pid
		pid="$(cat "$DIR/$1.pid")"
		kill "$pid" 2>/dev/null || true
		for _ in $(seq 1 80); do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
		if alive "$1" "$2"; then kill -9 "$pid" 2>/dev/null || true; fi
	fi
	rm -f "$DIR/$1.pid"
}

wait_http() { # url name
	for _ in $(seq 1 120); do
		curl -fsS -o /dev/null --max-time 2 "$1" 2>/dev/null && return 0
		alive "$2" "" || break
		sleep 0.5
	done
	tail -30 "$DIR/$2.log" >&2
	die "$2 did not answer at $1 (log above)"
}

q() { "$PG_BIN/psql" -h 127.0.0.1 -p "$PG_PORT" -U postgres -qXAt -v ON_ERROR_STOP=1 "$@"; }

start_pg() {
	pg_up && return 0
	[ -x "$PG_BIN/pg_ctl" ] || die "no PostgreSQL 18 at $PG_BIN (brew install postgresql@18, or set PG_BIN)"
	if [ ! -f "$DIR/pg/PG_VERSION" ]; then
		clean "$PG_BIN/initdb" -D "$DIR/pg" -U postgres --auth=trust >"$DIR/initdb.log"
	fi
	clean "$PG_BIN/pg_ctl" -D "$DIR/pg" -l "$DIR/pg.log" -w \
		-o "-p $PG_PORT -c listen_addresses=127.0.0.1 -c unix_socket_directories='' -c fsync=off -c synchronous_commit=off" \
		start >/dev/null || { tail -20 "$DIR/pg.log" >&2; die "PostgreSQL did not start"; }
}

seed() {
	[ -f "$DIR/seeded" ] && return 0
	echo "== seeding 120 synthetic days ending today"
	q -d postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" -c "CREATE DATABASE $DB"
	(cd "$ROOT" && clean go run ./cmd/seed_review_tenant --db "$DSN" >"$DIR/seed.log" 2>&1) ||
		{ tail -30 "$DIR/seed.log" >&2; die "seeding failed"; }
	# The seeder makes a plain user; /admin needs an admin. Server-composed
	# screens are off by default per profile (screenFlag in internal/ui/screens.go).
	q -d "$DB" -c "UPDATE health_registry.users SET is_admin=true WHERE username='$USERNAME'" \
		-c "INSERT INTO $SCHEMA.settings(key,value) SELECT 'screen_config_'||k||'_enabled','true'
			FROM unnest(ARRAY['metric','energy','trends','section','today','sleep']) k ON CONFLICT(key) DO UPDATE SET value='true'"
	TZ=Europe/Belgrade date +%F >"$DIR/seeded"
}

start_server() {
	server_up && return 0
	echo "== building and starting the Go server"
	(cd "$ROOT" && CGO_ENABLED=0 go build -o "$DIR/server" ./cmd/server)
	spawn server "$DIR" env DATABASE_URL="$DSN" ADDR="127.0.0.1:$API_PORT" BASE_URL="$API" \
		REPORT_LANG=en REPORT_TZ=Europe/Belgrade "$DIR/server"
	wait_http "$API/healthz" server
}

# The worker only accepts a login that owns the schema and everything in it, and
# a marker with the profile's identity: what production provisioning creates.
enroll() {
	[ -f "$DIR/enrolled" ] && return 0
	local role tenant password
	role="$(q -d "$DB" -c "SELECT db_role FROM health_registry.users WHERE username='$USERNAME'")"
	tenant="$(q -d "$DB" -c "SELECT tenant_id FROM health_registry.users WHERE username='$USERNAME'")"
	password="$(openssl rand -hex 16)"
	q -d "$DB" >/dev/null <<SQL
CREATE ROLE "$role" LOGIN PASSWORD '$password';
REVOKE CREATE ON DATABASE $DB FROM PUBLIC;
CREATE TABLE $SCHEMA.__tenant_identity(
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton), tenant_id uuid NOT NULL, operation_id uuid NOT NULL,
  schema_contract_version integer NOT NULL, schema_contract_checksum text NOT NULL);
INSERT INTO $SCHEMA.__tenant_identity(tenant_id,operation_id,schema_contract_version,schema_contract_checksum)
  VALUES('$tenant',gen_random_uuid(),$(worker_const SCHEMA_VERSION),'$(worker_const SCHEMA_CHECKSUM)');
ALTER SCHEMA $SCHEMA OWNER TO "$role";
SELECT format('ALTER %s %s OWNER TO "$role"', CASE relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' ELSE 'TABLE' END, oid::regclass)
  FROM pg_class WHERE relnamespace='$SCHEMA'::regnamespace AND relkind IN ('r','p','v','m') \\gexec
SELECT format('ALTER ROUTINE %s OWNER TO "$role"', oid::regprocedure) FROM pg_proc WHERE pronamespace='$SCHEMA'::regnamespace \\gexec
UPDATE $SCHEMA.hdbt_state SET shadow_enabled=true WHERE singleton;
SQL
	printf 'postgres://%s:%s@127.0.0.1:%s/%s?sslmode=disable' "$role" "$password" "$PG_PORT" "$DB" >"$DIR/worker.dsn"
	chmod 400 "$DIR/worker.dsn"
	touch "$DIR/enrolled"
}

worker_const() {
	sed -n "s/^$1 = \"\{0,1\}\([0-9a-f]*\)\"\{0,1\}\$/\1/p" "$ROOT/experiments/dbt_metrics/scripts/tenant_aggregate_worker.py"
}

start_worker() {
	worker_up && return 0
	local lock="$ROOT/experiments/dbt_metrics/requirements.lock" venv
	venv="$HOME/.cache/health-verify/venv-$(shasum "$lock" | cut -c1-10)" # shared by all worktrees
	if [ ! -f "$venv/ready" ]; then
		echo "== creating the dbt venv (once per requirements.lock)"
		rm -rf "$venv"
		"${PYTHON312:-python3.12}" -m venv "$venv"
		clean "$venv/bin/pip" install -q -r "$lock" >"$DIR/venv.log" 2>&1 || { tail -30 "$DIR/venv.log" >&2; die "pip install failed"; }
		touch "$venv/ready"
	fi
	enroll
	spawn worker "$DIR" env PATH="$venv/bin:$PATH" HEALTH_DBT_WORKER_ENABLED=true \
		HEALTH_DBT_TENANT_SCHEMA="$SCHEMA" HEALTH_DBT_TENANT_DSN_FILE="$DIR/worker.dsn" \
		HEALTH_DBT_TENANT_ID="$(q -d "$DB" -c "SELECT tenant_id FROM health_registry.users WHERE username='$USERNAME'")" \
		"$venv/bin/python" "$ROOT/experiments/dbt_metrics/scripts/tenant_aggregate_worker.py"
	# The server reads the enrollment at startup.
	stop server "$DIR/server"; start_server
	echo "== waiting for the worker to publish the history"
	for _ in $(seq 1 300); do
		tail -n 1 "$DIR/worker.log" 2>/dev/null | grep -q '"status": "idle"' && return 0
		worker_up || break
		sleep 1
	done
	tail -20 "$DIR/worker.log" >&2
	die "the worker did not become idle (log above)"
}

start_web() {
	web_up && return 0
	if [ ! -d "$ROOT/apps/web/node_modules" ]; then
		echo "== installing web dependencies (frozen lockfile)"
		local pnpm
		pnpm="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["packageManager"])' "$ROOT/package.json")"
		(cd "$ROOT" && clean CI=true npx -y "$pnpm" install --frozen-lockfile >"$DIR/install.log" 2>&1) ||
			{ tail -30 "$DIR/install.log" >&2; die "pnpm install failed"; }
	fi
	echo "== starting Vite"
	spawn web "$ROOT/apps/web" env HEALTH_API_PROXY_TARGET="$API" \
		node node_modules/vite/bin/vite.js --port "$WEB_PORT"
	wait_http "$WEB/" web
}

status() {
	load || { echo "no stand for $ROOT"; return 0; }
	pg_up && echo "postgres  up    127.0.0.1:$PG_PORT/$DB" || echo "postgres  down"
	server_up && echo "server    up    $API" || echo "server    down"
	worker_up && echo "worker    up    dbt" || echo "worker    off   (stand.sh worker)"
	web_up && echo "web       up    $WEB   login: $USERNAME / $PASSWORD" || echo "web       down"
	if [ -s "$DIR/seeded" ] && [ "$(cat "$DIR/seeded")" != "$(TZ=Europe/Belgrade date +%F)" ]; then
		echo "STALE     data ends $(cat "$DIR/seeded"): Today answers 503 and falls back. Run: stand.sh down, then up"
	fi
	echo "logs      $DIR/{server,web,worker,seed,pg}.log"
}

cmd="${1:-}"; [ $# -gt 0 ] && shift
case "$cmd" in
up)
	mkdir -p "$DIR"
	[ -f "$DIR/ports" ] || printf 'PG_PORT=%s\nAPI_PORT=%s\nWEB_PORT=%s\n' "$(free_port)" "$(free_port)" "$(free_port)" >"$DIR/ports"
	load
	start_pg; seed; start_server; start_web; status
	;;
restart)
	load || die "no stand; run: stand.sh up"
	pg_up || die "PostgreSQL is down; run: stand.sh up"
	stop server "$DIR/server"; start_server; status
	;;
worker)
	load || die "no stand; run: stand.sh up"
	pg_up && server_up || die "the stand is down; run: stand.sh up"
	start_worker; status
	;;
status) status ;;
logs)
	load || die "no stand"
	for f in server web worker; do [ ! -f "$DIR/$f.log" ] || { echo "== $f"; tail -n 40 "$DIR/$f.log"; }; done
	;;
api)
	load || die "no stand; run: stand.sh up"
	[ $# -gt 0 ] || die "usage: stand.sh api /api/dashboard [curl args]"
	path="$1"; shift
	key="$(q -d "$DB" -c "SELECT api_key FROM health_registry.users WHERE username='$USERNAME'")"
	curl -sS -H "X-API-Key: $key" "$@" "$API$path"
	;;
psql)
	load || die "no stand; run: stand.sh up"
	PGOPTIONS="-c search_path=$SCHEMA" "$PG_BIN/psql" -h 127.0.0.1 -p "$PG_PORT" -U postgres -d "$DB" -X "$@"
	;;
down)
	load || { echo "no stand for $ROOT"; exit 0; }
	stop web vite; stop worker tenant_aggregate_worker.py; stop server "$DIR/server"
	if pg_up; then "$PG_BIN/pg_ctl" -D "$DIR/pg" -m fast -w stop >/dev/null; fi
	rm -rf "$DIR"
	echo "stand removed"
	;;
*) sed -n '2,17p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
