#!/usr/bin/env bash
# Full-history recompute bench: times what a formula/identity bump costs on a
# disposable local PostgreSQL 17 with an isolated tenant, the real Go cache
# maintenance and the real dbt aggregate worker. See scripts/bench/README.md.
#
#   scripts/bench/full-recompute.sh [--days N | --from-dump FILE] [--workload full,score,policy]
#                                   [--runs K] [--scratch DIR] [--keep] [--xml FILE]
#                                   [--batch-days N] [--worker-env K=V]... [--worker-project DIR] [--timeout SECONDS] [--no-parse-cache]
#
# Nothing here touches production: the database is a throwaway cluster in the
# scratch directory (initdb/pg_ctl from Homebrew PostgreSQL 17, no Docker).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DAYS=3500
DUMP=""
DUMP_SCHEMA="health"
WORKLOADS="full"
RUNS=1
SCRATCH=""
KEEP=0
XML=""
BATCH_DAYS=16
TIMEOUT=7200
PARSE_CACHE=1
WORKER_ENV=()
WORKER_PROJECT=""
PG_BIN="${PG_BIN:-/opt/homebrew/opt/postgresql@17/bin}"
SCHEMA="health_bench_t"
DB="health_bench_recompute"
SNAP="health_bench_recompute_snap"
FORMULA_PREV="bench-previous-formula"
IDENTITY_PREV="sha256:bench-previous-identity"

usage() { sed -n 2,12p "$0"; exit "${1:-0}"; }
while [ $# -gt 0 ]; do
  case "$1" in
    --days) DAYS="$2"; shift 2 ;;
    --from-dump) DUMP="$2"; shift 2 ;;
    --dump-schema) DUMP_SCHEMA="$2"; shift 2 ;;
    --workload) WORKLOADS="$2"; shift 2 ;;
    --runs) RUNS="$2"; shift 2 ;;
    --scratch) SCRATCH="$2"; shift 2 ;;
    --keep) KEEP=1; shift ;;
    --xml) XML="$2"; shift 2 ;;
    --batch-days) BATCH_DAYS="$2"; shift 2 ;;
    --timeout) TIMEOUT="$2"; shift 2 ;;
    --no-parse-cache) PARSE_CACHE=0; shift ;;
    --worker-env) WORKER_ENV+=("$2"); shift 2 ;;
    --worker-project) WORKER_PROJECT="$2"; shift 2 ;;
    -h|--help) usage 0 ;;
    *) echo "unknown argument: $1" >&2; usage 2 ;;
  esac
done
case "$WORKLOADS" in *[!a-z,]*) echo "bad --workload" >&2; exit 2 ;; esac
if [ -n "$DUMP" ]; then
  # The dump's tables are restored into a tenant of the same schema name.
  SCHEMA="$DUMP_SCHEMA"
  [ -f "$DUMP" ] || { echo "no such dump: $DUMP" >&2; exit 2; }
fi

if [ -z "$SCRATCH" ]; then SCRATCH="$(mktemp -d "${TMPDIR:-/tmp}/health-bench.XXXXXX")"; fi
mkdir -p "$SCRATCH"/{bin,logs,runs,state}
SCRATCH="$(cd "$SCRATCH" && pwd)"
PGDATA="$SCRATCH/pg"
SOCK="$SCRATCH/sock"
VENV="${BENCH_VENV:-$SCRATCH/venv}"
DSN_FILE="$SCRATCH/state/tenant.dsn"
log() { printf '[bench %s] %s\n' "$(date +%H:%M:%S)" "$*" >&2; }
now() { python3 -c 'import time;print(f"{time.time():.3f}")'; }
elapsed() { python3 -c "print(f'{$2-$1:.1f}')"; }

PORT=""
WORKER_PID=""
cleanup() {
  [ -n "$WORKER_PID" ] && kill "$WORKER_PID" 2>/dev/null || true
  if [ -f "$PGDATA/postmaster.pid" ]; then "$PG_BIN/pg_ctl" -D "$PGDATA" -m fast -w stop >/dev/null 2>&1 || true; fi
  if [ "$KEEP" = 0 ]; then
    rm -rf "$PGDATA" "$SCRATCH/parse-cache" "$SCRATCH/policy_project" "$SCRATCH/state/tenant.dsn" 2>/dev/null || true
    log "cleaned PostgreSQL data dir (use --keep to retain it; scratch kept: $SCRATCH)"
  else
    log "kept scratch with PostgreSQL data: $SCRATCH"
  fi
}
trap cleanup EXIT

psqlx() { "$PG_BIN/psql" -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$PORT" -U postgres "$@"; }
tenant_sql() { psqlx -d "$DB" -c "SET search_path TO $SCHEMA,public; $1"; }

free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }

start_pg() {
  if [ -f "$PGDATA/postmaster.pid" ]; then
    PORT="$(cat "$SCRATCH/state/port")"
    "$PG_BIN/pg_ctl" -D "$PGDATA" status >/dev/null 2>&1 && return
  fi
  if [ ! -f "$PGDATA/PG_VERSION" ]; then
    log "initdb"
    LC_ALL=en_US.UTF-8 "$PG_BIN/initdb" -D "$PGDATA" -U postgres --auth=trust >/dev/null
    PORT="$(free_port)"; echo "$PORT" > "$SCRATCH/state/port"
  else
    PORT="$(cat "$SCRATCH/state/port")"
  fi
  mkdir -p "$SOCK"
  # Production-like limits (max_connections=100); the rest is a laptop-sized cluster.
  LC_ALL=en_US.UTF-8 "$PG_BIN/pg_ctl" -D "$PGDATA" -l "$SCRATCH/logs/postgres.log" -w \
    -o "-p $PORT -k $SOCK -c listen_addresses=127.0.0.1 -c max_connections=100 -c shared_buffers=1GB -c max_wal_size=4GB" start >/dev/null
  log "PostgreSQL 17 on 127.0.0.1:$PORT"
}

build_tools() {
  log "building driver and corpus generator"
  (cd "$ROOT" && go build -o "$SCRATCH/bin/driver" ./scripts/bench/driver \
    && go build -o "$SCRATCH/bin/seed" ./cmd/seed_bench_tenant \
    && go build -o "$SCRATCH/bin/tenant_isolation" ./cmd/tenant_isolation)
}

ensure_venv() {
  if [ ! -x "$VENV/bin/dbt" ]; then
    log "creating python venv (requirements.lock)"
    local py="${BENCH_PYTHON:-python3.12}"
    command -v "$py" >/dev/null || py=python3
    "$py" -m venv "$VENV"
    "$VENV/bin/pip" install -q -r "$ROOT/experiments/dbt_metrics/requirements.lock"
  fi
}

setup_cluster() {
  psqlx -d postgres -c "CREATE DATABASE $DB" >/dev/null
  local admin_pw registry_pw
  admin_pw="$(openssl rand -hex 24)"; registry_pw="$(openssl rand -hex 24)"
  TENANT_DB_BOOTSTRAP_DATABASE_URL="postgres://postgres@127.0.0.1:$PORT/$DB?sslmode=disable" \
  HEALTH_ADMIN_DB_PASSWORD="$admin_pw" HEALTH_REGISTRY_DB_PASSWORD="$registry_pw" \
    "$SCRATCH/bin/tenant_isolation" --mode bootstrap-db-identities --manifest "$SCRATCH/state/identity-manifest.json" --confirm >/dev/null
  cat > "$SCRATCH/state/env" <<EOF
export BENCH_ADMIN_DSN='postgres://health_admin:$admin_pw@127.0.0.1:$PORT/$DB?sslmode=disable'
export BENCH_REGISTRY_DSN='postgres://health_registry:$registry_pw@127.0.0.1:$PORT/$DB?sslmode=disable'
export BENCH_TENANT_BASE='postgres://127.0.0.1:$PORT/$DB?sslmode=disable'
export BENCH_MASTER_SECRET='$(openssl rand -hex 32)'
EOF
  chmod 600 "$SCRATCH/state/env"
  # shellcheck disable=SC1091
  . "$SCRATCH/state/env"
  rm -f "$DSN_FILE"
  log "provisioning isolated tenant (schema $SCHEMA)"
  "$SCRATCH/bin/driver" provision --username bench --schema "$SCHEMA" --tz Europe/Belgrade --dsn-out "$DSN_FILE" \
    | tee "$SCRATCH/state/tenant.json" >&2
}

tenant_id() { python3 -c "import json;print(json.load(open('$SCRATCH/state/tenant.json'))['tenant_id'])"; }

load_corpus() {
  if [ -n "$DUMP" ]; then
    log "restoring $DUMP data (metric_points, health_records, workouts) into $SCHEMA"
    "$PG_BIN/pg_restore" -h 127.0.0.1 -p "$PORT" -U postgres -d "$DB" --data-only --no-owner --disable-triggers \
      -t metric_points -t health_records -t workouts -n "$DUMP_SCHEMA" "$DUMP" \
      || { echo "pg_restore failed; refusing to bench a partial corpus" >&2; exit 1; }
    return
  fi
  if [ -z "$XML" ]; then
    XML="$SCRATCH/export-$DAYS.xml"
    if [ ! -s "$XML" ]; then
      log "generating synthetic corpus: $DAYS days, density prod"
      "$SCRATCH/bin/seed" --dry-run --xml-out "$XML" --days "$DAYS" --density prod >&2
    fi
  fi
  log "importing $(du -h "$XML" | cut -f1) XML through the isolated tenant (real ImportSession)"
  "$SCRATCH/bin/driver" import --dsn-file "$DSN_FILE" --schema "$SCHEMA" --xml "$XML" | tee "$SCRATCH/state/import.json" >&2
}

# Prints "go_ok worker_ok decisions_ok" plus raw columns for the log.
# $1 = expected identity (or "-" when the workload has no Go leg), $2 = worker leg wanted (0/1)
probe() {
  tenant_sql "SELECT
    COALESCE((SELECT value::jsonb->>'target_identity' FROM settings WHERE key='_cache_maintenance_v1'),''),
    COALESCE((SELECT value::jsonb->>'completed_identity' FROM settings WHERE key='_cache_maintenance_v1'),''),
    COALESCE((SELECT value::jsonb->>'generation' FROM settings WHERE key='_cache_maintenance_v1'),''),
    (SELECT ready FROM hdbt_state WHERE singleton),
    COALESCE((SELECT source_generation::text FROM hdbt_state WHERE singleton),''),
    COALESCE((SELECT formula_id FROM hdbt_state WHERE singleton),''),
    (SELECT count(*) FROM hdbt_backfill), (SELECT count(*) FROM hdbt_dirty),
    (SELECT count(*) FROM hdbt_decision_queue WHERE blocked_reason IS NULL),
    (SELECT count(*) FROM hdbt_decision_queue WHERE blocked_reason IS NOT NULL),
    (SELECT count(*) FROM hdbt_decision_inputs), (SELECT count(*) FROM hdbt_decision_results)" |
  awk -F'|' -v want="$1" -v wk="$2" '{
    go_ok = (want == "-" || ($1 == "" && $2 == want)) ? 1 : 0
    w_ok = (wk == 0 || ($4 == "t" && $5 == $3 && $6 == "aggregate_serving_v3" && $7 == 0 && $8 == 0)) ? 1 : 0
    d_ok = (wk == 0 || ($9 == 0 && $10 == 0)) ? 1 : 0
    print go_ok, w_ok, d_ok, $0 }'
}

start_worker() { # $1 = project dir holding scripts/tenant_aggregate_worker.py, $2 = log file
  local tid; tid="$(tenant_id)"
  local cache="$SCRATCH/parse-cache"
  rm -rf "$cache"
  local extra=()
  if [ "$PARSE_CACHE" = 1 ]; then mkdir -m 700 "$cache"; extra=(HEALTH_DBT_PARSE_CACHE_DIR="$cache"); fi
  env PATH="$VENV/bin:$PATH" HEALTH_DBT_WORKER_ENABLED=true HEALTH_DBT_TENANT_SCHEMA="$SCHEMA" HEALTH_DBT_TENANT_ID="$tid" \
    HEALTH_DBT_TENANT_DSN_FILE="$DSN_FILE" HEALTH_DBT_BATCH_DAYS="$BATCH_DAYS" ${extra[@]+"${extra[@]}"} \
    ${WORKER_ENV[@]+"${WORKER_ENV[@]}"} \
    "$VENV/bin/python" "$1/scripts/tenant_aggregate_worker.py" > "$2" 2>&1 &
  WORKER_PID=$!
}

stop_worker() {
  if [ -n "$WORKER_PID" ]; then
    kill -TERM "$WORKER_PID" 2>/dev/null || true
    wait "$WORKER_PID" 2>/dev/null || true
    WORKER_PID=""
  fi
}

# run_once <label> <workload> : applies the bump to the already restored DB, runs the legs, waits for the
# completion conditions of the plan (H1 a, b, c) and writes $SCRATCH/runs/<label>/summary.json.
run_once() {
  local label="$1" workload="$2" dir="$SCRATCH/runs/$1"
  rm -rf "$dir"; mkdir -p "$dir"
  local go_leg=0 worker_leg=0 project="${WORKER_PROJECT:-$ROOT/experiments/dbt_metrics}" identity="-"
  case "$workload" in
    initial) go_leg=1; worker_leg=1 ;;
    full)    go_leg=1; worker_leg=1
      tenant_sql "UPDATE settings SET value=jsonb_set(value::jsonb,'{completed_identity}','\"$IDENTITY_PREV\"')::text WHERE key='_cache_maintenance_v1'"
      tenant_sql "UPDATE hdbt_state SET formula_id='$FORMULA_PREV' WHERE singleton" ;;
    worker)  worker_leg=1
      # Worker leg alone (what a FORMULA bump costs the worker, no Go phases competing for CPU).
      tenant_sql "UPDATE hdbt_state SET formula_id='$FORMULA_PREV' WHERE singleton" ;;
    replay)  worker_leg=1
      # A receipt backlog: results dropped and every decision input queued again (what a bootstrap on a tenant
      # with history leaves behind). Aggregates are untouched; only decision replay runs.
      tenant_sql "DELETE FROM hdbt_decision_results; INSERT INTO hdbt_decision_queue(metric,decision_key,input_hash)
        SELECT metric,decision_key,input_hash FROM hdbt_decision_inputs
        WHERE metric IN ('energy_bank','readiness','today_decision','insight_day') ON CONFLICT DO NOTHING" ;;
    score)   go_leg=1
      tenant_sql "UPDATE settings SET value=jsonb_set(value::jsonb,'{completed_identity}','\"$IDENTITY_PREV\"')::text WHERE key='_cache_maintenance_v1'"
      # Per-phase identity (U5): a score-formula bump changes only the derived component. No-op on a build without the key.
      tenant_sql "UPDATE settings SET value=jsonb_set(jsonb_set(value::jsonb,'{completed_identity}','\"$IDENTITY_PREV\"'),'{components,derived}','\"bench-previous-score\"')::text WHERE key='_cache_maintenance_phases_v1'" ;;
    scorefull) go_leg=1
      # The legacy case: a journal without trusted per-phase components (the key is removed), so the score bump runs all eight phases.
      tenant_sql "UPDATE settings SET value=jsonb_set(value::jsonb,'{completed_identity}','\"$IDENTITY_PREV\"')::text WHERE key='_cache_maintenance_v1'"
      tenant_sql "DELETE FROM settings WHERE key='_cache_maintenance_phases_v1'" ;;
    policy)  worker_leg=1
      # The policy revision is a hash of the insight_policy block of metric_presentation.yml. Bump it in a copy of the
      # dbt project, run the worker from that copy. (Go reads the embedded catalog; the today-producer is not driven here.)
      rm -rf "$SCRATCH/policy_project"; mkdir -p "$SCRATCH/policy_project/scripts"
      cp -R "$ROOT/experiments/dbt_metrics/." "$SCRATCH/policy_project/"
      sed -i.bak 's/^\( *z: \)1\.5$/\11.6/' "$SCRATCH/policy_project/models/metric_presentation.yml"
      project="$SCRATCH/policy_project" ;;
    *) echo "unknown workload $workload" >&2; return 2 ;;
  esac
  [ "$go_leg" = 1 ] && identity="$("$SCRATCH/bin/driver" identity)"
  local before; before="$(probe "$identity" "$worker_leg")"
  echo "$before" > "$dir/probe-before.txt"

  local t0 go_end="" worker_end="" dec_end="" t_go_done="" go_json=""
  t0="$(now)"
  local sampler_pid=""
  if [ "$worker_leg" = 1 ]; then
    start_worker "$project" "$dir/worker.log"
    "$VENV/bin/python" "$ROOT/scripts/bench/sample-connections.py" 127.0.0.1 "$PORT" "$DB" "$dir/connections.json" 0.2 &
    sampler_pid=$!
  fi
  local go_pid=""
  if [ "$go_leg" = 1 ]; then
    ( "$SCRATCH/bin/driver" maintain --dsn-file "$DSN_FILE" --schema "$SCHEMA" > "$dir/go.json" 2> "$dir/go.log" && rc=0 || rc=$?; echo "$rc" > "$dir/go.rc" ) &
    go_pid=$!
  fi
  local done_all=0 line gok wok dok
  while :; do
    sleep 1
    local t; t="$(now)"
    line="$(probe "$identity" "$worker_leg")"
    gok="${line%% *}"; wok="$(echo "$line" | cut -d' ' -f2)"; dok="$(echo "$line" | cut -d' ' -f3)"
    [ -z "$go_end" ] && [ "$gok" = 1 ] && [ "$go_leg" = 1 ] && go_end="$t"
    [ -z "$worker_end" ] && [ "$wok" = 1 ] && [ "$worker_leg" = 1 ] && worker_end="$t"
    [ -z "$dec_end" ] && [ "$dok" = 1 ] && [ "$worker_leg" = 1 ] && dec_end="$t"
    if [ "$gok" = 1 ] && [ "$wok" = 1 ] && [ "$dok" = 1 ] && { [ "$go_leg" = 0 ] || [ -f "$dir/go.rc" ]; }; then
      # A worker leg is complete only once its status line reports idle/published, not mid-batch.
      if [ "$worker_leg" = 0 ] || { grep -q '"status"' "$dir/worker.log" && tail -n 3 "$dir/worker.log" | grep -Eq '"status": "(idle|published)"'; }; then done_all=1; break; fi
    fi
    if [ -f "$dir/go.rc" ] && [ "$(cat "$dir/go.rc")" != 0 ]; then echo "Go maintenance failed" >&2; break; fi
    if python3 -c "import sys;sys.exit(0 if $t-$t0 > $TIMEOUT else 1)"; then echo "timeout" >&2; break; fi
  done
  local t_end; t_end="$(now)"
  stop_worker
  [ -n "$sampler_pid" ] && { kill -TERM "$sampler_pid" 2>/dev/null; wait "$sampler_pid" 2>/dev/null; } || true
  if [ -n "$go_pid" ]; then
    # After a timeout the driver may still be running: stop it before waiting.
    [ -f "$dir/go.rc" ] || pkill -TERM -P "$go_pid" 2>/dev/null || true
    wait "$go_pid" 2>/dev/null || true
  fi
  probe "$identity" "$worker_leg" > "$dir/probe-after.txt"
  python3 - "$dir" "$workload" "$t0" "$t_end" "${go_end:-0}" "${worker_end:-0}" "${dec_end:-0}" "$done_all" "$BATCH_DAYS" <<'PY'
import json, re, sys
d, workload, t0, t_end, go_end, w_end, d_end, ok, batch = sys.argv[1:10]
t0, t_end, go_end, w_end, d_end = map(float, (t0, t_end, go_end, w_end, d_end))
s = {"workload": workload, "completed": ok == "1", "total_seconds": round(t_end - t0, 1),
     "go_first_seen_done_s": round(go_end - t0, 1) if go_end else None,
     "worker_first_seen_ready_s": round(w_end - t0, 1) if w_end else None,
     "decisions_first_seen_done_s": round(d_end - t0, 1) if d_end else None,
     "batch_days": int(batch)}
phases = []
try:
    for line in open(d + "/go.log"):
        m = re.search(r"cache_maintenance_(phase|run) (.*)", line)
        if m:
            kv = dict(p.split("=", 1) for p in m.group(2).split())
            kv["line"] = m.group(1)
            phases.append(kv)
except FileNotFoundError:
    pass
s["go"] = phases
cycles = []
try:
    for line in open(d + "/worker.log"):
        line = line.strip()
        if line.startswith("{") and '"event": "cycle"' in line:
            cycles.append(json.loads(line))
except FileNotFoundError:
    pass
s["worker_cycles"] = cycles
try:
    s["connections"] = json.load(open(d + "/connections.json"))
except (FileNotFoundError, ValueError):
    s["connections"] = None
before = open(d + "/probe-before.txt").read().split("\n")[0]
after = open(d + "/probe-after.txt").read().split("\n")[0]
s["probe_before"], s["probe_after"] = before, after
# The intended work must really have happened (not just "conditions already true").
checks = []
phase_lines = [p for p in phases if p["line"] == "phase"]
boot_dates = sum(c["dates"] for c in cycles if "bootstrap" in c["kind"])
if workload in ("initial", "full"):
    checks.append(("go: all 8 phases logged", len(phase_lines) == 8))
if workload == "score":
    # Per-phase identity: with trusted components a score bump runs exactly the derived phase.
    checks.append(("go: only the derived phase ran", [p["phase"] for p in phase_lines] == ["derived"]))
if workload == "scorefull":
    checks.append(("go: all 8 phases logged (legacy journal)", len(phase_lines) == 8))
if workload in ("initial", "full", "score", "scorefull"):
    checks.append(("go: run line result=ok", any(p["line"] == "run" and p["result"] == "ok" for p in phases)))
if workload == "replay":
    checks.append((f"worker: receipts replayed ({sum(c['receipts'] for c in cycles)})", sum(c["receipts"] for c in cycles) > 0))
if workload == "worker":
    checks.append((f"worker: bootstrap ran ({boot_dates} dates)", boot_dates > 0))
if workload in ("initial", "full"):
    agg = next((int(p["dates"]) for p in phase_lines if p["phase"] == "aggregates"), 0)
    checks.append((f"worker: bootstrap covered the history ({boot_dates} >= {agg} dates)", agg > 0 and boot_dates >= agg))
if workload in ("score", "scorefull", "policy"):
    checks.append(("worker: no aggregate bootstrap", boot_dates == 0))
if workload == "policy":
    checks.append(("worker: polled at least once", any('"status"' in l for l in open(d + "/worker.log"))))
s["assertions"] = [{"check": c, "ok": ok} for c, ok in checks]
s["completed"] = s["completed"] and all(ok for _, ok in checks)
json.dump(s, open(d + "/summary.json", "w"), indent=1)
PY
  [ "$done_all" = 1 ] || log "run $label did NOT meet the completion conditions (see $dir)"
  log "run $label ($workload): total $(python3 -c "import json;print(json.load(open('$dir/summary.json'))['total_seconds'])")s"
}

restore_snapshot() {
  psqlx -d postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" >/dev/null
  psqlx -d postgres -c "CREATE DATABASE $DB TEMPLATE $SNAP" >/dev/null
}

report() {
  python3 - "$SCRATCH/runs" "$DAYS" <<'PY'
import glob, json, os, sys
runs = sorted(glob.glob(sys.argv[1] + "/*/summary.json"), key=os.path.getmtime)
failed = False
for path in runs:
    s = json.load(open(path))
    failed = failed or not s["completed"]
    label = os.path.basename(os.path.dirname(path))
    print(f"\n=== run {label}: workload={s['workload']} completed={s['completed']} total={s['total_seconds']}s ===")
    fmt = lambda v: "n/a" if v is None else f"{v}s"
    print(f"  first seen complete (1s poll): go={fmt(s['go_first_seen_done_s'])} worker={fmt(s['worker_first_seen_ready_s'])} decisions={fmt(s['decisions_first_seen_done_s'])}")
    for a in s.get("assertions", []):
        print(f"  assert {'ok  ' if a['ok'] else 'FAIL'} {a['check']}")
    if s["go"]:
        print("  Go maintenance phases:")
        print(f"    {'phase':<11}{'dates':>7}{'units':>7}{'seconds':>10}{'retries':>8}{'max_hold_ms':>12}")
        for p in s["go"]:
            if p["line"] == "phase":
                print(f"    {p['phase']:<11}{p['dates']:>7}{p['units']:>7}{float(p['seconds']):>10.1f}{p['retries']:>8}{p['longest_gate_hold_ms']:>12}")
            else:
                print(f"    run total   {float(p['seconds']):>26.1f}s result={p['result']} retries={p['retries']} max_hold_ms={p['longest_gate_hold_ms']}")
    cyc = s["worker_cycles"]
    if cyc:
        kinds = {}
        for c in cyc:
            k = kinds.setdefault(c["kind"], dict(cycles=0, dates=0, receipts=0, stale=0, builds=0, dbt=0.0, total=0.0, warm=0, cold=0))
            k["cycles"] += 1; k["dates"] += c["dates"]; k["receipts"] += c["receipts"]; k["stale"] += c["stale"]
            k["builds"] += c["dbt_builds"]; k["dbt"] += c["dbt_seconds"]; k["total"] += c["total_seconds"]
            k["warm"] += c["parse"] == "warm"; k["cold"] += c["parse"] == "cold"
        print("  Worker cycles by kind:")
        print(f"    {'kind':<26}{'cycles':>7}{'dates':>7}{'receipts':>9}{'stale':>6}{'dbt_s':>9}{'cycle_s':>9}{'warm/cold':>10}")
        for name, k in kinds.items():
            print(f"    {name:<26}{k['cycles']:>7}{k['dates']:>7}{k['receipts']:>9}{k['stale']:>6}{k['dbt']:>9.1f}{k['total']:>9.1f}{str(k['warm'])+'/'+str(k['cold']):>10}")
        wall_cycles = sum(c["total_seconds"] for c in cyc)
        boot = [c for c in cyc if "bootstrap" in c["kind"]]
        if boot:
            print(f"    bootstrap: {len(boot)} cycles, {sum(c['dates'] for c in boot)} dates ({sum(c['dates'] for c in boot) / len(boot):.1f}/cycle),"
                  f" {sum(c['stale'] for c in boot)} stale, {sum(c['total_seconds'] for c in boot):.1f}s in cycles")
        print(f"    sum of cycle seconds {wall_cycles:.1f}s (rest of the worker wall time is poll sleeps and idle cycles)")
    if s.get("connections"):
        print(f"  peak PostgreSQL backends of the tenant login: {s['connections']['peak']} ({s['connections']['samples']} samples)")
    print(f"  probe before: {s['probe_before']}")
    print(f"  probe after : {s['probe_after']}")
    print("    columns: go_ok worker_ok decisions_ok | target | completed | generation | ready | source_generation | formula | backfill | dirty | queue_pending | queue_blocked | inputs | results")
sys.exit(1 if failed else 0)
PY
}

# --- main -------------------------------------------------------------------
command -v go >/dev/null || { echo "go is required" >&2; exit 1; }
[ -x "$PG_BIN/initdb" ] || { echo "PostgreSQL 17 not found at $PG_BIN (brew install postgresql@17)" >&2; exit 1; }
log "scratch: $SCRATCH"
build_tools
ensure_venv
start_pg
# shellcheck disable=SC1091
[ -f "$SCRATCH/state/env" ] && . "$SCRATCH/state/env"

if [ ! -f "$SCRATCH/state/snapshot.done" ]; then
  setup_cluster
  load_corpus
  # The import marks every date dirty in the maintenance journal. A running server drains those through the Today
  # coordinator; the bench has none and a real bump starts from a clean journal, so clear them. (The worker's own
  # hdbt_dirty queue is left alone: it is the worker's real input.)
  tenant_sql "UPDATE settings SET value=jsonb_set(value::jsonb,'{dirty}','{}'::jsonb)::text WHERE key='_cache_maintenance_v1'"
  log "initial build (first-time maintenance + worker bootstrap) - also the pre-bump state"
  run_once initial initial
  line="$(cut -d' ' -f1-3 "$SCRATCH/runs/initial/probe-after.txt")"
  python3 -c "import json,sys;sys.exit(0 if json.load(open('$SCRATCH/runs/initial/summary.json'))['completed'] else 1)" && [ "$line" = "1 1 1" ] || { echo "precondition failed: initial build did not reach the completion conditions ($line)" >&2; exit 1; }
  # Preconditions of the bumps: identity completed, worker ready at the journal generation, decision queue drained.
  log "taking pre-bump snapshot database $SNAP"
  psqlx -d postgres -c "DROP DATABASE IF EXISTS $SNAP WITH (FORCE)" >/dev/null
  psqlx -d postgres -c "CREATE DATABASE $SNAP TEMPLATE $DB" >/dev/null
  touch "$SCRATCH/state/snapshot.done"
fi

IFS=',' read -r -a LIST <<< "$WORKLOADS"
for w in "${LIST[@]}"; do
  for ((i = 1; i <= RUNS; i++)); do
    restore_snapshot
    run_once "$w-$i" "$w"
  done
done
report
