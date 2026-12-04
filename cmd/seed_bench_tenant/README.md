# seed_bench_tenant

Builds a **disposable benchmark database** with a deterministic, multi-year
synthetic Apple Health history for one tenant. All values are synthetic; no
personal data.

```bash
go run ./cmd/seed_bench_tenant \
  --dsn 'postgres://admin@host:5432/health_bench?sslmode=disable' --create-db \
  --days 3500 --density prod --seed 1 --anchor 2026-12-01
go run ./cmd/seed_bench_tenant --dry-run          # generate + print record count and sha256, no DB
go run ./cmd/seed_bench_tenant --dry-run --xml-out /tmp/export.xml
```

## Safety

- The target database name must match `^health_bench(_[a-z0-9]+)?$`.
- The maintenance connection is a copy of the parsed `--dsn` config (TLS, routing,
  credentials preserved) with database `postgres`; an explicit `--admin-dsn` must
  name the same host and port, and server identity (`pg_control_system()`) and the
  database oid are re-proven before anything destructive.
- `--dsn` must be a single host; `target_session_attrs=any` (the default) is allowed, other values are not; `--admin-dsn` must name
  database `postgres` (the one canonical maintenance database). Every write-capable
  storage pool re-checks server id, database oid and marker on each new connection
  (the registry package only takes a DSN, so its writes are bracketed by checks).
- One advisory lock on the maintenance database is held for the whole run
  (verification, drop/create, load, cleanup); an overlapping run is refused.
- `--create-db` drops the database only if it already carries the
  `bench_fixture_marker` table written by this tool, then recreates it and writes
  the marker. Failure cleanup drops only the instance (oid) this run created.
- Before any write the tool refuses a database without the marker, containing any
  schema other than `public`, `health_registry` and `health_bench`, or (without
  `--create-db`) already provisioned. Refusals run no DDL.
- Registry objects, the tenant schema and the login are created only inside that
  database through the production paths (registry, `MigrateSchemaContractContext`).
  Generated credentials are never printed.
- A failed load of a database created by this run drops it again (no half state).
  Reseeding means recreating the database, so no derived tables, caches or catalog
  survive from an earlier corpus.

## What it does

- The generator streams a synthetic `export.xml` (no file on disk) straight into
  the production parser and `storage.ImportSession`, the same path as `cmd/import`:
  real receipts, origin, grain, `health.IsImpossible` quality filtering, offset
  rendering and sleep-stage expansion (each asleep stage also yields `sleep_total`;
  a coarse `AsleepUnspecified` record yields `sleep_total` + `sleep_unspecified`).
- `--density prod` is calibrated to production rows per day per metric and source
  (about 2,100 points/day, about 7.5M points for 3500 days). `review` is a handful
  of records per day. Sleep stages and coarse sleep for each source come from one
  night timeline. Values are absolute and inside the quality ranges;
  `--impossible-fraction` swaps a share of heart-rate/HRV samples for out-of-range
  values to exercise the quality gate.
- Two sources besides the Watch: iPhone, and a ring-like source worn in 4-day
  blocks on about 55% of days in the last 60% of the history (a quarter of its
  nights are coarse-only).
- Timestamps are the repo's TEXT `YYYY-MM-DD HH:MM:SS ±HHMM` in `--tz`
  (default Europe/Belgrade): both +0100 and +0200 appear, and DST days have 23/25
  real hours. Identical arguments give identical records (compare the sha256).
  The default anchor is fixed; `--anchor today` is not reproducible across days.
- `--days` 30..4000 (default 3500).

## What it does not populate or model

- Live (Health Auto Export JSON) ingest and late-arriving data: everything comes
  through the XML import, so `received_at` is the import time and origin is
  `apple_health_xml`. Replaying recent days through `InsertRaw`/`InsertPoints` is a
  possible second phase.
- XML export-time offset rendering of historical samples (each record is rendered
  with its own true offset), workouts, `daily_scores`, caches, snapshots and
  anything the recompute under test builds.
- `sleep_total` per night is derived (about 27 rows on Watch nights, above the
  18.7 seen in production, where `sleep_core` is the calibrated 18).

Run the tool and its DB tests only against a dedicated disposable cluster where no other
client creates or drops `health_bench*` databases: oid lookups and check-then-drop are
not atomic across processes.

Tests: `go test ./cmd/seed_bench_tenant/`; the DB tests also need
`HEALTH_DB_TESTS=1 READINESS_TEST_DSN=postgres://postgres@127.0.0.1:55434/postgres?sslmode=disable`
(a superuser DSN; each test creates and drops its own `health_bench_t…` database).
`UPDATE_GOLDEN=1` regenerates the pinned goldens when the corpus change is intended.
