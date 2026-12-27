# Plan: each metric is computed in one place

**Revision 2 · Approved 2026-12-27 · In progress**

## Goal

Each metric has one rule in dbt and one stored value. Screens, reports, texts, MCP and other calculations only read it. A night is counted as soon as it is clear that the person has woken up; new data updates it and everything that depends on it.

**Done when:**

1. The sleep duration, falling asleep, waking and "night is over" of every night are stored in one place, and all parts take them from there.
2. After waking, no part waits for noon or 18:00 to show or count the night. Noon remains only as the day boundary in the sleep balance.
3. A chart opened from a tile contains the number on that tile.
4. The "usual level" of a metric is the same on all screens, in reports and in texts.
5. The old calculations are deleted. A check in CI does not let through new code that reads the source data by a side path.
6. There is one deploy, at the end.

**Not included:** the recovery score formula, the energy reserve formula, new screens, an app release. The recovery score may change only where the night itself changes.

## What there is now

Measured on four profiles over 90 days (28 September – 26 December).

| What | Repeats in the code | Visible in the data |
|---|---|---|
| Heart rate on the tile and on its chart | Tile: median of the night. Chart: average resting heart rate for the day | **Every day.** A difference of 3 bpm or more: 85 of 89, 39 of 72, 15 of 19, 14 of 21 nights; for the first profile 10 bpm on average. HRV works the same way |
| Night duration | Sent by the phone, and computed from the stages of the main device | **Yes.** More than 15 minutes: 2 of 90, 27 of 79, 3 of 68, 3 of 52 nights, up to 7 hours |
| A night without a row in the shared table | Then each part takes a fallback value in its own way | 1, 7, 26 and 18 nights |
| Waking | Three rules, one of them recomputed in nine places. While the next night is unknown, energy and stress take 07:00 as the time of getting up | Differ by more than 15 minutes: 1 of 68, 1 of 35, 0 of 10, 4 of 15 |
| "Night is over" | Three clocks: waking, noon, 18:00 | **Every morning** |
| "Usual level" | At least ten rules: 7, 28 and 30 days, mean and median | From the code: night heart rate has three visible variants |
| Daily resting heart rate, HRV, oxygen, breathing | One device, the average of all devices, or the average of all points | From the code, not measured |
| Exercise, calories, distance per day | Main device or maximum | **Not a single difference.** We merge them, the numbers will not change |

Already computed in one place: steps, recovery score, sleep quality, load, daytime stress.

## Solution

### Calculation order: no cycles

```mermaid
flowchart LR
  A[Ingest: records and phone marks] --> B[Sleep intervals by device]
  B --> C[Night: grid_sleep_days]
  C --> D[Over: grid_night_state]
  S[Steps by exact time] --> D
  C --> E[Energy, stress, recovery, norms]
  D --> E
  E --> F[Screens, reports, texts, MCP]
```

Every arrow goes only forward. Sleep intervals do not depend on whether the night is over: until the episodes from the phone have arrived, they are reconstructed from the stages, as now. All calculation paths (data ingest, catch-up, full, parallel) pass through the same "night is ready" step before the dependent calculations. The day-by-day recovery, which now runs in parallel, waits for this step.

### One row per night: `grid_sleep_days`

- `night_hours`, `nap_hours`, `total_hours` remain different quantities: night, nap, total.
- `sleep_at`, `wake_at`: the start and end of the same record from which the duration is computed. Each can be unknown separately; 07:00 and 22:00 are no longer substituted as fact.
- `method`: `stages` (from stages) or `sent`. For `sent`, only the `night_sleep_total` of the same device is taken. If there is only a total for the whole day, it is stored as `total_hours`, and the night remains unknown.
- If there is no row yet, for example for a new profile, the night is computed on the fly by the same macro, not by the old fallback rule.

### One "night is over" rule: `grid_night_state`, macro `night_state_v1`

The night is over if at least one of these is true:

1. 30 minutes have passed since waking and there were steps **after** it (by exact time, not by hour);
2. it is already no shorter than this person's usual night;
3. noon has come, and the sleep ended at least 30 minutes ago (a fallback for when there are no steps);
4. its day has passed.

Two different things are stored: when the night was first recognised as over, and when its data last changed materially. The second one decides whether a clarification is needed in the notification, so a repeated sync or noon itself do not produce an extra message. The "this is the same night" mark is also kept across the move to the new version.

Once a minute the server checks the open night: time passes even without new data. If the person fell asleep again and data about it has arrived, the night is reopened and updated as a whole. A report that has been sent is not rewritten.

The phone's "complete/incomplete" mark remains only in data ingest. The 18:00 deadline is removed. Whether a past night can be included in the norm is decided by a separate record quality attribute: a fragment of a night will not get into the norm.

### What to recompute when a night changes

A new night D changes: the end of the waking period of D−1, D itself, the following days in the norm and device selection windows, the balance up to D+13. The list is written to the journal together with the change, including for old dates and for time-triggered events.

### Sleep balance

A day still runs from noon to noon, otherwise a nap would be counted twice or lost. But a night that is over enters the current day at once as a preliminary part; at noon the full period replaces it entirely.

### One value and one norm

- **Night** heart rate, HRV, breathing, oxygen, temperature: `grid_device_nights`. The tile and the chart take the same thing.
- **Daytime** resting heart rate, HRV, oxygen, breathing: one device per day by one rule. Averages over all devices and direct averages over points are deleted. For HRV and breathing this is a new rule: devices are averaged now.
- **Norm:** one stored norm per metric, device and day, with the method, the number of nights and the freshness. Night heart rate and HRV show the same norm from which recovery is computed; the recovery formula, its samples, windows and methods do not change. For the others: median of the past 28 days, at least 10 values.
- Resting heart rate for the day and heart rate in sleep remain different metrics with different names.

### Ban on side paths

A test in CI holds a short list of places that are allowed to read the source sleep records, the phone mark and the daily source values. Any other access, in Go, in dbt or in a database view, fails the build. The old derived tables also fall under the ban. The ranges of available dates, the conditions for deleting stale scores and the profile graph models are also moved to the shared data. A second test takes one night and verifies that all readers (Today, Sleep, chart, report, MCP, balance, day conclusion, texts) give the same number.

## Order of work

Each step: a separate PR, with its own tests. Nothing goes to the server until the end.

| No. | Result | Performer | Depends on |
|---|---|---|---|
| 0 | Snapshot of the current answers of all readers on a copy of the data | sonnet | – |
| 1 | Data ingest: a live correction always outranks history, in the same way for the night total, stages and periods; history completes an incomplete night but does not replace a complete one from any device | main model | 0 |
| 2 | Night: new fields of `grid_sleep_days`, duration norm, `grid_night_state`, a single "night is ready" step in all calculation paths, recompute journal | main model: order and data contract | 1 |
| 3 | Waking and falling asleep: energy, stress, night heart rate, report times, usual sleep time, getting-up detection | sonnet | 2 |
| 4 | Readiness: recovery, tiles, illness, balance, observations, patterns, report and notifications, texts | main model: dbt and notifications; sonnet: readers | 2 |
| 5 | Duration: MCP, day-by-day recovery, comparison with the usual night and its view in the database, text context, day conclusion | sonnet | 2 |
| 6 | Tiles and charts, daily values and sums, latest values | sonnet | 2 |
| 7 | One norm for all screens and texts | main model: macro; sonnet: readers | 4, 6 |
| 8 | Removal of old code, ban on side paths, documentation | sonnet, acceptance by the main model | 3–7 |
| 9 | Full recompute on a copy, comparison with the step 0 snapshot, rehearsal of deploy and rollback, review of the whole branch | main model | 8 |

Steps 3–6 run in parallel, each with its own files. The fix from PR #565 is part of steps 1, 2 and 4, and is not merged separately.

## Verification

| What | How |
|---|---|
| Morning: woke at 8, data arrived at 8:15 | Test by the minute: before and after 8:30, without steps, with more sleep afterwards, with a late sync |
| No waiting for noon | A night recognised as over by 9:00 gives the same answers at 13:00 with the same data |
| Time zones | UTC+10, UTC−8, clock changes |
| History against live data | Another device, a delayed correction, a resent upload |
| All calculation paths | Day-by-day, catch-up, parallel and full give identical rows |
| Night and nap | A night with a nap; only a nap; only a total |
| Notifications | Noon without new data, a resent upload, a restart: not one extra; real additional sleep: one clarification |
| Gaps | Thinned data does not worsen scores and does not create alarms |
| Summary | A "before – after" table for each profile, all changes explained |

## Risks

- **Visible numbers change.** Most of all the heart rate chart, the "usual level" and the nights where the phone's total differed from the stages. I show the "before – after" table before the deploy.
- **Full history recompute and a new schema version.** The last recompute of this kind took 46 minutes. The schema changes while the service is stopped, as in a normal deploy. The new calculations are prepared next to the old ones, and a profile switches to them as a whole, so that old and new numbers do not mix. Do not overlap with the nightly database backup.
- **App.** Fields are only added, no release is needed.
- **Rollback:** the previous release will not start on the new schema version by itself. So I prepare, and rehearse on a copy, a separate step that restores the schema version, views, calculations and affected input data. Without a successful rehearsal I do not deploy.

## Limits of the approval

Agreement with the plan permits code, tests, PRs and work on a local copy. Merge and deploy: one separate question at the end, together with the "before – after" table. The question about reprocessing the nights that the server wrongly left incomplete goes there too.

## Addendum (revision 3) · approved 2026-12-27 · In progress

An audit of all indicators except sleep. Code reading; the first three rows are checked against a local copy of the data (from 2026-09-01), the rest are not verified on data.

| No. | Indicator | What differs | Single place | Check |
|---|---|---|---|---|
| 10a | Readiness | history and trends take the score without limits, "Today" with limits | `grid_daily_readiness.display_score` | differ on 5 of 105, 11 of 47 and 1 of 11 days, by up to 14 points |
| 10b | Energy reserve | `energy_snapshots` and the grid | hourly grid | end of day: 7 of 108, 7 of 107, 0 of 63, 72 of 107 days, by up to 42 points |
| 10c | Daily sums and averages from several devices | "hours first" and "largest" | one source choice | active energy and exercise: no differences; averages not checked |
| 10d | "More active than usual", score of the "Activity" section | three norms | hour-by-hour comparison in the grid | code |
| 10e | Score of the "Recovery" section and readiness | daytime and night values | night values | code |
| 10f | Temperature and breathing | warning by day, tile by night | night series | code |
| 10g | "Usual workout" | 3 past ones and up to 5 over 180 days | one macro | code |
| 10h | Chart statistics on the web | the browser adds up devices | `metric_summary_v1` | code |
| 10i | MCP | workout boundaries by UTC; today's incomplete day in records and averages | profile time zone, complete days | code |
| 10j | Latest load value | does not know the fallback norm for short history | the same rule as on the screen | code |

Steps 7–9 cover these rows too; there is still one deploy.

### Three more items from the scientific audit · approved 2026-12-27

| No. | What | Rule |
|---|---|---|
| 10k | Texts about a weekly shift of temperature and breathing | different for a rise and a fall, name the common causes |
| 10l | Card colour | colour only for a change larger than the person's own day-to-day spread (one SD, at least 7 days); before, 1 % was enough |
| 10m | Norm of the experimental indicator in the admin panel (`z45`) | at least 14 past days instead of 2 |

Not included, needs a separate check on history: `illness_signature` from a single night; heart-rate load against the norm of the same hour.

## Progress · 2026-12-27

All steps go as commits of one branch, not as separate PRs: there is one deploy, and the steps touch shared files.

| Step | State | Commits |
|---|---|---|
| 0 | done: 90-day snapshot of five profiles | tool outside the repository |
| 1–4 | done | 08dbe4d1, 515e6ea7, ad5ec430, 5dcea1fb |
| 5, 6 | done | 74159ff9, d5c2bdd2 |
| 10a, 10j | done | c9f521cf |
| 10b | done | 3ca6183f |
| 10c | done, except the remainder below | d5c2bdd2, ceb26730 |
| 10d, 10e | done | a0326157 |
| 10f | done | ceb26730 |
| 10g, 10h, 10i | done | 33a1ca76, ad8907e2, 8b0f7b59 |
| 10k, 10l, 10m | done | fab2875f |
| 7 | done | b7ceeaef |
| 8 | done | 41950592 and documentation |
| 9 | before and after compared on a copy of five profiles; rollback rehearsal in progress | f474e81f, dc66d645, f9632f9f |

**Codex check, round 1 (all the branch code): 13 findings**

- Fixed with tests: 1 and 3 (stages from history in disputed uploads), 2 (a repeat of the same night by an ordinary upload), 4 (readiness and nap of a device without stages), 5 as far as the sleep balance goes, 6 (time without sleep moves the past day), 7 (today's waking is taken into account at once), 8 (usual sleep in the day conclusion), 9 (cards and latest sleep values), 10 (date of the night in the profile time zone), 11 (a night without the nap in the summary).
- Rejected: new complete history replaces old (as intended); days older than a week are not recomputed by themselves (grid rule); 12 and 13 concern only the offline catalog, the product does not read it.

**Round 2 (only the round 1 fixes): 7 findings**, all fixed with tests: a long stage on the boundary, a nap and stages from the losing history, a repeat of an incomplete night, a nap of a device without stages in the day total, the balance of the neighbouring day and of recent dates, latest sleep values that are not in the raw data.

**Third check** (Antigravity, only the night ingest): 4 findings. One fixed with tests: a sleep is replaced as a whole, not stage by stage. Three rejected: the phone sends every night of the last week whole, so removing or refusing stages on each ordinary upload brings a risk of losing data, while overlapping stages are joined and are not counted twice (checked on all overlapping nights of the last half year).

**Found by the comparison:** the headline kept its own usual value; the heart-rate chart was empty for a person without night values. Both fixed.

**Differences from the plan**

- There is no separate `grid_night_state` table: the end of the night and the usual duration are in `grid_sleep_days`.
- The "night is over" moment is derived only from the data, so once a minute the server recomputes nothing and only looks whether it has come.
- The profile graph models and the `sleep_duration_reference_v1` view stayed on the old rule. The product does not read them, and the graph is turned off on the server. The check in CI keeps them in the list with this note.
- The "7 values" tiers are left where ten cannot be collected: the same day of the week over 12 weeks, and the hour of activity.

**Left as is, known**

- VO₂max in the "Heart" section is a trend: the last 3 values against the mean of 30 days. It is measured too rarely for a usual value.
- Fixed afterwards (guidance rule 4): the "Sleep" section and the cards compared with the 30-day average, and "Activity" counted today's incomplete day.
- The main page query weights heart rate and temperature by the number of measurements of different devices.
- The "the record is not confirmed yet" texts remain in the code, but can no longer reach the reader.

