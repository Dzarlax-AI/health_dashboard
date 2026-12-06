#!/bin/sh

# Print the commit the CI change classifiers should diff against.
#
# pull_request: the PR base SHA.
# push to main: the revision of the released compatibility pair
#   (${PAIR_IMAGE}:compatible, label io.health-dashboard.pair-revision), i.e.
#   the last commit whose backend and frontend images were actually published.
#   github.event.before is NOT used: when an earlier main run is cancelled or
#   superseded, before points at a commit that was never released, and diffing
#   from it would hide that commit's changes.
# anything else (workflow_dispatch, other refs): empty.
#
# Fail safe: every error, missing label, or revision that is not an ancestor of
# HEAD_SHA prints an empty base, which the classifiers treat as "everything
# changed". This script always exits 0.
#
# Environment: EVENT_NAME, GIT_REF, HEAD_SHA, PR_BASE_SHA, PAIR_IMAGE,
# DOCKER_BIN (default docker).

set -u

event_name=${EVENT_NAME-}
git_ref=${GIT_REF-}
head_sha=${HEAD_SHA:-HEAD}
docker_bin=${DOCKER_BIN:-docker}

valid_revision() {
	printf '%s\n' "$1" | grep -Eq '^[0-9a-f]{40}$'
}

case "$event_name" in
	pull_request | pull_request_target)
		base=${PR_BASE_SHA-}
		if valid_revision "$base"; then
			printf '%s\n' "$base"
		fi
		exit 0
		;;
	push)
		test "$git_ref" = refs/heads/main || exit 0
		;;
	*)
		exit 0
		;;
esac

pair_image=$(printf '%s' "${PAIR_IMAGE-}" | tr '[:upper:]' '[:lower:]')
[ -n "$pair_image" ] || exit 0

pair_ref="${pair_image}:compatible"
"$docker_bin" pull "$pair_ref" >/dev/null 2>&1 || exit 0
revision=$("$docker_bin" image inspect \
	--format '{{index .Config.Labels "io.health-dashboard.pair-revision"}}' "$pair_ref" 2>/dev/null) || exit 0
valid_revision "$revision" || exit 0
git cat-file -e "$revision^{commit}" 2>/dev/null || exit 0
git merge-base --is-ancestor "$revision" "$head_sha" 2>/dev/null || exit 0
printf '%s\n' "$revision"
exit 0
