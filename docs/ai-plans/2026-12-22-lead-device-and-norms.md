# Plan: a leading device and a separate norm for each device

**Revision 3 · 2026-12-22 · Approved · Stages 0–3 done, stage 4 in progress**

Base: `origin/main` 81c366b9 (#530, one device for the night and for device-specific readings).

## Goal and boundaries

A person wears whatever they like: only a watch, only a ring, both at once, or switches between them. The metrics must stay honest: compare a device only with itself and do not go empty on a switch.

**Done when:**

1. The value of any device is compared only with the norm of that same device. This applies to night heart rate, HRV, sleep, respiration, SpO₂ and resting heart rate.
2. The norm of the second device accumulates while both are worn. When switching from the watch to the ring, the score does not wait for 7 nights if they were worn together for at least 7 nights in the norm window.
3. One night without the leading device does not change the leader. That night is taken from the other one and compared with the other one's norm.
4. What a device cannot do (the ring does not send HRV) does not count as a gap: no penalty, no alarm, no "нет данных" ("no data") text.
5. For profiles with only a watch, Recovery scores do not change. Any difference is explained by name.

**Not included:** "ring → watch" correction factors, mixing two devices into one value, steps and other sums (they already have their own rule by hour of the day), new screens, an iOS release.

## What exists now

| Metric | Device choice | Norm |
|---|---|---|
| Night heart rate and HRV | anew every night: Apple Watch, other watches, ring | already per device, but only from the nights when it was **chosen** |
| Sleep in Recovery | anew every night; if the watch and ring differ by more than 1.4 times, the smaller is taken | **shared** |
| Sleep balance | episodes of whoever sent them (the longest sleep), ignoring the night's owner | **shared** |
| Night respiration | all devices together | **shared** |
| Night SpO₂ | one per night (#530) | **shared** |
| Resting heart rate | one per day (#530) | **shared** |
| Night owner | watch, **phone**, ring, others | — |

Why a shared norm does harm. On your days with two devices the watch and the ring differ like this:

| | Watch | Ring | Correlation |
|---|---|---|---|
| Night heart rate | 58.9 | 58.0 | 0.85 |
| Resting heart rate | 65.4 | 58.5 | 0.11 |
| Sleep by the sent sum, h | 7.2 | 8.4 | 0.34 |
| Sleep by stages, h | 7.2 | 7.5 | 0.69 |
| Night SpO₂ | 95.4 | 96.8 | 0.12 |

A switch to the ring with a shared norm looks like "sleeps an hour more, resting heart rate dropped by 7". Resting heart rate and SpO₂ cannot be converted from one to the other: the readings are barely related. The extra hour of sleep on the ring is mostly an error of the sum, see the stage 0 results.

The second gap: you wore the ring together with the watch for more than 270 days, but its norm is almost empty, because the watch was chosen on those nights. If you take the watch off, night heart rate will have no comparison for 7 nights.

## How it will work

**1. Observations per device.** For each night the grid pass saves the values of all devices, not only the chosen one. A new table `grid_device_nights`: date, channel (`hr`, `hrv`, `sleep`, `resp`, `spo2`, `rhr`), source, epoch, value, number of points, completeness, whether it is usable.

**2. A norm per device.** The window is unchanged: D-29…D-7, at least 7 nights, 3 of them fresh. The norm is computed over the series of its own device, including nights when a different one was leading.

**3. Leading device**, separately for night and day. Table `grid_lead_device`: date, role, source, reason.

- Night channels for comparison: heart rate, HRV and sleep. Respiration and SpO₂ do not count, otherwise the ring would beat an old watch without these sensors.
- Candidates: devices whose number of usable nights (days) over the last 28 is at least half of the best one. Among them, the leader is the one that can measure more channels, then watch, ring, others.
- A switch happens when another candidate is ahead for 3 days in a row. One night without the watch changes nothing.
- A manual choice is stronger. The `preferred_sleep_source` setting already exists and becomes the choice for the night; the same one will be added for the day.
- A phone does not become the night leader if there is a watch or a ring.

**4. The night's value.** Taken from the leader. If its night is unusable, another device is taken together **with its own** norm. If that norm is not ready, the value is shown but is not part of the score, as now during accumulation.

```mermaid
flowchart LR
  A[Points of all devices] --> B[grid_device_nights]
  B --> C[Norm of each device]
  B --> D[Leader: night and day]
  C --> E[Value and its deviation]
  D --> E
  E --> F[Recovery, energy, illness signal, week shifts]
```

**Examples**

| Case | Now | Will be |
|---|---|---|
| Watch and ring every night | watch | watch, the ring's norm accumulates alongside |
| Watch battery died for one night | ring without a norm, heart rate drops out | ring and the ring's norm |
| Took the watch off for good | 7 nights without comparison, sleep "went up" | ring and its norm right away |
| Ring only | 2 components of 3 | the same, without penalties |
| New watch instead of the old one | 7 nights of accumulation | the same: there were no shared nights |

## Boundary: the phone sends, the server decides

Approved 2026-12-22. The phone sends raw sleep segments of **all** sources and chooses nothing between them. The server determines everything else: segment overlaps, night or nap, wake date, device choice. Then there is one rule for all app versions, and old nights are recomputed without uploading again.

Today this is not so:

| What the phone decides | Where the server uses it | What to replace it with | Stage |
|---|---|---|---|
| Sleep sum `sleep_total` | sleep in Recovery | sleep by stages from `grid_device_nights` | 3 |
| Night and nap: `night_sleep_total`, `nap_total` | night owner and its plausibility, briefing inputs | splitting by segments on the server | 3, for naps 4 |
| Complete episodes only from the source with the longest sleep | sleep balance, night window | segments of the leading device | 4 |

The sent sums and the phone's choice remain a fallback for nights without segments. The app keeps sending them: old fields are not removed, and no iOS release is needed.

The fix in iOS (health-sync #98, the phone computed the overlaps) was closed without merging. Until stages 3 and 4, inflated nights remain in the scores.

## Decisions

Approved by the user on 2026-12-22:

1. **Both worn: the watch leads.** It can do more, it has HRV. This can be changed in settings.
2. **Recompute the whole history** by the new rules, not only new days. Otherwise the charts will break at the deploy date.
3. **Sleep on a night with two devices is taken from the leader.** The "smaller when they differ" rule goes away. On the sleep screen the number will change only where the ring used to win.

## Stage 0 results

Computed on a local copy as of 2026-12-17: four profiles, 3327 nights of different devices. Nights were built from stages by a simplified script, not by the future macro. The median night heart rate matched the working one on 1007 of 1015 nights (within 2 bpm); all 8 differences are with Zepp Life.

**Thresholds.** The rule from revision 1 (more nights, a margin of 3, 3 nights of silence) was rejected: the watch came back in September 2025, but the ring stayed the leader until 2026-01-06. This contradicts decision 1. The new rule (half of the best, 3 days in a row) on the same history:

| Event | Night | Day |
|---|---|---|
| Watch → ring, summer 2025 | 2 Aug | 1 Aug |
| Ring → watch | 21 Sep | 18 Sep |
| Old watch → Ultra | 24 Oct | 25 Oct |
| Returns within 14 days | 0 | 0 |

For Mariia, Olga and Vika the leader does not change even once. The switch lags by 2–3 weeks, but this does not affect the score: while the leader is silent, the value is taken from the other device with its norm.

**Ready night heart rate norm.** From July 2025 to July 2026, 353 nights of 395 have it; 383 will have it. For July–October 2025: 83 of 122, will be 110.

**Thinning.** The watch was removed for 1, 2, 5, 14 and 28 nights in a row, 200 random starts each. Now every night with the ring is left without a norm for a gap of up to 5 nights; with the new rule, none for any gap. The leader did not change even once with a gap of up to 14 nights.

**Night by stages.** For the watch it matches the episode: within 5 minutes on 734 nights of 768, median difference 0. For the ring the episode is split on average into 5 parts without awakenings, so the boundaries are shifted, but the amount of sleep is almost the same: 7.58 h and 7.52 h. The choice of window (its own or the watch's) hardly affects the ring's night heart rate: 0.18 bpm on average. Stages can be used for all devices.

**Device name.** The old watch and the Ultra are different devices, and keeping their norms separate is correct. A renamed watch cannot be recognized from history: the model is stored only for recent sources. The name is what remains; renaming starts the norm anew.

**Finding: inflated sleep sum.** For the ring, on 70 nights of 327 the sent sum is greater than sleep by stages by half an hour or more, sometimes twice as much (2025-09-10: 12 h against 6). It happens less often with watches: 27 nights of 241 for Mariia, 9 of 115 for Vika. That is why in `grid_device_nights` sleep is counted by stages without overlaps, not by the sent sum.

**Not checked:** speed on the full history, and SpO₂, respiration, HRV by the new rule. That is the acceptance of stages 1–4.

## Files and contracts

- **New:** the two tables above, macros `device_nights_v1`, `lead_device_v1`, `device_norm_v1`.
- **Changes in dbt:** `readiness_night_vitals_v1` (all devices; replace its own regular expression with `device_kind_v1`), `grid_night_z_v1`, `insight_candidates_v1` (`week_shift`), a new `readiness_score_v9`.
- **Changes in Go:** `readiness_night.go`, `grid_nights.go`, `grid_writer.go`, `insight_night_series.go`, `completed_night_sleep.go` (`nightSleepSourceRank`), `sleep_duration_balance.go`, `night_baseline.go`.
- **Schema:** contract 45, so new images of the five workers are needed. The migration creates the tables; the owner is the profile's role.
- **Versions:** `ScoreVersion` 9, `gridRuleVersion` 13. Old formulas stay for old records.
- **API:** only new optional fields: the device of a value and the reason for the choice. The released app will skip them.
- **Documents:** `SCORING.md` (also clarify the paragraph about a night without episodes after #530), `CALCULATION_UPDATES.md`, `CLAUDE.md` and `AGENTS.md`.

## Stages

Each stage is a separate PR. Before stage 3 the user sees no changes.

| Stage | Result | Who does it | Depends on | Acceptance |
|---|---|---|---|---|
| 0. Test bench (done) | Numbers for the thresholds and for nights from stages on a local copy of five profiles | main model: the conclusions set the rules | — | table of leader switches, the decision on thresholds recorded here |
| 1. Observations | `grid_device_nights` is written, nobody reads it | sonnet, from a ready schema and macro | 0 | for the chosen device the values match the current ones to the bit |
| 2. Norm and leader | `device_norm_v1`, `lead_device_v1` and their table | main model: math | 1 | for profiles with only a watch the norm equals the current one |
| 3. Recovery | `readiness_score_v9`, night heart rate, HRV and sleep; energy and the illness signal read the same | main model; sonnet writes the tests and the Go/SQL comparison | 2 | criteria 1–5 |
| 4. The rest (without sleep hours on the screen and in energy) | sleep balance, respiration, SpO₂, resting heart rate, week shifts | sonnet | 2; after 3 because of shared files | not a single week shift is caused by a device switch |
| 5. Setting and wording | choice of device for night and day, the caption «по данным кольца» ("from ring data") through server screens; a "По устройствам" ("By device") block on the metric screen | sonnet, haiku for catalog strings | 3 | the manual choice is visible and works; the metric screen shows the lines of both devices with their norms and the leader |
| 6. iPhone widget (added 2026-12-23, contents not approved) | a widget on the Home Screen and on the Lock Screen: the main things from "Today" without opening the app | main model: shared access to the key and cache; sonnet for layout | captions of stage 5; a new app version is needed | numbers equal the "Today" screen; old data shows its date; without sign-in and without network the widget is not empty and does not lie |

Stages 3 and 4 are not run in parallel: both change the grid pass. Another model reviews the finished diff of each stage. The Codex limit renews on December 26; until then Antigravity does the review.

## Verification

Everything below is planned and has not been run yet.

- **One device.** Mariia, Olga, Vika: compare the scores before and after for each day. Differences are acceptable only on nights with an inflated sleep sum.
- **Without the watch.** Your August 2025: 31 nights with only the ring. There is a score for every day, no HRV penalties.
- **Switch.** July and September 2025: watch → ring → watch. The leader changes once in each direction.
- **Thinning.** From nights with two devices, randomly remove the watch for 1, 2 and 5 nights. The score must not disappear, and there must not be more alarms.
- **False conclusions.** The share of days with a sleep or resting heart rate shift in the 14 days after a switch is no higher than usual.
- **Sameness.** Go and SQL give the same thing; a pass over one day equals a pass over the whole history.
- **Speed.** A full recompute of the largest profile takes no more than 20 % longer than now.
- **By eye.** "Today", "Sleep" and the charts on web and iOS for a night with the watch, a night with the ring and a switch day.

## Risks and rollback

- **Past scores will change** on days with two devices. Before the deploy I will show how many days and by how much.
- **Sleep will become shorter on a night with an inflated sum.** This is a fix, but past scores for those days will change for profiles with only a watch too. Criterion 5 is checked for them by name.
- **Few shared nights.** Then the new device's norm accumulates as now; there is nowhere to take a better one from.
- **Volume.** There will be about twice as many rows for those who wear two devices; one row per channel and night.
- **Rollback.** Stages 1–2 change nothing on screen. For stages 3–5 the previous `release.env` and worker images are restored; the history is recomputed back by the previous version. The new tables can be left.

## Approval

On 2026-12-22 the user agreed with the three decisions and asked to start stage 0. Stages 1–5 start after its results. Revision 2 changes the leader selection rule and counts sleep by stages; the user agreed on 2026-12-22 and asked to start stage 1. Merge and deploy of each stage are approved separately. Stage results are written into this file.

**Addition to stage 5 (approved 2026-12-22): the "По устройствам" ("By device") block.** On the metric screen under the chart: a line for each device, its own norm and a mark of which one leads. The server assembles the block, so web and iOS show the same thing.

- The source for night heart rate, HRV, respiration, SpO₂, temperature, sleep and resting heart rate is `grid_device_nights` and `grid_lead_device`. For other metrics there are no per-device norms: the lines are taken from the existing `by_source`, without a norm band.
- If one device wrote during the period, there is no block.
- First check whether the released app can show such a block in a form it already knows. If not, until a new iOS version it will stay only on the web.
- Today the breakdown by source exists only on the web, behind the «Расширенный анализ» ("Advanced analysis") link, and without norms.

### PR 4b: the server counts sleep hours (approved 2026-12-22)

**What was found.** The Sleep screen and energy take the daily total that the phone sent (`sleep_total`). On the copy as of 2026-12-17 it differs from the hours by stages by more than 0.1 h:

| Profile | Period | Nights with stages | Differ |
|---|---|---|---|
| You | 2025 | 332 | 34, of which 21 because a different device was chosen |
| You | 2026 | 310 | 7 |
| Mariia | 2026 | 81 | 26, the device is the same |
| Olga | 2026 | 29 | 8, the device is the same |
| Vika | 2026 | 8 | 1 |

For a single device the total itself differs. Mariia, 2026-12-01: `sleep_total` 7.23 h, segments 7.51 h, `night_sleep_total` also 7.51. Naps in `nap_total` are sometimes zero although there are segments (Mariia, 2026-10-14, 17:14–18:45). One of Olga's eight nights (17 Dec) is incomplete: 2.07 h by segments with the `sleep_outlier` mark. For such nights the sent total remains.

**Decision.** A new table `grid_sleep_days`, one row per date: device, hours of the night, of naps and together, stages, awake time, method. The source is the segments of the device chosen by `night_device_pick_v1`; overlaps are counted once. Sleep belongs to the date when it ended, a nap to its own day. The total, as now, includes naps. If there are no usable segments, the value from `daily_scores` remains.

**Who reads it:** the Sleep screen and daily sleep charts together with the device caption; energy (current, history, grid); briefing sections and sleep quality. `daily_scores` and the calculation of aggregates in dbt do not change.

**Effect.** Sleep hours, energy and the verdict change. The Recovery score may change where low sleep quality lowers or limits it: quality is computed from the same stages. Schema contract 48, workers are redeployed. The table is written by the `baseline` phase, before energy, so all grid layers are recomputed.

**Acceptance.** On a copy of five profiles: a night in the new table equals the night in `grid_device_nights`; every changed value is explained by one of the reasons above; separately, "before and after" tables for energy and scores; the screen and energy read the same row.

### Stage 1 result (2026-12-22)

Table `grid_device_nights`, schema contract 45, grid rule 13, code in `internal/storage/device_nights.go`. The main model wrote it: the main part of the work turned out to be in choosing the approach, not in the volume.

Comparison on a copy of your profile, all history:

| What was compared | Matched to the bit |
|---|---|
| Night heart rate of the chosen device | 1020 of 1028 nights |
| HRV of the chosen device | 499 of 508 nights |

All 17 mismatches are with the watch in summer and autumn 2025. The ring owned the sleep window then, while here the watch is counted over its own sleep window. One of these nights (2025-10-05) was left without HRV: in its own window the watch has fewer than three readings.

- **Speed.** The whole history (9.5 years) takes 12–18 s (the second number is with a busy machine), the worst chunk of 128 days 1.1 s. The first version took 95 s.
- **Sleep.** Counted by stages. Not every recorded night has usable sleep; the reason is written in the row.
- **Other profiles** (copy, all history). Mariia, Olga, Vika: heart rate on 87 of 87 nights, HRV 72 of 72. The demo has no nights with heart rate.
- **Not checked.** Speed in production.
- **Review.** Antigravity, three findings. Two were fixed: readings of an implausibly short or long night no longer get into the table; devices are looked up over the same days as the readings. One was rejected: the boundary of sleep stages longer than 16 hours in western time zones belongs to the shared macro `readiness_night_vitals_v1`, and there is no such data.

**Moved to the start of stage 2** (CodeRabbit comments on #531):

- For a night without stages, the length of the whole episode goes into the `sleep` row, although the table promises sleep by stages. Today only `quality` distinguishes such rows. Fix before the first reader.
- `readDeviceNight` in the test does not check `rows.Err()`.

Both were fixed in stage 2.

### Stage 2 result (2026-12-22)

Macros `device_norm_v1` and `lead_device_v1`, table `grid_lead_device`, `norm_*` columns in `grid_device_nights`, schema contract 46, grid rule 14. Checked on a copy of five profiles as of 2026-12-17, all history.

**Leader.** All six switches matched the test bench to the day: night 2025-08-02, 2025-09-21 and 2025-10-24, day 2025-08-01, 2025-09-18 and 2025-10-25. For Mariia, Olga and Vika the night leader does not change. For Mariia the day leader once switched to Garmin (`Connect`) and back: 2025-03-07 and 2025-04-06. On the test bench the day role was computed only for your profile.

**Norm.** On the same nights the formula gives the current norm: 2018 comparisons, the only difference is in the last bit of the spread. But there are more nights in the table, so the acceptance "the norm equals the current one" is not met literally:

| Profile | Nights with heart rate whose norm is the same | Ready norm now → will be |
|---|---|---|
| You | 1070 of 1197 | 1038 → 1058 |
| Mariia | 13 of 59 | 47 → 48 |
| Olga | 3 of 20 | 11 → 12 |
| Vika | 8 of 8 | 0 → 0 |

Nights that do not take part today are added. For Mariia these are 14 nights, for Olga one: the sent sleep total is too small, but by stages the night is normal. You have 322 nights of 2021–2024 whose stored night has no completeness mark, while the device has one. At stage 3 this will change some of Mariia's and Olga's scores; the difference will be shown by day before the deploy.

**Speed.** The whole history of your profile takes 11.5 s together with the norms and the leader, the norms and leader themselves 0.6 s. A pass over one day gives the same as a full one.

**Review.** Antigravity, one finding, fixed: after months without data, the "three dates in a row" count continued from old dates. This changes nothing on the profiles' history.

Revision 3 (2026-12-22): the section "Boundary: the phone sends, the server decides" was added; the user agreed and asked to close health-sync #98.

### Stage 3 result (2026-12-22)

Formula 9, schema contract 47, grid rule 15; `internal/storage/device_night_reader.go`, macro `night_device_pick_v1`. The arithmetic of formula 8 did not change, only the input data, so there is no separate `readiness_score_v9` macro.

**Differences from the plan:**

- There are no new API fields: the inputs in the score explanation already have the device of a value, and now sleep has it too. The reason for the choice is deferred to stage 5.
- Device nights are written by the `baseline` phase, not `grid`: earlier phases read them.
- The Sleep screen and energy recovery by sleep read the previous sleep hours until stage 4. On a night with an inflated total they may differ from the hours in the score explanation.

**Found along the way.** A stored night is cut off at 12:00. For Mariia, who sometimes sleeps until 14–15 o'clock, this made stages come out 1–3 hours short. Now sleep past noon is counted in full and on the checked nights matches the sent total to within 0.1 minute.

**Scores before and after** on the copy as of 2026-12-17, all history, without the morning limits (illness, lack of sleep):

| Profile | Days with a score before → after | Unchanged | By 1–3 | By 4–10 | More than 10 |
|---|---|---|---|---|---|
| You, all history | 1038 → 1362 | 613 | 284 | 102 | 38 |
| You, 2025 | 260 → 290 | 160 | 74 | 24 | 2 |
| You, 2026 | 295 → 296 | 209 | 82 | 4 | 0 |
| Mariia | 47 → 61 | 2 | 27 | 14 | 4 |
| Olga | 11 → 12 | 1 | 4 | 6 | 0 |
| Vika | 0 → 0 | — | — | — | — |

Reasons for the differences:

- **Sleep by stages instead of the sent total.** In August 2025 the ring sent 12 hours, in fact 6–7; Mariia's watch sometimes sent 1.6–3.5 hours instead of 6.
- **More nights with heart rate and HRV.** Mariia has 14 nights, you have 322 nights of 2021–2024 (stage 2), hence 325 new days with a score. The norm is fuller for this, and the score shifts on neighboring days too.
- **Device switch.** September and October 2025: 27 days without a score now have one, because the second device's norm had accumulated.
- **Losses.** One day, 2021-01-17: sleep of that night exists only from the Pillow app, and it has few nights of its own.

**Without the watch.** August 2025: there is a score on all 31 days, HRV simply does not take part in it.

**Thinning.** The watch was removed for 1, 2 and 5 nights in a row at four places in 2025–2026. The leader did not change once, neighboring days shifted by no more than 7. Of 32 nights without the watch, one lost its score, 2026-02-16: there was no ring that night either. The score of a night from the ring itself differs from the score from the watch by 0–11.

**Speed.** Nights, norms and the leader for your whole history take 11 s, as at stage 2. Reading ready nights is faster than computing on the fly: 1.0 s instead of 11.2 s for the whole history of scores. A full recompute in production was not measured.

**Review.** Antigravity, nine findings. Six accepted: a nap after more than an hour awake was glued to the night; a hole in the table was read as ready; a night that arrived backdated did not change the norms and leader of the following days until a large pass; updating one day could build years of history by itself; the grid lost the night of a device chosen later; a missing sleep in a saved morning was replaced by the daily sum (and separately: protection against an empty series of nights). Three rejected: a repeat of the hash of two receipts is impossible (it contains the version, date and reader); history does not use the sleep presence flag; the sent total of a night with implausible stages stays in the calculation, as in formula 8 (without it about a hundred more of your days would change).

CodeRabbit, seven comments. Four fixed: catalog reading stayed on formula 8 (along with this it turned out that the worker did not know formula 9 and would not have published it; now `TestScoreVersionIsPublishedAndReadByTheWorker` checks this); a break after noon is counted from the last sleep, not from the end of the record; the sent total does not add a midnight summary to its own fragments; an old receipt without sleep keeps the fallback series. Three rejected: the order "a device with stages but without a norm comes after the leader" is deliberate (without a norm there will be no sleep component); a period where no device has a single usable night; nobody reads the HRV quality of the second device.

Full recompute of the owner's profile on the copy: 9.5 minutes, 1362 scores, as in the table.

### Stage 4 result (2026-12-22)

Grid rule 16, device nights 4, pick 2. The schema contract and formulas did not change. Checked on the copy as of 2026-12-17.

- **Respiration, SpO₂, wrist temperature.** The day briefing reads one series of one device: the one the last night is taken from. The history on screen shows its own device for each night.
- **Week shifts.** The rule was run over the whole history: no shifts caused by a device switch remain. The first version itself gave one such shift (2025-10-17: two or three nights of a new watch against a week), so the week norm now needs 7 nights instead of 2, like the other norms. Respiration: there were 13 days with a shift, now 16; the new days come from nights of 2022–2023 that had no value before. Temperature: 5 → 2, the days where the baseline was 2–6 nights are gone. Mariia has no shifts either before or after.
- **Resting heart rate.** The 30-day briefing window is from one device. A window with one device does not change.
- **Sleep balance.** For you, 309 nights since 2021 were counted by the device with the longest sleep (ring, Pillow), not by the leader. Now they are counted by the leader's segments: on average 0.96 hour less before 2024 and 0.56 after. The balance will become lower where the ring overstated sleep. For Mariia nothing changes.

**Not included: sleep hours on the Sleep screen and in energy, naps.** They read `daily_scores`, where the source is chosen when aggregates are assembled, before device nights. A difference from the hours in the score of more than 0.1 hour exists on 7 of 307 nights of 2026 and 23 of 282 nights of 2025. Moving it changes the aggregate contract and recomputes energy, so it is a separate PR.

**Not touched:** the experimental "acute risk" in the admin still takes the daily resting heart rate without accounting for a device switch.

**Review.** Antigravity, five findings. Four accepted: a day without a value in the hourly cache could leave another device in the resting heart rate window (the window is read from `grid_device_nights`, not from raw points: the "Today" screen does not read them; if the device pass has not yet reached a past day of the window, it stays as it is); while the leader table had not reached today, simply the first model in order was taken, now the last known leader; the 12:00 boundary of the sleep period was computed with a shift on the clock change day; temperature was written also for a night with implausible sleep (there are no such nights on the copy). One rejected: a sleep episode cannot cross noon, and writing checks this (`validateCompletedSleepEpisodeCommitments`).

**CodeRabbit on PR #534.** Two findings fixed. The heart rate and HRV monitor compared yesterday's value of the device leading today with the norm of the one that led yesterday; now the norm is always of the same device as the series (`CohortBaseline`). The resting heart rate window could lose today's value if the device pass had not yet reached today. Not changed: the sleep balance is recomputed by the grid pass (the last dates always, old saved ones inside the recomputed range), no separate mark is needed. What remains: a balance save started before the night update and finished after the grid pass will not notice the change; for recent dates the next pass will fix this. The monitor chart shows each night by its leading device, while the tile shows one series of one device; device captions will appear in stage 5.

### PR 4c: the night of the morning report and a stage that did not occur (2026-12-23)

**Report.** The morning report, the comparison with usual sleep, the daytime message about a changed night and the series of nights for conclusions read the night through `leadNightsSQL`: device and hours from `grid_sleep_days`, that is, the same night as the Sleep screen. The usual duration is computed over the same kind of nights by the previous rule. If the night arrived later than the row was computed, or there is no row, the sent total remains. The `completed_night_sleep` table and the `sleep_duration_reference_v1` view do not change, the schema contract is the same.

**A stage that did not occur.** On 2026-12-12 Vika's watch recorded no deep sleep, and the night's quality disappeared: zero was stored as "unknown". Now in a night with stages a missing stage equals 0 if the device recorded it in the previous 30 days. Withings never recorded REM, for it the value stays "unknown", and 16 nights of winter 2023–2024 are still without quality. In production there are seven such nights: six for Vika (one of them with Zepp Life without earlier nights, it will not change) and one for you, 2024-12-06.

### Stage 6: widget (added 2026-12-23)

Design approved on 2026-12-23: "Horizon", the landscape of the app fills the widget and one value is the large number. The person chooses it in the settings of the widget: energy (the default), recovery, sleep, steps or exercise minutes.

- **What to show.** Small — the main number and one more; medium — the main number, two more and the conclusion of the day; on the Lock Screen — the main number, alone or under the conclusion. The values beside it are the first others of energy, recovery, sleep, so none appears twice. Steps and minutes have no ring: no goal is invented for them.
- **Where from.** The server decides the content: the widget draws `GET /api/screens/widget`, a short form of "Today" made of the same parts, and computes nothing itself.
- **Access.** A widget is a separate program. The app keeps its own key where it is and gives the widget a copy in an App Group Keychain item, so existing installations need no migration and no new sign-in. Signing out removes the copy and the last stored values.
- **Freshness.** iOS decides how often to refresh the widget. The app asks to refresh it after sync. If there is no value for today, the latest one with its date, not zero.
- **Privacy.** On a locked phone the values are hidden if iOS is set that way.
- **Not included:** a widget for the watch and data entry from the widget.
