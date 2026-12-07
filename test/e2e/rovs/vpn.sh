#!/bin/bash
# Scenario T14: site VPN, managed provider (docs/superpowers/plans/archive/2026-10-21-site-vpn-managed.md).
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/vpn.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-vpn*. The other site is a second small VPC
# (nrt-e2e-vpn-peer) with its own IBM VPN gateway and one VM, so no VPN software has to be
# configured by hand. Billed while it exists: two VPN gateways, their connections and one
# floating IP. `down` removes all of it. MODE=policy runs the policy-mode variant (no routes,
# the connection carries the two address lists); it keeps its own state file.
#
#   up    peer VPC, VM and VPN gateway; a VPCSiteVPN in route mode; a LocalNet VM; the peer's
#         connection and routes
#   check route mode up; ping both ways; the generated names; a second route-mode VPN in the
#         zone is refused; a connection to an unreachable peer does not hold back the other;
#         disable then enable with the routes following; delete leaves nothing
#   down  everything above, then a list of anything named nrt-e2e-vpn that is left
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
MODE=${MODE:-route}                           # route (the default) or policy
case $MODE in route | policy) ;; *) echo "MODE must be route or policy"; exit 2 ;; esac
ZONE=${ZONE:-eu-de-3}
VPN_GW_CIDR=${VPN_GW_CIDR:-10.250.3.0/28}     # the VPN gateway's own subnet
VPN_GW2_CIDR=${VPN_GW2_CIDR:-10.250.3.16/28}  # a second one, for the "zone is taken" check
VPN_NET=${VPN_NET:-10.250.3.64/26}            # the LocalNet the VM lives on
VPN_VLAN=${VPN_VLAN:-318}
PEER_PREFIX=${PEER_PREFIX:-10.99.0.0/16}
PEER_NET=${PEER_NET:-10.99.0.0/24}
PEER_GW_CIDR=${PEER_GW_CIDR:-10.99.1.0/28}
PEER_ZONE=${PEER_ZONE:-$ZONE}               # the zone of the peer site, when the peer VPC is in another zone than the cluster
EXTRA_PING=${EXTRA_PING:-}                    # more addresses the VM pings (a trace test names one reached another way)
PEER_VPC_ID=${PEER_VPC_ID:-}                  # use this existing VPC as the peer site; down leaves the VPC itself in place
NS=nrt-e2e-vpn
VPN=nrt-e2e-vpn-hq
VPN2=nrt-e2e-vpn-second
PEER_VPC_NAME=nrt-e2e-vpn-peer
PEER_VSI=nrt-e2e-vpn-peer-vm
PEER_GW=nrt-e2e-vpn-peer-gw
NET=nrt-e2e-vpn-net
VM=nrt-e2e-vpn-vm
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C vpn -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")
# VPC accepts only an RSA key for a VM, so the peer VM has its own.
[ -f "$WORK/vpn-peer-key" ] || ssh-keygen -q -t rsa -b 3072 -N '' -C vpn-peer -f "$WORK/vpn-peer-key"
[ -f "$WORK/vpn-psk" ] || { openssl rand -hex 24 > "$WORK/vpn-psk"; chmod 600 "$WORK/vpn-psk"; }
PSK=$(cat "$WORK/vpn-psk")
STATE="$WORK/vpn.state"; [ "$MODE" = route ] || STATE="$WORK/vpn-$MODE.state"   # values found during `up`, read again by `check` and `down`
save() { grep -v "^$1=" "$STATE" 2>/dev/null > "$STATE.tmp"; echo "$1=$2" >> "$STATE.tmp"; mv "$STATE.tmp" "$STATE"; }
[ -f "$STATE" ] && . "$STATE"

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }

pj() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
jp() { k -n "$NS" get vsv "$VPN" -o jsonpath="$1"; }
ssh_peer() { ssh -i "$WORK/vpn-peer-key" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o LogLevel=ERROR "ubuntu@$PEER_FIP" "$@"; }

# ── names of what the operator makes, to find them in VPC ──
local_vpn_gateways() { ibmcloud is vpn-gateways --output json | python3 -c "import json,sys;[print(g['id'],g['name']) for g in json.load(sys.stdin) if '-vpngw-$NS-' in g['name']]"; }
one_gateway() { [ "$(local_vpn_gateways | wc -l | tr -d ' ')" = 1 ]; }
no_gateway() { [ -z "$(local_vpn_gateways)" ]; }
has_gateway() { [ -n "$(local_vpn_gateways)" ]; }
has_generated_route() { local_routes | grep -q 'rovs-.*-vpnr-'; }
no_key_in_vsv() { ! k -n "$NS" get vsv "$VPN" -o yaml | grep -q "$PSK"; }
conn_msg_has() { k -n "$NS" get vsv "$VPN" -o jsonpath="{.status.connections[?(@.name==\"$1\")].message}" | grep -q "$2"; }
conn_has_id() { [ -n "$(jp "{.status.connections[?(@.name==\"$1\")].id}")" ]; }
conn_not_up() { [ "$(conn_state "$1")" != Up ]; }
conn_names_are() { [ "$(jp '{.status.connections[*].name}')" = "$1" ]; }
second_failed() { [ "$(k -n "$NS" get vsv "$VPN2" -o jsonpath='{.status.phase}')" = Failed ]; }
second_names_first() { k -n "$NS" get vsv "$VPN2" -o jsonpath='{.status.message}' | grep -q "vpngw-$NS-"; }  # the generated name shortens the object name, so match the namespace part only
has_public_ip() { local ip; ip=$(jp '{.status.publicIPs[0]}'); [ -n "$ip" ] && [ "$ip" != 0.0.0.0 ]; }
local_routes() { # name and next hop of the routes this scenario made in the default routing table
  local rt; rt=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_routing_table"]["id"]')
  ibmcloud is vpc-routing-table-routes "$VPC_ID" "$rt" --output json | pj '"\n".join(r["name"]+" "+r["destination"] for r in d if "-vpnr-" in r["name"])'
}

sg_id() { ibmcloud is security-groups --output json | python3 -c "import json,sys;print(next((s['id'] for s in json.load(sys.stdin) if s['name']=='$1'),''))"; }

# ── the peer site ──
peer_up() {
  local vpc sg subnet gwsub key img
  if [ -n "$PEER_VPC_ID" ]; then
    vpc=$PEER_VPC_ID  # an existing VPC: its address ranges must already hold PEER_NET and PEER_GW_CIDR
    save PEER_VPC "$vpc"
  else
    vpc=$(ibmcloud is vpc-create "$PEER_VPC_NAME" --address-prefix-management manual --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
    save PEER_VPC "$vpc"
    save PEER_VPC_OWN 1
    ibmcloud is vpc-address-prefix-create nrt-e2e-vpn-peer-prefix "$vpc" "$PEER_ZONE" "$PEER_PREFIX" >/dev/null || return 1
  fi
  subnet=$(ibmcloud is subnet-create nrt-e2e-vpn-peer-net "$vpc" --zone "$PEER_ZONE" --ipv4-cidr-block "$PEER_NET" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  gwsub=$(ibmcloud is subnet-create nrt-e2e-vpn-peer-gw "$vpc" --zone "$PEER_ZONE" --ipv4-cidr-block "$PEER_GW_CIDR" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  sg=$(ibmcloud is security-group-create nrt-e2e-vpn-peer "$vpc" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  local me; me=$(curl -s -m 8 https://api.ipify.org)
  ibmcloud is security-group-rule-add "$sg" inbound tcp --port-min 22 --port-max 22 --remote "${me:-0.0.0.0}/32" >/dev/null
  ibmcloud is security-group-rule-add "$sg" inbound icmp --icmp-type 8 --remote "$VPN_NET" >/dev/null
  ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null
  key=$(ibmcloud is key-create nrt-e2e-vpn-key @"$WORK/vpn-peer-key.pub" --output json | pj 'd["id"]') || return 1
  save PEER_KEY "$key"
  img=$(ibmcloud is images --visibility public --output json | python3 -c "import json,sys;print(next(i['id'] for i in json.load(sys.stdin) if i['name'].startswith('ibm-ubuntu-24-04') and 'amd64' in i['name'] and i['status']=='available'))")
  local inst vni
  inst=$(ibmcloud is instance-create "$PEER_VSI" "$vpc" "$PEER_ZONE" cx2-2x4 "$subnet" --image "$img" --keys "$key" --sgs "$sg" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["primary_network_attachment"]["virtual_network_interface"]["id"]') || return 1
  save PEER_VSI_ID "${inst% *}"
  vni=${inst#* }
  ibmcloud is floating-ip-reserve nrt-e2e-vpn-peer-fip --vni "$vni" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["address"]' > "$WORK/peer-fip" || return 1
  save PEER_FIP_ID "$(cut -d' ' -f1 < "$WORK/peer-fip")"; save PEER_FIP "$(cut -d' ' -f2 < "$WORK/peer-fip")"
  local gw; gw=$(ibmcloud is vpn-gateway-create "$PEER_GW" "$gwsub" --mode "$MODE" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  save PEER_GW_ID "$gw"
}
peer_vsi_ip() { ibmcloud is instance "$PEER_VSI_ID" --output json | pj 'd["primary_network_interface"]["primary_ip"]["address"]'; }
peer_gw_ready() { ibmcloud is vpn-gateway "$PEER_GW_ID" --output json | python3 -c "import json,sys;d=json.load(sys.stdin);sys.exit(0 if d['lifecycle_state']=='stable' and all(m.get('public_ip') for m in d['members']) else 1)"; }
peer_gw_ip() { ibmcloud is vpn-gateway "$PEER_GW_ID" --output json | pj 'd["members"][0]["public_ip"]["address"]'; }

# ── the cluster side ──
local_yaml() { # $1 = peer gateway address, $2 = peer VM address
  ns $NS; echo ---
  cat <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: nrt-e2e-vpn-psk
  namespace: $NS
  labels: {vpc.rovs.ibm.com/psk: "true"}
stringData: {key: "$PSK"}
---
apiVersion: v1
kind: Secret
metadata:
  name: nrt-e2e-vpn-psk-unlabelled
  namespace: $NS
stringData: {key: "$PSK"}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSubnet
metadata: {name: nrt-e2e-vpn-gw, namespace: $NS}
spec: {vpcID: $VPC_ID, zone: $ZONE, ipv4CIDRBlock: $VPN_GW_CIDR, aclID: $DEFAULT_ACL, resourceGroupID: $RG_ID, clusterID: $CLUSTER_ID}
---
EOF
  localnet_cudn $NET $NS "$VPN_VLAN" "$VPN_NET"; echo ---
  vm $VM $NS "    - {name: vpcnet, cudnRef: $NET, securityGroups: [\"$LOCAL_SG\"]}" "$2 $EXTRA_PING" "" ""
  echo ---
  vsv_yaml "$VPN" nrt-e2e-vpn-gw "$1"
}
vsv_yaml() { # name subnetRef peerAddress
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSiteVPN
metadata: {name: $1, namespace: $NS}
spec:
  mode: $MODE
  subnetRef: $2
  localNetworks: ["$VPN_NET"]
  connections:
    - name: hq
      peerAddress: $3
      peerNetworks: ["$PEER_NET"]
      pskRef: {name: nrt-e2e-vpn-psk, key: key}
EOF
}

peer_link() { # the peer's side of the tunnel: a connection to our gateway, and a route back
  local ours conn rt
  ours=$(jp '{.status.publicIPs[0]}')
  if [ "$MODE" = policy ]; then
    # Policy mode has no routes: the two address lists, mirrored, are what the tunnel carries.
    conn=$(ibmcloud is vpn-gateway-connection-create nrt-e2e-vpn-peer-conn "$PEER_GW_ID" "$ours" "$PSK" --local-cidr "$PEER_NET" --peer-cidr "$VPN_NET" --output json | pj 'd["id"]') || return 1
    save PEER_CONN "$conn"
    return 0
  fi
  conn=$(ibmcloud is vpn-gateway-connection-create nrt-e2e-vpn-peer-conn "$PEER_GW_ID" "$ours" "$PSK" --output json | pj 'd["id"]') || return 1
  save PEER_CONN "$conn"
  rt=$(ibmcloud is vpc "$PEER_VPC" --output json | pj 'd["default_routing_table"]["id"]')
  save PEER_RT "$rt"
  ibmcloud is vpc-routing-table-route-create "$PEER_VPC" "$rt" --zone "$PEER_ZONE" --destination "$VPN_NET" --action deliver \
    --next-hop "$conn" --vpngw "$PEER_GW_ID" --name nrt-e2e-vpn-peer-route >/dev/null
}

up() {
  k get crd vpcsitevpns.vpc.rovs.ibm.com >/dev/null 2>&1 || { echo "the build with VPCSiteVPN is not deployed"; exit 2; }
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;ms=[i.ip_network(c) for c in '$VPN_GW_CIDR $VPN_GW2_CIDR $VPN_NET'.split()];print(' '.join(s['name'] for s in json.load(sys.stdin) if any(m.overlaps(i.ip_network(s['ipv4_cidr_block'])) for m in ms) and not s['name'].startswith('nrt-e2e-vpn')))")
  [ -z "$clash" ] || { echo "a block overlaps existing subnet: $clash"; exit 2; }
  ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$VPN_VLAN\"" || { echo "VLAN $VPN_VLAN is in use"; exit 2; }
  vpc_defaults

  echo "== the peer site"
  [ -n "${PEER_GW_ID:-}" ] || peer_up || { echo "the peer site could not be built"; exit 1; }
  . "$STATE"
  wait_for 1200 peer_gw_ready || { echo "the peer VPN gateway never became stable"; exit 1; }
  PEER_GW_IP=$(peer_gw_ip); PEER_VM_IP=$(peer_vsi_ip)
  save PEER_GW_IP "$PEER_GW_IP"; save PEER_VM_IP "$PEER_VM_IP"

  echo "== the cluster site"
  LOCAL_SG=$(sg_id nrt-e2e-vpn-local)
  if [ -z "$LOCAL_SG" ]; then
    LOCAL_SG=$(ibmcloud is security-group-create nrt-e2e-vpn-local "$VPC_ID" --resource-group-id "$RG_ID" --output json | pj 'd["id"]')
    ibmcloud is security-group-rule-add "$LOCAL_SG" inbound icmp --icmp-type 8 --remote "$PEER_NET" >/dev/null
    ibmcloud is security-group-rule-add "$LOCAL_SG" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null
  fi
  save LOCAL_SG "$LOCAL_SG"
  local_yaml "$PEER_GW_IP" "$PEER_VM_IP" | k apply -f - >/dev/null || { echo "apply failed"; exit 1; }
  wait_for 900 has_public_ip || { echo "the VPN gateway never got a public address: $(jp '{.status.phase} {.status.message}')"; exit 1; }
  peer_link || { echo "the peer's connection could not be made"; exit 1; }
  echo "VPN $VPN: $(jp '{.status.phase}'), gateway address $(jp '{.status.publicIPs[0]}'), peer $PEER_GW_IP, peer VM $PEER_VM_IP"
}

conn_state() { jp "{.status.connections[?(@.name==\"$1\")].state}"; }
conn_is() { [ "$(conn_state "$1")" = "$2" ]; }
vpn_phase_is() { [ "$(jp '{.status.phase}')" = "$1" ]; }
vm_ip() { k -n "$NS" get vvm "$VM" -o jsonpath='{.status.networks[0].ip}'; }
vm_pings_peer() { has_probe "$NS" "$VM" "ping $PEER_VM_IP PASS" "${1:-00:00:00}"; }
peer_pings_vm() { ssh_peer "ping -c 3 -W 2 -q $(vm_ip)"; }
peer_cannot_ping_vm() { ! ssh_peer "ping -c 3 -W 2 -q $(vm_ip)"; }
route_count() { local_routes | grep -c .; }
routes_gone() { [ "$(route_count)" = 0 ]; }
routes_present() { [ "$(route_count)" -ge 1 ]; }
# A tunnel that is up keeps running on its old key until it next rekeys, so the proof
# that a new key arrived is the key VPC reports for the connection.
key_in_vpc() { ibmcloud is vpn-gateway-connections "$(local_vpn_gateways | cut -d' ' -f1)" --output json | pj 'd[0]["psk"]'; }
key_reached_vpc() { [ "$(key_in_vpc)" = "$1" ]; }
vsv_gone() { ! k -n "$NS" get vsv "$1" >/dev/null 2>&1; }

vpc_defaults() {
  DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_security_group"]["id"]')
  DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_network_acl"]["id"]')
  export DEFAULT_SG DEFAULT_ACL PGW_ID
}

run_checks() {
  [ -n "${PEER_GW_ID:-}" ] || { echo "run up first"; exit 2; }
  vpc_defaults
  echo "== T14 $MODE mode"
  check "T14 the VPN reaches Ready"                     wait_for 1500 vpn_phase_is Ready
  check "T14 connection hq is Up"                       conn_is hq Up
  check "T14 the VPN gateway has the generated name"    has_gateway
  if [ "$MODE" = route ]; then
    check "T14 a route to the peer network was made"      routes_present
    check "T14 the route has a generated name"            has_generated_route
  else
    check "T14 policy mode made no route"                 routes_gone
  fi
  check "T14 the VM reaches the peer VM"                wait_for 600 vm_pings_peer
  check "T14 the peer VM reaches the VM"                wait_for 300 peer_pings_vm
  check "T14 no key value is in the VPCSiteVPN"         no_key_in_vsv

  echo "== T14 a Secret without the label is refused"
  k -n "$NS" patch vsv "$VPN" --type=json -p '[{"op":"add","path":"/spec/connections/-","value":{"name":"nolabel","peerAddress":"203.0.113.9","peerNetworks":["192.0.2.0/24"],"pskRef":{"name":"nrt-e2e-vpn-psk-unlabelled","key":"key"}}}]' >/dev/null
  check "T14 the connection waits and names the label"  wait_for 180 conn_msg_has nolabel vpc.rovs.ibm.com/psk
  check "T14 hq stays Up meanwhile"                     conn_is hq Up

  if [ "$MODE" = policy ]; then
    k -n "$NS" patch vsv "$VPN" --type=json -p '[{"op":"remove","path":"/spec/connections/1"}]' >/dev/null
    check "T14 removing it leaves only hq"                wait_for 300 conn_names_are hq
  else
  echo "== T14 a connection to an unreachable peer"
  local t_conn; t_conn=$(now_utc)
  k -n "$NS" patch vsv "$VPN" --type=json -p '[{"op":"replace","path":"/spec/connections/1/pskRef/name","value":"nrt-e2e-vpn-psk"}]' >/dev/null
  check "T14 it is made in VPC"                          wait_for 300 conn_has_id nolabel
  sleep 60
  check "T14 it is not Up"                              conn_not_up nolabel
  check "T14 hq is still Up"                            conn_is hq Up
  check "T14 the VM still reaches the peer VM"          wait_for 300 vm_pings_peer "$t_conn"
  k -n "$NS" patch vsv "$VPN" --type=json -p '[{"op":"remove","path":"/spec/connections/1"}]' >/dev/null
  check "T14 removing it leaves only hq"                wait_for 300 conn_names_are hq

  echo "== T14 the zone is taken"
  { vsv_yaml "$VPN2" nrt-e2e-vpn-gw2 "$PEER_GW_IP"; echo ---; cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSubnet
metadata: {name: nrt-e2e-vpn-gw2, namespace: $NS}
spec: {vpcID: $VPC_ID, zone: $ZONE, ipv4CIDRBlock: $VPN_GW2_CIDR, aclID: $DEFAULT_ACL, resourceGroupID: $RG_ID, clusterID: $CLUSTER_ID}
EOF
  } | k apply -f - >/dev/null
  check "T14 the second route-mode VPN is Failed"       wait_for 300 second_failed
  check "T14 the message names the first gateway"       second_names_first
  check "T14 it made no second VPN gateway"             one_gateway
  k -n "$NS" delete vsv "$VPN2" --wait=true --timeout=300s >/dev/null
  fi

  echo "== T14 disable and enable"
  local t; t=$(now_utc)
  k -n "$NS" patch vsv "$VPN" --type=json -p '[{"op":"add","path":"/spec/connections/0/enabled","value":false}]' >/dev/null
  check "T14 hq is Disabled"                            wait_for 300 conn_is hq Disabled
  [ "$MODE" = policy ] || check "T14 the routes are removed"  wait_for 300 routes_gone
  check "T14 the peer VM can no longer reach the VM"    wait_for 300 peer_cannot_ping_vm
  k -n "$NS" patch vsv "$VPN" --type=json -p '[{"op":"replace","path":"/spec/connections/0/enabled","value":true}]' >/dev/null
  check "T14 hq comes Up again"                         wait_for 900 conn_is hq Up
  [ "$MODE" = policy ] || check "T14 the routes are back"     wait_for 300 routes_present
  check "T14 the peer VM reaches the VM again"          wait_for 600 peer_pings_vm
  check "T14 the VM reaches the peer VM again"          wait_for 600 vm_pings_peer "$t"

  echo "== T14 a new key"
  local newkey; newkey=$(openssl rand -hex 24)
  k -n "$NS" patch secret nrt-e2e-vpn-psk --type=merge -p "{\"stringData\":{\"key\":\"$newkey\"}}" >/dev/null
  check "T14 the new key reaches the connection in VPC" wait_for 600 key_reached_vpc "$newkey"
  ibmcloud is vpn-gateway-connection-update "$PEER_GW_ID" "$PEER_CONN" --psk "$newkey" >/dev/null
  check "T14 hq is Up with the key changed on both sides" wait_for 900 conn_is hq Up
  check "T14 the VM still reaches the peer VM"          wait_for 600 vm_pings_peer "$(now_utc)"
  echo "$newkey" > "$WORK/vpn-psk"; PSK=$newkey

  echo "== T14 delete"
  k -n "$NS" delete vsv "$VPN" --wait=true --timeout=1500s >/dev/null
  check "T14 the VPCSiteVPN is gone"                    vsv_gone "$VPN"
  check "T14 no VPN gateway of the scenario is left"    no_gateway
  check "T14 no route of the scenario is left"          routes_gone

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  [ ! -f "$STATE" ] || . "$STATE"  # `all` runs this after an up that wrote the state
  k -n "$NS" delete vsv --all --ignore-not-found --wait=true --timeout=1500s
  k -n "$NS" delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the network"; exit 1; }
  k delete clusteruserdefinednetwork $NET --ignore-not-found --wait=true --timeout=600s
  k -n "$NS" delete vpcsubnet --all --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  local sg; sg=$(sg_id nrt-e2e-vpn-local); [ -z "$sg" ] || ibmcloud is security-group-delete "$sg" -f >/dev/null

  # The peer site, in the order VPC needs.
  if [ -n "${PEER_VPC:-}" ]; then
    [ -z "${PEER_RT:-}" ] || ibmcloud is vpc-routing-table-routes "$PEER_VPC" "$PEER_RT" --output json 2>/dev/null \
      | pj '"\n".join(r["id"] for r in d if r["name"]=="nrt-e2e-vpn-peer-route")' | while read -r r; do
          [ -z "$r" ] || ibmcloud is vpc-routing-table-route-delete "$PEER_VPC" "$PEER_RT" "$r" -f >/dev/null; done
    # VPC refuses to delete a next hop while its route exists, and a route goes asynchronously.
    [ -z "${PEER_RT:-}" ] || wait_for 300 sh -c "! ibmcloud is vpc-routing-table-routes '$PEER_VPC' '$PEER_RT' --output json 2>/dev/null | grep -q nrt-e2e-vpn-peer-route"
    [ -z "${PEER_CONN:-}" ] || ibmcloud is vpn-gateway-connection-delete "$PEER_GW_ID" "$PEER_CONN" -f >/dev/null 2>&1
    [ -z "${PEER_CONN:-}" ] || wait_for 300 sh -c "! ibmcloud is vpn-gateway-connection '$PEER_GW_ID' '$PEER_CONN' >/dev/null 2>&1"
    [ -z "${PEER_GW_ID:-}" ] || ibmcloud is vpn-gateway-delete "$PEER_GW_ID" -f >/dev/null 2>&1
    [ -z "${PEER_FIP_ID:-}" ] || ibmcloud is floating-ip-release "$PEER_FIP_ID" -f >/dev/null 2>&1
    [ -z "${PEER_VSI_ID:-}" ] || ibmcloud is instance-delete "$PEER_VSI_ID" -f >/dev/null 2>&1
    wait_for 900 sh -c "! ibmcloud is instance '${PEER_VSI_ID:-none}' >/dev/null 2>&1"
    wait_for 900 sh -c "! ibmcloud is vpn-gateway '${PEER_GW_ID:-none}' >/dev/null 2>&1"
    for s in nrt-e2e-vpn-peer-net nrt-e2e-vpn-peer-gw; do ibmcloud is subnet-delete "$s" -f >/dev/null 2>&1; done
    wait_for 300 sh -c "ibmcloud is subnets --output json | python3 -c \"import json,sys;sys.exit(1 if any(s['name'].startswith('nrt-e2e-vpn-peer') for s in json.load(sys.stdin)) else 0)\""
    for s in $(ibmcloud is security-groups --output json | python3 -c "import json,sys;[print(g['id']) for g in json.load(sys.stdin) if g['name']=='nrt-e2e-vpn-peer']"); do ibmcloud is security-group-delete "$s" -f >/dev/null 2>&1; done
    [ -z "${PEER_KEY:-}" ] || ibmcloud is key-delete "$PEER_KEY" -f >/dev/null 2>&1
    if [ -n "${PEER_VPC_OWN:-}" ]; then
      ibmcloud is vpc-delete "$PEER_VPC" -f >/dev/null 2>&1
      wait_for 300 sh -c "! ibmcloud is vpc '$PEER_VPC' >/dev/null 2>&1"
    fi
  fi
  echo "leftovers named nrt-e2e-vpn:"
  local left=""
  for what in vpcs vpn-gateways floating-ips subnets instances keys security-groups virtual-network-interfaces; do
    left+=$(ibmcloud is "$what" --output json | python3 -c "import json,sys;[print(sys.argv[1],x['name'],x['id']) for x in json.load(sys.stdin) if 'nrt-e2e-vpn' in x.get('name','')]" "$what")
  done
  echo "$left"
  # The state holds the IDs a second down needs, so it stays while anything is left.
  [ -z "$left" ] || exit 1
  rm -f "$STATE"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) (up) && { . "$STATE"; (run_checks); }; rc=$?; down; exit $rc ;;  # subshells: an exit in up or run_checks must not skip down
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
