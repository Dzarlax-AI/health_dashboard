# Scientific audit: baselines and cross-cutting statistics (`baselines-statistics`)

Date: 2026-12-07. Code base: worktree `science-audit` (origin/main). Code was not changed. Paths below are from the repository root; `dbt/` = `experiments/dbt_metrics/`.

## Key points (by decreasing impact)

1. **The nightly "suspect" cleanup (`MarkSuspectPoints`, 3σ) cuts out real deviations.** It computes mean/SD over raw points from all sources for 30 days and marks everything farther than 3σ as `suspect`. All baselines and insights read only `quality='ok'`. A night with fever (+1 °C at SD 0.25) or an RHR jump disappears from the data before the illness detector sees it. The references in the code (Plews 2014, Altini 2021) do not support a 3σ threshold.
2. **The sampling unit in `personal_baseline` is a raw point, not a day/night.** The thresholds `cold <3`, `warmup <7`, `temp ≥14` count points; one night gives 7+ HRV points, and report #155 shows 526–1807 "samples" in a 30-day window. Warmup effectively does not work, and the SD over points is wider than the SD of nightly values, so the z of today's night is understated.
3. **`week_shift` allows a baseline of 2 days** (`min_baseline: 2`, `stddev_pop`). Simulation: with 2 baseline days the false "breathing/temperature noticeably out of the usual" fires in 33% of cases, with 5 days in 4–9%. With a full baseline the rule, on the contrary, almost never fires with independent days (0.005%).
4. **A mean of means when sources are mixed** (`daily_source_rows` → `daily_source_mean`): an hour with 1 point weighs as much as an hour with 60; the watch and the band/ring are averaged 1:1, although the methods differ (Apple uses SDNN, rings usually RMSSD). A change in the device set shifts HRV/RHR/SpO₂ without any physiology.
5. **The monitor threshold z = 1.5 on MAD-SD gives many false "out of the usual".** Simulation without `min_delta`: a single day, one-sided, 8.6–11%; two days in a row 0.9–1.5% with independent days and 3–6% with autocorrelation 0.5–0.7; "any of five signals" 4–14% of days. `min_delta` softens this, but the amount has not been measured on our own data.
6. **MCP anomalies are computed "in sample"**: the point is part of its own mean and SD, and the SD is the population one. The maximum reachable |z| = (n−1)/√n (for n < 6 a threshold of 2 is unreachable), a large outlier masks itself; with 30 days and σ = 2, at least one "anomalous" day exists in 85% of windows of pure noise.
7. **`max_jump` delays the signal of an abrupt event by a day**: the first day of the jump counts as "implausible", and so does the "yesterday" tile on the second day, so a single signal appears only on the third day.
8. **Positive trend** (14-day median against 28 days, 0.5·SD, 7 days in a row): false positives on 2.6% of days with independent data and 5–13% with autocorrelation 0.3–0.7; seven "in a row" adds almost no independence, the windows overlap.
9. The foundation is chosen correctly: median and MAD×1.4826, a 30-day window without the current day, the "two days in a row" rule, "≥2 categories" for illness, resetting baselines at a source epoch boundary, showing the latest value with its date without mixing it into statistics.
10. Minor errors: `mcp_personal_records` calls the maximum "best" for any metric (RHR); `mcp_period_compare` compares period sums without adjusting for the number of days with data; z45 of chips is computed from 2 points.

Verdict totals: confirmed — 15, unsupported — 10, error — 9, outdated — 0 (34 formulas).

---

## 1. Method registry

| № | What it computes | Where | Constants | Source in code/docs | Verdict |
|---|---|---|---|---|---|
| F1 | Personal baseline: median and SD = MAD × 1.4826 | `dbt/macros/personal_baseline_stats.sql:2-8`; `dbt/macros/insight_baseline_stats.sql:7-15` | 1.4826 | `STRESS_MEASUREMENT.md` §4.1 ("MAD-based SD"), no statistics reference | confirmed |
| F2 | Baseline window: 30 days before the evaluated day, the day itself is not part of the baseline | `internal/storage/personal_baseline.go:382-390`; `dbt/models/insight_monitor_v1.sql:20`; policy `window_days: 30` | 30 days; HRV — noon to noon | §4.1 "rolling 30d" | confirmed |
| F3 | Warmup states: cold / warmup / steady | `dbt/macros/personal_baseline_result.sql:8-10` | cold: n < 3 (temp: n < 14); warmup: n < 7 or age > 14 days | §4.1; n is the number of **points**, not days | error |
| F4 | Baseline staleness | same, line 9 | 1 209 600 000 000 000 ns = 14 days | threshold without a source | unsupported |
| F5 | SD lower bounds | `personal_baseline_result.sql:4-5`; `personal_baseline.go` `SDFloor*` | HRV 5 ms, breathing 0.5/min, temperature 0.1 °C, heart rate 3 bpm | §4.1: "empirically on a single-user 90-day prototype; N=1" | unsupported |
| F6 | Baseline sample: raw `metric_points` (HRV 23:00–09:00 by the hour in the date string; breathing and temperature — all points; hr_awake — hourly medians) | `personal_baseline.go:475-525`, `442-…` | hour window 23–09 | §4.1 | error |
| F7 | Monitor tile: "usual" = median ± max(z·SD, min_delta) | `dbt/models/insight_monitor_v1.sql:46,57-58,74-75`; `metric_presentation.yml:176` | z = 1.5 | threshold without a source (§4.1 gives only the scale "\|z\| ≤ 1 / 1–2 / > 2") | unsupported |
| F8 | Minimum sample for a tile | `insight_monitor_v1.sql:29-30,54`; yml 177-178 | 14 days; sleep — 7 nights | threshold without a source | confirmed |
| F9 | Tile `min_delta` | yml 183-188 | RHR 2 bpm, HRV 4 ms, breathing 0.5, temperature 0.2 °C, SpO₂ 1%, sleep 0.5 h | threshold without a source | unsupported |
| F10 | "Implausible jump" filter | `insight_monitor_v1.sql:47-49,56` | RHR 12, HRV 30 ms, breathing 4, temperature 1.5 °C, SpO₂ 5% | threshold without a source | unsupported |
| F11 | Single signal: unfavourable today and yesterday | `dbt/models/insight_candidates_v1.sql:59-60` | 2 days | threshold without a source | confirmed |
| F12 | Illness-like as multiplicity control: ≥2 categories today and yesterday | `insight_candidates_v1.sql:14-24`; yml 191 | `min_categories: 2` | design 2026-12-06; analogue — Apple Vitals | confirmed |
| F13 | Scoring and ranking of findings: severity, z bonus, novelty weights, card limits | `insight_candidates_v1.sql:49-51`; `insight_novelty_v1.sql:7-15`; `insight_ranked_v1.sql`; yml 190, 226-227 | 40 + min(20, 5·z); weights 1.0 / 0.6 / 0.2; cooldown 3; chronic ≥3; cards 2/1/1 | product policy, no source | unsupported |
| F14 | Positive trend | `insight_candidates_v1.sql:89-140`; yml 194-207 | 14-day median against the 28 days before; ≥ max(0.5·SD, min_delta 3 ms / 1.5 bpm); 7 days in a row; n ≥ 10 and ≥ 18 | threshold without a source | unsupported |
| F15 | Weekly shift of breathing and temperature | `insight_candidates_v1.sql:141-168`; yml 214-225 | mean of 7 against mean of 23; > 2·`stddev_pop`; min_recent 4, min_baseline 2, min_total 9 | threshold without a source | error |
| F16 | Chip feature windows: mean7, mean30, mean45, sd45 (sample) | `dbt/macros/chip_feature_windows_v1.sql:12-29` | 7/30/45/180/540 days | `READINESS_REDESIGN_PLAN.md` | confirmed |
| F17 | z45: (today − mean 1..45) / SD | same, lines 20-22, 28-29, 32 | allowed with 2 points | — | error |
| F18 | EWMA "45d" and "180d" | same, lines 36-49 | α = 2/46 and 2/181; seeded with the first value; missing days ignored; 135 days of history | standard α = 2/(N+1) | confirmed |
| F19 | Naive reference forecasts: yesterday, mean7, mean30, EWMA45, 90-day base rate | `dbt/macros/chip_baseline_v1.sql` | 90 days | `READINESS_REDESIGN_PHASE1_FLOORS.md` | confirmed |
| F20 | Chip calibration: threshold = max(P80 of the forecast, base rate) | `dbt/macros/chip_calibration_v1.sql`; `internal/storage/chip_calibration_writer.go:43-55` | 180-day window; n ≥ 90; positives ≥ 10; P80 | plan §6.1 | unsupported |
| F21 | Series summary: avg, min, max, sum, last | `dbt/macros/metric_summary_v1.sql:14-23` | unweighted mean of buckets | — | confirmed |
| F22 | "Change" in the summary: last − first | same, lines 24-25 | from 2 points | — | unsupported |
| F23 | Card trends: current against the mean of the 7 previous and all previous | `dbt/macros/briefing_metric_trends.sql` | coloured when \|Δ\| > 1% | threshold without a source | unsupported |
| F24 | MCP anomalies | `dbt/macros/mcp_metric_anomalies_v1.sql`; `internal/mcpserver/tools.go` | default σ 2; n ≥ 3; population SD, in sample | — | error |
| F25 | MCP period comparison | `dbt/macros/mcp_period_compare_v1.sql` | mean or sum; % change | — | error |
| F26 | MCP records | `dbt/macros/mcp_personal_records_v1.sql`; description in `tools.go:284` | best = max, worst = min | — | error |
| F27 | Daily value of AVG metrics from several sources | `dbt/macros/daily_source_rows.sql:3`; `dbt/macros/daily_source_mean.sql` | mean of hourly means, then mean across sources | — | error |
| F28 | Daily sum with several sources | `dbt/macros/daily_preferred_sum.sql` | watch → phone → maximum | `SCORING.md` "Multi-device deduplication" | confirmed |
| F29 | `suspect` cleanup | `internal/storage/quality_audit.go:172-258`; launched at `cmd/server/main.go:1406` | 30 days, mean/SD, > 3σ, last 7 days, daily at 03:00 | comment: "3σ is a well-established threshold (Plews 2014, Altini 2021)" | error |
| F30 | Impossible value filter | `internal/health/quality.go:31-59` | HRV 4–300 ms, RHR 28–150, SpO₂ 70–100, breathing 4–50, temperature 25–42 °C etc. | no source; physiological limits | confirmed |
| F31 | Baseline reset at a source epoch boundary | `chip_feature_windows_v1.sql:23`; `chip_baseline_v1.sql:8,24`; `chip_calibration_v1.sql:8`; `CLAUDE.md` "source_epochs" | catalog of 3 epochs, manual | plan §3.4 | confirmed |
| F32 | Latest value with its date when there is none for today | `insight_monitor_v1.sql:39-43,81-85` | — | the owner's rule | confirmed |
| F33 | Signal validation against check-ins (#158) | `SUBJECTIVE_SIGNAL_VALIDATION_ISSUE_158.md` | n = 34, one profile; Pearson/Spearman; precision/recall | — | confirmed |
| F34 | Warmup gate check (#155) | `CALIBRATION_WARMUP_ISSUE_155.md` | 121 days | — | confirmed |

---

## 2. What the literature says

The mark "checked" means the abstract or the publisher's/catalog record was opened in this session. "Not re-checked" means a classic work cited from common bibliography, the text was not opened.

### 2.1. Median and MAD against mean and SD

- Leys C., Ley C., Klein O., Bernard P., Licata L. (2013). Detecting outliers: Do not use standard deviation around the mean, use absolute deviation around the median. *J. Exp. Soc. Psychol.* 49(4):764–766. DOI 10.1016/j.jesp.2013.03.013. Checked. Conclusion: mean ± 3 SD is unsuitable for finding outliers because an outlier inflates both the mean and the SD; they propose median ± 2.5·MAD (a moderately conservative threshold; 3 and 2 are also mentioned).
- Rousseeuw P. J., Croux C. (1993). Alternatives to the Median Absolute Deviation. *JASA* 88(424):1273–1283. Checked in catalogs. MAD has Gaussian efficiency of 37%; Sn 58%, Qn 82–88% (sources differ, the original was not opened) with the same resistance to 50% contamination.
- Park C., Kim H., Wang M. (2020/2022). Investigation of finite-sample properties of robust location and scale estimators. *Commun. Stat. Simul. Comput.* DOI 10.1080/03610918.2019.1699114 (arXiv 1908.00462). Checked (abstract). Hayes K. (2014). Finite-sample bias-correction factors for the median absolute deviation. *Commun. Stat. Simul. Comput.* 43(10):2205–2212. Checked in a catalog. Conclusion of both: at small n, MAD×1.4826 is biased downward and needs a correction.
- Own simulation (N(0,1), 40 000 runs, script in a temporary folder, not in the repository):

  | n | mean MAD×1.4826 | share of estimates < 0.5 of the true SD | CV of the MAD estimate | CV of the sample SD |
  |---|---|---|---|---|
  | 3 | 0.67 | 47% | 0.82 | 0.52 |
  | 7 | 0.88 | 19% | 0.48 | 0.29 |
  | 14 | 0.94 | 5% | 0.31 | 0.20 |
  | 30 | 0.97 | 0.5% | 0.21 | 0.13 |

  Consequence: at n = 3–7 MAD-SD is understated by 12–33% and very noisy, so z is overstated; the SD floor (F5) partly covers this. At n = 30 the bias is 3% and can be neglected.

Consensus: for short personal windows with rare outliers (alcohol, illness), median/MAD is the right choice for the **centre and the outlier threshold**. The price is a noisier spread estimate; at n ≥ 20 it is acceptable.

### 2.2. Windows, minimum n, warmup

- Mishra T. et al. (2020). Pre-symptomatic detection of COVID-19 from smartwatch data. *Nat. Biomed. Eng.* 4:1208–1220. DOI 10.1038/s41551-020-00640-6. Checked. RHR-Diff: the baseline is a sliding 28-day window; 26 of 32 who fell ill had changes, 63% retrospectively detectable before symptoms.
- Alavi A. et al. (2022). Real-time alerting system for COVID-19 and other stress events using wearable data. *Nat. Med.* 28:175–184. DOI 10.1038/s41591-021-01593-2. Checked (Nature record). NightSignal: the baseline is a streaming median of the mean night RHR, a deterministic state machine over several nights; sensitivity 78–80%, a noticeable share of alerts is not related to infection (alcohol, exertion, travel, stress). The exact thresholds in bpm could not be opened (PMC returned a browser check page), so I do not quote them.
- Quer G., Radin J. M. et al. (2021). Wearable sensor data and self-reported symptoms for COVID-19 detection. *Nat. Med.* 27:73–77. Checked in a catalog. Deviation from an individual baseline of RHR, sleep and activity; sensors alone give moderate separation, symptoms add substantially.
- Natarajan A., Su H.-W., Heneghan C. (2020). Assessment of physiological signs associated with COVID-19 measured using wearable devices. *npj Digit. Med.* 3:156. DOI 10.1038/s41746-020-00363-7. Checked. Night z-scores of breathing, heart rate, RMSSD relative to a personal baseline; AUC 0.77 for "ill on this day".
- Plews D. J., Laursen P. B., Stanley J., Kilding A. E., Buchheit M. (2013). Training adaptation and heart rate variability in elite endurance athletes: opening the door to effective monitoring. *Sports Med.* 43:773–781. DOI 10.1007/s40279-013-0071-8; Plews et al. (2012) *Eur. J. Appl. Physiol.* 112:3729–3741; Plews et al. (2014). Monitoring training with heart-rate variability: how much compliance is needed for valid assessment? *Int. J. Sports Physiol. Perform.* 9:783–790. Checked from abstracts and the AIS guide. Conclusion: a single daily Ln rMSSD value is too noisy; use a 7-day mean (at least 3–5 measurements a week) and the "smallest worthwhile change" = 0.5 × individual CV. These works say nothing about a 3σ threshold for outliers.
- Altini M., Plews D. (2021). What is behind changes in resting heart rate and heart rate variability? *Sensors* 21(23):7932. DOI 10.3390/s21237932. Checked. Effects of acute stressors are small: training changes RHR by ~1.3% and HRV by ~4.6%; illness and alcohol more. Nothing about 3σ.
- Apple, "Track your overnight vitals with Apple Watch" (support.apple.com/120142). Checked. The typical range is built over 7 nights; a notification comes when ≥2 night measures are out of range. Apple does not publish the range formula.

Consensus: a 28–30 day window for a personal baseline is common; the minimum for a "working" baseline is about 7 nights at vendors and 14+ in research designs; **nights**, not points, should be counted.

### 2.3. Autocorrelation and false alarms

- Maragah H. D., Woodall W. H. (1992). The effect of autocorrelation on the retrospective X-chart. *J. Stat. Comput. Simul.* 40:29–42. Checked from secondary sources (SAS/QC, the Vanhatalo & Kulahci 2015 review). Positive lag-1 autocorrelation increases the number of false control chart signals; negative autocorrelation widens the limits.
- Daza E. J. (2018). Causal analysis of self-tracked time series data using a counterfactual framework for N-of-1 trials. *Methods Inf. Med.* 57(S 01):e10–e21. Checked. Autocorrelation, trends and carry-over effects are mandatory corrections when analysing personal series.
- No published value of the autocorrelation of night HRV/RHR between adjacent days for wearables could be found (two searches). So below, the range φ = 0.3–0.7 is an assumption; it must be measured on our own data.
- Own simulation (AR(1), 30-day window, threshold 1.5·MAD-SD, without `min_delta`):

  | φ | one day, one side | two days in a row | illness-like per day (5 independent metrics) | at least one single signal per day |
  |---|---|---|---|---|
  | 0 | 8.6% | 0.9% | 0.31% | 4.4% |
  | 0.3 | 9.0% | 1.9% | 0.76% | 9.3% |
  | 0.5 | 9.3% | 3.1% | 1.3% | 14% |
  | 0.7 | 10% | 4.7% | — | — |

  The "two days in a row" rule cuts false positives ~10 times at φ = 0, only 3 times at φ = 0.5.

### 2.4. Multiple comparisons

Benjamini Y., Hochberg Y. (1995). Controlling the false discovery rate. *J. R. Stat. Soc. B* 57:289–300 (not re-checked). Looking at 5–6 metrics every day is a classic multiple testing problem. In practice wearables handle it not by correcting p-values but by requiring agreement of several channels (Apple Vitals: ≥2 measures) and persistence in time (NightSignal). The code does the same (F11, F12) — this is the right way; what remains is to choose the threshold from the actual alarm rate.

### 2.5. Trends and level shifts

- It is correct to scale a comparison of the means of two windows by the standard error of the difference, not by the SD of a single day: SE = SD·√(1/n₁ + 1/n₂) (for 7 and 23 days it is 0.43·SD; for medians of 14 and 28 days ≈ 0.41·SD). The threshold "2·SD" (F15) ≈ 4.6 SE, the threshold "0.5·SD" (F14) ≈ 1.2 SE.
- For level shifts, CUSUM/EWMA charts are standard (Page 1954; Montgomery, *Introduction to Statistical Quality Control* — not re-checked); in Alavi 2022 CUSUM is the comparison method (sensitivity 54% against 78% for NightSignal).
- Hopkins W. G. (2004) and Buchheit M. (2014). Monitoring training status with HR measures: do all roads lead to Rome? *Front. Physiol.* 5:73 (not re-checked in this session): the "smallest worthwhile change" = 0.5 × CV applies to a **weekly mean** against a weekly mean, not to one day.
- Simulation of F14: one day 11% (φ = 0) … 27% (φ = 0.7); seven days in a row 2.6% … 13%.
- Simulation of F15: full baseline 0.005% (φ = 0), 1.3% (φ = 0.5), 4.6% (φ = 0.7); a baseline of 2 days — 33%; of 5 days — 3.7–8.8%.

### 2.6. Mixing sources, epochs, day boundaries

- Apple Watch writes HRV as SDNN of short (~1 min) recordings, most rings as RMSSD over the night; the values are not interchangeable (Shaffer F., Ginsberg J. P. (2017). An overview of heart rate variability metrics and norms. *Front. Public Health* 5:258 — not re-checked). They must not be averaged into one daily number. Which measure RingConn actually gives to HealthKit I did not check — an open question.
- A change of device or firmware gives a level step. Resetting the baseline at an epoch boundary (F31) is standard practice; Apple itself requires the wrist temperature baseline to be built again after a watch change (support.apple.com, not re-checked).
- Day boundaries: night measures are tied to the sleep night, not to the calendar date; a fixed hour window breaks with shift work and flights (`STRESS_MEASUREMENT.md` §0 item 2 itself admits this for the awake window, but the HRV baseline F6 is still on fixed hours).

### 2.7. Averaging shares and the "latest value"

- A mean of means equals the overall mean only with equal weights; for ratios (SpO₂ %, share of sleep stages) it is correct to average the numerator and denominator or to weight by duration. This is arithmetic, not literature.
- Last observation carried forward (LOCF) is acceptable for display with a date, but not as input to statistics: it understates the spread and creates false stability (Little R. J. A., Rubin D. B. *Statistical Analysis with Missing Data* — not re-checked). The code keeps this separation.

---

## 3. Verdict for each formula

**F1. Median + MAD×1.4826 — confirmed.** Matches Leys 2013. Suggestion: the small-sample correction (Park 2020/Hayes 2014) is needed only if work at n < 14 remains; with a requirement of n ≥ 14 nights it can be left out. A less noisy alternative is Qn/Sn (Rousseeuw & Croux 1993), but the gain at n = 30 is small; I do not propose it.

**F2. A 30-day window without the current day — confirmed.** Matches the 28 days of Mishra 2020. Risk: 30 days "absorb" a long illness or vacation, after which the baseline is shifted. The median tolerates up to ~50% contamination, that is up to ~2 weeks; longer than that, no.

**F3. Warmup states — error.** `count(*)` runs over `samples`, and for HRV, breathing and temperature these are raw `metric_points`, for hr_awake hourly medians. One night gives ≥7 HRV points → `steady` after one night; #155 confirms: 526–1807 "samples" per 30 days and not a single `warmup` day. The "≥14" requirement for temperature is met only if there is one point per night. Suggestion: count `count(distinct local night date)`; cold < 7 nights, warmup 7–13, steady ≥ 14 (for temperature 14 as now). Effect: during the first two weeks of a new profile/device the channels honestly stay silent or are marked. Risk: fewer signals for new profiles (there are ~5 now, all long since steady).

**F4. Staleness of 14 days — unsupported.** There is no source; the logic is reasonable. But the rule checks only the age of the newest point: a baseline of 7 points a month old plus one from yesterday counts as fresh. Suggestion: together with F3, require ≥ k nights in the last 14 days (for example, 7).

**F5. SD floors — unsupported.** The document itself writes "N=1". An HRV floor in milliseconds does not scale: at a baseline of 25 ms a 5 ms floor is 20%, at 90 ms it is 5.5%. Suggestion: compute the HRV baseline on the ln scale (Plews 2012–2014) and set the floor as a CV (for example, 0.05–0.07 in ln units), or floor = max(MAD-SD, 0.5 × the median MAD-SD over 180 days). The temperature floor of 0.1 °C ≈ sensor resolution — keep it. Risk: changing the HRV scale changes all z, a recompute and a check on the labels are needed.

**F6. Baseline sample from raw points — error.** Three defects:
1. Pseudo-replication: points of one night are strongly correlated; SD over points = within-night + between-night variability. Today's value is a night aggregate, its natural spread is narrower, so z is systematically understated (sensitivity is lost). The size of the understatement must be measured (item 4.2).
2. A night with many points weighs more than a night with few.
3. The "23:00–09:00" window is taken from the hour substring of the stored date string. A late bedtime, shift work and flights shift the sample; daytime measurements (Breathe, after a workout) at 07–09 h count as "night" ones.
Suggestion: first one value per night (median of the points in the sleep window from `sleep_analysis`, as is already done for `baseline_hr_overnight`), then median/MAD over nights. This also gives the right unit for F3. Risk: z will grow, there will be more signals — the z thresholds in the illness domain were calibrated for the current (wide) SD and will need to be revised together.

**F7. z = 1.5 for the "usual range" — unsupported.** With a normal distribution ±1.5σ covers 86.6%; with an estimate from 30 days it is actually 82.7% (17% of days "out of the usual" per metric, 8.6% on the unfavourable side), at n = 14 — 78%. For the caption "usually X–Y" this is acceptable as a description, but as a signal trigger it is a lot. Suggestion: separate two thresholds: keep 1.5 for the displayed range; for the `adverse` status raise it to 2.0 (one-sided ~3–4% per day), or keep 1.5 on condition of F11. Choose by the actual rate on our own data (item 4.1). Risk: missing weak early signals.

**F8. Minimum 14 days (sleep — 7 nights) — confirmed.** At n = 14 MAD-SD is understated by 6% with a CV of 31% — a working minimum; 7 nights for sleep matches Apple's practice, but there only the duration is compared against the median with a `min_delta` of 0.5 h, so the SD noise is masked by the floor. Caveat: the `n >= min_samples` check comes before the `sd = 0` check, the order is correct.

**F9. Tile `min_delta` — unsupported.** There are no sources; the values are reasonable in order of magnitude (temperature 0.2 °C and SpO₂ 1% ≈ sensor resolution; RHR 2 bpm and breathing 0.5/min ≈ typical day-to-day SD). It is `min_delta`, not z·SD, that actually defines the range for people with stable measures. Suggestion: keep it, but record it as the "sensor sensitivity floor" and check the share of days on which the floor works rather than z (item 4.1).

**F10. The `max_jump` filter — unsupported.** The idea (cut off a sensor artifact) is reasonable, but the implementation delays the signal. Day 1 of a jump: `implausible` → state `insufficient`. Day 2: today's tile is accepted (yesterday also had a deviation of the same sign), but the "yesterday" tile (age 1) is evaluated with its own `v_prev` = a normal day 0 → `implausible` again. A single signal (F11) requires `adverse` on both → it appears on day 3. The same for illness-like if the jump is large in two categories at once. Thresholds of 1.5 °C and 12 bpm are reachable with a real fever. Suggestion: treat a jump as confirmed if at least one other channel deviates on the same day, or take the next day into account as confirmation in the "yesterday" tile. Risk: single artifacts of the ring/watch will start to show.

**F11. Two days in a row — confirmed.** Matches the NightSignal logic (persistence across nights). Caveat: with autocorrelation the gain is smaller than calculated (item 2.3).

**F12. ≥2 categories for two days — confirmed** as a way to control multiplicity (analogue of Apple Vitals). RHR and HRV are reasonably merged into one `autonomic` category, otherwise they would give "two votes" from one mechanism. Expected false rate by the model: 0.3–1.3% of days, that is 1–5 times a year per profile without illness; the real one must be measured. Clinical thresholds are in the illness domain.

**F13. Scores, novelty, limits — unsupported** (this is product policy, not statistics, and does not affect the correctness of the numbers). One substantive remark: a finding that persists ≥3 days gets a weight of 0.2 and goes into a "line". For RHR/temperature a persistent deviation is stronger evidence than a one-day one. Only `safety` findings (illness-like) are now protected from demotion. Suggestion: do not demote a signal if z grows from day to day.

**F14. Positive trend — unsupported.** The threshold 0.5·SD ≈ 1.2 standard errors of the difference of medians; false positives on 2.6% of days with independent data and 5–13% at φ = 0.3–0.7; with a 7-day cooldown this is "praise" roughly once every 1–2 months on pure noise. Seasonality (heat, vacation) gives the same without a change in fitness. The consequences are mild (a card with no action), so the priority is low. Suggestion: a threshold of max(1.0·SD, min_delta) or a requirement that the lower bound of the bootstrap interval of the difference be > 0; in the text, "higher than a month ago" instead of causal wording.

**F15. Weekly shift — error.**
1. `min_baseline: 2` with `min_total: 9`: a baseline of two days is allowed; `stddev_pop` of two points = |a−b|/2, almost always small → 33% false positives. A real scenario is the first ~9 nights of temperature on a new watch or a return after a break.
2. The difference of means is compared with the SD of one day, not with the SE: with a full baseline the rule is almost blind for independent noise (0.005%) and fires mainly on autocorrelated drift.
3. Mean and SD are used although the neighbouring tiles use median/MAD: one outlier in the baseline inflates the SD and silences the rule.
4. The `value > 0` filter silently discards zeros and negative values; for temperature as a deviation (if a source gives a delta) this would cut off half of the data — check that an absolute temperature is always stored.
Suggestion: `min_baseline ≥ 10`, `min_recent ≥ 5`; statistic = (median 7 − median 23) / (MAD-SD₂₃ · √(1/n₇ + 1/n₂₃) · 1.25), threshold 3; floor from the tile `min_delta`. Effect: false positives on a thin baseline disappear, sensitivity to a shift of ~1 SD per week appears. Risk: more weekly cards; check with item 4.3.

**F16. mean7, mean30, mean45, sd45 — confirmed.** The arithmetic is correct; `greatest(0, …)` protects against negative variance from rounding. Caveats: the sum-of-squares formula is numerically worse than a two-pass one for large values with small spread (insignificant for values of order 10–100); mean7 has no minimum n (a mean of one day is allowed).

**F17. z45 from 2 points — error.** `np45 >= 2` allows z from the SD of two observations. Suggestion: `np45 >= 14`. The impact is small now (chips are an admin surface), but the feature goes into `feature_snapshots` and will distort any future model.

**F18. EWMA — confirmed.** α = 2/(N+1) is the standard "span" convention; 135 days of history = 3·span covers 95% of the weight. Caveats: seeding with the first observation biases the first ~N days after an epoch boundary; missing days do not increase decay, so after a break old values weigh like fresh ones. Suggestion (low priority): a weight of (1−α)^Δdays.

**F19. Naive reference points — confirmed.** Comparing a model with persistence / moving average / base rate is a forecasting standard (Hyndman & Athanasopoulos, *Forecasting: Principles and Practice* — not re-checked). The Phase 1 conclusion "the model is no better than the floor — we do not release it" is methodologically sound.

**F20. Chip calibration — unsupported.** Threshold = max(P80, base rate) fixes the share of "alarming" days at ~20% whether there is a signal or not; at AUC 0.56–0.68 and lift 1.08–1.86 (Phase 1 Floors) this is an almost random fifth of the days. Ten positives give, for a base rate of 11% (10/90), a Wilson interval of roughly 6–19%. The term "calibration" is inaccurate here: the match between forecast and frequency (reliability, Brier) is not checked. Suggestion: show a chip only when the lower bound of the confidence interval of precision in the top quintile is above the base rate; minimum positives 20–30. Risk: a chip stays in `calibrating` longer.

**F21. Series summary — confirmed.** NaN/Inf are filtered, NULLs are ignored by the aggregates. Caveat: `avg` is an unweighted mean of buckets; for weekly/monthly buckets with different day counts and for ratios (SpO₂, shares) this is a mean of means.

**F22. Delta = last − first — unsupported.** The difference of two single points is mostly noise (for HRV the day-to-day CV is ~10–20%). Suggestion: the difference of the means of the first and last third of the window, or the Theil–Sen slope; show only at n ≥ 7.

**F23. Card trends, 1% threshold — unsupported.** A single value of today against a 7-day mean, coloured when |Δ| > 1%. For HRV and steps the daily spread is 10–50 times the threshold, so the card is almost always coloured. Steps are coloured as "better/worse" although today is not over yet (if the series includes the incomplete day — check). The array is passed as ordinal numbers; if missing days are not filled, "7 days" is 7 observations, not a week. A percentage of the baseline is meaningless for scales with an arbitrary zero (temperature). Suggestion: status by z against the same baseline as in the tile (F7), or threshold = 0.5 × the personal CV of the metric.

**F24. MCP anomalies — error.** The point is part of its own mean and SD (SD is divided by n): max|z| = (n−1)/√n — 1.15 at n = 3, 1.79 at n = 5, 2.04 at n = 6, 3.02 at n = 11. At σ = 2 and n < 6 there can be no anomalies at all; a large outlier inflates the SD and "hides" itself and its neighbours (masking, Leys 2013). The other side: on 30 days of noise at least one flag is present in 85% of windows, on 90 days in 99.8% (4 on average). The tool description promises "illness, overtraining". Suggestion: the same `insight_baseline_stats` (median/MAD over the previous 30 days, without the current one), default threshold 2.5–3, minimum 14 days, and the expected number of false flags in the response. Risk: the MCP tool response changes.

**F25. MCP period comparison — error.** For SUM metrics, sums over points are compared: a period with missing days or a different length gives a false % change. `change_pct` is also computed for scales with an arbitrary zero. Neither spread nor n is used to assess significance (n is returned, but a 2% difference at n = 7 is presented as fact). Suggestion: for sums, the mean per day with data plus coverage; add the SE of the difference or "within the usual spread".

**F26. MCP records — error.** `best = max`, `worst = min` for any metric; for RHR, breathing, `sleep_awake` and weight the direction is reversed or undefined. Suggestion: return `max/min` without evaluative words, or take the direction from the metric catalog.

**F27. Daily AVG from several sources — error.**
1. `avg(avg_val)` over hours: an hour with one point equals an hour with sixty. For RHR/HRV/SpO₂ the daily value shifts toward rare (usually daytime) hours.
2. `daily_source_mean`: an unweighted mean across sources. A watch and a ring with different methods (SDNN/RMSSD, different SpO₂ and breathing algorithms) give a number that no device measured; a day when the ring is taken off gives a step.
3. The cast to `real` (float4) — 7 significant digits, insignificant.
Suggestion: one preferred source per metric and epoch (as is already done for sums and sleep), within a source weighting by number of points or the median of night points. Risk: historical `hrv_avg`/`rhr_avg` will change — a formula bump and a recompute are needed.

**F28. Source preference for sums — confirmed.** A source hierarchy instead of adding is common deduplication. Caveat: the `max(sum_val)` tail among the "others" systematically picks the largest value — a small upward bias.

**F29. `suspect` cleanup — error.**
1. The citations do not support the threshold: Plews 2014 is about the number of measurements per week, Altini & Plews 2021 about the size of stressor effects.
2. mean/SD is exactly what Leys 2013 warns against.
3. The unit is a raw point, all sources together; for HRV the distribution of raw values is right-skewed, without a logarithm 3σ cuts only high values.
4. The baseline includes the points being checked (the last 7 days are a subset of the 30).
5. Marked points are excluded forever → SD narrows → a ratchet.
6. `NOW()` (the database UTC) is compared with a local date from a string.
7. Most important: real physiology > 3σ (fever, a night after alcohol, high-altitude SpO₂) is marked and disappears from `personal_baseline`, `night_points`, `daily_scores` (all read `quality='ok'`). Temperature is hit hardest: the SD of night values is ~0.2–0.3 °C, a fever of +1 °C = 3–5σ.
Suggestion (in order of preference): (a) disable the automatic run, keep only the impossible value filter F30; (b) if it is needed — a Hampel rule within a night/hour (a point against the median of neighbouring points of the same night, 5·MAD), which catches a sensor artifact rather than an unusual day; (c) never mark if ≥2 metrics deviate on the same night. Plus a one-off review of already marked points (item 4.4). Risk of disabling: rare artifacts will stay in the data, but median baselines are robust to them.

**F30. Impossible value filter — confirmed.** Hard physiological limits are a standard first step. Caveats: SpO₂ 70% and HRV 4 ms as lower bounds are very lenient (artifacts get through), a temperature top of 42 °C is excessive for the wrist; baselines are not affected thanks to the median.

**F31. Reset at an epoch boundary — confirmed** for chips. Gap: `personal_baseline`, monitor tiles, `week_shift` and trends do not know about epochs; a watch/ring change there looks like a physiological shift for up to 30 days. The epoch catalog is maintained by hand (3 entries). Suggestion: apply `epoch_start` as the lower bound of the window in all baselines; an automatic epoch candidate is a change in the set of `source` for a metric.

**F32. Latest value with date — confirmed.** `last_value` is used only for display (`shown_value`, `as_of`), the state without a value for today is `insufficient/no_value_today`, and the carried value does not get into the baseline sample. Matches the owner's rule.

**F33. Validation against check-ins (#158) — confirmed** as to the conclusions ("do not change the thresholds"). Statistical caveats: at n = 34 the 95% interval for r ≈ 0 is about ±0.34, so the data do not rule out a useful relationship of r = 0.3 either; 10 "sick" in a row (June 2–13) are really one episode, so the effective n is even smaller; the ordinal scale sick < meh mixes two different constructs (illness and well-being); there are no lagged relationships; six predicates without correction. Suggestions in item 4.5.

**F34. Warmup check (#155) — confirmed** as an investigation (the gate is not broken). But its own table (minimum 526 "samples") shows defect F3: the threshold of 7 cannot be reached from below with normal wear.

---

## 4. What to check on our own data

All checks are on copies of the five profiles, read-only; labels: check-ins (`subjective_checkins`), illness marks, wake-up feedback.

1. **Actual alarm rate (F7, F9, F11, F12).** For the last 12 months per profile: share of `adverse` days per metric, share of days with a single signal, number of illness-like. Compare with the model (8.6% / 0.9–3% / 0.3–1.3%). Separately — the share of days where the range was defined by `min_delta` rather than z·SD. Then run z ∈ {1.5; 2.0; 2.5}: which setting gives more hits on "sick"/"meh" days ±2 days at the same or a lower alarm rate (precision and recall by episodes, not by days).
2. **Sampling unit (F3, F6).** For HRV, breathing, temperature compute: number of points per night; MAD-SD over points against MAD-SD over night medians; lag-1 autocorrelation of night medians (also needed for item 2.3). Expectation: SD over nights is 1.3–2 times narrower. Recompute the z of the illness channels on a night baseline and compare with illness marks: whether the lead (days before the mark) grows and whether false positives do not.
3. **Weekly shift (F15).** Find all firings in history and for each print n_base and n_recent. Hypothesis: a noticeable share is at n_base ≤ 5. Run the new formula (medians/SE) retrospectively; the criterion is the match with illness marks/"sick" check-ins within ±3 days and the number of firings per year.
4. **suspect cleanup (F29).** `select metric_name, substring(date,1,10), count(*) from metric_points where quality='suspect' group by 1,2`: how many marked dates match illness marks and "sick" check-ins ±2 days; how many temperature nights were marked entirely. If there are more matches than by chance — restore `ok` and recompute. This will also show whether there is a ratchet (the share of marked points grows over time).
5. **Check-ins (F33).** Repeat on accumulated data (≥90 answers per profile are needed): episode-level, not day-level evaluation; AUC with a block bootstrap interval (block = week) instead of six thresholds; lags −1/0/+1 day; separately "sick against the rest" and "great/ok against meh".
6. **Source mixing (F27).** For days with both a watch and a ring: the difference in HRV/RHR/SpO₂/breathing between sources (mean, SD, trend). If the systematic difference is > the tile `min_delta`, mixing creates false shifts; check whether historical tile firings coincide with days when the set of sources changed.
7. **`max_jump` (F10).** Find days with `state_reason = 'implausible'`; what share is the start of an illness episode (by marks), what share a single artifact (the value returned the next day).
8. **Card trends and positive trend (F14, F23).** Share of days with a coloured status per metric (I expect > 80% for HRV and steps); number of "positive trends" per year per profile against the model (6–25 on noise).
9. **Wake-up feedback** relates to this domain only through the baseline of typical wake-up time (median of ≥7 over 14 days — the sleep domain); I propose no checks here.

---

## 5. Open questions and confidence

- **Day-to-day autocorrelation of night measures** — I found no published numbers for wearables; the range φ = 0.3–0.7 in the calculations is an assumption. Measure it in item 4.2; how bad F7/F14 are depends on it.
- **The false alarm model does not account for `min_delta`**, non-Gaussianity and the real correlation between metrics (RHR and breathing rise together in illness — that is the signal). The numbers in item 2.3 are an upper estimate for stable people and a lower one under strong autocorrelation. Confidence in the order of magnitude is medium.
- **How exactly the "today" value of illness channels is computed** (mean or median of the night points) I did not check line by line; the conclusion about understated z in F6 relies on the formulas of §4.1 and on the baseline being taken over points. Confidence in the direction of the effect is high, in the size low.
- **What RingConn gives to HealthKit as HRV** (RMSSD in the SDNN field or something else) — not checked; item 4.6 will show whether prod has days with two HRV sources at all. If there is one source, item 2 of F27 is irrelevant, item 1 remains.
- **NightSignal thresholds in bpm** and the exact share of false alerts in Alavi 2022 were not opened (the PMC site did not return the text); only the general scheme of the method was used.
- **Sn/Qn efficiencies** differ between sources (82–88%); I did not open the original Rousseeuw & Croux.
- The works of Benjamini–Hochberg, Hopkins, Buchheit 2014, Shaffer & Ginsberg 2017, Little & Rubin, Hyndman are cited without re-checking in this session; they are needed as background, the conclusions do not depend on them.
- **F13 and F20** are more product decisions than statistics; the verdict "unsupported" means "no source", not "harmful".
- **Seasonality and day of week** are not accounted for anywhere (a 30-day window without correction for weekdays/weekends). The weekly cycle is noticeable for sleep and activity; for this domain I did not assess it.
- Reports #155 and #158 are dated 2026-06-26 and cover two profiles; the current state of the five profiles may differ.
