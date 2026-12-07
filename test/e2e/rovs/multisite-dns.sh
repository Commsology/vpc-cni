#!/bin/bash
# Scenario T14i: the public name moves with the Active site. Two clusters, one
# VPCSite each (with the link and a dns block), one gateway each with a floating
# IP; the DNS record RECORD in CIS points at the Active site's floating IP (spec
# 2026-10-19-multi-site-prod-dr-design.md, plan 2026-10-27-multi-site-3).
#
#   PROD_ENV=<file> DR_ENV=<file> CIS_CRN=<crn> CIS_ZONE=<domain id> \
#   RECORD=<fqdn> test/e2e/rovs/multisite-dns.sh [up|check|down|all]
#
# Each env file exports CTX, VPC_ID, PGW_ID, TGW_ID, TGW_CONN and, if needed,
# KUBECONFIG and IBMCLOUD_HOME. Each cluster's operator runs with site.name prod
# or dr and has Writer on the CIS instance, which carries both cluster tags
# (prerequisites §2e). RECORD exists in the zone already (an A record).
#
# up:    per site: namespace ms-dns-e2e, an uplink LocalNet network, a Layer2
#        network, a gateway with a floating IP; VPCSite prod Active and dr
#        Standby (epoch 1); wait until the record holds prod's floating IP.
# check: (1) the record holds prod's address, applied on prod;
#        (2) swap to dr: the record holds dr's address, applied on dr; time it;
#        (3) public resolvers see dr's address;
#        (4) swap back: the record holds prod's address;
#        (5) a hand edit while prod is Active is set back, with a
#            PublicNameOverwritten event.
# down:  delete the gateways, networks, namespaces, VPCSites and the test
#        filters; nothing named ms-dns-e2e may be left in either VPC; the record
#        is still there (the operator never deletes one), and is reset to
#        192.0.2.1.
# all:   up, check and down; down runs even when a step fails midway.
#
# BILLS: two floating IPs bill by the hour while they exist. Run `down` after.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}" "${DR_ENV:?file with the dr site settings}"
: "${CIS_CRN:?CIS instance CRN}" "${CIS_ZONE:?CIS domain id}" "${RECORD:?the DNS record name}"
NET=${NET:-10.254.40.0/24}
UPLINK_VLAN=${UPLINK_VLAN:-319}
PROD_UPLINK=${PROD_UPLINK:-10.250.3.240/28} # inside the prod VPC prefix 10.250.0.0/22
DR_UPLINK=${DR_UPLINK:-10.251.3.240/28}     # inside the DR VPC prefix 10.251.0.0/22
NS=ms-dns-e2e
GW=gw
UPLINK=ms-dns-e2e-uplink
L2=ms-dns-e2e-l2
# OBJ is the VPCSite this script makes. It never touches another one.
OBJ=ms-dns-e2e
PLACEHOLDER=192.0.2.1
LIMIT=${LIMIT:-900}
CIS_ID=$(cut -d: -f8 <<<"$CIS_CRN")
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/multisite-dns}
mkdir -p "$WORK" && chmod 700 "$WORK"
SEG=${NET%.*}

site_var() { (. "$1"; eval "echo \"\$$2\""); }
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

# site <prod|dr> <state> <epoch>: apply that cluster's VPCSite.
site() {
  local own=$CONN_PROD peer=$CONN_DR
  [ "$1" = dr ] && own=$CONN_DR peer=$CONN_PROD
  kc "$(ctx_of "$1")" apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: $OBJ}
spec:
  name: $1
  state: $2
  epoch: $3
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
fip() { kc "$(ctx_of "$1")" -n $NS get vng $GW -o jsonpath='{.status.floatingIP}' 2>/dev/null; }
gw_ready() { [ "$(kc "$(ctx_of "$1")" -n $NS get vng $GW -o jsonpath='{.status.phase}' 2>/dev/null)" = Ready ]; }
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
# resolvers_see <address>: two public resolvers answer with that address.
resolvers_see() {
  local r
  for r in 8.8.8.8 1.1.1.1; do
    [ "$(dig +short A "$RECORD" @"$r" | tail -1)" = "$1" ] || return 1
  done
}
overwritten_event() {
  kc "$CTX_PROD" get events -A --field-selector "involvedObject.name=$OBJ,reason=PublicNameOverwritten" -o name 2>/dev/null | grep -q .
}

# swap <to> <epoch>: set both sites at the same second; time until the record
# points at the new Active site's address and that site says it is applied.
swap() {
  local to=$1 epoch=$2 other start
  start=$SECONDS
  if [ "$to" = dr ]; then site prod Standby "$epoch" & other=$!; site dr Active "$epoch"
  else site dr Standby "$epoch" & other=$!; site prod Active "$epoch"; fi
  wait "$other"
  wait_for "$LIMIT" moved "$to" "$epoch" || return 1
  echo "record moved to $to after $((SECONDS - start)) s" > "$WORK/to-$to.time"
}
moved() { settled "$1" "$2" && applied "$1" && record_points_at "$1"; }

# network <prod|dr>: the namespace, both networks and the gateway, as YAML.
network() {
  local vpc uplink
  vpc=$(site_var "$( [ "$1" = prod ] && echo "$PROD_ENV" || echo "$DR_ENV")" VPC_ID)
  uplink=$PROD_UPLINK; [ "$1" = dr ] && uplink=$DR_UPLINK
  DEFAULT_SG=$(ibmcloud is vpc "$vpc" --output json | jq -r .default_security_group.id)
  DEFAULT_ACL=$(ibmcloud is vpc "$vpc" --output json | jq -r .default_network_acl.id)
  PGW_ID=$(site_var "$( [ "$1" = prod ] && echo "$PROD_ENV" || echo "$DR_ENV")" PGW_ID)
  export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh
  ns $NS; echo ---; localnet_cudn $UPLINK $NS "$UPLINK_VLAN" "$uplink"; echo ---; l2_cudn $L2 $NS; echo ---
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

# free <prod|dr>: the uplink range overlaps no subnet and the VLAN is unused.
free() {
  local vpc uplink clash
  vpc=$(site_var "$( [ "$1" = prod ] && echo "$PROD_ENV" || echo "$DR_ENV")" VPC_ID)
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

dr_not_applied() { ! applied dr; }

verify() {
  [ -n "$(fip prod)" ] || { echo "run up first"; exit 2; }
  local p d
  p=$(fip prod) d=$(fip dr)
  echo "prod $p, dr $d"
  check "(1) the record holds prod's address" wait_for 300 record_points_at prod
  check "(1) prod says the record is applied" applied prod
  check "(1) dr, Standby, lists its address but has not applied it" dr_not_applied
  check "(2) swap to dr: the record holds dr's address, applied" swap dr 2
  cat "$WORK/to-dr.time" 2>/dev/null
  check "(3) public resolvers see dr's address" wait_for 300 resolvers_see "$d"
  check "(4) swap back: the record holds prod's address, applied" swap prod 3
  cat "$WORK/to-prod.time" 2>/dev/null
  set_record "$PLACEHOLDER"
  check "(5) a hand edit is set back to prod's address" wait_for 420 record_is "$p"
  check "(5) a PublicNameOverwritten event on prod" wait_for 60 overwritten_event
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

leftovers() {
  local what vpc
  for vpc in "$(site_var "$PROD_ENV" VPC_ID)" "$(site_var "$DR_ENV" VPC_ID)"; do
    for what in floating-ips subnets virtual-network-interfaces; do
      ibmcloud is "$what" --all-resource-groups --output json 2>/dev/null |
        jq -r --arg w "$what" --arg v "$vpc" '.[] | select(.name | contains("ms-dns-e2e")) | select((.vpc.id // $v) == $v) | "\($w) \(.name) \(.id)"'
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
  check "nothing named ms-dns-e2e is left in either VPC" test -z "$left"
  [ -z "$left" ] || printf '%s\n' "$left"
  check "the record is still there" record_exists
  set_record "$PLACEHOLDER" && check "the record is reset to $PLACEHOLDER" record_is "$PLACEHOLDER"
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
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
