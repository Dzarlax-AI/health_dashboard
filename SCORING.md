# Health Dashboard — Scoring & Calculation Logic

All calculations run server-side in `internal/health/scoring.go → the dbt macros (RenderBriefing)`.
Data is fetched by `internal/storage/briefing.go → GetHealthBriefing()`.

> **Why open-source the scoring?** A 2025 review of consumer wearable readiness scores found that proprietary algorithms (Oura, Whoop, Garmin) routinely differ by 20+ points on the same night's data — readiness/recovery is computed in opaque black boxes that lack independent validation [[29]](#ref-29). Every threshold here is sourced from published research and documented below; users (and Claude) can inspect, dispute, and improve it.

---

## Methodology Status

Not every score in this system carries the same evidential weight. Some are
expert-tuned formulae on personal baselines; some are leakage-aware floors
that survived feasibility analysis; some are still under evaluation. Each
score on the dashboard is tagged with one of the statuses below so the
reader can calibrate their trust accordingly. The UI surfaces a short badge
on the hero card; the table here is the authoritative mapping.

| Score / module | Status | What that means |
|---|---|---|
| Readiness (formula 5; v1 = formula 3 for old receipts) | `heuristic_personalized` | Expert-tuned z-score model on personal baselines (weights HRV 0.40 / night heart rate 0.25 / Sleep 0.35, `70 + 15·Z`; heart rate and HRV are values of the night). Not a validated forecasting model — the weights and constants are heuristic choices, not learned from outcome data and not derived from a published source. |
| Energy Bank v2 (live when a same-day snapshot exists) | `heuristic_prescriptive` | Stateful bank snapshots drive current capacity and history; the legacy v1 daily formula remains a fallback for fresh tenants or dates without a v2 snapshot. Verdict thresholds and optional stress drain remain configuration/calibration dependent. |
| Energy Bank optional extensions | `experimental_formula` | Further personalization and restore work remains on the roadmap; the live state-machine bank is already the production path when a same-day snapshot exists. Optional stress drain is separately gated. See `ENERGY_BANK.md`. |
| Recovery Stability sub-score | `validated_floor_candidate` | Leakage-aware forward target with eligibility tree, source-epoch clipping and EWMA45 baseline floor. Phase 1 feasibility (PR #101) confirmed Ridge ≈ EWMA45 — production layer is the baseline floor; no learned model on top yet. See `READINESS_REDESIGN_PHASE1_RECOVERY_FEASIBILITY.md`. |
| Passive Efficiency sub-score | `validated_floor_candidate` | Same shape as Recovery; Phase 1 feasibility (PR #100) closed — EWMA45 wins. |
| Acute Risk labels | `labeling_framework_ready` | Leakage-free `t+1..t+3` event labels with per-candidate baselines (strict + OR variants). The labels are the deliverable; the downstream classifier is a separate, queued layer. |
| Chronic Load labels | `experimental_not_production` | Forward 14-day deterioration label. Useful as a research target; defaults (`MinAcuteDensity=7`, `MinBreachDays=5`) are calibrated on the `health` tenant in PR #97, and per-tenant overrides are wired via the `settings` table (`chronic_load.min_acute_density`, `chronic_load.min_breach_days`) read by `LoadChronicLoadConfig()`. Other tenants still need a runbook retune + backfill before their chronic labels can be trusted. |
| Stress flags (illness / recovery debt / rebound) | `heuristic_prescriptive` | Multi-channel z-shift detectors on 30-day personal baselines. Physiologically plausible warning signals; precision/recall against external labels not yet measured. |
| Headline / Coherence pass | `heuristic_prescriptive` | UX-safety layer that prevents contradictory cards (e.g. "stress" + "optimal recovery") rather than a score in its own right. |

**How statuses move**:

- `heuristic_personalized` → `validated_floor_candidate` requires a leakage-aware target, feasibility report that beats a baseline floor's lower CI bound, and subjective-label validation.
- `validated_floor_candidate` → production model requires a learned model that beats the floor's lower CI bound on a held-out window with pre-registered decision metric.
- `experimental_not_production` → anything else requires both an honest baseline and the multi-tenant calibration story closed (constants live in `settings`, not in Go).

Adapted from the methodology review by Manus AI (2026-05-17).

---

## Data window

Every metric is fetched for the **last 30 days** relative to the most recent date that has any data in the DB (not today's date — data can be stale).

Two different "recent" and "baseline" definitions are used depending on context:

**Readiness score & Recovery section** (require ≥ 9 days):
- **"Recent"** = average of the last **7 days** (index 0–6, most recent first)
- **"Baseline"** = average of days **8–30** (index 7 onward) — recent days are **excluded** from the baseline to prevent dilution

**Sleep / Activity / Cardio sections & Metric cards** (require ≥ 3 days):
- **"Recent"** = average of the last **3 days** (index 0–2)
- **"Baseline"** = average of **all 30 days** (including recent) — simpler because these sections use point-based or absolute-value scoring, not ratio-based

**% change** = `(recent − baseline) / baseline × 100`

> **Why 7 for "recent"?** The 7-day rolling average is the window used in HRV-monitoring studies [[18]](#ref-18) [[7]](#ref-7), and a weekly mean needs at least 3 valid measurements to be stable [[18]](#ref-18). It aligns with the 7-day acute window of the ACWR [[2]](#ref-2) and covers the ≥48 h parasympathetic recovery window after high-intensity exercise [[1]](#ref-1) while reducing single-day noise. The coefficient of variation (CV) of the 7-day window is discussed in the HRV-monitoring literature as a possible marker of training strain, but the direction and size of the effect are not settled (see "HRV coefficient of variation (CV)" below); the readiness formula does not use it for HRV.

> **Why 9 total for Readiness?** With 7 recent days and only 1 baseline day, the baseline is a single data point. Requiring at least 2 baseline days (9 total) ensures a meaningful comparison. Section cards use simpler absolute or point-based logic so 3 days is sufficient.

---

## Readiness Score (0–100)

Shown as the big number in the hero card.

Readiness is a **z-score model** (formula `readiness_score_v1`, `experiments/dbt_metrics/macros/readiness_score_v1.sql`). Each component is a z-score of the person's own recent values against their own baseline; the components are combined with fixed weights and mapped to 0–100:

```
Z     = (0.40·HRV_z + 0.25·RHR_z + 0.35·Sleep_z) / (sum of weights of the components that are available)
score = floor( clamp(70 + 15 × Z, 0, 100) + 0.5 )
```

- Weights: **HRV 0.40**, **RHR 0.25**, **Sleep 0.35** (`readiness_hrv_math_v1.sql:3`, `readiness_score_v1.sql:38-40`).
- A perfectly average day (Z = 0) → **70**; each +1 of Z adds 15 points; the result is clamped to 0–100.
- **Window.** Values are the non-empty daily values of the last 30 calendar days, most recent first. "Recent" = positions 1–7, "baseline" = positions 8 onward; the baseline mean and SD (population SD) exclude the recent 7 (`readiness_effective_eligibility_v1.sql:6-7`, `readiness_score_v1.sql:14-17`).
- **Minimum data.** A component is calculated only with at least **9** values; otherwise it is skipped with reason `insufficient_observations` (`readiness_effective_eligibility_v1.sql:4`, `readiness_score_v1.sql:27,31`). In the morning reader a component whose same-day value is absent is skipped as `missing_same_day_evidence`.
- **Renormalisation.** The weighted sum is divided by the sum of the weights of the components actually available, so a missing component does not pull Z toward zero by itself (`readiness_score_v1.sql:38-43`).
- **No components at all.** If the available weight is 0, Z is taken as 0 and the score is **70**, with status `neutral_no_components` (`readiness_score_v1.sql:43,71`).
- **Cap 65 when a same-day measurement is missing.** In the morning reader, if HRV, RHR or sleep has no same-day value (`missing_same_day_evidence`), HRV is provisional (`hrv_provisional`), or HRV has only 1–3 samples (`hrv_sparse`), the score is capped at **65** (`readiness_score_v1.sql:44-49`). Other caps (illness suspicion, low sleep quality, stress / sleep-debt headline) are described in the coherence section below.

The text above describes formula 3 (`readiness_score_v1`), which stays byte for byte for receipts of formula 3. Formula 4 (`readiness_score_v4`) scores from at least two components, renormalises over the missing one without the 65 cap, clamps the sleep z part to [-2.5, +1.0] and gives no neutral 70 (a day with fewer than two components has no score). **Formula 9 (`ScoreVersion` 9) is the live formula**: it is evaluated by the same macro as formula 8 (`readiness_score_v8`), and only its inputs differ. Heart rate, HRV and sleep of a night are read from the leading device (`night_device_pick_v1`), or from another device when the leading one has no value, and the baseline and recent nights are those of that same device, also where another device led. Sleep is the time asleep by the stages of that device; the total it sent (`sent_hours`, at most 14 h) stands in only when no device has stages. The receipt names the sleep device in `SleepSource`. Formula 8 (`ScoreVersion` 8) stays for its receipts (science audit stage 7): formula 7 without the long-sleep penalty (a 7-day mean of 9.5 h or more no longer lowers the sleep z; short-sleep penalties stay) and with today's night counted once in the sleep z (the trend term is the mean of the six previous nights, positions 2..7, not of positions 1..7); see the sleep sub-score below. Formula 7 (`readiness_score_v7`, `ScoreVersion` 7) stays for its receipts: formula 6 with three changes (science audit stage 5): the night heart-rate z divides by `greatest(sd, 1 bpm)`, the spread floor of the shared night baseline that the monitor uses, so readiness and the monitor get the same z; a night channel also needs at least 3 of its baseline nights dated D-20..D-7 (freshness), otherwise it is absent with skip reason `stale_baseline` (the value is shown, no term, no penalty); a night value of 0 or less is no night on either channel. Its headline is `headline_v3` (`headline_v2` with the same freshness rule, the heart-rate floor, a night channel deviation only with a night on D-1, and `stress` only with a night heart-rate or HRV signal). Formula 7 has no `stress` headline cap; `sleep_debt` keeps its 65 cap, and a stress day with sleep debt is capped as `sleep_debt`. Formula 6 (`readiness_score_v6`) is formula 5 (`readiness_score_v5`, described in the next subsection) with the HRV z on the natural-log scale, `z = (ln x − mean ln baseline) / sd ln baseline` for the night and the 7-night recent mean alike (night values of 0 or less are left out; both HRV z-scores divide by `greatest(sd_ln, ln 1.05)`, so a flat baseline still gives a finite z). Everything else, including the thresholds and weights, is as in formula 5. The sub-scores below keep the formula shape shared by 3, 4 and 5; where formula 5 reads other values it says so.

### Readiness formula 5 (night window)

(Formula 6 changes only the HRV z to the ln scale; see above.)

Formula 5 changes only what the heart rate and HRV components read. Both are one value per night, taken from the night that ended on the morning of the date D, and compared with the person's own earlier nights of the same device and period. The weights, the 0.6 / 0.4 blend, `70 + 15·Z`, the sleep component (positional windows, at least 9 values) and the sleep penalties are those of formula 4. Daytime points never move the night values. The calculation is the dbt macro `readiness_night_vitals_v1`; the score is `readiness_score_v5`.

- **Night.** The key is the wake date D of the completed night (`completed_night_sleep`: plausible duration, capture complete or partial). A partial night is the morning before the phone's noon commitment: it has no episodes yet, so its episodes are the owner's stage intervals inside the covered interval, split where nothing is recorded for more than 30 minutes; the score of that morning is recomputed when the complete night arrives. A complete night whose complete stored episodes all belong to another source (the app sends the longest sleeper's) is read from the owner's stages the same way; a complete night with no complete episode at all has no value. The owner of the night window is the source and epoch of that row. The anchor is the owner's longest complete episode of D (ties: earlier start, then episode id). Another complete episode of the owner joins the night when its gap to a part already included is at most **60 minutes**; a gap over **3 hours** makes it a separate sleep (a nap) that does not touch the night; a gap in between cannot be told apart (an evening nap or a long night awakening), so the night has no value (`ambiguous_segment`). A joined night longer than 16 hours has no value (`segment_cap_conflict`). When the owner has stage rows (deep, REM, core, unspecified, awake) the window is the asleep stages minus the awake stages inside the night; a segment that stage rows cover to less than 90 % gives no value (`partial_stage_attribution`). Without stage rows the window is the whole episode.
- **Device.** The device of each channel is chosen separately and is not the owner of the sleep window. Candidates are devices that reach the channel minimum for that night on their own; among them Apple Watch comes first, then other watches and bands, then rings; on a tie the device with more eligible points, then the source name. A single Apple Watch point does not push out a ring with a full night.
- **Night heart rate.** Median of the `heart_rate` points (`quality='ok'`) of the window; two different values of one device at one instant drop both. The night needs a window of at least 3 hours, at least 24 points and points in at least two thirds of the elapsed hours of the window; otherwise there is no value.
- **Night HRV.** Median of the eligible SDNN points inside the window, at least **3** points. There are no caps: formula 5 has no `hrv_provisional`, no `hrv_sparse` and no evidence cap; three samples are a normal night value (the machine field `quality` is `limited` for 3 samples and `final` for 4 or more and is never shown as a warning and never changes the score). A live HealthKit receipt (`application/json`, or `application/json; metrics-contract=2`) whose only defect is the missing method counts as SDNN, because SDNN is the only HealthKit HRV type and the live contract maps only it to `heart_rate_variability`; an explicit other method stays out.
- **Baseline.** Calendar windows over wake dates: today = the night of D, recent = nights dated D-6..D (mean of those present), baseline = nights dated D-29..D-7 (mean and population SD). Only nights of the same cohort (device + profile epoch + method) as the night of D count. A channel needs the night of D and at least **7** baseline nights of its cohort; a change of device or epoch starts the baseline again (the component is absent until 7 nights of the new cohort exist), and the unknown epoch is its own cohort. A night dated after D is never read.
- **Components.** `HRV_z = 0.6·z_today + 0.4·z_recent`, weight 0.40; `HR_z = −(0.6·z_today + 0.4·z_recent)`, weight 0.25; sleep as in formula 4, weight 0.35. A baseline SD under 1e-9 gives z 0. A missing night, a short baseline or a missing component is absent: no cap, no penalty, no debt. The score is renormalised over the components present, at least **2** of them; with fewer there is no score (status `no_components` / `insufficient_components`, the latest score with its date is shown). The API states the basis (`components_used` of `components_total`, `components_basis` `full` or `partial`); the label is "по 2 из 3". A score from two components can be higher or lower than the same night with all three, it is never lowered for the gap.
- **Night evidence for illness restrictions.** The morning reader computes both the original classification and a joint pulse/HRV classification. Each channel compares the current observation to its seventh largest adverse difference in the D−29…D−7 cohort, scaled by the channel floor and prediction spread. The weaker channel sets joint support. Each needs at least three recent references within the previous 14 days. Missing support cannot create a night flag. The reader recomputes persistence over today and the preceding two dates. It preserves original high and retains a dropped moderate when today's respiratory metric contributes and the original objective pattern spans at least two of three days. The selected explanation carries the original measured z-scores. The joint score is used only to decide support.
- **Caps that remain.** Low sleep quality (−10, max 65), illness `high` (max 45) and `moderate` (max 65), and the headline caps `stress` and `sleep_debt` (max 65). The headline of a formula 5 receipt is `headline_v2` (below).
- **Display only.** `latest_night_hr` and `latest_night_hrv` carry the newest eligible night of a channel not later than D with its wake date, number of points and device; they never enter the score and are omitted when no night ever qualified (never a 0 or an average). `baseline_warming` lists the channels that have the night of D but fewer than 7 baseline nights.
- **After a change.** A late point, a replaced or shifted night episode or a source correction changes the night value of its wake date (old and new window both); the dates that read it in the baseline or the recent window (D … D+29) are recomputed.

> **About the weights.** HRV is given the largest single weight. Practitioner sources treat HRV as a primary recovery marker [[3]](#ref-3) [[4]](#ref-4), but neither gives a weighting, so the choice of weight is a design decision. The specific values 0.40 / 0.25 / 0.35, the 0.6 / 0.4 blend of "today" and "recent 7-day" z-scores, and the constants 70 and 15 have no published source: they are expert-chosen starting values (`docs/science-audit/hrv-rhr-readiness.md`, F1–F2). Earlier text of this document described a 40 / 30 / 30 ratio model; that is no longer the code.

### HRV sub-score

`z_today = (HRV_today − baseline_mean) / baseline_SD`, `z_trend = (mean of recent 7 − baseline_mean) / baseline_SD`

`HRV_z = 0.6·z_today + 0.4·z_trend`; contribution = `0.40 × HRV_z`. If the baseline SD is below 1e-9, z is 0. Values are the raw daily HRV in ms, without a log transform (`readiness_hrv_math_v1.sql:2-12`).

> Using personal baseline rather than population norms is the recommended approach for HRV interpretation: individual longitudinal changes are more meaningful than cross-sectional comparisons [[6]](#ref-6).

### Resting HR sub-score

Same shape as HRV with the sign reversed (lower RHR is better):

`RHR_z = −(0.6·(RHR_today − baseline_mean)/baseline_SD + 0.4·(mean of recent 7 − baseline_mean)/baseline_SD)`; contribution = `0.25 × RHR_z`. Baseline SD below 1e-9 → 0 (`readiness_score_v1.sql:27-30`).

### Sleep sub-score

Sleep is measured in hours of sleep per night, with the same shape as HRV (higher is better):

`Sleep_z = 0.6·z_today + 0.4·z_trend + duration_penalty + variability_penalty`; contribution = `0.35 × Sleep_z` (`readiness_score_v1.sql:31-35`).

The two penalties are added to the z-score directly, in z units; they are not caps on a 0–100 score.

**Duration penalty** — based on the mean of the recent 7 values, with a penalty for both short and long sleep [[8]](#ref-8) [[9]](#ref-9) [[20]](#ref-20) (`readiness_score_v1.sql:7-9`):

| Recent 7-day mean sleep | Penalty (z units) |
|---|---|
| < 5.0 h | −1.5 |
| < 5.5 h | −1.0 |
| < 6.0 h | −0.5 |
| ≥ 6.0 h | 0 |

Formulas 3 to 7 also subtracted −0.5 at a 7-day mean ≥ 9.5 h and −1.0 at ≥ 10 h (oversleep). Formula 8 removes that penalty (science audit sleep #11, hrv P10): it contradicted the sign of the sleep z in the same formula, the wearable overestimates sleep time, and long sleep during illness is already seen by the illness channel. Formula 8 also takes `z_trend` of sleep from the six nights before today (positions 2..7), so today's night enters the sleep z once (sleep #14); formulas 3 to 7 used positions 1..7, which gave today a weight of 0.6 + 0.4/7. The penalties keep the 7-night window with today.

**Variability penalty** — coefficient of variation of the recent 7 values (population SD / mean × 100): > 25 % → −0.5; > 15 % → −0.25; otherwise 0 (`readiness_score_v1.sql:10-11`).

Formula 3 does not cap the positive side of the sleep z (sleeping more than usual); formulas 4 to 8 clamp the z part to [−2.5, +1.0].

> **Why did formulas 3–7 penalize oversleep?** A 2025 meta-analysis of 79 cohort studies (Ungvari et al.) found that sleep ≥ 9 hours is associated with **34% higher all-cause mortality** (HR 1.34, 95% CI 1.26–1.42) — a stronger effect than short sleep (14% higher, HR 1.14) [[20]](#ref-20). This is epidemiological evidence about long-term mortality, not about acute recovery, and the code applies its penalty only from 9.5 h (−0.5) and 10 h (−1.0), not from 9 h. The penalty thresholds and step sizes, and the variability thresholds, have no published source (`docs/science-audit/hrv-rhr-readiness.md`, F4). Long sleep can also be an expected response to illness or prior sleep loss.

### Readiness labels

| Score | Label | Tip |
|---|---|---|
| ≥ 80 | Optimal | Great day for a challenging workout |
| ≥ 50 | Fair | Moderate activity is fine; listen to your body |
| < 50 | Low | Focus on recovery, avoid intense exercise |

### Recovery % bar
`recovery_pct = readiness_score` (same value, displayed as a progress bar)

---

## Readiness History

Available at `GET /api/readiness-history?days=N` (default 30, max 365).

For each output day D, the score is computed using a **sliding 30-day window**: HRV, RHR, and sleep_total values for D and the 29 days before D, sorted most-recent-first (D is index 0). The same readiness formula applies (the `history` reader of `readiness_score_v1`). Formula 5 reads the night series of heart rate and HRV (calendar windows D-6..D and D-29..D-7 over wake dates) and the same sleep series; the `history` reader of `readiness_score_v5` has no evidence caps, so a history date is scored from the nights of that date and earlier only.

**Important**: the `valsBefore` helper in `briefing.go` sorts days by **date** descending, so index 0 is always the most recent calendar day — not the highest-value day. An earlier bug sorted by value, which inflated "recent" averages.

---

## Section cards (Recovery / Sleep / Activity / Heart & Lungs)

Each section has its own point-based score that maps to **good / fair / low**.

**Important**: Section cards use different window parameters than Readiness:
- **Recovery**: the night heart rate and HRV of the readiness score with its norm (nights D-29..D-7, at least 7)
- **Activity**: 3-day recent against the median of the 28 days before, at least 10
- **Sleep / Cardio**: 3-day recent, baseline = all 30 days — requires ≥ 3 days

### Recovery section

Inputs: HRV and Resting HR (≥ 7 days required per metric).

#### HRV threshold — dynamic ±1 SD

Instead of a fixed ±5% threshold, the HRV threshold is computed from the **standard deviation of the baseline window** (days 6+):

```
thresholdPct = stddev(HRV_baseline) / mean(HRV_baseline) × 100
```

Clamped to [3%, 15%] to handle sparse or very stable data.

| Condition | Points |
|---|---|
| HRV recent > baseline + thresholdPct | +2 |
| HRV recent within ±thresholdPct of baseline | +1 |
| HRV recent < baseline − thresholdPct | +0 |
| RHR recent < baseline − 2% | +2 |
| RHR recent within −2% to +3% of baseline | +1 |
| RHR recent > baseline + 3% | +0 |

Max possible: 4 points (if both metrics available).

| Ratio (score / max) | Status |
|---|---|
| ≥ 0.75 | good |
| ≥ 0.40 | fair |
| < 0.40 | low |

> **Why dynamic SD threshold?** A fixed 5% threshold ignores individual HRV variability. Someone with a coefficient of variation (CV) of 2% would trigger "below baseline" on normal fluctuation noise; someone with CV 20% would rarely trigger it even when meaningfully depleted. A ±1 SD threshold (as a % of baseline) adapts to each person's natural day-to-day variability, giving fewer false positives for high-CV individuals and fewer missed detections for low-CV individuals [[4]](#ref-4) [[6]](#ref-6).

**Trend arrows on detail rows:**
- HRV: up if > threshold, down if < −threshold, otherwise stable
- RHR: inverted — up (good) if < −3%, down (bad) if > +3%

---

### Sleep section

Inputs: sleep_total, sleep_deep, sleep_rem, sleep_awake (≥ 3 days required).
The points come from a fixed duration scale. The note beside the duration
compares the latest night with the usual sleep (`usual_hours` of
`grid_sleep_days`); without a usual value there is no note.

**Night alignment.** The section reads calendar-aligned nights
(`internal/health/aligned_daily.go`): each night's deep, REM and awake values
come from that same night, never from the latest night where the stage
happened to be recorded. "Recent" is the 3 most recent nights with recorded
sleep in the 30-day window. The deep-share and awake bonuses require all
three of those nights to carry the value. A night with no awake row counts as
0 h awake only under the structural-zero rule below; otherwise its awake time
is unknown. The displayed deep/REM shares are the latest recorded night's own
stages (omitted when that night has none).

**Structural-zero awake** (same rule as `ok_awake_structural_zero`): hourly
rollups drop `sleep_awake` rows with `qty = 0`, so a night with `sleep_total`,
no awake row, and staged sleep (deep + REM + core) within 2% of `sleep_total`
woke 0 h. Coarse-only nights (RingConn, iPhone) and nights whose stages do not
add up keep awake unknown.

**Duration score** [[8]](#ref-8):

| Recent avg sleep | Points |
|---|---|
| ≥ 7 h | +3 |
| ≥ 6 h | +2 |
| ≥ 5 h | +1 |
| < 5 h | +0 |

**Deep sleep score** (% of total sleep):

| Deep % | Points |
|---|---|
| ≥ 15% | +2 |
| ≥ 10% | +1 |
| < 10% | +0 |

**Awake time bonus:**

| Recent avg awake | Points |
|---|---|
| < 0.5 h | +1 |

**Sleep regularity bonus** (≥ 7 days required) [[10]](#ref-10) [[33]](#ref-33) [[34]](#ref-34):

Two paths, in priority order:

1. **Sleep Regularity Index (SRI)** — primary, used when ≥ 7 calendar days of per-segment minute-level sleep data are available (iOS health-sync per-segment pushes; HAE midnight-summary nights alone cannot drive this).

   Formula (Phillips & Czeisler 2017): `SRI = 200 × p − 100`, where `p` is the fraction of (minute, day) pairs whose sleep/wake state matches the same minute on the previous day, computed over a 14-day rolling window.

   **Window and pairing (SRI formula v3).** The window is the 14 *completed* tenant-local calendar days before today: today is unfinished and is never compared, and "today" uses the tenant timezone (`timezone` setting / `REPORT_TZ`), not the server clock. A day is compared only with the calendar-adjacent previous day; a day with no sleep observation is unknown, not awake, so a skipped night breaks the chain instead of pairing day D with D−2. `p` is computed over the adjacent pairs actually present (`p = 1 − mismatch minutes / (pairs × 1440)`). SRI is available with ≥ 7 observed days and ≥ 6 adjacent pairs. v1 (observed-day `lag()`, window included today, server-clock anchor) is superseded; v2 remains readable. For new v3 receipts a day needs at least 180 distinct sleep minutes across the union of intervals. This coverage heuristic can exclude very short nights and accept long naps. New values apply forward only; no history was recomputed.

   | SRI | Points | Tier (UK Biobank, Cribb et al. 2023 [[33]](#ref-33)) |
   |---|---|---|
   | ≥ 75 | +1 | protective (HR 0.90 mortality) |
   | 50–75 | +0 | neutral |
   | < 50 | +0 | clinically irregular (HR 1.53 mortality) |

2. **stddev fallback** — requires at least 10 recorded nights when SRI is unavailable.

   | stddev(sleep_duration over window) | Points |
   |---|---|
   | ≤ 0.5 h | +1 |
   | > 0.5 h | +0 |

Max possible: 7 points.

| Total points | Status |
|---|---|
| ≥ 5 and recent duration ≥ 6 h | good |
| Otherwise ≥ 6 h, or 5 to < 6 h with ≥ 3 points | fair |
| Remaining cases | low |

> **Why SRI over stddev?** stddev of nightly duration is a coarse proxy — it ignores *when* the user slept, only *how long*. Two people both averaging 7±0.5h can have wildly different circadian regularity (e.g. 23:00→06:30 vs nightly 02:00→09:30 vs erratic 21:00→04:00 / 02:00→09:00). SRI directly measures pairwise consistency at the minute level. Cribb et al. 2023 (UK Biobank, n ≈ 88 000, [[33]](#ref-33)) gives the percentile thresholds used above; they were derived for that study's SRI implementation, and a different implementation can place the same night in another tier ([[34]](#ref-34)), so the cut-offs are approximate for this code. RIRI 2026 [[34]](#ref-34) shows alternative SRI formulations diverge enough at the tails to flip clinical conclusions, so we pin the original Phillips & Czeisler 2017 algorithm rather than re-deriving.

**REM display** (not scored, shown for info):
- Ideal: ≥ 20% of total sleep
- Formula: `recent_rem / recent_total × 100`

**Consistency display:**
- When SRI is available: `SRI N` (or `SRI N (n=k)` if fewer than 14 days contributed). Trend: up if ≥ 75, down if < 50, stable otherwise.
- With at least 10 recorded nights and no SRI, show `±Xh` legacy stddev. Trend: up if ≤ 0.5h SD, down if > 1.0h SD, stable otherwise.

---

### Activity section

Inputs: step_count (SUM), active_energy (SUM), apple_exercise_time (SUM).

**Steps score:**

| Steps recent vs baseline | Points |
|---|---|
| Within −10% or better | +2 |
| Within −30% | +1 |
| Below −30% | +0 |

**Active calories score:** same thresholds as steps.

**Exercise time score:**

| Recent avg exercise | Points |
|---|---|
| ≥ 30 min/day | +2 |
| ≥ 15 min/day | +1 |
| < 15 min/day | +0 |

Max possible: 6 points (if all three metrics available).

| Ratio | Status |
|---|---|
| ≥ 0.70 | good |
| ≥ 0.40 | fair |
| < 0.40 | low |

---

### Heart & Lungs section

Inputs: blood_oxygen_saturation (AVG), vo2_max (AVG), respiratory_rate (AVG).

**SpO₂ score** [[11]](#ref-11) [[12]](#ref-12):

| Recent avg SpO₂ | Points |
|---|---|
| ≥ 95% | +2 |
| ≥ 92% | +1 |
| < 92% | +0 |

> The 95% threshold matches the WHO action threshold [[12]](#ref-12). The 92–95% partial-credit band reflects the BTS guideline floor: below 92% is hypoxaemia for most adults, while 92–95% indicates reduced respiratory reserve [[11]](#ref-11).

**VO₂ Max score** [[13]](#ref-13) [[14]](#ref-14):

| VO₂ Max % change vs baseline | Points |
|---|---|
| > −3% | +2 |
| > −8% | +1 |
| ≤ −8% | +0 |

> VO₂ max is recognised by the AHA as a clinical vital sign [[14]](#ref-14). A 122 000-patient study found each 1-MET improvement in CRF reduces all-cause mortality risk by ~13% [[13]](#ref-13). Consumer wearable VO₂ estimates have ±10–15% error vs. lab measurement — trend tracking is more reliable than absolute values.

**Respiratory rate score** [[15]](#ref-15):

| Recent avg RR | Points |
|---|---|
| 12–20 br/min (normal) | +2 |
| 10–24 br/min (borderline) | +1 |
| Outside 10–24 | +0 |

> 12–20 br/min is the universally agreed adult resting normal (StatPearls, ALA, Cleveland Clinic) [[15]](#ref-15).

Max possible: 6 points.

| Ratio | Status |
|---|---|
| ≥ 0.70 | good |
| ≥ 0.40 | fair |
| < 0.40 | low |

---

## Headline signal (cross-metric)

The briefing surfaces **one** prominent signal at the top of the response in
`response.headline`. Single-metric "all good" verdicts in the presence of
multiple stress signals are a known clinical failure mode (Meeusen 2013
[[16]](#ref-16)) — the headline forces the
multi-signal convergence to be visible.

Computed by the dbt macro `headline_v1` (`experiments/dbt_metrics/macros/headline_v1.sql`); `internal/health/headline_export.go` only renders its wording. Priority order:

### Priority 1 — Stress (multi-signal converging evidence)

Fires when **≥ 2** of the following stress markers are simultaneously true:

| Signal | Threshold | Evidence |
|---|---|---|
| RHR elevation | today − baseline ≥ **+5 bpm** | Not validated for healthy users. [[30]](#ref-30) reports, citing Garcia et al. 2023, that a > 5 bpm week-over-week rise in weekly-mean nocturnal RHR was associated with about 2.5× cardiovascular hospitalisation/mortality risk, in heart-failure patients. Dial 2025 [[31]](#ref-31) reports nocturnal RHR error of about 1–2 bpm (MAPE 1.7–3.0 %); it does not establish 5 bpm, and Apple Watch was not tested. |
| Sleep debt | today < **6.5 h** | Functional debt zone — below AASM ≥ 7 h [[8]](#ref-8) but above U-curve worst-case (< 5 h) [[20]](#ref-20). |
| HRV depression | z-score ≤ **−1.0** vs personal baseline | 1 SD below baseline; matches the dynamic-threshold approach already used in `scoreRecovery` (Addleman 2024 [[6]](#ref-6)). |
| Sleep fragmentation | awake_today > **0.5 h** | Same threshold used by `scoreSleep` for the consolidated-sleep bonus. |

"Today" is the LastDate calendar day. Every marker reads a calendar-aligned
series and needs a value on that day: an RHR, sleep or awake value from an
earlier day never stands in for today, so a stale reading cannot fire the
stress headline or its Readiness cap. Baselines are the values from calendar
days 8–30 (at least 2 of them, and 9 days with data in total). Awake uses the
structural-zero rule from the Sleep section.

> **Why ≥ 2 signals?** Single-marker triggers have too many benign explanations
> (alcohol, late workout, stressful day at work). Two or more *simultaneous*
> markers is the recognised early-overreaching / early-illness pattern
> (Mishra 2024 [[21]](#ref-21), persistent COVID changes 2025 [[32]](#ref-32)).

When a stress headline fires, the **coherence pass** (see below) downgrades a
"good" Recovery section to "fair" with an explanatory summary, and caps
Readiness label at "Fair" (max 65) regardless of the numeric score from the
weighted formula.

### Priority 2 — Sleep debt (single signal)

Fires when sleep < 6.5 h but no other stress markers — purely informational
("watch that this doesn't become a pattern"). Coherence pass caps Readiness
at 65: per Walker 2017 and Watson 2015 [[8]](#ref-8) sleep debt cannot be
"erased" by one good HRV/RHR night, so an Optimal verdict is unwarranted.

### Priority 3 — Largest single |z-score| deviation

When nothing rises to "stress" or "sleep_debt", the headline shows the metric
that deviates most from personal baseline. Mapping:

| |z-score| range | Severity |
|---|---|
| ≥ 1.5 | warning |
| 0.5 – 1.5 | info |
| < 0.5 | "stable" headline (positive framing) |

Direction sets `severity = positive` for HRV↑ / RHR↓ / sleep↑.

### Headline of readiness formula 5 (`headline_v2`)

Formula 5 receipts use the dbt macro `headline_v2` (`experiments/dbt_metrics/macros/headline_v2.sql`, key per receipt through `readiness_headline_v5`); `headline_v1` stays for formulas 3 and 4. The decision logic and every threshold above are unchanged. The inputs differ:

- Heart rate and HRV are the **night values** of the receipt (`NightHR`, `NightHRV`), not day averages; the heart rate signal is labelled `night_heart_rate` (was `resting_heart_rate`) and its texts say "heart rate in sleep" (`headline_part_night_hr`, `headline_dev_night_heart_rate_above_baseline` / `_below_baseline`). A daytime measurement never moves the headline.
- A night channel needs the night dated D and at least **7** baseline nights, dated D-29..D-7, of the cohort (device + epoch + method) of the night of D; `headline_v1` accepted 2. A night of another cohort never enters the baseline. No present-days minimum applies to a night channel.
- A missing night of D, a short baseline or a cohort change give no delta for the channel: it fires no stress signal and is no deviation candidate. Missing data never produces `stress`, `sleep_debt` or a cap.
- Sleep keeps the calendar-aligned day series of `headline_v1` (`HeadlineSleep`, 9 days with data in total and 2 baseline days) and the awake hours (`HeadlineAwake`).

### Headline payload

Every headline carries `metrics: HeadlineMetricDelta[]` with concrete numbers
(today's value, baseline, absolute Δ, percent Δ, z-score, unit) so the UI and
AI briefing can render specific phrases like *"RHR 68 bpm, +6 vs your norm 62"*
instead of *"in normal range"* (Altini 2021 [[4]](#ref-4): personal-baseline
deltas are the recommended display).

---

## Coherence pass

After all sections + readiness are computed, `applyCoherencePass` reconciles
the headline with section verdicts so the briefing is **internally consistent**:

| Headline | Action |
|---|---|
| `stress` | Recovery `good` → `fair` with `rec_summary_fair_stress`. Readiness label capped at "Fair" (score ≤ 65). |
| `sleep_debt` | Readiness label capped at "Fair" (score ≤ 65). |
| `single_deviation` / `stable` | No changes. |

> **Why cap, not zero out?** A capped score retains useful gradation between
> "borderline" and "very bad" while preventing the dashboard from declaring
> Optimal during converging stress. This is a design choice: when multi-marker
> signals diverge, the score defers to the conservative reading. Converging-evidence
> reasoning ([[16]](#ref-16)) supports treating such signals as stronger, but no
> source prescribes a score cap.

---

## Energy Bank legacy fallback

> **Status:** this is the compatibility fallback computed by the dbt macro `energy_legacy_v1_f4` (read in `internal/storage/energy_guidance_sql.go`). The normal dashboard/report path uses the latest v2 row from `energy_snapshots` when one exists for the requested local date. The legacy formula remains for fresh tenants, cold-start days, and older compatibility history; it is not the source of truth for current Energy Bank methodology.

The fallback is returned in `response.energy_bank` only until the storage
briefing path replaces it with the latest v2 snapshot. Formula 4 retains measured activity and autonomic stress in the
remaining balance. Morning readiness determines the fallback action.

### Pipeline

1. **Capacity** (0–100, fixed at briefing time) = readiness score, which
   already blends sleep + HRV + RHR with the U-shaped duration penalty
   (Watson 2015 [[8]](#ref-8), Walker 2017).
   We re-use the readiness number rather than deriving an analogous one — at
   morning they should be the same, and any drift between them would be more
   confusing than helpful.

2. **Strain** (0–100) — ACWR-flavoured load (Gabbett 2016 [[2]](#ref-2)):
   ```text
   strain = clamp01( 0.5 * (steps_today / steps_chronic_28d)
                   + 0.5 * (active_energy_today / kcal_chronic_28d) ) * 100
   ```
   Today's partial sums come from `hourly_metrics` using the same
   preferred-source pick (Apple Watch > iPhone > best other) as
   `buildDailyMetricCol`, so the intraday numerator stays consistent with the
   chronic denominator computed over `daily_scores`. Chronic 28d excludes
   today (so an active morning doesn't bias its own baseline). Ratio 0.8–1.3
   is the "sweet spot" and >1.5 the "spike" zone in Gabbett's ACWR work
   ([[2]](#ref-2)); the link to injury is associative, not causal. The codebase deliberately stops short of an injury-prediction
   claim — ACWR is a *vocabulary* for verdict gating, not a prediction model
   (Impellizzeri 2020 [[40]](#ref-40); 2021 [[41]](#ref-41)).

3. **Stress** (0–100) — one-sided z-scores of RHR (positive only) and HRV
   (negative only) against personal baseline:
   ```text
   rhr_z   = max(0,  zScore(rhr_today, baseline, sd))
   hrv_z   = max(0, -zScore(hrv_today, baseline, sd))
   stress  = clamp01( (rhr_z + hrv_z) / 2 ) * 100
   ```
   Only the *bad* direction of each axis matters — a low RHR or high HRV is a
   recovery signal, not stress. Z-score normalisation against personal
   baseline is a common approach for individualised wearable analytics
   (Addleman 2024 [[6]](#ref-6)).

4. **Drain** with allostatic-load multiplier:
   ```text
   drain   = strain * (1 + 0.5 * stress/100)        # up to 1.5x at stress=100
   current = max(0, capacity - drain)
   ```
   The same active day costs more when autonomics are already taxed — this
   is the McEwen 1998 / 2024 PNAS allostatic-load shape [[38]](#ref-38),
   conservatively parameterised. Without intraday HR we cannot model
   parasympathetic *refill*; the fallback therefore monotonically drains
   through the day. v2 fixes this with cross-day state and sleep restore.

### Morning advice and partial data

The fallback needs a measured night on the briefing date and positive
readiness. Readiness up to 25 yields `rest`, up to 45 yields
`active_recovery`, and above 45 yields `moderate`. Formula 3 receipts
retain their original HRV thresholds. The stage 6 snapshot path uses its
own morning bands and keeps the recovery debt and illness restrictions.
Neither new path makes a second adjustment for a single HRV reading.

For missing sleep, show the most recent qualifying snapshot with its
date. Advice based on that value has low confidence for the first two
days. From day three the historical number remains visible without an
Energy recommendation. A fresh final readiness score can still support
guidance, subject to the usual safety restrictions.

---

## Energy Bank v2 (current shipped path)

> Full specification and operational details: [`ENERGY_BANK.md`](./ENERGY_BANK.md).
> v2 writes `energy_snapshots`, reads the latest local-date snapshot into the
> dashboard/report `energy_bank` field, and serves hourly history from the same
> table. Legacy `daily_scores.energy_*` columns remain compatibility-only.

Three structural problems with the legacy fallback were discovered through an empirical
prototype run on 90 days of real data, on **two distinct users** (one
sedentary with clean data, one mixed-source with frequent sync gaps):

| v1 problem | Symptom on real data | Root cause |
|---|---|---|
| **Saturation / squashing** | `capacity` pinned at 100 on 28/31 typical days; `bank_eod` never below 18 | `clamp01(today_load / 28d_chronic) × 100` treats a typical day as maximum strain. Ratio = 1.0 → strain = 100. |
| **No multi-day carryover** | A 5-night sleep deficit gets fully erased by one good night because v1 has no state across days | Capacity is set fresh from readiness each morning — yesterday's residual is discarded |
| **Linear restore overshoots** | Even after `bank_eod = 3` (real bad day), one normal night returns user to ~100 the next morning | `restore = sleep_total × efficiency × quality_weight` is additive in absolute units; saturates at the ceiling |

### Core model — asymptotic restore (Garmin Body Battery family)

Replaces the additive `capacity = bank_yesterday + restore` with a
contraction-mapping form:

```
> **Energy revision 6 (science audit stage 6):** no `structure_factor`, drain normalised to the usual active kcal (28th smallest measurement of D-56..D-1, factor 500/usual, [0.4, 2.0]; 0.4 with fewer than 28 measurements), verdict formula 2 on the morning capacity without `push_hard`, bands formula 2 (p10/p30/p70, defaults 40/70/90). Details: `docs/CALCULATION_UPDATES.md`.

sleep_quality ∈ [0, 1] = duration_factor · efficiency_factor · structure_factor
   duration_factor   = clamp01(sleep_total_h / 8)
   efficiency_factor = sleep_total / (sleep_total + sleep_awake)   # missing sleep_awake = structural 0 only if deep+rem+core is within 2% of sleep_total (formula v4)
   structure_factor  = max(0.5, 1.0 − max(0, 0.15 − deep_pct)
                                    − max(0, 0.20 − rem_pct))   # ≤ 1.0

capacity_today = bank_yesterday + (100 − bank_yesterday) · sleep_quality
bank_eod       = clamp(capacity_today − drain_today, −50, 100)
```

Three properties this gives that the additive form did not:

1. **Multi-night sleep deficit accumulates.** A 3-night stretch of poor sleep
   drags the bank down progressively because each morning starts from a lower
   asymptotic anchor. Validated empirically: a single bad night (5.4 h, drain
   62) keeps the bank capped at 73/100 the next morning even after a normal
   7.1 h sleep.

2. **Capacity never pins at the ceiling.** Across 90 simulated days, capacity
   hit 100 zero times (v1 pinned 28/31). The bank distribution gains a real
   lower tail — p10 = 17 vs 35 in additive — making the chart actually
   informative.

3. **`structure_factor` only penalises, never rewards above 1.0.** The
   asymptote already provides the upper bound; bonus weights would just chase
   a ceiling that already exists. The `[0.5, 1.0]` range is intentional, not
   a clamp artefact.

### Drain — additive, calorie-only at v2.0

```
drain = α · active_energy_kcal     # α ≈ 0.08 at v2.0 launch
      + β · max(0, HR_avg − RHR_baseline) · duration_min   # β = 0 in v2.0
```

The `β`-term schema is reserved from day one (lives in `components` JSONB)
because it covers the *illness/stress* signal kcal misses: high RHR with
normal calories (fever, acute stress) should drain. Activated in v2.2 when
HR-per-hour reads land. v2.0 ships with calories alone — sufficient for
non-athletic profiles per the prototype.

### Signed bank with floor at −50

The bank in DB is stored signed (so AI receives "you're 15 in the hole"
distinguishable from "you're at 0") but rendered clamped to `[0, 100]` in
the API. The signed floor is `−50`: beyond that the integration is noise,
not signal. The cross-user prototype confirmed this — one tenant's bank
ran to −54 during a missing-data cascade, validating the need for a
symmetric clamp.

### Bootstrap — seed-erasing forward iteration

Asymptotic restore is a contraction mapping; any seed gets exponentially
forgotten through the `(100 − bank) · sleep_quality` factor. Empirically,
seeds {10, 50, 90} converge to within 0.005 by day 7 and bit-identical by
day 9. This means **no seed state is persisted**: on every recompute,
walk forward through the last 14 days of history starting from
`bank = 50.0`. By the time iteration reaches "today", the seed is
mathematically forgotten.

This single mechanism handles every edge case cleanly: new user
post-warmup, existing user at v2.0 launch, formula-version bump,
short/medium data gaps, and recovery from `stale` state — no
special-case branches in code.

### Missing-data handling — trailing-average imputation

Cross-user prototype revealed that `sq=0` on missing-sleep days causes
catastrophic bank collapse (drain still applies, restore is suppressed —
intermediate days integrate to deep negative territory). Fix:

```
if sleep_total, deep or rem missing for day d:   # missing awake is not a gap when stages sum to total ±2% (v4)
   sq[d] = avg(sleep_quality over last 7 days with valid, NON-IMPUTED data)
   flags |= 'imputed_sleep'
```

The **non-imputed-only** lookback is critical — without it, after a few
imputed days the trailing average is computed mostly from previously
imputed values, creating a feedback loop that drifts the bank to a
constant. Imputation tracks the validity flag through the iteration.

### Three-state trust model

Imputation isn't all-or-nothing. The signal degrades smoothly with gap
size, and so should user trust:

| State | Trigger | Render | AI usage |
|---|---|---|---|
| `fresh` | ≤ 1 imputed day in last 7 | normal, no flags | Used in RECOMMENDATION |
| `estimated` | 2–4 consecutive imputed days **or** 2–4 in 14d window | dotted-line graph + "estimated" badge | Used with prompt hedge "based on 7d trailing pattern" |
| `stale` | ≥ 5 consecutive imputed days **or** > 7 in 14d window | bank not rendered; "No recent data" placeholder | Not used; AI pivots to "sync your watch" advice |

Two parallel triggers (`consecutive` and `proportion`) catch two
different failure modes: a clean stretch of bad sync vs scattered gaps
that accumulate (one tenant in the prototype had 23 % scattered gaps —
a single-threshold rule wouldn't have caught it).

After exiting `stale`, the bank enters a 3-day `recovering` state computed
via fresh forward-iteration with `seed = 50`, ignoring frozen pre-stale
snapshots. 5+ days without data could mean illness, travel, burnout or
sensor failure — re-bootstrap is safer than blind continuation.

### Personalisation methodology (v2.5)

v2.5 adds per-user `α_factor` calibration. The mechanism is principled
rather than gradient-based: any tuning of the formula based on its own
output is overfitting. We need an **external signal the formula doesn't
see** — *next-morning HRV at lag = +1*. If the formula is calibrated
for a user, `bank_eod[d]` should correlate positively with `hrv[d+1]`
(low bank → poor recovery → tomorrow's autonomic markers reflect it).

```
on a 30-day rolling window:
   r = pearson(bank_eod[d], hrv[d+1])
   
   data-quality preflight:
     if missing_data_pct > 10%: skip calibration, alert "check sensor sync"
   
   sign requirement:
     if r < 0: alert "formula doesn't fit this user", do NOT auto-tune
   
   magnitude rubric:
     r < 0.2  → wait, do not auto-tune
     0.2..0.3 → narrow tune: α_factor ∈ [0.8, 1.2]   ← prevents edge-solution
     0.3..0.5 → full grid:   α_factor ∈ [0.5, 1.5]
     ≥ 0.5    → strong signal: α_factor ∈ [0.4, 1.7]
```

**Three guardrails** caught silently in the prototype:

1. **RHR sign-flip on daily aggregates.** The original v2.5 plan included
   RHR as a second signal; on real data the sign was inverted (low bank
   correlated with *low* next-day RHR — vagal rebound after exertion +
   Apple Watch's retrospective RHR aggregation timing). Dropped from
   personalisation; reintroduction requires morning-only RHR from
   `metric_points`, not the daily aggregate.

2. **Edge-solution defence.** Unconstrained grid search on this user's
   data preferred α = 0.04 (half of base), gaining Δr = 0.019. Edge
   solutions in optimisation almost always indicate misspecification, not
   personalisation. The narrow-tune band `[0.8, 1.2]` clamps marginal-r
   tunes so a tiny statistical signal can't trigger a large formula
   shift. Only when r ≥ 0.3 does the full search range open.

3. **Data-quality preflight separates two failure modes.** "Formula
   doesn't fit this user" (model issue, alert and review) and "We lack
   the data to know" (sensor issue, alert user) both produce weak
   correlations but require different actions. Conflating them is the
   default rubric mistake.

### Validation methodology — empirical, cross-user, pre-implementation

The full v2 design was validated against real data **before any code was
committed**. The validation rule is: every architectural decision must
be defensible against at least two distinct user profiles. Six bugs
were caught and design-changed pre-commit:

| Bug | Caught by |
|---|---|
| Squashing (v1 ceiling pin) | 31-day owner-profile simulation |
| Missing multi-day carryover | 31-day simulation showed only 2-day declines; 90-day produced 15 cascades up to 5 days deep |
| RHR sign-flip in personalisation | Owner-profile proto-personalisation with both signals |
| Unconstrained grid search edge solution | Owner-profile grid showing optimum at α = 0.04 boundary |
| Missing-data formula collapse | Second-profile 90-day simulation (missing-sleep days produced false "battery=0" verdicts) |
| Single-threshold staleness misses scattered gaps | Second-profile gaps scattered, not consecutive — a `consecutive`-only rule would not have caught them |

The cross-user pattern is the load-bearing methodology choice. A formula
that works on one well-behaved dataset always works "on paper". Only a
second user with different physiology and different data quality
exposes the assumptions the first user happened to satisfy. This
methodology is to be repeated for every future Energy Bank revision.

### References (v2-specific)

- **Garmin Body Battery** (2018+) — popularised the asymptotic
  state-machine design where rest charges by `(100 − current) · rate`.
  No formal whitepaper, but the mechanism is reverse-engineerable from
  Garmin's documentation and is the canonical implementation of the
  pattern adopted here.
- **Banach fixed-point theorem** — formal basis for the
  contraction-mapping property used in seed-erasing bootstrap. The
  empirical convergence test (3 seeds, exponential gap decay) is the
  applied validation of this theorem on real data.
- **HRV residual analysis as personalisation signal** — Vesterinen 2016
  [[37]](#ref-37) uses HRV deviation against personal baseline to guide
  prescription; calling it the gold-standard external-signal residual
  overstates that evidence for adaptive training prescription.

---

## Overall status

Aggregates the statuses of all available sections.

| Condition | Overall |
|---|---|
| 2 or more sections are "low" | low |
| fair + low sections > good sections | fair |
| otherwise | good |

---

## Metric cards (top row)

5 cards: Steps, Sleep, HRV, Resting HR, Respiratory Rate.

Each card shows:
- **Value**: **today's** value (`vals[0]`, most recent day)
- **Trend %**: `(today − baseline) / baseline × 100`, rounded to 1 decimal
  where baseline = `avg(all 30 days)`
- **Trend label**: positive if > +3%, negative if < −3%, neutral otherwise

---

## Activity vs Recovery chart (Correlation)

Shows the last **7 days** where both step count and HRV data exist on the same calendar day.

- **Load axis (left, %)**: daily step count normalized to the week's max steps
  Formula: `steps_day / max_steps_in_week × 100`
- **HRV axis (right, ms)**: daily average HRV in milliseconds

Only days where **both** metrics have data are plotted. If fewer than 2 matching days exist, the chart is hidden.

> ⚠️ Note: this chart shows correlation visually but does not compute a statistical correlation coefficient.

---

## Weekly Insights (up to 3)

### Insight 1 — Step consistency
Counts how many of the last 7 days had steps ≥ the 30-day average.

- ≥ 5 days → positive: "You hit your average step count on N of the last 7 days"
- < 5 days → warning: "Only N of 7 days above your average steps"

Requires: ≥ 7 days of step data.

### Insight 2 — HRV resilience after hard days
For each day in the overlapping steps/HRV window:
- A day is "high activity" if steps > 1.2 × 30-day average
- The **following day's** HRV is checked against the 30-day HRV average
- If following-day HRV < 95% of average → counted as "HRV dropped"

Array indexing: both slices are most-recent-first. Index `i` = today, `i+1` = yesterday.
Code checks `steps[i+1]` (yesterday was high-activity) → checks `hrv[i]` (today's HRV dropped).

Requires: ≥ 2 high-activity days in the window.

- If > half of high-activity days caused an HRV drop → warning
- Otherwise → positive

> Post-exercise parasympathetic recovery takes up to 24 h after light, 24–48 h after threshold and at least 48 h after high-intensity sessions [[1]](#ref-1); a drop that persists beyond that is a marker of autonomic stress. Chronic suppression (multiple high-activity days with persistent HRV drop) is associated with overreaching syndrome [[16]](#ref-16).

### Insight 3 — Sleep on active vs rest days
Splits the last 30 days into "active" (steps > average) and "rest" days, compares average sleep duration.

- Active sleep avg > rest sleep avg + 0.5 h → positive
- Rest sleep avg > active sleep avg + 0.5 h → warning
- Within 0.5 h → no insight generated

Requires: ≥ 7 days of both steps and sleep data, and at least 1 day in each category.

### Insight 4 — Overtraining warning
**High priority** — inserted at the front of the insight list so it always survives the 3-insight cap.

- Condition: `Activity status == "good"` AND `Readiness score < 50`
- Message: "Your activity is high despite signs of exhaustion. Risk of overtraining is elevated." (type: warning)

---

## Sleep Analysis panel

`response.sleep` (Go `computeSleepAnalysis`, SQL macro
`weekly_sleep_analysis`; both read `health.WeeklySleepInputs`). Inputs are the
**7 calendar nights ending at LastDate**, newest first, with `null` for a night
without data. Nights without recorded sleep are skipped, never replaced by an
older night.

| Field | Calculation |
|---|---|
| Nights | nights with sleep_total > 0 in the 7-day window |
| Total | avg(sleep_total) over those nights — in hours |
| Deep / REM sleep | avg over the same nights where the stage is recorded — in hours |
| Awake time | avg over the same nights where awake is known (structural zero included) — in hours |
| Efficiency | LastDate night only: `sleep_total / (sleep_total + awake) × 100` — green if ≥ 85%; 0 (unset) when that night is missing or its awake time is unknown |

`sleep_total` is **asleep** time for every source: the Apple Health XML
importer emits it for asleep stages only and skips InBed
(`internal/applehealth/parse.go`), Health Auto Export's `totalSleep` excludes
awake (`internal/handler/health.go`), and the iOS client sums deep + REM +
core (+ unspecified for unstaged sources) without awake or in-bed records
(health-sync `HealthKitManager.swift`). Time in bed is therefore
`sleep_total + awake`, the same efficiency as Energy Bank and Recovery
Stability. Before this change the panel used `(total − awake) / total`, which
under-reported (7 h + 1 h → 85.7% instead of 87.5%).

The weekly decision-capture receipt carries these aligned arrays as
`weekly_inputs_v2`; older `weekly_inputs_v1` receipts (per-metric compacted
arrays) are not replayed by the weekly catalog model.

---

## Multi-device deduplication (all SUM metrics)

When two wearables (e.g. Apple Watch + RingConn) both record the same day, raw `SUM` would double-count. **All SUM metrics** (steps, calories, sleep, exercise time, distance, etc.) use a **MAX-per-source** pattern:

```sql
SELECT MAX(source_sum)
FROM (
    SELECT date, source, SUM(qty) AS source_sum
    FROM metric_points WHERE metric_name = ? ...
    GROUP BY date, source
)
GROUP BY date
```

This picks the device with the highest daily total for each day, avoiding double-counting. Applied consistently in: `GetHealthBriefing`, `GetMetricData`, `GetDashboard`, `GetSleepSummary`, `GetReadinessHistory`, `GetLatestMetricValues`, `BuildDailyMetrics`.

SUM metrics are defined in `internal/storage/aggregates.go::SumMetrics`: step_count, active_energy, basal_energy_burned, apple_exercise_time, apple_stand_time, flights_climbed, walking_running_distance, time_in_daylight, apple_stand_hour, sleep_total, sleep_deep, sleep_rem, sleep_core, sleep_awake.

---

## Health Alerts (anomaly detection)

Alerts are **not score components** — they flag potential health issues based on statistical deviations from personal baselines. They appear in the `alerts` field of the briefing response.

### Respiratory rate anomaly [[21]](#ref-21) [[22]](#ref-22)

Triggers when the 7-day average RR deviates **> 2 SD** from the baseline. Windows are calendar-aligned: recent = the last 7 calendar days ending at LastDate (≥ 4 days with data), baseline = calendar days 8–30 (≥ 2 days), ≥ 9 days with data in total.

RR elevation often appears **1–2 days before** other markers during infection. Mishra et al. (2024) achieved 95% specificity for respiratory infection detection using a multi-signal algorithm (HR, RR, HRV). Used as an alert rather than a score component because false positives can be triggered by exercise, poor sleep, stress, and alcohol.

### Wrist temperature anomaly [[23]](#ref-23) [[24]](#ref-24)

Triggers when the 7-day average wrist temperature deviates **> 2 SD** from the baseline. Same calendar-aligned windows and coverage as the RR alert.

Temperature anomalies as small as 0.4°C over 2–3 weeks can be detected with < 10% error rate (Fuller et al. 2024, n = 63,153). Useful for early fever/inflammation detection. Not all users have Apple Watch wrist temperature data — the alert gracefully degrades if data is unavailable.

### HRV coefficient of variation (CV) [[18]](#ref-18) [[19]](#ref-19)

Documented rule: an alert when the HRV CV over the last 7 calendar days (≥ 4 days with data) exceeds **15%**. **Status:** the alert type `hrv_cv` exists in the `Alert` type, but no code that produces it was found in the current macros or Go sources (`docs/science-audit/hrv-rhr-readiness.md`, F19); this text may describe a rule that is not active.

**What the literature does and does not support.**
- The 15 % threshold has no source. The cited works use the CV of ln RMSSD, not of the raw SDNN that this system stores, and neither gives 15 % as a threshold.
- Plews et al. 2012 [[19]](#ref-19) is a study of two athletes; in the athlete with non-functional overreaching the CV of the 7-day ln RMSSD *decreased* (−0.65 %/week). It does not show that a high CV signals trouble. Plews et al. 2014 [[18]](#ref-18) concludes that at least 3 valid measurements per week are needed for the weekly mean; its abstract says nothing about CV as an overreaching indicator.
- A recent review (Esco et al. 2025) takes the opposite view: higher RMSSD CV "purportedly" indicates greater perturbation of autonomic homeostasis, often insufficient recovery, citing work by Flatt and Esco. So the idea that a high CV is a signal has literature support, but the direction depends on the phase (CV can rise with acute overload and fall in deep overreaching), and the evidence is mostly in athletes with morning measurements.
- Conclusion: "a high 7-day HRV CV is a signal worth watching" is plausible; "CV > 15 % means overreaching" is not established. Used alone, the rule would be a heuristic, not a validated detector (`docs/science-audit/verification-literature.md`, "Plews 2012 vs Esco 2025").

---

## Known limitations

1. **Each readiness component requires a minimum of data** — sleep at least 9 values; in formula 5 heart rate and HRV need the night of D and at least 7 baseline nights of the same cohort. With less, the component is skipped and the remaining weights are renormalised. Formula 3 (old receipts) gives a neutral 70 when every component is skipped (`neutral_no_components`) and caps a missing same-day measurement at 65; formulas 4 and 5 have neither (fewer than two components means no score).

2. **Section windows differ by design** — Recovery uses the nights and the norm of Readiness; Activity uses the last 3 finished days / the median of 28 days, and today joins only when it is over; Sleep scores the last 3 nights on a fixed scale and compares the latest night with the usual sleep. In Cardio, SpO₂ and breathing have fixed bounds, and VO₂max (a few values a month, too few for a usual value) compares its last 3 values with the mean of the 30-day window as a trend. The 3-day window makes these sections more responsive to acute changes.

3. **Recovery % = Readiness score** — they are literally the same number, displayed twice (score and progress bar).

4. **Correlation chart is visual only** — no statistical significance is computed.

5. **No absolute step threshold** — the usual number of steps is the personal median of the 28 days before, not a fixed 10,000. Intentional.

6. **Exercise time** — `apple_exercise_time` counts minutes in the Apple Watch Exercise ring, not total movement time.

7. **Readiness History `valsBefore` sorts by date** — an earlier version sorted by metric value, which put the highest-HRV days first and inflated "recent" averages. Fixed: now sorts by calendar date descending.

8. **Consumer SpO₂ accuracy** — consumer pulse oximeters overestimate SpO₂ by 2–3% in people with darker skin pigmentation [[17]](#ref-17). The 92% threshold may represent true saturation of ~89–90% for affected users.

9. **Consumer VO₂ max accuracy** — wearable VO₂ max estimates have ±10–15% error vs. laboratory testing. Trend direction is more reliable than absolute values.

10. **Sleep regularity** — requires ≥ 7 days of sleep data. With fewer days, no regularity bonus or display is shown.

11. **Missing days are excluded, not zero-filled** — if a metric has no data for a given day, that day is skipped entirely in the averaging arrays. This prevents NULL days from artificially depressing scores. Both the `daily_scores` cache path and the `metric_points` fallback path use this approach consistently.

12. **Respiratory rate and wrist temperature not in Readiness** — these are strong illness markers but are only used in the Cardio section card, not in the main Readiness formula. Adding them could improve early illness detection but would also add noise for healthy users.

13. **Timezone changes (travel)** — day boundaries are determined by `substr(date, 1, 10)` which uses the device's local time at recording. When travelling across timezones, Apple Watch/iPhone automatically update the offset (e.g. `+0100` → `+0800`). This means travel days may appear "compressed" (fewer hours when flying east) or "stretched" (more hours when flying west), causing artificially low step counts, calories, and sleep duration for those days. Readiness scores may dip temporarily due to the distorted data. The system self-corrects once 1–2 full days pass in the new timezone. A future improvement could detect mixed timezone offsets within a single day and flag it as a travel day.

---

## References

<a id="ref-1"></a>[1] Stanley J, Peake JM, Buchheit M (2013). *Sports Medicine*, 43, 1259–1277. — Full parasympathetic recovery after exercise: ≤24 h after light, 24–48 h after threshold, ≥48 h after high-intensity sessions. Replaces the earlier PMID 20381670, which belongs to a different (aortic stenosis) paper. [PubMed](https://pubmed.ncbi.nlm.nih.gov/23912805/)

<a id="ref-2"></a>[2] Gabbett TJ (2016). The training—injury prevention paradox: should athletes be training smarter and harder? *British Journal of Sports Medicine*, 50(5), 273–280. — Acute:Chronic Workload Ratio, 7-day acute window; zones 0.8–1.3 and >1.5 from the main text. Association only; see [40], [41] for criticism. [PubMed](https://pubmed.ncbi.nlm.nih.gov/26758673/)

<a id="ref-3"></a>[3] WHOOP Inc. HRV & Recovery Score Methodology. — "HRV will always be the single biggest factor in your recovery score." [whoop.com](https://www.whoop.com/us/en/thelocker/episode364-hrv-cv-explained/)

<a id="ref-4"></a>[4] Altini M (2021). On Heart Rate Variability (HRV) and readiness. *Medium / HRV4Training*. — Personal baseline approach; HRV weighted ~2× RHR. [hrv4training.com](https://www.hrv4training.com/blog2/daily-score-baseline-and-normal-range-an-overview)


<a id="ref-6"></a>[6] Addleman JS et al. (2024). Heart Rate Variability Applications in Strength and Conditioning: A Narrative Review. *Journal of Functional Morphology and Kinesiology*, 9, 93. — Individual baseline comparisons preferred over population norms: higher or lower values are relative to an individual's baseline HRV. Corrects the earlier author list ("Beattie K"). [PMC11204851](https://pmc.ncbi.nlm.nih.gov/articles/PMC11204851/)

<a id="ref-7"></a>[7] Esco MR, Fields AD, Mohammadnabi MA, Kliszczewicz BM (2026). Monitoring Training Adaptation and Recovery Status in Athletes Using Heart Rate Variability via Mobile Devices: A Narrative Review. *Sensors*, 26(1), 3. — RMSSD as the recommended HRV metric; weekly means and the CV of RMSSD discussed. Replaces the earlier "Gisselman 2026" entry, which is the same article as [25] (now removed). [DOI](https://doi.org/10.3390/s26010003)

<a id="ref-8"></a>[8] Watson NF et al. (2015). Recommended Amount of Sleep for a Healthy Adult. *Sleep*, 38(6), 843–844. — AASM/SRS consensus: ≥7 hours for adults. No consensus that longer sleep is harmful, and no upper bound is given. [PubMed](https://pubmed.ncbi.nlm.nih.gov/26039963/)

<a id="ref-9"></a>[9] Van Dongen HPA et al. (2003). The Cumulative Cost of Additional Wakefulness. *Sleep*, 26(2), 117–126. — Cognitive deficits at 6h vs 8h sleep over 14 days. [PubMed](https://pubmed.ncbi.nlm.nih.gov/12603781/)

<a id="ref-10"></a>[10] Windred DP, Burns AC, Lane JM et al. (2024). *Sleep*, 47(1), zsad253. doi:10.1093/sleep/zsad253 — Cohort SRI distribution (median 81, IQR 73.8–86.3; n ≈ 61 000) under a different SRI implementation. Does not contain the HR 0.97 / 0.99 comparison previously attributed to "Huang 2024, Sleep Health". [PMC10782501](https://pmc.ncbi.nlm.nih.gov/articles/PMC10782501/)

<a id="ref-11"></a>[11] British Thoracic Society (2017). BTS Guideline for oxygen use in adults in healthcare and emergency settings. — SpO₂ <92% is clinically significant; 94–98% target range for most adults. [BTS](https://www.brit-thoracic.org.uk/quality-improvement/guidelines/emergency-oxygen/)

<a id="ref-12"></a>[12] WHO (2011). Pulse Oximetry Training Manual. — Action threshold SpO₂ < 95%. [WHO PDF](https://cdn.who.int/media/docs/default-source/patient-safety/pulse-oximetry/who-ps-pulse-oxymetry-training-manual-en.pdf)

<a id="ref-13"></a>[13] Kokkinos P et al. (2018). Exercise Capacity and Mortality in Older Men. *JACC*, 71(9), 964–975. — 122 000-patient study: each MET improvement ↓ all-cause mortality ~13%. [JACC](https://www.jacc.org/doi/10.1016/j.jacc.2018.06.045)

<a id="ref-14"></a>[14] Ross R et al. (2016). Importance of Assessing Cardiorespiratory Fitness in Clinical Practice. *Circulation*, 134(24), e653–e699. — AHA recommendation to treat VO₂ max as clinical vital sign. [AHA](https://www.ahajournals.org/doi/10.1161/CIR.0000000000000461)

<a id="ref-15"></a>[15] Physiology, Respiratory Rate. *StatPearls*, NCBI Bookshelf. — Normal adult RR = 12–20 br/min. [NBK537306](https://www.ncbi.nlm.nih.gov/books/NBK537306/)

<a id="ref-16"></a>[16] Meeusen R et al. (2013). Prevention, Diagnosis, and Treatment of the Overtraining Syndrome. *Medicine & Science in Sports & Exercise*, 45(1), 186–205. — HRV as overtraining/overreaching biomarker; parasympathetic withdrawal pattern. [PubMed](https://pubmed.ncbi.nlm.nih.gov/23247672/)

<a id="ref-17"></a>[17] Sjoding MW et al. (2020). Racial Bias in Pulse Oximetry Measurement. *NEJM*, 383(25), 2477–2478. — Consumer oximeters overestimate SpO₂ by 2–3% in darker skin tones. [NEJM](https://www.nejm.org/doi/10.1056/NEJMc2029240)

<a id="ref-18"></a>[18] Plews DJ et al. (2014). Monitoring Training with Heart Rate Variability: How Much Compliance Is Needed for Valid Assessment? *Int J Sports Physiol Perform*, 9(5), 783–790. — A minimum of 3 valid measurements per week gives a valid weekly mean; the plateau is reached after 3–4 days. Checked against the abstract only. The abstract does not address CV, the ±0.5 SD band or a "conservative interpretation". [PubMed](https://pubmed.ncbi.nlm.nih.gov/24334285/)

<a id="ref-19"></a>[19] Plews DJ et al. (2012). Heart Rate Variability in Elite Triathletes. *Eur J Appl Physiol*, 112, 3729–3741. — Case study of two athletes; in the athlete with non-functional overreaching the CV of 7-day ln RMSSD decreased (−0.65 %/week). Does not validate CV as a fatigue marker. [PubMed](https://pubmed.ncbi.nlm.nih.gov/22367011/)

<a id="ref-20"></a>[20] Ungvari Z, Fekete M, Varga P et al. (2025). Imbalanced Sleep Increases Mortality Risk by 14–34%: A Meta-Analysis. *GeroScience*, 47(3), 4545–4566. — 79 cohort studies: short sleep (<7 h) HR 1.14; long sleep (≥9 h) HR 1.34, with I² = 92 % and a significant Egger test; self-report and residual confounding noted. Corrects the earlier first author ("Li M"). [DOI](https://doi.org/10.1007/s11357-025-01592-y)

<a id="ref-21"></a>[21] Mishra T et al. (2024). Detection of Common Respiratory Infections Using Consumer Wearable Devices in Health Care Workers. *JMIR Form Res*, 8:e53716. — Multi-signal algorithm (HR, RR, HRV): 43% sensitivity, 95% specificity for respiratory infections within 7 days of symptom onset. [PMC11292157](https://pmc.ncbi.nlm.nih.gov/articles/PMC11292157/)

<a id="ref-22"></a>[22] Chung YS et al. (2024). Smartwatch-Based Algorithm for Early Detection of Pulmonary Infection. *BMC Med Inform Decis Mak*. — RR as "the most important predictor of patients' prognosis" in clinical deterioration. [PMC11512465](https://pmc.ncbi.nlm.nih.gov/articles/PMC11512465/)

<a id="ref-23"></a>[23] Fuller D et al. (2024). Utilizing Wearable Device Data for Syndromic Surveillance: A Fever Detection Approach. *Sensors*, 24(6):1818. — n = 63,153 participants; wearable temperature detects fever onset in acute infectious disease. [DOI](https://doi.org/10.3390/s24061818)

<a id="ref-24"></a>[24] Grant CC et al. (2020). Monitoring Skin Temperature at the Wrist in Hospitalised Patients May Assist in the Detection of Infection. *Intern Med J*, 50(7). — Temperature anomalies as small as 0.4°C detectable. [PubMed](https://pubmed.ncbi.nlm.nih.gov/31908128/)


<a id="ref-26"></a>[26] Scully D et al. (2025). Investigating the Accuracy of Apple Watch VO₂ Max Measurements: A Validation Study. *PLOS ONE*, 20(5):e0323741. — Apple Watch underestimates VO₂ max by 6.07 mL/kg/min (MAPE 13.31%). [DOI](https://doi.org/10.1371/journal.pone.0323741)

<a id="ref-27"></a>[27] Choe S et al. (2025). Apple Watch Accuracy in Monitoring Health Metrics: A Systematic Review and Meta-Analysis. *Physiol Meas*, 46(4). — Comprehensive accuracy assessment across metrics. [PubMed](https://pubmed.ncbi.nlm.nih.gov/40199339/)

<a id="ref-28"></a>[28] Zhang D et al. (2017). Resting Heart Rate and All-Cause, Cardiovascular, and Cancer Mortality: A Systematic Review and Dose–Response Meta-Analysis. *Nutr Metab Cardiovasc Dis*, 27(6):504–517. — 87 studies: each 10 bpm RHR increase → 17% higher all-cause mortality. [PubMed](https://pubmed.ncbi.nlm.nih.gov/28552551/)

<a id="ref-29"></a>[29] *Apple Watch vs WHOOP vs Oura vs Garmin: What the Science Actually Says* (2025 review of consumer wearable readiness scores). — Proprietary readiness/recovery algorithms differ by 20+ points on identical input data; lack independent validation across devices. Underpins this codebase's choice to keep every threshold open and research-cited. [Medium](https://medium.com/@CuriousCatalyst/apple-watch-vs-whoop-vs-oura-vs-garmin-what-the-science-actually-says-76055e9de930)

<a id="ref-30"></a>[30] Devin et al. (2025). Non-Invasive Wearable Technology to Predict Heart Failure Decompensation. *J Clin Med*, 14(20), 7423. — Review of wearables in heart failure. Reports, citing Garcia et al. 2023 (*Europace*, 25, euad062, PMID 37021342), that a > 5 bpm week-over-week rise in weekly-mean nocturnal RHR was associated with about 2.5× cardiovascular hospitalisation/mortality risk. Population: heart-failure patients (LVEF ~26 %), not healthy users. [DOI](https://doi.org/10.3390/jcm14207423)

<a id="ref-31"></a>[31] Dial MB et al. (2025). Validation of nocturnal resting heart rate and heart rate variability in consumer wearables. *Physiological Reports*, e70527. — ECG validation across Garmin Fenix 6, Oura Gen 3 / 4, Polar Grit X Pro, Whoop 4.0. Nocturnal RHR MAPE 1.7–3.0 % (about 1–2 bpm). Does not establish a 5 bpm threshold; Apple Watch was not tested. [PMC12367097](https://pmc.ncbi.nlm.nih.gov/articles/PMC12367097/)

<a id="ref-32"></a>[32] *Automatic detection of persistent physiological changes after COVID infection via wearable devices* (2025). *Scientific Reports* (Nature). — Multi-signal pattern (elevated nightly HR + reduced HRV) detects long-COVID at the population level; reinforces the converging-evidence rule used in the headline. [DOI](https://doi.org/10.1038/s41598-025-15208-0)

<a id="ref-33"></a>[33] Cribb L, Sha R, Yiallourou S et al. (2023). *Sleep Regularity and Mortality: A Prospective Analysis in the UK Biobank*. *eLife*, 12:RP88359. — n ≈ 88 000 adults; SRI 41 (5th percentile) → HR 1.53 vs median; SRI 75 (95th percentile, median SRI 60 in this study) → HR 0.90. Percentile thresholds are specific to this SRI implementation. Earlier entry dated 2025. [eLife 88359](https://elifesciences.org/articles/88359)

<a id="ref-34"></a>[34] *Comparison of Sleep Regularity Index scores calculated by open-source packages and implications for outcomes research: rationale and design of the RIRI statement* (Sleep journal 2026, zsaf299). — Two widely used SRI implementations diverge enough on the same data to flip clinical conclusions; RIRI is a 14-item reporting standard. Implementing SRI here will pin to the Phillips & Czeisler 2017 original formula and document accordingly. [Sleep journal](https://academic.oup.com/sleep/article-abstract/49/4/zsaf299/8265987)

<a id="ref-35"></a>[35] Banister EW (1991). *Modeling elite athletic performance.* In Physiological Testing of the High-Performance Athlete (Human Kinetics). — Original TRIMP (Training Impulse) framework; load = duration × HR-reserve weight. Foundation of all modern training-load metrics. [Reference](https://us.humankinetics.com/products/physiological-testing-of-the-high-performance-athlete-2nd-edition)


<a id="ref-37"></a>[37] Vesterinen V et al. (2016). *Individual endurance training prescription with heart rate variability.* *Med Sci Sports Exerc*, 48(7), 1347–1354. — Compares HRV-guided and predefined-block training. Protocol (checked against the author manuscript, JYX): smallest worthwhile change = 4-week mean ± 0.5 SD, applied to the 7-day mean RMSSD; a value outside the band in either direction prescribes low intensity or rest. No −1 SD rule is stated. [PubMed](https://pubmed.ncbi.nlm.nih.gov/26909534/)

<a id="ref-38"></a>[38] McEwen BS (1998). *Stress, adaptation, and disease: Allostasis and allostatic load.* *Annals NYAS*, 840(1), 33–44. Updated as McEwen et al. (2024) in *PNAS*, *Allostatic load: a 30-year review* — same physiological response costs more when the system is already taxed. Source for the stress-amplifies-strain multiplier in Energy Bank drain. [DOI](https://doi.org/10.1111/j.1749-6632.1998.tb09546.x)

<a id="ref-39"></a>[39] Düking P et al. (2021). HRV-guided training (systematic review and meta-analysis). *Journal of Science and Medicine in Sport*, 24, 1180–1192. — Standardised effect g 0.30 for submaximal and 0.08 (not significant) for performance outcomes. The abstract does not state a ±0.5 SD band. Replaces the earlier "Düking 2023, Sports Med Open" entry; the DOI previously given belongs to a different paper. [PubMed](https://pubmed.ncbi.nlm.nih.gov/34489178/)
<a id="ref-40"></a>[40] Impellizzeri FM, Tenan MS, Kempton T, Novak A, Coutts AJ (2020). *International Journal of Sports Physiology and Performance*, 15, 907–913. — ACWR is not supported as a basis for load decisions; the metric adds noise and statistical artefacts. [DOI](https://doi.org/10.1123/ijspp.2019-0864)
<a id="ref-41"></a>[41] Impellizzeri FM, Woodcock S, Coutts AJ et al. (2021). *Sports Medicine*, 51, 581–592. — Random and fixed denominators give comparable associations (OR 1.16–2.07 and 1.95 vs 2.45 for the ratio), so the ratio adds little; authors recommend abandoning ACWR. [DOI](https://doi.org/10.1007/s40279-020-01378-6)
