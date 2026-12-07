#!/bin/bash
# Gate test for gateway high availability (plan Task 1, spec T11 "check first"):
# three things the design cannot prove on paper.
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… test/e2e/rovs/ha-gate.sh [up|check|down|all]
#
#   G1  a gratuitous ARP from a second pod moves a Layer2 segment gateway address
#       within 5 s (pods stand in for the router members and for a VM)
#   G2  a VPC route changes its next hop in place (same route ID)
#   G3  conntrackd starts and answers under the router pod's privileges
#
# Everything it creates is named nrt-e2e-hag. Needs two worker nodes and a router
# image with iputils and conntrack-tools (ROUTER_IMAGE, default: the cluster's
# internal registry tag vpc-cni-lite-router:latest).
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}"
NS=nrt-e2e-hag
CUDN=nrt-e2e-hag-l2
ZONE=${ZONE:-eu-de-3}
GW=${GW:-10.99.7.1}
ROUTER_IMAGE=${ROUTER_IMAGE:-image-registry.openshift-image-registry.svc:5000/rovs-vpc-cni-lite/vpc-cni-lite-router:latest}
RT=nrt-e2e-hag-rt
SCC_ROLE=${SCC_ROLE:-rovs-vpc-cni-lite-gateway-scc}

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }

# pod <name> <node> <mac>: a privileged pod on the Layer2 network, nothing else.
pod() {
  cat <<POD
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: $NS
  annotations:
    k8s.v1.cni.cncf.io/networks: '[{"name":"$CUDN","namespace":"$NS","mac":"$3"}]'
spec:
  serviceAccountName: hag
  nodeName: $2
  terminationGracePeriodSeconds: 0
  containers:
    - name: c
      image: $ROUTER_IMAGE
      command: [sleep, infinity]
      securityContext: {privileged: true}
POD
}

x() { local p=$1; shift; k -n $NS exec "$p" -c c -- "$@"; }

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  N1=${nodes[0]}; N2=${nodes[1]}
  { ns $NS; echo ---; l2_cudn $CUDN $NS; echo ---
    printf 'apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: hag, namespace: %s}\n---\n' $NS
    printf 'apiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata: {name: hag, namespace: %s}\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: %s}\nsubjects: [{kind: ServiceAccount, name: hag, namespace: %s}]\n' $NS $SCC_ROLE $NS
  } | k apply -f - >/dev/null
  wait_for 120 sh -c "oc --context '$CTX' -n $NS get net-attach-def $CUDN -o name" || { echo "no network attachment for $CUDN"; exit 1; }
  { pod ha-a $N1 02:00:00:0a:00:01; echo ---
    pod ha-b $N2 02:00:00:0a:00:02; echo ---
    pod ha-c $N2 02:00:00:0a:00:03
  } | k apply -f - >/dev/null
  wait_for 300 sh -c "[ \"\$(oc --context '$CTX' -n $NS get pod ha-a ha-b ha-c -o jsonpath='{range .items[*]}{.status.phase}{\"\\n\"}{end}' | grep -c Running)\" = 3 ]" || { echo "pods not running"; exit 1; }
  echo "ha-a on $N1; ha-b and ha-c on $N2"
}

now_ms() { python3 -c 'import time;print(int(time.time()*1000))'; }

g1() {
  x ha-c ip addr replace 10.99.7.10/24 dev net1
  x ha-b ip addr replace 10.99.7.2/24 dev net1
  x ha-a ip addr replace $GW/24 dev net1
  check "G1 the client reaches the gateway address on ha-a" wait_for 60 x ha-c ping -c1 -W1 $GW
  local mac_a mac_b
  mac_a=$(x ha-a cat /sys/class/net/net1/address); mac_b=$(x ha-b cat /sys/class/net/net1/address)
  check "G1 the client's neighbour entry for the gateway is ha-a's MAC" sh -c "oc --context '$CTX' -n $NS exec ha-c -c c -- ip neigh show $GW | grep -qi '$mac_a'"
  # The move: ha-a lets go, ha-b takes the address and announces it.
  x ha-a ip addr del $GW/24 dev net1
  x ha-b ip addr add $GW/24 dev net1
  local t0 t1 ok=""
  t0=$(now_ms)
  x ha-b arping -U -c 3 -w 1 -I net1 $GW >/dev/null 2>&1 &
  for _ in $(seq 1 40); do
    if x ha-c ip neigh show $GW | grep -qi "$mac_b" && x ha-c ping -c1 -W1 $GW >/dev/null 2>&1; then ok=1; break; fi
    sleep 0.25
  done
  t1=$(now_ms)
  echo "  G1 gap: $((t1 - t0)) ms (neighbour entry updated and ping answered: ${ok:-no})"
  check "G1 gratuitous ARP moves the gateway address within 5 s" test -n "$ok" -a $((t1 - t0)) -lt 5000
}

g2() {
  ibmcloud is vpc-routing-table "$RT" >/dev/null 2>&1 || ibmcloud is vpc-routing-table-create "$VPC_ID" --name "$RT" >/dev/null
  local rid; rid=$(ibmcloud is vpc-routing-table-route-create "$VPC_ID" "$RT" --zone "$ZONE" --destination 192.0.2.0/24 --action deliver --next-hop 10.250.0.250 --name nrt-e2e-hag-route --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])')
  local out; out=$(ibmcloud is vpc-routing-table-route-update "$VPC_ID" "$RT" "$rid" --next-hop 10.250.0.251 --output json)
  check "G2 the route keeps its ID after a next hop update" sh -c "echo '$out' | python3 -c 'import json,sys;sys.exit(0 if json.load(sys.stdin)[\"id\"]==\"$rid\" else 1)'"
  check "G2 the next hop is now the new address" sh -c "echo '$out' | grep -q 10.250.0.251"
}

g3() {
  x ha-a ip addr replace 10.99.7.5/24 dev net1
  x ha-a sh -c 'cat > /tmp/ct.conf <<CONF
General {
    HashSize 8192
    HashLimit 65535
    LogFile off
    Syslog off
    LockFile /tmp/conntrackd.lock
    UNIX { Path /tmp/conntrackd.ctl }
    Filter From Userspace { Protocol Accept { TCP UDP } }
}
Sync {
    Mode FTFW { }
    UDP { IPv4_address 10.99.7.5 IPv4_Destination_Address 10.99.7.2 Port 3780 Interface net1 }
}
CONF
conntrackd -d -C /tmp/ct.conf; sleep 2; conntrackd -C /tmp/ct.conf -s >/tmp/ct.status 2>&1 || true'
  check "G3 conntrackd answers on its control socket" wait_for 30 x ha-a conntrackd -C /tmp/ct.conf -s
  x ha-a cat /tmp/ct.status | head -5
}

run_checks() {
  g1; g2; g3
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s >/dev/null
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=300s >/dev/null
  for rid in $(ibmcloud is vpc-routing-table-routes "$VPC_ID" "$RT" --output json 2>/dev/null | python3 -c "import json,sys;[print(r['id']) for r in json.load(sys.stdin) if r['name']=='nrt-e2e-hag-route']" 2>/dev/null); do
    ibmcloud is vpc-routing-table-route-delete "$VPC_ID" "$RT" "$rid" -f >/dev/null
  done
  ibmcloud is vpc-routing-table-delete "$VPC_ID" "$RT" -f >/dev/null 2>&1
  echo "leftover routing tables named $RT:"
  ibmcloud is vpc-routing-tables "$VPC_ID" --output json | python3 -c "import json,sys;[print(t['name'],t['id']) for t in json.load(sys.stdin) if t['name']=='$RT']"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
