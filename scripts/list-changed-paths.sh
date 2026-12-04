#!/bin/sh

# Print every path touched between two commits for the CI change classifiers.
# Renames are listed as a deletion plus an addition (--no-renames), so moving a
# file out of a guarded directory still reports the guarded source path.
# An unknown or missing base prints nothing; the classifiers treat that as
# "everything changed".

set -eu

base=${1:-}
head=${2:-HEAD}

if printf '%s\n' "$base" | grep -Eq '^[0-9a-f]{40}$' &&
	test "$base" != 0000000000000000000000000000000000000000 &&
	git cat-file -e "$base^{commit}" 2>/dev/null; then
	# A failed diff must print nothing rather than a partial list.
	if paths=$(git diff --no-renames --name-only "$base" "$head"); then
		[ -z "$paths" ] || printf '%s\n' "$paths"
	fi
fi
