# Stand scripts

## hrv_method_mix.sql (read-only HRV method mix)

Counts, per tenant schema (`-v schema=health_<name>`, optional `-v days=120`), the HRV observations by analytic_status / channel / method and whether each enters readiness formula 5 (`eligible`, `live_unattributed`, `other_method`, rest); counts only, no values.
The lead runs it on production with `PGOPTIONS="-c default_transaction_read_only=on" psql "$DSN" -X -v ON_ERROR_STOP=1 -v schema=health -f scripts/stand/hrv_method_mix.sql` and checks that no `other_method` row has `entering = t` (D-6).

## coverage_slice.sql (read-only coverage slice)

Measures how evenly each active profile records and syncs data over the last 90 days.
Output is aggregate counts and percentages only: no `qty` values, no payloads, no source names
(only a count of distinct sources). Profiles are labelled `p1`, `p2`, ... in registry order, with the schema name alongside.

Run on production (read-only; nothing is created, no temp tables):

```bash
PGOPTIONS="-c default_transaction_read_only=on" psql "$DSN" -X -v ON_ERROR_STOP=1 \
  -f scripts/stand/coverage_slice.sql
```

Requires PostgreSQL 16+ (uses `pg_input_is_valid`). `$DSN` must reach the aistack DB as a role that can read `health_registry.users` and every tenant `metric_points`.

How it works: a first query reads `health_registry.users` (active tenants only) and generates one
`UNION ALL` of per-tenant selects over `<schema>.metric_points`, filtered to `quality = 'ok'` and
`left(date,10) >= current_date - 91`. `\gexec` then runs the generated analysis. The output is one result set with columns
`profile, schema_name, section, bucket, n, total, pct`.

Sections:

- `sleep_nights_per_week`: complete ISO weeks inside the window. Bucket counts for `>=5`, `3-4`, `1-2`, `0` (`total` = weeks); `min`/`median`/`max` rows carry the statistic in `n`.
- `hr_days_per_week`: same shape, counting distinct local days with `heart_rate` per week.
- `sleep_gap_days`: gaps between consecutive nights with sleep, in days, for gaps of 2 days or more (`total` = count of those gaps). Consecutive nights (gap 1) are not reported.
- `sync_delay_by_day`: per night with live `sleep_total` data: first arrival (`min(received_at)`) minus the latest sleep timestamp of that night (≈ wake), bucketed `<6h`, `6-24h`, `1-3d`, `>3d` (`total` = days with live data). Negative values, if any, fall into `<6h`.
- `distinct_sources`: count of distinct non-empty `source` values in the window.
- `totals`: nights with sleep and days with heart rate in the 90-day window, and the number of complete weeks.

Definitions and mirrored logic:

- Sleep metric: `sleep_total` with `qty > 0`. The handler writes it from `sleep_analysis` (`internal/handler/health.go`, `sleep_analysis` case). A night counts once per local day, regardless of source.
- Heart rate metric: `heart_rate` (`internal/handler/health.go`, `heart_rate` case).
- Night date: the local calendar date from the `date` text (`left(date,10)`), with the offset kept in the text. This mirrors `experiments/dbt_metrics/models/native_sleep_stage_points_v1.sql` (`left(date,10)` for the summary day) and `semantic_hrv_observation_v1.sql` (`substring(date,1,10)` as the local writer date). The DBT `native_sleep_interval_v1.sql` derives `wake_date` from the last interval end at the profile timezone, which needs the `settings` table; this script avoids it on purpose.
- Date parsing: `local_day` uses `pg_input_is_valid(...,'date')`. Measurement timestamps require an explicit offset (`Z` or `+HHMM`/`+HH:MM`) and are cast with `::timestamptz`. Rows that fail either check are excluded from the affected sections.
- `quality = 'ok'` filter mirrors `native_sleep_stage_points_v1.sql` and `semantic_hrv_daily_v1.sql`.

Caveats:

- `received_at` can be overwritten on resend (`ON CONFLICT ... SET received_at`), so the sync delay is approximate: a resend makes the delay look smaller than the first arrival.
- The night delay ignores other metrics; daytime HR may sync on a different schedule.
- Partial first and last ISO weeks are excluded from the weekly distributions. Nights and heart-rate days in `totals` cover the full window.
- The script is only as good as the `date` text. Rows with a bad or offset-less date are skipped, not guessed.

## Result of the first prod run (2026-12-08)

`sync_delay_by_day` came out as `>3d` for 95–97 % of nights in every profile. That is an artefact, not real behaviour: the iOS app re-sends recent days and `ON CONFLICT ... SET received_at` moves `received_at` forward, so `min(received_at)` on `metric_points` is the last resend, not the first arrival. Sync delay must be measured from immutable `health_records.received_at` (see `docs/science-audit/stand-protocol.md` §2); the coverage sections (nights, HR days, gaps, sources) are unaffected.

## night_scale (night HRV z scale, stage 4.E)

`go run ./scripts/stand/night_scale --dsn "host=<socket dir> port=<port> user=postgres dbname=aistack" --schema health --from <first year>-01-01` compares linear SDNN against ln(SDNN) for the night HRV z on the chronological last third of usable dates (skew, tail rates, calibration error) and reports how often the spread floors bind for HR and HRV.
Prints aggregates only (no values, no dates); needs a local copy of a tenant schema (see COPY.md), never production.
