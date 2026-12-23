---
name: verify
description: Check a change in the running Health app, end to end - a disposable local stand with PostgreSQL 18, a synthetic profile, the Go server, the React app and optionally the dbt worker. Use after changing server, API, web or dbt code, before saying it works, and whenever asked to run, open, click through or screenshot Health locally.
---

# Verify a change on a local stand

Tests show that the code does what the tests say. This shows that the product works: start the app from this worktree, use the part you changed, look at the result.

```bash
S=.claude/skills/verify/stand.sh
$S up          # about 15 s; the first run in a worktree also installs web dependencies
$S status      # URLs, ports, login
$S down        # stops everything and deletes the data
```

Each worktree gets its own stand on its own free ports, so parallel sessions do not collide. All data is synthetic. Processes run with a clean environment and listen on 127.0.0.1; never point the stand at production or a copy of it, and never pass real keys.

## Steps

1. `$S up`. Changed Go code later: `$S restart` (rebuilds, keeps the data). Web code reloads by itself. Changed the schema or the seeder: `down`, then `up`.
2. Changed anything that reads published dbt results (readiness, Health monitor, findings, the conclusion of the day) or anything in `experiments/dbt_metrics`: `$S worker` too, about 30 s more. After a change to dbt code: `down`, `up`, `worker`.
3. Exercise the changed behaviour, not just the page load:
   - API: `$S api '/api/health-briefing?lang=en'`; curl arguments go after the path.
   - Ingest: `$S api /health -X POST -H 'Content-Type: application/json' -H 'automation-name: verify' -d @payload.json`. It answers 200 before processing; wait a few seconds, then look at the stored rows.
   - Database: `$S psql -c 'select ...'`.
   - Browser: open the web URL from `status`, sign in as `review` / `review-local-only` (a synthetic account from the seeder). Pages: `/`, `/sleep`, `/energy`, `/trends`, `/metrics`, `/inbox`, `/settings`, `/admin`.
4. For a visible change take a screenshot and look at it: desktop and a 375 px wide window, light and dark theme, and `?lang=ru` and `?lang=sr` when text changed. Check the console for errors.
5. Try one case that should fail or be empty: no key (401), a bad parameter, a day without data.
6. `$S logs`: no new errors. Then run the tests of the changed area (`CLAUDE.md`, Commands).
7. `$S down`. Report what you did and saw, and what you could not check.

If something looks wrong, compare with `origin/main` before calling it a regression: the list below is normal on this stand.

## Normal on this stand

- **No readiness score**, even with the worker: the seeder writes one HRV point a day at 07:30, and the formula needs night samples (`insufficient_components`). `/api/readiness-history` is empty for the same reason. Check readiness changes with `make test-db-readiness` and the macro parity tests.
- **Health monitor**: no cards without the worker. With it the cards appear but read "waiting for last night's data", because the seeder has no samples during sleep. To check a value there, first send night samples through `$S api /health`.
- **Without the worker** Today shows no load ring and recovery is "missing".
- **After midnight** (Europe/Belgrade) the data ends yesterday: `/api/today-insights` answers 503 by design and Today falls back to a simpler layout. `status` prints `STALE`; `down` and `up` fix it.
- **AI text is off** (`"disabled": true`): no provider keys. Do not add any; `internal/ai` tests cover the checks.
- **Requests shown as aborted** right after a page load in the dev server: React runs effects twice in development. The second request must succeed.
- `/mcp` and `/health` are on the API port, not the web port.

## Not covered

- Tenant isolation, Cloudflare Access and the production routing: `make test-db-security`, `make test-production-routing-config`.
- The container images: `make test-container-images` (needs Docker).
- iOS: the `health-sync` repository. Its simulator can reach the API URL from `status`.
- Speed on a real-size history: `scripts/bench/README.md`.

Found a new trap? Add it here in the same pull request.
