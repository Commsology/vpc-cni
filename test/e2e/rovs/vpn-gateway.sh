#!/bin/bash
# T20: the pod-provider VPN (spec 2026-10-19-vpn-gateway-design.md, "Tests").
#
#   PROD_ENV=<file> [MODE=route|policy] test/e2e/rovs/vpn-gateway.sh [up|run|down|all|help]
#
# The env file exports CTX, VPC_ID, PGW_ID, RG_ID, ZONE and, if needed,
# KUBECONFIG and IBMCLOUD_HOME. REPO (default ~/Projects/roks_vpc_cni_lite)
# holds the .env with IC_API_KEY; the script logs in to IBM Cloud with it.
#
# up:   namespace nrt-e2e-vpngw: an HA VPCNetworkGateway (two members, not
#       pinned to a worker) with a floating IP and a VPC route for the peer
#       network; a Layer2 network behind it; a Layer2 VM and a LocalNet VM
#       (on the uplink's own VPC subnet); a key Secret; a VPCSiteVPN
#       provider=gateway (mode MODE, default route). A peer VPC
#       nrt-e2e-vpngw-peer with a strongSwan VM and a floating IP.
# run:  the checks below, each PASS or FAIL.
# down: delete everything named nrt-e2e-vpngw; nothing of that name left.
# all:  up, run, down. down always runs (EXIT trap).
#
#   T20-0  the VPN did not rebuild the router pods of any other gateway
#   T20-1  (route) / T20-2 (policy): tunnel Up, no KernelModulesMissing, the
#          route interface gwx1 exists (route only), both VMs reach the peer
#          and the peer sees each VM's own address
#   T20-3  change the key on both sides: Up again, router pod UIDs unchanged
#   T20-4  enabled false: Disabled and the peer is unreachable; true: Up again
#   T20-5  kill the active member: traffic back within 30 s (measured, printed)
#   T20-6  close UDP 4500 in the uplink security group this script made: the
#          PeerPortsClosed warning is True and names 4500; open it: False
#   T20-7  a second peer (a VM in the peer VPC) logs in with a certificate from
#          a throwaway CA; Up, the Layer2 VM pings it, the peer logs the
#          gateway's certificate subject; a new gateway certificate (new key)
#          in place: Up again, router pod UIDs unchanged
#   T20-8  (route mode only) translate the Layer2 network to MAP_CIDR: the peer's
#          connection lists the mapped range, its page sees the mapped source
#          address, the peer pings the mapped address of the Layer2 VM; undone
#   T20-9  the BFF trace from each VM to a peer address ends with the ipsecTunnel hop
#   T20-10 nothing named nrt-e2e-vpngw is left in the VPC or the cluster
#
# Skips, to rerun a part: T20_SKIP_BASE=1 (T20-0 to T20-5), T20_SKIP_PORTS=1,
# T20_SKIP_CERT=1, T20_SKIP_TRANSLATE=1, T20_SKIP_TRACE=1.
#
# Policy mode is the same script with MODE=policy. The mode of a VPCSiteVPN
# cannot change, so to reuse the billed peer after a route run do
#   MODE=policy ... up && MODE=policy ... run
# (up deletes a VPCSiteVPN of the other mode and makes a new one), then down.
#
# BILLS (only `up` creates them, from the first `up` until `down`; about one
# hour for one mode, plus the time for the other mode if you run both):
#   - two floating IPs (the gateway's and the peer's), a third with T20-7
#   - one cx2-2x4 peer VM and its interface, a second with T20-7
#   - the gateway's two uplink VNIs, a VPC subnet, a route-VNI, two VMs' VNIs
#     and the VMs' disks
#   - the peer VPC itself is free.
# down always runs after `all`. If `up` or `run` is used alone, run `down`.
usage() {
  cat <<'EOT'
usage: PROD_ENV=<file> [MODE=route|policy] vpn-gateway.sh up|run|down|all|help

  up    build the gateway, the guests, the peer site and the VPCSiteVPN
  run   the checks, each PASS or FAIL:
          T20-0   other gateways' router pods were not rebuilt
          T20-1/2 tunnel Up (T20-1 route, T20-2 policy), both VMs reach the peer
          T20-3   new key on both sides
          T20-4   connection off and on
          T20-5   kill the active member, traffic back within 30 s
          T20-6   close and open UDP 4500: the PeerPortsClosed warning
          T20-7   a second peer with a certificate login; the certificate replaced in place
          T20-8   translate the Layer2 network (route mode only)
          T20-9   the BFF trace ends with the ipsecTunnel hop
  down  delete everything named nrt-e2e-vpngw (T20-10 checks nothing is left)
  all   up, run, down (down always runs)

Skips (set to 1 to rerun only part of run):
  T20_SKIP_BASE       T20-0 to T20-5
  T20_SKIP_PORTS      T20-6
  T20_SKIP_CERT       T20-7
  T20_SKIP_TRANSLATE  T20-8
  T20_SKIP_TRACE      T20-9
EOT
}
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
. "$HERE/vpn-pki.sh"

# help runs every top-level assignment below (with placeholder settings and a scratch
# WORK), so a bad one fails the self-test; it then prints the usage and exits.
HELP=0
case "${1:-}" in help|-h|--help) HELP=1 ;; esac
if [ $HELP = 1 ]; then
  CTX=help VPC_ID=help PGW_ID=help RG_ID=help ZONE=help WORK=$(mktemp -d)
  trap 'rm -rf "$WORK"' EXIT
else
  : "${PROD_ENV:?file with the prod site settings}"
  . "$PROD_ENV"
fi
: "${CTX:?}" "${VPC_ID:?}" "${PGW_ID:?}" "${RG_ID:?}" "${ZONE:?}"
REPO=${REPO:-$(cd "$(dirname "$0")/../../.." && pwd)}
NS=nrt-e2e-vpngw NAME=nrt-e2e-vpngw
UP=nrt-e2e-vpngw-up L2=nrt-e2e-vpngw-l2 GW=vpngw VPN=vpngw-site CONN=peer
PSKSEC=nrt-e2e-vpngw-psk
# T20-7: a second peer that logs in with a certificate.
GWCERT=nrt-e2e-vpngw-cert CASEC=nrt-e2e-vpngw-peer-ca
GW_CN=nrt-e2e-vpngw-gw PEER_CN=nrt-e2e-vpngw-peer
PEER2_NET=172.31.251.0/24 PEER2_ADDR=172.31.251.1
# T20-8: the range the peer sees the Layer2 network as (outside the VPC and the cluster).
MAP_CIDR=${MAP_CIDR:-10.254.161.0/24}
UP_CIDR=${UP_CIDR:-10.250.3.240/28}
L2_CIDR=10.254.61.0/24
UP_VLAN=${UP_VLAN:-319}
# The LocalNet VM sits on the uplink's own subnet (a /28 holds the two uplink
# VNIs, the route VNI and this VM); .250 is far from the low addresses the
# gateway's VNIs take.
A=10.250.3.250 C=10.254.61.10
MAP_C=${MAP_CIDR%.*/*}.${C##*.} # the Layer2 VM keeps its place in the range
PEER_NET=172.31.250.0/24 PEER_ADDR=172.31.250.1
PEER_PREFIX=${PEER_PREFIX:-10.98.0.0/16} PEER_SUBNET=${PEER_SUBNET:-10.98.0.0/24}
# PEER_IN_VPC=1 builds the peer in $VPC_ID instead of a new VPC, for an account at its VPC
# quota. Set PEER_SUBNET to a free block inside one of that VPC's address prefixes (no prefix
# is made). down then deletes only what this script made there, never the VPC.
LIMIT=${LIMIT:-900}
APP=${APP_NS:-rovs-vpc-cni-lite}
TRACE_PORT=${TRACE_PORT:-18450}
MODE=${MODE:-route}
case "$MODE" in route) N=1 ;; policy) N=2 ;; *) echo "MODE is route or policy"; exit 2 ;; esac
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/vpn-gateway}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C vpn-gateway -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")
# VPC accepts only an RSA key for a VM, so the peer VM has its own.
[ -f "$WORK/peer-key" ] || ssh-keygen -q -t rsa -b 3072 -N '' -C vpn-gateway-peer -f "$WORK/peer-key"
newkey() { openssl rand -hex 24 | tr -d '\n' > "$WORK/psk"; chmod 600 "$WORK/psk"; }
[ -f "$WORK/psk" ] || newkey
PSK=$(cat "$WORK/psk")
STATE="$WORK/state"
save() { grep -v "^$1=" "$STATE" 2>/dev/null > "$STATE.tmp"; echo "$1=$2" >> "$STATE.tmp"; mv "$STATE.tmp" "$STATE"; }
[ -f "$STATE" ] && . "$STATE"
[ $HELP = 1 ] && { usage; exit 0; }

pj() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
# The subnet ids down deletes from a subnet list on stdin: all of a peer VPC's, only ours in the main VPC.
subnets_to_delete() { pj "' '.join(s['id'] for s in d if '${PEER_IN_VPC:-}' == '' or s['name']=='$NAME-peer')"; }
vpc_defaults() {
  DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_security_group"]["id"]')
  DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_network_acl"]["id"]')
  export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh
}
named() { ibmcloud is "$1" --all-resource-groups --output json 2>/dev/null | pj "' '.join(x['id'] for x in d if x['name']=='$2')"; }
ssh_to() { local ip=$1; shift; ssh -i "$WORK/peer-key" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o LogLevel=ERROR "ubuntu@$ip" "$@"; }
ssh_peer() { ssh_to "$PEER_FIP" "$@"; }
ssh_peer2() { ssh_to "$PEER2_FIP" "$@"; }
ubuntu_image() { ibmcloud is images --visibility public --output json | python3 -c "import json,sys;print(next(i['id'] for i in json.load(sys.stdin) if i['name'].startswith('ibm-ubuntu-24-04') and 'amd64' in i['name'] and i['status']=='available'))"; }

# Reading the gateway (HA: the pods are vng-<gw> and vngb-<gw>).
jp() { k -n $NS get vng $GW -o jsonpath="$1" 2>/dev/null; }
gw_fip() { jp '{.status.floatingIP}'; }
active() { jp '{.status.highAvailability.activeMember}'; }
standby_ready() { jp '{.status.highAvailability.standbyReady}'; }
pod_of() { if [ "$1" = 0 ]; then echo "vng-$GW"; else echo "vngb-$GW"; fi; }
gw_ok() { [ "$(jp '{.status.phase}')" = Ready ] && [ "$(standby_ready)" = true ]; }
gw_fip_ok() { gw_ok && [ -n "$(gw_fip)" ]; }
active_pod() { local a; a=$(active); [ -n "$a" ] && pod_of "$a"; }
# gx <command...>: run in the active member's router container.
gx() { k -n $NS exec "$(active_pod)" -c gateway -- "$@"; }
# pod_field <0|1> <jsonpath>: a field of that member's router pod.
pod_field() { k -n $NS get pod "$(pod_of "$1")" -o jsonpath="$2" 2>/dev/null; }
# member_has_ipsec <0|1>: the member's router pod mounts the IPsec Secret, is Ready and is not going away.
member_has_ipsec() { [ -z "$(pod_field "$1" '{.metadata.deletionTimestamp}')" ] && pod_field "$1" '{.spec.volumes[*].name}' | tr ' ' '\n' | grep -qx gw-ipsec && [ "$(pod_field "$1" '{.status.conditions[?(@.type=="Ready")].status}')" = True ]; }
# gw_vpn_ok: the gateway is settled and both router pods were rebuilt for the VPN.
gw_vpn_ok() { gw_ok && member_has_ipsec 0 && member_has_ipsec 1; }
pod_uids() { k -n $NS get pod "$(pod_of 0)" "$(pod_of 1)" -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.uid}{" "}{end}' 2>/dev/null; }

# Reading the VPN.
vp() { k -n $NS get vpcsitevpn $VPN -o jsonpath="$1" 2>/dev/null; }
conn_state() { vp "{.status.connections[?(@.name==\"$CONN\")].state}"; }
conn_since() { vp "{.status.connections[?(@.name==\"$CONN\")].since}"; }
vpn_ready() { [ "$(vp '{.status.phase}')" = Ready ]; }
tunnel_up() { vpn_ready && [ "$(conn_state)" = Up ]; }
# tunnel_up_since <UTC ISO time>: Up, with a session that began after that time.
tunnel_up_since() { tunnel_up && [[ "$(conn_since)" > "$1" ]]; }
conn_disabled() { [ "$(conn_state)" = Disabled ]; }
no_kernel_missing() { [ "$(vp '{.status.conditions[?(@.type=="KernelModulesMissing")].status}')" != True ]; }
iso_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
# journal_now: the time in the form `journalctl --since` reads on the peers.
journal_now() { date -u '+%Y-%m-%d %H:%M:%S UTC'; }
set_enabled() { k -n $NS patch vpcsitevpn $VPN --type=json -p "[{\"op\":\"add\",\"path\":\"/spec/connections/0/enabled\",\"value\":$1}]" >/dev/null; }
psk_secret() { # apply the key in $WORK/psk as the labelled Secret (the key never reaches the terminal)
  k -n $NS create secret generic $PSKSEC --from-file=psk="$WORK/psk" --dry-run=client -o yaml \
    | k label --local -f - vpc.rovs.ibm.com/psk=true -o yaml \
    | k apply -f - >/dev/null
}

# Guests. The Layer2 VM c and the LocalNet VM a each ping the peer every second
# and fetch its page every 3 s, writing "E2E <HH:MM:SS> ping PASS|FAIL" and
# "E2E <HH:MM:SS> http <code>" to the serial console. The peer page answers
# 200 only to an address of a gateway-side network (so the peer saw the VM's
# own address, not a translated one). A second loop writes "ping2 PASS|FAIL" for the
# certificate peer of T20-7.
guest_script() {
  cat <<EOF
#!/bin/bash
o() { echo "E2E \$(date -u +%T) \$*" > /dev/ttyS0; }
(while :; do if ping -c1 -W1 -q $PEER_ADDR >/dev/null; then o ping PASS; else o ping FAIL; fi; sleep 1; done) &
(while :; do if ping -c1 -W1 -q $PEER2_ADDR >/dev/null; then o ping2 PASS; else o ping2 FAIL; fi; sleep 3; done) &
while :; do o http \$(curl -s -m 2 -o /dev/null -w %{http_code} http://$PEER_ADDR:8080/); sleep 3; done
EOF
}
guest_extra() {
  # gzip keeps the cloud-init data under KubeVirt's 2048 byte limit
  local b64; b64=$(guest_script | gzip -9n | base64 | tr -d '\n')
  echo "                  - [sh, -c, 'echo $b64 | base64 -d | gunzip > /usr/local/bin/t20-loops && chmod +x /usr/local/bin/t20-loops && nohup /usr/local/bin/t20-loops >/dev/null 2>&1 &']"
}
probe() { has_probe $NS "$1" "$2" "$MARK"; }
# recovery <vm> <HH:MM:SS>: seconds from the last good ping to the first good ping
# of the first outage after the time (guest clock only); 0 for none, -1 for no recovery.
recovery() {
  probe_since $NS "$1" "$2" | tr -d '\r' | awk '
    $3=="ping" { split($2,a,":"); s=a[1]*3600+a[2]*60+a[3]
      if ($4=="PASS") { if (!f) p=s; else if (!r) r=s }
      else if (!r && !f) f=s }
    END { if (!f) print 0; else if (!r) print -1; else print r-(p?p:f) }'
}
last_ping_passes() { [ "$(probe_log $NS "$1" | tr -d '\r' | awk '$3=="ping"{l=$4} END{print l}')" = PASS ]; }
shift_secs() { python3 -c "import sys,datetime as d;t=d.datetime.strptime('$1','%H:%M:%S')+d.timedelta(seconds=$2);print(t.strftime('%H:%M:%S'))"; }

free() {
  k get clusteruserdefinednetwork $UP >/dev/null 2>&1 && return 0  # a rerun over its own networks
  local clash
  clash=$(ibmcloud is subnets --vpc "$VPC_ID" --all-resource-groups --output json | python3 -c "import json,sys,ipaddress as i;print(' '.join(s['name'] for s in json.load(sys.stdin) if i.ip_network('$UP_CIDR').overlaps(i.ip_network(s['ipv4_cidr_block'])) and not s['name'].startswith('$NAME')))")
  [ -z "$clash" ] || { echo "$UP_CIDR overlaps existing subnet: $clash"; return 1; }
  ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -v "$NAME" | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$UP_VLAN\"" || { echo "VLAN $UP_VLAN is in use"; return 1; }
}

# others_snapshot: name=uid of every router pod outside this test's namespace.
others_snapshot() {
  k get pods -A -o json | pj "'\n'.join(sorted(p['metadata']['namespace']+'/'+p['metadata']['name']+'='+p['metadata']['uid'] for p in d['items'] if p['metadata']['namespace']!='$NS' and p['metadata']['name'].startswith(('vng-','vngb-'))))"
}

# peer_secrets <gateway FIP> <peer FIP> <key>: the peer's swanctl secrets.
peer_secrets() { printf 'secrets {\n  ike-gw { id-1 = %s\n           id-2 = %s\n           secret = "%s" }\n}\n' "$2" "$1" "$3"; }

# whoami_files <address>: cloud-init files for the page that answers 200 only to an address
# of a gateway-side network. The whoami unit's journal logs the source of every request.
whoami_files() {
  cat <<EOF
  - path: /usr/local/bin/whoami-server
    permissions: "0755"
    content: |
      #!/usr/bin/python3
      import http.server, ipaddress
      ok = [ipaddress.ip_network(n) for n in ("$L2_CIDR", "$UP_CIDR")]
      class H(http.server.BaseHTTPRequestHandler):
          def do_GET(self):
              src = self.client_address[0]
              code = 200 if any(ipaddress.ip_address(src) in n for n in ok) else 403
              self.send_response(code); self.end_headers(); self.wfile.write((src + "\n").encode())
      http.server.HTTPServer(("$1", 8080), H).serve_forever()
  - path: /etc/systemd/system/whoami.service
    content: |
      [Service]
      ExecStart=/usr/local/bin/whoami-server
      Restart=always
      [Install]
      WantedBy=multi-user.target
EOF
}

# peer_user_data <gateway floating IP>: cloud-init for the peer. It matches the operator's
# gateway config: IKEv2 with UDP encapsulation, IKE aes256gcm16-prfsha256-ecp256, ESP
# aes256gcm16-ecp256, its own id the peer's public IP and the gateway's id the gateway's
# floating IP. The peer never initiates (no start_action): the gateway starts the tunnel,
# and a "trap" or "start" child here with a 0.0.0.0/0 selector would capture the VM's own
# traffic (ssh, cloud-init). Selectors are the same in both modes: the gateway sends
# 0.0.0.0/0 both ways in route mode (the if_id interface decides) and exact networks in
# policy mode; the peer answers with its own narrower pair, which strongSwan's initiator
# accepts, so one peer config serves both. The peer network lives on a dummy interface
# (not the VM's subnet) so that only test traffic matches the policy.
peer_user_data() {
  cat <<EOF
#cloud-config
write_files:
  - path: /etc/swanctl/conf.d/gw.conf
    permissions: "0600"
    content: |
      connections {
        gw {
          version = 2
          local_addrs = %any
          remote_addrs = $1
          encap = yes
          proposals = aes256gcm16-prfsha256-ecp256
          local { auth = psk
                  id = PEER_FIP_HERE }
          remote { auth = psk
                   id = $1 }
          children {
            net {
              local_ts = $PEER_NET
              remote_ts = $L2_CIDR,$UP_CIDR
              esp_proposals = aes256gcm16-ecp256
            }
          }
        }
      }
  - path: /etc/swanctl/conf.d/secrets.conf
    permissions: "0600"
    content: |
$(peer_secrets "$1" PEER_FIP_HERE "$PSK" | sed 's/^/      /')
$(whoami_files "$PEER_ADDR")
runcmd:
  - [sh, -c, 'until curl -s -m 5 https://api.ipify.org >/dev/null; do sleep 5; done']
  - [sh, -c, 'DEBIAN_FRONTEND=noninteractive apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -y -q strongswan-swanctl charon-systemd']
  - [sh, -c, 'ip link add d0 type dummy && ip addr add $PEER_ADDR/24 dev d0 && ip link set d0 up']
  - [sysctl, -w, net.ipv4.conf.all.rp_filter=0]
  - [sh, -c, 'f=\$(curl -s -m 5 https://api.ipify.org); sed -i "s/PEER_FIP_HERE/\$f/" /etc/swanctl/conf.d/gw.conf /etc/swanctl/conf.d/secrets.conf']
  - [systemctl, restart, strongswan]
  - [sh, -c, 'sleep 3; swanctl --load-all']
  - [systemctl, enable, --now, whoami]
  - [touch, /var/lib/peer-ready]
EOF
}

peer_up() {
  local vpc sub sg key img inst vni me
  if [ -n "${PEER_IN_VPC:-}" ]; then
    vpc=$VPC_ID
    save PEER_IN_VPC 1
    save PEER_VPC "$vpc"
  else
    vpc=$(ibmcloud is vpc-create $NAME-peer --address-prefix-management manual --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
    save PEER_VPC "$vpc"
    wait_for 300 sh -c "ibmcloud is vpc $vpc --output json | grep -q '\"lifecycle_state\": \"stable\"'"
    ibmcloud is vpc-address-prefix-create $NAME-peer "$vpc" "$ZONE" "$PEER_PREFIX" >/dev/null || return 1
  fi
  sub=$(ibmcloud is subnet-create $NAME-peer "$vpc" --zone "$ZONE" --ipv4-cidr-block "$PEER_SUBNET" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  sg=$(ibmcloud is security-group-create $NAME-peer "$vpc" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  me=$(curl -4 -s -m 8 https://api.ipify.org)
  ibmcloud is security-group-rule-add "$sg" inbound tcp --port-min 22 --port-max 22 --remote "$me" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 500 --port-max 500 --remote "$GW_FIP" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 4500 --port-max 4500 --remote "$GW_FIP" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null || return 1
  key=$(ibmcloud is key-create $NAME-peer @"$WORK/peer-key.pub" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  save PEER_KEY "$key"
  img=$(ubuntu_image)
  ( umask 077; peer_user_data "$GW_FIP" > "$WORK/user-data" )
  inst=$(ibmcloud is instance-create $NAME-peer "$vpc" "$ZONE" cx2-2x4 "$sub" --image "$img" --keys "$key" --sgs "$sg" --user-data @"$WORK/user-data" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["primary_network_attachment"]["virtual_network_interface"]["id"]')
  local rc=$?
  rm -f "$WORK/user-data"
  [ $rc = 0 ] || return 1
  save PEER_VSI "${inst% *}"
  vni=${inst#* }
  ibmcloud is floating-ip-reserve $NAME-peer --vni "$vni" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["address"]' > "$WORK/peer-fip" || return 1
  save PEER_FIP_ID "$(cut -d' ' -f1 < "$WORK/peer-fip")"; save PEER_FIP "$(cut -d' ' -f2 < "$WORK/peer-fip")"
}

# T20-7: the second peer. It logs in with a certificate from a throwaway CA, so it needs
# no public address in its config. Its keys travel in cloud-init (the VPC keeps user data
# with the instance); they are throwaway and die with the test.
PKI="$WORK/pki"
b64() { base64 < "$1" | tr -d '\n'; }
unsave() { grep -v "^$1=" "$STATE" > "$STATE.tmp"; mv "$STATE.tmp" "$STATE"; unset "$1"; }

# peer2_user_data <gateway floating IP>: like the first peer, with pubkey auth and its own
# network. It never initiates; the gateway starts the tunnel.
peer2_user_data() {
  cat <<EOF
#cloud-config
write_files:
  - path: /etc/swanctl/conf.d/gw.conf
    permissions: "0600"
    content: |
      connections {
        gw {
          version = 2
          local_addrs = %any
          remote_addrs = $1
          encap = yes
          proposals = aes256gcm16-prfsha256-ecp256
          local { auth = pubkey
                  certs = peer.pem }
          remote { auth = pubkey
                   id = "$(pki_dn $GW_CN)"
                   cacerts = ca.pem }
          children {
            net {
              local_ts = $PEER2_NET
              remote_ts = $L2_CIDR,$UP_CIDR
              esp_proposals = aes256gcm16-ecp256
            }
          }
        }
      }
  - path: /etc/swanctl/x509/peer.pem
    encoding: b64
    content: $(b64 "$PKI/$PEER_CN.crt")
  - path: /etc/swanctl/x509ca/ca.pem
    encoding: b64
    content: $(b64 "$PKI/ca.crt")
  - path: /etc/swanctl/private/peer.key
    permissions: "0600"
    encoding: b64
    content: $(b64 "$PKI/$PEER_CN.key")
$(whoami_files "$PEER2_ADDR")
runcmd:
  - [sh, -c, 'until curl -s -m 5 https://api.ipify.org >/dev/null; do sleep 5; done']
  - [sh, -c, 'DEBIAN_FRONTEND=noninteractive apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -y -q strongswan-swanctl charon-systemd']
  - [sh, -c, 'ip link add d0 type dummy && ip addr add $PEER2_ADDR/24 dev d0 && ip link set d0 up']
  - [sysctl, -w, net.ipv4.conf.all.rp_filter=0]
  - [systemctl, restart, strongswan]
  - [sh, -c, 'sleep 3; swanctl --load-all']
  - [systemctl, enable, --now, whoami]
  - [touch, /var/lib/peer-ready]
EOF
}

# peer2_up: the VM, its security group and its floating IP, in the peer VPC.
peer2_up() {
  local sub sg img inst vni me
  sub=$(ibmcloud is subnets --vpc "$PEER_VPC" --output json | pj "next(x['id'] for x in d if x['name']=='$NAME-peer')") || return 1
  sg=$(ibmcloud is security-group-create $NAME-peer2 "$PEER_VPC" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || return 1
  save PEER2_SG "$sg"
  me=$(curl -4 -s -m 8 https://api.ipify.org)
  ibmcloud is security-group-rule-add "$sg" inbound tcp --port-min 22 --port-max 22 --remote "$me" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 500 --port-max 500 --remote "$GW_FIP" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 4500 --port-max 4500 --remote "$GW_FIP" >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null || return 1
  img=$(ubuntu_image)
  ( umask 077; peer2_user_data "$GW_FIP" > "$WORK/user-data" )
  inst=$(ibmcloud is instance-create $NAME-peer2 "$PEER_VPC" "$ZONE" cx2-2x4 "$sub" --image "$img" --keys "$PEER_KEY" --sgs "$sg" --user-data @"$WORK/user-data" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["primary_network_attachment"]["virtual_network_interface"]["id"]')
  local rc=$?
  rm -f "$WORK/user-data"
  [ $rc = 0 ] || return 1
  save PEER2_VSI "${inst% *}"
  vni=${inst#* }
  ibmcloud is floating-ip-reserve $NAME-peer2 --vni "$vni" --resource-group-id "$RG_ID" --output json | pj 'd["id"]+" "+d["address"]' > "$WORK/peer2-fip" || return 1
  save PEER2_FIP_ID "$(cut -d' ' -f1 < "$WORK/peer2-fip")"; save PEER2_FIP "$(cut -d' ' -f2 < "$WORK/peer2-fip")"
}

# own_sg: the uplink security group this script made, only if the gateway really uses it.
own_sg() {
  local sg; sg=$(named security-groups $NAME)
  [ -n "$sg" ] && [ "$sg" = "$(jp '{.spec.uplink.securityGroupIDs[0]}')" ] &&
    [ "$(ibmcloud is security-group "$sg" --output json | pj 'd["vpc"]["id"]')" = "$VPC_ID" ] && echo "$sg"
}
# udp_rule_ids <group> <port> <remote address>: inbound UDP rules for that port and source.
udp_rule_ids() { ibmcloud is security-group-rules "$1" --output json | pj "' '.join(r['id'] for r in d if r.get('direction')=='inbound' and r.get('protocol')=='udp' and r.get('port_min')==$2 and (r.get('remote') or {}).get('address')=='$3')"; }
# ike_rules <group> <remote address>: UDP 500 and 4500 in from that address, once.
ike_rules() {
  local p
  for p in 500 4500; do
    [ -n "$(udp_rule_ids "$1" $p "$2")" ] || ibmcloud is security-group-rule-add "$1" inbound udp --port-min $p --port-max $p --remote "$2" >/dev/null || return 1
  done
}

site_vpn_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSiteVPN
metadata: {name: $VPN, namespace: $NS}
spec:
  provider: gateway
  gatewayRef: $GW
  mode: $MODE
  localNetworks: [$L2_CIDR, $UP_CIDR]
  connections:
    - name: $CONN
      peerAddress: $PEER_FIP
      peerNetworks: [$PEER_NET]
      pskRef: {name: $PSKSEC, key: psk}
EOF
}

up() {
  free || exit 2
  # Router pods of other gateways, before this test touches anything (T20-0).
  [ -f "$WORK/others" ] || others_snapshot > "$WORK/others"
  printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels: {e2e-owner: vpn-gateway}\n' $NS | k apply -f - >/dev/null
  vpc_defaults
  local sg; sg=$(named security-groups $NAME)
  if [ -z "$sg" ]; then
    sg=$(ibmcloud is security-group-create $NAME "$VPC_ID" --resource-group-id "$RG_ID" --output json | pj 'd["id"]') || { echo "security group not created"; exit 1; }
    ibmcloud is security-group-rule-add "$sg" inbound icmp_tcp_udp --remote 10.0.0.0/8 >/dev/null &&
      ibmcloud is security-group-rule-add "$sg" inbound icmp_tcp_udp --remote $PEER_NET >/dev/null &&
      ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null || { echo "security group rules not added"; exit 1; }
  fi
  psk_secret || { echo "key Secret not made"; exit 1; }
  { localnet_cudn $UP $NS $UP_VLAN "$UP_CIDR"; echo ---
    l2_cudn $L2 $NS; echo ---
    cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink: {network: $UP, namespace: $NS, securityGroupIDs: ["$sg"], floatingIP: {enabled: true}, vpcRoutes: [{destination: $PEER_NET}]}
  highAvailability: {mode: ActiveStandby, failback: Manual}
  networks: [{name: $L2, kind: ClusterUserDefinedNetwork, address: 10.254.61.1/24}]
---
EOF
    vm vpngw-a $NS "    - {name: ln, cudnRef: $UP, securityGroups: [\"$sg\"], ipConfig: {mode: static, address: \"$A\"}}" "" "" "$(guest_extra)" no; echo ---
    vm vpngw-c $NS "    - {name: l2, cudnRef: $L2, ipConfig: {mode: static, address: \"$C\", prefixLength: 24, gateway: \"10.254.61.1\"}}" "" "" "$(guest_extra)" no
  } | k apply -f - >/dev/null || exit 1
  wait_for "$LIMIT" gw_fip_ok || { echo "gateway never Ready with a standby and a floating IP"; exit 1; }
  GW_FIP=$(gw_fip); save GW_FIP "$GW_FIP"
  # A state file can outlive its peer (a teardown finished by hand): build it again.
  if [ -n "${PEER_VSI:-}" ] && ! ibmcloud is instance "$PEER_VSI" >/dev/null 2>&1; then
    for v in PEER_IN_VPC PEER_VPC PEER_KEY PEER_VSI PEER_FIP_ID PEER_FIP; do grep -v "^$v=" "$STATE" > "$STATE.tmp"; mv "$STATE.tmp" "$STATE"; unset $v; done
  fi
  [ -n "${PEER_VSI:-}" ] || peer_up || { echo "the peer site could not be built"; exit 1; }
  . "$STATE"
  # The gateway's uplink group lets the peer's IKE and NAT-T packets in.
  ike_rules "$sg" "$PEER_FIP" || { echo "uplink security group rules for the peer not added"; exit 1; }
  wait_for 900 ssh_peer test -f /var/lib/peer-ready || { echo "the peer never finished cloud-init"; exit 1; }
  local cur; cur=$(vp '{.spec.mode}')
  if [ -n "$cur" ] && [ "$cur" != "$MODE" ]; then
    k -n $NS delete vpcsitevpn $VPN --wait=true --timeout=300s >/dev/null || { echo "old VPCSiteVPN not deleted"; exit 1; }
    wait_for "$LIMIT" gw_ok || { echo "gateway not settled after the old VPN went"; exit 1; }
  fi
  site_vpn_yaml | k apply -f - >/dev/null || { echo "VPCSiteVPN not accepted"; exit 1; }
  # The first VPN on a gateway rebuilds both router pods, one at a time, and the gateway
  # can look settled before that starts: wait for both pods to carry the IPsec Secret.
  wait_for "$LIMIT" gw_vpn_ok || { echo "gateway never settled with the VPN (both router pods Ready with the IPsec Secret)"; exit 1; }
  echo "up: gateway $GW_FIP, peer $PEER_FIP, mode $MODE, active member $(active)"
}

run_base() {
  local before after t0 chg n=$N

  MARK=$(now_utc)
  check "T20-$n VPCSiteVPN Ready and the connection Up within 5 min" wait_for 300 tunnel_up
  check "T20-$n no KernelModulesMissing condition" no_kernel_missing
  if [ "$MODE" = route ]; then
    check "T20-$n the active router pod has the interface gwx1" gx ip link show gwx1
  fi
  check "T20-$n the peer holds an established SA" ssh_peer "sudo swanctl --list-sas | grep -q ESTABLISHED"
  check "T20-$n Layer2 VM pings the peer" wait_for 300 probe vpngw-c "ping PASS"
  check "T20-$n LocalNet VM pings the peer" wait_for 300 probe vpngw-a "ping PASS"
  check "T20-$n the peer sees the Layer2 VM's own address (page 200)" wait_for 300 probe vpngw-c "http 200"
  check "T20-$n the peer sees the LocalNet VM's own address (page 200)" wait_for 300 probe vpngw-a "http 200"
  # T20-0: the router pods of every other gateway kept their UIDs.
  after=$(others_snapshot)
  check "T20-0 the VPN did not rebuild the router pods of other gateways" test "$after" = "$(cat "$WORK/others")"

  # T20-3: a new key on both sides. The peer ends its SA so that the gateway must log in
  # again, with the new key, once its pod has the new Secret; the operator picks the
  # change up on its periodic pass (up to 5 min).
  before=$(pod_uids)
  newkey; PSK=$(cat "$WORK/psk")
  chg=$(iso_now)
  psk_secret
  peer_secrets "$GW_FIP" "$PEER_FIP" "$PSK" | ssh_peer "sudo tee /etc/swanctl/conf.d/secrets.conf >/dev/null && sudo swanctl --load-creds" >/dev/null 2>&1
  ssh_peer "sudo swanctl --terminate --ike gw" >/dev/null 2>&1
  check "T20-3 the connection is Up again on the new key within 8 min" wait_for 480 tunnel_up_since "$chg"
  check "T20-3 the router pod UIDs are unchanged" test "$(pod_uids)" = "$before"
  MARK=$(now_utc)
  check "T20-3 the Layer2 VM reaches the peer on the new key" wait_for 120 probe vpngw-c "ping PASS"

  # T20-4: off and on.
  t0=$(now_utc); MARK=$t0
  set_enabled false
  check "T20-4 enabled false: the connection is Disabled" wait_for 300 conn_disabled
  check "T20-4 the peer is unreachable from the Layer2 VM" wait_for 300 probe vpngw-c "ping FAIL"
  MARK=$(now_utc)
  set_enabled true
  check "T20-4 enabled true: the connection is Up again" wait_for 300 tunnel_up
  check "T20-4 the peer is reachable again from the Layer2 VM" wait_for 300 probe vpngw-c "ping PASS"

  # T20-5: kill the active member. The outage runs from the last good ping to the first good
  # ping after it (guest clock only, resolution about 2 s, so it slightly overstates).
  local victim secs_l2 secs_ln
  victim=$(active_pod)
  t0=$(shift_secs "$(now_utc)" -10)
  k -n $NS delete pod "$victim" --grace-period=0 --force >/dev/null 2>&1
  wait_for 120 has_probe $NS vpngw-c "ping FAIL" "$t0" || true
  wait_for 180 last_ping_passes vpngw-c
  wait_for 180 last_ping_passes vpngw-a
  secs_l2=$(recovery vpngw-c "$t0"); secs_ln=$(recovery vpngw-a "$t0")
  echo "T20-5 measured: Layer2 VM outage ${secs_l2} s, LocalNet VM outage ${secs_ln} s (killed $victim)"
  check "T20-5 the Layer2 VM reaches the peer again within 30 s (${secs_l2} s)" test "$secs_l2" -ge 0 -a "$secs_l2" -le 30
  wait_for 600 gw_ok
  check "T20-5 the connection is Up on the new active member" wait_for 300 tunnel_up
}

# T20-6: close UDP 4500 in the uplink group this script made, then open it again.
ports_cond() { vp '{.status.conditions[?(@.type=="PeerPortsClosed")].status}'; }
ports_closed() { [ "$(ports_cond)" = True ] && vp '{.status.conditions[?(@.type=="PeerPortsClosed")].message}' | grep -q 4500; }
ports_open() { [ "$(ports_cond)" = False ]; }
step_ports() {
  local sg rid id
  sg=$(own_sg) || { check "T20-6 the uplink security group is the one this script made" false; return 0; }
  rid=$(udp_rule_ids "$sg" 4500 "$PEER_FIP")
  [ -n "$rid" ] || { check "T20-6 the group has a UDP 4500 rule for the peer" false; return 0; }
  for id in $rid; do ibmcloud is security-group-rule-delete "$sg" "$id" -f >/dev/null; done
  check "T20-6 UDP 4500 closed: PeerPortsClosed is True and names 4500 within 6 min" wait_for 360 ports_closed
  ike_rules "$sg" "$PEER_FIP"
  check "T20-6 UDP 4500 open again: PeerPortsClosed is False within 6 min" wait_for 360 ports_open
  check "T20-6 the connection is Up" wait_for 300 tunnel_up
}

# T20-7: a certificate peer.
cert_state() { vp '{.status.connections[?(@.name=="cert")].state}'; }
cert_up() { vpn_ready && [ "$(cert_state)" = Up ]; }
# cert_relogin_since <journal time>: the certificate peer logged an IKE login after that
# time and the connection is Up. The status `since` cannot show this: it moves only when
# the state changes, and an Up-to-Up login keeps it.
cert_relogin_since() {
  ssh_peer2 "sudo journalctl -u strongswan --since '$1' --no-pager | grep -qE 'IKE_SA gw\[[0-9]+\] established between'" && cert_up
}
pki_ready() {
  mkdir -p "$PKI" && chmod 700 "$PKI" || return 1
  [ -f "$PKI/ca.crt" ] || pki_ca "$PKI" || return 1
  [ -f "$PKI/$GW_CN.crt" ] || pki_leaf "$PKI" $GW_CN || return 1
  [ -f "$PKI/$PEER_CN.crt" ] || pki_leaf "$PKI" $PEER_CN
}
# labelled_secret <create command...>: apply the Secret that command makes, with the
# certificate label (the files never reach the terminal).
labelled_secret() {
  k -n $NS create secret "$@" --dry-run=client -o yaml \
    | k label --local -f - vpc.rovs.ibm.com/vpn-cert=true -o yaml \
    | k apply -f - >/dev/null
}
cert_secrets() {
  labelled_secret tls $GWCERT --cert="$PKI/$GW_CN.crt" --key="$PKI/$GW_CN.key" &&
    labelled_secret generic $CASEC --from-file=ca.crt="$PKI/ca.crt"
}
make_cert_secrets() { pki_ready && cert_secrets; }
rotate_gw_cert() { pki_leaf "$PKI" $GW_CN && cert_secrets; }
# peer2_ensure: the second peer exists, is let in through the uplink group and has finished cloud-init.
peer2_ensure() {
  if [ -n "${PEER2_VSI:-}" ] && ! ibmcloud is instance "$PEER2_VSI" >/dev/null 2>&1; then
    local v; for v in PEER2_SG PEER2_VSI PEER2_FIP_ID PEER2_FIP; do unsave $v; done
  fi
  if [ -z "${PEER2_VSI:-}" ]; then pki_ready && peer2_up || return 1; fi
  . "$STATE"
  ike_rules "$(own_sg)" "$PEER2_FIP" || return 1
  wait_for 900 ssh_peer2 test -f /var/lib/peer-ready
}
cert_conn_json() { printf '{"name":"cert","peerAddress":"%s","peerNetworks":["%s"],"certRef":"%s","peerID":"%s","peerCARef":"%s"}' "$PEER2_FIP" "$PEER2_NET" "$GWCERT" "$(pki_dn $PEER_CN)" "$CASEC"; }
drop_cert_conn() {
  local i; i=$(vp '{.spec.connections[*].name}' | tr ' ' '\n' | grep -nx cert | cut -d: -f1)
  [ -z "$i" ] || k -n $NS patch vpcsitevpn $VPN --type=json -p "[{\"op\":\"remove\",\"path\":\"/spec/connections/$((i - 1))\"}]" >/dev/null
}
add_cert_conn() { drop_cert_conn && k -n $NS patch vpcsitevpn $VPN --type=json -p "[{\"op\":\"add\",\"path\":\"/spec/connections/-\",\"value\":$(cert_conn_json)}]" >/dev/null; }
# peer2_saw_subject: the peer logged the gateway's certificate subject when it logged in.
peer2_saw_subject() {
  local dn; dn=$(pki_dn $GW_CN)
  ssh_peer2 "sudo journalctl -u strongswan --no-pager | grep -qF '$dn' || sudo swanctl --list-sas | grep -qF '$dn'"
}
# cert_checks: everything that needs the certificate connection; the caller removes it.
cert_checks() {
  local before chg
  MARK=$(now_utc)
  check "T20-7 the certificate connection is Up within 8 min" wait_for 480 cert_up
  check "T20-7 the peer holds an established SA" ssh_peer2 "sudo swanctl --list-sas | grep -q ESTABLISHED"
  check "T20-7 the peer logged the gateway's certificate subject" wait_for 120 peer2_saw_subject
  check "T20-7 the Layer2 VM pings the certificate peer" wait_for 300 probe vpngw-c "ping2 PASS"
  # A new certificate with a new key, in the same Secret: the operator sees the changed
  # file and restarts that tunnel only.
  before=$(pod_uids); chg=$(journal_now)
  if rotate_gw_cert; then check "T20-7 a new gateway certificate and key are stored in place" true; else check "T20-7 a new gateway certificate and key are stored in place" false; return 0; fi
  check "T20-7 the connection is Up again on the new certificate within 8 min" wait_for 480 cert_relogin_since "$chg"
  check "T20-7 the router pod UIDs are unchanged" test "$(pod_uids)" = "$before"
  MARK=$(now_utc)
  check "T20-7 the Layer2 VM pings the certificate peer on the new certificate" wait_for 180 probe vpngw-c "ping2 PASS"
}
step_cert() {
  if peer2_ensure; then check "T20-7 the certificate peer is built and ready" true; else check "T20-7 the certificate peer is built and ready" false; return 0; fi
  if make_cert_secrets; then check "T20-7 the throwaway CA and certificates are in two labelled Secrets" true; else check "T20-7 the throwaway CA and certificates are in two labelled Secrets" false; return 0; fi
  if add_cert_conn; then
    check "T20-7 the VPN accepts a certificate connection" true
    cert_checks
  else
    check "T20-7 the VPN accepts a certificate connection" false
  fi
  # One exit: back to the one key connection, so that the later steps see what the first ones saw.
  check "T20-7 the certificate connection is removed" drop_cert_conn
  check "T20-7 the key connection is still Up" wait_for 300 tunnel_up
}

# T20-8: translate the Layer2 network (route mode: the peer's selectors follow the mapped range).
translate_patch() {
  if [ "$1" = on ]; then
    k -n $NS patch vpcsitevpn $VPN --type=json -p "[{\"op\":\"add\",\"path\":\"/spec/connections/0/translate\",\"value\":[{\"local\":\"$L2_CIDR\",\"mapped\":\"$MAP_CIDR\"}]}]" >/dev/null
  else
    k -n $NS patch vpcsitevpn $VPN --type=json -p '[{"op":"remove","path":"/spec/connections/0/translate"}]' >/dev/null
  fi
}
# peer_remote_ts <ranges>: the peer accepts those gateway-side ranges, and ends its SA so that
# the gateway logs in again. Each remote step is checked; a failure says which.
peer_remote_ts() {
  ssh_peer "sudo sed -i 's#remote_ts = .*#remote_ts = $1#' /etc/swanctl/conf.d/gw.conf" || { echo "T20-8: the peer's config could not be changed" >&2; return 1; }
  ssh_peer "sudo swanctl --load-all >/dev/null" || { echo "T20-8: the peer could not load its config" >&2; return 1; }
  ssh_peer "sudo swanctl --terminate --ike gw >/dev/null || ! sudo swanctl --list-sas | grep -q ESTABLISHED" || { echo "T20-8: the peer could not end its SA" >&2; return 1; }
}
# tunnels_translate <on|off>: the active router pod's tunnels.json does (on) or does not (off)
# map a local network to MAP_CIDR.
tunnels_translate() { local got; got=$(gx cat /etc/gw-ipsec/tunnels.json | pj "any(x.get('mapped')=='$MAP_CIDR' for t in d['tunnels'] for x in t.get('translate') or [])") && [ "$got" = "$([ "$1" = on ] && echo True || echo False)" ]; }
# peer_child_since <journal time> <range>: the peer set up a CHILD_SA after that time and
# its SA now lists the range, so the gateway started the child afresh with the new ranges.
peer_child_since() {
  ssh_peer "sudo journalctl -u strongswan --since '$1' --no-pager | grep -qE 'CHILD_SA net\{[0-9]+\} established'" &&
    ssh_peer "sudo swanctl --list-sas | grep -qF '$2'"
}
peer_saw_source() { ssh_peer "sudo journalctl -u whoami --since '-2 min' --no-pager | grep -qF '$1 - -'"; }
# translate_change <on|off> <peer ranges>: set or remove the translation and the peer's ranges.
# The proofs below follow; this only gets the two sides into step.
# In route mode a translate change only changes the router's nft rules, so the gateway
# does not restart the tunnel and no new session time can be waited for; the peer ends
# its SA and the gateway starts a fresh one from its config, which takes the peer's new
# ranges.
translate_change() {
  local t0; t0=$(journal_now)
  translate_patch "$1" || { echo "T20-8: the translate change was refused" >&2; return 1; }
  peer_remote_ts "$2" || return 1
  # the operator applies the change on its pass (up to 5 min)
  wait_for 480 tunnels_translate "$1" || { echo "T20-8: the active router pod's tunnels.json never showed translate $1" >&2; return 1; }
  wait_for 300 tunnel_up || { echo "T20-8: the connection did not come Up after the change" >&2; return 1; }
  wait_for 300 ssh_peer "sudo swanctl --list-sas | grep -q ESTABLISHED" || { echo "T20-8: the peer holds no established SA after the change" >&2; return 1; }
  wait_for 300 peer_child_since "$t0" "${2%%,*}" || { echo "T20-8: the gateway started no fresh CHILD_SA carrying ${2%%,*}" >&2; return 1; }
}
step_translate() {
  if [ "$MODE" != route ]; then echo "T20-8 skipped: translation is tested in route mode"; return 0; fi
  if ! translate_change on "$MAP_CIDR,$UP_CIDR"; then
    check "T20-8 translate $L2_CIDR to $MAP_CIDR and the peer's ranges changed together" false
    translate_change off "$L2_CIDR,$UP_CIDR"
    return 0
  fi
  check "T20-8 the peer's page sees the mapped source address $MAP_C" wait_for 300 peer_saw_source "$MAP_C"
  check "T20-8 the peer pings the Layer2 VM at its mapped address" wait_for 300 ssh_peer "ping -c2 -W2 -I $PEER_ADDR $MAP_C"
  translate_change off "$L2_CIDR,$UP_CIDR"
  MARK=$(now_utc)
  check "T20-8 translation removed: the peer sees the Layer2 VM's own address again (page 200)" wait_for 300 probe vpngw-c "http 200"
}

# T20-9: the BFF trace from a VM to a peer address enters the tunnel.
trace_enters_tunnel() { # <src ns/vm>
  curl -sk --max-time 30 -H "@$WORK/hdr" "https://localhost:$TRACE_PORT/api/v1/traceflow?src=$1&dst=$PEER_ADDR&proto=icmp" > "$WORK/trace.json" &&
    python3 -c "
import json,sys
d=json.load(open('$WORK/trace.json'))
h=d['hops']
i=[n for n,x in enumerate(h) if x['kind']=='ipsecTunnel']
# the guest hop (the VM's own firewall, never decisive) may follow the tunnel hop
assert d['verdict']=='allowed' and i and h[i[0]]['decision']=='forward' and all(x['kind']=='guest' for x in h[i[0]+1:])"
}
step_trace() {
  local pf
  k -n $NS get sa viewer >/dev/null 2>&1 || k -n $NS create sa viewer >/dev/null
  k get clusterrolebinding $NAME-viewer >/dev/null 2>&1 || k create clusterrolebinding $NAME-viewer --clusterrole=rovs-vpc-cni-lite-viewer --serviceaccount="$NS:viewer" >/dev/null
  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$TRACE_PORT:8443" >/dev/null 2>&1 &
  pf=$!
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n $NS create token viewer --duration=30m)" > "$WORK/hdr" )
  sleep 5
  check "T20-9 trace from the Layer2 VM to $PEER_ADDR ends with the ipsecTunnel hop, forward" wait_for 120 trace_enters_tunnel $NS/vpngw-c
  check "T20-9 trace from the LocalNet VM to $PEER_ADDR ends with the ipsecTunnel hop, forward" wait_for 120 trace_enters_tunnel $NS/vpngw-a
  kill $pf 2>/dev/null; rm -f "$WORK/hdr"
}

run() {
  [ -n "${PEER_FIP:-}" ] && [ -n "$(active_pod)" ] || { echo "run up first"; exit 2; }
  [ "$(vp '{.spec.mode}')" = "$MODE" ] || { echo "the VPCSiteVPN is in mode $(vp '{.spec.mode}'), not $MODE: run MODE=$MODE up"; exit 2; }
  [ "${T20_SKIP_BASE:-}" = 1 ] || run_base
  [ "${T20_SKIP_PORTS:-}" = 1 ] || step_ports
  [ "${T20_SKIP_CERT:-}" = 1 ] || step_cert
  [ "${T20_SKIP_TRANSLATE:-}" = 1 ] || step_translate
  [ "${T20_SKIP_TRACE:-}" = 1 ] || step_trace
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  local left what id
  [ -f "$STATE" ] && . "$STATE" # under `all`, ids saved by up and run
  pkill -f "port-forward svc/rovs-vpc-cni-lite-bff $TRACE_PORT:8443" 2>/dev/null
  k delete ns $NS --ignore-not-found --wait=true --timeout=900s >/dev/null
  k delete clusteruserdefinednetwork $UP $L2 --ignore-not-found --wait=true --timeout=600s >/dev/null
  k delete clusterrolebinding $NAME-viewer --ignore-not-found >/dev/null
  # By name too, in case the id was never saved.
  for id in $(named floating-ips $NAME-peer2); do ibmcloud is floating-ip-release "$id" -f >/dev/null 2>&1; done
  [ -n "${PEER2_FIP_ID:-}" ] && ibmcloud is floating-ip-release "$PEER2_FIP_ID" -f >/dev/null 2>&1
  for id in $(named instances $NAME-peer2); do ibmcloud is instance-delete "$id" -f >/dev/null 2>&1; wait_for 600 sh -c "! ibmcloud is instance $id >/dev/null 2>&1"; done
  [ -n "${PEER2_VSI:-}" ] && { ibmcloud is instance-delete "$PEER2_VSI" -f >/dev/null 2>&1; wait_for 600 sh -c "! ibmcloud is instance $PEER2_VSI >/dev/null 2>&1"; }
  [ -n "${PEER_FIP_ID:-}" ] && ibmcloud is floating-ip-release "$PEER_FIP_ID" -f >/dev/null 2>&1
  [ -n "${PEER_VSI:-}" ] && { ibmcloud is instance-delete "$PEER_VSI" -f >/dev/null 2>&1; wait_for 600 sh -c "! ibmcloud is instance $PEER_VSI >/dev/null 2>&1"; }
  [ -n "${PEER_KEY:-}" ] && ibmcloud is key-delete "$PEER_KEY" -f >/dev/null 2>&1
  if [ -n "${PEER_VPC:-}" ]; then
    # In the main VPC (PEER_IN_VPC) only the subnet this script made goes; a peer VPC goes whole.
    for id in $(ibmcloud is subnets --vpc "$PEER_VPC" --output json 2>/dev/null | subnets_to_delete); do wait_for 900 ibmcloud is subnet-delete "$id" -f; done
    for id in $(named security-groups $NAME-peer2) $(named security-groups $NAME-peer); do wait_for 300 ibmcloud is security-group-delete "$id" -f; done
    [ -n "${PEER_IN_VPC:-}" ] || wait_for 600 ibmcloud is vpc-delete "$PEER_VPC" -f
  fi
  for id in $(named security-groups $NAME); do wait_for 300 ibmcloud is security-group-delete "$id" -f || echo "security group $id not deleted"; done
  left=""
  for what in floating-ips subnets virtual-network-interfaces security-groups instances vpcs keys; do
    left+=$(ibmcloud is "$what" --all-resource-groups --output json 2>/dev/null | jq -r --arg w "$what" '.[] | select(.name | contains("nrt-e2e-vpngw")) | "\($w) \(.name) \(.id)\n"')
  done
  local rt; rt=$(ibmcloud is vpc "$VPC_ID" --output json | pj 'd["default_routing_table"]["id"]')
  left+=$(ibmcloud is vpc-routing-table-routes "$VPC_ID" "$rt" --output json 2>/dev/null | jq -r --arg d "$PEER_NET" '.[] | select(.destination == $d) | "route \(.name) \(.id)\n"')
  left+=$(k get clusterrolebinding -o name | grep "$NAME" | sed 's/^/clusterrolebinding /')
  check "T20-10 nothing named $NAME is left in the VPC or the cluster roles" test -z "$left"
  [ -z "$left" ] || printf '%s' "$left"
  check "T20-10 namespace $NS is gone from the cluster" sh -c "! oc --context '$CTX' get ns $NS"
  check "T20-10 no gateway network of that name is left in the cluster" sh -c "[ -z \"\$(oc --context '$CTX' get clusteruserdefinednetworks.k8s.ovn.org -o name | grep $NAME)\" ]"
  [ -z "$left" ] && rm -rf "$STATE" "$WORK/others" "$WORK/pki" "$WORK/hdr" "$WORK/peer2-fip"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a namespace of this name that this script did not make.
guard() {
  local owner
  if owner=$(k get ns $NS -o jsonpath='{.metadata.labels.e2e-owner}' 2>/dev/null); then
    [ "$owner" = vpn-gateway ] || { echo "$CTX has a namespace $NS this script did not make"; exit 2; }
  fi
}

case "${1:-}" in up|run|down|all) guard; ( set -a; . "$REPO/.env"; ibmcloud login --apikey "$IC_API_KEY" -r eu-de -q >/dev/null ) || { echo "IBM Cloud login failed"; exit 2; } ;; esac
case "${1:-}" in
  up) up ;;
  run) run ;;
  down) down ;;
  all) trap down EXIT; up && run ;;
  *) usage; exit 2 ;;
esac
