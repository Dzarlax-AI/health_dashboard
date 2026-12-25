# Plan: phone history for readiness v5 (O7) + settings screen

**Revision 4 · Server deployed (#443, #446, #447, #451); iOS 1.1 built (health-sync #65–#67), App Store submission waits for the owner · Replacing XML with history from the app waits for a check on a live 1.1 upload**

Base: branch `feat/readiness-v5` (PR #442, draft) @ `87bfdbb9`; health-sync — main checkout @ `ed6145a` (update to `origin/main` before the iOS units). `file:line` references are given for these revisions. Related plan: [readiness v5](2026-12-08-readiness-v5-night-window.md), line O7 in §6.

Marks: **[test bench]** — a fact from the owner's local copy (`~/stand/v5copy`, port 55440, database `stand_work`, schema `health`), read-only queries, 2026-12-09.

## 1. Goal and directions

**Problem.** Formula 5 needs `completed_night_sleep` and `completed_sleep_episode` rows (`macros/readiness_night_vitals_v1.sql:41–55`). Only the iOS app writes them, and they exist only since 2026-07-22. 1777 of the owner's dates that had a v4 score are left without a score.

**Directions:**
- **A (main).** App 1.1 (not yet in the App Store) gets a user feature "Load history":
  - depth: 1 year / 3 years / all;
  - metric groups — by the allowlist of history mode (§3.5, D6);
  - sleep episodes and coverage — always;
  - resume after interruption, safe repeat.

  For readiness v5 only sleep is mandatory, and only the minimal packet (§3.3). Other metrics are admitted into history mode one at a time, after a check on the test bench.

  **Workouts are not part of deep history in the first release** (R2-1). On iOS `external_id` is the HealthKit UUID, in XML it is the sync identifiers. So there would be duplicates or overwrites, and the §6 rollback does not cover them. This is separate follow-up work after the release.
- **S.** In the same TestFlight build — a simplified settings screen (§5).
- **B (fallback, §10).** Restoring nights on the server.

**Facts [test bench]:**
- Nights exist since 2026-05-16, episodes since 2026-07-22.
- There are 36 empty complete periods 2026-06-16 … 07-21, although stage points for these days exist.
- `metric_points`: 4.2M rows; 3.85M came through `apple-health-import` (XML), 2013-10-20 … 2026-07-01. By offset: `heart_rate` +0100 ≈ 1.0M, +0200 ≈ 0.13M.
- After 07-22 the night source matches the episode source on 139 of 139 dates.

## 2. How iOS builds a night and episodes

`HealthKitManager.fetchSleep` (`HealthKitManager.swift:779`):
- **Query window** — `[min(since−12 h, now−7 d), min(until, now)]` (`:792–798`). The predicate is intersection: samples at the edge arrive whole.
- **Periods** — local "noon to noon", wholly inside the query (`:1364–1382`).
- **Sessions** — one source, gap ≤ 30 min (`:889–916`).
- **Episodes.** Asleep intervals of the source chosen for the period (more sleep, then rank), clipped to the period and merged (`:929–1003`, `:1221–1238`).
- **Night** — the longest session by (source, wake date). Its hours go into `night_sleep_total` (`:1016–1072`, `:1191–1204`).
- **The server** picks the night source by preference and rank (`completed_night_sleep.go:204–305`). It marks episodes `complete` / `plausible` (`internal/handler/health.go:1010–1060`).
- **Formula 5** takes the night owner, their episodes and stages (`readiness_night_vitals_v1.sql:45–98`). A moment where qty **or** units diverge within one source drops out of HR entirely (`:183`, `:196–201`).

## 3. A: "Load history"

### 3.1 Collection for old windows

- **`fetchSleep` is a pure function of the samples in a window.** Cursors live in `SyncEngine`. The candidate journal is attached only when `candidateBundles` is passed (`:811`); history does not pass it (`:414–416`).
- **Empty periods — two paths:**
  1. the whole query with no samples (`:862–877`);
  2. a day with no selected intervals inside a non-empty window (`:984–1003`, `:1206–1219`).

  The `emitEmptyPeriods: false` flag must suppress both. The rationale is refined: the balance marks such a period `episodes_missing` and does not count it as measured (`sleep_balance_period_v2.sql:3`, `:16`). The real danger is different — a fresh empty attestation **replaces a useful period and deletes its episodes** (`sleep_duration_balance.go:219`).
- **Seams (C11).** Each chunk reads an extended window `[start−36 h, end+36 h]` and publishes only the wake dates that belong to it (`start ≤ wake_date < end`). This applies to all result types: stages (by the wake date of their session), daily summaries, `night_sleep_total`, `nap_total`, night coverage, periods, episodes. Chunk order then does not matter. A new parameter `publishWakeDates: ClosedRange` is needed in `fetchSleep`. Without it a late chunk that saw only a nap can replace a full night (`db.go:640–646`).
- **Other groups.** AVG — individual samples (`:581–604`). SUM — hourly sums of the chosen source (`:642–664`).

### 3.2 One executor

`HistoryJob(mode, groups, keys?, metricAllowlist, start, end)` is built on the full resync (`SyncEngine.swift:636–700`):
- sleep — in 30-day windows with date ownership;
- other groups — in daily chunks.

These go through it:
- "Load history" — by button;
- backfill of new types — 365 days, by key, automatic, as now (`:454–480`);
- the 90-day sleep history of onboarding (`:420–450`).

The short manual resync for 1–120 days (`SyncStatusView.swift:304–319`) stays as is (D7).

### 3.3 Design

- **Depth and groups.** The "All" options = the earliest sample of the allowed types; the lower bound is `EarliestPlausibleHealthDate` (`plausible_dates.go:59`).
- **History mode is one chunk descriptor** `{mode=history, groups, keys, metricAllowlist, emitEmptyPeriods=false, candidates=off, publishWakeDates}`. It is saved with every chunk, **including in a 413 record** (C9).
- **Retry after 413.** Today a retry rereads the current groups, for sleep it goes through candidates and sends with `session:nil` (`SyncEngine.swift:586–622`). For history the retry goes strictly by the stored descriptor. Splitting: halve the interval down to 1 day, then by metrics. An indivisible sleep chunk → the job is `incomplete` with a list of dates, not `completed`.
- **Workouts** are not sent in history mode (R2-1). Regular workout sync does not change: a separate POST without a session, `HealthSyncTransport.swift:53`, `:112`.
- **Minimal sleep packet of history mode** (R2-2). Only mutually linked objects are sent:
  - the `night_sleep_total` point;
  - its `night_sleep_coverage`;
  - `sleep_period_coverage` and `completed_sleep_episodes` of the same dates.

  **Not sent:** stage points (`sleep_deep/rem/core/unspecified/awake`), daily summaries and the `sleep_analysis` summary. Otherwise the server would expand the summary into `sleep_*` (`extractPoints`) and overlap XML fragments with a midnight row (`db.go:649–685`; `keep_sleep_point.sql`). Stages for the formula 5 window are already in XML. The gates check the **actually written keys**: in `metric_points` only `night_sleep_total` changed. A separate case is an XML stage that started exactly at 00:00:00: it must remain `apple_health_xml` and fall into the night window.
- **Server session.** One per run: `X-Sync-Session`, `X-Sync-Session-Total`, plus a new `X-Sync-Chunk` (chunk number). The session is only a hint for rebuilding; correctness is held by the dirty-date journal (§3.6).
- **State.** `historyJob` in `SyncPersistedState` stores the descriptor, cursors, numbers of accepted chunks, deferred 413s and the outcome (`completed` / `incomplete` / `paused`). Changing the account gives fresh state.
- **Execution.** Foreground only, chunks sequential; regular sync runs between chunks. The local notification "Synced N data points" (`SyncEngine.swift:794`, `:1075`) is not shown for history chunks.
- **UI.** The "Load history" screen: depth, groups, progress (sleep / metrics / workouts), "Pause" / "Resume" / "Cancel", the outcome with incomplete dates. Debug only — "Export requests to files" (§3.7).

### 3.4 iOS tests

1. Coverage of `[start, end]` with no holes. Date ownership: each wake date is published by exactly one chunk.
2. The union of chunks **equals one big query** on all result types and hashes (stages, summaries, `night_sleep_total`, `nap_total`, coverage, periods, episodes).
3. Empty periods are not sent:
   - an empty month;
   - a non-empty month with a hole;
   - a day with only `inBed` / `awake`;
   - a previously filled period in a re-upload window.

   Regular sync sends empty ones, as before.
4. Interruption and resume; a repeat gives a byte-identical set of requests; a lost ACK repeats the chunk with the same number.
5. 413: retry by the stored descriptor; splitting; an indivisible sleep chunk → `incomplete`.
6. Candidates are not captured; changing the account resets the job.
7. Backfill of new types on the common executor behaves as before.
8. History chunks do not trigger a local notification.
9. Export to files is byte-identical to the bodies, method, path and headers of the upload contract.
10. History mode: the body has no workouts, stage points, `sleep_analysis` summary or daily sleep summaries — only the minimal packet (§3.3).

### 3.5 Server: duplicates and priority when uploading over XML

**How writing works** (`internal/storage/metric_instant.go`, `db.go`):
- **Merge by instant on write** (`metric_instant.go:93–110`, `:190–215`) requires a match of:
  - source;
  - instant;
  - units;
  - `qty::real`;
  - `quality='ok'`;
  - **the grain by receipt as a whole**: XML → `archive_sample`, `/health` v2 → `hour_sum`, regular JSON → `legacy_live` (`:69–80`). This also applies to individual `heart_rate`.

  iOS sends v2, that is `hour_sum`. So **an iOS point and the same XML point under a different offset do not merge** and become a duplicate. XML writes the offset of export time, the app the offset of the sample date. For Belgrade that is half of every year.
- **`+0000`** is excluded from merging on both sides (`:200`, `:204`).
- **The same text key** → the upsert silently changes qty, units, provenance and snapshot time without changing the row count (`db.go:675–704`).
- **Consequence for v5.** Two rows of one source at one instant with different qty or units → the instant drops out of HR (`readiness_night_vitals_v1.sql:183`). A duplicate can **reduce** the number of usable observations.

**Check matrix (A4a, before the button).** XML ↔ v2 and XML ↔ legacy pairs, for each:
- exact key;
- two non-zero offsets;
- UTC.

Metrics: `heart_rate`, `heart_rate_variability`, `resting_heart_rate`, sleep stages, `step_count`, `active_energy`, `basal_energy_burned`.

The outcome is counted by three separate counters:
- (a) new duplicate rows by instant;
- (b) values or units replaced on an exact key;
- (c) usable observations lost: difference in n and in the values of v5 night heart rate and HRV, difference in `daily_scores`.

**D6 — by metric, decided in advance** (C2):
- **Steps, active and basal energy** are checked separately, by hour and source, including:
  - a collision of the iOS sum exactly at `HH:00` with XML fragments of the same hour: for steps the server picks a grain per hour and source (`step_source_candidates.sql:41`), while the hourly energy cache sums minute maxima without regard to grain and units (`live_hourly_sum.sql:2–13`; `hourly_sum_rows.sql:2`);
  - different offsets;
  - historical units;
  - agreement of the compatibility API chart (`metric_compatibility_read.go:38`) and `daily_scores`.
- **Action on failure** of any check (any non-zero counter (a), (b) or (c) for a metric on the XML period): the metric is **excluded from the allowlist** of history mode. Fixing the server write is a separate plan.
- **Expectation from the code:** AVG metrics and SUM energy will fail the "XML ↔ v2, different offset" pair. So for profiles with XML history, the first release will take sleep into history and possibly steps; the rest depends on the results.

### 3.6 Server: completeness, recompute, notifications

- **An accepted chunk ≠ a restored night** (C3). `/health` responds `ok,id` before processing (`health.go:727`). A period write error is logged, and the record still becomes `complete` (`:177–202`).
  - A3: an `ApplyIngestSleepPeriodSnapshot` error leaves the record in `pending` with the error, so that a retry (`StartPendingReplay`) replays it. The count of such records is in the admin status.
  - Restoration gates — §3.7, "golden nights".
  - **Wrong episode** (R2-3). If the parser drops the coverage of the whole packet (`health.go:898–912`), the server writes the packet refusal into the receipt with dates. The client gets it in the response to polling the record status or in the next sync response — the mechanism is A3's choice. The job then ends as `incomplete` with a list of affected dates, not as a silent `complete`. An acceptance test is mandatory.
  - **Failure right after a period write** (R2-3). The obligation to recompute the balance must survive a restart. A durable balance dirty mark is written in **the same transaction** as the period (`sleep_duration_balance.go:196–233`); the recompute picks it up at startup or on retry. Acceptance test: a crash after the period commit, then a retry → `sleep_duration_balance_snapshot` equals the clean result.
- **Rebuilding: the criterion is completeness and bounded repeated work** (C4). We do not promise a single rebuild:
  - the chunk counter in a session is kept in memory without a number (`health.go:596–624`);
  - pending replay runs without `sessionID` (`:340`, `:456`);
  - a regular sync between chunks starts the coordinator, and it takes **all** dirty generations of the profile (`today_derived_state.go:377–393`; `cmd/server/main.go:929`).

  A3 decision:
  1. **Completeness.** After the job and the journal drain, the state equals a clean rebuild.
  2. **Work bound.** The session counts distinct `X-Sync-Chunk`. History repair passes started by dirty dates older than 30 days are launched by the coordinator no more often than once per K minutes (K = 10, D9). The number of full passes ≤ ⌈duration / K⌉ + 1. Dates of the last 30 days are repaired at once, so today's data does not wait.

  Tests: a lost ACK (a repeated chunk does not close the session early), a pause longer than the timeout, a restart midway, queue overflow (256, `health.go:291–299`), a fresh sync in the middle.
- **Sleep balance** (C7). Today every changed period runs through to the last coverage (`health.go:177–200` → `sleep_duration_balance.go:638–660`). The balance of a date reads a 14-day window (`:318–328`), so a change of D affects only D … D+13. A3 merges the affected result windows (the union of `[D, D+13]`) per record and per session. First it must be checked that the snapshot does not carry state further than 14 days (`last_complete_date`); if it does — merge to the last coverage, but once per session.
- **Notifications** (C8). The post-ingest callback does not look at dates. It can publish **today's** report, start a check-in and process up to 20 pending APNs deliveries (`cmd/server/main.go:910–917`, `:1019–1112`). The promise is refined: history **creates no reports, Inbox items or deliveries for past dates and adds no actions today beyond those a regular sync would cause at the same moment**.

  A3 tests (substituted APNs transport):
  - `report_history` dates;
  - new `inbox_items`;
  - state transitions of `push_deliveries` / `notification_deliveries`;
  - number of transport calls;
  - cases: today's report not yet sent; a pending push already exists.

  A3 variant at the implementer's choice: for records with `X-Sync-Kind: history` the morning trigger is not called at all.
- **History marker and schema** (R2-4). The marker is written into `health_records.processing_kind` or another field that no grain classifier reads. **The `content_type` parameter is not used:** grain is derived from `content_type` as a whole (`metric_instant.go:69–80`), and a parameter would turn `hour_sum` into `legacy_live`. Test: a v2 packet with the history marker has the same grain on first ingest and on replay. If a new column is needed, that is `SchemaContractVersion` 31, the deploy gate and `SCHEMA_VERSION` 31 with worker redeploy. The goal is to do without a column.

### 3.7 Test bench: protocol before the first button press

- **Capture** (C10). The debug export writes the method, path, body and non-secret contract headers: the negotiated version, `metrics-contract`, the version header (`HealthSyncTransport.swift:24`, `:110`; `ServerPayload.swift:128`; server `health.go:696–708`). The API key is not written.
- **Sample** — fixed windows on both sides of 22 July:
  - a month of 2022 (XML, Apple Watch stages);
  - March and October of any year (DST);
  - a month with a device change (Apple Watch → Ultra, 2025);
  - a seam of two chunks;
  - June–July 2026 (XML + live + 36 empty periods);
  - August 2026 (good iOS nights).
- **Run** on three copies of one dump (`stand_work`; the `aistack` reference is not touched): **P1** — first run, **P2** — a repeat of the same, **P3** — a clean rebuild after P1. Local `health-receiver`, substituted APNs.
- **"Golden nights".** Before the run, 20 old nights are fixed (3–4 per year 2021–2026, different sources, DST, two nights with several sources) with the expected owner, episodes by stage and sufficient HR/HRV in XML.
- **Gates:**
  1. Every "golden night": `complete+plausible`, source and epoch match, `night_reason IS NULL`, a v5 score exists.
  2. Good nights after 2026-07-22 did not change (night and period hashes). Empty periods before 07-22 are replaced.
  3. P2 ≡ P1, P3 ≡ P1 (rows and recomputed tables).
  4. Matrix §3.5: the D6 allowlist is fixed; for metrics from the list, counters (a), (b), (c) equal 0.
  5. Notifications — by the §3.6 tests, on the substituted transport.
- **Final admission before the button** (R2-5). Three things are fixed:
  - the iOS build (build number);
  - the allowlist actually compiled into it;
  - the backend revision on production with A3.

  The final packet is captured from exactly this combination and run on the copy through the gates above. If D6 changed the binary after A4a, the run is repeated on the new build. The v5 check on the test bench is separate: it does not confirm A3 on the production release before v5, and vice versa.
- **Time** (C7). A separate "all" run on the copy: the real earliest date, allowed metrics only, until the journal drains and the coordinator finishes (seven phases, `cache_maintenance_runner.go:509–543`). In parallel — the delay of a regular sync sent in the middle. Threshold: processing ≤ 2 h, delay of a regular sync ≤ 2 min.

### 3.8 Consumers and other profiles

- **Consumers.** The rows are client rows, all readers see them:
  - readiness v5 (`readiness_night_vitals_live.go:54–60`, `readiness_night.go:161`);
  - `insight_night_series.go:58–98`, `insight_day.go:262`;
  - `morning_sleep_reference.go:14`, `morning_cap.go:75–88` (recent windows only);
  - `sleep_duration_comparison.go:53–111`;
  - sleep balance, `sleep_episode_study_diagnostic.go:95`, `sleep_rollout_publication.go:47`;
  - dbt `semantic_sleep_*`, `semantic_hrv_night_v1`, `native_*`.

  Historical sleep sums will be recalculated by the live algorithm — an expected shift.
- **Other profiles.** The feature is manual. Whoever did not press it works as now (O7 v5). There is no branching on the server.

## 4. Result and decision on O7

After the owner's upload on production — a fresh copy and the A4b report:
- the share of dates before 2026-07-22 with a complete+plausible night, with episodes, with `night_reason IS NULL`, with a v5 score — out of 1777;
- losses by reason, year and source;
- for dates ≥ 2026-07-22 the night and period hashes did not change. Fixed since rev. 2: the 36 empty periods lie **before** 07-22 and are checked separately — as replaced.

Target ≥ 70%. Below that — analysis; if the loss can be fixed on the server, we decide about B (D5).

## 5. S: settings screen (iOS)

**Now** (`health-sync/SettingsView.swift:42–56`) — nine blocks in a row.

**Goal — four cards:**
1. **Upload** — status, last accepted, "Sync" (`:243–431`), "Load history", short resync of 1–120 days (as now, `SyncStatusView.swift:304–319`).
2. **Notifications** — a row with a one-line state → a subscreen where each action has its own path (C12):
   - local "Notify on sync" (`:542–546`);
   - registration and disabling of remote push (`:559`);
   - states "not configured on the server", "unsupported / untrusted relay" (`:575–600`);
   - a link to the server preferences `NotificationPreferencesView` (`:607–627`).
3. **Data** — "What to upload" → subscreen: metric groups (`:634–669`), workouts and heart rate timeline (`:671–695`), background sync, interval, "on launch" (`:513–540`).
4. **Account and server** — a row with the name and badge → subscreen: URL, key, connection check, account, sign out (`:169–241`, `:433–511`, `:697–800`).

At the bottom — "Privacy and support", medical disclaimer (`:115–140`), version. `BackgroundDiagnosticsView` moves to hidden diagnostics. Nothing is removed functionally.

**Without a connection.** At the top, a large call "Connect a server" (`:384–390`). `connectionRequest` expands the "Account and server" subscreen (`:70–73`).

**Tests and identifiers:**
- stay in place: `settings-server-summary`, `settings-connection-badge`, `settings-privacy-policy`, `sync-status-details`, `settings-sync-explanation`, `notification-preferences-link`, `settings-version`;
- `health_syncUITests.swift:44`, `:66` move to the "Data" subscreen;
- `BackgroundDiagnosticsUITests.swift:15–22` opens diagnostics through a fixture.

**Action checks:** a UI test for each action of the "Notifications" subscreen. All new and moved strings get ru/sr in `Localizable.xcstrings`.

## 6. Rollback (C5)

Deleting "everything from the upload" will not do:
- a period replacement deletes previous episodes by `wake_date` (`sleep_duration_balance.go:219–224`);
- episodes have no `ingest_record_id`;
- the upsert changes point provenance (`db.go:704`);
- a repeated XML can lose to fresher live data (`import_run.go:508`, `:711`).

**Rollback from a snapshot:**
1. Before pressing the button — a snapshot of the profile tables: `metric_points` in the history range, `completed_night_sleep`, `night_sleep_coverage_commitments`, `sleep_period_coverage`, `completed_sleep_episode`, `sleep_duration_balance_snapshot`. Done with `pg_dump --table` on the production host by the lead, not in the 03:00 backup window.
2. Rollback: restore the affected keys from the snapshot.
3. Replay the receipts of **regular** sync that arrived after the snapshot (`health_records.id > snapshot`, without the history marker), so as not to lose fresh data.
4. Mark the range dirty, wait for the repair.

**Acceptance on the copy:** P1 → rollback → recompute ≡ a control copy with the same regular syncs replayed on top.

## 7. Units

| # | Model | What | Files | Acceptance |
|---|---|---|---|---|
| A1 | Sonnet | `fetchSleep`: `emitEmptyPeriods` (both paths), `publishWakeDates`; earliest sample | `HealthKitManager.swift`, `SyncContracts.swift`, tests | Tests 1–3 §3.4 |
| A2 | Sonnet | `HistoryJob`: descriptor, 413 by descriptor, `incomplete`, `X-Sync-Chunk`, workouts separately, no local notification; history screen; backfill of new types on the common executor; request export | `SyncEngine.swift`, `SyncStateStore.swift`, `HealthKitBackfill.swift`, `HealthSyncTransport.swift`, new `HistoryUploadView.swift`, `DiagnosticsView.swift`, `Localizable.xcstrings`, tests | Tests 4–9 §3.4; `xcodebuild test` on iPhone 17 Pro |
| A3 | Sonnet | Server: period error → `pending`; session by chunk numbers; bound on history repair passes; balance by windows `[D, D+13]`; history marker in the receipt; notifications per §3.6; §3.6 tests | `internal/handler/health.go`, `internal/storage/sleep_duration_balance.go`, `today_derived_state.go`, `cmd/server/main.go`, `*_integration_test.go` | Green on PG17; completeness = clean rebuild in all §3.6 scenarios |
| A4a | Sonnet (run), Opus (conclusion) | Test bench §3.7 + matrix §3.5 + rollback §6 on the copy | SQL and reproduction script in `experiments/dbt_metrics/scripts/` | All §3.7 gates; D6 allowlist; rollback ≡ control |
| A4b | Sonnet / Opus | §4 result after production | same | Report |
| S1 | Sonnet | §5 screen | `SettingsView.swift` + subscreens, `Localizable.xcstrings`, UI tests | Screenshots (connected / not, en/ru); UI tests green, including "Notifications" actions; feature checklist |
| A5 | Haiku | Documentation: O7 in the v5 plan, a "History" section (allowlist, what is not sent, rollback) in the health-sync docs and `docs/CLIENT_API.md` | docs | Lead review |

**Order:**
1. A3 — PR to `main` before #442.
2. A1 → A2 ∥ S1 → TestFlight 1.1.
3. Codex on A2 + A3 (≤ 2 rounds), then the lead.
4. A4a, gates.
5. Final admission (§3.7: build, list, backend revision), snapshot (§6), then the owner presses the button.
6. A4b.
7. Release v5 (#442) with a full rebuild.

## 8. Owner decisions

| # | Question | Recommendation |
|---|---|---|
| D1 | Starting history | By button only; automatically — only the backfill of new types for 365 days |
| D2 | Empty periods in history | Do not send, both paths |
| D3 | Depth | 1 year / 3 years / all, plus the previous 1–120 day resync |
| D4 | v5 release order | After the owner's upload and A4b |
| D5 | B now | No; only if < 70% and the cause can be fixed on the server |
| D6 | Which metrics besides sleep go into history | Only those that passed matrix §3.5 with zero counters, per metric; on failure — exclude |
| D7 | One executor | Yes |
| D8 | Load | Foreground only, chunks sequential, regular sync between them |
| D9 | Frequency of history repair passes (K) | 10 min |

## 9. Risks

- Duplicates and lost observations with the "XML ↔ v2" grain — closed by the D6 allowlist.
- Turning XML rows into `live` on an exact key is irreversible without a snapshot — §6.
- Historical sleep sums and balance will be recalculated by the live algorithm.
- Divergence of the night owner and the episode source → `no_complete_episode`. A4b will show the number.
- Nights outside the home zone are rejected, as now.

## 10. B (fallback): restoring on the server

- **Where.** An ephemeral dbt macro `reconstructed_sleep_v1` modelled on `native_sleep_interval_v1.sql` and `native_sleep_stage_points_v1.sql`, embedded in Go as `ReadinessNightVitalsSQL` (`readiness.go:92`).
- **The algorithm** repeats §2: union of intervals, owner by rank, `source_epoch='reconstructed-stages-v1'`, version in the hash.
- **The client wins.** Only dates before the first client date with episodes. Restored rows are seen only by the inputs of `readiness_night_vitals_v1` and `readiness_night.go:161`.
- **Conservatism.** `complete` — only an owner with stages or an Apple Watch with `unspecified`. Third-party coarse sources and sessions across noon — `partial`.
- **Check** on dates ≥ 07-22: ≥ 95% matches (owner, window ±2 min, reason, heart rate ±0.5, HRV ±1 ms); false positives ≤ 1%.
- **Schema** does not change without a table. Materialization → contract 31 and worker redeploy.

## 11. Log

| Date | Who | What |
|---|---|---|
| 2026-12-09 | Lead | Rev. 1: sleep upload, B as fallback |
| 2026-12-09 | Lead | Rev. 2: common "Load history", test bench, settings screen |
| 2026-12-09 | Lead | Rev. 3: response to the Codex review, round 1 (§12) |
| 2026-12-09 | Lead | Rev. 4: Codex round 2 (R2-1…R2-5) accepted in full. Plan approved by the lead; scope approved by the owner |
| 2026-12-10 | Lead | Server: history batch sessions, sleep packet, bounded recompute (#443), fast catch-up (#446), dense writes (#447), night boundary by episodes (#451). iOS 1.1: upload progress, batches by bytes, distances, sleep sources, duplicate sums (health-sync #65–#67). Remaining: submitting 1.1 (owner), a live upload, then replacing XML for the owner and profile B |

**Round 2 (R2):**
- R2-1 — workouts outside history;
- R2-2 — minimal sleep packet without stages and summaries;
- R2-3 — `incomplete` on a wrong episode, durable balance mark;
- R2-4 — marker only in `processing_kind`;
- R2-5 — final admission by build, list and revision.

## 12. Response to the Codex review, round 1

All points were checked against the code and accepted.

| # | Essence | Checked | Where in the plan |
|---|---|---|---|
| C1 | Merge requires grain by receipt; `+0000` excluded; an exact key changes the value; v5 loses a moment | `metric_instant.go:69–80`, `:190–215`; `readiness_night_vitals_v1.sql:183` | §3.5: rules, matrix, counters (a)–(c) |
| C2 | D6 by metric, hour and source, action decided in advance | `live_hourly_sum.sql`, `step_source_candidates.sql:41` | §3.5, D6 |
| C3 | An accepted chunk ≠ a night; a period error gets lost | `health.go:177–202`, `:727` | §3.6 (`pending`), "golden nights" §3.7 |
| C4 | A single rebuild is not guaranteed | `health.go:596–624`, `today_derived_state.go:377–393` | §3.6: completeness + bounded work, tests |
| C5 | Rollback by receipts does not restore | `sleep_duration_balance.go:219–224`, `db.go:704` | §6: snapshot + replay of regular syncs |
| C6 | Two paths for empty periods, rationale | `HealthKitManager.swift:862`, `:1206`; `sleep_balance_period_v2.sql:3` | §3.1, test 3 |
| C7 | Quadratic balance between chunks; measuring the repair | `sleep_duration_balance.go:318`, `:638` | §3.6 (windows `[D, D+13]`), §3.7 "Time" |
| C8 | Today's report, check-in, 20 APNs; local notification | `cmd/server/main.go:1019–1112`; `SyncEngine.swift:1075` | §3.6, §3.3, test 8 |
| C9 | 413 loses the mode; workouts without a session | `SyncEngine.swift:586–622`; `HealthSyncTransport.swift:53` | §3.3, test 5 |
| C10 | Capture protocol, P1/P2/P3, the range error in §4 | `HealthSyncTransport.swift:24`, `:110` | §3.7, §4 |
| C11 | Date owner at a seam | `db.go:640–646` | §3.1 `publishWakeDates`, test 2 |
| C12 | Notification actions, short resync | `SettingsView.swift:542–607`; `SyncStatusView.swift:304` | §5 |
