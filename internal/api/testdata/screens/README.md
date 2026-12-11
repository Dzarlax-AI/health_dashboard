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
