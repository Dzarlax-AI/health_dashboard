# Scientific audit: illness signals and health alerts (`illness` domain)

Base: `origin/main` @ `15015d2e`. Code was not changed. Paths are from the repository root; `dbt/` = `experiments/dbt_metrics/`.

## Key points (by decreasing impact)

1. **Error: the >3σ sweep (`MarkSuspectPoints`) removes exactly the points that are the illness signal.** Points of breathing, wrist temperature, RHR, HRV, SpO₂ farther than 3 SD from the 30-day mean get `quality='suspect'`, and all illness reads filter `quality='ok'`. A feverish night (+1.5 °C at SD ≈ 0.3 °C) or SpO₂ 88% disappears from the calculation after the next run at 03:00, and retroactively. This contradicts the header of `quality.go` ("a sick person with HRV 8 ms is a real signal, do not suppress it"). The sources "Plews 2014, Altini 2021" do not justify the 3σ rule.
2. **Error: the channel baseline is computed from raw points, not from nights.** For breathing and HRV, median/MAD are taken over all samples of 30 days, and "today" is the median of the day's samples. The SD includes within-night spread, so z is understated; the warmup counters (3/7 points) fill up in 1–2 nights instead of 7. For breathing and temperature "today" is the calendar day 00–24, that is, the night is cut at midnight.
3. **Error: `week_shift` with `min_baseline: 2`.** An SD over two days gives a false alert in about 33% of evaluations (about 14% with three days) on pure noise. With a full baseline the rule, on the contrary, is almost insensitive to acute illness: three nights at +3 SD give a shift of the weekly mean of 1.3 SD < 2. The alert is two-sided, while the text is about illness.
4. **The menstrual cycle is not accounted for.** In the luteal phase wrist temperature rises by ≈0.3 °C, RHR and respiratory rate rise, HRV falls (Shilaih 2018, Goodale 2019, Maijala 2019, Alzueta 2022, Altini & Plews 2021) — all channels shift "toward illness" at once. The z ≥ 1.0 thresholds for temperature and `illness_signature` will fire systematically for profiles with a cycle. Cycle data is already in ingest.
5. **SpO₂ is overrated.** It is a `primary` on a par with breathing; the literature puts heart rate first, then temperature and breathing, and SpO₂ does not stand out among early signs. The threshold "0.7 pp below baseline" lies within the device noise (Apple Watch 95% LoA ±2.7–5.9%), the cluster counts the absolute number of readings <94% without normalising by the number of measurements and sums over devices.
6. **The classifier is not calibrated to the base rate.** `low` fires on most days (in the project's own 90-day run `none` is 16–17 days out of 90), `moderate` on about 3% of days without illness ≈ 10–14 days a year with a readiness cap of 65 and `active_recovery`. With 2–4 colds a year this is a PPV of the order of 30–50%; the best specificity in the literature is 63–88%.
7. **Confirmed:** the multi-signal design (breathing + heart rate + HRV + temperature), a personal baseline on median/MAD, the requirement of two days in a row and ≥2 categories in `illness_like` (matches the logic of NightSignal and Apple Vitals), night windows in `insight_night_vitals_v1`, non-diagnostic wording of `illness_reason_*`, hard ranges of `quality.go`.
8. **Two parallel detectors** (`illness_suspicion` → readiness/Energy caps; `illness_like` → inbox/push) use different windows, scores and thresholds and can contradict each other. The second is more correct; the first should be brought to it.

Verdict count (25 registry rows): confirmed — 12, outdated — 1, unsupported — 7, error — 5.

---

## 1. Method registry

| # | What it computes | Where | Constants | Source in code/docs | Claim used |
|---|---|---|---|---|---|
| M1 | Channel score: z = (today − median) / MAD-SD over a 30-day window before the day; "today" is the median of the samples of the day's window | `dbt/macros/illness_channels_v1.sql:15-27`; `dbt/macros/personal_baseline_stats.sql`; `personal_baseline_result.sql`; `internal/storage/personal_baseline.go:163-262,371-389,476-520`; `multi_channel_stress.go:34-50` | 30 d window; MAD×1.4826; SD floors: HR 3.0 bpm, HRV 5.0 ms, breathing 0.5 /min, temp. 0.1 °C; cold <3 points (temp. <14), warmup <7 points or newest point >14 d; HRV only 23:00–09:00, noon-to-noon window; breathing/temp. calendar day | `STRESS_MEASUREMENT.md` §4.1; floors are "best-effort defaults" | **threshold without a source** (floors and counters) |
| M2 | Daily score: z = (value − mean) / SD_pop over `daily_scores` for 30 days | `illness_channels_v1.sql:2-14,28-46`; `illness_evidence.go:192-213` | n ≥ 7, SD > 0, freshness ≤14 d; population SD, no floor | none | **threshold without a source** |
| M3 | Score choice (channel vs daily) | `illness_channels_v1.sql:47-66` | status rank ok>warmup>stale>missing; on a tie the one with larger n, otherwise channel | `STRESS_MEASUREMENT.md:365-369` | internal decision |
| M4 | Breathing signal (primary) | `dbt/macros/illness_metric_signals_v1.sql:4-5,35` | z ≥ 1.5 mild; ≥ 2.0 strong | evidence doc: Natarajan 2020 | "breathing and heart rate rise in illness, HRV falls" |
| M5 | Mean SpO₂ signal (primary) | `illness_metric_signals_v1.sql:6-7,32-34` | mild: z ≤ −1.5 **or** baseline − value ≥ 0.7 pp; strong: z ≤ −2.0 **or** ≥ 1.0 pp; mean over the whole day | evidence doc: FDA Pulse Oximeter Basics | "careful, do not conclude hypoxia"; the thresholds themselves — **without a source** |
| M6 | Low SpO₂ cluster (primary) | `dbt/macros/oxygen_cluster_rows.sql`; `illness_pattern_signals_v1.sql:2-27`; `illness_evidence.go:532-563` | per calendar day: ≥2 readings <94% → mild (contributes); ≥3 readings <92% → strong; sum over all sources | evidence doc: the same FDA item | **threshold without a source** |
| M7 | RHR (support, autonomic) | `illness_metric_signals_v1.sql:8-9` | z ≥ 1.0 / ≥ 1.5 | Natarajan 2020; Hirten 2021 | heart rate rises in infection |
| M8 | HRV (support, autonomic) | `:10-11` | z ≤ −1.0 / ≤ −1.5 | Hirten 2021 | HRV changes before diagnosis |
| M9 | Wrist temperature (support) | `:12-13` | z ≥ 1.0 / ≥ 1.5; baseline ≥14 nights | evidence doc: "optional explanatory signal" | thresholds — **without a source** |
| M10 | Sleep disruption (support) | `:14-15` | z ≤ −1.0 / ≤ −1.5 on `sleep_total` | Cohen 2009; Besedovsky 2012 | sleep and immunity are linked; support only |
| M11 | Daytime HR load and activity context | `dbt/macros/illness_hr_load_v1.sql`; `illness_metric_signals_v1.sql:16,30-31`; `internal/health/illness.go:27-31`; `illness_evidence.go:227-255,459-490` | load = Σ(z_hour − 0.5) over awake hours; mild ≥ 1.5, strong ≥ 2.0 z-hours; context `high` if steps or calories > 1.25 × 28 d mean; does not "contribute" by itself | `docs/ai-plans/2026-06-03-illness-autonomic-prodrome.html` (internal validation) | **threshold without an external source** |
| M12 | Autonomic prodrome | `illness_pattern_signals_v1.sql:28-47`; `illness_evidence.go:421` | 4-day window; (≥2 days of strong load with usual activity and z RHR ≥ 1.0) or (≥3 days and z ≥ 0.8); strong at ≥3 days or z ≥ 1.5 | the same internal doc | **threshold without an external source** |
| M13 | Objective persistence | `dbt/macros/illness_pattern_days_v1.sql`; `illness_pattern_signals_v1.sql:48-57`; `illness_evidence.go:35` | 3-day window; a day counts if there is primary (breathing z ≥ 1.5 or SpO₂ z ≤ −1.5 / −0.7 pp) and support (RHR ≥ 1.0, HRV ≤ −1.0, temp. ≥ 1.0); signal at ≥2 days, strong at 3 | evidence doc | internal decision |
| M14 | `illness_signature` | `dbt/macros/briefing_stress_signals.sql:19-21`; `illness_stress_flags_v1.sql`; `STRESS_MEASUREMENT.md:291-292` | z temp. > 1 **and** z breathing > 1 **and** HRV drop > 1; counted only while all three baselines are fresh | `STRESS_MEASUREMENT.md` §4.3 | **threshold without a source** |
| M15 | Confidence classifier | `dbt/macros/illness_suspicion_v1.sql:17-30` | high: signature, or ≥3 categories + strong breathing + autonomic/temp without a confounder; moderate: breathing + (oxygen or autonomic/temp), or persistence, or prodrome, or strong objective + check-in "sick"; low: any objective category | evidence doc (Natarajan, Quer, Gadaleta) | "converging evidence"; the rules themselves — **without a source** |
| M16 | Safety cap | `internal/health/illness.go:49-72`; `readiness.go:92-93` | high → readiness ≤ 45, action `rest`; moderate → ≤ 65, `active_recovery` | evidence doc | product decision |
| M17 | Monitor tile: personal norm | `dbt/models/insight_monitor_v1.sql`; `dbt/macros/insight_baseline_stats.sql`; `metric_presentation.yml:173-186` | 30 d window before the day; median ± max(1.5 × MAD-SD, min_delta); min 14 values (sleep 7); min_delta: RHR 2 bpm, HRV 4 ms, breathing 0.5, temp. 0.2 °C, SpO₂ 1 pp | `docs/ai-plans/2026-12-06-insights-v2-design.md` §4 | **threshold without an external source** |
| M18 | `max_jump` — "implausible" jump | `insight_monitor_v1.sql:47-49,56` | RHR 12 bpm, HRV 30 ms, breathing 4 /min, temp. 1.5 °C, SpO₂ 5 pp; does not apply if yesterday had the same jump in the same direction | none | **threshold without a source** |
| M19 | `illness_like` | `dbt/models/insight_candidates_v1.sql:14-40`; `metric_presentation.yml:191`; `internal/notify/rule_illness.go` | ≥2 unfavourable categories (autonomic = RHR or HRV; respiratory; temperature; oxygen) today **and** ≥2 yesterday; severity 100, action `rest_day`; the episode closes after 2 quiet days | insights v2 design doc | internal decision |
| M20 | Night means of breathing and SpO₂ | `dbt/models/insight_night_vitals_v1.sql`; `insight_series_v1.sql:20-25` | mean of ok points inside the main sleep window, date = wake-up day | — | — |
| M21 | `week_shift` of breathing and temperature | `insight_candidates_v1.sql:141-169`; `metric_presentation.yml:214-225` | 7 d mean against the mean of the previous 23 d; \|Δ\| > 2 × baseline SD_pop; min_recent 4, min_baseline 2, min_total 9; both directions; severity 40, `easy_day` | `docs/CALCULATION_UPDATES.md:48` ("the same rule as before") | **threshold without a source** |
| M22 | Hard ingest ranges | `internal/health/quality.go:31-61` | HRV 4–300 ms; HR 25–250; RHR 28–150; SpO₂ 70–100%; breathing 4–50 /min; wrist temp. 25–42 °C; BBT 34–39 °C | Shaffer & Ginsberg 2017; Spodick 1992; Avram 2019 | physiologically impossible values |
| M23 | >3σ suspect sweep | `internal/storage/quality_audit.go:172-234,382-391`; `AGENTS.md:376-378` | daily at 03:00 local; last 7 d; \|x − mean\| / SD > 3 on `AVG/STDDEV` of raw points over 30 d (the window includes the checked days); HRV, RHR, SpO₂, breathing, wrist temp., VO₂max, mass | "Plews 2014, Altini 2021" | "3σ is an established threshold" — **not found in the source** |
| M24 | Texts of illness_suspicion and `illness_like` | `internal/health/illness.go:104-123`; `i18n_ru.go:199-203`; `metric_presentation.yml:119-123` | "…похожи на признаки респираторной нагрузки или болезни. Это не диагноз" ("…look like signs of respiratory load or illness. This is not a diagnosis"); "Так бывает в начале простуды. Если самочувствие ухудшается, обратись к врачу" ("This happens at the start of a cold. If you feel worse, see a doctor") | evidence doc: Oura Symptom Radar, WHOOP Health Monitor | non-diagnostic framing |
| M25 | `week_shift` texts | `metric_presentation.yml:128-131` | breathing: "Так бывает в начале болезни или при стрессе" ("This happens at the start of an illness or under stress"); temp.: "Возможны жар, воспаление или гормональные изменения" ("Possible fever, inflammation or hormonal changes") — for both directions of deviation | none | — |

---

## 2. What the literature says

All sources below, unless stated otherwise, were checked by abstract (PubMed E-utilities) or by PMC full text during the audit.

### 2.1. Pre-symptomatic detection of infection

- **Mishra T, Wang M, Metwally AA, et al. (2020).** Pre-symptomatic detection of COVID-19 from smartwatch data. *Nat Biomed Eng* 4(12):1208–1220. doi:10.1038/s41551-020-00640-6. 32 cases out of ~5300 participants; 26 (81%) had changes in heart rate, steps or sleep; of 25 with symptom data, 22 were detected before or on the day of symptoms; in real time — 63% by "extreme rise of RHR relative to personal baseline".
- **Alavi A, Bogu GK, Wang M, et al. (2022).** Real-time alerting system for COVID-19 and other stress events using wearable data. *Nat Med* 28(1):175–184. doi:10.1038/s41591-021-01593-2. Prospective, 3318 participants, 84 infected; alert in 67 (80%), median 3 days before symptoms. The NightSignal algorithm (full text, PMC8799466): mean night RHR (00–07, steps = 0) against the running median of all past nights; red alert — **two nights in a row ≥4 bpm higher**; the baseline is stable after about 7 nights. Specificity 87.7% (12 186 false days out of 87 124 true negatives). Alerts without infection: stress, intense training, alcohol, travel, altitude, vaccination, poor sleep; 1.15 alert days per person against 3.42 for those who fell ill.
- **Quer G, Radin JM, Gadaleta M, et al. (2021).** Wearable sensor data and self-reported symptoms for COVID-19 detection. *Nat Med* 27(1):73–77. doi:10.1038/s41591-020-1123-x. DETECT: 30 529 participants, 54 positive and 279 negative among the symptomatic; AUC 0.80 (symptoms + sensors) against 0.71 (symptoms only). The task is to tell COVID from non-COVID in the **already symptomatic**, not pre-symptomatic screening.
- **Gadaleta M, Radin JM, Baca-Motes K, et al. (2021).** Passive detection of COVID-19 with wearable sensors and explainable machine learning algorithms. *NPJ Digit Med* 4:166. doi:10.1038/s41746-021-00533-1. Without symptoms, all participants: AUC 0.78; only data before the test date: **AUC 0.70**.
- **Quer G, Coughlin E, Villacian J, et al. (2024).** DETECT-AHEAD. *Lancet Digit Health* 6(8):e546–e554. doi:10.1016/S2589-7500(24)00096-7. RCT, 450 participants: based on physiological changes a test was offered to 17% of the group, based on symptoms to 28–34%; of 61 tested, 19 (31%) were positive. The authors speak of "early feasibility" and barriers, not of proven benefit.
- **Smarr BL, Aschbacher K, Fisher SM, et al. (2020).** Feasibility of continuous fever monitoring using wearable devices. *Sci Rep* 10:21640. doi:10.1038/s41598-020-78355-6 (correction: 2022;12:4427). Oura, the first 50 cases; finger temperature rose on average by 0.63 ± 1 °C; "feverish" days before symptoms in 38 of 50, but within a window of up to 45 days before onset and at a non-optimised threshold, without a control group. The authors themselves name cycle phase and circadian variability as sources of variation and do not correct for them.
- **Mason AE, Hecht FM, Davis SK, et al. (2022).** Detection of COVID-19 using multimodal data from a wearable device: results from the first TemPredict Study. *Sci Rep* 12:3463. doi:10.1038/s41598-022-07314-0. Oura, 63 153 participants, trained on 73 cases; detection on average 2.75 days before the test, **sensitivity 82%, specificity 63%**, AUC 0.819; temperature adds 4.9% AUC; accuracy depends noticeably on age and sex.
- **Natarajan A, Su HW, Heneghan C (2020).** Assessment of physiological signs associated with COVID-19 measured using wearable devices. *NPJ Digit Med* 3:156. doi:10.1038/s41746-020-00363-7. Fitbit, 2745 cases; AUC 0.77 for "ill on this day" from physiology; breathing and heart rate rise, HRV falls.
- **Miller DJ, Capodilupo JV, Lastella M, et al. (2020).** Analyzing changes in respiratory rate to predict the risk of COVID-19 infection. *PLoS One* 15(12):e0243693. doi:10.1371/journal.pone.0243693. WHOOP, night breathing: **20%** of cases two days before symptoms, 80% by the third day of symptoms.
- **Hirten RP, Danieletto M, Tomalin L, et al. (2021).** Use of physiological data from a wearable device to identify SARS-CoV-2 infection… *J Med Internet Res* 23(2):e26107. doi:10.2196/26107. Apple Watch, SDNN: what changed was the **amplitude of the circadian pattern** of HRV in the 7 days before diagnosis (P = .01). This is not "HRV below baseline by z"; this work does not directly support a daily HRV z.
- **Grzesiak E, Bent B, McClain MT, et al. (2021).** *JAMA Netw Open* 4(9):e2128534. doi:10.1001/jamanetworkopen.2021.28534. Controlled challenge with H1N1 (n = 31) and rhinovirus (n = 18), Empatica wristband: accuracy up to 92% and 88% before symptoms. Small samples, a research device, isolation in a clinic.
- **Radin JM, Wineinger NE, Topol EJ, Steinhubl SR (2020).** *Lancet Digit Health* 2(2):e85–e93. doi:10.1016/S2589-7500(19)30222-5. Fitbit, 47 249 people: the share of users with raised RHR and longer sleep improves the **population** forecast of influenza-like illness by state. The work says nothing about individual accuracy.
- **Conroy B, Silva I, Mehraei G, et al. (2022).** *Sci Rep* 12:3797. doi:10.1038/s41598-022-07764-6. Garmin + Oura, 9381 people, 491 cases: AUC 0.82, on average 2.3 days before the test; ≥48% data coverage is needed.
- **Systematic review: Mitratza M, Goodale BM, Shagadatova A, et al. (2022).** The performance of wearable sensors in the detection of SARS-CoV-2 infection: a systematic review. *Lancet Digit Health* 4(5):e370–e383. doi:10.1016/S2589-7500(22)00019-X. 12 articles; AUC **0.52–0.92**; **20–88%** of cases are detected pre-symptomatically, 14–1 days ahead; most often a rise in heart rate, then skin temperature and breathing; risk of bias mostly moderate; "evidence at an early stage".

**Consensus.** The signals are real at group level: night/resting heart rate ↑, breathing ↑, skin temperature ↑, HRV ↓, sleep and steps change. The lead is usually 1–3 days, and a noticeable share of cases has no signal before symptoms. Specificity is low: alcohol, hard training, stress, travel, vaccination, lack of sleep give the same shifts. Almost all data is COVID-19 of 2020–2021; there is little data for ordinary colds (Grzesiak; Shapiro A et al. 2021, *Patterns* 2(1):100188, doi:10.1016/j.patter.2020.100188 — changes in influenza are weaker than in COVID). A search found no recent meta-analysis with pooled specificity.

**What changed relative to the project's evidence doc.** The doc relies on Natarajan, Quer, Hirten, Gadaleta. Not considered: Alavi 2022 (the only prospective system with a measured false alert rate), Mason 2022 (temperature as the most valuable additional channel — in the code it is "optional"), Mitratza 2022 (spread of quality), DETECT-AHEAD 2024.

### 2.2. Base rate and the cost of false positives

An adult has a cold 2–4 times a year (Heikkinen T, Järvinen A. The common cold. *Lancet* 2003;361:51–59, doi:10.1016/S0140-6736(03)12162-9; the figure is from the review text, it is not in the abstract — quoted from memory). With 3 episodes of ~5 days each, the prior share of "sick" days is ≈ 4%. At 80% sensitivity and 88% specificity (the best published, Alavi) the PPV of one day is ≈ 0.04·0.8 / (0.04·0.8 + 0.96·0.12) ≈ 22%; at 63% specificity (Mason) about 8%. Hence the requirement of several channels and several nights in a row and the wording "possible causes" rather than "illness".

### 2.3. Wrist temperature and the menstrual cycle

- Apple Watch (S8+, Ultra): a sample every 5 seconds during sleep, one aggregated value per night, baseline after about 5 nights; "not a medical device" (Apple Support 102674 — from a search snippet, the page was not read in full). A search found no independent peer-reviewed validation of accuracy.
- **Shilaih M, Goodale BM, Falco L, et al. (2018).** *Biosci Rep* 38(6):BSR20171279. doi:10.1042/BSR20171279. 136 women, 437 cycles: a sustained wrist temperature shift in 82% of cycles, the early luteal phase **0.33 °C** above the fertile window.
- **Maijala A, Kinnunen H, Koskimäki H, et al. (2019).** *BMC Womens Health* 19:150. doi:10.1186/s12905-019-0844-9. Oura: luteal minus follicular **0.30 °C (SD 0.12)**.
- **Goodale BM, Shilaih M, Falco L, et al. (2019).** *J Med Internet Res* 21(4):e13404. doi:10.2196/13404. Night wrist temperature, heart rate and respiratory rate change significantly across phases (all P < .001); HRV at trend level.
- **Alzueta E, de Zambotti M, Javitz H, et al. (2022).** *Int J Womens Health* 14:491–503. doi:10.2147/IJWH.S341917. Sleeping temperature and heart rate are higher in the mid and late luteal phase, RMSSD lower.
- **Altini M, Plews D (2021).** What is behind changes in resting heart rate and heart rate variability? *Sensors* 21(23):7932. doi:10.3390/s21237932. Between cycle phases: heart rate +1.6% (d = 1.41), HRV 3.2% (d = 0.80); in illness: heart rate +6%, HRV −10%; with alcohol: heart rate +6%, HRV −12%. The authors' conclusion: HRV is a sensitive but non-specific marker.

Consequence: the luteal phase shift (≈0.3 °C) is of the same order as the typical night SD of wrist temperature, and comes with a rise in heart rate and breathing and a fall in HRV. Without a phase correction the multi-signal rule loses channel independence exactly for users with a cycle. Illness and alcohol are indistinguishable by magnitude of heart rate/HRV.

### 2.4. SpO₂ at the wrist

- **Windisch P, Schröder C, Förster R, et al. (2023).** Accuracy of the Apple Watch oxygen saturation measurement in adults: a systematic review. *Cureus* 15(2):e35355. doi:10.7759/cureus.35355. 5 works, 973 patients, Series 6 only: 95% LoA **±2.7–5.9%**, outliers up to 15%; no systematic bias; "outliers should not cause concern in healthy people".
- **Rafl J, Bachman TE, Rafl-Huttova V, et al. (2022).** *Digit Health* 8:20552076221132127. doi:10.1177/20552076221132127. Controlled hypoxia, n = 24: bias 0.0%; individual readings differ from Masimo by up to 6% in the 90–100% range and up to 8% below 90%.
- **Pipek LZ, Nascimento RFV, Acencio MMP, Teixeira LR (2021).** *Sci Rep* 11:18901. doi:10.1038/s41598-021-98453-3. 100 patients with COPD/ILD, r = 0.81 under controlled conditions.
- RingConn: a search found no peer-reviewed validations (SpO₂, HRV, breathing, temperature); for rings there is data only on Oura and research prototypes.
- The FDA "Pulse Oximeter Basics" page cited in the evidence doc was not re-read in this audit.

Consequence: a single reading has an error of about ±3–6 pp, so readings <94% at a true 95–97% are common, and their number grows in proportion to the measurement frequency. A mean over 10–30 readings has a standard error of about 0.4–0.6 pp (my estimate from the LoA), that is, a 0.7 pp threshold is about 1–1.5 SE. The Mitratza review does not name SpO₂ among early signs of infection; night SpO₂ drops are typical of sleep apnoea, altitude, alcohol and a poor fit.

### 2.5. Respiratory rate

Night respiratory rate is the most stable channel within a person (so small shifts are informative: Natarajan 2020, Miller 2020). A search found no published validation of Apple Watch against PSG; for Galaxy Watch the RMSE of the night mean is ≈ 1.1 /min with accuracy falling in severe apnoea (from a search snippet, the article was not read). All works use the **night mean over sleep**, not the calendar day.

### 2.6. Statistics of outliers and thresholds

- **Leys C, Ley C, Klein O, Bernard P, Licata L (2013).** Detecting outliers: do not use standard deviation around the mean, use absolute deviation around the median. *J Exp Soc Psychol* 49(4):764–766. doi:10.1016/j.jesp.2013.03.013 (only Crossref metadata checked). Mean and SD are themselves distorted by outliers; median ± 2.5–3 MAD is recommended.
- Apple Vitals (watchOS 11+): a typical range after 7 nights; a notification when **≥2 night measures** are out of range; the text lists possible causes (Apple Support 120142, from a search snippet). The range algorithm is not published.
- Plews 2014 and Altini 2021, referenced by `quality_audit.go:188-189`: the abstract of Altini & Plews 2021 was checked — there is nothing about a 3σ rule. Plews 2014 was not checked; as far as I know these works are about moving averages of HRV and the "smallest worthwhile change", not about rejecting points.

---

## 3. Verdict for each formula

**M1. Channel score — error** (the median/MAD idea itself is confirmed, the implementation has three defects).
1. *Sampling unit.* For breathing and HRV raw points go into the baseline (`personal_baseline.go:492-510`), while the day median is compared with them. SD = within-night + between-night spread, whereas the statistic "median of a night" has only between-night spread plus a small error. z is systematically understated; the 1.5 threshold is actually stricter than nominal by an unknown factor that differs between people and devices (the number of samples per night differs between Apple Watch and RingConn).
2. *Warmup counters count points, not nights.* `cold < 3`, `warmup < 7` (`personal_baseline_result.sql`) fill up in one night for breathing, in two for HRV. The literature and Apple require about 7 nights. For temperature (one value per night, threshold 14) everything is correct.
3. *Day boundary.* For breathing and temperature the "today" window is the calendar day (`personal_baseline.go:371-376`), the 23:00–07:00 night is split between two dates. For HRV this is already fixed with a noon-to-noon window, in `insight_night_vitals_v1` with the sleep window.

Suggestion: first reduce each night to one value (median of the points in the sleep window or noon-to-noon), then median/MAD over nights; `cold < 5 nights`, `warmup < 7`, `ok ≥ 7` (temperature — keep 14). Keep the SD floors. Effect: z becomes comparable between channels and devices, breathing sensitivity grows; risk — the number of firings on breathing increases, so introduce it together with the revision of M15.

**M2. Daily mean/SD score — outdated.** The project itself moved to median/MAD; here mean and population SD remain at n ≥ 7 without a floor. At n = 7 the SD is understated, the tails are like a t with 6 degrees of freedom: the share of days beyond the 1.5 threshold is about 9% instead of 6.7%. One past illness episode in the window inflates the SD and masks the next (Leys 2013). SpO₂ and sleep rest entirely on this score. Suggestion: median/MAD-SD with a floor (SpO₂ 0.5 pp, sleep 0.5 h), n ≥ 14.

**M3. Score choice — unsupported.** The two scores give z on different scales (MAD over raw points against SD over daily means), while the thresholds of M4–M9 are shared. The comparison `d.n > c.n` sets the number of raw points against the number of days. After M1 and M2 are fixed no choice is needed: one score per metric.

**M4. Breathing, z ≥ 1.5 / 2.0, primary — confirmed.** The role of leading signal agrees with Natarajan 2020, Miller 2020, Mitratza 2022. The threshold numbers do not follow from the literature but are reasonable (one-sided 6.7% and 2.3% under normality). Caveat: breathing alone catches about 20% of cases before symptoms (Miller), so early firing should not be expected.

**M5. Mean SpO₂ as primary with a 0.7 / 1.0 pp threshold — unsupported.** (a) There is no data that SpO₂ is an early sign of colds in outpatients. (b) The absolute rule is joined with z by "or" and lies within the device noise (§2.4). (c) The mean is taken over the whole day, including daytime background measurements. Suggestion: role `support`; night readings only; remove the absolute branch or raise it to ≥ 1.5 pp **and** z ≤ −2. Effect: fewer false `moderate` from the "breathing + oxygen" pair; risk: missing a rare true drop — the M6 cluster covers it after the fix.

**M6. Low SpO₂ cluster — error.**
1. The counter is absolute: the more often the device measures, the more readings <94%. With a true 96% and a reading error with SD ≈ 2 pp, about 16% of readings will be <94%; with 20 readings per night that is three "low" ones without any desaturation.
2. `sum(below_94_count) over ()` adds up devices (`oxygen_cluster_rows.sql:13-14`): two devices on one person double the count.
3. The window is the calendar day, not the night.
4. Readings <92% for a person with a mean of 96% and SD 1.5 are z ≈ −2.7…−5; after the M23 run they become `suspect` and drop out of the count (filter `quality = 'ok'`), so a strong cluster disappears retroactively.

Suggestion: the share of night readings <90% (not the number <94%) from one priority source, at n ≥ 10; a signal if the share is above the personal 95th percentile over 30 nights and at least 10%. Role — `support`.

**M7. RHR, z ≥ 1.0 / 1.5, support — confirmed.** Night heart rate is the most reproducible channel (Mishra, Alavi, Radin, Mitratza). z ≥ 1.0 is softer than in NightSignal (+4 bpm two nights in a row; with an SD floor of 3 bpm that is z ≈ 1.3), but acceptable for a supporting signal. The night `baseline_hr_overnight` is used — correct.

**M8. HRV, z ≤ −1.0 / −1.5, support — confirmed** as support: sensitive but non-specific (Altini & Plews 2021). Caveats: Hirten 2021 shows a change in the circadian amplitude of SDNN, not the daily level; the HRV distribution is right-skewed, z is better computed on ln(HRV) (that is a decision of the HRV/readiness domain, only a note here).

**M9. Wrist temperature, z ≥ 1.0 / 1.5 — unsupported** (the signal is confirmed, the threshold and the lack of a correction are not). Temperature is the most valuable additional channel (Mason 2022: +4.9% AUC; Smarr 2020), its role could be raised. But z ≥ 1.0 at a typical night SD of 0.2–0.3 °C is +0.2–0.3 °C, that is the size of the luteal shift (§2.3): for a profile with a cycle "mild" will be on for a large part of the luteal phase, and together with RHR and breathing. Suggestion: mild at Δ ≥ max(1.5 × SD, 0.4 °C), strong at ≥ max(2.5 × SD, 0.8 °C); for profiles with `menstrual_cycle_start` data — a baseline from the same cycle days ±3 of 2–3 past cycles, or subtraction of a personal phase curve. Effect: fewer false `illness_signature` and `illness_like` for profiles with a cycle; risk: subfebrile episodes <0.4 °C will stop giving a signal by themselves.

**M10. Sleep, z ≤ −1.0, support only — confirmed.** Short sleep by itself happens on ~16% of days, so it must not raise confidence alone — this is how it was done after the negative control in the evidence doc. Remark: in illness sleep more often **lengthens** (Radin 2020 uses "increased sleep"), the "down only" direction catches a bad night, not illness.

**M11. Daytime HR load 1.5 / 2.0 z-hours — unsupported (threshold without an external source).** The idea "heart rate above expected with usual activity" is supported by Mishra 2020 (heart rate anomalies relative to steps), the context check 1.25 × 28 days is reasonable. The numbers were tuned on 1–2 profiles. The load by itself does not raise confidence — that is correct.

**M12. Autonomic prodrome — unsupported (threshold without an external source).** The construction "≥2 days of 4 + raised night RHR" is close to NightSignal (two nights in a row) and conceptually correct. The thresholds 2.0 z-hours, z ≥ 1.0 / 0.8, the 4-day window were not checked anywhere except two profiles. One prodrome is enough for `moderate` and a readiness cap of 65; the same shifts come from alcohol, a flight, lack of sleep and vaccination (Alavi 2022; Quer G et al. 2022, *NPJ Digit Med* 5:49, doi:10.1038/s41746-022-00591-z — RHR above 1 SD in 47% after the second dose). The text ("this happens before an illness or during recovery") is correct.

**M13. Objective persistence, ≥2 days out of 3 — confirmed.** Requiring repetition is the main way to raise specificity (Alavi 2022). Remarks: for past days RHR is taken from the channel score, for today from "picked" (`illness_pattern_days_v1.sql:5`); past days are recomputed from the current state of `quality`, so they depend on M23.

**M14. `illness_signature` (temp. > 1 and breathing > 1 and HRV drop > 1) — confirmed** as a construction: the coincidence of three channels including temperature matches Mason 2022 and Natarajan 2020. With independent channels the chance on noise is 0.16³ ≈ 0.4% of days (1–2 days a year). Caveats: the channels are not independent in the luteal phase (M9) and after alcohol; a single day gives `high` at once, a readiness cap of 45 and `rest`. Suggestion: either raise the thresholds to 1.5, or require two nights in a row for `high`, leaving one night as `moderate`. The comment at `labels.go:59`, "rest is medically advised", should be rewritten: the app gives no medical prescriptions.

**M15. Classifier — unsupported.**
- `low` = any one objective category. With six channels with thresholds of 1.0–1.5 this is, by calculation under independence, about 55–60% of days; the project's own run gives the same (`none` 16–17 days out of 90). The level is uninformative.
- `moderate` for one day (breathing z ≥ 1.5 + any of RHR/HRV/temp. at z ≥ 1.0 or SpO₂): ≈ 0.067 × ~0.45 ≈ 3% of days, that is 10–14 days a year without illness; the project's own run: 3 of 90 days for both profiles. Each such day caps readiness and the action.
- The rules are tied neither to the base rate nor to a measured specificity.

Suggestion: remove `low` from the output (keep it in debug); `moderate` only on repetition (two nights), or strong breathing (z ≥ 2) plus support from another category; `high` — three categories two nights in a row, or signature two nights. Target budget: no more than 6–8 `moderate`+`high` days a year outside confirmed illness. Risk: firing a day late; softened by the fact that the first day can be shown as an observation without a cap.

**M16. Safety cap — confirmed** as a decision under asymmetric error cost (training with an infection is worse than a missed workout). Its correctness depends on M15: right now the cap fires on noise more often than on illness.

**M17. Monitor tile — confirmed.** Median/MAD over night values, a 30-day window before the day (no leakage), minimum 14, a `min_delta` floor — agrees with Leys 2013 and the practice of Apple/Oura/WHOOP. Remarks: the window includes past illness episodes (MAD is robust, this is tolerable); for temperature a `min_delta` of 0.2 °C is small for profiles with a cycle (see M9); bimodality of temperature across phases inflates MAD and lowers sensitivity.

**M18. `max_jump` — error.** The rule declares "insufficient data" for a jump > 1.5 °C, > 12 bpm, > 4 /min if there was none yesterday. The first feverish night gives exactly such jumps. Consequence: the first night drops out; on the second the age-0 tile is already valid, but the age-1 tile remains "implausible" (its "yesterday" was normal), and `illness_like`, which needs both, is delayed until the third night — on the most severe episodes. Suggestion: do not suppress a value if on the same night there is a jump in at least one more category; raise the thresholds to 2.5 °C, 20 bpm, 6 /min. Risk: a single artifact will get through, but one category without a second triggers nothing.

**M19. `illness_like` (≥2 categories, two days in a row) — confirmed.** Matches Apple Vitals (≥2 measures) and NightSignal (two nights), RHR and HRV are merged into one category — correct, they are correlated. Noise estimate under independence: ≈ 3.6% of days with ≥2 categories, two days in a row ≈ 0.13% (less than a day a year); due to common causes (alcohol, heat, cycle) and autocorrelation the real rate will be several times higher — it must be measured (§4). Remarks: the categories today and yesterday do not have to match; severity 100 and `rest_day` are harsh for a rule with an unmeasured PPV; oxygen as an equal category — see M5.

**M20. Night means of breathing and SpO₂ — confirmed.** The main sleep window is what all cited works use. A detail: the mean is sensitive to single SpO₂ outliers, the median is more robust.

**M21. `week_shift` — error.**
1. `min_baseline: 2`: the SD over two points equals |a − b|/2. On normal noise the condition |Δ| > 2·SD holds with probability ≈ 33% (ratio of two normal variables, threshold 1.77); with three points ≈ 14%, with five ≈ 4%. This happens on days 9–13 of data and after a break in wearing, and because of the sliding window the alert stays for several days.
2. `stddev_pop` further understates SD at small n.
3. With a full baseline the threshold compares a seven-day mean with the SD of one day (≈ 4.5 standard errors) and fires only on a weekly shift ≥ 2 SD; three nights at +3 SD give 1.3 SD and there is no alert. The project's evidence doc admits this ("7-day alert smoothing hides acute day").
4. The rule is two-sided, while the texts speak of illness and fever.

Suggestion: `min_baseline: 14`; median and MAD instead of mean and SD; for the illness text only the "above" direction. Alternative — remove the rule: the acute case is covered by `illness_like`, and a slow temperature drift (cycle, season, device change) should not be an illness alert.

**M22. Hard ranges — confirmed.** The bounds are wide and cut off only artifacts. Remarks: wrist temperature 25–42 °C is too wide at the bottom (typically 33–36 °C in sleep; <30 °C means a removed or loosely worn watch), but this is harmless; "HRV 4–300" refers to Apple's SDNN, the same bounds suit a ring's RMSSD. The references Spodick 1992, Avram 2019, Shaffer & Ginsberg 2017 were not checked in this audit.

**M23. >3σ suspect sweep — error.**
1. Removes the illness signal from all illness reads (see "Key points", item 1) and from the baseline; directly contradicts the principle in the header of `quality.go`.
2. Mean and SD are not robust (Leys 2013), and the baseline window (the last 30 days) includes the 7 checked days.
3. Raw points of different contexts are mixed (HRV by day and by night, SpO₂ by day and in sleep) — the other context becomes the "outlier".
4. HRV is right-skewed: good nights are discarded more often than 0.13%; the baseline shifts too.
5. The flag is set once and never removed; history changes retroactively, the calculation for past dates is not reproducible (`pattern_days`, the SpO₂ cluster).
6. `NOW()` in UTC is compared with local date strings.
7. The references to Plews 2014 and Altini 2021 do not support the rule.

Suggestion: do not exclude `suspect` from illness and insight reads (the minimal fix is the filter `quality <> 'impossible'` in these paths); base artifact rejection on context: an isolated point far from neighbouring points of the same night (for example, > 6 MAD-SD from the night median), not from a 30-day mean. Effect: sensitivity to severe episodes returns; risk: single artifacts will get into the night median, but the median is robust to them.

**M24. Texts of illness_suspicion and `illness_like` — confirmed.** "Look like signs of…", "this is not a diagnosis", "if you feel worse, see a doctor" match the framing of Oura/WHOOP/Apple. Improvement: list the non-specific causes (alcohol, hard training, a flight or altitude, a hot bedroom, vaccination, cycle phase), as Apple does and as Alavi 2022 shows.

**M25. `week_shift` texts — unsupported.** "Possible fever, inflammation…" is closer to a medical claim than the other texts, and is shown also for a **downward** deviation; "at the start of an illness" is wrong for a lowered respiratory rate. Separate texts by direction are needed, with the same list of non-specific causes.

**Cross-cutting: two detectors.** `illness_suspicion` (M1–M16) drives the readiness and Energy caps, `illness_like` (M17–M19) the card, inbox and push. The windows (calendar day against night), scores (raw points or mean/SD against night values and MAD), thresholds (1.0–2.0 against 1.5) and the repetition requirement differ. A day is possible with a readiness cap of 65 "due to signs of illness" without an illness card, and vice versa. Recommendation: one core (night values → median/MAD → categories → repetition) from which both the cap and the card are derived.

---

## 4. What to check on our own data

There are few events (five profiles, 2–4 episodes a year each), so the goal is counts and confidence intervals, not p-values. Fix the thresholds before looking at results.

1. **Episode labelling.** Collect for each profile the days with check-in "sick" and manual illness marks; episode = a continuous run ±1 day. Separately mark known non-illnesses: alcohol, flights, vaccinations, hard training (where available).
2. **Event study.** For each channel — night z on days −7…+7 from the start of an episode, the old score (M1/M2) against night median/MAD. Improvement criterion: more episodes with z beyond the threshold on days −2…+1 at the same share of firings outside episodes.
3. **Alert budget.** For each rule (M12, M14, M15 by level, M19, M21) — firing days per year outside episode windows (±3 days) and the share of episodes caught by day 0 and by day +2. Compare current and proposed rules. Expectation: `low` > 50% of days; `moderate` 10–14 days a year.
4. **`suspect` audit.** How many breathing, temperature, RHR, HRV, SpO₂ points with `quality='suspect'` lie in episode windows against the other days; how much z and the confidence level change on those days if they are restored. If the share in episodes is several times higher, item 1 of "Key points" is confirmed on our own data.
5. **z scale check.** Share of days with |z| > 1.5 per channel and profile: with a correct scale about 13%. Much lower for breathing and HRV confirms defect M1.
6. **Cycle.** For profiles with cycle data: mean z of temperature, RHR, breathing, HRV by cycle day; share of firings of `illness_signature`, the temperature category and `illness_like` in the luteal phase against the follicular, before and after a phase correction.
7. **SpO₂.** Distribution of the number and share of readings <94%, <92%, <90% per night for each source; correlation of the counter with the number of measurements; how many days the cluster "contributes" outside episodes. Check whether SpO₂ adds even one caught episode beyond breathing, heart rate and temperature.
8. **`week_shift`.** All firings in history with `n_base` at the time of firing; the share with `n_base < 14`; the share of "downward" firings; how many episodes the rule caught before `illness_like`.
9. **`max_jump`.** How many nights in episode windows got `implausible`, and by how many days this delayed `illness_like`.
10. **Subjective validation.** Morning check-in and wake feedback on the day after an alert against days without an alert (within a profile): an alert should predict worse well-being, otherwise it carries no information even if it agrees with the literature.

---

## 5. Open questions and confidence

- **High confidence:** the defects of M21 (probabilities computed analytically), M23 (follows from the code and filters), M6 (summing of sources and absolute count), the sampling unit and day boundary in M1; the luteal phase shifts (four independent studies).
- **Medium:** the estimates of the false `moderate`/`illness_like` rate — made under channel independence and normality; the real rate depends on autocorrelation and common causes, it must be measured (§4, item 3). The size of the z understatement in M1 depends on the number of samples per night on each device — not measured.
- **Low / debatable:**
  - Almost all the evidence base is COVID-19 in 2020–2021, mostly retrospective, with self-reports; transfer to ordinary colds and to a vaccinated population is not shown. There is no prospective data on the benefit of alerts to a person (DETECT-AHEAD is feasibility only).
  - For RingConn there is not a single peer-reviewed validation; for Apple Watch there is no independent validation of wrist temperature and night respiratory rate. Mixing sources in one baseline (watch + ring) was not examined in this audit and can give steps.
  - The specific numbers in the suggestions (0.4 °C, share <90%, 6–8 days a year) are engineering starting points, not values from the literature; they must be confirmed per §4.
  - Whether a cycle correction is needed as a phase curve or a raised threshold is enough depends on the regularity of cycles in specific profiles; with hormonal contraception and in perimenopause the picture is different.
  - SpO₂ in people with sleep apnoea or at altitude can be a useful context signal; the suggestion to lower its role concerns detecting colds, not the value of the metric in general.
- **Not checked in this audit:** Cohen 2009, Besedovsky 2012, the FDA page, the Oura and WHOOP pages, Spodick 1992, Avram 2019, Shaffer & Ginsberg 2017, Plews 2014; the internal doc `2026-06-03-illness-autonomic-prodrome.html` (only the mention in code); the Apple support pages (120142, 102674) and the Galaxy Watch data are known from search snippets; the "2–4 colds a year" figure from Heikkinen 2003 is quoted from memory.
