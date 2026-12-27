# Updating Health calculations

Go schedules live processing and owns its transactions. The local migration embeds shared dbt SQL in selected Go readers and writers. The disposable dbt project runs those definitions against fixtures. See the [migration plan](ai-plans/2026-11-22-dbt-all-derived-metrics.html) for the verified scope.

## 2026-12-27 · Cards and sections use the usual value; Activity judges finished days (guidance rule 4)

**Rule.** The two places that still had a "usual" of their own take the shared one.

- **Cards.** The second comparison of a metric card is against the usual value: `usual_hours` for sleep, the median of the 28 days before (at least ten) for steps, resting heart rate, HRV and breathing. It was the mean of 30 days, known from one value. Without a usual value there is no comparison. The label says "vs usual"; the API field names (`trend_30d_*`) stay for released clients. The comparison with the last week is unchanged.
- **Sleep section.** The note beside the duration compares the latest night with `usual_hours` of that night. It was the mean of the window, the night itself included. The status does not depend on it.
- **Activity section.** Steps, calories and exercise of today are left out while today is unfinished: the section judges the last three finished days and shows the latest of them with its date. The morning mean of three days had included a day that had only begun.
- **VO₂max** is measured a few times a month and has no usual value. It stays a trend: the last three values against the mean of the window.

**Versions and recompute.** `gridGuidanceRuleVersion` 3 → 4: the readiness layer and the layers that read it are rebuilt once for the whole history. The schema contract does not change. The card macro is also part of the dbt worker image, so the workers need new images. A rollback to the previous image rebuilds the layer back.

## 2026-12-27 · MCP: profile days for workouts, today's running total left out

`list_workouts` and `workout_stats` read the dates as days of the profile's time zone (ending before the next local midnight), not UTC days. `summarize_metric`, `get_personal_records`, `get_weekly_summary` and `compare_periods` no longer count today's total of a SUM metric (sleep aside) in minimums, averages, period values and day counts; a maximum already reached today still counts. Nothing stored changes.

## 2026-12-27 · One usual workout of a sport (`workout_usual_v1`)

**Rule.** The Activity workouts took the mean of the previous three sessions of the same name, however old; the day facts took up to five within 180 days, at least three. Both now read `workout_usual_v1`: up to five sessions of the same name that finished before this one started, within 180 days of it, at least three, and each measure needs three values of its own. Both use the sessions of `workout_valid_v1` (at least 30 seconds, not longer than the interval, pulse in (0, 300)), so the day facts no longer list a shorter or broken record. The mean is taken from unrounded values and rounded only where it is shown. The note of one workout keeps its own list of sessions (90 days) and now asks three values per measure, not a value in every session.

**Versions and recompute.** Nothing stored changes: both readers compute at read time, so there is no rule version, no schema contract bump and no recompute. A stored workout note whose comparison changed is written again.

## 2026-12-27 · One value per metric and day (aggregate contract 10, grid inputs rule 2)

**Rule.** Every reader of a metric and day takes the same number.

- Resting heart rate, HRV, breathing and SpO₂ of a day come from one device: a watch, else a ring, else the first by name (`daily_source_value`). HRV and breathing were averaged across devices before.
- A day total comes from a watch, else a phone, else the largest source (`daily_preferred_sum`). The charts and latest values took the largest source.
- Readers that cannot wait for the cache (today's briefing, grid inputs, the cold-cache briefing) run the hourly and daily rules over raw points (`internal/storage/day_values.go`).
- The history of the night heart rate and HRV tiles (`/api/monitor-series`) is the night series the tile reads, not the day's resting heart rate and HRV.
- The dates a metric reports as available skip rejected and empty readings.

**Versions and recompute.** `AggregateContractVersion` 9 → 10 and the macro text change the aggregate checksum, so the history of every profile is recomputed once. `gridInputsRuleVersion` 1 → 2. The schema contract and `ScoreVersion` do not change; dbt workers need new images. A rollback to the previous image recomputes the history back.

## 2026-12-27 · One night: its times, its length, its end and the usual sleep (schema contract 50)

**Why.** Three clocks decided that a night was over: the end of the sleep, the phone's mark after noon and 18:00. The usual sleep was counted three ways. In the morning one screen used the night and another did not.

**Rule.** `grid_sleep_days` holds the night, and every reader takes it from there: hours asleep, stages, naps, falling asleep, waking, `usual_hours` and `over_at` (`night_state_v1`). A night is over at the first of these:

- half an hour after the sleep ended, once steps were counted after it;
- the end of the sleep, when the night is not shorter than usual;
- noon, and at least half an hour after the sleep ended;
- the midnight that ends its date.

The time comes from the data and never from the clock of the calculation, so every path stores the same row. When the person falls asleep again, the new data moves it. A message about a changed night looks at its content (device, times, minutes): a repeated upload or noon itself sends nothing.

**Usual sleep.** The median of the nights of the same device, from three hours up, over the 28 dates before, at least ten of them. The report, the comparison (`SleepComparisonRuleVersion` `night_state_v1`), the insights (optional `sleep_usual` in the receipt) and MCP read the stored value. An older insight receipt keeps the old rule, so its replay does not change. The view `sleep_duration_reference_v1` stays in the contract without a reader.

**Phone record.** `completed_night_sleep` is what the phone sent. A complete record is final at once; the minute job that finalized nights at 18:00 is gone. An ordinary upload outranks history in any order, also when it repeats the history night exactly; a complete history night finishes a partial one and never replaces a complete one. A history night that lost brings no stages into a sleep that has its own; its naps still arrive. An ordinary correction removes only the history points it replaces: the stages of the same sleep and the total, never a nap or stages it did not send.

**Sleep balance** (`sleep-duration-balance-v3`). A finished night enters the current period at once as its provisional part, and the period closed at noon replaces it. A correction of a date whose period is the night itself queues the balance again, old dates included.

**Waking today.** A recorded waking counts at once, also while the next night is still ahead: the overnight pulse window and the awake window start from it. Only the falling asleep is a default then (`WakeTimes.WakeKnown`).

**Devices without stages.** Readiness reads the main night the device sent, as the Sleep screen does; the day total, which counts naps, only where no night was sent apart. A night belongs to the local date it ends in the time zone of the profile, whatever offset its stages carry.

**Day conclusion.** Short night and sleep debt use `usual_hours` of each night, so a change of device is neither. Debt: the last three nights were more than half an hour shorter than usual on average.

**Dashboard cards and latest values** of the sleep metrics are the row of `grid_sleep_days`, as the charts are.

**Readers moved.** Awake window (rule 3), night heart rate, Energy, day stress, recovery stability (formula and feature version 5; the recovery phase runs after baseline), day conclusion (rule 3), messages of the day, MCP.

**Versions and recompute.** Contract 49 → 50, `deviceNightsRuleVersion` 6, `sleepDaysRuleVersion` 3, `nightDevicePickRuleVersion` 3: the whole history is computed once. dbt workers need new images. The previous image does not start on contract 50, so a rollback needs the rehearsed step of the plan.

## 2026-12-27 · One score, one Energy, one norm for the other metrics

- **Readiness.** History, trends, reports and MCP give `grid_daily_readiness.display_score`, the score of Today with its caps. They gave the score before the caps.
- **Energy of a finished day** comes from the hourly grid, not from `energy_snapshots`.
- **Recovery section** is judged by the night heart rate and HRV and the norm of the readiness score, not by day averages.
- **Usual steps** are the median of the 28 days before, at least ten (`activity_vs_usual_v1`, guidance rule 2). The Activity section and the "more active than usual" text use the same number.
- **Headline** (`headline_usual_v1`, guidance rule 3): the "usual" a reader sees is the shared one — the median of the readiness norm for night heart rate and HRV, `usual_hours` for sleep. The verdict's own mean stays only as its test. A deviation stands when it is as large and to the same side against the usual value; otherwise the next candidate is taken, or the day is `stable`. Stress and sleep debt keep their decision.
- **Charts of night heart rate and HRV** hold the night values of the tile. Someone without a single night value of the channel is shown the day's own series; one chart never mixes the two.
- **Night temperature** in the morning evidence is the night value of the picked device; the illness fallback takes one device's day value, never a mean across devices.
- **Latest load** uses the short-history norm the screen uses (acute risk feature version 3, chronic load 4).
- **Personal patterns, energy at this hour, sleep stages, anomalies in MCP** compare with 28 days, at least ten values. A higher minimum stays where something is called unusual (14 or 20), and seven stays for one weekday out of twelve weeks and for the hour of activity.
- **Insight policy**: `window_days` 28, `sleep_min_nights` 10, `insight_models_v3`.
- **Week-shift texts** differ for a rise and a fall and name the usual causes. **Card colour** needs a change above the person's own day-to-day spread (one SD, at least 7 days). **`z45`** in Admin needs 14 days before.

**Guard.** `internal/onesource` fails the Go tests when a new file reads the phone's night record, its completeness mark, the raw night total or a former table past the owner. A file goes on its list only with a reason.

## 2026-12-25 · A late night is a night for the awake window (wake window rule 2)

**Rule.** `WakeTimeForDateContext` and `WakeTimesForDatesContext` looked for the main sleep only with its midpoint within 6 hours of local midnight. A sleep from 03:00 to 09:30 was no night, and both days next to it got the stand-in 07:00 / 22:00. Now the midpoint may be up to local noon (`pickNight`) when the sleep lasts 3 hours or more, the shortest night that makes a claim elsewhere (`dayFactsMinNight`). A shorter morning sleep stands in for no night, and the longest sleep still wins. A day whose next onset comes 24 hours or more after the wake by the clock (also over a clock change) keeps the stand-in window: a night between them was not recorded. `awakeAt` keeps its own window.

**Reads it.** `baseline_hr_overnight`, `sustained_hr_load` with the stress flags, the day stress, the Energy of a profile with the stress drain on, the day's verdict and the typical bedtime behind the evening report hour.

**Data.** Days with the stand-in window, of the last 90: 20 → 0 for the owner, 80 → 22 for the second profile. The two profiles whose nights are missing from the data do not change.

**Late data.** A sleep of D+1 is the onset of D, so adding, correcting or removing its segments marks D dirty too, on every path that writes them. Before, only D+1 was marked, and the stored day stress of D kept the old window until a step or heart-rate sample of the early morning marked it.

**Versions and recompute.** `wakeWindowRuleVersion` 1 → 2 is in the identity and in the `baseline` and `sustained` components: the first start recomputes the whole history of the phases `baseline`, `sustained`, `derived` and `grid`. The schema contract does not change, and workers are not redeployed. A rollback to the previous image recomputes the same phases back.

## 2026-12-23 · The report uses the same night as the Sleep screen; a stage that did not occur is zero

**Night.** `leadNightsSQL` (`internal/storage/lead_nights.go`) returns `completed_night_sleep` with the device and hours from `grid_sleep_days`. It is read by the morning report, the comparison with usual duration, the messages of the day, the series of nights for conclusions and the night episode. A `grid_sleep_days` row computed before the night arrived is not used. The input hash changes only if the device changed or the hours differ by a minute or more. The writing of nights and the device nights themselves read the source table. The view `sleep_duration_reference_v1` stays in the schema contract, but the comparison applies the same rule to these nights.

**Stage.** `sleep_day_v1`, rule 2: in a night with stages, a missing stage equals 0 if the device recorded it on one of the 30 days before that date; otherwise NULL.

**Versions and recompute.** `sleepDaysRuleVersion` 1 → 2: the whole history is recomputed from the `baseline` phase. The schema contract does not change, and workers are not redeployed.

## 2026-12-23 · Oxygen drop and a personal threshold for low readings (illness rule 2)

**Oxygen drop message** (`oxygen_drop_v1`, `internal/notify/oxygen_drop.go`). Once a minute the server looks at the readings of the last 24 hours. A drop is sustained (`held`) if two consecutive readings of one device, no more than 90 minutes apart, are below 92 %. Single (`single`): one reading below 90 %. The message arrives at any time of day, does not wait for the shared budget (two a day, no more than once an hour) and does not spend it. A reading from another device within 45 minutes is shown next to it, if there is one. A described drop goes on while low readings follow each other within 3 hours without a normal one (92 % or more) of the same device; the first drop after a normal reading is a new message (until 2026-12-23 it waited for the 3 hours, and a drop longer than 3 hours was told twice). On the history since June 2025 this is 68 messages instead of 65 for the owner and 37 for the second profile, as before. The exception: a sustained one arrived after a single one. Readings flagged `suspect` are counted here, because a real drop looks like an outlier. Only the event name goes through the relay, without numbers or time.

Two switches: `oxygen_drop_held` is on for everyone, `oxygen_drop_single` is off and is turned on separately. In the history since 2025, the owner had single ones on 40 days and sustained ones on 30; the second profile on 123 and 34. One reading recorded twice with a different time offset counts as one.

**Personal threshold for "Нездоровится" ("Feeling unwell")** (`oxygen_low_level_v1`). Before, the sign was two readings below 94 % or three below 92 % in a day. That happened on 393 of 717 days for the owner and on 295 of 716 for the second profile, so it was an ordinary day. Now the share of low readings in a day is compared with the same device over the previous 30 days (days with 5 or more readings, at least 7 such days):

- `mild`: at least two readings below 94 %, and their share is above the 90th percentile of the usual one;
- `strong`: at least three below 92 %, and their share is above the median of the usual one;
- not enough history: there is no sign based on the number of readings.

The rule on the daily average (below one's own norm) did not change.

| Since 2025 | Days with the sign | "Нездоровится" left | Days answered "болею" ("I'm sick") |
|---|---|---|---|
| Owner | 393 → 127 | 33 → 26 | 11 of 11 |
| Second profile | 295 → 96 | 15 → 11 | 1 of 1 |

Stricter thresholds (95th percentile, maximum) removed 1–2 more warnings, and the maximum lost one sick day. The rule creates no new warnings. The oxygen tile still shows the fact of the day, "повторные низкие" ("repeated low readings"), by the same numbers.

`IllnessDailyRuleVersion` 1 → 2: the readiness layer of the grid and the layers that read it are recomputed. The schema contract does not change.

## 2026-12-22 · The server counts the daily sleep hours (schema contract 48)

PR 4b of the plan [“Leading device and norms”](ai-plans/2026-12-22-lead-device-and-norms.md). The Sleep screen, sleep charts, energy, the briefing and context questions take sleep from `grid_sleep_days`, not from the total the phone sent.

**A row** (`sleep_day_v1`) is one wake date and one device: the one the night is read from (`night_device_pick_v1`).
- `night_hours` equals the night hours in the Recovery score: sleep is counted over the same moments (`grid_device_nights.asleep`).
- Everything else that the same device recorded as sleep is a nap. Segments closer than three hours to each other are one sleep; it belongs to the local date when it ended. Sleep shorter than 5 minutes is not counted.
- Each moment is counted once: awake, then deep, REM, core, no stage. The sum of the stages equals the total, and the total includes naps.
- `awake_hours` is the awake time between falling asleep and getting up, not the last summary sent. NULL if the device does not distinguish stages.

**When there is no row:** nobody has stages, the night is ambiguous or implausible. Then the previous value from `daily_scores` remains. `daily_scores` itself and the calculation of aggregates did not change.

**Reading** is done only through `dailySleepSQL`, `withSleepDays` and `sleepDays` (`internal/storage/sleep_days.go`).

**Versions and recompute.** `deviceNightsRuleVersion` 5 (column `asleep`, the night values are the same), `sleepDaysRuleVersion` 1, `SchemaContractVersion` and the worker's `SCHEMA_VERSION` 47 → 48: the workers must be redeployed together with the release. The whole history is recomputed from the `baseline` phase.

**Not included.** The morning report read `completed_night_sleep`; it was moved on 2026-12-23, see the entry above. The internal targets of the recovery model (`recovery_stability`) stay on `daily_scores`: their phase runs in parallel with `baseline`.

## 2026-12-22 · Each grid layer has its own version (no change to rules or contract)

Plan: [“Recomputing the grid by layer”](ai-plans/2026-12-22-grid-layer-versions.md). Not a single stored row changed, and the release does not start a recompute.

**How to change the grid calculation.** Raise the version of the layer whose rows changed. It and the layers that read it are recomputed over the whole history. Raise `gridRuleVersion` only if all layers are needed.

| Layer | Version | Recomputed together with it |
| --- | --- | --- |
| `measured`, measurements | `gridMeasuredRuleVersion` | loads, energy, verdict, conclusions |
| `loads`, norms, load, night z | `gridLoadsRuleVersion` | verdict, conclusions |
| `energy`, hourly energy | `gridEnergyRuleVersion`; energy formula | verdict, conclusions |
| `stress`, day stress | `gridStressVersion` and the stress parameters | verdict |
| `sleep`, sleep regularity and balance | `gridSleepRuleVersion`, `sriFormulaVersion` | readiness, verdict, conclusions |
| `readiness`, Recovery, illness, briefing, nights | `gridReadinessRuleVersion`, `IllnessDailyRuleVersion`, `gridGuidanceRuleVersion`, `gridInputsRuleVersion`, `gridNightsRuleVersion`, `ScoreVersion` | verdict, conclusions |
| `verdict`, energy verdict | `gridVerdictRuleVersion` | — |
| `conclusions`, activity norm and hourly conclusions | `gridConclusionRuleVersion`, `gridNormRuleVersion` | — |

The dependencies are written in `gridLayerConsumers` (`internal/storage/grid_layers.go`). `TestGridLayerReadsMatchTheGraph` asks PostgreSQL which tables each layer read and fails on a read without an edge. `TestGridLayerBumpEqualsFullRebuild` changes a layer's rows, raises its version and compares the result with a full rebuild. `grid_day_conclusions` (published conclusions) is never rewritten.

**Device night versions** (`deviceNightsRuleVersion`, `leadDeviceRuleVersion`, `nightDevicePickRuleVersion`) now start a recompute from the `baseline` phase by themselves; there is no longer any need to raise `gridRuleVersion` for them.

**When all layers run.** A recompute of changed dates; a run in which the `aggregates`, `baseline` or `sustained` phases go before the grid; a change of `gridRuleVersion`; there are no trusted layer versions. They are stored under the settings key `_cache_maintenance_grid_layers_v1` and are written in the same transaction as the completion of the run. An interrupted run computes the list of layers again and gets the same one. The `grid_pending_settled` debts are cleared only by a full pass.

**Journal.** While the layer versions equal the versions at the time of introduction (`frozenGridLayerRules`, do not change), they do not add a single byte to the calculation version: the journal and its debts remain valid, and there is no last full recompute. The first change of a layer must ship as a separate, later release: otherwise the previous layer versions are not yet recorded, and all layers will run once. An old server after a rollback does not read the new key.

**Empty dates.** The window of metrics from raw points is read once per block of dates. A formula whose input contains no dated measurement is computed once per block for each distinct input (`grid_points_batch.go`). The rows are the same.

**Measurements** (local copies of the profiles as of 17 Dec, PostgreSQL 18 on a laptop, three lanes; the server is slower):

| Grid recompute, `health` (4807 dates) | Seconds |
| --- | --- |
| whole grid before the change | 319 |
| whole grid after | 278 |
| `measured` | 74 |
| `loads` | 34 |
| `energy` | 31 |
| `stress` | 24 |
| `sleep` | 188 |
| `readiness` | 154 |
| `verdict` | 0.6 |
| `conclusions` | 2.8 |

Whole grid on other profiles: `health_tenant_b` 238 → 212 s, `health_tenant_d` 16 → 10 s. A block of 128 dates with no data at all: 5.6 → 1.8 s. In blocks that have steps or daytime heart rate the gain is smaller: real history is computed there.

**Comparison.** Twenty tables (`grid_*`, `daily_scores`, `sleep_duration_balance_snapshot`) matched the old code up to the rounding of single-precision sums: differences of no more than 0.0005 of a step and 0.0001 kcal. A repeated run of the old code gives the same spread, because the order of summation in PostgreSQL is not fixed.

## 2026-12-22 · Recovery reads the leading device (formula 9, schema contract 47, grid rule 15)

Third stage of the plan [“Leading device and norms”](ai-plans/2026-12-22-lead-device-and-norms.md). Night heart rate, HRV and sleep for the Recovery score, energy (HRV and heart rate), the illness signal and the monitor are taken from `grid_device_nights`.

**Choice per night** (`night_device_pick_v1`), separately for each metric: the leading device, if it has a value; otherwise another one, first one with a ready norm of its own, then watch, ring, others, phone. The norm and the last nights belong to the same device, including nights when a different one was leading. The arithmetic of formula 8 did not change, so formula 9 is computed by the same macro `readiness_score_v8`.

**Sleep for the score** is the hours by stage of one device. If neither has stages, the total sent by that device is used (`sent_hours`), but no more than 14 hours. Sleep that runs past noon is now counted in full: before, a stored night was cut off at 12:00. The Sleep screen and `daily_scores` are unchanged for now (stage 4), so on a night with an inflated total the hours there and in the explanation of the score may differ.

**Order.** Device nights, norms and the leading device are written by the `baseline` phase, not `grid`: all the following phases read them. When one day is updated, they are updated right away, together with the missed dates. If the table does not cover the range (a new profile, a recompute in progress), nights are computed by the previous owner rule.

**Versions and recompute.** `ScoreVersion` 9, `gridRuleVersion` 15, `deviceNightsRuleVersion` 3, `nightDevicePickRuleVersion` 1, `SchemaContractVersion` and the worker's `SCHEMA_VERSION` 46 → 47 (columns `hours_hit`, `window_hours`, `points_version`, `sent_hours`): the workers must be redeployed together with the release. The whole history is recomputed, starting with the `baseline` phase.

## 2026-12-22 · A norm for each device and the leading device (schema contract 46, grid rule 14)

Second stage of the plan [“Leading device and norms”](ai-plans/2026-12-22-lead-device-and-norms.md). Nobody reads the result yet: scores, screens and the API are unchanged.

**Norm** (`device_norm_v1`, the `norm_*` columns in `grid_device_nights`). A value is compared only with the same device in the same epoch, including nights when a different one was leading. The window and thresholds are unchanged (`grid_night_z_v1`): D-29…D-7, at least 7 nights, 3 of them in D-20…D-7; HRV on the ln scale. Lower bound of the spread: ln(1.05) for HRV, 1 bpm for night heart rate and resting heart rate. The other metrics have no bound, and the spread may be 0. `norm_reason` (`cohort_warming`, `stale`) says why the norm cannot be used.

**Leading device** (`lead_device_v1`, table `grid_lead_device`), separately for the night (`night`: heart rate, HRV, sleep) and the day (`day`: resting heart rate).
- Candidates: those that over the last 28 dates, including the current one, have at least half as many usable nights (days) as the best one. A phone is not a candidate if there is a watch or a ring.
- The leader is the one that measures more of the role's metrics, then watch, ring, others.
- A change happens after three dates in a row when one and the same other candidate is ahead. A phone gives way immediately.
- `preferred_sleep_source` sets the night leader while that device has a usable night in the window. The automatic choice continues underneath it (`auto_source`).
- `reason`: `manual`, `only_device`, `leads`, `held` (the leader is kept although another one is ahead or there is no data).

The state continues from yesterday's row, as in `grid_daily_norm`, so the history is built in order.

**Sleep without stages.** The `sleep` row now holds only sleep by stage. If a source distinguishes only sleep from awake, `quality` = `unspecified`; if there are no sleep segments at all, there is no value and `reason` = `no_stages`. Before, the length of the whole episode ended up there.

**Versions and recompute.** `gridRuleVersion` 14, `deviceNightsRuleVersion` 2, `leadDeviceRuleVersion` 1, `SchemaContractVersion` and the worker's `SCHEMA_VERSION` 45 → 46: the workers must be redeployed together with the release. Only the `grid` phase is recomputed, once for the whole history.

## 2026-12-22 · Each device's night is stored separately (schema contract 45, grid rule 13)

First stage of the plan [“Leading device and norms”](ai-plans/2026-12-22-lead-device-and-norms.md). The grid pass writes `grid_device_nights`: what each device measured for the night, even if a different one was chosen for the score. Nobody reads the table yet: scores, screens and the API are unchanged.

**A row** is a date, a metric and a device. Night metrics (`hr`, `hrv`, `sleep`, `resp`, `spo2`) are on the wake date, resting heart rate `rhr` is on the calendar date. A row exists only if there is a value: a ring without HRV has no `hrv` row, not a zero. The exception is `sleep`: it exists for every night the device recorded, and `reason` says why the sleep is not usable (`no_complete_episode`, `ambiguous_segment`, `partial_stage_attribution`, `sleep_outlier`). A night shorter than 3 or longer than 14 hours keeps only this row.

**How it is computed.** The same queries as for the owner's night (`readiness_night_vitals_v1`, `nightWindowObservedPointsSQL`) are run once per device over its own slice of data. There is no second copy of the formulas. Each device has its own sleep window; if a device did not record sleep, the window of the night's owner is used, and `window_source` names it.

**Sleep** is the hours by stage, each moment once. The `sleep_total` sent by the phone is not used: for the ring it adds up overlapping records.

**Difference from today's values.** If the device chosen today for heart rate or HRV is not the one that owns the sleep window, and it has a window of its own, then here the value is computed over its own window and may differ.

**Versions and recompute.** `gridRuleVersion` 13, `deviceNightsRuleVersion` 1, `SchemaContractVersion` and the worker's `SCHEMA_VERSION` 44 → 45: the workers must be redeployed together with the release. Only the `grid` phase is recomputed, once for the whole history.

## 2026-12-22 · One device for the night and for device-specific readings (grid rule 12, worker formula `aggregate_serving_v6`)

A watch and a ring worn together are no longer mixed where each device computes a value in its own way.

**Night.** The app sends the sleep episodes of the source with the longer sleep, while the server picks the night's owner itself (watch before ring). If these are different devices, Recovery stayed empty (`no_complete_episode`). Now such a night is read from its owner's sleep stages, like a night that is not closed yet. A night with no stored episodes at all still has no score. There is one rule in `readiness_night_vitals_v1`, `nightMainSessionSQL` and `briefing_night_ranges.sql`.

**Daily resting heart rate and SpO₂** (`daily_source_value`). Before, the average across devices was taken: 63 from the watch and 48 from the ring gave 55.5. Now the day is taken from one device: the watch, otherwise the ring, otherwise the others by name. The cache, the chart and the latest value count the same way, and the minimum and maximum on the chart also come from this device. HRV, respiratory rate and VO₂ max are computed as before.

**Night SpO₂.** Readings are taken from one device: the night's owner, otherwise watch, ring, others.

**What the change does not do.** For now there is one personal norm for all devices, so after a device change the resting heart rate is compared for a while with the previous device's norm. Separate norms are the next step.

**Versions and recompute.** `gridRuleVersion` 12, `gridNightsRuleVersion` 3, the schema contract is unchanged. The macro is part of the aggregate checksum: after the deploy, the history of all profiles is recomputed once, and the workers need new images.

## 2026-12-19 · Conclusion of the day, memory and norm shift (grid rule 11, schema contract 43)

The grid pass now chooses one conclusion of the day and notices that the personal activity norm has shifted. Screens, reports and MCP read it (the "Display" section).

**Tables.**
- `grid_hourly_conclusions`: a conclusion for each local hour from 4 to 23, its reasons and the values it was derived from. The last 400 days are kept. The hours of today after the current one show what will remain true if no new data arrives.
- `grid_day_conclusions`: what the person was told today, one row per change. Written only for today; a history recompute does not rewrite it.
- `grid_daily_norm`: the state of the norm on each date; `direction` is 1 or −1 on the day when a shift is announced.

**Conclusion** (`day_conclusion_v1`). The first matching rule applies: `pause`, `unwell` (a moderate illness signal or a "bad" mark), `enough` (in the evening `recover`, and after a short night or lack of sleep `recover_sleep`), `bed` (evening), `easy`, `low` (from 12:00), `catch_up` and `room` (until evening), `learning` (nothing to compare with yet), then the calm `quiet`/`calm` in the evening and `usual` in the daytime. `room` requires Recovery 8 above usual and does not happen for two days after a strong illness signal, after a workout, after the day has already been loaded, after a "so-so" mark, or while energy is more than 3 below the usual for that hour. After noon, a `room` that has gone away does not come back. The text does not claim that the strength is there but asks about it ("if you feel up to it"), because Recovery does not show that. The thresholds are written in the macro's `params`. "Usual" is the median of 28 days before that date, with at least 10 values required; load and energy are compared with the same hour, an unfinished hour with a fraction of the hour. `enough` holds until the end of the day. `low` has a softer threshold for returning than for entering, so that the conclusion does not flicker. `quiet` may change to `calm` but not back, and is not shown after 21:00. Load and energy are taken separately, each from its own last hour: energy for the unfinished hour does not exist yet.

**Uneven data.** A conclusion is made right away from what is there. A night shorter than 3 hours and an incomplete night count neither as lack of sleep nor as part of usual sleep. (Since conclusion rule 2 a night is incomplete only while it may still go on.) A low score of an incomplete night gives no conclusion. While there is no night for today, lack of sleep is computed from the three previous ones. If no movement data has arrived for more than 3 hours, nothing is said about load and energy.

**Revision of the conclusion** (`day_conclusion_revision_v1`). `moved`: the day went further. `refined`: data for already counted time changed and the conclusion became different. `confirmed`: such data changed the named reason, but the conclusion is the same. `cause` names the reason: `night_arrived`, `night_completed`, `night_changed`, `activity_changed`. If neither the conclusion nor the reason changed, there is no new row.

**Memory** (`day_memory_v1`, column `memory`). When such a conclusion happened last time and how many days in a row; how quickly Recovery usually returned to the norm after similar days (at least 8 cases and 60 % of them; this is an observation, not an effect of the advice); how many of the last 14 days each of today's reasons held (`repeat`, from two times; said about a short night, bad and good Recovery and a very active day); habitual sport, sleep goal, last well-being mark. What does not exist is absent from the object.

**Norm shift** (`norm_shift_v1`). The norm is half steps and half active energy, medians of 28 days. A shift is announced when it differs from the last announced one by 15 % or more, both halves of the window are shifted in the same direction by at least 7.5 %, and this holds for 7 days in a row. There are at least 28 days between shifts, and 56 in the opposite direction. A different device silently sets a new reference point. A decrease is not announced while there is a strong illness signal within the last 28 days. Each date continues the saved state of the previous one, so the history is built in order.

**Versions and recompute.** `gridRuleVersion` 11, `gridConclusionRuleVersion` 1, `gridNormRuleVersion` 1. After the deploy the `grid` phase is recomputed once; aggregates and formulas are unchanged. Schema contract 43, so new images of the five workers are needed.

**Verification.** The calculation matched a separate reference in Python on every hour of half a year of five profiles; with the current rule for incomplete nights, only such nights and the windows that include them differ. The write adds about 10 ms to today's grid pass, and the whole history of the largest profile takes 1.4 s.

**Texts.** The words of the conclusion are in the `conclusions` block of the `metric_presentation.yml` file: two variants per conclusion (ru, en, sr), reasons, revision lines and norm messages. `internal/conclusion` assembles a ready phrase from them: no more than two reasons, and the variant alternates by date. `internal/ai/conclusion_phrase.go` asks the AI to retell the same conclusion. The AI gets only words, without numbers, dates or a name. The answer is checked on the spot: length, digits, forbidden words, invented reasons, grammatical gender, language, repetition of the previous card. After three rejections the ready phrase remains. The advice itself is also checked: each conclusion has required action words, and only `room` may invite to a workout. The AI never gets `pause`, `unwell`, `learning` or the norm messages. The block is not part of `InsightPolicyRevision`, so no recompute is needed.

**Display.** `InsightDayView` lays the conclusion of the day over the verdict, and the Today screen, reports, inbox, push and MCP read it. The title and text are the same, the advice is at the end of the text, and there is no separate action or evening sleep hint. The night card before waking up stays as before. Without a conclusion for today the old verdict works. Between uploads `AdvanceDayConclusion` publishes a conclusion from already computed hours once an hour. The AI text is stored in the `overall` slot and tied to the conclusion's fingerprint: it is not shown for a different conclusion. While it is missing, the ready text is visible. The morning report waits for a confirmed wake-up, but not for the AI. The norm card (`norm_change`, block `today.norm`) is visible for three days and is not shown on a `pause` or `unwell` day.

**Revision after the report.** If the person has already received a conclusion in a message and data for past time changed it (`refined`, `confirmed`), a `guidance_change` card arrives. An ordinary change of the conclusion during the day gives no message.

## 2026-12-19 · Device kind from the app (schema contract 42, worker formula `aggregate_serving_v5`)

iOS 1.3 sends an optional list `data.metric_sources` in the request: source name, `source_bundle`, `source_product_type`. The server stores it in the `metric_sources` table and determines the kind from it, not from the name. A renamed watch stays a watch.

**Rule** (`device_kind_v1`, `metric_sources` first, then the name; `dbtmetrics.ReportedDeviceKind` decides the kind from the fields):
- a ring program (RingConn, Oura, Ultrahuman in the bundle) → `ring`;
- an Apple Health bundle and model `Watch…` → `watch`, `iPhone…` → `phone`;
- otherwise by name, as before. For a third-party program the model is not taken into account: it may be the iPhone it ran on;
- if different kinds arrived under one name, the name decides.

There has been no real ring data yet, so its bundle is recognized by name, not by an exact identifier.

**Where it applies.** All places where `device_kind_v1` already worked. The Go code for wake time (`pickSleepSource`) and the choice of night (`nightSleepSourceRank`) now also choose the source by it. Before, they compared the name with "Apple Watch" with an ordinary space and did not recognize a watch with a non-breaking one. **Not changed:** the source of night heart rate and HRV in the Recovery formula (`readiness_night_vitals_v1`) and the protection of RingConn's midnight summary.

**Versions and recompute.** The macro text is part of the aggregate checksum, so after the deploy the history is recomputed once, and the workers republish it (new worker images are needed). If a name's kind changes later, only the last 7 days are recomputed by themselves: settled days are not rewritten, as with any late data. An error in the source list does not reject the request and does not lose points.

**Worker model contracts.** The eleven decision models that the worker publishes for Go are declared with `contract: enforced` (`worker_decisions.yml`): changing a column's name or type stops the build before publication.

**Tests.** The `internal/handler` package now runs in CI with a database (`make test-db-handler`). Two of its sleep balance checks had not passed since grid rule 6: they saved the snapshot through display, and display has only read since then.

**Fixes to the "Ночь" ("Night") card** (review comments on #521): an implausible night no longer leaves the SpO₂ tile empty if there is a reading outside sleep; after midnight, yesterday's preliminary Recovery score on the Sleep screen keeps the label.

**Cost:** on 2M rows of synthetic data the rule with the table takes 2.0 s against 2.9 s for the previous one, with the same result.

## 2026-12-19 · The "Ночь" ("Night") card on the Sleep screen, the "предварительно" ("preliminary") label, SpO₂ outside sleep

Formulas, schema, grid rule and API contract are unchanged. No recompute is needed.

- **"Ночь" ("Night") on the Sleep screen.** The `sleep.night` block (type `list`) is assembled by the same function as the "Ночь" card on Today (`nightRows`): Recovery, HRV and heart rate during sleep with their contribution to Recovery. It has no duration, which is in the card above. Only the values of the night open on the screen are shown. A catalog 1 client gets the block without links.
- **"Предварительно" ("Preliminary").** A night before 18:00 stays `provisional`; the calculations did not change. The label on the Sleep screen, in the "Ночь" card and in the duration explanation appears only if the record is incomplete or the duration is implausible (`health.NightMayChange`). A preliminary Recovery score gives the label for its own reason, as before.
- **SpO₂ outside sleep.** The night average remains the tile's value, and only it is compared with the personal norm. The tile note has the last reading outside sleep with its time, and repeated low readings. If there is no night for today, the tile shows the last reading outside sleep with the same caption and without a rating. The count starts at the end of the main sleep; while there is no night, from the usual wake-up. Readings inside sleep stages (a nap, the next night) are not included. The `oxygen_day_v1` macro counts low readings by the thresholds of the illness signal: from three below 92 % or from two below 94 %. A single low reading is not shown.

## 2026-12-18 · Respiration and SpO₂ over the whole night, not its longest part (grid rule 10)

`completed_sleep_episode` stores a night in parts: waking up for a few seconds or minutes starts a new row. Before, the window of night readings was the single longest part, usually about half the night, and readings from the other parts were lost. The SpO₂ tile could be left without today's value although there were readings for the night.

Now the parts of one night (same source and epoch) are joined if the gap between them is no more than 30 minutes, and the longest of the resulting sleeps is taken together with the short awakenings inside. The preliminary night from stages was already counted this way; now there is one rule (`nightWindowPointsSQL`). Readiness is not affected: `readiness_night_vitals_v1` already joined the parts (gap up to 60 minutes). Wrist temperature is read over the day from noon to noon, as before.

**What changes:** the night averages of respiration and SpO₂, their personal norms, the `grid_daily_nights.resp_points` and `spo2_points` rows. The schema and API contract are unchanged. The raised grid rule recomputes its history once.

**Comparison on the local copy** (all profiles, all history): there are 2–3 times more readings in the window, not a single night lost a value, and several nights gained one. The average shift of the night value for each profile is no more than 0.12 breaths per minute and 0.23 pp of SpO₂; on individual nights up to 2.7 breaths and 6.3 pp. The spread between nights over the last month is smaller than before for everyone. Nights where the longest part was a separate short sleep are now read by the main night. Test: `TestNightWindowJoinsThePartsOfTheNight`.

## 2026-12-18 · Unified grid: monitor and sleep facts from the pass rows (schema contract 41, grid rule 9)

The pass writes `grid_daily_nights`, one row per wake date:

- `night`: night heart rate and HRV (`readiness_night_vitals_v1`) with source, epoch, coverage and the preliminary-night flag; NULL without a night;
- `hr_baseline`, `hrv_baseline`: the personal norms of this night (`health.BuildNightBaseline`) over the same live nights as the readiness of the same date;
- `resp_points`, `spo2_points`, `wrist_points`: respiration, SpO₂ and wrist temperature points for the night, in time order. The monitor average is still computed by dbt;
- `sleep_hours`: sleep hours for the "Сон" ("Sleep") tile;
- only for the last 7 days and today: the recorded sleep episode (`episode`, `episode_status`) and the fact about sleep stages for the AI (`sleep_phase`). `episode_key` names the version of the night. If the night has changed or become final since then, the reader computes it itself.

These rows are read by the Today monitor (`CollectInsightDayInputs`), `/api/monitor-series` for respiration, SpO₂ and temperature, the night heart rate screen, the "Сон" tile, the night episode and the stage fact. Hourly activity in the "today so far" facts is taken from `grid_hourly_measured`. The previous calculation runs if there is no row in the window, if a past date stayed preliminary or if the night changed after the pass (`gridNightsStale`): a recent night arrived or changed (a different version in `episode_key`), or late data arrived for a settled date of the window (`grid_pending_settled`). So a late night is visible in the monitor and on the "Сон" tile right away, although the pass does not rewrite the settled rows themselves. Formulas did not change, and the `insight_day` inputs are the same to the byte, so their hashes do not change.

**What Today still reads from raw tables:** the newest date with data and the data age per source. With a cold cache, the readiness history and the fallback calculation of the usual wake-up are added. The list is pinned by the `TestTodayReadsStoredRowsOnly` test: a new raw read on this screen fails it. `TestBriefingSurvivesClearedRawTables` checks the monitor, the episode and the stage fact before the pass, after it and without raw tables.

**Comparison on the local copy** (5 profiles, all history): `insight_day` inputs, night values, norms for 300 days, episodes and stage facts for 8 days, and sleep hours for 200 nights matched. Reading the monitor inputs for the owner: 998 → 14 ms. Cost: ~0.1 s on an ordinary pass over yesterday and today, +27 s on a full recompute of 4808 dates.

## 2026-12-17 · Unified grid, stage 6v: the briefing does not read raw tables (schema contract 40, grid rule 8)

The pass writes `grid_daily_inputs`: for each date, what the briefing used to read from `metric_points` and `hourly_metrics`:

- the day's values from raw points (`freshDayFromRaw`: HRV, heart rate, sleep by stage, steps, calories, exercise, SpO₂, VO₂, respiration, number of points; `fresh`, NULL without data);
- the sums `night_sleep_total` and `nap_total` (maximum across sources), the average `wrist_temperature`;
- the day's active energy by hour (`intradayPartialSum`) and the sleep breakdown by source (`sleepSourcesOnDate`);
- `observed`: the date has hourly data.

From these rows the briefing takes the window [D-30, D], the values of day D and the day's steps (the steps from `fresh`, as in `GetTodayStepCount`). The briefing date is the newest of `hourly_metrics` and the newest `observed` row of the pass. So after raw tables are cleared, the briefing keeps its date.

If a row is missing in the window, the briefing reads the raw tables, as before. Dates before the profile's first `daily_scores` row count as empty. The same if there is a row for the date but it stayed preliminary and the date has already passed. Formulas did not change.

**Acceptance 2** (`TestBriefingSurvivesClearedRawTables`): after the pass, `metric_points`, `hourly_metrics` and `minute_metrics` are cleared, and the briefing for today and for a past date matches the previous one to the byte. Without the input rows the test fails.

**Comparison on the local copy** (all 5 profiles, `en` and `ru`, a pass over 40 days): the briefing equals the calculation path. Only the known `readiness_provenance` and the 8th digit of `hrv_z_raw` differ. Query tracing: from raw tables the briefing reads only the briefing date (with cleared tables it comes from the pass row).

**Cost in the pass:** the input row is ~15 ms per date. Of this, 13.5 ms is reading the fresh day, which the pass already did for readiness. Now readiness takes it from the same row, so the net addition is ~1.5 ms per date, about +7 s to the full recompute for the owner's profile.

## 2026-12-17 · Unified grid, stage 6e: briefing measurement, the fallback calculation stays (owner's decision of 17 Dec)

The code with which the briefing computes a date without a pass row is the same code that writes the rows (`storeGridReadiness`, `storeGridIllness`, `storeGridGuidance`): there is no second copy of the formulas. So the fallback branch "no row for the date, compute it" stays. There is no row in the first seconds of a new day before the pass, and after a deploy until the end of the full recompute. If the last row with its date were shown in these windows, the briefing would be left without today's readiness and without the illness signal. This gives no speed: the row for today is almost always there.

The briefing variants for the sleep rollout and for local energy verification always compute on read. They do not run in production: no profile has a rollout publication, and the display flag is off. Removing them is a separate cleanup.

**Measurement on the full local copy** (30 runs in a row per profile, `ru`; the calculation path against the pass rows of 6a–6g):

| Profile | Calculation p50 / p95 | Rows p50 / p95 | Queries per briefing |
|---|---|---|---|
| owner | 672 / 742 ms | 64 / 70 ms | 155 → 58 |
| 2 | 231 / 351 ms | 51 / 58 ms | 99 → 55 |
| 3 | 178 / 294 ms | 40 / 50 ms | 144 → 55 |
| 4 | 227 / 289 ms | 42 / 49 ms | 97 → 54 |
| demo | 72 / 137 ms | 52 / 57 ms | 140 → 92 |

## 2026-12-17 · Unified grid, stage 6d: illness is faster in the pass (no change to contract or grid rule)

Formulas and `grid_daily_illness` rows do not change. Within one grid pass over many dates (from 14 dates, shared night reading), neighboring dates no longer reread the same things:

- the respiration, temperature and SpO₂ channel rows for a date are read once: D-1 and D-2 of one assessment are the assessed dates of previous ones;
- steps, calories and their 28-day baselines for days of heavy load are read once per date;
- the waking heart rate baseline (30 waking windows before the date) reads each window once. The values of a window's hours depend only on the points of that window, so the baseline of a date is computed by the same macro over the union of its windows' hours (`grid_baseline_memo.go`). If two windows put points into one hour, the union is not equal to a joint read. Then the date reads its windows together, as before.

Outside the pass (briefing, the short yesterday+today pass) reads are as before.

**Measurement on the full local copy** (the last 60 dates, the illness path in the pass): the owner's profile 161 → 32 ms per date, the others 166 → 25, 81 → 17, 29 → 14, 54 → 19 ms. Illness rows on these dates matched for all 5 profiles.

**Whole history on the local copy** (the readiness step of the pass: illness, readiness, briefing; without caches → with them). `grid_daily_illness` rows before and after are equal for all profiles, 0 differences.

| Profile | Dates | Time |
|---|---|---|
| owner | 4807 | 6 min 33 s → 5 min 22 s |
| 2 | 4105 | 4 min 31 s → 3 min 27 s |
| 3 | 369 | 25 → 21 s |
| demo | 258 | 13 → 12 s |
| 4 | 64 | 4 → 4 s |

Over the whole history the gain is smaller than on the last dates: in old years there is little data and illness is cheap there. Most of the step's time now goes to readiness and briefing rendering.

## 2026-12-17 · Unified grid, stage 6a–6g: the briefing reads the pass rows (schema contract 39, grid rule 7)

The briefing no longer recomputes on read what the grid pass already saved for its date:

- **6a.** Readiness, its night input and illness are taken from `grid_daily_readiness` / `grid_daily_illness` and the night z from `grid_daily_composites` in one query (`readStoredMorning`). Without a row for the date (the pass has not written it yet), and also for the sleep rollout and local energy verification briefings, the calculation path remains. `readiness_provenance` is now `go`, not `dbt`: the value is taken from the pass row, not from the worker's publication.
- **6b.** Verdict thresholds are read only if `grid_daily_verdict` has no row for the day (the row carries its own thresholds). An ordinary briefing no longer scans the whole history of energy snapshots and does not write a threshold receipt to the decision journal. The receipt of the day's decision (`liveDailyDecision`) stays until 6g.
- **6v′.** The readiness explanation computes 30 past dates from the inputs that the pass saved in `grid_daily_readiness.receipt` (`storedReadinessHistoryInputs`), not from 60 days of nights and sleep from raw series. If there is no row for some date of the window or the formula is the daytime one (4), the inputs are collected the old way.

- **6g (contract 39, grid rule 7).** The pass writes `grid_daily_guidance`: the language-independent inputs of the briefing render for the date (headline verdict, card trends, sleep for the week, sleep quality, section results). They are computed by the same macro and over the same morning window as `grid_daily_readiness`, with the wrist temperature and SRI of the date. The briefing renders them in its own language (`storedBriefing.render`). Without a row, and also for a past date whose row stayed preliminary (`provisional`), the briefing computes it itself. The sleep step (6e) now runs before 6c: the sections row shows the SRI saved for the date. The sleep layer does not read other grid layers.
  - The day's decision and the day's guidance are still computed on read. The `today_briefing` / `today_decision` record in the decision journal stays: the dbt worker publishes the day's decision from it, and 84 catalog metrics (the `briefing` branch) take their values. Removing it means taking these models out of operation. That is a separate step.
  - Cost in the pass: ~11 ms per date (the briefing's headline and metrics; the day window is already read for readiness). The owner's profile, ~4800 dates: about +50 s to the full recompute.

**Comparison on the full local copy (all 5 profiles, en and ru, the last date).** The briefing response equals the calculation path, except:

- `readiness_provenance` (`dbt` → `go`) for the profile with a published worker;
- `energy_bank.hrv_z_raw`: the 8th digit after the point, because `night_hrv_z` is stored as `REAL`;
- `readiness_explanation.as_of` (build time, not compared).

Since 6g the headline, sections, sleep quality, trends and sleep for the week also matched for all profiles (at first the sections differed in SRI, while the sleep step ran after readiness).

Separately, the explanation history from saved inputs was compared row by row with the assembly from series: 60 dates per profile, 0 differences. One profile in the local copy has no grid rows for 26 dates, and the fallback path worked there.

**Briefing time on the local copy.** The owner's profile: 790 → 90 ms. The others: 180–330 → 57–84 ms. Before the change, 610 ms of that went to the explanation history.

New `StageTimings` stages: `stored_morning`, `explanation_macro`, `explanation_history`, `explanation_calc`, `explanation_decisions`.

## 2026-12-17 · Unified grid, phase 4: readers switched to the grid (local, no schema contract change)

Plan: `docs/ai-plans/2026-12-16-unified-grid-phase4.md` in the working folder (revision 2, owner's decisions of 17 Dec). Formulas do not change: readers take the already computed grid values (`grid_hourly_composites`, `grid_daily_composites`) through one collector `GridDaySignals` / `GridEnergyDays` / `GridEnergyHours` (`internal/storage/grid_read.go`). Go only selects rows and assembles.

**What the user sees.**
- **The energy history is complete and recomputed.** The bars of the Energy screen, `/api/energy-history?granularity=day` and the energy series in Trends take the grid's `energy_eod`, and for today the bank of the last completed hour. Before, a day got into the history only if the app was opened on it, and the value was the last 5-minute snapshot by the formula of that time. Now there is every day with data, by the current formula; values shift noticeably (measurement in the plan: average difference 15–39 points, for profile 3 the old column was wrong). A day without a grid value is a gap, not 0.
- **Daytime stress is the rest index.** Daytime stress on screens and in `day_signals` is the index of grid rule 3: the share of rest hours with heart rate above the personal rest baseline, a number only from 4 rest hours; today before that, "предварительно" ("preliminary") / "копится" ("accumulating") with the hour "к ЧЧ:00" ("by HH:00"). The heart load of formula 4 (`sustained_hr_load`) stays an input of energy expenditure and is no longer called stress.
- **`EnergyBank.Stress` stays a night value (owner's decision of 17 Dec), but from the grid.** The value is the night stress of the wake date: `100 × min(1, (max(0, resting heart rate z) + max(0, −HRV z)) / 2)` on the night z of the grid (`grid_night_stress_v1` on top of `grid_night_z_v1`). The formula and z are the same as in the previous calculation: for admin, the values for 11–16 Dec matched on all 6 days. If there is no z at all, the previous formula 4 number.
- **Load from the grid.** `EnergyBank.Strain` = the grid's `load_pct` (rounded, with no upper limit: 100 = a usual whole day), and if it is absent, `load_f4`. Before, formula 4 on averages, limited to 0..100.
- **The day's verdict from the grid** (`grid_energy_verdict_v1`). The same verdict formula 2 and band formula 2, but on grid values: the morning reserve = the bank + the accumulated expenditure of the first hour without `sleep_pending` (the end of the hour already contains up to an hour of expenditure); the bands are p10/p30/p70 of the grid's morning reserves over the last 180 days (from 30 days personal, 20–29 preliminary, fewer 40/70/90). A morning with `missing_sleep_input` or `energy_stale` is not included in the sample and gives no verdict. In the briefing the live bank flags and illness signs apply to it, as before; if the grid does not have the morning yet, the previous verdict stays. Past days of history get the grid verdict with that day's illness signal, computed after the fact (see below); today in history gets the briefing verdict. The morning reserve of history ("Утром", "In the morning") is computed the same way; before, the bank at the end of the first hour was taken, 2–10 points lower. Measurement on a copy of production: for admin the grid bands are 85/92 against 85.7/92.1 from snapshots; for 11–16 Dec the verdict matched on 4 days of 6, and the differences on 11–12 Dec are days with the illness limit.
- **Illness of past days, `grid_daily_illness` (schema contract 35).** The illness signal of a past day is computed after the fact by the same path as in the morning (the date's evidence by the `illness_*` macros, that day's well-being mark), but on the data available now. The row stores the confidence, type and the whole signal document (`suspicion`) with the rule version and computation time; it is needed to limit the history verdict and for research. Since grid rule 4 (contract 36), the rows are written by the grid pass for each rebuilt day, including today; reading history no longer writes them. Rebuilding a day (corrected data, late upload, version change) recomputes its row in the same transaction. Full backfill: `illness_probe -store -from … -to …`. Full backfill in production on 17 Dec (`illness_probe -store` for all profiles, from the profile's role): admin 4806 days in 18 min, 78 "moderate", 11 "high"; for other profiles 0–30 "moderate" and 0–4 "high". "High" for admin comes in episodes (early June 2026, 20 Oct, 11–12 Dec) and each time is made of several signs: respiration above the norm by 1.5–3 breaths per minute, lowered SpO2, and also night heart rate, wrist temperature or short sleep. Since September the signal has changed the history verdict on six days: 5 Sep, 22 Oct and 29.11 `moderate` → `active_recovery`, 20 Oct and 12 Dec `moderate` → `rest`, 11 Dec `active_recovery` → `rest`. The morning measurement on the local copy (39 "moderate", 0 "high") was wrong: the copy had the aggregates in full, but raw points only for the last weeks, and SpO2, night heart rate, HRV and temperature were missing for old days.

**Briefing and MCP.** A new optional block `BriefingResponse.day_signals`: date, hour `as_of_hour` (the last completed hour today), `partial`, `load_pct`, `load_f4`, `day_stress`, `rest_hours`, `stress_state`, `stress_elevated`, stress flags. Today, the last completed hour, otherwise the last past day with a value (with its date). `get_health_briefing` returns it without changes to the tool. `Strain` / `Stress` take grid values only for the day of the bank itself. Both fields are required `Int` in the released iOS, so without a grid value the previous formula 4 numbers remain. The day's decision and hints are built on the grid verdict; energy expenditure and components come from the previous inputs.

**AI facts.**
- `insight_today_v2` (a new macro, `v1` does not change, for parity tests): `today_stress` and `stress_coverage` come from the assembled grid day (the same `DaySignals` as for the briefing and the screen), without its own thresholds in SQL; a new fact `today_activity_load` is the grid load by the hour. `today_load` stays "the most active recorded hour" (it is an hour of the day, not a load number). Heart rate inputs of formula 4 are no longer passed to the day's facts.
- `insight_energy_hour_v2`: "energy now against the same hour" compares the live "now" value with the grid's `energy_bank` at the same local hour over the last 28 days (the hour row whose end is closest to the current time; without `sleep_pending`, `energy_stale`, `missing_sleep_input`; from 7 days). Before, with 5-minute snapshots of the same formula version.

**Not changed:** the energy formula and expenditure by `sustained_hr_load`, the "now" ring (live snapshots), night z (shown only through `Stress`), `daily_scores.energy_*` (written until phase 5). Schema contract 34, workers are not rebound. Rollback is the previous image: the macros are built into the image, the new values are computed on read and are not written.

## 2026-12-16 · Source by device kind, not by name string (local)

**What was wrong.** The source priority (watch → iPhone for steps and daily sums; watch → RingConn for sleep) compared the name with `'%Apple Watch%'`, `'%Ultra%'`, `'%iPhone%'`, `'%RingConn%'`. By default Apple names the watch with a non-breaking space («Apple Watch — …»), so for all real profiles the current watch fell into "other" and lost to the iPhone (and in sleep, to RingConn).

Effect on the whole history (read-only copies of production; the old rule matches the stored values byte for byte, so the difference is only the effect of the rule):

| profile | step days | steps total | active kcal days |
|---|---|---|---|
| admin | 0 | 0 | 2 (−770) |
| profile B | most days | more | some |
| profile C | almost none | ≈0 | 0 |
| profile D | almost none | small | 0 |

For admin, another 35 sleep nights (July–October 2025) that had both the watch and RingConn move from the ring to the watch. On profile B the whole history had been counted by the iPhone. Now it is counted by the watch, as in Apple Health. More often there are more steps (the phone is lying around, the watch is on the wrist), but on some days fewer. The owner approved the change of history on 16 Dec. Load, energy and trends of the affected days are recomputed with it.

**Rule `device_kind_v1`** (a dbt macro, mirrored in Go `dbtmetrics.DeviceKind` and in the Python scripts). The source kind is `ring`, `watch`, `phone` or `other`. The name is compared case-insensitively, and any space (non-breaking, narrow) counts as a space. Ring first (`ringconn`, `oura`, `ultrahuman`, the word `ring`), then watch (`watch`, `ultra`), then phone (`iphone`). The ring is checked first so that Ultrahuman does not become a watch.

The order of precedence did not change, only the recognition:
- steps and daily sums: watch → phone → other;
- sleep: watch → ring → other.

The rule is applied in the choice of the physical step hour, daily sums, the choice of sleep source (`daily_metrics`, architecture, regularity, wake candidates), the "today" insights, the grid, today's partial sum and the archive scripts. When iOS starts sending the device kind (release plan), only this macro changes.

**Not changed:** the choice of the source of night heart rate and HRV in the Recovery formula (`readiness_night_vitals_v1`). That is a scoring formula, and only a separate decision changes it. The watch is already chosen before the ring there. The rule that protects RingConn's midnight summary at ingestion did not change either: it is a quirk of a specific app.

**Versions and recompute.**
- The aggregate checksum changed, so the cache maintenance identity changed too: after the deploy, daily values and the grid are recomputed over the whole history. This is an explicit versioned recompute under the settling rule.
- Worker publication formula `aggregate_serving_v3` → `aggregate_serving_v4`: each worker rebuilds the published history from scratch, and readers use the Go cache until the rebuild ends.
- Recovery and Energy are recomputed as usual, because their inputs change (sleep and activity for the affected days), not the formulas.
- The schema contract stays 33, the HTTP contract does not change.

## 2026-12-16 · Unified hourly grid, phase 1: measured, baselines, load, night z (local, schema contract 33)

Plan: `docs/ai-plans/2026-12-16-unified-grid-phase1.md` in the working folder. Three layers on one "date + local hour" axis (the same key as `hourly_metrics` and `daily_scores`), over the whole history. Readers are not switched yet: screens, API and rings do not change.

- **Measured** (`grid_hourly_measured`, `grid_daily_measured`, macros `grid_hourly_measured_v1`, `grid_daily_measured_v1`). Steps come from the physical step hours (one source per hour); active kcal and exercise minutes come from the source that the daily sum chooses for that day; heart rate has one source per hour (watch, then more readings), with the sum and number of readings stored. The hours add up to the day: on copies of four profiles over a year there are 0 differences from `daily_scores`. No data, no row. Wear: `hr_slots` are the 5-minute windows of the hour with a heart rate reading; an hour is "worn" at ≥ 6 of 12; a day is `low_wear` with fewer than 7 worn hours of the 14 daytime ones (08–21). Source mode (`watch_and_phone`, `watch_only`, `phone_only`) and collection mode (`xml_import`, `sync`).
- **Baselines** (`grid_daily_baselines`, macros `grid_daily_baselines_v1`, `grid_night_z_v1`). "Usual" steps and kcal over D−28..D−1 on days with a positive value: the mean (for the old load) and the median with the number of days. `usual_pace` is the median of how much an ordinary day had accumulated by the end of each hour. The night HRV and resting heart rate baselines are the same as for the Energy verdict (D−29..D−7, the same cohort, ≥ 7 nights, ≥ 3 fresh, SD floors, HRV in ln); the mean, SD, number of nights and fresh nights, and cohort are stored.
- **Load `load_v1`** (`grid_hourly_composites`, macro `grid_hourly_load_v1`). At the end of each measured hour: `load_pct` = 100 × (0.5 × steps since the start of the day / median of usual steps + 0.5 × kcal / median of usual kcal), with no upper limit (150 = one and a half usual days). The owner chose the median: one late or outlier day hardly shifts the baseline. Fewer than 7 baseline days: no `load_pct`, flag `thin_baseline`; a channel without data today: none, flag `missing_channel`. `load_f4` is the previous load (`energy_legacy_v1`: means, limit 0..100); on copies of three profiles over a year it matches it on all days.
- **Night z** (`grid_daily_composites`). The HRV and resting heart rate z of the wake date's night, as in `BuildEnergyNightVitals`, including the −0.75 limit for an HRV night of limited quality; `TestGridNightZMatchesGo` checks the match with Go. There is no separate night stress index: z is part of Recovery. A gap, warm-up or stale baseline gives NULL and a flag (`hrv_stale`, `rhr_cohort_warming` …), never 0.
- **Settling period.** Late data automatically recomputes the grid only for the last 7 days. An older date goes to `grid_pending_settled` and is recomputed by an explicit version change. The baselines of new days read past days from the saved grid (both activity and nights), so late data for a settled day does not leak into the baselines, and every number is reproducible from the saved rows. The night of a wake date reads readings up to three days earlier, so late data for 1–3 days before the boundary recomputes the grid from the boundary without touching the settled day.
- **Versions and recompute.** A new maintenance phase `grid` (version in the identity) builds the grid over the whole history at deploy, in chunks of 128 dates. `SchemaContractVersion` and the worker's `SCHEMA_VERSION` 32 → 33: at deploy, the gate and a rebuild of the five workers. The HTTP contract and the ingestion contract do not change. Existing scores and formulas do not change.
- **Found along the way (not fixed).** One profile's watch name contains a non-breaking space («Apple Watch»), so the existing priority "watch, then iPhone" in the daily step and kcal sums does not recognize their watch and chooses by the largest value. The grid repeats this choice in order to match the day; the source mode in the grid normalizes the space.

## 2026-12-16 · Trends: comparison of completed periods (local, catalog v10)

The dbt macro `trend_period_compare_v1` compares the last N completed days (up to and including yesterday) with the previous N days for Recovery and sleep duration. Today is not part of the comparison. A period's value is the mean over the days with data. A gap stays a gap, a measured zero stays zero, repeats of one day are averaged. A period is comparable if it has at least max(4, ⌈N/2⌉) days with data, otherwise the status is `insufficient` without a difference. A change is noticeable if |difference| ≥ max(min_delta, 0.5 × SD of the previous period). The coefficient 0.5 is the same as in the insight trend rule (`insight_policy.trend.sd_factor`). min_delta: Recovery 1 point, sleep 0.5 h (as for the monitor tile). The direction is taken from `trends_policy`: higher Recovery is better; lower sleep is worse, more sleep is neutral. The main change is the largest ratio |difference| / threshold, and in a tie the policy order. No new thresholds were introduced. Score formulas did not change. There was no deploy.

Energy, steps and exercise minutes were added (the same macro and rule). Energy is the bank at the end of each completed day (the 23:55 bucket), that is, the same moment of the day for all dates. Steps and exercise are daily sums from the canonical readers (`step_count`, `apple_exercise_time`). min_delta values are taken from the current thresholds of the metric cards: steps 1500, exercise 10 min; energy 1 point, as for Recovery. Direction: a rise in energy, steps and exercise is better, a decrease is neutral (less movement may be rest, we raise no alarm). A series that could not be read does not blank the screen: its row gets `insufficient`.

## Stage 7 of the scientific audit: sleep in readiness (formula 8), median in the duration comparison, neutral "maximum/minimum"

Four items of stage 7, approved by the owner; the rest of stage 7 is in the backlog.

**1. No penalty for long sleep (`sleep #11`, `hrv P10`).** Formulas 3–7 subtracted 0.5 from the sleep z when the average sleep over 7 days was ≥ 9.5 h and 1.0 when ≥ 10 h (≈ −2.6 and −5.3 points). The penalty contradicted the sign of z in the same formula, Apple Watch overstates sleep time, and long sleep during illness is already seen by the illness channel. Readiness formula 8 (`readiness_score_v8`) removes this penalty; the penalties for short sleep (< 5 / 5.5 / 6 h) and for spread remain, and the positive part of z is still limited to +1.0. Test: `TestReadinessV8LongSleepIsNotPenalized`: a week of 10.5 h in formula 8 loses exactly the removed penalty and does not score less than an ordinary week.

**2. Today's night is counted once (`sleep #14`, d).** Sleep z = 0.6·(today − baseline)/SD + 0.4·(mean of 7 − baseline)/SD, and the "mean of 7" included today's night: its weight was 0.6 + 0.4/7. In formula 8 the trend part takes the mean of the six previous nights (positions 2..7). The duration and spread penalties are still computed over 7 nights including today. The macro returns both parts (`sleep_z_today`, `sleep_z_trend`) and `sleep_prior6`; the explanation takes the parts from the score rather than recomputing them, so their sum equals the score's z. Test: `TestReadinessV8CountsTodaysNightOnce`: a change in only today's night moves z by exactly 0.6·Δ/SD (formula 7: (0.6 + 0.4/7)·Δ/SD).

**3. Median instead of mean in the "usual duration" (`sleep #27`).** The view `sleep_duration_reference_v1` (main night comparison, reports, MCP, insight_day) took the mean of ≥ 7 suitable nights of the same cohort over 30 days; one 3 h night or partial record pulled the "usual" down. Now it is the median (`percentile_cont(0.5)`), rule `sleep_duration_reference_v2` (field `rule_version`). The view name does not change; the new definition is schema contract v31 (checksum, view fingerprint, worker pin). Test: `TestSleepDurationReferenceIsTheMedian`; in `TestSleepDurationComparisonSnapshots` a correction of one night out of seven no longer shifts the "usual" (median 7.5 h, before the mean 7.64 h).

**4. "Maximum/minimum" instead of "best = maximum" (`baselines F26`).** Cards: the trend status (positive/negative) now follows the catalog's `good_direction`: steps and HRV, more is better; night heart rate, less is better; respiration and sleep, a target range, always `neutral`. Before, a rise in respiration and sleep was colored as "good". MCP `get_personal_records`: the macro `mcp_personal_records_v1` returns `max/min`; the tool always returns `max_value`, `max_date`, `min_value`, `min_date` and `good_direction`, while `best_*`/`worst_*` only for `higher_better` metrics (where the best is the maximum). Resting heart rate, respiration, awake time during sleep and weight no longer have evaluative words. Tests: `TestBriefingTrendDirectionsFollowCatalog`, `TestBriefingCardTrendStatusFollowsGoodDirection`, `TestPersonalRecordsUseNeutralLabelsWhereHigherIsNotBetter`.

Versions and recompute:
- `ScoreVersion` 7 → 8. Cache maintenance recomputes outdated readiness scores after the deploy (the `ScoreVersion` change is part of its identity); readiness history changes on days where the average sleep over 7 days is ≥ 9.5 h, and on almost all days with a sleep component (the trend part without today's night). `readiness/8` receipts are computed by `hdbt_readiness_decisions` (`readiness_headline_v6`, then `readiness_score_v8`); formulas 3–7 are reproduced without changes, and `native_published_decisions` reads `readiness/8`.
- `AuxiliaryCacheVersion` does not change (stays 6 after stage 6): the auxiliary caches do not read these changes.
- The sleep duration comparison is computed on read from the view, so after the schema migration all dates, including past ones, show the median right away; no separate recompute is needed. `semantic_sleep_duration_cache_v1` rows with a different `rule_version` are rebuilt on the next dbt run.
- `SchemaContractVersion` and the worker's `SCHEMA_VERSION` 30 → 31: the deploy gate migrates the schemas, then all five dbt workers are rebuilt from the release image (without this the worker does not run on contract 31 and blocks `readiness/8` as `unsupported_formula`).
- Cards and MCP are presentation, not a stored formula: there are no versions, only the response changes.
- The HTTP contract does not change (card fields are the same; the MCP response is not in OpenAPI).

## Stage 6 of the scientific audit: Energy (revision 6, formula 2 bands and verdict, formula 3 fallback bank) and the hour estimate

Stage 6 of the plan (D-13, D-14, D-15, D-16, D-23, rule 7) and unit 4.D (the heart rate estimate per hour). There was no test bench on the owner's data in this PR: the thresholds and percentiles below are a priori (plan rule 6), and their verification on the test bench remains.

**Energy bank, revision 6** (`energy_bank_v3`, branches by `formula_version`; revisions 5 and older are reproduced byte for byte as before).
- **D-16. No stage correction.** The structure multiplier (deep < 15 %, REM < 20 %) is removed: the watch's stage estimate is too noisy to penalize a night, and it depends on the device. Sleep quality = duration × efficiency.
- **D-13** was done in revision 5 (unknown awake time turns off the efficiency component, without substitution) and does not change.
- **D-23. Expenditure relative to one's own norm.** The default multiplier (1.0) is replaced by `500 / usual_kcal`, limited to [0.4; 2.0] (`energy_alpha_factor_v1`). `usual_kcal` is the 28th value in ascending order of measured active kcal in the calendar window D-56..D-1 (the median of a fully recorded window); today's incomplete day is not included. A day without a positive finite value is not a measurement and counts as unknown, not as low: with fewer than 28 measurements in the window `usual_kcal` is unknown and the multiplier equals the lower bound 0.4. So gaps never increase expenditure (rule 7): removing a measurement can only raise the 28th value of the window or leave fewer than 28, so the multiplier does not grow in any order of gaps; it depends only on the saved days of the calculation date, and reproduction is deterministic. The median of the available days, or a window reaching further back, does not guarantee this (CodeRabbit review: 3 × 600 + 4 × 1000 kcal gave 0.5, and after dropping one day with 1000, 0.625). Cost: in the first weeks of a profile and with less than half of the days recorded, expenditure is lower (multiplier 0.4), not higher. A manually set multiplier ≠ 1 is kept. An ordinary day now costs about 40 points for any profile, not 0.08 × absolute kcal, which pushed the bank of active and large people down to zero. The value and the number of measured days are written to the receipt (`run.usual_kcal`, `run.usual_kcal_days`); revision 5 does not have them, so its receipts do not change.
- **load #8. No kcal, no expenditure.** Unknown kcal are no longer replaced by the average expenditure of past days (the morning bank was understated by about 40 points). Today: expenditure 0, flag `activity_pending`. A past day without activity data (watch off, phone not synced) also spends 0, so after midnight it does not lower the carried-over bank. Such days do not count as a coverage gap (only a night is a gap). Missing hours and activity days can only leave the bank higher (`TestEnergyV6MissingHoursNeverLowerTheBank`, `TestEnergyV6MissingEarlierActivityNeverLowersBank`).
- **Morning capacity.** The step returns `components.morning_capacity`, the bank after the night and before the day's expenditure; NULL on a held night.
- **Rule 7: "stale" only by the tail.** The bank is hidden as `stale` only after 5 days in a row without data at the end of the window. Scattered gaps (watch off every other night) no longer hide a bank with a measured last night: a held night is not a substitution, and the bank's memory is about a day.

**Readiness of the day's data (new response field).** `energy_bank.availability` = `final` | `preliminary`, `availability_reason` = `night_pending` (no night yet: the last measured value is shown with its date `value_date`, as in revision 5) or `activity_pending` (the day's activity has not arrived yet: the remainder equals the morning capacity), `availability_label` is a quiet caption "предварительно" ("preliminary"). The fields are optional; clients that do not know them show what they did before. A verdict on a night that has arrived is final.

**Verdict, formula 2 (D-14, D-15)**: `energy_guidance_v2`, for revision 6.
- The morning advice is given by the morning capacity, not by the current remainder: formula 1 compared the current bank with a distribution of evening snapshots, so in the morning it was almost always "full resource", and in the evening "recover" on half of the days. The remainder during the day is progress, not a reason to change the advice.
- `push_hard` is not issued: sources do not support a high HRV of a single night (D-15), and the bank by itself does not justify it either. The top verdict is `moderate`. The low HRV gates (−1 / −0.5, one night, the night series) stay; the 7-day protocol is not carried over. Flag overrides and illness limits are as before.

**Bands, formula 2** (`energy_verdict_bands_v2`, `energy_calibrated_bands_v2`; receipts `energy_bands/2`).
- The sample is the morning capacities of past days (the assessed day itself is excluded; bands are computed by the date of the day shown, not by calendar "today", so with a late sync a day does not calibrate itself). The morning capacity of a snapshot does not depend on the hour of the snapshot, so real intraday and synthetic evening snapshots give the same value; the last snapshot of the day is taken. Held and substituted days are not included. For warm-up, revision 5 snapshots are accepted (bank + expenditure).
- The personal thresholds are p10 / p30 / p70 (were p20 / p50 / p80, which sent half of the days into recovery by construction). Protection against degeneracy: a distribution with `push − rest < 10` is not used in any mode, and the next mode or the default values apply.
- One scale with the display bands: by default 40 / 70 / 90 (below 40 "low", below 70 "medium"), instead of 15 / 41 / 55 of the evening scale. The percentiles stand until the test bench.

**Fallback bank (`energy_legacy`), formula 3** (`energy_legacy_v1_f3`; the inputs of formula 2; formulas 1 and 2 are reproduced by their own macros).
- Availability no longer requires 9 days of daily HRV, heart rate and sleep arrays (moved from stage 5): z is already nightly, and a missing z removes only its component. Positive readiness and a measured night of the wake date are required (the sleep array of formula 3 is aligned by date: an earlier night gives no fresh verdict).
- The verdict is by the morning capacity (readiness), not by "readiness − expenditure of an incomplete day"; `push_hard` and the `acwr_spike` reason (strain ≥ 80 meant 80 % of an ordinary day, not a spike) are removed. Strain, stress and remainder are as before, as the day's progress.

**The hourly heart rate estimate (4.D, stress §3.1)** no longer depends on the sampling rate. Before, an hour was the median of the minimums of 5-minute buckets, and a bucket's minimum falls as the number of points grows: with a recording once a minute it is lower than with one point every 5 minutes. Now the value of a minute is the median of its points, the value of a 5-minute bucket is the median of minutes, and the value of an hour is the median of buckets: a dense series of readings within one minute counts as one minute, not many points; the coverage rule (≥ 3 buckets) is as before, and a single spike does not shift the estimate. The change is the same in the live series, in the `hr_awake` baseline and in the batch writer (a point that falls into two windows is counted once). Test: the same hour at 1/min and 1/5 min gives estimates within 0.1 bpm, the previous one 1.25 bpm; a dense series in one minute of each bucket does not shift the estimate by more than 1 bpm (`TestHourEstimateSamplingRateIndependent`).

**Thinning (rule 7).** `TestEnergyV6ThinningRule7`: a stationary series with random removal of 30 % and 50 % of nights (with and without kcal), all weekends, every other night. Every morning with a measured night keeps the morning capacity and verdict of the full series and is not hidden as `stale`; a day without a night is `preliminary` / `night_pending` with a held value not below that of the full series. Not a single new alarm.

Versions and recompute:
- Energy `FormulaVersion` 5 → 6 (part of the cache maintenance identity: the synthetic EOD history is recomputed; observed intraday snapshots are not rewritten). Worker: `("energy_bank", 6)` in `SUPPORTED_FORMULAS`, `worker_energy_decisions` and the semantic reader take `/5` and `/6`.
- `energy_bands` 1 → 2, `energy_legacy` 2 → 3 (journals; the native catalog reproduces each formula with its own macro).
- `AuxiliaryCacheVersion` 5 → 6: the hour estimate changes the saved `sustained_hr_load`, stress flags and the receipts that depend on them.
- `SCHEMA_VERSION`, `SchemaContractVersion` do not change. HTTP contract: three optional `energy_bank` fields (additive). The worker must be rebuilt from the release image, otherwise `energy_bank/6` receipts are blocked as `unsupported_formula`.

Codex review (1 round, REVISE): fixed zero expenditure instead of substitution for all days without activity, the kcal median window, bands by the day's date, alignment of the fallback bank's night, the morning capacity in the historical snapshot, minute cells in the hour estimate. Round 2: the "preliminary" mode (20–29 days) takes the same percentiles without a floor at the default values (otherwise dropping one day out of 30 tightened the thresholds). Accepted minimum-n boundaries: fewer than 20 days gives the default thresholds; this is the cold-start boundary, not thinning of an ordinary history. CodeRabbit review: the kcal multiplier was moved to an order statistic of the window (see D-23), so that gaps do not increase expenditure for any number of days; the current projection of local Energy (`sleep_shadow.energy_current`) stores `components` with `morning_capacity`, and the formula 2 verdict on this path also judges by the morning capacity, not by the restored capacity with a negative bank. Not fixed here: the search for a held value is limited to 30 days, and the fallback display of a snapshot does not exclude held/stale rows; previous behavior, a separate item.

Deferred: the choice of percentiles and thresholds on the test bench (D-14, D-23: share of zeros, late kcal); `activity_vs_usual` "by this hour" and the workout context in illness (load #18, #20); removal of legacy strain/stress after checking v2 coverage (load #14–17); baseline freshness for Energy (`Usability()`); marking a verdict as stale after 3 days of holding (§5a item 2).

## Readiness, formula 7, and insight_day/8: one spread shared with the monitor, freshness of the night baseline

Stage 5 of the scientific audit (D-7, baselines F4/F15, rule 7). Formula 6 divided the night heart rate z by the baseline SD without a floor, while the monitor (insight_day/7) divided by the SD with a floor of 1 bpm. For a cohort with SD < 1 bpm the sign of z matched but the magnitude did not: readiness got an overstated |z|. The baseline also did not check freshness: after a break of about three weeks a night was compared with nights a month old.

What changed (readiness formula 7, `ScoreVersion` 7; insight_day/8):
- **One spread.** The readiness heart rate z = `(today − mean) / max(SD, 1 bpm)`, as in the monitor and the shared baseline (`health.BuildNightBaseline`). The HRV floor ln(1.05) was already shared before. Test: on a cohort with SD 0.2 bpm the readiness z and the monitor z match in sign and magnitude (`TestReadinessV7HeartRateFloorMatchesMonitor`).
- **Baseline freshness.** A channel (heart rate, HRV) is usable only if at least **3** of the baseline nights D-29..D-7 are dated D-20..D-7 (the last 14 dates of the baseline window; constant `health.NightBaselineFreshMinNights`). Why 3: the minimum of 7 nights over 23 dates already requires about 2 nights a week, that is, about 4 nights over 14 dates; k = 3 is below that, so a person who reaches the minimum evenly (watch off 3–5 nights a week) never ends up with a "stale" baseline. The rule fires when the baseline consists mostly of nights older than two weeks: a return after a break (§5a.6). Otherwise the reason is `stale`: the night value is shown with its date, there is no conclusion, and the component drops out of the score (`rhr_skip_reason` / `hrv_skip_reason` = `stale_baseline`, renormalized over the rest, without penalty or limit). Explanation: «обычный уровень собран по давним ночам; он обновится после нескольких новых ночей» ("the usual level was collected from old nights; it will update after a few new nights"); in the readiness breakdown such a baseline is shown as `insufficient_observations` without a center and spread (as in the monitor), and the heart rate z terms are taken from formula 7 (`rhr_z_today`, `rhr_z_trend`), so that the breakdown agrees with `rhr_z` and passes the check; the baseline spread in the breakdown has the same floor (heart rate 1 bpm, HRV the ms equivalent of ln 1.05 at the center), so a flat baseline is `valid`, not `zero_spread`.
- **Headline `headline_v3`** (formula 7 and the live headline): the same freshness rule for the night channels and a floor of 1 bpm for the night heart rate z. A channel (night or sleep) becomes a deviation candidate only if there is a D-1 value: `headline_v2` skipped the "against yesterday" jump check if there was no yesterday's value, and removing yesterday's night or sleep turned a rejected jump into `single_deviation` (rule 7, `TestHeadlineV3MissingYesterdayAddsNoDeviation`). On a stationary series the headline matches `headline_v2` (only the heart rate z changed in 2 of 18 reference cases, the keys are the same); after a break with a level shift `headline_v2` gave `stress` (and the limit 65), `headline_v3` does not. The HRV z floor in the headline (linear ms) did not change; a separate question.
- **"Stress" headline (stress §3.15, moved from the illness/stress PR).** `stress` in `headline_v3` requires at least one autonomic signal (night heart rate +5 bpm or HRV z ≤ −1); two "sleep" signs (sleep < 6.5 h and awake > 0.5 h) are no longer stress (with short sleep `sleep_debt` remains). Formula 7 removes the limit of 65 for the `stress` headline (the source did not have it; night heart rate and HRV are already in the score), and the Go consistency pass no longer limits either. The `sleep_debt` limit stayed. So that thinning does not add a limit (rule 7), a "stress + short sleep" day passes `sleep_debt` to the score (`readiness_headline_v6`): without night D there is no stress, `sleep_debt` remains, and the limit is the same (`TestReadinessV7StressWithSleepDebtThinning`). The caption («организм под нагрузкой», "the body is under load") did not change.
- **`value > 0` and dates.** A night with a value ≤ 0 is not a measurement on any channel (before, only HRV had this rule). The baseline is counted in dates: one night per date (in dbt `distinct on` by date, in `BuildNightBaseline` the first record of the date); warm-up, `n` and `fresh` are numbers of dates. On real data neither of the two conditions fires (night medians > 0, the series is unique by date); this is a safeguard.
- **Monitor (insight_day/8).** The producer puts into `inputs.night_baselines` the reason `health.NightBaseline.Usability()` (`stale` with a non-fresh baseline, without `center`) and the `fresh` field. dbt did not change: `worker_insight_decisions_v8` = the `/7` rules; a tile with `stale` is `insufficient` / `stale`, and the value and date are shown. Fixture `testdata/insight_night_baseline_v8.json` (new scenario `stale_after_break`); `insight_night_baseline_v7.json` is frozen for reproducing `/7`.
- **Thinning (rule 7, K1).** `TestReadinessV7ThinningNeverAddsCapsOrAlarms`: a stationary series, 80 random removals of 30 % and 50 % of nights, all weekends, every other night, a 21-day break, no night D. Not a single new limit or alarm, not a single new component; a channel is in the score if and only if the shared baseline is usable (taking freshness into account). The change of the score from renormalization is an accepted consequence of the gap (O9 = a).

Not moved (separately): illness and Energy read `Reason`/`ZToday` of the shared baseline without freshness; their results do not change in this PR; the switch to `Usability()` comes with their formula versions.

Versions and recompute:
- `ScoreVersion` 6 → 7: outdated scores are recomputed (a full readiness recompute is allowed by the owner, decision of 2026-12-09). `readiness/7` receipts (the formula 5 receipt form, the same integrity key) are computed by `hdbt_readiness_decisions` through `readiness_headline_v6` and `readiness_score_v7`; formulas 3–6 are reproduced by their own macros without changes (`readiness_score_v6`, `headline_v2` byte for byte as before). The semantic reader and `native_published_decisions` read `/7`.
- insight_day 7 → 8 (`WriteFormulaVersion` 8, `/1`–`/8` are read).
- `AuxiliaryCacheVersion` stays 4: `stress_flags`, `sustained_hr_load` and the other auxiliary caches do not read these changes; readiness scores are recomputed by the `ScoreVersion` change (part of the cache maintenance identity).
- `SCHEMA_VERSION`, `SchemaContractVersion` and the HTTP contract do not change. The worker must be rebuilt from the release image: without `readiness/7` and `insight_day/8` it blocks such receipts as `unsupported_formula`.

**Readiness history recompute: daily series are read once per range.** For each "hole" (a date without sleep and without a night that has a predecessor within 31 days), cache maintenance read the three daily series and the night series for 31 days again. Now the daily series are taken from the read of the whole range (`readinessHistoryInputsWithin`, trimmed to d-31..d), while the night series is still read for each hole exactly for d-31..d: `readiness_night_vitals_v1` limits the sleep stage rows by the first and last episode of the read itself (±1 day), so a wider read can capture a different waking interval and change the night's `points_version`, and with it the receipt. The inputs match the previous ones byte for byte (`TestReadinessHistoryGapInputsFromOneRead`). Measurement on a synthetic database (85 days, 25 holes): daily series 19 ms of 530 ms of hole reads, the whole `rebuildMaintenanceDependenciesRange` 0.87 s → 0.77 s. The main cost is the night read; to read nights once, the boundaries of `readiness_night_vitals_v1` would have to be made independent of the range (a separate change that changes receipts).
## Stage 5 of the scientific audit: illness (baselines by date, night series priority, freshness) and stress (formula 4)

The illness signal (`illness_signal`) is still turned off in production; the illness assessment is computed and goes into the readiness limits and into receipts, as before.

**Illness, `illness_channels_v2`** (replaces `illness_channels_v1` in the live path; v1 stays for its parity tests, saved receipts are not recomputed).
- The unit of a baseline is a date. Respiration and temperature: the baseline is the medians of separate local dates over the 30 days before the date (before, the median and MAD of separate points, that is, spread within a night rather than between days; `illness M1`, `stress §3.3, §3.13`). Warm-up, n and spread are counted in dates: a channel from 7 dates (D-7), temperature from 14, the daily fallback estimator from 14. Values ≤ 0 are not a measurement.
- Both estimators are median / (1.4826 · MAD) over dates (`illness M2`; the daily one used to be mean/SD from 7 days). z is divided by the prediction spread `sd · √(1 + π/2n) · n/(n − 0,8)`: the variance of the median and the small-sample MAD correction (Croux, Rousseeuw 1992). The night z of heart rate and HRV (the shared `BuildNightBaseline` baseline, unchanged) is divided by the same factor for n baseline nights. Without it, a baseline of fewer dates gives larger z on average, and thinning would add alarms (checked by simulation and a test).
- A zero MAD is no longer "no data": the spread floor by channel is respiration 0.5 /min, temperature 0.1 °C, SpO2 0.5 pp, sleep 0.25 h, heart rate 1 bpm, HRV 5 % of the median (relative; `baselines F5`). The values stand until the test bench.
- Freshness (`baselines F4`): a baseline is valid only if there are at least **k = 3** baseline dates in the 14 days before the date; otherwise the status is `stale` and there is no signal. Why 3: with a recording every other night, or with 2–4 nights a week missing, 14 days collect 5–7 dates, so ordinary users do not lose the channel; after a break of more than 14 days the old baseline does not judge the first days (§5a item 6), and one or two fresh dates do not yet make a baseline "current". For the night series the baseline is nights D-29..D-7, so for heart rate and HRV the window includes nights D-14..D-7 (8 possible). The constants are in one place, the macro's `params`.
- Priority of the comparable series (`illness_channels_v1.sql:45–54`): the channel (the night series for heart rate and HRV, the channel's date medians for respiration and temperature) is chosen if its status is `ok`; the daily estimator only when the channel is unusable and the daily one is usable. Before, with equal statuses the estimator with more points won.
- Methods in the evidence: `personal_baseline_date_mad`, `daily_median_mad[:suffix]`, `night_median_mad[:stale]`; they show the version in saved receipts.

**Load threshold for illness, `illness_hr_load_v2`** (`stress §3.14`). The "moderate" and "strong" thresholds are personal: max(q90; 1.5) and max(q95; 2.0) of the measured loads over the 60 dates **before the date of each row** (saved `sustained_hr_load`, without `stale_stress`/`data_accruing` and non-numeric days). The quantile is an estimate from order statistics (n+1)·q (Hyndman–Fan, type 6): its expected value does not depend on n, so thinning the history does not lower the threshold on average (with `percentile_cont`, type 7, a short history understated q95). The previous 1.5 / 2.0 became a floor: the threshold is never below the previous one. Fewer than 20 measured dates (the minimum at which (n+1)·0.95 ≤ n) means the load is `warmup` with no signal (a short history adds no signal, rule 7). Activity context: `high` if steps or calories are validly above 1.25 × baseline; `normal` only if both steps and calories are valid; otherwise `unknown` (a late calorie sync does not turn a day into a prodrome day). The activity baseline is the 28-day average over finite positive values only. If `energy.z_threshold` is not equal to the reference 0.5, the saved loads are not on the reference scale, and the channel is also in `warmup`. The same thresholds apply in the prodrome (`autonomic_days`) and in the signal document (`mild_threshold`/`strong_threshold`; a document without them is judged by 1.5 / 2.0, as before).

**Stress, formula 4: load per assessed hour** (`stress §3.5, §3.6`). `sustained_hr_load` = Σ(z − threshold) over hours with a finite z, divided by the number of such hours and multiplied by 15 (the default waking window 07:00–22:00): the average excess per hour on the scale of a 15-hour day. A longer or more densely covered day no longer gives a larger load with the same physiology; a missing hour neither lowers nor raises it. Test example: 12 z-hours over 8 hours and 9 z-hours over 6 hours are both 22.5.
- `stress_signals` receipts are written with `formula_version = 4`; the models `briefing_signals_v1`, `stress_hour_z_v1`, `today_metric_captures_v1` accept 1–4. Formulas 1–3 are reproduced without changes (the factor is exactly 1, the sum is the same); formula 4 is compared with REAL precision, like 2 and 3.
- The `acute_stress` and `sustained_load` flags, the 8 h coverage threshold and the multi-channel thresholds did not change.
- **Not done here:** an hour baseline by the same hour of the day. It changes `hrAwakeBaselineSQL` and the hour estimate in both writers (`sustained_hr_load.go` and the batch `sustained_hr_load_range_writer.go`), and these files are owned by unit 4.D (the sampling-rate-independent hour estimate); the hour-of-day baseline goes there in one recompute.

**"Stress" headline.** The caption of the limit 65 was renamed: «высокий стресс» ("high stress") → «организм под нагрузкой» ("body under load"; en "body under strain", sr "telo pod opterećenjem"), and likewise in the text of the Recovery status. The headline logic (two sleep signs without an autonomic signal, limit 65) is `headline_v2` inside readiness formula 6; changing it requires a new readiness formula and `ScoreVersion`, and it was done in the readiness formula 7 PR, not here.

Versions and recompute:
- `AuxiliaryCacheVersion` 4 → 5: saved `sustained_hr_load` and `stress_flags` are recomputed on the formula 4 scale, and the readiness history gets the illness assessment by v2. A full recompute is allowed (owner's decision of 2026-12-09).
- The worker's `SCHEMA_VERSION` and `SchemaContractVersion` do not change: no tables or columns were added. `ScoreVersion` does not change.
- The golden `illness_evidence_build.json.gz` was rebuilt (`UPDATE_ILLNESS_GOLDEN=1`). Status transitions over 1620 records: none became `ok` from another status; `ok → warmup` for respiration 27, for SpO2 189 (the daily estimator requires 14 dates), for sleep 381; temperature `missing → warmup` 324 (the baseline is now visible in dates); sleep `ok → missing` 180 (a night of zero duration is not a measurement).
- Rule 7 (test `TestIllnessV2ThinningNeverAddsAlarm`): on 150 days with 6 thinnings of 30–50 % of dates, the share of alarms (moderate/high) with thinning is not higher than on the full series; after a 14-day break all channels are `stale` and there is no alarm. On a single day a smaller baseline can shift z either way: this is estimation noise, not a systematic worsening; a strict "never" for any baseline is unattainable from data.
- Residual risks (Codex review): the load history is not marked with a formula version; the v5 cache recompute aligns its scale, and a change of `energy.z_threshold` before the days are rewritten can mix scales (the channel is then in `warmup` only while the threshold is not the reference one). A missing channel value in the signal document is still `value: 0` with status `missing`/`warmup` (as in v1; classification looks at the status); moving to `null` is a separate task.

## insight_day/7: the monitor's night heart rate and HRV are judged by the readiness night baseline

Stage 5 of the scientific audit (D-4, D-6, D-9). Before `/7` the monitor compared the night value of `resting_hr` and `hrv` with its own norm: the median and MAD·1.4826 of the receipt series over 30 days, HRV in linear ms. On a real profile the usual HRV range came out at about 20–75 ms: a clearly low night read as "usual", and the monitor disagreed with readiness.

From `/7` both tiles are judged by the same baseline as readiness:
- **One baseline.** The Go receipt producer (`CollectInsightDayInputs`) puts into `inputs.night_baselines.<key>.<tile date>` the result of `health.BuildNightBaseline` over the night series (`NightSeries.Baseline`): nights D-29..D-7 of the same cohort (source + epoch + method), at least 7, the readiness estimator of formula 5/6 (mean and SD (population)), spread floor 1 bpm and ln(1.05). Fields: `scale` (`ln` / `linear`), `estimator` (`mean_sd`), `n`, `center`, `spread` (full precision, `null` without a baseline), `cohort`, `reason` (`cohort_warming` / `no_observation`). Dates: the receipt day, D-1 and D-2 (findings judge yesterday; with a preliminary night the previous full day is judged). dbt does not recompute the baseline, so the monitor cannot diverge from readiness.
- **Scale.** HRV is judged in ln: the usual range is `center ± max(z·spread, ln(1 + min_delta / exp(center)))`, that is, `min_delta` (4 ms) is converted into a relative floor at the center of the baseline; `usual_low`, `usual_high` and `median` are returned in ms (`exp`), and clients do not change. Heart rate is linear: `center ± max(z·spread, 2)`. The policy `z` is as before (1.5); `insight_policy` and `policy_rev` did not change.
- **Zero spread** does not give `insufficient`: the spread floor comes from the readiness baseline.
- **Warm-up.** A baseline with a `reason` (`cohort_warming`) or without a block in the receipt (`few_samples`) gives `insufficient` with that reason, but the value is shown with its date.
- **Agreement with readiness.** The center is the same mean, so `above` always comes with readiness z > 0, and `below` with z < 0. Test: the fixture `experiments/dbt_metrics/testdata/insight_night_baseline_v7.json` is built by the Go test `internal/insight/night_baseline_test.go` (`BuildNightBaseline` baselines, readiness z, expected state) and checked by `test_insight_day.py` on the published dbt result.

Versions:
- The backend writes `insight_day/7` (`insight.WriteFormulaVersion = 7`) and reads `/1`–`/7`. Worker model `worker_insight_decisions_v7` (relation `hdbt_w_insight_v7`), an entry in `SUPPORTED_FORMULAS` and `INSIGHT_INTEGRITY` (the same `presentation` block). The published typical wake also reads `/7`.
- The change is only in `insight_monitor_v1` with `formula_version >= 7` for `resting_hr` and `hrv`; the other tiles and formulas 1–6 are reproduced without changes.
- `SCHEMA_VERSION`, `SchemaContractVersion`, the HTTP contract and `AuxiliaryCacheVersion` (4) do not change: the receipt hash covers the formula version and the new block, so today's `/7` receipt is created again and computed by the worker. The worker must be rebuilt from the release image: without `/7` it blocks such receipts as `unsupported_formula`.

## insight_day/6: a jump in night heart rate and HRV is no longer "implausible"

The monitor's `implausible` rule (`|v − median| > max_jump`, and yesterday not beyond the limit) was made for daily averages. Since insight_day/5 the `resting_hr` and `hrv` tiles are night values: the median over a whole night of quality-checked samples, not a single reading. The first night with a real rise (a real night with night heart rate up by +17 bpm together with raised respiration and temperature) is exactly the signal that must be shown, and formula 5 hid the tile (`insufficient` / `implausible`, no value). By the owner's rule "there is data, so we show it" this is wrong.

Versions:
- The backend writes `insight_day/6` (`insight.WriteFormulaVersion = 6`) and reads `/1`–`/6`. Worker model `worker_insight_decisions_v6` (relation `hdbt_w_insight_v6`), an entry in `SUPPORTED_FORMULAS` and `INSIGHT_INTEGRITY` (the same `presentation` block as for `/3`–`/5`). The published typical wake also reads `/6`.
- The only difference from `/5` in `insight_monitor_v1`: with `formula_version >= 6` the `implausible` rule does not apply to `resting_hr` and `hrv`; they get the ordinary `above` / `below` / `usual` state and show the value. Yesterday's tile is judged too, so a two-night rise gives a finding. `respiratory_rate`, `wrist_temp`, `spo2` and `sleep_duration` keep `max_jump`. Formulas 1–5 are reproduced without changes (receipts match byte for byte).
- `insight_policy` and `policy_rev` did not change, neither did `SCHEMA_VERSION` and `SchemaContractVersion`. The worker must be rebuilt from the release image: without `/6` it blocks such receipts as `unsupported_formula`.
- `AuxiliaryCacheVersion` stays 4: the receipt hash covers the formula version, so today's `/6` receipt is created again and computed by the worker; this formula does not read the aggregate caches.

## Stress flags, formula 3: `hrv_drop` threshold 2.0 (stage 4 of the scientific audit)

After stage 4, `hrv_drop` is a real z (minus the night HRV z, ln scale, median/MAD, shared baseline). With the old threshold of 1, `hrv_drop` fired on 16 % of dates and `recovery_debt` on 8.8 % (before stage 4, about 0.5 %). The threshold 2.0 gives `hrv_drop` 3.8 % and `recovery_debt` 2.5 % (test bench on a local copy of admin, the rule set in advance).

The threshold 2.0 is applied to all `hrv_drop` members in `briefing_stress_signals`: `illness_signature` (`temp>1 and resp>1 and hrv_drop>2`), `recovery_debt` (`hrv_drop>2 and rhr>0.5`) and symmetrically `parasympathetic_rebound` (`hrv_drop<-2`). The `rhr` (0.5), temperature, respiration and `day_hr` thresholds did not change: `rhr` calibration is stage 5.

Versions:
- `stress_signals` receipts are written with `formula_version = 3`. Receipts 1 and 2 remain readable and are reproduced with the old threshold of 1.0 (the macro takes the threshold as the `hrv_drop_threshold` parameter; `briefing_signals_v1` chooses it by the receipt version). The version 3 load is compared with REAL precision, as for version 2.
- `AuxiliaryCacheVersion` stays 4: version 4 is not released yet (in `main` it is 3) and already recomputes `stress_flags` for stage 4.A, so a separate version is not needed.
- The golden `illness_evidence_build.json.gz` was rebuilt (`UPDATE_ILLNESS_GOLDEN=1`): of 1620 records only `HRV.ZScore` changed (756 records, ln scale); the flags in the records are set in advance and did not change.

## A morning night before noon counts as preliminary, not "no data" (no version change)

The sleep duration comparison (`sleep_duration_comparison_fields`, used by the insight_day sleep verdict and tile and by the sleep screen) used to require `capture_completeness = 'complete'` for a preliminary night too. The app marks a night complete only after the "noon to noon" window closes, so until noon the verdict said «данных сна за ночь нет» ("no sleep data for the night") every day, although readiness formula 5 already counted the same night (`readiness_night_vitals_v1`: partial + plausible = eligible, provisional). Now there is one rule: a preliminary plausible night counts with `partial` too; a final one must still be `complete` and `eligible`. insight_day receipts change by themselves (a different list of nights), and no separate version is needed.

The monitor's night metrics (respiratory rate, SpO2, wrist temperature in `insight_night_series.go`) follow the same preliminary night rule. The morning (observed) queries accept `capture_completeness in ('complete','partial')` and `duration_assessment = 'plausible'`; queries for finalized nights (`claim_eligibility = 'eligible'`) did not change. If a partial night has no saved episodes, the main episode is built as in `readiness_night_vitals_v1`: the sleep stage intervals of the night's source inside the covered interval, a gap of more than 30 minutes splits sessions, and the longest is taken; when the complete night and its episodes arrive, the saved episode wins. Wrist temperature is read over the covered interval for a partial night too. Daytime points outside the session are not included. The insight_day receipt version does not change: the input points change, and so does the hash.

Monitor: while the result for a fresh receipt is being computed and there is no delivered revision, the last published revision of the same day and policy is shown (`revision.source = "published"`). It is for display only: it is not delivered to a report and does not count as fresh.

## The `suspect` mark: median and MAD on the logarithm instead of mean and 3σ (fix of stage 3; no version change)

The stage 3 rule marked ordinary readings over the whole history: 5–6 % of HRV points, about 5 % of resting heart rate, about 1 % of SpO2 and 1.6 % of respiratory rate. The cause is the statistic itself, not the makeup of the baseline (the baseline already consisted of separate points of the same source). HRV is skewed to the right and higher at night, so the mean + 3σ lies around the 99th percentile of points, and the upper tail of ordinary nights goes beyond it. Marked points drop out of the baselines of following dates, the tail is cut off, SD narrows, and with an in-order recompute there are more and more marks. For rare metrics (resting heart rate, one value a day) and integer ones (SpO2), SD is narrow and 3σ is a few beats or percentage points.

The new rule in `suspectPointsSQL` (one for the night pass, ingestion and `cmd/suspect_reeval`):

`|ln(qty) − median| / max(1.4826 · MAD, metric floor) > 5` (`SuspectSigma = 5`),

where the median and MAD (the median of absolute deviations from the median) are computed over `ln(qty)` of the separate baseline points. The baseline is as before: `quality='ok'` points of the same metric and the same source (a NULL source is a separate baseline) over the 30 local dates before the point's date, at least 7 different dates with a positive count, dates ascending; only finite `qty > 0` are taken into account. The logarithm makes the HRV distribution symmetric, and the floor turns into a relative spread: a point is marked only if it is `exp(5 · floor)` times above the median or that many times below. The floor (`suspectScaleFloor`, in ln units) is chosen so that clinically significant real readings are not hidden:

| metric | floor | boundary at a typical median |
|---|---|---|
| HRV | 0.05 | ×/÷ 1.28 (the real HRV spread is wider, the floor hardly acts) |
| resting heart rate | 0.08 | ×/÷ 1.49: with median 55 and a narrow baseline, 82 stays `ok`, 83 is marked |
| SpO2 | 0.05 | ×/÷ 1.28: with a narrow baseline with median 97 %, the boundary is 75.5 %: 75 % is marked, 76 % stays `ok` |
| respiratory rate | 0.08 | ×/÷ 1.49: with median 15/min, 22 stays `ok`, 23 is marked |

`wrist_temperature` is no longer checked (like `body_mass` and `vo2_max`): it is an interval scale, the logarithm of a ratio is meaningless on it, and a night with fever is exactly the reading a relative rule would hide, while a weekly temperature shift is needed for a warning. The review returns its previous `suspect` marks to `ok`; the hard limits of impossible values remain.

Splitting by time of day was checked and is not needed: after the logarithm and median/MAD it hardly changes HRV, and for resting heart rate it adds false marks.

Evaluation on the owner's full history (recompute of all dates in order, like `cmd/suspect_reeval`): marked points HRV 5.9 % → 0.01 %, resting heart rate 4.7 % → 0.01 %, SpO2 1.1 % → 0, respiratory rate 1.6 % → 0.2 %. The remaining marks are values far beyond the usual for that source. The offline evaluator and SQL gave identical sets of marks; in the repository `TestSuspectRuleMatchesGoTwin` (SQL against the Go twin) keeps them in agreement, `TestSuspectBaselineEdgeCasesNonPositiveDatesAndNullSource` covers the baseline edges, and `TestSuspectRobustRuleOrdinaryVersusArtefacts` the ordinary readings and artifacts.

Limitation. Marked points are still not part of the baselines of following dates. The median and MAD hardly shift from single outliers, so there is no cascade on ordinary data. But if the level changed at once by more than the boundary (for example, resting heart rate from 60 to 95 several days in a row), the new values will be marked while at least 7 old dates remain in the baseline, that is, up to ~24 days. The floor is chosen so that ordinary changes during illness do not fall under this.

Before the recompute `cmd/suspect_reeval` runs `ANALYZE` on its temporary table: without statistics the planner chooses nested loops, and one date can take seconds.

Not changed: the 7-day window, the 30 baseline dates, ≥ 7 dates, the order and convergence of night runs, the check at ingestion only adds marks, `ScoreVersion`, dbt formula versions, `SCHEMA_VERSION`. Existing marks are reviewed by the new rule by `cmd/suspect_reeval` (a separate "yes" from the owner); without it the night pass recomputes only the last 7 days.

## The `suspect` mark: baseline without its own date, per source, reproducible order (stage 3, D-4; no version change)

`suspectPointsSQL` (`internal/storage/quality_audit.go`) is one check for the night pass, the check at ingestion and the review. A metric point gets `suspect` if it is more than 3σ away from its baseline (the threshold and statistic were replaced by median/MAD on the logarithm, see the section above). The baseline is now `quality='ok'` points with a count (`qty IS NOT NULL`) of the same metric and **the same source** over the 30 local dates **before the point's date**. The point itself and its neighbors of the same date are not in the baseline, so a pair of outliers of one night no longer widens its own SD, and the ring's readings are not compared with the watch. The baseline needs at least 7 different dates and SD > 0 (`SuspectMinBaselineDates`): a new device is not judged by its first two or three values. Before, the baseline was shared by all sources, included the 7 days under check and was counted from `NOW()`.

Order. The night pass for the nominal date R (`MarkSuspectPointsAsOf`) recomputes the whole window R−7 … R again: `suspect` marks in the window are returned to `ok`, then dates are checked in ascending order, so a point can move both to `suspect` and back to `ok` (`impossible` is not touched). A date's verdict depends only on its points and the state of earlier dates, so consecutive night runs give exactly the same as one `ReplaySuspectPoints` run over the same range, including when data arrives late within the window of the next run (tests `TestSuspectSequentialNightlyRunsEqualReplay`, `TestSuspectNightlySweepConvergesAfterLateArrival`). Corrections that arrive after the 7-day window require `cmd/suspect_reeval`. The check at ingestion only adds marks; the next night pass reviews later dates. The next run is computed as 03:00 local time of the next calendar day, not +24 h (`nextQualityScanRun`, a test on both DST changes for Europe/Belgrade).

`body_mass` and `vo2_max` are no longer checked (audit summary, `verification-code.md`, «Пропущенное» ("Missed"), item 4): weight is a few measurements a week with a small 30-day SD, so a real quick change or a different scale looks like > 3σ; VO2 max is a rare device estimate that jumps when the algorithm or device changes. For both, the hard limits of impossible values remain. This is the most cautious option; the rule awaits the owner's confirmation.

The review of existing marks is a data migration, a separate "yes" (plan §8): `cmd/suspect_reeval` by default only shows what would change; the dry run computes the plan without locks. `--apply` and `--revert` hold the journal's advisory lock for the whole command (a second command on the same journal is refused right away). `--apply --journal-table T` reserves a unique run id in `T_runs` (status `applying` → `applied`) and goes by calendar months: in each transaction it takes the cache journal lock, computes the month's verdicts again on committed data (the month and the 30 days before it) and writes a change only if the point has the same mark, `qty` and `health_record_id` as in the calculation snapshot; counters get into the report after the month is committed; keys, count and receipt are written to `T`, dates are marked dirty, and the metric's cache for these dates (hourly, minute, `daily_scores` columns) is cleared the same way as after the night pass. `--revert <run-id>` (an unknown id is an error; an interrupted run in status `applying` is rolled back) returns the mark only to points that have not changed since; the others are shown as a conflict or deleted and stay in the journal. Without running the command the history does not change.

What did not change: mean/SD (the switch to median/MAD and dropping the exclusion of unusual points from reads are the rest of D-4, stage 5), the 3σ threshold, the 7-day window, `ScoreVersion`, dbt formula versions, `SCHEMA_VERSION` and the dbt worker. New marks from tomorrow's pass are set by the new rule; there will be fewer marks where there are several sources and more where outliers came in pairs within one night.

## Lower night bound of 3.0 h instead of 3 h and 3.95 h (recovery_stability formula 3 → 4)

One bound of a plausible night, `internal/sleepbounds.PlausibleMinHours = 3.0` (Go) and the macro `sleep_plausible_min_hours()` (dbt, `macros/sleep_plausible_min_hours.sql`, substituted into Go through `macroBody`). Four places use it: `completed_night_duration_assessment_v1` (a night is "plausible" at 3.0–14 h), `PlausibleNightDuration` in `completed_night_sleep.go`, `sleep_balance_period_v1` (an outlier with a sum < 3.0 h) and `recovery_sleep_assessment_v1` together with `sleepTotalMinHours` in `recovery_stability.go` (before, 3.95 h).

What changes in numbers: nights of 3.0–3.95 h now go into recovery (`eligible = true`, efficiency `total/(total+awake)`), and in the sleep balance nights of 3.0–3.95 h are no longer marked as outliers. Nights under 3.0 h are still not counted. The upper bound of 14 h did not change. Rationale: a 3–3.95 h night is a real short night, and excluding it from recovery would hide the hardest nights.

The formula version `recoveryStabilityFormulaVersion` was raised 3 → 4: the outcome changes for some nights. The chip's internal weekly debt (`chip_recovery_sleep_v1`) uses the same 3.0 h bound. `SCHEMA_VERSION` did not change. The history is recomputed.

Tests: `TestComputeSleepEfficiency_SleepTotalOutOfRange`, `TestComputeSleepEfficiency_BorderlineMinimumTolerance`, `TestComputeSleepCaptureConfidence_PartialShortCapture` were moved to the 3.0 h bound; `TestRecoverySleepAssessmentSQLMatchesGoOracle` was extended with nights of 3.5 h (eligible) and 2.9 h (not eligible).

## Sleep balance over measured nights, default goal 7 h (sleep balance formula 2, recovery_stability feature_version 4)

Sleep balance (`sleep_balance_period_v2`, `sleep_balance_window_v2`, journal `sleep_balance` formula 2). The goal is the user's manual goal in effect on the date, otherwise 7 h (was 8 h). A new field `goal_source`: `manual`, `default` or `mixed`. The balance adds up only periods with full coverage. A missing or partial period adds nothing: it does not count as debt and is not filled with an average. A period with full coverage but without sleep episodes is also not measured (reason `episodes_missing`) and never becomes a 0 h night. The balance is returned with 6 or more measured periods out of 14:

- `state = complete` with 14 of 14;
- `state = partial` with 6–13, confidence `low`;
- `state = incomplete` with < 6, balance `null`.

New optional response fields: `goal_source`, `measured_periods`, `required_periods` (and `goal_source` of a period). The web sleep page writes «по N ночам из 14» ("over N of 14 nights") and «цель 7 ч по умолчанию» ("default goal 7 h") if there is no manual goal. Snapshots are recomputed at the next reconcile. A snapshot written by a previous algorithm version (`algorithm_version` not `sleep-duration-balance-v2`) does not return `measured_periods` and `required_periods` until the recompute, so as not to show "0 of 14". At server start, after the tenant cache update, each snapshot of an old algorithm version is recomputed once (`ReconcileStaleSleepDurationBalances`, one date at a time in its own short transaction; a date's error is logged and does not interrupt the others, and that date is retried at the next start). No new dates are created; when there are no outdated snapshots, the start writes nothing. In the log: `sleep balance reconcile: stale=N reconciled=M failed=K`.

The `sleep_debt_7d_hours` chip (`chip_recovery_sleep_v1`, recovery_stability `feature_version` 3 → 4) now equals Σ(goal − hours) over nights with a known duration of 3.0–14 h, including nights without stages. The goal is the manual one or 7 h. If there are fewer than 3 of 7 known nights, the chip is NULL. Before, the formula `52.5 − sum` turned every missing night into 7.5 h of lack of sleep. The version change recomputes the historical recovery_stability `feature_snapshots`.

Rationale: a user who sometimes takes the watch off at night must not get sleep debt for nights without a record (audit plan, §1 rule 7, §5a).

## Sleep quality: duration against need, unknown awake time stays unknown (visible change)

`semantic_sleep_quality` and the Go side (`aligned_daily.go`, `briefing_metric_trends.go`):

- the duration factor equals `min(1, total / need)`, where `need` is the manual goal on the date or 7 h (was a fixed 8 h);
- awake time that is not recorded and does not follow from the stages stays NULL (`awake_basis = 'not_observed'`). If there is no `sleep_awake` row but deep + rem + core agree with the night total within 2 %, it is a recorded zero (`awake_basis = 'structural_zero'`, awake = 0): the hourly cache drops `sleep_awake` rows with a zero quantity, so an explicitly recorded 0 reaches the reader as "no row". This is the same 2 % rule as in `recovery_sleep_assessment_v1` (`ok_awake_structural_zero`); in real data about 69 historical nights would otherwise lose the sleep quality score and Energy efficiency. A recorded 0 stays zero. Without recorded awake time and without such an explanation by stages, continuity is unknown, and, as for any incomplete night, no quality score is given. The note `sleepscore.note_awake_missing` appears in the explanation. The Go side (`aligned_daily.go`, `StructuralZeroAwake`, the published sleep block in `shadowSleepEvidence`) applies the same rule.

## EnergyBank formula 5: no sleep substitution, need instead of 8 h (visible change)

`semantic_energy_bank_v3` (formula revision 5), `energy_bank_sql.go` (column `sleep_need` by day), `energy_config.go` (`FormulaVersion = 5`), `native_published_decisions.sql`, the worker (`("energy_bank", 5)`).

- Duration is computed as `min(1, sleep_total / need)`; `need` is the manual goal on the date, otherwise 7 h (was 8 h).
- If there is no awake row but deep + rem + core agree with `sleep_total` within 2 %, it is a structural zero, as in revision 4 (the hourly cache drops zero `sleep_awake` rows): the efficiency factor equals 1, and there is no flag. If the stages do not agree with the total, awake time is unknown: the efficiency factor drops out, the other factors stay, nothing is substituted, flag `efficiency_unknown`.
- A night without stages (only the total is known) uses only the duration factor (`sleep_input_status = 'duration_only'`, flag `duration_only`, text `energy.flag_duration_only`). Such a day is a real input and stays in the verdict threshold sample.
- A night with `sleep_total` outside the range 3.0–14 h (for example, 1.25 h with a partial record) counts as a night without usable sleep data: the bank is held, and the day gets the flag `missing_sleep_input`. The bounds are the same as in `completed_night_duration_assessment_v1`.
- A night without usable sleep data is no longer filled with a 7-day average or median and does not count as a night of zero quality. The step holds the bank (no recovery, expenditure is not applied), and the day gets the flag `missing_sleep_input`. The briefing returns an optional field `energy_bank.value_date` with the date of the last real value, and the web labels the reserve with that date («Energy reserve · 6 дек», "6 Dec"). The number, capacity, expenditure, recovery and verdict in such a briefing and in the explanation are taken from the published final snapshot of that date (`ApplyHeldEnergyValue`), not from the bank of the held day, which is recomputed by a rolling window from 50.
- A new components field `sleep_input_status`: `complete`, `efficiency_unknown`, `duration_only` or `missing`. The `EnergyComponents` decoder accepts old and new snapshots.
- Verdict thresholds (`energy_verdict_bands_v1`) accept v5 snapshots together with v4 and v3. Days with `missing_sleep_input` are excluded from the threshold sample, as `imputed_sleep` was before.

Known limitation: holding skips that day's expenditure. This comes back for review in stage 6 of the audit plan. The goldens were regenerated (`UPDATE_ENERGY_GOLDEN`). The history is recomputed by a full recompute.

## MCP compare_periods: "no data" instead of zero (mcp_period_compare_v2)

If period A, B or both have no data, the period gets `status: "no_data"`, and `value`, `min`, `max` and `avg_per_day_with_data` are `null` (was 0). `change_pct` is not computed from "no data": it is `null`, with the reason in a new field `change_reason`. A measured zero stays zero. Coverage is added for each period: `days_with_data`, `days_in_period`, `coverage` and `avg_per_day_with_data` (per day with data, not per calendar day). `TestMCPPeriodCompare*` and `period_compare_test.go` cover empty and partial periods.

## Dashboard cards show the latest value with its date (visible change)

Every dashboard card without a value for the dashboard day now shows its latest earlier non-zero value (among the 31 latest earlier days that have at least one non-zero hourly row, the newest whose source-resolved daily value is non-zero; days with only zero rows do not count toward the 31), with the date that value belongs to (`CardData.date`). Before, only resting heart rate and wrist temperature carried, and only from the previous day; every other card without a value today was hidden, and a measured zero of heart rate, energy, sleep and similar cards was hidden too. The carried value uses the same aggregation as today's value (source priority for sums, sample-weighted average for averages, physical step hours for steps). A measured zero still counts as today's value only for steps. A card with no history at all is still hidden. `prev` stays the previous day's value. The unit label comes from the day the value belongs to.

The rule is `dashboard_card_carry_v1`; the candidate days per card are found in `dashboardCacheQuery`. `TestDashboardCardCarryFollowsLatestValueRule` checks the macro against the rule, and `TestGetDashboardServesOnlyAnAtomicallyCompletedSnapshot` checks a five-day-old carry end to end. The response shape is unchanged. The evening report (published to the in-app inbox and APNs) and the MCP `get_dashboard` tool read these cards: in the evening activity block a carried card names its own date, so an older value is never presented as today's.

## Briefing callers read the dbt macros (no formula change)

The dashboard briefing and the local sleep-shadow readiness now take four results from dbt macros instead of Go functions: the readiness evidence classification (`readiness_evidence_v1`), the headline (`headline_v1`), the day's action with its caps (`today_guidance_v1`) and the sleep-disruption evidence of a published sleep night (the `sleep` key of `illness_channels_v1`). Each macro was compared with the Go function it replaced on PostgreSQL before the switch. The headline's Go evaluator is deleted; its results are pinned in `experiments/dbt_metrics/fixtures/golden/headline_cases.json.gz` and `headline_health_cases.json` and checked by `TestHeadlineMacroMatchesGolden`, `TestHeadlineMacroMatchesGoldenHealthFixtures` and `TestLiveBriefingServesMacroHeadlineAndGuidance`. The Energy bank, verdict and daily-fallback twins (`DrainV2`, `AsymptoticCapacity`, `ChooseVerdictV2`, `ApplyStressFlagVerdictOverride`, `computeLegacyEnergyBank`) are deleted the same way (`energy_bank_cases`, `energy_verdict_cases`, `energy_legacy_cases` fixtures; `energy_golden_test.go`, `energy_legacy_golden_test.go`). The other twins named above (`readiness_evidence_sql_test.go`, `today_guidance_sql_test.go`, `TestIllnessEvidenceBuildMatchesReference`, `TestShadowSleepEvidenceMatchesGoComponents`) remain test oracles.

Two label-level differences, no number changes:

- The `method` of the sleep-disruption signal of a published night is `daily_scores_mean_std:local_shadow_sleep` (it was `local_shadow_sleep`).
- A failed illness evidence evaluation is now an error returned through the briefing and the shadow readiness. Before, an internal `evidence_unavailable` stress flag carried the failure to the classifier.

## Briefing sections read the dbt macros (no number changes)

The status, the per-line notes and trends and the summary of the sleep, recovery, activity and cardio sections now come from `briefing_sections` (extended with the sleep nights and HRV/RHR inputs) and the new `briefing_section_notes_v1`. Go only picks the inputs and localizes the text. Both sections also return their scored steps, served as `explanation_key` and `steps` on the briefing section (additive fields) and explained by `GET /api/explanations/section_sleep` and `section_recovery`. When a metric has no value for the day, the line shows the latest value with its date, never 0 or an average. `TestBriefingSectionsMacroMatchesGoScorers` compares the macros with the former Go scorers on PostgreSQL; the scorers remain only as test oracles and for the pure `ComputeBriefing*` family that B7 removes. The readiness caps (R2) are still in Go.

## MCP analytics computed in dbt (one intentional change: find_anomalies with SD = 0)

The MCP tools `compare_periods`, `find_anomalies`, `get_weekly_summary` and `get_personal_records` now take their arithmetic from dbt macros (`mcp_period_compare_v1`, `mcp_metric_anomalies_v1`, `mcp_weekly_summary_v1`, `mcp_personal_records_v1`). The daily points, the SUM or AVG choice per metric, the ISO-week grouping, the rounding to two places and the tie rules are the same as before, and the responses are byte-identical in the parity fixtures. `TestMCPPeriodCompareMatchesGoOracle`, `TestMCPMetricAnomaliesMatchesGoOracle`, `TestMCPWeeklySummaryMatchesGoOracle` and `TestMCPPersonalRecordMatchesGoOracle` compare them with the former Go arithmetic.

The one change: when every point in the window has the same value, the population SD is 0 and `find_anomalies` now returns an empty `anomalies` list. Before, each z-score was 0/0 or x/0 (NaN or Inf). Points that differed from the mean only by floating-point noise could be reported as infinite-z anomalies, and an infinite z-score cannot be encoded as JSON, so the response was an error. `mean` and `stddev` are reported as before (`stddev` is 0). `TestMCPMetricAnomaliesZeroSDHasNoAnomalies` covers this case.

## Readiness band emoji follows the band (visible change)

The readiness band (`optimal` at 80 and above, `fair` at 50 and above, otherwise `low`) is defined once in `experiments/dbt_metrics/macros/readiness_band_v1.sql`. `readiness_score_v1` uses that macro for its `band` column. The Go `health.ReadinessBand` mapping stays identical to it; `TestReadinessBandMacroMatchesGoForEveryScore` compares every integer 0..100 against the macro on PostgreSQL. The band thresholds and the scores themselves do not change.

Before, the Telegram and report readiness emoji in `internal/notify/report.go` used their own cut-offs (60 and 75), which disagreed with the band. Now the emoji is taken from the band. Only the displayed emoji changes:

| Readiness score | Band | Emoji before | Emoji after |
| --- | --- | --- | --- |
| 0-49 | low | red | red |
| 50-59 | fair | red | yellow |
| 60-74 | fair | yellow | yellow |
| 75-79 | fair | green | yellow |
| 80-100 | optimal | green | green |

`TestReadinessEmojiFollowsBand` pins the mapping at the boundaries.

## Briefing alerts and legacy insights move to dbt (D2; new insight policy revision, no schema bump)

`internal/health/insights.go` and `alerts.go` are deleted. `insight_day` computes the two alerts that survive as findings, with the same rule as before: the new finding keys `respiratory_rate_week_shift` and `wrist_temp_week_shift` (kind `multiday`, model `insight_candidates_v1`, policy block `insight_policy.week_shift`). The mean of the last 7 days differs from the mean of the 23 days before it by more than 2 population standard deviations of those 23 days (either direction); it needs 4 days with a value in the week, 2 in the baseline and 9 in total; values at or below 0 are missing; a flat baseline (SD 0) stays silent. Editing `insight_policy` changes `policy_rev`, so this is a new policy revision: the backend and the dbt workers must be deployed together (a receipt of another revision waits for its own worker). `SchemaContractVersion` and the formula versions (`insight_day/1`, `/2`) do not change.

`BriefingResponse.Alerts` is filled from the day's insight_day view (briefing endpoint, morning and evening reports, MCP `get_health_briefing`); `GetHealthBriefing` leaves it empty. `correlation` and `insights` stay in the response as `null` (retired; released clients decode them as optional).

Parity: `internal/health/week_shift_oracle_test.go` keeps the old Go rule as the oracle and writes 42 scenarios to `experiments/dbt_metrics/fixtures/week_shift_oracle.json` (both thresholds at 1.98 and 2.02 SD in both directions, today and the day before missing, coverage edges 3/4 recent days, 1/2 baseline days and 8/9 total days, flat baseline, stale data ten days old, non-positive values, sparse baseline, data older than 30 days). `scripts/test_insight_day.py` replays every scenario through the real dbt models and requires the finding exactly when the oracle fires, in the oracle's direction.

Visible changes:
- **Data source.** Breathing is now the overnight mean of the main-sleep window and wrist temperature the night's sleeping sample (as the other insight_day tiles), not the daily value of the aggregate cache. The window is anchored at the receipt day (today) instead of the last date with data.
- **Texts.** The alert texts are kept in en/ru/sr, minus the advice clause ("rest if something is off"): findings never carry advice. A repeat and a chronic line show the same full text.
- **Ranking.** The finding competes with the other cards (limit 2) and, as the top card, can be the verdict's reason (`verdict.reason.<key>`, new short texts) and action `easy_day`. Before, alerts never touched the verdict. It also appears in the morning report as a new finding, and with a revision that is not yet published (or a fallback) the alerts list is empty.
- **Removed.** The HRV variability alert (CV over 15 %) and the legacy briefing insights (steps, HRV after active days, sleep on active days, overtraining) and the evening "Observations" block are gone (decision D2); the `correlation` chart data is no longer computed. In the evening report an alert is no longer repeated as a "new finding" (it is listed once, in the alerts section).

## insight_day/2: sleep need and typical wake time in dbt (V30-2, no contract bump)

The backend writes `insight_day/2` receipts. Go no longer calculates the sleep need or the typical wake time; the receipt carries their raw inputs and dbt calculates them (macros `insight_sleep_need_v1` and `insight_typical_wake_v1`, model `worker_insight_decisions_v2`). `SchemaContractVersion` stays 30; the `/1` model and reader stay in place.

- **Sleep need.** The goal (`sleep_goal_h`, a setting) wins. Otherwise the median of at least 7 nights that are `available` and `final`, in the cohort of the anchor night (source, epoch, algorithm), within D-30..D-1. The anchor is the night of day D, else the latest night, even with status `insufficient_history`. An even count gives the mean of the two middle values; the result is rounded to 3 decimals as `insight.Round3` did. Output: `sleep_need {hours, basis goal|usual|none, n, window}`. It stays the median (decision D4), not the mean of `sleep_duration_reference_v1`.
- **Typical wake time.** At least 7 local wake minutes (`wake_times`, last 14 days before D); the median, and for an even count the upper middle value, as `typicalDerivedWakeMinutes` does. Output: `typical_wake_min`.
- **Behaviour change (D8).** The bedtime used to be computed in Go from receipt fields before the result existed. Now `SleepNeedH` and `TypicalWakeMin` that the presenter reads are filled only from the published result (a `/1` result keeps feeding them from its evening block). Until the result is published (seconds to minutes after capture, or with capture off) there is no bedtime line. `internal/insight/present.go` is unchanged.
- **Parity.** `internal/storage/insight_sleep_need_parity_test.go` keeps the Go implementation as the oracle and compares it with the macros on fixtures (source change on day D, 6 and 7 usable nights, goal priority, even counts, upper-middle wake time, window edges, DST, random cases) and compares the rendered night hint. `experiments/dbt_metrics/scripts/test_insight_day.py` replays every `/1` case as a `/2` receipt and requires the `/1` result plus the two new fields.
- **Rollback.** Release V30-1 (writes `/1`, reads both versions).

## insight_day/4: partial day for resting heart rate and HRV, favorable tile colour (no contract bump)

Apple Health refines the day's resting heart rate and HRV during the day (2026-12-08: 53 in the morning, 57 at 17:05, final daily values usually 64-68), and a receipt is always captured on its own day. The backend writes `insight_day/4` receipts (same inputs as `/3`; the hash covers the version); `worker_insight_decisions_v4` gives the `/3` result except for the partial day:

- A tile of a key with `partial_today` in `insight_policy.monitor` (`resting_hr`, `hrv`) whose value is the receipt day's own has state `partial` (`state_reason` `partial_day`): the value is shown (never "—"), with the usual range when one exists, label "partial day so far" / «за неполный день» / "za nepotpun dan" (`monitor.state.partial`), no verdict, not adverse, not favorable. For the domain state it is neither a deviation nor insufficient. Without a value today the tile shows the latest earlier value with its day, as before.
- Findings never read a partial value. `insight_monitor_v1` adds, for those keys, judged rows of the last complete day (tile day minus one); `insight_candidates_v1` reads only judged rows, so a single-metric signal, recovery strain and the illness rule use yesterday and the day before. The trend finding leaves the receipt day's value of those keys out of its series. Other keys and complete days are unchanged; `/1` to `/3` results are byte for byte the same (`test_insight_day.py` replays them).
- The verdict's `pulse` check (any resting heart rate or HRV today, else `stale_watch`) is about data presence and still counts a partial value.

Tile colour (presentation, all versions): `InsightMonitorTile.favorable` (optional) is true for a deviation in the metric's good direction (`good` in `insight_policy.monitor`, from the catalog `good_direction`: resting heart rate below, HRV and SpO₂ above); breathing, wrist temperature and sleep (target band) never get it. The web tile is green for favorable and warn for adverse; usual, insufficient and partial stay neutral. The resting heart rate and HRV explanation of the current day (`explain.PresentVitalPartialDay`) shows the value without the usual-level sentence and the comparison; the readiness contribution block is unchanged.

`SchemaContractVersion` and `SCHEMA_VERSION` stay 30. The worker supports `/1` to `/4`; the backend reads all four and writes `/4`. The policy revision changes (`good`, `partial_today` in the monitor policy), so the backend and the five tenant dbt workers are deployed together; rollback follows the `/3` steps below with `/3` in place of `/2`.

## insight_day/3: verdict rules decided by dbt (V30b, no contract bump)

The backend writes `insight_day/3` receipts (same inputs as `/2`; the hash covers the version). The result is the `/2` result plus a `presentation` block, computed by the macro `insight_presentation_v1` in model `worker_insight_decisions_v3` from `insight_policy.presentation` of `metric_presentation.yml`. `SchemaContractVersion` and `SCHEMA_VERSION` stay 30. The worker supports `/1`, `/2` and `/3`; the backend reads all three. The policy revision changes with the new `presentation` block, like any policy change (receipts and delivered stand-ins of the old revision are not mixed with the new one).

`internal/insight/present.go` only formats what the result says. What moved, and what stays request-time:

| Decision | Owner now |
| --- | --- |
| Preliminary cap push_hard -> moderate, its action, the modes a preliminary verdict may speak for | dbt: `presentation.preliminary {mode, action_id}`; the rule table is `preliminary.cap_modes` / `modes` of the policy |
| Bedtime and "bedtime is past" | dbt: `presentation.night {bedtime_min, past_from_min}` (0 when the bedtime is before midnight); Go compares the clock with `past_from_min` |
| Day part boundaries 12 / 19 | dbt publishes `presentation.day_parts {morning_until_hour, day_until_hour}`; the clock is request-time, Go compares it |
| `staleVerdict` (a stand-in never speaks for another mode) | dbt publishes `stand_in.same_mode_only`; the revision source and the live briefing mode are request-time |
| `dropTrend` (stand-in whose readiness echo differs, or a live mode in `trend.suppress_modes`) | dbt publishes `stand_in {drop_kinds, drop_on_readiness_mismatch, drop_modes}`; source, live mode and live readiness are request-time |
| `deriveUpdateReason` | dbt publishes the ordered rules `update.rules` and the facts `update.facts {sleep_today_milli, readiness}` of each result; Go compares the facts of the delivered revision with the current ones (the delivered revision is request-time) |
| `watchSilent` 36 h | dbt macro `data_freshness_v1` since B6 (no change here); freshness depends on the clock, so it stays outside the result |
| Wake time used for "before wake" (`nowMin < wake`) | the 07:00 default is dbt's (`night.default_wake_min`); the typical wake and the profile's morning report hour (a setting, not an input of the result) stay request-time |

Results of earlier versions and the fallback revision (no result) carry no block. `insight.LegacyPresentation` builds the same structure from the catalog policy and the receipt fields exactly as the presenter did before, so `/1` and `/2` results show the same output as before; it and `insight.UpdateFactsFromInputs` are removed with the last readable `/2` result. `internal/insight/present_oracle_test.go` keeps the previous presenter and `deriveUpdateReason` verbatim as oracles; `present_parity_test.go` compares them with the new path, with the block computed by the macro on PostgreSQL, over clock boundaries (11:59, 12:00, 18:59, 19:00, every minute around bedtimes), sources, modes, readiness echoes and every update reason. `TestInsightWatchSilentMatchesPreB6Oracle` pins the 36 h boundary.

Rollback: release V30-2 writes `/2` and reads `/1` and `/2`; a delivered `/3` revision reads as missing there (the fallback verdict shows) until the next receipt is published. **The backend alone is not a rollback.** The V30b worker computes only receipts of its own policy revision (the `presentation` block is part of it), so after a backend-only rollback every new `/2` receipt stays pending (the V30-2 backend writes the old revision). Roll back in this order: (1) restore the previous `release.env` and the previous `worker.env` of each of the five tenant dbt workers (`worker.env.before-<sha>`), (2) run the deploy gate with the previous backend image, (3) redeploy the five workers from the previous worker image, and check that they log `{"status": "idle", "consecutive_failures": 0}`, (4) check that a newly captured `/2` receipt gets published: after the next sync, its `insight_day` row appears in `hdbt_decision_results` with `formula_version = 2` and the decision queue holds no pending or blocked `insight_day` row for the current policy revision. Roll forward is the supported direction.

**Unrepresentable numbers.** The macro reads the readiness and the sleep value through `insight_json_float` (a number that underflows or overflows float8 reads as unknown) and computes the bedtime in `bigint` minutes with a bounded sleep need, so one malformed receipt gets null facts or no bedtime instead of failing the build of the whole batch (`TestInsightPresentationMacroSurvivesUnrepresentableNumbers`, `/3 rule` cases in `test_insight_day.py`). **Incomplete blocks.** The worker's integrity check (`PRESENTATION_FIELDS`) blocks a `/3` result whose presentation block misses a field or has the wrong type, and `insight.ParseResult` rejects such a result, so an empty `day_parts` or `stand_in` never decodes to zero hours or a rule that never applies. **Default wake.** `presentation.night.default_wake_min` (policy `presentation.night`, 07:00) is the usual wake time assumed without a typical wake time and a morning report hour; `LegacyPresentation` reads the same policy value.

## Report freshness and weekly digest numbers in dbt (B6)

**Freshness (macro `data_freshness_v1`).** The "watch is off", "phone is off" and "sleep is stale" verdicts of the morning and evening reports now come from one macro: sleep (`sleep_total`) 36 h, watch (the fresher of HRV and resting heart rate) 36 h, phone (`step_count`) 24 h. A source is stale when it is unknown or older than the threshold; exactly the threshold is still fresh, one second more is stale. The age is whole hours since the newest text timestamp of the metric (never negative); the banner text, "Nh" up to 47 h and "N days" from 48 h, is unchanged. Go (`notify.freshnessFrom`) only carries the rows and formats. `DB.watchSilent` (the insight "watch is silent" flag) reads the same watch row instead of its own copy of the 36 h threshold. `TestDataFreshnessMatchesGolden` compares the macro with the golden results of the former Go arithmetic (`fixtures/golden/data_freshness.json`) on the threshold edges (+-1 s), DST (Europe/Belgrade, 29 March), offset formats, future timestamps, an unparseable newest text and the lexicographic maximum across offsets. No visible change. One unreachable difference: a timestamp in year 0000 or with a UTC offset beyond +-15:59 now counts as unknown, where Go parsed it.

**Weekly digest (N5, macro `weekly_data_quality_v1`).** The counts of impossible and suspect points per metric, the missed sleep nights and the watch-off hours (silence since the last HRV write, capped at the window, not reported under 6 h) come from one macro. The MCP weekly macro `mcp_weekly_summary_v1` does not fit (it sums ISO weeks of a metric). The only visible difference: the metrics inside "impossible" and "suspect" lists are now printed in alphabetical order (the Go map made the order random). `TestWeeklyQualityMatchesGolden` compares the macro with the golden results of the former code (`fixtures/golden/weekly_quality*.json`; window edges, quality filter, zero quantity, the 6 h and window-cap edges, future HRV).

## Morning cap takes the published typical wake time (S2, B6)

The adaptive deadline (typical wake time + 1 h, clamped to 23:00) takes the typical wake time from the published `insight_day/2` or `/3` result (`typical_wake_min`, calculated by dbt) through `DB.PublishedTypicalWake`, instead of the Go median. Which result: today's newest published `/2` or `/3` result (latest receipt capture wins); until today's receipt has one, yesterday's stands in. Not used: anything older, a `/1` result, a result with fewer than seven wake times (null), a blocked result, a value outside 0..1439, and any result when result reads are off.

When no `/2` result is published (profiles without decision capture, a new profile, or before the first result) `DB.TypicalWakeContext` falls back to the former Go path, `GetTypicalWakeTime` with its median over canonical wake rows and its sleep-stage fallback, unchanged. Only when neither knows the wake time does the static order apply: the configured cap hour, else the morning hour + 4 with a floor of 11, clamped to 23. So no profile loses the adaptive cap; the Go median goes away once every profile publishes `/2` (wave B). `TestMorningCapUsesPublishedTypicalWake` covers each case.

## Overnight baseline range writer (no formula change)

The baseline phase of full recompute and of historical repair now writes `daily_scores.baseline_hr_overnight` for up to 128 dates per maintenance unit instead of one date per transaction. Only the execution strategy changed. The formula, the wake-window rule, the `quality='ok'` filter, the median, the fallback 03:00 to 06:00 window and the rule that a date without a valid median is left untouched are the same, and `AggregateContractVersion` is not bumped.

A unit resolves wake times with the batched resolver (`WakeTimesForDatesContext`, already tested for per-date equality), then reads every window's median in one statement and updates all rows in one statement: five statements per chunk instead of about four per date. Each chunk is a savepoint inside the unit's transaction. Outside maintenance, a confirmed rollback replays the remaining dates through the per-date writer. Inside a maintenance unit it goes to the runner, which releases the gate and retries a smaller span (128, 8, 1 date) with a fresh deadline. An unknown commit outcome stops the run. The per-date writer stays in place for the live Today pass and single-date rebuilds. `TestBaselineRangeWriterMatchesPerDate` compares the whole `daily_scores` table row for row against the per-date path over a fixture with two DST changes.

## Sustained HR load range writer (no formula change)

`upsertSustainedHRLoadRangeContext(ctx, from, to, loc)` writes `daily_scores.sustained_hr_load` and `stress_flags` for a date range with a fixed number of statements per chunk (at most 128 dates by default) instead of about 35 statements per date. Only the execution strategy changes. The coverage gate, awake-HR baseline, hourly series, dbt hourly-stress and stress-signal macros, `energy.z_threshold`, the gated/NULL rules, the `stress_signals` and `personal_baseline` decision receipts and `AggregateContractVersion` are unchanged.

A chunk resolves wake windows with the batched resolver for the chunk and its 30-day lookback, counts coverage and builds the 5-minute buckets once per window, merges them per date, and evaluates the dbt macros over all dates in one statement each (HRV, temperature, respiratory and overnight-HR channels included). The load is written as shortest-decimal text cast straight to `real`, as the per-date literal is parsed. The writer requires the simple query protocol (the production pool setting) and returns an error on a pool configured for another mode. With decision capture on, the SQL text is about 83 KB per date at prod-like overnight density (40 HRV and 90 respiratory samples per night). Measured over a true 1,024-date fixture, a 128-date chunk has 17 statements, a largest statement of about 8.6 MB and about 10.6 MB in total, while a 1,024-date chunk has a largest statement of about 69 MB and about 85 MB in total, which is why the default is 128. Top-level chunks commit as one transaction; only `pgx.ErrTxCommitRollback`, 40001 and 40P01 replay the chunk's dates, each in its own transaction, and every other commit error (08xxx, 40003, transport) stops the run as unknown. Inside a caller's transaction a chunk is a savepoint: a failed SAVEPOINT or RELEASE is fatal and never replayed, while a work error whose rollback to the savepoint succeeded replays per date. A released savepoint is not counted as durable. `TestSustainedRangeWriterMatchesPerDate` compares `daily_scores` and every receipt (except `captured_at`) with the per-date path, with capture on and off, over a fixture with both DST changes.

## Recovery, passive, acute, chronic and derived phase chunks (no formula change)

Full recompute and historical repair ran these five phases one date per transaction. A maintenance unit now covers up to `maintenancePhaseChunkDates` (32) dates and calls the phase's existing range function once (`backfillRecoveryStabilitySnapshotsForMaintenance`, `BackfillPassiveEfficiencySnapshots`, `BackfillAcuteRiskSnapshots`, `BackfillChronicLoadSnapshots`, which now reaches its chunked range writer). The journal cursor advances past a chunk only after its transaction commits; a crash mid-chunk redoes the chunk, and every write is an idempotent upsert. Only the execution strategy changed: formulas, versions and `AggregateContractVersion` are untouched, and the sustained phase calls its range writer (`upsertSustainedHRLoadRangeContext`) through `dispatchSustained` in units of 128 dates. Inside a unit, the range writers (baseline, sustained, chronic) and every optional lookup return a confirmed rollback (40001/40P01) to the runner instead of replaying or falling back in the unit; outside maintenance (live reads on a pooled connection, single-date rebuilds) the range writers keep their own per-date replay and a rolled-back optional publication lookup still falls back to the local evaluator.

A unit that the server confirms rolled back (`pgx.ErrTxCommitRollback`, SQLSTATE 40001 or 40P01) is not repaired inside its transaction. The error goes to the runner (`maintenanceMustPropagate`), which rolls the unit back, releases the gate and retries a smaller span with a fresh deadline, each unit with its own gate hold, timeout and transaction. The ladder is 32 then 8 then 1 date; the sustained phase steps 128, 8, 1. A unit of more than one date has a 3 minute budget, a single date 30 seconds. A unit that exceeds its own deadline while the caller's context is still live is rolled back and steps down the same ladder. The reduced span is held until the end of the interval whose unit failed, so a runner does not pay another full timeout at the failing size inside that interval; right after it the phase's normal span is tried again. Frames nest, and the startup runner advances the cursor after every committed unit. The precedence is the same everywhere in a unit: a fatal marker, a spent context or a confirmed rollback is checked before any fallback, miss mapping, probe or per-date replay (decision-journal capture, publication lookups, Energy config, settings reads, epoch preloads), and a writer stops at its first date error. The fatal markers are an unknown commit outcome (chronic, baseline, sustained), a failed release of the sustained chunk, a sustained pool without the simple protocol, and a failed publication, decision-journal or aggregate savepoint. A fatal marker is never retried or replayed. Any other failure, including an unknown commit outcome, is fatal as well; replaying a unit that did commit is idempotent (upserts, `ON CONFLICT DO NOTHING` receipts, deterministic updates). Derived readiness scores a chunk with strict receipt capture and, if that fails, retries date by date so one rejected receipt only costs its own date. Readiness inputs that sum REAL values now aggregate in a fixed order (`ORDER BY qty`) so the same rows always give the same sum; stored integer scores are unchanged on the verification fixture. Event base rates and the recovery and passive feature replays are clipped to the history a single-date call loaded (90 and 180 days before the date), because the single-date maintenance did not see older rows and the stored payloads must stay identical.

Derived readiness is scored for a chunk in one `history` call over the same calendar windows (`readinessSourceMaps`, `calendarAlignedValues`) and written with one batched UPDATE of `readiness` and `score_version`; the scoring reads nothing from `daily_scores`, so no date depends on a score written earlier in the chunk. Dates without any HRV, resting HR or sleep data still go through the old per-date call so decision receipts stay identical. The historical Energy repair stays per date inside the chunk's transaction. `TestMaintenancePhaseChunksMatchPerDate` and `TestRepairHistoricalDependenciesChunksMatchPerDate` compare every output table row for row (excluding `computed_at` and the journal's `captured_at`) against the legacy per-date behaviour for chunks of 1, 7 and 32 over a 2024 fixture with both Belgrade DST changes.

**Transactions per full recompute.** For N dates of history the runner opens, before retries and journal writes: N aggregate units (one date each), ceil(N/128) baseline units, ceil(N/128) sustained units, and ceil(N/32) units in each of the Recovery, Passive Efficiency, Acute Risk, Chronic Load and derived phases. For 365 dates that is 365 + 3 + 3 + 5 x 12 = 431 writer transactions (365 aggregate + 6 baseline/sustained + 60 across the other five phases); for 4,000 dates it is 4,000 + 32 + 32 + 5 x 125 = 4,689. Every unit also advances the journal cursor in its own small transaction. A rolled-back or timed-out unit is retried smaller: a 128-date unit splits into sixteen 8-date units, a 32-date unit into four, and an 8-date unit into eight single dates. Plan deployment estimates from these counts and from the 3-minute and 30-second unit budgets, not from the date count alone.

**Dirty dates during a recompute.** Foreground ingest keeps marking dates dirty in the durable journal while a recompute runs. When the aggregate phase ends, the runner clears, in one journal transaction, the dirty entries that a foreground refresh of this process applied at exactly the entry's generation and whose whole repair window the run covers: the date minus 17 days is not before the run's start, and the run's end date is not before the tenant-local today (a correction repairs that window, and the run stops at a fixed end date). Absorption is fail-safe against a timezone change: in the same transaction the runner re-reads the stored timezone strictly, and if the read fails, the value changed since the run started, or it differs from the zone the run uses, absorption is skipped entirely (one log line); every entry stays durable and the phase transition still commits, which only costs extra repair work. Absorption is also disabled outright when the tenant timezone is unset (no setting and no `REPORT_TZ`): the writers then run in UTC while the repair window's "today" is the process-local date, so the runner does not approximate a zone and every dirty generation is left to the Today coordinator. The remaining phases read those dates' current aggregates. A date mutated again after that refresh carries a newer generation and stays dirty, as do dates nothing applied (for example after a restart), dates with a pending HRV repair, and dates outside the range. At the end the runner passes no dates to the dependent stages: its finish callback only wakes the Today coordinator, which captures the durable journal itself (every dirty date with its generation, in one read), rebuilds and repairs those dates, and clears exactly the generations it captured. The journal is the single source of truth, so a requeue after a wait timeout, an ingest pass that already captured a generation, or a date dirtied again can neither be pended twice nor lost. A wake while a pass is running schedules one follow-up capture after it, which sees only what was dirtied meanwhile. Known limitation: a delayed ingest callback for a generation that a maintenance-triggered pass has already captured queues that date for one more repair pass. It costs one extra pass for an ingest-carried date (almost always a recent one) and never loses an update.

## Aggregate contract 9

`AggregateContractVersion` 8 was the shared-formula release (#295) and was not described separately here. Contract 9 changes two rollup rules.

**History is rebuilt at startup.** The contract checksum is part of `CacheMaintenanceIdentity`. The first start of a release with contract 9 therefore finds an unknown identity, and `RunCacheMaintenance` rebuilds each tenant's whole history. The range runs from the earliest date in `metric_points` or `daily_scores` through the latest. The worker repeats the range once per phase, in this order: aggregates (hourly and daily caches), overnight baseline, sustained HR, Recovery, Passive Efficiency, Acute Risk, Chronic Load, and the derived readiness and Energy writers. A unit is a span of dates in its own transaction: 32 dates for the Recovery, Passive Efficiency, Acute Risk, Chronic Load and derived phases, 128 for the baseline and sustained phases, with a 3-minute deadline; after a confirmed rollback or a timeout it steps down 32, 8, 1 date (a single date has a 30-second deadline). See the phase chunks section above. The worker runs one tenant at a time and gives way to foreground ingest between units. Expect roughly (days of history ÷ span) × (eight phases) short transactions per tenant, so plan for minutes to tens of minutes of background database load after the deploy. The cursor is persisted, so a restart resumes where it stopped. Synthetic `backfilled` Energy EOD rows are recalculated. Observed intraday Energy snapshots are kept.

**Sleep midnight summaries.** A row from an Apple Health archive import is always an interval fragment, even when it starts at exactly `00:00:00`. Such a row has `origin='apple_health_xml'` or, for imports older than the `origin` column, an `apple-health-import` receipt. Before contract 9, one archive interval that started at midnight counted as the source's day summary. It then dropped every other fragment of that metric, source and calendar day. Only a non-archive midnight row can now act as a summary, and it still takes precedence over fragments from the same source and day, including archive fragments. The rule lives in `keep_sleep_point.sql` and reaches every writer and raw reader through `sleepDedupClause`. The dbt hourly model and the native stage-day model use the same rule.

**Step physical hours.** The hourly source selection and the per-source grain selection now identify an hour by the UTC instant at which its local hour starts, within the label's calendar date. Before contract 9 the key was the wall hour together with the offset text. A live Watch hour stored as `10:00 +0100` and an archive rendering of the same hour as `11:xx +0200` therefore counted twice, both across sources and across grains of one source. Now they compete as one hour under the usual Watch > iPhone > other ranking, and the label of the winning cell is kept. A clock-change repeat of a wall hour still has two instants and counts twice. Offset-free labels keep the wall-hour key.

Known limit: when two spellings of one hour fall on different calendar dates (for example `00:00 +0100` and `23:00 +0000` the day before), both still count. Every single-date writer and reader would need the neighboring date to resolve that pair. Keeping the date in the key keeps single-date writers, ranged charts and the dbt worker in agreement. The pair can occur only for the hour next to midnight when two offsets are present.

Sleep fragments from a source without a summary are still assigned to the calendar date on which each fragment starts. A night that crosses midnight is therefore split between two dates. Assigning fragments to a noon-to-noon wake date would change sleep day grouping in every sleep reader and would require refreshing neighboring dates. That change is outside contract 9.

## Aggregate contract 7

Positive, accepted observations are ordered by their original timestamp before an hourly
average. Summed metrics first choose the maximum in each writer minute, then add those
float32 minute values in chronological order. Daily means and sums process hours in
chronological order within each source. A daily average gives each source equal weight
and visits sources in PostgreSQL's C collation. These orders fix the rounding seen by
both historical and incremental writers. Step-specific alias and withdrawal handling
continues to use its dedicated projections.

If a represented source/hour contains only rejected observations, both average writers
remove its obsolete cached hour atomically. An hour absent from the incoming source set
does not prove withdrawal. If a daily input is missing, the existing per-field and
whole-night retention rules still apply. A completed full repair is a separate result
from a historical production cache that predates this contract.

The archive harness in `experiments/dbt_metrics/scripts/verify_exact_aggregate_archive.py`
checks raw projections and records previous cache differences. Its average-hour repair
mode also executes the application writer on a private copy. The verification matrix records the
independent recalculation separately from the prior publication.

## Where to change a calculation

| Layer | Source | Responsibility |
| --- | --- | --- |
| Bucket and source policy | `internal/storage/aggregation_policy.go` | Known SUM metrics, daily mappings, sleep selection rules and aggregation contract identity |
| Hourly/daily SQL | `internal/storage/sql/aggregates/` | Embedded live and legacy queries; execution and transactions stay in `aggregates.go` |
| Pure business formulas | `internal/health/` | Readiness, activity, Energy and sleep calculations without database I/O |
| Versioned derived writers | `internal/storage/derived_metrics.go`, `wake_detection.go`, readiness writers | Input hashes, formula/feature versions, persistence and eligibility |
| Independent comparison | `experiments/dbt_metrics/` | Synthetic expectations, Go/dbt comparisons and local timings |

The exported `SumMetrics` map remains compatible with existing callers. Treat
it as read-only. Add or change canonical definitions in the policy catalog;
do not introduce another list in a transport package.

## Existing version storage

| Output | Existing identity | Meaning |
| --- | --- | --- |
| `derived_metrics` (including wake time) | `formula_version`, `inputs_hash`, calculation/finalization timestamps | Formula and exact input identity are persisted per metric/date |
| Readiness target and naive baseline snapshots | `formula_version`, `source_epoch` | Persisted writer/formula identity within the source epoch |
| Readiness feature snapshots | `feature_version`, `source_epoch` | One canonical payload per date/sub-score, overwritten by upsert |
| Energy snapshots | `formula_version`, components audit trail | Existing Energy formula identity; historical EOD backfill is separate from live buckets |
| Readiness daily score | `score_version` | Existing score revision |
| Raw hourly/daily rollups | Code-level aggregation contract version and checksum | Identifies the implementation in comparison reports; it does **not** stamp historical cache rows |

Do not interpret an updated code checksum as proof that every historical row
has been recalculated. Persisting rollup versions or running a production
migration requires separate design and authorization.

## Preserve context-specific behavior

Aggregate contract 6 counts equivalent timestamp representations of a usable step measurement once. The source, measurement grain, quantity and UTC instant must all agree. An observed nonzero offset takes precedence over a UTC rendering. Remaining ties use bytewise timestamp order, which gives the same local date on every replay. A repeated wall-clock hour with two distinct UTC instants contributes twice. Unknown offsets retain the legacy wall-hour rules.

Since schema contract v26, writers apply the same identity to two nonzero-offset renderings. Apple Health `export.xml` renders every record with the export-time offset, so exports from different DST seasons describe one sample with two texts. Live ingest and XML promotion rewrite such an incoming point to the stored rendering before the exact-key precedence rules run. The stored row keeps its day key. When several equivalent rows exist, the bytewise-first one is used, which is also the row contract 6 counts. UTC renderings are not merged on write; contract 6 aliases them at read time and a correction of either row ends the alias. Rows written before v26 are not rewritten by this change. To remove the duplicates that already exist, use the one-off `cmd/dedup_instant` tool; see [INSTANT_DEDUP.md](INSTANT_DEDUP.md) for the dry-run, staged apply, verification and rollback.

XML import coverage still uses the day the export itself rendered (the staged `local_date`), not the day of a stored rendering that a point repeats. A rewritten point therefore cannot extend verified coverage to the previous or next day and delete that day's other rows. XML imports resolve renderings in their own transaction before promotion, with one index probe per staged key and a separate time budget, so a full re-export of a large history does not consume the promotion budget or hold the cache lock. A point written between that pass and promotion is not merged; in the worst case one duplicate rendering remains, as before v26.

Aggregate contract 5 introduced a rule that selects the step source independently for each physical hour, using the local hour and UTC offset.
Apple Watch (including Ultra) takes priority over iPhone, followed by other
devices. Within a priority tier the largest usable total wins. The daily value
sums these hours. The combined v2 hourly and daily graphs and latest value
use this ranking. Device-specific graphs expose each device's observations.
A withdrawal reselects the affected hour from its surviving sources. The final withdrawal
leaves a missing daily value. An incomplete incoming packet preserves valid
measurements previously received from other sources.

Live and historical day totals reconstruct physical hours from retained points
and their sync or import receipts. A verified hourly zero contributes a
measured zero. Two occurrences of the same clock hour can select different
devices. Their contributions share one label on the hourly chart.

Legacy hourly keys contain local time and source. If a cache cell outlives
its source observations and a later partial sync cannot reconstruct it, keep
the previous winner for the entire wall-clock hour. A confirmed restoration
or withdrawal can change that result. Device charts still expose the individual
sources. The bounded post-wake calculation uses timed observations because
an old whole-hour total cannot be allocated to minutes after waking.

The daily steps chart and Activity read published daily quantities from
`daily_scores` when the maintenance journal certifies the calculation. A
dirty date is reconstructed from physical hours in the same database snapshot.
An incomplete rebuild or missing journal requires reconstructing the requested
range. The detailed metrics API still computes observation extrema and source
breakdowns separately.

Aggregate contract 3 gives each source equal weight for daily HRV, resting
heart rate, oxygen saturation, VO₂ max and respiratory rate. Each source
contributes its mean across valid hourly rows to foreground, full, incremental,
and date-bounded writers and the unfiltered daily chart. Raw morning evidence
and per-source or intraday readings retain their own grain. An unknown ordinary
metric defaults to AVG. The live writer sums an unknown `sleep_` metric.
Historical hourly aggregation applies its catalog and default rule.

Sleep selection has a conservative divergence check (minimum above one hour,
maximum greater than minimum × 1.4), then Watch/RingConn/maximum priority.
Non-archive midnight summaries take precedence over fragments from the same source/day (contract 9).
Incomplete picked sleep preserves the previous daily block. A complete
coarse replacement can clear prior stage values. Ordinary nullable daily
fields use COALESCE. Non-sleep hourly upserts can retain an old row when all
points become invalid; a clean rebuild has no previous row to retain.

Deleted points are different from invalid ones. Within the dates it rebuilds,
the historical aggregate writer (full recompute, both unit shapes) deletes every
non-step hourly cell (metric, wall hour, source) that has no stored point left,
clears a daily metric column whose rebuild query returns no row, and clears the
daily sleep block of a date without any sleep hourly row
(`cache_maintenance_orphans.go`). `step_count` hours stay: a legacy step hour can
be the last record of its measurements, so a bulk deletion of step points must
withdraw those hours itself. A dirty date the full recompute catches up (a large dirty journal) is written by the live writer plus the same cleanup, in one transaction. The derived phase (both writer shapes) clears the
readiness score of a date that has no HRV, resting HR or sleep input of its own
left; no writer scores such a date. `daily_scores` rows are never deleted by
cache invalidation: the legacy Energy columns (`energy_capacity`,
`energy_eod_current`, `energy_drain`, `energy_verdict`) are end-of-day
snapshots of that day's live briefing and cannot be recomputed, so
`InvalidateDateRangeAggregates` clears only the recomputable columns. It also
keeps the `step_count` hours and daily steps, which the recompute rebuilds from
the surviving hours under the step rules.

These are explicit existing contracts. Correcting or unifying them is a
formula/behavior change, not a routine SQL cleanup.

## Workflow

1. Identify the affected writer and intended date/source policy. State whether
   the change should preserve, replace, or clear prior values when inputs are
   missing or invalid. Include timezone/day-key and source-epoch behavior.
2. For refactoring, record a baseline **before editing** with the guarded
   synthetic runner below. Keep that baseline for comparison; never overwrite
   it with the candidate output.
3. Edit the policy, SQL or pure formula. For a semantic change, bump the
   relevant existing formula/feature/score version and the aggregation
   contract version if rollup semantics change. Update independent expectations
   and dbt models only when the behavior change is intentional.
4. Test edge cases: competing sources, unequal coverage, source ties, midnight
   summaries, incomplete sleep, late data, quality invalidation, repeat writes,
   untouched dates, and incremental versus clean rebuild.
5. Compare old/new results by metric/date/source. Explain every difference
   with an input example and intended rule. Synthetic parity is a prerequisite,
   not proof of clinical validity or production performance.
6. For a future real-data comparison, define a read-only/isolated comparison
   scope first. Choose affected dates and required lookbacks, inspect coverage,
   review the diff, then authorize the specific production recalculation and
   release. Whole-cache force rebuild is not an automatic consequence of a
   formula edit.

## Local synthetic checks

Use Python 3.12+ and local Docker. Run one driver at a time; generated artifacts
and dbt profiles are shared within the experiment directory.

```bash
python3 experiments/dbt_metrics/scripts/run_go_contract.py --record
# Make the refactor, keeping the recorded baseline intact.
python3 experiments/dbt_metrics/scripts/run_go_contract.py --compare
python3 experiments/dbt_metrics/scripts/run_pilot.py
go test ./internal/storage ./internal/health
go test ./...
make contract-check
CGO_ENABLED=0 go build -o /tmp/health-calculation-modularity-server ./cmd/server
```

`--record` refuses to overwrite an existing ignored baseline. Each driver
creates its own marker-checked, loopback-only synthetic PostgreSQL container
and removes only that owned container and volume. The Go harness never reads
`DATABASE_URL`. Legacy coverage deliberately calls the aggregate writers
directly; it does not invoke later baseline/sustained-HR backfill stages.

The main pilot covers the existing completeness/coarse/quality differences
and benchmarks. The contract runner also pins unequal source coverage and
unknown metrics and compares live, legacy-force and legacy-incremental
snapshots against the recorded implementation. Ordinary DB integration tests
remain opt-in; a skipped integration test is not a successful DB check.

## Readiness formula 4

`ScoreVersion` is 4 and the worker supports readiness formula 4 next to 3 (`SUPPORTED_FORMULAS`); `SCHEMA_VERSION` is unchanged. Formula 4 is `readiness_score_v4` (formula 3 stays `readiness_score_v1`, byte for byte, for old receipts). A score needs at least two components that produced a z (count, not weight: RHR + sleep scores). With none the status is `no_components`, with one `insufficient_components`; raw and display scores and the band are NULL, never a neutral value, and `daily_scores.readiness` stays NULL. A missing same-day component is renormalized and no longer caps at 65; `hrv_provisional`, `hrv_sparse`, illness (45/65), the headline caps (`stress`, `sleep_debt`) and `low_sleep_quality` stay. The sleep z part is clamped to [-2.5, +1.0] and the duration and variability penalties are added after the clamp. A missing awake time is never imputed as zero (`infer_zero_awake` defaults to false); a recorded zero is kept. The v4 receipt carries the raw headline inputs, and the Go evaluation and the worker both run `headline_v1` and then the formula. The API adds optional `readiness_components_present` and `readiness_present_weight`; a day without a score is `missing` with a reason and the latest value with its date is served; the history response omits such dates. Cached readiness is recomputed through the `ScoreVersion` bump.

Expected effect on the owner profile (local copy, 2026-12-08, history reader, 2553 dates): 636 dates lose their score (602 with one component, 34 with none). They all fall in 2018–2025, none in 2026. The sleep clamp changes 147 dates: 122 with a raw sleep z above +1.0 go down, and 25 below −2.5 go up. It is the only cause of a changed score on dates scored by both formulas. The change is at most 3 points on 78 dates, 4–10 on 50 and over 10 on 19 (range −32 to +42). The 19 dates over 10 points all had an extreme raw sleep z (|z| from 3.2 to 26) that formula 3 passed through unclamped. Five of them are the tiny-sleep-SD case (30-day sleep SD under 0.4 h, z up to 26). The rest are single nights far from a normal SD of 0.8 to 2 h, such as a cluster in February 2026 with z 4 to 5. Eight had only RHR and sleep present (weight 0.60), where one component moves the score most. Six of the 19 are in 2026. The clamp now bounds these contributions, so the deltas are the intended correction, not a regression. A MAD floor on the sleep SD follows in audit stage 5.

## Readiness formula 5

`ScoreVersion` is 5 and the worker supports readiness formula 5 next to 3 and 4 (`SUPPORTED_FORMULAS`: `("readiness", 5)` stages `hdbt_w_readiness`); `SCHEMA_VERSION` is unchanged. Formula 5 is `readiness_score_v5` (formulas 3 and 4 stay byte for byte for old receipts). It changes what heart rate and HRV read: one value per night instead of a day average. The calculation is the macro `readiness_night_vitals_v1`; Go runs it over the live tables once per request and builds the receipt series (`NightHR`, `NightHRV`, newest first, with device, epoch, method and a points hash). No night number is computed in Go.

- **Night (O2).** Key = wake date of `completed_night_sleep` (complete and plausible). The anchor is the owner's longest complete episode. Another complete episode joins when its gap to a part already in the night is at most 60 minutes. A gap over 3 hours is a separate sleep and is ignored. A gap in between is ambiguous and gives no value (`ambiguous_segment`). Other no-value reasons: `night_not_eligible`, `no_complete_episode`, `segment_cap_conflict` (span over 16 h), `partial_stage_attribution` (stage rows cover under 90 % of a segment), `short_night` (window under 3 h). With stage rows the window is asleep stages minus awake stages; without them, the whole episode.
- **Device (O10).** Chosen per channel, not taken from the sleep owner: among devices that reach the channel minimum on their own, Apple Watch, then other watches and bands, then rings; tie: more points, then name. Cohort = device + profile epoch + method.
- **Night heart rate (O1).** Median of `heart_rate` points of the window; at least 24 points and points in two thirds of the elapsed hours; two different values at one instant of one device drop both.
- **Night HRV.** Median of eligible SDNN points, at least 3. No caps: `hrv_provisional` and `hrv_sparse` do not exist in formula 5 and n = 3 scores normally (the machine `quality` is `limited` for 3 and `final` for 4 or more; no text or status warns about it, and the serving status stays `fresh`). A live HealthKit receipt (plain `application/json`, or `application/json; metrics-contract=2`) without a method counts as SDNN, the only HealthKit HRV type; an explicit other method stays out. This is local to formula 5.
- **Baseline.** Calendar: today = night D, recent = nights D-6..D, baseline = nights D-29..D-7 of the same cohort. A channel needs the night of D and at least 7 baseline nights (`readiness_baseline_state_v2` counts by calendar window, not total minus 7). A cohort change (device, epoch or method) resets the baseline: the channel is absent for the next 7 nights. Sleep keeps its positional windows with at least 9 values and the formula 4 clamp and penalties.
- **Score.** Weights 0.40 HRV, 0.25 night heart rate, 0.35 sleep, renormalised over the components present, at least 2. Fewer gives no score (`no_components`, `insufficient_components`). A missing component is absent, never a cap or penalty. The API says `components_used` of `components_total` and `components_basis` (`full` or `partial`); the partial label is "по 2 из 3" (en "based on 2 of 3", sr "na osnovu 2 od 3"), with no penalty wording. Kept caps: low sleep quality, illness, and the headline caps. The headline is `headline_v2` (night heart rate and HRV, at least 7 baseline nights, no delta for a missing night).
- **API (all optional).** Briefing: `readiness_components_used`, `readiness_components_total`, `readiness_components_basis`, `readiness_baseline_warming` (channels `hrv`/`rhr` that have tonight but fewer than 7 baseline nights), `latest_night_hr`, `latest_night_hrv` (`{value, night_date, n, source}`, newest eligible night, omitted when none, display only). Each readiness component adds `window` (`night` or `7n`), `night_date`, `sample_count`, `coverage_h`, `device`, `quality`. The metric id stays `resting_heart_rate`; clients label by `window` ("Heart rate in sleep" for `night`). Explanation: `components_*`, `baseline_warming`, `latest_night_*`, per-input `night_date`, `coverage_h`; baseline window ids `nights_8_30` (heart rate, HRV) and `days_8_30` (sleep).
- **Cache.** A late point, replaced night or source correction marks the wake date dirty in the same commit; dates that read it in the recent or baseline window are recomputed. The `ScoreVersion` bump rebuilds cached readiness.

## Readiness formula 6: HRV z on the ln scale (visible change)

`ScoreVersion` is 6. Formula 6 is `readiness_score_v6`: formula 5 with the HRV z computed on ln(SDNN). `hrv_z_today = (ln today − mean ln baseline) / sd_pop ln baseline` and `hrv_z_trend = (mean ln recent − mean ln baseline) / sd_pop ln baseline`, over the same cohort and calendar windows as formula 5 (D, D-6..D, D-29..D-7; at least 7 baseline nights). A night value of 0 or less has no logarithm and is left out of the ln statistics. The ln spread has the floor ln(1.05): the denominator is `greatest(sd_ln, ln 1.05)`, the same floor as the shared night baseline, so a flat baseline gives `ln(today/base)/ln 1.05` instead of 0 (the unfloored z = 0 case is gone). Resting heart rate keeps its unfloored rule (SD under 1e-9 gives 0). Heart rate stays linear in bpm, the weights, the 0.6 / 0.4 blend, `70 + 15·Z`, the points mapping and every cap are those of formula 5. The ms fields (`hrv_current_ms`, `hrv_recent7_mean_ms`, `hrv_baseline_mean_ms`, `hrv_baseline_sd_ms`) stay linear and are display values; they are no longer the exact inputs of the HRV z.

Reason (stand 4.E, held-out dates, aggregate numbers only): the linear night SDNN z was right-skewed (skew 0.72, P(z > 2) = 7.6 %), the ln SDNN z is symmetric (skew 0.04, P(z > 2) = 3.8 %), so a high HRV night no longer reads as an outlier twice as often as it should. The shared night baseline (`internal/health/night_baseline.go`) already uses the same scale for HRV.

Rollout: `("readiness", 6)` is added to `SUPPORTED_FORMULAS` and stages `hdbt_w_readiness`; formula 5 worker receipts stay readable (`readiness_score_v5` is unchanged and still evaluated for them). Saved local formula 5 captures are not accepted by `VerifyLocalReadinessDecision` after the bump and must be recaptured. The receipt shape is that of formula 5, so no worker schema change: `SCHEMA_VERSION` is unchanged. The worker must be rebuilt from the release image. The `ScoreVersion` bump rebuilds cached readiness; scores move on dates where the HRV z changes (the same rise in ms reads differently on the ln scale; the direction depends on the level of the baseline).

## Go twins removed (B7a)

The macros are the only source of these formulas. Parity tests that compared a macro with a Go twin now compare it with golden results generated once from the twin before it was deleted (`experiments/dbt_metrics/fixtures/golden/`, helper `internal/goldenfix`; floats rounded and compared to 1e-9, integers and enums exactly): the illness signal stage (`illness_signals.json.gz`, including NaN and +-Inf measurements), the illness evidence build in three report zones (`illness_evidence_build.json.gz`: UTC, America/Los_Angeles, Pacific/Kiritimati), data freshness and the weekly data quality. `ComputeIllnessSuspicion` and the Go evidence builder no longer exist. `cmd/readiness_probe` is deleted (it only ran the Go briefing evaluator); `cmd/illness_probe` keeps working through the storage reader, which runs the macros.

The card trend has no Go fallback: a briefing card whose metric has no macro trend shows the latest value with its date and no trend text (status empty), never a trend computed in Go. `EnergyBank.Level()` returns only the `energy_display_v1` band; the legacy bank without a snapshot and the historical replay now take their band (and, for the replay, the clamp, drain floor and capacity) from the macro too.

## Earliest plausible date

`storage.EarliestPlausibleHealthDate` is `2000-01-01`. A client epoch-zero
timestamp (1970-01-01) once made the maintenance range walk about 16,700 empty
dates per phase.

- The cutoff is enforced at the storage write layer only. The receiver's
  parsing and validation (`internal/handler`) do not judge it, so a payload is
  accepted or rejected exactly as it was before the cutoff existed, and the
  storage writers then discard what is too old. Every raw writer (point
  inserts, XML import, bulk insert, sleep coverage, sleep periods with their
  episodes) skips rows dated before the cutoff and logs one `[QUALITY]` line
  with the writer name and counts only, never client names, sources or
  timestamps. The batch is not failed. Only a well-formed timestamp or an exact
  calendar date is judged (`IsImplausibleMetricTime`,
  `IsBeforeEarliestPlausibleHealthDay`); malformed values keep their previous
  behaviour. A skipped epoch period never deletes or replaces another night's
  saved episodes. No DB CHECK constraint exists.
- `CacheMaintenanceDateRange`, the journal cursor, dirty entries, repair
  windows and equivalent-instant resolution ignore pre-cutoff dates. A tenant
  with only such rows has an empty range, and its repeated maintenance runs
  write nothing.
- Only well-formed dates are judged; a malformed date is left to the existing
  validation.

Accepted limitation: if a dedup or HRV deletion removes an already-published
pre-cutoff row, the aggregate it fed is not marked dirty (`markAggregateDatesDirty`
filters those dates). Production holds no such rows and the writers cannot create
new ones, so this is not repaired.

## Startup recovery and historical corrections

Startup uses the tenant-local `_cache_maintenance_v1` journal in `settings`.
Its identity includes aggregate SQL/policy, readiness score, auxiliary cache,
Energy, and all readiness writer formula/feature versions. Bump the relevant
version when semantics change. The grid phase runs last and adds
`gridRuleVersion` plus the rule of every grid layer and of the device nights
that changed since the layer versions appeared; see "Each grid layer has its own
version" above. The first unknown identity requires a historical
baseline; an exact completed identity with no dirty dates skips historical work.
A matching interrupted target resumes its persisted phase/date cursor.

Recovery runs bounded date transactions in dependency order: aggregate, overnight
baseline, sustained HR, Recovery, Passive Efficiency, Acute Risk, Chronic Load,
and readiness/Energy. The cursor advances only after commit. Background units
have a 30-second SQL deadline and yield to foreground cache waiters between
units. Continuous foreground work may delay maintenance. Source changes and
per-date dirty generations commit together; completion cannot clear a newer
correction. Final dashboard publication and the completion marker commit together.

Historical corrections rebuild changed live aggregate dates, then auxiliary and
writer-major dependencies from 17 days before the earliest changed date through
today. The extra horizon covers Chronic's 14 forward days and Recovery's three
forward nights. Synthetic `backfilled` Energy EOD rows are recalculated; observed
intraday rows remain the record of what was calculated at that time. Historical
hourly Energy graphs are not reconstructed by this repair.

When a contributing HRV point is withdrawn, the quality sweep, authoritative
XML promotion or Auto Export removal records an exact-date repair in the
tenant's settings, in the same transaction as the point change. That transaction
also clears the date's HRV hourly/minute rows, daily HRV, readiness and score
version, and refreshes the dashboard snapshot. All cached readers therefore
withhold withdrawn values even if the subsequent repair fails. The morning
reader additionally suppresses pending cached HRV while allowing fresh samples.
The aggregate writer rebuilds surviving samples with its usual weighting rule
and clears the marker in one transaction. Other
dates keep their same-day fallback. Startup can recover a surviving marker
even if an older binary has already drained the general dirty journal. This
event-driven repair covers new confirmed changes; old caches without such an
event require separate evidence before any retrospective repair. When the
withdrawal removes the tenant's last hourly observation, the coordinator
publishes an empty dashboard and completes the matching dirty generations.
Archived delivery attempts retain their original bodies. The dbt pilot carries
the date's pending-repair flag in its HRV cache extract so its morning value
matches the Go reader throughout the repair.

The startup worker retries incomplete tenants without monopolizing the installation
queue. Manual backfill commands remain available. Local parity and isolated DB
checks do not prove production latency; release acceptance requires a real sync
and repeated startup on the deployed image pair.

## Revision-bound sleep projection pilot

Each tenant can pin one revision-bound pilot range and source set. A rollback
returns reads to Go and retains this association to enforce confirmed sleep
withdrawals against legacy records and stale replays. Subsequent preparations
use the same range and sources. Changing them requires an explicit handoff
that preserves the withdrawn dates already owned by the projection. Deleting
the publication row would discard that protection.

Candidate preparation and publication are separate operator actions. Review
the range and source coverage, retain unknown dates, and use a disposable
database for rehearsal. Synthetic parity tests cover calculation and state
transitions. Source selection on a physical device requires separate review.

## Daytime sleep in the EnergyBank experiment

`HEALTH_SLEEP_EARLY_OBSERVATIONS_ENABLED=1` enables early observations and
collects episode evidence for the local comparison as new projections are
prepared. The server default is off. The normal EnergyBank and Readiness
calculations continue to use their existing formulas. Early observations are
excluded from the revision-bound publication audit.

Use `cmd/sleep_shadow --compare-nap-energy-at RFC3339` with the restricted
tenant and schema options and a disposable database on a local Unix socket.
`--nap-energy-html` renders the Russian explanation. The comparison reads the
current database snapshot and reports immediate and gradual hypothetical
credits within the local date. It does not replay historical bank versions or
persist any credit. Dates prepared before the flag was enabled may have no
episode evidence. Calibration and real-device validation are required before
a formula is enabled for users.

## Sleep rollout eligibility report (read-only)

`cmd/sleep_rollout_eligibility` tells which transition path a tenant can take
before any switch is attempted. It never writes: the session is opened with
`default_transaction_read_only=on` (refused if the server does not confirm it),
and each report is one `REPEATABLE READ` `BEGIN READ ONLY` snapshot that is only
rolled back. It reuses the production audit, projection loader and gate
predicates (`SleepRolloutAudit.RevisionBoundServable` /
`LegacyPreparationComplete`, which the switch also calls) and the writer's flag
and path selection (`SleepRolloutFlags.ActivationPath`).

```bash
export SLEEP_ELIGIBILITY_DATABASE_URL=postgres://...   # preferred over --dsn (ps shows argv)
sleep_rollout_eligibility --schema health_tenant_b          # one tenant, text
sleep_rollout_eligibility --all --json                    # every active tenant in health_registry.users
sleep_rollout_eligibility --schema health --assume-flags V2,GO_PROJECTION,SERVE --evidence
```

Use an admin login for `--all`; a restricted tenant login works for
`--schema`. Exit status is 1 when any tenant could not be reported.

Two verdicts per tenant:

- **data readiness**: `legacy-switch`, `revision-bound` or `none` with every
  failing reason.
  - legacy-switch: no projection configured; the audit from the preparation
    window start to the tenant's today has every date matched, no unowned dates,
    no unfinished candidate packets (early observations included) or mixed
    batches, no pending ingest or legacy dirty dates, no revision-bound selections.
  - revision-bound: projection loaded (at most 14 dates, 1-16 sources) and the
    audit is `ProjectionReady` with at least one verified date.
- **switch eligibility**: `eligible` only when the writer, run with the flags
  given by `--assume-flags V2,GO_PROJECTION,SERVE`, would take that same path.
  Without `--assume-flags` it is `unverified_flags` and lists the required flags
  (the report process usually does not see the server environment); wrong
  flags give `blocked`. `--as-of` marks the report `simulation` and never
  yields `eligible`, since the live tenant date decides the legacy gate.

With `--assume-flags` the report evaluates the path the writer would take
under those flags (a stored projection does not force the revision-bound audit
when the projection flag is off). `--all` carries `health_registry.users.tenant_id`
and reads each schema's identity marker first; a missing, incomplete or
mismatched marker is an error for that tenant and nothing else is read from it.
Registry labels that are not plain identifiers print as placeholders. Active rows with `db_isolation_ready=false` or a registry contract that
differs from the build are listed as reasons. The live tenant-local date is
computed per tenant when it is audited, with the same timezone resolution as the
switch: the tenant `timezone` setting, else `REPORT_TZ`, so run the report with
the server's `REPORT_TZ`.

Cost: by default no tuple-version fingerprint is computed and known blockers
short-circuit the per-day legacy audit (`--full-audit` forces it). `--evidence`
computes the exact fingerprint `SwitchSleepRollout` compares, which scans all
input tables, under `--evidence-timeout` (statement and lock timeout); a timeout
marks the report `incomplete`. The revision-bound evidence is always printed
because it is cheap.

Output carries only strictly parsed dates, counts, normalized modes (unknown
values print as `unknown`), fixed-text reasons, hex evidence and SQLSTATE or
category error text. Date lists are deduplicated, counted, then truncated to the
latest `--list-limit`. "pending" follows the path's own semantics (legacy:
all unfinished packets plus dirty dates; revision-bound: packets touching the
window); the tenant-wide backlog is listed separately.

## Unified grid rule 2: hourly EnergyBank

Grid rule 2 adds energy per wall hour to `grid_hourly_composites` (`energy_bank`,
`energy_drain`, `energy_restore`, `energy_version`, `hr_load_z`) and
`grid_daily_composites.energy_eod`. Hour h of day D is the day's
`energy_bank_v3` run with D's own inputs cut at the end of the hour:
- active kcal so far, from `grid_hourly_measured` (hour 23 of a completed day
  uses `daily_scores.calories`; `kcal_reconciled` marks a differing sum);
- the sustained HR load of D's awake window so far.

The load is computed by stress formula 4 on the same read-only core as the day
writer (`sustainedHRLoadCore`, no decision-journal rows).
`energy_bank_v3` itself is unchanged; the hour step and drain are the macros
`energy_bank_step_v1` / `energy_bank_drain_v1`.

Hours that end before the awake window starts are `sleep_pending`: they have no
drain or restore and show yesterday's `energy_eod`, or the day's incoming bank
when there is none. Formula revisions below 6 write no hourly energy
(`energy_formula_unsupported`).

Invariants, checked on a full-history copy of one profile:
- `energy_eod` equals the day bank;
- hour 23 equals the day bank when the awake window ends before midnight
  (otherwise hour 23 has `window_continues`).

The grid identity carries the energy formula version and default coefficients
and depends on the sustained phase. A dirty date up to 56 days before the
settlement cutoff (the alpha factor reads 56 days) rebuilds the grid from the
cutoff. A sleep-goal change marks max(effective date, today-7) dirty.

## Unified grid rule 3: day stress

Grid rule 3 adds day stress: the heart rate of quiet awake hours against the
person's own resting norm of such hours, per wall hour
(`grid_hourly_composites.rest_hour`, `stress_z`, `day_stress_so_far`) and per day
(`grid_daily_composites.day_stress`, `rest_hours`), `stress_version = 1`. Stress
formula 4, `sustained_hr_load`, energy and the decision journal are unchanged;
this is a separate series. Thresholds were measured on four profiles and
approved by the owner on 2026-12-16 (plan phase 3, sections U0/U0b).

Macros (Go only resolves awake windows and writes, `grid_stress.go`):
- `grid_hour_hr_estimate_v1`: the hour estimate of every awake window, as Go
  `HourlyHRSeriesForAwakeWindow` (minute median → 5-minute bucket median → hour
  median, coverage from 3 buckets). Samples are cut by instant to
  `[awake_start, awake_end)`; Go compares date strings, so the two can differ
  only on boundary hours with archived XML rows whose offset is not the
  profile's. Awake windows are those of formula 4 (wake resolver, imputed
  07:00–22:00 without a night; a window can end after midnight).
- `grid_rest_hour_v1`: a rest hour has a covered estimate, no workout overlap
  including 30 minutes after it (true instant overlap; `stress_workout`), and
  fewer than 1000 physical steps in its wall hour (`stress_movement`). A missing
  step row is 0 steps only if the awake date has any step row; otherwise no
  hour of that window is a rest hour (`stress_missing_steps`).
- `grid_rest_baseline_v1`: base days are days with ≥ 3 rest hours. Full norm:
  ≥ 7 base days in D−29..D−7. Center = median of day medians; spread = 1.4826 ×
  the weighted median of |hour − center| over all base rest hours (weight
  1 / rest hours of the day), floor 3 bpm. Without a full norm, a preliminary
  one from ≥ 3 base days in D−29..D−1 (`stress_preliminary_baseline`, no badge).
  Neither: `stress_cold_baseline`. Receipt in `grid_daily_baselines`
  (`rest_hr_center`, `rest_hr_spread`, `rest_base_days`, `rest_base_hours`,
  `rest_base_kind`, `stress_p90`, `stress_p90_days`).
- `grid_stress_hour_z_v1`, `grid_day_stress_v1`: z = (estimate − center) /
  spread; index = 100 × share of rest hours with z > 1, from 4 rest hours, else
  NULL with `stress_data_accruing` (window not ended) or
  `stress_insufficient_rest_hours`. Never 0 for missing data.
  `stress_elevated` (full norm, index exists): ≥ 2 rest hours with z > 2, or on
  a completed window the index above 0 and above the 90th percentile of the
  completed full-norm indices of D−60..D−1 (`grid_stress_p90_v1`, ≥ 20 days).
- `grid_stress_spine_v1`: hours are the real local hours of D (23 on a
  spring-forward day; on a fall-back day the repeated hour is one row at its
  later instant with `stress_dst_repeated_hour`). An hour of D shows the slot of
  D's own window that starts in it; other hours have no z
  (`stress_outside_awake`). Hours of D's window after midnight count only in
  D's day value. `day_stress_so_far` is the index over rest hours complete at
  the end of the hour (a slot is complete once it ended or its window ended),
  so on a day whose window ends before midnight hour 23 equals the day. Today:
  completed hours only; the day value stays NULL until the window has ended.

Stress flags all start with `stress_` and are appended without repeats; flags
of earlier rules are not touched.

Dirty dates and settlement: a new workout, or one whose times moved, marks
local(start)..local(end + 30 min) dirty in the same transaction as the upsert
(old and new range), plus the day before when the start lies inside that day's
awake window (unknown window: before 06:00). An identical resend marks nothing.
`POST /health/workouts` still starts no refresh, report or push; the next
derived-state pass picks the dates up from the journal. Step and heart-rate
samples early on D+1 inside D's window mark D the same way. A dirty today also
rebuilds yesterday (its window may end today). The day stress reads its inputs
live over [from−89, to+1], so a dirty date up to 90 days before the settlement
cutoff rebuilds the grid from the cutoff.

Versions: grid rule 3 (identity carries the stress parameters), schema
contract 34 (additive nullable columns; gate migration and the five dbt
workers at deploy). After `migrate-contract` an image on contract 33 no longer
passes the audit: roll back with a contract-34 image that has the stress writes
off (`gridStressWriteEnabled`) and grid rule 2. Checks:
`TestGridStressMatchesReference` (every hour, baseline, index and badge against
Go `HourlyHRSeriesForAwakeWindow` plus the measurement reference),
`TestGridStressLeavesOtherLayersUnchanged`, `TestGridStressTodayCompletedHoursOnly`,
`TestGridStressDSTSpine`, `TestWorkoutMarksGridStressDatesDirty`.

## Unified grid rule 4: stored readiness and illness

Grid rule 4 (schema contract 36) adds `grid_daily_readiness`: for every date the
grid pass rebuilds, up to today, the morning readiness the briefing scores for
that date. The input is built by the briefing's own reader
(`rawMetricsFromDailyScoresContext` + `morningReadinessInput`) and evaluated by
the readiness macro of `ScoreVersion` directly (no worker publication, no
decision journal). The row keeps raw and display score, status, confidence,
cap, components, the night values of the date, the display-only latest nights,
the exact receipt and `provisional` (today). The same pass writes
`grid_daily_illness` for every rebuilt date including today.

Inputs that change today's result mark their date dirty in the same
transaction as the write: a check-in answer (its date), `preferred_sleep_source`
and `timezone` (`today - 7`, the earlier of both zones), admin `energy.*` and
`chronic_load.*` settings (`today - 7`), and a workout whose stored content
changed.

Check on the full copy of all five profiles (17.12): today's row equals the
live briefing; illness matches the prod measurement (admin 11 high, 78
moderate); readiness equals `daily_scores.readiness` except 16 of 4807 admin
days, where the history reader differs from the morning reader (duplicated
night summaries summed by the history reader; two-source nights without stages,
issue #77). Cost: rows are still computed per date with the briefing's own readers. A
range of at least 14 dates reads its nights once (back to 460 days before the
range, for the latest-night search) and computes each date's illness
heart-rate load once, so neighbouring dates share them; shorter ranges read per
date. On the full copy the history rebuild of the largest profile takes 11 min
(per-date reads: 24 min; grid without readiness: 4 min) and the
yesterday+today pass about 3.5 s (was 2.9 s); rows are identical to the
per-date path on all five profiles (`TestGridReadinessBatchMatchesPerDate`).
Most of the remaining time is the illness evidence of each date.

## Unified grid rule 5: stored energy verdict

Grid rule 5 (schema contract 37) adds `grid_daily_verdict`: for every date the
grid pass rebuilds, up to today, the verdict of `grid_energy_verdict_v1` over
the grid hours (morning capacity of the day, bands from the mornings of the 180
days before), with the day's stress flags from `daily_scores.stress_flags`
(without the retired `parasympathetic_rebound`) and the stored illness of the
day (`grid_daily_illness`) as safety inputs. The row keeps the verdict, reason,
morning capacity, band mode and thresholds, the flags and illness applied, and
`provisional` (today). A day without a usable morning (held night, stale bank,
before the first awake hour) has no row.

Readers: the energy history reads the stored rows for all dates, today
included (today without a row keeps the verdict the briefing wrote to
`daily_scores`); the briefing reads the stored row of the bank's day and runs
the macro with its live inputs only when there is none.

Changes against rule 4: past days now take their stress flags (before: none).
On the full copy of five profiles the history verdicts are unchanged except 4
admin days with `recovery_debt` (`moderate` → `active_recovery`). Today takes
the day's stored flags instead of the latest bank snapshot's (on the copy they
differed on 1 of 151 live days).

Dependencies: a date's bands read the 180 mornings before it, so a correction
up to 181 days before the settlement cutoff rebuilds the unsettled days
(`gridVerdictSpilloverDays`). Writing the whole history of the largest profile
takes about 5 s.

## Unified grid rule 6: stored sleep regularity and balance

Grid rule 6 (schema contract 38) adds `grid_daily_sleep`. For every date the
grid pass rebuilds, up to today, it stores the Sleep Regularity Index of
`sleep_regularity_result` (formula 3) anchored at that date: the 14 completed
local days before it, from the non-midnight sleep points in their recorded
wall-clock minute. The row keeps the value, the nights and the status
(`insufficient_days` or `available`), the preferred sleep source applied,
`rule_version`, `provisional` (today) and `computed_at`. In the same step the
pass recomputes and saves the sleep balance snapshots
(`sleep_duration_balance_snapshot`) of the unsettled dates (today − 7 .. today);
settled snapshots stay with the balance journal drain, as before.

Readers only select:

- The briefing reads the stored SRI of its date. Before the pass wrote today's
  row it computes today's value without a decision receipt; a past date
  without a row has no SRI. Before rule 6 the briefing computed the SRI on every
  call, anchored at the current time whatever date it showed, and wrote
  `sri_day`/`sri_window` receipts when capture was on.
- `GET /api/sleep/balance` reads the saved snapshot. A date without a snapshot
  of the current algorithm is computed and not saved. Before rule 6 every read
  saved the snapshot. Since reads no longer recompute, a sleep goal
  saved with a past effective date marks every balance window from that date
  through today in the balance journal, so the drain recomputes the saved
  snapshots older than the unsettled week too.

The writer reads `metric_points.qty` (REAL) through its text form, as the Go
reader does: the exact single-precision value can round to another minute
(5.075 h is 304.5 minutes as text, 304.49999 exact).

Checks on a full local copy of five profiles: the stored SRI equals the live
computation anchored at the date on every checked date (every 7th date and the
last 30 days: 1499 dates, 407 with a value, 0 differences). Writing the whole
history takes 60 s for the profile with 4807 days and 15 s for 4105 days. The
step adds about 0.1 s to a pass of yesterday and today (balance of two dates
and SRI). Saved balance snapshots equal a fresh computation on the last 8 dates.
The settled-date limit is unchanged: a sleep goal, time zone or preferred
source change rebuilds from today − 7, as for Energy.

### Rule 6, second part: the briefing Energy bank from stored rows

The formula 4 bank (`energy_legacy`, "model A") is retired. Before, every
briefing evaluated it in SQL and wrote an `energy_legacy` decision receipt, and
every derived-state pass rendered one more full briefing only to write
`daily_scores.energy_capacity/energy_eod_current/energy_drain/energy_verdict`.
Now:

- The briefing bank exists under the same rule (a positive readiness and a
  measured last night) and only with an energy snapshot of the day; without a
  snapshot there is no bank, as with a stale one. Capacity, current, drain,
  flags and verdict come from the snapshot and the grid verdict, as before.
- Strain is the stored day load of the bank's day (`grid_daily_composites`:
  `load_pct` rounded, else `load_f4`, the same formula as formula 4's strain).
  For today that is the load of the latest measured hour; before, a last hour
  still accruing (no load yet) left formula 4's own number. Stress is the grid
  night stress, the HRV z the stored night z. Both are 0 where the grid has no
  value, which is what formula 4 gave there (no steps, kcal or night z). The
  historical daily insight reads them from the grid rows of its own date too
  (they enter the AI evidence line); the two reads are independent, so a
  failed load read does not drop the night stress.
- Nothing writes `daily_scores.energy_*`; the rows stay as frozen history
  (`archived_legacy_energy_eod_v1`). The day verdict history no longer falls
  back to `daily_scores.energy_verdict` for today: it reads only
  `grid_daily_verdict`. The briefing no longer reads the 28-day step and kcal
  means.
- The formula 3/4 macros stay for the archived model and the replay of old
  receipts.

Grid rows and the schema contract are unchanged by this part. On the full
copy the briefing of every profile and the historical daily insight of 40
dates per profile (200) are identical to before, except today's strain on one
profile, where the last hour was still accruing (36 from formula 4, 40 from the
stored day load). That comparison did not cover the bank strain and stress of
the historical insight, which the first version left at 0; review found it,
and `TestHistoricalBankSignalsFromGrid` now covers it.

Saved balance snapshots are served as they are, so every input change must
reach them: a sleep period (balance journal, as before), a sleep goal with a
past effective date and a tenant time zone change (both mark the balance
journal from the first affected snapshot through today), and a grid rebuild
that covers a saved settled snapshot (recomputed in the pass; the grid rule 6
full rebuild therefore repairs every snapshot inherited from the
compute-on-read era once: 2740 snapshots in 19 s on the largest copy).

Not changed: the sleep-rollout serving lane (`HEALTH_SLEEP_SERVE_ENABLED`,
`HEALTH_SLEEP_GO_PROJECTION_ENABLED`, both off in production) still computes
its current bank on read.

## One device per vital, week shift and sleep balance (grid rule 16, 2026-12-22)

Stage 4 of `docs/ai-plans/2026-12-22-lead-device-and-norms.md`. The readiness
formula, the insight formula and the schema contract do not change; the inputs do.

- `grid_device_nights` rule 4 adds the wrist temperature (channel `wrist`);
  `night_device_pick_v1` rule 2 picks breathing, SpO2 and wrist temperature too.
- An `insight_day` receipt carries the nights of one device per vital, the one its
  latest night is read from. Each night is one value (the device's own mean, or its
  last temperature) instead of raw points; without device nights the raw points are
  read as before.
- `week_shift.min_baseline` is 7 (was 2), as in `device_norm_v1`: with 2 the first
  nights of a new device made a shift of their own. The policy revision changes, so
  the tenant dbt workers must be redeployed with the release.
- The briefing's resting heart rate window is one device's.
- A balance period whose episodes came from another device than the one its night is
  read from is counted from that device's stages. The grid pass rewrites every saved
  snapshot once.

## Pulse and source of a workout (schema contract 49, 2026-12-23)

- `workouts.source_name` is the app or device that recorded the workout, sent by
  newer iOS builds as `sourceName`. The workout card shows it.
- A workout without a pulse of its own (a ring's walk) takes the average a watch
  measured meanwhile (`workout_pulse_v1`): at least three readings and one per ten
  minutes. `workouts.pulse_source` names that watch and is NULL for a pulse the
  workout reported. Peak and zones stay empty: sparse readings miss them.
- It is filled when the workout is saved and by every dirty-date repair for the
  last 14 days, so the readings may arrive later. Older workouts are not touched.
- Contract 49: redeploy the tenant dbt workers with the release.

## Form of address (2026-12-26)

The setting `reader_gender` (`masculine`, `feminine`, empty by default) lets the AI
notes and the card of the day use the past tense about the reader in Russian and
Serbian ("ты спал", "spavala si"). Without a choice they keep avoiding a gender. The
other gender is rejected when a text is written and again when it is read; the
stored note says which one it was written for. The choice is part of the cache key
only when it is made, so nothing is written anew for a profile without one, nor for
English.

## Free notes of a night, a recovery and a workout (2026-12-26)

No schema contract, grid rule or calculation changes. These three notes are written
anew (`note-author-v5`, `workout-note-v2`); the note of the energy keeps its rules
and holds no numbers. The morning report shows the same texts.

- The rule of these notes is a clear conclusion. The writer sees the whole picture:
  the values beside the usual ones and the mean of 7 days, the lengths of up to seven
  latest nights, yesterday's day, the sports of the last two days and an answer of
  the person that speaks against the night.
- The server draws the conclusion (`internal/dayfacts/night_takeaway.go`). Rest is
  judged by the length and the pulse in sleep together: a single short night with an
  ordinary pulse proves nothing, a run of them does; pulse and variability that
  disagree give no conclusion. A night counts as short or long from 45 minutes, the
  pulse as different from 3 beats, the variability from 10 %. A night that is not
  over is not judged by its length. The writer may say it in its own words and
  anywhere in the text.
- A likely cause may be named, and numbers support the conclusion.
- The language is plain and neutral: short sentences with sleep, the pulse or the
  workout as the subject, no imitation of small talk.
- The checks (`internal/ai/note_free.go`) guard the truth: numbers that were given
  and belong to their measure, the direction of every comparison and of the
  conclusion, periods, illness and danger, advice, the gender of the reader. They no
  longer look for words of a report, words of a cause or a conclusion in the last
  sentence. A walk may tell of three measures.
- The stored answer keeps the values it was given (`values` of
  `AIInsightSlotResponse`, written by the server), so every reader accepts them.
- The note is written anew when a value it can show changes.

## Numbers in a workout note (2026-12-26)

No schema contract, grid rule or calculation changes. The notes of recent workouts
are written anew (`workout-note-v1`, part of their cache key alone); the notes of
sleep, recovery and energy keep their rule of no numbers.

- `internal/dayfacts/measures.go` prepares each measure as ready text: this
  workout, the previous one of the kind, the range of the last five and where this
  one stands. Duration, energy and mean pulse for every kind, the highest pulse
  except for calm kinds, distance only for kinds that aim at one, pace on foot and
  speed on a bicycle. A range needs three earlier values.
- Every note ends with a conclusion, and the server draws it (`sessionTakeaway`):
  length, mean pulse and pace beside the usual ones, or beside the previous workout
  while there are fewer than three, say whether it was a bigger load, more intense,
  calmer, easier at the same pace or the same as ever. The mean pulse stands for
  intensity. Without a value to compare there is no conclusion. `takeawayProblem`
  requires it in the last sentence, in words, and rejects the opposite direction.
- The model copies, it computes nothing. `measureProblem`
  (`internal/ai/note_measures.go`) rejects a number that was not given, one told of
  another measure, an earlier value told as this one, minutes turned into hours,
  and more than four measures (two for a walk).
- The stored note keeps the values it was allowed to hold (`values`), so the check
  on every read accepts those of earlier workouts too.
- A workout that does not differ from the earlier ones still gets no note.

## What a workout note tells (2026-12-26)

No schema contract, grid rule or stored value changes; the notes of recent
workouts are written anew (`note-author-v4`).

- `workout_pulse_shape_v1`, read when a note is written: a calm start, where the
  pulse stood highest and whether it fell quickly after that. It needs dense
  readings of one watch (two a minute in four fifths of the minutes, at least 20
  minutes) and does not look at the kind of sport. Walks and calm kinds (yoga,
  stretching, cooldown) do not tell of it. The note waits up to 30 minutes after
  the workout for the readings.
- Pace and distance are compared only for kinds whose aim is a distance
  (`covers` in `internal/dayfacts/note.go`), so never for a game on a court.
- Weeks in a row are counted (second to seventh); a break is told of only in the
  first two weeks after it. A sport other than walking is "the longest" from four
  earlier sessions and 10 % above the usual length.
- Steps of the hours a sport touched do not make a day of much walking: the steps
  fact is left out unless the rest of the day is above the usual as well.
- Every HealthKit workout type has a label. A name without one (`Workout`,
  `Other`) may cover several sports and is compared with nothing.

## 2026-12-27 · Every reader of sleep duration takes `grid_sleep_days`

Step 5 of the plan [“One place per metric”](ai-plans/2026-12-27-one-place-per-metric.md).

- **Day conclusion** (`gridConclusionRuleVersion` 2 → 3): judges the night (`night_hours`), not the day total with naps. A day total with no night makes no sleep claim.
- **Recovery targets** (`recovery_stability` formula and feature 4 → 5): read the sleep of the day through `dailySleepSQL`; the maths is the same. The `recovery` phase now runs after `baseline` (graph edge and repair lanes).
- **MCP `get_sleep_summary`:** the row of the date, with `night` and `nap` added.
- **Personal patterns** (`insight_patterns_v1`): the nights of `leadNightsSQL`, as the usual-duration comparison.
- **Low-sleep question:** a disagreeing device is found in `grid_device_nights`, not in the hourly totals.
- **Briefing night series:** a date with a sleep day never keeps the sent night total.

A date without a row of `grid_sleep_days` (not computed yet) keeps the earlier value.
