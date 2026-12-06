# Sleep serve runbook (unit 0.1b, admin tenant)

This runbook switches the sleep reader of one tenant from the ordinary Go inputs
to the prepared sleep rollout ("Go serve"), verifies the result and rolls it
back. It is written for the `admin` profile (schema `health`) on the OVH host
(`ssh ovh`). Every step that changes production is marked **PROD WRITE** and
needs the owner's explicit approval for that step. Everything else is read-only.

Nothing in this document has been run on production.

## Decisions recorded (lead, 2026-12-06)

- **Path for admin: revision-bound.** A read-only production check found 14
  `sleep_rollout_daily` rows with `episode_selection` (134 rows in total). The
  legacy switch refuses any tenant with such rows, so admin can only use the
  revision-bound path: at most 14 projected dates. §3a is that path. The
  legacy-switch steps (§3b) are kept for tenants without revision-bound rows.
- **Sleep duration comparison: accepted as built.** When a served night
  disagrees with the compared night or with a night the reference averaged,
  the comparison becomes `unavailable`. Nights the reference excludes do not
  count.
- **No break-glass rollback in this unit.** Both rollbacks are audited and can
  need retries under steady ingest (§5). An unaudited emergency path is a
  follow-up for a separate design.
- **Open for the owner: the restricted-login password.** See "Operator
  binaries and login".

## 0. Background and prerequisites

### Paths

`SwitchSleepRollout` has two paths. `sleep_rollout_eligibility` (unit 0.1a)
reports which one applies.

- **revision-bound.** A projection of at most 14 dates and 1–16 source IDs
  (`sleep_go_projection`). The audit must report `projection_ready=true` and at
  least one verified date. Only the projected dates are served; every other
  date stays legacy.
- **legacy-switch.** A publication over `[FROM, TODAY]`, with every date owned
  (a `sleep_rollout_daily` row), every prepared result matching, and no pending
  candidate or mixed work. No row may carry `episode_selection`: the switch
  refuses with "revision-bound selection is pending independent acceptance".
  Dates before `FROM` stay legacy. Dates after `Through` are served when a
  daily row exists.

### Reader order (why the revision-bound rollback has two steps)

The reader checks, in this order:

1. a projection on the stored publication;
2. `HEALTH_SLEEP_GO_PROJECTION_ENABLED` together with the prepared
   `sleep_go_projection` setting;
3. the active publication, with `HEALTH_SLEEP_SERVE_ENABLED`.

The revision-bound rollback (`switch -mode off`) returns to `prepare` but **keeps
the projection on the inactive publication**, so the projected dates keep
answering from it. The fenced return to ordinary reads
(`rollout_audit ordinary-reads`, §5a) then removes that projection and the
prepared setting.

### Process flags

| Flag | Server | Operator CLI |
|---|---|---|
| `HEALTH_SLEEP_V2_ENABLED=1` | already set | set for every command |
| `HEALTH_SLEEP_SERVE_ENABLED=1` | revision-bound: not needed. Legacy-switch: needed before the publication serves. **Process-wide**, see Q5 | needed for `switch -mode serve` |
| `HEALTH_SLEEP_GO_PROJECTION_ENABLED=1` | **leave unset.** With it set, a prepared `sleep_go_projection` already answers reads in `prepare`, without a switch | revision-bound: set. Legacy-switch: leave unset, so a stray setting cannot select the projection |

A server flag change is a `release.env` / runtime-env change plus a receiver
redeploy through the gate (CLAUDE.md, "Deploying Health"). That is a **PROD
WRITE**. The flag applies to every tenant the receiver serves. Run Q5 before
setting or unsetting `HEALTH_SLEEP_SERVE_ENABLED`.

### Required release

The branch `feat/sleep-serve-0-1b` must be merged and deployed before step 3.
Its precondition change routes the readiness explanation comparisons and the
sleep duration comparison through the served sleep path. Without it, the
explanation's "vs yesterday" and "vs usual" figures would use raw inputs while
the score uses served sleep. With serve off the change is a no-op.

### Operator binaries and login

Build the three tools from the **deployed** SHA in a clean, fresh checkout and
directory. Stop on the first error, and copy only the three named binaries,
only after all three builds succeeded:

```bash
set -euo pipefail
SHA=<DEPLOYED_SHA>
WORK=$(mktemp -d)
git -C health_processing worktree add --detach "$WORK/src" "$SHA"
for c in rollout_audit sleep_shadow sleep_rollout_eligibility; do
  (cd "$WORK/src" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$WORK/bin/$c" ./cmd/$c)
done
ls -l "$WORK/bin/rollout_audit" "$WORK/bin/sleep_shadow" "$WORK/bin/sleep_rollout_eligibility"
ssh ovh 'rm -rf /root/s01b-bin && mkdir /root/s01b-bin'
scp "$WORK/bin/rollout_audit" "$WORK/bin/sleep_shadow" "$WORK/bin/sleep_rollout_eligibility" ovh:/root/s01b-bin/
ssh ovh 'for c in rollout_audit sleep_shadow sleep_rollout_eligibility; do docker cp /root/s01b-bin/$c infra-postgres-1:/tmp/$c; done'
git -C health_processing worktree remove --force "$WORK/src"; rm -rf "$WORK"
```

Run them inside `infra-postgres-1` over the local Unix socket, as 0.1a did.
Delete them from the container and the host afterwards.

- **Tenant UUID** (read-only):
  `SELECT tenant_id FROM health_registry.users WHERE username='admin';`
  This is the UUID the restricted role is named after.
- **`rollout_audit` and `sleep_shadow`** connect as the tenant's restricted
  PostgreSQL role, `tenants.TenantRoleName(<tenant_id>)`, through a
  single-socket DSN in `ROLLOUT_AUDIT_DATABASE_URL` /
  `SLEEP_SHADOW_DATABASE_URL`, for example
  `host=/var/run/postgresql port=5432 dbname=aistack user=<role> password=<derived> sslmode=disable`.
  Never put the DSN on a command line, where `ps` shows it.
- **`sleep_rollout_eligibility`** is read-only by construction. It can use the
  admin login (`SLEEP_ELIGIBILITY_DATABASE_URL` or `--dsn`).

**Open (owner): getting the restricted-role password without printing it.**
The receiver derives it from `TENANT_DB_MASTER_SECRET` and
`TENANT_DB_MASTER_SECRET_VERSION` (`internal/tenants/credentials.go`). No
existing command exposes it. The options are:

1. **A derive-and-exec helper (code, recommended).** For example
   `rollout_audit -derive-login` reads the master secret from a root-only env
   file passed with `docker exec --env-file`. It reads the credential version
   from the registry, builds the socket DSN in memory, and never writes or
   prints it. This needs a small reviewed change.
2. **A one-off derivation into a root-only env file** on the host (mode 0600,
   deleted right after the session), passed with
   `docker exec --env-file <file>`. It leaves a secret on disk for the
   duration and needs its own approval.
3. **A temporary password reset of the role.** Not recommended: it breaks the
   receiver's pool until the next rotation.

Read-only SQL below runs as
`docker exec -i infra-postgres-1 psql -U <admin login> -d aistack -v ON_ERROR_STOP=1`,
with every statement inside `BEGIN READ ONLY; … ROLLBACK;`.

Avoid 03:00 UTC (backup cron and `docker system prune`). Prefer a quiet sync
period: evidence and catch-up checks refuse while ingest is moving (§3, §5).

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
       d.episode_selection->>'state' AS selection_state,
       d.episode_selection->'complete_sources' AS complete_sources,
       d.episode_selection->'observed_sources' AS observed_sources,
       r.generation AS result_generation
  FROM health.sleep_rollout_daily d
  LEFT JOIN health.sleep_rollout_results r ON r.day = d.wake_date
 WHERE d.wake_date >= CURRENT_DATE - 30 ORDER BY d.wake_date;
-- Q3: work that blocks a switch or a return to ordinary reads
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

Q5 lists the sleep publication of every active tenant. Run it before any
`HEALTH_SLEEP_SERVE_ENABLED` change; `\gexec` runs one generated read per
schema:

```sql
BEGIN READ ONLY;
SELECT format($q$SELECT %L AS schema,
         (SELECT value FROM %I.settings WHERE key='sleep_rollout_mode') AS mode,
         (value::jsonb->>'active')::boolean AS active,
         value::jsonb ? 'projection' AS has_projection
       FROM %I.settings WHERE key='sleep_rollout_publication'$q$, schema_name, schema_name, schema_name)
  FROM health_registry.users WHERE provisioning_state='active' ORDER BY schema_name \gexec
ROLLBACK;
```

- **Before setting the flag:** no other schema may show `active=true` with
  `has_projection=false`. Such a publication would start serving.
- **Before unsetting it:** no schema other than the one just rolled back may
  show `active=true` with `has_projection=false`. That schema would stop
  serving.
- Projected publications (`has_projection=true`) do not depend on this flag.

Expected now (2026-12-06):
- admin: mode `prepare`, no publication, no preparation window, no
  `sleep_go_projection`, 14 revision-bound rows of 134. Candidates are flowing
  again; the newest wake date is 2026-12-05.
- Other tenants: no sleep mode.

## 1. Prepare results for the window

**Choose the window.**
- **Revision-bound (admin):** pick `[P_FROM, P_THROUGH]`, at most 14 dates, from
  Q2 rows with `projection_owned = 'true'`. Every such date must show the same
  `complete_sources` / `observed_sources` set. That set becomes the
  projection's `sources` (1–16 IDs, here the bundle-only
  `hk-source-v1-<digest>` values).
- **Legacy-switch:** `FROM` is the first date of the Q4 run, or later.
  `THROUGH` must be the tenant-local **today**, and today must already be owned.
  Wait for today's packet before steps 1–3. Every date in `[FROM, THROUGH]` must
  have a Q2 row.

**PROD WRITE** — writes `sleep_rollout_preparation_window` and repairs the
prepared result of each owned date in the window. Each date commits on its own,
and retrying the same range skips dates that already match. It changes no
answer, because the mode stays `prepare`:

```bash
docker exec -e SLEEP_SHADOW_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 \
  infra-postgres-1 /tmp/sleep_shadow \
  --audit-server-schema health --audit-server-tenant <TENANT_ID> \
  --audit-server-from <FROM> --audit-server-through <THROUGH> \
  --rebuild-server-preparation > rebuild.<date>.json
```

The command logs `repaired N prepared dates` and prints the preparation audit.
For the legacy path, check that it reports:
- `matched_dates == expected_dates`;
- `unowned_dates == 0`, `missing_results == 0`, `mismatched_results == 0`;
- `pending_candidates == 0`, `pending_mixed_batches == 0`, `failed_mixed_batches == 0`.

For the revision-bound path, the readiness check is the projection audit in §2
and §3a (`projection_ready`). If a projected date stays `missing_generation`
after the rebuild, stop and investigate; rerunning is safe.

## 2. Eligibility report (read-only)

```bash
docker exec -e SLEEP_ELIGIBILITY_DATABASE_URL infra-postgres-1 /tmp/sleep_rollout_eligibility \
  --schema health --json --assume-flags V2,GO_PROJECTION,SERVE > eligibility.<date>.json
```

For a legacy-switch tenant, use `--assume-flags V2,SERVE --evidence` instead.
Read `data_readiness.path` and `switch_eligibility.status`:

- `revision-bound` → §3a. Until `sleep_go_projection` exists there is no
  projection to evaluate, so the report can show `none`. Rerun it after §3a
  step 1; that later run is the one that decides.
- `legacy-switch` + `eligible` → §3b.
- `none` → stop, and record the listed reasons for the 0.1d decision table.

## 3. Audit and switch

### 3a. revision-bound (admin)

1. **PROD WRITE (settings row).** Write the projection as the tenant role. No
   command exists for this step:
   ```sql
   INSERT INTO health.settings(key, value) VALUES ('sleep_go_projection',
     '{"from":"<P_FROM>","through":"<P_THROUGH>","sources":["hk-source-v1-<digest>", ...]}')
   ON CONFLICT (key) DO UPDATE SET value = excluded.value;
   ```
   With the server's `HEALTH_SLEEP_GO_PROJECTION_ENABLED` unset, this changes
   no answer. Check with §4 trace: `handled:false` for history and summary.
2. Rerun §2. It must report `projection_ready=true` and
   `verified_projection_dates ≥ 1`.
3. Audit (read-only), back to back with the switch:
   ```bash
   docker exec -e ROLLOUT_AUDIT_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 -e HEALTH_SLEEP_SERVE_ENABLED=1 \
     -e HEALTH_SLEEP_GO_PROJECTION_ENABLED=1 infra-postgres-1 /tmp/rollout_audit audit -node sleep \
     -schema health -tenant <TENANT_ID> -from <P_FROM> -through <P_THROUGH> -out /tmp/audit.json
   ```
   Exit `0` means ready; `3` means not ready (read `reasons`). The evidence
   covers the projection window and any pending packets that touch it.
4. **PROD WRITE — the switch:**
   ```bash
   docker exec ...same env... infra-postgres-1 /tmp/rollout_audit switch -node sleep -schema health \
     -tenant <TENANT_ID> -from <P_FROM> -through <P_THROUGH> -evidence @/tmp/audit.json -mode serve
   ```
   A revision-bound publication answers through its projection whatever the
   server's serve flag is, so the server env does not change. A packet applied
   after the audit refuses the switch with `sleep rollout inputs changed after
   audit`; rerun steps 3 and 4 together.
5. Copy `/tmp/audit.json` out as the evidence record, next to the other dated
   logs in `/root/health`.

### 3b. legacy-switch (tenants without revision-bound rows)

1. Run Q5. **PROD WRITE (server env + redeploy):** set
   `HEALTH_SLEEP_SERVE_ENABLED=1` in the receiver runtime env and redeploy
   through the gate. Without an active publication this changes no answer.
2. Audit as in 3a step 3, without `HEALTH_SLEEP_GO_PROJECTION_ENABLED`, for
   `-from <FROM> -through <TODAY>`. In `diff`, `mismatched` must be 0.
3. **PROD WRITE — the switch:** as in 3a step 4. It also refuses on pending
   records or dirty legacy dates. The switch locks the 17 input tables in
   `SHARE ROW EXCLUSIVE` and fingerprints them in full, every `metric_points`
   tuple included, so ingest waits for that scan. Expect seconds to tens of
   seconds on a large tenant, and run it in a quiet period.

## 4. Verification (step 1 read-only; step 2 makes production requests)

1. Trace, with the **server's** flag values in the CLI environment.
   Revision-bound: `HEALTH_SLEEP_V2_ENABLED=1` only, unless the server sets
   more.
   ```bash
   docker exec -e ROLLOUT_AUDIT_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 infra-postgres-1 \
     /tmp/rollout_audit trace -node sleep -schema health -tenant <TENANT_ID> -days 30
   ```
   It prints `briefing`, `readiness_history` and `sleep_summary`, each with
   `handled`, `path`, the per-date `dates` map, `publication` and `elapsed_ms`.
   Each reader runs with the public reader's deadline: 5 s for the history,
   30 s for the summary and briefing.
   - Expected after the switch: `handled:true` for all three. Projected
     (served, on the legacy path) dates are `projection` (`served`), and every
     other date is `legacy`. The path is `mixed` while a window reaches outside
     the projection.
   - The trace is a superset for windowed readers: it marks every date loaded
     into the window.
2. **Latency: use HTTP, before and after. Not read-only.** These are real
   production requests with side effects: on a cold AI cache
   `/api/health-briefing` can start provider generation and persist the result,
   and on a stale readiness cache the ordinary history reader can save scores
   asynchronously. Only the CLI trace in step 1 is read-only. `elapsed_ms` of a reader with
   `handled:false` times only the rollout lookup, because the trace does not
   run the ordinary reader. Time the routes as the user with
   `curl -s -o /dev/null -w '%{time_total}\n'`:
   - `/api/health-briefing`;
   - `/api/readiness-history?days=30`;
   - the sleep summary.

   Make five calls each before the switch and after it, and record the median
   and the maximum. After the switch, `elapsed_ms` is a useful in-process
   breakdown of the served readers. The served readiness history computes one
   morning reader per date. It is the expected slowest, is bounded by 5 s, and
   allows one concurrent history per tenant (`readiness history is already
   being calculated`).
3. Consistency:
   - The briefing `readiness_explanation` is present, its `displayed` equals
     `readiness_display_score`, and its comparisons use the same served nights
     as the sleep chart.
   - `sleep_duration_comparison`, when the pilot is on, is consistent with the
     served night or `unavailable` (the accepted rule).
4. Scenarios to observe (rehearsed locally in tests):
   - **Late revision.** A new packet for a projected date replaces the night
     once it is applied and its result is ready. Q2's generation increases.
   - **Retraction.** An owned date without a night shows no night in the
     summary; legacy does not fill it.
   - **Rollback.** See §5.

## 5. Rollback

### 5a. revision-bound publication (admin, two steps)

1. Fresh audit with the projection window, as in 3a step 3.
2. **PROD WRITE:** `rollout_audit switch ... -evidence @/tmp/audit.json -mode off`.
   The mode becomes `prepare`. **Projected dates still answer from the
   projection** kept on the publication.
3. Plan the return to ordinary reads (read-only):
   ```bash
   docker exec -e ROLLOUT_AUDIT_DATABASE_URL -e HEALTH_SLEEP_V2_ENABLED=1 infra-postgres-1 \
     /tmp/rollout_audit ordinary-reads -node sleep -schema health -tenant <TENANT_ID> -out /tmp/ordinary.json
   ```
   Review `changes`: `clear_publication_projection` and/or
   `delete_prepared_projection`. The command refuses while the mode is `serve`.
4. **PROD WRITE:**
   ```bash
   docker exec ...same env... infra-postgres-1 /tmp/rollout_audit ordinary-reads -node sleep \
     -schema health -tenant <TENANT_ID> -evidence @/tmp/ordinary.json
   ```
   It runs one transaction, under the rollout lock and a `settings` +
   `health_records` lock:
   - it refuses while uploads are still pending or cache dates are dirty
     (`ordinary sleep inputs have not caught up`); wait until Q3
     `pending_records` is 0 and retry with the same plan;
   - it refuses on a settings change after the plan (`inputs changed after
     audit`); make a new plan;
   - otherwise it clears the publication's projection, deletes
     `sleep_go_projection`, and records `rollout_transition_v1:sleep` with
     `"kind":"ordinary_reads"`.

   A plan without changes is a no-op and records nothing.

### 5b. legacy-switch publication

1. Fresh audit as in 3b step 2, for the published window from Q1.
2. **PROD WRITE:** `rollout_audit switch ... -mode off`. The mode becomes `off`,
   and the publication stays stored and inactive.
3. Optional: run Q5, then **PROD WRITE (server env + redeploy)** to unset
   `HEALTH_SLEEP_SERVE_ENABLED`. Unset it only if no other tenant serves a
   legacy publication.

### Verify the rollback (read-only, both paths)

- `rollout_audit trace`: the stored inactive publication still opens the
  briefing's snapshot, because it keeps historical Energy observations.
  Expected output:
  - `briefing`: `handled:true`, `path:legacy`, every date `legacy`,
    `publication.active:false` and no `detail`;
  - `readiness_history` and `sleep_summary`: `handled:false`, `path:legacy`.

  Tests rehearse this exact state: `TestSleepServingTraceAfterLegacyRollback`
  and `TestSleepOrdinaryReadsAfterRevisionBoundRollback`.
- Q1:
  - the mode is `prepare` (5a) or `off` (5b);
  - the publication has `active:false` and no `projection`;
  - `sleep_go_projection` is absent.
- A previously projected or served date in `/api/readiness-history` and the
  sleep summary equals its pre-switch (legacy) value. Readers hold no cached
  state: the test rehearses both the running process and a new connection pool
  (a restarted process).

### If the audited rollback cannot complete

Both rollbacks need fresh evidence. The legacy rollback and the return to
ordinary reads also need ingest to have caught up. Under continuous ingest they
can need retries in a quiet period. No unaudited bypass exists; a break-glass
path is a recorded follow-up.

## Local rehearsal (done in tests, not on production)

- **Comparison precondition:**
  - `TestReadinessExplanationComparisonsReadProjectedSleep`
  - `TestReadinessExplanationComparisonsUnchangedWithServeOff`
  - `TestReadinessExplanationOwnedDateWithoutReadyResultHasNoSleep`
  - `TestSleepDurationComparisonAgreesWithServedNights` (includes an excluded,
    disagreeing night)
  - `TestSleepDurationComparisonDisabledIgnoresRolloutState`
- **Return to ordinary reads:**
  - `TestSleepOrdinaryReadsAfterRevisionBoundRollback` (stale plan, upload and
    dirty date between plan and apply, restart)
  - `TestSleepOrdinaryReadsRefusesServe`
  - `TestSleepOrdinaryReadsPreparedProjectionOnly`
- **Trace:** `TestSleepServingTraceReport` and
  `TestSleepServingTraceAfterLegacyRollback`. The `cmd/rollout_audit` tests
  cover `ordinary-reads` and `trace` through the restricted tenant login.
