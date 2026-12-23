# Science audit: load and the Energy bank (`load-energy`)

Base: `origin/main`, worktree `science-audit`. No code was changed. Date: 2026-12-07.

## Summary (in order of decreasing impact)

1. **The verdict compares the current (intraday) bank with the distribution of "last snapshot of the day" values.** The thresholds `p20/p50/p80` are built from the last snapshot of each date (`energy_verdict_bands_v1.sql:5-6`), while `energy_guidance_v1.sql:3-5` compares `display_bank` at the moment of the request against them. In the morning bank ≈ capacity (after sleep, before drain), in the evening ≈ what is left. So the verdict depends on the time of day, not on the state. A statistical error.
2. **The base rates of the verdicts are set by construction, not by physiology.** The threshold `recovery = p50` means that by the bank ≥50 % of days on the evening scale get `active_recovery`/`rest`; a one-day `hrv_z ≤ −0.5` adds another ~31 % of days (under normality). Expected: `rest`+`active_recovery` ≈ 65 % of days, `push_hard` ≈ 6 %. The sources (Plews, Vesterinen) apply ±0.5 SD to the **7-day rolling mean** of lnRMSSD, not to one night.
3. **`α = 0.08` on absolute active kcal is unjustified and does not transfer between people.** The bank equilibrium is `b* = 100 − α·kcal/sq`: at 400 kcal/day b* ≈ 57, at 800 kcal/day b* ≈ 15, at ≥ ~950 kcal the bank sits at zero. The bank level mainly reflects habitual expenditure and body mass, not Recovery. α was fitted on one profile over 31 days. The Apple Watch active kcal error is ≈ 28 % MAPE (Choe & Kang 2025).
4. **`structure_factor` (deep < 15 %, REM < 20 %) penalises device noise.** Apple Watch underestimates deep sleep by ~43 min against PSG (Robbins 2024), stage agreement 53 %, κ = 0.20 (Miller 2022). The penalty fires systematically and depends on the source (Watch vs RingConn).
5. **The bank's memory is ≈ 1 day, not a "multi-day debt".** The daily contraction coefficient `1 − sq` ≈ 0.2: yesterday's remainder enters with a weight of 20 %, the day before's 4 %. This is not a fitness–fatigue model (Banister: time constants of ~1–6 weeks). The bootstrap itself (seed 50, 14 days) is mathematically correct.
6. **Legacy formula: statistical errors.** `strain` saturates on an ordinary day (ratio 1.0 → 100), compares an incomplete day with a full 28-day average; the baseline for z may consist of 2 points (`cardinality ≥ 9` → `hrv[8:]`); the reason `acwr_spike` is emitted at `strain ≥ 80`, that is, at 80 % of an ordinary day.
7. **ACWR as a justification is outdated** (Impellizzeri 2020, 2021; Lolli 2019; Wang 2020). The documents call it a "vocabulary", but the 28d denominator and the `acwr_spike` label still rest on it.
8. **The display bands 70/40/20 and the defaults 15/41/55 have no source** and are not consistent with each other: with a typical evening bank equilibrium of 45–50, the band `good ≥ 70` is reachable almost only in the morning.
9. **Errors in the documents:** SCORING.md [39] leads to a different DOI (Symons 2023, overtraining and cognitive function); the real work is Düking et al. 2021, *J Sci Med Sport*. The ENERGY_BANK.md claim "r ≥ 0.3 is significant at n = 30" is wrong (the two-sided threshold is 0.361), and so is "overfitting is mathematically impossible".
10. Supported: the Watch > iPhone step priority, imputation of gaps with flags and exclusion from calibration, the priority of illness flags over the verdict, bootstrap convergence.

Verdicts: supported — 5, unjustified — 11, error — 5, outdated — 1 (22 in total).

---

## 1. Method registry

Paths are relative to `experiments/dbt_metrics/` unless stated otherwise.

| # | What it computes | Where | Constants | Source in code/docs | Which claim of the source is used |
|---|---|---|---|---|---|
| 1 | Recovery: `capacity = bank + (100 − bank)·sq` | `macros/energy_bank_v3.sql:60` | asymptote 100 | ENERGY_BANK.md "Garmin Body Battery style"; SCORING.md: "No formal whitepaper" | The form "the charge is proportional to (100 − current)". No peer-reviewed source |
| 2 | `duration_factor = min(1, sleep_total/8)` | `energy_bank_v3.sql:16` | 8.0 h | not stated (SCORING gives Watson 2015 for sleep, where it is ≥7 h) | threshold without a source |
| 3 | `efficiency = total/(total+awake)`; structural zero of awake when |stages − total|/total ≤ 2 % | `energy_bank_v3.sql:16,32-36` | 0.02 | the generally accepted definition of sleep efficiency | definition |
| 4 | `structure_factor = max(0.5, 1 − max(0, 0.15 − deep%) − max(0, 0.20 − rem%))` | `energy_bank_v3.sql:17-18` | 0.15, 0.20, floor 0.5 | not stated | threshold without a source |
| 5 | Drain: `α·factor·active_kcal` | `energy_bank_v3.sql:20-23`; `internal/storage/energy_config.go:88,92` | α = 0.08, factor = 1.0 | ENERGY_BANK.md "Validation": 31 days, one profile | empirics, n = 1 |
| 6 | Drain: `+ β·sustained_hr_load` (disabled) | `energy_bank_v3.sql:24-26`; `energy_config.go:89-91` | β = 0.8, z_threshold = 0.5, disabled | STRESS_MEASUREMENT.md §4.4, §6 Q3: "non-production placeholder" | placeholder |
| 7 | Bootstrap and bounds: seed 50 at i = 6, 14 iterations, clamp [−50, 100], 21-day window | `energy_bank_v3.sql:9-11,54,57` | 50; 14; 21; −50; 100 | ENERGY_BANK.md "Bootstrap", SCORING.md "Banach fixed-point" | contraction mapping |
| 8 | Imputation: mean of valid values of the 7 previous days when n ≥ 3, otherwise the median of all previous days of the window; flags `imputed_sleep`, `imputed_activity` | `energy_bank_v3.sql:40-51,70-71` | 7; 3 | ENERGY_BANK.md "Missing-data handling" (prototype on 2 profiles) | empirics; the doc says "all-time median", the code takes a median within the 21-day window |
| 9 | State: `stale` with ≥5 trailing gaps or >7 of 14; `estimated` with ≥2 | `energy_bank_v3.sql:61-69` | 5; 7; 2 | ENERGY_BANK.md "Graduated trust" | threshold without a source |
| 10 | Display: `display = clamp(bank, 0, 100)`, `capacity = min(100, display + drain)`, bands good/medium/low/critical | `macros/energy_display_v1.sql:9-26` | 70 / 40 / 20 | not stated | threshold without a source |
| 11 | Calibration of verdict thresholds: percentiles 20/50/80 of the last snapshot of the day over 180 days; modes at n ≥ 30 / ≥ 20; defaults; provisional floors | `macros/energy_verdict_bands_v1.sql:3-20`, `macros/energy_calibrated_bands_v1.sql:4,9-11,16-24` | p20/p50/p80; 180 d; 30; 20; default 15/41/55 | ENERGY_BANK.md v2.1 | threshold without a source (the defaults ≈ p10/p25–50/p90 of one profile) |
| 12 | Verdict: `rest` when `hrv_z ≤ −1` or `bank ≤ rest`; `active_recovery` when `hrv_z ≤ −0.5` or `bank ≤ recovery`; `push_hard` when `hrv_z ≥ 0.5` and `bank ≥ push` | `macros/energy_guidance_v1.sql:3-5`; `hrv_z` is the one-day value from legacy (`internal/storage/energy_guidance_sql.go:94,106`) | −1; −0.5; +0.5 | SCORING.md: Plews 2014 [18], Vesterinen 2016 [37], Düking [39] | "±0.5 SD — smallest worthwhile change" |
| 13 | Overrides: `illness_signature` → rest; `recovery_debt` → no higher than active_recovery; caps by illness confidence; `rebound` | `energy_guidance_v1.sql:8-29` | — | STRESS_MEASUREMENT.md §4.3; Meeusen 2013 [16] | converging signs are stronger than one |
| 14 | Legacy strain: `100·clamp01(0.5·steps/usual_steps + 0.5·kcal/usual_kcal)` | `macros/energy_legacy_v1.sql:23-25`; denominator `internal/storage/briefing.go:503-517` (28-day mean, only > 0) | 0.5 / 0.5; 28 d | SCORING.md: Gabbett 2016 [36] | "28-day chronic denominator" |
| 15 | Legacy stress: `100·min(1, (max(0, rhr_z) + max(0, −hrv_z))/2)`; z of today's value against `[8:]`, population SD | `energy_legacy_v1.sql:3-21,26` | available with ≥ 9 points | Beattie 2024 [6], Dial 2025 [31] | personal baseline |
| 16 | Legacy drain: `strain·(1 + 0.5·stress/100)`; `current = readiness − drain` | `energy_legacy_v1.sql:29-32` | 0.5 | McEwen 1998 [38] | "the same load costs more under allostatic load" |
| 17 | Legacy verdict and reasons: bank ≤ 25 / ≤ 45 / ≥ 60; `high_stress` at stress ≥ 50; `acwr_spike` at strain ≥ 80 | `energy_legacy_v1.sql:35-54` | 25; 45; 60; 50; 80 | SCORING.md (only for hrv_z) | threshold without a source |
| 18 | "Percent of usual": current / mean of up to 30 previous days, minimum 8 points | `macros/activity_vs_usual_v1.sql:13-22` | 30; 8 | not stated | threshold without a source |
| 19 | Steps: one source per physical hour — first a positive value, then the tier (Watch/Ultra → iPhone → others), within a tier the largest sum; a day = the sum of the hours | `macros/step_source_order.sql:2-5`, `macros/physical_step_hours.sql`, `macros/daily_step_totals.sql` | tiers 1/2/3 | SCORING.md "Apple Watch > iPhone > best other" | engineering rule |
| 20 | Load context for illness: `high` if steps or kcal > 1.25 × the 28-day mean; a strong day with load ≥ 2.0 z-hours and context `normal` | `macros/illness_hr_load_v1.sql:5-11`; `internal/health/illness.go:28-29` | 1.25; 2.0 (mild 1.5) | STRESS_MEASUREMENT.md §4.4 ("own scale, own thresholds") | threshold without a source |
| 21 | Plan v2.5: auto-tuning `alpha_factor` by the correlation of `bank_eod[d]` and `hrv[d+1]`, 30-day window, r thresholds 0.2/0.3/0.5 | ENERGY_BANK.md "v2.5" (slot in `energy_config.go:31-55`) | 30; 0.2; 0.3; 0.5; ranges 0.8–1.2 … 0.4–1.7 | Plews 2014, Vesterinen 2016 | HRV as an external signal |
| 22 | Reference to ACWR as the basis for the 28d denominator and the "sweet spot 0.8–1.3" | SCORING.md §Energy Bank legacy, [36] | 0.8–1.3; 1.5 | Gabbett 2016 | link between the ratio and injury risk |

---

## 2. What the literature says

Check status: "abstract" — I read the abstract via Europe PMC/PMC; "secondary" — only a retelling; "not checked" — from memory, the full text was not opened.

### 2.1 "Body battery" as a class of models

- **Garmin Body Battery / Firstbeat.** A search found no peer-reviewed validation of the Body Battery measure against subjective fatigue or performance. The method is described in a vendor white paper by Firstbeat (24 h HRV analysis of stress and recovery) — not peer-reviewed, I did not open the text (not checked). An important difference from the code: at Firstbeat drain and charge come from continuous HRV/heart rate throughout the day (including daytime rest), not from kcal and a daily sleep score.
- **Siepe BS, Tutunji R, Rieble CL, Proppert RKK, Fried EI (2025).** Associations between ecological momentary assessment and passive sensor data in a large student sample. *J Psychopathol Clin Sci* 134. doi:10.1037/abn0001013 (abstract). n = 781, Garmin Vivosmart 4, 3 months: sleep agrees with self-report consistently, fatigue more weakly, stress does not agree in most people. The authors' conclusion: wearable metrics and self-report may measure different constructs.
- **WHOOP.** The Strain formula is not published; from secondary sources — a 0–21 scale of cardiovascular load, non-linear (secondary). Lundstrom EA et al. (2023), *Int J Sports Sci Coach*, doi:10.1177/17479541231206424: in elite swimmers Strain and Recovery are not linked with metabolic markers and RESTQ, only HRV had a link (secondary, by a retelling; I did not open the text itself).
- **Doherty C, Baldwin M, Keogh A, Caulfield B, Argent R (2024).** Keeping Pace with Wearables: A Living Umbrella Review… *Sports Med* 54. doi:10.1007/s40279-024-02077-2 (abstract). 24 systematic reviews, 249 validation studies: ~11 % of devices validated on at least one measure. Composite scores (readiness, battery) do not appear in the review as validated outcomes.

Bottom line: a single-axis "battery" is a convenient metaphor without a validated physiological construct. It is defensible as a **personal relative index** (sleep minus drain relative to one's own norm), checkable on one's own check-ins. It is not defensible as an absolute "energy" scale with thresholds shared between people.

### 2.2 Load models: TRIMP, impulse–response, ACWR

- **Banister (1991)** TRIMP: duration × fraction of heart rate reserve × exponential weight (not checked, a book). **Foster C et al. (2001).** A new approach to monitoring exercise training. *J Strength Cond Res* 15:109 (abstract): session-RPE as an alternative to the heart rate method. Both methods compute load from **intensity**, not from kcal or steps.
- **Hellard P et al. (2006).** Assessing the limitations of the Banister model in monitoring training. *J Sports Sci* 24. doi:10.1080/02640410500244697 (abstract): the model describes the data (R² = 0.79 ± 0.13), but the parameters are estimated with wide intervals (time constants: 38 [17–59], 19 [6–32] days) and are strongly correlated — "interpretation is meaningless". The conclusion for us: even in elite athletes the fatigue time constants are weeks; the bank's is ~1 day.
- **ACWR.** Gabbett TJ (2016), *Br J Sports Med* 50(5):273–280 (the original work; the database had only the 2018 infographic, the abstract was not checked). Criticism:
  - Lolli L et al. (2019). Mathematical coupling causes spurious correlation within the conventional ACWR calculations. *Br J Sports Med* 53. doi:10.1136/bjsports-2017-098110 (title checked, there is no abstract).
  - Impellizzeri FM, Tenan MS, Kempton T, Novak A, Coutts AJ (2020). Acute:Chronic Workload Ratio: Conceptual Issues and Fundamental Pitfalls. *Int J Sports Physiol Perform* 15:907–913. doi:10.1123/ijspp.2019-0864 (abstract): causality is not established, the ratio is an imprecise metric.
  - Impellizzeri FM et al. (2021). What Role Do Chronic Workloads Play in the ACWR? Time to Dismiss ACWR and Its Underlying Theory. *Sports Med* 51. doi:10.1007/s40279-020-01378-6 (abstract): dividing acute load by a random or fixed denominator gives the same effects (OR 1.16–2.07 against 2.45); c-statistic 0.574 against 0.5 — no predictive value.
  - Wang C et al. (2020). Analyzing Activity and Injury: Lessons Learned from the ACWR. *Sports Med* 50. doi:10.1007/s40279-020-01280-1 (abstract): the limitations "should discourage" its use.
  - SCORING.md refers to an "Impellizzeri 2023 critique" — I found no such work; the correct years are 2020 and 2021.

### 2.3 Active kcal and steps from the wrist

- **Choe JP, Kang M (2025).** Apple watch accuracy in monitoring health metrics: a systematic review and meta-analysis. *Physiol Meas* 46. doi:10.1088/1361-6579/adca82 (abstract). 56 studies, 270 effects. EE bias +0.30 kcal/min (LoA −2.09…2.69); heart rate −0.12 bpm (LoA −11.06…10.81); steps −1.83 steps/min (LoA −9.08…5.41). MAPE for EE above 10 % in all subgroups; for heart rate in none. The pooled MAPE of 27.96 % (EE), 8.17 % (steps), 4.43 % (heart rate) are from the university press release and are not in the abstract (secondary).
- **Shcherbina A et al. (2017).** Accuracy in Wrist-Worn, Sensor-Based Measurements of Heart Rate and Energy Expenditure in a Diverse Cohort. *J Pers Med* 7(2):3. doi:10.3390/jpm7020003 (abstract): no device gave an EE error below 20 %; the error is higher in men, with higher BMI, darker skin, when walking.
- **O'Driscoll R et al. (2020).** How well do activity monitors estimate energy expenditure? *Br J Sports Med* 54(6):332–340 (secondary, search summary): 60 studies, 104 effects; no device works sufficiently well across all activity types.
- **Fuller D et al. (2020).** Reliability and Validity of Commercially Available Wearable Devices for Measuring Steps, Energy Expenditure, and Heart Rate: Systematic Review. *JMIR mHealth uHealth* 8(9):e18694. doi:10.2196/18694 (I read the beginning of the full text): Apple overestimated EE in 58 % of laboratory comparisons; no brand fell within ±3 % more often than 13 % of the time; in free living, only 18 % of EE comparisons were within ±10 %; for steps Apple and Garmin are the most valid. There were no free-living Apple data.
- **Germini F et al. (2022).** Accuracy and Acceptability of Wrist-Wearable Activity-Tracking Devices. *J Med Internet Res* 24. doi:10.2196/30791 (abstract): MAPE for EE > 30 % for all brands.
- **Doherty 2024** (see above): steps are more often underestimated (MAPE from −9 to 12 %), EE −3 % on average with a spread from −21 to +15 %.
- **Steps as load.** Paluch AE et al. (2022). Daily steps and all-cause mortality: a meta-analysis of 15 international cohorts. *Lancet Public Health* 7. doi:10.1016/S2468-2667(21)00302-9 (abstract): steps are a valid measure of activity **volume** for health outcomes. For acute load, steps are blind to intensity and to non-step activities (cycling, strength, swimming).

Consequence: a systematic personal kcal error is absorbed by personal normalisation, a random daily one is not. With a MAPE of ~28 % and a drain of 40 points, a day's error is ≈ ±11 points of drain, which is comparable with the width of the verdict bands (`recovery 41` → `push 55`).

### 2.4 HRV thresholds for the verdict

- **Vesterinen V et al. (2016).** Individual Endurance Training Prescription with Heart Rate Variability. *Med Sci Sports Exerc* 48(7):1347–1354. doi:10.1249/MSS.0000000000000910 (abstract): a hard session was prescribed if HRV was "within the individually determined smallest worthwhile change". According to the article text (not re-checked against the full text): the 7-day rolling mean of morning RMSSD is compared with a corridor of mean ± 0.5 SD over 4 weeks. The abstract has no "−1.0 SD → rest" rule.
- **Plews DJ et al. (2013).** Training adaptation and heart rate variability in elite endurance athletes: opening the door to effective monitoring. *Sports Med* 43. doi:10.1007/s40279-013-0071-8 (abstract): proposes "appropriate averaging methods"; in elite athletes both a rise and a fall of HRV can be linked with maladaptation.
- **Buchheit M (2014).** Monitoring training status with HR measures: do all roads lead to Rome? *Front Physiol* 5:73. doi:10.3389/fphys.2014.00073 (abstract): changes are interpreted taking into account measurement error and the smallest worthwhile change.
- **Düking P et al. (2021).** Monitoring and adapting endurance training on the basis of HRV monitored by wearable technologies: A systematic review with meta-analysis. *J Sci Med Sport* 24. doi:10.1016/j.jsams.2021.04.012 (abstract): 8 studies, 198 people; effect on submaximal measures g = 0.296; on performance g = 0.079 (not significant), on VO₂peak g = 0.171 (not significant). **This is the work that SCORING.md [39] attributes to Sports Med Open 2023; the DOI given there, 10.1186/s40798-023-00614-3, belongs to Symons et al. 2023, "Impact of Overtraining on Cognitive Function in Endurance Athletes".**
- **Manresa-Rocamora A et al. (2021).** HRV-Guided Training for Enhancing Cardiac-Vagal Modulation, Aerobic Fitness, and Endurance Performance. *Int J Environ Res Public Health* 18:10299. doi:10.3390/ijerph181910299 (abstract): superiority only for vagal indices (SMD 0.50); for VO₂max and performance, small non-significant effects (SMD 0.20); the way to set the baseline (fixed or rolling) "requires study".

What has changed relative to the docs: the 2021 meta-analyses show a small, mostly non-significant effect of HRV-guided training on performance; ±0.5 SD is a practical convention for a 7-day mean, not a validated threshold for one night. All the studies use morning RMSSD in people who train; Apple Watch gives sporadic SDNN (details are in the HRV domain).

### 2.5 Sleep as Recovery

- **Robbins R et al. (2024).** Accuracy of Three Commercial Wearable Devices for Sleep Tracking in Healthy Adults. *Sensors* 24(20):6532. doi:10.3390/s24206532 (abstract): Apple Watch S8 against PSG — underestimates awake time by 7 min and deep sleep by 43 min, overestimates light sleep by 45 min; sensitivity by stage 50.5–86.1 %.
- **Miller DJ, Sargent C, Roach GD (2022).** A Validation of Six Wearable Devices for Estimating Sleep, Heart Rate and HRV in Healthy Adults. *Sensors* 22(16):6317. doi:10.3390/s22166317 (abstract): Apple Watch S6 — sleep/wake 88 % (κ = 0.30), by stage 53 % (κ = 0.20).
- Watson NF et al. (2015), *Sleep* 38(6) — AASM/SRS consensus: ≥ 7 h (a reference from SCORING.md, I did not re-check it).

Consequence: duration and (with a caveat) efficiency are usable; stage shares are not. I did not look for RingConn stage validations (the sleep domain).

---

## 3. Verdict for each formula

### 1. Asymptotic recovery — **unjustified** (the mathematics is correct)
There is no physiological source; the reference to Body Battery is an analogy of form, and Firstbeat has a different input (continuous HRV). Properties: fixed point `b* = 100 − D/sq`; daily contraction `1 − sq`. With `sq = 0.8` the memory is ≈ 0.6 days, so the thesis "a multi-day deficit accumulates" is only weakly true: the example from the doc (73 the morning after a bad night) is one step, after which the trace disappears.
Proposal: do not change the form, but (a) stop describing the bank as a model of multi-day debt; (b) if debt is needed, add a separate slow term, for example an EWMA of drain with τ ≈ 7 days, subtracted from capacity with a small weight. Risk of (b): yet another uncalibrated parameter; do it only after the check of §4.1.

### 2. `duration_factor`, 8 h — **unjustified**
A fixed 8 h penalises anyone whose norm is 7–7.5 h (7 h → 0.875 every night), although the consensus is "≥ 7 h", and the app already has a personal sleep need (median of ≥ 7 final nights). Proposal: `min(1, sleep_total / personal_need)`, where `personal_need` is limited to [7, 9] h. Effect: `sq` and the bank equilibrium of short sleepers rise by 5–10 points. Risk: if the "norm" is itself chronic sleep deprivation, the penalty disappears — hence the lower bound of 7 h.

### 3. `efficiency_factor` and the structural zero of awake — **supported**
A standard definition. Caveat: Apple Watch underestimates awake time (−7 min, Robbins 2024; sleep/wake κ 0.30, Miller 2022), so the factor is close to 1 and distinguishes nights poorly. The 2 % rule is reasonable.

### 4. `structure_factor` — **unjustified**
The 15 %/20 % thresholds have no source; with deep sleep underestimated by ~43 min, a night with a true 19 % deep reads as ~9 % and gets a penalty of 0.06 just because of the device. Stage agreement κ = 0.20. A change of source (Watch ↔ RingConn) changes `sq` without a change in sleep.
Proposal: remove the factor (=1.0), or penalise only a deviation below the **personal p10 for the same source** with a penalty ceiling of 0.1. Effect: `sq` rises by 0–0.15, the bank by a few points, cross-source jumps disappear. Risk: loss of sensitivity to really fragmented nights — efficiency partly carries it.

### 5. Drain `α·kcal`, α = 0.08 — **unjustified**
- Calibration n = 1, 31 days. On the same profile grid search preferred α = 0.04 (the boundary), which the docs themselves read as a sign of a wrong specification.
- Absolute kcal depend on body mass and the device's algorithm. `b* = 100 − 0.08·kcal/sq`: with `sq = 0.75` the bank is pinned to zero at ≥ ~940 kcal/day. Then `display_bank = 0`, the percentiles degenerate (`p20 = p50 = 0`), and `display_bank ≤ trunc(p20)` gives `rest` every day.
- The load literature (TRIMP, sRPE) weights intensity; 400 kcal of walking and 400 kcal of intervals are equal here.
Proposal (one constant): normalise to the personal norm, `drain = 40 · kcal / median_56d(kcal)` (equivalent to `alpha_factor = 500 / median_kcal`, clamp [0.4, 2.0]); 40 is the drain of an "ordinary" day at the current α and 500 kcal. Effect: all profiles have an equilibrium ≈ 45–50, pinning to zero disappears. Risk: a rise in habitual activity gradually stops "costing" energy (this agrees with adaptation but changes the meaning); a stub is needed for the first 56 days.
Alternative second step: compute drain from heart rate (minutes × fraction of heart rate reserve) rather than from kcal — Apple Watch heart rate is accurate (MAPE < 10 %), kcal is not.

### 6. `β·sustained_hr_load` — **unjustified**, rightly disabled
β = 0.8 and the threshold 0.5 are placeholders; the signal itself mixes physical, postural and emotional components (details are in the stress domain). Risk of double counting: raised heart rate while walking is already paid for in kcal. Leave disabled until the check of §4.

### 7. Bootstrap, seed, clamp — **supported**
The mapping `b → (1 − sq)·b + 100·sq − D` is a contraction when `sq > 0`; over 14 steps with `sq ≥ 0.5` the contribution of the seed is < 0.01 point. Caveats: in a series of `sq = 0` (neither data nor fallback) there is no contraction — this case is covered by `stale`; the clamp makes the mapping non-expansive, convergence is preserved. The floor of −50 is arbitrary but does not surface.

### 8. Imputation — **supported**
Imputed values do not enter the windows of following days (the raw `sq`/`drain` are used), are excluded from band calibration and are marked with a flag. The mean compresses variance — acceptable for gaps. Discrepancy: the doc promises an "all-time median", the code takes a median within 21 days (`energy_bank_v3.sql:46,49`). Check separately: if in the morning the day's row already exists but `calories` is still NULL, the day's `drain` is imputed with the **full** daily mean (`coalesce(d.drain, h.drain_fallback, 0)`), and the morning bank is understated by ~40 points; by the code this is possible, I did not check it on data.

### 9. States fresh/estimated/stale — **unjustified** (low priority)
The thresholds 2/5/7 are engineering ones. The code counts gaps over 14 days of iteration, the doc describes "≤1 in 7 days" — the wordings disagree. I see no harm.

### 10. Display bands 70/40/20 — **unjustified**
No source; not consistent either with the verdict defaults (15/41/55) or with the personal percentiles: one number gets two different sets of labels. With an evening bank equilibrium of ~45–50 the band `good` is almost unreachable after noon.
Proposal: one set of bands — personal percentiles of the same time phase (see item 11); until history accumulates, the verdict defaults.

### 11. Percentile calibration of bands — **error**
1. **Incomparable samples.** The distribution is the last snapshot of the day (evening), the compared value is the current bank. On the validation profile, evening: p10 = 17, median 45, p90 = 53; morning capacity ~85–95. In the morning `bank ≥ p80` almost always, in the evening `bank ≤ p50` on half of the days.
2. **The frequency is set by the percentile.** `recovery = p50` → ≥ 50 % of evenings below the threshold by definition. A percentile cannot answer the question "is today bad", only "is it below usual".
3. **No protection against degeneration** in the mature modes: the order check `rest ≤ recovery < push` exists only in provisional (`energy_calibrated_bands_v1.sql:18`). With a distribution pinned to 0 or a narrow one, `p20 = p50`.
4. Autocorrelation and season change over 180 days are not accounted for; n ≥ 30 days gives an SE of the p20 percentile of about ±5–7 bank points (with SD ≈ 13).
Proposal: (a) calibrate on **morning capacity** (`incoming + restore`, the value after sleep and before drain — it is already in the trace: `before_clamp + effective_drain`) and give the verdict for the day on it, once; show the remainder during the day as progress, not as a basis for the verdict; (b) thresholds p10/p30/p70 instead of p20/p50/p80, so that an "ordinary" day is `moderate`; (c) require `push − rest ≥ 10`, otherwise the defaults. Effect: the verdict stops drifting during the day; the share of `active_recovery` by the bank falls from ~50 % to ~30 %. Risk: the meaning of the verdict changes, an entry in `CALCULATION_UPDATES.md` is needed.

### 12. HRV gates of the verdict — **error** (misapplication of the source)
The sources apply ±0.5 SD to a 7-day mean. Here `hrv_z` is one night against the baseline. Under normality P(z ≤ −0.5) = 31 %, P(z ≤ −1) = 16 %, P(z ≥ 0.5) = 31 %. With an independent bank on the evening scale: `rest` ≈ 33 %, `rest`+`active_recovery` ≈ 65 %, `push_hard` ≈ 6 %. The rule "−1 SD → rest per Vesterinen" is not confirmed in the abstract. The meta-analyses (Düking 2021, Manresa-Rocamora 2021) give a small non-significant effect on performance.
Proposal: `hrv_z7 = (mean_7d(ln HRV) − mean_28–60d) / SD_baseline`; keep the thresholds (−1 / −0.5 / +0.5) but for the 7-day mean; use the one-day value only as confirmation when |z| ≥ 1.5. Effect: the share of days with an HRV trigger falls about threefold (SD of a 7-day mean ≈ SD/√7 under independence, really less because of autocorrelation — so compute z relative to the SD of **7-day means**). Risk: a lag of 2–3 days on an acute event — the illness flags and recovery_debt cover it.

### 13. Overrides by flags and illness caps — **supported**
The order is conservative, illness does not go into drain (no double counting). The content of the flags is in the stress and illness domains.

### 14. Legacy strain — **error**
1. Saturation: an ordinary day (ratio 1.0) → 100; everything above is indistinguishable (acknowledged in SCORING.md).
2. An incomplete day in the numerator against full days in the denominator: in the morning strain ≈ 0, in the evening ≈ 100 regardless of load.
3. Steps and kcal are collinear (one movement is counted twice), non-step activities are undervalued.
4. The denominator is a mean over days `> 0` only (`briefing.go:509`): days without the watch drop out, the norm is overstated.
5. The label `acwr_spike` at `strain ≥ 80` is ≥ 80 % of an ordinary day, not a spike.
The formula is a fallback for new profiles; proposal: do not fix it, but shorten its lifetime (v2 is available after 7 days of iteration) and remove the `acwr_spike` label from the texts.

### 15. Legacy stress z — **error**
Availability requires `cardinality ≥ 9`, the baseline is `[8:]`, that is, there may be 2 points; population SD (`/n`). With n = 2–5 z is unstable and overstated (SD understated by √(n/(n−1)) and noisy itself). Proposal: at least 14 baseline points, sample SD or MAD×1.4826, log transform of HRV. Risk: the legacy score appears later for new profiles — this is acceptable.

### 16. Legacy multiplier `1 + 0.5·stress/100` — **unjustified**
McEwen describes allostatic load as cumulative wear over months and years; neither the multiplier, nor 0.5, nor applicability to daily drain follows from it.

### 17. Legacy thresholds 25/45/60, 50, 80 — **unjustified**
Without a source. Given item 14, `current = readiness − strain` in the evening is almost always ≤ 25 → `rest`.

### 18. `activity_vs_usual_v1` — **unjustified** (possibly an error)
- A 30-day mean for right-skewed daily steps overstates the "usual" relative to a typical day; the median is more stable.
- "Current" is the last day with data; if that is today, an incomplete day is compared with full ones, and the percentage is understated until evening. I did not check whether the calling code excludes today.
- The day of the week is not accounted for; non-wear days (low values) enter the baseline.
Proposal: 28-day median; for today, compare with the median accumulated by the same hour, or mark it "as of this hour"; minimum 14 days instead of 8. Effect: fewer false "50 % of usual" during the day. Risk: an hourly baseline is needed.

### 19. Step source priority — **supported**
Watch-first matches the accuracy data (Apple is among the most valid for steps; Fuller 2020, Choe & Kang 2025). Caveat: one source is chosen per hour. If the watch was worn for part of the hour (for example, 50 steps) and the phone counted 900, 50 is taken. This is an underestimate, not an overestimate. Proposal to check, not change: the share of hours where iPhone > 1.5 × Watch with Watch > 0.

### 20. `illness_hr_load_v1` (load part) — **unjustified**
The logic is right: raised heart rate with ordinary activity is a prodrome candidate, with high activity it is not. The thresholds 1.25 and 2.0 have no source. A weak spot: daily steps and kcal do not see an hour-long workout on a sedentary day (cycling, strength: steps are low, kcal may not exceed 1.25×) → context `normal` wrongly. The denominator is the same mean over days `> 0`.
Proposal: context `high` also when there is a workout record or exercise minutes above the personal p75 on the load day; make the threshold a percentile one (personal p80 of steps/kcal) instead of 1.25 × mean.

### 21. Plan v2.5 (auto-tuning α by next-morning HRV) — **error** (in the document, the code is not implemented)
- "r ≥ 0.3 is statistically significant at n = 30" is wrong: the two-sided critical r at df = 28 is 0.361 (one-sided 0.306); the 95 % CI for r = 0.3 ≈ [−0.07; 0.60].
- "With one parameter and 30 observations overfitting is mathematically impossible" is wrong: choosing α by the maximum r on the same sample inflates r; autocorrelation of both series reduces the effective n.
- The target signal (sporadic SDNN of one night) is noisy; the authors themselves observed r = +0.017 and a boundary solution.
Proposal: personal normalisation of drain (item 5) instead of fitting by HRV; if fitting is still needed, separate the fitting and validation windows (for example, 60 days of training, the next 30 for validation), use rank correlation and block bootstrap for the CI.

### 22. ACWR as a basis — **outdated**
The ratio of acute to chronic load has no established causal link with injury, produces artifacts (Lolli 2019), and the denominator carries no information (Impellizzeri 2021). Remove from SCORING.md the reference to the "sweet spot 0.8–1.3" and the `acwr_spike` label; describe the comparison with the personal norm as "percent of usual", without ACWR.

---

## 4. What to check on our own data

All checks are retrospective on five profiles; the outcome is the check-in (well-being/energy), wake feedback, illness marks. Compare not means but predictive power within a person.

1. **Bank memory (item 1).** For each profile: the partial rank correlation of the morning check-in with the `sq` of the last night, then the increment from `bank_eod[d−1]`. If the increment ≈ 0, the bank is "sleep score minus the day's drain" and a slow term is not needed; if significant, test EWMA τ = 3/7/14.
2. **Time-of-day phase (item 11).** By `energy_snapshots`: the distribution of `display_bank` by hour of day and the share of each verdict by hour. Expectation: a sharp rise of `rest`/`active_recovery` toward evening. Then compare the AUC of "a bad day by check-in" for (a) the current verdict at report time and (b) the verdict by morning capacity.
3. **Base rates (items 11–12).** The actual share of each verdict by profile over 90 days against the shares of "bad" days by check-in. If `rest`+`active_recovery` > 50 % with 10–20 % bad days, the thresholds are too high.
4. **HRV 1 night against the 7-day mean (item 12).** For both variants: sensitivity and specificity relative to a bad check-in and to the day a marked illness starts (window −2…0), number of firings per month.
5. **Drain normalisation (item 5).** Recompute the bank with `drain = 40·kcal/median_56d`. Compare: share of days with `display_bank = 0`, width of p20–p80, correlation of `bank_eod` with the evening check-in. Criterion: no worse in sedentary profiles, better in active ones.
6. **`structure_factor` and sleep norm (items 2, 4).** Three variants of `sq`: current; without structure; without structure with a personal norm. Rank correlation with wake feedback by profile. Separately: the difference in `sq` between nights with Watch and with RingConn at similar duration.
7. **Morning imputation (item 8).** Find snapshots with the `imputed_activity` flag on a day where kcal appeared later; measure the bank jump.
8. **Steps (item 19).** Share of hours with iPhone > 1.5 × Watch > 0 and the total loss of steps per day.
9. **Illness context (item 20).** Among `strong_normal` days: the share with a workout record. A high share means false prodromes.
10. **`activity_vs_usual` (item 18).** Distribution of `pct_of_usual` by hour of the request; compare with the "by this hour" variant.

Multiple comparisons: 5 profiles × ~10 checks — use as a direction, make decisions only when the sign of the effect agrees in at least 4 of 5 profiles.

---

## 5. Open questions and confidence

- **High confidence:** the incomparability of the morning bank and the evening distribution (follows from the code); the base rates of the HRV gates; the dependence of the equilibrium on absolute kcal; the wrong DOI in [39]; the critical values of r.
- **Medium:** the estimate of the harm of `structure_factor` — the validations are short (1 night, healthy adults, Series 6/8); I did not look for data on RingConn.
- **Low / not checked:** how Body Battery and WHOOP Strain work (vendor and secondary sources); Lundstrom 2023 — by a retelling; the SWC details in Vesterinen 2016 and the text of Gabbett 2016 — not from the full text; the MAPE of 27.96 % in Choe & Kang — from a press release.
- I did not check on data any claim about behaviour in real profiles; the scenario "imputation of the full drain in the morning" is derived from the SQL and needs confirmation.
- I did not check whether `activity_vs_usual_v1` is called with an incomplete current day, or where `hrv_z` comes from when a published decision is read (in the inline path — from legacy, one-day).
- An open conceptual question: whether one "energy" axis is needed. The literature (Siepe 2025) shows a weak link between wearable metrics and felt fatigue; the honest alternative is two measures ("sleep restored" and "spent today relative to usual") without subtracting one from the other.
- Daytime recovery (rest, naps) is absent from the model; Firstbeat has it. The effect on people who nap has not been assessed.
