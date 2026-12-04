# seed_bench_tenant

Deterministic, synthetic multi-year corpus for benchmarking full-tenant
recompute. Writes only into the disposable `bench` / `health_bench` tenant
(any other username/schema is refused). No personal data: every value comes
from formulas and a seeded RNG.

```bash
DATABASE_URL=postgres://... go run ./cmd/seed_bench_tenant \
  --days 3500 --density prod --seed 1 --anchor 2026-12-01 --late-fraction 0.03
go run ./cmd/seed_bench_tenant --dry-run   # generate + print row count and sha256, no DB
```

- `--days` 30..4000 (default 3500). `--density review|prod`; `prod` is calibrated to
  production per-metric/source rows per day (about 2,250 rows/day, about 7.5M rows
  for 3500 days). `review` is a handful of rows per day.
- Identical arguments give identical rows (compare the `--dry-run` sha256).
  The default anchor is fixed; `--anchor today` is not reproducible across days.
- Timestamps use the repo's TEXT `YYYY-MM-DD HH:MM:SS ±HHMM` in `--tz`
  (default Europe/Belgrade), so both +0100 and +0200 appear and DST days have
  23/25 real hours.
- `--late-fraction` of points get `received_at` 2..9 days after the measured date.
  A ring-like second source (`BenchSeed RingConn`) is present on about 55% of days
  in the last 60% of the history.
- Schema: tables are created first, rows are loaded with `COPY`, then the production
  tenant migration (`MigrateSchemaContractContext`, incl. deployment indexes such as
  `idx_points_metric_instant`) builds all secondary indexes on the loaded data.
- Loading uses `COPY` into `metric_points` (plus one `health_records` row per
  received day) at roughly 100k rows/s; `--reset` (default) first removes prior
  `BenchSeed%` rows.

Not populated: `daily_scores`, caches, `hourly_metrics`/`minute_metrics`,
readiness/energy snapshots, workouts, catalog dirty-marking, `quality` flags.
Run the recompute under test to build those. `seed_review_tenant` is unrelated
and unchanged.
