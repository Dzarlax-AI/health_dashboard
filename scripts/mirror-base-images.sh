#!/bin/sh
# Copy every image in .github/base-images.txt to ghcr.io/dzarlax-ai/mirror by
# digest. Sources are tried in order: the publisher's own GHCR image where
# there is one, Google's Docker Hub mirror, AWS ECR
# Public (official images), Docker Hub itself. The copy keeps the digest, and
# the result is verified, so a pinned reference never changes meaning.
# Needs crane on PATH and a crane login to ghcr.io.
set -eu
root=$(CDPATH= cd "$(dirname "$0")/.." && pwd)
dest_repo=${MIRROR_REPO:-ghcr.io/dzarlax-ai/mirror}
list=$(mktemp)
trap 'rm -f "$list"' EXIT
grep -v '^[[:space:]]*#' "$root/.github/base-images.txt" >"$list"
while read -r name tag digest upstream; do
  [ -n "$name" ] || continue
  dest="$dest_repo/$name:$tag"
  if [ "$(crane digest "$dest" 2>/dev/null || true)" = "$digest" ]; then
    printf 'up to date: %s\n' "$dest"
    continue
  fi
  first=""
  case $upstream in
    library/*) ecr="public.ecr.aws/docker/$upstream" ;;
    nginxinc/nginx-unprivileged) ecr="public.ecr.aws/nginx/nginx-unprivileged"; first="ghcr.io/nginx/nginx-unprivileged" ;;
    *) ecr="" ;;
  esac
  copied=""
  for src in ${first:+"$first"} "mirror.gcr.io/$upstream" ${ecr:+"$ecr"} "docker.io/$upstream"; do
    for attempt in 1 2 3; do
      if crane copy "$src@$digest" "$dest"; then
        copied=$src
        break 2
      fi
      printf 'attempt %s failed: %s@%s\n' "$attempt" "$src" "$digest" >&2
      sleep $((attempt * 10))
    done
  done
  [ -n "$copied" ] || { printf 'FAIL: no source for %s@%s\n' "$upstream" "$digest" >&2; exit 1; }
  got=$(crane digest "$dest")
  [ "$got" = "$digest" ] || { printf 'FAIL: %s has %s, want %s\n' "$dest" "$got" "$digest" >&2; exit 1; }
  printf 'mirrored: %s from %s\n' "$dest" "$copied"
done <"$list"
