#!/bin/bash
# Live security checks for a deployed stack (REPORT.md findings).
#
#   CTX=<cluster>/<id>/admin test/e2e/rovs/security.sh
#
# Needs the BFF running. Creates two throwaway ServiceAccounts in nrt-e2e-sec
# and removes them at the end.
#
# The "Cross-team safety" section also needs CLUSTER_ID, VPC_ID, RG_ID and
# PGW_ID (as run.sh), a logged-in ibmcloud for the cluster's account, and the
# resources from `run.sh up` (the nrt-e2e-t2 gateway; X10 also needs the
# nrt-e2e-t12 gateway and its VMs). Do not run it against a
# build older than the cross-team rules: X1 would create a network in every
# namespace and X7 would delete a subnet.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
: "${CTX:?set CTX to the kube context}"
: "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
ZONE=${ZONE:-eu-de-3}
SEC_CIDR=${SEC_CIDR:-10.250.3.0/26}
SEC_CIDR2=${SEC_CIDR2:-10.250.3.64/26}
SEC_VLAN=${SEC_VLAN:-314}
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
APP=${APP_NS:-rovs-vpc-cni-lite}
PORT=${PORT:-18443}

oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
PF=$!
# IDs of the throwaway cloud objects the cross-team section makes, for cleanup.
X3_FIP="" X4_PAR="" X7_CLI_SUBNET="" X7_OP_SUBNET=""
cleanup() {
  kill $PF 2>/dev/null; rm -rf "${HDR:-/nonexistent}"
  k delete vng nrt-e2e-sec-x8 -n nrt-e2e-t2 --wait=false >/dev/null 2>&1
  k delete clusteruserdefinednetworks.k8s.ovn.org nrt-e2e-sec-x1 nrt-e2e-sec-x7 --wait=false >/dev/null 2>&1
  k delete floatingips.vpc.rovs.ibm.com nrt-e2e-sec-x5 -n nrt-e2e-sec --wait=false >/dev/null 2>&1
  k delete vpcsubnets.vpc.rovs.ibm.com nrt-e2e-sec-x6 -n nrt-e2e-sec --wait=false >/dev/null 2>&1
  k delete ns nrt-e2e-sec --wait=false >/dev/null 2>&1
  k delete clusterrolebinding nrt-e2e-sec-viewer nrt-e2e-sec-admin >/dev/null 2>&1
  # X10 objects live in the run.sh T12 namespace; remove only ours.
  k -n nrt-e2e-t12 annotate virtualmachines.kubevirt.io nrt-e2e-t12-dhcp vpc.rovs.ibm.com/network-interfaces- >/dev/null 2>&1
  k -n nrt-e2e-t12 delete rolebinding nrt-e2e-sec-editor >/dev/null 2>&1
  k -n nrt-e2e-t12 delete sa nrt-e2e-sec-editor >/dev/null 2>&1
  [ -n "$X3_FIP" ] && ibmcloud is floating-ip-release "$X3_FIP" -f >/dev/null 2>&1
  [ -n "$X4_PAR" ] && ibmcloud is public-address-range-delete "$X4_PAR" -f >/dev/null 2>&1
  # subnets last: the operator's own subnet for X7 and the CLI one
  for sid in "$X7_OP_SUBNET" "$X7_CLI_SUBNET"; do
    [ -n "$sid" ] && ibmcloud is subnet-delete "$sid" -f >/dev/null 2>&1
  done
}
trap cleanup EXIT
sleep 4
URL=https://localhost:$PORT/api/v1

k create ns nrt-e2e-sec >/dev/null 2>&1
for sa in nobody viewer admin; do k -n nrt-e2e-sec create sa $sa >/dev/null 2>&1; done
k create clusterrolebinding nrt-e2e-sec-viewer --clusterrole=rovs-vpc-cni-lite-viewer --serviceaccount=nrt-e2e-sec:viewer >/dev/null 2>&1
k create clusterrolebinding nrt-e2e-sec-admin --clusterrole=rovs-vpc-cni-lite-admin --serviceaccount=nrt-e2e-sec:admin >/dev/null 2>&1

# Tokens stay out of argv: each is written once to a 0600 header file that
# curl reads with -H @file.
HDR=$(mktemp -d); chmod 700 "$HDR"
for sa in nobody viewer admin; do
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n nrt-e2e-sec create token $sa --duration=10m)" > "$HDR/$sa" )
done
NOBODY=@$HDR/nobody VIEWER=@$HDR/viewer ADMIN=@$HDR/admin

code() { curl -sk -o /dev/null -w '%{http_code}' --max-time 15 "$@"; }

echo "== BFF authentication"
check "no token → 401"              [ "$(code "$URL/cudns")" = 401 ]
check "invalid token → 401"         [ "$(code -H 'Authorization: Bearer garbage' "$URL/cudns")" = 401 ]
check "spoofed identity headers → 401" [ "$(code -H 'X-Remote-User: system:admin' -H 'X-Remote-Group: system:masters' "$URL/cudns")" = 401 ]
check "health needs no token"       [ "$(code "https://localhost:$PORT/healthz")" = 200 ]

echo "== BFF authorisation"
check "user with no role → 403"     [ "$(code -H "$NOBODY" "$URL/cudns")" = 403 ]
check "viewer can read"             [ "$(code -H "$VIEWER" "$URL/cudns")" = 200 ]
check "viewer cannot write"         [ "$(code -X POST -H "$VIEWER" -H 'Content-Type: application/json' -d '{}' "$URL/vpcvms")" = 403 ]
check "admin can read"              [ "$(code -H "$ADMIN" "$URL/cudns")" = 200 ]
check "oversized body → 413"        [ "$(head -c 2097152 /dev/zero | tr '\0' 'a' | curl -sk -o /dev/null -w '%{http_code}' --max-time 15 -X POST -H "$ADMIN" -H 'Content-Type: application/json' --data-binary @- "$URL/vpcvms")" = 413 ]
check "nosniff header"              sh -c "curl -sk -D - -o /dev/null -H '$ADMIN' '$URL/cudns' | grep -qi '^x-content-type-options: nosniff'"

echo "== Cluster RBAC"
check "namespace users cannot create gateways" [ "$(k auth can-i create vpcnetworkgateways.vpc.rovs.ibm.com -n nrt-e2e-sec --as=system:serviceaccount:nrt-e2e-sec:nobody)" = no ]
check "namespace users cannot create VMs"      [ "$(k auth can-i create vpcvirtualmachines.vpc.rovs.ibm.com -n nrt-e2e-sec --as=system:serviceaccount:nrt-e2e-sec:nobody)" = no ]
check "BFF cannot read secrets cluster-wide"   [ "$(k auth can-i list secrets -A --as=system:serviceaccount:$APP:rovs-vpc-cni-lite-bff)" = no ]
check "operator cannot read secrets cluster-wide" [ "$(k auth can-i list secrets -A --as=system:serviceaccount:$APP:rovs-vpc-cni-lite)" = no ]

echo "== Network policy"
if [ -z "$(k -n "$APP" get endpoints rovs-vpc-cni-lite-bff -o jsonpath='{.subsets[*].addresses[*].ip}' 2>/dev/null)" ]; then
  echo "SKIP  BFF has no ready pod, so reachability proves nothing"
else
k -n nrt-e2e-sec run probe --image=registry.access.redhat.com/ubi9/ubi-minimal --restart=Never --command -- \
  curl -sk -o /dev/null -w '%{http_code}' --max-time 10 "https://rovs-vpc-cni-lite-bff.$APP.svc:8443/healthz" >/dev/null 2>&1
wait_for 120 sh -c "oc --context '$CTX' -n nrt-e2e-sec get pod probe -o jsonpath='{.status.phase}' | grep -qE 'Succeeded|Failed'"
check "BFF unreachable from another namespace" sh -c "[ \"\$(oc --context '$CTX' -n nrt-e2e-sec logs probe)\" = 000 ]"
fi

echo "== Router pod"
GW=$(k get vng -A -o jsonpath='{range .items[0]}{.metadata.namespace}/{.metadata.name}{end}' 2>/dev/null)
if [ -n "$GW" ]; then
  POD="vng-${GW#*/}"
  check "router uses the router SCC"  sh -c "oc --context '$CTX' -n ${GW%/*} get pod $POD -o jsonpath='{.metadata.annotations.openshift\.io/scc}' | grep -qx rovs-vpc-cni-lite-router"
  check "router container unprivileged" sh -c "! oc --context '$CTX' -n ${GW%/*} get pod $POD -o jsonpath='{.spec.containers[*].securityContext.privileged}' | grep -q true"
else
  echo "SKIP  router pod checks (no gateway exists)"
fi

echo "== Cross-team safety"
export DEFAULT_SG DEFAULT_ACL PGW_ID  # read by localnet_cudn in lib.sh

# bff <method> <path> [json]: the response body, then the HTTP status on the last line.
bff() {
  local args=(-sk -w '\n%{http_code}' --max-time 30 -X "$1" -H "$ADMIN")
  [ -n "${3:-}" ] && args+=(-H 'Content-Type: application/json' -d "$3")
  curl "${args[@]}" "$URL$2"
}
# said <bff output> <status> <text>: the status matches and the body contains the text.
said() { [ "$(printf '%s\n' "$1" | tail -1)" = "$2" ] && printf '%s\n' "$1" | grep -q -- "$3"; }
json_id() { python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])' 2>/dev/null; }
# unbound <floating IP id>: the floating IP has no target.
unbound() { ibmcloud is floating-ip "$1" --output json | python3 -c 'import json,sys; sys.exit(1 if json.load(sys.stdin).get("target") else 0)'; }
field_is() { [ "$(k "${@:3}" -o jsonpath="$2")" = "$1" ]; }  # field_is <value> <jsonpath> <get args...>
msg_has() { k "${@:2}" -o jsonpath='{.status.message}' | grep -q -- "$1"; }  # msg_has <text> <get args...>

# Refuse to start if the throwaway address block or VLAN is in use.
if ibmcloud is subnets --vpc "$VPC_ID" --output json | grep -q "\"$SEC_CIDR\"" \
  || k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$SEC_VLAN\""; then
  echo "FAIL  $SEC_CIDR or VLAN $SEC_VLAN is in use; set SEC_CIDR and SEC_VLAN"; FAILED=$((FAILED + 1))
else
T2_VNI=$(k -n nrt-e2e-t2 get vng nrt-e2e-t2-gw -o jsonpath='{.status.uplinkVNIID}' 2>/dev/null)

# X1: a cluster network needs named namespaces.
R=$(bff POST /cudns '{"name":"nrt-e2e-sec-x1","topology":"Layer2","role":"Secondary"}')
x1() { said "$R" 400 'at least one target namespace is required' && ! k get clusteruserdefinednetworks.k8s.ovn.org nrt-e2e-sec-x1; }
check "X1 BFF refuses a cluster network with no namespaces" x1

# X2: Primary only on namespaces made for it.
R=$(bff POST /cudns '{"name":"nrt-e2e-sec-x2","topology":"Layer2","role":"Primary","cidr":"10.97.0.0/24","target_namespaces":["nrt-e2e-sec"]}')
check "X2 BFF refuses a Primary network on an existing namespace" said "$R" 400 nrt-e2e-sec

# X3: an untagged unbound floating IP is hidden and cannot be bound.
X3_FIP=$(ibmcloud is floating-ip-reserve nrt-e2e-sec-fip --zone "$ZONE" --resource-group-id "$RG_ID" --output json 2>/dev/null | json_id)
if [ -n "$X3_FIP" ] && [ -n "$T2_VNI" ]; then
  x3() {
    ! curl -sk --max-time 30 -H "$ADMIN" "$URL/floating-ips" | grep -q "$X3_FIP" \
      && said "$(bff GET "/floating-ips/$X3_FIP")" 404 '' \
      && said "$(bff PATCH "/floating-ips/$X3_FIP" "{\"target_id\":\"$T2_VNI\"}")" 404 '' \
      && unbound "$X3_FIP"
  }
  check "X3 untagged unbound floating IP is hidden and cannot be bound" x3
else
  echo "FAIL  X3 could not set up (floating IP '$X3_FIP', t2 uplink VNI '$T2_VNI')"; FAILED=$((FAILED + 1))
fi

# X4: an untagged public address range cannot be deleted from the console.
X4_PAR=$(ibmcloud is public-address-range-create nrt-e2e-sec-par --ipv4-address-count 1 --vpc "$VPC_ID" --zone "$ZONE" --resource-group-id "$RG_ID" --output json 2>/dev/null | json_id)
if [ -n "$X4_PAR" ]; then
  x4() { said "$(bff DELETE "/pars/$X4_PAR")" 404 '' && ibmcloud is public-address-range "$X4_PAR" --output json >/dev/null; }
  check "X4 BFF refuses to delete an untagged range" x4
else
  echo "FAIL  X4 could not create the range"; FAILED=$((FAILED + 1))
fi

# X5: a FloatingIP resource naming an untagged floating IP fails and leaves it.
if [ -n "$X3_FIP" ] && [ -n "$T2_VNI" ]; then
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FloatingIP
metadata: {name: nrt-e2e-sec-x5, namespace: nrt-e2e-sec}
spec: {zone: $ZONE, name: nrt-e2e-sec-fip, vniID: $T2_VNI}
EOF
  wait_for 120 field_is Failed '{.status.syncStatus}' -n nrt-e2e-sec get floatingips.vpc.rovs.ibm.com nrt-e2e-sec-x5
  k -n nrt-e2e-sec delete floatingips.vpc.rovs.ibm.com nrt-e2e-sec-x5 --wait=true --timeout=120s >/dev/null 2>&1
  check "X5 FloatingIP resource leaves an untagged floating IP intact" unbound "$X3_FIP"
else
  echo "FAIL  X5 needs the X3 floating IP and the t2 uplink VNI"; FAILED=$((FAILED + 1))
fi

# X6: a VPCSubnet in another VPC fails and makes no subnet.
k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSubnet
metadata: {name: nrt-e2e-sec-x6, namespace: nrt-e2e-sec}
spec: {vpcID: r010-00000000-0000-0000-0000-000000000000, zone: $ZONE, ipv4CIDRBlock: $SEC_CIDR}
EOF
wait_for 120 field_is Failed '{.status.syncStatus}' -n nrt-e2e-sec get vpcsubnets.vpc.rovs.ibm.com nrt-e2e-sec-x6
x6() {
  msg_has "is not this cluster's VPC" -n nrt-e2e-sec get vpcsubnets.vpc.rovs.ibm.com nrt-e2e-sec-x6 \
    && ! ibmcloud is subnets --vpc "$VPC_ID" --output json | grep -q "\"name\": \"rovs-$CLUSTER_ID-vsn-"
}
check "X6 VPCSubnet with another VPC ID fails" x6

# X7: deleting a network leaves a subnet that a CLI user made.
X7_CLI_SUBNET=$(ibmcloud is subnet-create nrt-e2e-sec-cli "$VPC_ID" --zone "$ZONE" --ipv4-cidr-block "$SEC_CIDR" --resource-group-id "$RG_ID" --output json 2>/dev/null | json_id)
if [ -n "$X7_CLI_SUBNET" ]; then
  localnet_cudn nrt-e2e-sec-x7 nrt-e2e-sec "$SEC_VLAN" "$SEC_CIDR2" | k apply -f - >/dev/null
  wait_for 600 field_is available '{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-status}' get clusteruserdefinednetworks.k8s.ovn.org nrt-e2e-sec-x7
  X7_OP_SUBNET=$(k get clusteruserdefinednetworks.k8s.ovn.org nrt-e2e-sec-x7 -o jsonpath='{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-id}')
  k annotate clusteruserdefinednetworks.k8s.ovn.org nrt-e2e-sec-x7 "vpc.rovs.ibm.com/subnet-id=$X7_CLI_SUBNET" --overwrite >/dev/null
  k delete clusteruserdefinednetworks.k8s.ovn.org nrt-e2e-sec-x7 --wait=true --timeout=300s >/dev/null 2>&1
  x7() {
    [ "$(ibmcloud is subnet "$X7_CLI_SUBNET" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["status"])')" = available ] \
      && k get events -A --field-selector reason=SubnetLeft | grep -q nrt-e2e-sec-x7
  }
  check "X7 network delete leaves a CLI subnet" x7
else
  echo "FAIL  X7 could not make the CLI subnet"; FAILED=$((FAILED + 1))
fi

# X8: a gateway naming an untagged range fails and builds nothing.
if [ -n "$X4_PAR" ]; then
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: nrt-e2e-sec-x8, namespace: nrt-e2e-t2}
spec:
  uplink:
    network: nrt-e2e-t2-vlan311
    publicAddressRange: {enabled: true, id: $X4_PAR}
  networks:
    - {name: nrt-e2e-t2-l2, kind: ClusterUserDefinedNetwork, address: 10.96.0.1/24}
EOF
  wait_for 120 field_is Error '{.status.phase}' -n nrt-e2e-t2 get vng nrt-e2e-sec-x8
  x8() { msg_has 'is not tagged for this cluster' -n nrt-e2e-t2 get vng nrt-e2e-sec-x8 && ! k -n nrt-e2e-t2 get pod vng-nrt-e2e-sec-x8; }
  check "X8 gateway naming an untagged range fails" x8
else
  echo "FAIL  X8 needs the X4 range"; FAILED=$((FAILED + 1))
fi

# X9: a gateway naming a network that is not in its namespace fails.
k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: nrt-e2e-sec-x9, namespace: nrt-e2e-sec}
spec:
  networks:
    - {name: nrt-e2e-t2-l2, kind: ClusterUserDefinedNetwork, address: 10.95.0.1/24}
EOF
wait_for 120 field_is Error '{.status.phase}' -n nrt-e2e-sec get vng nrt-e2e-sec-x9
x9() { msg_has 'not available in namespace `nrt-e2e-sec`' -n nrt-e2e-sec get vng nrt-e2e-sec-x9 && ! k -n nrt-e2e-sec get pod vng-nrt-e2e-sec-x9; }
check "X9 gateway naming a network in another namespace fails" x9
fi

# X10: a namespace editor cannot steer the gateway's dnsmasq. Uses the run.sh
# T12 gateway: segment a is net2 on its router.
T12NS=nrt-e2e-t12 T12POD=vng-nrt-e2e-t12-gw T12CM=nrt-e2e-t12-gw-dnsmasq
EDITOR=system:serviceaccount:$T12NS:nrt-e2e-sec-editor
t12x() { k -n "$T12NS" exec "$T12POD" -c gateway -- "$@"; }
t12_uid() { k -n "$T12NS" get pod "$T12POD" -o jsonpath='{.metadata.uid}'; }
cm_conf() { k -n "$T12NS" get configmap "$T12CM" -o jsonpath='{.data.net2\.conf}'; }
# X10_SCRATCH runs the router's own supervisor on a scratch copy holding the
# lines an editor might inject, on an interface that does not exist, and prints
# what it refused. It touches neither the real config nor a real segment.
# shellcheck disable=SC2016  # expands inside the router, not here
X10_SCRATCH='S=/tmp/nrt-e2e-sec-x10; mkdir -p $S/cm $S/run
printf "interface=net99\nbind-interfaces\ndhcp-script=/usr/bin/touch\nconf-dir=$S/cm\n" > $S/cm/net99.conf
GW_CM_DIR=$S/cm GW_RUN_DIR=$S/run gw-dhcpd net99 >/dev/null 2>&1 &
sleep 4
cat $S/run/net99/conf-rejected 2>/dev/null
[ -e $S/run/net99/dnsmasq.child ] && echo STARTED
kill $! 2>/dev/null; wait 2>/dev/null
find $S -delete'
if ! k -n "$T12NS" get configmap "$T12CM" >/dev/null 2>&1; then
  echo "FAIL  X10 needs the run.sh up T12 gateway and its ConfigMap $T12CM"; FAILED=$((FAILED + 1))
else
  k -n "$T12NS" create sa nrt-e2e-sec-editor >/dev/null 2>&1
  k -n "$T12NS" create rolebinding nrt-e2e-sec-editor --clusterrole=edit --serviceaccount="$T12NS:nrt-e2e-sec-editor" >/dev/null 2>&1
  X10_UID=$(t12_uid)
  X10_ORIG=$(cm_conf)
  X10_BAD=$(printf '%s\ndhcp-script=/usr/bin/touch\nconf-dir=/tmp/nrt-e2e-sec-x10.d\n' "$X10_ORIG")
  if k -n "$T12NS" --as="$EDITOR" patch configmap "$T12CM" --type=merge \
       -p "$(python3 -c 'import json,sys;print(json.dumps({"data":{"net2.conf":sys.argv[1]}}))' "$X10_BAD")" >/dev/null 2>&1; then
    echo "NOTE  X10 a namespace editor could write $T12CM"
  else
    echo "NOTE  X10 a namespace editor could not write $T12CM"
  fi
  # Did the edit reach the pod before the operator put the ConfigMap back? The
  # kubelet delivers ConfigMap changes about once a minute, so usually not.
  X10_SEEN=0
  for _ in $(seq 1 45); do
    t12x grep -q '^dhcp-script=' /etc/gw/net2.conf 2>/dev/null && { X10_SEEN=1; break; }
    sleep 2
  done
  [ "$X10_SEEN" = 1 ] && echo "NOTE  X10 the edited config reached the router" \
    || echo "NOTE  X10 the edited config never reached the router; X10c checks the router's refusal directly"
  x10a() { [ -n "$X10_ORIG" ] && [ "$(cm_conf)" = "$X10_ORIG" ]; }
  check "X10a operator puts the ConfigMap back" wait_for 120 x10a
  x10b() { t12x test -s /run/gw/net2/dnsmasq.conf && ! t12x grep -Eq '^(dhcp-script|conf-dir)=' /run/gw/net2/dnsmasq.conf; }
  check "X10b running dnsmasq has no injected lines" x10b
  X10_OUT=$(t12x bash -c "$X10_SCRATCH")
  x10c() {
    printf '%s\n' "$X10_OUT" | grep -q 'line not allowed: dhcp-script=' \
      && printf '%s\n' "$X10_OUT" | grep -q 'line not allowed: conf-dir=' \
      && ! printf '%s\n' "$X10_OUT" | grep -qx STARTED
  }
  check "X10c router refuses dhcp-script and conf-dir lines" x10c

  # The old build read DHCP bindings from this annotation; an editor can write it.
  X10_MAC=02:00:00:12:0a:99
  if k -n "$T12NS" --as="$EDITOR" annotate virtualmachines.kubevirt.io nrt-e2e-t12-dhcp --overwrite \
       "vpc.rovs.ibm.com/network-interfaces=[{\"networkName\":\"nrt-e2e-t12-a\",\"macAddress\":\"$X10_MAC\",\"reservedIp\":\"10.81.0.99\"}]" >/dev/null 2>&1; then
    echo "NOTE  X10 a namespace editor annotated the VM"
  else
    echo "NOTE  X10 a namespace editor could not annotate the VM; annotating as admin"
    k -n "$T12NS" annotate virtualmachines.kubevirt.io nrt-e2e-t12-dhcp --overwrite \
      "vpc.rovs.ibm.com/network-interfaces=[{\"networkName\":\"nrt-e2e-t12-a\",\"macAddress\":\"$X10_MAC\",\"reservedIp\":\"10.81.0.99\"}]" >/dev/null 2>&1
  fi
  sleep 90
  x10d() {
    ! k -n "$T12NS" get configmap "$T12CM" -o jsonpath='{.data.net2\.hosts}' | grep -qi "$X10_MAC" \
      && t12x test -e /run/gw/net2/hosts.d/hosts \
      && ! t12x grep -qi "$X10_MAC" /run/gw/net2/hosts.d/hosts
  }
  check "X10d VM annotation adds no binding" x10d
  x10e() { [ -n "$X10_UID" ] && [ "$(t12_uid)" = "$X10_UID" ]; }
  check "X10e router pod not recreated" x10e
fi

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" -eq 0 ]
