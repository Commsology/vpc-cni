#!/bin/bash
# T21: traffic through a gateway's VPC route (uplink.vpcRoutes).
#
#   PROD_ENV=<file> test/e2e/rovs/gwroute.sh [up|check|down|all]
#
# The env file exports CTX, VPC_ID, PGW_ID, RG_ID, ZONE and, if needed,
# KUBECONFIG and IBMCLOUD_HOME.
#
# up: namespace nrt-e2e-gwroute: a gateway with an uplink (no floating IP, no
#     NAT) and a VPC route for its Layer2 network, a LocalNet VM a and a
#     Layer2 VM c behind the gateway.
#
#   R0  the router pod's route interface carries the route VNI's MAC
#   R1  a pings c through the VPC route (the packet reaches the router pod)
#   R2  a gets c's reply (the router sends it to the VPC with c's own address)
#
# c is reached only through the gateway, so the script cannot log in to it.
#
# down: delete everything named nrt-e2e-gwroute; nothing of that name left.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}"
. "$PROD_ENV"
: "${CTX:?}" "${VPC_ID:?}" "${PGW_ID:?}" "${RG_ID:?}" "${ZONE:?}"
NS=nrt-e2e-gwroute NAME=nrt-e2e-gwroute
LN=nrt-e2e-gwroute-ln UP=nrt-e2e-gwroute-up L2=nrt-e2e-gwroute-l2 GW=gwroute
LN_CIDR=${LN_CIDR:-10.250.3.0/26}
UP_CIDR=${UP_CIDR:-10.250.3.240/28}
L2_CIDR=10.254.62.0/24
LN_VLAN=${LN_VLAN:-318} UP_VLAN=${UP_VLAN:-319}
A=10.250.3.10 C=10.254.62.10
LIMIT=${LIMIT:-900}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/gwroute}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C gwroute -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

pj() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
named() { ibmcloud is "$1" --all-resource-groups --output json 2>/dev/null | pj "' '.join(x['id'] for x in d if x['name']=='$2')"; }
router_pod() { k -n $NS get vng $GW -o jsonpath='{.status.podName}' 2>/dev/null; }
gx() { k -n $NS exec "$(router_pod)" -c gateway -- "$@"; }
# on <vm> <command>: run a command in a guest over virtctl ssh.
on() {
  virtctl --context "$CTX" -n $NS ssh "fedora@vmi/$1" -i "$WORK/key" -t "-o IdentitiesOnly=yes" \
    -t "-o StrictHostKeyChecking=no" -t "-o UserKnownHostsFile=/dev/null" -t "-o LogLevel=ERROR" \
    -t "-o ConnectTimeout=15" --command "$2" 2>/dev/null
}
pings() { on "$1" "ping -c 3 -W 2 $2" | grep -q ' 0% packet loss'; }
# seen <address>: the router pod has a tracked ICMP flow from that address.
seen() { gx conntrack -L -p icmp 2>/dev/null | grep -q "src=$1 "; }
# route_mac_ok: the pod's network status shows the route VNI's MAC on an interface.
route_mac_ok() {
  local mac; mac=$(k -n $NS get vng $GW -o jsonpath='{.status.routeMAC}' | tr 'A-F' 'a-f')
  [ -n "$mac" ] && k -n $NS get pod "$(router_pod)" -o jsonpath='{.metadata.annotations.k8s\.v1\.cni\.cncf\.io/network-status}' | tr 'A-F' 'a-f' | grep -q "\"mac\": *\"$mac\""
}

free() {
  k get clusteruserdefinednetwork $LN >/dev/null 2>&1 && return 0  # a rerun over its own networks
  local clash
  clash=$(ibmcloud is subnets --vpc "$VPC_ID" --all-resource-groups --output json | python3 -c "import json,sys,ipaddress as i;print(' '.join(s['name'] for s in json.load(sys.stdin) for m in ('$LN_CIDR','$UP_CIDR') if i.ip_network(m).overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$LN_CIDR or $UP_CIDR overlaps existing subnet: $clash"; return 1; }
  for v in $LN_VLAN $UP_VLAN; do
    ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$v\"" || { echo "VLAN $v is in use"; return 1; }
  done
}

up() {
  free || exit 2
  printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels: {e2e-owner: gwroute}\n' $NS | k apply -f - >/dev/null
  DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_security_group"]["id"]')
  DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_network_acl"]["id"]')
  export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh
  local sg; sg=$(named security-groups $NAME)
  if [ -z "$sg" ]; then
    sg=$(ibmcloud is security-group-create $NAME "$VPC_ID" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || { echo "security group not created"; exit 1; }
    ibmcloud is security-group-rule-add "$sg" inbound icmp_tcp_udp --remote 10.0.0.0/8 >/dev/null &&
      ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null || { echo "security group rules not added"; exit 1; }
  fi
  { localnet_cudn $LN $NS $LN_VLAN "$LN_CIDR"; echo ---
    localnet_cudn $UP $NS $UP_VLAN "$UP_CIDR"; echo ---
    l2_cudn $L2 $NS; echo ---
    cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink: {network: $UP, namespace: $NS, securityGroupIDs: ["$sg"], vpcRoutes: [{destination: $L2_CIDR}]}
  networks: [{name: $L2, kind: ClusterUserDefinedNetwork, address: 10.254.62.1/24}]
---
EOF
    vm gwroute-a $NS "    - {name: ln, cudnRef: $LN, securityGroups: [\"$sg\"], ipConfig: {mode: static, address: \"$A\"}}" "$C" "" "" no; echo ---
    vm gwroute-c $NS "    - {name: l2, cudnRef: $L2, ipConfig: {mode: static, address: \"$C\", prefixLength: 24, gateway: \"10.254.62.1\"}}" "$A" "" "" no
  } | k apply -f - >/dev/null || exit 1
  wait_for "$LIMIT" sh -c "[ \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.phase}')\" = Ready ]" || { echo "gateway never Ready"; exit 1; }
  wait_for "$LIMIT" on gwroute-a true || { echo "VM a never answered ssh"; exit 1; }
  wait_for "$LIMIT" sh -c "[ \"\$(oc --context '$CTX' -n $NS get vmi gwroute-c -o jsonpath='{.status.phase}')\" = Running ]" || { echo "VM c never ran"; exit 1; }
  echo "up: router $(router_pod), uplink $(k -n $NS get vng $GW -o jsonpath='{.status.uplinkIP}')"
}

verify() {
  [ -n "$(router_pod)" ] || { echo "run up first"; exit 2; }
  check "R0 the route interface carries the route VNI's MAC" route_mac_ok
  # A new VPC route takes a few minutes to carry traffic; wait for the first reply instead of failing on it.
  local t0=$SECONDS
  wait_for "${ROUTE_SETTLE:-300}" pings gwroute-a "$C" || true
  echo "  first reply after $((SECONDS - t0)) s"
  check "R1 a's ping to c reaches the router pod through the VPC route" seen "$A"
  check "R2 a gets c's reply" pings gwroute-a "$C"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  local left what id
  k delete ns $NS --ignore-not-found --wait=true --timeout=900s >/dev/null
  k delete clusteruserdefinednetwork $LN $UP $L2 --ignore-not-found --wait=true --timeout=600s >/dev/null
  for id in $(named security-groups $NAME); do wait_for 300 ibmcloud is security-group-delete "$id" -f || echo "security group $id not deleted"; done
  left=""
  for what in subnets virtual-network-interfaces security-groups; do
    left+=$(ibmcloud is "$what" --all-resource-groups --output json 2>/dev/null | jq -r --arg w "$what" '.[] | select(.name | contains("nrt-e2e-gwroute")) | "\($w) \(.name) \(.id)\n"')
  done
  local rt; rt=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_routing_table"]["id"]')
  left+=$(ibmcloud is vpc-routing-table-routes "$VPC_ID" "$rt" --output json 2>/dev/null | jq -r --arg d "$L2_CIDR" '.[] | select(.destination == $d) | "route \(.name) \(.id)\n"')
  check "nothing named $NAME is left in the VPC" test -z "$left"
  [ -z "$left" ] || printf '%s' "$left"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a namespace of this name that this script did not make.
guard() {
  local owner
  if owner=$(k get ns $NS -o jsonpath='{.metadata.labels.e2e-owner}' 2>/dev/null); then
    [ "$owner" = gwroute ] || { echo "$CTX has a namespace $NS this script did not make"; exit 2; }
  fi
}

case "${1:-}" in up|check|down|all) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all) trap down EXIT; up && verify ;;
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
