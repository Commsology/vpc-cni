#!/bin/bash
# Self-test for multisite-site.sh that needs no cluster: the file is executable,
# parses, and refuses to touch a VPCSite it did not make or a range outside the
# test range.
#
#   test/e2e/rovs/multisite-site.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "multisite-site.sh is executable" test -x "$HERE/multisite-site.sh"
expect "multisite-site.sh parses"        bash -n "$HERE/multisite-site.sh"

# run <existing VPCSite names> <NET> <step>: run the script against stubbed oc and
# ibmcloud; print the refusal, and fail if it changed any VPCSite or filter.
run() {
  local d rc; d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get vpcsite -o name"*) for n in %s; do echo "vpcsite.vpc.rovs.ibm.com/$n"; done;; esac\nexit 0\n' "$d" "$1" > "$d/bin/oc"
  printf '#!/bin/sh\necho "ibmcloud $*" >> "%s/calls"\necho "{}"\nexit 1\n' "$d" > "$d/bin/ibmcloud"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud"
  for s in prod dr; do
    printf 'export SITE=%s CTX=ctx-%s TGW_ID=g TGW_CONN=c-%s\n' "$s" "$s" "$s" > "$d/$s.env"
  done
  PATH="$d/bin:$PATH" WORK="$d/work" NET="$2" PROD_ENV="$d/prod.env" DR_ENV="$d/dr.env" \
    bash "$HERE/multisite-site.sh" "$3" > "$d/out" 2>&1
  cat "$d/out"
  ! grep -Eq "oc .*(apply|delete)|ibmcloud tg prefix-filter-(create|delete)" "$d/calls" 2>/dev/null; rc=$?
  rm -r "$d"; return $rc
}
refuses() { local out; out=$(run "$@") && grep -q "$4" <<<"$out"; }

for step in up check down; do
  expect "$step refuses when a VPCSite it did not make exists" refuses "site" 10.254.10.0/24 "$step" "did not make"
  expect "$step refuses a range outside 10.254.0.0/16"          refuses "" 10.240.64.0/24 "$step" "test range"
done
passes_guard() { ! refuses "$@"; }
expect "up goes past the guard when only its own VPCSite exists" passes_guard nrt-e2e-ms 10.254.10.0/24 up "did not make"

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
