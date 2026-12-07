#!/usr/bin/env bash
# Self-test (no cluster): a background port-forward must be started with `oc` itself.
# The `k` helper is a shell function, so `k ... port-forward ... &` backgrounds a subshell;
# `kill $!` then stops the subshell and leaves the real `oc port-forward` running.
HERE=$(cd "$(dirname "$0")" && pwd)
fail=0

bad=$(grep -nE '^[[:space:]]*k .*port-forward.*&[[:space:]]*$' "$HERE"/*.sh | grep -v '\.test\.sh:' || true)
if [ -n "$bad" ]; then
  echo "FAIL  port-forward started through the k function (kill cannot stop it):"
  echo "$bad"
  fail=1
else
  echo "PASS  every background port-forward is started with oc directly"
fi
exit $fail
