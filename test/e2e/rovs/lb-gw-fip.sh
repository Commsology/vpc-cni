#!/bin/bash
# Live test T16d: gateway load balancers on an HA gateway with a floating IP.
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/lb-gw-fip.sh [up|check|down|all]
#
# Everything it creates is named lb-t16d. An HA gateway (two router pods) has an
# uplink with a floating IP and a Layer2 network (10.96.0.0/24, DHCP pool
# .100-.200). Server VMs a and b (fixed addresses) and d (a plain KubeVirt VM
# that gets its address from the gateway's DHCP) answer HTTP on 8080 and UDP on
# 9000 with their host name. Load balancer web puts TCP 80 and UDP 5353 on the
# VIP 10.96.0.5; load balancer pub puts TCP 80 on the floating IP. Client VM c
# calls web every two minutes; this machine calls pub every half second.
#
#   T16d-1  the router and the console preview find d by its DHCP lease
#   T16d-2  pub answers from the internet, on the floating IP
#   T16d-3  kill the active router pod: both load balancers keep working
#   T16d-4  delete: the floating IP stops answering on port 80
#
# BILLS: the floating IP bills by the hour while it exists. Run `down` after.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
T16D_CIDR=${T16D_CIDR:-10.250.3.192/26} # inside the VPC address prefix 10.250.0.0/22
T16D_VLAN=${T16D_VLAN:-318}
APP=${APP_NS:-rovs-vpc-cni-lite}
PORT=${PORT:-18446}
NS=lb-t16d
GW=gw
UPLINK=lb-t16d-vlan$T16D_VLAN
L2=lb-t16d-l2
SEG=10.96.0
VIP=$SEG.5
GOAL_KILL_PUB=15 # seconds, the gateway HA goal for inbound traffic after a pod kill
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C lb-t16d -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")
export E2E_PUBKEY

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh

sg_id() { ibmcloud is security-groups --output json | python3 -c "import json,sys;print(next((s['id'] for s in json.load(sys.stdin) if s['name']=='lb-t16d-uplink'),''))"; }
my_ip() { curl -s --max-time 8 https://1.1.1.1/cdn-cgi/trace | sed -n 's/^ip=//p'; }
sg_create() { # inbound TCP 80 from this machine only, all outbound
  local id me; me=$(my_ip); [ -n "$me" ] || { echo "cannot read this machine's public address" >&2; return 1; }
  id=$(ibmcloud is security-group-create lb-t16d-uplink "$VPC_ID" --resource-group-id "$RG_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])')
  ibmcloud is security-group-rule-add "$id" inbound tcp --port-min 80 --port-max 80 --remote "$me" >/dev/null
  ibmcloud is security-group-rule-add "$id" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null
  echo "$id"
}

l2_ref() { echo "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"$SEG.$1\", prefixLength: 24, gateway: \"$SEG.1\"}}"; }
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
labelled() { awk -v kv="$1" '{print} /^  namespace: / && !done {split(kv,a,"="); print "  labels: {" a[1] ": " a[2] "}"; done=1}'; }

# servers: TCP 8080 serves the host name, UDP 9000 answers with it.
servers() {
  local udp tcp
  udp=$(printf '%s\n' '#!/usr/bin/python3' 'import socket' 's=socket.socket(socket.AF_INET,socket.SOCK_DGRAM)' "s.bind(('0.0.0.0',9000))" 'n=socket.gethostname().encode()' 'while True:' '    d,a=s.recvfrom(100)' '    s.sendto(n,a)' | base64 | tr -d '\n')
  tcp=$(printf '%s\n' '[Unit]' 'After=network-online.target' '[Service]' 'ExecStart=/usr/bin/python3 -m http.server 8080 --directory /srv/www --bind 0.0.0.0' 'Restart=always' '[Install]' 'WantedBy=multi-user.target' | base64 | tr -d '\n')
  cat <<EOT
                  - [mkdir, -p, /srv/www]
                  - [sh, -c, 'hostname > /srv/www/index.html']
                  - [sh, -c, 'echo $tcp | base64 -d > /etc/systemd/system/lb-web.service']
                  - [sh, -c, 'echo $udp | base64 -d > /usr/local/bin/udp-echo && chmod 755 /usr/local/bin/udp-echo']
                  - [sh, -c, 'printf "[Unit]\nAfter=network-online.target\n[Service]\nExecStart=/usr/local/bin/udp-echo\nRestart=always\n[Install]\nWantedBy=multi-user.target\n" > /etc/systemd/system/lb-udp.service']
                  - [systemctl, daemon-reload]
                  - [systemctl, enable, --now, lb-web.service, lb-udp.service]
EOT
}

# dhcp_vm <name> <node>: a plain KubeVirt VM labelled app=web, only on the
# Layer2 network, that takes its address from the gateway's DHCP.
dhcp_vm() {
  cat <<EOF
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: $1, namespace: $NS, labels: {app: web}}
spec:
  runStrategy: Always
  dataVolumeTemplates:
    - metadata: {name: $1-disk}
      spec:
        sourceRef: {kind: DataSource, name: fedora, namespace: openshift-virtualization-os-images}
        storage: {resources: {requests: {storage: 30Gi}}}
  template:
    metadata: {labels: {kubevirt.io/domain: $1}}
    spec:
      nodeSelector: {kubernetes.io/hostname: $2}
      domain:
        cpu: {cores: 2}
        memory: {guest: 4Gi}
        devices:
          disks:
            - {name: rootdisk, disk: {bus: virtio}}
            - {name: cloudinitdisk, disk: {bus: virtio}}
          interfaces: [{name: l2net, bridge: {}}]
      networks: [{name: l2net, multus: {networkName: $L2}}]
      terminationGracePeriodSeconds: 30
      volumes:
        - {name: rootdisk, dataVolume: {name: $1-disk}}
        - name: cloudinitdisk
          cloudInitNoCloud:
            userData: |
              #cloud-config
              user: fedora
              ssh_authorized_keys:
                - $E2E_PUBKEY
              runcmd:
$(servers | sed 's/^  //')
EOF
}

gateway_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink: {network: $UPLINK, namespace: $NS, securityGroupIDs: ["$SG"], floatingIP: {enabled: true}}
  highAvailability: {mode: ActiveStandby, failback: Manual}
  dhcp: {enabled: true}
  networks:
    - {name: $L2, kind: ClusterUserDefinedNetwork, address: $SEG.1/24, dhcp: {range: {start: $SEG.100, end: $SEG.200}}}
EOF
}

web_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCLoadBalancer
metadata: {name: web, namespace: $NS}
spec:
  exposure: segment
  placement: {gateway: $GW, network: $L2, vip: $VIP}
  listeners:
    - {name: web, protocol: tcp, port: 80, pool: web}
    - {name: echo, protocol: udp, port: 5353, pool: echo}
  pools:
    - name: web
      protocol: tcp
      members: {selector: {matchLabels: {app: web}}, network: $L2, port: 8080}
      monitor: {type: tcp}
    - name: echo
      protocol: udp
      members: {selector: {matchLabels: {app: web}}, network: $L2, port: 9000}
      monitor: {type: udp}
EOF
}

pub_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCLoadBalancer
metadata: {name: pub, namespace: $NS}
spec:
  exposure: public
  placement: {gateway: $GW}
  listeners:
    - {name: web, protocol: http, port: 80, pool: web}
  pools:
    - name: web
      protocol: http
      members: {selector: {matchLabels: {app: web}}, network: $L2, port: 8080}
      monitor: {type: http}
EOF
}

# Reading the gateway and the load balancers.
jp() { k -n $NS get vng $GW -o jsonpath="$1"; }
active() { jp '{.status.highAvailability.activeMember}'; }
member() { jp "{.status.highAvailability.members[$1].$2}"; } # <index> <field>
pod_of() { if [ "$1" = 0 ]; then echo "vng-$GW"; else echo "vngb-$GW"; fi; }
gw_ok() { [ "$(jp '{.status.phase}')" = Ready ] && [ "$(jp '{.status.highAvailability.standbyReady}')" = true ]; }
active_changed_from() { local a; a=$(active); [ -n "$a" ] && [ "$a" != "$1" ]; }
fip_on_member() {
  local fid vni
  fid=$(jp '{.status.floatingIPID}'); vni=$(member "$1" uplinkVNIID)
  [ -n "$fid" ] && [ -n "$vni" ] && ibmcloud is floating-ip "$fid" --output json | grep -q "$vni"
}
vlb() { k -n $NS get vpcloadbalancer "$2" -o jsonpath="$1" 2>/dev/null; }
phase_is() { [ "$(vlb '{.status.phase}' "$2")" = "$1" ]; }
# member_addr <lb> <vm>: the address the router serves that VM at, in pool web.
member_addr() { vlb "{.status.pools[?(@.name=='web')].members[?(@.vm=='$2')].address}" "$1"; }
member_ok() { [ "$(vlb "{.status.pools[?(@.name=='web')].members[?(@.vm=='$2')].health}" "$1")" = ok ]; }
in_pool() { case $1 in "$SEG".1[0-9][0-9]|"$SEG".200) return 0 ;; esac; return 1; } # an address in the DHCP pool
holds_vip() { k -n $NS exec "$(pod_of "$1")" -c gateway -- ip -4 addr show 2>/dev/null | grep -q "inet $VIP/32"; }
vvm_ready() { [ "$(k -n $NS get vvm "$1" -o jsonpath='{.status.phase}')" = Ready ]; }
vmi_running() { [ "$(k -n $NS get vmi "$1" -o jsonpath='{.status.phase}')" = Running ]; }
udp_from_any() { probe_since $NS c "$1" | grep "udp $VIP:5353" | grep -qv FAIL; }
laptop_gets() { [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 8 "$1")" = "$2" ]; }
# spreads <url>: 30 calls get answers from at least two VMs.
spreads() { local i; [ "$(for i in $(seq 30); do curl -s --max-time 5 "$1"; echo; done | sort -u | grep -c .)" -ge 2 ]; }
vip_only_on() { holds_vip "$1" && ! holds_vip "$2"; } # <active> <standby>
both_ready() { phase_is Ready web && phase_is Ready pub; }
d_leased() { in_pool "$(member_addr web d)"; }
epoch() { python3 -c 'import time;print("%.3f" % time.time())'; }
within() { python3 -c "import sys;sys.exit(0 if float('$1') <= float('$2') else 1)"; }

# preview_is <want> [gateway]: the console preview's members of pool web,
# "vm=address" sorted, then "unreadable" if the router could not be read.
preview_is() { [ "$(preview "${2:-}")" = "$1" ]; }
# preview [gateway]: the console preview's members of pool web, "vm=address" sorted.
preview() {
  local body
  body=$(python3 -c "import json,sys;b={'namespace':'$NS','pool':{'name':'web','protocol':'tcp','members':{'selector':{'matchLabels':{'app':'web'}},'network':'$L2','port':8080},'monitor':{'type':'tcp'}}}
if sys.argv[1]: b['gateway']=sys.argv[1]
print(json.dumps(b))" "${1:-}")
  curl -sk --max-time 30 -X POST -H "@$HDR/admin" -H 'Content-Type: application/json' -d "$body" "https://localhost:$PORT/api/v1/loadbalancers/preview" |
    python3 -c "import json,sys;d=json.load(sys.stdin);print(' '.join(sorted(m['vm']+'='+m['address'] for m in d['members'])), 'unreadable' if d.get('leasesUnreadable') else '')"
}

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$T16D_CIDR');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$T16D_CIDR overlaps existing subnet: $clash"; exit 2; }
  ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$T16D_VLAN\"" || { echo "VLAN $T16D_VLAN is in use"; exit 2; }
  SG=$(sg_id); [ -n "$SG" ] || SG=$(sg_create) || exit 1
  { ns $NS; echo ---; localnet_cudn $UPLINK $NS $T16D_VLAN "$T16D_CIDR"; echo ---; l2_cudn $L2 $NS; echo ---; gateway_yaml; } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $UPLINK -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "uplink subnet never became available"; exit 1; }
  wait_for 1800 gw_ok || { echo "gateway never reached Ready with a standby: $(jp '{.status.phase} {.status.message}')"; exit 1; }
  { vm a $NS "$(l2_ref 20)" "" "" "$(servers)" no | labelled app=web | on_node "${nodes[0]}"; echo ---
    vm b $NS "$(l2_ref 21)" "" "" "$(servers)" no | labelled app=web | on_node "${nodes[1]}"; echo ---
    vm c $NS "$(l2_ref 30)" "$SEG.1" "http://$VIP/" "" yes "$VIP:5353" | on_node "${nodes[1]}"; echo ---
    dhcp_vm d "${nodes[0]}"
  } | k apply -f - >/dev/null
  for v in a b c; do wait_for 1200 vvm_ready $v || { echo "$v not Ready: $(k -n $NS get vvm $v -o jsonpath='{.status.phase} {.status.conditions[0].message}')"; exit 1; }; done
  wait_for 1200 vmi_running d || { echo "d never ran"; exit 1; }
  { web_yaml; echo ---; pub_yaml; } | k apply -f - >/dev/null
  wait_for 600 phase_is Ready web || { echo "web never Ready: $(vlb '{.status.phase} {.status.message}' web)"; exit 1; }
  wait_for 600 phase_is Ready pub || { echo "pub never Ready: $(vlb '{.status.phase} {.status.message}' pub)"; exit 1; }
  echo "gateway $GW: active member $(active), floating IP $(jp '{.status.floatingIP}')"
}

run_checks() {
  local FIP; FIP=$(jp '{.status.floatingIP}')
  [ -n "$FIP" ] || { echo "run up first"; exit 2; }
  : > "$WORK/t16d-public.series"
  python3 "$HERE/ha-tool.py" probe "http://$FIP/" "$WORK/t16d-public.series" 0.5 7200 >/dev/null 2>&1 &
  PROBE=$!
  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
  PF=$!
  HDR=$(mktemp -d); chmod 700 "$HDR"
  trap 'kill $PROBE $PF 2>/dev/null; rm -rf "$HDR"; k delete clusterrolebinding lb-t16d-admin >/dev/null 2>&1; k -n $APP delete sa lb-t16d-admin >/dev/null 2>&1' RETURN
  k -n "$APP" create sa lb-t16d-admin >/dev/null 2>&1
  k create clusterrolebinding lb-t16d-admin --clusterrole=rovs-vpc-cni-lite-admin --serviceaccount=$APP:lb-t16d-admin >/dev/null 2>&1
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n $APP create token lb-t16d-admin --duration=120m)" > "$HDR/admin" )

  echo "== T16d-1 VMs found by DHCP lease"
  check "T16d-1 the router serves d at an address from its DHCP pool" wait_for 600 d_leased
  local d; d=$(member_addr web d)
  echo "  d leased $d"
  check "T16d-1 d is healthy in pool web" wait_for 600 member_ok web d
  check "T16d-1 the preview, given the gateway, shows a, b and d at the router's address" wait_for 120 preview_is "a=$SEG.20 b=$SEG.21 d=$d " $GW
  check "T16d-1 the preview without a gateway leaves d out" preview_is "a=$SEG.20 b=$SEG.21 "

  echo "== T16d-2 the public load balancer on the floating IP"
  check "T16d-2 pub reports the floating IP and the internet" sh -c "[ \"\$(oc --context '$CTX' -n $NS get vlb pub -o jsonpath='{.status.gateway.address} {.status.gateway.reachable}')\" = '$FIP internet' ]"
  check "T16d-2 this machine gets 200 from the floating IP" wait_for 600 laptop_gets "http://$FIP/" 200
  check "T16d-2 calls from this machine reach more than one VM" spreads "http://$FIP/"
  check "T16d-2 the client VM gets 200 through the VIP" wait_for 1500 has_probe $NS c "http http://$VIP/ 200"
  check "T16d-2 the client VM gets UDP answers through the VIP" wait_for 600 udp_from_any 00:00:00

  echo "== T16d-3 kill the active router pod"
  local a s; a=$(active); s=$((1 - a))
  echo "  active member $a on $(member "$a" nodeName), standby $s on $(member "$s" nodeName)"
  check "T16d-3 only the active member holds the VIP" vip_only_on "$a" "$s"
  local cut t0; cut=$(epoch); t0=$(now_utc)
  k -n $NS delete pod "$(pod_of "$a")" --grace-period=0 --force >/dev/null 2>&1
  check "T16d-3 the other member becomes active" wait_for 120 active_changed_from "$a"
  a=$(active); s=$((1 - a))
  check "T16d-3 the floating IP targets the new active" wait_for 120 fip_on_member "$a"
  check "T16d-3 the new active holds the VIP" wait_for 120 holds_vip "$a"
  sleep 100 # the gap window is 90 s after the cut
  local gap; gap=$(python3 "$HERE/ha-tool.py" gaps "$WORK/t16d-public.series" "$(python3 -c "print($cut - 3)")" "$(python3 -c "print($cut + 90)")")
  echo "  public gap ${gap}s (goal $GOAL_KILL_PUB)"
  check "T16d-3 the public load balancer is back within $GOAL_KILL_PUB s ($gap s)" within "${gap:-999}" $GOAL_KILL_PUB
  check "T16d-3 the client VM gets 200 through the VIP after the kill" wait_for 600 has_probe $NS c "http http://$VIP/ 200" "$t0"
  check "T16d-3 the client VM gets UDP answers after the kill" wait_for 600 udp_from_any "$t0"
  check "T16d-3 a standby comes back" wait_for 900 gw_ok
  check "T16d-3 the new standby does not hold the VIP" vip_only_on "$a" "$s"
  check "T16d-3 both load balancers are Ready" wait_for 300 both_ready

  echo "== T16d-4 delete"
  k -n $NS delete vlb pub --wait=true --timeout=300s >/dev/null
  check "T16d-4 the floating IP stops answering on port 80" wait_for 300 sh -c "! curl -s -o /dev/null --max-time 5 http://$FIP/"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k -n $NS delete vpcloadbalancer --all --ignore-not-found --wait=true --timeout=300s
  k -n $NS delete vng $GW --ignore-not-found --wait=true --timeout=900s
  k -n $NS delete virtualmachine d --ignore-not-found --wait=true --timeout=600s
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the networks"; exit 1; }
  k delete clusteruserdefinednetwork $UPLINK $L2 --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  local sg; sg=$(sg_id); [ -z "$sg" ] || ibmcloud is security-group-delete "$sg" -f >/dev/null
  echo "leftovers named lb-t16d:"
  for what in floating-ips subnets virtual-network-interfaces security-groups; do
    ibmcloud is "$what" --output json | python3 -c "import json,sys;[print(sys.argv[1],x['name'],x['id']) for x in json.load(sys.stdin) if 'lb-t16d' in x.get('name','')]" "$what"
  done
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) (up) && run_checks; rc=$?; down; exit $rc ;; # up in a subshell: its exit 1 must not skip down
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
