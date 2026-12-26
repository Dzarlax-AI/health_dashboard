# Health Dashboard client API

The client API is the tenant-aware JSON surface shared by the browser UI,
the `health-sync` iOS application, and trusted machine clients. The canonical
machine-readable contract is [`contracts/openapi.json`](../contracts/openapi.json).

## Compatibility policy

Existing `/api/*` paths remain canonical. A parallel `/api/v1/*` tree is not
introduced until there is a real breaking migration to perform.

Contract changes are additive by default:

- existing paths, operations, parameters, and success response schemas remain;
- existing required fields remain required;
- existing field types and nullability remain accepted;
- existing query-parameter values remain accepted;
- documented enum values are never removed;
- new optional fields and new open-enum values may be added;
- legacy fields stay until the supported clients no longer depend on them.

`contracts/openapi.compat.json` is the protected compatibility baseline.
`make contract-check` rejects a current contract that removes a baseline path,
operation, parameter, success response schema, response schema/property,
required guarantee, accepted type/null value, or enum value.
Updating that baseline is a breaking-change review action, not a routine
generation step.

## Authentication and tenant resolution

The same endpoints support two client authentication modes:

| Client | Credential | Tenant resolution |
|---|---|---|
| iOS and trusted machine clients | `X-API-Key` header | Backend resolves the matching tenant from the registry. |
| Browser | Opaque `auth` cookie | Backend resolves the session user and tenant from the registry. |
| Browser behind Authentik | Trusted ForwardAuth headers establish a local session | Headers are accepted only from configured trusted proxy networks. |

Ordinary requests use the authenticated profile. On operations supporting an administrative target, an administrator may select a different schema from the tenant registry. The backend validates this choice before opening its tenant connection. Settings, import and webhook operations that also serve ordinary profiles apply the override only after checking administrator privileges. The operation metadata records admin-only routes with `x-required-role: admin`.

Clients must not send `X-authentik-*` headers themselves.

## Locale behavior

Server-localized content accepts `?lang=en|ru|sr`. Any other value falls back
to English. The iOS app intentionally has two localization layers:

- native chrome follows the iOS app locale;
- health content follows the server `report_lang` returned by `/api/settings`
  and is forwarded as the `lang` query parameter.
- `reader_gender` of `/api/settings` (`masculine`, `feminine` or empty) is the
  grammatical gender of the AI texts in Russian and Serbian. Without it they avoid
  showing one. `POST /api/settings` accepts the same values; the texts of today are
  written anew after a change.

## Common reads

The first TypeScript dashboard depends on these machine-described operations:

| Endpoint | Purpose | Important partial states |
|---|---|---|
| `GET /api/health-briefing` | Rich current-day health state | Optional headline, EnergyBank, sleep quality, readiness serving state, illness/context/check-in signals. When enabled for the tenant, `sleep_duration_comparison` carries the dated comparison and its evidence together so Today can explain the displayed value locally. `sleep` is required but may be `null`. |
| `GET /api/ai-briefing` | Non-blocking AI narrative | `generating=true` means poll; `disabled=true` means hide AI; empty content is valid. |
| `GET /api/today-insights` | Server-owned Today hero and Sleep/Recovery/Energy explanations | Today-only. Every primary/domain insight has a non-empty `title`, `observation`, and `meaning`; `answer_kind` distinguishes confirmed personal evidence, a provisional pattern, factual context, and data guidance. |
| `GET /api/monitor-series` | History of one Today monitor tile (`key`, `from`, `to`) | Same basis as the tile: breathing and SpO2 are the overnight (main sleep window) means by wake date, wrist temperature is the sleeping sample, resting heart rate and HRV the daily means. Days without a value are absent, never `0`. |
| `GET /api/dashboard` | Lean cache-backed metric cards | Returns the latest complete hourly-cache day and may be empty for a fresh tenant; it never synchronously scans raw metric points. |
| `GET /api/readiness-history` | Readiness trend | Empty `points` is valid; `days` is clamped to the documented range. |
| `GET /api/energy-history` | Day or intraday EnergyBank trend | The `granularity` discriminator selects day or hour point shape; empty `points` is valid. |

The OpenAPI response schemas are generated from the Go values encoded by the
handlers. Named transport envelopes live in `internal/api`; health calculation
and persistence types remain in `internal/health` and `internal/storage`.

## Registered operations and clients

The [route inventory](../contracts/route-inventory.tsv) records the supported methods, access boundary, OpenAPI coverage and consumers observed at each path. It includes compatibility fragments, inbound sync, probes and MCP operations. The client column reports static references at the path level. An empty column means the scan found no literal call in those clients. Background processing runs inside the server and uses the storage operations directly.

Run `make contract-check IOS_CHECKOUT=../health-sync` to compare both live client trees with the registered backend routes and the generated contract. Backend-only CI reads the reviewed iOS inventory and rescans React and Go templates. After an intentional change, run `python3 scripts/check-client-routes.py --ios ../health-sync --write` and review the diff. Client JSON belongs under `/api/`. Native ingestion uses its own delivery protocol. HTML fragments exist for the remaining Go pages.

For a chart that only displays quantities, request `GET /api/metrics/data?metric=step_count&bucket=day&view=quantity&from=2026-01-01&to=2026-01-31`. Use `range=all` in place of `from` for the entire history. The server resolves the effective aggregation and chooses the published or fallback series. Clients needing observed extrema or per-source values request the full projection. Existing URLs continue to support released clients.

The iOS request client sends `Accept: application/json`, refuses to follow an
authentication redirect silently, and decodes server errors separately from
JSON responses.

### Native ingestion: sync sessions and history uploads

`POST /health` accepts these optional request headers. All are additive;
a client that sends none of them behaves as before.

| Header | Meaning |
|---|---|
| `X-Sync-Session` | Same value on every chunk of one chunked upload. Derived caches refresh once for the union of the session's dates. |
| `X-Sync-Session-Total` | Number of chunks in the session: chunks already posted plus those still queued. The server uses the latest positive value it received in the session, so the total may shrink (for example when empty chunks are skipped); a constant total works as before. A replayed chunk (a chunk number already counted) does not change the total. |
| `X-Sync-Chunk` | Chunk number (a non-negative integer, unique in the session; pieces of a chunk split after a 413 reuse it). With it, the server counts distinct chunk numbers: a chunk resent after a lost response does not complete the session early, and a session resumed after a pause keeps its count. Without it, every processed POST counts, as before. A history chunk resent with the same session, number and body returns its original receipt `id` (also when the copies overlap). A history upload never overrides a sleep period or night stored by an ordinary sync, whatever the order of arrival; it only fills absent nights or replaces its own earlier history versions. |
| `X-Sync-Kind: history` | Marks a deep-history upload. The receipt is processed exactly like an ordinary upload with the same metrics contract, so the stored values and their grain are identical. History uploads never publish a report, Inbox item or push and never start a check-in; an ordinary sync that follows still does. History uploads do not use the sleep candidate extension. Other values are ignored. |

`POST /health/workouts` takes none of these headers: it stores the receipt,
answers at once and upserts each workout by its external `id` in the profile's
ingest queue, so a resent workout is idempotent and a running recomputation
never delays the answer. `ingested` counts the workouts accepted for writing,
`failed` the unreadable ones; a failed write is retried by the server.
It starts no report, Inbox item, push, check-in or derived-data refresh, so a
history workout upload needs no `X-Sync-*` header and any sent is ignored.
A successful batch wakes the tenant's optional Today AI worker. It reads the
current stored summaries and reuses a reviewed response for unchanged input.

The session is only a hint for batching work. The server keeps durable
journals of dirty dates and of sleep balance recomputations, so a lost
chunk, a restart or a session that never completes cannot leave derived
data incomplete.

The JSON response keeps `status` and `id` and may add optional fields:

- `sync_kind`: `"history"` when the receipt was stored with the history
  marker. A server without history support omits it.
- `sleep_package`: present when the upload carries `sleep_period_coverage`
  or `completed_sleep_episodes`.
  - `status` is `accepted` (every period passed validation), `partial`,
    `rejected`, or `pending` (validation could not run because of a
    transient server error; the server retries the receipt itself, and this
    is never a rejection).
  - `dates` lists the wake dates of the package.
  - `rejected_dates` and `reason` describe the rejection.

  A rejection is deterministic: resending the same chunk returns the same
  result, so a history job should finish as incomplete with the rejected
  dates. `accepted` means valid. If a durable write then fails transiently,
  the server retries it itself.

The minimal history sleep package is accepted as is. It contains
`night_sleep_total` with its `night_sleep_coverage`, and
`sleep_period_coverage` and `completed_sleep_episodes` for the same dates.
It has no stage points or summaries.

### Device fields of the sources (`metric_sources`)

An upload may describe the devices behind the source names of its points:

```json
{"data": {"metric_sources": [
  {"source": "<name, as in the points>", "source_bundle": "com.apple.health", "source_product_type": "Watch7,5"}
], "metrics": []}}
```

- The list is optional. An entry needs `source` and at least one of the two
  other fields. `source` must equal the points' `source` byte for byte; it
  stays the key of the points.
- Strip the UUID from `com.apple.health.<UUID>`: it identifies a device.
- A name may appear several times with different models. When they are
  different kinds of device, the server falls back to the name.
- Fields are trimmed; one longer than 128 bytes or with control characters is
  ignored. At most 64 entries are read. A malformed list or entry is dropped:
  it never rejects the upload or loses points.

The server uses the list only to tell a watch, a phone and a ring apart when
it chooses between sources. Responses do not change.

### Combined step totals in metrics contract v2

For `step_count`, the combined hour and day series select one device per
hour. Positive Apple Watch or Ultra totals have first priority, followed by
iPhone and other sources. The highest total wins within a tier. If the
only usable v2 hourly observation is zero, the combined series reports zero.
The daily series and latest value sum the selected hours. For example, 35
Watch steps during a morning hour and 100 phone-only steps during an evening
hour contribute 135 steps. Use `by_source=1` for individual device series.
At a clock change both occurrences of a repeated hour contribute to its
single chart label after independent device selection. When a legacy hour
has lost source observations, its previous total is retained until confirmed
restoration or withdrawal.

### Metric catalogue metadata

`GET /api/metrics?lang=en|ru|sr` returns the existing array of series with stable
`name`, localized `display_name`, `units`, `count`, `min`, and `max` fields.
`count` and catalogue date bounds retain their hourly-cache row semantics;
the count is not the number of original HealthKit samples.

The optional `unit_status` is `known`, `unknown`, or `mixed`. `units` is non-empty
only when complete raw-history evidence agrees on one non-empty unit. Missing
or incomplete evidence is `unknown`; multiple distinct unit strings are `mixed`.
Even equivalent spellings are not normalized here. This read-only metadata does
not convert values, rewrite history, or change chart aggregation.

When localized display names collide, the optional `variant_label` supplies a
localized identifier label. Series keep their individual names and histories;
a collision does not establish that their data should be merged. Older clients
may ignore both fields. New clients should tolerate absent and future metadata
and must not guess units or metric provenance from the name.

### AI briefing compatibility

`sections[]` is the canonical ordered and extensible AI shape. Released iOS
models also understand the combined `insight`, `blocks`, and named top-level
fields (`sleep`, `yesterday`, `recovery`, `recommendation`). The server emits
all of these compatibility representations from the same cached blocks.

New clients should render `sections[]`, then fall back to named blocks or
`insight` only when talking to an older server.

### Refresh after an upload

Clients re-read `/api/today-insights` as soon as a live upload is acknowledged,
before the server has calculated it. Until then the response keeps its facts
and reports `generation.state=generating` with `retry_after_seconds`; clients
ask again after that delay. It covers receipt processing, the derived-state
pass and the publication of the day's verdict, ends three minutes after the
upload at the latest, and is never set by a history upload
(`X-Sync-Kind: history`). The state lives in the server process, so after a
restart clients keep their ordinary cadence. Profiles without the insight
preview are not affected.

### One conclusion of the day

When `verdict.conclusion` is set, `verdict.title` and `verdict.reason` are the
one conclusion of the day and the last sentence of `reason` is the advice.
`action` and `evening` are then absent; clients add no advice of their own.
`day_story` carries the same words (`text` is the first two sentences, `context`
the rest). The wording may change from the ready phrase to an AI one without a
change of `conclusion`. `update_label` says that data about past hours arrived.
With `include_today` an AI wording is marked by `day_story.ai` and repeated in
`ai_insight`; without it neither is sent, so it is never shown twice.
`norm_change` (block `today.norm`) is present for three days after the activity
norm moved.

### Today Insights safety boundary

`/api/today-insights` is a personal-observation surface, not a medical
monitor. The server owns facts, data state, evidence and any action; a client
must not infer a diagnosis, prognosis or treatment from `answer_kind`.

- `confirmed_personal` means a closed server claim passed its documented
  evidence gate.
- `provisional_pattern` describes current, not-yet-final data and never carries
  a health action.
- `factual_context` explains an available fact without claiming an individual
  physiological conclusion.
- `data_guidance` identifies a material data limitation. `gap_reason` is
  machine-readable and `remediation_id`, when present, is an optional data
  action rather than health advice.

The optional `claim_id` is server-owned. The current B0 sleep claim,
`recent_sleep_below_reference`, is disabled by default and can use only the
canonical `completed_night_sleep` records. It never falls back to a dashboard
sleep card or `daily_scores.sleep_total`. A confirmed current-evening claim
can expose the compact `next_step` with ID `wind_down` on each qualifying
evening. The separate seven-day `action_event` cadence remains an internal
reporting/delivery boundary, not a reason to hide the in-product next step.
`wind_down` belongs only to the Sleep domain; it does not replace the main
daily decision or authorize an AI provider to create another action.

AI framing for Today Insights is separately opt-in (`today_insights_b1_enabled`)
and disabled by default. It additionally requires a tenant-scoped record of a
passing frozen-corpus quality gate; a bare boolean cannot activate a provider.
During product review, an admin may instead enable the tenant-only
`today_insights_b1_preview_enabled` flag. Preview permits the same closed
claim packet and validators for that tenant only, but is never a quality
approval and is exposed as `generation.narrative_mode: "preview"` so clients
can label it accordingly. A provider outage, invalid response or either
disabled flag never removes the deterministic server explanation.

When B1 is enabled and a domain-specific provider response passes validation,
the corresponding `domains[].insight` may additionally contain:

```json
"narrative": {
  "text": "A short, evidence-grounded explanation.",
  "claim_ids": ["server_claim_id"],
  "evidence_ids": ["server_evidence_id"]
}
```

This overlay is optional and applies only to Sleep, Recovery, or Energy. It
does not replace the server-owned `observation`, `meaning`, `next_step`,
evidence, or data state. Clients may prefer non-empty `narrative.text` for
presentation, but must fall back to `observation` and `meaning` when it is
absent. Clients must not interpret its prose as a new claim or construct an
action from it.

Admins inspect or change these tenant-scoped rollout gates through
`GET`/`POST /api/admin/today-insights/config`; the POST body may contain only
the boolean keys `today_insights_b0_enabled` and
`today_insights_b1_enabled` and `today_insights_b1_preview_enabled`. Enabling
the release gate is an operator decision after
coverage or output review, never an automatic side effect of deployment. B1
returns `409 Conflict` until an admin submits a reviewed corpus/evaluation
artifact to `POST /api/admin/today-insights/b1-quality-gate`; the server
independently revalidates its canonical checksum, three runs and quality rule,
then persists only the approval metadata. `GET /api/admin/today-insights/config`
also exposes `b1_quality_gate_approved`, `b1_preview_enabled`, and
`b1_narrative_mode` (`disabled`, `preview`, or `approved`).
It also exposes `b1_quality_gate_matches_active_ai`: changing the active
provider, model, reasoning, B1 prompt, response schema, or claim-packet
contract makes B1 ineffective until that exact configuration has a newly
recorded quality gate.

## Dates, timestamps, and units

- Calendar dates use `YYYY-MM-DD` in the tenant report timezone.
- Timestamps are JSON strings; EnergyBank v2 `ts` values are RFC 3339
  date-times rendered with the tenant timezone offset.
- `DashboardResponse.last_updated` remains the latest ingest receipt timestamp
  (`health_records.received_at`); it is not a cache bucket label.
- `DashboardResponse.cache_state` is `complete`, `updating`, or `unavailable`.
  A response in `updating` continues to serve the prior complete snapshot;
  `cache_completed_at` is the RFC 3339 timestamp of that snapshot and is
  absent only when no complete snapshot exists.
- Older metric endpoints may expose database timestamp strings. Consumers
  must not reinterpret them as UTC without an explicit offset.
- Units are server-provided strings. Clients format them but do not recompute
  health values or aggregation semantics.

## Errors

Current guarded client endpoints preserve existing behavior:

- `200 application/json` for successful responses;
- `302` with `Location` for missing interactive authentication or initial
  setup;
- `400 text/plain` where an endpoint rejects an invalid parameter;
- `500 text/plain` when the tenant read or JSON encoding fails.

The API does not yet impose a new JSON error envelope because changing all
released client error handling is outside issue #212. A future additive error
contract should be introduced deliberately and continue serving legacy
clients during its compatibility window.

## Generation and verification

```bash
make contract-generate  # refresh contracts/openapi.json
make contract-check     # validate generation drift and compatibility
```

Do not regenerate `contracts/openapi.compat.json` during normal development.
It changes only after an explicitly reviewed breaking-contract decision.
The generator refuses that file as an output path, and CODEOWNERS requires an
explicit owner review when the protected baseline changes.

## Report history and notification settings

`GET /api/reports/history` and `GET /api/reports/history/{id}` expose immutable
prepared report variants and transport outcomes within the authenticated tenant.
The list defaults to the last 30 local days with limit 20 (maximum 100); `from`,
`to`, `kind` and a stable continuation cursor are supported. Legacy deliveries
have `content_available=false`, and foreign IDs return 404. Returned HTML is a
string of data and must not be executed. Reads never generate AI or send messages.

`GET /api/settings` includes `report_daytime_enabled` (initially false),
`report_daytime_start_hour` (9) and `report_daytime_end_hour` (21).
Partial `POST /api/settings` retains the existing string-valued map contract.
Daytime boolean/hour values are validated before any settings are saved; hours
are 0–23, unequal, with overnight windows supported. No tenant is activated by
this release. See [delivery contracts](INSIGHTS_AND_REPORT_HISTORY.md).

### Sleep source preference

The authenticated user's `GET /api/settings` includes `sleep_sources` (exact known source strings) and `preferred_sleep_source`. A partial POST with `{"preferred_sleep_source":""}` restores automatic selection. A nonempty selection must belong to the same tenant's available sources or be its already-saved preference. Invalid choices return HTTP 400 and all changes in that request are rejected.

New sleep comparisons can carry the preferred source and selection reason recorded with the calculation. The actual source remains in `source`. Older results can omit the reason. A device label from legacy points and an opaque sync source ID are independently selectable when their identities differ.

### Metric display and window follow-ups (additive)

- `GET /api/section/{key}` charts carry optional `color_token` (`heart`, `cardio`, `activity`, `sleep`, `readiness`; `warn`/`good`/`danger` are reserved for status) next to the unchanged hex `color`/`color_dark`. Mapping: HRV and resting HR -> heart; SpO2, VO2 max, respiratory rate -> cardio; steps, active energy, exercise -> activity; sleep stages -> sleep; readiness -> readiness. Source: `sectionMeta` in `internal/ui/sections.go`.
- `GET /api/metrics` items and `GET /api/metrics/data` responses carry optional `axis_min`/`axis_max` (the `axis_hint` of the metric presentation catalog): SpO2 80-100, other `%` metrics 0-100, omitted otherwise (and for archive types with two historical percent scales).
- `GET /api/metrics` items take `display_name` from the metric presentation catalog (`name` stays the machine id; metrics outside the catalog keep their id; colliding names keep `variant_label`) and carry optional `short_name`, `plain`, `good_when`, `good_direction` (`lower_better`, `higher_better`, `target_band`, `neutral`) and `unit_label`. `GET /api/section/{key}` chart `label` is the catalog short name.
- `GET /api/metrics/data` accepts `days=N` (1-3660): N inclusive days ending at `to` (default today in the account time zone); explicit `from` wins. Responses echo the resolved `from`/`to` (not for `range=all`).
- `GET /api/sleep/nights` accepts `days=N` (1-366, same rule) and `latest=1`, which returns only the newest night with sleep data regardless of age (`from`/`to` then equal that date; `from`, `to`, `days` are ignored). Without any of them behavior is unchanged.
- `GET /api/energy-history?granularity=day` echoes the effective `days` row limit and `from`/`to`, the first and last date of the returned points (omitted without points). The hour mode is unchanged.
- `GET /api/notifications/preferences` carries optional `inbox_status` (`active`) and `push_status` (`active`, `no_devices`, `disabled`, `unavailable`; omitted if the device count cannot be read). The deprecated Telegram fields are unchanged and have no status.

## Server-driven screens (`GET /api/screens/{key}`)

Plan: `docs/ai-plans/2026-12-11-server-driven-blocks.md`. Types and rules:
`internal/api/screens.go`; golden responses: `internal/api/testdata/screens/`.

A screen is an optional `hero` block (drawn at the top with the page header)
plus ordered `blocks`. The server computes every value and writes every text
in `report_lang`; numeric fields only size arcs, bars and chart marks. Catalog
v1 has six block types (`ring`, `value_cards`, `breakdown`, `chart_stacked`,
`list`, `insight_slot`) and one action (`open_explanation`, shown as an
explicit control labelled `action.label`).

Evolution follows `/api/explanations/{key}`. The only negotiation is the
catalog version (see "Screen catalog v2" below):

- clients skip unknown block types and blocks whose required payload fields
  are missing, keep the order of the rest, and ignore unknown fields;
- unknown `state`, `tone`, `unit`, `stage`, `icon` or `action.kind` values fall
  back to the neutral default (`state` = ready; unknown action = no control);
- a published block type is frozen: only optional fields that render
  correctly when absent are added; a different meaning is a new type name;
- extensible string fields carry no schema enum, so new values never fail
  `make contract-check`.

Client state rules:

- a 200 with `enabled: true` and at least one renderable block replaces the
  stored copy; an explicitly empty `blocks` without `hero` means "no data yet"
  and also replaces it; blocks of which none renders is a failed response;
- `enabled: false` or a 404 for the route means the screen configuration is
  off: drop the stored copy for that screen and show the built-in screen;
- 401/403 or an account change drop the account's stored copies;
- a stored copy shown offline always shows its observation date.

`503` means a source read failed; the server never sends a partial 200.

`widget` is the short form of `today` for a phone widget. It is on exactly when
Today is on and needs catalog 2. The hero is a `ring_row` with energy, recovery
and sleep in that order; the block `widget.activity` (`ring_row`) adds steps and
exercise minutes, which have no `fraction`. The person chooses the main number of
the widget among the five; the values beside it are the first others in this
order. A value of another day has its date in `caption`, a missing value is a
dash without `fraction`. The block `widget.verdict` (`callout`) is the conclusion
of the day, absent when there is none.
The block `widget.tiles` (`tile_grid`) is for the watch: `load`, the load of the
day with an arc in `fraction`, then the `resting_hr`, `hrv` and `spo2` tiles of
the Today monitor, unchanged. A tile the monitor does not have is absent.
`value_short_text` is the value without its unit for a watch face. These values
stay out of the `ring_row` blocks because the released phone widget lists every
value of those.
The client shows these texts as they are and computes nothing.

`/api/screens/{key}` and `ScreenView` are in the protected baseline
`contracts/openapi.compat.json` from their first release, so the v1 shape is
frozen by `make contract-check`. Screen arrays are never `null`: an empty
`blocks` or chart `points` array has its own meaning. The server validates
every view before sending it (`ScreenView.ValidateCatalog`; `Validate` is
catalog v1): a view with data has a
`date`, a preliminary block comes with `labels.preliminary`, actions name a
known explanation key and a calendar date, chart dates are unique and values
are finite and non-negative.
A profile enables each screen independently via `screen_config_<key>_enabled`.

This route is the mobile presentation of the canonical Sleep operations. The
rules (night and source selection, the comparison with the personal norm and
its caption) live in shared domain functions that `/api/sleep/*` use too. The
React Sleep page keeps its own components on `/api/sleep/*`, because it offers
night history, all-time ranges, the sleep balance and the goal editor that the
screen does not describe.

### Trends overview (catalog v10)

`GET /api/screens/trends?catalog=10&days=7|30|90` compares the last `days`
completed days (ending yesterday, tenant-local) with the previous equal
period. Today is never compared; it appears only in the `trends.readiness`
stat and the charts. Blocks, any of which may be absent:
`trends.headline` (callout: the most noticeable change, "no noticeable
changes" or "not enough data"), `trends.compare` (type `comparison`),
`trends.readiness` (stat), `trends.history` and `trends.sleep_history`
(`chart_line` with `coverage_text`; missing days are gaps), `trends.sections`.

`comparison` carries `from`, `to`, `previous_from`, `previous_to`,
`period_text`, optional `note`, `value_label`, `baseline_label`, `change_label` (localized column names) and `rows`. Each row has `id`, `label`,
`status` (`better`, `worse`, `up`, `down`, `stable`, `insufficient`),
`status_text`, `days`, `days_with_data`, `previous_days_with_data`,
`coverage_text`, optional `tone`, `trend`, `navigation`, and `value_text`,
`baseline_text`, `change_text` (always present unless `insufficient`). Row ids today: `readiness`, `sleep_duration`, `energy` (bank at the end of
each day), `steps`, `exercise`; clients must accept any id. The
change is the difference of the shown, rounded values. Catalogs 2-9 (released
apps) receive the same overview in blocks they already render: the periods
and note as `text` (`trends.compare_period`), one `list` row per metric
(`trends.compare`: value, then baseline, change, status and coverage in the
subtitle, tone and navigation) and chart coverage appended to the caption.
The screen still needs the per-profile flag `screen_config_trends_enabled`.

### Personalized panels (catalog v9)

The sleep and energy screens and the activity and cardio sections may return
`panels`, an ordered array of localized ExplanationView objects. A panel key
identifies an embedded explanation, not necessarily a standalone endpoint.
Reuse its blocks for the full sheet. Skip unknown keys and keep the previous
screen when the response is older, panels are absent or the profile flag is off.

* Sleep supports sleep_duration, sleep_score and sleep_need for the selected
  wake date. The last requires an exact published result. Stage data stays in
  the regular sleep blocks.
* Activity compares the recorded steps through the last observed hour with
  prior days through that hour. Workouts keep the catalog 5 shape.
* Cardio uses the metric catalog's unit and comparable-source policy. Each
  fact carries its own measurement date, including infrequent readings.
* Energy keeps its v8 explanation. Strain and stress are separate indices.
  Neither is a deduction from the energy reserve.

### Energy and recovery (catalog v8)

Only energy and the recovery section opt into v8. The optional
`explanation` matches the published hero date, value, language and action.
Use the embedded blocks for both the compact card and full explanation.
Linked explanations still open by key. Fall back to the original screen if
the detail is absent, the server negotiates an older catalog or a value is held.

Use `energy.drain` for the split or `energy.balance` for the stored totals.
A missing contribution is unknown or disabled. Only explicit values represent
numbers. The split subdivides the total and must never be added to it.
`readiness.baseline` and `readiness.previous` compare the score against
different references. Render only available comparisons with their supplied
`tab_label` and `subtitle`. Optional energy `timeline` days are newest first,
with local HH:MM points in ascending order. Do not fill missing observations.
Catalogs 1 through 7 omit both fields. Profile screen flags still apply.

### Metric detail (catalog v7)

`GET /api/screens/metric?catalog=7&metric=walking_speed&days=30&lang=ru`
uses the same profile opt-in as v6. Setting `screen_config_metric_v7_disabled=true`
disables the extension independently. Keep the built-in detail available for
disabled screens and lower catalog responses. Only metric detail clients
request v7. Other screens keep their current request versions.

* The server resolves each catalog key against the dbt presentation entry.
  The metric name is preserved. The daily quantity reader uses the v2
  aggregation. A source change limits comparisons to the latest comparable
  observations. An optional comparison failure leaves the series accessible.
* `signed: true` allows negative points and range endpoints. Dates remain
  unique and ascending. `kind: records` displays dated labels, one per
  recorded day. Value 1 signifies presence only, never a severity or count.
  This is also the fallback for unknown keys and ambiguous units. Preserve
  access to detailed history and source selection.
* `last_available` must precede `from` and match the screen date. Only this
  case permits an empty points array. Omit band, trend and reference.
* The optional trend is a localized dbt comparison. It may describe a
  specific previous reading rather than a week. No generation endpoint or
  additional client request is needed.

### Metric detail (catalog v6)

`GET /api/screens/metric?catalog=6&metric=step_count&days=30&lang=ru`
requires the per-profile setting `screen_config_metric_enabled=true`.
Catalogs 1–5 never receive the new block. Existing screens and Today bundles
keep their previous request versions. New clients use the built-in metric
detail for disabled, unsupported, malformed or unavailable screens. The
synthetic night series has no interchangeable raw metric and shows an
unavailable state instead. No metric screen is stored on disk.

The required `metric_series` has one ordered, sparse calendar sequence.
`from` and `to` are inclusive profile dates. `date` is the latest observed
day, even when earlier than `to`. The window is 7, 30 (default), or 90 days.
Points carry a numeric value for geometry and a localized text with unit.
Preserve a measured zero, leave holes for missing days and never connect
a line across a gap. Coverage counts observed dates, not wear time.
Reference copy applies only to the latest point. Optional band (low, high,
label) and trend describe a fixed window ending yesterday in the profile
timezone, regardless of chart selection. The band uses the middle 50% of
observations from 28 completed days, rounded to display precision, with
at least 14 observations including one in the last week. Trend compares
means across at least five matched weekday pairs in adjacent seven-day
windows. Night values require a usable baseline and matching cohort.
Today's resting pulse may be described separately. Missing fields hide
only their own presentation. The metric.about text explains the measure.
Other catalog details use the existing localized plain field when available.

The optional trend can include a dated comparison. The dbt metric_day_context
macro selects the largest absolute same-weekday change visible in the most
recent completed week before inspecting other channels. Require five weekday
pairs and a difference of at least 3 bpm or 1,500 recorded steps. Compare
sleep by wake date (30 minutes), prior-day recorded active energy (both
100 kcal and 20% of the earlier value) and morning readiness (5 points).
These are editorial filters, not clinical thresholds. A single paired day
is descriptive only. Omit unavailable or ambiguous channels independently.
No new client request or field is required.

- `step_count` uses contract v2 daily totals and a best-effort dbt comparison
  through the last observed local hour. Discard mismatched dates or values.
- `resting_heart_rate` uses daily metric data. Its related-metric action opens
  `night_heart_rate` from confirmed readiness nights by wake date, with a
  comparable baseline only when fresh. Existing monitor links keep their own basis.
- `six_min_walk_distance` and `six_minute_walking_test_distance` retain
  distinct identities and use individual daily points. Uncertain units
  or an empty range fall back to the built-in history path.

### Screen catalog v2

Plan: `docs/ai-plans/2026-12-11-server-driven-screens-all.md`. Types and
rules: `internal/api/screens.go` (v1 types) and `internal/api/screens_v2.go`
(v2 types). Golden responses: `testdata/screens/v2_*.json`; adversarial
client fixtures: `testdata/screens/client_v2_*.json`.

**Negotiation.** `GET /api/screens/{key}?catalog=N`. Absent, invalid or `1`
means catalog v1. A client requesting 2 or higher receives the requested
catalog up to the server maximum. An enabled response echoes the negotiated
`catalog` and any normalized `params`. Each field and block type requires its
catalog version or higher. A screen that requires a newer catalog answers
`enabled: false` to an older client. Unknown
query parameters are ignored and an invalid value falls back to its default;
the route never answers 400 for them.

The `energy` screen requires catalog 2. Its `days` parameter selects a 7-, 14-, or 30-day calendar window ending today in the profile timezone (default 14). The hero carries the published value and its observation date, including held values. The history chart omits missing days and leaves the series key absent for a stored NULL.

**Catalog v4.** Today puts the existing insight slot immediately after the verdict, before findings and the monitor. The client can expand the current preview in place. Partial scores use a localized caption. A held value keeps its observation date. Catalogs 2 and 3 retain their original block order and captions. Catalog 1 uses native Today.

**Catalog v3.** A list with `collapsed: true` renders as a disclosure,
initially closed, with the block title as its label. Energy includes its daily
snapshots list only from catalog 3, newest first, skipping days without a value.

**New `ScreenView` fields** (all optional): `catalog`, `params` (string to
string, the normalized parameters), `range` (`{param, options[], selected}`, a
period switch: request again with `param=<option>`) and
`refresh_after_seconds` (a hint for when to request again; clients bound it to
30..900 s).

**Navigation.** A new optional `navigation` field on blocks, `list` rows,
`value_cards` items, `ring_row` items, `callout` and `tile_grid` tiles. It is
a separate type, `ScreenNavigation`, because the published `ScreenAction`
(`kind`, `key`, `date`, `label`, all required) stays `open_explanation` only.
An element may carry both: tap runs `navigation`, the "?" control runs
`action`.

- `kind: open_screen` with `screen`, optional `params` and `label`;
- `kind: open_metric` with `metric`, `label` and an optional `monitor`
  (`key` required; `title`, `value_text`, `state_text`, `range_text`, `as_of`,
  `explanation_key`, `explanation_date`, `band {low, high}` optional). `band`
  is in the chart's units and is left out when the tile geometry differs from
  the chart (wrist temperature: the detail header shows `range_text`).

`open_screen` targets are a closed table (`ScreenNavigationTargets`),
independent of which screens the server serves: `sleep` and `today` (no
params), `trends` (`days` 7/30/90), `energy` (`days` 7/14/30) and `section`
(required `section` cardio/activity/recovery/sleep, `days` 7/30/90). A monitor
`key` is one of `resting_hr`, `hrv`, `respiratory_rate`, `wrist_temp`, `spo2`
and its `metric` is exactly `resting_heart_rate`, `heart_rate_variability`,
`respiratory_rate`, `wrist_temperature`, `blood_oxygen_saturation`
respectively; `wrist_temp` never carries `band`. When `range` is present,
`range.param` is `days` and `params.days` equals `range.selected`.

A navigation of an unknown kind or without its required fields is dropped;
the element stays.

**New block types** (payload field named like the type):

| type | required | optional |
|---|---|---|
| `ring_row` (also allowed as `hero`) | `items[]` 1-3 with `id`, `title`, `value_text` | per item `fraction` 0..1, `caption`, `tone`, `as_of`, `navigation`, `action` |
| `chart_line` | `unit`, `series[]` (`id`, `label`), `points[]` (`date`, `values{id: number}`) | series `color_token`; `area`, `axis{min,max}`, `band{low,high}`, point `text`, `caption`, `accessibility_label`, `compact` |
| `chart_bar` | as `chart_line` | as `chart_line` plus `stacked` |
| `text` | `paragraphs[]` (non-empty strings) | `title` |
| `stat` | `value_text`, `label` | `caption`, `badge{text, tone}`, `as_of` |
| `callout` | `title` | `body`, `badge{text, tone}`, `lines[]`, `tone`, `note`, `navigation`, `action` |
| `tile_grid` | `tiles[]` >= 1 with `id`, `title`, `value_text` | per tile `icon`, `state_text`, `tone`, `range{low, high, value}`, `range_text`, `note`, `as_of`, `navigation`, `action` |

Existing types gain optional fields only: `list` rows `tone`, `navigation`,
`action`; `value_cards` items `tone`, `trend` (`up`, `down`, `flat`),
`navigation`, `action`. The insight slot `today` joins `sleep`, `recovery`,
`energy`.

**Open strings.** `unit`: `hours`, `minutes`, `percent`, `score`, `bpm`, `ms`,
`count`, `kcal`, `steps`, `km`, `celsius`, `number` (unknown: plain number).
`icon`: `moon`, `wake`, `gauge`, `watch`, `ring`, `phone`, `heart`,
`activity`, `leaf`, `energy`, `thermometer`, `lungs`, `bolt`, `walk`, `waveform`, `drop`, `bed`, `safety`, `trend_up`, `calendar`, `stack` (unknown:
no icon). `color_token` is a design-system token key (unknown: neutral); hex
colors are never sent. Chart dates and values: a missing series key is a gap,
never zero; values are finite (negative values are allowed, unlike v1
`chart_stacked`).

**Server guard.** `ScreenView.ValidateCatalog(n)` runs on every response. For
v1 it keeps exactly the old rules and rejects any v2 type or field. For v2 it
also rejects: unknown navigation kinds or missing navigation fields, empty
paragraphs, `band` with low above high, `fraction` outside 0..1, a `ring_row`
with other than 1-3 items, and duplicate ids (blocks, ring items, tiles, chart
series). Clients still skip bad parts defensively
(`client_v2_unknown_parts.json`, `client_v2_malformed.json`).
