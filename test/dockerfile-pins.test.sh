#!/bin/bash
# Every base image in the repo's Dockerfiles must be pinned by digest.
#
#   test/dockerfile-pins.test.sh [repo root]
set -u
cd "${1:-$(dirname "$0")/..}"
fail=0
for f in Dockerfile cmd/bff/Dockerfile console-plugin/Dockerfile router/Dockerfile; do
  while read -r line; do
    img=$(awk '{print $2}' <<<"$line")
    case "$img" in
      *@sha256:*) echo "ok   $f: $img" ;;
      *) echo "FAIL $f: $img is not pinned by digest"; fail=1 ;;
    esac
  done < <(grep -E '^FROM ' "$f")
done
exit $fail
