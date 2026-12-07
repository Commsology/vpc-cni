#!/bin/bash
# Scenarios T14c (combined), T14d and T14f: one run from a dead prod gateway to a
# started VM reachable by name, then back, then a site activated from PilotLight
# (spec 2026-10-19-multi-site-prod-dr-design.md, tests T14c, T14d, T14f).
#
#   PROD_ENV=<file> DR_ENV=<file> CIS_CRN=<crn> CIS_ZONE=<domain id> RECORD=<fqdn> \
#   test/e2e/rovs/multisite-full.sh [up|check|down|all]
#
# Same settings as multisite-dns.sh: each env file exports CTX, VPC_ID, PGW_ID, TGW_ID,
# TGW_CONN and, if needed, KUBECONFIG and IBMCLOUD_HOME; each operator has Writer on the CIS
# instance, which carries both cluster tags; RECORD already exists in the zone as an A record.
# The fedora DataSource must exist on the DR cluster.
#
# up:    per site: namespace ms-full-e2e, an uplink LocalNet network, a Layer2 network, a
#        gateway with a floating IP; VPCSite ms-full-e2e (prod Active, dr Standby, epoch 1)
#        with the link and a dns block; wait until the record holds prod's floating IP.
# check: A (T14c combined) prod's gateway is deleted (dead); the record still holds the dead
#          address; dr is made Active (epoch 2); the record, filters and route move to dr; a
#          VM is started by hand on dr and must reach the internet through dr's gateway and
#          resolve RECORD to dr's address. The time from the kill to that VM is printed.
#        B (T14d failback) prod's gateway is rebuilt; prod is made Active (epoch 3); the
#          record, filters and route return to prod; dr's floating IP is held and unbound,
#          dr has no route. (A Warm site keeps its pod and VNI by design.)
#        C (T14f PilotLight) dr goes to Standby/PilotLight (epoch 4): no pod and no uplink
#          VNI. dr is made Active (epoch 5). The time to a live site (gateway Ready with
#          floating IP bound, route, record applied, VM egress through dr) is compared with
#          the 15 minute goal (GOAL seconds, default 900). The floating IP address is the same.
#        The lab site has one gateway, so C times one gateway; a site with more gateways
#        activates them in parallel, which this does not prove.
# down:  delete the gateways, networks, namespaces, VPCSites and the test filters; nothing
#        named ms-full-e2e may be left in either VPC; the record is still there and is reset
#        to 192.0.2.1.
# all:   up, check and down; down runs even when a step fails midway.
# vm:    print the definition of the VM started on dr and exit; changes nothing.
#
# BILLS: two floating IPs and a VM disk bill while they exist. Run `down` after.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}" "${DR_ENV:?file with the dr site settings}"
: "${CIS_CRN:?CIS instance CRN}" "${CIS_ZONE:?CIS domain id}" "${RECORD:?the DNS record name}"
NET=${NET:-10.254.60.0/24}
UPLINK_VLAN=${UPLINK_VLAN:-319}
PROD_UPLINK=${PROD_UPLINK:-10.250.3.240/28} # inside the prod VPC prefix 10.250.0.0/22
DR_UPLINK=${DR_UPLINK:-10.251.3.240/28}     # inside the DR VPC prefix 10.251.0.0/22
NS=ms-full-e2e
GW=gw
UPLINK=ms-full-e2e-uplink
L2=ms-full-e2e-l2
VMNAME=ms-full-e2e-vm
# OBJ is the VPCSite this script makes. It never touches another one.
OBJ=ms-full-e2e
PLACEHOLDER=192.0.2.1
LIMIT=${LIMIT:-900}
GOAL=${GOAL:-900}
CIS_ID=$(cut -d: -f8 <<<"$CIS_CRN")
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/multisite-full}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C ms-full -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")
SEG=${NET%.*}

site_var() { (. "$1"; eval "echo \"\${$2:-}\""); }
CTX_PROD=$(site_var "$PROD_ENV" CTX)
CTX_DR=$(site_var "$DR_ENV" CTX)
CONN_PROD=$(site_var "$PROD_ENV" TGW_CONN)
CONN_DR=$(site_var "$DR_ENV" TGW_CONN)
TGW_ID=$(site_var "$PROD_ENV" TGW_ID)
export KUBECONFIG=$( (. "$PROD_ENV"; echo "${KUBECONFIG:-}") ):$( (. "$DR_ENV"; echo "${KUBECONFIG:-}") )
IBMCLOUD_HOME=$(site_var "$PROD_ENV" IBMCLOUD_HOME)
[ -n "$IBMCLOUD_HOME" ] && export IBMCLOUD_HOME

kc() { local c=$1; shift; oc --context "$c" "$@"; }
ctx_of() { if [ "$1" = prod ]; then echo "$CTX_PROD"; else echo "$CTX_DR"; fi; }
env_of() { if [ "$1" = prod ]; then echo "$PROD_ENV"; else echo "$DR_ENV"; fi; }
conn_of() { if [ "$1" = prod ]; then echo "$CONN_PROD"; else echo "$CONN_DR"; fi; }
vpc_of() { site_var "$(env_of "$1")" VPC_ID; }

# site <prod|dr> <state> <epoch> [standbyMode]: apply that cluster's VPCSite.
site() {
  local own=$CONN_PROD peer=$CONN_DR mode=""
  [ "$1" = dr ] && own=$CONN_DR peer=$CONN_PROD
  [ -n "${4:-}" ] && mode="  standbyMode: $4"
  kc "$(ctx_of "$1")" apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: $OBJ}
spec:
  name: $1
  state: $2
  epoch: $3
$mode
  link:
    transitGatewayID: $TGW_ID
    connectionID: $own
    peerConnectionID: $peer
    sharedPrefixes: ["$NET"]
  dns:
    cisInstanceCRN: "$CIS_CRN"
    zoneID: $CIS_ZONE
    records:
      - {name: $RECORD, type: A, ttl: 60, gateway: {namespace: $NS, name: $GW}}
EOF
}
status() { kc "$(ctx_of "$1")" get vpcsite "$OBJ" -o jsonpath="$2" 2>/dev/null; }
settled() { [ "$(status "$1" '{.status.epoch}/{.status.phase}')" = "$2/Ready" ]; }
applied() { [ "$(status "$1" '{.status.publicAddresses[0].applied}')" = true ]; }
gwp() { kc "$(ctx_of "$1")" -n $NS get vng $GW -o jsonpath="$2" 2>/dev/null; }
fip() { gwp "$1" '{.status.floatingIP}'; }
gw_ready() { [ "$(gwp "$1" '{.status.phase}')" = Ready ]; }
has_fip() { [ -n "$(fip "$1")" ]; }
gw_up() { gw_ready "$1" && has_fip "$1"; }

record_json() {
  ibmcloud cis dns-records "$CIS_ZONE" -i "$CIS_ID" --output json 2>/dev/null |
    jq -c --arg n "$RECORD" '[.[] | select(.name == $n)]'
}
record_is() { [ "$(record_json | jq -r '.[0].content // ""')" = "$1" ]; }
record_points_at() { record_is "$(fip "$1")" && [ -n "$(fip "$1")" ]; }
record_exists() { [ "$(record_json | jq length)" = 1 ]; }
set_record() {
  local id; id=$(record_json | jq -r '.[0].id')
  ibmcloud cis dns-record-update "$CIS_ZONE" "$id" -i "$CIS_ID" --type A --name "$RECORD" --content "$1" --ttl 60 >/dev/null
}
resolvers_see() {
  local r
  for r in 8.8.8.8 1.1.1.1; do
    [ "$(dig +short A "$RECORD" @"$r" | tail -1)" = "$1" ] || return 1
  done
}

# Filters and routes. A site Active has no deny on its own connection and a deny on the peer's.
denies() {
  ibmcloud tg prefix-filters "$TGW_ID" "$(conn_of "$1")" --output json 2>/dev/null |
    jq -e --arg n "$NET" '[(if type=="array" then . else .prefix_filters end)[] | select(.prefix==$n and .action=="deny")] | length > 0' >/dev/null
}
not_denies() { ! denies "$1"; }
vpc_route() { # the default routing table of that site's VPC holds a route to NET
  local vpc table
  vpc=$(vpc_of "$1")
  table=$(ibmcloud is vpc-routing-tables "$vpc" --output json | jq -r '.[] | select(.is_default) | .id')
  ibmcloud is vpc-routing-table-routes "$vpc" "$table" --output json 2>/dev/null |
    jq -e --arg n "$NET" '[.[] | select(.destination == $n)] | length > 0' >/dev/null
}
no_vpc_route() { ! vpc_route "$1"; }
fip_target() { ibmcloud is floating-ip "$(gwp "$1" '{.status.floatingIPID}')" --output json 2>/dev/null | jq -r '.target.id // ""'; }
fip_bound() { [ -n "$(gwp "$1" '{.status.uplinkVNIID}')" ] && [ "$(fip_target "$1")" = "$(gwp "$1" '{.status.uplinkVNIID}')" ]; }
fip_unbound() { [ -n "$(gwp "$1" '{.status.floatingIPID}')" ] && [ -z "$(fip_target "$1")" ]; }
live() { gw_ready "$1" && [ -z "$(gwp "$1" '{.status.siteHold}')" ] && fip_bound "$1" && vpc_route "$1"; }
no_pod() { [ -z "$(kc "$(ctx_of "$1")" -n $NS get pod -o name 2>/dev/null | grep -E '/vng(b)?-')" ]; }
no_vni() { [ -z "$(gwp "$1" '{.status.uplinkVNIID}')" ]; }
pilot_held() { [ "$(gwp "$1" '{.status.phase}/{.status.siteHold}')" = Held/PilotLight ]; }

moved() { settled "$1" "$2" && applied "$1" && record_points_at "$1"; }
# swap <to> <epoch>: set both sites at the same second; wait until the record points at
# the new Active site's address and that site says it is applied.
swap() {
  local to=$1 epoch=$2 other
  if [ "$to" = dr ]; then site prod Standby "$epoch" & other=$!; site dr Active "$epoch"
  else site dr Standby "$epoch" & other=$!; site prod Active "$epoch"; fi
  wait "$other"
  wait_for "$LIMIT" moved "$to" "$epoch"
}

# The VM on the DR cluster: static address on the gateway's Layer2 network. It writes the
# name RECORD resolves to into the serial log every minute (a literal block keeps quoting simple).
name_loop() {
  cat <<EOF
                  - |
                    nohup sh -c 'while true; do set -- \$(getent hosts $RECORD); echo "E2E \$(date -u +%H:%M:%S) name \${1:-none}" > /dev/ttyS0; sleep 60; done' >/dev/null 2>&1 &
EOF
}
dr_vm() {
  vm $VMNAME $NS "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"$SEG.10\", prefixLength: 24, gateway: \"$SEG.1\"}}" "$SEG.1 1.1.1.1" "" "$(name_loop)" yes
}
# guest <pattern> <since>: the DR VM's serial log has a matching line after that time.
guest() { ( CTX=$CTX_DR; has_probe $NS $VMNAME "$1" "$2" ); }
vm_reaches_dr() { guest "egress ip=$1" "$2" && guest "name $1" "$2"; }

network() {
  local vpc uplink
  vpc=$(vpc_of "$1")
  uplink=$PROD_UPLINK; [ "$1" = dr ] && uplink=$DR_UPLINK
  DEFAULT_SG=$(ibmcloud is vpc "$vpc" --output json | jq -r .default_security_group.id)
  DEFAULT_ACL=$(ibmcloud is vpc "$vpc" --output json | jq -r .default_network_acl.id)
  PGW_ID=$(site_var "$(env_of "$1")" PGW_ID)
  export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh
  ns $NS; echo ---; localnet_cudn $UPLINK $NS "$UPLINK_VLAN" "$uplink"; echo ---; l2_cudn $L2 $NS; echo ---
  gateway_yaml
}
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
  nat:
    snat: [{source: "$NET", priority: 100}]
  networks:
    - {name: $L2, kind: ClusterUserDefinedNetwork, address: $SEG.1/24}
EOF
}

free() {
  local vpc uplink clash
  vpc=$(vpc_of "$1")
  uplink=$PROD_UPLINK; [ "$1" = dr ] && uplink=$DR_UPLINK
  clash=$(ibmcloud is subnets --vpc "$vpc" --all-resource-groups --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$uplink');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$1: $uplink overlaps existing subnet: $clash"; return 1; }
  ! kc "$(ctx_of "$1")" get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$UPLINK_VLAN\"" || { echo "$1: VLAN $UPLINK_VLAN is in use"; return 1; }
}

up() {
  record_exists || { echo "$RECORD is not in zone $CIS_ZONE; create it once by hand"; exit 2; }
  free prod && free dr || exit 2
  site prod Active 1
  site dr Standby 1
  network prod | kc "$CTX_PROD" apply -f - >/dev/null
  network dr | kc "$CTX_DR" apply -f - >/dev/null
  check "prod gateway Ready with a floating IP" wait_for "$LIMIT" gw_up prod
  check "dr gateway Ready with a floating IP" wait_for "$LIMIT" gw_up dr
  check "prod is Ready at epoch 1" wait_for "$LIMIT" settled prod 1
  check "dr is Ready at epoch 1" wait_for "$LIMIT" settled dr 1
  echo "prod floating IP $(fip prod), dr floating IP $(fip dr)"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

gone() { [ -z "$(gwp "$1" '{.metadata.name}')" ]; }
secs_since() { echo $((SECONDS - $1)); }

part_a() {
  local p=$1 d=$2 t_kill t_act t_vm t0
  echo "== A (T14c combined): dead prod gateway, dr Active, a VM started by hand"
  check "(A1) the record holds prod's address" wait_for 300 record_points_at prod
  t_kill=$SECONDS
  kc "$CTX_PROD" -n $NS delete vng $GW --wait=true --timeout=900s >/dev/null
  check "(A2) prod's gateway is gone" gone prod
  check "(A2) the record still holds the dead prod address" record_is "$p"
  t_act=$SECONDS
  check "(A3) dr Active (epoch 2): record moves to dr's address, applied" swap dr 2
  echo "  record moved $(secs_since "$t_act") s after dr was made Active"
  check "(A3) dr's gateway is Ready, floating IP bound, route in the dr VPC" wait_for "$LIMIT" live dr
  echo "  dr live $(secs_since "$t_act") s after dr was made Active"
  check "(A3) dr connection does not deny $NET" not_denies dr
  check "(A3) prod connection denies $NET" denies prod
  check "(A3) public resolvers see dr's address" wait_for 300 resolvers_see "$d"
  t0=$(now_utc); t_vm=$SECONDS
  dr_vm | kc "$CTX_DR" apply -f - >/dev/null || { echo "could not start the VM"; return 1; }
  check "(A4) the VM on dr reaches the internet through dr and resolves $RECORD to dr's address" wait_for 1200 vm_reaches_dr "$d" "$t0"
  echo "  VM reachable $(secs_since "$t_vm") s after it was started, $(secs_since "$t_kill") s after the kill"
}

part_b() {
  local d=$1 p2 t
  echo "== B (T14d): prod repaired, failback"
  network prod | kc "$CTX_PROD" apply -f - >/dev/null
  check "(B0) prod's gateway is rebuilt, Ready with a floating IP" wait_for "$LIMIT" gw_up prod
  p2=$(fip prod)
  echo "  prod's new floating IP $p2 (the old one went with the dead gateway)"
  t=$SECONDS
  check "(B1) prod Active (epoch 3): the record holds prod's new address, applied" swap prod 3
  echo "  record moved $(secs_since "$t") s after the failback"
  check "(B2) prod live: gateway Ready, floating IP bound, route in the prod VPC" wait_for "$LIMIT" live prod
  check "(B3) prod connection does not deny $NET" not_denies prod
  check "(B3) dr connection denies $NET" denies dr
  check "(B4) the dr VPC has no route to $NET" wait_for 300 no_vpc_route dr
  check "(B4) dr's floating IP is held and unbound" wait_for 300 fip_unbound dr
  check "(B4) dr kept its address $d" [ "$(fip dr)" = "$d" ]
  check "(B5) public resolvers see prod's address" wait_for 300 resolvers_see "$p2"
}

part_c() {
  local d=$1 t_act t0
  echo "== C (T14f): dr from PilotLight to Active"
  site dr Standby 4 PilotLight
  check "(C1) dr: no router pod" wait_for 600 no_pod dr
  check "(C1) dr: no uplink VNI" wait_for 600 no_vni dr
  check "(C1) dr: phase Held, siteHold PilotLight" wait_for 120 pilot_held dr
  check "(C1) dr: floating IP unbound" fip_unbound dr
  check "(C1) dr: same address $d" [ "$(fip dr)" = "$d" ]
  t0=$(now_utc); t_act=$SECONDS
  check "(C2) dr Active (epoch 5): the record holds dr's address, applied" swap dr 5
  echo "  record moved $(secs_since "$t_act") s after activation"
  check "(C2) dr is live: gateway Ready, floating IP bound, route" wait_for "$LIMIT" live dr
  echo "  gateway live $(secs_since "$t_act") s after activation"
  check "(C2) the VM on dr reaches the internet through dr again and resolves $RECORD to dr's address" wait_for "$LIMIT" vm_reaches_dr "$d" "$t0"
  echo "  full site live $(secs_since "$t_act") s after activation (goal $GOAL s)"
  check "(C3) the site was fully live within the goal" [ "$(secs_since "$t_act")" -lt "$GOAL" ]
  check "(C3) dr kept its address $d" [ "$(fip dr)" = "$d" ]
}

verify() {
  [ -n "$(fip prod)" ] || { echo "run up first"; exit 2; }
  local p d
  p=$(fip prod) d=$(fip dr)
  echo "prod $p, dr $d"
  part_a "$p" "$d"
  part_b "$d"
  part_c "$d"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

leftovers() {
  local what vpc
  for vpc in "$(vpc_of prod)" "$(vpc_of dr)"; do
    for what in floating-ips subnets virtual-network-interfaces; do
      ibmcloud is "$what" --all-resource-groups --output json 2>/dev/null |
        jq -r --arg w "$what" --arg v "$vpc" '.[] | select(.name | contains("ms-full-e2e")) | select((.vpc.id // $v) == $v) | "\($w) \(.name) \(.id)"'
    done
  done | sort -u
}

down() {
  local c f left
  for c in "$CTX_PROD" "$CTX_DR"; do
    kc "$c" -n $NS delete vng $GW --ignore-not-found --wait=true --timeout=900s >/dev/null
    kc "$c" delete clusteruserdefinednetwork $UPLINK $L2 --ignore-not-found --wait=true --timeout=600s >/dev/null
    kc "$c" delete ns $NS --ignore-not-found --wait=true --timeout=300s >/dev/null
    kc "$c" delete vpcsite $OBJ --ignore-not-found >/dev/null
  done
  for c in "$CONN_PROD" "$CONN_DR"; do
    for f in $(ibmcloud tg prefix-filters "$TGW_ID" "$c" --output json 2>/dev/null |
      jq -r --arg n "$NET" '(if type=="array" then . else .prefix_filters end)[] | select(.prefix==$n) | .id'); do
      ibmcloud tg prefix-filter-delete "$TGW_ID" "$c" "$f" -f >/dev/null || echo "filter $f on $c not deleted"
    done
  done
  left=$(leftovers)
  check "nothing named ms-full-e2e is left in either VPC" test -z "$left"
  [ -z "$left" ] || printf '%s\n' "$left"
  check "the record is still there" record_exists
  set_record "$PLACEHOLDER" && check "the record is reset to $PLACEHOLDER" record_is "$PLACEHOLDER"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a range outside the test range, any VPCSite this script did not make (a
# real site's object would be overwritten), and any other gateway (the test site would
# hold it back).
guard() {
  case "$NET" in
    10.254.*) ;;
    *) echo "NET $NET is outside the test range 10.254.0.0/16"; exit 2 ;;
  esac
  local c other
  for c in "$CTX_PROD" "$CTX_DR"; do
    other=$(kc "$c" get vpcsite -o name 2>/dev/null | grep -v "/$OBJ\$")
    [ -z "$other" ] || { echo "$c has a VPCSite this script did not make: $other"; exit 2; }
    other=$(kc "$c" get vng -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' 2>/dev/null | grep -v "^$NS/$GW\$")
    [ -z "$other" ] || { echo "$c has other gateways; the site would hold them too: $other"; exit 2; }
  done
}

case "${1:-}" in up|check|down|all) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all) trap down EXIT; up && verify ;;
  gateway) gateway_yaml ;; # print the gateway definition
  vm) dr_vm ;; # print the definition of the VM started on dr (it fails when the cloud-init data is too big)
  *) echo "usage: $0 up|check|down|all|vm|gateway"; exit 2 ;;
esac
