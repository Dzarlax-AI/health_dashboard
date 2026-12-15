# Offline editorial comparison

This command exists only with the `insightpilot` build tag. It does not enable a feature, write a slot, deliver a notification or change a client contract. The registry resolves the existing admin API key. The reader checks tenant identity, role, schema and read-only settings before loading completed local dates. The clock is the last second of each selected day. Retained data may include later corrections.

Build with `go build -tags insightpilot ./cmd/insight_story_probe`. Supply the standard isolated Health environment through the existing secrets mechanism. Do not put credentials on the command line. Pass `-dates` with one to ten ascending comma-separated ISO dates. Without `-run` the command only prepares evidence and prints counts. For an explicitly authorized provider evaluation, add `-run` and keep stdout private. Output includes rejected health narratives. Do not attach it to CI logs or commit it.

## Modes

- `story` gives the writer full input and a second request to edit an eligible draft.
- `brief` gives the writer qualitative observations with links to source facts. It also requests an independent edit of eligible drafts. Both modes report the original outcome even when an edit fails.
- `thread` selects a related pair where available. A recorded workout yesterday can be paired with morning recovery. The editor runs only after an eligible rejection. Safety and transport failures stop that card.
- `letter` (default) uses conversational writing examples and omits a single peak hour when another current observation is available.
- `evening` uses a pair of related observations and leaves today's sessions to the dedicated workout cards when other evidence is available. Both letter modes call the editor only for eligible rejections.

All requests use Luna Medium. Each text is checked locally first, then reviewed in a separate call against full evidence. Only accepted day texts can be used as editorial context in the same run. The preceding sampled date may be several days ago. Editorial context is never proof of a change. Workout comparisons use up to three earlier sessions ending before or at the current start of the same recorded type. A missing measure suppresses that comparison. The aggregate next-morning comparison is historical only and is omitted from the short author packet.

## Budget and restarts

The budget counts hundredths of a microdollar. Pass the last cumulative `used` as `-used` across variants of one series. No transparent network retries. Unconfirmed calls retain their full reservation and stop the process. For a confirmed sequence of completed cards, `-skip` skips that many cards in the same ordered input. Verify the date and session order before restarting. A restart does not reconstruct the preceding generated text. Do not repeat an unconfirmed request.

Run `go test -tags insightpilot ./internal/ai ./internal/storage ./experiments/dbt_metrics ./cmd/internal/insightprobe`. The SQL tests need a disposable PostgreSQL test database with the normal Health integration test settings.
