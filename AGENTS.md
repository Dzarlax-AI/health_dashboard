# AGENTS.md

This file provides guidance to Codex (Codex.ai/code) when working with code in this repository.

> **Twin file:** `CLAUDE.md` is the Claude-equivalent of this file. When making substantive content changes here — gate semantics, migration caveats, architecture notes — mirror them in `CLAUDE.md` too, otherwise the next Claude session reads stale docs. Only the opening "guidance to Codex/Claude" line differs between the two; the rest stays in lockstep.

## One shared Health API

Each product operation has one canonical API contract and one server implementation of its business rules. React and iOS use the same operation for the same inputs, including date ranges, sources, aggregation and permissions. Choose the data source, published dbt results and fallback on the server. Extend the canonical operation when adding a screen, client or faster read path. Register HTTP contract changes in the backend OpenAPI generator and verify them with `make contract-check`.

Keep existing client URLs working. Compatibility routes and protocol adapters delegate equivalent operations to the canonical implementation. Review every new route against the existing operations and test shared behavior across affected consumers.

## Commands

```bash
DATABASE_URL=postgres://... make dev       # run server locally
DATABASE_URL=postgres://... make build     # pure Go binary → bin/server (no CGO)
DATABASE_URL=postgres://... make backfill  # rebuild pre-aggregated caches incrementally
DATABASE_URL=postgres://... make backfill-force  # wipe and fully rebuild all caches
DATABASE_URL=postgres://... make energy-backfill TZ=Europe/Belgrade FROM=2025-01-01 TO=2026-05-11  # one-shot retrospective EnergyBank v2 EOD snapshots
DATABASE_URL=postgres://... make energy-backfill-dry TZ=Europe/Belgrade  # same, dry-run (no writes)
DATABASE_URL=postgres://... make wake-backfill-dry TZ=Europe/Belgrade FROM=2026-01-01 TO=2026-08-05 SCHEMA=health  # inspect wake_time coverage
DATABASE_URL=postgres://... make wake-backfill TZ=Europe/Belgrade FROM=2026-01-01 TO=2026-08-05 SCHEMA=health  # persist provisional wake_time rows
make docker-up        # docker compose up -d --build
make docker-down      # docker compose down
make test             # send a test POST to localhost:8080/health
make contract-generate # regenerate contracts/openapi.json from Go transport types
make contract-check    # reject generated-contract drift or breaking response changes
make web-dev           # run React/Vite workspace on 127.0.0.1:4173
make web-check         # generated contract, types, lint, tests, production build
make web-test-visual   # Playwright responsive gauge geometry checks
make docker-build-backend  # build Dockerfile.backend → health-backend:local
make docker-build-frontend # build apps/web/Dockerfile → health-frontend:local
make test-container-images # build and smoke-test both standalone image contracts
make test-release-contract-helpers       # run classifier/manifest/resolver helper checks
make test-compatible-image-pair-negative # reject contract/revision mismatches before startup
make test-compatible-image-pair          # run the full routed backend/frontend pair harness
DATABASE_URL=postgres://... make import FILE=export.zip  # import Apple Health export
```

The backend build is pure Go (no CGO). Uses `jackc/pgx/v5` for PostgreSQL. Dependencies resolve from `go.mod` / `go.sum`; `vendor/` is intentionally not committed. The frontend uses Node.js 24+, the root pnpm workspace, React, TypeScript, and Vite. Run `pnpm install --frozen-lockfile` from the repository root after a clean checkout. `Dockerfile.backend` preserves `/app/server` and `/app/tenant_isolation`; `apps/web/Dockerfile` produces a separate non-root static runtime. Both expose port 8080 and carry revision/API-contract OCI labels. Production uses per-route frontend cutover; the user-approved `/energy` addition joins the existing migrated routes in PR #255. Remaining browser migration work stays under issue #217.

**CI image release contract:** source checks remain mandatory regardless of change classification. The candidate-pair gate builds and validates both standalone images, rejects contract or component-revision mismatches before startup, and exercises the routed pair. On `main`, backend and frontend publish-or-resolve independently from separate image repositories using full-SHA-tagged candidates; unchanged components are resolved only from the authoritative `${repo}-pair:compatible` metadata image. Both lanes use `scripts/resolve-release-image.sh`, so digest, revision, contract, role, and pointer validation stay fail-closed and in lockstep. Tags can move; exact image digests are the immutable component identities. The released-pair job tests the exact digest pair and atomically advances that single pair pointer before promoting non-authoritative component `latest` tags. Never select compatibility from component `latest`. Main releases are serialized to prevent pair-pointer races. Backend and frontend component revisions may differ and are recorded separately in the compatibility JSON artifact and metadata image. The manual backend arm64 build uses `${sha}-arm64`; it is architecture-qualified and is not part of the verified linux/amd64 pair.

**Time zones:** the binary builds with `CGO_ENABLED=0` and the alpine runtime image has no system tzdata. `cmd/server/main.go` imports `_ "time/tzdata"` to embed the IANA database (~450KB). **Don't remove this import** — every TZ-aware feature (report scheduler, smart-retry timing, freshness banners, `energy_snapshots.date`) silently coerces to UTC without it, and most callers fall back to UTC on `LoadLocation` error so the breakage is invisible until you query a specific time-of-day-sensitive output.

**JSONB writes via pgx:** wrap parameters in `json.RawMessage` (see `ai_briefing.go::SaveAIBriefing` for the canonical pattern). pgx v5 encodes a plain `[]byte` parameter as `bytea`, not `jsonb`, and Postgres rejects with `invalid input syntax for type json (SQLSTATE 22P02)`.

## Architecture

Single binary HTTP server (`cmd/server/main.go`) that wires together several packages:

- **`internal/handler`** — receives health data from the Health Auto Export iOS app via `POST /health`, `/health/hourly`, `/health/vitals`. Uses **accept-then-process**: `InsertRaw` saves raw JSON to `health_records` synchronously and responds 200 immediately; a bounded per-tenant worker lane (created lazily, serial FIFO per tenant, at most 4 lanes running at once, so one tenant's backfill holding `cacheMu` never delays another) then parses, calls `InsertPoints` (chunked `pgx.Batch`, 500/chunk), refreshes the cache, and reports its success through `onNewData(db, dates, cacheReady)`. A failed inline cache refresh queues recovery and does not trigger an opportunistic morning report. Auth via `X-API-Key` header (env `API_KEY`).

- **`internal/ai`** — provider-neutral AI integration. `provider.go` defines the adapter contract and registry; `gemini.go` and `openai.go` implement Gemini `generateContent` and OpenAI Responses API respectively. OpenAI defaults to `gpt-5.6-luna`, reasoning `none`, and `store=false`. The morning insight makes exactly one structured-output call from a deterministic, date-aligned evidence packet and validates a complete six-field bundle: `SYNTHESIS`, `SLEEP`, `YESTERDAY`, `RECOVERY`, `ENERGY`, and `RECOMMENDATION`. The server replaces `SYNTHESIS` and `RECOMMENDATION` with its authoritative verdict reason and action; the model may only explain the four section fields in at most 60 words each. Any invalid field rejects the entire generation. The shared cache hash covers the exact evidence plus provider/model/reasoning/output-limit/prompt-revision fingerprint. Both adapters use bounded retry for transient failures and expose request/usage metadata without logging payloads or API keys. Adapters expose model suggestions, but Admin keeps the model field editable.

- **`internal/conclusion`** — words for the one conclusion of the day (`grid_day_conclusions`), from the `conclusions` block of the presentation catalog. Pure: no database, clock or AI. `internal/ai/conclusion_phrase.go` may reword it from words only (no numbers, dates or names) and checks every answer locally; the ready phrase is the fallback, and `pause`, `unwell`, `learning` and norm messages are never sent to AI. The check also requires the words of the action (`conclusionAdvice`), and only `room` may call to train; a new kind needs its words there. Repeats ("the third short night in two weeks") are counted by `day_memory_v1` and reach AI as a ready sentence; a count it was not given is rejected. `storage.InsightDayView` puts the published conclusion over the verdict (`insight_conclusion.go`), and every reader (Today, reports, inbox, push, MCP, the older AI blocks) takes it from there: never add a second advice beside it. With a conclusion the `overall` slot holds its wording, keyed by the facts it words, and the old day letter is not generated; a morning report does not wait for AI.

  **What the person told** (`person_facts`, `internal/storage/person_facts.go`): closed codes only (`leg`, `back`, `arm`, `cold`), never free text. `cold` counts as the person's own "sick" answer on the dates it covers; a restriction replaces the ready words and the AI brief of every kind that invites to move (`conclusions.restricted`), and AI must keep that advice verbatim. A new kind that suggests a walk or a workout needs a `restricted` entry. Expiry is read from the date, no job ends a fact. Writes mark today dirty, so the conclusion follows. A fact never softens `pause`.

- **`internal/api`** — stable transport envelopes and the deterministic OpenAPI 3.1 generator for the client API shared by web and iOS. `contracts/openapi.json` is generated from the exact Go response types plus explicit route/auth metadata; `contracts/openapi.compat.json` is the protected compatibility baseline. `make contract-check` rejects drift and breaking client changes (removed paths/operations/parameters/success schemas or response fields, narrowed types/nullability/enums). Existing `/api/*` paths remain canonical; tenant identity is resolved only from authenticated backend context, never from client-supplied tenant/schema selectors. See `docs/CLIENT_API.md`. `make contract-check` also runs the metric presentation catalog checks: `experiments/dbt_metrics/models/metric_presentation.yml` (reader-facing names, plain texts and templates in en/ru/sr, embedded with `go:embed`) must be complete and pass the shared copy lint in `internal/copylint`, and it is the only source of metric display names, chart labels, `color_token` and `axis_hint` served by `/api/metrics` and `/api/sections` (legacy `color`/`color_dark` hex stay in `internal/ui/sections.go`); `internal/ui` tests pin which names changed and that axis hints equal the former Go rule.

- **`apps/web`** — React + TypeScript + Vite workspace for the incremental browser migration. It generates client types from `contracts/openapi.json`, uses same-origin `/api/*` requests, and owns reusable localisation, loading/error/freshness states, design tokens, surfaces, score cards, and deterministic SVG gauge primitives. `src/assets/morning-meadow-hero.webp` is the source-owned approved hero asset and is emitted with a content hash; no runtime CDN is used. `apps/web/Dockerfile` builds the workspace with pinned Node/pnpm inputs and copies only `dist/` into a pinned unprivileged Nginx runtime. The container owns static files and `/healthz`, returns 404 for unknown paths, and never proxies `/api/*`; the production reverse proxy keeps `/api/*`, machine routes and the backend-owned auth endpoints (`/login`, `/setup`, `/auth/session`, `/auth/device`, `/logout`) on the backend. The fixture route is development/test-only and must not be enabled in production builds. The Go server-rendered UI no longer exists; the React app is the only browser UI.

- **`internal/ui`** — JSON API handlers plus the only server-rendered pages left: password sign-in and first-run setup. The browser UI is the React app in `apps/web`; the former Go templates, `/static/*` assets, page routes and `/fragments/*` routes are removed. Auth: Authentik ForwardAuth (headers `X-authentik-username`/`X-authentik-email`) or username+password cookie. `guard()` in `handler.go` checks ForwardAuth first, then API key, then session cookie. On ForwardAuth success, issues a 30-day local `auth` cookie (`username|passwordHash`) so sessions survive Authentik token expiry. The backend owns exactly five browser-auth endpoints, which the React container does not serve: `GET/POST /login`, `GET/POST /setup`, `GET /auth/session` (ForwardAuth session recovery), `GET/POST /auth/device` (app sign-in confirmation, Cloudflare Access only) and `POST /logout`. `/login` and `/setup` render small standalone HTML documents from Go string constants in `auth_pages.go` via `html/template` (no embedded template files, no static assets, no CDN). Production Traefik sends these five paths to the backend through the narrow `health-auth` router. `GET /` has no backend handler (404 on the backend directly); in production Traefik routes the SPA paths to the frontend container. API endpoints: `/api/dashboard`, `/api/metrics`, `/api/metrics/data`, `/api/metrics/latest`, `/api/metrics/range`, `/api/health-briefing`, `/api/ai-briefing`, `/api/readiness-history`, `/api/settings`, `/api/admin/status`, `/api/admin/backfill`, `/api/admin/settings`, `/api/admin/gaps`, `/api/admin/ai-models`, `/api/admin/users`. AI provider settings are installation-wide; saved keys are never returned to the browser, inactive providers retain their settings, and switching has no automatic cross-provider fallback. `i18n_{en,ru,sr}.go` now hold only the keys the JSON endpoints need (`section_*` and a few section labels); metric names live in the presentation catalog. All `lang` query inputs are clamped to `en/ru/sr` via `supportedLang()` so junk values cannot pollute caches.

  **`/api/ai-briefing` is non-blocking by design.** Returns `{insight, blocks, generating, disabled}`. Without `date`, or with today's tenant-local date, it kicks `EnsureTodayAIInsightAsync` on cold cache; a historical `?date=YYYY-MM-DD` lookup is cache-only and never calls a provider. `/api/health-briefing` reads AI text from cache only and never waits on an upstream provider. The web dashboard polls `/api/ai-briefing` every 60s while the tab is visible and the cache is cold (sparkle ✨ marks fresh updates), stops on `disabled` or after the cache is stable for ~10 min.

  **Device keys** (`hdk_…`, `internal/registry/device_keys.go`, `internal/tenants/device_auth.go`): one key per phone, issued by a two-minute one-time PKCE code, stored only as a hash, looked up on every request. `DeviceGuard` runs before any browser credential and decides by scope: no admin, device-list or MCP access for any device key, and `read` is refused every method but GET/HEAD except revoking itself and removing its own push registration. A new route needs no entry to be closed for writes. Shared-key lookups (`GetByAPIKey`, `DBForAPIKey`) reject device keys. A device registers for push under its own key id, which `GET /api/settings` returns as `device_id` to that key only, and revoking it also disables that registration; `tenants.StopRevokedPushes` repeats it every minute, because the two databases cannot commit together.

- **`internal/mcpserver`** — MCP Streamable HTTP server at `/mcp` (mark3labs/mcp-go v0.44.1). API-key auth accepts `X-API-Key` or the legacy `Authorization: Bearer <key>` form. Optional OAuth validates external RS256 JWTs against HTTPS JWKS and exact issuer, public MCP resource audience, expiry, configured read scope, and an explicit issuer-subject-to-Health-username map; all `MCP_OAUTH_*` settings are required together. OAuth mode serves stateless MCP transport and advertises protected-resource metadata at `/.well-known/oauth-protected-resource/mcp`. A Bearer value with exactly two dots is treated as a JWT and never falls back to API-key auth; opaque API keys containing two dots must use `X-API-Key`. Typed read-only tools include `get_sleep_balance`, which reads the saved snapshot and never recalculates. Arbitrary SQL is not exposed.

  **Cloudflare MCP:** optional `MCP_ACCESS_ENABLED`, `MCP_ACCESS_ISSUER`, `MCP_ACCESS_AUD` and `MCP_ACCESS_USER_MAP` enable the separate exact `/mcp/oauth` path. It verifies a signed Access application assertion with the configured MCP audience present, maps the email to an existing username, and resolves the active isolated tenant on every request. The transport is always stateless. Browser verification retains its single-audience rule; startup forbids reusing the browser AUD for MCP. Disabled mode and invalid route variants cannot fall through the native `/mcp/` subtree. Generic OAuth, native keys and browser authentication remain independent; key-only installations require no IdP or JWKS availability. Do not retire a previous MCP issuer before real client/tool/post-expiry acceptance.

- **`internal/tenants`** — tenant registry routing, durable provisioning, and database isolation. In isolated mode each active tenant authenticates with a UUID-derived PostgreSQL LOGIN role; `db_isolation_ready` must be true before `tenants.Manager` opens a request-serving runtime pool. `AdminProvisioner` intentionally uses short-lived pre-activation connections authenticated as the future tenant role to build the schema and prove ownership/ACL isolation; these are provisioning connections, never serve requests, and must not be replaced with the registry connection. Administrative provisioning/migration authority, registry authority, and tenant request pools use separate connection classes. Existing-install cutover, secret rotation, and rollback are operated through `cmd/tenant_isolation`; see `docs/TENANT_ISOLATION_RUNBOOK.md`.

  **Tenant schema release contract:** every active isolated tenant must match `storage.SchemaContractVersion` and `storage.SchemaContractChecksum()` in both the registry and its permanent `__tenant_identity` row. Provisioning and upgrades share the same deterministic contract. `tenant_isolation --mode migrate-contract --all --confirm` performs the additive fleet migration under an exclusive registry advisory lock; `--mode audit --all` verifies exact registry/marker/role sets, owners and ACLs, and all-pairs denial probes. Production deployment uses `scripts/deploy-tenant-schema-gate.sh`; never bypass its pre-stop audit, stopped-service migration, pre/post-start audits, or immutable-image checks. Index builds that may block tenant writes belong in `MigrateSchemaContractContext`, not runtime `EnsureSchemaContractContext`; the former runs only inside the stopped-service fleet gate or before a newly provisioned tenant is activated.

- **`internal/health`** — pure business logic for health analysis (no I/O). Readiness scoring (`scoring.go`, `readiness.go`), cardio analysis (`cardio.go`), sleep breakdowns (`sleep.go`), activity analysis (`activity.go`), and i18n (`i18n_en.go`, `i18n_ru.go`, `i18n_sr.go`). Core types in `types.go`.

- **`internal/storage`** — PostgreSQL via `jackc/pgx/v5` connection pool. Tables: `health_records`, `metric_points`, three pre-aggregated cache tables (`minute_metrics`, `hourly_metrics`, `daily_scores`), `settings` (key-value store for notification and AI config), `ai_briefing_blocks` (the six aligned AI fields keyed by lang/date/block and one exact shared `inputs_hash`; a complete generation is persisted in one transaction and mismatched legacy leaves are suppressed), and `ai_briefings` (kept as the morning-report `sent_at` lock only — content lives in `ai_briefing_blocks`). Also includes `admin.go` (data gap detection), `settings.go` (notification + AI config persistence), `ai_briefing.go` (legacy `sent_at` CRUD), `ai_briefing_blocks.go` (cache CRUD + idempotent migration from legacy `ai_briefings.insight`), `ai_orchestrator.go` (`EnsureTodayAIInsight` + `EnsureTodayAIInsightAsync` with single-flight `aiRegenInFlight sync.Map` and 5-min failure backoff `aiRegenLastFailAt`), `derived_metrics.go` (typed registry-backed canonical derived values and feedback), `wake_detection.go` (real-time `wake_time` confidence and historical backfill), and `typical_wake.go` (canonical wake median with a legacy fallback for adaptive `MorningCapTime`). Schema managed externally via `init.sql` except explicitly auto-created contract tables, including AI briefing and derived-metric tables.

- **`internal/notify`** — Notification content and scheduling. Report builder/scheduler (`report.go`) with timezone-aware morning/evening scheduling; every report, prompt and nudge is published to the in-app inbox (and APNs push). Telegram delivery has been removed. Config loaded from env vars with DB overrides. Scheduled morning/evening publication uses durable once-per-day reservations. Report times are not owner-set: `storage.DeriveReportSchedule` (applied in `buildNotifyCfg` and `MorningClockAtContext`) puts the morning report from the typical wake time (08:00 while unknown; cap = typical wake + 60 min, else 12:00), the evening report one hour before the typical bedtime (`TypicalBedtimeContext`: median onset of the 14 nights before last night, at least 7 measured, cached per local day on the DB handle; a derived hour that moves behind now sends that report at once; clamped to 19–23; 21:00 while unknown) and the daytime window from the first full hour after waking to the evening report (09–21 while unknown). Stored `report_morning_*`/`report_evening_*`/`report_daytime_*_hour`/`report_morning_cap` settings and the `REPORT_MORNING_*`/`REPORT_EVENING_*` env vars are ignored. Scheduler timing is re-read at least once per minute so a changed rhythm or time zone does not wait for an old timer. Morning reports are independent of subjective check-ins. AI prewarms from 30 minutes before the scheduled report (or an earlier data-ready event); eligible reports wait on scheduler ticks for an exact validated bundle, with a fixed three-minute budget. Disabled AI, a confirmed generation failure, or budget exhaustion permits deterministic fallback. The sender revalidates required AI before reserving delivery. Incomplete capture retains bounded factual limitations, except that a plausible same-day partial night with recorded stages (`health.PartialNightProseEligible`) gets AI sleep prose written as the night recorded so far, without comparison, baseline or quality verdict; it is regenerated when the night completes because capture state and the comparison facts enter the evidence hash, and the regenerated text alone never triggers a sleep update. A complete plausible recorded night receives free-text analysis before calendar finalization, using its dated source-consistent stages, continuity and an explicitly labelled recent comparison. Provider-facing night observations omit internal capture/finalization bookkeeping; generic duration disclaimers are suppressed. Calendar finalization remains separate from canonical definitive claims. A material change in recorded sleep facts can send a linked analysis revision even when daily guidance is unchanged; sync hashes, finality alone and AI rephrasing cannot trigger it. A separate minute lifecycle recovers due reports after restart and maintains the check-in even after delivery. Check-ins get a two-hour primary answer window and accept same-day late answers; there is no check-in reminder. Wake feedback/context prompts wait until check-in is answered or its two-hour window ends. The wake quiet window tracks a durable hash-change clock in derived metric metadata rather than refreshes of metric_points.received_at; repeated identical syncs do not reset it. Never change receipt freshness or XML/live precedence merely to fix wake readiness.

  **Proactive notifications** (one-off inbox/push messages outside the morning/evening report cadence — onboarding nudges, illness flags, streak congrats, etc.) register via the framework in `proactive.go`:
  ```go
  func init() {
      notify.Register(notify.ProactiveNotification{
          Name:     "my_thing",                       // → settings key proactive_my_thing_last_sent
          Cadence:  7 * 24 * time.Hour,
          HourOfDay: -1,                              // -1 = any tick, 0..23 = specific hour-in-tenant-TZ
          LegacyKey: "old_key_for_migration",         // optional, omit for new rules
          Eligible:  func(ctx, db, cfg) (bool, string) { ... },
          Render:    func(ctx, db, cfg, baseURL) (string, error) { ... },
      })
  }
  ```
  `MaybeFireAll` is called from the morning scheduler tick (see `runMorningSmartRetry` in `cmd/server/main.go`). It honours per-rule cadence + eligibility and never bubbles errors — a misbehaving rule cannot block the morning report path. Render returning `""` is treated as "skip with no persist" (idiomatic when the render itself re-evaluates a condition). See `digest.go` and `energy_nudge.go` for production examples.

- **`internal/apnspush`** — APNs delivery (direct and via the relay at `APNS_RELAY_URL`; the relay client dials only public addresses unless `APNS_RELAY_INTERNAL_ADDR` pins one private IP:port, with TLS still verified for the URL host). Alert text is neutral by default ("your report is ready", no metrics, scores, dates or user text) and prompt kinds (`prompt_*`) are always neutral. With `APNS_PUSH_TEXT_ENABLED=true` (default off; enable only after the relay build that accepts the optional `title`/`body` request fields is deployed, because the old relay rejects unknown JSON fields) non-prompt kinds carry the Inbox card text instead: `PushText` (`text.go`) derives title (<=64 runes) and body (<=178 runes, word-boundary truncation with `…`) from the stored inbox item/`report_history` row, never a recomputation, and the same text goes to the relay request and to direct `aps.alert`. Morning: the `Today: <verdict>` line as title, the reason/action lines as body. Evening: stored daily decision label/reason. Sleep update, guidance change, nudge, weekly digest: the card title (`storage.ReportInboxTitle`, shared with the Inbox API) and the lines after the report header. No suitable text means neutral fallback.

**Insight/report lifecycle:** independent Today AI slots refresh after completed derived work, at startup and on a minute lifecycle using existing preview/enabled, debounce, lease and backoff gates; Overall waits for terminal domain slots. `ai_generation_status` exposes safe reasons/timestamps and never acts as a second lease. The bounded fact context withholds unconfirmed sleep claims. Morning observed-stable episodes do not alter canonical completion or baseline eligibility. Exact prepared bodies and transport variants are archived in `report_history`/`report_delivery_attempts`; previews are separate and ambiguous sends never retry. Daytime messages and all daytime rules (including `illness_signal`) default on since 2026-12-17, have a separate minute lifecycle, and share a transactional two-per-local-day/60-minute proactive budget with legacy nudges. `proactive_events` fences stable episode revisions. The initial rule proves a finalized-sleep guidance change with Energy held constant; unsupported multisignal/source-gap categories stay disabled. New v12 tables are created only by the offline fleet migration/provisioning path. See `docs/INSIGHTS_AND_REPORT_HISTORY.md` for API, settings, limits and source-clock limitations.

**Main-night duration comparison:** schema contract v13 installs and verifies the tenant-owned, security-invoker `sleep_duration_reference_v1` view through the offline migration/provisioning path. Since contract v31 the view's reference is the median of the eligible nights (rule `sleep_duration_reference_v2`); the view name is unchanged. The SQL macro is shared with the synthetic dbt pilot. The per-tenant `sleep_duration_comparison_enabled` setting defaults off and controls Sleep, morning reports and the read-only Health MCP tool together. See `experiments/dbt_metrics/README.md` for local parity and chart validation.

**Tenant dbt worker:** schema contract v17 adds a per-profile aggregate publication and dirty-date queue. The separate worker uses only the enrolled tenant login. The first opt-in reader is the all-time daily steps series. See `docs/DBT_WORKER.md` for shadow enrollment, comparison, activation and rollback. Keep the worker's dbt `--vars` run-invariant: per-run values (date batch, lease attempt) travel as `HEALTH_DBT_RUN_*` environment variables read only while executing, so `HEALTH_DBT_PARSE_CACHE_DIR` can reuse dbt partial parsing. On pull requests CI skips the worker job when `scripts/classify-dbt-worker-changes.sh` finds only paths outside its reach; the Compatibility Gate accepts that skip only then. The test suites (Go, web, the four parallel DB lanes, the storage shards, worker safeguards) run on pull requests and manual runs only; `scripts/classify-test-lanes.sh` lets a pull request skip a suite no changed path can reach. Inside the web job the Playwright gauge geometry step follows the separate `web_visual` lane: unit tests, generated API types, pages the suite never opens and non-web paths skip it. A push to main does not rerun them, nor the worker's isolated-tenant rehearsal: it builds, smoke-tests and publishes the images. A new push to a pull request cancels that pull request's older run; main runs are never cancelled. **Insight light lane:** when every Go path of a change is insight wording, an AI prompt, Go presentation, a server screen or an insight UI handler (`scripts/insight-light-paths.sh`; never dbt, the `metric_presentation.yml` catalog, the calculating files of `internal/insight`, storage or contracts), the classifier sets `insight_light`: the pull request runs `Insight DB Tests` (`make test-db-insight-light`: the storage and `internal/ui` tests whose files import a light package or name an insight surface, selected by `scripts/insight-light-tests.py`, plus `internal/notify` and the light packages whole) instead of the four DB lanes, the storage shards and the worker tests, and main runs build, the DB lanes and the shards before it publishes whenever its release diff may hold a light change (`light_present`: any light path, or an unknown diff base), because a release diff is cumulative and may mix a light change with heavy ones. Locally `make test-insight` builds, vets and runs that lane on a kept PostgreSQL 18 cluster (`INSIGHT_PG_DIR`, default `~/.cache/health-insight-pg`; a path under `/Volumes/<drive>` stops the run when that drive is not mounted; port 55439; a fresh database per run), a few minutes instead of the shards.

**Storage DB shards:** the full `internal/storage` package (about 1250 tests) runs as the `storage-shards` matrix on every pull request with a path that reaches the storage tests (`storage_shards`: a module directory in `scripts/storage-deps.txt`, which `make storage-deps` writes from `go list -deps -test ./internal/storage` and the build job checks with `make check-storage-deps`; also the Go module files, the shard tooling, the workflow and the `Makefile`; an unknown path counts as reaching them): 8 jobs, each running 2 shards side by side on its own tuned PostgreSQL 18 service (16 shards, about 12–13 min per job), and the Compatibility Gate requires it like the other DB lanes. Its tests share one schema under `sharedFullDBMu` and flip package globals, so they cannot use `t.Parallel()`; `scripts/storage-test-shards.py` instead runs each shard as separate test processes on its own database. Work items are top-level tests, except the few in its `SPLITS` table that alone would outlast a shard: they are cut into units by subtest name, with a `rest` unit that runs the test with every named pattern skipped, so a new subtest always runs somewhere. The assignment is a stable longest-first split by `scripts/storage-test-durations.tsv` (CI seconds; an item without a recorded time weighs 1 s), so every job computes the same plan; each job first runs `check`, which fails unless every test is covered exactly once (split tests through all their units) and each shard's anchored `-run` regex selects exactly its tests. Tests listed in `scripts/storage-test-quarantine.txt` fail on main and are not run; every job prints them as a warning; remove a line in the change that fixes the test. Each job uploads its per-item durations; refresh the file with `scripts/storage-test-shards.py durations <files>` when job times drift apart. Locally, `make test-db-storage-shards STORAGE_SHARD_DSN=postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable` (default `STORAGE_SHARDS=8`) creates one database per shard on that disposable server, runs all shards in parallel and prints per-shard result, failures and minutes (about 9 min on an M-series Mac with `fsync=off`, against about 60 min for the sequential `make test-db-storage`); `make check-storage-shards` verifies the partition without a database. The curated DB lanes stay: they also cover `internal/ui`, `internal/health`, `internal/insight`, `internal/notify`, `internal/registry`, `internal/tenants`, `internal/mcpserver` and the identity bootstrap, finish in a few minutes, and give a fast targeted signal; their storage subsets also run inside the shards.

**Aggregate calculation maintenance:** hourly/daily SQL is embedded from `internal/storage/sql/aggregates/`; `aggregation_policy.go` holds the known metric catalog and code-level contract identity. Preserve context-specific live/legacy behavior (especially source AVG weighting and unknown sleep metrics). The contract checksum identifies code in synthetic comparison reports, not persisted historical row versions. See `docs/CALCULATION_UPDATES.md` for baseline comparison and formula-update workflow. Startup recovery uses a tenant-local settings journal with a composite calculation identity and durable dirty generations. A matching completed identity skips historical work; interrupted work resumes bounded date transactions in writer dependency order. Source mutations commit their dirty marker atomically. Historical corrections repair the causal suffix from affected date minus 17 days through today, preserving observed intraday Energy snapshots while recalculating synthetic EOD history. Foreground work wins the next cache unit; see the same calculation runbook for version bumps and recovery limits. The historical repair (`RepairHistoricalDependencies`, Today coordinator) runs its phases in three concurrent lanes (baseline → sustained → derived; recovery ∥ acute → chronic; passive) under a group mode of the cache lock; one parallel repair per process, otherwise sequential without waiting. Startup/identity maintenance runs the post-aggregate phases the same way once its cursor stands at the start of a post-aggregate phase; the journal cursor does not move while the lanes run and is advanced through the remaining phases in one transaction only if the journal and the phase selection are unchanged (otherwise the next unit runs sequentially), so an interrupted run repeats the post-aggregate phases from a valid sequential state, with no extra identity or per-phase cursor. `HEALTH_REPAIR_PARALLELISM=1` restores the sequential path for both without a rebuild.

- **`internal/applehealth`** — streaming XML parser for Apple Health export files (`export.xml` or `.zip`). Memory-efficient, maps 100+ HK metric types to internal metric names. Normalizes fraction-based percentage metrics (SpO₂, body fat, etc.) to 0–100 scale during import. The CLI XML import (`cmd/import`; the web upload and `/api/import/*` were removed, history now arrives from the iOS app) stages through `storage.ImportSession`: one logical `import_runs` row + one `health_records` row per import, `pgx.CopyFrom` into persistent staging tables keyed by `import_run_id`, coverage metadata, set-based promote in a short final transaction, staging cleanup, and one cache rebuild after commit. XML snapshot freshness is time-based using `HealthData@exportDate` when available: XML supersedes older live/HAE exact rows, later live/mobile exact rows remain fresher, and a later XML snapshot may supersede them again. Do not reintroduce broad `RemoveAutoExportForRange` cleanup for XML imports.

- **`cmd/backfill`** — standalone CLI to rebuild caches. Flags: `--force` / `-f`.

- **`cmd/suspect_reeval`** — re-derives existing `suspect` flags under the stage 3 rule (see Quality Validation). Dry-run by default; `--apply` needs `--journal-table`, reserves a unique run id and journals every changed point month by month; `--revert <run-id>` undoes a run where points are unchanged since. Marks affected dates dirty through the normal journal.

- **`cmd/dedup_instant`** — one-off removal of pre-v26 instant-equivalent `metric_points` renderings (DST re-export duplicates). Dry-run by default; `--apply` deletes per UTC-day transaction under the cache-journal lock and marks both local days dirty through the normal journal. Runbook: `docs/INSTANT_DEDUP.md`.

- **`cmd/import`** — standalone CLI to import Apple Health export files. Flags: `--file`, `--batch`, `--pause`, `--dry-run`; `--pause` is retained for compatibility but staged imports ignore per-batch sleeps. Streams XML to avoid memory overload and uses `storage.ImportSession`.

## Data Flow

```text
POST /health → InsertRaw → health_records → 200 to client (sync, fast)
                               ↓ goroutine
                         InsertPoints (chunked pgx.Batch)
                               ↓
                         metric_points → UpsertRecentCache → hourly_metrics → daily_scores
                                              ↓ cache-ready / retry signal
                                     Today derived-state coordinator
                                              ↓
                                 readiness redesign → Energy → Today
```

`health_records` is the **source of truth** — metric_points and all cache tables are derived. New ingestion rows move `pending → complete` only after parsing; pending rows are replayed periodically per tenant (`Handler.StartPendingReplay`, jittered ~90 s, rows older than a 2-minute grace, keyset-paged with no per-lifetime cap, in-flight record IDs deduplicated so a record is never processed concurrently) and the replay feeds the same post-ingest refresh path as the live worker. Payload content is immutable.

**Post-ingest refresh ownership:** the handler owns the initial aggregate refresh. `TodayDerivedStateCoordinator.TriggerRefresh` skips aggregation for `CacheReady` dates but still runs readiness-redesign, Energy, and Today updates in order. Other mutation callbacks keep the full cache rebuild path. When signals merge, a cache-dirty date wins over a cache-ready signal. The first pass starts immediately; queued data-driven repeats wait 2 seconds. Failures impose a separate 60-second cooldown that new data cannot bypass, and dependent-stage retries retain completed cache work. `processed_at` records point-processing completion, not readiness of every derived view. Queue, inline-cache, and Today stage timings are logged without payload values; HTTP request logging records the path only, never the query string.

**Deep history upload (plan O7, unit A3):** iOS uploads history in chunks on `/health` with `X-Sync-Session`, `X-Sync-Session-Total` (chunks posted plus still queued; the latest positive value in the session wins, so a total that shrinks when empty chunks are skipped closes the session on the last real chunk; the total of a replayed, already-counted chunk number is ignored, and the accepted total is remembered with the chunk set), the optional `X-Sync-Chunk` (the session counts distinct chunk numbers, so a chunk resent after a lost ACK cannot close it early; a flushed session's chunk set is remembered for 24 h, so a resumed session or a resent final chunk keeps counting) and `X-Sync-Kind: history`. The marker is stored only as `health_records.processing_kind='history'`, never in `content_type`, from which the metric grain is derived; history receipts skip the sleep candidate intake and their refresh (`Handler.SetHistoryRefresh`, wired by `newIngestHandler` in `cmd/server`) never runs the opportunistic morning report, check-in or APNs delivery. History dates never take the inline aggregate/readiness refresh (not in a session, not on replay): they reach the coordinator not-ready, so its historical repair limit bounds the work; routing is per date, and only dates an unmarked chunk contributed reach the notifying path. Precedence is by rule, not receipt order: a history receipt only fills or replaces a history-or-absent sleep period (with its episodes) or night (`night_sleep_coverage_commitments`/`completed_night_sleep` version); it never replaces one written by an ordinary receipt or a direct write, so a delayed or duplicated history retry cannot undo a live correction. Additionally, an identical resent history chunk (same session, chunk number and body; identity `history:v1:<sha256>` in the write-only `health_records.session_id`) reuses its original receipt: `InsertHistoryReceipt` makes lookup and insert atomic under a transaction-scoped advisory lock on schema and identity, and the lookup scans only the newest 100 000 receipts as an optimization. Balance snapshots are fenced against period changes: the snapshot is computed in a repeatable-read transaction and saved in a second transaction that locks the balance journal row (which every period write locks before commit) and saves only if the journal generation is unchanged, otherwise it recomputes (at most 3 times); inside a cache transaction the row is locked before the reads. A transient `ApplyIngestSleepPeriodSnapshot` failure, including a failed tenant-timezone read (`reportTZLocationStrict`; never a fallback zone for the noon-window check), leaves the receipt `pending` with `processing_error` `sleep_period_write_failed dates=…` for the replay; a deterministic rejection (invalid episode, wrong noon window) keeps it `complete` with `sleep_package_rejected dates=…`, and the ingest response carries the optional `sleep_package` result. Each period commit writes a durable balance obligation (settings key `_sleep_balance_dirty_v1`) in the same transaction; `ReconcileDirtySleepBalances` drains it after the chunk or session and at every replay pass, recomputing only the union of output windows `[D, min(D+13, latest coverage)]` plus snapshots already saved inside `[D, D+13]` after the latest coverage (a balance snapshot reads exactly 14 periods). The production coordinator (`SetHistoricalRepairInterval`, K = 10 min) starts passes that include dirty dates older than 30 days at most once per K; recent dates are repaired at once and held-back dates stay in the durable cache journal until a timer requeues them. `/api/admin/status` reports `ingest_receipts` (pending, pending sleep period, rejected packages, balance obligations). See `docs/CLIENT_API.md` "Native ingestion". `POST /health/workouts` takes no `X-Sync-*` headers. Like `/health` it is accept-then-process: the receipt (`processing_kind='workouts'`) is stored and answered at once, the rows are written on the tenant lane and replayed while pending, so a recomputation holding `cacheMu` never delays the phone; an older receipt never replaces a newer live one. It triggers no report, Inbox item, push or refresh (`TestWorkoutUploadTriggersNoNotifications`); a new or moved workout only marks its day-stress dates dirty in the cache journal in the upsert transaction (grid rule 3, `UpsertWorkout`), and the next derived-state pass rebuilds them. Live `apple_stand_hour` is a category event (`event_start`, only stood hours, qty 1) that sums to the same daily count as the XML importer; `environmental_sound_reduction` is a `sample_start` quantity.

Reads are cache-first: `daily_scores` → `hourly_metrics` → `minute_metrics` → `metric_points` (fallback).

Payload structure from Health Auto Export:
```json
{"data": {"metrics": [{"name": "...", "units": "...", "data": [...]}]}}
```

Special metric handling in `internal/handler/health.go::extractPoints`:
- `heart_rate` → reads `Avg` field (not `qty`)
- `sleep_analysis` → expands to 5 metrics: `sleep_deep`, `sleep_rem`, `sleep_core`, `sleep_awake`, `sleep_total`. v2.3 adds `sleep_unspecified` as a separate top-level metric (coarse asleep from sources without stage tracking — RingConn, iPhone Sleep Schedule, older Apple Watch); it is **not** part of the `sleep_analysis` payload expansion and arrives as its own `MetricData` entry from the v2.3 iOS client.
- All others → read `qty` field

## Database

**PostgreSQL** (shared instance, schema `health`). Connection via `DATABASE_URL` env var.

Schema managed by `init.sql` (not by the application). Tables:

```text
health_records     — immutable raw JSON payload plus processing state;
                     accepted rows replay while status='pending'
metric_points      — parsed time series, append-only, UNIQUE(metric_name, date, source)
                     date stored as TEXT (YYYY-MM-DD HH:MM:SS ±TZ)
minute_metrics     — Level 1 cache (no longer actively populated)
hourly_metrics     — Level 2 cache: per-hour per-source aggregates
daily_scores       — Level 3 cache: per-day rollups (hrv_avg, rhr_avg,
                     sleep_*, steps, calories, exercise_min, spo2_avg, vo2_avg, resp_avg)
                     + Level 4: readiness score (0–100) with score_version
settings           — key-value store for notification and AI config
notification_deliveries — durable at-most-once reservations for reports,
                     proactive messages, and interactive prompts. States:
                     reserved/sent/ambiguous/failed; ambiguous is never
                     retried automatically.
ai_briefings       — sent_at lock for HasSentMorningReport (insight column
                     deprecated; content moved to ai_briefing_blocks). Auto-
                     created via EnsureAIBriefingsTable() on startup.
ai_briefing_blocks — AI cache, PRIMARY KEY (date, lang, block).
                     One structured provider call writes aligned SYNTHESIS /
                     SLEEP / YESTERDAY / RECOVERY / ENERGY / RECOMMENDATION rows with
                     the same inputs_hash = sha256 over exact date-aligned
                     evidence plus the generation fingerprint. Reads only
                     combine leaves whose hash matches SYNTHESIS; 'legacy'
                     marks rows migrated from the old ai_briefings.insight
                     blob. Auto-created via
                     EnsureAIBriefingBlocksTable() on startup.
derived_metrics    — canonical service-derived metrics, PRIMARY KEY
                     (metric_name, metric_date), with exactly one typed value.
                     `wake_time` is the first registered metric and records
                     provisional/final state, formula version, inputs hash,
                     calculation/finalization timestamps, and diagnostics.
derived_metric_feedback — calibration labels, PRIMARY KEY
                     (metric_name, metric_date, channel). Stores proposed
                     values, the first idempotent response, the legacy
                     prompt message id, and prompt/answer timestamps. The settings key
                     `wake_feedback_enabled=false` disables new wake prompts.
energy_snapshots   — EnergyBank v2 state-machine snapshots, PRIMARY KEY
                     (ts_bucket TIMESTAMPTZ, 5-min buckets). Stores signed
                     bank [-50,100], drain_delta, restore_delta,
                     formula_version, components JSONB (input audit trail),
                     flags TEXT[] (imputed_sleep, imputed_activity,
                     recovering, bootstrap_tail). `date TEXT` is computed
                     in Go at write time using the tenant's REPORT_TZ —
                     NOT a Postgres GENERATED column (would force a
                     hardcoded TZ in DDL, wrong for multi-tenant).
                     Indexes: idx_energy_snapshots_date,
                     idx_energy_snapshots_ts, idx_energy_snapshots_flags
                     (GIN). Auto-created via EnsureEnergySnapshotsTable()
                     on startup. Full design: ENERGY_BANK.md.

                     Retrospective seeding via `cmd/energy_backfill`:
                     replays the v2 iteration over historical daily_scores
                     and writes one EOD snapshot per date (23:55 local in
                     tenant TZ). Idempotent on (ts_bucket); rows tagged
                     `backfilled` so calibration queries can filter live
                     vs synthetic. Useful before the v1→v2 verdict-
                     threshold cutover (need ≥30 EOD points to set bands
                     honestly) and for new installs with months of
                     pre-existing Apple Health data. Skips dates where
                     the formula returns `state="stale"` (insufficient
                     21-day lookback — always the case for the first ~14
                     days of any history). Observed (non-`backfilled`)
                     snapshots are never replaced, even in a 23:55 bucket.

target_snapshots   — Readiness redesign Phase 0 daily target writes,
                     PRIMARY KEY (date, sub_score, target_kind). Stores
                     target_value (nullable when ineligible), eligible
                     bool + eligibility_reason TEXT (open enum, see
                     internal/storage/readiness_redesign.go), data_coverage
                     JSONB, source_epoch TEXT, formula_version. `date TEXT`
                     computed in Go under tenant REPORT_TZ — same
                     convention as daily_scores and energy_snapshots.
                     Indexes: idx_target_snapshots_sub_kind_date,
                     idx_target_snapshots_source_epoch. Auto-created via
                     EnsureReadinessRedesignTables() on startup. See
                     READINESS_REDESIGN_PLAN.md §4.1.
feature_snapshots  — Readiness redesign Phase 0 feature payload per
                     (date, sub_score), PRIMARY KEY (date, sub_score).
                     features JSONB, source_epoch, feature_version. One
                     canonical snapshot per day; feature_version bump
                     overwrites via upsert (no parallel versions —
                     decided in plan §9). Index:
                     idx_feature_snapshots_sub_date.
naive_baselines    — Readiness redesign Phase 0 naive baseline
                     predictions per (date, sub_score, target_kind,
                     baseline_kind) — the floor that Phase 1 models must
                     beat. predicted_value nullable, source_epoch,
                     formula_version. Index:
                     idx_naive_baselines_sub_kind_base_date.
source_epochs      — Small catalogue of ingest + physiology epochs,
                     PRIMARY KEY epoch_id TEXT. Baselines reset at epoch
                     boundaries (see plan §3.4) so distribution shifts
                     in source/method don't masquerade as physiology.
                     Bootstrap row `initial` starts at 2014-01-01 so
                     ResolveSourceEpoch has a historical baseline. It may be
                     closed with `end_date` when later source epochs exist;
                     its description and detection metadata may also evolve.
                     UNIQUE (kind,
                     start_date); idx_source_epochs_active (partial
                     WHERE end_date IS NULL).
```

**Readiness redesign admin endpoint:** `POST /api/admin/readiness-redesign/backfill?from=YYYY-MM-DD&to=YYYY-MM-DD&sub_score=all|recovery_stability|passive_efficiency&force=1&schema=…`. Synchronous; runs both writers sequentially and returns per-writer `{written, error}` plus `schema_health` from VerifyReadinessRedesignSchema. Soft cap 90 days, hard cap 1825 days with `force=1`. Schema override for cross-tenant admin use; default is the requesting tenant's schema. Idempotent — safe to retry on partial failure.

**Routine readiness I/O:** standalone readiness backfill calls keep the four writers sequential with the affected-date-minus-14-days through today window. The Today correction coordinator uses the maintenance writer-major passes with a 17-day lead to cover transitive Chronic/Recovery targets. One tenant-local source-epoch catalog snapshot is shared for a single run; individual writer calls load their own snapshot. It is never retained across runs or tenants. A failed catalog preload falls back to the original per-date lookups, preserving sentinel/no-clipping error behavior. Snapshot writes and partial-write semantics remain unchanged. Per-writer logs record dates, written rows, and elapsed time.

**Readiness redesign storage API** (`internal/storage/readiness_redesign.go`):
all Save* methods upsert idempotently on their composite PKs. Enum
values are Go constants (SubScore*, TargetKind*, BaselineKind*,
Eligibility*, SourceEpochKind*, DetectedBy*) validated at the Go layer;
DB columns are plain TEXT — adding a new enum value does NOT require a
schema migration. JSONB payloads MUST be passed as `[]byte` to Save*
struct fields; the writers wrap them in `json.RawMessage` internally.

**Expression indexes** (critical for performance with 3.7M+ rows in metric_points):
- `idx_points_metric_date` — `(metric_name, SUBSTRING(date, 1, 10))`
- `idx_points_date` — `(SUBSTRING(date, 1, 10))` — also serves MAX(day) via a backward scan
- Contract v25 drops the legacy duplicates `idx_mp_name_day`, `idx_mp_day` and `idx_metric_points_name_date` through `MigrateSchemaContractContext`; the unique key `(metric_name, date, source)` serves `(metric_name, date)` lookups
- `idx_points_metric_instant` (contract v26, deployment index) — `(metric_name, <immutable UTC instant of date>)`; built only by `MigrateSchemaContractContext`. Serves the write-time observation identity in `metric_instant.go`: a live or XML point that repeats a stored observation (same metric key, source, contract 6 grain, units, REAL qty and instant) under another **nonzero** offset rendering is rewritten to the stored text, then follows the unchanged exact-key precedence. UTC (`+0000`) renderings keep contract 6 read-time aliasing; a different qty or grain stays a separate row. Lookups are set-based (one LATERAL index probe per key, receipts by primary key); XML imports resolve in their own transaction before the promote transaction and keep the export-rendered `local_date` for coverage
- `idx_mp_name_units` — partial index for units lookup
- `idx_hm_name_day` — `(metric_name, SUBSTRING(hour, 1, 10))`
- `idx_hm_day_desc` — `(SUBSTRING(hour, 1, 10) DESC)`

**pgx specifics**:
- Connection pool **per tenant** (one pool per schema in multi-tenant mode):
  - Multi-tenant: `MaxConns=8, MinConns=0`
  - Single-tenant legacy: `MaxConns=12, MinConns=0`
  - `MaxConnIdleTime=5min` so transient burst conns release promptly
- Pool budget rationale: production Postgres has `max_connections=100`, shared with authentik and other services. 5 tenants × `MaxConns=8` = 40 max from tenant pools, plus the registry and graph pools. `MinConns=0` so idle tenants hold no backends. Bumping MaxConns has historically starved authentik (incidents 2026-05-05 morning + afternoon) — change with care.
- SimpleProtocol mode (avoids prepared statement lock contention)
- All SQL uses `SUBSTRING()` (not `substr()`), `$1/$2/$3` placeholders (not `?`)
- Backfill parallelism (`backfillConcurrency`, `dailyConcurrency` in aggregates.go) is `2` to fit the per-tenant budget — raise only after raising MaxConns

## Aggregation Rules

Defined in `internal/storage/aggregates.go::SumMetrics` (exported):
- **SUM metrics**: step_count, active_energy, basal_energy_burned, apple_exercise_time, apple_stand_time, flights_climbed, walking_running_distance, time_in_daylight, apple_stand_hour, sleep_total, sleep_deep, sleep_rem, sleep_core, sleep_unspecified, sleep_awake
- **Device kind**: `device_kind_v1` (dbt macro; Go `sourceKinds.of`) classifies a source as ring/watch/phone/other from the fields the app reported (`metric_sources`, written by `SaveMetricSources` before the points of an upload), else from its display name. Never match source names in a new place.
- **Source priority**: Apple Watch (Ultra) > iPhone > other (RingConn). For steps, each hour contributes the largest usable total in its highest available priority tier. Daily totals sum those hours. Other daily SUM measures retain their per-day source selection.
- **Multi-device dedup (charts)**: MAX(per-source daily sum) across sources
- **Resting heart rate and SpO₂ per day**: one device's own mean (watch, ring, then the rest by name; `daily_source_value`), never a mean across devices. Night SpO₂ comes from the owner of the sleep, else one other device.
- **All others**: AVG

## Cache Invalidation & Backfill

- **On startup**: incremental backfill (refreshes last 48h). Only force-rebuilds when caches are empty (first import). Use `cmd/backfill --force` for manual full rebuild.
- **After `POST /health`**: inline `UpsertRecentCache()` rebuilds hourly+daily for affected dates directly from metric_points (no stale window). Today receives a cache-ready signal on success, or explicit affected dates for recovery on failure; successful ingestion does not rebuild the same aggregate cache again. Data-driven follow-ups wait 2 seconds and failed coordinator passes wait 60 seconds.
- **ScoreVersion** constant in `scores.go` (currently 9): bump to invalidate all cached readiness scores on next run
- **Force rebuild**: wipes cache tables, recomputes everything from `metric_points`

## Sleep Dedup

`sleepDedupClause()` in `aggregates.go` keeps a source's midnight summary record (00:00:00) and drops that source's other fragments of the same metric and calendar day. Since aggregate contract 9 an Apple Health archive row (`origin='apple_health_xml'` or an `apple-health-import` receipt) is always a fragment, even at exactly 00:00:00, and never acts as a summary. Applied to all sleep_* metrics in raw queries and hourly cache building.

## Sleep Source Cross-Validation

Sleep cross-validation SQL (Apple Watch > RingConn with MIN > 1h-gated take-MIN-when-divergent rule) lives in helper `sleepCrossValidationPickExpr(valCol string)` in `internal/storage/aggregates.go`. **Never copy this SQL inline** — there were five parallel copies that drifted apart over PRs #8 → #9 → #10 (point-fix per copy). The MIN > 1h gate is critical: without it, a RingConn 0.x-hour daily-summary stub satisfies "MAX > MIN×1.4" and clobbers Apple Watch's real 7+h night.

Three callsites for the rule, by SQL shape:
- `sleepCrossValidationPickExpr(valCol)` (value-twin, aggregate over GROUP BY): used by **read paths** — `metricDataDayFromHourly`, `metricDataRaw`, `briefing.go::fetch`, plus the separately-shaped `preferredSleepSourceSQL` CTE constant for `source_totals` callers.
- `sleepCrossValidationPickSourceExpr(table, valCol)` (source-twin, scalar subquery): used by `upsertDailyForDate` — picks ONE source per night so all five sleep_* stages come from the same device, with a `sleep_picked_complete` gate so the block is written atomically (all-or-nothing) to avoid mixing sources across reruns.
- `buildDailySleepBlock` (multi-day, force/backfill writes): mirrors the source-twin's logic but inlined because the multi-day GROUP BY shape doesn't fit the helper's flat-table assumption. **Threshold and source-priority constants (1.0h floor, 1.4× divergence, Apple Watch > RingConn > MAX) MUST be kept in lockstep with both helpers above** — comment in `buildDailySleepBlock` is a load-bearing reminder.

`buildDailyMetricCol` no longer handles sleep_* — it short-circuits with a log line if asked. All daily sleep writes go through `upsertDailyForDate` (single-day inline) or `buildDailySleepBlock` (multi-day backfill).

The atomicity gate (require all 5 stages from picked source) only fires when ≥2 sources contributed `sleep_total` for the night — single-source nights trust the source as-is. This is intentional: HAE Apple Watch nights with `sleep_awake = 0` get the awake row filtered out by `qty > 0` upstream in `buildHourlyMetric`, leaving only 4 of 5 stages in `hourly_metrics`. A strict 5-stage requirement would erase those nights entirely (PR #28). Mixing risk only exists with multiple sources, so the gate scopes to that case.

The gate has a **second pass** for sources that emit `sleep_unspecified` only (no stages): if the picked source covers `sleep_total + sleep_unspecified`, that also satisfies the gate. Without this branch, a multi-source night where the MIN-pick lands on a coarse-only device (RingConn-only, iPhone-only) would fall through to NULL writes and the prior block would survive untouched. Both branches are kept in lockstep between `upsertDailyForDate` and `buildDailySleepBlock`.

**Known gate limitation (issue #77).** Multi-source night where the picked source emits ONLY `sleep_total` (no stages, no `sleep_unspecified`) fails the gate and the prior `daily_scores` row is preserved — that source's contribution is silently dropped for the night. Deliberate, not an oversight: accepting a single-metric pick would let a malformed third-party importer wipe a real staged night by writing only `sleep_total`. Natively-imported data cannot hit this corner (the v2.3 iOS client always pairs `sleep_total` with `sleep_unspecified` for coarse sources; the HK XML importer in `internal/applehealth/parse.go` maps both `AsleepUnspecified` and bare `Asleep` to `sleep_unspecified`). If a future source forces this case, prefer fixing the upstream emitter over loosening the gate.

**Historical migration:** `cmd/migrate_sleep_unspecified` retroactively moves pre-v2.3 `sleep_core` rows that have no sibling `sleep_deep` / `sleep_rem` for the same source within `±1 calendar day` to `sleep_unspecified`. The ±1 day window protects Apple Watch staged nights crossing midnight from being mis-classified. Idempotent UPDATE-in-place + per-date targeted rebuild via `UpsertRecentCache` (no `make backfill` step needed). README has a `--dry-run` + apply recipe; opt-in for external users. **Caveat (issue #76):** if a source ever emitted any stages, `±1 day` around those nights stays in `sleep_core` regardless of whether those specific rows are genuinely coarse — false negatives are silent. Acceptable for our prod install; documented for external operators wanting a stricter pass.

## Environment Variables

**Authentication bootstrap:** fresh interactive installs require a non-empty `SETUP_TOKEN`; `/setup` never displays it. ForwardAuth requires both `TRUST_FORWARD_AUTH=true` and explicit trusted proxy CIDRs in `TRUSTED_FORWARD_AUTH_NETWORK(S)`; there is no private/loopback fallback.

| Variable | Default | Purpose |
|---|---|---|
| `DATABASE_URL` | — (required) | PostgreSQL connection string (e.g. `postgres://health_user:pass@host/db?search_path=health`) |
| `ADDR` | `:8080` | Listen address |
| `API_KEY` | — | Auth for `/health` and as the legacy API-key option for `/mcp` |
| `MCP_OAUTH_ISSUER` | unset | Exact issuer for optional MCP OAuth JWT validation; set with all other `MCP_OAUTH_*` values |
| `MCP_OAUTH_JWKS_URL` | unset | HTTPS JWKS URL for optional MCP OAuth validation |
| `MCP_OAUTH_RESOURCE` | unset | Canonical public HTTPS MCP URL ending in `/mcp`; checked as the token audience |
| `MCP_OAUTH_READ_SCOPE` | unset | One required read scope for MCP OAuth tokens |
| `MCP_OAUTH_SUBJECT_MAP` | unset | JSON object mapping exact issuer `sub` values to existing Health usernames |
| `MCP_ACCESS_ENABLED` | false | Enables the separate stateless Cloudflare MCP route `/mcp/oauth` |
| `MCP_ACCESS_ISSUER` | unset | Exact HTTPS Access team origin; required when MCP Access is enabled |
| `MCP_ACCESS_AUD` | unset | Separate MCP application audience; must differ from the browser AUD |
| `MCP_ACCESS_USER_MAP` | unset | Exact verified email to existing Health username map; independent of browser users |
| `UI_PASSWORD` | — | Auth for web UI |
| `SETUP_TOKEN` | — | Required capability for first-admin `POST /setup`; setup fails closed when empty |
| `BASE_URL` | `http://localhost:8080` | Used for MCP server URL in logs |
| `REPORT_LANG` | `en` | Report language: en/ru/sr |
| `REPORT_TZ` | system local | Timezone for report scheduling (e.g. `Europe/Belgrade`) |
| `AI_PROVIDER` | `gemini` | Active AI adapter: `gemini` or `openai`; overridable installation-wide in Admin UI |
| `AI_MAX_OUTPUT_TOKENS` | `5000` | Shared max output tokens for the active AI provider |
| `GEMINI_API_KEY` | — | Gemini API key; enables AI morning briefing |
| `GEMINI_MODEL` | `gemini-2.5-flash` | Gemini model; overridable in Admin UI |
| `GEMINI_MAX_TOKENS` | `5000` | Legacy output-token fallback; prefer `AI_MAX_OUTPUT_TOKENS` |
| `OPENAI_API_KEY` | — | OpenAI API key for direct Responses API access |
| `OPENAI_MODEL` | `gpt-5.6-luna` | OpenAI model; overridable in Admin UI |
| `OPENAI_REASONING_EFFORT` | `none` | OpenAI reasoning effort: none/low/medium/high/xhigh/max |

## Report Layout

Morning + evening reports built in `internal/notify/report.go` (`formatMorning` / `formatEvening`). Two design rules that have been hard-won — don't break them without conscious reason:

- **The rule engine is authoritative; AI only explains.** `BuildMorningInsightEvidence` selects the verdict, up to three ranked reasons, and the concrete action. The generation pipeline always uses the server's verdict reason for `SYNTHESIS` and its concrete action for `RECOMMENDATION`. The provider receives the immutable decision plus date-aligned metrics and only supplies the sleep, activity, and recovery explanations.
- **Morning reports use one scan path .** Order: Header → dated sleep facts and explanation → Today verdict → Energy/readiness → Why (max 3) → Plan for today → freshness. `MorningReportEvidence` shares the exact evidence and provider/model/reasoning/output-limit/prompt fingerprint with the generator; only a complete matching bundle may supply `SLEEP`. The canonical night carries separate capture, duration-assessment, and finalization states. Complete plausible recorded nights retain the prose path before or after calendar finalization. A partial night with stages shares that path through `health.MorningSleepProseEligible` (the one predicate for the Today Sleep slot, the bundle and the report), marked `recorded_so_far` in the provider payload and kept out of Overall. The public Sleep domain stays `partial` with its gap reason; only the Sleep slot input receives the stage fact. Stages mean deep, REM or core minutes (unspecified-only does not qualify). The report skips partial prose while the observed run heading is shown, and `/api/ai-briefing` re-verifies a populated bundle whose hash no longer matches (`TodayAIBundleStale`). Analysis uses current dated stage/awake values and labelled comparisons; technical finalization is not reader copy. Incomplete capture without recorded stages keeps a specific factual limitation (the partial night with stages is the exception above); older, unknown, or outlier nights keep deterministic sleep limitations and suppress AI sleep prose. A displayed baseline needs at least seven comparable finalized nights in the prior 30 days (same source, epoch, and algorithm). Missing sleep is never replaced by an average. Legacy ingestion without canonical coverage remains explicitly unverified.

Evening is intentionally slimmer: dashboard cards (today so far) → EnergyBank (drained capacity) → Readiness → bedtime hint → Alerts (week shifts from insight_day, including ones the card limit omitted). The evening report does NOT show activity/cardio sections — those describe yesterday and would duplicate the morning report.

**Smart-retry gate** (`internal/storage/wake_detection.go::ComputeMorningWakeStatus`): both morning paths use the same canonical detector. It prefers the end (`start + qty`) of the latest detailed non-midnight sleep/awake stage, falls back to raw `sleep_total`, waits for 20 minutes of ingest quiet, and confirms wake via ≥100 post-candidate steps or versioned timeouts against the personal median. The old all-day 300-step proxy is not used. Scheduler polling still force-sends at `MorningCapHour` with a localized stale banner; durable report dedup remains `db.HasSentMorningReport(today)`. Both paths route through `notify.DecideMorningAction`. After delivery, medium/low-confidence wake feedback is asked through the in-app inbox; high-confidence control prompts are limited to one per 7 days, and a wake prompt suppresses the same-morning context prompt to avoid two inline questions.

**Per-metric freshness banners** (`internal/notify/report.go::computeFreshness` + `internal/storage/freshness.go::MetricsLastSeen`): when sensor data is stale, replace whole sections with banners instead of showing days-old numbers. Thresholds: sleep silence ≥36h → 😴 banner; HRV+RHR both silent ≥36h → 🔕 watch-off banner; step_count silent ≥24h → 📵 phone-off banner.

## Quality Validation

Three layers of data-quality safety on `metric_points`:

1. **Hard-impossible drop on ingest.** `internal/health/quality.go` defines per-metric physiological ranges (HRV 4–300ms, RHR 28–150bpm, SpO2 70–100%, etc). `internal/handler/health.go::filterImpossible` drops out-of-range points before insert with rate-limited logging (`[QUALITY] drop ...`). Metrics without a configured range pass through unvalidated.
2. **`quality` column flag** on `metric_points` (`TEXT NOT NULL DEFAULT 'ok'`, added via ALTER in `internal/storage/indexes.go::EnsureIndexes`). Values: `ok` | `impossible` | `suspect`. Partial index `idx_points_quality_metric` covers the hot path `WHERE quality='ok'`.
3. **Soft-suspect robust outlier sweep** (`internal/storage/quality_audit.go::MarkSuspectPointsAsOf`): for HRV, RHR, SpO2 and Resp only, flags a point as `suspect` when `|ln(qty) − median| / max(1.4826·MAD, floor) > SuspectSigma (5)`, with median and MAD over ln(qty) of the individual points of its own baseline: the `quality='ok'` points with a positive quantity of the same metric and the **same source** on the 30 local dates before the point's date (leave-date-out, so the point and its same-day neighbours never shift their own baseline). The per-metric floor `suspectScaleFloor` (ln units: HRV 0.05, RHR 0.08, SpO2 0.05, Resp 0.08) keeps narrow or quantised baselines from flagging ordinary readings and keeps clinically meaningful real readings ok (desaturation to ~75 %, an illness rise of resting HR or breathing rate); a point must be about `exp(5·floor)` times the median (or that fraction) at least. Mean/SD at 3σ (before the stage 3 fix) flagged 1–6 % of ordinary readings (right-skewed night HRV, cascade as flagged points left later baselines); the robust rule flags ≤0.2 % on the owner's history (evaluation in `docs/CALCULATION_UPDATES.md`). No time-of-day split: after the log transform it made no difference. A baseline needs ≥7 distinct dates (`SuspectMinBaselineDates`), so a new device is not judged on its first few values. `body_mass` and `vo2_max` are not swept since stage 3 (sparse, a real fast change or a new scale/algorithm reads as an outlier), and `wrist_temperature` since the stage 3 fix (interval scale; a fever night must not be hidden from the week-shift alert); all three keep the hard-impossible ranges. Behavioural metrics (steps, calories, exercise) are excluded — their bimodal rest/active distribution makes a z-score noisy. `TestSuspectRuleMatchesGoTwin` keeps the SQL and its Go twin (`suspectRobustZ`) in exact agreement. Legacy cleanup: `MarkExistingImpossible` retroactively flags points outside ranges.

Baseline reads filter `quality='ok'` (5 sites in `aggregates.go`, 9 in `briefing.go`); suspect/impossible flags exclude points from scoring. `ScoreVersion=3` was bumped when this filter was wired in to force cached `daily_scores` to be rebuilt cleanly. `runDailyQualityScan` goroutine (started per-tenant in `cmd/server/main.go`) runs at 03:00 in the tenant's timezone; the next run is built with `time.Date` as 03:00 local on the next calendar day (`nextQualityScanRun`), never +24h, so DST days keep 03:00 (this is tenant-local and separate from the 03:00 UTC prod backup cron). It calls `MarkSuspectPointsAsOf(<run's nominal date>, SuspectSweepDays=7, SuspectSigma=5)`, which re-evaluates the whole window `run-7 .. run` from scratch: the window's `suspect` flags return to `ok`, then its dates are evaluated **in ascending order**, one `suspectPointsSQL` statement per metric and date, so a point can move ok→suspect or suspect→ok (`impossible` is never touched). Ordering rule: a date's verdicts depend only on its own points and the ok/suspect state of earlier dates, so consecutive nightly runs flag exactly what one `ReplaySuspectPoints(from, to)` over the same range flags, also when points arrive late within a later run's window (tests `TestSuspectSequentialNightlyRunsEqualReplay`, `TestSuspectNightlySweepConvergesAfterLateArrival`). Corrections that arrive later than the 7-day window need `cmd/suspect_reeval`. The same SQL also runs at ingest: `insertPointsAndAliasDatesTx` flags the record's own points on its dates within tenant-local `today-7 .. today` inside the insert transaction, before the inline cache refresh, so a same-day outlier never enters that day's aggregates; flagged positive rows become withdrawals/HRV repairs as in the sweep. The ingest check is add-only: later dates whose baseline the record changes are re-evaluated by the next nightly run. XML imports are not checked at ingest; the nightly sweep remains the safety net.

Re-deriving **existing** flags under the current rule is a data migration (owner approval first): `cmd/suspect_reeval` is a dry run by default; it replays the range on a temporary copy (former `suspect` → `ok` inside the range, then the ascending replay) and reports suspect→ok / ok→suspect per metric; retired metrics (`body_mass`, `vo2_max`) return to `ok`; `impossible` is never touched. The dry run computes the plan without locks. `--apply` and `--revert` hold a session advisory lock on the journal table for the whole command (a second apply or revert of the same journal is refused at once). `--apply --journal-table T` first reserves a unique run id in `T_runs` (status `applying` → `applied`; a reused `--run-id` is refused), then walks the range one calendar month per transaction: take the cache-journal lock, recompute that month's verdicts from the committed state (the month plus its 30-day lead, so earlier months' results count) and publish them only where the point still has the snapshot's quality, `qty` and `health_record_id`; counts reach the report only after the month commits; it is recorded (run, point id, key, qty, receipt, old, new) in `T`, the dates are marked dirty through the normal journal (HRV repairs, withdrawals) and the metric's cached hourly/minute/daily values on those dates are cleared like after the nightly sweep (`clearQualityChangedCaches`). `--revert <run-id> --journal-table T` (no range or metric flags; an unknown run id is an error; an interrupted `applying` run may be reverted) restores, month by month, only points whose quality, `qty` and `health_record_id` are still what the run wrote; the rest are reported as conflicts or deleted and stay pending in the journal.

Admin UI section "Data quality audit" on `/admin` exposes two actions: `GET /api/admin/quality-audit` (read-only) and `POST /api/admin/quality-fix` (runs MarkExistingImpossible + MarkSuspectPoints). Weekly digest auto-fires on the configured day-of-week (`weekly_digest_dow` setting, default Monday=1) before the morning report; suppressed when there are no findings.

## Readiness Scoring

Detailed in `SCORING.md`. Key parameters (live formula 9, `ScoreVersion` 9: the arithmetic of formula 8 on the nights of one device; formulas 3 to 8 stay for old receipts):
- **Device of a night** (`night_device_pick_v1` over `grid_device_nights` and `grid_lead_device`; `device_night_reader.go`): heart rate, HRV and sleep are each read from the leading device of the night, else from another device (own norm ready first, then watch, ring, other, phone), and compared only with the nights of that same device, also those another device led. What a device cannot measure is absent, never a gap. The baseline phase and the per-date foreground refresh write these tables before every reader of the same run; a range they do not cover (new tenant, rebuild in progress) is computed live by the owner rule below. Never pick a device anywhere else: the phone sends raw segments, the server decides.
- **Readiness score**: `raw_score = round(clip(70 + 15·Z, 0, 100))`. `Z` = (sum of weighted component z-scores) / (sum of weights of the components present). Weights: HRV 0.40, night heart rate 0.25, sleep 0.35. Needs at least 2 components, renormalised over the present ones (label "по 2 из 3"); with fewer there is no score (`no_components` / `insufficient_components`), never a neutral 70. A missing component is absent: no cap, no penalty.
- **Night values** (`readiness_night_vitals_v1`): heart rate and HRV are one median per night keyed by wake date, not daily averages. Night = the owner's longest complete episode plus episodes within 60 min; a gap over 3 h is a separate sleep, in between is `ambiguous_segment` (no value). Device is chosen per channel (Apple Watch, then other watches, then rings). Night heart rate needs 24 points over two thirds of the hours; night HRV needs at least 3 SDNN points (n = 3 scores normally, no HRV caps; live receipts `application/json` and `metrics-contract=2` count as SDNN). Before the noon commitment the night row is `partial` and has no episodes yet: such a plausible partial night is provisional, its episodes are the owner's stage intervals inside the covered interval (a gap over 30 min splits a session), and the value is recomputed when the complete night arrives. A complete night whose complete stored episodes all belong to another source (the app sends the longest sleeper's) is read from the owner's stages the same way; a complete night with no complete episode at all still has no value.
- **Baseline**: calendar nights D-29..D-7 of the same cohort (device + epoch + method), at least 7, one per date, value > 0; recent = nights D-6..D. A cohort change resets the baseline for 7 nights (`readiness_baseline_state_v2`). Formula 7: at least 3 baseline nights must be dated D-20..D-7 (freshness, `health.NightBaselineFreshMinNights`), otherwise the channel is absent as `stale_baseline` (value shown, no term, no penalty).
- **HRV** (0.40): `0.6·z_today + 0.4·z_recent` on night values; formula 6 computes the HRV z on ln(SDNN) (formula 5: linear ms). **Night heart rate** (0.25): `−(0.6·z_today + 0.4·z_recent)`; formula 7 divides by `max(SD, 1 bpm)`, the floor the monitor uses. API metric id stays `resting_heart_rate`; clients label by `window` ("heart rate in sleep").
- **Sleep** (0.35): formula 9 reads the hours asleep by the stages of one device (`sleep` rows of `grid_device_nights`, a sleep that runs past noon included), and the total that device sent (up to 14 h) only when no device has stages; the Sleep screen still reads `daily_scores`. `z = 0.6·z_today + 0.4·z_recent`, z part clamped to [−2.5, +1.0], then the duration penalty (7-day mean <5 h −1.5; 5–5.5 h −1; 5.5–6 h −0.5) and the variability penalty (CV >15 % −0.25; >25 % −0.5). Positional windows, at least 9 daily values. Formula 8: no long-sleep penalty (formulas 3–7: 9.5–10 h −0.5, ≥10 h −1) and `z_recent` is the mean of the six nights before today (positions 2..7), so today's night counts once.
- **Caps and confidence** (morning reader): low sleep quality subtracts 10 and caps at 65; illness `high` caps at 45, `moderate` at 65; headline `stress` or `sleep_debt` caps at 65 when the score is above 65 (formula 7: only `sleep_debt`, also on a stress day with short sleep; `stress` needs a night heart-rate or HRV signal and has no cap). The headline is `headline_v3` (formula 7: `headline_v2` with the same freshness rule and the 1 bpm night heart-rate floor; `headline_v2` replays formulas 5 and 6). There is no evidence cap and no HRV cap in formula 5.
- **Display only**: `latest_night_hr` / `latest_night_hrv` (value, date, n, source) when tonight has no value; never enter the score.
- **Recent window**: 7 days for Readiness/Recovery; 3 days for Sleep/Activity/Cardio sections
- **Health alerts** (not score components): the week shifts of breathing rate and wrist temperature, which are `insight_day` findings computed by dbt (policy `week_shift` in `metric_presentation.yml`; `internal/insight` `View.Alerts()` turns them into `BriefingResponse.Alerts`). There is no Go alert or legacy-insight code.
- **ScoreVersion**: bump in `scores.go` to invalidate cached scores after formula changes
