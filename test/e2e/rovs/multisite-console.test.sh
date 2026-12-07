#!/bin/bash
# Self-test for multisite-console.sh that needs no cluster: the file is
# executable, parses, and refuses to touch a VPCSite it did not make or a
# cluster with a gateway (the test site would hold it back).
#
#   test/e2e/rovs/multisite-console.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "multisite-console.sh is executable" test -x "$HERE/multisite-console.sh"
expect "multisite-console.sh parses"        bash -n "$HERE/multisite-console.sh"

# run <existing VPCSite names> <gateways> <step>: run the script against a
# stubbed oc; print the output, and fail if it changed anything on the cluster.
run() {
  local d rc; d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get vpcsite -o name"*) for n in %s; do echo "vpcsite.vpc.rovs.ibm.com/$n"; done;; *"get vng -A"*) for g in %s; do echo "$g"; done;; esac\nexit 0\n' "$d" "$1" "$2" > "$d/bin/oc"
  chmod +x "$d/bin/oc"
  printf 'export CTX=ctx-dr\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" DR_ENV="$d/dr.env" LIMIT=1 \
    bash "$HERE/multisite-console.sh" "$3" > "$d/out" 2>&1
  cat "$d/out"
  ! grep -Eq "oc .*(apply|delete|create)" "$d/calls" 2>/dev/null; rc=$?
  rm -r "$d"; return $rc
}
refuses() { local out; out=$(run "$1" "$2" "$3") && grep -q "$4" <<<"$out"; }
passes_guard() { ! refuses "$@"; }

for step in up check down; do
  expect "$step refuses when a VPCSite it did not make exists" refuses "dr-site" "" "$step" "did not make"
  expect "$step refuses a cluster with a gateway"              refuses "" "team/gw-x" "$step" "has gateways"
done
expect "up goes past the guard when only its own VPCSite exists" passes_guard ms-console-e2e "" up "did not make"

# all: when a step fails midway, the trap still runs down.
cleans_up_after_failure() {
  local d rc cleaned; d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\nexit 0\n' "$d" > "$d/bin/oc"
  chmod +x "$d/bin/oc"
  printf 'export CTX=ctx-dr\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" DR_ENV="$d/dr.env" LIMIT=1 bash "$HERE/multisite-console.sh" all >/dev/null 2>&1
  rc=$?
  grep -q "delete vpcsite ms-console-e2e" "$d/calls"; cleaned=$?
  rm -r "$d"
  [ $rc != 0 ] && [ $cleaned = 0 ]
}
expect "all fails and still runs down when up never settles" cleans_up_after_failure

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
