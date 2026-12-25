#!/usr/bin/env bash
#
# copy_prod.sh - copy ONE tenant schema from production into a local, disposable
# PostgreSQL cluster of the production major version (default 18) for an offline test stand.
#
# Production access is READ-ONLY: pg_dump and read-only SELECT/format queries,
# streamed over ssh into the Postgres container (`ssh <host> docker exec ...`).
# Nothing is written on the server, no file is left there, and --clean is never used.
#
# The output contains personal health data. Never commit it, never copy it off this Mac.
#
# Usage:
#   scripts/stand/copy_prod.sh --out <dir> [--schema health] [--local-port 55440]
#                              [--pg-user health_user] [--dry-run]
#
# Test-only: COPY_PROD_REMOTE=local runs the source side against a scratch cluster
# (COPY_PROD_LOCAL_SRC_SOCK, COPY_PROD_LOCAL_SRC_PORT) instead of ssh. See COPY.md.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")" && pwd -P)"

# Overridable via environment.
# The production host and container have no defaults: set them in your local environment.
SSH_HOST="${COPY_PROD_SSH_HOST:-}"
PROD_CONTAINER="${COPY_PROD_CONTAINER:-}"
PROD_DB="aistack"
PROD_USER="${COPY_PROD_PG_USER:-health_user}"
PG_MAJOR="${COPY_PROD_PG_MAJOR:-18}"  # must equal the production server major version
PG_BIN="${COPY_PROD_PG_BIN:-/opt/homebrew/opt/postgresql@${PG_MAJOR}/bin}"
MODE="${COPY_PROD_REMOTE:-prod}"
SRC_SOCK="${COPY_PROD_LOCAL_SRC_SOCK:-}"
SRC_PORT="${COPY_PROD_LOCAL_SRC_PORT:-55441}"
RO_OPTS="-c default_transaction_read_only=on"

# Key tables the dbt models and the app read. Missing tables are skipped, not failed.
COUNT_TABLES="metric_points workouts health_records hourly_metrics minute_metrics daily_scores derived_metrics import_runs"

SCHEMA="health"
OUT=""
LOCAL_PORT="55440"
DRY_RUN=0
TOOL_DIR=""
SRC_ARGV=()
OUT_ABS=""
WORK=""

die() { echo "copy_prod: ERROR: $*" >&2; exit 1; }
log() { echo "copy_prod: $*"; }

usage() {
  cat <<'EOF'
Usage: copy_prod.sh --out <dir> [options]

  --out <dir>          local output directory (required; must not be inside a git worktree)
  --schema <name>     tenant schema to copy (default: health)
  --local-port <port> local Postgres port (default: 55440)
  --pg-user <role>    production role used for pg_dump/psql (default: health_user,
                      or $COPY_PROD_PG_USER)
  --dry-run           print the commands that would run, run nothing
  -h, --help          show this help

Result: <out>/pg (cluster), <out>/<schema>.dump, <out>/health_registry.dump.
EOF
}

parse_args() {
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --schema)     SCHEMA="${2:-}"; shift 2 ;;
      --out)        OUT="${2:-}"; shift 2 ;;
      --local-port) LOCAL_PORT="${2:-}"; shift 2 ;;
      --pg-user)    PROD_USER="${2:-}"; shift 2 ;;
      --dry-run)    DRY_RUN=1; shift ;;
      -h|--help)    usage; exit 0 ;;
      *)            usage >&2; die "unknown argument: $1" ;;
    esac
  done
}

validate_args() {
  [[ -n "$OUT" ]] || die "--out <dir> is required"
  [[ "$SCHEMA" =~ ^[a-z_][a-z0-9_]{0,62}$ ]] \
    || die "--schema must be a plain lowercase identifier, got '$SCHEMA'"
  case "$SCHEMA" in
    health_registry|public|information_schema|pg_*)
      die "refusing schema '$SCHEMA': the registry and system schemas are not tenant schemas" ;;
  esac
  [[ "$PROD_USER" =~ ^[a-zA-Z_][a-zA-Z0-9_]*$ ]] || die "invalid --pg-user '$PROD_USER'"
  [[ "$LOCAL_PORT" =~ ^[0-9]+$ ]] && (( LOCAL_PORT >= 1024 && LOCAL_PORT <= 65535 )) \
    || die "--local-port must be 1024-65535, got '$LOCAL_PORT'"
  [[ "$MODE" == prod || "$MODE" == local ]] \
    || die "COPY_PROD_REMOTE must be unset or 'local', got '$MODE'"
  if [[ "$MODE" == local ]]; then
    [[ -n "$SRC_SOCK" && -d "$SRC_SOCK" ]] \
      || die "COPY_PROD_REMOTE=local needs COPY_PROD_LOCAL_SRC_SOCK pointing at a running scratch cluster"
  else
    [[ -n "$SSH_HOST" ]] || die "set COPY_PROD_SSH_HOST to the ssh host alias of the production server"
    [[ -n "$PROD_CONTAINER" ]] || die "set COPY_PROD_CONTAINER to the production Postgres container name"
  fi
}

resolve_out() {
  local base parent
  base="$(basename "$OUT")"
  [[ "$base" != "." && "$base" != ".." ]] || die "--out must name a directory, not '$base'"
  case "$OUT" in
    /*) parent="$(dirname "$OUT")" ;;
    *)  parent="$(dirname "$PWD/$OUT")" ;;
  esac
  [[ -d "$parent" ]] || die "parent directory of --out does not exist: $parent"
  OUT_ABS="$(cd "$parent" && pwd -P)/$base"
  [[ "$OUT_ABS" != *"'"* ]] || die "--out path must not contain a single quote"

  # Refuse any location inside a git worktree of this repository (both checkouts).
  local wt
  while IFS= read -r wt; do
    [[ -n "$wt" ]] || continue
    if [[ "$OUT_ABS" == "$wt" || "$OUT_ABS" == "$wt"/* ]]; then
      die "--out must not be inside a git worktree ($wt): personal data must stay out of the repo"
    fi
  done < <(git -C "$SCRIPT_DIR" worktree list --porcelain 2>/dev/null | sed -n 's/^worktree //p')

  (( ${#OUT_ABS} + 20 <= 100 )) \
    || die "--out path is too long for a Unix socket (keep it under ~80 characters)"
  WORK="$OUT_ABS/work"
}

check_local_tools() {
  if [[ -d "$PG_BIN" ]]; then TOOL_DIR="$PG_BIN/"; fi
  local t
  for t in initdb pg_ctl pg_dump pg_restore psql; do
    command -v "${TOOL_DIR}$t" >/dev/null 2>&1 \
      || die "missing $t (install PostgreSQL $PG_MAJOR: brew install postgresql@$PG_MAJOR, or set COPY_PROD_PG_BIN)"
  done
  local ver
  ver="$("${TOOL_DIR}pg_dump" --version)"
  [[ "$ver" == *"PostgreSQL) $PG_MAJOR."* ]] || die "local pg_dump must be PostgreSQL $PG_MAJOR, got: $ver"
}

check_out_dir() {
  if [[ -e "$OUT_ABS/pg/PG_VERSION" ]]; then
    die "$OUT_ABS/pg already holds a cluster. Stop it (pg_ctl -D \"$OUT_ABS/pg\" stop) and remove the directory, or choose another --out"
  fi
}

# SRC_ARGV = full argv that runs a PostgreSQL client tool at the source.
# usage: src_argv <stdin:0|1> <tool> [args...]
src_argv() {
  local use_stdin="$1" tool="$2"
  shift 2
  if [[ "$MODE" == local ]]; then
    SRC_ARGV=(env "PGOPTIONS=$RO_OPTS" "${TOOL_DIR}$tool" -h "$SRC_SOCK" -p "$SRC_PORT" -U postgres "$@")
  else
    local flags=()
    if [[ "$use_stdin" == 1 ]]; then flags=(-i); fi
    SRC_ARGV=(docker exec ${flags[@]+"${flags[@]}"} -e "PGOPTIONS=$RO_OPTS" "$PROD_CONTAINER" "$tool" -U "$PROD_USER" "$@")
  fi
}

# Human-readable form of the source command (what would actually run).
src_display() {
  if [[ "$MODE" == local ]]; then
    printf '%q ' "${SRC_ARGV[@]}"
  else
    printf 'ssh -o BatchMode=yes %q %q' "$SSH_HOST" "$(printf '%q ' "${SRC_ARGV[@]}")"
  fi
}

# Runs SRC_ARGV; stdin/stdout are passed through.
src_run() {
  if [[ "$MODE" == local ]]; then
    "${SRC_ARGV[@]}"
  else
    ssh -o BatchMode=yes -o ConnectTimeout=20 "$SSH_HOST" "$(printf '%q ' "${SRC_ARGV[@]}")"
  fi
}

# src_capture <outfile> <tool> [args...]: binary/text stdout of a tool at the source.
src_capture() {
  local out="$1"
  shift
  src_argv 0 "$@"
  if (( DRY_RUN )); then
    echo "+ $(src_display) > $out"
    return 0
  fi
  src_run </dev/null >"$out"
}

# src_sql <sqlfile> <outfile>: run a read-only psql script at the source, tuples only, CSV.
src_sql() {
  local sql="$1" out="$2"
  src_argv 1 psql -X -A -t -F , -v ON_ERROR_STOP=1 -v "schema=$SCHEMA" -d "$PROD_DB"
  if (( DRY_RUN )); then
    echo "+ $(src_display) < $sql > $out"
    return 0
  fi
  src_run <"$sql" >"$out"
}

# Local psql helper: local_psql <sqlfile> <outfile>
local_psql() {
  local sql="$1" out="$2"
  local argv=("${TOOL_DIR}psql" -X -A -t -F , -v ON_ERROR_STOP=1 -v "schema=$SCHEMA"
              -h "$OUT_ABS" -p "$LOCAL_PORT" -U postgres -d "$PROD_DB")
  if (( DRY_RUN )); then
    echo "+ $(printf '%q ' "${argv[@]}")< $sql > $out"
    return 0
  fi
  "${argv[@]}" <"$sql" >"$out"
}

# Local command runner honoring --dry-run.
local_run() {
  if (( DRY_RUN )); then
    echo "+ $(printf '%q ' "$@")"
    return 0
  fi
  "$@"
}

# Compares two count files (lines "table,n"). Prints a table; returns 1 on any mismatch.
# usage: compare_counts <expected.csv> <actual.csv>
compare_counts() {
  awk -F, '
    FNR == NR {
      if ($1 ~ /^(server_version_num|schema_exists)$/) next
      want[$1] = $2; order[++n] = $1; next
    }
    $1 ~ /^(server_version_num|schema_exists)$/ { next }
    { act[$1] = $2 }
    END {
      bad = 0
      printf "%-22s %14s %14s  %s\n", "table", "prod", "local", "status"
      for (i = 1; i <= n; i++) {
        t = order[i]
        a = (t in act) ? act[t] : "MISSING"
        st = (a == want[t]) ? "OK" : "MISMATCH"
        if (st != "OK") bad = 1
        printf "%-22s %14s %14s  %s\n", t, want[t], a, st
      }
      for (t in act) if (!(t in want)) {
        bad = 1
        printf "%-22s %14s %14s  %s\n", t, "-", act[t], "EXTRA-IN-LOCAL"
      }
      exit bad
    }' "$1" "$2"
}

write_sql_files() {
  cat >"$WORK/counts.sql" <<SQL
SELECT 'server_version_num', current_setting('server_version_num');
SELECT 'schema_exists', count(*) FROM pg_namespace WHERE nspname = :'schema';
SELECT format('SELECT %L AS table_name, count(*) AS n FROM %I.%I', t, :'schema', t)
  FROM unnest(ARRAY[$(for t in $COUNT_TABLES; do printf "'%s'," "$t"; done | sed 's/,$//')]) AS t
 WHERE to_regclass(format('%I.%I', :'schema', t)) IS NOT NULL
\\gexec
SQL
  cat >"$WORK/registry_query.sql" <<'SQL'
SELECT format('INSERT INTO health_registry.users (username, schema_name, api_key, password_hash, is_admin, created_at, tenant_id, db_role, db_credential_version, db_isolation_ready, provisioning_state, schema_contract_version, schema_contract_checksum) VALUES (%L, %L, %L, %L, %L, %L, %L, %L, %L, %L, %L, %L, %L) ON CONFLICT DO NOTHING;', username, schema_name, 'stand-' || md5(random()::text), 'stand-disabled-no-login', is_admin, created_at, tenant_id, db_role, db_credential_version, db_isolation_ready, provisioning_state, schema_contract_version, schema_contract_checksum) FROM health_registry.users WHERE schema_name = :'schema';
SQL
}

check_server_version() {
  local v
  v="$(awk -F, '$1 == "server_version_num" { print $2 }' "$1")"
  [[ -n "$v" ]] || die "could not read the server version from $1"
  (( v / 10000 == PG_MAJOR )) \
    || die "source server is PostgreSQL $v; this run expects PostgreSQL $PG_MAJOR (set COPY_PROD_PG_MAJOR)"
}

print_plan() {
  if [[ "$MODE" == local ]]; then
    log "MODE=local (test): source is the scratch cluster at $SRC_SOCK:$SRC_PORT"
  fi
  log "schema=$SCHEMA out=$OUT_ABS local-port=$LOCAL_PORT prod-user=$PROD_USER dry-run=$DRY_RUN"
}

on_err() {
  echo "copy_prod: FAILED at line $1. If the cluster started, it may still be running:" >&2
  echo "  ${TOOL_DIR}pg_ctl -D \"$OUT_ABS/pg\" status   (stop: ${TOOL_DIR}pg_ctl -D \"$OUT_ABS/pg\" stop)" >&2
}

main() {
  parse_args "$@"
  validate_args
  resolve_out
  check_local_tools
  check_out_dir
  print_plan

  trap 'on_err $LINENO' ERR

  if (( DRY_RUN )); then
    log "dry-run: no files, no remote calls. Commands that would run:"
  else
    mkdir -p "$OUT_ABS" "$WORK"
    chmod 700 "$OUT_ABS"
    write_sql_files
  fi

  # 1. Source-side preflight and row counts (read-only), before the dump.
  log "1/7 reading row counts on production (read-only)"
  src_sql "$WORK/counts.sql" "$WORK/prod_before.csv"
  if ! (( DRY_RUN )); then
    check_server_version "$WORK/prod_before.csv"
    grep -q '^schema_exists,1$' "$WORK/prod_before.csv" \
      || die "schema '$SCHEMA' does not exist on the source"
  fi

  # 2. Dumps: registry structure only (no data, so no secrets), then the tenant schema.
  log "2/7 dumping registry structure and schema '$SCHEMA' (streamed, nothing written on the server)"
  src_capture "$OUT_ABS/health_registry.dump.partial" pg_dump -d "$PROD_DB" -n health_registry --schema-only -Fc
  src_capture "$OUT_ABS/$SCHEMA.dump.partial" pg_dump -d "$PROD_DB" -n "$SCHEMA" -Fc
  if ! (( DRY_RUN )); then
    local f
    for f in health_registry "$SCHEMA"; do
      [[ -s "$OUT_ABS/$f.dump.partial" ]] || die "dump of $f is empty"
      "${TOOL_DIR}pg_restore" -l "$OUT_ABS/$f.dump.partial" >/dev/null \
        || die "dump of $f is not a readable archive"
      mv "$OUT_ABS/$f.dump.partial" "$OUT_ABS/$f.dump"
    done
  fi

  # 3. Counts after the dump. Equal counts mean no tenant rows changed while dumping.
  log "3/7 re-reading row counts on production to detect writes during the dump"
  src_sql "$WORK/counts.sql" "$WORK/prod_after.csv"
  if ! (( DRY_RUN )); then
    cmp -s "$WORK/prod_before.csv" "$WORK/prod_after.csv" \
      || die "row counts changed while the dump ran (live writes). The copy is not a clean snapshot of the counts; re-run in a quieter window"
  fi

  # 4. Registry row for this schema, without secrets (generated on the source, read-only).
  log "4/7 exporting the registry row for '$SCHEMA' (secrets replaced by placeholders)"
  src_sql "$WORK/registry_query.sql" "$WORK/registry_row.sql"
  if ! (( DRY_RUN )); then
    if ! grep -q '^INSERT INTO' "$WORK/registry_row.sql"; then
      log "WARNING: no health_registry.users row for schema '$SCHEMA' on prod; registry row not restored"
    fi
  fi

  # 5. Local cluster.
  log "5/7 creating local cluster at $OUT_ABS/pg (port $LOCAL_PORT, socket dir $OUT_ABS)"
  local_run env LC_ALL=en_US.UTF-8 "${TOOL_DIR}initdb" -D "$OUT_ABS/pg" -U postgres --auth=trust
  if ! (( DRY_RUN )); then
    cat >>"$OUT_ABS/pg/postgresql.conf" <<CONF
# copy_prod.sh (local disposable stand)
port = $LOCAL_PORT
listen_addresses = '127.0.0.1'
unix_socket_directories = '$OUT_ABS'
CONF
  else
    echo "+ append port/listen_addresses/unix_socket_directories to $OUT_ABS/pg/postgresql.conf"
  fi
  # pg_ctl needs a valid LC_ALL in the environment, or the postmaster fails on macOS.
  local_run env LC_ALL=en_US.UTF-8 "${TOOL_DIR}pg_ctl" -D "$OUT_ABS/pg" -l "$OUT_ABS/pg.log" -w -t 60 start
  local_run "${TOOL_DIR}psql" -X -q -v ON_ERROR_STOP=1 -h "$OUT_ABS" -p "$LOCAL_PORT" -U postgres -d postgres \
    -c "CREATE DATABASE $PROD_DB"

  # 6. Restore: registry structure, registry row, tenant schema. No --clean; no owners or grants.
  log "6/7 restoring into local database '$PROD_DB'"
  local_run "${TOOL_DIR}pg_restore" -h "$OUT_ABS" -p "$LOCAL_PORT" -U postgres -d "$PROD_DB" \
    --no-owner --no-privileges "$OUT_ABS/health_registry.dump"
  local_run "${TOOL_DIR}pg_restore" -h "$OUT_ABS" -p "$LOCAL_PORT" -U postgres -d "$PROD_DB" \
    --no-owner --no-privileges "$OUT_ABS/$SCHEMA.dump"
  if ! (( DRY_RUN )); then
    "${TOOL_DIR}psql" -X -q -v ON_ERROR_STOP=1 -h "$OUT_ABS" -p "$LOCAL_PORT" -U postgres -d "$PROD_DB" \
      -f "$WORK/registry_row.sql"
  else
    echo "+ psql ... -f $WORK/registry_row.sql"
  fi

  # 7. Compare local counts with production.
  log "7/7 comparing local row counts with production"
  local_psql "$WORK/counts.sql" "$WORK/local.csv"
  if (( DRY_RUN )); then
    log "dry-run: comparison skipped. Nothing was run."
    return 0
  fi

  local rc=0
  echo
  compare_counts "$WORK/prod_before.csv" "$WORK/local.csv" || rc=$?
  echo
  if (( rc != 0 )); then
    echo "copy_prod: ROW COUNT MISMATCH. The local copy does not match production." >&2
    echo "Cluster left running for inspection. Files: $OUT_ABS" >&2
    exit 1
  fi
  trap - ERR
  rm -rf "$WORK"

  cat <<EOF
copy_prod: OK. Local copy of '$SCHEMA' matches production row counts.

Local cluster: $OUT_ABS/pg   (port $LOCAL_PORT, socket dir $OUT_ABS)
Connect:       ${TOOL_DIR}psql -h "$OUT_ABS" -p $LOCAL_PORT -U postgres -d $PROD_DB
Stop:          ${TOOL_DIR}pg_ctl -D "$OUT_ABS/pg" stop
Delete:        rm -rf "$OUT_ABS"   (after the stand is done)

WARNING: $OUT_ABS holds personal health data (dumps and the restored cluster).
Do not commit it, do not copy it off this Mac, and delete it when finished.
EOF
}

if [[ "${BASH_SOURCE[0]:-$0}" == "$0" ]]; then
  main "$@"
fi
