#!/bin/bash
# Scenario T18S: tenants step two, self-service (the live test the spec calls
# T18b; docs/superpowers/specs/2026-10-19-tenants-and-quotas-design.md).
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/tenants-self.sh [up|check|down|all]
#
# Needs the build deployed with tenantAccess.enabled=true and
# tenantFirewall.enabled=true. Everything it creates is named nrt-e2e-t18s*.
# Two tenants over two namespaces, one ServiceAccount user per tenant, one
# LocalNet network, two security groups. The checks:
#   1  the operator makes the Roles that link the users to their tenants
#   2  user A makes a VM with a floating IP through the BFF; user B cannot see it
#   3  user A is at its load balancer quota: the next one stays QuotaExceeded
#   4  a network made for tenant A inside its range is provisioned, one outside is refused
#   5  user A's firewall policy blocks traffic between its own VMs (real probe)
#      and cannot select B's namespace
#   6  user A cannot write status, a CUDN or a FirewallPolicy directly
#   7  removing user A from the Tenant locks A out within 40 seconds
# Step 8 of the spec, `run.sh check` unchanged with no members defined, is
# `run.sh check` run separately on a cluster with no Tenant members.
# Not covered yet: the BFF path for tenant networks, and Topology and traceflow
# for tenants (those routes are still closed to tenant users).
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.3}
VLAN=${VLAN:-331}      # the shared network; the tenant networks use VLAN+1 and VLAN+9
ZONE=${ZONE:-eu-de-3}
APP=${APP_NS:-rovs-vpc-cni-lite}
PORT=${PORT:-18445}
NSA=nrt-e2e-t18s-a
NSB=nrt-e2e-t18s-b
TA=nrt-e2e-t18s-a
TB=nrt-e2e-t18s-b
UA=nrt-e2e-t18s-ua
UB=nrt-e2e-t18s-ub
CUDN=nrt-e2e-t18s-vlan$VLAN
NIN=nrt-e2e-t18s-in
NOUT=nrt-e2e-t18s-out
SPACE=${SPACE:-$NET.128/26}    # tenant A's address space
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C t18s -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_SG DEFAULT_ACL PGW_ID  # read by localnet_cudn in lib.sh

sg_id() { ibmcloud is security-groups --output json | python3 -c "import json,sys;print(next((s['id'] for s in json.load(sys.stdin) if s['name']=='$1'),''))"; }
net_ref() { echo "    - {name: vpcnet, cudnRef: $CUDN, securityGroups: [$1], floatingIP: $2}"; }
phase() { k -n "$1" get vvm "$2" -o jsonpath='{.status.phase}'; }
is_phase() { [ "$(phase "$1" "$2")" = "$3" ]; }
# tenant_cudn <name> <vlan> <cidr> <tenant>: a LocalNet network labelled for a
# tenant from the start, so the operator never sees it unlabelled.
tenant_cudn() {
  localnet_cudn "$1" "$NSA" "$2" "$3" | awk -v t="$4" '{print} /^  name: / && !d {print "  labels:"; print "    vpc.rovs.ibm.com/tenant: " t; d=1}'
}

# label_vm: the firewall group selects VPCVirtualMachine labels, not the pod labels in the template.
label_vm() { awk '{print} /^  namespace: / && !d {print "  labels:"; print "    t18s: fw"; d=1}'; }

tenant() { # <name> <namespace> <user> <sg> <quota yaml> <allow extra yaml>
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: Tenant
metadata:
  name: $1
spec:
  namespaces: [$2]
  members:
    - {kind: ServiceAccount, name: $3, namespace: $APP, role: admin}
  allow:
    networks: [$CUDN]
    securityGroupIDs: [$4]
$6
  quota: {$5}
EOF
}

up() {
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$NET.0/24');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block'])) and not s['name'].startswith('nrt-e2e-t18s')))")
  [ -z "$clash" ] || { echo "$NET.0/24 overlaps existing subnet: $clash"; return 2; }
  # The build must have the features on, or every check below fails for the wrong reason.
  k -n "$APP" get deploy -o json | grep -q TENANT_FIREWALL || { echo "tenantFirewall.enabled is not on in the deployed chart"; return 2; }
  [ "$(k get network.operator cluster -o jsonpath='{.spec.useMultiNetworkPolicy}')" = true ] || { echo "network.operator useMultiNetworkPolicy is not true: T18S-5 cannot enforce a firewall policy"; return 2; }
  k get validatingadmissionpolicy -o name | grep -q tenant-firewall || { echo "the tenant-firewall admission policy is not installed"; return 2; }
  for s in sga sgb; do
    [ -n "$(sg_id nrt-e2e-t18s-$s)" ] || ibmcloud is security-group-create nrt-e2e-t18s-$s "$VPC_ID" --resource-group-id "$RG_ID" >/dev/null
  done
  # localnet_cudn quotes one namespace; the closing and opening quotes make it two.
  { ns $NSA; echo ---; ns $NSB; echo ---
    localnet_cudn $CUDN "$NSA\", \"$NSB" $VLAN "$NET.0/26"
  } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; return 1; }
  k -n "$APP" create sa $UA >/dev/null 2>&1; k -n "$APP" create sa $UB >/dev/null 2>&1
  SGA=$(sg_id nrt-e2e-t18s-sga); SGB=$(sg_id nrt-e2e-t18s-sgb)
  # Tenant A: a load balancer quota of zero, one network of its own in a small range, an address space.
  tenant $TA $NSA $UA "$SGA" "floatingIPs: 2, loadBalancers: 0, networks: 1" "    addressSpace: [$SPACE]
    vlanRange: {min: $((VLAN + 1)), max: $((VLAN + 1))}"
  tenant $TB $NSB $UB "$SGB" "floatingIPs: 1" ""
  echo "tenants $TA and $TB created; users $UA and $UB; sga=$SGA sgb=$SGB"
}

run_checks() {
  SGA=$(sg_id nrt-e2e-t18s-sga); SGB=$(sg_id nrt-e2e-t18s-sgb)
  [ -n "$SGA" ] && [ -n "$SGB" ] || { echo "run up first"; return 2; }

  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
  PF=$!
  HDR=$(mktemp -d); chmod 700 "$HDR"
  trap 'kill $PF 2>/dev/null; rm -rf "$HDR"' RETURN
  for u in $UA $UB; do
    ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n $APP create token $u --duration=60m)" > "$HDR/$u" )
  done
  sleep 4
  bffas() { # <user> <method> <path> [json]: body, then the HTTP status on the last line
    local args=(-sk -w '\n%{http_code}' --max-time 30 -X "$2" -H "@$HDR/$1")
    [ -n "${4:-}" ] && args+=(-H 'Content-Type: application/json' -d "$4")
    local out; out=$(curl "${args[@]}" "https://localhost:$PORT/api/v1$3")
    [ -z "${T18S_TRACE:-}" ] || echo "  bff $1 $2 $3 ${4:-} -> $(printf '%s' "$out" | tr '\n' ' ' | cut -c1-300)" >&2
    printf '%s' "$out"
  }
  code() { bffas "$@" | tail -1; }

  echo "== T18S-1 the operator links the users to their tenants"
  check "T18S-1 tenant A reports AccessReady" wait_for 120 sh -c "[ \"\$(oc --context '$CTX' get tenant $TA -o jsonpath='{.status.conditions[?(@.type==\"AccessReady\")].status}')\" = True ]"
  check "T18S-1 the admin Role exists in A's namespace" k -n $NSA get role rovs-tenant-admin
  check "T18S-1 the tenant ClusterRole names the tenant" sh -c "oc --context '$CTX' get clusterrole rovs-tenant-$TA-admin -o jsonpath='{.rules[0].resourceNames[0]}' | grep -qx $TA"
  check "T18S-1 no binding in B's namespace names user A" sh -c "! oc --context '$CTX' -n $NSB get rolebinding rovs-tenant-admin -o jsonpath='{.subjects[*].name}' | grep -q $UA"

  echo "== T18S-2 user A makes a VM through the BFF; user B cannot see it"
  JSON=$(vm t18s-vm1 $NSA "$(net_ref "$SGA" true)" "" "" | k create --dry-run=client -o json -f - | python3 -c '
import json,sys
o=json.load(sys.stdin); s=o["spec"]
print(json.dumps({"name":o["metadata"]["name"],"namespace":o["metadata"]["namespace"],"networks":[{"name":n["name"],"cudnRef":n["cudnRef"],"floatingIP":n.get("floatingIP",False),"securityGroups":n.get("securityGroups",[])} for n in s["networks"]],"virtualMachineTemplate":s["virtualMachineTemplate"]}))')
  check "T18S-2 A creates the VM through the BFF (201)" [ "$(code $UA POST /vpcvms "$JSON")" = 201 ]
  check "T18S-2 the VM reaches Ready" wait_for 1500 is_phase $NSA t18s-vm1 Ready
  check "T18S-2 A lists the VM" sh -c "curl -sk -H '@$HDR/$UA' https://localhost:$PORT/api/v1/vpcvms | grep -q t18s-vm1"
  check "T18S-2 B's list does not show it" sh -c "! curl -sk -H '@$HDR/$UB' https://localhost:$PORT/api/v1/vpcvms | grep -q t18s-vm1"
  check "T18S-2 B's GET of it is 404" [ "$(code $UB GET /vpcvms/$NSA/t18s-vm1)" = 404 ]
  check "T18S-2 B's list in A's namespace is 404" [ "$(code $UB GET "/vpcvms?namespace=$NSA")" = 404 ]
  check "T18S-2 B's delete of it is 404" [ "$(code $UB DELETE /vpcvms/$NSA/t18s-vm1)" = 404 ]
  check "T18S-2 B cannot create a VM in A's namespace (404)" [ "$(code $UB POST /vpcvms "$JSON")" = 404 ]
  check "T18S-2 the VM still exists" k -n $NSA get vvm t18s-vm1
  check "T18S-2 the VM's resources carry the tenant tag" sh -c "ibmcloud resource search 'tags:\"rovs-tenant:$TA\"' --output json | grep -q crn"
  check "T18S-2 B cannot reach a platform route (subnets 403)" [ "$(code $UB GET /subnets)" = 403 ]

  echo "== T18S-3 load balancer quota"
  LB='{"apiVersion":"vpc.rovs.ibm.com/v1alpha1","kind":"VPCLoadBalancer","metadata":{"name":"t18s-lb","namespace":"'$NSA'"},"spec":{"exposure":"vpc","engine":"auto","placement":{"network":"'$CUDN'"},"listeners":[{"name":"http","protocol":"http","port":80,"pool":"web"}],"pools":[{"name":"web","protocol":"http","members":{"selector":{"matchLabels":{"app":"t18s"}},"network":"'$CUDN'","port":8080},"monitor":{"type":"http","path":"/"}}]}}'
  check "T18S-3 A creates the load balancer object (201)" [ "$(code $UA POST /loadbalancers "$LB")" = 201 ]
  check "T18S-3 it stays Pending with QuotaExceeded: loadBalancers 0/0" wait_for 300 sh -c "oc --context '$CTX' -n $NSA get vpcloadbalancer t18s-lb -o jsonpath='{.status.message}' | grep -q 'QuotaExceeded: loadBalancers 0/0'"
  check "T18S-3 no VPC load balancer was made for it" sh -c "[ \"\$(ibmcloud is load-balancers --output json | python3 -c \"import json,sys;print(sum(1 for l in json.load(sys.stdin) if 't18s-lb' in l['name']))\")\" = 0 ]"
  check "T18S-3 B cannot read A's load balancer (404)" [ "$(code $UB GET "/loadbalancers/t18s-lb?namespace=$NSA")" = 404 ]

  echo "== T18S-4 a tenant's network inside and outside its range"
  tenant_cudn $NIN $((VLAN + 1)) "$NET.128/28" $TA | k apply -f - >/dev/null
  tenant_cudn $NOUT $((VLAN + 9)) "$NET.192/28" $TA | k apply -f - >/dev/null
  check "T18S-4 the network inside the range gets its subnet" wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $NIN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available"
  check "T18S-4 the network outside the range is refused with an event" wait_for 120 sh -c "oc --context '$CTX' get events -A --field-selector reason=TenantRefused -o json | grep -q $NOUT"
  check "T18S-4 no VPC subnet was made for the refused network" sh -c "[ -z \"\$(ibmcloud is subnets --output json | python3 -c \"import json,sys;print(' '.join(s['name'] for s in json.load(sys.stdin) if '$NOUT' in s['name']))\")\" ]"
  check "T18S-4 the refused network took no finalizer of ours" sh -c "! oc --context '$CTX' get clusteruserdefinednetwork $NOUT -o jsonpath='{.metadata.finalizers}' | grep -q vpc.rovs.ibm.com"

  echo "== T18S-5 a tenant firewall policy between its own VMs"
  vm t18s-vm2 $NSA "$(net_ref "$SGA" false)" "" "" | label_vm | k apply -f - >/dev/null
  check "T18S-5 vm2 reaches Ready" wait_for 1500 is_phase $NSA t18s-vm2 Ready
  # The prober is a new VM: cloud-init runs once per VM, so editing the ping targets of
  # t18s-vm1 (made in T18S-2 with none) would never reach a booted guest.
  VM2IP=$(k -n $NSA get vvm t18s-vm2 -o jsonpath='{.status.networks[0].ip}')
  vm t18s-vm3 $NSA "$(net_ref "$SGA" false)" "$VM2IP" "" | label_vm | k apply -f - >/dev/null
  check "T18S-5 vm3 reaches Ready" wait_for 1500 is_phase $NSA t18s-vm3 Ready
  check "T18S-5 vm3 reaches vm2 before any policy (real probe)" wait_for 900 has_probe $NSA t18s-vm3 "ping $VM2IP PASS"
  GJSON='{"metadata":{"name":"'$TA'--vms"},"spec":{"namespaces":["'$NSA'"],"selector":{"matchLabels":{"t18s":"fw"}}}}'
  check "T18S-5 A creates a group through the BFF (201)" [ "$(code $UA POST /firewall/groups "$GJSON")" = 201 ]
  check "T18S-5 the stored group carries tenant $TA" sh -c "oc --context '$CTX' get workloadgroup $TA--vms -o jsonpath='{.spec.tenant}' | grep -qx $TA"
  PJSON='{"metadata":{"name":"'$TA'--deny"},"spec":{"category":"Application","sequence":5,"appliedTo":["'$TA'--vms"],"rules":[{"name":"deny-in","action":"deny","direction":"in","peers":[{"group":"'$TA'--vms"}]}]}}'
  T0=$(now_utc)
  check "T18S-5 A creates a deny policy through the BFF (201)" [ "$(code $UA POST /firewall/policies "$PJSON")" = 201 ]
  check "T18S-5 the operator enforces it (rule Enforced)" wait_for 300 sh -c "oc --context '$CTX' get firewallpolicy $TA--deny -o jsonpath='{.status.rules[0].layers[*].state}' | grep -q Enforced"
  check "T18S-5 vm3 can no longer reach vm2 (real probe)" wait_for 900 has_probe $NSA t18s-vm3 "ping $VM2IP FAIL" "$T0"
  BADG='{"metadata":{"name":"'$TA'--theirs"},"spec":{"namespaces":["'$NSB'"],"selector":{"matchLabels":{"app":"x"}}}}'
  check "T18S-5 A cannot make a group over B's namespace (422)" [ "$(code $UA POST /firewall/groups "$BADG")" = 422 ]
  BADP='{"metadata":{"name":"'$TA'--emerg"},"spec":{"category":"Emergency","sequence":1,"appliedTo":["'$TA'--vms"]}}'
  check "T18S-5 A cannot make an Emergency policy (422)" [ "$(code $UA POST /firewall/policies "$BADP")" = 422 ]
  check "T18S-5 A cannot create a policy named for another tenant (400)" [ "$(code $UA POST /firewall/policies "${PJSON//$TA--deny/$TB--deny}")" = 400 ]
  check "T18S-5 A cannot delete the group while the policy names it (409)" [ "$(code $UA DELETE /firewall/groups/$TA--vms)" = 409 ]
  check "T18S-5 B cannot see A's policy (404)" [ "$(code $UB GET /firewall/policies/$TA--deny)" = 404 ]
  check "T18S-5 B cannot delete A's group (404)" [ "$(code $UB DELETE /firewall/groups/$TA--vms)" = 404 ]

  echo "== T18S-6 user A cannot write what only the operator or the platform may"
  asA="--as=system:serviceaccount:$APP:$UA"
  check "T18S-6 A cannot write a VM's status" sh -c "[ \"\$(oc --context '$CTX' auth can-i update vpcvirtualmachines --subresource=status -n $NSA $asA)\" = no ]"
  check "T18S-6 A cannot create a CUDN" sh -c "[ \"\$(oc --context '$CTX' auth can-i create clusteruserdefinednetworks $asA)\" = no ]"
  check "T18S-6 A cannot create a FirewallPolicy" sh -c "[ \"\$(oc --context '$CTX' auth can-i create firewallpolicies $asA)\" = no ]"
  check "T18S-6 A cannot write a VNI" sh -c "[ \"\$(oc --context '$CTX' auth can-i create virtualnetworkinterfaces -n $NSA $asA)\" = no ]"
  check "T18S-6 A cannot create a VM in B's namespace" sh -c "[ \"\$(oc --context '$CTX' auth can-i create vpcvirtualmachines -n $NSB $asA)\" = no ]"
  check "T18S-6 A can create a VM in its own namespace" sh -c "[ \"\$(oc --context '$CTX' auth can-i create vpcvirtualmachines -n $NSA $asA)\" = yes ]"
  PLATFORM='{"apiVersion":"vpc.rovs.ibm.com/v1alpha1","kind":"WorkloadGroup","metadata":{"name":"nrt-e2e-t18s-platform"},"spec":{}}'
  check "T18S-6 the admission policy stops the console writing a platform firewall object" sh -c "! printf '%s' '$PLATFORM' | oc --context '$CTX' create --as=system:serviceaccount:$APP:rovs-vpc-cni-lite-bff -f -"

  echo "== T18S-7 removing user A locks A out"
  check "T18S-7 A is let in before" [ "$(code $UA GET /vpcvms)" = 200 ]
  k patch tenant $TA --type merge -p '{"spec":{"members":[]}}' >/dev/null
  check "T18S-7 within 40 seconds the BFF refuses A (403)" wait_for 40 sh -c "[ \"\$(curl -sk -o /dev/null -w '%{http_code}' -H '@$HDR/$UA' https://localhost:$PORT/api/v1/vpcvms)\" = 403 ]"
  check "T18S-7 A's VM was not deleted" k -n $NSA get vvm t18s-vm1

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k delete firewallpolicy $TA--deny $TA--emerg $TB--deny --ignore-not-found >/dev/null
  k delete workloadgroup $TA--vms $TA--theirs nrt-e2e-t18s-platform --ignore-not-found >/dev/null
  k delete tenant $TA $TB --ignore-not-found >/dev/null
  k -n $NSA delete vpcloadbalancer --all --ignore-not-found --wait=true --timeout=300s >/dev/null
  for n in $NSA $NSB; do
    k -n $n delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  done
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NSA get virtualnetworkinterface -o name 2>/dev/null)\$(oc --context '$CTX' -n $NSB get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the networks"; return 1; }
  k delete clusteruserdefinednetwork $NIN $NOUT $CUDN --ignore-not-found --wait=true --timeout=600s
  k -n "$APP" delete sa $UA $UB --ignore-not-found >/dev/null
  k delete ns $NSA $NSB --ignore-not-found --wait=true --timeout=300s
  ibmcloud is floating-ips --output json | python3 -c "import json,sys;[print(f['id']) for f in json.load(sys.stdin) if f['name'].startswith('nrt-e2e-t18s')]" | while read -r id; do
    ibmcloud is floating-ip-release "$id" -f >/dev/null
  done
  for s in sga sgb; do
    id=$(sg_id nrt-e2e-t18s-$s); [ -n "$id" ] && ibmcloud is security-group-delete "$id" -f >/dev/null
  done
  echo "leftovers named nrt-e2e-t18s (expect none):"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print(v['name'],v['id']) for v in json.load(sys.stdin) if 'nrt-e2e-t18s' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys;[print(s['name'],s['id']) for s in json.load(sys.stdin) if 'nrt-e2e-t18s' in s['name']]"
  ibmcloud is load-balancers --output json | python3 -c "import json,sys;[print(l['name'],l['id']) for l in json.load(sys.stdin) if 't18s' in l['name']]"
  echo "resources still tagged for the test tenants (expect none):"
  for t in $TA $TB; do ibmcloud resource search "tags:\"rovs-tenant:$t\"" --output json 2>/dev/null | python3 -c "import json,sys;d=json.load(sys.stdin);[print(i.get('crn')) for i in d.get('items',[])]"; done
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
