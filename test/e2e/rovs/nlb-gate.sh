#!/bin/bash
# Gate test for the network load balancer (load balancer spec, build part 1):
# can a private VPC network load balancer (NLB) reach VMs on a ROVS LocalNet subnet,
# for TCP and for UDP?
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/nlb-gate.sh [up|check|down|all]
#
# Why a gate: IBM documents that an NLB sends traffic only to a member's primary network
# interface, and replies go straight from the member to the client (direct server return).
# A LocalNet VM reaches the VPC through a VLAN interface on a bare metal host, not through
# the primary interface of a virtual server. lb-gate.sh proved the ALB; this proves or
# disproves the NLB.
#
# Everything it creates is named nlb-proof. Two VMs (nlb-a, nlb-b) serve TCP 8080 and
# UDP 9000. A private NLB in its own subnet listens on TCP 80 and UDP 9000. Two clients
# call it: nlb-c, a VM on the same LocalNet, and a pod, whose traffic leaves from a
# worker address in another subnet.
#
# Result 2026-10-25: FAILED at setup. The NLB refuses a LocalNet VM as a member, by IP
# address (member_invalid_nlb_target) and by reserved IP (member_not_found); it takes
# only virtual server instances. The load balancer spec records the decision.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.3}           # VMs use $NET.0/26
LBCIDR=${LBCIDR:-10.250.3.64/28} # the NLB needs a subnet of its own
PREFIX=${PREFIX:-10.250.0.0/22}  # the VPC address prefix; clients and health checks come from here
VLAN=${VLAN:-322}
ZONE=${ZONE:-eu-de-3}
NS=nlb-proof
CUDN=nlb-proof-vlan$VLAN
LB=nlb-proof-nlb
SUBNET=nlb-proof-lbsubnet
SGNAME=nlb-proof-sg
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nlb-proof -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_ACL E2E_PUBKEY

NET_REF="    - {name: vpcnet, cudnRef: $CUDN}"
jget() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
lb_active() { [ "$(ibmcloud is load-balancer $LB --output json 2>/dev/null | jget "d['provisioning_status']")" = active ]; }
lbip() { ibmcloud is load-balancer $LB --output json | jget "d['private_ips'][0]['address']"; }
pool_health() { ibmcloud is load-balancer-pool-members $LB "$1" --output json 2>/dev/null | jget "' '.join(sorted(m['health'] for m in d))"; }
export -f pool_health jget
export LB

# servers: runcmd lines for a member VM. TCP 8080 serves a page, UDP 9000 answers with the
# host name, both from systemd units so they survive a reboot.
servers() {
  local udp tcp
  udp=$(printf '%s\n' '#!/usr/bin/python3' 'import socket' 's=socket.socket(socket.AF_INET,socket.SOCK_DGRAM)' "s.bind(('0.0.0.0',9000))" 'n=socket.gethostname().encode()' 'while True:' '    d,a=s.recvfrom(100)' '    s.sendto(n,a)' | base64 | tr -d '\n')
  tcp=$(printf '%s\n' '[Unit]' 'After=network-online.target' '[Service]' 'ExecStart=/usr/bin/python3 -m http.server 8080 --directory /srv/www --bind 0.0.0.0' 'Restart=always' '[Install]' 'WantedBy=multi-user.target' | base64 | tr -d '\n')
  cat <<EOT
                  - [mkdir, -p, /srv/www]
                  - [sh, -c, 'hostname > /srv/www/index.html']
                  - [sh, -c, 'echo $tcp | base64 -d > /etc/systemd/system/nlb-web.service']
                  - [sh, -c, 'echo $udp | base64 -d > /usr/local/bin/udp-echo && chmod 755 /usr/local/bin/udp-echo']
                  - [sh, -c, 'printf "[Unit]\nAfter=network-online.target\n[Service]\nExecStart=/usr/local/bin/udp-echo\nRestart=always\n[Install]\nWantedBy=multi-user.target\n" > /etc/systemd/system/nlb-udp.service']
                  - [systemctl, daemon-reload]
                  - [systemctl, enable, --now, nlb-web.service, nlb-udp.service]
EOT
}

no_overlap() { # <cidr>: stop if any VPC subnet overlaps it
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$1');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$1 overlaps existing subnet: $clash"; exit 2; }
}

sg_id() { ibmcloud is security-groups --vpc "$VPC_ID" --output json | jget "next((g['id'] for g in d if g['name']=='$SGNAME'),'')"; }

# add_member <pool> <ip>: add a VM as a pool member. The NLB API documents IP targets;
# if it refuses one, try the VM's reserved IP. Prints which form the API took.
add_member() {
  local pool=$1 ip=$2 port=$3 rip out
  if out=$(ibmcloud is load-balancer-pool-member-create $LB "$pool" "$port" "$ip" --output json 2>&1); then
    echo "  member $ip:$port in $pool: taken as an IP address"
  else
    echo "  member $ip:$port in $pool: IP address refused: $(echo "$out" | grep -iE 'error|message' | head -2 | tr -s ' ')"
    rip=$(ibmcloud is subnet-reserved-ips "$(ibmcloud is subnets --output json | jget "next(s['id'] for s in d if s['ipv4_cidr_block']=='$NET.0/26')")" --output json | jget "next(r['id'] for r in d if r['address']=='$ip')")
    out=$(ibmcloud is load-balancer-pool-member-create $LB "$pool" "$port" "$rip" --target-type reserved_ip --output json 2>&1) || { echo "  reserved IP refused too: $(echo "$out" | grep -iE 'error|message' | head -2 | tr -s ' ')"; return 1; }
    echo "  member $ip:$port in $pool: taken as a reserved IP"
  fi
  wait_for 300 lb_active
}

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 3 ] || { echo "need three worker nodes"; exit 2; }
  no_overlap "$NET.0/26"; no_overlap "$LBCIDR"

  local sg; sg=$(sg_id)
  if [ -z "$sg" ]; then
    sg=$(ibmcloud is security-group-create $SGNAME "$VPC_ID" --resource-group-id "$RG_ID" --output json | jget "d['id']")
    ibmcloud is security-group-rule-add "$sg" inbound tcp --port-min 80 --port-max 80 --remote "$PREFIX" >/dev/null
    ibmcloud is security-group-rule-add "$sg" inbound tcp --port-min 8080 --port-max 8080 --remote "$PREFIX" >/dev/null
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 9000 --port-max 9000 --remote "$PREFIX" >/dev/null
    ibmcloud is security-group-rule-add "$sg" inbound icmp --remote "$PREFIX" >/dev/null
    ibmcloud is security-group-rule-add "$sg" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null
  fi
  DEFAULT_SG=$sg; export DEFAULT_SG

  { ns $NS; echo ---; localnet_cudn $CUDN $NS $VLAN "$NET.0/26"; } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  vm nlb-a $NS "$NET_REF" "" "" "$(servers)" | on_node "${nodes[0]}" | k apply -f - >/dev/null
  vm nlb-b $NS "$NET_REF" "" "" "$(servers)" | on_node "${nodes[1]}" | k apply -f - >/dev/null

  local sn; sn=$(ibmcloud is subnet-create $SUBNET "$VPC_ID" --zone "$ZONE" --ipv4-cidr-block "$LBCIDR" --resource-group-id "$RG_ID" --output json | jget "d['id']")
  ibmcloud is load-balancer-create $LB private --subnet "$sn" --family network --sg "$sg" --resource-group-id "$RG_ID" --output json >/dev/null || { echo "NLB create failed"; exit 1; }
  wait_for 900 lb_active || { echo "NLB never active"; exit 1; }
  ibmcloud is load-balancer-pool-create nlb-proof-tcp $LB round_robin tcp 5 2 2 tcp --output json >/dev/null || exit 1
  wait_for 300 lb_active
  ibmcloud is load-balancer-pool-create nlb-proof-udp $LB round_robin udp 5 2 2 tcp --health-monitor-port 8080 --output json >/dev/null || exit 1
  wait_for 300 lb_active
  local tpool upool; tpool=$(ibmcloud is load-balancer-pools $LB --output json | jget "next(p['id'] for p in d if p['name']=='nlb-proof-tcp')")
  upool=$(ibmcloud is load-balancer-pools $LB --output json | jget "next(p['id'] for p in d if p['name']=='nlb-proof-udp')")
  ibmcloud is load-balancer-listener-create $LB --protocol tcp --port 80 --default-pool "$tpool" --output json >/dev/null || exit 1
  wait_for 300 lb_active
  ibmcloud is load-balancer-listener-create $LB --protocol udp --port 9000 --default-pool "$upool" --output json >/dev/null || exit 1
  wait_for 300 lb_active

  for v in nlb-a nlb-b; do
    wait_for 1200 sh -c "ip=\$(oc --context '$CTX' -n $NS get vvm $v -o jsonpath='{.status.networks[0].ip}'); [ -n \"\$ip\" ] && [ \"\$ip\" != 0.0.0.0 ]" || { echo "$v has no IP"; exit 1; }
  done
  local ipa ipb; ipa=$(k -n $NS get vvm nlb-a -o jsonpath='{.status.networks[0].ip}'); ipb=$(k -n $NS get vvm nlb-b -o jsonpath='{.status.networks[0].ip}')
  echo "nlb-a=$ipa nlb-b=$ipb nlb=$(lbip)"
  for ip in "$ipa" "$ipb"; do
    add_member nlb-proof-tcp "$ip" 8080 || exit 1
    add_member nlb-proof-udp "$ip" 9000 || exit 1
  done

  local ip; ip=$(lbip)
  vm nlb-c $NS "$NET_REF" "" "http://$ip:80/" "" yes "$ip:9000" | on_node "${nodes[2]}" | k apply -f - >/dev/null
  k -n $NS run nlb-pod --image=registry.access.redhat.com/ubi9/python-311 --restart=Never --command -- sleep infinity >/dev/null
}

# pod_http / pod_udp: call the NLB from the pod; its traffic leaves from a worker address.
pod_http() { k -n $NS exec nlb-pod -- curl -s --max-time 5 "http://$1:80/"; }
pod_udp() { k -n $NS exec nlb-pod -- python3 -c 'import socket,sys;s=socket.socket(2,2);s.settimeout(3);s.sendto(bytes(3),(sys.argv[1],9000));print(s.recv(100).decode().strip())' "$1" 2>/dev/null; }
pod_http_ok() { pod_http "$1" | grep -q nlb-; }
pod_udp_ok() { pod_udp "$1" | grep -q nlb-; }

run_checks() {
  local ip; ip=$(lbip)
  echo "nlb=$ip state=$(ibmcloud is load-balancer $LB --output json | jget "d['provisioning_status']+'/'+d['operating_status']")"
  check "NLB health check reaches both members (tcp pool ok ok)" wait_for 300 bash -c "[ \"\$(pool_health nlb-proof-tcp)\" = 'ok ok' ]"
  echo "  tcp pool: $(pool_health nlb-proof-tcp); udp pool: $(pool_health nlb-proof-udp)"
  k -n $NS wait pod/nlb-pod --for=condition=Ready --timeout=300s >/dev/null
  check "pod (other subnet) gets a page over TCP through the NLB" wait_for 300 pod_http_ok "$ip"
  echo "  answered by: $(pod_http "$ip")"
  check "pod (other subnet) gets a UDP answer through the NLB" wait_for 300 pod_udp_ok "$ip"
  echo "  answered by: $(pod_udp "$ip")"
  check "nlb-c (same LocalNet) gets a page over TCP through the NLB" wait_for 1500 has_probe $NS nlb-c "http http://$ip:80/ 200"
  check "nlb-c (same LocalNet) gets a UDP answer through the NLB" wait_for 600 has_probe $NS nlb-c "udp $ip:9000 nlb-"
  probe_log $NS nlb-c | grep -E "udp|http" | tail -4
  echo "== Stop nlb-b: its health must fall, traffic must keep flowing"
  k -n $NS patch vm nlb-b --type merge -p '{"spec":{"runStrategy":"Halted"}}' >/dev/null
  check "nlb-b member reported faulted" wait_for 300 bash -c "[ \"\$(pool_health nlb-proof-tcp)\" = 'faulted ok' ]"
  check "pod still gets TCP with one member" wait_for 300 pod_http_ok "$ip"
  check "pod still gets UDP with one member" wait_for 300 pod_udp_ok "$ip"
  k -n $NS patch vm nlb-b --type merge -p '{"spec":{"runStrategy":"Always"}}' >/dev/null
  check "nlb-b healthy again after restart" wait_for 900 bash -c "[ \"\$(pool_health nlb-proof-tcp)\" = 'ok ok' ]"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k -n $NS delete pod nlb-pod --ignore-not-found --wait=true --timeout=120s >/dev/null
  if ibmcloud is load-balancer $LB >/dev/null 2>&1; then
    ibmcloud is load-balancer-delete $LB -f >/dev/null
    wait_for 900 sh -c "! ibmcloud is load-balancer $LB >/dev/null 2>&1"
  fi
  local sn; sn=$(ibmcloud is subnets --output json | jget "next((s['id'] for s in d if s['name']=='$SUBNET'),'')")
  [ -z "$sn" ] || { wait_for 300 ibmcloud is subnet-delete "$sn" -f; }
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the network"; exit 1; }
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  local sg; sg=$(sg_id)
  [ -z "$sg" ] || wait_for 600 ibmcloud is security-group-delete "$sg" -f
  echo "leftover VPC objects for this test (the LocalNet subnet is matched by its address range):"
  ibmcloud is load-balancers --output json | python3 -c "import json,sys;[print('lb',v['name']) for v in json.load(sys.stdin) if 'nlb-proof' in v['name']]"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print('vni',v['name']) for v in json.load(sys.stdin) if 'nlb-proof' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;[print('subnet',s['name']) for s in json.load(sys.stdin) if 'nlb-proof' in s['name'] or i.ip_network(s['ipv4_cidr_block']).overlaps(i.ip_network('$NET.0/24'))]"
  ibmcloud is security-groups --vpc "$VPC_ID" --output json | python3 -c "import json,sys;[print('sg',g['name']) for g in json.load(sys.stdin) if g['name']=='$SGNAME']"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) (up) && run_checks; rc=$?; down; exit $rc ;; # up runs in a subshell so its exit still reaches down
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
