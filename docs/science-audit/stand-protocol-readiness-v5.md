# Test bench protocol: addendum for readiness v5 (unit U0)

**Status:** written on 2026-12-08, before the first run and before looking at the data. Basis: [the readiness v5 plan](../ai-plans/2026-12-08-readiness-v5-night-window.md), rev. 3, approved (O1–O10), §3, §9. Supplements [the main test bench protocol](stand-protocol.md), does not replace it.

Everything in the main protocol applies unless stated otherwise below:
- the `pre_sweep` copy;
- date levels A/B/C;
- restoring inputs by re-parsing `health_records`;
- blocks, bootstrap, a single touch of H;
- the metric of advice changes by direction (§5);
- thinning T1–T9 and criteria K1–K3 (§6);
- the publication ban (§8).

After the first run, only Appendix B (boundaries) and the deviation log (§8 of this document) change. Metrics and criteria do not change. Deviations are marked **[deviation v5-N]**.

## 1. Branches and commits

| Branch | What | Commit |
|---|---|---|
| P0 | Formula 4 (main before the v5 merge) | `5376ee45` or the last main commit without v5 code; recorded in Appendix B |
| V5 | Formula 5 per the plan: night median heart rate (O1) | The `feat/readiness-v5` commit at the time of the run; recorded in Appendix B |
| V5-low30 | V5, but night heart rate = mean of the lowest 30-minute window inside the sleep window | The same commit, a switch for the test bench only |
| V5-p10 | V5, but night heart rate = 10th percentile of the window's points | Same |

The estimator switch exists only in the test bench harness and does not reach the product. The night sufficiency thresholds (§3.3 of the plan: ≥ 3 h, ≥ 24 points, 2/3 of hourly intervals) are the same in all V5 branches.

## 2. Dates, moment T and "full data"

- **Profile** — only the owner (`admin`). Other profiles — only night coverage counters and n, after a separate "yes" (D-2). Without that "yes", every conclusion is marked "checked on the owner only".
- **S0 and "full data".** Full data is the state of the copy at S0: all `health_records` received before S0. The night cleanup is replayed in date order up to S0. The outlier check at ingest (#437) is applied during parsing.
- **Moment T (as-of).** As in the main protocol §2:
  - level A: `prepared_at` of the first revision of the morning report;
  - level B: `reserved_at` of the morning delivery; if there is none, the median T of level A over the previous 28 days of the same day type (weekdays or weekends).
- **Inputs at moment T** — re-parse `health_records` with `received_at ≤ T` into an empty schema, in order of receipt:
  - sleep episodes (`completed_night_sleep`, `completed_sleep_episode`) and stage points are restored by the same parsing;
  - the night cleanup is applied to all nights whose 03:00 local-time run was earlier than T;
  - the ingest check (#437) is applied to every record during parsing.
- **Known limitation.** Before #437 was merged, prod had no check at ingest, so the as-of state of the test bench is stricter than historical prod. This is the same for P0 and V5 and does not affect paired comparisons. The report states this explicitly.
- **Reports prepared before the v5 deploy** (`report_history.context`) are used only to check the fidelity of the test bench on branch P0 (main protocol §2). They do not serve as a reference for V5.

## 3. Phases and cohorts

- **E0** — the first wake date that, on full data, has a night usable under §3.1 of the plan (expected 2026-07-22; the actual value is computed by a script and recorded in Appendix B).
- **Channel cohort** (heart rate, HRV) — source name + profile epoch (`ResolveSourceEpoch` by wake date; `unknown` is a separate cohort) + method. Definition: §3.2 of the plan.
- **W_c** — the first date from which channel c, in its current cohort, has at least 7 nights in its baseline (nights 8–30 days back). Computed on full data. After a cohort change the channel is warming up again until a new W_c.
- **Phases of date D for channel c:**
  - *before episodes* — D < E0;
  - *warm-up* — E0 ≤ D < W_c, and also after a cohort change until the new W_c;
  - *after warm-up* — D ≥ W_c in the current cohort.
- **Score phase:**
  - *after warm-up* — D is after warm-up for heart rate and, if HRV had a W during the period, also for HRV;
  - *warm-up* — D ≥ E0, but the condition above is not met;
  - *before episodes* — D < E0.
- **A "not warmed up" channel** — a channel for which W_c never occurred during the whole period of live ingestion. This is a separate outcome: the channel's number of nights and the reason (few nights in the window, n < 3, cohort changes).
- **dev / buffer / H** — by the mechanical rule of the main protocol §3 inside the period from E0 to S0. When N < 84 days in an epoch, it is all dev, marked "short epoch". When there are < 56 level A mornings in H, the check on H is descriptive only. **[deviation v5-1]** For N1–N3, the period L is the intersection of the main protocol's L with D ≥ E0.

## 4. Invariants

I1 and I2 are tests (units U1–U3), zero tolerance; the test bench does not replace them. Two things are checked on the test bench.

### 4.1 Daytime check on the test bench (continuation of I1)

For every date D ≥ E0 of levels A and B:
1. Take the records received after T. If none of them contains `heart_rate` or `heart_rate_variability` points inside the night window of D, and none changes the episodes or stages of night D, then the following must match:
   - night summaries of D at T and at S0 — value, n, coverage, device, cohort, `points_version`;
   - z of the heart rate and HRV channels for D.
2. Criterion: 0 violations.

### 4.2 I3 — reasons for changes of the V5 decision between T and S0

- **Comparison.** For every date D ≥ E0 of level A (B on a separate line), compare the effective inputs of the V5 receipt at T and at S0. Decision changes: score, band, cap, score present/absent.
- **Set of reasons.** Every change gets a set of reasons (several are allowed), for every receipt field that changed:

| Reason | Receipt field | Attribution rule |
|---|---|---|
| (a) late points of night D | `NightHR[0]`, `NightHRV[0]` | The set of points of night D changed (ignoring the `quality` field) |
| (b) a past night of the baseline or "recent" | `NightHR[1..]`, `NightHRV[1..]` | Any value, n or cohort of nights D−1 … D−30 changed |
| (c) quality of the points of night D | `NightHR[0]`, `NightHRV[0]` | The set of points is the same, only `quality` changed (for example, `suspect`) |
| (d) other inputs | `Sleep`, `LowQuality`, `Illness`, `Headline*`, sleep evidence | Any of these fields changed |
| (e) unexplained | — | The decision differs, but no receipt field changed |

- **Criterion:** (e) = 0. Even one (e) is an implementation defect; the comparison with P0 does not start until it has been investigated.
- **Report:**
  - number of changes by each reason and by combinations;
  - distribution of the score change in points (median, p90, maximum);
  - band changes;
  - transition table of availability: score present → absent, absent → present; the same for each channel.

## 5. Questions N1–N4

### N1. Night heart rate estimator (O1)

- **Nights:** dev, D ≥ E0, where all three estimators (median, low30, p10) give a value on full data.
- **Thinning:** `heart_rate` points inside the night window are ordered by instant, every second one is removed. Two shifts:
  - "even" — positions 0, 2, 4, … are removed;
  - "odd" — positions 1, 3, 5, ….
- **Metric for each estimator and shift:**
  - median of |value after thinning − value on full data| over the nights where a value remains; 90 % block bootstrap interval;
  - number of "had a value → no value" transitions (thinning can drop a night below 24 points).
- **Criterion.** The median stays, except in one case: an alternative X simultaneously
  - has a median |Δ| lower than the median's by at least 0.5 bpm in **both** shifts, and
  - has no more "no value" transitions than the median, in both shifts.

  If both alternatives pass this way, the one with the lower median |Δ| averaged over the two shifts is chosen. Otherwise the a priori choice (median) applies — the general rule of the main protocol §1.
- **For reference:** ICC of each estimator's night values between adjacent nights; share of nights where the estimators differ by more than 3 bpm.

### N2. Channel contribution: morning versus full data

- **Channel contribution in points, with the fixed weights of the full model:**
  - HRV: C_hrv = 15 · `hrv_weighted_z` (already contains the weight 0.40: `0,40·(0,6·z_today + 0,4·z_trend)`);
  - heart rate: C_hr = 15 · 0.25 · `rhr_z` (`rhr_z` is the mix `−0,6·z_today − 0,4·z_trend`, as in `readiness_score_v4`).

  There is no division by the sum of the weights of the present components, so the loss of another component does not affect C.
- **Paired difference:** d_c(D) = C_c(D, T) − C_c(D, S0), separately for P0 and V5.
- **Common mask of channel c:** dev level A dates where c has a contribution at T and at S0, **both** in P0 **and** in V5. Level B — the same calculation on a separate line (sensitivity).
- N2 is a reporting quantity: the distribution of d_c by branch, the share of dates with |d_c| > 1 point.

### N3. Is the shift removed

- **Metric:** mean d_c on the N2 mask for each channel separately. 90 % interval — block bootstrap:
  - blocks are calendar weeks (14 days if the autocorrelation of night heart rate or HRV at lag 7 is > 0.2);
  - 2000 resamples, seed 20261208.
- **V5 criterion:** the interval is **entirely** inside [−0.5; +0.5] points for heart rate and for HRV (equivalence). An interval that merely includes 0 does not pass.
- **Justification of the tolerance:** 0.5 points is half the rounding step of the final score. A smaller shift does not change the displayed number on average.
- P0 — for reference (a mean d > 0 is expected: the morning carries the night against a full-day baseline).
- **Little data.** If there are fewer than 28 dates on the channel's mask, N3 for that channel is "undetermined". It does not pass automatically: release for that channel is allowed only with an entry in `CALCULATION_UPDATES.md` and the owner's consent.
- **Failed:** investigate before release. The threshold does not move.
- **Signal change.** P0 uses `resting_heart_rate`, V5 uses `heart_rate`. The difference of P0 versus V5 includes both the window change and the signal change. The test bench does not separate them; the report states this explicitly.

### N4. Coverage

- **Unit** — a date.
- **Availability** of the score and of each channel at moment T, in P0 and in V5. A channel in P0 = its component gave a z; a channel in V5 = the same.
- **Table:** phase (before episodes / warm-up / after warm-up; for channels — by channel phase, for the score — by score phase, §3) × presence of a morning report (level A / level B) × transition P0 → V5 (yes→yes, yes→no, no→yes, no→no).
- **Loss** is the share of P0 "yes" minus the share of V5 "yes" in percentage points. Computed over **all** dates of the "after warm-up" phase, levels A and B together. **[deviation v5-2]** The main protocol keeps level B only for sensitivity; here it enters the threshold so that days without a report do not drop out of the coverage assessment.
- **Criteria (after warm-up):**
  - score loss ≤ 5 pp; if more, investigate the reasons before release;
  - HRV channel loss > 15 pp → the owner revisits O3 (minimum n);
  - heart rate channel loss > 5 pp → revisit the sufficiency thresholds (§3.3 of the plan).
- **A "not warmed up" channel (§3)** is a separate report line, and the channel is counted as lost on all its dates.
- **For O7:** the number of the owner's dates **over the whole history** (level C included) where P0 has a score and V5 does not, by phase. Years of history are expected before episodes. The number is given to the owner before release.

## 6. Thinning (main protocol §6) for V5

- Scenarios T1–T9 and criteria K1–K3 are unchanged; the reference is V5 on the full series.
- Per decision O9 = (a), a lower score due to renormalisation when a component is removed does **not** violate K1. K1 still forbids a gap from producing:
  - caps;
  - debt;
  - a reduction of Energy recovery;
  - negative texts;
  - alarms.
- **For reference (check of O9):** the mean score change on dates where the removal took away a component, with a 90 % interval. Expected ≈ 0. A systematic decrease (interval entirely below 0) means an entry in the report and a question to the lead before release. It does not serve as a release threshold.

## 7. Reference quantities (carry no decisions)

- Band and advice changes by direction (main protocol §5), separately on mornings with full and with incomplete inputs.
- Nights with HRV n = 3, n < 3; transitions 3 → 2 after `suspect`.
- Shares of `ambiguous_segment`, `partial_stage_attribution`, `segment_cap_conflict`, `ambiguous_stage_attribution` nights.
- Share of nights where the heart rate or HRV device does not match the owner of the sleep; nights with epoch `unknown`.
- Autocorrelation of night heart rate and HRV (lags 1–14).

## 8. Deviations

| № | What | Why |
|---|---|---|
| v5-1 | L for N1–N3 starts at E0 | There are no night values before E0; the main L would capture dates where V5 is undefined by construction. N4 accounts for these dates |
| v5-2 | Level B enters the N4 threshold | Plan v5 §9 (response to the Codex review, round 2): excluding days without a report brings back the coverage bias |
| v5-3 | Order of touching H | H for N1–N4 is opened once, after the N1 decision is committed to the registry. The touch is shared with other questions if they are ready; otherwise only for N1–N4. There is no re-fitting on H |

## Appendix B. Boundaries for v5

Filled in by the lead in a separate commit before the first metrics run:
- S0;
- P0 and V5 commits;
- E0;
- W_hr, W_hrv and cohort changes;
- boundaries of dev, buffer and H inside [E0, S0];
- number of level A and B mornings after E0;
- result of the daytime check §4.1 of the first run.
