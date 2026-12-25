# Production frontend

This directory is a reference template of the Health Dashboard production
Compose definition. A real deployment keeps its own copy outside this public
repository, with its own network names (`HEALTH_PROXY_NETWORK`,
`HEALTH_DB_NETWORK`), runtime `.env` and `release.env`; never copy those back
into Git. `make test-production-routing-config` checks this template; run it
with `PRODUCTION_COMPOSE=/path/to/docker-compose.yml` to check a deployment's
own copy the same way.

The stack keeps exactly one Go backend. It adds a static frontend and splits
Traefik ownership into four boundaries:

- `/health*`, `/mcp*`, and the exact `/.well-known/oauth-protected-resource/mcp` discovery path stay on the backend without Authentik redirects. Health owns MCP authentication and OAuth metadata.
- `/api/*` stays on the backend without a browser ForwardAuth redirect. The
  backend validates native `X-API-Key` credentials or the selected browser
  mode's credential (local session in existing mode, Access JWT in Cloudflare mode).
- `/login`, `/setup`, `/auth/session` and `/logout` are backend-owned and reach the backend through the narrow `health-auth` router (browser middleware, priority above the frontend routers). The Go server-rendered pages are removed. There is no catch-all backend router: a path that no router claims gets Traefik's 404.
- only GET/HEAD requests for `/`, `/sleep`, `/activity`, `/cardio`, `/recovery`, `/energy`, `/inbox`, `/inbox/*`, `/settings`, `/admin`, `/metrics`, `/metrics/{name}`, and `/assets/*` may move to the
  frontend. The backend has no handlers for those page paths.

## Prepare a release

Authenticate Docker to GHCR, then resolve the authoritative pair pointer:

```bash
./scripts/resolve-production-pair.sh \
  --mode cutover \
  --browser-auth existing \
  --host health.example.com \
  --output deploy/production/health/release.env

docker compose \
  --env-file deploy/production/health/release.env \
  -f deploy/production/health/docker-compose.yml \
  config
```

`release.env` contains no secrets, is ignored by Git, and records the exact pair
digest, component digests, revisions, contract version, and route mode.
The tenant schema release gate deliberately overrides the backend selection
through `HEALTH_IMAGE`; the Compose definition gives that audited value
precedence over `HEALTH_BACKEND_IMAGE`.

The backend runtime env (root-only, holds secrets and APNs relay settings) is
selected by `HEALTH_RUNTIME_ENV_FILE`. Pass `--runtime-env /path/to/runtime.env`
once; later updates of the **same** output carry the saved path over, so the
regenerated file works with the schema gate as installed. Without a saved or
explicit value the line is omitted and Compose falls back to `.env`. The
resolver parses only that key and accepts only plain path characters.

## Browser authentication profile

Browser auth and frontend route selection are separate settings. The resolver
accepts `--browser-auth existing|cloudflare`:

- `existing` preserves an Authentik ForwardAuth middleware;
  standalone installations can instead use the default local login/API keys
  through their own deployment without any IdP.
- `cloudflare` selects the backend Access verifier for document/assets routes
  and sets the backend's `BROWSER_AUTH_MODE=cloudflare`. Native API, ingestion,
  MCP and webhook rules retain their own authentication boundaries.

The release records `HEALTH_BROWSER_AUTH_MODE` and its derived middleware.
Updating the **same** release output without this flag preserves its saved
profile. A new output defaults to `existing`; pass the flag explicitly when
creating a Cloudflare deployment artifact. Invalid or duplicate saved profiles
fail rather than silently changing auth. Runtime `BROWSER_AUTH_MODE` in the
production container is selected by this release profile; the generic root
`.env.example` setting remains useful for standalone deployments.

For an approved Cloudflare migration, configure all four `CLOUDFLARE_ACCESS_*`
settings in the root-only runtime env, then resolve the pair:

```bash
./scripts/resolve-production-pair.sh \
  --mode cutover \
  --browser-auth cloudflare \
  --host health.example.com \
  --output deploy/production/health/release.env
```

Never source the release file as shell code. It contains public release
metadata, and the resolver parses only the saved enum when preserving a mode.
Do not set the Cloudflare profile on an old image without its verifier. Check
both the resolved container mode and browser middleware before deployment.

The middleware lives on the Health containers, calls
`/_internal/cloudflare-access/verify`, and forwards only the assertion header
and cookie. It does not synthesize a username or bootstrap a Health session.
The backend validates browser API JWTs and still accepts native keys without
an IdP. See [the authentication migration guide](../../../docs/CLOUDFLARE_ACCESS.md).

## Route modes

- `cutover` (the only supported mode): GET/HEAD for `/`, `/sleep`, `/activity`, `/cardio`, `/recovery`, `/energy`, `/inbox`, `/inbox/*`, `/settings`, `/admin`, `/metrics`, `/metrics/{name}`, and `/assets/*` go to the frontend.
- `canary` and `rollback` were removed: the backend no longer serves any browser UI, so a route-level fallback to "the Go root" does not exist. The resolver rejects them. To roll back, restore the previous `release.env` (and compose file, plus `worker.env.before-<sha>` for dbt workers), rerun the deploy gate with the restored `HEALTH_BACKEND_IMAGE`, then recreate the frontend from the same files (`docker compose --env-file release.env -p health -f docker-compose.yml up -d --no-deps --wait health-frontend`) so the backend and frontend digests stay a verified pair. Verify both running image digests against `release.env` and load one browser page. No database change is involved.

Generate a new `release.env` for every release. Do not hand-edit router
rules:

```bash
./scripts/resolve-production-pair.sh --mode cutover --host health.example.com --output /secure/release.env
```

## Required evidence before cutover

1. `make test-production-routing-config`,
   `make test-production-traefik-rules`, and the compatibility-pair harness pass.
2. Both containers report healthy and only one `health-receiver` exists.
3. QA succeeds for RU, EN, and SR.
4. Every active user receives their own data/roles. `/api/session` reports capabilities only; it does not expose a tenant ID. Verify request-to-tenant isolation separately, without logging medical records.
5. `/health*` and `/mcp*` retain API-key/bearer behavior.
6. `/login`, `/setup`, `/auth/session`, and `/logout` reach Go through `health-auth`; `/`, `/sleep`, `/activity`, `/cardio`, `/recovery`, `/energy`, `/metrics`, `/settings`, and `/admin` reach React.
7. Restoring the previous `release.env` rehearses a rollback without a DB change. It retains the selected browser auth profile; auth rollback is separate.
8. For Cloudflare mode, real edge/browser cookie delivery, expiry/recovery, account switching and CSRF denial pass. Keep native keys usable with IdP unavailable. Local tests alone cannot prove edge transport.

Production restart or route changes require a separate explicit approval.
