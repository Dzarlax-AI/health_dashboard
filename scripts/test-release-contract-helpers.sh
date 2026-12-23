#!/bin/sh

set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
classifier="$script_dir/classify-image-changes.sh"
dbt_worker_classifier="$script_dir/classify-dbt-worker-changes.sh"
test_lane_classifier="$script_dir/classify-test-lanes.sh"
changed_paths_lister="$script_dir/list-changed-paths.sh"
manifest="$script_dir/create-compatibility-manifest.py"
resolver="$script_dir/resolve-release-image.sh"
diff_base_resolver="$script_dir/resolve-diff-base.sh"
fake_docker="$script_dir/fixtures/fake-release-docker.sh"
tests_run=0

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

assert_classification() {
	name=$1
	input=$2
	expected_backend=$3
	expected_frontend=$4

	output=$(printf '%s' "$input" | "$classifier")
	actual_backend=$(printf '%s\n' "$output" | sed -n 's/^backend=//p')
	actual_frontend=$(printf '%s\n' "$output" | sed -n 's/^frontend=//p')

	[ "$actual_backend" = "$expected_backend" ] ||
		fail "$name: expected backend=$expected_backend, got backend=$actual_backend"
	[ "$actual_frontend" = "$expected_frontend" ] ||
		fail "$name: expected frontend=$expected_frontend, got frontend=$actual_frontend"

	tests_run=$((tests_run + 1))
}

assert_test_lanes() {
	name=$1
	input=$2
	expected_go=$3
	expected_web=$4

	output=$(printf '%s' "$input" | "$test_lane_classifier")
	actual_go=$(printf '%s\n' "$output" | sed -n 's/^go_tests=//p')
	actual_web=$(printf '%s\n' "$output" | sed -n 's/^web_tests=//p')

	[ "$actual_go" = "$expected_go" ] ||
		fail "$name: expected go_tests=$expected_go, got go_tests=$actual_go"
	[ "$actual_web" = "$expected_web" ] ||
		fail "$name: expected web_tests=$expected_web, got web_tests=$actual_web"

	tests_run=$((tests_run + 1))
}

assert_web_visual() {
	name=$1
	input=$2
	expected=$3

	actual=$(printf '%s' "$input" | "$test_lane_classifier" | sed -n 's/^web_visual=//p')
	[ "$actual" = "$expected" ] ||
		fail "$name: expected web_visual=$expected, got web_visual=$actual"

	tests_run=$((tests_run + 1))
}

assert_light_present() {
	name=$1
	input=$2
	expected=$3

	actual=$(printf '%s' "$input" | "$test_lane_classifier" | sed -n 's/^light_present=//p')
	[ "$actual" = "$expected" ] ||
		fail "$name: expected light_present=$expected, got light_present=$actual"

	tests_run=$((tests_run + 1))
}

assert_storage_shards() {
	name=$1
	input=$2
	expected=$3

	actual=$(printf '%s' "$input" | "$test_lane_classifier" | sed -n 's/^storage_shards=//p')
	[ "$actual" = "$expected" ] ||
		fail "$name: expected storage_shards=$expected, got storage_shards=$actual"

	tests_run=$((tests_run + 1))
}

assert_insight_light() {
	name=$1
	input=$2
	expected=$3

	actual=$(printf '%s' "$input" | "$test_lane_classifier" | sed -n 's/^insight_light=//p')
	[ "$actual" = "$expected" ] ||
		fail "$name: expected insight_light=$expected, got insight_light=$actual"

	tests_run=$((tests_run + 1))
}

assert_insight_db() {
	name=$1
	input=$2
	expected=$3

	actual=$(printf '%s' "$input" | "$test_lane_classifier" | sed -n 's/^insight_db=//p')
	[ "$actual" = "$expected" ] ||
		fail "$name: expected insight_db=$expected, got insight_db=$actual"

	tests_run=$((tests_run + 1))
}

assert_dbt_worker() {
	name=$1
	input=$2
	expected=$3

	actual=$(printf '%s' "$input" | "$dbt_worker_classifier" | sed -n 's/^dbt_worker=//p')
	[ "$actual" = "$expected" ] ||
		fail "dbt worker $name: expected dbt_worker=$expected, got dbt_worker=$actual"

	tests_run=$((tests_run + 1))
}

assert_manifest_fails() {
	name=$1
	expected_error=$2
	shift 2

	if error_output=$("$manifest" "$@" 2>&1 >/dev/null); then
		fail "$name: manifest generation unexpectedly succeeded"
	fi
	case "$error_output" in
		*"$expected_error"*)
			;;
		*)
			fail "$name: expected error containing '$expected_error', got '$error_output'"
			;;
	esac

	tests_run=$((tests_run + 1))
}

assert_resolver_fails() {
	name=$1
	expected_error=$2
	shift 2

	if error_output=$(env "$@" "$resolver" 2>&1 >/dev/null); then
		fail "$name: release image resolution unexpectedly succeeded"
	fi
	case "$error_output" in
		*"$expected_error"*)
			;;
		*)
			fail "$name: expected error containing '$expected_error', got '$error_output'"
			;;
	esac

	tests_run=$((tests_run + 1))
}

valid_digest_backend=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
valid_digest_frontend=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
valid_revision=0123456789abcdef0123456789abcdef01234567
valid_backend_revision=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
valid_frontend_revision=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb

assert_classification "frontend app" 'apps/web/src/routes/+page.svelte
' false true
assert_classification "frontend root metadata" 'package.json
pnpm-lock.yaml
pnpm-workspace.yaml
' false true
assert_classification "backend source" 'cmd/server/main.go
internal/ui/handler.go
root.go
go.mod
go.sum
init.sql
Dockerfile.backend
' true false
assert_classification "contract path" 'contracts/openapi.json
' true true
assert_classification "shared CI path" '.github/workflows/ci.yml
' true true
assert_classification "unknown path" 'README.md
' true true
assert_classification "mixed paths" 'apps/web/src/app.html
internal/ui/handler.go
' true true
assert_classification "empty input" '' true true

assert_dbt_worker "frontend and docs only" 'apps/web/src/app.html
package.json
pnpm-lock.yaml
pnpm-workspace.yaml
docs/DBT_WORKER.md
contracts/openapi.json
README.md
' false
assert_dbt_worker "backend source" 'internal/ui/handler.go
' true
assert_dbt_worker "command source" 'cmd/server/main.go
' true
assert_dbt_worker "dbt project" 'experiments/dbt_metrics/macros/pilot_config.sql
' true
assert_dbt_worker "dbt project readme" 'experiments/dbt_metrics/README.md
' true
assert_dbt_worker "worker image" 'Dockerfile.dbt-worker
' true
assert_dbt_worker "go modules" 'go.sum
' true
assert_dbt_worker "workflow" '.github/workflows/ci.yml
' true
assert_dbt_worker "scripts" 'scripts/classify-dbt-worker-changes.sh
' true
assert_dbt_worker "root go file" 'root.go
' true
assert_dbt_worker "unknown directory" 'deploy/compose.yml
' true
assert_dbt_worker "mixed paths" 'apps/web/src/app.html
internal/storage/sql/hdbt_v17.sql
' true
assert_dbt_worker "empty input" '' true

assert_test_lanes "docs only" 'docs/DBT_WORKER.md
README.md
analysis/notes.txt
' false false
assert_test_lanes "frontend only" 'apps/web/src/app.tsx
package.json
pnpm-lock.yaml
' false true
assert_test_lanes "backend only" 'internal/ui/handler.go
cmd/server/main.go
root.go
go.sum
experiments/dbt_metrics/macros/x.sql
Dockerfile.dbt-worker
' true false
assert_test_lanes "contract" 'contracts/openapi.json
' true true
assert_test_lanes "workflow" '.github/workflows/ci.yml
' true true
assert_test_lanes "scripts" 'scripts/classify-test-lanes.sh
' true true
assert_test_lanes "unknown root file" 'Makefile
' true true
assert_test_lanes "nested markdown" 'experiments/dbt_metrics/README.md
' true false
assert_test_lanes "empty input" '' true true

assert_light_present "light change alone" 'internal/ai/prompt.txt
' true
assert_light_present "light change released with heavy ones" 'internal/ai/prompt.txt
internal/storage/briefing.go
experiments/dbt_metrics/macros/x.sql
' true
assert_light_present "unknown diff base" '' true
assert_light_present "heavy release" 'internal/storage/briefing.go
internal/ui/handler.go
' false
assert_light_present "web and docs" 'apps/web/src/app.tsx
docs/x.md
' false

assert_suites_passed() {
	name=$1
	response=$2
	expected=$3

	actual=$(FAKE_GH_RESPONSE="$response" GH_BIN="$script_dir/fixtures/fake-gh-artifacts.sh" \
		GITHUB_REPOSITORY=owner/repo GITHUB_REPOSITORY_ID=7 "$script_dir/suites-already-passed.sh" "${4-$tested_tree}")
	[ "$actual" = "$expected" ] ||
		fail "$name: expected $expected, got $actual"

	tests_run=$((tests_run + 1))
}

tested_tree=1111111111111111111111111111111111111111
full_mark() {
	printf '{"artifacts":[{"name":"full-suites-%s","expired":%s,"workflow_run":{"head_repository_id":%s}}]}' "$1" "$2" "$3"
}
assert_suites_passed "same tree" "$(full_mark $tested_tree false 7)" true
assert_suites_passed "no mark" '{"artifacts":[]}' false
assert_suites_passed "mark of another tree" "$(full_mark 2222222222222222222222222222222222222222 false 7)" false
assert_suites_passed "expired mark" "$(full_mark $tested_tree true 7)" false
assert_suites_passed "mark from a fork" "$(full_mark $tested_tree false 8)" false
assert_suites_passed "the API fails" '' false
assert_suites_passed "no tree" "$(full_mark $tested_tree false 7)" false ''

assert_storage_shards "storage source" 'internal/storage/briefing.go
' true
assert_storage_shards "storage dependency" 'internal/health/scoring.go
' true
assert_storage_shards "dbt project" 'experiments/dbt_metrics/models/metric_presentation.yml
' true
assert_storage_shards "dbt worker script read by storage tests" 'experiments/dbt_metrics/scripts/tenant_aggregate_worker.py
' true
assert_storage_shards "module files" 'go.sum
' true
assert_storage_shards "shard tooling" 'scripts/storage-test-durations.tsv
' true
assert_storage_shards "dependency list" 'scripts/storage-deps.txt
' true
assert_storage_shards "workflow and makefile" '.github/workflows/ci.yml
Makefile
' true
assert_storage_shards "unknown root file" 'init.sql
' true
assert_storage_shards "unknown directory" 'deploy/compose.yml
' true
assert_storage_shards "empty input" '' true
assert_storage_shards "packages outside the storage graph" 'internal/ui/handler.go
internal/api/types.go
internal/notify/report.go
internal/tenants/device_auth.go
cmd/server/main.go
contracts/openapi.json
' false
assert_storage_shards "prefix is not a dependency" 'internal/healthx/a.go
' false
assert_storage_shards "other scripts, web and docs" 'scripts/test-production-routing-config.sh
apps/web/src/app.tsx
docs/DBT_WORKER.md
Dockerfile.backend
' false

# A change that reaches the storage tests only through AI text files swaps the
# shards for the insight DB lane and keeps the four DB lanes; main must then
# run the shards before it publishes.
model_admin='internal/ai/model_check.go
internal/api/operations.go
internal/storage/card_model.go
internal/tenants/manager.go
internal/ui/handler.go
contracts/openapi.json
apps/web/src/features/admin/AdminAIPanel.tsx
CLAUDE.md
'
assert_storage_shards "ai texts beside handlers" "$model_admin" false
assert_insight_db "ai texts beside handlers" "$model_admin" true
assert_insight_light "ai texts beside handlers" "$model_admin" false
assert_test_lanes "ai texts beside handlers" "$model_admin" true true
assert_light_present "ai texts beside handlers" "$model_admin" true
assert_dbt_worker "ai texts beside handlers" "$model_admin" true
assert_light_present "storage text file alone" 'internal/storage/insight_journal_read.go
' true
assert_insight_db "storage text file alone" 'internal/storage/insight_journal_read.go
' true
assert_insight_db "insight light" 'internal/ai/prompt.txt
' true
assert_insight_db "light path outside the storage graph" 'internal/screens/today.go
' true
for heavy in internal/storage/settings.go internal/storage/insight_day.go \
	internal/storage/insight_lab_rules.go internal/storage/insight_journal_schema.go \
	internal/storage/grid_facts.go internal/insight/night_baseline.go \
	experiments/dbt_metrics/macros/x.sql internal/health/scoring.go go.mod init.sql; do
	assert_storage_shards "ai texts beside $heavy" "internal/ai/provider.go
$heavy
" true
	assert_insight_db "ai texts beside $heavy" "internal/ai/provider.go
$heavy
" false
done
assert_insight_db "handlers only" 'internal/ui/handler.go
' false
assert_insight_db "empty input" '' false

assert_insight_light "prompt and wording" 'internal/ai/prompt.txt
internal/ai/conclusion_phrase.go
internal/conclusion/conclusion.go
internal/copylint/copylint.go
' true
assert_insight_light "presentation, screens and insight handlers" 'internal/insight/present.go
internal/insight/present_parity_test.go
internal/insight/phrasing_input.go
internal/screens/today.go
internal/ui/i18n_ru.go
internal/ui/today_ai_insight.go
internal/ui/workout_story_test.go
internal/ui/report_history.go
' true
assert_insight_light "probes" 'cmd/internal/insightprobe/budget.go
cmd/daily_insight_eval/main.go
' true
assert_insight_light "light go with web and docs" 'internal/ai/phrasing.go
apps/web/src/features/today/Insight.tsx
docs/INSIGHTS_AND_REPORT_HISTORY.md
README.md
' true
assert_insight_light "web and docs only" 'apps/web/src/app.tsx
docs/x.md
' false
assert_insight_light "insight calculation" 'internal/insight/night_baseline.go
' false
assert_insight_light "presentation catalog is policy" 'experiments/dbt_metrics/models/metric_presentation.yml
' false
assert_insight_light "dbt insight rules" 'internal/ai/phrasing.go
experiments/dbt_metrics/macros/insight_today_v2.sql
' false
assert_insight_light "storage beside light" 'internal/ai/phrasing.go
internal/storage/insight_conclusion.go
' false
assert_insight_light "contract beside light" 'internal/ai/phrasing.go
contracts/openapi.json
' false
assert_insight_light "other ui handler" 'internal/ui/handler.go
' false
assert_insight_light "workflow" '.github/workflows/ci.yml
' false
assert_insight_light "empty input" '' false
assert_dbt_worker "insight light go only" 'internal/ai/prompt.txt
internal/screens/today.go
cmd/daily_insight_eval/main.go
' false
assert_dbt_worker "insight light beside storage" 'internal/ai/prompt.txt
internal/storage/insight_conclusion.go
' true

assert_web_visual "gauge component" 'apps/web/src/components/ReadinessRing.tsx
' true
assert_web_visual "styles" 'apps/web/src/styles/tokens.css
' true
assert_web_visual "visited page" 'apps/web/src/features/sleep/SleepPage.tsx
' true
assert_web_visual "i18n" 'apps/web/src/i18n/index.ts
' true
assert_web_visual "playwright config" 'apps/web/playwright.config.ts
' true
assert_web_visual "lockfile" 'pnpm-lock.yaml
' true
assert_web_visual "workflow" '.github/workflows/ci.yml
' true
assert_web_visual "makefile" 'Makefile
' true
assert_web_visual "unit tests and generated types" 'apps/web/src/features/sleep/SleepPage.test.tsx
apps/web/src/features/health-detail/model.test.ts
apps/web/src/api/generated/schema.ts
' false
assert_web_visual "unvisited pages" 'apps/web/src/features/settings/SettingsPage.tsx
apps/web/src/features/inbox/InboxPage.tsx
' false
assert_web_visual "backend contract and scripts" 'contracts/openapi.json
internal/ui/handler.go
scripts/classify-test-lanes.sh
experiments/dbt_metrics/macros/x.sql
' false
assert_web_visual "mixed" 'apps/web/src/api/generated/schema.ts
apps/web/src/features/dashboard/model.ts
' true
assert_web_visual "empty input" '' true

# A rename across the skip allowlist must still report the guarded source path.
rename_repo=$(mktemp -d)
(
	cd "$rename_repo"
	git init -q
	git config user.email ci@example.invalid
	git config user.name ci
	mkdir -p experiments/dbt_metrics/macros docs
	printf 'select 1\n' > experiments/dbt_metrics/macros/moved.sql
	git add -A
	git commit -qm base
	git mv experiments/dbt_metrics/macros/moved.sql docs/moved.sql
	git commit -qm move
) || fail "could not build rename fixture repository"
rename_base=$(git -C "$rename_repo" rev-parse HEAD~1)
rename_paths=$(cd "$rename_repo" && "$changed_paths_lister" "$rename_base" HEAD)
rm -rf "$rename_repo"
printf '%s\n' "$rename_paths" | grep -qx 'experiments/dbt_metrics/macros/moved.sql' ||
	fail "rename listing lost the source path: $rename_paths"
assert_dbt_worker "rename out of worker tree" "$rename_paths
" true
assert_classification "rename out of backend tree" "$rename_paths
" true true
assert_dbt_worker "unknown diff base" "$(cd "$script_dir" && "$changed_paths_lister" not-a-sha HEAD)" true

valid_output=$(
	"$manifest" \
		--backend-image ghcr.io/example/health-backend \
		--frontend-image ghcr.io/example/health-frontend \
		--backend-role backend \
		--frontend-role frontend \
		--backend-digest "$valid_digest_backend" \
		--frontend-digest "$valid_digest_frontend" \
		--pair-revision "$valid_revision" \
		--backend-revision "$valid_backend_revision" \
		--frontend-revision "$valid_frontend_revision" \
		--backend-contract-version 2.4.0 \
		--frontend-contract-version 2.4.0 \
		--created-at 2026-08-03T10:15:30Z
)
VALID_OUTPUT=$valid_output python3 - <<'PY'
import json
import os

document = json.loads(os.environ["VALID_OUTPUT"])
expected = {
    "api_contract_version": "2.4.0",
    "backend": {
        "digest": "sha256:" + "a" * 64,
        "image": "ghcr.io/example/health-backend",
        "revision": "a" * 40,
        "role": "backend",
    },
    "created_at": "2026-08-03T10:15:30Z",
    "frontend": {
        "digest": "sha256:" + "b" * 64,
        "image": "ghcr.io/example/health-frontend",
        "revision": "b" * 40,
        "role": "frontend",
    },
    "pair_revision": "0123456789abcdef0123456789abcdef01234567",
    "schema_version": 1,
}
if document != expected:
    raise SystemExit(f"unexpected manifest: {document!r}")

deterministic = json.dumps(expected, indent=2, sort_keys=True)
if os.environ["VALID_OUTPUT"] != deterministic:
    raise SystemExit("manifest output is not deterministic sorted/indented JSON")
PY
tests_run=$((tests_run + 1))

same_revision_output=$(
	"$manifest" \
		--backend-image ghcr.io/example/health-backend \
		--frontend-image ghcr.io/example/health-frontend \
		--backend-role backend \
		--frontend-role frontend \
		--backend-digest "$valid_digest_backend" \
		--frontend-digest "$valid_digest_frontend" \
		--pair-revision "$valid_revision" \
		--backend-revision "$valid_revision" \
		--frontend-revision "$valid_revision" \
		--backend-contract-version 2.4.0 \
		--frontend-contract-version 2.4.0 \
		--created-at 2026-08-03T10:15:30Z
)
SAME_REVISION_OUTPUT=$same_revision_output python3 - <<'PY'
import json
import os

document = json.loads(os.environ["SAME_REVISION_OUTPUT"])
revision = "0123456789abcdef0123456789abcdef01234567"
if document["pair_revision"] != revision:
    raise SystemExit("same-revision manifest lost pair revision")
if document["backend"]["revision"] != revision:
    raise SystemExit("same-revision manifest lost backend revision")
if document["frontend"]["revision"] != revision:
    raise SystemExit("same-revision manifest lost frontend revision")
PY
tests_run=$((tests_run + 1))

assert_manifest_fails "invalid digest" "backend digest must be sha256:" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest sha256:ABCDEF \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "invalid pair revision" "pair revision must be 40 lowercase hex chars" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision not-a-git-object \
	--backend-revision "$valid_backend_revision" \
	--frontend-revision "$valid_frontend_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "contract mismatch" "backend and frontend contract versions must match" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.5.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "empty image reference" "backend image must be non-empty" \
	--backend-image '' \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "swapped roles" "backend role must be exactly 'backend'" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role frontend \
	--frontend-role backend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "invalid frontend role" "frontend role must be exactly 'frontend'" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role backend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "invalid revision" "backend revision must be 40 lowercase hex chars" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision not-a-git-object \
	--frontend-revision not-a-git-object \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "invalid frontend revision" "frontend revision must be 40 lowercase hex chars" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision not-a-git-object \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "unknown contract" "backend contract version must not be a sentinel value" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version unknown \
	--frontend-contract-version unknown \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "missing-label contract" "backend contract version must not be a sentinel value" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version "<no value>" \
	--frontend-contract-version "<no value>" \
	--created-at 2026-08-03T10:15:30Z

assert_manifest_fails "non-UTC created-at" "created-at must use canonical RFC3339 UTC format" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-08-03T12:15:30+02:00

assert_manifest_fails "invalid calendar created-at" "created-at must use canonical RFC3339 UTC format" \
	--backend-image ghcr.io/example/health-backend \
	--frontend-image ghcr.io/example/health-frontend \
	--backend-role backend \
	--frontend-role frontend \
	--backend-digest "$valid_digest_backend" \
	--frontend-digest "$valid_digest_frontend" \
	--pair-revision "$valid_revision" \
	--backend-revision "$valid_revision" \
	--frontend-revision "$valid_revision" \
	--backend-contract-version 2.4.0 \
	--frontend-contract-version 2.4.0 \
	--created-at 2026-02-30T10:15:30Z

resolver_tmp=$(mktemp -d "${TMPDIR:-/tmp}/health-release-resolver.XXXXXX")
trap 'rm -rf "$resolver_tmp"' EXIT HUP INT TERM

assert_reused_resolver_fails() {
	name=$1
	expected_error=$2
	shift 2

	assert_resolver_fails "$name" "$expected_error" \
		COMPONENT_CHANGED=false \
		PUBLISHED_DIGEST= \
		IMAGE=ghcr.io/example/health-dashboard-frontend \
		PAIR_IMAGE=ghcr.io/example/health-dashboard-pair \
		COMPONENT_KEY=frontend \
		EXPECTED_ROLE=frontend \
		GITHUB_OUTPUT="$resolver_tmp/reused-failure-output" \
		DOCKER_BIN="$fake_docker" \
		FAKE_PAIR_REVISION="$valid_revision" \
		FAKE_PAIR_CONTRACT=2.4.0 \
		FAKE_PAIR_COMPONENT_IMAGE=ghcr.io/example/health-dashboard-frontend \
		FAKE_PAIR_COMPONENT_DIGEST="$valid_digest_frontend" \
		FAKE_PAIR_COMPONENT_REVISION="$valid_frontend_revision" \
		FAKE_COMPONENT_REVISION="$valid_frontend_revision" \
		FAKE_COMPONENT_CONTRACT=2.4.0 \
		FAKE_COMPONENT_ROLE=frontend \
		"$@"
}

changed_output="$resolver_tmp/changed-output"
env \
	COMPONENT_CHANGED=true \
	PUBLISHED_DIGEST="$valid_digest_backend" \
	IMAGE=ghcr.io/Dzarlax-AI/health-dashboard \
	PAIR_IMAGE=ghcr.io/Dzarlax-AI/health-dashboard-pair \
	COMPONENT_KEY=backend \
	EXPECTED_ROLE=backend \
	GITHUB_OUTPUT="$changed_output" \
	DOCKER_BIN="$fake_docker" \
	FAKE_COMPONENT_REVISION="$valid_backend_revision" \
	FAKE_COMPONENT_CONTRACT=2.4.0 \
	FAKE_COMPONENT_ROLE=backend \
	"$resolver"
grep -Fx "image=ghcr.io/dzarlax-ai/health-dashboard" "$changed_output" >/dev/null
grep -Fx "digest=$valid_digest_backend" "$changed_output" >/dev/null
grep -Fx "revision=$valid_backend_revision" "$changed_output" >/dev/null
grep -Fx "contract=2.4.0" "$changed_output" >/dev/null
grep -Fx "role=backend" "$changed_output" >/dev/null
tests_run=$((tests_run + 1))

reused_output="$resolver_tmp/reused-output"
env \
	COMPONENT_CHANGED=false \
	PUBLISHED_DIGEST= \
	IMAGE=ghcr.io/Dzarlax-AI/health-dashboard-frontend \
	PAIR_IMAGE=ghcr.io/Dzarlax-AI/health-dashboard-pair \
	COMPONENT_KEY=frontend \
	EXPECTED_ROLE=frontend \
	GITHUB_OUTPUT="$reused_output" \
	DOCKER_BIN="$fake_docker" \
	FAKE_PAIR_REVISION="$valid_revision" \
	FAKE_PAIR_CONTRACT=2.4.0 \
	FAKE_PAIR_COMPONENT_IMAGE=ghcr.io/dzarlax-ai/health-dashboard-frontend \
	FAKE_PAIR_COMPONENT_DIGEST="$valid_digest_frontend" \
	FAKE_PAIR_COMPONENT_REVISION="$valid_frontend_revision" \
	FAKE_COMPONENT_REVISION="$valid_frontend_revision" \
	FAKE_COMPONENT_CONTRACT=2.4.0 \
	FAKE_COMPONENT_ROLE=frontend \
	"$resolver"
grep -Fx "image=ghcr.io/dzarlax-ai/health-dashboard-frontend" "$reused_output" >/dev/null
grep -Fx "digest=$valid_digest_frontend" "$reused_output" >/dev/null
grep -Fx "revision=$valid_frontend_revision" "$reused_output" >/dev/null
grep -Fx "contract=2.4.0" "$reused_output" >/dev/null
grep -Fx "role=frontend" "$reused_output" >/dev/null
tests_run=$((tests_run + 1))

assert_reused_resolver_fails "wrong pair role" "compatible pointer has the wrong image role" \
	FAKE_PAIR_ROLE=backend

assert_reused_resolver_fails "invalid pair revision" "compatible pointer pair revision is missing or invalid" \
	FAKE_PAIR_REVISION=not-a-revision

assert_reused_resolver_fails "mismatched selected image" "compatible pointer selected an unexpected component image" \
	FAKE_PAIR_COMPONENT_IMAGE=ghcr.io/example/other-frontend

assert_reused_resolver_fails "invalid pair component digest" "compatible pointer component digest is missing or invalid" \
	FAKE_PAIR_COMPONENT_DIGEST=sha256:invalid

assert_reused_resolver_fails "invalid pair component revision" "compatible pointer component revision is missing or invalid" \
	FAKE_PAIR_COMPONENT_REVISION=not-a-revision

assert_reused_resolver_fails "mixed-case pair contract sentinel" "compatible pointer contract is missing or invalid" \
	FAKE_PAIR_CONTRACT=N/A

assert_reused_resolver_fails "component revision differs from pointer" "component revision does not match compatible pointer" \
	FAKE_COMPONENT_REVISION=cccccccccccccccccccccccccccccccccccccccc

assert_reused_resolver_fails "component contract differs from pointer" "component contract does not match compatible pointer" \
	FAKE_COMPONENT_CONTRACT=2.5.0

assert_resolver_fails "unknown component key" "COMPONENT_KEY must be backend or frontend" \
	COMPONENT_CHANGED=true \
	PUBLISHED_DIGEST="$valid_digest_backend" \
	IMAGE=ghcr.io/example/health-dashboard \
	PAIR_IMAGE=ghcr.io/example/health-dashboard-pair \
	COMPONENT_KEY=service \
	EXPECTED_ROLE=backend \
	GITHUB_OUTPUT="$resolver_tmp/invalid-key-output" \
	DOCKER_BIN="$fake_docker"

assert_resolver_fails "missing component contract label" "component contract is missing or invalid" \
	COMPONENT_CHANGED=true \
	PUBLISHED_DIGEST="$valid_digest_backend" \
	IMAGE=ghcr.io/example/health-dashboard \
	PAIR_IMAGE=ghcr.io/example/health-dashboard-pair \
	COMPONENT_KEY=backend \
	EXPECTED_ROLE=backend \
	GITHUB_OUTPUT="$resolver_tmp/missing-contract-output" \
	DOCKER_BIN="$fake_docker" \
	FAKE_COMPONENT_REVISION="$valid_backend_revision" \
	FAKE_COMPONENT_CONTRACT="<no value>" \
	FAKE_COMPONENT_ROLE=backend

assert_resolver_fails "mixed-case component contract sentinel" "component contract is missing or invalid" \
	COMPONENT_CHANGED=true \
	PUBLISHED_DIGEST="$valid_digest_backend" \
	IMAGE=ghcr.io/example/health-dashboard \
	PAIR_IMAGE=ghcr.io/example/health-dashboard-pair \
	COMPONENT_KEY=backend \
	EXPECTED_ROLE=backend \
	GITHUB_OUTPUT="$resolver_tmp/mixed-case-contract-output" \
	DOCKER_BIN="$fake_docker" \
	FAKE_COMPONENT_REVISION="$valid_backend_revision" \
	FAKE_COMPONENT_CONTRACT=Unknown \
	FAKE_COMPONENT_ROLE=backend

# Diff base resolution: PR base, released pair revision on main pushes, fail-safe empty.
diff_repo=$(mktemp -d)
(
	cd "$diff_repo"
	git init -q
	git config user.email ci@example.invalid
	git config user.name ci
	for n in released cancelled head; do
		printf '%s\n' "$n" > "$n.txt"
		git add -A
		git commit -qm "$n"
	done
	git checkout -q --orphan unrelated
	git commit -q --allow-empty -m unrelated
) || fail "could not build diff base fixture repository"
diff_released=$(git -C "$diff_repo" log --format=%H --all --grep=released -n 1)
diff_head=$(git -C "$diff_repo" log --format=%H --all --grep=head -n 1)
diff_unrelated=$(git -C "$diff_repo" rev-parse unrelated)
diff_cancelled=$(git -C "$diff_repo" log --format=%H --all --grep=cancelled -n 1)
diff_pr_base=1111111111111111111111111111111111111111

assert_diff_base() {
	name=$1
	expected=$2
	shift 2
	actual=$(cd "$diff_repo" && env DOCKER_BIN="$fake_docker" PAIR_IMAGE=ghcr.io/Example/health-dashboard-pair HEAD_SHA="$diff_head" "$@" "$diff_base_resolver")
	[ "$actual" = "$expected" ] ||
		fail "diff base $name: expected '$expected', got '$actual'"
	tests_run=$((tests_run + 1))
}

assert_diff_base "pull request uses base sha" "$diff_pr_base" \
	EVENT_NAME=pull_request GIT_REF=refs/pull/1/merge PR_BASE_SHA="$diff_pr_base" FAKE_PAIR_REVISION="$diff_released"
assert_diff_base "main push uses released pair revision, not event.before" "$diff_released" \
	EVENT_NAME=push GIT_REF=refs/heads/main FAKE_PAIR_REVISION="$diff_released"
assert_diff_base "main push without pair label" "" \
	EVENT_NAME=push GIT_REF=refs/heads/main FAKE_PAIR_REVISION=
assert_diff_base "main push with invalid pair label" "" \
	EVENT_NAME=push GIT_REF=refs/heads/main FAKE_PAIR_REVISION=not-a-sha
assert_diff_base "main push with unknown pair commit" "" \
	EVENT_NAME=push GIT_REF=refs/heads/main FAKE_PAIR_REVISION=2222222222222222222222222222222222222222
assert_diff_base "main push with non-ancestor pair revision" "" \
	EVENT_NAME=push GIT_REF=refs/heads/main FAKE_PAIR_REVISION="$diff_unrelated"
assert_diff_base "workflow dispatch" "" \
	EVENT_NAME=workflow_dispatch GIT_REF=refs/heads/main FAKE_PAIR_REVISION="$diff_released"
assert_diff_base "push to other branch" "" \
	EVENT_NAME=push GIT_REF=refs/heads/other FAKE_PAIR_REVISION="$diff_released"
assert_diff_base "missing pair image" "" \
	EVENT_NAME=push GIT_REF=refs/heads/main PAIR_IMAGE= FAKE_PAIR_REVISION="$diff_released"
assert_diff_base "released equals cancelled middle commit" "$diff_cancelled" \
	EVENT_NAME=push GIT_REF=refs/heads/main FAKE_PAIR_REVISION="$diff_cancelled"
rm -rf "$diff_repo"

echo "PASS: $tests_run release contract helper tests"
