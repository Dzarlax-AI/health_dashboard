# Science audit: HRV, resting heart rate and readiness

Code base: `origin/main` @ `15015d2e`. Domain: HRV and RHR as Recovery markers, the readiness score (`readiness_*`), `hrv_fixed_window_baseline_v1`, the redesign chips (`chip_*`) as far as HRV/RHR goes. The sleep methodology inside readiness is not assessed — only the way sleep is mixed in.

## Key findings (in order of decreasing impact)

1. **The HRV input is not comparable with itself.** The daily value is the mean of all SDNN points over the calendar day (`local_readiness_decision.go:76`). In the morning "today" is only night points, while the baseline (days 8–30) is full-day means with daytime measurements. The morning z is systematically biased; in addition, points of any method and source go into the mean (Apple SDNN and ring RMSSD are not separated). The literature requires one standardised window (night or waking).
2. **A baseline of 2 observations.** The threshold "9 values" means 7 "recent" + 2 in the baseline; the SD over two points (`stddev_pop`) underestimates σ by ~1.8 times on average and gives z with heavy tails. The windows are positional (over non-empty values), not calendar ones: "the last 7" can stretch over three weeks.
3. **The Acute Risk label (OR) is statistically indistinguishable from noise.** A 1.5σ threshold on two channels over three days gives ≈34 % positives under the null hypothesis; in `READINESS_REDESIGN_PHASE1_FLOORS.md` the observed share is 30.4 %. The high AUC of "persistence" (0.85) is a consequence of the overlap of the t+1..t+3 windows, not of predictability.
4. **The weights and the scale have no source, and the documentation disagrees with the code.** `SCORING.md` describes a ratio model with weights 40/30/30; the code computes a z model with weights 0.40/0.25/0.35 and the scale `70 + 15·Z`. Sources [3][4][5] are manufacturer blogs and do not justify specific weights. With independent noise the score lives in 70 ± 6: "low" (<50) is almost unreachable without caps.
5. **SDNN of short spot measurements is the weakest of the available indices.** The consensus of sports physiology is ln RMSSD, at night or in the morning, as a 7-day mean. For Apple Watch the SDNN MAPE ≈ 29–31 %, while the accuracy of RR intervals and heart rate is good. There is no ln transform; mean/SD are used instead of median/MAD.
6. **Six references in `SCORING.md` are wrong** (wrong PMID, wrong authors, wrong claim): [1], [7]/[25], [18], [19], [37], [39]; [30] and [31] do not support the +5 bpm threshold.
7. **RHR is the strong side.** Direction, personal baseline and device accuracy are supported; according to Altini & Plews 2021 heart rate responds to stressors no less than HRV (in standardised units), which does not support weighting HRV at 0.40 against 0.25.
8. **Dead branch:** `low_sleep_quality` (−10 and a cap of 65) never fires — the evidence macro never emits confidence `low`.
9. **What is done right:** a personal baseline instead of population norms; exclusion of the last 7 days from the baseline; a robust `personal_baseline` (median, MAD·1.4826); in the chips, z over past days only, sample SD, source epochs, honest naive baseline models.

---

## 1. Method registry

Paths are from the repository root; macros are in `experiments/dbt_metrics/macros/`, models in `experiments/dbt_metrics/models/`.

| # | What it computes | Where | Constants | Source in the documents | Which claim of the source is used |
|---|---|---|---|---|---|
| F1 | Readiness total: `floor(clamp(70 + 15·Σ(wᵢ·zᵢ)/Σwᵢ, 0, 100) + 0,5)` | `readiness_score_v1.sql:38-43` | centre 70; multiplier 15; weights HRV 0.40 (`readiness_hrv_math_v1.sql:3`), RHR 0.25, sleep 0.35; renormalised over the available weight; no components → 70 | `SCORING.md:68-82` [3] WHOOP, [4] Altini, [5] Oura | "HRV is the main factor", "HRV ≈ 2× RHR", "RHR explains ~29 % of variance". The document gives 40/30/30 and a ratio model; the code has 0.40/0.25/0.35 and a z model. **Threshold without a source** (70, 15, the actual weights) |
| F2 | HRV component: `z_today = (today − mean(8..30)) / sd_pop(8..30)`, `z_trend = (mean(1..7) − mean(8..30)) / sd_pop`, `0,6·z_today + 0,4·z_trend` | `readiness_hrv_math_v1.sql:2-12`, `readiness_effective_eligibility_v1.sql:6-7` | 0.60/0.40; sd < 1e-9 → z = 0; units are ms of SDNN without ln | `SCORING.md:57` [18][19]; `:90` [6][7] | "7-day rolling is the consensus"; "a personal baseline is better than norms". The 0.6/0.4 mix is **without a source** |
| F3 | RHR component: the same with a minus sign | `readiness_score_v1.sql:27-30` | −0.6/−0.4 | [4][5] | a general reference to the personal baseline |
| F4 | Sleep inside readiness: z mix 0.6/0.4 + duration penalty + variability penalty | `readiness_score_v1.sql:7-11, 31-35` | mean of 7 values: <5 h −1.5; <5.5 −1; <6 −0.5; ≥10 −1; ≥9.5 −0.5. CV of 7 values: >25 % −0.5; >15 % −0.25 | `SCORING.md:100-121` [8][9][20] | AASM ≥7 h; U-shaped mortality curve (≥9 h, HR 1.34). The steps in the document (9/9.5/10 h, absolute points) do not match the code. The CV thresholds are **without a source** |
| F5 | Windows and minimum data: "recent" = positions 1–7, baseline = positions 8–30 in the array of non-empty values over 30 calendar days; the component is computed when n ≥ 9 | `readiness_effective_eligibility_v1.sql:4`, `readiness_score_v1.sql:14-17, 27, 31`, `readiness_baseline_state_v1.sql:11-14`; array collection `internal/storage/briefing.go:102-104` (`appendIfPositive`) | 7; 30; 9 (i.e. ≥2 in the baseline) | `SCORING.md:57-59` [1][2][18][19] | "7 days cover 72 h of HRV suppression", "ACWR", "9 = 7 + at least 2 baseline points" (own reasoning) |
| F6 | Daily HRV value: `avg(qty)` of all points of the day with `quality='ok'` and `qty>0`; in the morning, only the points that had arrived by the time of calculation | `internal/storage/local_readiness_decision.go:76`; `semantic_hrv_daily_v1.sql:21`; candidate selection `semantic_readiness_hrv_component_v1.sql:26-56` | no filter by method, source or time of day | none | **without a source** |
| F7 | Data sufficiency in the morning: HRV ≥4 points → `final`, 1–3 → `hrv_sparse`, no value for the day for HRV/RHR/sleep → `missing_same_day_evidence`; any reason → cap 65 | `readiness_evidence_v1.sql:66`; `readiness_score_v1.sql:44-49` | 4 points; cap 65 | none | **threshold without a source** |
| F8 | Caps: illness high → 45, moderate → 65; headline stress / sleep_debt → 65; low sleep quality → `min(65, x−10)` | `readiness_score_v1.sql:52-66` | 45; 65; −10 | `SCORING.md:427-440` [18] | "when markers disagree, take the conservative reading" (Plews 2014 makes no such claim, see §2.8) |
| F9 | Bands: ≥80 optimal, ≥50 fair, otherwise low | `readiness_band_v1.sql:2` | 80; 50 | `SCORING.md:123-129` | **threshold without a source** |
| F10 | Markers of the stress headline: RHR today − baseline ≥ +5 bpm; HRV z ≤ −1; ≥2 of four markers needed. A single deviation: \|z\| ≥ 1 and \|Δ\| ≥ 3 bpm (RHR) / 5 ms (HRV); plausibility: ≤15 % (RHR), ≤60 % (HRV) from the baseline | `headline_v1.sql:41, 58, 64, 80-89` (calendar arrays, baseline n ≥ 2, at least 9 in total) | +5; −1; 3; 5; 15/60/70 % | `SCORING.md:373-375` [30][31][6][18]; `:385-388` [21][32] | "night RHR +5 bpm doubles the risk" (a heart failure cohort); "below 5 is device noise"; "≥2 signals is a pattern of early overreaching" |
| F11 | Recovery section: `change7 = (mean7 − baseline)/baseline`; HRV threshold = `clamp(sd/baseline·100, 3, 15)` %; HRV points 2/1/0; RHR: < −2 % → 2, < +3 % → 1, otherwise 0; status ≥0.75 good, ≥0.4 fair | `briefing_sections.sql:17-18, 27-28, 37-39` | 3–15 %; −2 %/+3 %; 0.75/0.4 | `SCORING.md:158-185` [4][6] | "a dynamic threshold of ±1 SD instead of a fixed 5 %" |
| F12 | Personal HRV baseline (`hrv_fixed_window_baseline_v1`): median and `MAD·1,4826` over 23:00–09:00 points for 30 days before the anchor; SD floor 5 ms; <3 points cold; <7 points or age >14 days warmup | `personal_baseline_stats.sql:2-4`, `personal_baseline_result.sql:4-10`, `models/personal_baseline_v1.sql:20,31`, `models/hrv_fixed_window_baseline_v1.sql:6`, window `semantic_hrv_daily_v1.sql:28-30` | 1.4826; 30 days; 5 ms; 3; 7; 14 days; 23–09 | `SCORING.md:488` (a general reference to the "consensus") | robust personal baseline; the 5 ms floor is **without a source** |
| F13 | Chip features: mean7, mean30, sd45 (sample), `z45 = (today − mean(1..45))/sd(1..45)` over past days only, EWMA α = 2/46 and 2/181, window 540 days, inside a source epoch | `chip_feature_windows_v1.sql:9-33, 39` | 7; 30; 45; 180; 540; n ≥ 2 for SD | `READINESS_REDESIGN_PLAN.md §3.3-3.4` | "starting values, no claim to optimality" — **without a source** (stated honestly) |
| F14 | Acute Risk: an event in t+1..t+3 if `hrv_z ≤ −1,5` OR `rhr_z ≥ +1,5`; strict variant — both on the same day; z over 45 past days (mean, sample SD); warm-up ≥30 paired days; all 3 days needed | `chip_targets_v1.sql:26, 33-35`; `internal/health/acute_risk.go:58-74`; `internal/storage/sub_score_window_helpers.go:67-92` | ±1.5σ; 3 days; 45; 30 | `READINESS_REDESIGN_PLAN.md §2, §4.2` | **threshold without a source** |
| F15 | Chronic Load: a label if z < −1 for 3-day sleep efficiency on ≥5 of 14 days; secondary — ≥7 days with an acute event out of 14 | `chip_targets_v1.sql:24-25, 35`; plan §8.5 | −1σ; 5/14; 7/14 | plan §8.5: "5 is a plan-level guess", "7 — from one profile" | **without a source** (stated honestly) |
| F16 | Chip calibration: 180 days, ≥90 usable pairs, ≥10 positives; threshold = `max(P80 of the forecast, base rate)` | `chip_calibration_v1.sql:5, 9, 14, 21` | 180; 90; 10; P80 | plan §6.2 | **without a source** |
| F17 | Naive baseline forecasts: yesterday, 7-day mean, 30-day mean, EWMA45; for events, the frequency over 90 days | `chip_baseline_v1.sql:10-25` | 6; 29; 135; 90 | plan §5.1; `READINESS_REDESIGN_PHASE1_FLOORS.md` | own check: EWMA45 is the best naive forecast |
| F18 | Passive Efficiency: mean `walking_heart_rate_average` over t+1..t+3, allowed 50–180 bpm | `chip_targets_v1.sql:4, 14-19, 31-32`; plan §4.2 | 3 days; [50, 180] | plan §2 | **without a source** |
| F19 | Alert "HRV CV > 15 % over 7 days" | only `SCORING.md:906-910`; not found in the macros `macros/*.sql` | 15 %; ≥4 days of 7 | [18][19] | "the CV of a 7-day window is an indicator of overreaching" (the source says the opposite, §2.8) |

Outside the domain but related: the 52.5 h of sleep per week target in `chip_recovery_sleep_v1.sql:2` and the Recovery Stability target (sleep efficiency) — for the sleep researcher; the Energy verdict thresholds `hrv_z ±0,5` (`SCORING.md:502-517`) — for the Energy researcher (their references [18][37][39] are examined in §2.8).

---

## 2. What the literature says

### 2.1 Which HRV index: SDNN versus ln RMSSD

- The consensus of Recovery monitoring is vagal time-domain indices (RMSSD, SD1), in logarithm. Buchheit 2014: rMSSD and SD1 are "the most attractive ones", computed from short recordings (10 s – 1 min), little dependent on breathing; day-to-day CV for rMSSD ≈ 12 % against ≈ 82 % for LF/HF. SDNN does not appear in the review's recommendations. A 2025/2026 review (Esco et al.) repeats: RMSSD is a "robust and practical measure … reliability in both short- and ultra-short-term recordings", plus weekly means and CV.
- SDNN depends on recording length; the norms for 24 h, 5 min and <5 min "are not interchangeable" (Shaffer & Ginsberg 2017). On ultra-short recordings RMSSD is more stable: Munoz et al. 2015 (n = 3387) — "for all recording lengths and agreement measures, RMSSD outperformed SDNN"; 10 s against 4–5 min: r = 0.76 (SDNN) and 0.85–0.86 (RMSSD); by 120 s both are almost ideal (0.956 and 0.986).
- Meta-analysis by Bellenger et al. 2016: performance gains are accompanied by a small rise in resting RMSSD (SMD 0.58), but "resting HRV is largely unaffected by overreaching" — resting HRV is not an unambiguous marker of overload. Le Meur et al. 2013: with functional overreaching the weekly mean ln RMSSD **rose** (parasympathetic hyperactivity), and single measurements showed nothing. Conclusion for the app: "higher HRV = better" is not always true; high HRV with declining well-being is possible.
- What has changed since the code's sources: nothing in favour of SDNN. New reviews (Addleman et al. 2024; Esco et al. 2025) reinforce RMSSD and weekly averaging.

### 2.2 Apple Watch and the ring: what is actually measured

- Apple Health exposes HRV as SDNN (`HKQuantityTypeIdentifierHeartRateVariabilitySDNN`); the measurements are background, irregular, at arbitrary times of day, plus Breathe/Mindfulness sessions. No primary source with the schedule of background measurements could be found; the description "sporadic, random times" comes from M. Altini's publications (not peer-reviewed, the author has a commercial interest).
- Validity. Hernando et al. 2018 (n = 20): Apple Watch RR series against Polar H7 — reliability and agreement > 0.9, the series have gaps (on average 5 per recording of 6.5 s each); time-domain indices do not suffer materially from the gaps. O'Grady et al. 2024 (n = 39, 316 morning 5-minute measurements, Series 9 / Ultra 2 against Polar H10 + Kubios): HRV — bias −8.31 ms, limits of agreement from −53.8 to +37.2 ms, MAPE 28.9 %; RHR — bias ≈ 0, MAE 3.7 bpm, MAPE 5.9 %. Bonneval et al. 2025 (n = 78, Series 6 against ECG): RR and heart rate — MAPE 1.15 % at rest, for NN variability 31.3 %. Meta-analysis by Choe & Kang 2025 (56 studies): heart rate — bias −0.12 bpm, limits of agreement ±11.
- Bottom line: Apple Watch heart rate is accurate, RR intervals are accurate, but the ready-made SDNN is noisy (~30 % error per measurement). A single measurement must not be treated as the value of the day; averaging and one and the same window are needed.
- Night data of other wearables (Dial et al. 2025, 13 people, 536 nights, against ECG): Oura — CCC 0.97–0.99 for RHR and HRV; WHOOP — 0.91–0.94; Garmin and Polar worse. **Apple Watch and RingConn were not tested in that work.**
- RingConn: no independent peer-reviewed validations of HRV/RHR were found (search 2026-12). Treat the accuracy as unknown; determine the method (RMSSD or other) from the receipt's `method` field, not by default.

### 2.3 Night, morning or "daily average"

- Buchheit 2014: best practice is a standardised morning measurement; night recordings are theoretically standardised but depend on sleep structure. Nuuttila et al. 2022: night heart rate and ln RMSSD are highly reliable between nights (ICC 0.97–0.98 and 0.91–0.97), maximal load systematically raises heart rate and lowers HRV in the "first 4 h" and "whole night" segments. Nuuttila et al. 2024: night and morning values in the baseline period correlate (r = 0.42–0.91) but respond to overload differently; the night ones were linked to the change in performance.
- No source supports a mean over random daytime measurements: posture, movement, food, caffeine and stress change HRV more than Recovery does.

### 2.4 Windows, normalisation, smallest worthwhile change

- 7-day mean: Plews et al. 2012 (two athletes) and Plews et al. 2013 — averaging is better than single values. Plews et al. 2014 answers a different question — how many measurements per week are needed: "a minimum of 3 (randomly selected) valid data points per week" in trained people (plateau after 3–4 days). Buchheit 2014: correlations with performance are visible only on 3–4-day means; "using 4 tests halves the noise".
- Baseline and "normal range". Kiviniemi et al. 2007: threshold = 10-day mean − SD. Vesterinen et al. 2016: hard training if HRV is within the individual SWC (by the full text — mean ± 0.5 SD over 4 weeks, decision by the 7-day rolling RMSSD; **the methods section was not re-read in this session**, only the principle itself is confirmed from the abstract). HRV4Training (Altini): a 7-day "baseline" is compared with a normal range over 60 days; the width is ±1 SD according to some secondary sources and ±0.75 SD according to others — not officially confirmed.
- SWC. Buchheit 2014: 0.5 or 1 × the individual CV is used, or fractions of the between-individual SD; "there is currently no evidence" that a change smaller than some fraction of CV matters. Guide values from the review's table: SWC ≈ +3 % for ln rMSSD, ≈ −2 % for resting heart rate.
- Meta-analyses of HRV-guided training: Düking et al. 2021 (8 studies, 198 people) — effect on submaximal measures g = 0.30, on performance g = 0.08 (not significant). Manresa-Rocamora et al. 2021 — an advantage "only by a small margin"; the best ways to set the baseline and daily changes "require further study". There is no hard ±0.5 SD threshold as a "recommended" one in these works.

### 2.5 Resting heart rate

- Quer et al. 2020 (92,457 people, ~33M daily values): individual RHR is stable, mean 65 bpm, with a seasonal pattern; 20 % had at least one week with a swing of ≥10 bpm. A personal baseline is justified, and out-of-norm episodes are rare and distinguishable.
- Altini & Plews 2021 (28,175 people, 9M measurements): after training HRV changes by 4.6 % (d = 0.36), heart rate by 1.3 % (d = 0.38); after a large amount of alcohol heart rate +6 % (d = 0.97), HRV −12 % (d = 0.55). In standardised units heart rate is not inferior to HRV.
- Buchheit 2014: signal-to-noise ratio is 0.7 for RHR and 0.8 for vagal HRV; HRV "might be … more sensitive to fatigue", but this needs confirmation. A 1.6-fold weighting of HRV over RHR is not set by the literature.
- Night heart rate is measured more accurately and reliably than HRV (Dial 2025; Nuuttila 2022). Apple's "Resting heart rate" is a daily estimate from background measurements and is incomplete in the morning; `SCORING.md:697-701` itself notes a sign inversion due to "retrospective RHR aggregation timing".

### 2.6 Composite scores

- Doherty et al. 2025: 14 composite scores from 10 manufacturers; validity, transparency and physiological meaningfulness "remain unclear". The abstract and supporting materials were read, not the full text. In a companion publication the author points to double counting: poor sleep lowers HRV, and the score penalises for both.
- There are no published HRV/RHR/sleep weights verified on outcomes. Any weights are expert ones; the honest path is calibration on one's own labels.

### 2.7 Statistics

- SD estimated from n points: with n = 2 and `stddev_pop` E[s] = σ/√π ≈ 0.56σ; z is inflated 1.8-fold on average and has tails like t with 1 degree of freedom. With n = 23 the pop/sample correction is ≈ 2 % — negligible.
- SDNN/RMSSD are right-skewed; mean and SD on raw milliseconds are sensitive to outliers. The standard is an ln transform (Plews, Buchheit) and/or median with MAD (Leys et al. 2013 — the source is known, not re-read in this session).
- A 7-day mean divided by the daily SD has a spread of ≈ 0.38–0.5 (not 1): in the mix 0.6·z_today + 0.4·z_trend the trend actually weighs ≈ 20–25 %, not 40 %.
- Multiple comparisons: P(z ≤ −1.5) = 6.7 %. Two channels × three days → 1 − 0.933⁶ ≈ 34 % false "events" without any signal.
- Overlapping windows (t+1..t+3 or t+1..t+14) make adjacent labels almost identical; "yesterday's label" gets a high AUC by construction.

### 2.8 Check of the `SCORING.md` references

| Reference | What is written | What it actually is |
|---|---|---|
| [1] Zulfiqar 2010, PMID 20381670 | "HRV suppression after load, 72 h" | PMID 20381670 is an article on aortic stenosis (Calleja et al.). Zulfiqar's work is about longevity, not Recovery. The correct source: Stanley, Peake, Buchheit 2013 — up to 24 h after light, 24–48 h after threshold, ≥48 h after high-intensity load |
| [7] "Gisselman 2026" and [25] "Pereira 2026" | two different works | one and the same article; the authors are Esco, Fields, Mohammadnabi, Kliszczewicz, *Sensors* 26(1):3 |
| [6] "Beattie 2024" | PMC11204851 | the authors are Addleman, Lackey, DeBlauw, Hajduczok |
| [18] Plews 2014 | "7 days is the consensus; CV is an indicator of overreaching; on disagreement, the conservative reading" | the article's conclusion: at least 3 valid measurements a week. There is nothing about CV or about the "conservative reading" |
| [19] Plews 2012 | "high CV = poor adaptation" | a study of two athletes; in the overtrained one the CV of the 7-day ln rMSSD **decreased** (−0.65 %/week). The 15 % threshold does not apply to raw SDNN |
| [30] *J Clin Med* 14(20):7423 | "ZOLL LifeVest cohort: +5 bpm doubles the risk" | a review of wearables in heart failure (Devin et al.); the figure is not confirmed in the abstract; the population is HF patients |
| [31] Dial 2025 | "below 5 bpm is device noise" | night RHR MAPE 1.7–3 % (≈1–2 bpm); Apple Watch was not tested |
| [37] Vesterinen 2016, PMID 26909527 | — | the PMID is wrong (chemistry); the correct one is 26909534 |
| [39] "Düking 2023, *Sports Med Open* 9:67" | "±0.5 SD remains the recommended threshold" | the real work is Düking et al. 2021, *J Sci Med Sport* 24:1180–1192; the abstract says nothing about a 0.5 SD threshold |
| [3][4][5] WHOOP, Altini, Oura | justification of the weights | manufacturer blogs; they contain no numeric weights or are not reproducible |

---

## 3. Verdict for each formula

| # | Verdict | Rationale |
|---|---|---|
| F1 weights and scale | **unjustified** | There are no weights verified on outcomes (Doherty 2025). The sensitivity data (Altini & Plews 2021; Buchheit 2014) do not give HRV a 1.6× weighting. Sleep and HRV are correlated → double counting. The documentation describes a different formula |
| F2 HRV z | **outdated** | The idea (personal baseline, today + trend) is right. The index and processing lag behind the consensus: SDNN of spot measurements instead of ln RMSSD of the night/morning, raw ms, mean/SD |
| F3 RHR z | **supported** | Direction and personal baseline agree with Quer 2020, Altini & Plews 2021; device accuracy is high. The caveats are those of F5 and the choice of daily RHR instead of night |
| F4 sleep in readiness | **unjustified** | Penalties are added to z as if they were in the same units. The long-sleep penalty is derived from mortality epidemiology — that is not data on acute Recovery, and with illness and sleep deprivation long sleep is expected. CV thresholds without a source. A positive z for "slept more than usual" has no upper limit |
| F5 windows and minimum 9 | **error** | A baseline of 2 points is statistically untenable (§2.7). Positional windows: with gaps "the recent 7" does not equal a week; Plews 2014 requires ≥3 values **per week** |
| F6 daily HRV value | **error** | The morning "today" (night only) is compared with full-day means; no filter by method or source; a mean over raw ms. Contradicts the requirement of one standardised window (Buchheit 2014; Nuuttila 2022/2024) |
| F7 ≥4 points | **unjustified** | A reasonable heuristic (averaging four measurements halves the noise), but the threshold and the 65 cap have no source and no verification |
| F8 caps 45/65 | **unjustified** | Numbers without a source; reference [18] does not contain the claim. The principle "several markers against one" is supported (Buchheit 2014) |
| F8a `low_sleep_quality` branch | **error** | Unreachable: `readiness_evidence_v1.sql:66-67` emits only `final`/`provisional`, while the condition in `readiness_score_sql.go:216` requires `low` |
| F9 bands 80/50 | **unjustified** | With the scale 70 + 15·Z the optimal boundary = Z ≥ +0.67, low = Z < −1.33. With independent noise the SD of the score ≈ 6 points: optimal ≈ 5 % of days, low ≈ 0.03 %. The low band is in fact set by the illness cap and the sleep penalties |
| F10a RHR +5 bpm | **unjustified** | The source is a heart failure review, the figure is not confirmed; "device noise" per Dial 2025 is 1–2 bpm. The threshold does not scale to personal variability |
| F10b HRV z ≤ −1 and the ≥2 markers rule | **supported** | A 1 SD threshold lies in the range in use (Kiviniemi 2007: mean − SD; HRV4Training). Convergence of markers is recommended practice. Caveat: z is computed per F5/F6 |
| F11 Recovery section | **supported** | A 7-day mean against a ±1 SD range of daily values is the HRV4Training scheme; RHR −2 % matches the SWC guide of Buchheit 2014. Without a source: clamp 3–15 %, +3 %, 0.75/0.4 |
| F12 personal HRV baseline | **supported** | Median and MAD are a correct robust estimate for skewed data; night window. Caveats: the 5 ms floor and the "3 points" threshold without a source; fixed 23–09 instead of actual sleep; statistics over points, not over nights (a night with 10 points weighs 10 times more than a night with one) |
| F13 chip features | **supported** | z over past days only, sample SD, reset at the epoch boundary — statistically correct. Caveats: SD is allowed from n ≥ 2; the 45/180 windows are stated as starting values |
| F14 Acute Risk | **error** | The OR label coincides with the expected share of noise (34 % against the observed 30.4 %). The strict label is meaningful (expected under independence ≈ 1.3 %, observed 2.2 %), but 9 positive cases are too few for calibration. z over raw ms and mean/SD |
| F15 Chronic Load | **unjustified** | 5/14 and 7/14 come from one profile (plan §8.5 admits this). A share of 24.6 % against an expectation of ≈ 0.2 % under independent noise shows strong clustering; its likely cause is the lag of the 45-day baseline behind a change of routine, not "chronic load". The AUC of 0.979 for persistence is an artifact of window overlap |
| F16 calibration | **unjustified** | 90/10/P80 are engineering values. A minimum of 10 events is the lower bound for a stable frequency estimate |
| F17 naive forecasts | **supported** | Standard forecasting practice; verified on a held-out period with bootstrap |
| F18 Passive Efficiency | **unjustified** | Walking heart rate is informative under a standardised load (Buchheit 2014: submaximal heart rate at fixed work). The mean walking heart rate without accounting for pace, slope and temperature is a mix of load and state |
| F19 HRV CV > 15 % | **unjustified** | The source shows the opposite direction and concerns ln rMSSD. The formula was not found in the macros — possibly only the document text remains |

**Total: supported — 6 (F3, F10b, F11, F12, F13, F17); outdated — 1 (F2); unjustified — 10 (F1, F4, F7, F8, F9, F10a, F15, F16, F18, F19); error — 4 (F5, F6, F8a, F14).**

### Proposals (no code was changed)

| # | What to change | Expected effect | Risk |
|---|---|---|---|
| P1 | HRV input is sleep only: points inside sleep intervals (`semantic_hrv_night_v1`), fallback is the 23–09 window. The night value is the median. One and the same rule for "today" and for the baseline | Removes the "night against full day" bias and daytime noise | Fewer points per night → more `provisional` days; historical values will change |
| P2 | Compute z over ln(ms) | Symmetric distribution, SD not inflated by outliers | A shift of all historical scores; needs a recompute and an entry in `CALCULATION_UPDATES.md` |
| P3 | Do not mix methods and sources: one series has one method (`sdnn` or `rmssd`) and one source; a change → a new baseline epoch (the epoch mechanism already exists in the chips) | No false jumps on device change | Temporary loss of the baseline after a change |
| P4 | Calendar windows (as already done in `headline_v1`): "recent" = the last 7 calendar days, the trend is computed with ≥3 values (Plews 2014); baseline up to 60 days back | The trend means a week; the baseline is more stable | With rare wear the trend will be missing more often |
| P5 | Baseline minimum: ≥14 values (transitionally ≥10). Until then the component is skipped, or the SD is bounded below by the typical within-person SD across all profiles | No explosive z in the first weeks | The first score of a new profile appears later |
| P6 | Baseline: median and `MAD·1,4826` (the `personal_baseline_*` macros already exist) instead of mean and `stddev_pop` | One sick day does not inflate the SD or shift the baseline | With small n MAD is coarser; an SD floor is needed |
| P7 | RHR: use night heart rate for the morning score (`baseline_hr_overnight` already exists in `daily_scores`), Apple's daily RHR for history | The value is complete by the morning; higher accuracy | A different scale → a separate baseline; coverage for some profiles |
| P8 | Weights: compare 0.40/0.25/0.35 with equal ones (1/3) and with HRV = RHR; with correlated sleep and HRV, limit the combined contribution of the pair | Less double counting | Cannot choose without labels — see §4 |
| P9 | Bands by personal quantiles of the raw score over 90 days (for example, low — below P10–P15, optimal — above P75–P80), or recalculate the multiplier 15 so that band frequencies match the desired ones | The low band becomes reachable without caps; bands are comparable between people | "Always 10 % bad days" — the owner has to decide what the bands mean |
| P10 | Sleep in readiness: remove the ≥9.5 h penalty; cap the positive sleep z from above (for example, +1); keep the short-sleep penalties but document them as a separate term | No "reward" for oversleeping during illness and no penalty for recovery sleep | Loss of signal for rare cases of chronically long sleep |
| P11 | Acute Risk: the primary label is the strict one (both channels) or one channel with z ≤ −2 two days in a row; evaluate only on non-overlapping windows or with block bootstrap | The label is distinguishable from noise | Few positive cases; longer until calibration |
| P12 | RMSSD from raw intervals: the iOS client reads `HKHeartbeatSeriesSample`, computes RMSSD taking the gap marks into account; SDNN is stored in parallel for a comparison period | An index consistent with the literature | Series are not available for all measurements; gaps distort RMSSD; an iOS release is needed |
| P13 | Fix the `SCORING.md` references (§2.8) and bring the text in line with the actual formula; remove or fix the `low_sleep_quality` branch and the CV > 15 % text | The documentation matches the code | None |
| P14 | Remove the "RHR +5" threshold from the rationale as a clinical one; replace it with a personal one (z ≥ 1.5 or ≥ 2 with a floor of 3 bpm) | The threshold scales to the person | The frequency of the stress headline will change |

---

## 4. What to check on our own data

There are five profiles, so all comparisons are within-person, with a metric fixed in advance and one held-out period. Confidence intervals use block bootstrap (7-day block), otherwise autocorrelation overstates significance.

1. **Morning HRV bias (P1).** For each date: the value the morning calculation saw, against the final daily one and against the median over sleep. We expect: the morning one differs systematically from the daily one; the difference depends on the number of daytime points.
2. **Method mixing (P3).** The counters `sdnn_points`, `rmssd_points`, `unknown_method_points` from `semantic_hrv_daily_v1` by day and source; the number of days where different methods or sources went into the mean.
3. **Stability (P2, P4–P6).** Old and new z: day-to-day SD, lag-1 autocorrelation, share of |z| > 2, behaviour in the first 30 days of a profile. We expect: fewer extreme z with a small baseline, higher autocorrelation.
4. **Predictive value (P1–P8).** Outcomes: the morning well-being check-in, illness marks, wake feedback. Metrics: within-person rank correlation of the score (and of each component separately) with the check-in of the same morning; AUC of "days −3..0 before an illness mark against the rest"; for a new variant, the same metric on the same set of dates. A change is accepted if it improves the metric in most profiles and does not noticeably worsen it in any.
5. **Weights (P8).** Within-person regression of the check-in on the three z (a mixed model with a random intercept): the ratio of standardised coefficients against 0.40/0.25/0.35; correlation of sleep z and HRV z (an estimate of double counting).
6. **Bands (P9).** The actual share of optimal/fair/low days by profile now, and the share of low days that arose without a cap. We expect: almost no low without a cap.
7. **Night heart rate against daily RHR (P7).** Correlation with the check-in and response 1–3 days before an illness mark; completeness at the time of the morning calculation.
8. **Acute Risk (P11).** Share of positive labels on permutations of the series (keep the distribution, destroy the order): if it matches the observed one, the label is noise. Joint frequency of events with illness marks and low check-ins for the OR and strict labels.
9. **Long sleep (P10).** Days with mean sleep ≥9.5 h: check-in, closeness to illness marks, score with and without the penalty.
10. **SDNN against RMSSD (P12).** Over the period of parallel collection: between-night reliability (ICC) and the link with the check-in for ln SDNN and ln RMSSD.

---

## 5. Open questions and confidence

- **High confidence:** the errors F5, F6, F8a, F14 (they follow from the code and arithmetic); the wrong references of §2.8 (checked on Europe PMC); the conclusion that ln RMSSD and a single measurement window are preferable.
- **Medium:** the size of the morning HRV bias — the direction depends on the person, the check of §4.1 is needed. The "70 ± 6" estimate assumes independent components; real autocorrelation and correlation of components will widen the spread — an empirical distribution is needed (§4.6).
- **Low / disputed:**
  - How far the athlete literature (Plews, Buchheit, Vesterinen, Nuuttila) transfers to untrained adults with background measurements. Altini & Plews 2021 is the only large work in free-living conditions, and it uses morning measurements with a phone camera.
  - SDNN against RMSSD specifically for Apple Watch night background measurements: there is no direct comparison with outcomes; possibly ln SDNN of the night will turn out to be enough.
  - The schedule and length of background HRV measurements in watchOS — no primary source found.
  - RingConn accuracy — no independent data.
  - The optimal baseline length (30, 45 or 60 days) — in the literature it is practice, not a proven optimum (Manresa-Rocamora 2021 explicitly calls it an open question).
  - Whether a single score is needed at all: Doherty 2025 and our own `READINESS_REDESIGN_PLAN.md §3.6` agree that the sum has no defined target.
- **Not checked in this session:** the full text of Vesterinen 2016 (the SWC formula), the full text of Doherty 2025, Leys 2013, the "+5 bpm" figure inside review [30], sources [3][5], the end of the abstract of Altini & Plews 2021 (effects of illness and the menstrual cycle). The work Li 2025 [20] is left to the sleep researcher.

---

## Sources (checked by abstract or full text unless stated otherwise)

1. Buchheit M. (2014). Monitoring training status with HR measures: do all roads lead to Rome? *Front Physiol* 5:73. doi:10.3389/fphys.2014.00073 — the first half of the full text was read.
2. Plews DJ, Laursen PB, Kilding AE, Buchheit M. (2012). Heart rate variability in elite triathletes, is variation in variability the key to effective training? A case comparison. *Eur J Appl Physiol* 112:3729–3741. doi:10.1007/s00421-012-2354-4
3. Plews DJ, Laursen PB, Stanley J, Kilding AE, Buchheit M. (2013). Training adaptation and heart rate variability in elite endurance athletes: opening the door to effective monitoring. *Sports Med* 43:773–781. doi:10.1007/s40279-013-0071-8
4. Plews DJ, Laursen PB, Le Meur Y, Hausswirth C, Kilding AE, Buchheit M. (2014). Monitoring training with heart rate-variability: how much compliance is needed for valid assessment? *Int J Sports Physiol Perform* 9:783–790. doi:10.1123/ijspp.2013-0455
5. Stanley J, Peake JM, Buchheit M. (2013). Cardiac parasympathetic reactivation following exercise: implications for training prescription. *Sports Med* 43:1259–1277. doi:10.1007/s40279-013-0083-4
6. Le Meur Y, Pichon A, Schaal K, et al. (2013). Evidence of parasympathetic hyperactivity in functionally overreached athletes. *Med Sci Sports Exerc* 45:2061–2071. doi:10.1249/mss.0b013e3182980125
7. Bellenger CR, Fuller JT, Thomson RL, Davison K, Robertson EY, Buckley JD. (2016). Monitoring athletic training status through autonomic heart rate regulation: a systematic review and meta-analysis. *Sports Med* 46:1461–1486. doi:10.1007/s40279-016-0484-2
8. Kiviniemi AM, Hautala AJ, Kinnunen H, Tulppo MP. (2007). Endurance training guided individually by daily heart rate variability measurements. *Eur J Appl Physiol* 101:743–751. doi:10.1007/s00421-007-0552-2
9. Vesterinen V, Nummela A, Heikura I, et al. (2016). Individual endurance training prescription with heart rate variability. *Med Sci Sports Exerc* 48:1347–1354. doi:10.1249/mss.0000000000000910 (PMID 26909534) — abstract only.
10. Javaloyes A, Sarabia JM, Lamberts RP, Moya-Ramon M. (2019). Training prescription guided by heart-rate variability in cycling. *Int J Sports Physiol Perform* 14:23–32. doi:10.1123/ijspp.2018-0122
11. Düking P, Zinner C, Trabelsi K, et al. (2021). Monitoring and adapting endurance training on the basis of heart rate variability monitored by wearable technologies: a systematic review with meta-analysis. *J Sci Med Sport* 24:1180–1192. doi:10.1016/j.jsams.2021.04.012
12. Manresa-Rocamora A, Sarabia JM, Javaloyes A, Flatt AA, Moya-Ramón M. (2021). Heart rate variability-guided training for enhancing cardiac-vagal modulation, aerobic fitness, and endurance performance: a methodological systematic review with meta-analysis. *Int J Environ Res Public Health* 18:10299. doi:10.3390/ijerph181910299
13. Altini M, Plews D. (2021). What is behind changes in resting heart rate and heart rate variability? A large-scale analysis of longitudinal measurements acquired in free-living. *Sensors* 21:7932. doi:10.3390/s21237932
14. Quer G, Gouda P, Galarnyk M, Topol EJ, Steinhubl SR. (2020). Inter- and intraindividual variability in daily resting heart rate… *PLoS One* 15:e0227709. doi:10.1371/journal.pone.0227709
15. Nuuttila OP, Seipäjärvi S, Kyröläinen H, Nummela A. (2022). Reliability and sensitivity of nocturnal heart rate and heart-rate variability in monitoring individual responses to training load. *Int J Sports Physiol Perform* 17:1296–1303. doi:10.1123/ijspp.2022-0145
16. Nuuttila OP, Kyröläinen H, Kokkonen VP, Uusitalo A. (2024). Morning versus nocturnal heart rate and heart rate variability responses to intensified training in recreational runners. *Sports Med Open* 10:120. doi:10.1186/s40798-024-00779-5
17. Shaffer F, Ginsberg JP. (2017). An overview of heart rate variability metrics and norms. *Front Public Health* 5:258. doi:10.3389/fpubh.2017.00258
18. Munoz ML, van Roon A, Riese H, et al. (2015). Validity of (ultra-)short recordings for heart rate variability measurements. *PLoS One* 10:e0138921. doi:10.1371/journal.pone.0138921
19. Hernando D, Roca S, Sancho J, Alesanco Á, Bailón R. (2018). Validation of the Apple Watch for heart rate variability measurements during relax and mental stress in healthy subjects. *Sensors* 18:2619. doi:10.3390/s18082619
20. O'Grady B, Lambe R, Baldwin M, Acheson T, Doherty C. (2024). The validity of Apple Watch Series 9 and Ultra 2 for serial measurements of heart rate variability and resting heart rate. *Sensors* 24:6220. doi:10.3390/s24196220 — the article has internal inconsistencies (the sign of the bias in the table and in the text).
21. Bonneval L, Wing D, Sharp S, et al. (2025). Validity of heart rate variability measured with Apple Watch Series 6 compared to laboratory measures. *Sensors* 25:2380. doi:10.3390/s25082380
22. Choe JP, Kang M. (2025). Apple Watch accuracy in monitoring health metrics: a systematic review and meta-analysis. *Physiol Meas* 46. doi:10.1088/1361-6579/adca82
23. Dial MB, Hollander ME, Vatne EA, et al. (2025). Validation of nocturnal resting heart rate and heart rate variability in consumer wearables. *Physiol Rep* 13:e70527. doi:10.14814/phy2.70527
24. Esco MR, Fields AD, Mohammadnabi MA, Kliszczewicz BM. (2025). Monitoring training adaptation and recovery status in athletes using heart rate variability via mobile devices: a narrative review. *Sensors* 26(1):3. doi:10.3390/s26010003
25. Addleman JS, Lackey NS, DeBlauw JA, Hajduczok AG. (2024). Heart rate variability applications in strength and conditioning: a narrative review. *J Funct Morphol Kinesiol* 9:93. doi:10.3390/jfmk9020093
26. Doherty C, Baldwin M, Lambe R, Burke D, Altini M. (2025). Readiness, recovery, and strain: an evaluation of composite health scores in consumer wearables. *Transl Exerc Biomed*. doi:10.1515/teb-2025-0001 — abstract and supporting materials only.
27. Devin J, Powell E, McGagh D, et al. (2025). Non-invasive wearable technology to predict heart failure decompensation. *J Clin Med* 14:7423. doi:10.3390/jcm14207423 — abstract only.
28. Natarajan A, Pantelopoulos A, Emir-Farinas H, Natarajan P. (2020). Heart rate variability with photoplethysmography in 8 million individuals: a cross-sectional study. *Lancet Digit Health* 2:e650–e657. doi:10.1016/s2589-7500(20)30246-6 — for reference (diurnal HRV pattern), not used in the conclusions.
29. Leys C, Ley C, Klein O, Bernard P, Licata L. (2013). Detecting outliers: do not use standard deviation around the mean, use absolute deviation around the median. *J Exp Soc Psychol* 49:764–766 — **not re-checked in this session**.
30. Altini M. Publications on HRV4Training and Apple Watch (marcoaltini.substack.com, medium.com/@altini_marco) — not peer-reviewed, used only to describe practice (the 60-day range, the irregularity of Apple Watch measurements).
