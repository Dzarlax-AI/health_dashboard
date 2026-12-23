# Scientific audit of methods — summary

**Status:** first pass completed 2026-12-08. Six domain reports (Fable), independent checks against the code and against the literature (Opus). No code was changed. Any formula change happens only with the owner's decision on each one (plan full-dbt-migration §11, item 5).

## Totals in numbers

| Domain | Formulas | Confirmed | Not substantiated | Error | Outdated |
|---|---|---|---|---|---|
| [Baselines and statistics](baselines-statistics.md) | 34 | 15 | 10 | 9 | 0 |
| [Sleep](sleep.md) | 42 | 17 | 19 | 5 | 1 |
| [Load and Energy](load-energy.md) | 22 | 5 | 11 | 5 | 1 |
| [Stress](stress.md) | 18 | 3 | 11 | 3 | 1 |
| [Illness](illness.md) | 25 | 12 | 7 | 5 | 1 |
| [HRV, resting heart rate, readiness](hrv-rhr-readiness.md) | 21 | 6 | 10 | 4 | 1 |
| **Total** | **162** | **58** | **68** | **31** | **5** |

"Not substantiated" means there is no source and no validation of our own; it is not necessarily wrong.

**Checks:** [against the code](verification-code.md) — 47 claims, 42 confirmed, 5 partially, 0 refuted. [Against the literature](verification-literature.md) — 106 citations in the reports: 91 confirmed, 14 partially, 1 not confirmed, none invented. Claims about the project's citations: 34 of 42 confirmed, 2 refuted. No report's main conclusions are refuted; the weakened wordings are listed in the literature check.

## Priority 1 — cross-cutting errors (found independently by several reports, confirmed against the code)

1. **The nightly cleanup of outliers beyond 3σ erases illness signals** (`internal/storage/quality_audit.go`, every night at 03:00). Points more than 3σ from the 30-day mean are marked `suspect` and drop out of all baselines and detectors forever (`quality='ok'`). A feverish night gets marked with a probability of ~60–90%, SpO₂ 88% — always; an episode is eaten away night after night, while the baseline SD narrows. It also affects weight and VO₂max, and the first days of a new device. The 3σ rule is absent from the cited sources. The only channel that survives such a night is night heart rate in `illness_suspicion`.
   *Direction:* do not exclude physiologically possible deviations from the detectors; keep the hard limits of `quality.go` (confirmed), and use "suspiciousness" only as a mark for baselines, not for signals.
2. **Baselines are computed over individual samples, not over nights/days** (`personal_baseline_result.sql`, `personal_baseline.go`, stress calibration). The warm-up is "ready" after 1–2 nights; the spread includes within-night noise, so z is understated. Window boundaries are compared as text (the time zone is ignored).
   *Direction:* first collapse the samples into one value per night (a "noon to noon" window), then median/MAD over nights; minimum n in nights.
3. **Baselines too short.** `week_shift` (`min_baseline: 2`) — ~33% false alarms with 2 days; with a full baseline the rule is almost blind to acute illness (it compares a difference of means with the spread of a single day). Readiness accepts a baseline of 2 values (`stddev_pop` understates SD ~1.8×). The `stress` headline also needs only 2 days.
   *Direction:* minimum 7–14 nights; for a weekly shift, compare with the standard error of the mean or use a rule of "N nights in a row above the threshold".
4. **`max_jump` delays the illness signal** (`insight_monitor_v1.sql:47-49`): the first feverish night is declared implausible, and `illness_like` appears only on the third night in the most severe cases.
5. **Mixing of sources and times of day in the inputs.** HRV and resting heart rate for readiness and for `illness_like` are the average over a calendar day across all sources: in the morning only the night, in the baseline night + day; the watch's SDNN and the ring's RMSSD in one average; "today" and the baseline are averaged differently. Hourly averages and sources are averaged 1:1 (an hour with 1 sample weighs as much as an hour with 60).
   *Direction:* a night window, one source (or source+epoch as a cohort), the same averaging for today and for the baseline.
6. **Absolute sleep stage thresholds (deep ≥ 15%, REM ≥ 20%)** penalize Apple Watch's inaccuracy (it underestimates deep sleep by 25–43 min): the sleep quality penalty and Energy's `structure_factor` are on almost every night.
   *Direction:* personal percentiles within a source, or remove.

## Priority 2 — errors and weak points by domain

- **Energy:** the verdict compares the current charge with thresholds derived from end-of-day values (depends on the time of day); verdict frequencies are fixed by construction ("rest" ~65% of days); the coefficient of 0.08 per active kcal was fitted on one profile and drives the charge to 0 for active people; an HRV gate on a single night instead of a 7-day average (Vesterinen 2016 confirmed by the check); a possible morning understatement of the charge by ~40 points when calories are empty — check on the data.
- **Readiness:** the documentation describes a different formula (40/30/30, ratio) — the code has a z model 0.40/0.25/0.35, 70 + 15·Z; "low" is almost unreachable without caps; SDNN without a logarithm; a dead `low_sleep_quality` branch (a condition the data never produces); the Acute Risk label is indistinguishable from noise (~34% triggers).
- **Sleep:** the oversleep penalty as a daily signal is not substantiated (and documentation ≠ code: 9 h versus 9.5/10 h); the "when to go to bed" hint gives 20–45 min less than needed (does not account for falling asleep and awakenings); a night with zero awake time means 100% efficiency; missed nights count as 0 h of "debt" (7 nights without data = 52.5 h); the "> 1.4× → the smaller one" rule breaks on a partial recording; SRI ≥ 75 is taken from non-comparable implementations.
- **Illness:** the menstrual cycle is not accounted for (the second phase moves all channels "toward illness"); SpO₂ weighs as much as a primary signal, the 0.7 pp threshold is within noise; `moderate` gives ~10–14 false days a year with readiness capped at 65 (randomized COVID-RED: specificity 38–50%); two detectors (`illness_suspicion` and `illness_like`) with different rules.
- **Stress:** daytime flags do not separate stress from movement; the word "stress" itself is not substantiated (more honest: "resting heart rate above usual"); validation check with errors (two "votes" from one field, sleep from the wrong night, retry until first success); `parasympathetic_rebound` has no support — remove.
- **Statistics in MCP:** anomalies are computed on the same sample; the resting heart rate "record" is the maximum; period comparison by sums without correcting for days with data.

## Priority 3 — documentation

`SCORING.md`: citations [1], [6], [7]/[25], [10] ("Huang 2024" does not exist), [19], [31], [37], [39] are wrong, as are [2], [8], [20], [33], [36]; "Impellizzeri 2023" is not about ACWR; the description of the readiness formula and of oversleep is outdated (also in `CLAUDE.md`/`AGENTS.md`). `ENERGY_BANK.md`: the critical r at n = 30 is 0.361, "overfitting is impossible" is wrong. `STRESS_MEASUREMENT.md`: Apple provides SDNN, not RMSSD; inaccurate attributions. Editing documentation does not change calculations — it can be done right away.

## What is confirmed

Median and MAD × 1.4826 as a personal baseline; a 30-day window excluding today; the "two days in a row" and "≥ 2 categories" rules for `illness_like`; the hard physiological limits of `quality.go`; resetting the baseline by source epochs (in chips); showing the latest value with its date without mixing it into statistics; the 7 h sleep threshold; the SRI formula; comparing duration within source+epoch+algorithm; priority of Apple Watch over RingConn; resting heart rate as a marker; no single stress score; NULL instead of 0 for unmeasured days; texts without diagnoses.


## Codex review (gpt-6.2-astra, 2026-12-08) — corrections to the summary

Full text: [review-codex.md](review-codex.md). Main points:

- **Refuted:** "the bedtime hint gives 20–45 min less" — the main path already subtracts 15 min and rounds; the formula without a margin is the Go fallback branch. Remove from priority 2.
- **Softened:** the figures "60–90%", "33%", "65%", "10–14 false days a year", "almost every night" are model-based, under independence assumptions; not measured. Acute Risk 34% is the expected share of the label, not the frequency of false advice. The COVID-RED specificity belongs to a different algorithm.
- **Remove from the agenda:** a mandatory logarithm of SDNN, a universal 7-day HRV scheme for Energy, an automatic cycle correction, a mandatory replacement of the stage penalty with a percentile one (instead — remove the effect of stages on the recommendation). Describe the `quality.go` limits as data acceptance limits, not physiology limits.
- **Missed by the audit:**
  - the start of a device epoch by itself creates ~45 h of "sleep debt" in the chip even without gaps;
  - an empty period in the MCP comparison gives −100%; a single missing measurement in readiness can cap the score at 65;
  - "2 categories for 2 nights in a row" allows four different categories, while the explanation shows only today's;
  - moving baselines to nights can silently switch the illness estimator to the daytime one (chosen by larger n); a zero MAD gives `insufficient` before `min_delta`;
  - DST: the cleanup start time shifts (exactly +24 h), wrist temperature can precede the sleep episode;
  - count multiple comparisons at the level of the decision for a person (episodes and days with changed advice), with a chronological run on data "as of the morning".
- **Order of fixes per Codex** (replaces the priority 1 order):
  1. A gap ≠ zero: sleep debt in the chip, MCP period comparison, readiness caps on missing data.
  2. Separate the 3σ mark, admission into the baseline and admission into the current signal.
  3. One comparable observation per wake date (source, method, coverage) for readiness, illness and Energy.
  4. Baselines over eligible dates and a stable choice of estimator; only then `week_shift`, `max_jump`, readiness caps.
  5. Energy at the same phase of the day, without substituting the full daily expenditure in the morning; then turn off the stage penalty and the HRV gate one at a time.

  Before each one — a check on a copy of the owner's history (table in review-codex.md).

## Next steps

1. **Measurements on our own data (read-only).** Each report contains ~10 checks (section 4). The most important first: how many `suspect` dates coincide with illness marks; autocorrelation of night HRV/heart rate; share of days with "outside usual" and with Energy verdicts; how many days have two HRV sources; effect of the cycle phase.
2. **Owner decisions on each item** of priority 1, then 2. Each change means a `formula_version` bump, an entry in `docs/CALCULATION_UPDATES.md`, a full recompute (now ~6 min for 3,500 days locally), and a "what this is based on" block in the explanation.
3. **Documentation (priority 3)** — can be done right away as a separate PR.
