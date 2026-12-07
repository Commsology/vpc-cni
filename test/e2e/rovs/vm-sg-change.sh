#!/bin/bash
# Scenario T9b: a VM's security groups change after it is created.
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/vm-sg-change.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-t9b. Two security groups (a and b), one
# LocalNet (NET, default 10.250.3.0/26, VLAN, default 323) and one VM that starts
# with group a. "check" moves the VM to group b, then to both, then to an empty
# list (the VPC default group), and reads the VPC interface's groups back each time.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.3.0/26}
VLAN=${VLAN:-323}
NS=nrt-e2e-t9b
CUDN=nrt-e2e-t9b-vlan$VLAN
VM=nrt-e2e-t9b-vm
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nrt-e2e -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
js() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | js "d['default_security_group']['id']")
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | js "d['default_network_acl']['id']")

sg_id() { ibmcloud is security-groups --vpc "$VPC_ID" --resource-group-id "$RG_ID" --output json | js "' '.join(s['id'] for s in d if s['name']=='nrt-e2e-t9b-$1')"; }
vni_id() { k -n $NS get virtualnetworkinterface "$VM-vpcnet" -o jsonpath='{.status.vniID}'; }
# vni_groups: the VPC interface's group IDs, sorted, space separated.
vni_groups() { ibmcloud is virtual-network-interface "$(vni_id)" --output json | js "' '.join(sorted(g['id'] for g in d['security_groups']))"; }
sorted() { printf '%s\n' "$@" | sort | tr '\n' ' ' | sed 's/ $//'; }
has_groups() { [ "$(vni_groups)" = "$(sorted "$@")" ]; }
set_groups() { k -n $NS patch vvm $VM --type json -p "[{\"op\":\"replace\",\"path\":\"/spec/networks/0/securityGroups\",\"value\":$1}]" >/dev/null; }

up() {
  for g in a b; do
    [ -n "$(sg_id $g)" ] || ibmcloud is security-group-create "nrt-e2e-t9b-$g" "$VPC_ID" --resource-group-id "$RG_ID" >/dev/null
  done
  local a; a=$(sg_id a)
  { ns $NS; echo ---
    localnet_cudn "$CUDN" $NS "$VLAN" "$NET"; echo ---
    vm $VM $NS "    - {name: vpcnet, cudnRef: $CUDN, securityGroups: [\"$a\"]}" "1.1.1.1" ""
  } | k apply -f -
}

verify() {
  local a b; a=$(sg_id a); b=$(sg_id b)
  check "T9b VM Ready"                 wait_for 900 sh -c "[ \"\$(oc --context '$CTX' -n $NS get vvm $VM -o jsonpath='{.status.phase}')\" = Ready ]"
  check "T9b interface starts with a"  has_groups "$a"
  set_groups "[\"$b\"]"
  check "T9b moved to b"               wait_for 300 has_groups "$b"
  set_groups "[\"$a\",\"$b\"]"
  check "T9b holds a and b"            wait_for 300 has_groups "$a" "$b"
  set_groups "[]"
  check "T9b empty list: VPC default"  wait_for 300 has_groups "$DEFAULT_SG"
  check "T9b VM still Ready"           sh -c "[ \"\$(oc --context '$CTX' -n $NS get vvm $VM -o jsonpath='{.status.phase}')\" = Ready ]"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  k delete ns $NS --ignore-not-found --wait=true >/dev/null
  k delete clusteruserdefinednetwork "$CUDN" --ignore-not-found --wait=true >/dev/null
  for g in a b; do
    for s in $(sg_id $g); do wait_for 300 ibmcloud is security-group-delete "$s" -f || echo "security group $s not deleted"; done
  done
  echo "left: groups '$(sg_id a) $(sg_id b)'"
}

case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all) up && verify; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
