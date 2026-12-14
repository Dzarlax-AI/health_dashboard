# Science stand — calendar preflight

The preflight audits receipt timing only. It never starts the server, dbt, notification or AI services. It does not estimate scores, advice, or their accuracy.

From the repository root, with Python 3.10+ and psql on the local machine, run

```sh
python3 -B -m unittest discover -s scripts/stand/replay
python3 -B scripts/stand/replay/audit.py --socket "$STAND_SOCKET" --port "$STAND_PORT" \
  --snapshot 2026-12-11 --prior-v5 "$STAND_V5_OUT"
```

Use the Unix socket of a single-profile copy made with copy_prod.sh. The SQL checks the disabled-login marker, uses a read-only repeatable snapshot, and reads only metadata into Python. No external DSN or credentials are required. The optional prior output directory contains nights_s0.csv and nights_presweep.csv. Omitting it leaves previous exposure unknown. Never commit those files.

The calendar uses Belgrade time. The first 32 receipt days are examined for the first 10-of-14 window using dates embedded in non-history JSON metric receipts. The start is bounded by the first live receipt. If the window is absent, prepare.py can retry with all dates. C counts calendar days from the earliest point, including gaps. B_unknown has no usable decision time. Incomplete trailing weeks remain reserved. The schedule audit requires a contiguous dev range of at least 84 days.

The T1–T9 masks operate on normalized synthetic samples in tests. For the schedule audit only T5 and T6 change receipt timestamps, by 24 and 72 elapsed hours respectively. The hash covers all masks and ordered events. Output counts describe mornings with fewer available receipts, without implying any change to decisions.

## Reuse boundaries

Local branch stand/readiness-v5 at ead72a67 contains the historical U7 scripts and storage harness. Its asof.sql applies first-arrival filtering to the latest values. It cannot recover overwritten values. Its dates.sql also includes B deliveries in the median. The current protocol uses only A reports for that median. Do not execute old setup SQL against the source copy.

Before a prospective comparison, freeze the independent sample in Appendix A. An end-to-end run still needs immutable receipt parsing in arrival order, handling of sleep package coverage and revisions, epoch-aware source classification, nightly quality processing and a separate scratch destination. Verify the source checksums and compare decisions against K1–K3. A schedule hash alone cannot establish formula parity.

## Retrospective sensitivity run

The existing snapshot is approved for exploratory analysis including previously examined dates. Independent validation is deferred to a new period. Run this separately from the schedule preflight.

```sh
python3 -B scripts/stand/replay/diagnose.py --socket "$STAND_SOCKET" --port "$STAND_PORT" --snapshot 2026-12-11
```

The tagged Go test uses the marked local copy in read-only mode. No server, scheduled task or outbound notification is started. The wrapper passes the calendar masks to the test and prints aggregate counts only. Use an offline Go module cache.

* Archive check — for each first non-preview morning report, take the latest same-date morning readiness receipt captured at or before preparation. Apply the corresponding retained dbt evaluator to its effective input. Compare the complete published JSON (four fields for v3). No match means unavailable. A match confirms evaluator reproducibility only. It does not identify the actual report payload.
* Night sensitivity — baseline plus 48 variants on selected wake-date observations. T1–T4 and T7 mask both sleep and night channels. T8 changes the observation cohort and scale. T9 models absence of all night data. T5/T6 affect arrival order only in audit.py. Removing daytime samples cannot be evaluated from selected nights. These checks do not reconstruct partial sleep packages or re-run ingress quality classification.
* Readiness uses the current history SQL. Energy counts stale channel inputs before applying the bank and its verdict. Stale inputs and scores on omitted nights fail the test. Paired band counts exclude dates missing either band. LostOnRetained counts scores lost on unmasked dates when the historical baseline changes.
* Eligible90 counts lost scores that could meet the two-component minimum by extending only short vital baselines to the seventh observation, at most 89 days back. It requires three fresh observations in D−20…D−7 and stops at the first observed source, epoch or method change. Hidden boundaries are unobservable. No extended scores or advice are computed. Counts pool repeated masks and can include a date more than once.
* Workout context — count positive-duration workout intervals intersecting each local calendar day once. Recompute reference HR load, its personal thresholds and the existing normal-activity classification. In complete four-day windows compare the current illness classifier with three exploratory variants, all without subjective check-ins. The workout variant treats a recorded workout as high activity on that day and removes that day from the normal-activity count. The signature variant withholds the first illness signature unless the immediately preceding calendar day also has one, leaving the first evaluated window unchanged. The combined variant applies both. Other evidence and thresholds stay fixed. Windows overlap. These counts cannot identify false positives or establish clinical benefit.
* Activity — for each of the last 30 dates truncate resolved step hours at 08, 12 and 18 inclusive. Compare the same numerator with full-day and through-hour historical baselines. Skip dates lacking a comparable pair. Hourly buckets do not reconstruct what had arrived by the minute of the request.

The run never treats prior v5 dates as an independent evaluation. The prospective gate still covers live delivery, complete as-of reconstruction of advice and the full K1–K3 protocol.

## Sleep and readiness sensitivity

The full run of diagnose.py checks a v8 history control, calendar-indexed sleep, median and scaled MAD for night vitals, and both changes together. The calendar variant requires nine observed nights, two older observations and one in the previous six days. Only the tagged test transforms SQL. Control drift or a changed SQL pattern stops the comparison. Paired scores and band changes measure sensitivity, without assessing prediction accuracy.

Run chip_check.sql only on the isolated copy with a read-only session and the selected tenant schema in search_path. For each historical prediction it uses same-epoch pairs in the 180-day window whose entire label horizon ended before the prediction date. The Brier scores compare the saved probability and trailing event frequency. Alert counts use the larger of P80 and the trailing frequency. Adjacent labels overlap, and the archive may contain revisions. This is a retrospective diagnostic.

## Reproduce the additional checks

Run from the repository root with the same socket, port and snapshot as the preflight. No external delivery providers are started.

```sh
python3 -B scripts/stand/replay/diagnose.py --socket "$STAND_SOCKET" --port "$STAND_PORT" --snapshot "$SNAPSHOT" --arrival
python3 -B scripts/stand/replay/diagnose.py --socket "$STAND_SOCKET" --port "$STAND_PORT" --snapshot "$SNAPSHOT" --workers
python3 -B scripts/stand/replay/diagnose.py --socket "$STAND_SOCKET" --port "$STAND_PORT" --snapshot "$SNAPSHOT" --comparisons
python3 -B scripts/stand/replay/diagnose.py --socket "$STAND_SOCKET" --port "$STAND_PORT" --snapshot "$SNAPSHOT" --gates-only
python3 -B scripts/stand/replay/diagnose.py --socket "$STAND_SOCKET" --port "$STAND_PORT" --snapshot "$SNAPSHOT" --illness-variants
```

* Arrival requires local PostgreSQL 18 binaries (override with `--pg-bin`). Only the source is read-only. A separate temporary cluster with a private Unix socket receives selected sleep, heart rate and HRV inputs. It is stopped and removed on exit. The stream retains HRV provenance and ordered corrections, skips identical heart-rate repeats and excludes retired auto-export channels only after verifying they no longer own any relevant points. Uniform shifts by 24 and 72 elapsed hours preserve receipt order. Each cutoff reads a prefix of this single replay. Final parity compares the resulting v8 history scores against a fresh calculation on the original copy. The test exercises delivery reservations independently with simulated completion. It does not replay provider responses, worker latency or the production wall clock.
* Workers requires the same PostgreSQL binaries and the dbt environment at `experiments/dbt_metrics/.venv`. It restores 34 days of sleep and heart channels from earlier receipts, then queues ordinary `all` receipts from the snapshot day in a private cluster. The two schemas use separate tenant roles. One drains the entire queue, the other recreates the handler and coordinator between halves. On the first receipt after the restart, a scratch-only trigger disconnects its own PostgreSQL session before the completion marker commits. A sequence records that the trigger fired. The next pass must find the receipt still pending. Before the first publication in either schema the test requires a daily decision without a false exact match. Each pass checks recovery, sleep and cache obligations, Energy, Today, the real tenant dbt worker through idle and the exact revision returned by Go. The final comparison covers point values, the latest Energy snapshot per day (including drain and restore), cached readiness and version, seven calendar days of readiness (at least one numeric score required) and the Today input hash.
  To reach the Today-only writer, quoted ISO dates in the disposable payloads and epoch boundaries are shifted by calendar days to the current Belgrade day. Queue timestamps retain their original order and age. Use a snapshot in the same UTC offset season, away from local midnight. This is a functional check, not a latency measurement or a replay of an entire daemon crash. No report callback, AI provider or device transport is configured.
* Comparisons render the existing sleep quality and architecture macros. Columns follow the select expressions in sleep_checks.sql. The check-in comparison uses daily aggregates, explicit complete factors and timely answers, with great/ok grouped together. The variation comparison uses complete 14-day windows. The balance shows both the stored arithmetic and capped surplus. Chip phase -1 includes all dates. Other rows select non-overlapping forecast horizons at each possible calendar offset.
* Gates-only skips the expensive workout comparison. Near and Far count newly crossed HR ≥ +1 or HRV ≤ −1 input thresholds once per paired date. Far takes priority beyond 0.25. These are inputs, not illness alerts. Answer and InDate test the availability of a dated Energy snapshot and the age rule, holding other decision inputs fixed. UsableVitals requires a measured night with at least one usable channel. The advice experiment runs the v2 macro with archived daily capacity, default bands, no flags or illness caps. The two-night variant takes the less adverse HRV z of consecutive dates in the same cohort. A missing date breaks the pair. No thresholds are fitted. The raw illness counters describe the control. Use `--illness-moderate` for the paired policy. K3 coverage failures fail the gates-only run.

### Illness confirmation sensitivity

The stand-only adapter feeds the observations and matching cohort dates to
`stand_illness_night_v1`. The classifier, pattern and channel macros are the
same as in the briefing. Each comparison changes only the night HR and HRV
inputs. Other channels, activity and recorded stress flags remain fixed.
Check-ins are omitted. No threshold is fitted and no result is published.

- `control` uses the existing night z and prediction spread.
- `leave-one` takes the least adverse standardized deviation across the
  original window and every deletion of a single baseline night. Each
  deletion must retain seven dates, including three from the last 14 days.
- `min14` requires 14 baseline nights.
- `pair` limits adverse evidence to the weaker of two consecutive nights
  of the same cohort. A gap or device change breaks confirmation.
- `min14-pair` requires 14 baseline dates for both nights.

Read `reference` against the unmasked control. Read each `variant` against
its own unmasked reference. New moderate and high counts include escalations
to high. Lost caps count transitions below moderate. High losses also include
downgrades to moderate. HR/HRV counts are per channel, while near and far
count each date once with priority for far. Mean is the mean of per-run
near rates per 100 dates with at least one usable channel. A missing
denominator is undefined. Always inspect coverage and losses, since a
requirement that removes the evidence can trivially suppress new alerts.

### Sparse wear experiments

Run `diagnose.py` with the same socket, port and snapshot, choosing one option.

- `--illness-sparse` runs control plus four alternatives on the existing masks.
- `--illness-weekly` runs control and all six sparse policies with Monday/Thursday, Saturday/Sunday,
  Monday/Wednesday/Friday, and Friday through Sunday wear schedules.
- `--illness-seven` compares two seven-date rules against control on both sets.
- `--illness-moderate` compares control and `joint-seven` on both sets and
  tests whether same-input evidence can retain a dropped moderate.

These are offline decision scores. Keep the original observation and its
personal z for display. A zero in the experimental score means no support
for escalation and must never be presented as a measured normal value.
The stand does not send advice or modify the production classifier.

`joint` requires both channels to agree on the wake date, taking the weaker
of the two adverse scores. `majority` requires support on at least 12 of
the 23 calendar slots in D−29 through D−7. It uses the 12th largest adverse
difference divided by the spread floor (1 bpm or ln(1.05) for HRV), with
the existing correction for sample size. `joint-majority` requires both
channels. `bounded-mad` also bounds dispersion under missing observations.
For n≥12 the possible median of the full 23 slots lies between observed
ranks n−11 and 12. Take the smallest adverse median and bound each known
absolute deviation by the larger distance to the two endpoints. The 12th
smallest such bound is an upper bound on the complete MAD before scaling.
Fewer than 12 observations cannot confirm an adverse majority.

`joint-seven` takes the weaker of the two seventh-largest standardized
differences. `matched-seven` takes the seventh-largest of the weaker
differences on each shared reference date. Both require three recent dates
per channel and use the same spread floors as majority. These scores do
not estimate the same quantity as the original personal z. Compare the
full-series effects as well as thinning stability before interpreting them.

`signals` counts dates with either night flag. `both` counts dates with both.
`retainedLost` counts dates losing at least one previously flagged channel
while that channel still has a usable observation. `measured` alone is
insufficient to establish that a policy still detects changes.

### Preserving strong restrictions

The seven-date and weekly runs also evaluate `stand_illness_safety_v1`.
Pair each candidate with the original classifier on the same inputs of
the same scenario and day. If the original reports high, preserve high.
In that case `original` shows the original night flags and `union` keeps
both sets of flags. At other levels both use the candidate. Only then join
the full series for comparison. Each invocation is scoped to one profile
and one candidate. No dates, channel values or identities enter the
comparison payload.

- `new`, `lost` and `flags` compare with the policy's own full series.
  A newly flagged channel is counted even when another channel on that
  date already had a flag. Zero additions is sufficient for both the
  near and far limits. A positive count needs a separate distance check.
- `vsRaw` compares restrictions against the current classifier on the
  exact same masked inputs. Every existing high must be retained.
  This does not recover evidence missing from those inputs.
- `rawFlags` counts original night flag dates. `contextOnly` counts the
  subset carrying no candidate warning. Keeping these measurements
  available for context does not prove that a client displayed them.


### Retaining moderate restrictions

`stand_illness_moderate_v1` receives paired classifications and contributing
signal categories, kinds, metrics and strengths. Only the evaluation joins
the unmasked history. `baseline` preserves high with its original flags.
`all` also restores every moderate dropped by the seven-date policy.
Restoring a moderate uses its original flags too. The selected policy
`persistent-resp` requires both a contributing respiratory metric today and
the original objective persistence signal (at least two of three days).
The replay fails on any new restriction, high escalation or added night
channel against this policy's full series. This is a sufficient, stricter
check for the channel distance limits.

- `missing` counts dropped moderates on identical masked inputs. `eligible`
  counts the subset with a moderate or high on the original full series.
- `rescued` counts decisions restored from available evidence. `recovered`
  counts those also restricted on the original full series.
- `new` (moderate/high), `flags` (days with any added night channel) and
  `lost` (restrictions) compare against each policy's own complete series.
  `added` compares against control on the same inputs. Counts pool repeated
  masks and do not represent distinct events or independently labelled cases.


The moderate replay also evaluates the working reader's dbt macros
`illness_joint_seven_v1` and `illness_persistent_resp_v1` on every control
morning. It fails if the working confidence level or either night flag
differs from the selected replay policy. The full reference enters only
after both calculations. Run the two corresponding dbt case tests as well
as the stand cases when changing either macro.


### K3 and delayed mornings

For K3, start each mask with the last available v8 history score from the
preceding 30 dates. This simulates a retained dated value and assumes it is
available to the reader. The test reports the number of such prior scores.
T1 requires dated readiness and Energy on at least 90% of dates, plus 90%
of full-series baseline availability. Active Energy verdicts must reach
95% of full coverage in T1, 75% in T2/T4 and 90% on weekdays in T3.
T7 checks each missing day in the three 21-day gaps for both dated values.
A held Energy verdict expires at an age of three calendar days, even when
the missing input occurs outside a synthetic mask.

The arrival replay reserves each morning again after recomputation to
check duplicate suppression. It does not send anything. The readiness
history comparison covers both score equality and absent dates. The
per-client tests exercise synthetic responses independently of this stream.
