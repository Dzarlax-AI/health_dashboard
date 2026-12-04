# T5a: Go aggregate layer inventory (read-only)

Source: `origin/main` at `43c266e`, read from a `git archive` export at `/private/tmp/claude-501/s/539378256493/scratchpad/src/`.
Paths are relative to the repo root `health_processing/`. Line numbers match origin/main. "unverified" marks items I did not confirm in code.

Scope note: `aggregate` = `hourly_metrics`, the aggregate columns of `daily_scores`, and `minute_metrics`.

## 0. Headline facts

- `minute_metrics` is no longer populated. Only deletes and reads that fall through remain (`internal/storage/queries.go:419`, `queries.go:672`). `CLAUDE.md:128` and `:151` still describe it as a live cache. `cmd/backfill/main.go:36` ("metric_points -> minute_metrics -> hourly_metrics") is stale.
- Live aggregate writes go through `UpsertRecentCache` (`internal/storage/aggregates.go:215`). Backfill writes go through `BackfillAggregates` (`aggregates.go:430`). Both are SQL-heavy and use different SQL for the same columns (see section 5).
- Three separate writers set `daily_scores.steps` and two set the sleep columns.

## 1. Writers

### 1a. hourly_metrics (columns: metric_name, hour, source, avg_val, min_val, max_val, sample_count; DDL `internal/storage/db.go:240-250`)

| Function | file:line | Trigger | Columns written |
|---|---|---|---|
| `UpsertRecentCache` -> `rebuildRecentAggregateDate` -> `writeRecentHourlyCatalog` | `internal/storage/aggregates.go:215`; `internal/storage/cache_maintenance_hrv.go:105-120`; `aggregates.go:309-320` | Ingest inline refresh (`internal/handler/health.go:134` `refreshCache`), startup cache maintenance (`cmd/server/main.go:744-749` -> `internal/storage/cache_maintenance_runner.go:19,27`), quality audit (`internal/storage/quality_audit.go:365`), `cmd/migrate_sleep_unspecified/main.go:218`, `cmd/seed_review_tenant/main.go:182` | all 7 |
| `upsertHourlyAvgForDate` (SQL `sql/aggregates/live_hourly_avg.sql:6-8`) | `internal/storage/aggregates.go:324-332` | same as above | all 7 (avg/min/max/sample_count upsert) |
| `upsertHourlySumForDate` (SQL `sql/aggregates/live_hourly_sum.sql:12-17`) | `internal/storage/aggregates.go:336-348` | same as above | all 7 |
| `clearWithdrawnStepHours` (DELETE, `sql/aggregates/withdrawn_step_hours.sql:12`) | `internal/storage/aggregates.go:351-366` | called from `upsertHourlySumForDate` (`aggregates.go:339`) and `buildHourlyMetric` (`aggregates.go:905,907`) | DELETE of step_count rows |
| `upsertHourlySleepForDate` (DELETE `aggregates.go:385`, SQL `sql/aggregates/live_hourly_sleep.sql:1-7`) | `internal/storage/aggregates.go:374-400` | same as above | DELETE sleep_% rows for date, then INSERT all 7 |
| `buildHourlyMetric` (SQL `legacy_hourly_avg` at `aggregates.go:888`, `legacy_hourly_sum` at `:890`; DELETE at `:920`) | `internal/storage/aggregates.go:860-930` | `BackfillAggregates` (per metric, goroutines, `aggregates.go:446-470`) | all 7 |
| `BackfillAggregates` | `internal/storage/aggregates.go:430-486` | `cmd/backfill/main.go:37` (`--force` flag at `:23-27`); `cmd/import/main.go:184` (`BackfillAggregates(true)`, after promote); `cmd/server/main.go:822` (`runCacheBackfill`); `cmd/server/main.go:778-812` (`makeBackfillFn`, admin/import callback) | via `buildHourlyMetric` |
| `forceRebuildAggregatesLocked` | `internal/storage/aggregates.go:518-545` | `BackfillAggregates(force=true)` (`aggregates.go:437`) | DELETE all minute_metrics (`aggregates.go:532`) and DELETE hourly_metrics where metric_name<>'step_count' (`aggregates.go:532`) |
| Admin backfill POST | `internal/ui/handler.go:246` (route), `internal/ui/handler.go:2386-2406` (`?force=1` -> `backfill(force)`); `internal/api/maintenance.go:119` (spec) | `POST /api/admin/backfill` | via `makeBackfillFn` |
| Import promote | `internal/ui/import_handler.go:169-172` (`BackfillFor`), `internal/ui/import_handler.go:312` (`InvalidateDateRangeAggregates`) | after an import commit | via backfill / invalidate |
| `InvalidateDateRangeAggregates` (DELETE `admin.go:299-301`) | `internal/storage/admin.go:272-310` | import path only (`internal/ui/import_handler.go:312`) | DELETE hourly rows for date range (`admin.go:299`); DELETE daily_scores rows for date range (`admin.go:304`) |
| `DedupInstantRenderings` / `clearInstantDedupCells` (DELETE hourly `instant_dedup.go:339`, minute `:344`) | `internal/storage/instant_dedup.go:329-345`, `:488`, `:643` | `cmd/dedup_instant` (per `cmd/` listing) | DELETE hourly and minute cells |
| `finalizeQualityChanges` (DELETE hourly `quality_audit.go:342`, minute `:351`) | `internal/storage/quality_audit.go:308-365` | quality audit (`internal/ui/handler.go:3934` `adminQualityAudit`; `quality_audit.go:156,254`) | DELETE hourly and minute rows for metric and dates |
| HRV repair prep (DELETE `cache_maintenance_hrv.go:54`, `:89`; minute `:57`) | `internal/storage/cache_maintenance_hrv.go:18-60`, `:85-95` | ingest HRV repair (`recordCacheDirtyWithHRVRepairsTx`, `prepareHRVRepair`) | DELETE heart_rate_variability hourly and minute rows |
| `rebuildHistoricalHourlyMetric` (DELETE `cache_maintenance_aggregate.go:151`) | `internal/storage/cache_maintenance_aggregate.go:115-180` | startup cache maintenance replay (`RunCacheMaintenance`, `cache_maintenance_runner.go:37`) | DELETE then `legacy_hourly_*` rebuild (unverified beyond the DELETE) |
| Step withdrawal (DELETE minute `step_withdrawal.go:100`) | `internal/storage/step_withdrawal.go:100-111` | step repair (`repairWithdrawnSteps`) | DELETE minute_metrics step_count; hourly deletes in same function unverified |
| `cmd/migrate_sleep_unspecified` DELETE | `cmd/migrate_sleep_unspecified/main.go:194-197` | manual migration command | DELETE sleep_% hourly rows for dates, then `UpsertRecentCache` (`:218`) |
| Seeder DELETE | `cmd/seed_review_tenant/main.go:301` | seeder | DELETE hourly where source LIKE 'ReviewSeed%' |

### 1b. daily_scores aggregate columns (hrv_avg, rhr_avg, steps, calories, exercise_min, spo2_avg, vo2_avg, resp_avg, sleep_total, sleep_deep, sleep_rem, sleep_core, sleep_awake, sleep_unspecified)

DDL: `internal/storage/db.go:255-275`. Additive column migrations: `internal/storage/indexes.go:138-190`.

| Function | file:line | Trigger | Columns written |
|---|---|---|---|
| Live daily upsert (SQL `sql/aggregates/live_daily.sql:10-17`) via `writeDailyScores` | `internal/storage/aggregates.go:417-428`; `internal/storage/cache_maintenance_hrv.go:117` (`rebuildRecentAggregateDate`) ; `internal/storage/legacy_sleep_dbt.go:18-35` (`liveDailySQL`) | `UpsertRecentCache` (all live triggers in 1a) | hrv_avg, rhr_avg, sleep_total/deep/rem/core/awake/unspecified, steps, calories, exercise_min, spo2_avg, vo2_avg, resp_avg, computed_at (ON CONFLICT retained values from prior row, `live_daily.sql:14-17`) |
| Live sleep selection (`sql/aggregates/live_daily_go_sleep.sql`) and Go cross-validation pick | `internal/storage/aggregates.go:97-103` (`sleepCrossValidationPickSourceExpr`) and `aggregates.go:67` | same | sleep_* |
| Legacy sleep block (SQL `sql/aggregates/legacy_daily_sleep.sql`, query at `aggregates.go:832`) | `internal/storage/aggregates.go:808-846` (`buildDailySleepBlock`) | `BackfillAggregates` (via `buildDailyMetricColumns`, `aggregates.go:619`) | sleep_total/deep/rem/core/awake/unspecified |
| Legacy per-column upsert (`sql/aggregates/legacy_daily_upsert.sql:1-3`) | `internal/storage/aggregates.go:708-790`, esp. `:780`; `aggregates.go:696-706` (`historicalDailyMetricSQL`) | `BackfillAggregates` (`buildDailyMetricColumns`, `aggregates.go:587-628`) and `cache_maintenance_aggregate.go:177` | hrv_avg, rhr_avg, calories, exercise_min, spo2_avg, vo2_avg, resp_avg |
| Steps (legacy path) INSERT from metric_points | `internal/storage/aggregates.go:748-750` | `BackfillAggregates` | steps |
| Steps (withdrawal path) UPDATE | `internal/storage/sql/aggregates/withdrawn_step_hours.sql:29`, called from `internal/storage/aggregates.go:351-366` | `UpsertRecentCache` and backfill | steps |
| Instant dedup UPDATE (aggregate column nulling and sleep UPDATE) | `internal/storage/instant_dedup.go:368`, `:379` | `cmd/dedup_instant` | nulls specified column; sleep_* |
| Quality-audit column nulling | `internal/storage/quality_audit.go:356` | quality audit | `SET <column>=NULL` for metric columns |
| HRV dirty nulling (aggregate and score columns together) | `internal/storage/cache_maintenance_hrv.go:60`, `:92` | HRV repair | hrv_avg=NULL, readiness=NULL, score_version=NULL (`:60`); hrv_avg=NULL (`:92`) |
| Admin range delete (whole row) | `internal/storage/admin.go:304` | import promote (`import_handler.go:312`) | DELETE entire daily_scores rows in range |
| Seeder full delete / upsert | `cmd/seed_review_tenant/main.go:304` (`DELETE FROM daily_scores`, unconditional), `:472` (INSERT), `:532` (UPDATE) | seeder | all |

### 1c. minute_metrics

No INSERT found in origin/main. Writes are DELETEs only: `internal/storage/aggregates.go:532`, `instant_dedup.go:344`, `quality_audit.go:351`, `cache_maintenance_hrv.go:57`, `step_withdrawal.go:100`. Columns read: `metric_name`, `minute`, `source`, `avg_val`, `min_val`, `max_val` (`internal/storage/schema_contract_columns.go:300-305`). Reads fall through to `metric_points` (`queries.go:419`, `:672`).

### 1d. Non-aggregate columns written to daily_scores (listed separately, not part of the migration scope)

| Columns | Function | file:line | Trigger |
|---|---|---|---|
| readiness, score_version | `RecomputeReadinessSince` INSERT ON CONFLICT | `internal/storage/scores.go:56`, `:164-170` | ingest, `UpsertRecentCache(recomputeReadiness=true)`, backfill scores |
| readiness, score_version (nulling) | `InvalidateRecentScores` `scores.go:196-204`; `BackfillScores` `scores.go:223`, `:233` | `scores.go:196-235` | admin, `BackfillScores(force)` |
| readiness, score_version | `cache_maintenance_runner.go:172` (`rebuildMaintenanceDependencies`) | startup cache maintenance | |
| energy_capacity, energy_eod_current, energy_drain, energy_verdict | `internal/storage/energy_history.go:36-41` | energy snapshot writer | |
| baseline_hr_overnight | `internal/storage/baseline_hr_overnight.go:119-121` (`upsertBaselineHROvernightForDateContext`), called from `aggregates.go:257` and `aggregates.go:662` (`buildBaselineHROvernightAll`) | `UpsertRecentCache`, backfill | |
| sustained_hr_load, stress_flags | `internal/storage/sustained_hr_load.go:359-360` (`UPDATE daily_scores SET sustained_hr_load=...`), `:412` (`UpsertSustainedHRLoadForDate`), `:424` (`buildSustainedHRLoadAll`) | `UpsertRecentCache` (`aggregates.go:262`) and backfill | |
| computed_at | every writer above | | |

## 2. Readers

Marked `hdbt` where a dbt-backed alternative path already exists.

| Function | file:line | Consumer | Columns / table read | hdbt alternative |
|---|---|---|---|---|
| `GetMetricData` / `metricDataFromCache` | `internal/storage/queries.go:419-433`, `:478-500` | `/api/metrics/data` (`internal/ui/handler.go:212`), MCP via `metric_compatibility_read.go:349` | hourly_metrics via `chartHoursRelation` (`published_chart_hours.go:17-44`) | none (unverified) |
| `metricDataDayFromHourly` | `internal/storage/queries.go:525` | metric data by day | hourly_metrics | none |
| `metricDataBySourceFromCache` | `internal/storage/queries.go:664-680` | metric by source | hourly_metrics | none |
| `latestMetricValues` / `GetLatestMetricValues` | `internal/storage/queries.go:165-220` | `/api/metrics/latest` (`internal/ui/handler.go:210`), `metric_compatibility_read.go:281` | hourly_metrics (MAX hour, avg) | none (unverified) |
| `ListMetrics` | `internal/storage/queries.go:283` | `/api/metrics` (`handler.go:209`) | hourly_metrics | none |
| `stepChart` / `stepChartBySource` (hdbt-aware steps) | `internal/storage/step_source_hours.go:21`, `:56`, `:82-85`; `queries.go:404`, `:651` | step charts | hourly_metrics step_count | yes: `readHDBTSteps` (`hdbt_steps.go:27-97`) via `dailyStepSeriesTx` gate |
| `dailyStepSeriesTx` (legacy daily steps) | `internal/storage/step_daily_series.go:55-66`, `:114-145` | daily step series | hourly_metrics step_count and steps | yes: `readHDBTSteps` at `step_daily_series.go:92`, `hdbt_steps.go:27`; fallback at `step_daily_series.go:66` |
| `currentHDBTStepsSQL` | `internal/storage/hdbt_steps.go:106-120` | steps reader | hdbt_* step tables | n/a (is the alternative) |
| `physicalStepTotalsSQL` (live step totals) | `internal/storage/physical_step_hours.go:20`; used in `aggregation_sql.go` `{{DAILY_STEP_TOTALS}}` | live daily steps | hourly_metrics | yes: `dbtmetrics.DailyStepTotalsSQL` |
| `readDailyCatalogRows` (daily catalog, hdbt gated) | `internal/storage/daily_catalog_reader.go:33-60`, `:52-79`; callers `briefing.go:33`, `illness_evidence.go:410` | briefing and illness evidence | daily_scores LEFT JOIN hdbt_daily_metrics (sleep_*, steps, calories, resp_avg, rhr_avg, spo2_avg, vo2_avg, exercise_min) | yes: `hdbt_daily_metrics`; gate is all-or-nothing for the whole statement (`daily_catalog_reader.go:33-45`) |
| `rawMetricsFromDailyScoresAt` | `internal/storage/briefing.go:20`, `:37-131`; callers `local_readiness_decision.go:52`, `historical_daily_insight_snapshot.go:51` | readiness input and briefing | daily_scores aggregate columns (30-day read) | none |
| `GetHealthBriefing` / `getHealthBriefing` | `internal/storage/briefing.go:647-672`, `:794`, `:831`, `:925`; `briefing.go:592-627` (`intradayPartialSum`, `chronicAvgContext`) | `/api` dashboard (`internal/ui/handler.go:924`, `:2016`, `:2237`), `internal/ui/sections.go:207`, `internal/notify/report.go:318`, `:573`, `internal/notify/daytime.go:123`, `internal/mcpserver/tools.go:23`, `internal/storage/ai_orchestrator.go:66`, `internal/storage/daily_insight_bundles.go:204`, `internal/storage/local_shadow_energy.go:32` | hourly_metrics and daily_scores | partial (via `readDailyCatalogRows`) |
| `readinessFromCache` | `internal/storage/scores.go:122` (SELECT date, readiness), `briefing.go:1013` | readiness / briefing | readiness (non-aggregate) | n/a |
| `readinessHistory` | `internal/ui/handler.go:1850`, route `:236` | `/api/readiness-history` | readiness (non-aggregate) | n/a |
| `GetEnergyHistory` | `internal/storage/energy_history.go:80`; route `internal/ui/handler.go:1877`, `:237` | `/api/energy-history` | energy_* (non-aggregate), daily_scores | n/a |
| `loadDailyEnergyInputs` | `internal/storage/energy_compute.go:159` | energy bank (`energy_compute.go:115` `ComputeBankForToday`), `local_shadow_energy.go:152`, `sleep_rollout_serving.go:100`, `sleep_episode_study.go:529` | daily_scores aggregate and sleep | none |
| `EarliestCompleteDailyScore`, `EnergyBackfillCoverage` | `internal/storage/energy_backfill_range.go:28`, `:48` | energy backfill (`internal/ui/energy_backfill_handler.go:221`) | daily_scores | none |
| `LoadSleepRows` | `internal/storage/recovery_stability_writer.go:80`, `:95` | recovery stability writer | daily_scores sleep | none |
| `LoadAutonomicRows` | `internal/storage/acute_risk_writer.go:54` | acute risk writer | daily_scores | none |
| `DetectLowSleepContextPrompt`, `contextSleepSourceStats`, `contextSleepAwakeHours`, `contextRepeatedShortNights` | `internal/storage/context_prompt.go:291-317`, `:362`, `:527`, `:556-573` | notify context prompt (`internal/storage/inbox_stage3.go:887`, `context_prompt.go:484`) | hourly_metrics, daily_scores | none |
| `getLocalShadowReadiness` / `loadLocalShadowSleep` | `internal/storage/local_shadow_readiness.go:67`, `:131` | shadow readiness | hourly_metrics, daily_scores | none |
| `illnessLoadValue`, `dailyScoreValue`, `rhrEvidence`, `respiratoryEvidence`, `stressFlagsForDate` | `internal/storage/illness_evidence.go:81`, `:93`, `:206-222`, `:304`, `:361-370`, `:411`, `:474` | illness suspicion scoring | daily_scores columns (incl. stress_flags, sustained_hr_load) | partial via `readDailyCatalogRows` at `illness_evidence.go:410` |
| `sustainedHRLoadEvidenceFrom`, `energyZThresholdContext` | `internal/storage/illness_evidence.go:269`, `internal/storage/sustained_hr_load.go:282` | sustained HR scoring | daily_scores | none |
| `personal_baseline` `baselineSampleSource` | `internal/storage/personal_baseline.go:475-521` | personal baseline | daily_scores | none |
| `studySleepBaseline` | `internal/storage/sleep_episode_study.go:496` | sleep study | daily_scores sleep_total | none |
| `stress_validation` / `ComputeStressDistributionStats` | `internal/storage/stress_validation.go:118-168`; `internal/storage/stress_backfill.go:171-195` | stress validation and backfill | daily_scores | none |
| `calendarAlignedValues`, `fetchDailyMetric` | `internal/storage/briefing.go:1198`, `:1288-1296` | briefing alignment | daily_scores, hourly_metrics | none |
| `readChartHours`, `chartHoursRelation` | `internal/storage/published_chart_hours.go:17-44` | charts | hourly_metrics | none |
| `GetCacheStatus`, `GetDataGaps` | `internal/storage/admin.go:72`, `:161`, `:356-367`; `internal/ui/handler.go:1223`, `:2372`, `:3919` | admin UI | COUNT/MIN/MAX on both | none |
| `HasStaleScores`, `NeedsForceBackfill` | `internal/storage/scores.go:102-110`; `internal/storage/db.go:83-90` | backfill gating | daily_scores, hourly_metrics | none |
| `listMetricNames` | `internal/storage/aggregates.go:188-213` | backfill driver | hourly_metrics | none |
| Dbt worker bootstrap reads | `experiments/dbt_metrics/scripts/tenant_aggregate_worker.py:106`, `:157-162`, `:229-230`, `:252`, `:257` | `tenant_aggregate_worker.py` (dbt worker) | hourly_metrics and daily_scores as legacy inputs | this IS the dbt path |
| `internal/sleepshadow/rebuild_inputs.go:23-25`, `rebuild.go:373` | sleep shadow rebuild | daily_scores, hourly_metrics | none |
| `cmd/readiness_probe`, `cmd/illness_probe`, `cmd/readiness_sleep_capture_probe` | probes | daily_scores | none |

## 3. Retained inputs that cannot be rebuilt from metric_points alone

| Input | Evidence (file:line) | Why it is not rebuildable from metric_points |
|---|---|---|
| Legacy daily_scores values in the worker bootstrap | `experiments/dbt_metrics/scripts/tenant_aggregate_worker.py:162` (calendar union includes `daily_scores` dates); `:229` (neighborhood calendar); `:252` (`insert into hdbt_w_daily select {DAILY} from daily_scores`) | Dates that exist only in legacy daily_scores survive the bootstrap. Any row there that metric_points does not cover is retained. |
| Legacy hourly step cells (step_count in hourly_metrics) | `experiments/dbt_metrics/scripts/tenant_aggregate_worker.py:257`; `internal/storage/physical_step_hours.go:20`; `experiments/dbt_metrics/models/step_hour_state.sql` (prior_hours upgrade read, lines ~17-22) | Pre-state-model installs seed step cells from the last hourly publication. |
| Prior daily values carried forward (dbt) | `experiments/dbt_metrics/models/daily_metrics.sql:14-16` (previous_daily steps on first run), `:46-75` (`prior` join and `{{ this }}` retention for hrv/rhr/sleep/calories/exercise/spo2/vo2/resp unless withdrawn) | Retained over unchanged dates. Only correct while the prior row is valid. |
| Prior daily values carried forward (Go) | `internal/storage/aggregates.go:21-27` (live_daily SQL retention), `internal/storage/sql/aggregates/live_daily.sql:14-17`, `experiments/dbt_metrics/daily.go:32` (`DailyRetainedValuesSQL`) | Go and dbt both keep previous daily values on conflict. |
| Step withdrawals | `experiments/dbt_metrics/models/daily_metrics.sql:62` (`hdbt_i_daily_withdrawals`); `internal/storage/step_withdrawal.go:26`, `:100-111`; `internal/storage/sql/aggregates/withdrawn_step_hours.sql:1-29` | Withdrawal of a step hour depends on the earlier stored cell and whether a source hour was explicitly ineligible. |
| Step evidence / verified withdrawals | `experiments/dbt_metrics/models/step_hour_state.sql` (`verified_step_withdrawals` receipts CTE) ; `internal/storage/step_source_hours.go:11-13` ; `hdbt_*` tables | Needs stored receipts for proven withdrawals. |
| Dedup survivor history | `internal/storage/instant_dedup.go:773` (`ensureInstantDedupBackup`) ; `docs/INSTANT_DEDUP.md` (not re-read) | Backup table records what was removed. Unverified against current code. |
| Dirty cache obligations and HRV repair journal | `internal/storage/cache_maintenance_hrv.go:18-60`, `:130-200` | Dirty state and repair markers in `settings`, not in metric_points. |
| Non-aggregate columns retained in daily_scores | `energy_*`, `readiness`, `sustained_hr_load`, `stress_flags`, `baseline_hr_overnight` (see 1d) | Not derivable from the aggregate pipeline. |

## 4. dbt equivalents today

Models under `experiments/dbt_metrics/models/`:

| dbt model | Produces | Go aggregate target | Notes |
|---|---|---|---|
| `hourly_metrics.sql` (alias `hdbt_w_hourly` under worker) | hourly rows for avg and sum metrics plus step rows from step_hour_state | `hourly_metrics` (metric_name, hour, source, avg_val, min_val, max_val, sample_count) | `hourly_metrics.sql:1-35` ; uses `hourly_avg_rows`, `hourly_sum_rows`, `step_hour_state` |
| `step_hour_state.sql` (alias `hdbt_w_step`) | step cells with withdrawn and proven_input flags | step_count rows of hourly_metrics (avg_val, min_val, max_val, sample_count) | `step_hour_state.sql:1-30` ; there is no dbt column for `withdrawn` in Go |
| `daily_metrics.sql` (alias `hdbt_w_daily`) | per-date daily values for all 14 aggregate columns | `daily_scores` aggregate columns | `daily_metrics.sql:1-80` (see map below) |
| `retained_metric_points.sql` (alias `hdbt_w_points`) | retained point inputs | none (input, not aggregate) | `retained_metric_points.sql:1-25` |
| `models/hourly_metrics.yml` | tests only (not_null on metric_name, hour, source, sample_count) | | |

Column map for `daily_metrics.sql` vs Go daily_scores:

| Go column | dbt column | Metric source (dbt) | Go source (writer) |
|---|---|---|---|
| hrv_avg | hrv_avg | heart_rate_variability (`daily_metrics.sql:11`) | `live_daily.sql`, `legacy_daily_upsert` |
| rhr_avg | rhr_avg | resting_heart_rate (`:12`) | same |
| steps | steps | step_count via step_hour_state and physical step rules (`:23-32`) | `physicalStepTotalsSQL` (live), INSERT (`aggregates.go:748`), `withdrawn_step_hours.sql:29` |
| calories | calories | active_energy (`:15`) | `legacy_daily_upsert` / live |
| exercise_min | exercise_min | apple_exercise_time (`:16`) | same |
| spo2_avg | spo2_avg | blood_oxygen_saturation, oxygen_saturation (`:17`) | same |
| vo2_avg | vo2_avg | vo2_max (`:18`) | same |
| resp_avg | resp_avg | respiratory_rate (`:19`) | same |
| sleep_total | sleep_total | sleep_* via legacy_sleep_selection_v1 (`:34-37`) | live (`live_daily_go_sleep.sql`) or legacy (`legacy_daily_sleep.sql`) |
| sleep_deep | sleep_deep | same | same |
| sleep_rem | sleep_rem | same | same |
| sleep_core | sleep_core | same | same |
| sleep_awake | sleep_awake | same | same |
| sleep_unspecified | sleep_unspecified | same | same |

Non-aggregate daily_scores columns (readiness, score_version, energy_*, sustained_hr_load, stress_flags, baseline_hr_overnight) have no dbt aggregate equivalent here. Several `semantic_*` and `archived_*` models relate to readiness and energy. I did not map them (scope).

## 5. Open questions and suspicious spots

1. Three writers of `daily_scores.steps` with different logic. Live: `live_daily.sql:4` via `physicalStepTotalsSQL` from hourly_metrics (`internal/storage/physical_step_hours.go:20`). Backfill: `internal/storage/aggregates.go:748-750` from metric_points. Withdrawal: `internal/storage/sql/aggregates/withdrawn_step_hours.sql:29`. Whether these agree is unverified.
2. Two writers of the sleep columns with different selection logic. Live: `internal/storage/aggregates.go:97-103` (`sleepCrossValidationPickSourceExpr`) and `live_daily_go_sleep.sql`. Backfill: `internal/storage/aggregates.go:832` (`legacy_daily_sleep.sql`) with `sleepSourcePriorityCaseExpr`. The dbt model adds a third (`daily_metrics.sql:34-37`). Equivalence unverified.
3. Backfill refresh window is a heuristic. `buildDailySleepBlock` (non-force) refreshes only from `MAX(sleep_total hour) - 7 days` (`internal/storage/aggregates.go:817-828`). `buildDailyMetricCol` uses the same 7-day rule per metric (`aggregates.go:717-726`). Older late-arriving data is not re-derived without `--force`.
4. `buildBaselineHROvernightAll` ignores `force` (`internal/storage/aggregates.go:658-661`, `_ = force`) and recomputes every daily_scores date.
5. `minute_metrics` documentation is stale. `CLAUDE.md:128` and `:151` describe a read cache. Code says it is not populated (`internal/storage/queries.go:419`, `:672`). `cmd/backfill/main.go:36` comment is stale.
6. `InvalidateDateRangeAggregates` deletes whole daily_scores rows (`internal/storage/admin.go:304`). That removes readiness and energy values as well, during import. Intent unverified.
7. HRV repair nulls readiness and score_version alongside hrv_avg (`internal/storage/cache_maintenance_hrv.go:60`), but the other HRV path (`:92`) nulls only hrv_avg. Two code paths with different invalidation scope.
8. `cmd/seed_review_tenant/main.go:304` runs `DELETE FROM daily_scores` with no visible guard. Safe only if the seeder is never pointed at a real tenant (guard unverified).
9. `readDailyCatalogRows` gating (`internal/storage/daily_catalog_reader.go:33-45`) uses a global check across six relations. Any missing relation or dirty row falls back to the legacy read for the whole query. The fallback is not per-row.
10. Worker bootstrap includes legacy-only dates (`tenant_aggregate_worker.py:162`, `:229`). Removing legacy daily_scores would change which dates the dbt worker inventories.
11. `cmd/backfill` force path cascades into `forceRebuildAggregatesLocked`, which deletes everything except step_count (`aggregates.go:532`). Step cells therefore survive a force rebuild by design. The dependency on step evidence is documented at `aggregates.go:428-429`.
12. Instant dedup is the only writer that DELETEs step cells beyond withdrawal (`internal/storage/instant_dedup.go:339-344`, backup at `:773`). Backup-table semantics are not verified against docs in this pass.

## Counts

- hourly_metrics writers: 14 rows (sections 1a), covering 7 files.
- daily_scores aggregate writers: 13 rows (section 1b).
- minute_metrics: 0 INSERT writers, 5 DELETE sites (section 1c).
- Non-aggregate daily_scores writers: 7 rows (section 1d).
- Readers: about 38 rows (section 2), of which 4 have an hdbt alternative path (steps readers and daily catalog).
- dbt aggregate models: 3 (hourly_metrics, step_hour_state, daily_metrics) plus retained_metric_points as input.

Top risks:
1. Three step writers and two sleep writers with different SQL (section 5, items 1-2).
2. Legacy retained daily_scores and hourly step values feed the dbt bootstrap (section 3). Dropping legacy tables changes results.
3. Import-time whole-row daily_scores delete (`admin.go:304`) can wipe readiness and energy values.
4. Stale docs claim minute_metrics is live (`CLAUDE.md:128`, `:151`).
5. 7-day heuristic refresh windows in backfill (`aggregates.go:717`, `:817`) can miss late data unless force is used.
