# Sleep serve runbook (unit 0.1b, admin tenant)

This runbook switches the sleep reader of one tenant from the ordinary Go inputs
to the prepared sleep rollout ("Go serve"), verifies the result and rolls it
back. It is written for the `admin` profile (schema `health`) on the OVH host
(`ssh ovh`). Every step that changes production is marked **PROD WRITE** and
needs the owner's explicit approval for that step. Everything else is read-only.

Nothing in this document has been run on production.

## 0. Background and prerequisites

### Paths

`SwitchSleepRollout` has two paths. `sleep_rollout_eligibility` (unit 0.1a)
reports which one applies.

- **legacy-switch.** A publication over `[FROM, TODAY]`, with every date owned
  (a `sleep_rollout_daily` row), every prepared result matching, and no pending
  candidate or mixed work. No row may carry `episode_selection`: the switch
  refuses with "revision-bound selection is pending independent acceptance".
  Dates before `FROM` stay legacy. Dates after `Through` are served when a
  daily row exists.
- **revision-bound.** A projection of at most 14 dates and 1–16 source IDs
  (`sleep_go_projection`). The audit must report `projection_ready=true` and at
  least one verified date. Only the projected dates are served.

### Reader order (why rollback needs two steps on the revision-bound path)

The reader checks, in this order: a projection on the stored publication, then
`HEALTH_SLEEP_GO_PROJECTION_ENABLED` together with the prepared
`sleep_go_projection` setting, then the active publication with
`HEALTH_SLEEP_SERVE_ENABLED`. The revision-bound rollback (`switch -mode off`)
returns to `prepare` but **keeps the projection on the inactive publication**.
Projected dates keep answering from it. The fenced return to ordinary reads
(`rollout_audit ordinary-reads`, §5) removes that projection and the prepared
setting.

### Process flags

| Flag | Server | Operator CLI |
|---|---|---|
| `HEALTH_SLEEP_V2_ENABLED=1` | already set | set for every command |
| `HEALTH_SLEEP_SERVE_ENABLED=1` | needed before a legacy-switch publication serves | needed for `switch -mode serve` |
| `HEALTH_SLEEP_GO_PROJECTION_ENABLED=1` | **leave unset.** With it set, a prepared `sleep_go_projection` already answers reads in `prepare`, without a switch | set only for the revision-bound path. Leave unset for legacy-switch, so a stray setting cannot select the projection |

A server flag change is a `release.env` / runtime-env change plus a receiver
redeploy through the gate (CLAUDE.md, "Deploying Health"). That is a **PROD
WRITE**.

### Required release

The branch `feat/sleep-serve-0-1b` must be merged and deployed before step 3.
Its precondition change routes the readiness explanation comparisons and the
sleep duration comparison through the served sleep path. Without it, the
explanation's "vs yesterday" and "vs usual" figures would use raw inputs while
the score uses served sleep. With serve off the change is a no-op.

### Operator binaries and login

Build `rollout_audit`, `sleep_shadow` and `sleep_rollout_eligibility` from the
**deployed** SHA (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./cmd/...`).
Copy them into `infra-postgres-1` as 0.1a did. Run them there over the local
Unix socket and delete them afterwards.

- `rollout_audit` and `sleep_shadow` connect **as the tenant's restricted
  PostgreSQL role** (`tenants.TenantRoleName(<admin tenant UUID>)`) through a
  single-socket DSN in `ROLLOUT_AUDIT_DATABASE_URL` /
  `SLEEP_SHADOW_DATABASE_URL`, for example
  `host=/var/run/postgresql port=5432 dbname=aistack user=<role> password=<derived> sslmode=disable`.
  The password is derived from the tenant secret. Getting it without printing
  it is an **open question** for the owner. Never put it on the command line,
  where `ps` shows it; use the environment.
- `sleep_rollout_eligibility` is read-only by construction. It can use the
  admin login (`SLEEP_ELIGIBILITY_DATABASE_URL` or `--dsn`).
- Tenant UUID: `SELECT id FROM health_registry.users WHERE username='admin';`
  (read-only).

Read-only SQL below runs as
`docker exec -i infra-postgres-1 psql -U <admin login> -d aistack -v ON_ERROR_STOP=1`,
with every statement inside `BEGIN READ ONLY; … ROLLBACK;`.

Avoid 03:00 UTC (backup cron and `docker system prune`). Prefer a quiet sync
period: the legacy evidence fingerprints every input table, so any ingest
between audit and switch invalidates it (§3).

### Read-only state queries (use them before and after every step)

```sql
BEGIN READ ONLY;
-- Q1: rollout settings
SELECT key, value FROM health.settings
 WHERE key IN ('sleep_rollout_mode','sleep_rollout_publication','sleep_rollout_preparation_window',
               'sleep_go_projection','rollout_transition_v1:sleep','readiness_explanation_enabled',
               'sleep_duration_comparison_enabled')
 ORDER BY key;
-- Q2: owned dates, nights, revision-bound marks, prepared results (last 30 days)
SELECT d.wake_date, d.generation, d.candidate IS NOT NULL AS has_night,
       d.episode_selection IS NOT NULL AS revision_bound,
       d.episode_selection->>'go_projection_owned' AS projection_owned,
       r.generation AS result_generation
  FROM health.sleep_rollout_daily d
  LEFT JOIN health.sleep_rollout_results r ON r.day = d.wake_date
 WHERE d.wake_date >= CURRENT_DATE - 30 ORDER BY d.wake_date;
-- Q3: work that blocks a switch
SELECT (SELECT count(*) FROM health.sleep_rollout_packets WHERE applied_at IS NULL) AS pending_packets,
       (SELECT count(*) FROM health.health_records WHERE processing_status = 'pending') AS pending_records,
       (SELECT count(*) FROM health.sleep_rollout_daily WHERE episode_selection IS NOT NULL) AS revision_bound_rows,
       (SELECT max(wake_date) FROM health.sleep_rollout_candidates) AS newest_candidate;
-- Q4: the newest gap-free run of owned dates ending at its latest date
WITH d AS (SELECT wake_date, wake_date - (row_number() OVER (ORDER BY wake_date))::int AS grp
             FROM health.sleep_rollout_daily)
SELECT min(wake_date) AS run_from, max(wake_date) AS run_through, count(*) AS days
  FROM d GROUP BY grp ORDER BY max(wake_date) DESC LIMIT 1;
ROLLBACK;
```

Expected now (2026-12-06): mode `prepare`, no publication, no preparation
window, no `sleep_go_projection`. Candidates are flowing again; the newest
wake date is 2026-12-05.

## 1. Set the preparation window and rebuild prepared results

**Choose the window.** `FROM` is the first date of the run Q4 reports, or later
(a short first window, for example 7 days, limits exposure). `THROUGH` must be
the tenant-local **today**, and today must already be owned. Wait for today's
packet (Q2 shows today's row) before steps 1–3. Every date in
`[FROM, THROUGH]` must have a Q2 row. A missing date is "unowned" and blocks the
legacy switch; the rebuild cannot create one.

**PROD WRITE** — writes `sleep_rollout_preparation_window` and repairs the
prepared result of each owned date in the window. Each date commits on its
own, and retrying the same range skips dates that already match. It changes no
answer, because mode stays `prepare`:

```bash
docker exec -e SLEEP_SHADOW_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 -e REPORT_TZ=<tenant TZ> \
  infra-postgres-1 /tmp/sleep_shadow \
  --audit-server-schema health --audit-server-tenant <ADMIN_UUID> \
  --audit-server-from <FROM> --audit-server-through <TODAY> \
  --rebuild-server-preparation > rebuild.<date>.json
```

The command logs `repaired N prepared dates` and prints the preparation audit
(`SleepRolloutAudit`, without evidence). Check it, read-only: `expected_dates`
equals the window length, and `matched_dates == expected_dates`,
`unowned_dates == 0`, `missing_results == 0`, `mismatched_results == 0`,
`pending_candidates == 0`, `pending_mixed_batches == 0`,
`failed_mixed_batches == 0`. Rerun Q1: the window setting is
`{"from":"<FROM>","through":"<TODAY>"}`.

If dates stay `missing` or `mismatch`, stop. Rerunning is safe. A persistent
mismatch is a calculation difference and needs investigation, not a forced
switch.

## 2. Eligibility report (read-only)

```bash
docker exec -e SLEEP_ELIGIBILITY_DATABASE_URL infra-postgres-1 /tmp/sleep_rollout_eligibility \
  --schema health --json --assume-flags V2,SERVE --evidence > eligibility.<date>.json
```

Use `--assume-flags V2,GO_PROJECTION,SERVE` to evaluate the revision-bound path
instead. Read `data_readiness.path` and `switch_eligibility.status`:

- `legacy-switch` + `eligible` → §3a.
- `revision-bound` → §3b (needs `sleep_go_projection`, see there).
- `none` → stop, and record the listed reasons for the 0.1d decision table.
  Typical reasons: unowned dates, pending candidates, mismatched results, or
  revision-bound rows present (`revision_bound_rows > 0` in Q3), which block
  legacy-switch.

Open question (owner): the candidates arriving since the iOS fix carry
bundle-only `hk-source-v1-<digest>` source IDs. If the worker marks their days
with `episode_selection`, the legacy switch is refused for the whole tenant, and
only the revision-bound path (≤14 days) remains. Q3 `revision_bound_rows` says
which case applies.

## 3. Audit and switch

### 3a. legacy-switch

1. **PROD WRITE (server env + redeploy).** Set `HEALTH_SLEEP_SERVE_ENABLED=1`
   in the receiver runtime env and redeploy through the gate. Without an active
   publication this changes no answer (§4 trace shows `handled:false`).
2. Audit (read-only), back to back with the switch:
   ```bash
   docker exec -e ROLLOUT_AUDIT_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 -e HEALTH_SLEEP_SERVE_ENABLED=1 \
     -e REPORT_TZ=<tenant TZ> infra-postgres-1 /tmp/rollout_audit audit -node sleep -schema health \
     -tenant <ADMIN_UUID> -from <FROM> -through <TODAY> -out /tmp/audit.json
   ```
   Exit `0` means ready, and `3` means not ready (read `reasons` and `diff`).
   Review `diff`: `mismatched` must be 0.
3. **PROD WRITE — the switch:**
   ```bash
   docker exec ...same env... infra-postgres-1 /tmp/rollout_audit switch -node sleep -schema health \
     -tenant <ADMIN_UUID> -from <FROM> -through <TODAY> -evidence @/tmp/audit.json -mode serve
   ```
   It refuses with `sleep rollout inputs changed after audit` when anything was
   ingested after the audit, and also refuses on pending records or dirty
   legacy dates. Rerun step 2 and step 3 together. The switch locks the 17
   input tables in `SHARE ROW EXCLUSIVE` and fingerprints them in full (every
   `metric_points` tuple included), so ingest waits for that scan. Expect
   seconds to tens of seconds on admin, and do it in a quiet period.
4. Copy `/tmp/audit.json` out as the evidence record, keeping it next to the
   other dated logs in `/root/health`.

### 3b. revision-bound

1. **PROD WRITE (settings row).** Write the projection as the tenant role. No
   command exists for this step; the eligibility report validates it:
   ```sql
   INSERT INTO health.settings(key, value) VALUES ('sleep_go_projection',
     '{"from":"<P_FROM>","through":"<P_THROUGH>","sources":["hk-source-v1-<digest>", ...]}')
   ON CONFLICT (key) DO UPDATE SET value = excluded.value;
   ```
   Limits: at most 14 dates and 1–16 sources, the exact complete/observed source
   set of the days. With the server's `HEALTH_SLEEP_GO_PROJECTION_ENABLED`
   unset, this changes no answer.
2. Rerun §2 with `--assume-flags V2,GO_PROJECTION,SERVE`. It must report
   `projection_ready=true` and `verified_projection_dates ≥ 1`.
3. Audit as in 3a step 2, with `-from <P_FROM> -through <P_THROUGH>` and
   `-e HEALTH_SLEEP_GO_PROJECTION_ENABLED=1` added to the environment. Its
   evidence covers only the projection window and pending packets that touch
   it.
4. **PROD WRITE — the switch:** as in 3a step 3, with the same flags and window.
   A revision-bound publication answers through its projection whatever the
   server's serve flag is. The server env does not need a change.

## 4. Verification (read-only)

1. Trace, with the **server's** flag values in the CLI environment:
   ```bash
   docker exec -e ROLLOUT_AUDIT_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 -e HEALTH_SLEEP_SERVE_ENABLED=1 \
     -e REPORT_TZ=<tenant TZ> infra-postgres-1 /tmp/rollout_audit trace -node sleep -schema health \
     -tenant <ADMIN_UUID> -days 30
   ```
   It prints `briefing`, `readiness_history` and `sleep_summary`, each with
   `handled`, `path`, the per-date `dates` map, `publication` and `elapsed_ms`.
   - Expected: `handled:true`. Dates in `[FROM, TODAY]` are `served` (or
     `projection` on the revision-bound path), and earlier dates are `legacy`.
     The briefing and history path is `mixed` while the 30-day window reaches
     before `FROM`.
   - On a non-eligible date, before `FROM` or outside the projection, the date
     is `legacy`.
   - The trace is a superset for windowed readers: it marks every date loaded
     into the window.
2. Latency: compare each `elapsed_ms` with the same command run before the
   switch (`handled:false`, legacy reader). Also time the HTTP routes as the
   user (`curl -w '%{time_total}'` for `/api/health-briefing`,
   `/api/readiness-history?days=30` and the sleep summary), five calls each,
   before and after. Record median and maximum. The served readiness history
   computes one morning reader per date and is the expected slowest. It is
   bounded by a 5-second snapshot timeout and one concurrent history per
   tenant (`readiness history is already being calculated`).
3. Consistency:
   - The briefing `readiness_explanation` is present, its `displayed` equals
     `readiness_display_score`, and its comparisons use the same served nights
     as the sleep chart.
   - `sleep_duration_comparison` is either consistent with the served night or
     `unavailable`. `unavailable` is the designed outcome when
     `completed_night_sleep` disagrees with a served night.
4. Scenarios to observe (all rehearsed locally in tests):
   - **Late revision.** A new packet for a served date replaces the night after
     it is applied. Q2's generation increases; the trace and summary show the
     new value.
   - **Retraction.** An owned date without a night has an absent night in the
     summary; legacy does not fill it.
   - **Rollback.** See §5.

## 5. Rollback

### 5a. legacy-switch publication

1. Fresh audit (read-only), as in 3a step 2, for the published window
   `[FROM, THROUGH]` from Q1's publication.
2. **PROD WRITE:** `rollout_audit switch ... -evidence @/tmp/audit.json -mode off`.
   Mode becomes `off` and the publication stays stored, inactive. Readers return
   to the ordinary inputs at once, in every process: nothing is cached.
3. Optional **PROD WRITE (server env + redeploy):** unset
   `HEALTH_SLEEP_SERVE_ENABLED`.

### 5b. revision-bound publication (two steps)

1. Fresh audit with the projection window, as in 3b step 3.
2. **PROD WRITE:** `rollout_audit switch ... -mode off`. Mode becomes `prepare`.
   **Projected dates still answer from the projection** kept on the publication.
3. Plan the return to ordinary reads (read-only):
   ```bash
   docker exec -e ROLLOUT_AUDIT_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 infra-postgres-1 \
     /tmp/rollout_audit ordinary-reads -node sleep -schema health -tenant <ADMIN_UUID> -out /tmp/ordinary.json
   ```
   Review `changes`: `clear_publication_projection` and/or
   `delete_prepared_projection`. It refuses while the mode is `serve`.
4. **PROD WRITE:**
   ```bash
   docker exec ...same env... infra-postgres-1 /tmp/rollout_audit ordinary-reads -node sleep \
     -schema health -tenant <ADMIN_UUID> -evidence @/tmp/ordinary.json
   ```
   In one transaction under the rollout lock and a settings lock, it clears the
   publication's projection and deletes `sleep_go_projection`. It then records
   `rollout_transition_v1:sleep` with `"kind":"ordinary_reads"`. A settings
   change after the plan refuses it with `inputs changed after audit`; plan
   again. A plan without changes is a no-op and records nothing.

### Verify the rollback (read-only, both paths)

- `rollout_audit trace` shows `handled:false` and `path:legacy` for all three
  readers.
- Q1: mode is `off` (5a) or `prepare` (5b); the publication has `active:false`
  and no `projection`; `sleep_go_projection` is absent.
- A previously served or projected date in `/api/readiness-history` and the
  sleep summary equals its pre-switch (legacy) value. The local test
  `TestSleepOrdinaryReadsAfterRevisionBoundRollback` rehearses this with a new
  connection pool (a restarted process) and the running one.

### If the audited rollback cannot complete

A legacy rollback needs fresh evidence and no pending records. Under continuous
ingest it may need retries. No unaudited bypass exists. Retrying in a quiet
period is the procedure. A break-glass path would be a separate design decision
for the owner.

## Local rehearsal (done in tests, not on production)

- `TestReadinessExplanationComparisonsReadProjectedSleep`,
  `TestReadinessExplanationComparisonsUnchangedWithServeOff`,
  `TestReadinessExplanationOwnedDateWithoutReadyResultHasNoSleep`,
  `TestSleepDurationComparisonAgreesWithServedNights` cover the comparison
  precondition.
- `TestSleepOrdinaryReadsAfterRevisionBoundRollback`,
  `TestSleepOrdinaryReadsRefusesServe` and
  `TestSleepOrdinaryReadsPreparedProjectionOnly` cover the return to ordinary
  reads.
- `TestSleepServingTraceReport` covers the trace. The `cmd/rollout_audit` tests
  cover `ordinary-reads` and `trace` through the restricted tenant login.
