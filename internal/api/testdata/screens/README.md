# Screen contract fixtures (catalog v1)

Golden responses of `GET /api/screens/sleep` (plan
`docs/ai-plans/2026-12-11-server-driven-blocks.md`). The iOS app copies them
into its test bundle and decodes every file.

- `sleep_*.json` — responses the server may send. `screens_test.go` decodes
  each into `ScreenView`, requires `Validate()` to pass and the file to be in
  canonical form.
- `client_*.json` — adversarial responses a v1 client must survive: unknown
  block types, fields, states, units, stages, icons and action kinds
  (`client_unknown_parts`), broken payloads among valid blocks
  (`client_malformed_blocks`: render the valid ones, in order) and a response
  with blocks of which none renders (`client_all_unrenderable`: a failed
  response that must not replace a stored copy). `Validate()` must reject
  them, so the server can never emit one.

Do not edit a published fixture to change meaning: a changed meaning is a new
block type (plan §4.4).

## Catalog v2 (`?catalog=2`)

- `v2_*.json` — responses the server may send to a client that asked for
  catalog 2. Each decodes with unknown fields disallowed, passes
  `ValidateCatalog(2)`, is stored canonically and fails `Validate()`
  (catalog v1). `v2_catalog_all` has one valid block of each new type and
  every additive field; `v2_today_ring_row_hero` is a full Today-like response
  with a `ring_row` hero.
- `client_v2_*.json` — adversarial: unknown v2-like types and fields, a
  navigation of an unknown kind, an incomplete navigation, a tile without a
  title, a ring row with four items, empty paragraphs, reversed bands and
  duplicate ids. `Validate()` and `ValidateCatalog(2)` must both reject them;
  clients skip the bad parts and render the rest.

## Catalogs v4–v6

The Today fixtures freeze catalog 4 and 5 layouts. The steps fixture is
shared with the web visual test and copied into the isolated iOS UI test
as `health-syncUITests/metric_steps_ru.json`. It includes an observed zero
and two missing dates. Regenerate with
`UPDATE_SCREEN_FIXTURES=1 go test ./internal/screens -run 'TestMetricFixture|TestTodayComposedGolden' -count=1`.
Review any changes to published snapshots before accepting them.

## Catalog v10

`v10_trends_ru.json` is the trends overview: the headline callout, the
`comparison` block (last completed period against the previous equal one) and
charts with `coverage_text`. Regenerate with
`UPDATE_SCREEN_FIXTURES=1 go test ./internal/screens -run TestTrendsOverviewFixture -count=1`.
Web and iOS copy it into their tests. `v5_trends_ru.json` is the same
overview for released apps (catalogs 2-9), built only from blocks they
already render; regenerate with `-run TestTrendsOverview`.
