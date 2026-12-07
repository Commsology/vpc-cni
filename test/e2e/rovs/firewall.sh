#!/bin/bash
# Scenario T17: the distributed firewall, live (spec 2026-10-19-distributed-firewall-design.md).
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/firewall.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-t17. One LocalNet (NET.0/26, VLAN) holds
# three VMs: srv (tier=db, static address NET.20, serves 443 and 8443), web
# (tier=web) and other (tier=other); web and other probe srv. Groups web, db and
# quarantine; policies: web may reach db on TCP 443 (enforce PerimeterToo), and
# a Default deny on db and on the clients, which may only start traffic. Every
# VM on the network must be restricted inbound, or the shared security group
# opens. srv waits for that group before its VNI is made. Not tested here: network
# ACLs, an outside VPC host. The 200-VM scale test is firewall-scale.sh.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.3}
VLAN=${VLAN:-322}
NS=nrt-e2e-t17
CUDN=nrt-e2e-t17-vlan$VLAN
SRV=$NET.20
G=nrt-e2e-t17
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nrt-e2e -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
SG_PREFIX="rovs-$(echo "$CLUSTER_ID" | tr 'A-Z' 'a-z')-fwsg-"

NET_REF="    - {name: vpcnet, cudnRef: $CUDN}"
SRV_REF="    - {name: vpcnet, cudnRef: $CUDN, ipConfig: {mode: static, address: \"$SRV\"}}"
PROBES="http://$SRV:443/ http://$SRV:8443/"

on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
# labelled <key=value>: put a label on the VPCVirtualMachine that vm() prints.
labelled() { awk -v kv="$1" '{print} /^  namespace: / && !done {split(kv,a,"="); print "  labels: {" a[1] ": " a[2] "}"; done=1}'; }
ip_of() { k -n $NS get vvm "$1" -o jsonpath='{.status.networks[0].ip}'; }
has_ip() { [ -n "$(ip_of "$1")" ]; }

groups_and_policies() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: $G-web}
spec: {selector: {matchLabels: {tier: web}}, namespaces: [$NS]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: $G-db}
spec: {selector: {matchLabels: {tier: db}}, namespaces: [$NS]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: $G-quarantine}
spec: {selector: {matchLabels: {quarantine: "yes"}}, namespaces: [$NS]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-web-to-db}
spec:
  category: Application
  sequence: 1
  appliedTo: [$G-db]
  rules:
  - {name: web-https, action: allow, direction: in, peers: [{group: $G-web}], services: [{protocol: TCP, port: 443}], enforce: PerimeterToo}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: $G-clients}
spec: {selector: {matchExpressions: [{key: tier, operator: In, values: [web, other]}]}, namespaces: [$NS]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-clients-out}
spec:
  category: Application
  sequence: 3
  appliedTo: [$G-clients]
  rules:
  - {name: out-any, action: allow, direction: out, peers: [{any: true}]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-db-default}
spec: {category: Default, sequence: 0, appliedTo: [$G-db, $G-clients], defaultAction: deny, acknowledge: true}
EOF
}

quarantine_policy() {
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-quarantine}
spec:
  category: Emergency
  sequence: 0
  appliedTo: [$G-db]
  rules:
  - {name: block-quarantined, action: deny, direction: in, peers: [{group: $G-quarantine}]}
EOF
}

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  k get crd firewallpolicies.vpc.rovs.ibm.com >/dev/null 2>&1 || { echo "FirewallPolicy CRD missing: deploy the firewall build"; exit 2; }
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$NET.0/26');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  # A rerun of up over its own network skips the check.
  k get clusteruserdefinednetwork $CUDN >/dev/null 2>&1 || [ -z "$clash" ] || { echo "$NET.0/26 overlaps existing subnet: $clash"; exit 2; }
  { ns $NS; echo ---; localnet_cudn $CUDN $NS $VLAN "$NET.0/26"; echo ---; groups_and_policies; } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  # web first: the security group needs a peer address before it has an inbound rule.
  vm web $NS "$NET_REF" "$SRV" "$PROBES" | labelled tier=web | on_node "${nodes[0]}" | k apply -f - >/dev/null
  wait_for 1200 sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get vvm web -o jsonpath='{.status.networks[0].ip}')\" ]" || { echo "web has no IP"; exit 1; }
  echo "web=$(ip_of web)"
  # srv waits until the firewall's group exists and covers it, then carries it.
  srv_vm "${nodes[0]}"
  wait_for 900 sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface srv-vpcnet -o name 2>/dev/null)\" ]" || { echo "srv never got a VNI: $(k -n $NS get vvm srv -o jsonpath='{.status.conditions[0].message}')"; exit 1; }
  vm other $NS "$NET_REF" "$SRV" "$PROBES" | labelled tier=other | on_node "${nodes[1]}" | k apply -f - >/dev/null
  echo "srv=$SRV, web on ${nodes[0]}, srv on ${nodes[0]}, other on ${nodes[1]}"
}

srv_vm() { vm srv $NS "$SRV_REF" "1.1.1.1" "" "$(serve_ports 443 8443)" | labelled tier=db | on_node "$1" | k apply -f - >/dev/null; }

# sg_json: the firewall security group of the test network, with its rules.
sg_json() {
  local id
  id=$(ibmcloud is security-groups --vpc "$VPC_ID" --output json | python3 -c "
import json,sys
for g in json.load(sys.stdin):
    if g['name'].startswith('$SG_PREFIX') and 'nrt-e2e-t17' in g['name']: print(g['id'])" | head -1)
  [ -n "$id" ] && ibmcloud is security-group "$id" --output json
}
sg_rules() { sg_json | python3 -c "
import json,sys
g=json.load(sys.stdin)
for r in sorted(g['rules'], key=lambda r:(r['direction'],r.get('remote',{}).get('cidr_block',''),r.get('port_min',0))):
    print(r['direction'], r['protocol'], r.get('remote',{}).get('cidr_block','-'), r.get('port_min','-'), r.get('port_max','-'), r['id'])"; }
# sg_has <ip>: an inbound TCP 443 rule of the group covers the address. The
# operator merges neighbouring addresses, so .4 and .5 become one /31.
sg_has() { sg_rules | python3 -c "
import sys,ipaddress as i
a=i.ip_address('$1')
sys.exit(0 if any(f[0]=='inbound' and f[1]=='tcp' and f[3]=='443' and a in i.ip_network(f[2]) for f in (l.split() for l in sys.stdin)) else 1)"; }
sg_lacks() { ! sg_has "$1"; }
sg_open() { sg_rules | grep -Eq "^inbound (all|any|icmp_tcp_udp) 0.0.0.0/0 "; }
sg_out_open() { sg_rules | grep -Eq "^outbound (all|any|icmp_tcp_udp) 0.0.0.0/0 "; }
sg_gone() { [ -z "$(sg_json 2>/dev/null)" ]; }

# vni_has_sg <vm>: the VPC VNI of the VM carries the firewall security group.
vni_has_sg() {
  local id; id=$(k -n $NS get virtualnetworkinterface "$1-vpcnet" -o jsonpath='{.status.vniID}')
  [ -n "$id" ] && ibmcloud is virtual-network-interface "$id" --output json | python3 -c "
import json,sys; sys.exit(0 if any(g['name'].startswith('$SG_PREFIX') for g in json.load(sys.stdin)['security_groups']) else 1)"
}

vni_lacks_sg() { ! vni_has_sg "$1"; }

# rule_state <policy> <rule> <layer>: the state the operator reports.
rule_state() {
  k get fwp "$1" -o json | python3 -c "
import json,sys
for r in json.load(sys.stdin).get('status',{}).get('rules',[]):
    if r['name']=='$2':
        for l in r.get('layers',[]):
            if l['layer']=='$3': print(l['state'], l.get('reason',''))"
}
state_is() { rule_state "$1" "$2" "$3" | grep -q "^$4"; }
pending_on_web_only() { rule_state $G-web-to-db web-https "VPC SG" | grep -q "^Pending .*: $NS/web do not"; }
member() { k get wlg "$1" -o jsonpath='{range .status.members[*]}{.vm}={.ip}{"\n"}{end}' | grep -q "^$2=[0-9]"; }
not_member() { ! member "$@"; }
mnp_names() { k -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o name; }
mnp_versions() { k -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.resourceVersion}{"\n"}{end}'; }

settled() { wait_for 400 has_probe $NS "$1" "$2" "$3"; }
allowed() { has_probe $NS "$1" "http http://$SRV:443/ 200" "$2"; }
blocked() { has_probe $NS "$1" "http http://$SRV:443/ 000" "$2"; }

run_checks() {
  k -n $NS get vvm srv >/dev/null 2>&1 || { echo "run up first"; exit 2; }
  wait_for 1200 has_ip srv || { echo "srv has no IP"; exit 1; }
  wait_for 1200 has_ip other || { echo "other has no IP"; exit 1; }
  WEB=$(ip_of web); OTHER=$(ip_of other)
  echo "srv=$(ip_of srv) web=$WEB other=$OTHER"
  for v in web other; do wait_for 1500 has_probe $NS $v "http http://$SRV:8443/" || { echo "$v never reported"; exit 1; }; done
  wait_for 600 has_probe $NS srv "egress " || { echo "srv never reported"; exit 1; }

  echo "== Platform"
  check "MultiNetworkPolicy keeps endPort" sh -c "oc --context '$CTX' explain multi-networkpolicy.spec.ingress.ports.endPort >/dev/null"

  echo "== Groups and status"
  check "web group lists web with an address"  member $G-web web
  check "db group lists srv with an address"   member $G-db srv
  check "web-https is Enforced in OVN"          state_is $G-web-to-db web-https OVN Enforced
  # web was made before the group existed, so the shared group is Pending on
  # web alone; srv carries it.
  check "web-https at VPC SG is Pending on web only" pending_on_web_only
  check "generated rules exist"                 sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o name)\" ]"

  echo "== Traffic: web may reach srv on 443 only; other may not"
  local t0; t0=$(now_utc)
  settled web "http http://$SRV:8443/" "$t0"; settled other "http http://$SRV:8443/" "$t0"; settled srv "egress " "$t0"
  check "web -> srv:443 allowed"    allowed web "$t0"
  check "web -> srv:8443 blocked"   has_probe $NS web "http http://$SRV:8443/ 000" "$t0"
  check "web -> srv ping blocked"   has_probe $NS web "ping $SRV FAIL" "$t0"
  check "other -> srv:443 blocked"  blocked other "$t0"
  check "srv egress blocked by the default deny" has_probe $NS srv "egress FAIL" "$t0"

  echo "== Generated rules are stable"
  local v1; v1=$(mnp_versions)
  local s1; s1=$(sg_rules)
  sleep 150
  check "no generated rule rewritten over two passes" test "$v1" = "$(mnp_versions)"
  check "security group unchanged over two passes"    test "$s1" = "$(sg_rules)"

  echo "== VPC security group"
  check "group covers web on 443"           sg_has "$WEB"
  check "group has an open outbound rule"   sg_out_open
  check "srv's VNI carries the group"      vni_has_sg srv
  check "web's VNI does not (made before the group had a rule)" vni_lacks_sg web
  echo "security group rules:"; sg_rules | sed 's/^/  /'

  echo "== Tag change: other joins web"
  k -n $NS label vvm other tier=web --overwrite >/dev/null
  local tj=$SECONDS
  wait_for 120 member $G-web other; check "other enters the web group" member $G-web other
  echo "  joined after $((SECONDS - tj)) s (goal 10 s; polled every 10 s)"
  wait_for 180 sg_has "$OTHER"; check "group covers other" sg_has "$OTHER"
  t0=$(now_utc); settled other "http http://$SRV:443/" "$t0"
  check "other -> srv:443 now allowed" allowed other "$t0"

  echo "== Deny inside allow: quarantine web"
  quarantine_policy
  k -n $NS label vvm web quarantine=yes --overwrite >/dev/null
  wait_for 120 member $G-quarantine web
  t0=$(now_utc); settled web "http http://$SRV:443/" "$t0"; settled other "http http://$SRV:443/" "$t0"
  check "quarantined web -> srv:443 blocked" blocked web "$t0"
  check "other -> srv:443 still allowed"     allowed other "$t0"
  k -n $NS label vvm web quarantine- >/dev/null
  k delete fwp $G-quarantine --wait=true >/dev/null
  t0=$(now_utc); settled web "http http://$SRV:443/" "$t0"
  check "web -> srv:443 back after release"  allowed web "$t0"

  echo "== Tag removed: other leaves web"
  k -n $NS label vvm other tier=other --overwrite >/dev/null
  wait_for 120 not_member $G-web other; check "other leaves the web group" not_member $G-web other
  wait_for 180 sg_lacks "$OTHER"; check "group no longer covers other" sg_lacks "$OTHER"
  t0=$(now_utc); settled other "http http://$SRV:443/" "$t0"
  check "other -> srv:443 blocked again" blocked other "$t0"

  echo "== A generated rule that is deleted comes back"
  local one; one=$(mnp_names | head -1)
  k -n $NS delete "$one" >/dev/null
  wait_for 120 k -n $NS get "$one"; check "$one put back" k -n $NS get "$one"

  echo "== Floating VNI: a later group on a running VM is Pending"
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-to-web}
spec:
  category: Application
  sequence: 2
  appliedTo: [$G-web]
  rules:
  - {name: db-ssh, action: allow, direction: in, peers: [{group: $G-db}], services: [{protocol: TCP, port: 22}], enforce: PerimeterToo}
EOF
  wait_for 120 state_is $G-to-web db-ssh "VPC SG" Pending
  check "rule on running web is Pending at VPC SG" state_is $G-to-web db-ssh "VPC SG" Pending
  echo "  reason: $(rule_state $G-to-web db-ssh 'VPC SG')"
  k delete fwp $G-to-web --wait=true >/dev/null

  echo "== Rollback: suspend the policies"
  k patch fwp $G-db-default --type merge -p '{"spec":{"suspended":true}}' >/dev/null
  k patch fwp $G-web-to-db --type merge -p '{"spec":{"suspended":true}}' >/dev/null
  wait_for 120 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o name)\" ]"
  check "generated rules removed" sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o name)\" ]"
  wait_for 180 sg_open; check "group opened while srv still uses it" sg_open
  t0=$(now_utc); settled other "http http://$SRV:8443/" "$t0"; settled srv "egress " "$t0"
  check "other -> srv:8443 flows again" has_probe $NS other "http http://$SRV:8443/ 200" "$t0"
  check "srv egress flows again"        has_probe $NS srv "egress ip=" "$t0"

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k delete fwp $G-quarantine $G-to-web $G-web-to-db $G-db-default $G-clients-out --ignore-not-found --wait=true >/dev/null
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || echo "VNIs still present; not deleting the network"
  k -n $NS get virtualnetworkinterface -o name 2>/dev/null | grep -q . && exit 1
  k delete wlg $G-web $G-db $G-quarantine $G-clients --ignore-not-found --wait=true >/dev/null
  # The VPC refuses to delete a group while a VNI uses it; the operator retries.
  wait_for 600 sg_gone || echo "firewall security group still present"
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  echo "leftover VPC objects named nrt-e2e-t17:"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print(' VNI',v['name'],v['id']) for v in json.load(sys.stdin) if 'nrt-e2e-t17' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys;[print(' subnet',s['name'],s['id']) for s in json.load(sys.stdin) if 'nrt-e2e-t17' in s['name']]"
  ibmcloud is security-groups --vpc "$VPC_ID" --output json | python3 -c "import json,sys;[print(' SG',g['name'],g['id']) for g in json.load(sys.stdin) if g['name'].startswith('$SG_PREFIX')]"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
