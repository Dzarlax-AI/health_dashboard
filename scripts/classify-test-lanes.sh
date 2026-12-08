#!/bin/sh

# Decide which test lanes a pull request must run.
# Fail-open: a lane is skipped only when every changed path is known not to
# reach it. Empty input runs everything.
#   go_tests  - Go build/vet/unit tests and the PostgreSQL DB lanes
#   web_tests  - frontend typecheck, lint and unit tests
#   web_visual - Playwright gauge geometry tests (a step inside the web job)

set -eu

go_tests=false
web_tests=false
web_visual=false
seen=false

while IFS= read -r path || [ -n "$path" ]; do
	[ -n "$path" ] || continue
	seen=true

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

if [ "$seen" = false ]; then
	go_tests=true
	web_tests=true
	web_visual=true
fi

printf 'go_tests=%s\n' "$go_tests"
printf 'web_tests=%s\n' "$web_tests"
printf 'web_visual=%s\n' "$web_visual"
