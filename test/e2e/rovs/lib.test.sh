#!/bin/bash
# Self-test for lib.sh helpers that needs no cluster: check_not, skip and addr_reserved_in_vpc
# (against a stubbed ibmcloud that returns the shape of the real list output: subnets carry
# vpc.id, virtual network interfaces carry subnet.id and primary_ip.address, and no vpc).
#
#   test/e2e/rovs/lib.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }
expect_not() { local name=$1; shift; if "$@" >/dev/null 2>&1; then no "$name"; else ok "$name"; fi; }

d=$(mktemp -d); trap 'rm -r "$d"' EXIT; mkdir "$d/bin"
cat > "$d/bin/ibmcloud" <<'STUB'
#!/bin/sh
case "$*" in
  "is subnets --vpc v-mine --output json") echo '[{"id":"sn-1","vpc":{"id":"v-mine"},"ipv4_cidr_block":"10.254.70.0/26"}]' ;;
  "is subnets --vpc v-empty --output json") echo '[]' ;;
  "is virtual-network-interfaces --output json") echo '[{"id":"vni-1","name":"a","subnet":{"id":"sn-1"},"primary_ip":{"id":"ip-1","address":"10.254.70.10"}},{"id":"vni-2","name":"b","subnet":{"id":"sn-other"},"primary_ip":{"id":"ip-2","address":"10.254.70.11"}}]' ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$d/bin/ibmcloud"
PATH="$d/bin:$PATH"
. "$HERE/lib.sh"

# check_not
out=$(check_not "false passes" false; check_not "true fails" true; check_not "a missing command passes" no-such-command-xyz)
grep -q "^PASS  false passes" <<<"$out" && grep -q "^FAIL  true fails" <<<"$out" && grep -q "^PASS  a missing command passes" <<<"$out" \
  && ok "check_not passes when the command fails and fails when it succeeds" || no "check_not passes when the command fails and fails when it succeeds"
check_not "args with spaces" test "a b" = "a c" | grep -q "^PASS" && ok "check_not passes arguments through" || no "check_not passes arguments through"

# skip
SKIPPED=0
out=$(skip "case" "no access"); [ "$out" = "SKIP  case (no access)" ] && ok "skip prints SKIP with the reason" || no "skip prints SKIP with the reason"
SKIPPED=0; skip x y >/dev/null 2>&1; [ "$SKIPPED" = 1 ] && ok "skip counts the case as skipped" || no "skip counts the case as skipped"

# addr_reserved_in_vpc
expect     "an address held by a VNI in a subnet of the VPC is reserved" addr_reserved_in_vpc v-mine 10.254.70.10
expect_not "an address held by a VNI in another VPC's subnet is not"     addr_reserved_in_vpc v-mine 10.254.70.11
expect_not "an unknown address is not"                                   addr_reserved_in_vpc v-mine 10.254.70.99
expect_not "a VPC with no subnets reserves nothing"                      addr_reserved_in_vpc v-empty 10.254.70.10
expect_not "a failing ibmcloud is not reserved"                          addr_reserved_in_vpc v-broken 10.254.70.10

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
