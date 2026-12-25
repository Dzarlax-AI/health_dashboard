# Implementation plan: a dbt worker for a new profile without manual steps

**Revision 1 · Draft · Direction chosen by the owner on 2026-12-11 ("Put option 1 into the plan"); implementation waits for a separate "yes"**

## Goal, scope and acceptance criteria

A new profile gets its dbt worker without manual steps on the server. Updating the worker image on deploy (step 6 in the workspace `CLAUDE.md`) must also be done with one command, not by editing five directories by hand.

In scope:
- a host script that reconciles the profile registry with the running workers;
- running this script on a timer and manually after a deploy.

Out of scope:
- one worker for several profiles (option 2, postponed until the number of users grows);
- receiver access to Docker. The app does not get the Docker socket and does not start containers.

Acceptance criteria:
1. For a profile created through `/api/admin/users`, the worker starts no later than after one timer cycle (≤ 10 minutes), except for the backup window 02:50–03:20 UTC: a profile created in this window gets a worker on the first cycle after it. Then the first build runs (about 6 minutes for 3,500 days per `docs/DBT_WORKER.md`), after which the profile shows the health monitor.
2. `health-dbt-workers.sh --image <digest>` moves all workers to the new image. Before that, `worker.env.before-<sha>` is saved for each.
3. A repeated run changes nothing. The script does not turn a disabled profile (`shadow_enabled=false` or inactive in the registry) back on.
4. Secrets appear neither in logs nor in output. File permissions are the same as for manual ones: 0400, owner UID 65532.

## How it works now

- `<deploy-dir>/secure/dbt-admin` and `<deploy-dir>/secure/health-dbt-<id>`: each has `compose.yml` (shared template, the database network, `read_only`, `cap_drop`), `worker.env` and `profile.dsn`. The compose project is named after the directory; for admin it is `health-dbt-admin`.
- The secret is issued by `/app/dbt_worker_secret --schema --tenant-id --out` from the backend image under the administrative isolation environment (`docs/DBT_WORKER.md`, step 3).
- Enablement: `UPDATE hdbt_state SET shadow_enabled=true` in the profile's session (step 6).
- Without a worker a profile has Energy, Recovery, sleep and the verdict (the fallback path in Go). There is no health monitor and no weekly shifts: only dbt computes `insight_day`.
- There is a trace of an earlier manual rollout: `secure/health-dbt-rollout.lock`.

## Solution

Script `<deploy-dir>/health-dbt-workers.sh`. The source is kept in the repository (`scripts/ops/health-dbt-workers.sh`) and installed on the host as a copy, like the other deploy scripts.

Modes:
- `reconcile`. Reads active isolated profiles from the registry (`health_registry.users`). For each profile without a directory:
  1. issues a secret through `dbt_worker_secret` in a one-off container of the current `HEALTH_BACKEND_IMAGE`;
  2. writes `worker.env` from a template with the current worker image (the digest is taken from the already running admin worker);
  3. copies `compose.yml`, brings up the container;
  4. sets `shadow_enabled=true` only if the profile has never been enabled before.
- The enrollment state is stored outside the worker directory: the file `secure/health-dbt-enrollments.tsv` (profile, state `pending`/`enabled`/`disabled`, date). The existing five profiles are recorded as `enabled` at installation. reconcile does not touch a profile in state `disabled`, even if there is no directory.
- An unfinished enrollment (`pending`: the directory or secret exists, but the container did not come up or `shadow_enabled` is not set) is continued by reconcile from the next step; the existing secret file is reused, a new one is not issued. A repeat does not create a second container.
- `--image <digest>`. Backs up `worker.env` and updates the image for all workers. Then `up -d --no-deps dbt-worker` and a check of the latest state, not of any log line: the last status line a minute after start is `idle` or `building` with `consecutive_failures: 0`, and in `hdbt_state` `ready` and `source_generation` have not rolled back (as in the rollback procedure of `docs/DBT_WORKER.md`).
- `status`. A table: profile, whether there is a worker, image, `ready`, `source_generation`.

Locking: `flock` on `secure/health-dbt-rollout.lock`, so that the timer and a manual run do not run at the same time.

Timer run: a systemd timer or root cron every 10 minutes. The window 02:50–03:20 UTC is skipped so as not to interfere with the backup and `docker system prune`.

The directory of a new profile is named `health-dbt-<uuid without hyphens>`, like the existing ones. The admin profile stays in `dbt-admin`; the script knows this exception.

## Open questions

1. Which environment to run `dbt_worker_secret` with: the same as the gate's `secure/audit.env`, or a separate one. Check which permissions are needed (reading the registry and issuing a password to the profile login) and take the minimum.
2. How to distinguish a profile that needs no worker, for example a test one. Proposal: do not add a flag to the registry, keep an exclusion list in a file next to the script.
3. Connections. Each worker holds 1–3 connections with the limit `max_connections=100`. With 5 profiles that is about 15. Add a warning to `status` if the total peak of workers and profile pools approaches 80.

## Steps and implementers

| Step | What | Implementer | Depends on |
|---|---|---|---|
| 1 | Answer question 1: `dbt_worker_secret` permissions, which environment | lead, read-only on production | — |
| 2 | Script: `status` and `--image` (without creating workers) | Sonnet | 1 |
| 3 | Script: `reconcile` with worker creation, enablement marker, exclusions | Sonnet | 2 |
| 4 | Check on local PG17 with a bench profile (`scripts/bench/driver provision`), without production | lead | 3 |
| 5 | Installation on the host and timer; first run of `status` and `--image` with the current digest (nothing should change) | lead | 4 |
| 6 | Update deploy step 6 in the workspace `CLAUDE.md` and `docs/DBT_WORKER.md` (and `AGENTS.md`) | lead | 5 |

Codex: one round on steps 2–3. The script works with secrets and permissions as root, which is a risky spot.

## Verification

- `status` on production shows 5 profiles, all have a worker, the image matches the current one.
- A repeated `--image` with the same digest changes nothing and does not restart containers.
- Worker creation is checked locally on a test profile: secret 0400, the first build reaches `ready`, `insight_day` appears.
- On production, worker creation is checked only when a real new profile appears or after a separate "yes" for a test profile.

## Risks and rollback

- A bug in `reconcile` could bring up an extra container or enable a profile. Protection: the enablement marker, the exclusion list, `flock`, `--dry-run` mode by default at first installation.
- Rollback: stop the timer and return to manual steps. A stopped worker does not break a profile: the fallback path in Go works, only the monitor and weekly shifts disappear.

## Related

Separate from this plan: during the first build or after a formula change, a profile's monitor is empty for the whole rebuild. This is visible in measurement D3 of 2026-12-11. The fix (fresh days first, or showing the previous publication until the rebuild ends) is a separate worker task.

## Approval and execution

- 2026-12-11. The owner chose option 1 (automation on the host, one worker per profile). Implementation, writing to the production host and the timer come after a separate "yes".
