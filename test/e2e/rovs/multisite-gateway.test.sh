#!/bin/bash
# Self-test for multisite-gateway.sh that needs no cluster: the file is
# executable, parses, and refuses to touch a VPCSite it did not make or a range
# outside the test range.
#
#   test/e2e/rovs/multisite-gateway.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "multisite-gateway.sh is executable" test -x "$HERE/multisite-gateway.sh"
expect "multisite-gateway.sh parses"        bash -n "$HERE/multisite-gateway.sh"

# run <existing VPCSite names> <NET> <step> [gateways]: run the script against stubbed oc and
# ibmcloud; print the output, and fail if it changed anything on the cluster.
run() {
  local d rc; d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get vpcsite -o name"*) for n in %s; do echo "vpcsite.vpc.rovs.ibm.com/$n"; done;; *"get vng -A"*) for g in %s; do echo "$g"; done;; esac\nexit 0\n' "$d" "$1" "${4:-}" > "$d/bin/oc"
  printf '#!/bin/sh\necho "ibmcloud $*" >> "%s/calls"\necho "[]"\nexit 1\n' "$d" > "$d/bin/ibmcloud"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud"
  printf 'export CTX=ctx-dr VPC_ID=v RG_ID=g PGW_ID=p\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" NET="$2" DR_ENV="$d/dr.env" LIMIT=1 \
    bash "$HERE/multisite-gateway.sh" "$3" > "$d/out" 2>&1
  cat "$d/out"
  ! grep -Eq "oc .*(apply|delete)|ibmcloud is .*(create|delete|update)" "$d/calls" 2>/dev/null; rc=$?
  rm -r "$d"; return $rc
}
refuses() { local out; out=$(run "$1" "$2" "$3" "${5:-}") && grep -q "$4" <<<"$out"; }

passes_guard() { ! refuses "$@"; }
for step in up check down; do
  expect "$step refuses when a VPCSite it did not make exists" refuses "dr-site" 10.254.30.0/24 "$step" "did not make"
  expect "$step refuses a range outside 10.254.0.0/16"          refuses "" 10.250.16.0/24 "$step" "test range"
  expect "$step refuses when the cluster has another gateway"    refuses "" 10.254.30.0/24 "$step" "other gateways" "team/gw-x"
done
expect "up goes past the guard when only its own gateway exists" passes_guard ms-gw-e2e 10.254.30.0/24 up "other gateways" "ms-gw-e2e/gw"
expect "up goes past the guard when only its own VPCSite exists" passes_guard ms-gw-e2e 10.254.30.0/24 up "did not make"

expect "a failed wait for Active prints the gateway status, its pods and events" sh -c "grep -q '^explain_stall()' '$HERE/multisite-gateway.sh' && grep -A1 'timed active1.time live' '$HERE/multisite-gateway.sh' | grep -q explain_stall && grep -A1 'timed active2.time ready_live' '$HERE/multisite-gateway.sh' | grep -q explain_stall"

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
