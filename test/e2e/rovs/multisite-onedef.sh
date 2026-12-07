#!/bin/bash
# Scenario T14b: one definition at both sites gives the same guest addresses.
# The same network and VM definition is applied, byte for byte, to the prod and the
# DR cluster. Only the three VPC annotations on the LocalNet network differ (security
# group, ACL, public gateway): they name objects of each site's own VPC.
#
#   PROD_ENV=<file> DR_ENV=<file> test/e2e/rovs/multisite-onedef.sh [up|check|down|all]
#
# Each env file exports CTX, VPC_ID, RG_ID, PGW_ID, ZONE, TGW_ID, TGW_CONN and, if needed,
# KUBECONFIG and IBMCLOUD_HOME. Needs the fedora DataSource on both clusters.
# hack/sitecheck wants a VPCSite in each rendering, so the check files hold the definition
# plus that site's VPCSite; the VPCSite is never applied (a real site's object stays alone).
#
# up:    check the definition with hack/sitecheck (the two renderings must pass and
#        differ only in the three annotations); add the address prefix BASE.0/24 to both
#        VPCs; apply the definition at both sites.
# check: per site, a Layer2 VM and a LocalNet VM with static addresses; both VMs get the
#        same address at both sites, the guest reports it, and the LocalNet address is
#        reserved in each VPC. Then the negative case: a rendering with another guest
#        address is refused by sitecheck.
# down:  delete the namespace, the networks and the address prefixes at both sites;
#        nothing named ms-onedef-e2e may be left in either VPC.
# all:   up, check and down; down runs even when a step fails midway.
#
# Nothing here bills except the two VMs' disks while they exist.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}" "${DR_ENV:?file with the dr site settings}"
BASE=${BASE:-10.254.70}            # inside 10.254.0.0/16, the test range
VLAN=${VLAN:-331}
L2_ADDR=${L2_ADDR:-10.254.71.10}
NS=ms-onedef-e2e
LN=ms-onedef-e2e-vlan
L2=ms-onedef-e2e-l2
VM_LN=ms-onedef-e2e-ln
VM_L2=ms-onedef-e2e-l2vm
REPO=$(cd "$HERE/../../.." && pwd)
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/multisite-onedef}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C ms-onedef -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

# at <env file> <command...>: run a command with that site's settings.
at() { local f=$1; shift; ( . "$f"; "$@" ); }
# One cluster's settings are read inside at(); k() from lib.sh uses CTX.
sitevar() { at "$1" eval "echo \"\${$2:-}\""; }

# render_for <env file> <file> <site> <state> <peer env file>: the
# definition for one site into <file>, and <file>.check with that site's VPCSite added.
render_for() {
  local vpc sg acl
  vpc=$(sitevar "$1" VPC_ID)
  sg=$(ibmcloud is vpc "$vpc" --output json | jq -r .default_security_group.id)
  acl=$(ibmcloud is vpc "$vpc" --output json | jq -r .default_network_acl.id)
  ( DEFAULT_SG=$sg DEFAULT_ACL=$acl PGW_ID=$(sitevar "$1" PGW_ID)
    ns $NS; echo ---
    localnet_cudn $LN $NS "$VLAN" "$BASE.0/26"; echo ---
    l2_cudn $L2 $NS; echo ---
    vm $VM_LN $NS "    - {name: vpcnet, cudnRef: $LN, ipConfig: {mode: static, address: \"$BASE.10\"}}" "1.1.1.1" ""; echo ---
    vm $VM_L2 $NS "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"$L2_ADDR\", prefixLength: 24, gateway: \"${L2_ADDR%.*}.1\"}}" "" ""
  ) > "$2"
  { cat "$2"; echo ---
    cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: $3}
spec:
  name: $3
  state: $4
  epoch: 1
  link:
    transitGatewayID: $(sitevar "$1" TGW_ID)
    connectionID: $(sitevar "$1" TGW_CONN)
    peerConnectionID: $(sitevar "$5" TGW_CONN)
    sharedPrefixes: ["$BASE.0/24"]
EOF
  } > "$2.check"
}
# body <file>: the definition without the three per-site annotations.
body() { grep -v -E 'vpc.rovs.ibm.com/(security-group-ids|acl-id|public-gateway-id)' "$1"; }
same_body() { diff <(body "$WORK/prod.yaml") <(body "$WORK/dr.yaml") >/dev/null; }
sitecheck() { ( cd "$REPO" && go run ./hack/sitecheck "prod=$1" "dr=$2" ); }

prefix_id() { ibmcloud is vpc-address-prefixes "$VPC_ID" --output json | jq -r --arg c "$BASE.0/24" '.[] | select(.cidr == $c) | .id'; }
site_up() {
  [ -n "$(prefix_id)" ] || ibmcloud is vpc-address-prefix-create ms-onedef-e2e "$VPC_ID" "$ZONE" "$BASE.0/24" >/dev/null
  k apply -f "$1" >/dev/null
}
vm_ip() { k -n $NS get vvm "$1" -o jsonpath='{.status.networks[0].ip}' 2>/dev/null; }
ip_is() { [ "$(vm_ip "$1")" = "$2" ]; }
reserved() { addr_reserved_in_vpc "$VPC_ID" "$BASE.10"; } # the VNI of the LocalNet VM holds the address in this VPC

up() {
  render_for "$PROD_ENV" "$WORK/prod.yaml" prod Active "$DR_ENV" && render_for "$DR_ENV" "$WORK/dr.yaml" dr Standby "$PROD_ENV" || { echo "could not render the definition"; exit 1; }
  check "sitecheck passes on the prod and dr renderings" sitecheck "$WORK/prod.yaml.check" "$WORK/dr.yaml.check"
  check "the renderings differ only in the three site annotations" same_body
  at "$PROD_ENV" site_up "$WORK/prod.yaml"
  at "$DR_ENV" site_up "$WORK/dr.yaml"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

site_check() {
  local s=$1
  check "$s: the Layer2 VM has $L2_ADDR"   wait_for 900 ip_is $VM_L2 "$L2_ADDR"
  check "$s: the LocalNet VM has $BASE.10" wait_for 900 ip_is $VM_LN "$BASE.10"
  check "$s: the guest reports $L2_ADDR"   wait_for 900 has_probe $NS $VM_L2 "addr.*$L2_ADDR"
  check "$s: the guest reports $BASE.10"   wait_for 900 has_probe $NS $VM_LN "addr.*$BASE.10"
  check "$s: the LocalNet address is reserved in this VPC" reserved
}

verify() {
  [ -f "$WORK/prod.yaml" ] || { echo "run up first"; exit 2; }
  at "$PROD_ENV" site_check prod
  at "$DR_ENV" site_check dr
  # The refusal: a rendering whose guest address differs must not pass.
  sed "s|address: \"$L2_ADDR\"|address: \"${L2_ADDR%.*}.99\"|" "$WORK/dr.yaml.check" > "$WORK/dr-changed.yaml"
  check_not "the changed rendering differs from the real one" diff -q "$WORK/dr.yaml.check" "$WORK/dr-changed.yaml"
  check_not "sitecheck refuses a changed guest address" sitecheck "$WORK/prod.yaml.check" "$WORK/dr-changed.yaml"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

site_down() {
  k delete ns $NS --ignore-not-found --wait=true --timeout=600s >/dev/null
  k delete clusteruserdefinednetwork $LN $L2 --ignore-not-found --wait=true --timeout=600s >/dev/null
  local p
  for p in $(prefix_id); do
    wait_for 600 sh -c "! ibmcloud is subnets --vpc '$VPC_ID' --output json | grep -q '$BASE.'" || echo "a subnet in $BASE.0/24 still exists"
    ibmcloud is vpc-address-prefix-delete "$VPC_ID" "$p" -f >/dev/null || echo "prefix $p not deleted"
  done
}
site_left() {
  local what
  for what in floating-ips subnets virtual-network-interfaces; do
    ibmcloud is "$what" --output json 2>/dev/null |
      jq -r --arg w "$what" '.[] | select(.name | contains("ms-onedef-e2e")) | "\($w) \(.name) \(.id)"'
  done
  ibmcloud is vpc-address-prefixes "$VPC_ID" --output json | jq -r '.[] | select(.name == "ms-onedef-e2e") | "address-prefix \(.name) \(.id)"'
}
down() {
  local left
  at "$PROD_ENV" site_down
  at "$DR_ENV" site_down
  left=$( { at "$PROD_ENV" site_left; at "$DR_ENV" site_left; } | sort -u)
  check "nothing named ms-onedef-e2e is left in either VPC" test -z "$left"
  [ -z "$left" ] || printf '%s\n' "$left"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a range outside the test range, and a namespace that already exists
# (it is not ours).
guard() {
  case "$BASE.0/24" in
    10.254.*) ;;
    *) echo "BASE $BASE is outside the test range 10.254.0.0/16"; exit 2 ;;
  esac
  local f
  for f in "$PROD_ENV" "$DR_ENV"; do
    if [ "${1:-}" = up ] && at "$f" k get ns $NS >/dev/null 2>&1; then
      echo "$(sitevar "$f" CTX) already has namespace $NS; run down first"; exit 2
    fi
  done
}

case "${1:-}" in up|check|down|all) guard "${1:-}" ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all) trap down EXIT; up && verify ;;
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
