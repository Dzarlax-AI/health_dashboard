# Remediation plan from the science audit

**Revision 3 · Stages 0–3 done; stages 4–5 partly (night heart rate and HRV in readiness v5, plausibility and incomplete day); stage 6 done (Energy 6, deferred items in §10); stage 7 — four items (the rest in the backlog) · Next in the owner's order 2026-12-11**

Basis: [audit summary](../science-audit/SUMMARY.md), six domain reports (Fable), verification against the code and literature (Opus), [Codex review](../science-audit/review-codex.md). References such as `sleep #32`, `illness M18`, `hrv P5`, `baselines F15` point to an item of a report in `docs/science-audit/`.

**What changed in revision 2.** Revision 1 had 29 forks "A — Fable / B — Codex". Both sides checked it (Codex: REVISE; Fable: "about a third of the forks are imaginary"). Found:
- some of the A variants were assembled from the summary rather than the reports, and disagreed with the reports;
- in six places variant B had been written by the plan's author rather than taken from Codex (D-3, D-17, D-20, D-23, D-25, D-27);
- forks D-10 and D-27 were not forks at all.

**What changed in revision 3.** The owner confirmed the whole §4 package and chose on the six forks of §5. The owner's requirement about users with different recording and syncing discipline was added (rule 7 in §1, §5a); the coverage rule in item 2.1 was relaxed to suit it.

After the review both sides gave a recommendation on every fork. On 23 of 29 they matched; these decisions are moved to §4 as approved and await one common confirmation from the owner. Still open are 6 forks (§5). In addition, the test bench was redone (§3), release dependencies (§7), rollback prerequisites (§8) and about 30 missed items (§6) were added.

## 1. Goal, scope, rules

**Goal.** Remove the found errors from the calculations so that every number and piece of advice rests on comparable measurements, and a data gap never looks like a deterioration.

**In scope:** the dbt and Go formulas from the audit; documentation (`SCORING.md`, `ENERGY_BANK.md`, `STRESS_MEASUREMENT.md`, `CLAUDE.md`/`AGENTS.md`); removal of legacy paths; texts that promise more than has been proven.

**Out of scope:** new features; RMSSD from raw intervals (`hrv P12`, needs an iOS release — a separate plan); enabling `illness_signal` and `HEALTH_INSIGHT_PHRASING_ENABLED`.

**Rules for every item:**
1. A formula changes only after the owner's decision (for §4, one confirmation of the package; for §5, for each fork).
2. A formula change: a new version (`formula_version` / `policy_rev` / `ScoreVersion`), an entry in `docs/CALCULATION_UPDATES.md`, a "what it is based on" block in the explanation, a recompute of history.
3. Consent to a full recompute on prod is taken **before deploying** the change: a change of the calculation identity may start a recompute already at backend startup (§8). A local recompute of the copy needs no approval.
4. The rule "latest value with its date, never 0 or an average" applies on all new paths; an old value is shown with its date but is not passed into advice as today's.
5. Calculations stay in dbt; Go reads and formats. Items living in Go (`quality_audit.go`, `personal_baseline.go`, `stress_validation.go`) are fixed in place or move to dbt along the way.
7. **Uneven recording is not penalised** (the owner's requirement, 2026-12-08). Users wear the watch and sync the phone differently: some take the watch off at night, some sync once every few days. A missed night, a missed day or a late sync must not worsen a score, advice or debt, must not cause alarms and must not leave the screen empty for long. Details in §5a; every change is checked by a thinning run (§3).
6. **Be honest about small n.** The owner has 34 check-ins and one labelled illness episode (`baselines F33`). Sensitivity and PPV are not assessed on this data; the test bench only bounds the alarm frequency and the delay. Many decisions are taken on a priori arguments and the literature, and `CALCULATION_UPDATES.md` says so plainly.

## 2. Accepted by both sides (no forks)

- The basis stays: median and MAD×1.4826, a 30-day window without today, the "two days in a row" rule, resetting baselines by source epochs, Apple Watch priority over RingConn, the 7 h sleep threshold, the SRI formula, NULL instead of 0, no single stress score, non-diagnostic texts.
- The audit's model figures ("33 %", "65 %", "60–90 %", "10–14 false days") are hypotheses; they are not used as justification in `CALCULATION_UPDATES.md`.
- Refuted: "bedtime advice gives 20–45 min less" for the main path. The main path subtracts the buffer and rounds (`worker_insight_decisions_v3.sql:119–128`); the Go fallback branch does not (`internal/insight/present.go:84–94`). The remaining shortfall, by Fable's estimate ≈ 19 min, is measured, not introduced.
- Confirmed by the code: a measurement gap caps readiness at 65, a zero total weight gives 70 (`readiness_score_v1.sql`); the "2 categories 2 nights" rule counts categories by date separately (`insight_candidates_v1.sql:14–24`).

## 3. Stage 0 — test bench (read-only)

**Decided by the review (D-1 = C, D-2 = B):** the questions from section 4 of the Fable reports are run on Codex's chronological test bench. For each question one primary metric, a period and a criterion are fixed **in advance**. The data is the owner's profile; other profiles only with separate permission, computed within the profile and with an aggregated result. The criterion "sign in 4 of 5 profiles" is not used: with a random sign it comes up in 19 % of cases.

**Limits of the "as of the morning" reconstruction (found by both reviews):**
- `metric_points.received_at` is overwritten when a point is resent (`internal/storage/db.go:667–676`) and equals the time of import for XML history (`import_run.go:592`). A filter `received_at ≤ 09:00` loses points that were already there in the morning and does not restore overwritten values.
- The decision moment is not a fixed 09:00 but the actual time of the morning decision (from `report_history`/`notification_deliveries`).
- An honest slice is possible only for the period of live ingestion. The test bench shows the share of reconstructible mornings and the period boundary; history imported retroactively is used only for retrospective comparison.
- The `suspect` marks are already applied to history. Spread and autocorrelation measurements are first done on a copy with the "before cleanup" state restored (`quality='suspect'` → `ok` in the copy).

**Method:**
- Blocks of consecutive days of at least 7 (autocorrelation); the held-out period is split by device epochs, otherwise a change of watch gets mixed with the effect of the variant.
- The final held-out segment is touched once, after all variants are chosen (29 decisions on one profile would otherwise "burn" it).
- "Days with changed advice" are counted with direction (stricter/softer, toward illness/away from it). A metric without direction favours the status quo.
- Replay does not publish inbox/APNs and does not overwrite reports already shown.

**Work:**
1. A snapshot of history (`scripts/bench/`), locally, not in git; a "before cleanup" copy.
2. A mode of calculation "as of decision moment D" from saved input snapshots and reproducible events.
3. A "before/after" report: visible values, flags, Energy verdicts, readiness caps, messages; episodes, delay, days with changed advice by direction.
4. First measurements: the match of `suspect` with illness marks and adjacent measurements; autocorrelation of night HRV/RHR/breathing; share of "out of usual" and Energy verdicts by hour; nights with two HRV sources and the SDNN/RMSSD mix by metadata; "2 categories 2 nights" episodes with different categories; nights with a structural zero of awake; share of `display_bank = 0` and the jump of the morning bank with late kcal; distribution of the raw readiness score and of the score after caps.

**Stage 2 (deterministic errors) does not wait for the test bench:** a "before/after" report on the copy is enough.

## 4. Decisions approved by both reviews (confirmed by the owner as a package on 2026-12-08)

| ID | Decision | Basis |
|---|---|---|
| D-0 | Order: gap≠0 → splitting 3σ → one comparable observation → baselines and estimator choice, then thresholds → Energy | Fable changed position: gap = 0 is an error without thresholds; the composition of the baseline depends on the cleanup |
| D-1 | Fable's questions on the chronological test bench with a metric set in advance | §3 |
| D-2 | The owner's data; other profiles only with separate permission | §3 |
| D-4 | Separate measurement validity, unusualness and tolerance; do not exclude the unusual either from the signal or from the baseline; artifacts by context (adjacent measurements, device change). Move the baseline to median/MAD at the same time (`illness M2`): the median tolerates contamination, mean/SD does not | `baselines F29` proposed as its first option to turn off the automatic cleanup — matches B |
| D-5 | Points inside sleep intervals by instants (not by text local hours); temperature has its own window; the 23–09 HRV fallback window is marked as a fallback | Matches `hrv P1`, `stress §3.13`, `baselines F6`; "noon to noon" is only date assignment |
| D-6 | Observation and baseline are built the same way inside the cohort "source + epoch + method"; SDNN and RMSSD in one average are forbidden; unknown method separately; before this, check the mix by metadata | Equal weighting of hours is acceptable but loses its meaning after the night median |
| D-8 | `week_shift`: coverage first, then variants on date blocks; without SE/√7 (assumes independence); texts by direction; Fable's fallback is to remove `week_shift` from the illness texts or "N nights in a row" | Fable changed position |
| D-9 | `max_jump`: show the jump at once marked "needs confirmation", do not strengthen advice; confirmation is the adjacent channel of the same night (`illness M18`) or the next day (`baselines F10`) | The variants complement each other |
| D-10 | Show the categories for each of the two nights; introduce intersection of categories only if the test bench shows noise | Was not a fork: both variants are Codex's |
| D-11 | The display threshold (1.5), the unfavourable status threshold (2.0, `baselines F7`) and the positive trend (`max(1·SD, min_delta)`, F14) are three separate decisions on the test bench | |
| D-12 | Bring the Go fallback branch to the main policy (`buffer_min`, `round_min`), check rounding around midnight; do not introduce a new formula | Fable changed "error" to "measure" |
| D-14 | Morning Energy advice by morning capacity (bank after sleep before drain); show the rest of the day separately as progress; choose percentiles after the test bench and after D-13/D-16/D-23 | The "same hour" comparison reflects the day's drain, not Recovery |
| D-15 | Energy HRV gates: do not transfer the runners' 7-day protocol; measure contribution and delay on the test bench; remove `push_hard` on high HRV — the source does not support it (`verification-literature` (c) item 4) | Fable changed position |
| D-16 | Sleep stages stay in the description; their influence on advice, Energy (`structure_factor`) and section points is removed consistently | Fable changed position: a personal p10 of a noisy score penalises 10 % of nights by construction; `load #4` allowed "remove" |
| D-18 | SRI is description only; neither 75 nor 80 change the score for now | Fable changed position |
| D-19 | ln SDNN only if it is better on held-out dates of one method; make the spread floor relative and change it together with the scale | Fable changed position |
| D-20 | Do not touch the readiness weights until the comparison with equal weights and the check of the double contribution of sleep and HRV | With 1–5 profiles the weights cannot be assessed |
| D-21 | Readiness bands: first measure the distributions of the raw score and of the score after caps; do not introduce personal quantiles (they set the share of `low` by construction) | Fable changed position |
| D-22 | Acute Risk: label prevalence, forecast quality and influence on advice are different quantities; evaluate on non-overlapping windows or with block bootstrap | |
| D-23 | Energy α: first measure zeros, late kcal, band degeneration; then a test of the normalisation `alpha_factor = 500 / median_56d(kcal)`, clamp [0.4; 2.0] (`load #5`), with a check of a zero median and the first 56 days | In rev. 1 the clamp was wrongly applied to `drain` |
| D-24 | Cycle: only from voluntary `menstrual_cycle_start` marks and with a repeatable effect inside the profile; baseline on the same cycle days (`illness M9`); introduce the temperature threshold floor of 0.4 / 0.8 °C independently of the cycle | Fable had no "channel suppression" |
| D-27 | Now rename the daytime flags to "heart rate above usual", without asserting a cause; the filter for movement, time of day and coverage later, deciding the fate of each flag separately (`stress §3.7`, §3.8) | Was not a fork |
| D-28 | MCP anomalies: for "deviation from the previous norm" only past dates (30 days, median/MAD, minimum 14, threshold 2.5–3 per `baselines F24`); the retrospective in-sample mode only with a caption and a minimum n (max\|z\| = √(n−1)) | |

## 5. Forks decided by the owner (2026-12-08)

Here the recommendations of Codex and Fable differed after the review. The owner accepted the lead's recommendations:

| ID | Decision | Why |
|---|---|---|
| D-3 | **Fable, with a caption.** The user's goal, otherwise 7 h. The API returns the goal source (`user` / `default`); clients write "7 h goal, by default" and offer to set your own | Without a goal the feature would disappear for all profiles except the owner; 7 h is the AASM/SRS population minimum, not an average of the user's data, so rule 4 is not violated |
| D-7 | **Fable.** Baselines of fewer than 7 distinct dates are forbidden at once (state "baseline is building"); 7 vs 14 is refined on the test bench | The limit only removes a noisy conclusion, it gives no wrong number |
| D-13 | **Codex.** Efficiency "unknown" (NULL) in all consumers, including Energy. On such a night Energy computes Recovery without the efficiency component (renormalisation) and shows that the component is missing | Substituting a personal median is substituting an average for a missing value (rule 4) |
| D-17 | **Fable.** Clipping the sleep z to ±2.5 and a ceiling of +1 on the positive contribution — at once (in stage 2 as a separate formula version); exact bounds are refined on the test bench | +15.75 points from a single z is an amplification defect, not calibration; clipping is standard and can be rolled back |
| D-25 | **Codex.** First separate M5 and M6 and check them separately; the channel's role after that | `illness_signal` is off, there is no urgency; per §7 the illness changes are enabled in one package anyway |
| D-26 | **Fable.** Remove `low` from what the user is shown; keep computing it internally so that the test bench sees it | With one episode the test bench will never calibrate a weak level; the acceptable number of false alarms is a product decision |

The original positions of the sides are kept below for history.

**D-3. The weekly sleep debt goal if the user has not set their own** (`sleep #32`).
- **Codex:** only the user's explicit goal; without it do not compute debt, show coverage and duration. A population minimum does not set a personal debt.
- **Fable:** the user's goal, otherwise 7 h (AASM). A personal norm legitimises chronic sleep deprivation.
- Common: the goal is multiplied by the number of **usable measured nights**, not by 7.

**D-7. Baseline minimum before the test bench.**
- **Codex:** compare 2/7/14 distinct dates on the test bench, taking into account coverage and the minimal meaningful difference; change nothing in advance.
- **Fable:** the same form, but forbid baselines of fewer than 7 dates at once: an SD over two points is untenable without any test bench. (Fable's reports disagree with each other on the numbers: `illness M1` — 5/7/7, `baselines F3` and `stress §3.3` — 7/14/14.)

**D-13. A night with zero awake** (a structural zero; `sleep #4` considers the rule an error, `load #3` — supported).
- **Codex:** efficiency "unknown" (NULL) in all consumers; distinguish the absence of an observation from an explicitly recorded zero.
- **Fable:** NULL for display and sleep points; in Energy, the personal median of efficiency with an `imputed` flag so that the bank does not lose Recovery.

**D-17. Sleep z in readiness** (`sleep #14`).
- **Codex:** fit the z clipping, MAD floor and positive z ceiling on the test bench; separately check the double inclusion of today's sleep in the score and the trend.
- **Fable:** baseline minimum in stage 5, but introduce z clipping to ±2.5 and the +1 ceiling at once: an unbounded z gives up to +15.75 points.

**D-25. SpO₂** (`illness M5` — night mean, M6 — cluster of low readings; in rev. 1 they were mixed up).
- **Codex:** separate M5 and M6, check the night mean and the cluster separately, then the common voice and the effect on `moderate`; decide the channel's role after.
- **Fable:** at once lower the role to `support` and move to the share of night readings < 90 % by the priority source (M6); for the mean, remove the absolute 0.7 pp branch or require Δ ≥ 1.5 pp and z ≤ −2 at the same time (M5); thresholds from the test bench.

**D-26. Illness levels `low`/`moderate`/`high`.**
- **Codex:** count episodes, delay and activity-restriction days on the test bench; days without a mark are "unknown"; decide later.
- **Fable:** thresholds from the test bench, but remove `low` from output at once (in the project run `none` is only 16–17 days of 90); target budget 6–8 `moderate` days per year; the first day is observation without restriction.

## 5a. Users with different recording discipline (rule 7)

**Typical scenarios each stage is checked against:**
- the watch is taken off at night 2–4 times a week (charging, discomfort);
- the watch is not worn during the day, only at night, or the reverse;
- the phone syncs once every 1–3 days, night data arrives after the morning;
- a break of a week or more (holiday, broken watch), then a return;
- a device change (new source epoch).

**Requirements:**
1. **Absence ≠ a bad result.** A missed night does not add debt, does not lower readiness, does not reduce Energy recovery and does not take part in an "N days in a row" rule as a deterioration. A gap neither confirms nor resets a series: "two days in a row" is counted over adjacent **measured** dates with a gap of no more than 3 days; with a larger gap the series starts anew without an alarm.
2. **An answer instead of emptiness.** No value today → the latest value and its date (rule 4). A verdict or advice on an old value is explicitly marked as stale and is not worded as today's; after 3 days without data no advice is given on that signal, only the latest value with its date is shown.
3. **Coverage instead of refusal.** Weekly and period quantities are computed over measured days and show coverage ("from 3 nights out of 7"). The "no score" threshold is the minimum for an honest answer, not "almost every day": for weekly debt, 3 usable nights out of 7 (not 5).
4. **Baselines with sparse recording.** The baseline is built over distinct measured dates; if the 30-day window has fewer than the minimum (D-7), the window widens backwards until the minimum is gathered, but no further than 90 days and not across a source epoch boundary. The decision to widen the window is checked on the test bench (thinning below); until checked, 30 days + "baseline is building" applies.
5. **Late sync.** Data that arrives later recalculates its date and dependent quantities; notifications already sent are not repeated, and a morning report without the night's data does not speak of a bad night. Alarms (illness, stress) for a date where data may still arrive are not sent: the decision is made after the data arrives or when the waiting window expires.
6. **Return after a break.** After a gap of more than 14 days the first days have no alarms and no advice about a "sharp change" relative to the old baseline, until the baseline gathers the minimum of fresh dates.
7. **No reproachful reminders.** A data gap produces no negative texts ("you slept badly", "Recovery is low"); a neutral "no data for the night" is acceptable.

**Check — the thinning run (part of the §3 test bench).** On a copy of the owner's data:
- remove a random 30 % and 50 % of nights; remove all weekends; keep every other night;
- shift data arrival by 1 and 3 days (by `received_at` of the copy, not of prod);
- insert a 21-day break.

Metrics: share of days with an answer (a value or the latest with its date), number of advice changes against the full series, number of alarms and false series, shift of baselines and debt. A criterion fixed in advance: thinning produces no alarm or deterioration that is absent in the full series; the share of days with an answer is at least 90 % with 30 % gaps.

**Coverage slice by profiles.** To check the scenarios against real habits, an aggregated slice over all profiles is needed: nights with data per week, gaps, sync delay — counters only, without measurement values. Under D-2 it needs separate permission from the owner.

## 6. Stages and items

### Stage 1 — documentation and texts (at once, a separate PR)

- `SCORING.md`: references [1], [2], [6], [7]/[25], [8], [10], [18], [19], [20], [31], [33], [36], [37], [39]; [30] — the +5 bpm figure is in the source but concerns heart failure patients and a weekly mean (inapplicable, not absent); [18] checked by abstract; "Impellizzeri 2023"; the readiness formula (z model 0.40/0.25/0.35, `70 + 15·Z`, renormalisation); oversleeping; the text on CV > 15 % (`hrv F19`, rewrite the justification: Plews 2012 against Esco 2025).
- `CLAUDE.md` / `AGENTS.md`: the "Readiness Scoring" section.
- `ENERGY_BANK.md`: the critical r = 0.361 at n = 30; remove "overfitting is impossible"; the 21-day median rather than "all-time"; ACWR — "not supported as a predictive basis"; mark the α auto-tuning method (plan v2.5, `load #21`) as erroneous; bank memory ≈ 1 day.
- `STRESS_MEASUREMENT.md`: Apple exposes SDNN; inaccurate attributions; the scale "|z| ≤ 1 / 1–2 / > 2".
- `quality.go` and the documents: the limits are limits of accepting device data, not physiology.
- Texts: "risk", "illness", "validated", "stress" only where proven; `recovery_debt` does not name a cause (`stress §3.10`); the Energy text about stress with β off (`stress §3.16`); the comment `labels.go:59` (`illness`).

### Stage 2 — a gap is not zero (does not wait for the test bench)

| Item | What we change | Where |
|---|---|---|
| 2.1 | Weekly debt: only nights with a known duration (coarse included), at least 3 usable nights out of 7 (§5a item 3), goal × number of usable nights; goal is the user's or 7 h with a goal source field (D-3); coverage returned in the response | `chip_recovery_sleep_v1.sql`, `chip_recovery_sleep_sql.go:47` |
| 2.2 | The start of an epoch creates no debt (follows from 2.1) | same |
| 2.3 | MCP period comparison: empty A, B or both → "no data"; a measured zero stays zero; coverage days and mean per day with data; check field types for clients | `mcp_period_compare_v1.sql`, `mcpserver/tools.go:148–166` |
| 2.4 | Readiness: a gap gives no 65 cap and no "raw 70"; with insufficient components, "no score" with the latest score and date; a cap from an actually observed signal is kept | `readiness_score_v1.sql:38–49,69–86` |
| 2.5 | A night with zero awake: efficiency NULL everywhere; Energy — Recovery without the efficiency component (D-13) | `semantic_sleep_quality.sql`, `energy_bank_v3.sql` |
| 2.6 | The 8 h denominator in sleep quality and in Energy recovery (`sleep #6`, `load #2`): `min(1, total / need)`, need = goal or 7 h (per D-3) | `semantic_sleep_quality.sql`, `energy_bank_v3.sql` |
| 2.7 | Different lower bounds of night duration 3 / 3.95 h (`sleep #1`) — one bound | sleep macros |
| 2.8 | `NOW()` in UTC against the profile's local date (`illness M23` item 6) | illness macros |
| 2.9 | Sleep z in readiness: clipping ±2.5, ceiling of +1 on the positive contribution (D-17) | `readiness_score_v1.sql` |
| 2.10 | A missed night does not reduce Energy recovery and does not break series (§5a item 1); advice on a stale value is marked, after 3 days without data it is not given (§5a item 2) | `energy_bank_v3.sql`, insight candidates |

New response fields (goal source, coverage, "stale") are optional, per the cross-repo contract rule; clients format, they do not compute.

### Stage 3 — splitting 3σ (D-4)

- A mark is compared with a baseline without the point itself, over one source; a repeat run reproduces the night runs in order.
- The cleanup also touches `body_mass` and `vo2_max` — their rule is decided here.
- DST: the next run is "03:00 local time of the next day", not +24 h (`cmd/server/main.go:1399–1406`).
- Re-evaluating existing marks is a data migration with the keys of changed rows preserved (§8), a separate "yes".

### Stage 4 — one comparable observation per wake date (D-5, D-6)

- One observation per date per channel with fields source, method, coverage, window; the same for "today" and the baseline; a common series for readiness, `illness_like`, `illness_suspicion`, Energy.
- RHR in the morning is night heart rate (`hrv P7`); Apple's daily RHR is history.
- One score source per metric instead of choosing between two (`illness M3`); past and today's RHR for persistence by one path (`illness M12`).
- The 5-minute heart rate minimum depends on recording density (`stress §3.1`) — an hourly estimate that does not depend on measurement frequency.
- **The baseline scale is decided here, before stage 5** (D-6 and D-19 change it; otherwise two recomputes and two versions).

### Stage 4 — contract (lead, 2026-12-11)

**What exists now** (code reconnaissance, 2026-12-11):
- The v5 night series (`readiness_night_vitals_v1`): one heart rate and HRV value per wake date, with source, epoch and method. Not stored anywhere. Go computes it on the fly (`storage.readinessNights`, `readiness_night.go:43`) for readiness and the explanation.
- `illness_suspicion`, heart rate: two estimators (night `baseline_hr_overnight` and daily `rhr_avg` = Apple resting heart rate), the best is chosen by situation (`illness_channels_v1.sql:50–56`, M3). For D-1 and D-2 the daily estimator is not added (`illness_evidence.go:86–91, 148`, M12).
- `illness_suspicion`, HRV: individual 23–09 points over a "noon to noon" window; the baseline is the median and MAD over points for 30 windows, not over nights (`personal_baseline.go:371–390, 490–506`).
- The `rhr_shift`, `hrv_drop` flags (`multi_channel_stress.go:142–174`) come from the same channels and go into Energy v3.
- The monitor and `illness_like` (`insight_day.go:129–147`): daily `rhr_avg` and `hrv_avg`.
- Energy, the verdict's `hrv_z` (`energy_guidance_sql.go:41`, `energy_legacy_v1.sql:3–27`): daily `hrv_avg`, `rhr_avg`, baseline is the mean and SD of days 8–30.
- Stress: an hour = the median of 5-minute minima with ≥ 3 buckets (`hourly_hr_series.go:83–143`), depends on measurement frequency.

**Stage 4 decisions.**
- **S4-1. One series.** The heart rate and HRV observation per wake date is a row of `readiness_night_vitals_v1` (value, n, source, epoch, method, reason, and also window length and share of covered hours: the consumer sees that the night is short). It is taken by readiness, `illness_suspicion` (today, D-1, D-2 and the baseline), the `rhr_shift`/`hrv_drop` flags, the monitor and `illness_like`, Energy. Apple's daily resting heart rate and the daily HRV mean stay only in history and metric charts.
- **S4-2. One load per pass.** A Go loader `nightObservations(ctx, from, to)` is a wrapper over `readinessNights`. One call for the window D-32..D per derived pass, briefing request or `insight_day` assembly; the result is passed to consumers rather than requested by each. No table is created: the schema contract does not change. If a measurement shows that repeated calls are expensive, storage is a separate decision.
- **S4-3. The baseline is the same nights as v5.** Nights D-29..D-7 of the same cohort (source + epoch + method), at least 7; a cohort change resets the baseline for 7 nights. A cohort change turns the channel off for about 14 days (the baseline starts at D-7 and needs 7 nights); for illness this is a blind window, reflected in the reason "no baseline" rather than a silent absence. The estimator (mean/SD or median/MAD) stays as before for every consumer at stage 4; the common choice is stage 5 (D-7…D-9). A spread floor is introduced already here (4.0): heart rate spread at least 1 bpm, HRV spread at least 5 % of the baseline median; the values are refined on test bench 4.E. Illness and Energy take `z_today` (tonight against the baseline), not the 0.6/0.4 mix from readiness.
- **S4-4. The scale is decided at stage 4.** Test bench 4.E on the admin copy compares the linear scale and ln HRV on held-out dates of one method (D-19); ln wins only with a clear gain, otherwise linear. The decision is fixed before merging 4.A–4.C so that there is no second recompute. Heart rate is linear.
- **S4-4a. Method mix (D-6).** The v5 night series accepts live HRV points without a stated method and labels them `sdnn` (`readiness_night_vitals_v1.sql:19–29, 237–247, 313–317`). Basis: the HealthKit type `heart_rate_variability` is SDNN by definition, and a point with an explicitly different method does not enter (`other_method`). This formula 5 assumption is written in the macro. Check 4.0 (`scripts/stand/hrv_method_mix.sql`) counts points by method status. Prod, 2026-12-11, 365 days, all five profiles: only `unknown_method`/`live_unattributed` enter, there are no `other_method` points and no explicit RMSSD. If such points appear, the series separates them into their own cohort (the method is part of the cohort key) rather than averaging.
- **S4-5. Today before noon.** Tonight's night before the noon commitment is provisional (v5, #452). Consumers take it with the same mark: the monitor shows the value marked "preliminary", `illness_suspicion` and Energy count it as an ordinary one, seeing the mark and the window length; after the full night the value is recalculated the same way as readiness. A push and an inbox message on a provisional night are postponed until the noon commitment: a read push cannot be recalled. A saved finding on a provisional night is recalculated together with the night and replaced by a new revision, without a separate notification. The "incomplete day" rule of stage 5 (#439) is no longer needed for heart rate and HRV: the night value belongs to the wake date, not to an unfinished day.
- **S4-6. No night — no value.** If there is no night or it is `ambiguous_segment`, there is no observation. No substitution from daily values. The monitor shows the latest night value with its date (rule 4).
- **S4-7. Versions and enabling.** Every consumer bumps its formula version (illness, insight, energy guidance); a full recompute is allowed (decision of 2026-12-09). **Condition:** after stage 4 the illness thresholds are not calibrated (the HRV baseline over nights is narrower than over points, z will grow), so the illness signal stays off on prod until stage 5; readiness caps from illness in this interval are also checked on the test bench.
- **S4-8. Limits of night heart rate.** The night median rises from alcohol, a late dinner, late exercise, heat and cycle phase by the same 2–5 bpm as illness. One night of one channel is "unusual", not "illness": persistence or a second channel is needed. A short window shifts the median upward, so `rhr_shift` does not fire on nights shorter than the coverage threshold. `hrv_drop` with n = 3 does not fire on its own. Temperature and the other illness channels (breathing, SpO2) are outside stage 4.

**Units.**

| Unit | What | Owns | Depends on | Acceptance |
|---|---|---|---|---|
| 4.0 | The S4-2 loader with the S4-1 fields, the common baseline helper and the S4-3 spread floor, the S4-4a method mix check, versions, an entry in `CALCULATION_UPDATES.md` | lead | — | Test: one query per pass; the baseline matches readiness v5 on the same nights; the method mix is separated |
| 4.E | Test bench for the scale (S4-4) and the spread floor on the admin copy, held-out dates of one method | Sonnet, lead decides | 4.0 | Report: linear against ln; decision recorded before merging 4.A–4.C |
| 4.F | Readiness: HRV z on the ln scale (per the result of 4.E), formula version and `ScoreVersion` | lead | 4.E | Readiness HRV z = `ZToday` of the common series on the same nights; full recompute |
| 4.A | `illness_suspicion`: heart rate and HRV channels from the night series, one estimator (remove the `picked` choice, M3), D-1 and D-2 by the same series (M12), the `rhr_shift`/`hrv_drop` flags | `illness_evidence.go`, `illness_channels_v1.sql`, `multi_channel_stress.go`, channel functions of `personal_baseline.go` | 4.0 | Tests: one estimator; today and past days by one path; no night — no channel, not zero |
| 4.B | Monitor and `illness_like`: the `resting_hr` and `hrv` series from the night series; "preliminary" mark before noon; labels in `metric_presentation.yml` ("heart rate in sleep") | `insight_day.go`, `insight_monitor_v1.sql`, `metric_presentation.yml`, insight tests | 4.0 | Tiles = readiness night values; latest value with date on a gap; `make contract-check` green |
| 4.C | Energy: the verdict's `hrv_z` and heart rate from the night series with the S4-3 baseline | `energy_guidance_sql.go`, `energy_legacy_v1.sql`, energy tests | 4.0 | HRV and heart rate `z_today` matches readiness z on the same nights when the baseline spread is above the floor; below the floor Energy gets z with the floor, while readiness v5 has no floor yet (aligning readiness is stage 5, together with the estimator choice); no night — no component |
| 4.D | Stress §3.1: an hourly estimate without dependence on frequency | `hourly_hr_series.go`, `hrAwakeBaselineSQL` | — | First a comparison of candidates on the admin copy with thinning; lead decides; a separate PR |

4.A, 4.B and 4.C do not overlap in files and run in parallel after 4.0. Codex review once on the assembled 4.0–4.C branch, a second round only for critical findings. Acceptance: before/after on the local admin copy: number of days with a changed illness verdict, share of days with `rhr_shift`/`hrv_drop` flags firing, monitor tiles and Energy `hrv_z`, with an explanation of large divergences. A scientific check by the consultant was done on 2026-12-11 (verdict "revise"), all 7 remarks were incorporated.

**Moved to stage 5 from the stage 4 review (2026-12-11):**
- The `rhr_shift` threshold (z > 0.5, `briefing_stress_signals.sql`) on night heart rate fires on 37 % of dates (test bench 2026-12-11, 167 dates); no threshold up to 2.0 gives ≤ 5 % (at 2.0 it is 20 %, the tail is heavier than normal). Calibrate in stage 5 together with the heart rate estimator. The `hrv_drop` threshold was already set in stage 4: 2.0 (stress flags formula 3).
- Coverage by the night series: from 2026-07-22 93–97 % of dates, before that ~30 % (no `completed_night_sleep`); closed by the history upload from iOS 1.1.
- The monitor (insight_day/5) judges night tiles by its old baseline: median/MAD over points up to D−1, no cohort, HRV in ms. After a device change a finding against the old device's baseline is possible. In stage 5 the monitor moves to the common baseline (D−29..D−7, cohort, minimum 7 nights, ln for HRV, spread floor); cohort and method are put into the insight_day receipt.
- Energy (journal energy_legacy/2) still requires 9 days of daily HRV and heart rate arrays for bank availability, although z is already night-based. In stage 5 the availability condition moves to the night series.
- Full recompute: the readiness history re-reads the night series for every gap with a recent predecessor (`cache_maintenance_phases.go`). Measure after the stage 4 deploy; if noticeable, batch loading.

**Result of 4.E (2026-12-11, admin copy, `scripts/stand/night_scale`).** Rule written before looking at the data: ln wins if on the held-out third of dates the `mean_sd` tail calibration error E_ln < 0.8 × E_lin and |z asymmetry| is smaller by at least 0.2. Result (391 dates with an HRV baseline, 131 held out): linear — asymmetry 0.72, P(z>2) 7.6 %, P(z<−2) 0.8 %, E = 0.069; ln — asymmetry 0.04, 3.8 % and 2.3 %, E = 0.016. **Decision: ln SDNN for HRV z in all consumers, including readiness (unit 4.F).** Heart rate is linear. The HRV spread floor in ln units is ln(1.05); on this profile the HRV floor does not fire, the heart rate MAD floor fires on 3 % of dates. Caveats: the held-out sample is small (131 dates, adjacent dates are correlated); one profile — check on a second profile at stage acceptance. 4.D after 4.A–4.C.

### Stage 5 — baselines by dates, estimator choice, then thresholds (D-7, D-8, D-9, D-11)

- The unit of a baseline is a date; warm-up, n and spread in dates (`baselines #2`, `illness M1`, `stress §3.3/#4`).
- Daytime fallback illness estimator: median/MAD, n ≥ 14 (`illness M2`).
- Zero MAD: an explicit spread floor per channel rather than `insufficient` up to `min_delta`; the HRV floor is relative (`baselines F5`).
- Illness estimator choice: an explicit priority of the comparable night series (`illness_channels_v1.sql:45–54`).
- Baseline freshness: ≥ k nights in 14 days (`baselines F4`); the filter `value > 0` (F15 item 4); the chip's `z45` from two points (F17); unknown epochs for `personal_baseline`, the monitor and `week_shift` (F31).
- The z sum and stress coverage grow with day length (`stress §3.5, §3.6`) — normalise by the number of available hours; the common daytime baseline does not mix hours of the day.
- Load thresholds for illness → personal p90 (`stress §3.14`); the "stress" headline from two sleep signs with a 65 cap (`stress §3.15`) — rename and remove the cap until the test bench.
- The 45/65 caps without a source (`hrv F7, F8`) — check on the test bench together with the thresholds.
- Plausibility of the day's value — one rule for all consumers. Case of 2026-12-08: the morning resting heart rate of 53 with a norm of about 66 (a jump larger than `max_jump` 12) was rejected by the monitor as implausible, while readiness took it at full strength (+9.5); later Apple Health revised the value to 57.
  - The monitor does not hide the value: instead of "—" and "little data" it shows the number marked "unusual, we will check against the next data" (rule 4: latest value with date, no gap).
  - Readiness, Energy and findings apply the same jump check as the monitor (`max_jump` from `insight_policy.monitor`). An unconfirmed jump gives no full contribution: the contribution is limited or postponed until confirmed the next day. Choose the variant on the test bench.
  - A value revised later the same day recalculates all consumers in the same way.
- The value of an unfinished day is not the day's total. Case of the evening of 2026-12-08: today's resting heart rate 57 against the usual 64–70, "Good sign", +9.5 to Recovery. Apple Health refines the daily resting heart rate over the day: the owner's night heart rate is 53–60 every day, the final daily one is 64–68; in the morning the value is mostly the night (53 → 57 by 17:05). The jump of 10 is smaller than `max_jump` 12, so the plausibility rule above does not catch this case.
  - Resting heart rate and HRV for today's local date are partial. The monitor, the metric screen and the explanation show the number marked "for an incomplete day" and without a conclusion ("good sign", "below usual" as a judgement).
  - Readiness, Recovery, Energy, findings and the morning report take the last complete day with its date (rule 4), not the partial value. There is no usual 0 or average; the history of complete days does not change, a history recompute is not needed.
  - The outlier check (> 3σ from the 30-day baseline, `MarkSuspectPoints`) currently runs once a day at 03:00, so an outlier of the current day enters its mean until the next night. Case: HRV 145.5 ms at 02:45 on 08.12 (`quality='ok'`) gave a mean of 47 instead of ~35; a similar outlier of 172 ms on 07.12 was already `suspect` by evening. The same check is applied to new points of the autonomic metrics at ingest, before the day's cache recompute; the night pass stays as a safety net.
  - Tests: a partial day changes neither score nor conclusion; an outlier of the current day is excluded from the mean right after ingest; a complete yesterday gives the same result as before.

### Stage 6 — Energy (D-13, D-14, D-15, D-16, D-23)

Order within the stage: first what changes the bank itself (D-13, D-16, D-23), then band calibration (D-14), otherwise the bands are calibrated twice.
- In the morning, do not substitute the full daily drain for unknown kcal (`load #8`).
- Band reference: exclude the day being assessed, separate real intraday and synthetic evening snapshots (`energy_verdict_bands_v1.sql:3`).
- Protection against band degeneration: `push − rest ≥ 10`, otherwise defaults; one band scale instead of two (70/40/20 and 15/41/55).
- `activity_vs_usual`: compare "by this hour", not an incomplete day with full ones (`load #18`); workout context in illness (`load #20`); input freshness (`load #9`).
- Legacy strain and legacy stress z (`load #14–17`) — remove after checking that v2 covers new profiles; remove `acwr_spike`.

### Stage 7 — second-priority domains

**Sleep.** No fork:
- remove the oversleeping penalty (`sleep #11`, `hrv P10`);
- section status `fair` (#21);
- the source with full coverage of the night on divergence (#36);
- "recording confidence" is a class, not a mean (#5);
- goal bounds 5…11 h;
- a day with only a nap (#18);
- fallback regularity over ≥ 10 nights (#20);
- double inclusion of tonight (#14);
- median instead of mean (#27);
- remove `low_sleep_quality` (#23).

Then one by one, with the test bench: #13, #17, #22, #29, #30, #33, #40; a joint check of the product of factors (#9).

**Readiness.**
- Calendar windows instead of positional ones (`hrv P4`).
- Median/MAD (`hrv P6`).
- Remove "RHR +5" as a clinical threshold (P14).
- The window overlap of `Chronic Load` and the basis of `Passive Efficiency` (`hrv F15, F16`) — check and document.
- The rest per §4 (D-19 … D-22).

**Illness.**
- Two detectors on the common observations of stage 4; divergences are explained in the text; notification and activity restriction thresholds may differ.
- `high` from one night of signature → two nights (`illness M14`).
- Texts by the direction of the shift and a list of non-specific causes (M24, M25).
- Check of confounders (workout, alcohol, travel) and the cost of `rest_day` (M13).

**Stress.**
- Remove `parasympathetic_rebound`.
- In the validation analytics, remove the double vote of `sleep_awake` and link daytime load with the **next** night (`stress_validation.go:150–172, 229–257`). Removing the `validated` label does not fix this.
- Remove the "until first success" repeat.
- Calibration state in days.

**Cards and MCP.**
- `best=max` → "maximum/minimum" for all metrics where more is not better (not only RHR).
- Unweighted buckets, `last − first`, card colour from 1 % and percentages for scales with an arbitrary zero (`baselines F20–F26`).
- Check of chip calibration against the base rate (F20).

## 7. Release dependencies

- **Illness — one activation.** Stages 3, 4, 5 and D-25/D-26 are developed separately, but for illness they are enabled together. Each of them changes `n`, z and the composition of the baseline; all reach the 45/65 caps, Energy and cards. Before enabling, the whole path is checked on the test bench: zero MAD, estimator choice today and on past dates, episode delay, divergence of the card from the advice. A "temporary threshold" requires the same check.
- **Baseline scale** (D-6, D-19) — before stage 5.
- **Energy** — D-13/D-16/D-23 before D-14.
- **Sleep** — D-16 (stages) is removed at the same time in Energy, sleep quality and the section.
- **Stage 2** — independent, released first.

## 8. Rollback and recompute prerequisites (before the first activation)

- At present `SUPPORTED_FORMULAS` holds one version of `energy_bank` and `readiness` (`tenant_aggregate_worker.py:53`). A transition period of "old and new versions" requires separate work: two calculators, versions of input snapshots, reader pins (`native_published_decisions.sql`) and a rollback rehearsal of the whole backend+worker pair.
- A change of the calculation identity may start a recompute at backend startup. So the "yes" to a recompute is taken before the deploy, and the deploy is done in a window outside 03:00 UTC.
- "≈ 6 min for 3,500 days" is a synthetic bootstrap on a laptop; decision replay was measured separately (~100 s for 7,000 receipts). Before the first prod recompute, measure on a copy of prod.
- Rollback of `quality` marks: the keys of changed rows are saved before the migration; rollback restores dependent caches without overwriting new syncs.
- **Isolated rehearsal of the path before enabling:** both DST changes, a trip with an offset change, two records of one night, an unknown HRV method, temperature before bedtime, late sync, withdrawal of a measurement. One result is checked through the API, web/iOS, MCP and the morning report. Allowed changes in coverage, caps and delay are fixed before looking at the held-out period.

## 9. Execution and distribution across models

**Principle.** The strong model decides, the cheap one does. The lead (Opus) writes contracts, briefs and acceptance criteria, accepts the diff and does everything that touches prod. Implementation from a ready brief is done by Sonnet and Haiku. Fable is brought in only where the scientific expertise of the audit's author is needed. Codex is an external review of the risky stages. The lead's task is to make the brief precise enough for a cheap model to execute; if the brief does not work out, it is a sign that the decision has not been made yet, not a reason to give the implementation to Opus.

**Roles.**

| Role | Model | What it does | What it does not do |
|---|---|---|---|
| Lead | Opus | Contracts and optional API fields, unit briefs, formula versions, `CALCULATION_UPDATES.md`, integration, diff acceptance; running ready scripts on prod (deploy, coverage slice, copy for the test bench) — only because agents do not touch prod | Does not write a unit's implementation if the brief can be given to Sonnet/Haiku |
| Executor | Sonnet | SQL/dbt and Go changes with logic, tests, test bench runs | Does not change the contract or other people's files; does not touch prod, does not push, does not create PRs |
| Executor | Haiku | Mechanical edits from an exact list: links in documents, renames, texts, bound constants, mirroring `CLAUDE.md` → `AGENTS.md` | Takes no decisions about formulas |
| Scientific consultant | Fable | Test bench metrics and criteria before looking at the data (stage 0); one check of the stage 3–6 formulas against the audit report | Does not implement; one pass per stage |
| External review | Codex | Stages 3–6, no more than two rounds | Does not look at stages 1–2 and 7 (lead review there) |

**Stage 0 — test bench.**

| Unit | Model | Owns | Depends on | Acceptance |
|---|---|---|---|---|
| 0.1 Metrics, criteria, held-out period | Fable → lead approves | `docs/science-audit/stand-protocol.md` (new) | — | Metrics and thresholds recorded before the first run |
| 0.2 Pre-sweep copy and export | Haiku writes the export, restore and reconciliation script; the lead only runs it on prod (agents do not touch prod) | `scripts/stand/copy_prod.sh` (new), local scratch PG, data not in git | — | The copy comes up, row counts reconciled with prod |
| 0.3 Test bench harness: chronological replay without publication | Sonnet | `scripts/stand/` (new) | 0.1, 0.2 | A repeat run gives the same result; writes nothing to prod |
| 0.4 Thinning run (§5a) | Sonnet | `scripts/stand/thinning.py` (new) | 0.3 | All §5a scenarios, a report with metrics |

**Stage 1 — documentation (in parallel with stage 0).**

| Unit | Model | Owns | Acceptance |
|---|---|---|---|
| 1.1 `SCORING.md`: readiness formula, oversleeping, CV | Sonnet | `docs/SCORING.md` (formula sections) | Matches the code of `semantic_readiness_score_v1.sql`; the lead checks |
| 1.2 References in `SCORING.md` | Haiku | `docs/SCORING.md` (bibliography) | Every edit per `verification-literature.md`; after 1.1 (one file — sequentially) |
| 1.3 `ENERGY_BANK.md`, `STRESS_MEASUREMENT.md` | Haiku | both files | The stage 1 list items closed one by one |
| 1.4 Texts in code ("risk", "illness", flags, `labels.go`) | Haiku | strings and comments, no logic | String tests green; list of changed strings in the report |
| 1.5 `CLAUDE.md` → `AGENTS.md` | Haiku | the "Readiness Scoring" section in both | The texts match |

Stage 1 review: the lead, on the diff.

**Stage 2 — gap ≠ 0.** First the lead does 2.0, then units 2.A–2.F in parallel, each in its own worktree off the stage branch; the lead assembles them into one PR.

| Unit | Items | Model | Owns | Acceptance |
|---|---|---|---|---|
| 2.0 Contract and versions | — | Lead | Go response types (goal source, coverage, "stale" — optional), `make contract-generate`, formula versions, `SCHEMA_VERSION` if needed | `make contract-check` green; briefs 2.A–2.F |
| 2.A Weekly debt | 2.1, 2.2 | Sonnet | `chip_recovery_sleep_v1.sql`, `chip_recovery_sleep_sql.go` | Tests: 3/7 nights, epoch start, default goal with source |
| 2.B Sleep quality and Energy recovery | 2.5, 2.6, the energy part of 2.10 | Sonnet | sleep quality models, `semantic_energy_bank_v3.sql` | A missed night does not reduce Recovery; zero awake → NULL without substitution |
| 2.C Readiness | 2.4, 2.9 | Sonnet | `semantic_readiness_score_v1.sql` | No 65/70 because of a gap; z clipped, contribution ≤ +1 |
| 2.D MCP period comparison | 2.3 | Sonnet | `mcp_period_compare_v1.sql`, `mcpserver/tools.go` | Empty period → "no data"; a measured zero stays zero |
| 2.E Small fixes | 2.7, 2.8 | Haiku | sleep bound macros, illness `NOW()` macros | One duration bound; the profile's local date |
| 2.F Stale advice and series | part of 2.10 | Sonnet | insight candidates | Advice on an old value is marked, not given after 3 days; a series over measured dates with a gap ≤ 3 days |

The common file `CALCULATION_UPDATES.md` is written only by the lead: units return the entry text in their report. Stage acceptance: integration tests on scratch PG and a thinning run 0.4 on the assembled branch.

**Stages 3–6.** The lead writes the contract and briefs; Fable checks the briefs against the audit report once; implementation is Sonnet by units with non-overlapping files; Codex reviews, up to two rounds; test bench 0.3/0.4 is mandatory acceptance. Illness (3–5) is assembled into one branch and enabled by one activation (§7).

**Stage 7.** One item at a time: Sonnet for logic, Haiku for texts and constants; lead review.

**Rules for all units.**
- A brief contains: the result and acceptance criteria, file ownership, prohibitions, check commands, what to return (changed files, check results, limitations, open questions).
- Agents do not touch prod, do not push, do not create PRs; the lead does that.
- Two unsuccessful fix cycles on one unit → the lead investigates the cause (brief, decomposition, model) and changes the brief or moves the unit to a stronger model; the same prompt is not sent a third time.
- The executor's green tests do not replace the lead's acceptance on the diff.

**Execution risks:**
- the move to nights will give more "no score" days for new profiles (softened by showing the latest value with its date and §5a);
- the change of meaning of the Energy verdict (D-14) is noticeable to the user, a text in the app changelog is needed.

## 10. Status

- 2026-12-11. The owner approved the order: this plan to the end, one PR per item, then worker auto-enrollment and moving scoring into dbt.
- Done: stage 0 (#427), stage 1 (#428), stage 2 (#430), stage 3 (#440, rule fix #441, re-evaluation of marks on all profiles 2026-12-09). From stage 4: night heart rate and HRV as one observation per wake date for readiness (plan v5, #442, #452). From stage 5: one plausibility rule and incomplete day (#434, #436, #437, #439).
- 2026-12-11, stage 5 (PR "readiness + night baselines"): readiness formula 7 (`ScoreVersion` 7) takes the same spread as the monitor (heart rate floor 1 bpm) and baseline freshness (≥ 3 nights from D-20..D-7, otherwise `stale`: the value is visible, there is no conclusion); `headline_v3`; `value > 0` and baseline by dates; insight_day/8 with reason `stale`; the readiness history recompute reads the daily series once per range (the night ones still for every gap). Illness and Energy have not yet been moved to freshness.
- 2026-12-11, stage 5 "illness + stress" (PR #473): illness baselines by dates, median/MAD with a predictive spread and a per-channel floor, freshness k = 3 dates in 14 days, night series priority (`illness_channels_v2`); personal load thresholds q90/q95 (type 6, from 20 dates) with a floor of 1.5/2.0 (`illness_hr_load_v2`); stress formula 4 — load per assessed hour; the caption "body under load". Deferred: hour-of-day baseline — to 4.D; the logic of the "stress" headline (autonomic signal, no 65 cap) — to readiness formula 7.
- 2026-12-11, stage 6 "Energy" (stage 6 PR): bank revision 6 — no stage correction (D-16), drain relative to the median kcal of the window D-56..D-1 (the 28th measured value; with fewer than 28 measurements the multiplier is 0.4, so that gaps do not increase drain) with a bound of [0.4; 2.0] (D-23), unknown kcal today are not substituted (load #8), `stale` only by a tail of 5 days, morning capacity; verdict formula 2 by morning capacity without `push_hard` (D-14, D-15); bands formula 2 (morning capacity, without the day being assessed, p10/p30/p70, `push − rest ≥ 10` protection, one scale 40/70/90); fallback bank formula 3 (availability by night, verdict by readiness, without `acwr_spike`); field `availability` ("preliminary"); 4.D — hourly estimate by medians of 5-minute buckets (`AuxiliaryCacheVersion` 6). Deferred: percentiles and thresholds on the test bench, `activity_vs_usual` "by this hour" (load #18), workout context in illness (load #20), removal of legacy strain/stress (load #14–17), Energy baseline freshness, marking the verdict after 3 days of holding.
- 2026-12-11, stage 7 (PR "sleep in readiness + cards"): by the owner's decision four items were done — no oversleeping penalty (`sleep #11`, `hrv P10`) and tonight counted once in sleep z (#14): readiness formula 8 (`ScoreVersion` 8); median instead of mean in the "usual duration" of sleep (#27, rule `sleep_duration_reference_v2`, schema contract v31); "maximum/minimum" instead of "best = maximum" in cards and MCP by the catalog's `good_direction` (`baselines F26`). The other stage 7 items are in the backlog.
- Remaining: stage 5 apart from what is done (baseline freshness for Energy, thresholds on the test bench, stress normalisation), what was deferred from stage 6 (above), the other stage 7 items (backlog).
- 2026-12-27: a check of the open items. Done since: norms by hour for energy, worker enrollment, scoring in dbt (contracts 32–48). With [one place per metric](2026-12-27-one-place-per-metric.md): week-shift texts by direction, card colour over the personal spread, `z45` from 14 days, usual sleep over 28 days. Still open, each needs its own check on history: the illness signature from one night (M14), the daytime heart-rate load against the norm of the same hour, and an independent validation on at least 56 new mornings with reports.

Below is the entry as of 2026-12-08:
- The code has not been changed.
- Revision 3: the §4 package and the six forks of §5 were decided by the owner on 2026-12-08; rule 7 and §5a were added.
- Next: stage 1 (documentation) and stage 2 (gap ≠ 0, including 2.9–2.10); test bench with a thinning run.
- Needed from the owner: permission for an aggregated coverage slice over all profiles (§5a, counters only).
- Merge and deploy — under the standing permission; a full recompute on prod — a separate "yes" before the deploy; an iOS release — a separate "yes".
