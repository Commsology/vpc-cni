#!/bin/bash
# Scenario T17b: the distributed firewall on a secondary Layer2 network, live.
#
#   CTX=<cluster>/<id>/admin VPC_ID=… test/e2e/rovs/firewall-l2.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-t17l2. One Layer2 network (NET.0/24,
# no IPAM, static addresses) holds three VMs: srv (tier=db, NET.20, serves 443
# and 8443) and web (tier=web, NET.10) on one node, other (tier=other, NET.30)
# on another; web and other probe srv. Policies: web may reach db on TCP 443
# (enforce PerimeterToo), and a Default deny on db. A Layer2 network has no VPC
# interface, so the VPC security group layer must never claim to enforce it.
#
# Policy order is cluster-wide. Both policies use sequence 1701, a slot no
# other e2e script uses; up refuses to run if another policy holds it, since a
# tie would put policies in conflict for every user of the cluster.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}"
NET=${NET:-10.96.7}
NS=nrt-e2e-t17l2
L2=nrt-e2e-t17l2-net
SRV=$NET.20
G=nrt-e2e-t17l2
SEQ=1701
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nrt-e2e -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
SG_MATCH="fwsg-$L2"

l2_ref() { echo "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"$1\", prefixLength: 24, gateway: \"$NET.1\"}}"; }
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
labelled() { awk -v kv="$1" '{print} /^  namespace: / && !done {split(kv,a,"="); print "  labels: {" a[1] ": " a[2] "}"; done=1}'; }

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
kind: FirewallPolicy
metadata: {name: $G-web-to-db}
spec:
  category: Application
  sequence: $SEQ
  appliedTo: [$G-db]
  rules:
  - {name: web-https, action: allow, direction: in, peers: [{group: $G-web}], services: [{protocol: TCP, port: 443}], enforce: PerimeterToo}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-db-default}
spec: {category: Default, sequence: $SEQ, appliedTo: [$G-db], defaultAction: deny, acknowledge: true}
EOF
}

# slot_holders prints the policies, other than this script's, that hold
# Application or Default at sequence $SEQ.
slot_holders() {
  k get fwp -o json | python3 -c "
import json,sys
for p in json.load(sys.stdin).get('items',[]):
    n,s=p['metadata']['name'],p.get('spec',{})
    if not n.startswith('$G-') and s.get('sequence')==$SEQ and s.get('category') in ('Application','Default'):
        print(n, s['category'], s['sequence'])"
}

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  k get crd firewallpolicies.vpc.rovs.ibm.com >/dev/null 2>&1 || { echo "FirewallPolicy CRD missing: deploy the firewall build"; exit 2; }
  local held; held=$(slot_holders) || { echo "could not list firewall policies"; exit 2; }
  [ -z "$held" ] || { echo "sequence $SEQ is already used by another policy, so this run would put policies in conflict:"; echo "$held"; exit 2; }
  { ns $NS; echo ---; l2_cudn $L2 $NS; echo ---; groups_and_policies; } | k apply -f - >/dev/null
  wait_for 300 k -n $NS get network-attachment-definitions $L2 || { echo "network $L2 never reached $NS"; exit 1; }
  { vm srv $NS "$(l2_ref $SRV)" "" "" "$(serve_ports 443 8443)" | labelled tier=db | on_node "${nodes[0]}"; echo ---
    vm web $NS "$(l2_ref $NET.10)" "$SRV" "http://$SRV:443/ http://$SRV:8443/" | labelled tier=web | on_node "${nodes[0]}"; echo ---
    vm other $NS "$(l2_ref $NET.30)" "$SRV" "http://$SRV:443/" | labelled tier=other | on_node "${nodes[1]}"
  } | k apply -f - >/dev/null
  echo "srv=$SRV web=$NET.10 on ${nodes[0]}, other=$NET.30 on ${nodes[1]}"
}

rule_state() {
  k get fwp "$1" -o json | python3 -c "
import json,sys
for r in json.load(sys.stdin).get('status',{}).get('rules',[]):
    if r['name']=='$2':
        for l in r.get('layers',[]):
            if l['layer']=='$3': print(l['state'], l.get('reason',''))"
}
state_is() { rule_state "$1" "$2" "$3" | grep -q "^$4"; }
# not_enforced needs the layer to be reported, as Pending or NotEnforceable.
# A missing layer or empty status does not pass.
not_enforced() { rule_state "$1" "$2" "$3" | grep -Eq '^(Pending|NotEnforceable) '; }
member() { k get wlg "$1" -o jsonpath='{range .status.members[*]}{.vm}={.ip}{"\n"}{end}' | grep -q "^$2=$3$"; }
policy_for_l2() { k -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o jsonpath='{range .items[*]}{.metadata.annotations.k8s\.v1\.cni\.cncf\.io/policy-for}{"\n"}{end}' | grep -qx "$NS/$L2"; }
running() { [ "$(k -n $NS get vvm "$1" -o jsonpath='{.status.phase}')" = Ready ]; }
fw_groups() { ibmcloud is security-groups --vpc "$VPC_ID" --output json | python3 -c "import json,sys;[print(g['name'],g['id']) for g in json.load(sys.stdin) if '$SG_MATCH' in g['name']]"; }

no_fw_groups() { [ -z "$(fw_groups)" ]; }

run_checks() {
  k -n $NS get vvm srv >/dev/null 2>&1 || { echo "run up first"; exit 2; }
  for v in srv web other; do wait_for 1200 running $v || { echo "$v is not Ready: $(k -n $NS get vvm $v -o jsonpath='{.status.phase} {.status.conditions[0].message}')"; exit 1; }; done
  for v in web other; do wait_for 1500 has_probe $NS $v "http http://$SRV:443/" || { echo "$v never reported"; exit 1; }; done

  echo "== Groups and generated rules"
  check "web group lists web at $NET.10"    member $G-web web $NET.10
  check "db group lists srv at $SRV"        member $G-db srv $SRV
  check "web-https is Enforced in OVN"      state_is $G-web-to-db web-https OVN Enforced
  check "a generated rule targets the Layer2 network" policy_for_l2

  echo "== Traffic: web may reach srv on 443 only; other may not"
  local t0; t0=$(now_utc)
  for v in web other; do wait_for 400 has_probe $NS $v "http http://$SRV:443/" "$t0"; done
  check "web -> srv:443 allowed (same host)"     has_probe $NS web "http http://$SRV:443/ 200" "$t0"
  check "web -> srv:8443 blocked (same host)"    has_probe $NS web "http http://$SRV:8443/ 000" "$t0"
  check "web -> srv ping blocked"                has_probe $NS web "ping $SRV FAIL" "$t0"
  check "other -> srv:443 blocked (other host)"  has_probe $NS other "http http://$SRV:443/ 000" "$t0"

  echo "== The VPC layer on a Layer2 network"
  check "VPC SG layer is Pending or NotEnforceable" not_enforced $G-web-to-db web-https "VPC SG"
  check "VPC SG layer is NotEnforceable" state_is $G-web-to-db web-https "VPC SG" NotEnforceable
  check "no firewall security group exists for the Layer2 network" no_fw_groups
  echo "  VPC SG state: $(rule_state $G-web-to-db web-https "VPC SG")"
  echo "  firewall security groups for this network: $(fw_groups | tr '\n' ' ')"

  echo "== Rollback: suspend the policies"
  k patch fwp $G-web-to-db $G-db-default --type merge -p '{"spec":{"suspended":true}}' >/dev/null
  t0=$(now_utc)
  wait_for 400 has_probe $NS other "http http://$SRV:443/" "$t0"
  check "other -> srv:443 flows again"           has_probe $NS other "http http://$SRV:443/ 200" "$t0"

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k delete fwp $G-web-to-db $G-db-default --ignore-not-found --wait=true >/dev/null
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  k delete wlg $G-web $G-db --ignore-not-found --wait=true >/dev/null
  k delete clusteruserdefinednetwork $L2 --ignore-not-found --wait=true --timeout=300s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  wait_for 300 no_fw_groups || true
  echo "leftover firewall security groups for $L2: $(fw_groups | tr '\n' ' ')"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
