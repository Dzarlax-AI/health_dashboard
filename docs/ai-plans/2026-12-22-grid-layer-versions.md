# Plan: recompute the grid history only for the layers that need it

**Revision 2 · 2026-12-22 · Approved, done**

Base: `origin/main` 212c057b (#534). Branch `feat/grid-layer-versions`.

## Goal and boundaries

Today any change to the grid rules raises `gridRuleVersion` and recomputes all layers over the whole history of all profiles (about 40 minutes in production).

**Done when:**

1. Each grid layer has its own version. Changing one layer recomputes it and the layers that read it.
2. Dates without sleep, heart rate and HRV are cheap to process.
3. Stored rows do not change: a full recompute before and after matches, and a recompute of one layer gives the same rows as a full one.

**Not included:** formulas, the order of phases outside the grid, screens, sleep rules.

## Measurements "before"

A copy of the data as of 17 Dec, local PostgreSQL 18, `fsync=off`. Full recompute:

| Profile | Dates | Total, s | Grid, s |
|---|---|---|---|
| health | 4807 | 403 | 311 |
| health_tenant_b | 4105 | 485 | 229 |
| health_tenant_d | 369 | 23 | 16 |

One block of 128 dates (health): the years 2014, 2016 and 2019 take about 5.5 s, the end of 2026 takes 13.2 s.

A block of 2016 has about 9400 queries. Of the 4.9 s of SQL, the window of metrics from raw points takes 1.7 s; illness signs, hints and the Recovery formula take about 0.65 s each.

Dates where the Recovery window has neither sleep, nor night heart rate, nor HRV: health 2819 of 4807, health_tenant_b 3583 of 4105, health_tenant_d 253 of 369.

## Part 1. A version for each layer

The dependencies were derived from the code (who reads which table), not from comments:

| Layer | What it writes | Which layers to recompute with it |
|---|---|---|
| Measurements | `grid_hourly_measured`, `grid_daily_measured` | norms and load, energy, verdict, conclusions |
| Norms and load | `grid_daily_baselines` (except stress), load and night columns | verdict, conclusions |
| Energy | energy columns by hour and day | verdict, conclusions |
| Stress | stress columns, resting heart rate in `grid_daily_baselines` | verdict |
| Sleep | `grid_daily_sleep`, `sleep_duration_balance_snapshot` | Recovery, verdict, conclusions |
| Recovery and illness | `grid_daily_readiness`, `_illness`, `_guidance`, `_inputs`, `_nights` | verdict, conclusions |
| Verdict | `grid_daily_verdict` | none |
| Conclusions | `grid_daily_norm`, `grid_hourly_conclusions` | none |

Revision 2: the verdict writes one row for each daily grid row, and those are created by load and stress. So it depends on them too.

`grid_day_conclusions` is not rewritten: a published conclusion of the day stays as it is.

**When all layers run.** An ordinary recompute of changed dates. A run after a change in an earlier phase (sums, night norms, sustained load). Any case where the saved versions cannot be trusted. `gridRuleVersion` stays as "recompute everything".

**Device nights.** They are written by the `baseline` phase, and a change of their rules (`deviceNightsRuleVersion`, `leadDeviceRuleVersion`, `nightDevicePickRuleVersion`) starts all grid layers. The selective mode is deliberately not enabled here: device nights reach almost all layers, directly or through stress flags, so little could be skipped.

**Shared tables.** Three layers write into the hourly and daily tables. When one layer is recomputed, the columns and flags of the others are set aside and written back by the same queries and in the same order as in a full recompute.

**Interrupted run.** The list of layers is not stored; it is computed each time from the saved and current versions. Layer versions are written in the same transaction as the completion of the run, so a resumed run takes the same list. If a version changed in the middle of a run, all layers run.

## Part 2. Cheap empty dates

1. The window of metrics from raw points is read once per block, not with 34 queries for each date.
2. If the formula's input has no values at all, its result depends only on the input. It is computed once per block and substituted into the other such dates. The rows are written as before, with their own date.
3. First item 1, then a measurement. Item 2 only for formulas where it gives a noticeable gain.

## Journal and the last full recompute

**Introducing the versions does not start a recompute by itself.** While the layer versions equal the current ones (rule 16), the text of the overall calculation version does not change by a single byte. The `_cache_maintenance_v1` journal and its debts are not touched.

Layer versions are stored under a separate settings key. An old server does not read it on rollback and keeps working. On the first run the key is filled if the previous recompute is complete and matches the current version.

**Limitation:** the introduction and the first change of a layer must ship in different releases. In one release the server does not yet know the previous versions and will recompute all layers once.

## Verification

1. A full recompute before and after: all `grid_*` tables, `daily_scores`, `sleep_duration_balance_snapshot` on four profiles, ignoring computation time. First two runs of the old code, to separate its own spread.
2. For each layer: we damage its rows, raise its version and compare with a full recompute. A forgotten dependent layer will give a difference.
3. A test records which grid tables each layer reads and writes, and compares that with the declared list. A new undeclared dependency fails the test.
4. Interruption in the middle of a run and resumption; changed dates go through all layers; rollback to the old version.
5. Measurements "after": a full recompute and each layer separately.

## Expected gain

An estimate by blocks, not a measurement. Stress, verdict or conclusions separately are several times faster than the full grid. Measurements and Recovery gain less: more layers depend on them, or they are the most expensive themselves. On empty years the main gain comes from part 2.

## Result

Measurements and comparison: [“Each grid layer has its own version”](../CALCULATION_UPDATES.md). Full `health` grid 319 → 278 s. One layer: from 0.6 s (verdict) to 188 s (sleep, it pulls Recovery along). The full pass sped up less than the layers: most of the time is taken by dates with data.

## Risks

- **A forgotten dependency** would leave old history without an error. Protection: checks 2 and 3.
- **Fractional sums** read by block may differ in the last digit. If the comparison shows this, that read stays per date.
- **Late corrections** (`grid_pending_settled`). A recompute of one layer does not close them: screens compute these dates on the fly, as now, until the next full pass.

## Order

One draft PR: layer versions, selective recompute, empty dates, tests, measurements, `docs/CALCULATION_UPDATES.md`, `CLAUDE.md`, `AGENTS.md`. Merge and deploy only after separate consent.
