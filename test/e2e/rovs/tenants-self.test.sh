#!/bin/bash
# Self-test for tenants-self.sh that needs no cluster: the file is executable
# and parses, it names everything nrt-e2e-t18s, every oc call pins the context,
# it refuses a bad step, and `all` still runs down when up fails.
#
#   test/e2e/rovs/tenants-self.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
S="$HERE/tenants-self.sh"
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "tenants-self.sh is executable" test -x "$S"
expect "tenants-self.sh parses"        bash -n "$S"

# Every created name carries nrt-e2e-t18s, so down can find and remove it.
expect "no resource name outside the nrt-e2e-t18s prefix" sh -c "! grep -E 'nrt-e2e-t18[^s]' '$S'"
# Every oc call goes through k (which pins the context) or names --context.
expect "every oc call pins the context" sh -c "! grep -E '(^|[^a-z_-])oc ' '$S' | grep -v -- '--context' | grep -v '^[[:space:]]*#' | grep -vE '^[[:space:]]*(k\\(\\)|\\[ \"\\\$\\(oc config view)'"
# The seven steps of the plan are all there.
for n in 1 2 3 4 5 6 7; do
  expect "step T18S-$n is present" grep -q "== T18S-$n " "$S"
done

# The firewall group selects VPCVirtualMachine labels, so the VMs must carry the label it selects.
expect "the firewall group selects a label the VMs are given" grep -qF '"matchLabels":{"t18s":"fw"}' "$S"
expect "the VM applies add that label" sh -c "[ \"\$(grep -c 'label_vm' '$S')\" -ge 3 ]"
expect "the refused network check looks only for our finalizer" sh -c "grep 'took no finalizer' '$S' | grep -q 'grep -q vpc.rovs.ibm.com'"

# kubectl auth can-i reads "vpcvirtualmachines/status" as a name, so the status check needs --subresource.
expect "the status write check uses --subresource" sh -c "grep 'cannot write a VM' '$S' | grep -q -- '--subresource=status'"
expect "up checks MultiNetworkPolicy is on before it starts" grep -q useMultiNetworkPolicy "$S"

# run <step> [oc outcome]: run the script against stubbed oc, ibmcloud, curl.
# The stubs record every oc call in $d/calls.
run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"config view"*) echo "%s"; exit 0;; esac\nexit 0\n' "$d" "ctx/id/admin" > "$d/bin/oc"
  printf '#!/bin/sh\ncase "$*" in\n  "is vpc"*) echo "{\\"default_security_group\\":{\\"id\\":\\"sg\\"},\\"default_network_acl\\":{\\"id\\":\\"acl\\"}}";;\n  "is subnets"*) echo "[{\\"name\\":\\"other\\",\\"ipv4_cidr_block\\":\\"10.250.3.0/26\\"}]";;\n  *) echo "[]";;\nesac\nexit 0\n' > "$d/bin/ibmcloud"
  printf '#!/bin/sh\nexit 0\n' > "$d/bin/curl"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud" "$d/bin/curl"
  PATH="$d/bin:$PATH" CTX=ctx/id/admin VPC_ID=v RG_ID=r PGW_ID=p WORK="$d/work" bash "$S" "$@" > "$d/out" 2>&1
  echo $? > "$d/rc"
}

run bogus
expect "a bad step exits 2 with usage" sh -c "[ \"\$(cat '$d/rc')\" = 2 ] && grep -q usage '$d/out'"

# up finds an existing subnet in the test range, so it stops before making anything.
run all
expect "all still runs down when up fails" grep -q "delete tenant" "$d/calls"
expect "up stopped before it made anything" sh -c "! grep -q 'apply -f' '$d/calls'"
expect "the clash is named" grep -q "overlaps existing subnet: other" "$d/out"

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
