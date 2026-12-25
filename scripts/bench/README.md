# Full-history recompute bench

`full-recompute.sh` measures what a formula or identity bump costs end to end:
the Go cache maintenance (`RunCacheMaintenance`) and the dbt aggregate worker
(`tenant_aggregate_worker.py`), against one isolated synthetic tenant on a
throwaway local PostgreSQL 17. It never touches production and does not need
Docker. Plan: `docs/ai-plans/2026-12-07-fast-full-recompute-v2.md` (unit M0).

```bash
# prerequisites: Homebrew postgresql@17, go, python3.12 (a venv with requirements.lock is created in the scratch dir)
scripts/bench/full-recompute.sh --days 365 --workload full               # quick end-to-end check
scripts/bench/full-recompute.sh --days 3500 --workload full,score,policy # admin-sized corpus, one run each
scripts/bench/full-recompute.sh --days 3500 --runs 3 --workload full --scratch ~/bench-scratch --keep
scripts/bench/full-recompute.sh --from-dump ~/health.dump --dump-schema health --workload full
```

Options: `--days N` (30..4000, default 3500), `--from-dump FILE` (custom-format
`pg_dump` of a profile schema; `--dump-schema` names that schema, default
`health`; only `metric_points`, `health_records` and `workouts` are restored,
the caches are rebuilt by the bench), `--workload full,score,scorefull,policy`,
`--runs K` (repeats per workload, each from the same snapshot), `--scratch DIR`
(default: a new temp dir; with `--keep` the PostgreSQL data and the snapshot
survive, so a later call with the same `--scratch` skips corpus load and the
initial build), `--xml FILE` (reuse a generated export), `--batch-days N`
(worker `HEALTH_DBT_BATCH_DAYS`, default 16), `--worker-env K=V` (repeatable, extra worker environment, e.g. `HEALTH_DBT_THREADS=2`), `--no-parse-cache`, `--timeout`.
`--worker-project DIR` runs the worker (and its dbt project) from another `experiments/dbt_metrics` copy, e.g. a checkout of an older revision, for before/after runs from one snapshot.
Workload `worker` bumps only `hdbt_state.formula_id` (the worker leg of `full` without the Go phases). Workload `replay` drops the decision results and queues every receipt again (a receipt backlog; only decision replay runs). While a worker leg runs, `sample-connections.py` records the peak number of PostgreSQL client backends of the tenant login (`control`, `dbt`, `other`) into `connections.json` and the report.

## What it does

1. `initdb`/`pg_ctl` a cluster in the scratch dir on a free port; bootstrap the fixed
   `health_admin`/`health_registry` identities (`tenant_isolation --mode bootstrap-db-identities`).
2. `scripts/bench/driver provision`: an isolated tenant through `tenants.AdminProvisioner` (UUID-derived login,
   schema ownership, ACLs, `__tenant_identity` marker), enrolled in the worker (`hdbt_state.shadow_enabled`). The DSN file is mode 0400.
3. Corpus: `seed_bench_tenant --dry-run --xml-out ... --days N --density prod`, imported by
   `driver import` through the real `storage.ImportSession`.
4. Initial build (first maintenance run plus worker bootstrap). It is timed too and is the pre-bump state. The
   script checks the preconditions (journal completed at the current identity, worker ready at the journal
   generation, backfill/dirty/decision queues empty) and takes a snapshot database (`CREATE DATABASE ... TEMPLATE`).
5. Per run: restore the snapshot, apply the bump, start the worker and `driver maintain`, poll once a second until
   the completion conditions hold, print per-phase tables.

## Bumps (no production hook)

| workload | bump | work expected today |
|---|---|---|
| `full` | journal `completed_identity` set to a stale value; `hdbt_state.formula_id` set to a stale value | all eight Go phases over all dates plus worker FORMULA bootstrap (inventory + batches) plus decision replay |
| `score` | journal `completed_identity` and the per-phase key (`_cache_maintenance_phases_v1`: base identity and a stale `derived` component) | a score-formula bump with trusted per-phase components: only the `derived` Go phase (asserted exactly); the worker leg is idle |
| `scorefull` | journal `completed_identity`, per-phase key removed | the legacy case (a journal without trusted components): all eight Go phases, as before U5; the worker leg is idle |
| `policy` | a copy of `experiments/dbt_metrics` whose `metric_presentation.yml` has a changed `insight_policy.z`; the worker runs from the copy | no Go work; no aggregate bootstrap. The "today producer" (Go, through the briefing path) is not driven by the bench |

Changing the journal/state rows is exactly what a code bump looks like to the runner (`BeginCacheMaintenance`
sees `completed_identity != CacheMaintenanceIdentity()`; the worker sees `formula_id != FORMULA`), so no
test-only code exists in the server or worker.

## Completion conditions (plan section 1, H1)

(a) journal: no target and `completed_identity` equals the current identity; (b) worker: `ready`,
`source_generation` equals the journal generation, no backfill or dirty rows, formula current, last status
`idle`/`published`; (c) decision queue has no pending or blocked receipt. Condition (d), an authenticated
API read of a changed historical value with its provenance, is **not** covered: the bench has no HTTP server.

## Log lines it reads

Go (stderr of `driver maintain`, emitted by `RunCacheMaintenance`):

```
cache_maintenance_phase phase=aggregates dates=3500 units=3500 seconds=412.300 retries=0 longest_gate_hold_ms=950
cache_maintenance_run identity=sha256:... result=ok seconds=900.100 phases=8 retries=0 longest_gate_hold_ms=950
```

`seconds` is wall time from the phase's first unit to its last, including gate waits and journal commits.
`retries` counts ladder step-downs; `longest_gate_hold_ms` is the longest single background hold of `cacheMu`.

Worker (stdout, one extra JSON line before the usual `{"status": ..., "consecutive_failures": ...}` line, only
for polls that did work):

```
{"event": "cycle", "result": "building", "kind": "bootstrap+decision_replay", "dates": 16, "receipts": 16,
 "stale": 0, "dbt_builds": 2, "dbt_seconds": 10.1, "dbt_aggregate_seconds": 6.6, "dbt_decision_seconds": 3.6,
 "parse": "cold", "decision_seconds": 3.7, "total_seconds": 10.5, "failures": 0}
```

`parse` is `cold`/`warm` (partial-parse state restored or not), `disabled` without `HEALTH_DBT_PARSE_CACHE_DIR`,
`mixed` if both occurred in one poll.

Local numbers (laptop, one PostgreSQL, Go and dbt on the same CPUs) are not production numbers.
