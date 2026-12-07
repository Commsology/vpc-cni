#!/bin/bash
# Scenario T14g: a site holds its gateways back. One cluster (the DR site), one
# VPCSite named dr with no link, one gateway with an uplink, a floating IP and a
# VPC route (spec 2026-10-19-multi-site-prod-dr-design.md, plan
# 2026-10-27-multi-site-2).
#
#   DR_ENV=<file> test/e2e/rovs/multisite-gateway.sh [up|check|down]
#
# The env file exports CTX, CLUSTER_ID, VPC_ID, RG_ID, PGW_ID and, if needed,
# KUBECONFIG and IBMCLOUD_HOME. The cluster's operator must run with site.name dr.
#
# up:    namespace ms-gw-e2e, an uplink LocalNet network, a Layer2 network NET, the
#        VPCSite (Standby, Warm) and the gateway; wait until the gateway is Ready.
# check: (1) Warm: VNI and pod, floating IP with no target, no route.
#        (2) Active: floating IP bound, route present; time it.
#        (3) Standby: floating IP unbound, route gone.
#        (4) PilotLight: no pod, no uplink VNI, same floating IP, still unbound.
#        (5) Active: pod and VNI back, floating IP bound, same address; time it.
# down:  delete the gateway, networks, namespace and VPCSite; nothing named
#        ms-gw-e2e may be left in the VPC.
#
# BILLS: the floating IP bills by the hour while it exists. Run `down` after.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${DR_ENV:?file with the dr site settings}"
. "$DR_ENV"
: "${CTX:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.254.30.0/24}
UPLINK_CIDR=${UPLINK_CIDR:-10.251.3.240/28} # inside the DR VPC address prefix 10.251.0.0/22
UPLINK_VLAN=${UPLINK_VLAN:-319}
NS=ms-gw-e2e
GW=gw
UPLINK=ms-gw-e2e-uplink
L2=ms-gw-e2e-l2
# OBJ is the VPCSite this script makes. It never touches another one.
OBJ=ms-gw-e2e
LIMIT=${LIMIT:-900}
APP=${APP_NS:-rovs-vpc-cni-lite}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/multisite-gateway}
mkdir -p "$WORK" && chmod 700 "$WORK"
SEG=${NET%.*}

jp() { k -n $NS get vng $GW -o jsonpath="$1" 2>/dev/null; }
epoch() { k get vpcsite $OBJ -o jsonpath='{.spec.epoch}' 2>/dev/null || echo 0; }

# site <state> <mode> <epoch>: apply the VPCSite.
site() {
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: $OBJ}
spec: {name: dr, state: $1, standbyMode: $2, epoch: $3}
EOF
}
# next <state> <mode>: apply the site with the epoch raised by one.
next() { site "$1" "$2" $(($(epoch) + 1)); }

gateway_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink:
    network: $UPLINK
    namespace: $NS
    floatingIP: {enabled: true}
    vpcRoutes: [{destination: "$NET"}]
  networks:
    - {name: $L2, kind: ClusterUserDefinedNetwork, address: $SEG.1/24}
EOF
}

fip_id() { jp '{.status.floatingIPID}'; }
fip_target() { ibmcloud is floating-ip "$(fip_id)" --output json 2>/dev/null | jq -r '.target.id // ""'; }
fip_address() { ibmcloud is floating-ip "$(fip_id)" --output json 2>/dev/null | jq -r '.address // ""'; }
default_table() { ibmcloud is vpc-routing-tables "$VPC_ID" --output json | jq -r '.[] | select(.is_default) | .id'; }
has_route() {
  ibmcloud is vpc-routing-table-routes "$VPC_ID" "$(default_table)" --output json 2>/dev/null |
    jq -e --arg n "$NET" '[.[] | select(.destination == $n)] | length > 0' >/dev/null
}
no_route() { ! has_route; }
held() { [ "$(jp '{.status.siteHold}')" = "$1" ]; }
unbound() { [ -n "$(fip_id)" ] && [ -z "$(fip_target)" ]; }
bound() { [ -n "$(jp '{.status.uplinkVNIID}')" ] && [ "$(fip_target)" = "$(jp '{.status.uplinkVNIID}')" ]; }
ready() { [ "$(jp '{.status.phase}')" = Ready ]; }
pod_gone() { [ -z "$(k -n $NS get pod -o name 2>/dev/null | grep -E '/vng(b)?-')" ]; }
no_vni() { [ -z "$(jp '{.status.uplinkVNIID}')" ]; }
live() { held "" && bound && has_route; }
ready_live() { ready && live; }
same_address() { [ "$1" = "$(fip_address)" ]; }
pilot_held() { [ "$(jp '{.status.phase}/{.status.siteHold}')" = Held/PilotLight ]; }
ready_with_vni() { ready && ! no_vni; }
warm_held() { held Warm && unbound && no_route; }

up() {
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$UPLINK_CIDR');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$UPLINK_CIDR overlaps existing subnet: $clash"; exit 2; }
  ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$UPLINK_VLAN\"" || { echo "VLAN $UPLINK_VLAN is in use"; exit 2; }
  DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | jq -r .default_security_group.id)
  DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | jq -r .default_network_acl.id)
  export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh
  site Standby Warm 1
  { ns $NS; echo ---; localnet_cudn $UPLINK $NS $UPLINK_VLAN "$UPLINK_CIDR"; echo ---; l2_cudn $L2 $NS; echo ---; gateway_yaml; } | k apply -f - >/dev/null
  wait_for "$LIMIT" sh -c "oc --context '$CTX' get clusteruserdefinednetwork $UPLINK -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "uplink subnet never became available"; exit 1; }
  wait_for "$LIMIT" ready || { echo "gateway never Ready: $(jp '{.status.phase} {.status.message}')"; exit 1; }
  echo "gateway $GW Ready, siteHold $(jp '{.status.siteHold}'), floating IP $(fip_id)"
}

# timed <file> <check...>: run a wait and write how long it took.
timed() {
  local f=$1 start=$SECONDS; shift
  wait_for "$LIMIT" "$@" || return 1
  echo "$((SECONDS - start))" > "$WORK/$f"
}

# explain_stall <step>: a wait for Active ran out. Print what the operator and the cluster show, while the
# gateway still exists, so a rare miss can be explained (one run in four on DR, 2026-11-04, left no trace).
explain_stall() {
  echo "  $1 stalled: status $(jp '{.status.phase} {.status.siteHold} {.status.message}')"
  echo "  uplink VNI $(jp '{.status.uplinkVNIID}'), floating IP target '$(fip_target)', route present: $(has_route && echo yes || echo no)"
  k -n $NS get pod -o wide 2>&1 | sed 's/^/  pod: /'
  k -n $NS get events --sort-by=.lastTimestamp 2>&1 | tail -15 | sed 's/^/  event: /'
  k -n "$APP" logs deploy/rovs-vpc-cni-lite --since=20m 2>&1 | grep "$NS" | grep -v "already attached" | tail -15 | cut -c1-240 | sed 's/^/  operator: /'
  return 1
}

verify() {
  local addr before
  [ -n "$(fip_id)" ] || { echo "run up first"; exit 2; }
  echo "== (1) Warm standby"
  check "(1) the gateway is Ready with an uplink VNI" ready_with_vni
  check "(1) Warm hold: floating IP with no target, no route" wait_for 300 warm_held
  addr=$(fip_address); echo "  floating IP $addr"
  echo "== (2) Active"
  next Active Warm
  before=$FAILED
  check "(2) the floating IP is bound and the route exists" timed active1.time live
  [ "$FAILED" = "$before" ] || explain_stall "(2)"
  echo "  live after $(cat "$WORK/active1.time" 2>/dev/null) s"
  echo "== (3) Standby"
  next Standby Warm
  check "(3) unbound and the route is gone" wait_for 300 warm_held
  echo "== (4) PilotLight"
  next Standby PilotLight
  check "(4) no router pod" wait_for 600 pod_gone
  check "(4) no uplink VNI" wait_for 600 no_vni
  check "(4) phase Held, siteHold PilotLight" wait_for 120 pilot_held
  check "(4) the floating IP is still held, unbound" unbound
  check "(4) same floating IP address" same_address "$addr"
  echo "== (5) Active from PilotLight"
  next Active PilotLight
  before=$FAILED
  check "(5) the gateway is Ready, bound, with the route" timed active2.time ready_live
  [ "$FAILED" = "$before" ] || explain_stall "(5)"
  check "(5) same floating IP address" same_address "$addr"
  echo "  live after $(cat "$WORK/active2.time" 2>/dev/null) s"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  k -n $NS delete vng $GW --ignore-not-found --wait=true --timeout=900s >/dev/null
  k delete clusteruserdefinednetwork $UPLINK $L2 --ignore-not-found --wait=true --timeout=600s >/dev/null
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s >/dev/null
  k delete vpcsite $OBJ --ignore-not-found >/dev/null
  check "no route to $NET is left" no_route
  local what left=""
  for what in floating-ips subnets virtual-network-interfaces; do
    left+=$(ibmcloud is "$what" --output json | jq -r --arg w "$what" '.[] | select(.name | contains("ms-gw-e2e")) | "\($w) \(.name) \(.id)\n"')
  done
  check "nothing named ms-gw-e2e is left in the VPC" test -z "$left"
  [ -z "$left" ] || printf '%s' "$left"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a range outside the test range, any VPCSite this script did not
# make (a real site's object would be overwritten), and any other gateway (the
# test site would hold it back).
guard() {
  case "$NET" in
    10.254.*) ;;
    *) echo "NET $NET is outside the test range 10.254.0.0/16"; exit 2 ;;
  esac
  local other
  other=$(k get vpcsite -o name 2>/dev/null | grep -v "/$OBJ\$")
  [ -z "$other" ] || { echo "$CTX has a VPCSite this script did not make: $other"; exit 2; }
  # The VPCSite holds every gateway on the cluster, not only this one.
  other=$(k get vng -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' 2>/dev/null | grep -v "^$NS/$GW\$")
  [ -z "$other" ] || { echo "$CTX has other gateways; the site would hold them too: $other"; exit 2; }
}

case "${1:-}" in up|check|down) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  *) echo "usage: $0 up|check|down"; exit 2 ;;
esac
