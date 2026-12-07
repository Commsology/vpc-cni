#!/bin/bash
# Self-test for multisite-full.sh that needs no cluster: the file is executable, parses,
# refuses to touch a VPCSite it did not make, a cluster with another gateway or a range
# outside the test range, `all` still runs down when up fails, and the VM it starts fits
# KubeVirt's 2048-byte cloud-init limit and writes the name it resolves.
#
#   test/e2e/rovs/multisite-full.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "multisite-full.sh is executable" test -x "$HERE/multisite-full.sh"
expect "multisite-full.sh parses"        bash -n "$HERE/multisite-full.sh"

# run <existing VPCSite names> <gateways> <NET> <step>: run the script against a stubbed oc and
# ibmcloud; the output is in $d/out and the oc calls in $d/calls.
run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get vpcsite -o name"*) for n in %s; do echo "vpcsite.vpc.rovs.ibm.com/$n"; done;; *"get vng -A"*) for g in %s; do echo "$g"; done;; esac\nexit 0\n' "$d" "$1" "$2" > "$d/bin/oc"
  printf '#!/bin/sh\necho "[]"\n' > "$d/bin/ibmcloud"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud"
  printf 'export CTX=ctx-prod TGW_ID=tgw TGW_CONN=c-prod VPC_ID=v-prod PGW_ID=p\n' > "$d/prod.env"
  printf 'export CTX=ctx-dr TGW_ID=tgw TGW_CONN=c-dr VPC_ID=v-dr PGW_ID=p\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" NET="$3" PROD_ENV="$d/prod.env" DR_ENV="$d/dr.env" LIMIT=1 \
    CIS_CRN=crn:v1:bluemix:public:internet-svcs:global:a/acc:inst:: CIS_ZONE=z1 RECORD=app.example.com \
    bash "$HERE/multisite-full.sh" "$4" > "$d/out" 2>&1
}
changed() { grep -Eq "oc .*(apply|delete|create)" "$d/calls" 2>/dev/null; }
refuses() { run "$1" "$2" "$3" "$4"; local rc=1; grep -q "$5" "$d/out" && ! changed && rc=0; rm -r "$d"; return $rc; }
cleans_up() { run "" "" 10.254.60.0/24 all; local rc=1; grep -q "delete vpcsite ms-full-e2e" "$d/calls" && rc=0; rm -r "$d"; return $rc; }
vm_fits() { # the VM definition prints (it fails above 2048 bytes) and carries the name loop
  run "" "" 10.254.60.0/24 vm; local rc=1
  grep -q 'getent hosts app.example.com' "$d/out" && grep -q 'kind: VPCVirtualMachine' "$d/out" && rc=0
  rm -r "$d"; return $rc
}
gateway_has_snat() { # the gateway definition source-NATs the Layer2 network (no public gateway on DR)
  run "" "" 10.254.60.0/24 gateway; local rc=1
  grep -q 'snat: \[{source: "10.254.60.0/24", priority: 100}\]' "$d/out" && rc=0
  rm -r "$d"; return $rc
}

for step in up check down all; do
  expect "$step refuses when a VPCSite it did not make exists" refuses "site" "" 10.254.60.0/24 "$step" "did not make"
  expect "$step refuses a cluster with another gateway"        refuses "" "team/gw-x" 10.254.60.0/24 "$step" "other gateways"
  expect "$step refuses a range outside 10.254.0.0/16"         refuses "" "" 10.240.64.0/24 "$step" "test range"
done
expect "all runs down when up fails (no record in the zone)" cleans_up
expect "the gateway has a source NAT rule for the Layer2 network" gateway_has_snat
expect "the VM fits the cloud-init limit and writes the name it resolves" vm_fits

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
