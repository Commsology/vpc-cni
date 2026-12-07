#!/bin/bash
# Self-test for multisite-negative.sh that needs no cluster: the file is executable,
# parses, refuses to touch a VPCSite it did not make or a range outside the test range,
# refuses the site's own Transit Gateway as the untagged one, and `all` still runs down
# when up fails.
#
#   test/e2e/rovs/multisite-negative.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "multisite-negative.sh is executable" test -x "$HERE/multisite-negative.sh"
expect "multisite-negative.sh parses"        bash -n "$HERE/multisite-negative.sh"

# run <existing VPCSite names> <NET> <untagged gateway> <step>: run the script against stubbed
# oc and ibmcloud; the output is in $d/out and the oc calls in $d/calls.
run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get vpcsite -o name"*) for n in %s; do echo "vpcsite.vpc.rovs.ibm.com/$n"; done;; esac\nexit 0\n' "$d" "$1" > "$d/bin/oc"
  printf '#!/bin/sh\necho "ibmcloud $*" >> "%s/calls"\necho "[]"\nexit 0\n' "$d" > "$d/bin/ibmcloud"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud"
  printf 'export CTX=ctx-dr TGW_ID=tgw-own TGW_CONN=c-dr\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" NET="$2" DR_ENV="$d/dr.env" UNTAGGED_TGW="$3" \
    bash "$HERE/multisite-negative.sh" "$4" > "$d/out" 2>&1
}
changed() { grep -Eq "oc .*(apply|delete|create)|ibmcloud tg prefix-filter-(create|delete)" "$d/calls" 2>/dev/null; }
refuses() { run "$1" "$2" "$3" "$4"; local rc=1; grep -q "$5" "$d/out" && ! changed && rc=0; rm -r "$d"; return $rc; }
cleans_up() { run "" 10.254.80.0/24 tgw-own all; local rc=1; grep -q "delete vpcsite ms-neg-e2e" "$d/calls" && rc=0; rm -r "$d"; return $rc; }

for step in up check down all; do
  expect "$step refuses when a VPCSite it did not make exists" refuses "site" 10.254.80.0/24 tgw-other "$step" "did not make"
  expect "$step refuses a range outside 10.254.0.0/16"          refuses "" 10.240.64.0/24 tgw-other "$step" "test range"
done
expect "up refuses the site's own Transit Gateway as the untagged one" refuses "" 10.254.80.0/24 tgw-own up "own Transit Gateway"
expect "all runs down when up fails"                                    cleans_up

# verify_with <gateway readable: yes|no>: run `check` against a stub with a Blocked site;
# the read of the untagged Transit Gateway succeeds or fails. Output is in $d/out.
verify_with() {
  d=$(mktemp -d); mkdir "$d/bin" "$d/work"; : > "$d/work/filters.before"
  printf '#!/bin/sh\ncase "$*" in *"get vpcsite -o name"*) echo vpcsite.vpc.rovs.ibm.com/ms-neg-e2e;; *phase*) echo Blocked;; *readiness*) echo "does not carry the tag";; esac\nexit 0\n' > "$d/bin/oc"
  printf '#!/bin/sh\ncase "$*" in "tg gateway "*) [ "%s" = yes ] || exit 1;; "tg prefix-filters"*) echo "[]";; esac\nexit 0\n' "$1" > "$d/bin/ibmcloud"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud"
  printf 'export CTX=ctx-dr TGW_ID=tgw-own TGW_CONN=c-dr\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" DR_ENV="$d/dr.env" UNTAGGED_TGW=tgw-other \
    bash "$HERE/multisite-negative.sh" check > "$d/out" 2>&1
}
skips_unreadable() { verify_with no; local rc=1; grep -q "^SKIP  (1) it says" "$d/out" && ! grep -q "^FAIL  (1) it says" "$d/out" && grep -q "IAM read" "$d/out" && grep -q "skipped 1" "$d/out" && rc=0; rm -r "$d"; return $rc; }
checks_readable() { verify_with yes; local rc=1; grep -q "^PASS  (1) it says" "$d/out" && ! grep -q "^SKIP" "$d/out" && rc=0; rm -r "$d"; return $rc; }
expect "check skips, not fails, case (1) when the untagged gateway is unreadable" skips_unreadable
expect "check runs case (1) when the untagged gateway is readable"               checks_readable

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
