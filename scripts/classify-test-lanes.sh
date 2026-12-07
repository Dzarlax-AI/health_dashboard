#!/bin/sh

# Decide which test lanes a pull request must run.
# Fail-open: a lane is skipped only when every changed path is known not to
# reach it. Empty input runs everything.
#   go_tests  - Go build/vet/unit tests and the PostgreSQL DB lanes
#   web_tests - frontend typecheck, lint, unit and visual tests

set -eu

go_tests=false
web_tests=false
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
done

if [ "$seen" = false ]; then
	go_tests=true
	web_tests=true
fi

printf 'go_tests=%s\n' "$go_tests"
printf 'web_tests=%s\n' "$web_tests"
