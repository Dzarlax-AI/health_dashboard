# Sourced by classify-test-lanes.sh and classify-dbt-worker-changes.sh.
#
# The insight "light" layer: how an insight is worded and shown, never what is
# calculated or selected. AI prompts and phrasing, conclusion wording, copy
# lint, server screens, Go presentation of a verdict and the UI handlers that
# serve insights. No path here reaches dbt, the worker image, the storage
# schema or stored history, so a change made only of these paths needs no
# recompute and skips the full storage shards on a pull request. It still runs
# the insight DB lane (make test-db-insight-light), and main reruns every
# suite before it publishes (see .github/workflows/ci.yml).
#
# Not light, on purpose: experiments/dbt_metrics/** (rules, macros and the
# metric_presentation.yml catalog, whose digest is the policy revision),
# the calculating files of internal/insight (night baseline, oxygen day,
# inputs, result), internal/storage and contracts/.
#
# Keep in step with scripts/insight-light-tests.py (LIGHT_PACKAGES).

is_insight_light_path() {
	case "$1" in
		internal/ai/* | internal/conclusion/* | internal/copylint/* | internal/screens/* | \
			internal/insight/present*.go | internal/insight/phrasing_input.go | \
			internal/ui/i18n*.go | internal/ui/*insight*.go | internal/ui/*story*.go | \
			internal/ui/report_history*.go | \
			cmd/internal/insightprobe/* | cmd/*insight*/*)
			return 0
			;;
	esac
	return 1
}

# Paths that the storage tests compile from but that no calculation reads: the
# light packages above and the storage files that only keep or name AI texts.
# A change that reaches storage through these alone runs the insight DB lane in
# place of the storage shards; the other DB lanes follow their own rule.
# Exact names, on purpose: settings.go is read by the energy calculation, and
# the insight lab, the journal schema and the other insight files select facts
# or create tables, so they keep the shards.
is_storage_wording_path() {
	case "$1" in
		internal/ai/* | internal/conclusion/* | internal/copylint/* | \
			internal/insight/present*.go | internal/insight/phrasing_input.go | \
			internal/storage/card_model.go | internal/storage/card_model_test.go | \
			internal/storage/insight_journal.go | internal/storage/insight_journal_read.go | \
			internal/storage/insight_journal_test.go | \
			internal/storage/insight_trial.go | internal/storage/insight_trial_test.go)
			return 0
			;;
	esac
	return 1
}

# Paths that reach no Go code at all (web app, docs, markdown). They neither
# make a change light nor stop it from being light.
is_non_go_path() {
	case "$1" in
		apps/* | package.json | pnpm-lock.yaml | pnpm-workspace.yaml | docs/* | analysis/*)
			return 0
			;;
		*/*)
			return 1
			;;
		*.md)
			return 0
			;;
	esac
	return 1
}
