#!/bin/bash
# Scenario T14a (traffic): the same LocalNet address at two sites, one active at a time
# through a Transit Gateway prefix filter (spec 2026-10-19-multi-site-prod-dr-design.md).
#
#   SITE=prod|dr CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… ZONE=… \
#     TGW_ID=… TGW_CONN=<this site's connection id> test/e2e/rovs/multisite-link.sh [up|check|down]
#
# Run it once per site. Each site gets: the address prefix NET (default 10.254.10.0/24) in
# its VPC, security group nrt-e2e-ms (tcp 8080 and ping from PROBE_FROM), a LocalNet
# CUDN on the first /26 of NET (VLAN, default 330), and one VM at the same static address
# (NET .10) that answers HTTP on 8080 with "site=<SITE>". An outside host on the Transit
# Gateway (PROBE_FROM) then shows which site the gateway sends traffic to.
#
# The prefix filters are not made here: the operator will own them, and on a shared
# gateway each change is run by hand. The order matters. Before "up" on the Standby
# site, its connection must already deny NET; "up" refuses to start otherwise, because
# both sites announcing NET splits traffic between them (seen live). Swap, break
# before make: deny NET on the old site's connection, wait about a minute, then
# remove the deny filter from the new Active site's connection.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${SITE:?prod or dr}" "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
: "${ZONE:?}" "${TGW_ID:?}" "${TGW_CONN:?}"
NET=${NET:-10.254.10.0/24}
VLAN=${VLAN:-330}
PROBE_FROM=${PROBE_FROM:-10.253.0.0/24}
BASE=${NET%.*}
ADDR=$BASE.10
NS=nrt-e2e-ms
CUDN=nrt-e2e-ms-vlan$VLAN
VM=nrt-e2e-ms-vm
SG=nrt-e2e-ms
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nrt-e2e -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')

js() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
prefix_id() { ibmcloud is vpc-address-prefixes "$VPC_ID" --output json | js "' '.join(p['id'] for p in d if p['cidr']=='$NET')"; }
sg_id() { ibmcloud is security-groups --vpc "$VPC_ID" --resource-group-id "$RG_ID" --output json | js "' '.join(s['id'] for s in d if s['name']=='$SG')"; }
# denies_net: this site's connection has a deny filter for NET.
denies_net() {
  ibmcloud tg prefix-filters "$TGW_ID" "$TGW_CONN" --output json 2>/dev/null |
    js "any(f['prefix']=='$NET' and f['action']=='deny' for f in (d if isinstance(d,list) else d.get('prefix_filters',[])))" | grep -q True
}
serve_site() {
  echo "                  - [mkdir, -p, /srv/www]"
  echo "                  - [sh, -c, 'echo site=$SITE > /srv/www/index.html']"
  echo "                  - [sh, -c, 'nohup python3 -m http.server 8080 --directory /srv/www --bind 0.0.0.0 >/var/log/http.log 2>&1 &']"
}

up() {
  if [ "$SITE" = dr ] && ! denies_net; then
    echo "DR connection $TGW_CONN does not deny $NET: add the filter first"; exit 2
  fi
  [ -z "$(prefix_id)" ] && ibmcloud is vpc-address-prefix-create nrt-e2e-ms "$VPC_ID" "$ZONE" "$NET" >/dev/null
  if [ -z "$(sg_id)" ]; then
    local id; id=$(ibmcloud is security-group-create "$SG" "$VPC_ID" --resource-group-id "$RG_ID" --output json | js "d['id']")
    ibmcloud is security-group-rule-add "$id" inbound tcp --port-min 8080 --port-max 8080 --remote "$PROBE_FROM" >/dev/null
    ibmcloud is security-group-rule-add "$id" inbound icmp --remote "$PROBE_FROM" >/dev/null
    ibmcloud is security-group-rule-add "$id" outbound icmp_tcp_udp >/dev/null
  fi
  DEFAULT_SG=$(sg_id)
  { ns $NS; echo ---
    localnet_cudn "$CUDN" $NS "$VLAN" "$BASE.0/26"; echo ---
    vm $VM $NS "    - {name: vpcnet, cudnRef: $CUDN, ipConfig: {mode: static, address: \"$ADDR\"}, securityGroups: [\"$DEFAULT_SG\"]}" "1.1.1.1" "http://$ADDR:8080/" "$(serve_site)"
  } | k apply -f -
}

verify() {
  check "$SITE prefix $NET in VPC"   test -n "$(prefix_id)"
  check "$SITE VM has $ADDR"         wait_for 900 sh -c "[ \"\$(oc --context '$CTX' -n $NS get vvm $VM -o jsonpath='{.status.networks[0].ip}')\" = $ADDR ]"
  check "$SITE VM serves site=$SITE" wait_for 900 has_probe $NS $VM "http http://$ADDR:8080/ 200"
  check "$SITE VM internet"          has_probe $NS $VM 'ping 1.1.1.1 PASS'
  if [ "$SITE" = dr ]; then check "dr connection denies $NET" denies_net; fi
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  k delete ns $NS --ignore-not-found --wait=true >/dev/null
  k delete clusteruserdefinednetwork "$CUDN" --ignore-not-found --wait=true >/dev/null
  wait_for 600 sh -c "! ibmcloud is subnets --vpc '$VPC_ID' --resource-group-id '$RG_ID' --output json | grep -q '\"ipv4_cidr_block\": \"$BASE.0/26\"'" ||
    echo "subnet $BASE.0/26 still exists"
  for s in $(sg_id); do wait_for 300 ibmcloud is security-group-delete "$s" -f || echo "security group $s not deleted"; done
  for p in $(prefix_id); do ibmcloud is vpc-address-prefix-delete "$VPC_ID" "$p" -f >/dev/null || echo "prefix $p not deleted"; done
  echo "left: prefix '$(prefix_id)' security group '$(sg_id)'"
}

case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  *) echo "usage: $0 up|check|down"; exit 2 ;;
esac
