#!/bin/sh

# Stand-in for `gh api <path> --jq <filter>`: applies the filter to the
# response in FAKE_GH_RESPONSE; fails when it is unset.

set -eu

[ "$1" = api ] && [ "$3" = --jq ]
[ -n "${FAKE_GH_RESPONSE-}" ] || exit 1
printf '%s' "$FAKE_GH_RESPONSE" | jq -r "$4"
