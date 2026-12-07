#!/bin/bash
# Gate test for the VPN pod provider (spec 2026-10-19-vpn-gateway-design.md,
# "Gate before the build"): what the design cannot prove on paper.
#
#   PROD_ENV=<file> test/e2e/rovs/vpngw-gate.sh [up|check|down|all]
#
# The env file exports CTX, VPC_ID, PGW_ID, RG_ID, ZONE and, if needed,
# KUBECONFIG and IBMCLOUD_HOME.
#
#   G1  strongSwan beside a gateway router pod, using the floating IP the pod
#       holds, brings up a tunnel to a peer with UDP encapsulation (ESP in UDP 4500)
#   G2  an XFRM interface can be made in the pod (else a VTI interface is tried);
#       with MODE=userspace, strongSwan's own tunnel device exists instead
#   G3  a Layer2 VM behind the gateway reaches the peer network, and the peer
#       sees the VM's own address
#   G4  a LocalNet VM on a VPC subnet reaches the peer network through a VPC
#       route to the gateway, and the reply comes back
#   G5  throughput over the tunnel (iperf3, 10 s), reported, not judged
#
# up:   namespace nrt-e2e-vpngw: a gateway (uplink with a floating IP, a Layer2
#       network, no NAT, a VPC route for the peer network), a LocalNet VM and a
#       Layer2 VM; a peer VPC nrt-e2e-vpngw-peer with a strongSwan VM and a
#       floating IP. strongSwan runs in the router pod's own container.
#
# The router image must hold strongSwan. The router-pod admission policy lets
# only the operator change a router pod, so for the gate the operator's
# gateway.image points at the router image plus strongSwan (built in the
# cluster as nrt-e2e-vpngw-router) and is put back afterwards.
# down: delete everything named nrt-e2e-vpngw; nothing of that name left.
#
# BILLS: two floating IPs, one small peer VM and the VMs' interfaces while they exist.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}"
. "$PROD_ENV"
: "${CTX:?}" "${VPC_ID:?}" "${PGW_ID:?}" "${RG_ID:?}" "${ZONE:?}"
NS=nrt-e2e-vpngw
LN=nrt-e2e-vpngw-ln UP=nrt-e2e-vpngw-up L2=nrt-e2e-vpngw-l2 GW=vpngw
LN_CIDR=${LN_CIDR:-10.250.3.0/26}
UP_CIDR=${UP_CIDR:-10.250.3.240/28}
L2_CIDR=10.254.61.0/24
LN_VLAN=${LN_VLAN:-318} UP_VLAN=${UP_VLAN:-319}
A=10.250.3.10 C=10.254.61.10
PEER_NET=172.31.250.0/24 PEER_ADDR=172.31.250.1
PEER_PREFIX=10.98.0.0/16 PEER_SUBNET=10.98.0.0/24
NAME=nrt-e2e-vpngw
LIMIT=${LIMIT:-900}
# route: an XFRM (or VTI) interface; policy: kernel policies only, no interface;
# userspace: strongSwan encrypts in the pod (kernel-libipsec on a tun device), no kernel ESP
MODE=${MODE:-route}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/vpngw-gate}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C vpngw -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")
# VPC accepts only an RSA key for a VM, so the peer VM has its own.
[ -f "$WORK/peer-key" ] || ssh-keygen -q -t rsa -b 3072 -N '' -C vpngw-peer -f "$WORK/peer-key"
[ -f "$WORK/psk" ] || { openssl rand -hex 24 > "$WORK/psk"; chmod 600 "$WORK/psk"; }
PSK=$(cat "$WORK/psk")
STATE="$WORK/state"
save() { grep -v "^$1=" "$STATE" 2>/dev/null > "$STATE.tmp"; echo "$1=$2" >> "$STATE.tmp"; mv "$STATE.tmp" "$STATE"; }
[ -f "$STATE" ] && . "$STATE"

pj() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
vpc_defaults() {
  DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_security_group"]["id"]')
  DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_network_acl"]["id"]')
  export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh
}
named() { ibmcloud is "$1" --all-resource-groups --output json 2>/dev/null | pj "' '.join(x['id'] for x in d if x['name']=='$2')"; }
gw_fip() { k -n $NS get vng $GW -o jsonpath='{.status.floatingIP}' 2>/dev/null; }
router_pod() { k -n $NS get vng $GW -o jsonpath='{.status.podName}' 2>/dev/null; }
ssh_peer() { ssh -i "$WORK/peer-key" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o LogLevel=ERROR "ubuntu@$PEER_FIP" "$@"; }
# gx <command...>: run in the router container.
gx() { k -n $NS exec "$(router_pod)" -c gateway -- "$@"; }
gxi() { k -n $NS exec -i "$(router_pod)" -c gateway -- "$@"; }  # with stdin

free() {
  k get clusteruserdefinednetwork $LN >/dev/null 2>&1 && return 0  # a rerun over its own networks
  local clash
  clash=$(ibmcloud is subnets --vpc "$VPC_ID" --all-resource-groups --output json | python3 -c "import json,sys,ipaddress as i;print(' '.join(s['name'] for s in json.load(sys.stdin) for m in ('$LN_CIDR','$UP_CIDR') if i.ip_network(m).overlaps(i.ip_network(s['ipv4_cidr_block'])) and not s['name'].startswith('$NAME')))")
  [ -z "$clash" ] || { echo "$LN_CIDR or $UP_CIDR overlaps existing subnet: $clash"; return 1; }
  for v in $LN_VLAN $UP_VLAN; do
    ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -v "$NAME" | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$v\"" || { echo "VLAN $v is in use"; return 1; }
  done
}

# peer_user_data <gateway floating IP>: cloud-init for the peer: strongSwan as
# responder, the peer network on a dummy interface, a web server that answers
# 200 only to a VM's own address (403 to anything else), and iperf3.
peer_user_data() {
  cat <<EOF
#cloud-config
write_files:
  - path: /etc/swanctl/conf.d/gate.conf
    permissions: "0600"
    content: |
      connections {
        gate {
          version = 2
          local_addrs = %any
          remote_addrs = $1
          encap = yes
          proposals = aes256gcm16-prfsha256-ecp256,aes256-sha256-modp2048
          local { auth = psk
                  id = PEER_FIP_HERE }
          remote { auth = psk
                   id = $1 }
          children {
            net {
              local_ts = $PEER_NET
              remote_ts = $L2_CIDR,$LN_CIDR
              esp_proposals = aes256gcm16-ecp256,aes256gcm16
            }
          }
        }
      }
      secrets {
        ike-gate { id-1 = PEER_FIP_HERE
                   id-2 = $1
                   secret = "$PSK" }
      }
  - path: /usr/local/bin/whoami-server
    permissions: "0755"
    content: |
      #!/usr/bin/python3
      import http.server, ipaddress
      ok = [ipaddress.ip_network(n) for n in ("$L2_CIDR", "$LN_CIDR")]
      class H(http.server.BaseHTTPRequestHandler):
          def do_GET(self):
              src = self.client_address[0]
              code = 200 if any(ipaddress.ip_address(src) in n for n in ok) else 403
              self.send_response(code); self.end_headers(); self.wfile.write((src + "\n").encode())
      http.server.HTTPServer(("$PEER_ADDR", 8080), H).serve_forever()
  - path: /etc/systemd/system/whoami.service
    content: |
      [Service]
      ExecStart=/usr/local/bin/whoami-server
      Restart=always
      [Install]
      WantedBy=multi-user.target
runcmd:
  - [sh, -c, 'until curl -s -m 5 https://api.ipify.org >/dev/null; do sleep 5; done']
  - [sh, -c, 'DEBIAN_FRONTEND=noninteractive apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -y -q strongswan-swanctl charon-systemd iperf3']
  - [sh, -c, 'ip link add d0 type dummy && ip addr add $PEER_ADDR/24 dev d0 && ip link set d0 up']
  - [sysctl, -w, net.ipv4.conf.all.rp_filter=0]
  - [sh, -c, 'f=\$(curl -s -m 5 https://api.ipify.org); sed -i "s/PEER_FIP_HERE/\$f/" /etc/swanctl/conf.d/gate.conf']
  - [systemctl, restart, strongswan]
  - [sh, -c, 'sleep 3; swanctl --load-all']
  - [systemctl, enable, --now, whoami]
  - [sh, -c, 'iperf3 -s -D -B $PEER_ADDR']
  - [touch, /var/lib/gate-ready]
EOF
}

peer_up() {
  local vpc sub sg key img inst vni
  vpc=$(ibmcloud is vpc-create $NAME-peer --address-prefix-management manual --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  save PEER_VPC "$vpc"
  wait_for 300 sh -c "ibmcloud is vpc $vpc --output json | grep -q '\"lifecycle_state\": \"stable\"'"
  ibmcloud is vpc-address-prefix-create $NAME-peer "$vpc" "$ZONE" "$PEER_PREFIX" >/dev/null || return 1
  sub=$(ibmcloud is subnet-create $NAME-peer "$vpc" --zone "$ZONE" --ipv4-cidr-block "$PEER_SUBNET" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  sg=$(ibmcloud is security-group-create $NAME-peer "$vpc" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  local me; me=$(curl -4 -s -m 8 https://api.ipify.org)
  ibmcloud is security-group-rule-add "$sg" inbound tcp --port-min 22 --port-max 22 --remote "$me" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 500 --port-max 500 --remote "$GW_FIP" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 4500 --port-max 4500 --remote "$GW_FIP" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null || return 1
  key=$(ibmcloud is key-create $NAME-peer @"$WORK/peer-key.pub" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  save PEER_KEY "$key"
  img=$(ibmcloud is images --visibility public --output json | python3 -c "import json,sys;print(next(i['id'] for i in json.load(sys.stdin) if i['name'].startswith('ibm-ubuntu-24-04') and 'amd64' in i['name'] and i['status']=='available'))")
  peer_user_data "$GW_FIP" > "$WORK/user-data"
  inst=$(ibmcloud is instance-create $NAME-peer "$vpc" "$ZONE" cx2-2x4 "$sub" --image "$img" --keys "$key" --sgs "$sg" --user-data @"$WORK/user-data" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["primary_network_attachment"]["virtual_network_interface"]["id"]') || return 1
  save PEER_VSI "${inst% *}"
  vni=${inst#* }
  ibmcloud is floating-ip-reserve $NAME-peer --vni "$vni" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["address"]' > "$WORK/peer-fip" || return 1
  save PEER_FIP_ID "$(cut -d' ' -f1 < "$WORK/peer-fip")"; save PEER_FIP "$(cut -d' ' -f2 < "$WORK/peer-fip")"
}

up() {
  free || exit 2
  printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels: {e2e-owner: vpngw-gate}\n' $NS | k apply -f - >/dev/null
  vpc_defaults
  local sg; sg=$(named security-groups $NAME)
  if [ -z "$sg" ]; then
    sg=$(ibmcloud is security-group-create $NAME "$VPC_ID" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || { echo "security group not created"; exit 1; }
    ibmcloud is security-group-rule-add "$sg" inbound icmp_tcp_udp --remote 10.0.0.0/8 >/dev/null &&
      ibmcloud is security-group-rule-add "$sg" inbound icmp_tcp_udp --remote $PEER_NET >/dev/null &&
      ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null || { echo "security group rules not added"; exit 1; }
  fi
  { localnet_cudn $LN $NS $LN_VLAN "$LN_CIDR"; echo ---
    localnet_cudn $UP $NS $UP_VLAN "$UP_CIDR"; echo ---
    l2_cudn $L2 $NS; echo ---
    cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink: {network: $UP, namespace: $NS, securityGroupIDs: ["$sg"], floatingIP: {enabled: true}, vpcRoutes: [{destination: $PEER_NET}]}
  networks: [{name: $L2, kind: ClusterUserDefinedNetwork, address: 10.254.61.1/24}]
---
EOF
    vm vpngw-a $NS "    - {name: ln, cudnRef: $LN, securityGroups: [\"$sg\"], ipConfig: {mode: static, address: \"$A\"}}" "$PEER_ADDR" "http://$PEER_ADDR:8080/"; echo ---
    vm vpngw-c $NS "    - {name: l2, cudnRef: $L2, ipConfig: {mode: static, address: \"$C\", prefixLength: 24, gateway: \"10.254.61.1\"}}" "$PEER_ADDR" "http://$PEER_ADDR:8080/"
  } | k apply -f - >/dev/null || exit 1
  wait_for "$LIMIT" sh -c "[ \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.phase}')\" = Ready ] && [ -n \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.floatingIP}')\" ]" || { echo "gateway never Ready with a floating IP"; exit 1; }
  GW_FIP=$(gw_fip); save GW_FIP "$GW_FIP"
  # A state file can outlive its peer (a teardown finished by hand): build it again.
  if [ -n "${PEER_VSI:-}" ] && ! ibmcloud is instance "$PEER_VSI" >/dev/null 2>&1; then
    for v in PEER_VPC PEER_KEY PEER_VSI PEER_FIP_ID PEER_FIP; do grep -v "^$v=" "$STATE" > "$STATE.tmp"; mv "$STATE.tmp" "$STATE"; unset $v; done
  fi
  [ -n "${PEER_VSI:-}" ] || peer_up || { echo "the peer site could not be built"; exit 1; }
  . "$STATE"
  ibmcloud is security-group-rules "$sg" --output json | grep -q "\"$PEER_FIP\"" || {
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 500 --port-max 500 --remote "$PEER_FIP" >/dev/null
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 4500 --port-max 4500 --remote "$PEER_FIP" >/dev/null; }
  gx test -x /usr/libexec/strongswan/charon || { echo "the router image has no strongSwan: point gateway.image at nrt-e2e-vpngw-router"; exit 1; }
  [ "$MODE" != userspace ] || gx test -e /usr/lib64/strongswan/plugins/libstrongswan-kernel-libipsec.so || { echo "the router image has no kernel-libipsec plugin"; exit 1; }
  wait_for 900 ssh_peer test -f /var/lib/gate-ready || { echo "the peer never finished cloud-init"; exit 1; }
  echo "up: gateway $GW_FIP, peer $PEER_FIP, router $(router_pod)"
}

# tunnel_conf: the pod side, a route-based tunnel (if_id 42) with narrowed selectors.
tunnel_conf() {
  cat <<EOF
connections {
  gate {
    version = 2
    local_addrs = $GW_FIP
    remote_addrs = $PEER_FIP
    encap = yes
    proposals = aes256gcm16-prfsha256-ecp256,aes256-sha256-modp2048
$( [ "$MODE" = route ] && printf '    if_id_in = 42\n    if_id_out = 42\n' )
    local { auth = psk
            id = $GW_FIP }
    remote { auth = psk
             id = $PEER_FIP }
    children {
      net {
        local_ts = $L2_CIDR,$LN_CIDR
        remote_ts = $PEER_NET
        esp_proposals = aes256gcm16-ecp256,aes256gcm16
        start_action = start
      }
    }
  }
}
secrets {
  ike-gate { id-1 = $GW_FIP
             id-2 = $PEER_FIP
             secret = "$PSK" }
}
EOF
}

uplink_if() { gx ip -o -4 addr show | awk -v ip="$GW_FIP/" 'index($4, ip) == 1 {print $2; exit}'; }
sa_up() { gx swanctl --list-sas 2>/dev/null | grep -q 'ESTABLISHED' && gx swanctl --list-sas 2>/dev/null | grep -q 'INSTALLED'; }
sa_udp() { gx swanctl --list-sas 2>/dev/null | grep -q 'TUNNEL-in-UDP'; }
pod_ping() { gx ping -c 3 -W 2 -I 10.254.61.1 $PEER_ADDR; }
probe() { wait_for 600 has_probe $NS "$1" "$2" "$MARK"; }

verify() {
  [ -n "${PEER_FIP:-}" ] && [ -n "$(router_pod)" ] || { echo "run up first"; exit 2; }
  local upif kind="none" mbps=""
  upif=$(uplink_if)
  echo "router $(router_pod), uplink $upif, gateway $GW_FIP, peer $PEER_FIP"
  tunnel_conf | gxi sh -c 'mkdir -p /etc/strongswan/swanctl/conf.d && cat > /etc/strongswan/swanctl/conf.d/gate.conf && chmod 600 /etc/strongswan/swanctl/conf.d/gate.conf'
  if [ "$MODE" = userspace ]; then
    gx sh -c 'printf "kernel-libipsec {\n  load = yes\n}\n" > /etc/strongswan/strongswan.d/charon/kernel-libipsec.conf'
  else
    gx rm -f /etc/strongswan/strongswan.d/charon/kernel-libipsec.conf
  fi
  gx sh -c 'pgrep -x charon >/dev/null || (nohup /usr/libexec/strongswan/charon >/tmp/charon.log 2>&1 &)'
  sleep 3
  echo "rp_filter all=$(gx cat /proc/sys/net/ipv4/conf/all/rp_filter) uplink=$(gx cat /proc/sys/net/ipv4/conf/$upif/rp_filter) (the pod cannot change it)"

  if [ "$MODE" = userspace ]; then
    kind=userspace
  elif gx ip link show ipsec0 >/dev/null 2>&1 || gx ip link add ipsec0 type xfrm dev "$upif" if_id 42 2>"$WORK/xfrm.err"; then
    kind=xfrm
  elif gx ip link add ipsec0 type vti local "$GW_FIP" remote "$PEER_FIP" key 42 2>>"$WORK/xfrm.err"; then
    kind=vti
  fi
  echo "mode $MODE; tunnel interface: $kind"
  if [ "$MODE" = route ]; then
    gx ip link set ipsec0 up 2>/dev/null
    gx ip route replace $PEER_NET dev ipsec0 2>/dev/null
  elif [ "$MODE" = policy ]; then
    gx ip link del ipsec0 2>/dev/null
    gx ip route del $PEER_NET dev ipsec0 2>/dev/null
  fi
  gx swanctl --load-all > "$WORK/load.txt" 2>&1

  MARK=$(now_utc); sleep 2
  check "G1 tunnel established and installed" wait_for 120 sa_up
  check "G1 ESP inside UDP (NAT-T encapsulation)" sa_udp
  if [ "$MODE" = userspace ]; then
    check "G2 strongSwan's own tunnel device is up in the pod" gx sh -c 'ip -d link show ipsec0 | grep -q tun'
  else
    check "G2 an XFRM interface can be made in the pod (needs the xfrm_interface module on the worker)" test "$kind" = xfrm
  fi
  check "G1 the pod reaches the peer network through the tunnel" wait_for 60 pod_ping
  check "G3 Layer2 VM pings the peer network" probe vpngw-c "ping $PEER_ADDR PASS"
  check "G3 the peer sees the Layer2 VM's own address" probe vpngw-c "http http://$PEER_ADDR:8080/ 200"
  check "G4 LocalNet VM pings the peer network through the VPC route" probe vpngw-a "ping $PEER_ADDR PASS"
  check "G4 the peer sees the LocalNet VM's own address" probe vpngw-a "http http://$PEER_ADDR:8080/ 200"
  mbps=$(gx iperf3 -c $PEER_ADDR -B 10.254.61.1 -t 10 -J 2>/dev/null | python3 -c "import json,sys;print(round(json.load(sys.stdin)['end']['sum_received']['bits_per_second']/1e6))" 2>/dev/null)
  echo "G5 throughput over the tunnel: ${mbps:-not measured} Mbit/s"
  gx swanctl --list-sas > "$WORK/sas.txt" 2>&1
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  local left what id
  k delete ns $NS --ignore-not-found --wait=true --timeout=900s >/dev/null
  k delete clusteruserdefinednetwork $LN $UP $L2 --ignore-not-found --wait=true --timeout=600s >/dev/null
  [ -n "${PEER_FIP_ID:-}" ] && ibmcloud is floating-ip-release "$PEER_FIP_ID" -f >/dev/null 2>&1
  [ -n "${PEER_VSI:-}" ] && { ibmcloud is instance-delete "$PEER_VSI" -f >/dev/null 2>&1; wait_for 600 sh -c "! ibmcloud is instance $PEER_VSI >/dev/null 2>&1"; }
  [ -n "${PEER_KEY:-}" ] && ibmcloud is key-delete "$PEER_KEY" -f >/dev/null 2>&1
  if [ -n "${PEER_VPC:-}" ]; then
    for id in $(ibmcloud is subnets --vpc "$PEER_VPC" --output json 2>/dev/null | pj "' '.join(s['id'] for s in d)"); do wait_for 900 ibmcloud is subnet-delete "$id" -f; done
    for id in $(named security-groups $NAME-peer); do wait_for 300 ibmcloud is security-group-delete "$id" -f; done
    wait_for 600 ibmcloud is vpc-delete "$PEER_VPC" -f
  fi
  for id in $(named security-groups $NAME); do wait_for 300 ibmcloud is security-group-delete "$id" -f || echo "security group $id not deleted"; done
  left=""
  for what in floating-ips subnets virtual-network-interfaces security-groups instances vpcs keys; do
    left+=$(ibmcloud is "$what" --all-resource-groups --output json 2>/dev/null | jq -r --arg w "$what" '.[] | select(.name | contains("nrt-e2e-vpngw")) | "\($w) \(.name) \(.id)\n"')
  done
  local rt; rt=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_routing_table"]["id"]')
  left+=$(ibmcloud is vpc-routing-table-routes "$VPC_ID" "$rt" --output json 2>/dev/null | jq -r --arg d "$PEER_NET" '.[] | select(.destination == $d) | "route \(.name) \(.id)\n"')
  check "nothing named $NAME is left in the VPC" test -z "$left"
  [ -z "$left" ] || printf '%s' "$left"
  [ -z "$left" ] && rm -f "$STATE"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a namespace of this name that this script did not make.
guard() {
  local owner
  if owner=$(k get ns $NS -o jsonpath='{.metadata.labels.e2e-owner}' 2>/dev/null); then
    [ "$owner" = vpngw-gate ] || { echo "$CTX has a namespace $NS this script did not make"; exit 2; }
  fi
}

case "${1:-}" in up|check|down|all) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all) trap down EXIT; up && verify ;;
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
