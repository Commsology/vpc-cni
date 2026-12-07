#!/bin/bash
# Gate test for the distributed firewall (roadmap proof 1, spec T17 task 1):
# does OVN enforce a MultiNetworkPolicy on a LocalNet port?
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/firewall-gate.sh [up|check|down|all]
#
# Everything it creates is named fw-proof. fw-a serves ports 443 and 8443 on
# one LocalNet. fw-b sits on the same node as fw-a, fw-c on another node; both
# probe fw-a and the internet. Guests report through the serial console probe
# from lib.sh. Not tested here: traffic from a VPC host outside the cluster,
# ANP/BANP, ACL logging.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.2}
VLAN=${VLAN:-320}
NS=fw-proof
CUDN=fw-proof-vlan$VLAN
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C fw-proof -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')

NET_REF="    - {name: vpcnet, cudnRef: $CUDN}"

# on_node <node>: add a nodeSelector to the VM template that vm() prints.
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }

node_of() { k -n $NS get vmi "$1" -o jsonpath='{.status.nodeName}'; }

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  N1=${nodes[0]}; N2=${nodes[1]}
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$NET.0/26');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$NET.0/26 overlaps existing subnet: $clash"; exit 2; }
  { ns $NS; echo ---
    localnet_cudn $CUDN $NS $VLAN "$NET.0/26"
  } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  vm fw-a $NS "$NET_REF" "" "" "$(serve_ports 443 8443)" | on_node "$N1" | k apply -f - >/dev/null
  wait_for 1200 sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get vvm fw-a -o jsonpath='{.status.networks[0].ip}')\" ]" || { echo "fw-a has no IP"; exit 1; }
  A=$(k -n $NS get vvm fw-a -o jsonpath='{.status.networks[0].ip}'); echo "fw-a=$A"
  { vm fw-b $NS "$NET_REF" "1.1.1.1 $A" "http://$A:443/ http://$A:8443/" | on_node "$N1"; echo ---
    vm fw-c $NS "$NET_REF" "1.1.1.1 $A" "http://$A:443/ http://$A:8443/" | on_node "$N2"
  } | k apply -f - >/dev/null
  echo "fw-a,fw-b on $N1; fw-c on $N2"
}

policy() { # <name> <vm> <policyTypes> <rule yaml>
  k apply -f - >/dev/null <<EOF
apiVersion: k8s.cni.cncf.io/v1beta1
kind: MultiNetworkPolicy
metadata:
  name: $1
  namespace: $NS
  annotations: {k8s.v1.cni.cncf.io/policy-for: $NS/$CUDN}
spec:
  podSelector: {matchLabels: {kubevirt.io/domain: $2}}
  policyTypes: [$3]
$4
EOF
}

# settled <vm> <pattern> <since>: wait for the probe to report a line.
settled() { wait_for 400 has_probe $NS "$1" "$2" "$3"; }

run_checks() {
  A=$(k -n $NS get vvm fw-a -o jsonpath='{.status.networks[0].ip}')
  [ -n "$A" ] || { echo "run up first"; exit 2; }
  echo "fw-a=$A  fw-a on $(node_of fw-a), fw-b on $(node_of fw-b), fw-c on $(node_of fw-c)"
  for v in fw-b fw-c; do
    wait_for 1500 has_probe $NS $v "http http://$A:8443/" || { echo "$v never reported"; exit 1; }
    check "baseline $v: ping fw-a"   has_probe $NS $v "ping $A PASS"
    check "baseline $v: 8443 open"   has_probe $NS $v "http http://$A:8443/ 200"
    check "baseline $v: internet"    has_probe $NS $v "egress ip="
  done

  echo "== Ingress policy on fw-a: allow only TCP 443"
  policy fw-only-443 fw-a Ingress "  ingress: [{ports: [{protocol: TCP, port: 443}]}]"
  local t0; t0=$(now_utc)
  for v in fw-b fw-c; do
    settled $v "http http://$A:8443/" "$t0"
    check "ingress $v: ping blocked"  has_probe $NS $v "ping $A FAIL" "$t0"
    check "ingress $v: 8443 blocked"  lacks_probe $NS $v "http http://$A:8443/ 200" "$t0"
    check "ingress $v: 443 allowed"   has_probe $NS $v "http http://$A:443/ 200" "$t0"
  done
  k -n $NS delete multi-networkpolicy fw-only-443 >/dev/null
  t0=$(now_utc)
  for v in fw-b fw-c; do
    settled $v "http http://$A:8443/ 200" "$t0"
    check "ingress rollback $v: 8443 back" has_probe $NS $v "http http://$A:8443/ 200" "$t0"
  done

  echo "== Egress policy on fw-b: allow only the LocalNet subnet"
  policy fw-egress-subnet fw-b Egress "  egress: [{to: [{ipBlock: {cidr: $NET.0/26}}]}]"
  t0=$(now_utc)
  settled fw-b "egress " "$t0"
  check "egress fw-b: internet blocked" lacks_probe $NS fw-b "egress ip=" "$t0"
  check "egress fw-b: fw-a reachable"   has_probe $NS fw-b "ping $A PASS" "$t0"
  check "egress fw-c: unaffected"       has_probe $NS fw-c "egress ip="
  k -n $NS delete multi-networkpolicy fw-egress-subnet >/dev/null
  t0=$(now_utc)
  settled fw-b "egress ip=" "$t0"
  check "egress rollback fw-b: internet back" has_probe $NS fw-b "egress ip=" "$t0"

  echo "== Not tested here: outside VPC host, ACL logging"
  echo "ANP/BANP CRDs on this cluster:"; k get crd 2>/dev/null | grep -E 'adminnetworkpolic' || echo "  none"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k -n $NS delete multi-networkpolicy --all --ignore-not-found >/dev/null
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || echo "VNIs still present; not deleting the network"
  k -n $NS get virtualnetworkinterface -o name 2>/dev/null | grep -q . && exit 1
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  echo "leftover VPC VNIs and subnets named fw-proof:"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print(v['name'],v['id']) for v in json.load(sys.stdin) if 'fw-proof' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys;[print(s['name'],s['id']) for s in json.load(sys.stdin) if 'fw-proof' in s['name']]"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
