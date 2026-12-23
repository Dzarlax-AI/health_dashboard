#!/bin/sh

# Decide which test lanes a pull request must run.
# Fail-open: a lane is skipped only when every changed path is known not to
# reach it. Empty input runs everything.
#   go_tests  - Go build/vet/unit tests and the PostgreSQL DB lanes
#   web_tests  - frontend typecheck, lint and unit tests
#   web_visual - Playwright gauge geometry tests (a step inside the web job)
#   storage_shards - the full internal/storage suite: a changed path lies in a
#     module directory the storage tests compile from (scripts/storage-deps.txt,
#     from go list -deps -test), in the shard tooling or the Go module files,
#     or is not known to stay outside them. Paths that hold only AI texts
#     (is_storage_wording_path) do not ask for the shards
#   insight_db - the insight DB lane: the change is insight light, or it
#     reaches the storage tests only through such text paths
#   insight_light - every Go path is in the insight light layer
#     (scripts/insight-light-paths.sh): a pull request runs the insight DB
#     lane instead of the four DB lanes and the storage shards, and a push to
#     main reruns every suite before it publishes.
#   light_present - some path is in the insight light layer or is a storage
#     text path, or the change set is unknown (empty input). main uses it: a release diff is cumulative
#     and may mix a light change with heavy ones, so main reruns the heavy
#     suites whenever a light change may be in it.

set -eu

. "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/insight-light-paths.sh"

storage_deps="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/storage-deps.txt"

# Whether a path can change what the internal/storage tests build or read.
# Fail-open: only paths known to stay outside the storage graph return 1.
reaches_storage() {
	while IFS= read -r dir; do
		case "$dir" in '' | '#'*) continue ;; esac
		case "$1" in "$dir" | "$dir"/*) return 0 ;; esac
	done < "$storage_deps"
	case "$1" in
		go.mod | go.sum | Makefile | .github/workflows/ci.yml | \
			scripts/storage-test-* | scripts/storage-deps.* | scripts/classify-test-lanes.sh)
			return 0
			;;
		apps/* | docs/* | analysis/* | *.md | package.json | pnpm-lock.yaml | pnpm-workspace.yaml | \
			cmd/* | internal/* | contracts/* | scripts/* | apps/web/* | \
			Dockerfile.* | .coderabbit.yaml | .gitignore | .github/*)
			return 1
			;;
	esac
	return 0
}

go_tests=false
web_tests=false
web_visual=false
storage_shards=false
storage_wording=false
seen=false
light=true
light_go=false

while IFS= read -r path || [ -n "$path" ]; do
	[ -n "$path" ] || continue
	seen=true

	if is_storage_wording_path "$path"; then
		storage_wording=true
	elif reaches_storage "$path"; then
		storage_shards=true
	fi

	if is_insight_light_path "$path"; then
		light_go=true
	elif ! is_non_go_path "$path"; then
		light=false
	fi

	# Paths that cannot affect the Go module or its database tests.
	case "$path" in
		apps/* | package.json | pnpm-lock.yaml | pnpm-workspace.yaml | docs/* | analysis/*)
			;;
		*/*)
			go_tests=true
			;;
		*.md)
			;;
		*)
			go_tests=true
			;;
	esac

	# Paths the web app neither builds from nor tests against. contracts/ is
	# not here: the web check regenerates its schema from it.
	case "$path" in
		cmd/* | internal/* | experiments/* | docs/* | analysis/* | \
			go.mod | go.sum | init.sql | Dockerfile.backend | Dockerfile.dbt-worker)
			;;
		*/*)
			web_tests=true
			;;
		*.md | *.go)
			;;
		*)
			web_tests=true
			;;
	esac

	# The geometry suite renders the fixture build of the dashboard and the
	# activity, cardio, recovery, energy and sleep pages. Unit tests,
	# generated API types, pages it never opens and non-web paths cannot
	# move a gauge; anything else under apps/web, the toolchain and the CI
	# wiring runs it.
	case "$path" in
		apps/web/src/*.test.ts | apps/web/src/*.test.tsx | \
			apps/web/src/api/generated/* | \
			apps/web/src/features/admin/* | apps/web/src/features/explanations/* | \
			apps/web/src/features/inbox/* | apps/web/src/features/metrics/* | \
			apps/web/src/features/settings/* | \
			apps/web/eslint.config.mjs | apps/web/Dockerfile | apps/web/container/* | \
			apps/*.md)
			;;
		apps/web/* | package.json | pnpm-lock.yaml | pnpm-workspace.yaml | \
			Makefile | .github/workflows/ci.yml)
			web_visual=true
			;;
	esac
done

light_present=$light_go
if [ "$storage_wording" = true ]; then
	light_present=true
fi

if [ "$seen" = false ]; then
	light_present=true
	go_tests=true
	web_tests=true
	web_visual=true
	storage_shards=true
fi

insight_light=false
if [ "$seen" = true ] && [ "$light" = true ] && [ "$light_go" = true ]; then
	insight_light=true
fi

insight_db=$insight_light
if [ "$storage_wording" = true ] && [ "$storage_shards" = false ]; then
	insight_db=true
fi

printf 'go_tests=%s\n' "$go_tests"
printf 'web_tests=%s\n' "$web_tests"
printf 'web_visual=%s\n' "$web_visual"
printf 'insight_light=%s\n' "$insight_light"
printf 'insight_db=%s\n' "$insight_db"
printf 'storage_shards=%s\n' "$storage_shards"
printf 'light_present=%s\n' "$light_present"
