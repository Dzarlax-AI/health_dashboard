# Scientific audit: sleep

Base: `origin/main` @ `15015d2e`. Code was not changed. Paths below are relative to `experiments/dbt_metrics/` unless stated otherwise.

## Key points (by decreasing impact)

1. **Absolute stage thresholds (deep ≥ 15%, REM ≥ 20%) are applied to Apple Watch estimates, which understate deep by 25–43 min per night** (Robbins 2024; Schyvens 2025). For a watch wearer the `structure_factor` penalty and the loss of sleep section points fire almost always and reflect the device, not sleep. A scale relative to one's own norm within a source cohort is needed.
2. **The long sleep penalty is unsupported as a daily signal.** Li 2025 is a cohort association from self-reports (I² = 92%, a significant Egger test); the AASM/SRS consensus explicitly refused to consider > 9 h harmful and called it appropriate during recovery; MR finds no causal effect. Besides, the documents (`SCORING.md`, `CLAUDE.md`: ≥ 9 h) do not match the code (≥ 9.5 h and ≥ 10 h by the 7-day mean).
3. **The SRI ≥ 75 threshold is carried over between incomparable SRI implementations.** In Cribb 2023, 75 is the 95th percentile (median 60); in Windred 2024 the median is 81 and 75 lies in the bottom 40%. The app computes SRI a third way (wearable segments). The threshold must be calibrated on its own distribution.
4. **Bedtime = typical wake-up − sleep need** ignores latency and night awakenings: `sleep_total` is time asleep, not time in bed. The advice systematically gives 20–45 min less sleep than the stated need.
5. **A "structural zero" of awake time turns into an efficiency of 1.0.** A night without a single minute awake is a recording artifact, not perfect sleep; this inflates sleep quality and Energy recovery.
6. **The sleep z in readiness uses mean and SD, and the baseline may consist of two nights** (`sleep_n ≥ 9` with 7 "fresh"). Z is not bounded, and the long sleep penalty contradicts the sign of z.
7. **`chip_recovery_sleep_v1` counts missing and unusable nights as 0 hours of sleep**: 7 nights without data = 52.5 h of "debt". The 7.5 h per night goal has no source.
8. **The source disagreement rule "> 1.4× → take MIN"** assumes that the error is always made by the overstating device. A partial recording (ring taken off, watch ran flat) gives the reverse error. No validation of RingConn against PSG was found in the literature.
9. **Source mixing is accounted for nowhere except `sleep_duration_reference_v1`**: a watch ↔ ring change shifts TST by 10–40 min and deep by 30–70 min and creates false deviations in sleep z, the sleep section and quality.
10. Confirmed: the 7 h threshold, the SRI formula (Phillips 2017) and its window, the cohort comparison baseline for duration (source + epoch + algorithm), medians with a minimum of 7 nights as "usual" (but not as "need").

The verdict "unsupported" here means: there is no source and no own check. It is not the same as "wrong".

## 1. Method registry

| # | What it computes (file:line) | Constants | Claimed source | Which claim of the source is used |
|---|---|---|---|---|
| 1 | Night duration plausibility — `macros/completed_night_duration_assessment_v1.sql:2-4` | 3…14 h inclusive → `plausible` | none | threshold without a source |
| 2 | Night finalisation and eligibility for claims — `macros/completed_night_sleep_v1.sql:9,14,18` | final at 18:00 local time of the wake-up date; `eligible` = complete + plausible + final | none | threshold without a source |
| 3 | Sleep efficiency — `macros/recovery_sleep_assessment_v1.sql:17-20` | `total/(total+awake)`; total 3.95…14 h; stages required | `SCORING.md` §Sleep Analysis (no reference) | — |
| 4 | Structural zero of awake time — same `:15,19-20`; `macros/readiness_evidence_v1.sql:37-41` | no awake row and `|staged−total|/total ≤ 0.02` → awake = 0, efficiency = 1.0 | none | threshold without a source |
| 5 | Recording class and "confidence" — `recovery_sleep_assessment_v1.sql:6-10,32-34` | stage disagreement > 25% → mismatch; confidence 0.95 / 0.55 / 0.50 / 0.35 / 0.25 / 0.20 / 0.15 / 0.05 / 0 | none | threshold without a source |
| 6 | Sleep quality: duration — `macros/semantic_sleep_quality.sql:6` | `min(1, total/8)` | `ENERGY_BANK.md` §sleep_quality (no reference) | — |
| 7 | Sleep quality: continuity — `semantic_sleep_quality.sql:7` | `total/(total+awake)` | same | — |
| 8 | Sleep quality: structure — `semantic_sleep_quality.sql:8-10` | `max(0.5; 1 − max(0; 0.15−deep%) − max(0; 0.20−REM%))` | same | threshold without a source |
| 9 | Sleep quality: total — `semantic_sleep_quality.sql:27` | product of the three factors × 100 | same | — |
| 10 | Evidence rollup for the tile — `macros/dashboard_sleep_quality.sql:9-19` | any of 4 values missing → no score; stale → provisional | none | logic, not a formula |
| 11 | Long sleep penalty in readiness — `macros/readiness_score_v1.sql:7-9` | 7-day mean ≥ 10 h → −1.0 z; ≥ 9.5 h → −0.5 z. `SCORING.md:102-117` and `CLAUDE.md:388` describe it differently: ≥ 9 / 9.5 / 10 h → ceiling 80 / 60 / 40 | Li 2025 [20] | long sleep ≥ 9 h: all-cause mortality HR 1.34 |
| 12 | Short sleep penalty in readiness — `readiness_score_v1.sql:7-8` | 7-day mean < 6 → −0.5; < 5.5 → −1; < 5 → −1.5 | Watson 2015 [8], Van Dongen 2003 [9] | ≥ 7 h; deficit accumulation at 6 h |
| 13 | Duration variability penalty — `readiness_score_v1.sql:10-11` | 7-night CV > 15% → −0.25; > 25% → −0.5 | none | threshold without a source |
| 14 | Sleep z in readiness — `readiness_score_v1.sql:20-24,31-35` | `0.6·z(today)+0.4·z(7 d)`; baseline = nights 8…30, mean and `stddev_pop`; `sleep_n ≥ 9` required; weight 0.35 | `SCORING.md` [3]–[5] (weights) | — |
| 15 | Sleep section: duration — `macros/briefing_sections.sql:71` | 3-night mean ≥ 7 → 3; ≥ 6 → 2; ≥ 5 → 1 | Watson 2015 [8] | ≥ 7 h |
| 16 | Sleep section: deep — `briefing_sections.sql:72-73` | deep/total ≥ 15% → 2; ≥ 10% → 1 | none | threshold without a source |
| 17 | Sleep section: awake time — `briefing_sections.sql:74` | 3-night mean < 0.5 h → 1 | none | threshold without a source |
| 18 | SRI — `macros/sleep_regularity_result.sql:19-44` | minute masks, adjacent calendar days only, window of 14 completed days, ≥ 7 days and ≥ 6 pairs; `200·(1−mismatch/(pairs·1440))−100` | Phillips 2017 | definition of SRI |
| 19 | SRI threshold — `briefing_sections.sql:75-76` | ≥ 75 → +1; < 50 "irregular" (display only) | Cribb 2023 [33]; Huang 2024 [10]; RIRI [34] | SRI 41 → HR 1.53; SRI 75 → HR 0.90 |
| 20 | Regularity fallback — `briefing_sections.sql:77` | ≥ 7 nights and duration SD ≤ 0.5 h → +1 | none | threshold without a source |
| 21 | Sleep section status — `briefing_sections.sql:83-84` | good: points ≥ 5 and mean ≥ 6 h; fair: points ≥ 3 **or** mean ≥ 5 h | `SCORING.md:262-266` (points only) | — |
| 22 | Headline "sleep_debt" — `macros/headline_v1.sql:61,132`; fragmentation `:66` | one night < 6.5 h; awake > 0.5 h; readiness ceiling 65 | Watson 2015 [8], Li 2025 [20] | "below 7 h but above the worst zone" |
| 23 | "Poor sleep quality" for readiness — `macros/readiness_evidence_v1.sql:56-58` | "quality" = share of deep, % | none | threshold without a source (and the flag almost never fires — R5 of the plan) |
| 24 | Sleep need — `macros/insight_sleep_need_v1.sql:4-6,24-28` | goal, otherwise median of ≥ 7 `available`+`final` nights over D−30…D−1 of the same cohort | none | threshold without a source |
| 25 | Bedtime — `internal/insight/present.go:91-92` | `typical wake-up − need_h·60` | none | — |
| 26 | Typical wake-up — `macros/insight_typical_wake_v1.sql:7-9,19` | upper median of ≥ 7 values over 14 days | none | threshold without a source |
| 27 | Duration comparison baseline — `macros/sleep_duration_reference_v1.sql:18,27-35` | **mean** of ≥ 7 nights over 30 days; same source, epoch, algorithm; final + eligible only | none | threshold without a source |
| 28 | Comparison fields — `macros/sleep_duration_comparison_fields.sql:6-27` | rounding to a minute; delta = night − baseline | none | logic |
| 29 | "Short sleep over 3 nights" — `models/metric_presentation.yml:193`; "3 of 4 nights" — `internal/health/completed_night_sleep.go:138-192` | 3 nights, sum ≥ 120 min, ≥ 2 short; or ≥ 3 of 4 nights ≤ median − 0.5 h, median over ≥ 60 nights in 90 days | none | threshold without a source |
| 30 | Sleep balance — `macros/sleep_balance_period_v1.sql:4-7,37`; `sleep_balance_window_v1.sql:13` | 14 noon-to-noon periods; `Σ(total − goal)`; only with full coverage | none | — |
| 31 | Sleep goal bounds — `internal/health/sleep_duration_balance.go:38` | 3…14 h | none | threshold without a source |
| 32 | Weekly "debt" for the chip — `macros/chip_recovery_sleep_v1.sql:2,11` | `52.5 − Σ eligible_hours` over 7 days (7.5 h/night) | none | threshold without a source |
| 33 | Night architecture — `macros/sleep_architecture_days.sql:6,37,40-51` | window −6 h…+12 h from midnight; break > 30 min = "gap"; fragmentation = (awake episodes + gaps) / h of sleep | none | threshold without a source |
| 34 | Architecture windows — `macros/sleep_architecture_windows.sql:3,17-22` | means over 7 and 14 days; `high` only with all days | none | — |
| 35 | Source priority — `macros/legacy_sleep_selection_v1.sql:11-19`; `sleep_architecture_days.sql:12-15`; `sleep_regularity_result.sql:7-8` | user preference (> 1 h) > Apple Watch/Ultra > RingConn > more hours | `CLAUDE.md` §Sleep Source Cross-Validation | — |
| 36 | Source disagreement — `legacy_sleep_selection_v1.sql:12-18`; `internal/storage/aggregation_policy.go:25-26` | with ≥ 2 sources, MIN > 1.0 h and MAX > 1.4·MIN → MIN is taken | same (the RingConn stub incident) | threshold without a source |
| 37 | Wake-up candidate — `macros/wake_candidate_result_v1.sql:13,35,40-44` | sleep end 03:00…15:00 local; signal: end of stages > end of `sleep_total` > midnight summary | none | threshold without a source |
| 38 | Wake-up confirmation — `macros/wake_confirmation_result_v1.sql:10-20`; `internal/storage/wake_detection.go:26-33` | 30 min age; 20 min of ingest silence; ≥ 100 steps; 60 / 90 min timeouts; "early" = > 120 min earlier than typical | none | threshold without a source |
| 39 | Main night selection — `internal/sleepstudy/history.go:9-11,79-92`; `internal/storage/sleep_episode_study.go:21`; `models/native_sleep_interval_v1.sql:30,47` | 28 days of history, ≥ 7; wake-up ± 3 h from the medoid; `MinAsleep` = half of typical duration; bridge ≤ 30 min; winner margin > 60 s | none ("research parameters") | threshold without a source |
| 40 | Weekly sleep panel — `macros/weekly_sleep_analysis.sql:11-26`; `SCORING.md:852` | means over nights with data; efficiency of the last night, "green" at ≥ 85% | none | threshold without a source |
| 41 | Night composition — `macros/sleep_night_composition_v1.sql:22,40-46` | tolerance 0.08 h; "in bed" = sleep + awake | none | display logic |
| 42 | Sleep tile — `macros/sleep_tile_v1.sql:6-12` | score, otherwise duration of the last night with its date | the owner's rule | display logic |

## 2. What the literature says

The mark "checked" means: I read the abstract or text in this session. "Not checked" — the source is known but the text could not be opened.

### 2.1 Recommended duration

- **Watson NF, Badr MS, Belenky G, et al. (2015).** Recommended Amount of Sleep for a Healthy Adult: A Joint Consensus Statement of the AASM and SRS. *Sleep* 38(6):843–844; methodology — PMC4513271. Checked. The recommendation is a lower threshold of 7 h, there is no upper bound. The panel "could not reach consensus that longer sleep is physiologically harmful", considered the link of long sleep with mortality more likely a consequence of hidden illness, and noted the benefit of long sleep for the young and those recovering from lack of sleep.
- **Hirshkowitz M, Whiton K, Albert SM, et al. (2015).** National Sleep Foundation's sleep time duration recommendations: methodology and results summary. *Sleep Health* 1(1):40–43. Checked from the abstract in search results: 7–9 h for ages 18–64, 7–8 h for 65+; "may be appropriate" 6 and 10 h (65+: 5–6 and 9 h).
- **Van Dongen HPA, Maislin G, Mullington JM, Dinges DF (2003).** The cumulative cost of additional wakefulness. *Sleep* 26(2):117–126. Not re-read. Only the general conclusion is used: the deficit at 6 h in bed accumulates over 14 days.

The consensus has not changed: the 7 h threshold is current. Both recommendations speak of habitual sleep, not of a single night.

### 2.2 U-shaped link with mortality

- **Li M, et al. (2025).** Imbalanced sleep increases mortality risk by 14–34%: a meta-analysis. *GeroScience* 47(3):4545–4566. doi:10.1007/s11357-025-01592-y. Checked (PMC12181477). 79 cohorts; short sleep HR 1.14 (1.10–1.18), long HR 1.34 (1.26–1.42), reference 7–8 h. But: category definitions vary (long sleep ≥ 8–9 h in the methods), I² for long sleep 92%, the Egger test is significant, most studies use self-report, the authors themselves write that "long sleep may be associated with underlying diseases" and that residual confounding is possible.
- **Wu Y, Zhang CY, Liu X, et al. (2024).** Shared genetic architecture and causal relationship between sleep behaviors and lifespan. *Transl Psychiatry* 14:108. Checked. MR: short sleep causally shortens life (β = −0.60 years), for long sleep no effect was found (β = 0.24; p = 0.54; only 5 instruments).
- **Windred DP, Burns AC, Lane JM, et al. (2024).** Sleep regularity is a stronger predictor of mortality risk than sleep duration. *Sleep* 47(1):zsad253. Checked (PMC10782501). By accelerometer (n ≈ 61 thousand) the risk across duration quintiles falls monotonically and reaches a plateau (0.82 / 0.83 / 0.76 / 0.76 against the shortest), there is no rise in the top quintile.

Conclusion: the link of long sleep with mortality is an epidemiological marker of ill health at the level of a population and a habit of many years. It does not say that a week of 9.5 h sleep in a specific person lowers readiness tomorrow. With objective sleep measurement the U shape is weaker.

### 2.3 Accuracy of stages and duration in wearables

- **Robbins R, Weaver MD, Sullivan JP, et al. (2024).** Accuracy of Three Commercial Wearable Devices for Sleep Tracking in Healthy Adults. *Sensors* 24(20):6532. Checked. One night of PSG, 35 healthy people. Apple Watch S8 (n = 29): TST +8 min, WASO −10 min, light +45 min, deep −43 min, REM +6 min; sensitivity to deep 50.5%; κ (4 stages) 0.60. Oura Gen3: no significant biases, κ 0.65.
- **Schyvens A-M, Peters B, Van Oost NC, et al. (2025).** A performance validation of six commercial wrist-worn wearable sleep-tracking devices for sleep stage scoring compared to polysomnography. *SLEEP Advances* 6(2):zpaf021. Checked. Apple Watch S8 (n = 20, some with suspected apnoea): TST +19.6 min, WASO −21.2 min, efficiency +4.4 pp, light +58.8 min, deep −25.2 min, REM −13.4 min; κ 0.53. Other bands err in the opposite direction (Whoop deep +31 min, Garmin +44 min).
- **Apple (2025).** Estimating Sleep Stages from Apple Watch (white paper, October 2025). Only from a search result fragment: sleep/wake sensitivity 97.8%, specificity 76%, mean κ 0.63, the main errors are between Core and Deep. The PDF could not be opened.
- **Chinoy ED, Cuellar JA, Huwa KE, et al. (2021).** Performance of seven consumer sleep-tracking devices compared with polysomnography. *Sleep* 44(5):zsaa291. Only the conclusions from search results: sleep/wake at the level of actigraphy, stages "inconsistent".
- **RingConn**: no independent validation against PSG was found (a search gave only the vendor's blog). For rings there is data on Oura, which cannot be transferred to RingConn.
- **Boulos MI, Jairam T, Kendzerska T, et al. (2019).** Normal polysomnography parameters in healthy adults: a systematic review and meta-analysis. *Lancet Respir Med* 7(6):533–543. Partly checked (abstract): per decade of age sleep efficiency −2.1 pp, WASO +9.7 min, TST −10.1 min; the shares of N3 and REM do not change significantly with age. Absolute norms (N3 and REM of the order of 20%) were not checked in this session.
- **Ohayon M, Wickwire EM, Hirshkowitz M, et al. (2017).** National Sleep Foundation's sleep quality recommendations: first report. *Sleep Health* 3(1):6–19. Checked from the press summary: good quality is efficiency ≥ 85%, sleep onset ≤ 30 min, no more than one awakening > 5 min, WASO ≤ 20 min. From the abstract, the panel agreed on efficiency and WASO as indicators for all ages; there was less agreement on stages and naps (the full text could not be read).

Conclusions for calculations:
- Sleep/wake and TST on Apple Watch are reliable (bias +8…+20 min). WASO is understated by 10–21 min, so `total/(total+awake)` is overstated by 2–4 pp.
- The share of deep on Apple Watch is understated by about 6–10 pp of a 7 h night. The sign of the bias depends on the device. An absolute stage threshold does not transfer between devices.
- All validations are one night in a laboratory, healthy people. The error of a single night is noticeably wider than the mean bias.
- Sleep efficiency in the clinic = TST / time in bed, including latency. The app computes sleep maintenance efficiency (without latency). The 85% threshold refers to the first quantity.

### 2.4 Regularity

- **Phillips AJK, Clerx WM, O'Brien CS, et al. (2017).** Irregular sleep/wake patterns are associated with poorer academic performance and delayed circadian and sleep/wake timing. *Sci Rep* 7:3216. Checked. SRI = probability that the sleep/wake state matches at points 24 h apart, scale up to 100; diaries, 1–4 weeks; mean 73 ± 11, regular 84, irregular 52.
- **Cribb L, Sha R, Yiallourou S, et al. (2023).** Sleep regularity and mortality: a prospective analysis in the UK Biobank. *eLife* 12:RP88359. Checked. n = 88 975, median SRI 60; HR 1.53 (1.41–1.66) at SRI 41 (5th percentile) and 0.90 (0.81–1.00) at SRI 75 (95th percentile) relative to the median.
- **Windred 2024** (see above): the same UK Biobank, a different algorithm (GGIR + sleepreg), median SRI 81 (IQR 73.8–86.3), bottom quintile < 71.6; upper quintiles against the bottom — HR 0.80 / 0.75 / 0.72 / 0.70.
- **RIRI statement** (*Sleep*, 2025; comparison of sleepreg and GGIR on > 70 thousand people). Checked from the abstract in search results: SRI values of the two packages differ noticeably both in absolute value and in rank. The identifier `zsaf299` from `SCORING.md` could not be confirmed.
- **Fischer D, Klerman EB, Phillips AJK (2021).** Measuring sleep regularity: theoretical properties and practical usage of existing metrics. *Sleep* 44(10):zsab103. Checked. SRI is the only metric without bias from recording length; SD and IS overstate regularity at ≤ 7 days; SD does not see naps and awakenings; SRI falls by up to 10% of the scale from naps and up to 16% from awakenings.
- **Huang T, Mariani S, Redline S (2020).** Sleep Irregularity and Risk of Cardiovascular Events: MESA. *JACC* 75(9):991–999. Checked (PMC7237955). 7 days of actigraphy, n = 1 992, age ≈ 69. SD of duration: 61–90 min HR 1.09 (n.s.), 91–120 min 1.59 (n.s.), > 120 min 2.14 (1.24–3.68) against ≤ 60 min; per hour of SD HR 1.39.
- **Sletten TL, Weaver MD, Foster RG, et al. (2023).** The importance of sleep regularity: a consensus statement of the NSF sleep timing and variability panel. *Sleep Health* 9(6):801–820. From the abstract: regularity matters; with lack of sleep on weekdays, catch-up sleep at weekends can be useful.
- Weekend catch-up sleep by accelerometer in UK Biobank (*Sleep*, 2024, n = 73 513; from search results): not linked to mortality and CVD (≥ 2 h: HR 1.17; 0.97–1.41).

An error in `SCORING.md`: reference [10] "Huang T et al. (2024), *Sleep Health*… HR 0.97 vs 0.99" leads to PMC10782501, which is Windred et al., *Sleep* 2024. The numbers 0.97 and 0.99 are not in the article.

### 2.5 Sleep need and "debt"

- **Kitamura S, Katayose Y, Nakazaki K, et al. (2016).** Estimating individual optimal sleep duration and potential sleep debt. *Sci Rep* 6:35812. Checked. 15 young men, 9 nights of 12 h in bed: habitual sleep 7.37 h, optimal 8.41 h (range 7.29–9.26); in 13 of 15 habitual sleep was less than optimal; paying off ≈ 1 h of hidden debt took 4 nights.
- **Lau T, Ong JL, Ng BKL, et al. (2022).** Minimum number of nights for reliable estimation of habitual sleep using a consumer sleep tracker. *Sleep Advances* 3(1):zpac026. Checked. Fitbit, 1 041 people. Mean TST over a month: 5 nights for ICC ≥ 0.6 and 10 for ≥ 0.8. TST variability over a month: 11 and 18 nights; over a week: 5 and 6. Wake-up time over a week: 2–4 nights. The authors advise 3–7 weekday and 3–5 weekend nights.

Conclusions: habitual duration is not need (usually ≈ 1 h lower). Paying off debt is not linear "hour for hour". Seven nights of 30 is a lower bound for the mean and too few for variability.

### 2.6 What the literature does not cover

Wake-up detection thresholds (ingest silence, steps), choosing the main night from episodes, the source disagreement rule, "recording confidence" are engineering rules. They can only be checked against the user's own marks.

## 3. Verdicts

Numbers are from the registry.

### Errors

- **#4 Structural zero → efficiency 1.0 — error.** In healthy adults WASO is measured in tens of minutes and grows by ≈ 10 min per decade (Boulos 2019). Zero awake time means "the device did not record", not "woke up 0 times". Right now such a night gets the best possible continuity in sleep quality, Energy recovery and +1 section point. Suggestion: on a structural zero, substitute the personal median efficiency over 30 nights of the same cohort and lower confidence to `low`; if there is no history — 0.93. Effect: −5…−8% of sleep quality on such nights. Risk: for sources that never write awake, the score becomes a constant — that is more honest than 1.0.
- **#14 Sleep z — statistical error.** (a) With `sleep_n = 9` the baseline is two nights (positions 8–9); `stddev_pop` over two points understates SD, z is inflated. (b) Mean and SD are sensitive to one 3.5 h night or to a partial recording. (c) Z is not bounded: +3 SD give +15.75 points. (d) "Today" enters both today's z and the 7-day mean. Suggestion: a minimum of 10 nights in the baseline (≥ 17 total), median and 1.4826·MAD with an SD lower limit of 0.5 h, clipping z to ±2.5. Effect: fewer jumps in the first weeks and after trips. Risk: readiness stays without the sleep component longer for new profiles.
- **#25 Bedtime — error.** `need_h` is time asleep, wake-up is the end of sleep. To sleep `need_h`, one has to lie down earlier by latency and WASO. Suggestion: `bedtime = wake-up − need_h / personal median efficiency − 15 min`, or `− need_h − median awake − 15 min`. At efficiency 0.93 and 7.5 h this is 34 + 15 min earlier. Risk: the latency correction is a constant, the device does not measure it; the text must say "go to bed", not "fall asleep".
- **#32 Weekly chip debt — error.** `coalesce(s.slept,0)` and `eligible_hours = NULL` for nights without stages, with unknown awake or shorter than 3.95 h turn a data gap into lack of sleep. A 7 h RingConn night without stages gives 7.5 h of "debt". The 7.5 h goal belongs to no one: not AASM (≥ 7), not the user's goal. Suggestion: compute `Σ(goal or usual − hours)` only over nights with known duration (including coarse), require ≥ 5 of 7, otherwise no value. Risk: the input of chip calibration changes — a new formula version is needed.
- **#23 "Sleep quality" = share of deep — semantic error** (already noted in the plan as R5). The `low_sleep_quality` flag takes 10 points and sets a ceiling of 65, but relies on the share of deep that Apple Watch understates. Either delete the branch, or feed it the total of `semantic_sleep_quality` after fixes #6–#8.

### Unsupported

- **#11 Long sleep penalty.** Reasons in §2.2. In addition: the penalty contradicts the sign of z in the same formula (sleep above the norm raises the score, then the penalty lowers it); Apple Watch overstates TST by 8–20 min; long sleep in illness is already caught by the illness channel. Current price: −0.5·0.35·15 ≈ −2.6 points and −5.3 points. Suggestion: remove the absolute penalty; if an "unusually long sleep" signal is needed, make it personal (7-day mean > personal median + 1.5 h) and give it as an observation, not as a readiness reduction. Bring the documents in line with the code in any case. Risk: minimal, the penalty is rare.
- **#13 Variability penalty.** CV 15% at 7 h = SD 63 min, 25% = 105 min — close to the MESA categories, but there only SD > 120 min is significant, the cohort is 69 years old, the outcome is CVD over 5 years. Over 7 nights SD is unreliable (Lau: 5–6 nights only for ICC 0.6–0.8; Fischer: bias at ≤ 7 days). One partial recording or a source change gives a penalty. Suggestion: compute SD over 14 nights of one cohort, threshold 90 min → −0.25, 120 min → −0.5; or replace with SRI. Effect: the penalty is rarer and more stable.
- **#6 Duration /8.** A 7 h night, which meets the recommendation, loses 12.5%. The denominator of 8 h rests neither on the consensus (≥ 7) nor on a personal norm. Suggestion: `min(1, total / need)`, where need = goal, otherwise "usual" (#24), limited to 7…9 h. Effect: for those sleeping 7–7.5 h quality and the morning Energy charge will grow by 6–12%; for those whose norm is 8.5 h they will fall. Risk: "usual" is below need (Kitamura) — the lower limit of 7 h bounds this.
- **#8, #16 Stage thresholds.** See key points, item 1. The mean share of deep on Apple Watch with a true ≈ 18–20% will come out around 8–13%, the `0.15 − deep%` penalty is active almost every night, and the section's 2 points are unreachable. RingConn has no stages at all, so profiles are not comparable. κ 0.53–0.63 means that night-to-night swings in shares are also mostly noise. Suggestion: penalise only when the share is below the personal 10th percentile over 30–60 nights of the same cohort (source, epoch, algorithm), limit the penalty to 0.1. For the section: +2 at a share ≥ the personal median, +1 at ≥ the personal 25th percentile. Risk: chronically poor structure stops being penalised — for a well-being score this is acceptable, diagnosis is not the goal.
- **#9 Product of factors.** The multiplicative form was not tested on outcomes; because of the overstated efficiency and the constant structure penalty, almost only duration tells nights apart. The form can be kept, but after fixes #4, #6, #8 check it against morning check-ins (§4).
- **#17 Awake < 0.5 h.** A threshold without a source; NSF gives ≤ 20 min for good quality. Considering that the device understates WASO by 10–21 min, a 30 min threshold by device corresponds to ≈ 40–50 min by PSG. Suggestion: the personal median as the boundary.
- **#19 SRI ≥ 75.** See key points, item 3. Suggestion: after 60 days of data, compute personal and common SRI percentiles over the five profiles; until then give the point at SRI ≥ 80 (closer to the Windred median, where the algorithm is closer to "clean" sleep intervals) and do not write "protective (HR 0.90)".
- **#21 Section status.** The code differs from the document: `fair` goes to anyone with a mean ≥ 5 h, and to anyone with < 5 h and 3 points. Three nights of 4.5 h with good "structure" = `fair`. Suggestion: `fair` requires a mean ≥ 6 h, or points ≥ 3 with a mean ≥ 5 h; otherwise `low`.
- **#22 Headline "sleep_debt" from one night < 6.5 h.** Debt is a cumulative notion (Van Dongen); one 6.4 h night with a device error of ±20 min cannot be told from 6.6 h. A readiness ceiling of 65 for this is excessive. Suggestion: the rule "2 of the last 3 nights < 6.5 h" or a personal threshold (median − 1 h).
- **#29 "Short sleep over 3 nights", "3 of 4".** Thresholds without a source. Statistics: with a personal night SD of 45–60 min, the probability that a night is ≤ median − 0.5 h is 0.25–0.31, and "≥ 3 of 4" happens with probability 5–9% per day for no reason (not accounting for autocorrelation). The seven-day pause partly damps this. Suggestion: a threshold in units of personal MAD (≤ median − 1·MAD_scaled, not less than 30 min).
- **#30 Sleep balance.** The arithmetic is correct, the noon-to-noon window rightly includes naps. But a linear sum with full credit for the surplus does not match physiology: recovery is non-linear (Kitamura), and "banking sleep in advance" is not confirmed. Suggestion: limit the surplus per night to +1.5 h (the NSF consensus allows 1–2 h of catch-up sleep), call it "balance to goal" rather than "debt".
- **#31 Goal bounds 3…14 h.** They allow a 4 h goal. Suggestion: a soft warning outside 6…10 h (NSF "may be appropriate"), hard bounds 5…11 h.
- **#33 Fragmentation.** The number of awake episodes in wearables is not validated; short awakenings are lost, specificity to wake ≈ 76%. A break > 30 min without data is more often a removed device than an awakening. Suggestion: count only awake episodes ≥ 5 min (NSF criterion), give breaks as a separate recording quality field, compare only with a personal baseline.
- **#36 Disagreement → MIN.** The usual difference between devices in TST is ≤ 40 min (≤ 10%), so the 1.4× threshold correctly catches an error of one of them. It is not supported that the larger one is wrong. Suggestion: on disagreement take the source with full coverage of the night (first–last stage cover the personal sleep window, stages present), and only on equal coverage — the priority source. The new selector `source-covered-personal-window-v2` already goes in this direction.
- **#38 Wake-up confirmation.** All thresholds are engineering ones. Remarks: 100 steps reasonably separate getting up from a night trip to the toilet, but are not tied to a time window after the candidate; a wake-up after 15:00 (shifts, flights) is not detected at all. The only check is against user marks (§4).
- **#39 Main night selection.** The parameters are called research ones in the code. A medoid of wake-up time with a circular distance is a correct robust statistic. Remark: weekdays and weekends in one window widen the tolerance; ± 3 h covers this.
- **#40 Efficiency ≥ 85% "green".** The NSF threshold refers to TST / time in bed. For `total/(total+awake)` with understated WASO almost any night is ≥ 85% (WASO 60 min at 7 h = 87.5%). Suggestion: a 90% threshold or the personal median.
- **#5 "Recording confidence".** The numbers 0.95…0.05 are ordinal labels, not probabilities. Averaging them (`mean_confidence` in #32) is incorrect. Suggestion: store the class, not a number, or call the field a rank.

### Outdated

- **Documentation of the long sleep penalty** (`SCORING.md:98-121`, `CLAUDE.md:388`, `AGENTS.md:388`): describes a 50/50 table "absolute + relative score" with a 9 h threshold that does not exist in `readiness_score_v1.sql`.
- **`SCORING.md` reference [10]**: wrong authors, journal and numbers (see §2.4).
- **#20 Fallback SD ≤ 0.5 h**: the SD of duration does not see sleep timing (Fischer 2021); over ≤ 7 nights it overstates regularity. The threshold is stricter than the MESA category (≤ 60 min). Keep only as a temporary path, require ≥ 10 nights.

### Confirmed

- **#1** (3…14 h as a sanity filter). Remark: the lower bound in #3 is 3.95 h, here 3 h, in the balance 3 h. A 3.5 h night is "plausible" for comparison but a "partial recording" for recovery. Choose one value.
- **#2** Finalisation at 18:00 local time is a correct protection against an incomplete night.
- **#3, #7** The formula `total/(total+awake)` is correct as sleep maintenance efficiency; it cannot be compared with the clinical 85%.
- **#10, #28, #34, #41, #42** — display and rollup logic, no calculation errors found. "In bed" in #41 is sleep + awake without latency; the name is misleading.
- **#12** Short sleep penalty by 7-day mean: direction and zone (< 6 h) agree with AASM and Van Dongen. The steps −0.5/−1/−1.5 have no source.
- **#15** Thresholds 7/6/5 h.
- **#18** SRI: the formula matches Phillips 2017; comparing only adjacent days and "no data ≠ awake" is the right decision (Windred requires valid pairs 24 h apart); SRI is not biased by window length (Fischer). Weak spot: a day where only a nap is recorded (the device was not worn at night) counts as observed and gives false mismatches. A day coverage threshold is needed.
- **#24** A median of ≥ 7 final nights of one cohort is a correct estimate of **usual** duration; the field `basis='usual'` honestly reflects this. It must not be called need (Kitamura). Seven nights of 30 may turn out to be weekends only; better ≥ 10 nights, or ≥ 3 weekdays and ≥ 2 weekend days.
- **#26** A median of wake-up time over ≥ 7 of 14 days is enough (Lau: 2–4 nights a week). Remarks: the upper median is taken at even n (in #24 the mean of the two central values); weekdays and weekends are mixed, with a difference > 60 min the Monday forecast is shifted.
- **#27** The cohort "source + epoch + algorithm" is the best decision in the whole domain, it directly answers the biases between devices. Remark: here it is a mean, in #24 a median — the user may see two different "usual" values. Move to the median.
- **#35** Priority of Apple Watch over RingConn: there are independent validations for the watch, none for RingConn. The "> 1 h" gate is needed.
- **#37** The 03:00–15:00 wake-up window and the signal order are reasonable.

### Cross-cutting problem: source mixing

The source cohort is applied only in #24 and #27. In #14, #15–#17, #8, #13, #29 (the "3 nights" branch) and #33 nights of different devices lie in one series. A change from watch to ring shifts TST by 10–40 min and removes stages. Suggestion: a single rule — the baseline of any comparison is taken from the cohort of the current night; on a cohort change the comparison is unavailable until the minimum number of nights is collected.

## 4. What to check on our own data

All checks are over five profiles, each separately, without pooling raw values.

1. **Sleep quality against the morning check-in.** For the current formula and the variant (#4 + #6 + #8 fixed) compute the Spearman rank correlation with the morning well-being score within a profile. The change is accepted if the correlation is higher for at least 4 of 5 profiles and not lower for any by more than 0.05. Separately: the share of nights with a structure penalty before and after, by source.
2. **Long sleep penalty.** Find the days where the penalty fired. Compare check-ins and illness marks on those days and the next 2 days with days of the same profile without the penalty. If well-being is not worse, remove the penalty.
3. **Structural zero.** Share of nights with a structural zero by source. Compare check-ins on such nights with nights where awake is recorded: if not better, an efficiency of 1.0 is not justified.
4. **Bedtime.** For days when the user went to bed within ±15 min of the advice: actual sleep against `need_h`. A shortfall of 20–45 min is expected; after the fix about zero.
5. **Sleep z.** Recompute history with median/MAD, a minimum of 10 nights and clipping. Metrics: share of days with |sleep contribution| > 10 points, readiness autocorrelation, link of the sleep contribution with check-in.
6. **SRI.** SRI distribution by profile (median, 10th and 90th percentiles); share of windows with a day that has only a nap. Choose the point threshold as a personal or common median.
7. **Source disagreement.** All nights where the 1.4× rule fired. For each: which source covered the night fully and what the wake-up mark (wake feedback) showed. Share of cases where MIN is the wrong choice.
8. **Wake-up.** By wake feedback: median and 90th percentile of the wake-up time error, share of false early confirmations by reason (`post_wake_activity`, `quiet_timeout`, `early_candidate_timeout`). Sweep the step thresholds (50 / 100 / 150) and silence (15 / 20 / 30 min).
9. **"Short sleep over 3 nights".** Firing frequency per profile per month against the expected 5–9% of days; check-in on the day after firing against ordinary days.
10. **Weekly chip debt.** Share of weeks where ≥ 1 night gave 0 hours because of the recording class; correlation of "debt" with the number of unusable nights (must be zero after the fix).
11. **Weekdays and weekends.** Difference in median wake-up and duration; if > 60 min for a profile — separate medians for #24 and #26 and a comparison of the wake-up forecast error.

## 5. Open questions and confidence

- **High confidence:** the Apple Watch stage bias and its consequences; incomparability of SRI thresholds between implementations; the bedtime error; gaps as zeros in #32; the small SD baseline in #14; the mismatch between documents and code on the long sleep penalty.
- **Medium:** the size of the correction for the structural zero (0.93 is an estimate from PSG norms, not from the owner's data); replacing `/8` with a personal norm (the personal norm itself understates need).
- **Low:** everything about RingConn — there is no validation data; the parameters of main night and wake-up selection — the literature does not help, the selector code was read selectively.
- **Not checked in this session:** the full text of NSF 2017 on stages; absolute norms of N3/REM in Boulos 2019; the Apple white paper (the PDF did not open); Van Dongen 2003; the RIRI identifier `zsaf299`; the 2024 UK Biobank catch-up sleep study (search results only).
- **Debated in the literature:** causality of long sleep (MR with 5 instruments is weak); benefit of weekend catch-up sleep (the NSF consensus "may help" against a null result by accelerometer); whether "banked sleep" exists.
- **Question for the owner:** `sleep_total` for all sources is time asleep without awake time (as stated in `SCORING.md:854-860`). If this is not so for RingConn, efficiency and comparisons with the watch are wrong in the other direction.
- The effect of time zones and daylight saving changes on SRI and typical wake-up was not examined in detail: a time zone shift legitimately lowers SRI, but the typical wake-up in the first days after a flight will be wrong.
