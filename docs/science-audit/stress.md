# Scientific audit: physiological stress

Domain: `hourly_stress`, `briefing_stress_signals`, `illness_stress_flags_v1` (stress part), the "stress" headline, `sustained_hr_load` load, the validation rubric, `STRESS_MEASUREMENT.md`. Code: `origin/main` @ `15015d2e`. Date: 2026-12-07.

## Summary (by decreasing impact)

1. **Daytime flags do not separate stress from movement.** `hour_z` is computed over all awake hours without regard to steps, workouts, posture and time of day. All working commercial and research methods (Firstbeat/Garmin, Oura, WHOOP, "additional heart rate") remove movement first. Right now `acute_stress` and `sustained_load` are "heart rate above usual", not stress.
2. **Even with a movement correction, the link to felt stress in daily life is close to zero.** The Garmin stress score of 781 students over 3 months did not match self-report for most (Siepe 2025); HRV explains 1–2% of the variance of perceived stress (Martinez 2022). The word "stress" for these signals is unsupported; the honest name is "load on the heart" / "resting heart rate above usual".
3. **The validation rubric (§4.5) is statistically wrong.** The sleep channel votes twice with the same series (`sleep_awake`), sleep is taken for the night *before* the load day, HRV by calendar day (two nights in one day), n≈30 gives for r=−0.3 an interval of about −0.6 to +0.07, the check is repeated every day until the first "validated". Workouts give the same correlation without any stress.
4. **The calibration state counts samples, not days.** For `hr_awake` 7 hours (one day) is already `steady`; for HRV, 7 separate measurements (1–2 nights). A one-day baseline is presented as stable.
5. **The z of night channels is computed on incomparable scales.** Today's *median* of several measurements is divided by the spread of *individual* measurements over 30 days; for breathing and temperature "today" is the calendar day (the tail of last night plus the start of the next).
6. **The hour score depends on data density.** "Minimum over 5 minutes" with one measurement equals the measurement itself, and with a measurement every 5 seconds it is the lowest order statistic of 60. A change of watch or recording mode shifts the baseline.
7. **`parasympathetic_rebound` has no support in the literature** and compares last night's HRV with the heart rate of the following day. The text "the body is recovering, not stressed" is a claim without grounds.
8. **The load thresholds for illness (1.5 / 2.0 z-hours) lie in the usual range.** In the repository's own sample (#158) load >2 occurred on 11 of 34 days.
9. **The document cites sources inaccurately.** Apple gives SDNN, not RMSSD; the scale "|z|≤1 / 1–2 / >2" is not in the cited article; the quote from De Gruyter is not confirmed verbatim.
10. What was done right: there is no single "stress score", a personal baseline, median/MAD, honest gaps (NULL, not 0), β off by default, the texts mostly say "load", not "stress".

Verdicts (18 methods): confirmed — 3, outdated — 1, unsupported — 11, error — 3.

---

## 1. Method registry

| # | What it computes | Where | Constants | Source in doc/code | Which claim of the source is used |
|---|---|---|---|---|---|
| 1 | Hour heart rate `hour_hr`: median of minimums over 5-minute buckets | `internal/storage/hourly_hr_series.go:95-121`; baseline — `personal_baseline.go` `hrAwakeBaselineSQL` | 5 min bucket; an hour is valid with ≥3 buckets of 12 (`MinBucketsPerHour=3`, `:37`) | `STRESS_MEASUREMENT.md` §4.4, §4.6 | "postural noise is averaged out" — **threshold without a source** |
| 2 | `hour_z = (hour_hr − baseline)/sd`; `overshoot = max(0, hour_hr − baseline)` | `macros/hourly_stress.sql:3-10` | baseline = median of all valid awake hours over 30 days; sd = 1.4826·MAD, but not below the floor | §4.1 | personal baseline "like Whoop/Oura"; without correction for time of day and movement — **without a source** |
| 3 | Calibration state | `macros/personal_baseline_result.sql:8-10` | cold <3 samples (temperature <14); warmup <7 or newest sample older than 14 days; otherwise steady | §4.1, reference to `ENERGY_BANK.md` | **threshold without a source** |
| 4 | Spread floors | `macros/personal_baseline_result.sql:4-5`; `personal_baseline.go:102-107` | heart rate 3.0 bpm; HRV 5.0 ms; breathing 0.5 /min; temperature 0.1 °C | §4.1: "tuned on one user, 90 days" | **threshold without a source** (N=1, admitted in the doc) |
| 5 | Day coverage threshold | `internal/health/stress.go:15`; `hr_coverage.go:70-76`; `sustained_hr_load.go:206` | ≥8 hours with at least one heart rate measurement | §0 item 3, §4.4 | **threshold without a source** |
| 6 | Load `sustained_hr_load = Σ max(0, z − threshold)` | `macros/briefing_stress_signals.sql:13-16` | threshold `energy.z_threshold` = 0.5 (`energy_config.go:90`) | §4.4 | "like Oura daytime windows" — **threshold without a source** |
| 7 | `acute_stress`: there is an hour with z > 2 | `briefing_stress_signals.sql:17` | 2 | §4.3; z scale "per [mdpi-rmssd-2025]" | the article has no scale — **threshold without a source** |
| 8 | `sustained_load`: ≥4 hours in a row with z > 1 | `briefing_stress_signals.sql:5-8,18` | 1; 4 hours | §4.3 | **threshold without a source** |
| 9 | `illness_signature`: temperature z>1 AND breathing z>1 AND HRV drop z>1 | `briefing_stress_signals.sql:19-21` | 1; 1; 1 | §1 (table), §4.3 | direction of shifts in illness; thresholds **without a source** |
| 10 | `recovery_debt`: night HRV drop z>1 AND night heart rate z>0.5 | `briefing_stress_signals.sql:22-23` | 1; 0.5 | §4.3 | **threshold without a source** |
| 11 | `parasympathetic_rebound`: mean daytime heart rate z >1 AND HRV above baseline by more than 1 sd | `briefing_stress_signals.sql:24-25` | 1; −1 | §4.3: "vagal rebound… physiologically real" | **without a source** |
| 12 | Removing `illness_signature` if the temperature, breathing or HRV baseline is not `ok` | `macros/illness_stress_flags_v1.sql:2-4` | — | §4.4 | data quality rule |
| 13 | z of night channels: `(today's median − baseline median)/sd` | `multi_channel_stress.go:34-89`; windows `personal_baseline.go:371-389`; HRV filter `:505` | HRV: measurements with hour 23–09, night noon to noon; breathing, temperature: calendar day; night heart rate: last 3 h of sleep | §4.1, §4.2 | [pmc-nocturnal-2025] "night HRV is cleaner" |
| 14 | Load for illness | `macros/illness_hr_load_v1.sql:5-11`; `internal/health/illness.go:28-30`; `illness_pattern_signals_v1.sql` (prodrome) | weak 1.5; strong 2.0 z-hours; "usual activity" = steps and kcal ≤1.25× baseline; prodrome: ≥2 days and night heart rate z ≥1.0, or ≥3 days and ≥0.8 | §4.4 | **threshold without a source** |
| 15 | Headline `stress`: ≥2 of 4 signals | `macros/headline_v1.sql:56-68,109` | night heart rate +5 bpm over baseline; sleep <6.5 h; HRV z ≤ −1; awake time at night >0.5 h; baseline — days older than 7, minimum 2 days | `SCORING.md` | **threshold without a source** |
| 16 | Contribution to Energy drain: `β · sustained_hr_load` | `macros/energy_bank_v3.sql:24-26`; `energy_config.go:89-91` | β = 0.8; `stress_drain_enabled = false` | §6 item 3: "a placeholder, not a tuned constant" | — |
| 17 | Validation rubric | `internal/health/stress_validation.go:122-141,162-287`; `internal/storage/stress_validation.go` | 30-day window; r ≤ −0.3 "validated"; −0.3…−0.1 "weak"; \|r\|<0.1 "inconclusive"; ≥15 HRV measurements; sleep votes at r ≥ 0.1 (deep sleep r ≤ −0.2); ≥2 votes | §4.5 | **threshold without a source** |
| 18 | Justification in `STRESS_MEASUREMENT.md` §1, §3, §4.2 | document | 5 references | — | see §3.18 |

Where the flags act: `illness_signature` → verdict `rest`; `recovery_debt` → downgrade of `moderate`/`push_hard` to `active_recovery` (`macros/energy_guidance_v1.sql:8-15`); headline `stress` → readiness ceiling 65 (`readiness_score_v1.sql:61`) and recovery `good → fair` (`briefing_sections.sql:38`); `acute_stress`, `sustained_load` — chips only.

---

## 2. What the literature says

### 2.1. HRV and heart rate as a sign of stress

- In the laboratory acute psychological stress lowers vagal HRV measures and raises heart rate. A review of 37 works: Kim HG, Cheon EJ, Bai DS, Lee YH, Koo BH (2018). *Stress and Heart Rate Variability: A Meta-Analysis and Review of the Literature.* Psychiatry Investigation 15(3):235–245. doi:10.30773/pi.2017.08.17. The authors themselves write that there is no accepted standard for assessing stress.
- In daily life the link almost disappears. Martinez GJ, Grover T, Mattingly SM, et al. (2022). *Alignment Between Heart Rate Variability From Fitness Trackers and Perceived Stress.* JMIR Human Factors 9(3):e33754. doi:10.2196/33754. 657 people, 14 695 surveys, 8 weeks: HRV features explain on average 1% of the variance of perceived stress, the best window (8–18 h) 2.2%.
- Hannon J, O'Hagan A, Lambe R, O'Grady B, Doherty C (2025). *Associations Between Daily Heart Rate Variability and Self-Reported Wellness: A 14-Day Observational Study in Healthy Adults.* Sensors 25(14):4415. doi:10.3390/s25144415. 41 people, a standardised morning measurement: higher ln RMSSD is linked to less stress, the authors call the effect modest. This is the source `[mdpi-rmssd-2025]` from the doc. **The article has no scale "|z|≤1 norm, 1–2 significant, >2 anomaly"** — it does not use z at all.

### 2.2. Commercial models and their validation

- **Garmin / Firstbeat.** A 0–100 score from heart rate and HRV; not computed during movement. The Firstbeat white paper (2014, "Stress and Recovery Analysis Method Based on 24-hour Heart Rate Variability") describes marking up the day into stress, recovery and physical activity; the full text could not be read in this session (the PDF did not extract), the algorithm details were not checked.
  - Siepe BS, Tutunji R, Rieble CL, Proppert RKK, Fried EI (2025). *Associations between ecological momentary assessment and passive sensor data in a large student sample.* J Psychopathol Clin Sci 134:912–925. doi:10.1037/abn0001013. 781 students, Garmin Vivosmart 4, 3 months, up to 352 surveys per person: sleep agrees consistently, fatigue more weakly, **stress measures do not overlap for most participants**.
  - Rosenbach H, Itzkovitch A, Gidron Y, Schonberg T (2025). *Assessing Stress Level Scores Against Wearables-Driven Physiological Measurements.* Stress and Health 41(6):e70125. doi:10.1002/smi.70125. Laboratory, pilot 29 + main 60 people, reference Polar H10: the Garmin score tells stress from rest and correlates with heart rate and RMSSD, but for subjective stress gives only "marginal" predictive value; heart rate itself is most strongly linked to self-report.
- **Oura Daytime Stress.** According to Oura help: updated every 15 minutes, only when the person is awake and almost still; not measured during activity and workouts; inputs — heart rate, HRV, movement, temperature; a baseline of ≥5 days is needed; zones Stressed / Engaged / Relaxed / Restored; a separate "stress after activity" label. Validation — only the company's internal studies, I found no peer-reviewed publication. Oura states directly that it does not distinguish the source of stress.
- **WHOOP.** Presby DM, Jasinski SR, Capodilupo ER (2023). *Wearable derived cardiovascular responses to stressors in free-living conditions.* PLoS One 18(6):e0285332. doi:10.1371/journal.pone.0285332. Heart rate and RMSSD are computed only in still 5-minute windows and normalised for time of day against a 28-day baseline. Heart rate at rest stays raised for 180–210 minutes after moderate or intense running, HRV is lowered for 270–300 minutes; with "stressful work" heart rate is raised during the event and up to 30 minutes after. The authors are WHOOP employees.
- **Fitbit / Pixel (EDA).** McDuff D, Thomson S, Abdel-Ghaffar S, et al. (2024). *What Does Large-scale Electrodermal Sensing Reveal?* bioRxiv, doi:10.1101/2024.02.22.581472 (preprint). The Sense 2 sensor was checked in an arousal induction experiment; 10 million hours of data show a daily rhythm. I found no independent peer-reviewed validation of the stress feature itself. Apple Watch does not measure EDA.
- **Review of composite scores.** Doherty C, Baldwin M, Lambe R, Burke D, Altini M (2025). *Readiness, recovery, and strain: an evaluation of composite health scores in consumer wearables.* Translational Exercise Biomedicine 2:128–144. doi:10.1515/teb-2025-0001. 14 scores from 10 vendors; none disclosed the formula, few gave empirical validation. This is the source `[degruyter-2025]`. It supports the conclusion "no composite score". **The quote from the doc ("Raw HRV and RHR showed significant associations with validated stress measures…") could not be confirmed from the abstract**; the full text is unavailable (HTTP 405).
- **Meta-assessment of ML detectors.** Abd-Alrazaq A, et al. (2024). *The Performance of Wearable AI in Detecting Stress Among Students: Systematic Review and Meta-Analysis.* JMIR 26:e52622. doi:10.2196/52622. 19 works; mean sensitivity 0.755 and specificity 0.744; the authors' conclusion is "promising but insufficient". Sharma S, Janakiraman AK, Chen LK (2026). *Machine Learning Frameworks for Wearable-Based Stress Modeling in Naturalistic Settings: Scoping Review.* JMIR mHealth uHealth 14:e76632. doi:10.2196/76632: 34 works in natural conditions, the main problem is ground truth labelling and reporting.

### 2.3. Movement correction: "additional heart rate"

- van de Ven SRB, Gevonden MJ, Noordzij ML, de Geus EJC (2025). *Accelerometer-based heart rate adjustment for ambulatory stress research.* Psychophysiology 62:e14721. doi:10.1111/psyp.14721. 197 people. Heart rate is predicted from movement intensity, posture and activity type over the current and six preceding 30-second windows; the residual is the "additional heart rate". Within a person it distinguishes mental stress from physical load with recall 0.32 and precision 0.31; **uncorrected heart rate 0.02**. Even the best correction misses about 68% of stress segments.
- Brouwer A-M, van Dam E, van Erp JBF, Spangler DP, Brooks JR (2018). *Improving Real-Life Estimates of Emotion Based on Heart Rate: A Perspective on Taking Metabolic Heart Rate Into Account.* Front Hum Neurosci 12:284. doi:10.3389/fnhum.2018.00284: there is little evidence that the non-metabolic heart rate of existing methods reflects emotion.
- Verkuil B, Brosschot JF, Tollenaar MS, Lane RD, Thayer JF (2016). *Prolonged Non-metabolic Heart Rate Variability Reduction as a Physiological Marker of Psychological Stress in Daily Life.* Ann Behav Med 50:704–714. doi:10.1007/s12160-016-9795-7. 32 people; an episode is 7.5 minutes in a row when RMSSD is below that expected from movement. There is a link with worry and tension, but not with the number of stressful events.
- Brown SBRE, Brosschot JF, Versluis A, Thayer JF, Verkuil B (2020). Front Neurosci 14:564123. doi:10.3389/fnins.2020.564123. 6 people: methods without laboratory calibration work but find on average 11.4 episodes with 2.8 reported.

Bottom line: without a movement correction heart rate does not distinguish stress; with it, it distinguishes weakly.

### 2.4. Time of day, posture, caffeine

- Bowman C, Huang Y, Walch OJ, et al. (2021). *A method for characterizing daily physiology from widely used wearables.* Cell Rep Methods 1(4):100058. doi:10.1016/j.crmeth.2021.100058. The daily amplitude of heart rate averages 3.96 bpm (usually 1–6); +0.32 bpm per step per minute; the residual noise is correlated on a scale of about an hour. Caffeine, stress and posture are not in the model and fall into the noise.
- Posture: moving to an upright position in healthy people gives about +10…20 bpm (review data; I did not check a specific work on sitting → standing).
- Caffeine: the meta-analyses found concern HRV after exertion and show no effect; I found no reliable estimate of the acute effect on resting heart rate in this session.

The daily amplitude (~4 bpm) is comparable to the sd floor (3 bpm): an hour at the peak of the rhythm gets z ≈ +1 for no reason.

### 2.5. What Apple Watch gives

- In HealthKit HRV is **SDNN** (`heartRateVariabilitySDNN`), not RMSSD. Measurements are short and rare; Apple writes: "HRV is sampled while you're still, so the number of measurements you see will vary according to your activity level" (support.apple.com/120277). Apple does not disclose the window length.
- Hernando D, Roca S, Sancho J, Alesanco Á, Bailón R (2018). *Validation of the Apple Watch for Heart Rate Variability Measurements during Relax and Mental Stress in Healthy Subjects.* Sensors 18(8):2619. doi:10.3390/s18082619. 20 people, reference Polar H7: agreement of RR intervals >0.9; on average 5 gaps of 6.5 s per recording; under mild cognitive stress RMSSD and HF fall significantly. **SDNN is not named among the changed measures.**
- Shaffer F, Meehan ZM, Zerr CL (2020). *A Critical Review of Ultra-Short-Term Heart Rate Variability Norms Research.* Front Neurosci 14:594880. doi:10.3389/fnins.2020.594880. SDNN and RMSSD need at least 60 s by a strict agreement criterion; ultra-short values are a "proxy of a proxy", norms of different lengths are not interchangeable. Shaffer F, Ginsberg JP (2017), Front Public Health 5:258, doi:10.3389/fpubh.2017.00258 — the same.
- Heart rate: according to the same Apple page, Series 12 and Ultra 4 write heart rate up to once every 5 seconds all day; older ones less often and mostly at rest. This changes the meaning of "minimum over 5 minutes" (see §3.1).
- Night HRV and heart rate of wearables are accurate. Dial MB, Hollander ME, Vatne EA, et al. (2025). *Validation of nocturnal resting heart rate and heart rate variability in consumer wearables.* Physiol Rep 13(16):e70527. doi:10.14814/phy2.70527 (source `[pmc-nocturnal-2025]`): 13 people, 536 nights, Oura/WHOOP/Garmin/Polar against Polar H10. **Apple Watch is not in the work; the work does not speak of "deep sleep as the cleanest baseline"; about WHOOP it says "weighting toward the last slow-wave sleep", not "exclusively".**

Conclusion: a few point SDNN values a day are not enough to judge daytime stress. The project's decision to build the daytime signal on heart rate only is correct.

### 2.6. Night shifts (for flags 9–10)

- Altini M, Plews D (2021). *What Is behind Changes in Resting Heart Rate and Heart Rate Variability?* Sensors 21(23):7932. doi:10.3390/s21237932. 28 175 people, 9 million measurements: after a large amount of alcohol heart rate +6% (d=0.97), HRV −12% (d=0.55); after training the changes are small (heart rate 1.3%, HRV 4.6%); illness is a separate shift.
- Pietilä J, Helander E, Korhonen I, et al. (2018). JMIR Ment Health 5(1):e23. doi:10.2196/mental.9519. 4098 people: alcohol dose-dependently worsens the measures of the first three hours of sleep.
- Natarajan A, Su H, Heneghan C (2020). *Assessment of physiological signs associated with COVID-19 measured using wearable devices* (checked the medRxiv preprint, doi:10.1101/2020.08.14.20175265): in illness breathing and heart rate rise, HRV falls; AUC 0.77 per day with four days of history.

Consequence: the combination "HRV lower, night heart rate higher" is real, but the strongest known cause is alcohol, not yesterday's workout.

---

## 3. Verdict for each formula

### 3.1. Hour heart rate score — **unsupported**

- The idea of taking a lower estimate within an hour is reasonable: it pulls toward rest.
- The minimum is not a robust statistic, and its bias depends on the number of measurements in the bucket. With background recording once every few minutes a bucket holds 0–1 measurements, and the "minimum" is just the measurement. With recording every 5 s or during a workout it is the minimum of ~60. The 30-day baseline mixes both modes.
- `date_trunc('hour', ts)` works in the database session time zone; for zones with a 30/45 minute offset the hour will not match the local one.
- Three buckets (15 minutes) can all fall on one walk.

Suggestion: instead of the minimum — the 20th percentile of all measurements of the hour (or the median of measurements in minutes without steps); an hour is valid with ≥6 buckets of 12. Effect: robustness to recording density. Risk: fewer valid hours on old watches; a new formula version and a baseline recompute are needed.

### 3.2. `hour_z` against the common awake baseline — **unsupported**

- Median and MAD are the right choice.
- Active hours go into the baseline and into today's hour. The deviation of an hour from a "typical hour" reflects movement first of all (van de Ven 2025: uncorrected heart rate distinguishes mental stress with precision 0.02).
- There is no correction for time of day (amplitude ~4 bpm with a floor of 3).
- There is no exclusion of hours after exertion (resting heart rate is raised for up to 3.5 h after a run, Presby 2023).
- Mathematically the macro is correct: NULL with no coverage, protection against NaN/Inf. One subtlety: with `sd <= 0` it returns 0, not NULL (`hourly_stress.sql:5-7`). With a floor of 3.0 this is unreachable, but 0 reads as "normal".

Suggestion (in decreasing order of benefit):
1. Compute z only for "calm" hours: steps per hour below a threshold (starting value 250 steps), no exercise minutes, no workout in this and the three previous hours. Build the baseline from the same kind of hours.
2. A baseline by time-of-day blocks (for example, 4 blocks) with ≥20 calm hours in a block; otherwise the common one.
3. Alternative to items 1–2: a personal regression `heart rate ~ steps/min + active kcal + time of day` over 30 days, z on the residual (a simplified "additional heart rate").

Effect: the flags stop firing on walks and workouts. Risk: fewer evaluated hours; the day coverage threshold has to be recalculated.

### 3.3. Calibration state — **error**

`sample_count` is the number of samples, not days (`personal_baseline_result.sql:8-9`). For `hr_awake` a sample is an hour: 3 hours lift `cold`, 7 hours give `steady`. For HRV and breathing a sample is a single measurement. One night with 7 measurements gives a "steady" baseline, and the MAD of one day is within-day spread, not spread between days.

Suggestion: count distinct local dates with data. `cold` <7 days, `warmup` 7–13, `steady` ≥14 days of 30 (matches the temperature threshold and Oura's practice of "≥5 days" with a margin). Effect: no flags in the first days and after a long break. Risk: new profiles stay without signals longer.

### 3.4. Spread floors — **unsupported**

The values 3.0 / 5.0 / 0.5 / 0.1 were tuned on one person; the document admits it. The HRV floor of 5 ms is set in absolute units, although HRV spread is proportional to the level: at a baseline of 25 ms it is 20%, at 90 ms 6%.

Suggestion: compute HRV in ln (together with the HRV domain), set the floor in ln units. Keep the other floors until checked on the five profiles (§4, item 6).

### 3.5. 8-hour coverage threshold — **unsupported**

- The number 8 is supported by nothing, but the idea of a threshold is right.
- Inconsistency: the threshold counts hours with ≥1 measurement (`hr_coverage.go:71`), while only hours with ≥3 buckets are evaluated. A day can pass the threshold with two actually evaluated hours; it becomes "unmeasured" only with zero such hours (`sustained_hr_load.go:155-161`).

Suggestion: a threshold on the number of evaluated hours and the share of the awake window (for example, ≥60% and ≥8 hours); normalise the load by the number of evaluated hours (see §3.6).

### 3.6. `sustained_hr_load` — **unsupported**

- There are no analogues of the formula "sum of z excesses above 0.5" in the literature. The reference to Oura is inaccurate: Oura marks up only still 15-minute windows.
- The load is a sum, so it grows with day length and coverage: 16 evaluated hours give more than 9 with the same physiology.
- On a MAD scale a quarter of the hours of a symmetric distribution lie above z=0.674. So the 0.5 threshold is exceeded by at least ~25% of usual hours, and a non-zero load is a property of an ordinary day. Estimate for a normal distribution: ~0.2 units per hour, about 3 over 15 hours; with the current sd floor, less. In the #158 sample load >2 occurred on 11 of 34 days.

Suggestion: after §3.2 compute the `share of calm hours with z>1` and the `mean excess, bpm` instead of a sum of z. Keep it switched off for Energy drain (§3.16).

### 3.7. `acute_stress` (an hour with z>2) — **unsupported**

- An hour is not the scale of an acute reaction: it lasts minutes (Presby 2023: up to 30 minutes after the event).
- One hour with high heart rate without movement control is most likely walking, stairs or a workout.
- The z>2 threshold is justified by a reference to an article that does not contain it.
- In #158 the flag appeared once in 34 days, that is, with the current data it almost never fires and distinguishes nothing.

Suggestion: remove the flag from user chips or keep it only for calm hours (§3.2) and rename the key to `resting_hr_spike`. The chip text ("Короткий скачок пульса… Ничего делать не нужно", "A short heart rate spike… Nothing to do") is already honest; only the meaning of the key and the word "stress" in the name change.

### 3.8. `sustained_load` (≥4 hours in a row z>1) — **unsupported**

- The most meaningful daytime flag: a long rise is closer to what Verkuil 2016 and WHOOP describe. But the numbers 4 and 1 have no source, and movement is not excluded: a hike, a flight, heat, fever give the same pattern.
- The SQL is correct: a coverage gap (NULL) breaks the run.
- In #158: 2 of 10 "sick" days and 1 of 17 "ok" days — the direction is plausible, n is small.

Suggestion: compute over calm hours; a run of ≥3 calm hours out of 4 in a row; the text "Пульс в покое был выше обычного несколько часов" ("Resting heart rate was above usual for several hours") without the word "stress" and without the advice "give yourself a break", until there is confirmation on the labels.

### 3.9. `illness_signature` — **confirmed (direction), thresholds without a source**

The combination "temperature higher, breathing faster, HRV lower" agrees with Natarajan 2020. Requiring all three at once makes the flag rare: ≈0.4% of days under independence. Remarks:
- z scales are not comparable between channels (§3.13);
- the flag forces the verdict `rest`, and in the code is described as "rest is medically advised" (`internal/health/labels.go:59`) — this is medical-level wording; the user text ("возможно… следи за самочувствием", "possibly… watch how you feel") is correct;
- in women the luteal phase raises temperature and heart rate and lowers HRV — a source of false positives (a commonly known claim, not checked in this session).

Threshold details are in the illness domain audit.

### 3.10. `recovery_debt` — **confirmed (direction), thresholds without a source, the text attributes a cause**

- The direction is confirmed (Altini & Plews 2021; Pietilä 2018).
- The texts "Вчерашняя нагрузка сказалась ночью" ("Yesterday's load showed up at night") and "Tired from yesterday" name a cause that the data does not distinguish: alcohol gives a larger shift than a workout.
- The flag downgrades the verdict only when the base verdict by `hrv_z` is `moderate` or `push_hard`, that is, when the two HRV scores disagree (z in Energy against z by median/MAD of night measurements). In essence this is a "second opinion" on the same HRV, not an independent signal.

Suggestion: neutral text ("Ночью пульс был выше, а ВСР ниже обычного. Причиной могут быть нагрузка, алкоголь, поздняя еда, начало болезни", "At night heart rate was higher and HRV lower than usual. The cause may be exertion, alcohol, late food, the start of an illness"); one HRV score for both rules.

### 3.11. `parasympathetic_rebound` — **unsupported**

- There is no source. A search for works on "higher heart rate and higher HRV = recovery" in wearable data found nothing.
- Different times are compared: HRV is the night before the day, heart rate is the day itself. In reality the flag means "a good night, then an active day".
- SDNN and heart rate are inversely related: a simultaneous rise of both in one window is atypical.
- The text "организм восстанавливается, а не в стрессе. Ничего делать не нужно" ("the body is recovering, not stressed. Nothing to do") reassures without grounds; a daytime fever after a good night gives the same pattern.

Suggestion: remove the flag and the text `energy_reason_rebound_addon`. Risk: zero for calculations (the flag does not affect the verdict, only the text).

### 3.12. `illness_stress_flags_v1` — **confirmed**

Removing `illness_signature` when at least one of the three baselines is not `ok` is a sound data quality rule. It depends on fixing §3.3: right now `ok` is reached too early.

### 3.13. z of night channels — **error**

1. **Scale.** The numerator is the median of today's k measurements, the denominator the MAD of individual measurements over 30 days. The spread of a median of k measurements is smaller than the spread of one measurement, so z is understated, and differently: strongly for breathing (dozens of measurements a night), not at all for temperature (one measurement). The threshold "z>1" means different things in each channel and on different nights. `illness_signature` requires three such z at once.
2. **The breathing and temperature window** is the calendar day (`channelTodayWindow`). Day D gets the tail of last night and the start of the next. For HRV this is already fixed with a noon-to-noon window; a comment in the code describes the problem, but the fix is applied to HRV only.
3. **The HRV 23–09 filter** goes by the hour in the timestamp text, not by sleep: morning measurements at 7–9 after waking (including breathing sessions) count as "night" ones; with a shifted schedule the real night ones are lost.
4. **HRV is SDNN** of ultra-short windows, not RMSSD (§2.5).

Suggestion: reduce each channel to one value per night (median of measurements inside main sleep; the sleep window already exists in `WakeTimeForDate`), compute the baseline and MAD over night values; HRV in ln. Effect: comparable z, the threshold 1 gets the same meaning. Risk: flags 9–10 will fire more often (z will grow); the thresholds will have to be checked on data again.

### 3.14. Load thresholds for illness (1.5 / 2.0; 1.25×) — **unsupported**

- There is no source.
- A "strong" load ≥2.0 is an ordinary value (§3.6; 11 of 34 days in #158, precision for a "bad day" 0.36).
- The "usual activity" context = steps and kcal ≤1.25× baseline is a crude daily correction: an hour of brisk walking raises the load without raising daily steps by 25%.

Suggestion: a threshold in personal percentiles (load above the 90th percentile of one's last 60 days) instead of the absolute 1.5 / 2.0; after §3.2 the daily activity context is no longer needed.

### 3.15. Headline `stress` — **unsupported**

- Two "sleep" signs (sleep <6.5 h and awake time >0.5 h) give the "stress" headline without a single autonomic signal, cap readiness at 65 and output "high stress".
- Awake time >0.5 h per night is an ordinary value for adults (a claim from sleep norms, not checked in this session; see the sleep domain audit).
- `nb >= 2`: the HRV z is computed with an sd from two days — statistically empty. The sd is the population one (divided by n).
- +5 bpm is an absolute threshold, independent of personal spread.

Suggestion: require at least one autonomic signal (heart rate or HRV); a baseline of ≥14 days; heart rate in personal units (z ≥ 1.5 with the floor); name the cause of the ceiling "load on the body" rather than "high stress" (`readiness.cap_stress_headline`). The headline text ("Организм под нагрузкой", "The body is under load") is already correct.

### 3.16. β·load in Energy drain — **unsupported (switched off)**

β = 0.8 and the 0.5 threshold are placeholders, the document says so directly; `stress_drain_enabled = false`. It must not be switched on until §3.2 and §3.17 are fixed: right now the load is mostly movement already accounted for in active kcal, that is, double counting. The Energy metric text "Активность и стресс его расходуют" ("Activity and stress spend it") with β off describes something that is not in the calculation.

### 3.17. Validation rubric — **error**

1. **Double vote.** "Sleep onset latency" and "awake time" are computed from one field `sleep_awake` (`internal/storage/stress_validation.go`, `computeSleepChannel`); only the filter `sleep_total > 0` differs. The "≥2 votes" threshold is met by one correlation r ≥ 0.1.
2. **Direction of time.** The `sleep_*` of the same date d as the load are taken. Sleep of date d is the night that ended on the morning of d, that is, *before* the load day. What is checked is "bad sleep → higher daytime heart rate", while the document states "daytime load → worse sleep".
3. **HRV by calendar day** (`SUBSTRING(date,1,10)` plus hours 23–09): day d+1 gets measurements of two nights.
4. **Power.** At n=30 and r=−0.30 the 95% interval ≈ −0.60 to +0.07 (Fisher transform); with zero relationship r ≤ −0.3 comes up in about 5% of windows. With ≥15 HRV measurements the interval is even wider.
5. **Repeated checking.** The report is recomputed on every morning notification check, and the notification fires on the first "validated". Sliding windows overlap, but there are about 12 independent windows in a year; the chance of at least one false "validated" is tens of percent.
6. **Confounding.** A workout raises daytime heart rate and lowers HRV the next night (Presby 2023; Altini & Plews 2021). A negative correlation will "confirm" the formula even if it measures only movement.
7. **Rejecting self-report (§4.5).** The concern about after-the-fact rationalisation is fair, but all the literature on stress in daily life uses self-report as ground truth; the app already has morning check-ins and the "Stress" context button. Night HRV is not an independent truth for "stress" but one more autonomic measure.

Suggestion: do not use the rubric in its current form to enable β. Replace it with a partial correlation (or regression) of the load with next-night HRV, controlling for the day's active kcal and exercise minutes; a window of ≥90 days; a threshold on the confidence interval (upper bound r < 0) rather than the point estimate; one check a month on a non-overlapping window. Separately — comparison with labels (§4).

### 3.18. Justification in `STRESS_MEASUREMENT.md` — **outdated (inaccurate references)**

| Claim of the document | What is in the source |
|---|---|
| §4.2: z scale "per literature [mdpi-rmssd-2025]" | Hannon 2025 has no z scales |
| §3: "MDPI sensors 2023 review" on preferring RMSSD and 5 minutes being sufficient | the link leads to Li et al. 2023 in *Int J Environ Res Public Health* (not Sensors); it is a descriptive review, it sets no minimum length; it notes itself the weaker link of HRV with stress in daily life |
| §3: "nocturnal HRV (deep sleep) is the cleanest baseline", "Whoop uses last SWS exclusively" | Dial 2025 does not claim this; WHOOP — "weighting toward the last slow-wave sleep" |
| §1: block quote from [degruyter-2025] | not confirmed verbatim from the abstract; the general conclusion (no disclosed formulas and validations) is confirmed |
| §2, §3, §7: Apple HRV is RMSSD | Apple gives SDNN |
| §2: Apple HRV "only in Breathe, after exertion, occasionally at night" | Apple: "sampled while you're still"; the schedule is not disclosed |
| §3: Oura — "15-minute windows with deltas, not a score" | 15-minute windows are confirmed; Oura shows zones, measures only when still, the validation is not published |
| §4.6: "minimums remove postural noise", "the personal baseline absorbs habitual caffeine" | there are no sources; posture gives +10…20 bpm and lasts for hours |
| §4.5: "morning HRV is external truth" | see §3.17 items 6–7 |

After 2025, Siepe 2025, Rosenbach 2025 and van de Ven 2025 appeared — all three argue against reading uncorrected heart rate or a ready-made score as "stress". The document should be updated with these works.

---

## 4. What to check on our own data

Labels: morning check-ins (great / ok / meh / sick), context answers (`stress_context`, `poor_sleep_context`, `travel_context`), illness marks. All comparisons are within a profile, then pooled over five.

1. **Share of movement in the current flags.** For each hour with z>1 and z>2: steps and exercise minutes in that hour and the three previous ones. Expectation: most such hours are active. If the share of calm ones is <30%, §3.2 is confirmed on our own data.
2. **Base rate.** Per profile: share of days with `acute_stress`, `sustained_load`, load >1.5 and >2.0; distribution of load by day. Check why `acute_stress` occurred 1 time in 34 in #158: whether the sd floor is acting (share of days where MAD-sd <3 bpm).
3. **Old and new score against labels.** Variants: (a) current; (b) calm hours only; (c) calm hours plus time-of-day blocks; (d) personal regression residual. Measure: AUC and precision/recall for "day marked as stress" (context button) and for "meh/sick" the next morning. Acceptance criterion: the variant's AUC is above the current one in ≥4 profiles of 5 and ≥0.60; otherwise the daytime signal stays descriptive ("resting heart rate above usual") with no conclusion about stress.
4. **Naive baseline.** The same AUC for "active kcal of the day" and "night heart rate of the next night". If the new score is no better than the naive ones, it adds no information.
5. **Recording density.** On days with dense heart rate recording, thin the measurements to one per 5 minutes and compare `hour_hr` by minimum, by 20th percentile and by median. A robust score changes <1 bpm.
6. **Floors and scale of night channels.** Distributions of MAD-sd by profile for heart rate, HRV (in ms and in ln), breathing, temperature — at the level of night values. The share of nights with z>1 in each channel should be close to 16%; currently noticeably less is expected for breathing.
7. **`recovery_debt` and `illness_signature`.** Share of firings in the window ±2 days of illness marks against other days; for `recovery_debt` — separately days after workouts, after "alcohol" marks (if any) and without causes.
8. **`parasympathetic_rebound`.** Number of firings over all history and what was on those days (steps, workouts). Expectation: active days after a good night.
9. **Headline `stress`.** Share of firings on the two sleep signs only; comparison with the check-in of the same morning for the variants "as now" and "an autonomic signal required".
10. **Rubric.** Recompute r(load, next-night HRV) controlling for active kcal over the whole history of each profile, with intervals. If the partial correlation is indistinguishable from zero, β stays off.

The volume of labels is small (in #158, 34 rows for one profile). Until ~100 labelled days per profile the conclusions are preliminary; thresholds should not be changed on them.

## 5. Wording for a wellbeing app

- Name what is measured: "resting heart rate above usual", "load on the heart". Remove the word "stress" from metric and reason names: "Stress" (`metric_presentation.yml`, concept `stress`), `readiness.cap_stress_headline` ("высокий стресс", "high stress"), "Stress score checked" in the operator notification.
- Do not name a cause that the data does not distinguish ("yesterday's load", "recovery, not stress"). List the possible ones: movement, heat, caffeine, alcohol, lack of sleep, the start of an illness, excitement.
- Do not give advice on a single daytime flag. Advice only when it coincides with night signals or repeats over several days.
- Keep the caveat about lack of data (already there: "пульса записано слишком мало", "too little heart rate was recorded") and do not show 0 instead of "not measured" (already so).
- Do not write "rest is medically advised" even in comments and severity keys; the app makes no diagnoses.

## 6. Open questions and confidence

- **High confidence:** uncorrected heart rate does not distinguish stress from movement; the link of ready-made scores and HRV with felt stress in daily life is very weak; the errors of the rubric (double vote, direction of time) and of calibration counting — they are visible directly in the code.
- **Medium:** the estimates of the base rate of flags. The theoretical calculation diverges from the small #158 sample; a measurement is needed (§4, item 2).
- **Medium:** the benefit of time-of-day blocks — the amplitude of 1–6 bpm is individual, for some people the correction will give nothing.
- **Low:** that any variant of the daytime signal on Apple Watch data will predict felt stress. The best published result with a thigh accelerometer is recall 0.32. A realistic goal is the descriptive signal "resting heart rate above usual", not a stress detector.
- **Not checked in this session:** the full text of Doherty 2025 and the Firstbeat white paper; Garmin documentation on skipping measurement during movement; norms of night awake time; the acute effect of caffeine on resting heart rate; the effect of cycle phase; the journal version of Natarajan 2020. I read Verkuil 2016 from the abstract only.
- **Debatable:** rejecting self-report as ground truth. Self-report is noisy and biased, but night HRV answers a different question ("was there autonomic load"), not "was there stress". If the product needs stress specifically, it cannot be checked without user labels.
- **Dependencies on other domains:** the ln transform and the SDNN/RMSSD choice (HRV), illness thresholds, sleep thresholds in the headline.
