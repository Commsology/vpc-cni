#!/bin/bash
# Live test T16 for the load balancer, part 2: the operator's VPCLoadBalancer
# makes a private VPC application load balancer in a LocalNet subnet and keeps
# its pool in step with the VMs.
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/lb.sh [up|check|down|all]
#
# Everything it creates is named lb-t16. Two VMs (lb-a, lb-b, label app=web)
# serve port 8080 on a LocalNet. A VPCLoadBalancer places the load balancer in
# that LocalNet's own VPC subnet. A third VM (lb-c) calls it. The load balancer
# bills by the hour while it exists. Not tested: public exposure, https, UDP.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.3}          # /26 for the VMs; inside the VPC address prefix
# EXPOSURE=public makes a public load balancer whose extra security group
# (lb-t16-pub) admits port 80 only from this machine's public address; the
# `public` command runs the public checks.
EXPOSURE=${EXPOSURE:-vpc}
PUBSG=lb-t16-pub
# PLACEMENT=network puts the load balancer in the LocalNet's own subnet;
# PLACEMENT=subnet puts it in a /28 of its own (LBNET), as the gate test did.
PLACEMENT=${PLACEMENT:-network}
LBNET=${LBNET:-10.250.1}
LB_CIDR=${LB_CIDR:-$LBNET.0/28}  # the load balancer's /28; set it to place the block anywhere free in the VPC prefix
ZONE=${ZONE:-eu-de-3}
LBSUBNET=lb-t16-lbsubnet
VLAN=${VLAN:-323}
NS=lb-t16
CUDN=lb-t16-vlan$VLAN
VLB=web
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C lb-t16 -f "$WORK/key"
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
                  - [sh, -c, 'echo lb-t16 > /srv/www/index.html']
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

# vvm_settled <name>: the VPCVirtualMachine is Ready, or has Failed.
vvm_settled() { case "$(k -n $NS get vvm "$1" -o jsonpath='{.status.phase}')" in Ready|Failed) return 0 ;; esac; return 1; }

# vlb <jsonpath>: a field of the VPCLoadBalancer.
vlb() { k -n $NS get vpcloadbalancer $VLB -o jsonpath="$1" 2>/dev/null; }
phase_is() { [ "$(vlb '{.status.phase}')" = "$1" ]; }
cond_is() { [ "$(vlb "{.status.conditions[?(@.type=='$1')].status}")" = "$2" ]; }
# members: "lb-a=ok lb-b=ok" from status, sorted
members() { vlb '{range .status.pools[0].members[*]}{.vm}={.health}{"\n"}{end}' | sort | tr '\n' ' ' | sed 's/ $//'; }
members_are() { [ "$(members)" = "$1" ]; }
engine_ready() { [ "$(vlb '{.status.engine}')" = vpc-alb ] && cond_is EngineReady True; }
lb_id() { vlb '{.status.vpcLoadBalancer.id}'; }
lb_ip() { vlb '{.status.vpcLoadBalancer.privateIPs[0]}'; }
# vpc_members: the member count the VPC itself reports for pool web
vpc_members() { ibmcloud is load-balancer-pool-members "$(lb_id)" web --output json 2>/dev/null | jget "len(d)"; }
vpc_members_are() { [ "$(vpc_members)" = "$1" ]; }

placement() {
  if [ "$PLACEMENT" = subnet ]; then
    echo "{subnetID: $(ibmcloud is subnets --output json | jget "next(s['id'] for s in d if s['name']=='$LBSUBNET')")}"
  else
    echo "{network: $CUDN}"
  fi
}

# groups: a public load balancer keeps the VPC default group, so the members
# (in the default group) admit it, and adds the group that admits this machine.
groups() {
  [ "$EXPOSURE" = public ] || return 0
  echo "  securityGroupIDs: [$DEFAULT_SG, $(sg_id)]"
}
sg_id() { ibmcloud is security-groups --vpc "$VPC_ID" --output json | jget "next((g['id'] for g in d if g['name']=='$PUBSG'),'')"; }
my_ip() { curl -s --max-time 8 https://1.1.1.1/cdn-cgi/trace | sed -n 's/^ip=//p'; }

spec() { # [rules yaml]: the VPCLoadBalancer
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCLoadBalancer
metadata: {name: $VLB, namespace: $NS}
spec:
  exposure: $EXPOSURE
  placement: $(placement)
$(groups)
  listeners:
    - name: http
      protocol: http
      port: 80
      pool: web
${1:-}
  pools:
    - name: web
      protocol: http
      members:
        selector: {matchLabels: {app: web}}
        network: $CUDN
        port: 8080
      monitor: {type: http, path: /}
EOF
}
REJECT_RULE='      rules:
        - {name: blocked, match: {path: /blocked}, action: reject}'

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  local N1=${nodes[0]} N2=${nodes[1]}
  no_overlap "$NET.0/26"
  if [ "$PLACEMENT" = subnet ]; then
    no_overlap "$LB_CIDR"
    ibmcloud is subnet-create $LBSUBNET "$VPC_ID" --zone "$ZONE" --ipv4-cidr-block "$LB_CIDR" --resource-group-id "$RG_ID" --output json >/dev/null || { echo "subnet create failed"; exit 1; }
  fi
  if [ "$EXPOSURE" = public ]; then
    # Never reuse a group of this name: its rules might admit more than this machine.
    [ -z "$(sg_id)" ] || { echo "group $PUBSG already exists; run down first"; exit 2; }
    local me; me=$(my_ip); [ -n "$me" ] || { echo "cannot read this machine's public address"; exit 1; }
    ibmcloud is security-group-create $PUBSG "$VPC_ID" --resource-group-id "$RG_ID" --output json >/dev/null || { echo "group create failed"; exit 1; }
    ibmcloud is security-group-rule-add $PUBSG inbound tcp --port-min 80 --port-max 80 --remote "$me/32" --vpc "$VPC_ID" --output json >/dev/null || { echo "rule add failed"; exit 1; }
    echo "public group $PUBSG admits $me on port 80"
  fi
  { ns $NS; echo ---; localnet_cudn $CUDN $NS $VLAN "$NET.0/26"; } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  # The servers run no probe: the probe and the web unit together exceed
  # KubeVirt's 2048-byte limit for inline cloud-init data.
  vm lb-a $NS "$NET_REF" "" "" "$(web_unit)" no | on_node "$N1" | k apply -f - >/dev/null
  vm lb-b $NS "$NET_REF" "" "" "$(web_unit)" no | on_node "$N2" | k apply -f - >/dev/null
  k -n $NS label vpcvirtualmachine lb-a lb-b app=web >/dev/null
  for v in lb-a lb-b; do
    wait_for 1200 vvm_settled $v || { echo "$v not Ready: $(k -n $NS get vvm $v -o jsonpath='{.status.phase} {.status.conditions[0].message}')"; exit 1; }
    [ "$(k -n $NS get vvm $v -o jsonpath='{.status.phase}')" = Ready ] || { echo "$v failed: $(k -n $NS get vvm $v -o jsonpath='{.status.conditions[0].message}')"; exit 1; }
  done
  echo "lb-a=$(k -n $NS get vvm lb-a -o jsonpath='{.status.networks[0].ip}') lb-b=$(k -n $NS get vvm lb-b -o jsonpath='{.status.networks[0].ip}')"
  spec | k apply -f - >/dev/null
  wait_for 900 sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get vpcloadbalancer $VLB -o jsonpath='{.status.vpcLoadBalancer.privateIPs[0]}')\" ]" || { echo "load balancer has no address: $(vlb '{.status.phase} {.status.message}')"; exit 1; }
  local ip; ip=$(lb_ip)
  echo "load balancer $(lb_id) at $ip"
  # lb-c also calls lb-a directly, to prove the web servers answer at all.
  vm lb-c $NS "$NET_REF" "" "http://$ip/ http://$ip/blocked http://$(k -n $NS get vvm lb-a -o jsonpath='{.status.networks[0].ip}'):8080/" | on_node "$N1" | k apply -f - >/dev/null
  wait_for 1200 phase_is Ready || { echo "load balancer never Ready: $(vlb '{.status.phase} {.status.message}')"; exit 1; }
}

run_checks() {
  local ip id sub; ip=$(lb_ip); id=$(lb_id)
  sub=$(k get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-id}')
  echo "load balancer $id at $ip, phase $(vlb '{.status.phase}')"
  check "the operator made a private ALB in the LocalNet's own subnet" sh -c "ibmcloud is load-balancer $id --output json | python3 -c \"import json,sys;d=json.load(sys.stdin);assert d['is_public'] is False and d['subnets'][0]['id']=='$sub' and d['profile']['family'].lower()=='application'\""
  check "engine is vpc-alb and EngineReady" engine_ready
  check "both members healthy in status" wait_for 300 members_are "lb-a=ok lb-b=ok"
  check "MembersReachable is True" wait_for 120 cond_is MembersReachable True
  echo "  $(vlb "{.status.conditions[?(@.type=='MembersReachable')].message}")"
  check "client lb-c gets 200 through the load balancer" wait_for 1500 has_probe $NS lb-c "http http://$ip/ 200"
  check "before the rule, /blocked reaches a member (404)" wait_for 300 has_probe $NS lb-c "http http://$ip/blocked 404"

  echo "== Add a reject rule for /blocked"
  spec "$REJECT_RULE" | k apply -f - >/dev/null
  local t0; t0=$(now_utc)
  check "the rule becomes a policy and the load balancer is Ready again" wait_for 600 sh -c "[ \"\$(ibmcloud is load-balancer-listener-policies $id \$(ibmcloud is load-balancer-listeners $id --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)[0][\"id\"])') --output json | python3 -c 'import json,sys;print(len(json.load(sys.stdin)))')\" = 1 ]"
  check "/blocked is rejected (403)" wait_for 600 has_probe $NS lb-c "http http://$ip/blocked 403" "$t0"
  check "/ still gets 200" wait_for 300 has_probe $NS lb-c "http http://$ip/ 200" "$t0"

  echo "== Take lb-b out of the pool by label, then put it back"
  k -n $NS label vpcvirtualmachine lb-b app=off --overwrite >/dev/null
  check "the VPC pool drops to one member" wait_for 600 vpc_members_are 1
  check "status lists only lb-a" wait_for 300 members_are "lb-a=ok"
  t0=$(now_utc)
  check "client still gets 200" wait_for 600 has_probe $NS lb-c "http http://$ip/ 200" "$t0"
  k -n $NS label vpcvirtualmachine lb-b app=web --overwrite >/dev/null
  check "the VPC pool is back to two members" wait_for 600 vpc_members_are 2
  check "both members healthy again" wait_for 600 members_are "lb-a=ok lb-b=ok"

  echo "== Stop lb-b: it must show as faulted and the load balancer as Degraded"
  k -n $NS patch vm lb-b --type merge -p '{"spec":{"runStrategy":"Halted"}}' >/dev/null
  check "lb-b faulted and phase Degraded" wait_for 600 sh -c "[ \"\$(oc --context '$CTX' -n $NS get vpcloadbalancer $VLB -o jsonpath='{.status.phase}')\" = Degraded ] && oc --context '$CTX' -n $NS get vpcloadbalancer $VLB -o jsonpath='{.status.message}' | grep -q lb-b"
  t0=$(now_utc)
  check "client still gets 200 with one member" wait_for 600 has_probe $NS lb-c "http http://$ip/ 200" "$t0"
  k -n $NS patch vm lb-b --type merge -p '{"spec":{"runStrategy":"Always"}}' >/dev/null
  check "lb-b healthy and Ready again" wait_for 900 sh -c "[ \"\$(oc --context '$CTX' -n $NS get vpcloadbalancer $VLB -o jsonpath='{.status.phase}')\" = Ready ]"

  echo "== Delete the VPCLoadBalancer: the operator must delete the ALB"
  k -n $NS delete vpcloadbalancer $VLB --wait=false >/dev/null
  check "the VPCLoadBalancer is gone" wait_for 900 sh -c "! oc --context '$CTX' -n $NS get vpcloadbalancer $VLB >/dev/null 2>&1"
  check "the VPC no longer lists the ALB" wait_for 300 sh -c "! ibmcloud is load-balancer $id >/dev/null 2>&1"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

members_reachable() { members_are "lb-a=ok lb-b=ok" && cond_is MembersReachable True; }
# new_private_ready <old id>: Ready, on another load balancer, which is private.
new_private_ready() {
  local now; now=$(lb_id)
  phase_is Ready && [ -n "$now" ] && [ "$now" != "$1" ] &&
    ibmcloud is load-balancer "$now" --output json | python3 -c "import json,sys;assert json.load(sys.stdin)['is_public'] is False"
}
# laptop_gets <url> <code>: this machine gets that HTTP code.
laptop_gets() { [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 8 "$1")" = "$2" ]; }
pub_ip() { vlb '{.status.vpcLoadBalancer.publicIPs[0]}'; }

run_public_checks() {
  local id pip; id=$(lb_id); pip=$(pub_ip)
  echo "public load balancer $id at $pip, phase $(vlb '{.status.phase}')"
  check "the operator made a public ALB with a public address" sh -c "[ -n '$pip' ] && ibmcloud is load-balancer $id --output json | python3 -c \"import json,sys;assert json.load(sys.stdin)['is_public'] is True\""
  check "the ALB carries the default group and $PUBSG" sh -c "ibmcloud is load-balancer $id --output json | python3 -c \"import json,sys;g={x['name'] for x in json.load(sys.stdin)['security_groups']};assert '$PUBSG' in g and len(g)==2, g\""
  check "both members healthy; MembersReachable True" members_reachable
  check "this machine gets 200 from the public address" wait_for 900 laptop_gets "http://$pip/" 200
  echo "== Make it private: the load balancer is made again and its address changes"
  EXPOSURE=vpc spec | sed "s#^  securityGroupIDs: .*#$(groups)#" | k apply -f - >/dev/null
  check "the public ALB is deleted" wait_for 900 sh -c "! ibmcloud is load-balancer $id >/dev/null 2>&1"
  check "a new private ALB is Ready" wait_for 1500 new_private_ready "$id"
  check "the old public address no longer answers" sh -c "! curl -s -o /dev/null --max-time 8 http://$pip/"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  local id; id=$(lb_id)
  k -n $NS delete vpcloadbalancer $VLB --ignore-not-found --wait=true --timeout=900s
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the network"; exit 1; }
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  local sn; sn=$(ibmcloud is subnets --output json | jget "next((s['id'] for s in d if s['name']=='$LBSUBNET'),'')")
  [ -z "$sn" ] || wait_for 300 ibmcloud is subnet-delete "$sn" -f
  local sg; sg=$(sg_id)
  [ -z "$sg" ] || wait_for 300 ibmcloud is security-group-delete "$sg" -f
  echo "leftover VPC objects of lb-t16:"
  ibmcloud is security-groups --vpc "$VPC_ID" --output json | python3 -c "import json,sys;[print('sg',g['name']) for g in json.load(sys.stdin) if g['name']=='$PUBSG']"
  ibmcloud is load-balancers --output json | python3 -c "import json,sys;[print('lb',v['name'],v['id']) for v in json.load(sys.stdin) if 'lb-t16' in v['name'] or v['id']=='$id']"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print('vni',v['name']) for v in json.load(sys.stdin) if 'lb-t16' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$NET.0/26');[print('subnet',s['name']) for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block'])) or s['name']=='$LBSUBNET']"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) (up) && run_checks; rc=$?; down; exit $rc ;;
  public) export EXPOSURE=public; (up) && run_public_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all|public]"; exit 2 ;;
esac
