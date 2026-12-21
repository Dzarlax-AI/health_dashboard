#!/bin/sh

# Decide whether a pull request must run the tenant dbt worker check.
# Fail-open: only a non-empty change set made entirely of paths known not to
# reach the worker image, its fixtures or its Go probes may skip it.

set -eu

. "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/insight-light-paths.sh"

required=false
seen=false

while IFS= read -r path || [ -n "$path" ]; do
	[ -n "$path" ] || continue
	seen=true

	# The insight light layer is Go served by the backend; the worker image
	# holds only the dbt project and its Python scripts.
	if is_insight_light_path "$path"; then
		continue
	fi

	case "$path" in
		apps/* | package.json | pnpm-lock.yaml | pnpm-workspace.yaml | docs/* | contracts/* | analysis/*)
			;;
		*/*)
			required=true
			;;
		*.md)
			;;
		*)
			required=true
			;;
	esac
done

if [ "$seen" = false ]; then
	required=true
fi

printf 'dbt_worker=%s\n' "$required"
