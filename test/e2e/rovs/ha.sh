#!/bin/bash
# Scenario T11: gateway high availability (docs/superpowers/specs/2026-10-19-gateway-high-availability-design.md).
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/ha.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-t11*. One HA gateway with a floating IP, a
# Layer2 network behind it, a client VM and a server VM. Needs the HA build
# deployed (CRD with spec.highAvailability, operator, BFF and router rebuilt) and
# two workers with free capacity.
#
#   T11a  kill the active pod; gaps for the segment, outbound and inbound paths
#   T11b  hard reset of the active worker; runs only when T11_CRASH_NODE names it
#   T11c  a long TCP flow through the gateway, with NAT to the floating IP, then masquerade
#   T11d  planned switchover through the BFF
#   T11e  neither member answers the operator: no failover
#
# The guest logs a ping to the gateway and one to 1.1.1.1 every 0.2 s and one long
# download. This script curls the floating IP every 0.5 s. Gaps come from ha-tool.py.
# T11b crashes a machine: set T11_CRASH_NODE only for a worker that holds nothing
# but our test workloads. It is never set by release-check.sh.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
T11_CIDR=${T11_CIDR:-10.250.3.128/26}
T11_VLAN=${T11_VLAN:-316}
ZONE=${ZONE:-eu-de-3}
APP=${APP_NS:-rovs-vpc-cni-lite}
PORT=${PORT:-18445}
NS=nrt-e2e-t11
GW=nrt-e2e-t11-gw
UPLINK=nrt-e2e-t11-vlan$T11_VLAN
L2=nrt-e2e-t11-l2
CLIENT=nrt-e2e-t11-client
SERVER=nrt-e2e-t11-server
SEG_GW=10.97.0.1
SEG_NET=10.97.0.0/24
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C t11 -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_SG DEFAULT_ACL PGW_ID  # read by localnet_cudn in lib.sh

sg_id() { ibmcloud is security-groups --output json | python3 -c "import json,sys;print(next((s['id'] for s in json.load(sys.stdin) if s['name']=='$1'),''))"; }
sg_create() { # inbound 8080 for the inbound probe, all outbound
  local id; id=$(ibmcloud is security-group-create nrt-e2e-t11-uplink "$VPC_ID" --resource-group-id "$RG_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])')
  ibmcloud is security-group-rule-add "$id" inbound tcp --port-min 8080 --port-max 8080 --remote 0.0.0.0/0 >/dev/null
  ibmcloud is security-group-rule-add "$id" outbound icmp_tcp_udp --remote 0.0.0.0/0 >/dev/null
  echo "$id"
}

# Goals in seconds, from the spec's table.
GOAL_KILL_SEG=5;   GOAL_KILL_PUB=15
GOAL_CRASH_SEG=8;  GOAL_CRASH_PUB=20
GOAL_SWITCH_SEG=2; GOAL_SWITCH_PUB=10

# The guest script: two 0.2 s pings (to the gateway and to 1.1.1.1) and one slow
# download that restarts when it ends. Lines are "E2E <HH:MM:SS> <tag> <value>".
guest_script() {
  cat <<'EOF'
#!/bin/bash
o() { echo "E2E $(date -u +%T) $*" > /dev/ttyS0; }
r() { while read -r l; do case $l in *from*) t=${l#[}; o "$1" "${t%%]*}";; esac; done; }
ping -D -i0.2 -W1 1.1.1.1 | r pingrx &
ping -D -i0.2 -W1 10.97.0.1 | r pinggw &
while :; do
  curl -sS --limit-rate 100k -o /tmp/f https://proof.ovh.net/files/1Gb.dat &
  c=$!
  o flow start
  while kill -0 $c 2>/dev/null; do o flow bytes "$(stat -c %s /tmp/f)"; sleep 1; done
  wait $c; o flow end $?
  sleep 2
done
EOF
}

client_extra() {
  # gzip keeps the cloud-init data under the 2048 byte limit of the admission webhook
  local b64; b64=$(guest_script | gzip -9n | base64 | tr -d '\n')
  echo "                  - [sh, -c, 'echo $b64 | base64 -d | gunzip > /usr/local/bin/t11-loops && chmod +x /usr/local/bin/t11-loops && nohup /usr/local/bin/t11-loops >/dev/null 2>&1 &']"
}

gateway_yaml() {
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: $GW, namespace: $NS}
spec:
  uplink: {network: $UPLINK, namespace: $NS, securityGroupIDs: ["$SG"], floatingIP: {enabled: true}, vpcRoutes: [{destination: 10.97.0.0/24}]}
  highAvailability: {mode: ActiveStandby, failback: Manual}
  networks: [{name: $L2, kind: ClusterUserDefinedNetwork, address: $SEG_GW/24}]
  nat:
    snat: [{source: $SEG_NET, priority: 100}]
    dnat: [{externalPort: 8080, internalAddress: 10.97.0.20, internalPort: 8080, protocol: tcp, priority: 100}]
EOF
}

# Reading the gateway.
jp() { k -n "$NS" get vng "$GW" -o jsonpath="$1"; }
active() { jp '{.status.highAvailability.activeMember}'; }
standby_ready() { jp '{.status.highAvailability.standbyReady}'; }
last_failover() { jp '{.status.highAvailability.lastFailoverTime}'; }
member() { jp "{.status.highAvailability.members[$1].$2}"; } # <index> <field>
pod_of() { if [ "$1" = 0 ]; then echo "vng-$GW"; else echo "vngb-$GW"; fi; }
gw_ok() { [ "$(jp '{.status.phase}')" = Ready ] && [ "$(standby_ready)" = true ]; }
# recovery_kind <old active> <active now> <old pod uid> <pod uid now>: how the pair recovered
# after the active pod was killed. "failover": the other member is active. "restart": the same
# member is active again in a new pod before the operator recorded a failover. Anything else is
# no recovery yet (exit 1).
recovery_kind() {
  if [ -n "$2" ] && [ "$2" != "$1" ]; then echo failover
  elif [ -n "$2" ] && [ -n "$4" ] && [ "$4" != "$3" ]; then echo restart
  else return 1
  fi
}
active_uid() { k -n "$NS" get pod "$(pod_of "$1")" -o jsonpath='{.metadata.uid}' 2>/dev/null; }
recovered_from() { recovery_kind "$1" "$(active)" "$2" "$(active_uid "$1")" >/dev/null; }
# killed_member_recovers <label> <old active> <old pod uid>: the pair is serving again within
# 120 s, by a failover or by the same member restarting. Sets RECOVERY. A miss prints the
# gateway's HA status and the pods, so a rare miss can be explained.
killed_member_recovers() {
  local before=$FAILED
  check "$1 the pair recovers (the other member takes over, or the same member restarts)" wait_for 120 recovered_from "$2" "$3"
  RECOVERY=$(recovery_kind "$2" "$(active)" "$3" "$(active_uid "$2")") || RECOVERY=none
  echo "  $1 recovery: $RECOVERY"
  [ "$FAILED" = "$before" ] && return 0
  echo "  member $2 was active before the kill; now: $(jp '{.status.highAvailability}')"
  k -n "$NS" get pod -o wide | sed 's/^/  /'
  return 0
}
active_is() { [ "$(active)" = "$1" ]; }
active_changed_from() { local a; a=$(active); [ -n "$a" ] && [ "$a" != "$1" ]; }
pod_uids() { k -n "$NS" get pod "$(pod_of 0)" "$(pod_of 1)" -o jsonpath='{range .items[*]}{.metadata.uid}{" "}{end}' 2>/dev/null; }
# pods_replaced <old uids>: both member pods exist and none has an old uid.
pods_replaced() {
  local now u; now=$(pod_uids)
  [ "$(echo "$now" | wc -w | tr -d ' ')" = 2 ] || return 1
  for u in $1; do case " $now " in *" $u "*) return 1 ;; esac; done
}
ipx() { k -n "$NS" exec "$1" -c gateway -- "${@:2}"; }

# routes_point_at <ip>: every route the gateway owns has that next hop.
routes_point_at() {
  local rt rid n=0
  rt=$(ibmcloud is vpc-default-routing-table "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])') || return 1
  for rid in $(jp '{.status.vpcRouteIDs[*]}'); do
    n=$((n + 1))
    ibmcloud is vpc-routing-table-route "$VPC_ID" "$rt" "$rid" --output json | grep -q "\"address\": \"$1\"" || return 1
  done
  [ "$n" -gt 0 ]
}

# fip_on_member <index>: the floating IP targets that member's uplink VNI.
fip_on_member() {
  local fid vni
  fid=$(jp '{.status.floatingIPID}'); vni=$(member "$1" uplinkVNIID)
  [ -n "$fid" ] && [ -n "$vni" ] && ibmcloud is floating-ip "$fid" --output json | grep -q "$vni"
}

# one_attachment <index>: the cluster lists exactly one attachment for that member's VNI.
one_attachment() { [ "$(ibmcloud ks vni ls -c "$CLUSTER_ID" 2>/dev/null | grep -c "$(member "$1" uplinkVNIID)")" = 1 ]; }
# both_closed: each member drops agent and sync traffic that does not come from the pod
# network (a guest on a segment must not reach the agent).
both_closed() {
  local i
  for i in 0 1; do
    [ "$(ipx "$(pod_of $i)" nft list table inet gwagent 2>/dev/null | grep -c 'drop')" = 2 ] || return 1
  done
}
both_attached() { one_attachment 0 && one_attachment 1; }

# Gap tools. Guest ping lines carry the guest's own epoch time. The window after a
# cut is 90 s; a rolling update needs longer (GAP_WINDOW).
GAP_WINDOW=90
guest_gap() { # <tag> <cut epoch>
  local f="$WORK/t11-$1.series"
  probe_log "$NS" "$CLIENT" | awk -v t="$1" '$3==t {print $4}' > "$f"
  python3 "$HERE/ha-tool.py" gaps "$f" "$(python3 -c "print($2 - 3)")" "$(python3 -c "print($2 + $GAP_WINDOW)")"
}
inbound_gap() { python3 "$HERE/ha-tool.py" gaps "$WORK/t11-inbound.series" "$(python3 -c "print($1 - 3)")" "$(python3 -c "print($1 + $GAP_WINDOW)")"; }
epoch() { python3 -c 'import time;print("%.3f" % time.time())'; }
within() { python3 -c "import sys;sys.exit(0 if float('$1') <= float('$2') else 1)"; }

# measure <label> <cut epoch> <goal seg> <goal pub>: three gaps, each compared to its goal.
measure() {
  local seg out pub
  seg=$(guest_gap pinggw "$2"); out=$(guest_gap pingrx "$2"); pub=$(inbound_gap "$2")
  echo "  $1 gaps: segment ${seg}s (goal $3), outbound ${out}s (goal $4), inbound ${pub}s (goal $4)"
  check "$1 segment traffic back within $3 s ($seg s)"   within "$seg" "$3"
  check "$1 outbound traffic back within $4 s ($out s)"  within "$out" "$4"
  check "$1 inbound traffic back within $4 s ($pub s)"   within "$pub" "$4"
}

# flow_state <since HH:MM:SS>: survived, reset or unclear for the long download.
flow_state() {
  local lines first last
  lines=$(probe_since "$NS" "$CLIENT" "$1" | tr -d '\r')  # the serial console ends lines with CR
  echo "$lines" | grep -q 'flow end' && { echo reset; return; }
  first=$(echo "$lines" | awk '$3=="flow" && $4=="bytes" {print $5}' | head -1)
  last=$(echo "$lines" | awk '$3=="flow" && $4=="bytes" {print $5}' | tail -1)
  if [ -n "$first" ] && [ "${last:-0}" -gt "$((first + 300000))" ]; then echo survived; else echo unclear; fi
}
flow_running() { probe_since "$NS" "$CLIENT" "$1" | awk '$3=="flow" && $4=="bytes" && $5>200000 {f=1} END {exit !f}'; }

# saw <pattern> [since HH:MM:SS]: the guest log has a line with the pattern. It reads the
# whole log (grep -c): grep -q would stop early, and with pipefail the producer's SIGPIPE
# would then fail the check once the log is long.
saw() { [ "$(probe_since "$NS" "$CLIENT" "${2:-00:00:00}" | grep -c -- "$1")" -gt 0 ]; }

settled() { # wait until the pair is Ready with a standby again
  wait_for 900 gw_ok
}

up() {
  k get crd vpcnetworkgateways.vpc.rovs.ibm.com -o jsonpath='{.spec.versions[*].schema.openAPIV3Schema.properties.spec.properties}' | grep -q highAvailability \
    || { echo "the HA build is not deployed (no spec.highAvailability in the CRD)"; exit 2; }
  SG=$(sg_id nrt-e2e-t11-uplink); [ -n "$SG" ] || SG=$(sg_create)
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$T11_CIDR');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$T11_CIDR overlaps existing subnet: $clash"; exit 2; }
  ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$T11_VLAN\"" || { echo "VLAN $T11_VLAN is in use"; exit 2; }
  { ns $NS; echo ---; localnet_cudn $UPLINK $NS $T11_VLAN "$T11_CIDR"; echo ---; l2_cudn $L2 $NS; echo ---
    gateway_yaml; echo ---
    vm $CLIENT $NS "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"10.97.0.10\", prefixLength: 24, gateway: \"$SEG_GW\"}}" "$SEG_GW" "" "$(client_extra)" no; echo ---
    vm $SERVER $NS "    - {name: l2net, cudnRef: $L2, ipConfig: {mode: static, address: \"10.97.0.20\", prefixLength: 24, gateway: \"$SEG_GW\"}}" "1.1.1.1" "" "$(serve_ports 8080)"
  } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $UPLINK -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "uplink subnet never became available"; exit 1; }
  wait_for 1800 gw_ok || { echo "gateway never reached Ready with a standby"; exit 1; }
  wait_for 1800 sh -c "oc --context '$CTX' -n $NS get vvm $CLIENT $SERVER -o jsonpath='{range .items[*]}{.status.phase}{\"\\n\"}{end}' | grep -c Ready | grep -qx 2" || { echo "VMs never became Ready"; exit 1; }
  echo "gateway $GW is Ready: active member $(active), floating IP $(jp '{.status.floatingIP}')"
}

run_checks() {
  [ -n "$(jp '{.status.floatingIP}')" ] || { echo "run up first"; exit 2; }
  local FIP; FIP=$(jp '{.status.floatingIP}')
  : > "$WORK/t11-inbound.series"
  python3 "$HERE/ha-tool.py" probe "http://$FIP:8080/" "$WORK/t11-inbound.series" 0.5 7200 >/dev/null 2>&1 &
  PROBE=$!
  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
  PF=$!
  HDR=$(mktemp -d); chmod 700 "$HDR"
  trap 'kill $PROBE $PF 2>/dev/null; rm -rf "$HDR"; k delete clusterrolebinding nrt-e2e-t11-admin >/dev/null 2>&1; k -n $APP delete sa nrt-e2e-t11-admin >/dev/null 2>&1; unblock_agent' RETURN
  k -n "$APP" create sa nrt-e2e-t11-admin >/dev/null 2>&1
  k create clusterrolebinding nrt-e2e-t11-admin --clusterrole=rovs-vpc-cni-lite-admin --serviceaccount=$APP:nrt-e2e-t11-admin >/dev/null 2>&1
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n $APP create token nrt-e2e-t11-admin --duration=180m)" > "$HDR/admin" )

  echo "== baseline"
  check "T11 the guest ping to the gateway is running" wait_for 600 saw ' pinggw '
  check "T11 the guest ping to 1.1.1.1 is running"     wait_for 600 saw ' pingrx '
  check "T11 the long download is running"             wait_for 600 flow_running 00:00:00
  check "T11 inbound curls to the floating IP succeed" wait_for 300 sh -c "tail -3 '$WORK/t11-inbound.series' | grep -q ' ok\$'"
  check "T11 the standby is ready"                     gw_ok
  local a s; a=$(active); s=$((1 - a))
  echo "  active member $a on $(member "$a" nodeName), standby $s on $(member "$s" nodeName)"
  check "T11 the floating IP targets the active member"   fip_on_member "$a"
  check "T11 the routes point at the active member's route VNI"      routes_point_at "$(member "$a" routeIP)"
  check "T11 each member has exactly one attachment"      both_attached
  check "T11 the agent and sync ports are closed on the segment side" both_closed
  check "T11 conntrackd answers on the standby (state sync)" ipx "$(pod_of "$s")" conntrackd -C /run/gw/conntrackd.conf -s

  echo "== T11a active pod killed"
  local since cut; cut=$(epoch)
  local uid; uid=$(active_uid "$a")
  k -n "$NS" delete pod "$(pod_of "$a")" --grace-period=0 --force >/dev/null 2>&1
  killed_member_recovers T11a "$a" "$uid"
  a=$(active); s=$((1 - a))
  check "T11a the floating IP targets the new active"   wait_for 120 fip_on_member "$a"
  check "T11a the routes point at the new active's route VNI"      wait_for 120 routes_point_at "$(member "$a" routeIP)"
  check "T11a a standby comes back"                     settled
  check "T11a each member has exactly one attachment"   both_attached
  [ "$RECOVERY" != failover ] || check "T11a the status names the failover"            sh -c "[ -n \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.highAvailability.lastFailoverReason}')\" ]"
  sleep 100  # the gap window is 90 s after the cut
  measure T11a "$cut" $GOAL_KILL_SEG $GOAL_KILL_PUB
  echo "  last failover: $(jp '{.status.highAvailability.lastFailoverReason}') in $(jp '{.status.highAvailability.lastFailoverSeconds}') s (operator's own figure)"

  echo "== T11c long TCP flow, NAT to the floating IP"
  check "T11c a download is running before the kill" wait_for 600 flow_running "$(now_utc)"
  since=$(now_utc); a=$(active)
  local uid; uid=$(active_uid "$a")
  k -n "$NS" delete pod "$(pod_of "$a")" --grace-period=0 --force >/dev/null 2>&1
  killed_member_recovers T11c "$a" "$uid"
  sleep 60
  local fs; fs=$(flow_state "$since")
  echo "  T11c with NAT to the floating IP the flow: $fs"
  check "T11c the flow survives with state sync and a public address" [ "$fs" = survived ]
  settled

  echo "== T11d planned switchover through the BFF"
  a=$(active); cut=$(epoch)
  S=$(curl -sk -o /dev/null -w '%{http_code}' --max-time 30 -X POST -H "@$HDR/admin" "https://localhost:$PORT/api/v1/network-gateways/$GW/switchover?namespace=$NS")
  check "T11d the BFF answers 202" [ "$S" = 202 ]
  check "T11d the other member becomes active" wait_for 120 active_changed_from "$a"
  check "T11d the failover reason is Manual"   sh -c "[ \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.highAvailability.lastFailoverReason}')\" = Manual ]"
  settled
  sleep 100
  measure T11d "$cut" $GOAL_SWITCH_SEG $GOAL_SWITCH_PUB

  echo "== T11e neither member answers: no failover"
  a=$(active); local before; before=$(last_failover)
  block_agent
  sleep 40
  check "T11e the active member is unchanged"       active_is "$a"
  check "T11e no new failover was recorded"         sh -c "[ \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.highAvailability.lastFailoverTime}')\" = '$before' ]"
  unblock_agent
  check "T11e the pair is Ready again after the block is removed" settled

  echo "== T11c long TCP flow, masquerade (no floating IP)"
  # Dropping the floating IP changes the NAT address, so the operator recreates both
  # members. Wait for the new pods, not just for the old status to read Ready.
  local uids; uids=$(pod_uids)
  k -n "$NS" patch vng "$GW" --type=merge -p '{"spec":{"uplink":{"floatingIP":{"enabled":false}}}}' >/dev/null
  check "T11c both members are recreated without the floating IP" wait_for 600 pods_replaced "$uids"
  check "T11c the gateway is Ready again without a floating IP" wait_for 1500 gw_ok
  check "T11c a download is running before the kill" wait_for 600 flow_running "$(now_utc)"
  since=$(now_utc); a=$(active)
  local uid; uid=$(active_uid "$a")
  k -n "$NS" delete pod "$(pod_of "$a")" --grace-period=0 --force >/dev/null 2>&1
  killed_member_recovers T11c "$a" "$uid"
  sleep 60
  echo "  T11c with masquerade the flow: $(flow_state "$since") (the spec expects it to reset; this is a measurement, not a check)"

  rolling
  crash
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

# T11e helpers: drop the operator's path to the agent in both members, and restore it.
block_agent() {
  local i
  for i in 0 1; do
    ipx "$(pod_of $i)" sh -c 'nft add table inet t11e && nft add chain inet t11e in "{ type filter hook input priority -10; }" && nft add rule inet t11e in tcp dport 9103 drop' >/dev/null
  done
}
unblock_agent() {
  local i
  for i in 0 1; do ipx "$(pod_of $i)" nft delete table inet t11e >/dev/null 2>&1; done
  return 0
}

# T11f: a change to the gateway that needs new pods (one more DNAT rule) rebuilds the
# standby first, then switches, then rebuilds the old active. Traffic must stay within
# the planned-switch goals the whole time, because one pod is always serving.
rolling() {
  echo "== T11f rolling update"
  settled
  local old cut; old=$(pod_uids); cut=$(epoch)
  k -n "$NS" patch vng "$GW" --type=json -p '[{"op":"add","path":"/spec/nat/dnat/-","value":{"externalPort":8081,"internalAddress":"10.97.0.20","internalPort":8081,"protocol":"tcp","priority":100}}]' >/dev/null
  check "T11f both pods are replaced"  wait_for 900 pods_replaced "$old"
  check "T11f the pair is Ready again" settled
  check "T11f the switch before the rebuild is named Update" sh -c "[ \"\$(oc --context '$CTX' -n $NS get vng $GW -o jsonpath='{.status.highAvailability.lastFailoverReason}')\" = Update ]"
  sleep 30
  GAP_WINDOW=$(python3 -c "print(int($(epoch) - $cut - 5))")  # up to now: the probes must have data to the end of the window
  # No inbound check: T11c removed the floating IP and nothing puts it back.
  local seg out; seg=$(guest_gap pinggw "$cut"); out=$(guest_gap pingrx "$cut")
  echo "  T11f gaps: segment ${seg}s (goal $GOAL_SWITCH_SEG), outbound ${out}s (goal $GOAL_SWITCH_PUB)"
  check "T11f segment traffic back within $GOAL_SWITCH_SEG s ($seg s)"  within "$seg" "$GOAL_SWITCH_SEG"
  check "T11f outbound traffic back within $GOAL_SWITCH_PUB s ($out s)" within "$out" "$GOAL_SWITCH_PUB"
  GAP_WINDOW=90
}

# T11b: only on a worker the owner named, and only when it holds the active member.
crash() {
  echo "== T11b hard reset of the active worker"
  if [ -z "${T11_CRASH_NODE:-}" ]; then echo "  skipped: T11_CRASH_NODE is not set (the shared cluster's workers hold other teams' VMs)"; return; fi
  local a node cut; a=$(active); node=$(member "$a" nodeName)
  if [ "$node" != "$T11_CRASH_NODE" ]; then
    echo "  skipped: the active member is on $node, not on $T11_CRASH_NODE"; return
  fi
  echo "  operator pods: $(k -n "$APP" get pod -l app.kubernetes.io/name=rovs-vpc-cni-lite -o jsonpath='{range .items[*]}{.metadata.name} on {.spec.nodeName}; {end}')"
  cut=$(epoch)
  timeout 60 oc --context "$CTX" debug "node/$node" -- chroot /host sh -c 'echo b > /proc/sysrq-trigger' >/dev/null 2>&1
  check "T11b the other member becomes active" wait_for 180 active_changed_from "$a"
  check "T11b the floating IP follows"         wait_for 180 fip_on_member "$(active)"
  sleep 100
  measure T11b "$cut" $GOAL_CRASH_SEG $GOAL_CRASH_PUB
  check "T11b the worker comes back" wait_for 1800 sh -c "oc --context '$CTX' get node '$node' -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].status}' | grep -qx True"
  check "T11b the pair is Ready again" settled
}

down() {
  unblock_agent
  k -n "$NS" delete vng "$GW" --ignore-not-found --wait=true --timeout=900s
  k -n "$NS" delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the networks"; exit 1; }
  k delete clusteruserdefinednetwork $UPLINK $L2 --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  local sg; sg=$(sg_id nrt-e2e-t11-uplink); [ -z "$sg" ] || ibmcloud is security-group-delete "$sg" -f >/dev/null
  echo "leftovers named nrt-e2e-t11:"
  for what in floating-ips subnets virtual-network-interfaces public-address-ranges; do
    ibmcloud is "$what" --output json | python3 -c "import json,sys;[print(sys.argv[1],x['name'],x['id']) for x in json.load(sys.stdin) if 'nrt-e2e-t11' in x.get('name','')]" "$what"
  done
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) (up) && run_checks; rc=$?; down; exit $rc ;;  # up in a subshell: its exit 1 must not skip down
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
