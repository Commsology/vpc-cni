#!/bin/bash
# Self-test for vpn.sh that needs no cluster: the file is executable, parses, and
# refuses to start without the cluster variables.
#
#   test/e2e/rovs/vpn.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "vpn.sh is executable"                    test -x "$HERE/vpn.sh"
expect "vpn.sh parses"                           bash -n "$HERE/vpn.sh"
expect "vpn.sh needs the cluster variables"      sh -c "! env -u CTX bash '$HERE/vpn.sh' up"
expect "vpn.sh refuses to run with no cluster context"          sh -c "! CTX=x CLUSTER_ID=x VPC_ID=x RG_ID=x PGW_ID=x bash '$HERE/vpn.sh' nonsense"

expect "vpn.sh refuses a mode that is not route or policy"  sh -c "MODE=bogus CTX=x CLUSTER_ID=x VPC_ID=x RG_ID=x PGW_ID=x bash '$HERE/vpn.sh' up 2>&1 | grep -q 'MODE must be route or policy'"

# down must never delete a peer VPC it did not create. Stub ibmcloud and oc, give
# down a state that names a VPC (with or without the created-here mark), and look
# for a vpc-delete call.
down_calls() { # $1 = extra state line, $2 = mode (default route)
  local d rc state=vpn.state; d=$(mktemp -d); mkdir "$d/bin" "$d/work"
  [ "${2:-route}" = route ] || state=vpn-$2.state
  printf '#!/bin/sh\necho "$@" >> "%s/calls"\necho "[]"\nexit 1\n' "$d" > "$d/bin/ibmcloud"
  printf '#!/bin/sh\ncase "$*" in *config*) printf x;; esac\nexit 0\n' > "$d/bin/oc"
  chmod +x "$d/bin/ibmcloud" "$d/bin/oc"
  printf '%s\n' "PEER_VPC=r010-someone-elses" "$1" > "$d/work/$state"
  PATH="$d/bin:$PATH" WORK="$d/work" MODE="${2:-route}" CTX=x CLUSTER_ID=x VPC_ID=x RG_ID=x PGW_ID=x bash "$HERE/vpn.sh" down >/dev/null 2>&1
  grep -q "vpc-delete" "$d/calls" 2>/dev/null; rc=$?; rm -r "$d"; return $rc
}
deletes_the_vpc() { down_calls "$@"; }
leaves_the_vpc() { ! down_calls "$@"; }
expect "down leaves a peer VPC it did not create"  leaves_the_vpc ''
expect "down deletes a peer VPC it created"        deletes_the_vpc 'PEER_VPC_OWN=1'
expect "policy mode keeps its own state file"      deletes_the_vpc 'PEER_VPC_OWN=1' policy
echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
