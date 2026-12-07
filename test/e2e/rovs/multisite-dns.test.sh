#!/bin/bash
# Self-test for multisite-dns.sh that needs no cluster: the file is executable,
# parses, refuses to touch a VPCSite it did not make or a cluster with another
# gateway, and `all` still runs down when up fails.
#
#   test/e2e/rovs/multisite-dns.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "multisite-dns.sh is executable" test -x "$HERE/multisite-dns.sh"
expect "multisite-dns.sh parses"        bash -n "$HERE/multisite-dns.sh"

# run <existing VPCSite names> <gateways> <step>: run the script against a
# stubbed oc and ibmcloud; print the output and leave the oc calls in $d/calls.
run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get vpcsite -o name"*) for n in %s; do echo "vpcsite.vpc.rovs.ibm.com/$n"; done;; *"get vng -A"*) for g in %s; do echo "$g"; done;; esac\nexit 0\n' "$d" "$1" "$2" > "$d/bin/oc"
  printf '#!/bin/sh\necho "[]"\n' > "$d/bin/ibmcloud"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud"
  printf 'export CTX=ctx-prod TGW_ID=tgw TGW_CONN=c-prod VPC_ID=v-prod\n' > "$d/prod.env"
  printf 'export CTX=ctx-dr TGW_ID=tgw TGW_CONN=c-dr VPC_ID=v-dr\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" PROD_ENV="$d/prod.env" DR_ENV="$d/dr.env" LIMIT=1 \
    CIS_CRN=crn:v1:bluemix:public:internet-svcs:global:a/acc:inst:: CIS_ZONE=z1 RECORD=app.example.com \
    bash "$HERE/multisite-dns.sh" "$3" > "$d/out" 2>&1
}
changed() { grep -Eq "oc .*(apply|delete|create)" "$d/calls" 2>/dev/null; }
refuses() { run "$1" "$2" "$3"; local rc=1; grep -q "$4" "$d/out" && ! changed && rc=0; rm -r "$d"; return $rc; }
cleans_up() { run "" "" all; local rc=1; grep -q "delete vpcsite ms-dns-e2e" "$d/calls" && rc=0; rm -r "$d"; return $rc; }

for step in up check down all; do
  expect "$step refuses when a VPCSite it did not make exists" refuses "prod-site" "" "$step" "did not make"
  expect "$step refuses a cluster with another gateway"        refuses "" "team/gw-x" "$step" "other gateways"
done
expect "all runs down when up fails (no record in the zone)" cleans_up

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
