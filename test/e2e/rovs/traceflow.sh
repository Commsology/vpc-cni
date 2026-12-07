#!/bin/bash
# Scenario T19: the rules-based trace agrees with real packets. One cluster
# (prod) (spec 2026-10-19-traceflow-and-flow-monitoring-design.md, plan
# 2026-10-27-traceflow-1-rules-based-trace).
#
#   PROD_ENV=<file> test/e2e/rovs/traceflow.sh [up|check|down|all]
#
# The env file exports CTX, VPC_ID, PGW_ID, RG_ID, ZONE and, if needed,
# KUBECONFIG and IBMCLOUD_HOME.
#
# up:    namespace tf-e2e; a test security group, network ACL and routing table;
#        a LocalNet network with VMs tf-a (client) and tf-b (serves 8080, floating
#        IP) on one worker, tf-d (client) on the same worker, tf-a on another; a gateway with a floating IP and a port forward tcp 80 -> tf-c:8080
#        on a Layer2 network; a viewer service account for the BFF. Needs two workers.
# check: for each case, the trace's verdict (and the hop that blocks) is compared
#        with a real packet: tf-a's probe for VM to VM and the internet, a curl
#        from this machine for the internet to a VM. Each block is caused, traced,
#        tested and removed:
#          (1) tf-a -> tf-b tcp 8080 allowed;
#          (2) tf-b's security group without its 8080 rule: from tf-a (another
#              worker) blocked at the group; from tf-d (tf-b's worker) allowed,
#              because the packet never leaves that worker;
#          (3) a network ACL deny for 8080 inside one subnet: no ACL hop, allowed;
#          (4) the same deny from the internet: blocked at the ACL;
#          (5) a FirewallPolicy deny: blocked at that policy rule;
#          (6) a hand-made MultiNetworkPolicy: blocked at that policy;
#          (7) internet -> tf-c through the port forward, then a gateway firewall
#              deny: blocked at the gateway firewall;
#          (8) a drop route for 1.1.1.1: blocked at the route.
# down:  delete everything named tf-e2e; nothing named tf-e2e left in the VPC.
# all:   up, check and down; down runs even when a step fails midway.
#
# BILLS: two floating IPs and the four VMs' interfaces while they exist.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}"
. "$PROD_ENV"
: "${CTX:?}" "${VPC_ID:?}" "${PGW_ID:?}" "${RG_ID:?}" "${ZONE:?}"
APP=${APP_NS:-rovs-vpc-cni-lite}
PORT=${PORT:-18449}
NS=tf-e2e
LN=tf-e2e-ln UP=tf-e2e-up L2=tf-e2e-l2 GW=tf-gw
LN_CIDR=${LN_CIDR:-10.250.3.0/26}   # inside the prod VPC prefix 10.250.0.0/22
UP_CIDR=${UP_CIDR:-10.250.3.240/28}
LN_VLAN=${LN_VLAN:-318} UP_VLAN=${UP_VLAN:-319}
A=${A:-10.250.3.10} B=${B:-10.250.3.11} D=${D:-10.250.3.12} C=10.254.51.10
NAME=tf-e2e SA=tf-e2e-viewer
LIMIT=${LIMIT:-900}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/traceflow}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C tf-e2e -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

js() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
# named <kind>: the IDs of the VPC's <kind> called $NAME, in any resource group.
named() { ibmcloud is "$1" --all-resource-groups --output json 2>/dev/null | js "' '.join(x['id'] for x in d if x['name']=='$NAME' and x.get('vpc', {}).get('id') == '$VPC_ID')"; }
sg_id() { named security-groups; }
acl_id() { named network-acls; }
rt_id() { ibmcloud is vpc-routing-tables "$VPC_ID" --output json 2>/dev/null | js "' '.join(x['id'] for x in d if x['name']=='$NAME')"; }
default_rt() { ibmcloud is vpc-routing-tables "$VPC_ID" --output json | js "[x['id'] for x in d if x['is_default']][0]"; }
ln_subnet() { k get clusteruserdefinednetwork $LN -o jsonpath='{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-id}' 2>/dev/null; }
sg_rule_8080() { ibmcloud is security-group-rules "$(sg_id)" --output json | js "' '.join(r['id'] for r in d if r['direction']=='inbound' and r.get('port_min')==8080)"; }
gw_fip() { k -n $NS get vng $GW -o jsonpath='{.status.floatingIP}' 2>/dev/null; }
b_fip() { k -n $NS get vvm tf-b -o jsonpath='{.status.networks[0].fipAddress}' 2>/dev/null; }
# on_node <node>: add a nodeSelector to the VM template that vm() prints.
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }

# serve_8080 [big]: with "big", and SERVE_BIGFILE set (flows.sh sets it), the
# server also holds a 100 MB file, big.bin. T19 does not set it, so it is unchanged.
serve_8080() {
  echo "                  - [mkdir, -p, /srv/www]"
  echo "                  - [sh, -c, 'echo tf-e2e > /srv/www/index.html']"
  if [ "${1:-}" = big ] && [ -n "${SERVE_BIGFILE:-}" ]; then
    echo "                  - [sh, -c, 'head -c 104857600 /dev/zero > /srv/www/big.bin']"
  fi
  echo "                  - [sh, -c, 'nohup python3 -m http.server 8080 --directory /srv/www --bind 0.0.0.0 >/var/log/http.log 2>&1 &']"
}

# runner_line: one cloud-init runcmd entry that starts a loop in the guest. The
# loop runs each command file dropped in /var/tmp/e2e (c.<n>) as root and leaves
# o.<n> (output), e.<n> (errors) and r.<n> (exit code). The guest agent creates
# the directory itself: SELinux stops it writing into one that cloud-init made. The guest agent cannot
# open network connections, so flows.sh hands its commands to this loop.
runner_line() {
  cat <<'RUN'
                  - [sh, -c, 'nohup sh -c ''while :; do for f in /var/tmp/e2e/c.*; do [ -f $f ] || continue; n=${f##*.}; sh $f >/var/tmp/e2e/o.$n 2>/var/tmp/e2e/e.$n; echo $? >/var/tmp/e2e/q.$n; mv /var/tmp/e2e/q.$n /var/tmp/e2e/r.$n; rm -f $f; done; sleep 1; done'' >/dev/null 2>&1 &']
RUN
}
# with_runner: with RUNNER set (flows.sh sets it), add the runner and the iperf3
# and fio packages to every VM in the stream. T19 does not set it, so it is unchanged.
with_runner() {
  if [ -z "${RUNNER:-}" ]; then cat; return; fi
  local r; r=$(runner_line)
  awk -v r="$r" '/^                runcmd:$/ {print "                packages: [iperf3, fio]"; print; print r; next} {print}'
}

free() {
  local clash
  clash=$(ibmcloud is subnets --vpc "$VPC_ID" --all-resource-groups --output json | python3 -c "import json,sys,ipaddress as i;print(' '.join(s['name'] for s in json.load(sys.stdin) for m in ('$LN_CIDR','$UP_CIDR') if i.ip_network(m).overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$LN_CIDR or $UP_CIDR overlaps existing subnet: $clash"; return 1; }
  for v in $LN_VLAN $UP_VLAN; do
    ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$v\"" || { echo "VLAN $v is in use"; return 1; }
  done
}

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  free || exit 2
  printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels: {e2e-owner: traceflow}\n' $NS | k apply -f - >/dev/null
  if [ -z "$(sg_id)" ]; then
    local id; id=$(ibmcloud is security-group-create $NAME "$VPC_ID" --resource-group-id "$RG_ID" --output json | js "d['id']") || { echo "security group not created"; exit 1; }
    ibmcloud is security-group-rule-add "$id" inbound tcp --port-min 8080 --port-max 8080 >/dev/null &&
      ibmcloud is security-group-rule-add "$id" inbound tcp --port-min 80 --port-max 80 >/dev/null &&
      ibmcloud is security-group-rule-add "$id" inbound icmp >/dev/null &&
      ibmcloud is security-group-rule-add "$id" outbound icmp_tcp_udp >/dev/null || { echo "security group rules not added"; exit 1; }
  fi
  if [ -z "$(acl_id)" ]; then
    ibmcloud is network-acl-create $NAME "$VPC_ID" --resource-group-id "$RG_ID" --rules '[{"name":"in-all","action":"allow","direction":"inbound","protocol":"icmp_tcp_udp","source":"0.0.0.0/0","destination":"0.0.0.0/0"},{"name":"out-all","action":"allow","direction":"outbound","protocol":"icmp_tcp_udp","source":"0.0.0.0/0","destination":"0.0.0.0/0"}]' >/dev/null || { echo "network ACL not created"; exit 1; }
  fi
  [ -n "$(rt_id)" ] || ibmcloud is vpc-routing-table-create "$VPC_ID" --name $NAME >/dev/null || { echo "routing table not created"; exit 1; }
  DEFAULT_SG=$(sg_id) DEFAULT_ACL=$(acl_id)
  [ -n "$DEFAULT_SG" ] && [ -n "$DEFAULT_ACL" ] && [ -n "$(rt_id)" ] || { echo "the test security group, ACL or routing table is missing"; exit 1; }
  export DEFAULT_SG DEFAULT_ACL PGW_ID # read by localnet_cudn in lib.sh
  local sg=$DEFAULT_SG
  { localnet_cudn $LN $NS $LN_VLAN "$LN_CIDR"; echo ---
    localnet_cudn $UP $NS $UP_VLAN "$UP_CIDR"; echo ---
    l2_cudn $L2 $NS; echo ---
    cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink: {network: $UP, namespace: $NS, securityGroupIDs: ["$sg"], floatingIP: {enabled: true}}
  networks: [{name: $L2, kind: ClusterUserDefinedNetwork, address: 10.254.51.1/24}]
  nat:
    snat: [{source: 10.254.51.0/24}]
    dnat: [{protocol: tcp, externalPort: 80, internalAddress: "$C", internalPort: 8080}]
---
EOF
    vm tf-b $NS "    - {name: ln, cudnRef: $LN, floatingIP: true, securityGroups: [\"$sg\"], ipConfig: {mode: static, address: \"$B\"}}" "" "" "$(serve_8080 big)" no | on_node "${nodes[0]}"; echo ---
    vm tf-d $NS "    - {name: ln, cudnRef: $LN, securityGroups: [\"$sg\"], ipConfig: {mode: static, address: \"$D\"}}" "" "http://$B:8080/" | on_node "${nodes[0]}"; echo ---
    vm tf-a $NS "    - {name: ln, cudnRef: $LN, securityGroups: [\"$sg\"], ipConfig: {mode: static, address: \"$A\"}}" "$B 1.1.1.1" "http://$B:8080/" | on_node "${nodes[1]}"; echo ---
    vm tf-c $NS "    - {name: l2, cudnRef: $L2, ipConfig: {mode: static, address: \"$C\", prefixLength: 24, gateway: \"10.254.51.1\"}}" "" "" "$(serve_8080)" no
  } | with_runner | k apply -f - >/dev/null || exit 1
  k -n "$APP" create sa $SA >/dev/null 2>&1
  k create clusterrolebinding $SA --clusterrole=rovs-vpc-cni-lite-admin --serviceaccount="$APP:$SA" >/dev/null 2>&1
  wait_for "$LIMIT" sh -c "[ \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.phase}')\" = Ready ]" || { echo "gateway never Ready"; exit 1; }
  wait_for "$LIMIT" has_probe $NS tf-a "http http://$B:8080/ 200" || { echo "tf-a never reached tf-b"; exit 1; }
  wait_for "$LIMIT" has_probe $NS tf-d "http http://$B:8080/ 200" || { echo "tf-d never reached tf-b"; exit 1; }
  echo "up: gateway $(gw_fip), tf-b $(b_fip)"
}

# trace <src> <dst> <proto> [port]: the BFF's answer, saved as $WORK/trace.json.
trace() {
  local q="src=$1&dst=$2&proto=$3"
  [ -n "${4:-}" ] && q="$q&port=$4"
  curl -sk --max-time 30 -H "@$WORK/hdr" "https://localhost:$PORT/api/v1/traceflow?$q" > "$WORK/trace.json"
}
verdict() { js "d['verdict'] + ('/' + d['hops'][d['firstBlock']]['kind'] if d['firstBlock'] >= 0 else '')" < "$WORK/trace.json"; }
# traced <want> <src> <dst> <proto> [port]: the verdict, with the blocking hop's kind.
traced() { local want=$1; shift; trace "$@" && [ "$(verdict)" = "$want" ]; }
# fresh: wait until the BFF's VPC data was read after now (after the last change).
fresh() {
  local since; since=$(date +%s)
  wait_for 120 sh -c "curl -sk -H @'$WORK/hdr' 'https://localhost:$PORT/api/v1/traceflow?src=$NS/tf-a&dst=1.1.1.1&proto=icmp' | python3 -c \"import json,sys,datetime as t;d=json.load(sys.stdin);sys.exit(0 if t.datetime.fromisoformat(d['vpcDataAt'].replace('Z','+00:00')).timestamp() > $since else 1)\""
}
# probe <line> [vm]: the VM's probe (tf-a by default) reports that line after the last change.
probe() { wait_for 300 has_probe $NS "${2:-tf-a}" "$1" "$MARK"; }
mark() { MARK=$(now_utc); sleep 2; }
curl_code() { curl -s -o /dev/null -w '%{http_code}' --max-time 8 "$1" || true; }
reaches() { [ "$(curl_code "$1")" = 200 ]; }
fails() { [ "$(curl_code "$1")" != 200 ]; }

verify() {
  [ -n "$(gw_fip)" ] || { echo "run up first"; exit 2; }
  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
  local pf=$!
  trap 'kill $pf 2>/dev/null' RETURN
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n "$APP" create token $SA --duration=60m)" > "$WORK/hdr" )
  sleep 5
  local me gw bf rule
  me=$(curl -4 -s --max-time 10 https://ifconfig.me) gw=$(gw_fip) bf=$(b_fip)
  echo "this machine $me, gateway $gw, tf-b $bf"

  mark
  check "(1) trace: tf-a -> tf-b tcp 8080 allowed" traced allowed $NS/tf-a $NS/tf-b tcp 8080
  check "(1) real: tf-a reaches tf-b on 8080" probe "http http://$B:8080/ 200"

  mark; rule=$(sg_rule_8080); ibmcloud is security-group-rule-delete "$(sg_id)" "$rule" -f >/dev/null
  check "(2) trace: blocked at the security group" wait_for 120 traced blocked/securityGroup $NS/tf-a $NS/tf-b tcp 8080
  check "(2) real: tf-a cannot reach tf-b on 8080" probe "http http://$B:8080/ 000"
  check "(2) trace: tf-d on tf-b's worker is allowed" traced allowed $NS/tf-d $NS/tf-b tcp 8080
  check "(2) real: tf-d still reaches tf-b on 8080" probe "http http://$B:8080/ 200" tf-d
  ibmcloud is security-group-rule-add "$(sg_id)" inbound tcp --port-min 8080 --port-max 8080 >/dev/null

  mark; ibmcloud is network-acl-rule-add "$(acl_id)" deny inbound tcp 0.0.0.0/0 0.0.0.0/0 --name deny-8080 --destination-port-min 8080 --destination-port-max 8080 --before-rule in-all >/dev/null
  fresh
  check "(3) trace: inside one subnet the ACL does not apply" traced allowed $NS/tf-a $NS/tf-b tcp 8080
  check "(3) real: tf-a still reaches tf-b" probe "http http://$B:8080/ 200"
  check "(4) trace: from the internet, blocked at the ACL" traced blocked/networkACL "$me" $NS/tf-b tcp 8080
  check "(4) real: this machine cannot reach tf-b" fails "http://$bf:8080/"
  ibmcloud is network-acl-rule-delete "$(acl_id)" deny-8080 -f >/dev/null
  check "(4) real: this machine reaches tf-b again" wait_for 120 reaches "http://$bf:8080/"

  mark; k label vvm -n $NS tf-b tf-e2e=b --overwrite >/dev/null
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: $NAME-b}
spec: {selector: {matchLabels: {tf-e2e: b}}, namespaces: [$NS]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $NAME}
spec:
  category: Application
  sequence: 10
  appliedTo: [$NAME-b]
  rules:
    - {name: no-8080, action: deny, direction: in, peers: [{any: true}], services: [{protocol: TCP, port: 8080}]}
EOF
  check "(5) trace: blocked at the firewall policy" wait_for 120 traced blocked/firewallPolicy $NS/tf-a $NS/tf-b tcp 8080
  check "(5) trace names $NAME/no-8080" sh -c "python3 -c \"import json;d=json.load(open('$WORK/trace.json'));assert d['hops'][d['firstBlock']]['rule']=='$NAME/no-8080'\""
  check "(5) real: tf-a cannot reach tf-b" probe "http http://$B:8080/ 000"
  k delete firewallpolicy $NAME --ignore-not-found >/dev/null; k delete workloadgroup $NAME-b --ignore-not-found >/dev/null

  mark; k apply -f - >/dev/null <<EOF
apiVersion: k8s.cni.cncf.io/v1beta1
kind: MultiNetworkPolicy
metadata:
  name: $NAME-lockdown
  namespace: $NS
  annotations: {k8s.v1.cni.cncf.io/policy-for: $NS/$LN}
spec:
  podSelector: {matchLabels: {kubevirt.io/domain: tf-b}}
  policyTypes: [Ingress]
EOF
  check "(6) trace: blocked at the hand-made policy" wait_for 60 traced blocked/ovnPolicy $NS/tf-a $NS/tf-b tcp 8080
  check "(6) real: tf-a cannot reach tf-b" probe "http http://$B:8080/ 000"
  k -n $NS delete multi-networkpolicy $NAME-lockdown --ignore-not-found >/dev/null
  check "(6) real: tf-a reaches tf-b again" probe "http http://$B:8080/ 200"

  check "(7) trace: internet -> tf-c through the port forward allowed" traced allowed "$me" $NS/tf-c tcp 80
  check "(7) real: this machine reaches tf-c through the gateway" reaches "http://$gw/"
  k -n $NS patch vng $GW --type merge -p '{"spec":{"firewall":{"enabled":true,"rules":[{"name":"no-8080","action":"deny","direction":"ingress","protocol":"tcp","port":8080},{"name":"rest","action":"allow","direction":"ingress","protocol":"any"}]}}}' >/dev/null
  check "(7) trace: blocked at the gateway firewall" wait_for 60 traced blocked/gatewayFirewall "$me" $NS/tf-c tcp 80
  check "(7) real: this machine cannot reach tf-c" wait_for 300 fails "http://$gw/"
  k -n $NS patch vng $GW --type json -p '[{"op":"remove","path":"/spec/firewall"}]' >/dev/null

  mark; local sub; sub=$(ln_subnet)
  ibmcloud is vpc-routing-table-route-create "$VPC_ID" "$(rt_id)" --zone "$ZONE" --destination 1.1.1.1/32 --action drop --name drop-1111 >/dev/null
  ibmcloud is subnet-update "$sub" --vpc "$VPC_ID" --rt "$(rt_id)" >/dev/null
  fresh
  check "(8) trace: blocked at the route" traced blocked/route $NS/tf-a 1.1.1.1 icmp
  check "(8) real: tf-a cannot ping 1.1.1.1" probe "ping 1.1.1.1 FAIL"
  ibmcloud is subnet-update "$sub" --vpc "$VPC_ID" --rt "$(default_rt)" >/dev/null

  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  local sub left what
  sub=$(ln_subnet)
  [ -n "$sub" ] && ibmcloud is subnet-update "$sub" --vpc "$VPC_ID" --rt "$(default_rt)" >/dev/null 2>&1
  k delete firewallpolicy $NAME --ignore-not-found >/dev/null 2>&1
  k delete workloadgroup $NAME-b --ignore-not-found >/dev/null 2>&1
  k delete ns $NS --ignore-not-found --wait=true --timeout=900s >/dev/null
  k delete clusteruserdefinednetwork $LN $UP $L2 --ignore-not-found --wait=true --timeout=600s >/dev/null
  k delete clusterrolebinding $SA --ignore-not-found >/dev/null
  k -n "$APP" delete sa $SA --ignore-not-found >/dev/null
  for id in $(rt_id); do wait_for 300 ibmcloud is vpc-routing-table-delete "$VPC_ID" "$id" -f || echo "routing table $id not deleted"; done
  for id in $(acl_id); do wait_for 300 ibmcloud is network-acl-delete "$id" -f || echo "network ACL $id not deleted"; done
  for id in $(sg_id); do wait_for 300 ibmcloud is security-group-delete "$id" -f || echo "security group $id not deleted"; done
  left=""
  for what in floating-ips subnets virtual-network-interfaces security-groups network-acls; do
    left+=$(ibmcloud is "$what" --all-resource-groups --output json 2>/dev/null | jq -r --arg w "$what" '.[] | select(.name | contains("tf-e2e")) | "\($w) \(.name) \(.id)\n"')
  done
  check "nothing named tf-e2e is left in the VPC" test -z "$left"
  [ -z "$left" ] || printf '%s' "$left"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a namespace tf-e2e that this script did not make.
guard() {
  local owner
  if owner=$(k get ns $NS -o jsonpath='{.metadata.labels.e2e-owner}' 2>/dev/null); then
    [ "$owner" = traceflow ] || { echo "$CTX has a namespace $NS this script did not make"; exit 2; }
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
