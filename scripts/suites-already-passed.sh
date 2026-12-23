#!/bin/sh

# Print true when a pull request of this repository has already passed every
# heavy suite (build, the DB lanes, the storage shards) on exactly this file
# tree, else false.
#
# The Compatibility Gate of a pull request leaves an empty artifact named
# full-suites-<tree sha> after those suites passed. A squash merge onto the base
# the pull request was tested with gives the same tree, so main need not repeat
# them. If main moved in between, the tree differs and the suites run.
#
# Fail safe: every error prints false, and the suites run. Always exits 0.
#
# Environment: GITHUB_REPOSITORY, GITHUB_REPOSITORY_ID, GH_TOKEN,
# GH_BIN (default gh).

set -u

tree=${1-}
gh_bin=${GH_BIN:-gh}

no() {
	echo false
	exit 0
}

printf '%s\n' "$tree" | grep -Eq '^[0-9a-f]{40}$' || no
printf '%s\n' "${GITHUB_REPOSITORY_ID-}" | grep -Eq '^[0-9]+$' || no

# A fork's pull request can name an artifact as it likes, so only runs whose
# head is in this repository count.
found=$("$gh_bin" api "repos/${GITHUB_REPOSITORY-}/actions/artifacts?name=full-suites-$tree&per_page=100" \
	--jq "[.artifacts[] | select(.name == \"full-suites-$tree\" and (.expired | not) and .workflow_run.head_repository_id == $GITHUB_REPOSITORY_ID)] | length" 2>/dev/null) || no
printf '%s\n' "$found" | grep -Eq '^[1-9][0-9]*$' || no
echo true
