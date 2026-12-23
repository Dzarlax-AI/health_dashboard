# Plan: Readiness v5 — night window for heart rate and HRV

**Revision 3 · Implemented and deployed (formula 5 on production since 2026-12-10, #442, #452) · Decisions O1–O10 approved by the owner 2026-12-08 · Codex review rounds 1–2 taken into account (§13)**

Base: `origin/main` @ `b926932a`. Grounds: [audit remediation plan](2026-12-08-science-audit-remediation.md) (stage 4: D-5, D-6, `hrv P1`, `hrv P7`; stage 5: baselines by date, D-7, items on plausibility and partial day), [HRV/RHR/readiness audit](../science-audit/hrv-rhr-readiness.md), [test bench protocol](../science-audit/stand-protocol.md).

`file:line` references are given for `b926932a`. Marks in the text:
- **[assumption]** — an assumption; the first unit checks it;
- **[production]** — a fact the lead checked on production 2026-12-08; not rechecked here.

## 1. Goal, scope, acceptance

**Goal.** Morning readiness for date D compares like with like: heart rate and HRV of the night that ended on the morning of D, against a personal baseline of the same night values from past nights. Daytime points do not affect night values. After a night is complete, its values change only if new or corrected data of that same night arrived.

**In scope:**
- night values of heart rate and HRV in dbt — one value per night and channel;
- readiness formula 5 (`ScoreVersion` 5) on these series: morning, history, cold path, `today_briefing` receipts, the "What affects the score" explanation, the morning report;
- headline (`headline_v1` → a variant for v5) — only if O5 = "yes";
- the latest night value with a date for display;
- optional API fields, ru/en/sr texts, documentation, test bench, release.

**Out of scope (explicitly):**
- Energy (`hrv_z`, gate D-15), illness signals, Acute Risk, redesign chips, briefing trends, metric monitor (§5);
- median/MAD, ln SDNN, spread floor (stage 5, D-19);
- RMSSD from raw intervals (`hrv P12`);
- restoring sleep episodes from raw stages — a separate plan (O7).

**Acceptance:**
1. Invariants I1–I3 (§9) hold in tests. There are no unexplained changes in the as-of replay.
2. The "morning minus full day" shift for each v5 channel fits within a tolerance set in advance (N3).
3. A missing night does not switch on a cap, penalty, debt or substituted value; the score is computed from the available components with the label "from 2 of 3" (O9 = a).
4. Thinning criteria K1–K3 (`stand-protocol.md` §6) are passed.
5. All new response fields are optional. `make contract-check` is green, the existing client fixture decodes.
6. Release and rollback are confirmed by the checks of §10, not by the absence of errors.

## 2. How it is now (with evidence)

- **Morning.** `morningReadinessInput` (`internal/storage/readiness_score_sql.go:261`) takes `RawMetrics.RHR`/`HRV`. The first element is today from `freshDayFromRaw(D)` (`briefing.go:63–65, 83–84`): `AVG(qty)` of all `quality='ok'` points for text date D (`briefing.go:1310–1315`). In the morning this is almost only the night. The heart rate signal is `resting_heart_rate` (Apple RHR), not `heart_rate`.
- **Cold path.** Without a `daily_scores` row, `rawMetricsFromPoints` is used with the same daily means (`briefing.go:320–322`).
- **Baseline and history.** `readinessSourceMaps` gives the full-day mean for each date (`briefing.go:1069–1072`). `readinessHistoryInputs` and `calendarAlignedValues` (`briefing.go:1128–1160`; the same in `cache_maintenance_phases.go:437–439`) put them into an array of "today + 29 days". Positions 1–7 are "recent", 8+ are baseline, a component needs n ≥ 9 (`readiness_score_v4.sql:43–47`).
- **Result.** The morning "today" (the night) is compared with a baseline of full-day means. **[production]** For the owner night heart rate is 53–60, Apple's daily RHR 64–68; on 2026-12-08 this gave +9.5. Same with HRV (`hrv-rhr-readiness.md`, F6 — "error").
- **HRV caps.** `Provisional` is taken from the evidence confidence (`readiness_score_sql.go:269`): confidence is `provisional` if there are < 4 points (`readiness_evidence_v1.sql:66`). v4 checks `hrv_provisional` before `hrv_sparse` (`readiness_score_v4.sql:75`), both cap at 65. `MinSleepWindowHRVSamplesForFullConfidence = 4` (`internal/health/readiness.go:89, 174`) is a threshold on the number of points **per day** (`briefing.go:1312`); there is no sleep window in it.
- **Renormalization.** A missing component drops out of both numerator and denominator (`readiness_score_v4.sql:61–72`). The score = the weighted mean of the available z. If a component above average drops out, the score falls — with no cap at all.
- **Other paths with the same inputs:**
  - `semantic_readiness_score_v1.sql:45` accepts only formulas 3/4;
  - `today_briefing` receipts are stamped with `ScoreVersion` (`daily_decision.go:95`);
  - `readiness_baseline_state_v1.sql:10` counts the baseline n as `total − 7`, which is wrong for calendar windows;
  - `headline_v1.sql:16–42` allows a baseline of 2 values (`nb>=2`) and names the signal `resting_heart_rate`;
  - the explanation returns the heart rate and HRV value only if the component contributed (`readiness_explanation_build.go:233–249`);
  - "latest with date" exists only for the score, not for components (`latest_values.go:22–45`).
- **What is reused:**
  - `semantic_hrv_observation_v1.sql:20–30` — HRV point eligibility rules: quality, units, method `sdnn`, time precision, conflicting duplicates;
  - `semantic_hrv_night_v1.sql` — points inside sleep intervals, interval observations only when fully contained;
  - `insight_night_series.go:28–75` + `insight_night_vitals_v1.sql` — Go fetches the points of the main episode, dbt computes; comparison by `metricInstantSQL`, dedup of UTC/local records. This path does **not** prioritize device sources;
  - `baseline_hr_overnight.go:11–23` — median heart rate over the 3 h before waking, computed in Go. The window is compared as text (`:55–62`).
- **Night and episodes.** The night source is chosen with the user's preference (`completed_night_sleep.go:202–225`). The coverage window is local noon to noon, the key is the wake date (`completed_night_sleep.go:123–141`). The night's episodes are rewritten wholly on a new commit (`sleep_duration_balance.go:191–202`); they have no nap flag. The native stage model picks one session and drops ambiguous ones (`native_sleep_interval_v1.sql:29–49`). So empty stages may mean "ambiguous", not "no stages".
- **Recompute.** Nobody calls `HasStaleScores` (`scores.go:102`) on production. The recompute is started by the calculation identity of cache maintenance, which includes `ScoreVersion` (`cache_maintenance.go:103`): the readiness phase writes `daily_scores.readiness` and `score_version` (`cache_maintenance_phases.go:457–477`). Publication by the worker is a separate process. The worker checks the schema version and checksum (`tenant_aggregate_worker.py:1001`). It blocks receipts of an unsupported formula and returns them to the queue after an update (`:1526–1534`).
- **Data [production, 30 days, 4 profiles]:**
  - `heart_rate` — a point every ~4–5 min, 250–435 per day;
  - SDNN — 8–12 per day, ~4–5 at night; there are outliers of 145/172 ms against the usual 30–40;
  - episodes: for the owner since 2026-07-22, for others since connection;
  - PR #437 (outlier check at ingest) is not yet in main.

## 3. How it should be

### 3.1 Night (reproducible definition, O2)

1. **Key** — the canonical wake date D (`completed_night_sleep.wake_date`, the profile's noon-to-noon window).
   **Amendment 2026-12-10 (after release).** In the morning, before the noon confirmation of the night, the night row is `partial` and there are no episodes yet; without an amendment the morning score had no night heart rate and HRV, and therefore no score. A plausible `partial` night is allowed as preliminary: its episodes are built from the owner's stage intervals inside the covered window (a gap > 30 min splits a session), then the same rules apply; after confirmation the value is recalculated. A `complete` night without episodes still has no value (history is not rebuilt).
2. **Sleep window owner** — the source and epoch of the `completed_night_sleep` row of night D. The user's preference is acceptable here: it chooses whose sleep record to trust, not whose heart rate to take.
3. **Anchor** — the owner's longest episode with `capture_state='complete'`; on a tie, the earlier start, then `episode_id` (as in `insight_night_series.go:56–64`).
4. **Segments.** Every other complete episode of the same owner with key D is classified by the gap to the nearest already included part, in either direction:
   - gap ≤ 60 min — part of the night (awakening during the night);
   - gap > 3 h — a separate sleep (a nap during the day or evening), not in the window and does not affect the night;
   - gap from 60 min to 3 h — **indistinguishable** (it can be an evening nap that ended 90 min before the anchor, or a long awakening during the night). The night has no value, reason `ambiguous_segment`. A night is not counted by one half.

   The thresholds are a priori. The native model already splits sessions at a gap > 30 min (`native_sleep_interval_v1.sql:29–33`). The share of `ambiguous_segment` is a reference metric of the test bench.
5. **16 h limit.** Segments are attached by increasing gap, in a chain. If a segment with a gap ≤ 60 min does not fit into 16 h, the night has no value (`segment_cap_conflict`). This holds even when either side fits on its own but not both together. The rule will not choose "which half to keep".
6. **Overlaps** are merged (`range_agg`).
7. **Stage attribution is per segment.** The stage model returns only the winning session (`native_sleep_interval_v1.sql:29–49`) and does not suit both halves of a split night. So the macro itself takes the owner's raw stage points (`sleep_deep/rem/core/unspecified/awake`: start and duration) and assigns each interval to the segment it lies inside by instants.
   - A segment is attributed if stage intervals cover ≥ 90% of its duration. The segment window = sleep minus `awake`.
   - The source writes only `sleep_unspecified` for the whole night, or no stages at all (a coarse source) — the window = the whole segment.
   - At least one included segment is not attributed while the night has stages — the night has no value, reason `partial_stage_attribution`.
8. **A night counts** when `capture_completeness='complete'` and `duration_assessment='plausible'` (as `insight_night_series.go:52`).
9. **Coverage** is measured in elapsed hours from the start of the window (by UTC instants), not in local clock hours. An hour repeated or skipped at DST does not distort coverage.

### 3.2 Device choice and point eligibility by channel

- **The device for heart rate and for HRV is chosen separately from the sleep owner (O10).**
  1. Candidates are only devices (the value of `metric_points.source`) that pass the channel minimum on their own for this night (§3.3, §3.4).
  2. Among candidates: priority Apple Watch → other watches → ring; on a tie — more eligible points, then the source name.
  3. A single Apple Watch point does not displace a ring with a full night.
  4. No candidates — the channel has no value.
- **Baseline cohort** = source name + profile epoch + method. There is no separate device epoch: `source_epochs` are date ranges common to the profile, without a device or channel key (`readiness_redesign.go:277`). The epoch is taken by `ResolveSourceEpoch` by wake date (`readiness_redesign.go:1039`). A device change is visible by source name, a period change by the profile epoch.
- **Unknown epoch.** The sentinel `unknown` (a date outside confirmed epochs) is a separate cohort. A baseline does not cross the `unknown` ↔ known epoch boundary in either direction.
- **Consequence for alternation.** If only ring data qualified on a night, the value belongs to the ring cohort, and the baseline is built only from ring nights. Often this means "the baseline is building up", that is, there is no component. That is intended: watch and ring are not mixed.
- **HRV** — only points with `analytic_status='eligible'` from `semantic_hrv_observation_v1`: `quality='ok'`, ms, method `sdnn`, exact time, no conflicting duplicates. Interval ones only when fully contained in the window. The macro's only rule on top of the model: a live point whose only defect is a missing method (`analytic_status='unknown_method'`, `channel='live_unattributed'`, ms, `time_kind` timestamp or interval, a live (`origin='live'`) JSON receipt: `application/json` (before 2026-11-15) or `application/json; metrics-contract=2`, copies of one instant match in value and this is the first copy) is treated as SDNN. The live contract maps only the SDNN identifier to `heart_rate_variability`, and real points arrive as `{qty,date,source}` without `method` and `identifier`; without this the channel is empty on production. An explicit different method is still excluded; the model itself and other consumers do not change.
- **Heart rate** — `quality='ok'`, by instant of time. The UTC and local record of one observation count as one point (as `insight_night_series.go:67–74`). Different values of one device at one instant (a conflicting duplicate) — both points are excluded.

### 3.3 Night heart rate (`night_hr`, O1)

- **Value:** the median of eligible `heart_rate` points in the window. The median is robust to short awakenings and outliers and does not pick an extreme. The same statistic as `baseline_hr_overnight`, but over the whole night.
- **Sufficiency [assumption, N1/N4]:** ≥ 3 h of window, ≥ 24 points, points in at least 2/3 of hourly intervals (by elapsed time). At a cadence of 4–5 min, 3 h give 36–45 points. Failed the check — no value.
- **Alternatives on the test bench:** the mean of the lowest 30-minute window and p10.
- **The signal changes:** v4 took `resting_heart_rate` (Apple's algorithm), v5 takes raw `heart_rate`. The label is "heart rate during sleep", not "resting heart rate" (`hrv P7`).

### 3.4 Night HRV (`night_hrv`, O3)

- **Value:** the median of eligible SDNN points in the window.
- **Minimum:** n ≥ 3. A median of three withstands one outlier, a median of two does not (35 and 145 give 90).
- **Confidence and caps are decoupled.** In the v5 receipt, `NightHRVQuality` (`final` at n ≥ 4, `limited` at n = 3) is for display only. Both caps `hrv_provisional` and `hrv_sparse` in `readiness_score_v5` are removed. The `Provisional` field of a v5 receipt is always `false`, `Samples` takes no part in capping. Reason: there is no "stale" value in v5 (there is night D or there is not), and with a night median and a baseline of the same medians a small n does not mean "not comparable".
- **`suspect` marks:** only `ok` goes into the value. A mark that removed a point can turn a night from n = 3 into n = 2: HRV for D disappears, D drops out of the baseline of later dates.

**Invalidation.** The night value of D changes not only because of `suspect`. Sources of change:
- a late point (including before midnight D−1);
- a replacement or shift of episodes (the night's episodes are rewritten wholly, `sleep_duration_balance.go:191–205`);
- a source correction.

Rule: on any of these changes, the wake date of the **old** window and the date of the **new** window become dirty (on a shift these can be different D), and for each — all dates that use it in the baseline or "recent" (D … D+30), plus the headline receipts of these dates. **[assumption]** U3 checks which of these paths already mark dates dirty (`suspect`, episode replacement, late points) and adds the missing ones.

U3 test: incremental repair after each change gives the same result as a clean rebuild. Separately, the recall of a previously published value is checked: the published decision is replaced, "latest with date" rolls back to the previous night.

### 3.5 No night and "latest with date"

- Without an eligible night there is no value for D. There is no fallback clock window in the score (O6): it would mix two windows in one baseline. D-5 allows such a window only as a marked fallback path with its own cohort.
- **Without a night component — renormalization (O9 = a, approved by the owner 2026-12-08).**
  - The score is computed from the available components (≥ 2, as in formula 4) with the label "from 2 of 3". Fewer than two — "no score" with the last score and its date.
  - The owner explicitly reads the rule "uneven recording does not worsen the score" as: a gap gives no caps, penalties, debt or negative texts. This matches K1 (`stand-protocol.md` §6). The score of a day with a gap can turn out both higher and lower than a fully measured one; with random gaps the mean bias is ≈ 0 (a reference thinning metric, §9).
  - Why not the other options. Substituting z = 0 and a "floor" do not guarantee "not worse than a fully measured day" and break rule 4. The strict option — no current score without any component — the owner rejected: it takes the score away from nights with HRV n < 3 and during HRV warm-up.
  - **Expected availability:** there is a score almost every night with an episode. Heart rate during sleep is almost always there (250–435 heart rate points per day [production]); without HRV the score stays on heart rate and sleep. Nights without an episode and warm-up periods are lost. Exact shares — N4.
- **Latest value with date (display).** The explanation and the readiness response get optional `latest_night_hr`/`latest_night_hrv` `{value, night_date, n, source}`. This is the last eligible night not later than D (the as-of boundary for history), of any age, from the same cohort or with a label of another device. Display only: it does not go into the score or the advice. If there never was an eligible v5 night, there is no field, no 0 and no average.

### 3.6 Baseline

- **The unit is a night.** The series "today + nights over 30 calendar days" — only nights of the same channel cohort: device + epoch + method (D-6). A change of device or epoch starts the baseline over ("baseline building up").
- **Warm-up (D-7):** at least 7 different nights in the baseline.
- **Windows (O4):** "recent" = nights of the last 7 calendar days, baseline = nights 8–30 days back, instead of positions 1–7 / 8+. The z math, weights and scale do not change (D-20, D-21).
- **Baseline state in the explanation** is computed over the same calendar windows: a new `readiness_baseline_state_v2`, without `total − 7`.
- **History before episodes:** no values, nothing is substituted (O7).

### 3.7 What it rests on (briefly; no new search)

- One standardized window is needed (Buchheit 2014). Night heart rate and ln RMSSD are reproducible between nights (Nuuttila 2022: ICC 0.97–0.98 and 0.91–0.97) and respond to load (Nuuttila 2022, 2024) — per `hrv-rhr-readiness.md` §2.3.
- Apple Watch SDNN is noisy (MAPE ≈ 29–31%, O'Grady 2024, Bonneval 2025), so a median of ≥ 3 values is needed. Informativeness plateaus at 3–4 values (Plews 2014, Buchheit 2014).
- Manufacturers, by public descriptions (not rechecked in this session): Oura — night minimum heart rate and night HRV; WHOOP — the last phase of deep sleep; Garmin — the minimum 30-minute average per day; Apple refines RHR during the day.
- **Uncertainty:** there are no validations of Apple Watch night values (Dial 2025 did not test Apple and RingConn). The median against a minimal window was not compared on outcomes. The choice is a priori; the test bench checks stability, not accuracy (rule 6).

## 4. Where it is computed

- **Night computation is dbt only.** The macro `readiness_night_vitals_v1` implements §3.1–3.4. The result: value, n, coverage, device, epoch, method, reason for absence, `points_version` (sha256 of the selected points).
  - Go embeds the macro (`experiments/dbt_metrics/readiness.go`, like `ReadinessHeadlineV4SQL`) and executes it when assembling the receipt.
  - The native model `readiness_night_vitals_v1` uses the same text for the test bench, explanations and "latest with date".
  - Nights are computed in one pass over the date range, not per date (memory "fast full recompute").
- **v5 receipt (O8).** Recommendation: night summaries, not raw points. v4 fields + `NightHR`/`NightHRV`: arrays `{date, value, n, coverage_h, device, epoch, method, points_version}`, newest first, 30 days, one cohort. Plus `NightHRVQuality`. The hash covers everything. Raw heart rate points (~100 per night × 31) would bloat the receipt to about 50 KB.
- **Score.** Macro `readiness_score_v5` = v4 + §3.4 (HRV caps removed) + §3.6; renormalization over available components (O9 = a), the rule "≥ 2 components" as before.
  - Formulas 3 and 4 and their fixtures do not change.
  - `hdbt_readiness_decisions.sql:10` — `in (3,4,5)` and a `scores5` branch.
  - `tenant_aggregate_worker.py:53` — `("readiness", 5)`.
  - `semantic_readiness_score_v1.sql:45` — `in (3,4,5)` with parsing of v5 fields.
  - `ScoreVersion = 5`.
- **Go only assembles and reads.** `RawMetrics` gets `NightHR`/`NightHRV`; `RHR`/`HRV` are not touched, other consumers sit on them. Switched:
  - morning (`readiness_score_sql.go:261`);
  - cold path (`briefing.go:320`);
  - history (`briefing.go:1113`);
  - cache maintenance (`cache_maintenance_phases.go:437`);
  - `today_briefing` receipts (`daily_decision.go:95`) — carry night fields at `ScoreVersion` 5;
  - `readiness_evidence_v1` evidence for v5 (present = night D is eligible; `sample_count` = n of the night; `source_date` = D);
  - local receipts (`local_readiness_decision.go:70–78`): a snapshot of night summaries, `VerifyLocalReadinessDecision` for v5.
- **`SCHEMA_VERSION`:** expected without a bump — the model reads tables the worker already reads **[assumption]**, U1 checks. If a bump is needed — the order from §10, variant B.

## 5. Consumers of heart rate and HRV

| Consumer | Where | In this step | Why |
|---|---|---|---|
| Readiness score: morning, cold path, history, cache | `readiness_score_sql.go:261`, `briefing.go:320, 1113`, `cache_maintenance_phases.go:437` | **night** | the essence of decision B |
| `today_briefing` receipts and the semantic reader | `daily_decision.go:95`, `semantic_readiness_score_v1.sql:45` | **night** | stamped with `ScoreVersion`, otherwise they silently diverge |
| "What affects the score" explanation, baseline state | `readiness_explanation_build.go:233–249`, `readiness_baseline_state_v1.sql:10` | **night** | the same numbers as in the score; baseline n by calendar; labels "heart rate during sleep", "HRV during sleep", night date, n |
| Latest component value with date | `latest_values.go:22–45` (now only the score) | **new, night** | rule 4 for components (§3.5) |
| Morning report and AI readiness fields | `internal/notify/report.go`, `internal/ai/morning_payload.go` | **night** (through the projection) | labels and fields only |
| Headline `stress`/`sleep_debt` and the 65 cap | `headline.go:16–21` → `headline_v1.sql:16–42` | **O5** (recommendation: night) | the cap is part of readiness. For v5 — a `headline_v2` variant: night series, baseline ≥ 7 nights instead of `nb>=2`, label `night_heart_rate`. The headline screen changes together — one operation |
| Energy `hrv_z`, gate | `energy_guidance_sql.go:38–40`, `energy_legacy_v1.sql:5–6` | stays | D-15/Q9, stage 6. The stage 5 partial-day rule applies for now |
| Illness (RHR/HRV channels) | `illness_evidence.go:147–150` | stays | stage 4: one illness activation (§7 of the remediation plan) |
| Acute Risk, redesign chips | `acute_risk_writer.go:46–53`, `chip_*` | stays | D-22/Q14 |
| Briefing trends, monitor, cards | `briefing_metric_trends`, `briefing_sections` | stays | the stage 5 rule "a partial day is marked" |

Until stages 4–6, Energy and the monitor show daily values, readiness night values. The explanation labels the window of each number.

## 6. Owner decisions (in plain words)

| ID | Question | Decision / recommendation | Status |
|---|---|---|---|
| O1 | What counts as "heart rate during sleep": the middle (median) heart rate over sleep or the lowest half-hour stretch? | The median; the lowest stretch is an alternative on the test bench (N1) | **Approved** 2026-12-08 |
| O2 | How to assemble a night from pieces of sleep | The longest sleep plus pieces next to it; a nap is not included. In rev. 3 the rule was refined (§3.1): ≤ 60 min — part of the night, > 3 h — a separate sleep, in between — "unclear", and then there is no night value. The refinement only narrows the rule: fewer nights with a value, not different values | **Approved** 2026-12-08 (show the rev. 3 refinement to the owner) |
| O3 | Night HRV — with 3 or more measurements, median; remove both 65 caps for "few measurements" and "preliminary" | Yes; "few measurements" — only a mark | **Approved** 2026-12-08 |
| O4 | "Last 7 days" and "baseline" by calendar — in this same release | Yes | **Approved** 2026-12-08 |
| O5 | The "stress"/"sleep debt" headline also on night values, baseline of 7 nights | Yes | **Approved** 2026-12-08 |
| O6 | Without recorded sleep, take heart rate "from 0 to 6 o'clock"? | No: there is no component; revisit if the test bench shows a loss of > 5 pp of nights | **Approved** 2026-12-08 |
| O7 | There are no nights before 2026-07-22: wait for nights to be restored from stages or release earlier ("no score" on old dates)? | By default wait; finally — after the number of lost dates from N4 | **Approved** 2026-12-08 (by default wait) |
| O8 | Store per-night results in the receipt, not raw measurements | Yes | Lead's technical decision; not approved separately by the owner |
| O9 | One of the three components is missing (heart rate during sleep, HRV during sleep, sleep). **(a)** Compute the score from the two remaining with the label "from 2 of 3"; the rule "uneven recording does not worsen the score" reads as "a gap gives no caps, penalties, debt or bad texts" — the score itself can be both higher and lower. **(b)** Strict: there is no current score, the last score with its date is shown | (a) — more days with a score; (b) — the score never shifts because of a gap, but there are more days without a score (§3.5; exact shares — N4) | **Approved (a)** 2026-12-08: renormalization, label "from 2 of 3" |
| O10 | Take heart rate and HRV from the device that has enough data for this night (watch first), regardless of whose sleep you prefer? Baseline — only from nights of the same device | Yes (§3.2) | **Approved** 2026-12-08 |

A separate "yes" is needed for:
- a full history recompute on production, before the deploy, including a recompute on rollback;
- an aggregated coverage slice of other profiles (D-2), optionally.

## 7. Files, contracts, impact

- **dbt:**
  - new: `macros/readiness_night_vitals_v1.sql`, `models/readiness_night_vitals_v1.sql` (+ `.yml`), `macros/readiness_score_v5.sql`, `macros/readiness_baseline_state_v2.sql`, `macros/headline_v2.sql` (O5);
  - edits: `models/hdbt_readiness_decisions.sql`, `models/semantic_readiness_score_v1.sql`, `macros/readiness_evidence_v1.sql`, `macros/readiness_explanation_v1.sql`, `macros/native_published_decisions.sql`, `readiness.go`;
  - golden v5 in a separate file; v3/v4 fixtures untouched.
- **Worker:** `scripts/tenant_aggregate_worker.py`, `test_decision_queue_formulas.py`, `test_tenant_aggregate_worker_replay.py`, `check_tenant_aggregate_worker.py`.
- **Go:**
  - `internal/storage`: `briefing.go`, `readiness_score_sql.go`, `cache_maintenance_phases.go`, `daily_decision.go`, `readiness_explanation_build.go`, `latest_values.go`, `local_readiness_decision.go`, `local_shadow_readiness.go`, `readiness_evidence_sql.go`, `scores.go`, dirty dates on `suspect` (§3.4);
  - `internal/health`: `types.go`, `headline.go`, `readiness_explanation.go`;
  - `internal/explain`: `readiness.go`, `texts.go`.

  A model of the file set is the formula 4 commit `ef65906e`.
- **API (optional fields only):**
  - on a component: `window`, `night_date`, `sample_count`, `coverage_h`, `device`, `quality`;
  - `latest_night_hr`, `latest_night_hrv`;
  - `components_basis` ("from 2 of 3"), `baseline_warming`.

  `make contract-generate && make contract-check`, `npm --prefix apps/web run contract:generate`, a decoding test of the existing response fixture without the new fields and with them.
- **iOS:** the released app decodes new fields leniently. **[assumption]** If the native screen writes "resting heart rate" as its own string — a `health-sync` edit as a separate task.
- **Documentation:** `docs/CALCULATION_UPDATES.md` (section "Readiness formula 5"), `SCORING.md`, "Readiness Scoring" in `CLAUDE.md`/`AGENTS.md`, `docs/DBT_WORKER.md`.
- **Remediation plan:**
  - stage 5, item "Value of an unfinished day": for heart rate and HRV in readiness this plan replaces it; for the monitor, Energy and findings the item stays;
  - stage 4: readiness takes the night series first.

## 8. Units and models

The lead (Opus) is responsible for briefs, the field contract, diff acceptance, `CALCULATION_UPDATES.md`, the test bench protocol, Codex and everything concerning production. Implementers do not push, do not open PRs, do not touch production or other people's worktrees.

| Unit | Model | Brief (essence) | Done when |
|---|---|---|---|
| U0 | Opus | An addendum to the test bench protocol: I1–I3, N1–N4 with metrics, tolerances and split (§9). Commit **before** the first run | Committed before data |
| U1 | Sonnet | Night macro and model per §3.1–3.4; worker permissions. dbt tests: sleep of two parts + a nap, an evening nap < 2 h, overlapping episodes, a repeated hour in autumn, a skip in spring, a trip across midnight with an offset change, ambiguous stages, a source with only `unspecified`, duplicates by instant, conflicting values, mixed devices, n = 2/3, a 145 ms outlier, a night < 3 h. Rev. 3: sleep of two halves with stages in both (per-segment attribution); an evening nap ending 90 min before the anchor (`ambiguous_segment`); a segment without stage attribution (`partial_stage_attribution`); both sides fit in 16 h separately but not together (`segment_cap_conflict`); sparse Apple Watch data + sufficient ring data (the ring is taken, ring cohort); epoch `unknown` | Tests green on PG17 |
| U2 | Sonnet | `readiness_score_v5`, `readiness_baseline_state_v2`, formula 5 branches (decisions, semantic), `SUPPORTED_FORMULAS`, golden v5. Paired removal tests: remove only heart rate, only HRV — no cap or penalty, the score equals the one renormalized over two components, label "from 2 of 3" | v3/v4 byte-for-byte as before; worker replay green |
| U3 | Sonnet | Go: all paths from §4 (morning, cold, history, cache, `today_briefing`, evidence, local receipts), night batch, invalidation of the old and new window and dependent dates (§3.4), the test "incremental repair = clean rebuild" with value recall, `latest_night_*` with an as-of boundary | Integration tests; one sparse fixture gives the same result in normal and cold read, local replay, the published decision and in the explanation's n |
| U4 | Sonnet | O5: `headline_v2` for v5 receipts; golden v5 | golden v4 do not change |
| U5 | Haiku | API fields, ru/en/sr texts, copylint, contract, web model, fixture decoding test | `make contract-check`, web tests |
| U6 | Haiku | Documentation from §7 from the lead's draft; `CLAUDE.md` → `AGENTS.md` | Lead review |
| U7 | Sonnet (run), Opus (conclusion) | Test bench §9 on the owner's copy | Report on I3, N1–N4 |

Order: U0 → U1 → (U2 ∥ U3) → U4 → U5 ∥ U6 → U7 → Codex (≤ 2 rounds) → the owner's "yes" → release.

## 9. Verification

**Invariants (tests, zero tolerance):**
- **I1.** After night D is complete, we add only daytime points (outside the §3.1 window) of heart rate and HRV for any date. Night summaries, `points_version`, z of the heart rate and HRV channels and the night fields of receipt D are byte-for-byte the same. The score of D can then change only through inputs that legitimately depend on the day (illness, headline by sleep); such changes belong to I3, not to a violation of I1.
- **I2.** With identical **all** effective inputs of the receipt (nights, sleep, sleep quality, illness, headline), the score, band and cap are the same. That is the same hash and one decision — in the Go calculator, in the worker and in the semantic reader.
- **I3 (test bench, as-of replay v5).** For each date of level A, the v5 decision at moment T and on full data are compared. A difference gets a **set** of causes (there can be several), one per changed receipt input:
  - (a) points of night D arrived after T;
  - (b) a past night included in the baseline or "recent" of D changed (late point, episode replacement, `suspect`);
  - (c) the quality of points of night D changed (`suspect`);
  - (d) other inputs changed (sleep stages and duration, illness, headline);
  - (e) unexplained — no receipt input changed, yet the decision is different.

  Criterion: (e) = 0; there are no changes of night summaries or channel z due to daytime points. Actual score changes in points and availability transitions (score present/absent, channel present/absent) are reported separately. Reports prepared before the deploy (`report_history`) are **not used** as the reference for v5 — they were computed with formula 4.

**Test bench** — the `stand-protocol.md` protocol unchanged (a `pre_sweep` copy, levels A/B/C, weekly blocks, one touch of H, advice change metric by direction, thinning T1–T9 and K1–K3). For N1–N3 the period L starts not earlier than 2026-07-22 plus the actual warm-up of each channel. With < 56 mornings in H, the check on H is descriptive only.

| № | Question | Primary metric | Criterion (fixed in U0) |
|---|---|---|---|
| N1 | Heart rate estimator (O1) | On pairs of nights where both estimators give a value on full data: median \|Δ\| when thinning every other point, **separately for even and odd shift**; plus the number of "had a value → no value" transitions | The median stays unless some alternative is better by 0.5 bpm in both shifts without more transitions to "no value" |
| N2 | Comparability of channels over time | For each channel — the paired difference "contribution in the morning − contribution on full data of the same date" in points with **fixed** weights of the full model (15·w·z, w of heart rate 0.25, HRV 0.40, without dividing by the Σw of those present), on a **common mask** of dates where the channel exists in the morning and on full data and in both v4 and v5 | Reporting; the basis for N3. Dropping of another component does not affect it |
| N3 | Is the shift removed | Mean of N2 by channel (heart rate, HRV separately), 90% block bootstrap interval | v5: the interval lies wholly within ±0.5 point for each channel (equivalence, not "includes 0"). v4 — for reference. If v5 fails — analysis before release |
| N4 | Coverage | Paired availability v4 → v5 for the score **and each channel** by phase: before the first episode; channel warm-up (actual, per channel); after warm-up. Within each phase — crossed with the presence of a morning report (yes / no). For days without a report, moment T follows the protocol's level B rule (median T of level A over 28 days of the same day type) | The threshold applies to **all** days after warm-up, with a report and without: score loss ≤ 5 pp; HRV channel loss > 15 pp → revise O3; heart rate > 5 pp → revise the §3.3 thresholds. A channel that never warmed up during the period is a separate outcome "not warmed up" with the number of nights, counted as a channel loss. The "before episodes" phase is the number of the owner's lost dates for O7 |

- **Signal change.** v4 used `resting_heart_rate`, v5 uses `heart_rate`. The N2/N3 difference between v4 and v5 includes both the window change and the signal change. The report states this explicitly; the test bench cannot separate them.
- **For reference:**
  - band and advice changes by direction;
  - the share of nights with n = 3, n < 3 and 3 → 2 transitions after `suspect`;
  - the share of nights with `ambiguous_stage_attribution`;
  - the share of nights where the heart rate or HRV device ≠ the sleep owner;
  - the mean score change on thinned dates (check of O9 = a: expected ≈ 0, without a systematic decrease);
  - the shares of `ambiguous_segment`, `partial_stage_attribution`, `segment_cap_conflict` nights, nights with a device other than the sleep owner and with epoch `unknown`.
- **Slice of other profiles** (only counters of night coverage and n) — after a separate "yes" (D-2). Without it N4 is checked only on the owner, and `CALCULATION_UPDATES.md` says so directly.

## 10. Release, recompute, rollback

**Preconditions:** the test bench passed; Codex APPROVED; CI green; "yes" to the recompute in both directions; a window outside 03:00 UTC.

**Variant A — `SCHEMA_VERSION` unchanged (expected):**
1. Update the five dbt workers to the release image (back up `worker.env`). Check before step 2: every worker's image is the release digest, its `SUPPORTED_FORMULAS` has `readiness` 3/4/5 (checked from the image), logs show `idle` without `tenant_identity`. While the backend is not updated there are no v5 receipts — the new worker behaves as the old one.
2. Backend through the gate, then frontend (steps 2–5 of the workspace `CLAUDE.md`).

**Variant B — `SCHEMA_VERSION` changed:** the regular order (backend through the gate, then at once the five workers). Before release — a rehearsal of migration and rollback on the copy, including the compatibility of the rollback with the schema. Without a rehearsal we do not release.

**Recompute.** The new calculation identity (`cache_maintenance.go:103`) starts cache maintenance at startup: the readiness phase rewrites `daily_scores.readiness` and `score_version`. `HasStaleScores` takes no part. v5 receipts go into the worker queue. The recompute time is measured on the copy before release.

**Completion conditions (per profile, read-only; counters per profile, not per N4, which exists only for the owner):**
1. The maintenance journal shows a completed identity with `Score = 5`.
2. Across all dates maintenance should have rebuilt (including dates without a score), there are no rows with a score (`readiness IS NOT NULL`) and `score_version IS DISTINCT FROM 5`. This catches both an old version and a score without a version. After merging with main (`clearWithdrawnReadiness`), a date that formula 5 does not score stores `readiness = NULL, score_version = NULL`; such rows do not violate the check (revision amendment of 2026-12-10). The numbers of dates with and without a score are compared with the same profile before release (expected changes — from the test bench for the owner; for others — only the absence of unexplained jumps).
3. The queue joined with receipts (`hdbt_decision_queue` ⨝ `hdbt_decision_inputs` on `metric, decision_key, input_hash`) has no pending or blocked `readiness` receipts with `formula_version = 5`.
4. `today_briefing` does not go into the queue (`hdbt_decision_inputs.sql`, queue trigger). So it is checked separately: the input journal has a `today_briefing` receipt for today with `formula_version = 5` and night fields, and semantic replay (`semantic_readiness_score_v1`) reproduces the same score from it.
5. Exact publication match for a **fixed** packet on every profile (the profile's worker): today's morning and the last 7 history dates. For each date there is a formula 5 row in `hdbt_decision_results` with the same `input_hash` as the receipt, and the read returns source `dbt`. A successful response of the Go calculator does not prove this.
6. The `admin` explanation shows "heart rate during sleep" with the night date and the label "from 2 of 3" on a day without HRV. For a profile without nights — "no score" and the last date, without a cap.

**Rollback:** restore `release.env` and `worker.env.before-<sha>`, repeat the deploy steps. The same conditions 1–5 with `Score = 4`, `score_version IS DISTINCT FROM 4` and formula 4. v4 receipts remain computable, 3/4/5 workers are compatible with the old backend.

## 11. Risks

- **Loss of the old score history for the owner (O7)** — the most noticeable effect. Solved by release order; the number of lost dates — from N4.
- **Renormalization (O9 = a)** can lower the score of a day with a gap. The owner accepted this knowingly; it is visible and labelled, there should be no systematic bias (a reference thinning metric).
- **More nights without a value** because of strict night assembly rules (`ambiguous_segment`, `partial_stage_attribution`) — visible in N4 and reference shares.
- **Incomplete invalidation** on an episode shift — closed by the "incremental = clean rebuild" test (U3).
- **Profiles with sparse night recording** stay in "baseline building up" for a long time (7 + 7 nights).
- **HRV at n < 3 drops out more often than we expect** — the weight of heart rate and sleep grows. Visible in N4 per channel.
- **A late `suspect` mark** removes HRV for a past date and changes the baseline of later dates — a chained recompute (§3.4).
- **Double contribution of sleep:** all three components from one night, correlation will grow (Q12/D-20). We measure, we do not touch weights.
- **Different windows on different screens** until stages 4–6 — softened by the window label.
- **Performance:** 31 nights per receipt; nights are computed in one pass, measured in U3.
- **Episode rewrite** on a new night commit changes the window and `points_version` — an expected recompute of the date.

## 12. Approval and log

| Date | Who | What |
|---|---|---|
| 2026-12-08 | Owner | Variant B: a night window for heart rate and HRV, a baseline of night values of past nights, not "yesterday's full day" |
| 2026-12-08 | Lead (Opus) | Revision 1 |
| 2026-12-08 | Codex | Round 1: REVISE (4 critical, 5 warnings) |
| 2026-12-08 | Lead (Opus) | Revision 2: all comments accepted after checking against the code (§13); O9, O10 added |
| 2026-12-08 | Owner | O1–O7 approved as recommended (O7: by default wait for episode restoration, finally — after the number from N4) |
| 2026-12-08 | Codex | Round 2: REVISE (3 critical, 4 warnings); no more rounds, the lead accepts the plan |
| 2026-12-08 | Lead (Opus) | Revision 3: round 2 comments taken into account (§13); O9 rewritten as a binary decision |
| 2026-12-08 | Owner | O9 = (a) renormalization with the label "from 2 of 3"; O10 = yes. Status: approved (O1–O10), implementation not started |
| 2026-12-09 | Owner | "I permit you the recomputes"; night HRV only at n ≥ 3; a device change resets the baseline for 7 nights |
| 2026-12-10 | Lead | Implemented: formula 5 (#442), preliminary night before noon (#452), long deadline for background recompute (#453); deployed with a full recompute of all profiles |

## 13. Response to the Codex review

### Round 1

Each statement was checked against the code at `b926932a`. None rejected.

| Comment | Check | What changed |
|---|---|---|
| C1 N2 checks the wrong invariant | `readiness_score_sql.go:261–275` — the receipt includes sleep, illness, headline; 2 points can change the band | I1–I3 instead of the old N2; breakdown by cause; pre-deploy reports are not the reference (§9) |
| C2 HRV with small n is still capped; renormalization lowers | `readiness_score_sql.go:269`, `readiness_evidence_v1.sql:66`, `readiness_score_v4.sql:61–75` — confirmed | Confidence decoupled from caps, both HRV caps removed (§3.4); paired removal tests (U2); the conflict moved into O9 with options (§3.5) |
| C3 the night is not reproducible | `sleep_duration_balance.go:191–202` (no nap flag), `native_sleep_interval_v1.sql:29–49` (one session, ambiguous ones dropped) — confirmed | §3.1: anchor, gap ≤ 2 h, span ≤ 16 h, merging when the whole segment is allowed, key — wake date, elapsed-time hours; DST and trip tests (U1) |
| C4 no verifiable completion of the release | `HasStaleScores` not called on production; `cache_maintenance.go:103`; `tenant_aggregate_worker.py:1001, 1526–1534` — confirmed | §10: worker check before the backend, completion conditions 1–5 in both directions, variant B with a rehearsal |
| W1 missed consumers | `briefing.go:320`, `semantic_readiness_score_v1.sql:45`, `daily_decision.go:95`, `readiness_baseline_state_v1.sql:10`, `headline_v1.sql:16–42` — confirmed | §4, §5, U3 (one sparse fixture for all paths), `baseline_state_v2`, `headline_v2` |
| W2 source and quality selection | `completed_night_sleep.go:202–225` (user preference), `insight_night_series.go:38` (no device priority), `semantic_hrv_observation_v1.sql:20–30` — confirmed | §3.2: device per channel separately from the sleep owner (O10), dbt eligibility rules, the 3 → 2 transition (§3.4), tests (U1) |
| W3 no "latest with date" for components | `latest_values.go:22–45`, `readiness_explanation_build.go:233–249` — confirmed | `latest_night_*` with an as-of boundary, display only; tests for a gap > 30 days and a profile without episodes (§3.5, U3, U5) |
| W4 N1/N3 pass without evidence | `briefing.go:1069–1074` (`resting_heart_rate`), `briefing.go:1280` — confirmed | N1 on pairs of nights, both shifts, transitions to "no value"; N2/N3 — paired difference per channel in points, equivalence tolerance ±0.5; signal change recorded (§9) |
| W5 N4 hides the loss | protocol §§2–3: L and level A really exclude history before episodes and days without a report | N4 by score and channels in four buckets; O7 is decided by the number of lost dates; caveat "owner only" |

### Round 2

Statements were checked against the code at `b926932a`; none rejected.

| Comment | Check | What changed |
|---|---|---|
| C O9 contradicts the rule "a gap does not worsen" | `readiness_score_v4.sql:61–72` — none of the three rev. 2 options guarantees the rule — confirmed | O9 rewritten as a binary decision (renormalization with an explicit reading of the rule / strictly without a current score) with expected availability; the owner chose (a) (§3.5, §6) |
| C the device epoch cannot be taken from `source_epochs`; ranking before the coverage check | `readiness_redesign.go:277` — no device key; `:1039` — `ResolveSourceEpoch` by date — confirmed | Cohort = source name + profile epoch + method; `unknown` — a separate cohort; only devices that passed the channel minimum are ranked; fixture "sparse watch + sufficient ring" (§3.2, U1); O10 reworded |
| C a split night and a nap are ambiguous | `native_sleep_interval_v1.sql:29–49` — one winning session — confirmed | Per-segment stage attribution from raw stage points; explicit outcomes `ambiguous_segment` (60 min–3 h), `partial_stage_attribution`, `segment_cap_conflict`; a night is never counted by a half (§3.1, U1) |
| W recompute described only for `suspect` | `sleep_duration_balance.go:191–205` — the night's episodes are rewritten wholly — confirmed | Invalidation of the old and new window and dependent dates; "incremental = clean rebuild" test with value recall (§3.4, U3) |
| W I3/N3 mix causes | The receipt includes illness and headline; `15·w·z/Σw` depends on other components — confirmed | I1 — on night summaries and channel z; I3 — a set of causes, including past baseline nights; N2/N3 — fixed weights and a common mask; effects on score and availability transitions — separately (§9) |
| W N4: overlapping denominators | Protocol §2: a day without a report can be in any phase — confirmed | Phases × report presence; T for days without a report by the level B rule; threshold over all days after warm-up; outcome "channel not warmed up" (§9) |
| W release checks can pass vacuously | `hdbt_decision_inputs.sql:48–51` — `today_briefing` is not queued; `<> 5` skips NULL — confirmed | `today_briefing` through the input journal and semantic replay; queue ⨝ receipts with version; `IS DISTINCT FROM 5` over all rebuilt dates; a fixed exact-hash packet on every profile; the same for v4 on rollback; per-profile counters (§10) |
