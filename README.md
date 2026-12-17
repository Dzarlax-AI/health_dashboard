# Health Dashboard

Health Dashboard is a self-hosted personal health intelligence system built around Apple Health / HealthKit data. It combines this Go server with the first-party iOS app, [health-sync](https://github.com/Dzarlax-AI/health-sync), which streams HealthKit metrics in the background and provides a lightweight native dashboard.

It is not just a charting dashboard. The goal is to turn raw sensor history into a daily decision layer for recovery, energy, sleep, stress, activity, and long-term trends.

Apple Health is excellent at collecting data, but it is weak at answering operational questions:

- Is today's data fresh enough to trust?
- Am I recovered enough to train, or should I back off?
- Is my energy capacity actually low, or am I just looking at a noisy readiness score?
- Did last night's sleep improve recovery, or only increase time in bed?
- Are stress signals sustained, acute, or just a missing-data artifact?
- How do today's signals compare with my own baseline, not a generic population average?
- Can an AI assistant answer questions from my real health history without sending everything to a third-party wellness app?

This project keeps the raw data under your control, stores it in PostgreSQL, and builds derived layers on top of it:

- **Readiness** — a recovery-oriented signal based on HRV, resting heart rate, sleep, and data freshness.
- **EnergyBank** — a separate capacity indicator for how much load you can reasonably spend today.
- **Sleep and recovery analysis** — staged sleep, coarse sleep sources, wake timing, and recovery stability.
- **Stress and anomaly detection** — respiratory rate, wrist temperature, HRV variability, sustained load, and illness-style flags.
- **Daily briefings** — morning/evening reports (in-app inbox and iOS push) with rule-based metrics plus optional AI interpretation.
- **Web dashboard** — private browser UI for metrics, trends, admin tools, imports, and calibration.
- **MCP server** — an AI-agent interface for asking questions against your own health database.

The product direction is deliberately conservative: raw data is preserved, derived tables can be rebuilt, missing or stale inputs are surfaced instead of hidden, and new readiness features are promoted only when they beat simple baselines on real data.

For the product and methodology story behind the project, see the [Health Dashboard article series](https://dzarlax.dev/series/health-dashboard/): an 8-part build log covering how the Apple Health receiver evolved into a dashboard that refuses to fabricate numbers when inputs are missing.

Project direction and maintainer context:

- [Roadmap](ROADMAP.md) — current priorities, later work, and explicit non-goals.
- [Architecture](docs/ARCHITECTURE.md) — system boundaries, data layers, scoring methodology, and privacy model.
- [Contributing](CONTRIBUTING.md) — development workflow, testing, and privacy expectations.
- [Release and migration runbook](docs/RELEASE_RUNBOOK.md) — clean installs, upgrades, smoke tests, and immutable rollback.
- [Tenant isolation runbook](docs/TENANT_ISOLATION_RUNBOOK.md) — inventory, canary, cutover, rotation, and rollback.

## Why This Matters for OSS

Most consumer health apps keep the interesting derived metrics behind closed algorithms and cloud accounts. Health Dashboard takes the opposite route:

Health Dashboard is designed to make personal health analytics auditable: every score should be traceable to raw inputs, formula version, confidence label, and human-readable explanation.

- **Self-hosted Apple Health / HealthKit analytics** — ingest your own data into your own PostgreSQL database.
- **Privacy-first operation** — the server can run without sending raw health history to a third-party wellness platform.
- **Reproducible derived metrics** — caches, daily scores, EnergyBank snapshots, and readiness redesign tables are rebuildable from stored inputs.
- **Evidence-based methodology** — scoring and calibration choices are documented in `SCORING.md`, `ENERGY_BANK.md`, and `STRESS_MEASUREMENT.md`.
- **Explicit missing-data states** — stale, imputed, and low-coverage inputs are surfaced instead of being silently turned into confident scores.
- **MCP interface** — AI assistants can query your health database through authenticated tools without needing a separate export workflow.

## Clients

Download the first-party iOS app, [Sync for Health Dash, on the App Store](https://apps.apple.com/us/app/sync-for-health-dash/id6762629294).

Two iOS clients can stream data into this server:

- **[health-sync](https://github.com/Dzarlax-AI/health-sync)** — first-party native client (Swift / SwiftUI). Sends 100+ HealthKit metrics in the background, includes a built-in read-only dashboard (Today / Sleep / Trends / Metrics) backed by the server's JSON API, and supports en / ru / sr UI locales.
- **[Health Auto Export](https://www.healthyapps.dev)** — third-party app, original integration path. Still fully supported via `/health`, `/health/hourly`, `/health/vitals`, `/health/workouts`.

Pick one — both write to the same tables and either can be used in isolation. The server doesn't care which client is talking to it as long as the `X-API-Key` header is right.

## How It Works

```mermaid
flowchart TD
    App["Health Auto Export (iOS)"]

    subgraph Server["Go Server (pure Go, no CGO)"]
        H["/health POST handler"]
        UI["Web Dashboard"]
        MCP["/mcp MCP Server"]
        BF["Backfill Scheduler (debounced 2 min)"]
        AI["AI Briefing (internal/ai)"]
        TG["Report Publisher"]
    end

    subgraph PG["PostgreSQL (shared instance)"]
        REG[("health_registry.users")]
        HR[("health_&lt;user&gt;.health_records")]
        MP[("health_&lt;user&gt;.metric_points")]
        HM[("health_&lt;user&gt;.hourly_metrics")]
        DS[("health_&lt;user&gt;.daily_scores")]
        AB[("health_&lt;user&gt;.ai_briefings")]
        ABB[("health_&lt;user&gt;.ai_briefing_blocks")]
    end

    Provider["AI Provider Adapter"]
    Gemini["Gemini API"]
    OpenAI["OpenAI Responses API"]
    Claude["Claude / AI"]
    Browser["Browser"]
    Inbox["In-app inbox / APNs push"]

    App -->|"POST /health X-API-Key"| H
    H --> HR
    H --> MP
    H -->|"trigger"| BF

    BF -->|"aggregate"| HM
    HM -->|"rollup"| DS

    DS -->|"raw metrics"| AI
    AI --> Provider
    Provider -->|"generateContent"| Gemini
    Provider -->|"responses"| OpenAI
    Gemini -->|"briefing text"| Provider
    OpenAI -->|"briefing text"| Provider
    Provider -->|"generated blocks"| AI
    AI -->|"cache"| AB

    AB -->|"ai insight"| UI
    AB -->|"prepend to report"| TG
    TG -->|"morning/evening"| Inbox

    Browser -->|"password auth"| UI
    UI -->|"reads"| DS
    UI -->|"fallback"| MP

    Claude -->|"Bearer token"| MCP
    MCP -->|"reads"| DS
    MCP -->|"fallback"| MP
```

Data is stored in layers:

- **`health_records`** -- raw JSON payloads, never modified
- **`metric_points`** -- parsed time series, append-only (3.7M+ rows)
- **`hourly_metrics`** -- pre-aggregated cache: per-hour per-source aggregates
- **`daily_scores`** -- daily rollups + readiness scores (auto-maintained)

The pre-aggregated tables are built automatically on startup and after each sync. They can be wiped and rebuilt at any time from `metric_points`.

## Frontend Workspace

The repository includes a lightweight pnpm workspace under `apps/web` for the
incremental React + TypeScript frontend migration. The current Go-rendered UI
remains the production route until the dedicated routing issue is completed.
Both clients consume the canonical OpenAPI contract in `contracts/openapi.json`;
the browser never receives database credentials, API keys, or a tenant/schema
selector.

Node.js 24+ and the pinned pnpm version from the root `package.json` are
required. Local frontend development does not require Docker:

```bash
pnpm install
make web-dev                 # Vite on http://127.0.0.1:4173
make web-check               # contract drift, types, lint, unit tests, build
make web-test-visual         # install Chromium and test responsive gauge geometry
```

Vite proxies same-origin `/api/*` requests to `http://127.0.0.1:8080` by
default. Set `HEALTH_API_PROXY_TARGET` to point at a different local backend.
The checked-in component fixture supports `?lang=en|ru|sr` and
`?fixture=normal|partial|stale|loading|unavailable|error`.

The monorepo also defines independent local image contracts:

```bash
make docker-build-backend    # Dockerfile.backend → health-backend:local
make docker-build-frontend   # apps/web/Dockerfile → health-frontend:local
make test-container-images   # build both and verify users, artifacts, labels, HTTP, and caching
make test-release-contract-helpers          # classifier, manifest, and release resolver unit checks
make test-compatible-image-pair-negative    # reject contract/revision mismatches before startup
make test-compatible-image-pair             # run the full routed backend/frontend pair harness
```

Both builds embed the current source revision and OpenAPI contract version as
OCI labels. The backend image preserves `/app/server` and
`/app/tenant_isolation`; the frontend is a non-root static Nginx runtime with no
Node.js toolchain or secrets. Its hashed `/assets/*` responses are immutable,
while `index.html` is not cached across releases. The static image deliberately
does not proxy `/api/*`: the browser uses same-origin API paths and the
production reverse proxy will route those paths to the backend.

On `main`, CI publishes the backend and frontend to separate GHCR repositories
as full-Git-SHA-tagged candidates. A changed component is published; an
unchanged component is resolved from the last authoritative compatible pair.
Tags can move, so the exact image digests—not the full-SHA tags—are the immutable
component identities. The digest pair is preflighted and exercised through the
routed harness, then recorded in a `compatibility-manifest.json` artifact and in
the `${repo}-pair:compatible` metadata image. That single metadata tag is the
authoritative atomic pair pointer. Component `latest` tags are updated afterward
for convenience only and must never be used to select a compatible pair.
Both component lanes call the same fail-closed release resolver so label,
revision, digest, role, and contract validation cannot drift between them.

The manual backend arm64 build uses the architecture-qualified
`${sha}-arm64` tag and is not part of the verified linux/amd64 pair. Building or
publishing these images does not switch the React UI: production routing is
changed only by a reviewed `release.env` and compose update.

## Quick Start

The standalone Compose stack uses PostgreSQL 17, creates the restricted
`health_admin` and `health_registry` database identities in a one-shot service,
then starts the application in tenant-isolation mode. On a fresh volume the
application creates the first `admin` tenant from `API_KEY` and `UI_PASSWORD`.

```bash
docker compose up -d
docker compose ps
```

The committed defaults are deliberately development-only. Before any shared or
production deployment, set an immutable `HEALTH_IMAGE` digest and override all
database passwords, `TENANT_DB_MASTER_SECRET`, `API_KEY`, and `UI_PASSWORD` from
secret storage. `TENANT_DB_BOOTSTRAP_DATABASE_URL` must use the same PostgreSQL
superuser password as `POSTGRES_SUPERUSER_PASSWORD`; `ADMIN_DATABASE_URL` and
`REGISTRY_DATABASE_URL` must likewise match the two passwords supplied to the
bootstrap service. URL-encode credentials embedded in URL-form DSNs.

The bootstrap container is intentionally not part of the running service. It
exits after success and is safe to start again: it validates and reuses the
existing mode-0600 rollback manifest instead of overwriting it. The manifest is
kept in the `health-db-identity-manifests` volume. Back up that volume and do not
run `docker compose down -v` while rollback may still be required. The main
application container never receives the bootstrap/superuser connection.

### External PostgreSQL

For an existing externally managed database, complete the fixed-identity
bootstrap and tenant migration in the [tenant isolation runbook](docs/TENANT_ISOLATION_RUNBOOK.md),
then run the image with its restricted isolation-mode connections. Legacy
single-schema installations can remain on `DATABASE_URL` while following that
cutover procedure.

```bash
# Legacy single-schema example
docker pull dzarlax/health_dashboard:latest

docker run -d \
  -e DATABASE_URL="postgres://health_user:pass@postgres:5432/aistack?search_path=health" \
  -e API_KEY=your-secret-key \
  -e UI_PASSWORD=your-dashboard-password \
  -p 8080:8080 \
  dzarlax/health_dashboard:latest
```

The backend image (port 8080) serves the JSON/MCP APIs, `/health*` ingest and
the sign-in documents (`/login`, `/setup`, `/auth/session`, `/logout`); it no
longer serves any dashboard pages, so `GET /` returns 404. The browser UI is the
separate `health_dashboard-frontend` image (static Nginx on its own port). It
does not proxy `/api/*`, so a working browser setup needs a reverse proxy that
sends `/api/*`, `/health*`, `/mcp*`, `/.well-known/oauth-protected-resource/mcp`,
`/login`, `/setup`, `/auth/session` and `/logout` to the backend and everything else to the frontend. The standalone
Compose stack above is API-only (enough for the iOS app, MCP and ingest); for the
full browser UI follow the Traefik pattern in `deploy/production/health/`. For
frontend development run `npm run dev` in `apps/web`: the Vite dev server proxies
those backend paths to `http://127.0.0.1:8080`.

The image is published on Docker Hub: [`dzarlax/health_dashboard`](https://hub.docker.com/r/dzarlax/health_dashboard).

## Configuration

All configuration is via environment variables:

| Variable | Required | Description |
|---|---|---|
| `DATABASE_URL` | Legacy mode only | Shared PostgreSQL connection for installations with tenant isolation disabled. |
| `TENANT_DB_ISOLATION_ENABLED` | No | Enables restricted per-tenant database identities. The standalone Compose stack sets this to `true`. |
| `ADMIN_DATABASE_URL` | Isolation mode | Restricted `health_admin` connection used only for tenant provisioning and migrations. |
| `REGISTRY_DATABASE_URL` | Isolation mode | Restricted `health_registry` connection used for registry access. |
| `TENANT_DATABASE_URL_BASE` | Isolation mode | PostgreSQL URL containing host/database parameters only; it must not contain user or password information. |
| `TENANT_DB_MASTER_SECRET` | Isolation mode | Base64/base64url secret that decodes to at least 32 bytes, used to derive tenant credentials. Store outside source control. |
| `TENANT_DB_MASTER_SECRET_VERSION` | Isolation mode | Positive version for the current tenant credential derivation secret. |
| `API_KEY` | Recommended | Protects `/health` (data upload) and `/mcp`. If not set -- endpoints are open. |
| `UI_PASSWORD` | Recommended | Password for browser sign-in at `/login` (single-user mode). |
| `ADDR` | No | Listen address. Default: `:8080` |
| `BASE_URL` | No | Used in logs for MCP URL. Default: `http://localhost:8080` |
| `REPORT_LANG` | No | Report language: `en`, `ru`, `sr`. Default: `en`. |
| `REPORT_TZ` | No | Timezone for report scheduling (e.g. `Europe/Belgrade`). Default: system local. |
| `AI_PROVIDER` | No | Active AI adapter: `gemini` or `openai`. Default: `gemini`. Configurable installation-wide in Admin UI. |
| `AI_MAX_OUTPUT_TOKENS` | No | Shared max output tokens for the active AI provider. Default: `5000`. |
| `GEMINI_API_KEY` | No | Gemini API key for AI morning briefing. Get free at [aistudio.google.com](https://aistudio.google.com/apikey). If not set — AI briefing disabled. |
| `GEMINI_MODEL` | No | Gemini model suggestion. Default: `gemini-2.5-flash`; editable in Admin UI. |
| `GEMINI_MAX_TOKENS` | No | Legacy fallback for upgrades. Prefer `AI_MAX_OUTPUT_TOKENS`. |
| `OPENAI_API_KEY` | No | OpenAI API key for direct Responses API access. |
| `OPENAI_MODEL` | No | OpenAI model. Default: `gpt-5.6-luna`; editable in Admin UI. |
| `OPENAI_REASONING_EFFORT` | No | OpenAI reasoning effort: `none`, `low`, `medium`, `high`, `xhigh`, or `max`. Default: `none`. |
| `HEALTH_HR_ZONES_BPM` | No | Four ascending BPM borders defining the five HR training zones (Z1<B1, Z2<B2, Z3<B3, Z4<B4, Z5≥B4), e.g. `116,135,154,173`. When set, `/health/workouts` ingest computes time-in-zone per workout. When unset, the `hr_z*_sec` columns stay NULL and ingest still succeeds. |

## Health Auto Export Setup

You need **two automations** in [Health Auto Export](https://www.healthyapps.dev) with different Time Grouping, both sending to filtered endpoints. The server automatically keeps only the right metric types from each endpoint -- no manual metric selection needed.

Ready-to-import automation files are in the [`automations/`](automations/) folder:

1. Transfer `automations/hourly.json` and `automations/vitals.json` to your iPhone (AirDrop, iCloud, email)
2. Open each file -- it will import into Health Auto Export automatically
3. Edit each automation in the app:
   - **URL**: replace `YOUR_SERVER:8080` with your actual server address
   - **Headers**: replace `YOUR_API_KEY` with your `API_KEY` value
4. Delete the old single automation (if upgrading from a previous setup)

### Automation 1 -- Hourly (activity & sleep)

1. Open **Health Auto Export** > **Automations** > **Create new**
2. Set **Destination**: `REST API`
3. Set **URL**: `http://your-server:8080/health/hourly`
4. Add **Header**: `X-API-Key: your-secret-key`
5. **Select Health Metrics**: `All Selected` (server filters automatically)
6. **Export Settings**:
   - Export Format: `JSON`
   - Export Version: `v2`
   - **Date Range: `Today`**
   - **Summarize Data: ON**
   - **Time Grouping: `Hours`**
7. **Sync Cadence**: Quantity `5`, Interval `Minutes`

### Automation 2 -- Vitals (heart rate, HRV, SpO2)

1. Create another automation
2. Set **URL**: `http://your-server:8080/health/vitals`
3. Same **Header**: `X-API-Key: your-secret-key`
4. **Select Health Metrics**: `All Selected` (server filters automatically)
5. **Export Settings**:
   - Export Format: `JSON`
   - Export Version: `v2`
   - **Date Range: `Since Last Sync`**
   - **Summarize Data: ON**
   - **Time Grouping: `Default`** (minute-level granularity for heart rate)
6. **Sync Cadence**: Quantity `5`, Interval `Minutes`

### Automation 3 -- Workouts (optional)

If you want individual workouts (runs, rides, strength sessions) ingested into the `workouts` table — for "how much did I run last month" or "time in Z4 last week" questions — add a third automation. This is independent of Automations 1 and 2: those handle metric points (steps, sleep, HR), this one handles per-workout summaries.

1. Create another automation
2. Set **URL**: `http://your-server:8080/health/workouts`
3. Same **Header**: `X-API-Key: your-secret-key`
4. **Export Type**: `Workouts` (not `Health Metrics`)
5. **Export Settings**:
   - Export Format: `JSON`
   - Date Range: `Since Last Sync`
6. **Sync Cadence**: e.g. `1 Hour` (workouts don't need minute-level freshness)

The endpoint stores summary fields only (duration, distance, energy, average / max HR, etc.) — per-second route polylines and per-minute HR samples are intentionally **not** persisted, since the goal is text-mode analysis, not map rendering. Re-uploads of the same workout are upserted by the workout's stable UUID, so it's safe to re-send the same range.

If `HEALTH_HR_ZONES_BPM` is configured, the ingest path also computes time-in-zone (Z1..Z5) from the per-minute HR samples in the payload and stores five integer columns per workout. Pick zone borders that match your physiology — the Karvonen (HR Reserve) method using observed MaxHR and resting HR is more accurate than the textbook `220 - age` formula.

Apple Health XML imports (`cmd/import` and the Admin import UI) also ingest `<Workout>` summaries into the same `workouts` table. XML exports provide nested `WorkoutStatistics` for distance, energy, and aggregate heart-rate fields on some workouts, so imported rows may include `distance_km`, `energy_kcal`, `avg_hr_bpm`, and `max_hr_bpm`. GPX workout routes are deliberately not imported. XML workouts with stable IDs are upserted by `external_id`; synthetic `applexml:` workout IDs are additionally deduplicated by stable workout window fields so corrected XML snapshots do not leave duplicate rows behind.

The `/health` endpoint (no suffix) still accepts all metrics unfiltered for backward compatibility.

> **Why two automations?** HealthKit redistributes cumulative metrics (steps, calories) across time buckets with fractional values. With minute-level grouping, the sum of these fractions exceeds the actual total by ~20-30%. Hourly grouping uses `HKStatisticsQuery` which returns correctly deduplicated totals. Instantaneous metrics (heart rate, SpO2) don't have this problem -- they are averaged, not summed -- so minute-level grouping preserves useful granularity.

> **Why `/health/hourly` and `/health/vitals`?** Both automations send all metrics, but the server filters: `/health/hourly` keeps only SUM metrics (steps, calories, sleep, distance), `/health/vitals` keeps only AVG metrics (heart rate, HRV, SpO2, temperature). This way you don't need to manually select metrics in the app -- the server handles separation.

## Multi-User Mode

The server supports multiple independent users, each with fully isolated data in their own PostgreSQL schema.

### How It Works

- A `health_registry` schema holds the users table (`health_registry.users`).
- Each registered user gets their own schema: `health_<username>` (e.g. `health_alice`).
- All metric data, caches, and settings are isolated per user — no data crosses schema boundaries.
- The server detects multi-user mode automatically when `health_registry.users` is non-empty.

### Prerequisites

The database role must be able to create schemas:

```sql
GRANT CREATE ON DATABASE aistack TO health_user;
```

### First-Time Setup

On first run with an empty registry, generate a secret capability (`openssl rand -hex 32`), set it as `SETUP_TOKEN`, and restart the server. The server redirects traffic to `/setup`; enter that token with the new admin credentials. Keep the token out of logs and source control. Setup closes permanently once the first registry user exists, after which the token may be removed or rotated.

### Adding More Users

Admin users can manage accounts via the **Admin** panel (`/admin` > Users section):
- Create users with username, optional email, and password
- Each new user gets an auto-generated API key and an isolated `health_<username>` schema

### Authentication

OIDC is optional. A standalone installation needs no Authentik, Cloudflare, or
other identity provider: per-user API keys and the local password login remain
available. Browser authentication and machine credentials are separate contracts.

The default `BROWSER_AUTH_MODE=existing` preserves these methods:

| Method | How |
|---|---|
| **Authentik ForwardAuth** | Set `TRUST_FORWARD_AUTH=true` and an explicit `TRUSTED_FORWARD_AUTH_NETWORK=<cidr>[,<cidr>...]` (or plural alias). Startup fails closed without the CIDR allow-list. The proxy must strip client-supplied identity and forwarding headers. |
| **Username + password** | Login form at `/login`. Passwords are stored with bcrypt. Browser cookies contain opaque 30-day session tokens, not password hashes. Passwords must fit bcrypt's 72-byte input limit. |
| **API key** | `X-API-Key` header (for iOS app sync and MCP). |

| Configuration | Required | Purpose |
|---|---|---|
| `SETUP_TOKEN` | Fresh interactive setup | Secret one-time capability for first-admin `POST /setup`; generate with `openssl rand -hex 32`. |
| `TRUST_FORWARD_AUTH` | No | Enables Authentik identity headers only when explicit trusted CIDRs are also configured. |
| `TRUSTED_FORWARD_AUTH_NETWORK(S)` | With ForwardAuth | Comma-separated proxy CIDRs; no private or loopback default is implied. |

#### Optional Cloudflare Access web login

`BROWSER_AUTH_MODE=cloudflare` replaces the browser ForwardAuth/local-session
path with a verified Cloudflare Access application JWT on every request. Health
maps a configured, verified email to an **existing** local account; its tenant
and admin permissions still come from Health's registry. It does not create,
merge, or promote users. This mode does not accept the old Health `auth` cookie
or issue another 30-day local session.

Native API keys continue to work independently, including when the IdP is not
configured or its signing-key endpoint is unavailable. Health MCP retains its
own optional OAuth configuration and API-key/opaque Bearer support. Enabling web
Access does not change the MCP issuer, subjects, scopes, or refresh tokens.

The maintainer switched the Health browser login from **Authentik to Cloudflare
Access** on 17 October 2026, retaining the existing hostname and local accounts.
The Health MCP integration also uses a separate **Cloudflare Managed OAuth**
connection on the same hostname, at `/mcp/oauth`. The native API-key endpoint
remains `/mcp`; generic external JWT OAuth is still optional for other
self-hosters. Neither deployment choice requires an IdP for token-based access.
See [Cloudflare Access configuration and migration](docs/CLOUDFLARE_ACCESS.md)
for both modes, the two-user mapping, native-route exceptions, CSRF and session
behavior, deployment verification, and rollback.

Cloudflare Free also limits uploads to 100 MB per request. Health's bulk-import
handler accepts larger archives directly, so agree on a private large-import
path or chunked-upload support before proxying the hostname; an Access bypass
does not remove that network limit. The maintainer uses private SSH/API access
with the existing token for large archives. The migration guide covers this boundary.

Existing installs that predate bcrypt keep working: the first successful password login upgrades that user's legacy SHA-256 password hash to bcrypt. Existing browser cookies from older releases are intentionally invalidated once; log in again after deployment.

### Legacy Single-User Mode

If no `health_registry` schema exists (fresh install without setup wizard), the server can run as a single-user install using env-var credentials: `API_KEY` + `UI_PASSWORD`. Data lives in the `health` schema. This mode also uses opaque server-side sessions for browser auth.

---

## Web Dashboard

Available at `/` -- authentication required.

Features:
- **Dashboard** -- today's metrics with trend vs yesterday, sparklines, and featured 7-day charts
- **Health Briefing** -- daily summary with z-score readiness, sleep analysis, insights, and health alerts
- **Metrics view** -- full list of available metrics with latest values; click any to open its chart
- **Metric charts** -- time series with auto-bucketing (minute / hour / day)
- **Settings** (`/settings`, all users) -- report/notification preferences, Apple Health import
- **Admin** (`/admin`, admins only) -- cache status, backfill controls, AI provider/key/model/reasoning config, data gap detection, **data quality audit** (impossible-value scan + soft-suspect z-score sweep + manual weekly digest trigger), user management
- URL hash state -- shareable links like `/#metric=heart_rate&from=2026-01-01&to=2026-01-31`

## MCP Server

The native `/mcp` endpoint works with an API key, without OIDC, Cloudflare or
an available JWKS endpoint. Optional authentication profiles are independent:

| Endpoint | Optional authentication | Tenant selection |
| --- | --- | --- |
| `/mcp` | External RS256 JWT OAuth via `MCP_OAUTH_*` | Exact issuer subject mapped to an existing username |
| `/mcp/oauth` | Cloudflare Managed OAuth via `MCP_ACCESS_*` | Verified Access email mapped to an existing username |

The Cloudflare profile is disabled by default. When enabled, the exact
`/mcp/oauth` endpoint serves the same read-only tools with stateless transport.
Health verifies a signed assertion on every request and resolves the active
local tenant again; a cookie, MCP session ID or tool argument cannot select a
different user. Use a separate MCP Access application audience from the browser
application. See [Cloudflare MCP setup](docs/MCP_OAUTH.md#cloudflare-managed-oauth).

Available at `/mcp` for AI analysis via Claude or other MCP-compatible clients.

Authentication: `Authorization: Bearer your-api-key` or `X-API-Key: your-api-key` header.

OAuth-protected MCP clients use an external authorization server configured with `MCP_OAUTH_ISSUER`, `MCP_OAUTH_JWKS_URL`, `MCP_OAUTH_RESOURCE`, and `MCP_OAUTH_READ_SCOPE`. Set `MCP_OAUTH_SUBJECT_MAP` to a JSON object mapping exact issuer `sub` values to existing Health usernames. Leave all five variables unset to keep OAuth disabled and use API keys; partial OAuth configuration fails startup. The resource must be the canonical public HTTPS MCP URL ending in `/mcp`. OAuth metadata is published at `/.well-known/oauth-protected-resource/mcp`. When OAuth is enabled, Bearer credentials with exactly two dots are treated as JWTs and never fall back to API-key auth; an opaque API key containing two dots must be sent with `X-API-Key`. OAuth mode uses stateless MCP transport to prevent session state from crossing tenant identities.

For OpenAI connector setup, use the exact redirect URI shown by the connector management page. Do not assume one callback URL applies to every deployment: `https://chatgpt.com/connector_platform_oauth_redirect` applies when the authorization server advertises RFC 9207 issuer identification and accepts the matching `iss`; otherwise use the callback-ID URI supplied by OpenAI. Configure authorization-code flow with PKCE S256 and validate the MCP resource as the token audience. The external token must carry the configured read scope, and its issuer and subject mapping must match exactly. API-key authentication remains available for clients configured with a key.

Claude Desktop config (`~/Library/Application Support/Claude/claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "health": {
      "url": "http://your-server:8080/mcp",
      "headers": {
        "Authorization": "Bearer your-secret-key"
      }
    }
  }
}
```

Available tools:

> **Breaking MCP change:** `sql_query` has been removed. Existing clients must migrate before rollout: use `get_metric_data`/`summarize_metric` for time series, `compare_periods` for comparisons, `get_sleep_summary` for sleep, `find_anomalies` for outliers, `get_weekly_summary` for weekly rollups, and workout tools for workout data. Deploying this release makes old `sql_query` calls return “tool not found”; rollback requires deploying the previous server version, with no database rollback or migration required.

| Tool | Description |
|---|---|
| `get_health_briefing` | Daily health briefing with readiness score, server-owned `readiness_serving` freshness/confidence metadata, sleep analysis, activity, insights, and alerts. Supports `lang` (en/ru/sr). |
| `get_readiness_history` | Composite readiness scores (0-100) and server-derived bands for the last N days. Use `get_health_briefing` for today's freshness/confidence contract. |
| `list_metrics` | List all available metrics with record counts and date ranges. |
| `get_dashboard` | Today's summary with trend vs yesterday. |
| `get_metric_data` | Time series for a single metric with minute/hour/day buckets. |
| `summarize_metric` | Statistical summary + daily breakdown for the last N days. |
| `compare_periods` | Compare a metric between two date ranges. |
| `get_sleep_summary` | All sleep phases per night in one response. |
| `get_sleep_balance` | Saved 14-period sleep-duration balance for an optional tenant-local wake date (defaults to today). Includes the manual goal and coverage state for each period; missing snapshots return `balance: null`; incomplete snapshots preserve `balance_hours: null`. Read-only and does not recalculate. |
| `find_anomalies` | Days where a metric was statistically unusual. |
| `get_weekly_summary` | Week-by-week aggregates for one or more metrics. |
| `get_personal_records` | All-time highest and lowest daily values per metric (`max_*`, `min_*`) with the catalog `good_direction`; `best_*`/`worst_*` only for higher-is-better metrics. |
| `list_workout_types` | Discover the distinct workout activity names recorded (e.g. "Outdoor Run", "Indoor Cycling") with counts and date ranges — call before `list_workouts` / `workout_stats` to find the exact name to filter on. |
| `list_workouts` | List Apple Health workouts (runs, rides, strength) in a date range with summary fields and time-in-HR-zone. Optional name filter. |
| `get_workout` | One workout by its HAE UUID. |
| `workout_stats` | Aggregate counters for workouts in a range: count, total duration, distance, energy, avg/max HR, total time-in-HR-zone. |

See [Remote MCP OAuth setup](docs/MCP_OAUTH.md) for the connection steps, token limitations, and actions requiring operator approval.

### Readiness serving contract

`/api/health-briefing` and MCP `get_health_briefing` expose `readiness_serving` as the canonical contract for clients that need to render score freshness or uncertainty. Prefer this grouped object over recomputing state from dates or metric counts client-side.

```json
{
  "readiness_serving": {
    "status": "fresh | missing | stale | data_accruing | low_coverage | capped",
    "confidence": "final | provisional | low",
    "reason": "missing_same_day_evidence",
    "components": [
      {
        "metric": "heart_rate_variability",
        "present": true,
        "freshness": "ok | missing | stale",
        "confidence": "final | provisional | low",
        "sample_count": 4,
        "missing_reason": "missing_same_day_value"
      }
    ]
  }
}
```

The legacy top-level `readiness_confidence`, `readiness_cap_reason`, and `readiness_components` fields remain for compatibility. `readiness_serving.status` is the display-oriented summary: `missing` means a core same-day input is absent, `data_accruing` means same-day data exists but is still too sparse for final confidence, `low_coverage` means a quality/coverage gate fired, and `capped` means a safety or coherence cap changed the displayed score without implying missing data.

## Daily Reports

The server publishes two daily reports to the in-app inbox (with an iOS push when a device is registered):

- **Morning** (once you are up: from the typical wake time, sent as soon as the wake is confirmed) -- Headline (most notable cross-metric signal of the day), Energy Bank verdict ("push hard / moderate / active recovery / rest"), Readiness, Alerts, Sleep, Yesterday (full activity + cardio retrospective), Recovery, plus an AI-generated `🎯 Plan for today`
- **Evening** (about an hour before the typical bedtime, 19:00–23:00) -- "today so far" snapshot: dashboard cards (steps, calories, exercise), Energy Bank current vs morning capacity, Readiness trend, top insights

Rule-based bullets are always rendered (grounded in medical literature); when an AI provider is configured, its text is layered underneath each section as `🤖 ...` annotation, never as a replacement.

**Smart-retry**: the morning report waits until last night's sleep data has "settled" — record exists, last segment ended ≥45min ago (handles the wake-walk-dog-sleep-again case), no fragments ingested in the last 20min. If conditions aren't met, sending is deferred and retried on each new data batch (or every 15min by the scheduler) until the cap (an hour after the typical wake time, 12:00 while it is unknown). At the cap, a stale-data banner is prepended and the report fires anyway, so a watch-off day still gets a notification.

**Per-metric freshness banners**: when sensor data is silent, sections are replaced with banners instead of showing days-old numbers — `🔕 Apple Watch off` (HRV+RHR silent ≥36h), `📵 Phone not syncing` (step_count silent ≥24h), `😴 No sleep recorded` (sleep_total silent ≥36h).

Report times are not configured. They follow the profile's rhythm (`storage.DeriveReportSchedule`): the morning report is due from the typical wake time (published `insight_day` value, else the median of the last 14 canonical wake times; 08:00 while unknown), the evening report one hour before the typical bedtime (median sleep onset of the 14 nights before last night, at least 7 measured; clamped to 19:00–23:00; 21:00 while unknown), and daytime messages fall between the first full hour after waking and the evening report (09:00–21:00 while unknown). The former `REPORT_MORNING_*`, `REPORT_EVENING_*`, `REPORT_MORNING_CAP` variables and the stored hour settings are ignored. Daytime messages and all their rules, including the rest signal, are on by default; a profile can still switch them off.

### AI Morning Briefing

When the active AI provider has an API key (from env or Admin UI), the server generates one concise morning explanation through its adapter. Gemini and direct OpenAI Responses API are built in; OpenAI defaults to `gpt-5.6-luna` with reasoning effort `none`. The rule engine first selects the authoritative verdict, up to three reasons, and the action. The provider receives that decision plus date-aligned health metrics and returns a structured `SYNTHESIS` explanation of at most 60 words. The generation operation is capped at 600 output tokens regardless of the broader provider setting.

The briefing is triggered after 05:00 when today's step count exceeds 300 (confirming the user is awake). Smart-retry runs every 15 min until `MorningCapHour` is reached (or the adaptive cap from `GetTypicalWakeTime + 60min` when ≥7 days of per-segment sleep data are present); each tick re-evaluates the exact SYNTHESIS evidence and generation fingerprint hash, regenerating only `SYNTHESIS` when it changes.

The synthesis is cached in `ai_briefing_blocks` using a hash of the exact evidence packet plus provider, model, reasoning, output limit, and prompt revision. Existing four-block cache rows remain available as a rollout fallback, but a valid `SYNTHESIS` row always takes precedence.

The AI insight also appears in the dashboard hero section, served by a dedicated `/api/ai-briefing` endpoint (returns `{insight, blocks, generating, disabled}`) so a cold cache never blocks `/api/health-briefing`. The web dashboard polls every 60s while the cache is warming and surfaces a ✨ marker on fresh updates. The prompt template is in `internal/ai/prompt.txt`.

Provider, per-provider keys/models, OpenAI reasoning effort, and the shared output limit are configurable installation-wide in Admin UI. Provider keys are never returned to the browser; entering a new key replaces the stored value, while an explicit checkbox clears it. Model discovery returns suggestions from the selected provider, but the field remains editable. Switching providers does not delete the inactive provider's settings and does not automatically fall back across providers.

### Weekly Data-Quality Digest

In addition to the daily reports, the server sends a **weekly data-quality digest** every Monday morning (configurable via the `weekly_digest_dow` setting, 0=Sunday … 6=Saturday). The digest counts impossible/suspect values per metric, missed sleep nights, and watch-off windows over the past 7 days. Suppressed when there are no findings to avoid notification fatigue.

Trigger manually from the Admin UI's "Data quality audit" section (also exposes `Run audit` and `Mark suspects + clean impossibles` buttons).

## Loading your history

You no longer need an Apple Health export. The iOS app uploads the whole history straight from HealthKit: in the app open **Settings › Upload data again**, choose **All time** (or a shorter depth) and start the upload. The app sends the history in chunks; already sent chunks stay on the server, so an interrupted upload can be started again later. These history uploads never trigger reports, Inbox items or push notifications (see "Deep history upload" in `CLAUDE.md`).

The web upload of an Apple Health export (formerly Settings › Import, `/api/import/upload` and `/api/import/status`) has been removed.

### Apple Health export via CLI (operators)

An operator can still import a full Apple Health export (iPhone Settings › Health › Export All Health Data) on the server:
```bash
DATABASE_URL=postgres://... go run ./cmd/import --file path/to/export.zip --batch 100000
```

The import streams the XML to avoid memory issues with large files. Percentage metrics (SpO2, body fat, walking asymmetry, etc.) are automatically normalized from Apple Health's fraction format (0.96) to percentage scale (96%).

The CLI import uses a staged storage path:

1. create one logical `import_runs` row and one `health_records` row for the export;
2. read `HealthData@exportDate` as the snapshot freshness timestamp, falling back to import start only when it is unavailable;
3. stream parsed metric points and workouts into persistent staging tables keyed by `import_run_id` with bulk database operations, without holding a transaction for the full XML parse;
4. promote staged rows in one final transaction, recording coverage metadata and provenance, then clean the staging rows for that run;
5. invalidate affected aggregate rows and run one cache rebuild after commit.

If XML parsing or staging fails, the import is marked failed with parsed/staged counters, staging rows for that run are cleaned, and no aggregate cleanup/backfill is run. Startup and new import setup also clean staging rows from failed/committed runs and only clearly abandoned `running` imports. The old row-by-row `BulkInsertPoints` path is retained only for narrow compatibility helpers.

After import, run `make energy-backfill` (CLI) or open **Settings → Historical EnergyBank** (web UI) to compute retrospective EnergyBank snapshots from the imported daily scores. This unlocks per-user verdict band calibration; without it, the cold-start defaults are used until the live orchestrator has accumulated 30+ days of snapshots on its own.

## Multi-Device Source Priority

When multiple devices record overlapping data (Apple Watch, iPhone, RingConn), the system selects one source per metric per day:

**Activity metrics** (steps, calories, distance, exercise):
1. **Apple Watch** (Ultra / Apple Watch) -- preferred
2. **iPhone** -- fallback
3. **Other** -- last resort

**Sleep metrics** (sleep_total, sleep_deep, sleep_rem, sleep_core, sleep_unspecified, sleep_awake):
1. **RingConn** -- preferred (more accurate sleep tracking than Watch)
2. **Apple Watch** -- fallback
3. **Other** -- last resort

Sources that report classified stages (Apple Watch with sleep tracking on) emit `sleep_deep` / `sleep_rem` / `sleep_core`. Sources without stage tracking (iPhone Sleep Schedule, older Apple Watch, RingConn before firmware Y) emit `sleep_unspecified` instead — coarse "just asleep" time that pre-rollout used to inflate `sleep_core`. Stacked sleep charts render `sleep_unspecified` as its own 5th band so a "Core" row only ever means actual Core Sleep stage time.

This priority is applied consistently across dashboard, daily scores, readiness computation, and briefing API. For chart visualizations, MAX of per-source totals is used.

### Apple Health Import & Auto Export Conflict Resolution

Apple Health XML export is treated as a timestamped HealthKit snapshot, not as a permanent lock on historical rows:

- XML import supersedes older live / Health Auto Export rows on the same exact `(metric_name, date, source)` key.
- Live/mobile data ingested after that XML snapshot is considered fresher and can overwrite the exact key.
- A later XML export may supersede those rows again as a newer HealthKit snapshot.
- Rows missing from a newer XML snapshot are cleaned up conservatively only within coverage groups proven by staging metadata; the importer does not delete every row in a broad `min_date` / `max_date` range.

This lets full exports repair old HealthKit history while still allowing the first-party app to keep recent data fresh.

## Readiness Score

A composite 0-100 score reflecting current recovery state, computed from z-scores against a 30-day personal baseline.

### Methodology

Each metric is converted to a **z-score** (standard deviations from personal mean), then blended:

- **Today** (60%) -- immediate reactivity to last night's sleep, current HRV
- **7-day trend** (40%) -- accumulated fatigue, sleep debt, training load

Component weights:

| Component | Weight | Direction | Reference |
|-----------|--------|-----------|-----------|
| HRV | 40% | Higher = better | Plews et al. (2013), Buchheit (2014) |
| Resting HR | 25% | Lower = better | Buchheit (2014) |
| Sleep | 35% | Duration + consistency | Walker (2017), Huang et al. (2020) |

Sleep scoring includes:
- **Duration z-score** vs personal baseline
- **Absolute penalty** for <6h or >9.5h (U-shaped mortality curve, Li et al. 2025)
- **Consistency penalty** when 7-day CV >15% (Huang et al. 2020)

Score mapping: `score = 70 + z × 15`, clamped to [0, 100].

| Score | z-score | Meaning |
|-------|---------|---------|
| 70 | 0 | Your personal baseline ("normal you") |
| 85 | +1 | One SD above baseline (good day) |
| 55 | -1 | One SD below baseline (rough day) |
| 100 | +2 | Exceptional (capped) |

### References

- Plews et al. (2013). *Training adaptation and heart rate variability in elite endurance athletes.* IJSPP.
- Buchheit (2014). *Monitoring training status with HR measures.* IJSPP.
- Bellenger et al. (2016). *HRV-guided training improves performance.* MSSE.
- Walker (2017). *Why We Sleep.* Scribner.
- Huang et al. (2020). *Sleep irregularity and cardiovascular disease.* JAHA.
- Li et al. (2025). *Sleep duration and all-cause mortality.* Sleep Medicine Reviews.

### See also

- [`SCORING.md`](./SCORING.md) — full methodology for all scores (Readiness, Sleep, Activity, Cardio, Energy Bank), with thresholds, references, and per-section calculation logic.
- [`ENERGY_BANK.md`](./ENERGY_BANK.md) — design spec for Energy Bank v2 (asymptotic state machine, cross-user validation methodology, personalization roadmap).

## Maintenance

```bash
DATABASE_URL=postgres://... make dev              # run locally for development
DATABASE_URL=postgres://... make build            # compile binary (pure Go, no CGO)
DATABASE_URL=postgres://... make backfill         # rebuild caches incrementally
DATABASE_URL=postgres://... make backfill-force   # wipe and fully rebuild all caches
DATABASE_URL=postgres://... make import FILE=...  # import Apple Health export
make docker-up        # build and start with Docker Compose
make docker-down      # stop all services
```

Cache tables are rebuilt automatically on server startup (incremental, last 48h) and after each sync (debounced, 2-minute delay). Use `make backfill-force` only after code changes to aggregation logic.

Dependencies are managed through Go modules (`go.mod` / `go.sum`). The repository does not commit `vendor/`; CI and Docker builds download modules using the normal Go module cache/proxy path.

Schema migrations (new columns on `daily_scores`, etc.) auto-apply on startup via `EnsureIndexes()` — uses `ADD COLUMN IF NOT EXISTS`, so existing deployments pick them up without manual SQL. Fresh installs get the full schema from `CREATE TABLE IF NOT EXISTS` paths in `internal/storage/db.go`.

### One-off: seed the persistent review tenant

Use `cmd/seed_review_tenant` to provision the local review/screenshot tenant (`review` / `health_review`) with synthetic-only data. The seed is anchored to tenant-local today by default, keeps a rolling 120-day window so today and the previous month are always populated, and rebuilds the derived review tables after inserting points.

```bash
DATABASE_URL=postgres://... go run ./cmd/seed_review_tenant --dry-run
DATABASE_URL=postgres://... go run ./cmd/seed_review_tenant --days 120 --anchor today --reset-window
```

The command refuses non-review usernames/schemas, does not enable AI settings, and prints rollback SQL after a successful run.

### One-off: backfill historical `sleep_unspecified`

The v2.3 split routes coarse-asleep time (RingConn, iPhone Sleep Schedule, older Apple Watch) into a dedicated `sleep_unspecified` metric instead of inflating `sleep_core`. New data lands correctly automatically once the v2.3 iOS client (or `cmd/import` with the updated XML mapping) is in use. **Historical rows imported before v2.3 still sit under `sleep_core`** — to retroactively split them:

```bash
DATABASE_URL=postgres://... go run ./cmd/migrate_sleep_unspecified --dry-run  # count candidates
DATABASE_URL=postgres://... go run ./cmd/migrate_sleep_unspecified            # apply + targeted cache rebuild
```

The script does the full job: UPDATE the `metric_points` rows in place, then rebuild **only** the affected `hourly_metrics` and `daily_scores` rows via the same per-date code path the server uses on every `/health` ingest. No `make backfill` step needed — and crucially no `--force` rebuild of the whole history, which would take hours for the sake of a few thousand sleep rows. Predicate widens "no stage siblings" to a **±1 calendar day** window per source so Apple Watch staged nights crossing midnight are correctly recognised and left alone. Idempotent — re-running after a successful pass is a no-op. Skip it entirely if you'd rather keep old days "as-they-were" and only have new days correct.

**Multi-user installs:** the script touches the single schema resolved from `search_path` in `DATABASE_URL`. Run it once per tenant — point `search_path` at each `health_<user>` schema in turn:

```bash
# tenant 1
DATABASE_URL="host=... search_path=health_alice ..." go run ./cmd/migrate_sleep_unspecified

# tenant 2
DATABASE_URL="host=... search_path=health_bob ..." go run ./cmd/migrate_sleep_unspecified
```

(Single-tenant legacy installs keep using the `health` schema and run once.)

**Edge case** ([#76](https://github.com/Dzarlax-AI/health_dashboard/issues/76)): the `±1 calendar day` window protects cross-midnight Apple Watch nights, but as a side effect, if a source ever emitted any `sleep_deep` / `sleep_rem` fragments — even on a single night — then `±1 day` around those nights stays in `sleep_core` regardless of whether those specific rows are coarse. Re-running the script does not retry these. False negatives are silent. For an external operator who wants a stricter pass after a clean re-import, a `--strict-same-day` flag may be added later; the current loose predicate is sized for the common case (Apple Health export + iOS sync).

## Backups

Data is in PostgreSQL. In multi-user mode each user has their own schema. Backup all health schemas at once:

```bash
# All schemas (registry + all user schemas)
docker exec infra-postgres-1 pg_dump -U health_user aistack \
  --schema=health_registry --schema="health*" > health_backup.sql

# Single user schema
docker exec infra-postgres-1 pg_dump -U health_user aistack --schema=health_alice > alice_backup.sql
```

Or use the unified backup strategy from the personal-ai-stack monorepo (`pg_dumpall`).
