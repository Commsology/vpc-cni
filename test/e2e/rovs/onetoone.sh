#!/bin/bash
# Scenario T13: one-to-one NAT from the gateway's public address range
# (docs/superpowers/specs/2026-10-21-one-to-one-nat-design.md).
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/onetoone.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-t13*. One HA gateway with a /29 public
# address range, a Layer2 network behind it, a server VM that gets its own public
# address and a client VM that shares the gateway's. Needs the build with
# spec.nat.oneToOne deployed (CRD and operator). The range is billable; `down` removes it.
#
#   from outside: ping and TCP on two ports reach the mapped VM
#   from the VMs: the address a "what is my address" service sees
#   after a pod kill: both still hold
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
T13_CIDR=${T13_CIDR:-10.250.3.192/26}
T13_VLAN=${T13_VLAN:-317}
NS=nrt-e2e-t13
GW=nrt-e2e-t13-gw
UPLINK=nrt-e2e-t13-vlan$T13_VLAN
L2=nrt-e2e-t13-l2
CLIENT=nrt-e2e-t13-client
SERVER=nrt-e2e-t13-server
SEG_GW=10.98.0.1
SEG_NET=10.98.0.0/24
SERVER_IP=10.98.0.20
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C t13 -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_SG DEFAULT_ACL PGW_ID  # read by localnet_cudn in lib.sh

sg_id() { ibmcloud is security-groups --output json | python3 -c "import json,sys;print(next((s['id'] for s in json.load(sys.stdin) if s['name']=='$1'),''))"; }
sg_create() { # inbound ping and TCP 8080-9090 from anywhere, all outbound
  local id; id=$(ibmcloud is security-group-create nrt-e2e-t13-uplink "$VPC_ID" --resource-group-id "$RG_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])')
  ibmcloud is security-group-rule-add "$id" inbound tcp --port-min 8080 --port-max 9090 --remote 0.0.0.0/0 >/dev/null
  ibmcloud is security-group-rule-add "$id" inbound icmp --icmp-type 8 --remote 0.0.0.0/0 >/dev/null
  ibmcloud is security-group-rule-add "$id" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null
  echo "$id"
}

# The guest reports the address a public service sees, every 5 s. It asks 1.1.1.1 by
# address: the VPC name servers do not answer a source that is a public address. gzip keeps the
# cloud-init data under the 2048 byte limit of the admission webhook.
myip_extra() {
  local b64; b64=$(cat <<'EOF' | gzip -9n | base64 | tr -d '\n'
#!/bin/bash
while :; do
  a=$(curl -s -m 5 https://1.1.1.1/cdn-cgi/trace | sed -n 's/^ip=//p')
  echo "E2E $(date -u +%T) myip ${a:-none}" > /dev/ttyS0
  sleep 5
done
EOF
)
  echo "                  - [sh, -c, 'echo $b64 | base64 -d | gunzip > /usr/local/bin/t13-myip && chmod +x /usr/local/bin/t13-myip && nohup /usr/local/bin/t13-myip >/dev/null 2>&1 &']"
}

gateway_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink: {network: $UPLINK, namespace: $NS, securityGroupIDs: ["$SG"], publicAddressRange: {enabled: true, prefixLength: 29}}
  highAvailability: {mode: ActiveStandby, failback: Manual}
  networks: [{name: $L2, kind: ClusterUserDefinedNetwork, address: $SEG_GW/24}]
  nat:
    snat: [{source: $SEG_NET, priority: 100}]
EOF
}

jp() { k -n "$NS" get vng "$GW" -o jsonpath="$1"; }
active() { jp '{.status.highAvailability.activeMember}'; }
pod_uids() { k -n "$NS" get pod "$(pod_of 0)" "$(pod_of 1)" -o jsonpath='{range .items[*]}{.metadata.uid}{" "}{end}' 2>/dev/null; }
# pods_replaced <old uids>: both member pods exist and none has an old uid.
pods_replaced() {
  local now u; now=$(pod_uids)
  [ "$(echo "$now" | wc -w | tr -d ' ')" = 2 ] || return 1
  for u in $1; do case " $now " in *" $u "*) return 1 ;; esac; done
}
pod_of() { if [ "$1" = 0 ]; then echo "vng-$GW"; else echo "vngb-$GW"; fi; }
gw_ok() { [ "$(jp '{.status.phase}')" = Ready ] && [ "$(jp '{.status.highAvailability.standbyReady}')" = true ]; }
# recovery_kind <old active> <active now> <old pod uid> <pod uid now>: how the pair recovered
# after the active pod was killed. "failover": the other member is active. "restart": the same
# member is active again in a new pod before the operator recorded a failover (issue #409).
# Anything else is no recovery yet (exit 1).
recovery_kind() {
  if [ -n "$2" ] && [ "$2" != "$1" ]; then echo failover
  elif [ -n "$2" ] && [ -n "$4" ] && [ "$4" != "$3" ]; then echo restart
  else return 1
  fi
}
active_uid() { k -n "$NS" get pod "$(pod_of "$1")" -o jsonpath='{.metadata.uid}' 2>/dev/null; }
recovered_from() { recovery_kind "$1" "$(active)" "$2" "$(active_uid "$1")" >/dev/null; }
par() { jp '{.status.publicAddressRangeCIDR}'; }
base_addr() { par | cut -d/ -f1; }
# mapped_addr: the second address of the range (the base address stays the shared one).
mapped_addr() { python3 -c "import ipaddress as i;print(i.ip_network('$(par)', strict=False)[2])"; }
# myip <vm>: the last address the guest saw.
myip() { probe_log "$NS" "$1" | tr -d '\r' | awk '$3=="myip" {a=$4} END {print a}'; }
# reports <vm> <address>: the guest's last "what is my address" answer is that address.
reports() { [ "$(myip "$1")" = "$2" ]; }
pingok() { if [ "$(uname)" = Darwin ]; then ping -c 2 -W 3000 "$1"; else ping -c 2 -W 3 "$1"; fi; }
fetch() { curl -sS -m 5 -o /dev/null -w '%{http_code}' "http://$1:$2/" | grep -qx 200; }

up() {
  k get crd vpcnetworkgateways.vpc.rovs.ibm.com -o jsonpath='{.spec.versions[*].schema.openAPIV3Schema.properties.spec.properties.nat.properties}' | grep -q oneToOne \
    || { echo "the build with spec.nat.oneToOne is not deployed"; exit 2; }
  SG=$(sg_id nrt-e2e-t13-uplink); [ -n "$SG" ] || SG=$(sg_create)
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$T13_CIDR');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$T13_CIDR overlaps existing subnet: $clash"; exit 2; }
  ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$T13_VLAN\"" || { echo "VLAN $T13_VLAN is in use"; exit 2; }
  { ns $NS; echo ---; localnet_cudn $UPLINK $NS $T13_VLAN "$T13_CIDR"; echo ---; l2_cudn $L2 $NS; echo ---
    gateway_yaml; echo ---
    vm $CLIENT $NS "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"10.98.0.10\", prefixLength: 24, gateway: \"$SEG_GW\"}}" "$SEG_GW" "" "$(myip_extra)" no; echo ---
    vm $SERVER $NS "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"$SERVER_IP\", prefixLength: 24, gateway: \"$SEG_GW\"}}" "1.1.1.1" "" "$(serve_ports 8080 9090)
$(myip_extra)" no
  } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $UPLINK -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "uplink subnet never became available"; exit 1; }
  wait_for 1800 gw_ok || { echo "gateway never reached Ready with a standby"; exit 1; }
  wait_for 600 sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.publicAddressRangeCIDR}')\" ]" || { echo "no public address range"; exit 1; }
  wait_for 1800 sh -c "oc --context '$CTX' -n $NS get vvm $CLIENT $SERVER -o jsonpath='{range .items[*]}{.status.phase}{\"\\n\"}{end}' | grep -c Ready | grep -qx 2" || { echo "VMs never became Ready"; exit 1; }
  echo "gateway $GW is Ready: public address range $(par), active member $(active)"
}

run_checks() {
  [ -n "$(par)" ] || { echo "run up first"; exit 2; }
  local base ext; base=$(base_addr); ext=$(mapped_addr)
  echo "== before the mapping: shared address $base, VM would get $ext"
  check "T13 the server VM reports the shared address"  wait_for 300 reports $SERVER "$base"
  check "T13 the shared address does not reach the server" sh -c "! curl -sS -m 5 -o /dev/null http://$base:8080/"

  echo "== T13 the mapping"
  local old; old=$(pod_uids)
  k -n "$NS" patch vng "$GW" --type=merge -p "{\"spec\":{\"nat\":{\"oneToOne\":[{\"externalAddress\":\"$ext\",\"internalAddress\":\"$SERVER_IP\"}]}}}" >/dev/null
  # The new address is bound to the uplink, so both pods are rebuilt (one at a time).
  check "T13 both pods are rebuilt with the address bound" wait_for 1200 pods_replaced "$old"
  check "T13 the gateway is Ready again after the change" wait_for 900 gw_ok
  check "T13 the gateway warns that no firewall limits the mapping" wait_for 120 sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get events --field-selector reason=OneToOneOpen -o name)\" ]"
  check "T13 ping to the public address is answered"      wait_for 120 pingok "$ext"
  check "T13 TCP 8080 to the public address reaches the VM" wait_for 120 fetch "$ext" 8080
  check "T13 TCP 9090 (no port forward) reaches the VM"   wait_for 120 fetch "$ext" 9090
  check "T13 the server VM now reports its own address"   wait_for 300 reports $SERVER "$ext"
  check "T13 the client VM still reports the shared address" reports $CLIENT "$base"
  check "T13 the shared address still does not reach the server" sh -c "! curl -sS -m 5 -o /dev/null http://$base:8080/"

  echo "== T13 a bad entry stops the change"
  k -n "$NS" patch vng "$GW" --type=merge -p "{\"spec\":{\"nat\":{\"oneToOne\":[{\"externalAddress\":\"$base\",\"internalAddress\":\"$SERVER_IP\"}]}}}" >/dev/null
  check "T13 the base address is refused with a message" wait_for 120 sh -c "oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.conditions[*].message}' | grep -q 'base address'"
  check "T13 the working mapping still serves meanwhile" fetch "$ext" 8080
  k -n "$NS" patch vng "$GW" --type=merge -p "{\"spec\":{\"nat\":{\"oneToOne\":[{\"externalAddress\":\"$ext\",\"internalAddress\":\"$SERVER_IP\"}]}}}" >/dev/null
  check "T13 the gateway is Ready again" wait_for 900 gw_ok

  echo "== T13 pod kill"
  local a uid; a=$(active); uid=$(active_uid "$a")
  k -n "$NS" delete pod "$(pod_of "$a")" --grace-period=0 --force >/dev/null 2>&1
  check "T13 the pair recovers (the other member takes over, or the same member restarts)" wait_for 120 recovered_from "$a" "$uid"
  check "T13 the public address answers a ping again"    wait_for 120 pingok "$ext"
  check "T13 TCP 9090 reaches the VM again"              wait_for 120 fetch "$ext" 9090
  check "T13 the server VM still reports its own address" wait_for 300 reports $SERVER "$ext"
  check "T13 the pair is Ready again"                    wait_for 900 gw_ok

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k -n "$NS" delete vng "$GW" --ignore-not-found --wait=true --timeout=900s
  k -n "$NS" delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the networks"; exit 1; }
  k delete clusteruserdefinednetwork $UPLINK $L2 --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  local sg; sg=$(sg_id nrt-e2e-t13-uplink); [ -z "$sg" ] || ibmcloud is security-group-delete "$sg" -f >/dev/null
  echo "leftovers named nrt-e2e-t13:"
  for what in floating-ips subnets virtual-network-interfaces public-address-ranges; do
    ibmcloud is "$what" --output json | python3 -c "import json,sys;[print(sys.argv[1],x['name'],x['id']) for x in json.load(sys.stdin) if 'nrt-e2e-t13' in x.get('name','')]" "$what"
  done
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) (up) && run_checks; rc=$?; down; exit $rc ;;  # up in a subshell: its exit 1 must not skip down
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
