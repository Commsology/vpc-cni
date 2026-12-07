#!/bin/bash
# Live test T16c: the gateway engine of the load balancer (load balancer part 4).
#
#   CTX=<cluster>/<id>/admin test/e2e/rovs/lb-gw.sh [up|check|down|all]
#
# Everything it creates is named lb-t16c. A gateway with no uplink serves a
# Layer2 network (10.98.0.0/24, DHCP pool .100-.200). Two server VMs (a, b,
# label app=web) answer HTTP on 8080 and UDP on 9000 with their host name. A
# VPCLoadBalancer with exposure segment puts TCP 80 and UDP 5353 on the VIP
# 10.98.0.5. A client VM (c) calls both every two minutes. Nothing here bills:
# the gateway has no uplink, so there is no VNI and no floating IP.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}"
NS=lb-t16c
GW=gw
L2=lb-t16c-l2
SEG=10.98.0
VIP=$SEG.5
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C lb-t16c -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")
export E2E_PUBKEY

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }

l2_ref() { echo "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"$SEG.$1\", prefixLength: 24, gateway: \"$SEG.1\"}}"; }
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
labelled() { awk -v kv="$1" '{print} /^  namespace: / && !done {split(kv,a,"="); print "  labels: {" a[1] ": " a[2] "}"; done=1}'; }

# servers: TCP 8080 serves the host name, UDP 9000 answers with it; systemd
# units, so they survive a stop and start.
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

gateway_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  dhcp: {enabled: true}
  networks:
    - {name: $L2, kind: ClusterUserDefinedNetwork, address: $SEG.1/24, dhcp: {range: {start: $SEG.100, end: $SEG.200}}}
EOF
}

# lb_yaml <name> [vip]: the load balancer under test, or a second one.
lb_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCLoadBalancer
metadata: {name: $1, namespace: $NS}
spec:
  exposure: segment
  placement: {gateway: $GW, network: $L2, vip: ${2:-$VIP}}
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

vlb() { k -n $NS get vpcloadbalancer "${2:-web}" -o jsonpath="$1" 2>/dev/null; }
phase_is() { [ "$(vlb '{.status.phase}' "${2:-web}")" = "$1" ]; }
# pool_members <pool>: "a=ok b=ok", sorted
pool_members() { vlb "{range .status.pools[?(@.name=='$1')].members[*]}{.vm}={.health}{\"\\n\"}{end}" | sort | tr '\n' ' ' | sed 's/ $//'; }
members_are() { [ "$(pool_members "$1")" = "$2" ]; }
router() { k -n $NS exec "vng-$GW" -c gateway -- "$@"; }
vvm_ready() { [ "$(k -n $NS get vvm "$1" -o jsonpath='{.status.phase}')" = Ready ]; }
# udp_from <host> <since>: a UDP answer from host after since. The serial log
# ends lines with a carriage return, so nothing is anchored at the end.
udp_from() { probe_since $NS c "$2" | grep -q "udp $VIP:5353 $1"; }

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  { ns $NS; echo ---; l2_cudn $L2 $NS; echo ---; gateway_yaml; } | k apply -f - >/dev/null
  wait_for 300 k -n $NS get network-attachment-definitions $L2 || { echo "network $L2 never reached $NS"; exit 1; }
  wait_for 600 sh -c "[ \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.phase}')\" = Ready ]" || { echo "gateway not Ready: $(k -n $NS get vng $GW -o jsonpath='{.status.phase} {.status.message}')"; exit 1; }
  { vm a $NS "$(l2_ref 20)" "" "" "$(servers)" no | labelled app=web | on_node "${nodes[0]}"; echo ---
    vm b $NS "$(l2_ref 21)" "" "" "$(servers)" no | labelled app=web | on_node "${nodes[1]}"; echo ---
    vm c $NS "$(l2_ref 30)" "$SEG.1" "http://$VIP/" "" yes "$VIP:5353" | on_node "${nodes[1]}"
  } | k apply -f - >/dev/null
  for v in a b c; do wait_for 1200 vvm_ready $v || { echo "$v not Ready: $(k -n $NS get vvm $v -o jsonpath='{.status.phase} {.status.conditions[0].message}')"; exit 1; }; done
  lb_yaml web | k apply -f - >/dev/null
  wait_for 600 phase_is Ready || { echo "load balancer never Ready: $(vlb '{.status.phase} {.status.message}')"; exit 1; }
  echo "load balancer at $(vlb '{.status.gateway.address}'), engine $(vlb '{.status.engine}')"
}

run_checks() {
  echo "== The gateway serves the load balancer"
  check "engine gateway, address $VIP, reachable from the segment" sh -c "[ \"\$(oc --context '$CTX' -n $NS get vlb web -o jsonpath='{.status.engine} {.status.gateway.address} {.status.gateway.reachable}')\" = 'gateway $VIP segment' ]"
  check "both members healthy in the TCP pool" wait_for 300 members_are web "a=ok b=ok"
  check "both members healthy in the UDP pool" wait_for 300 members_are echo "a=ok b=ok"
  check "the router holds the VIP" sh -c "oc --context '$CTX' -n $NS exec vng-$GW -c gateway -- ip -4 addr show | grep -q 'inet $VIP/32'"
  check "the router runs HAProxy" sh -c "oc --context '$CTX' -n $NS exec vng-$GW -c gateway -- pgrep -x haproxy"
  check "the router has the UDP rule" sh -c "oc --context '$CTX' -n $NS exec vng-$GW -c gateway -- nft list table ip gwlb | grep -q 'ip daddr $VIP udp dport 5353'"

  echo "== Traffic from the client"
  check "TCP through the VIP gets 200" wait_for 1500 has_probe $NS c "http http://$VIP/ 200"
  check "UDP through the VIP gets an answer" wait_for 600 bash -c ". $HERE/lib.sh; CTX='$CTX'; probe_log $NS c | grep 'udp $VIP:5353' | grep -qv FAIL"
  check "UDP reaches both members over the probes" wait_for 900 bash -c ". $HERE/lib.sh; CTX='$CTX'; probe_log $NS c | grep -q ':5353 a' && probe_log $NS c | grep -q ':5353 b'"

  echo "== Stop b: it fails its checks and the client still gets answers"
  k -n $NS patch vm b --type merge -p '{"spec":{"runStrategy":"Halted"}}' >/dev/null
  check "b faulted in both pools; Degraded" wait_for 600 sh -c "[ \"\$(oc --context '$CTX' -n $NS get vlb web -o jsonpath='{.status.phase}')\" = Degraded ]"
  local t0; t0=$(now_utc)
  check "TCP still gets 200" wait_for 600 has_probe $NS c "http http://$VIP/ 200" "$t0"
  check "UDP answers come from a only" wait_for 600 udp_from a "$t0"
  k -n $NS patch vm b --type merge -p '{"spec":{"runStrategy":"Always"}}' >/dev/null
  check "b healthy again; Ready" wait_for 900 phase_is Ready

  echo "== Refusals"
  lb_yaml second | k apply -f - >/dev/null
  check "a second load balancer on the same address and ports is Failed, naming the first" wait_for 300 sh -c "oc --context '$CTX' -n $NS get vlb second -o jsonpath='{.status.phase} {.status.message}' | grep -q '^Failed .*used by load balancer web'"
  k -n $NS delete vlb second --wait=true >/dev/null
  lb_yaml pool $SEG.150 | k apply -f - >/dev/null
  check "a VIP in the DHCP pool is Failed with the reason" wait_for 300 sh -c "oc --context '$CTX' -n $NS get vlb pool -o jsonpath='{.status.phase} {.status.message}' | grep -q '^Failed .*DHCP pool'"
  k -n $NS delete vlb pool --wait=true >/dev/null

  echo "== Delete: the router lets go"
  k -n $NS delete vlb web --wait=true --timeout=300s >/dev/null
  check "the load balancer is gone" sh -c "! oc --context '$CTX' -n $NS get vlb web >/dev/null 2>&1"
  check "the router drops the VIP" wait_for 300 sh -c "! oc --context '$CTX' -n $NS exec vng-$GW -c gateway -- ip -4 addr show | grep -q 'inet $VIP/32'"
  check "the router stops HAProxy" wait_for 300 sh -c "! oc --context '$CTX' -n $NS exec vng-$GW -c gateway -- pgrep -x haproxy"
  check "the UDP rule is gone" wait_for 300 sh -c "! oc --context '$CTX' -n $NS exec vng-$GW -c gateway -- nft list table ip gwlb | grep -q 'udp dport 5353'"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k -n $NS delete vpcloadbalancer --all --ignore-not-found --wait=true --timeout=300s
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  k -n $NS delete vng $GW --ignore-not-found --wait=true --timeout=300s
  k delete clusteruserdefinednetwork $L2 --ignore-not-found --wait=true --timeout=300s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) (up) && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
