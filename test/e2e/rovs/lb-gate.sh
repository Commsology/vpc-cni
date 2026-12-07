#!/bin/bash
# Gate test for the load balancer feature (roadmap proof 2, spec T16 test 1):
# can a VPC application load balancer reach VMs on a ROVS LocalNet subnet?
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/lb-gate.sh [up|client|check|down|all]
#
# Everything it creates is named lb-proof. Two VMs (lb-a, lb-b) serve port 8080
# on a LocalNet. A private ALB in a plain VPC subnet takes them as members by
# IP. A third VM (lb-c) calls the ALB. The pool health says whether the ALB
# reaches each member. Not tested: NLB, UDP, gateway engine.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.3}          # /26 for the VMs
LBNET=${LBNET:-10.250.1}      # /28 for the load balancer; must sit inside the VPC address prefix (10.250.0.0/22)
LB_CIDR=${LB_CIDR:-$LBNET.0/28}  # the load balancer's /28; set it to place the block anywhere free in the VPC prefix
VLAN=${VLAN:-321}
ZONE=${ZONE:-eu-de-3}
NS=lb-proof
CUDN=lb-proof-vlan$VLAN
LB=lb-proof-alb
SUBNET=lb-proof-lbsubnet
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C lb-proof -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_SG DEFAULT_ACL E2E_PUBKEY

NET_REF="    - {name: vpcnet, cudnRef: $CUDN}"
# web_unit: runcmd lines that serve port 8080 from a systemd unit, so the server survives a reboot.
web_unit() {
  cat <<'EOT'
                  - [mkdir, -p, /srv/www]
                  - [sh, -c, 'echo lb-proof > /srv/www/index.html']
                  - [sh, -c, 'printf "[Unit]\nAfter=network-online.target\n[Service]\nExecStart=/usr/bin/python3 -m http.server 8080 --directory /srv/www --bind 0.0.0.0\nRestart=always\n[Install]\nWantedBy=multi-user.target\n" > /etc/systemd/system/lb-web.service']
                  - [systemctl, daemon-reload]
                  - [systemctl, enable, --now, lb-web.service]
EOT
}
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
jget() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }

no_overlap() { # <cidr>: stop if any VPC subnet overlaps it
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$1');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$1 overlaps existing subnet: $clash"; exit 2; }
}

lb_state() { ibmcloud is load-balancer $LB --output json 2>/dev/null | jget "d['provisioning_status']+'/'+d['operating_status']"; }
# member_health: "ok ok" style, one word per member
member_health() { ibmcloud is load-balancer-pool-members $LB lb-proof-pool --output json 2>/dev/null | jget "' '.join(sorted(m['health'] for m in d))"; }

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  local N1=${nodes[0]} N2=${nodes[1]}
  no_overlap "$NET.0/26"; no_overlap "$LB_CIDR"
  { ns $NS; echo ---; localnet_cudn $CUDN $NS $VLAN "$NET.0/26"; } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  vm lb-a $NS "$NET_REF" "" "" "$(web_unit)" | on_node "$N1" | k apply -f - >/dev/null
  vm lb-b $NS "$NET_REF" "" "" "$(web_unit)" | on_node "$N2" | k apply -f - >/dev/null
  for v in lb-a lb-b; do
    wait_for 1200 sh -c "ip=\$(oc --context '$CTX' -n $NS get vvm $v -o jsonpath='{.status.networks[0].ip}'); [ -n \"\$ip\" ] && [ \"\$ip\" != 0.0.0.0 ]" || { echo "$v has no IP"; exit 1; }
  done
  IP_A=$(k -n $NS get vvm lb-a -o jsonpath='{.status.networks[0].ip}'); IP_B=$(k -n $NS get vvm lb-b -o jsonpath='{.status.networks[0].ip}')
  echo "lb-a=$IP_A lb-b=$IP_B"

  local sn; sn=$(ibmcloud is subnet-create $SUBNET "$VPC_ID" --zone "$ZONE" --ipv4-cidr-block "$LB_CIDR" --resource-group-id "$RG_ID" --output json | jget "d['id']")
  ibmcloud is load-balancer-create $LB private --subnet "$sn" --family application --resource-group-id "$RG_ID" --output json >/dev/null || { echo "LB create failed"; exit 1; }
  wait_for 900 sh -c "[ \"\$(ibmcloud is load-balancer $LB --output json | python3 -c \"import json,sys;print(json.load(sys.stdin)['provisioning_status'])\")\" = active ]" || { echo "LB never active"; exit 1; }
  ibmcloud is load-balancer-pool-create lb-proof-pool $LB round_robin http 5 2 2 http --health-monitor-url / --output json >/dev/null || exit 1
  wait_for 300 sh -c "[ \"\$(ibmcloud is load-balancer $LB --output json | python3 -c \"import json,sys;print(json.load(sys.stdin)['provisioning_status'])\")\" = active ]"
  for ip in "$IP_A" "$IP_B"; do
    ibmcloud is load-balancer-pool-member-create $LB lb-proof-pool 8080 "$ip" --output json >/dev/null || exit 1
    wait_for 300 sh -c "[ \"\$(ibmcloud is load-balancer $LB --output json | python3 -c \"import json,sys;print(json.load(sys.stdin)['provisioning_status'])\")\" = active ]"
  done
  local pool; pool=$(ibmcloud is load-balancer-pools $LB --output json | jget "next(p['id'] for p in d if p['name']=='lb-proof-pool')")
  ibmcloud is load-balancer-listener-create $LB --protocol http --port 80 --default-pool "$pool" --output json >/dev/null || exit 1
  client
}

# client: the VM that calls the load balancer; it needs the load balancer address first.
client() {
  local lbip n1; lbip=$(ibmcloud is load-balancer $LB --output json | jget "d['private_ips'][0]['address']")
  n1=$(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||' | head -1)
  echo "lb=$lbip"
  vm lb-c $NS "$NET_REF" "$lbip" "http://$lbip:80/" | on_node "$n1" | k apply -f - >/dev/null
}

run_checks() {
  local lbip; lbip=$(ibmcloud is load-balancer $LB --output json | jget "d['private_ips'][0]['address']")
  echo "lb=$lbip state=$(lb_state)"
  check "ALB reaches both members (health ok ok)" wait_for 300 sh -c "[ \"\$(ibmcloud is load-balancer-pool-members $LB lb-proof-pool --output json | python3 -c \"import json,sys;print(' '.join(sorted(m['health'] for m in json.load(sys.stdin))))\")\" = 'ok ok' ]"
  echo "health: $(member_health)"
  check "client lb-c gets 200 through the ALB" wait_for 1500 has_probe $NS lb-c "http http://$lbip:80/ 200"
  echo "== Stop lb-b: its health must fall, traffic must keep flowing"
  k -n $NS patch vm lb-b --type merge -p '{"spec":{"runStrategy":"Halted"}}' >/dev/null
  check "lb-b member reported faulted" wait_for 300 sh -c "[ \"\$(ibmcloud is load-balancer-pool-members $LB lb-proof-pool --output json | python3 -c \"import json,sys;print(' '.join(sorted(m['health'] for m in json.load(sys.stdin))))\")\" = 'faulted ok' ]"
  local t0; t0=$(now_utc)
  check "client still gets 200 with one member" wait_for 600 has_probe $NS lb-c "http http://$lbip:80/ 200" "$t0"
  k -n $NS patch vm lb-b --type merge -p '{"spec":{"runStrategy":"Always"}}' >/dev/null
  check "lb-b healthy again after restart" wait_for 900 sh -c "[ \"\$(ibmcloud is load-balancer-pool-members $LB lb-proof-pool --output json | python3 -c \"import json,sys;print(' '.join(sorted(m['health'] for m in json.load(sys.stdin))))\")\" = 'ok ok' ]"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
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
  echo "leftover VPC objects named lb-proof:"
  ibmcloud is load-balancers --output json | python3 -c "import json,sys;[print('lb',v['name']) for v in json.load(sys.stdin) if 'lb-proof' in v['name']]"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print('vni',v['name']) for v in json.load(sys.stdin) if 'lb-proof' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys;[print('subnet',s['name']) for s in json.load(sys.stdin) if 'lb-proof' in s['name']]"
}

case ${1:-all} in
  up) up ;;
  client) client ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|client|check|down|all]"; exit 2 ;;
esac
