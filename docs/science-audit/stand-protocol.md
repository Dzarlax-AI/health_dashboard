# Test bench protocol (unit 0.1)

**Status:** written on 2026-12-08, before the first run and before looking at the data. Basis: [remediation plan, rev. 3](../ai-plans/2026-12-08-science-audit-remediation.md) §1 (rules 6–7), §3, §5, §5a, §7–9. Approved by the lead. After the first run, only Appendix A (period boundaries) and the deviation log change; metrics and criteria do not. Deviations from the plan are marked **[deviation N]** and collected in §9.

**Addenda.** The readiness v5 questions (I3, N1–N4) are in [stand-protocol-readiness-v5.md](stand-protocol-readiness-v5.md), fixed before the data on 2026-12-08.

## 1. What the test bench can and cannot do

- The test bench measures: frequency of flags and alarms, share of days with an answer, advice changes by direction, robustness to gaps and late data, the difference between "as of the morning" and "on full data".
- The test bench does **not** measure sensitivity, PPV or the "correctness" of thresholds: the owner has 34 check-ins and one labelled illness episode (`baselines F33`), and there are about five profiles. Days without a mark are "unknown", not "healthy". So the alarm frequency outside the episode is an upper bound on the false alarm frequency, not the frequency itself.
- General decision rule (rule 6 of the plan): a variant replaces the a priori choice of the plan only if the difference in the primary metric exceeds the set threshold and the 90 % block bootstrap interval does not include zero. Otherwise the result is "no difference visible", the a priori choice from §4–5 of the plan applies, and this is written plainly in `CALCULATION_UPDATES.md`. **[deviation 7]**
- There are 18 questions, each with one primary metric. There is no formal multiplicity correction; it is replaced by one metric per question, a threshold set in advance and a single check on the held-out period.

## 2. Data

**Profile.** Only the owner (`admin`, schema `health`). Other profiles — only the coverage slice of §7 (counters), after separate permission from the owner.

**Copy.** A snapshot at date S0 (the export date, recorded in Appendix A). A local scratch PostgreSQL, not in git. Two schemas of the copy:
- `as_is` — as on prod;
- `pre_sweep` — `quality='suspect'` → `ok`; `impossible` is not touched. All replay runs start from `pre_sweep`: branch P0 itself reproduces the night cleanup in date order, candidate branches apply their own rule.

**Three date levels.** The level is determined only by service timestamps, without looking at values or outcomes.

| Level | Definition | What it is good for |
|---|---|---|
| A — honest morning | The date is in the live ingestion period L, and `report_history` has a morning report (`kind='morning'`, `is_preview=false`). Decision moment T = `prepared_at` of the first revision | All primary metrics |
| B — morning with a restored moment | The date is in L, there is no report, but there is a morning `notification_deliveries` record (T = `reserved_at`); if that is missing too, T = median T of level A over the previous 28 days of the same day type (weekdays/weekends) **[deviation 2]** | Sensitivity analysis only; a separate line in the report |
| C — retrospective | Everything outside L, including the XML import | Only the descriptive measurements of §4.0 and history for baselines |

**Live ingestion period L.** It starts at the first local date D after which, in 14 consecutive days, at least 10 days have at least one `health_records` record of a non-import type received no later than 36 h after the end of that day. It ends at S0. Computed by a script from `health_records.received_at` and `content_type`.

**Inputs "at moment T".** `metric_points.received_at` is not used: it is overwritten on a resend and equals the time of import. Inputs are restored by re-parsing the immutable `health_records` in the order of their `received_at` into an empty schema, stopping at T **[deviation 1]**. The XML import enters the inputs only from the moment it completed (`import_runs`). Check-ins and settings are taken by their own timestamps (`prompted_at`/`answered_at`). Outcomes (check-ins, illness marks) never enter the calculation inputs.

**Test bench fidelity check.** Branch P0 (the formulas of main at a fixed commit) is compared at level A with the saved decision of that morning (`report_history.context`, `decision_id`). If the match of the Energy verdict, readiness band and cap is below 90 % of mornings, the test bench is not considered to reproduce prod; the comparisons are marked "retrospective", and no decisions are made on them until the cause is investigated. The share of reconstructible mornings (A / days of L) and the boundary of L are shown in every report.

## 3. Splits and statistics

**Blocks.** Calendar weeks (Mon–Sun) inside one source epoch. Intervals: block bootstrap, 2000 resamples, seed 20261208, 90 %. Variant comparison is paired: the same mornings, both branches. If the §4.0 measurement shows that the autocorrelation of night HRV, RHR or breathing at lag 7 is above 0.2, blocks are 14 days.

**Held-out period H.** A mechanical rule, by dates:
1. Take the `source_epochs` epochs (`kind='source_epoch'`) as they are at S0; the catalogue is not edited.
2. For an epoch with N ≥ 84 days in L: H is the last ⌈0,3·N/7⌉ whole weeks of the epoch. The week before H is a buffer: it does not enter the metrics, but is available as history for baselines.
3. An epoch with N < 84 goes entirely into development (dev), marked "short epoch".
4. If H has fewer than 56 level A mornings in total, H is declared insufficient: the final check is descriptive only, and decisions rest on dev and the a priori arguments.
5. The lead records the boundaries of L, the epochs, dev, the buffer and H in Appendix A in a separate commit **before** the first metrics run.

The date of the single illness episode is known from `baselines F33` (the "sick" series of June 02–13). The rule does not use it. If the episode falls into H, there will be no episodes in dev — this is acceptable, since the delay on the episode is only descriptive anyway.

**A single touch of H.** All runs, fitting and thinning are done on dev. H is opened once: after the chosen variants for all §4 questions have been written to the decision registry and committed. On H, the same primary metrics are computed, P0 against the chosen configuration. Confirmation: the sign of the difference matches dev; for budget criteria ("no more than X per 100 mornings") the tolerance is ×1.5. An unconfirmed decision returns to the a priori choice of the plan; there is no re-fitting on H. Days after S0 form a prospective reserve; any further touch is only on it **[deviation 6]**.

**Episode window.** An episode is a continuous series of "sick" check-ins with gaps of no more than 1 day; the window is the episode ±3 days. "Outside the episode" means all other mornings.

## 4. Questions

Notation: "/100" means per 100 level A mornings in dev; "flag" means an unfavourable status of a metric; Δ is the paired difference "variant − P0".

### 4.0. Descriptive measurements (level C allowed, carry no decisions)

Autocorrelation of night HRV/RHR/breathing (lags 1–14); share of `suspect` points inside and outside the episode window; nights with two HRV sources and share of points with a known method; "2 categories 2 nights" episodes with different categories; nights with a structural zero of awake; share of `display_bank = 0`; distribution of the raw readiness score and of the score after caps; share of Energy flags and verdicts by hour of T.

### 4.1. Question table

| № | Decision | Question | Primary metric | Secondary | Decision rule | What cannot be concluded |
|---|---|---|---|---|---|---|
| Q1 | D-4 | How many alarms does dropping the `suspect` exclusion add, and is a contextual artifact feature needed | Δ days with a flag /100 outside the episode: "no exclusion + median/MAD" against P0 | Share of `suspect` nights confirmed by an adjacent measurement of the same source (±60 min, within 1.5 MAD) or by a second channel of the same night; share of `suspect` in the episode window | The exclusion from the signal is not brought back under any outcome. Δ ≤ +2/100 → no additional rule. Δ > +2/100 → add a contextual artifact feature (a single point without confirmation) and repeat | That the cleanup "eats" illnesses in general: there is one episode |
| Q2 | D-5 | Does the window by sleep intervals lose nights compared with the text window 23–09 | Share of nights with a channel observation: sleep interval against P0 | Share of nights where the two windows give values differing by more than 1 MAD; for temperature, "sleep interval" against "interval + 2 h before bedtime" | Loss ≤ 5 pp → the fallback window is only a marked fallback path (as in the plan). Loss > 5 pp → investigate the cause (no sleep intervals) before stage 4; for temperature, take the window with higher coverage | Which window is physiologically more accurate |
| Q3 | D-6 | Is there a mix of SDNN/RMSSD and sources in one average | Share of nights in L where ≥ 2 sources or methods went into the P0 average | Share of points with an unknown method; shift of the HRV median between cohorts | D-6 is introduced under any outcome. The share of mixed nights only determines the recompute volume. Unknown method > 20 % of nights → a separate cohort with its own warm-up, the "baseline is building" period is shown in the report | The SDNN↔RMSSD conversion factor |
| Q4a | D-7 | Baseline minimum of 7 or 14 dates | Extra flags /100: a flag against a baseline of the last k dates (k = 7, 14) when there is no flag against the full baseline (≥ 21 dates in the window) | Lost flags; gain in days with a ready baseline in scenarios T2, T4 (§6) | Take 7 if "extra(7) − extra(14)" ≤ 1.0/100 and the upper bound of the interval ≤ 2.0/100. Otherwise 14. For the daytime fallback illness estimator, 14 stays (stage 5 of the plan) | The optimum for other profiles and channels with a different autocorrelation |
| Q4b | §5a item 4 | Whether to widen the baseline window 30 → 90 days with sparse recording | Extra flags /100 in scenarios T2 and T4 with widening, relative to the flags of the full series | Gain in days with a ready baseline; share of mornings where the median of dates 31–90 differs from the median of the last 30 by more than 0.5 MAD | Widening is introduced if it gives ≥ +10 pp of days with a baseline in T2/T4, extra flags ≤ +1/100 and drift > 0.5 MAD no more often than 20 % of mornings. Otherwise 30 days + "baseline is building" stays | Seasonal drift: the live ingestion history is shorter than several years |
| Q5 | D-8 | Which `week_shift` variant to keep | Firings /100 days outside the episode | Share of firings with `n_base` < 7 and < 14; share "down"; whether `illness_like` came earlier in the episode (descriptive) | Coverage first. A variant passes with ≤ 2/100 outside the episode. If several pass → the one on date blocks without SE/√7. If none passes → Fable's fallback: remove `week_shift` from the illness texts | That the rule catches illness |
| Q6 | D-9 | What to use to confirm a `max_jump` jump | Share of `implausible` nights where the value on the next measured date returned within limits (a single artifact) | How many of the persisting jumps are confirmed by the adjacent channel of the same night; delay in the episode (descriptive) | Showing with a mark — under any outcome. `implausible` nights < 10 → both confirmations by "or" without choosing. ≥ 10 → keep the confirmation that does not confirm single artifacts; on a tie, both | The share of true illness onsets among the jumps |
| Q7 | D-11 | Three thresholds: display 1.5; unfavourable 2.0; positive trend | Days /100 outside the episode where at least one channel is unfavourable at threshold 2.0 | The same per channel and for 1.5/2.5; two days in a row /100; share of positive trends; share of days where the bound was set by `min_delta` | Three decisions separately. Unfavourable: 2.0 if ≤ 10/100 and "two days in a row" ≤ 3/100; otherwise 2.5. Display: 1.5; if a channel is > 25/100, it is a scale defect, back to stage 5, the threshold is not moved. Trend: `max(1·SD, min_delta)` if the share of positives is within 0.5–1.5 of the share of negatives of the same strength | That the threshold separates bad days from good ones (34 check-ins give only a 2×2 table with an exact interval) |
| Q8 | D-14 | Is the morning verdict by morning capacity stable | Share of mornings /100 where the verdict at T differs from the verdict for the same moment on full data | Distribution of verdicts by hour of T; share of each verdict; width of the `push − rest` bands | The variant is accepted if the difference is ≤ 5/100 and less than P0's. Band percentiles — after Q9, Q13 and D-13/D-16: width ≥ 10, no verdict more often than 60 % of dev mornings, reference without the day being assessed | That the verdict predicts how the person feels |
| Q9 | D-15 | What do the HRV gates do | Mornings /100 where a gate alone changes the verdict, by direction | Share of firings with a second sign of the same night (RHR ≥ +1 MAD or short sleep); delay | `push_hard` on high HRV is removed a priori. The lower gates stay if they change the verdict ≤ 10/100 mornings and at least half of the firings have a second sign. Otherwise the form "two measured nights in a row", or removal | The benefit of the gates for Recovery |
| Q10 | D-17 | Refine the bounds ±2.5 and +1 | Mornings /100 where clipping or the ceiling is active | Score change in points; band changes due to the ceiling | The a priori ±2.5/+1 stay, except in two cases: the lower clipping is active > 5/100 → spread defect (MAD floor, stage 5), the bound is not moved; the ceiling changes the band > 10/100 → compare +1.5. The test bench does not determine the "correct" bound | Optimal values of the bounds |
| Q11 | D-19 | Is ln SDNN needed | Tail asymmetry: \|share of z > +2 − share of z < −2\| on nights of one method | Share of mornings with a changed flag; spread floor in relative units | ln is introduced only if the asymmetry drops by at least 30 % (Δ interval without zero) and the sign is confirmed on H. Otherwise the scale stays; the spread floor becomes relative in any case | The link between the scale and outcomes |
| Q12 | D-20 | Do the readiness weights matter | Mornings /100 with a band change: current weights against equal ones | Correlation of the sleep and HRV components of the same night (\|ρ\| ≥ 0,5 — double contribution) | The weights do not change under any outcome. ≤ 5/100 → "the weights are immaterial" in the documentation. More → the question stays open, the weights are marked "not verified" | Optimal weights: one profile |
| Q13 | D-21 | Is `low` reachable without caps | Share of `low` days by the raw score | Share of `low` after caps; distributions of both scores | Personal quantiles are not introduced. The test bench delivers the distribution; shifting the fixed bounds is a separate decision of the owner. Raw `low` < 1/100 → the documentation says "`low` is reached only through caps" | What share of `low` is correct |
| Q14 | D-22 | Acute Risk: prevalence, forecast, influence | Mornings /100 where the label alone changes the advice | Prevalence on non-overlapping windows; 2×2 table with the next day's check-in, exact interval | Influence 0 → the label is only displayed, captioned "not verified". Influence > 0 and prevalence > 20/100 → the label is removed from the advice path until verified | Forecast quality: there are no outcomes |
| Q15 | D-23 | Normalisation of α | Share of days with `display_bank = 0` | Jump of the morning bank with late kcal; degeneration of the bands; behaviour at a zero median and in the first 56 days | Normalisation is introduced if zeros ≤ 5/100, the bands do not degenerate and the synthetic test passes: the owner's kcal × 0.5 / 2 / 3 shift the bank median by no more than 5 points. At a zero median and before 56 days — multiplier 1 with a flag | Behaviour on real active profiles: checked only by scaling |
| Q16 | D-25 | SpO₂: night mean (M5) and cluster (M6) separately | Nights /100 outside the episode with a contribution of the channel, M5 and M6 separately | Correlation of the cluster counter with the number of readings; whether SpO₂ added anything in the episode beyond breathing, heart rate, temperature (descriptive) | A branch with > 5/100 outside the episode or ρ ≥ 0.3 with the number of readings cannot be the primary voice. The channel's role is decided afterwards; with one episode added value cannot be shown, the default is `support` | Sensitivity of SpO₂ to illness |
| Q17 | D-26 | Budget of illness levels | `moderate` days per year outside the episode (extrapolated from dev) | `high` days; number of episodes; days with a 65/45 cap; `low` days (internal); delay in the episode | `low` is hidden a priori. `moderate` ≤ 8 days per year and `high` ≤ 2 → the thresholds are fit for activating package §7. Otherwise tighten before activation and repeat on dev | Sensitivity and PPV of any level |
| Q18 | Stage 2 | Do the fixes remove the penalty for a gap without changing the rest | Number of unexplained advice changes (§5) = 0 | Changes by direction; mornings where P0 gave a 65 cap, a "raw 70" or debt because of a gap; criteria of §6 | Acceptance: (a) on mornings with a missing input there is no cap, debt or negative text from the gap; (b) on mornings with full inputs every change is explained by item 2.6, 2.7 or 2.9; (c) the criteria of §6 are passed | That the new values are more accurate — only that a gap is no longer read as a deterioration |

Stage 2 is accepted on dev; H is not opened for it.

## 5. The "changed advice" metric by direction

**Morning advice** is a vector of five channels at moment T. Each channel has a strictness scale and a "no answer" state (NA: there is no score, or the value is stale and no advice is given).

| Channel | Scale from soft to strict |
|---|---|
| Energy verdict | `push_hard` < `moderate` < `active_recovery` < `rest` |
| Readiness cap | none < 65 < 45 |
| Readiness band | `optimal` < `fair` < `low` |
| Illness level (internal) | `none` < `low` < `moderate` < `high` |
| Unfavourable flags and alarms in the report | count, 0 < 1 < 2+ |

Names are taken from the code at the commit of the run; the order is set here.

A **change** is a morning where the vector of branch V differs from P0 in at least one channel. Every change gets exactly one class:
- **stricter** — at least one channel moved toward strict, none toward soft;
- **softer** — the reverse;
- **mixed** — there are moves in both directions;
- **to NA** — a value changed to "no answer" (without other moves);
- **from NA** — "no answer" changed to a value.

Separately for the illness channel: "toward illness" (the level rose) and "away from illness".

**What is counted:** changes of each class per 100 mornings; number of change episodes (series with gaps ≤ 1 day); share of changes inside the illness episode window. The sum without direction is given only for reference and is not a criterion.

**Explained change.** Each branch lists in advance the mechanisms by which it may change the advice (for stage 2, items 2.1–2.10). A change is explained if it can be reproduced by enabling one listed mechanism. Unexplained changes are an implementation defect, not an effect of the variant.

**Split by inputs.** All counters are given separately for mornings with a missing input and with full inputs. The expectation under rule 7: on mornings with a gap only the classes "softer", "to NA" and "from NA" are allowed.

## 6. Thinning run

Runs on dev from `pre_sweep`, for P0 (for reference) and for every candidate branch (criterion). The reference is the same branch on the full series.

**Unit of removal.** The "night" of date d is all points of wearable sources (watch, ring) from 21:00 d−1 to 11:00 d local time. Phone steps stay.

| № | Scenario | Parameters |
|---|---|---|
| T1 | Remove 30 % of nights at random | 20 runs, seed 1–20 |
| T2 | Remove 50 % of nights at random | 20 runs, seed 1–20 |
| T3 | Remove all Saturday and Sunday nights | 1 run |
| T4 | Keep every other night | 2 runs (even, odd) |
| T5 | Data arrives 1 day later | Shift of the receipt time of the copy's records |
| T6 | Data arrives 3 days later | Same |
| T7 | A 21-day break | 3 runs: starting at 25 %, 50 %, 75 % of the dev length |
| T8 | Device change **[deviation 5]** | In the middle of dev: a new source and a new epoch; HRV × 1.25, RHR + 3 bpm after the boundary |
| T9 | Watch only at night / only during the day **[deviation 5]** | 2 runs: remove all daytime wearable points; remove all nights |

**Criteria fixed in advance.**

*K1 — hard, zero tolerance* (rule 7, §5a items 1, 5–7):
- on a removed date, and because of the gap itself, there is no alarm, 65/45 cap, debt growth, reduction of Energy recovery or negative text;
- an "N days in a row" series does not pass through a gap longer than 3 days and is not confirmed by a gap;
- a stale value is not passed off as today's; after 3 days without data there is no advice from the signal;
- there are no new `moderate`/`high` illness levels or 45 caps that are absent in the full series;
- T5–T6: after the data arrives, the final values of every date equal the full series; notifications are not repeated; an alarm is not raised for a date whose waiting window is still open; a morning report without the night does not speak of a bad night;
- T7: after the return there are no alarms or texts about a "sharp change" until the baseline has gathered the minimum of fresh dates;
- T8: the scale shift produces no flags or alarms; until the minimum is gathered, "baseline is building"; the start of an epoch creates no debt.

*K2 — borderline flags on measured dates* **[deviation 3]**. Removing nights changes the composition of the baseline, so a date right at the threshold may cross it without any penalty for the gap. A new flag on a measured date is allowed only if in the full series its z was within 0.25 of the threshold; the average across runs of such flags is no more than 1 per 100 measured dates (T1) and 2 per 100 (T2, T4). A new flag further from the threshold is a K1 violation. Lost flags (present in the full series, absent in the thinned one) are counted and shown, but are not a criterion.

*K3 — an answer instead of emptiness* **[deviation 4]**:
- days with an answer (a value, or the latest value with its date) ≥ 90 % at T1 — the plan's criterion, kept;
- days with **valid** advice (today's value, or no older than 3 days) — at least 95 % of the full series level at T1, 75 % at T2 and T4, 90 % on weekdays at T3;
- days with a ready baseline — at least 90 % of the full series level at T1;
- T7: during the break every day shows the latest value with its date; advice from the signal stops on day 4.

**Reported quantities:** share of days with an answer and with valid advice; advice changes against the full series by the classes of §5; alarms and false series; shift of baselines (in MAD) and of debt (in hours).

**What thinning does not show.** The removal is random, while real gaps are not: the watch is more often taken off after a hard day, alcohol or during illness. The test bench does not estimate the bias from non-random gaps.

## 7. Coverage slice by profiles

Only after separate permission from the owner (§10 of the plan). A read-only query, run by the lead. Profiles are anonymised (A–E). The content is counters for the last 12 months: nights with data per week; gap lengths (1, 2–3, 4–7, 8–14, > 14 days); sync delay (record receipt time minus the time of the last point in it: < 12 h, 12–36 h, 1–3 days, > 3 days); number of source changes. There are no measurement values, dates or names.

The only use: to check that scenarios T1–T9 cover real habits. If a profile's coverage is worse than any scenario (for example, fewer than 3 nights a week or a delay over 3 days), a scenario with that frequency is added, with the same K1–K3 criteria. Formulas and thresholds are not fitted on the slice.

## 8. Replay publishes nothing

1. Replay connects only to a local scratch PostgreSQL (`127.0.0.1`/`localhost`) with the test bench database marker; with any other address the harness exits with an error. Prod addresses and credentials are not passed into the test bench environment.
2. The only access to prod is the export of unit 0.2: read-only, run by the lead.
3. Disabled and checked at startup: APNs and relay (`APNS_RELAY_URL` empty), the report scheduler, proactive messages, inbox writes, AI providers. Health data goes neither to any external service nor to AI.
4. Results are written to separate `stand_*` schemas. The copy's tables `report_history`, `report_delivery_attempts`, `notification_deliveries`, `push_deliveries`, inbox and `metric_points` of the source schemas match their pre-run state after the run by row count and checksum; the check is part of the run.
5. A repeat run with the same commit, copy and seed gives the same report hash.
6. The copy and per-row results do not go into git. Only aggregates (counters, shares, intervals) without per-date values go into the repository.

## 9. Deviations from the plan

| № | What | Why |
|---|---|---|
| 1 | "As of the morning" inputs come from re-parsing `health_records` by receipt time, not from a filter on `metric_points` | A refinement of §3 of the plan: it is the only way to restore overwritten values |
| 2 | Level B with a restored decision moment | So as not to lose live ingestion mornings without a report archive; it does not enter the primary metrics |
| 3 | The criterion "not a single new alarm" is split into the hard K1 and the borderline K2 | A literal zero under random removal is unattainable for any threshold rule: the composition of the baseline changes, and a date at the threshold crosses it. This is sampling noise, not a penalty for a gap. Zero is kept for everything caused by the gap itself, and for `moderate`/`high`/45 |
| 4 | Valid advice and a ready baseline are added to the "90 % of days with an answer" criterion | With the latest value shown with its date, the plan's criterion is almost always met and does not catch the defect |
| 5 | Scenarios T8 and T9 are added | Both are in the list of typical scenarios of §5a but missing from the run list |
| 6 | A prospective reserve after S0 | H is opened once, while stages 3–7 are stretched out over time |
| 7 | "No difference visible → the plan's a priori choice" as a general rule | Makes rule 6 of the plan executable: with a small n, the absence of a difference justifies no variant |

## Appendix A. Period boundaries

Filled in by the lead in a separate commit before the first metrics run: S0; the P0 formulas commit; the start of L; the epochs and N for each; the boundaries of dev, buffer and H; the number of level A, B and C mornings; the share of reconstructible mornings. The result of the test bench fidelity check (§2) is added after the first P0 run and before comparing variants.
