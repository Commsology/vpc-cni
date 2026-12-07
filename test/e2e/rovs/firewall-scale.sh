#!/bin/bash
# Scenario T17d: the distributed firewall at 200 VMs and 50 rules
# (spec 2026-10-25-firewall-scale-test-design.md).
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/firewall-scale.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-t17d. One LocalNet (NET.0/24, VLAN)
# holds three probe VMs (srv in g0 at NET.20, web in g1, other in g5) and
# filler VMs f001… in ten groups. Ten policies of five rules each and one
# Default deny. `up` makes the network, groups, policies and probe VMs. `check`
# adds fillers step by step (STEPS, default "50 100 200" VMs in total) and
# measures each step, then runs the checks at full size. Results also go to
# $WORK/t17d-results.txt.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.1}
VLAN=${VLAN:-340}
STEPS=${STEPS:-50 100 200}
STEP_LIMIT=${STEP_LIMIT:-3600}
NS=nrt-e2e-t17d
CUDN=nrt-e2e-t17d-vlan$VLAN
SRV=$NET.20
G=nrt-e2e-t17d
SEQ=1730
OP_NS=${OP_NS:-rovs-vpc-cni-lite}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nrt-e2e -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")
RESULTS=$WORK/t17d-results.txt

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
SG_PREFIX="rovs-$(echo "$CLUSTER_ID" | tr 'A-Z' 'a-z')-fwsg-"

NET_REF="    - {name: vpcnet, cudnRef: $CUDN}"
SRV_REF="    - {name: vpcnet, cudnRef: $CUDN, ipConfig: {mode: static, address: \"$SRV\"}}"
PROBES="http://$SRV:8000/ http://$SRV:8001/"

on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
labelled() { awk -v kv="$1" '{print} /^  namespace: / && !done {split(kv,a,"="); print "  labels: {" a[1] ": " a[2] "}"; done=1}'; }
ip_of() { k -n $NS get vvm "$1" -o jsonpath='{.status.networks[0].ip}'; }
has_ip() { [ -n "$(ip_of "$1")" ]; }
note() { echo "$*" | tee -a "$RESULTS"; }

# filler <n>: a VM with no test software, in group n mod 10.
filler() {
  local name; name=$(printf 'f%03d' "$1")
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCVirtualMachine
metadata:
  name: $name
  namespace: $NS
  labels: {scale: g$(($1 % 10))}
spec:
  networks:
$NET_REF
  virtualMachineTemplate:
    runStrategy: Always
    template:
      metadata:
        labels:
          kubevirt.io/domain: $name
      spec:
        domain:
          cpu: { cores: 1 }
          memory: { guest: 1Gi }
          devices:
            disks:
              - name: rootdisk
                disk: { bus: virtio }
        terminationGracePeriodSeconds: 0
        volumes:
          - name: rootdisk
            containerDisk:
              image: quay.io/containerdisks/fedora:42
EOF
}

groups() {
  local i
  for i in 0 1 2 3 4 5 6 7 8 9; do
    printf -- '---\napiVersion: vpc.rovs.ibm.com/v1alpha1\nkind: WorkloadGroup\nmetadata: {name: %s-g%d}\nspec: {selector: {matchLabels: {scale: g%d}}, namespaces: [%s]}\n' $G $i $i $NS
  done
}

policies() {
  local i perim
  for i in 0 1 2 3 4 5 6 7 8 9; do
    perim=""; [ $i = 0 ] && perim=", enforce: PerimeterToo"
    cat <<EOF
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-p$i}
spec:
  category: Application
  sequence: $((SEQ + i))
  appliedTo: [$G-g$i]
  rules:
  - {name: tcp-8000, action: allow, direction: in, peers: [{group: $G-g$(((i + 1) % 10))}], services: [{protocol: TCP, port: 8000}]$perim}
  - {name: deny-all, action: deny, direction: in, peers: [{group: $G-g$(((i + 2) % 10))}]}
  - {name: tcp-22, action: allow, direction: in, peers: [{group: $G-g$(((i + 3) % 10))}], services: [{protocol: TCP, port: 22}]}
  - {name: udp-53, action: allow, direction: in, peers: [{group: $G-g$(((i + 4) % 10))}], services: [{protocol: UDP, port: 53}]}
  - {name: out-any, action: allow, direction: out, peers: [{any: true}]}
EOF
  done
  cat <<EOF
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $G-default}
spec: {category: Default, sequence: $SEQ, appliedTo: [$G-g0, $G-g1, $G-g2, $G-g3, $G-g4, $G-g5, $G-g6, $G-g7, $G-g8, $G-g9], defaultAction: deny, acknowledge: true}
EOF
}
policy_names() { echo $G-default; for i in 0 1 2 3 4 5 6 7 8 9; do echo $G-p$i; done; }

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  k get crd firewallpolicies.vpc.rovs.ibm.com >/dev/null 2>&1 || { echo "FirewallPolicy CRD missing: deploy the firewall build"; exit 2; }
  local clash taken
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$NET.0/24');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  k get clusteruserdefinednetwork $CUDN >/dev/null 2>&1 || [ -z "$clash" ] || { echo "$NET.0/24 overlaps existing subnet: $clash"; exit 2; }
  # Policy order is cluster-wide: the slots this script uses must be free.
  taken=$(k get fwp -o json | python3 -c "
import json,sys
for p in json.load(sys.stdin)['items']:
    s=p['spec']; n=p['metadata']['name']
    if n.startswith('$G-'): continue
    if (s['category']=='Application' and $SEQ<=s.get('sequence',0)<=$SEQ+9) or (s['category']=='Default' and s.get('sequence',0)==$SEQ): print(n)")
  [ -z "$taken" ] || { echo "policy slots $SEQ-$((SEQ + 9)) are taken by: $taken"; exit 2; }
  { ns $NS; echo ---; localnet_cudn $CUDN $NS $VLAN "$NET.0/24"; groups; policies; } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  # web first: the security group needs a peer address before srv can carry it.
  vm web $NS "$NET_REF" "$SRV" "$PROBES" | labelled scale=g1 | on_node "${nodes[0]}" | k apply -f - >/dev/null
  wait_for 1200 has_ip web || { echo "web has no IP"; exit 1; }
  vm srv $NS "$SRV_REF" "1.1.1.1" "" "$(serve_ports 8000 8001)" | labelled scale=g0 | on_node "${nodes[0]}" | k apply -f - >/dev/null
  vm other $NS "$NET_REF" "$SRV" "$PROBES" | labelled scale=g5 | on_node "${nodes[1]}" | k apply -f - >/dev/null
  wait_for 1200 has_ip srv || { echo "srv has no IP: $(k -n $NS get vvm srv -o jsonpath='{.status.conditions[0].message}')"; exit 1; }
  wait_for 1200 has_ip other || { echo "other has no IP"; exit 1; }
  echo "srv=$SRV web=$(ip_of web) other=$(ip_of other)"
}

# --- Measurements -------------------------------------------------------------

vm_count() { k -n $NS get vvm --no-headers 2>/dev/null | wc -l | tr -d ' '; }
with_ip() { k -n $NS get vvm -o jsonpath='{range .items[*]}{.status.networks[0].ip}{"\n"}{end}' | grep -c '^[0-9]'; }
all_have_ip() { [ "$(with_ip)" -ge "$1" ]; }
# vni_errors: VMs whose condition says the VPC refused something.
vni_errors() { k -n $NS get vvm -o json | python3 -c "
import json,sys
for v in json.load(sys.stdin)['items']:
    for c in v.get('status',{}).get('conditions',[]):
        if c.get('status')=='False' and any(w in c.get('message','').lower() for w in ('quota','limit','exceeded','forbidden')):
            print(v['metadata']['name'], c['message'][:160])" | head -5; }
members_with_ip() { k get wlg -o json | python3 -c "
import json,sys
print(sum(1 for g in json.load(sys.stdin)['items'] if g['metadata']['name'].startswith('$G-g') for m in g.get('status',{}).get('members',[]) if m.get('ip')))"; }
all_members() { [ "$(members_with_ip)" -ge "$1" ]; }
# not_enforced: rules of our policies that are not Enforced on OVN.
not_enforced() { k get fwp -o json | python3 -c "
import json,sys
n=0
for p in json.load(sys.stdin)['items']:
    if not p['metadata']['name'].startswith('$G-'): continue
    rules=p.get('status',{}).get('rules',[])
    if p['spec'].get('rules') and len(rules) < len(p['spec']['rules']): n+=len(p['spec']['rules'])-len(rules)
    for r in rules:
        if not any(l['layer']=='OVN' and l['state']=='Enforced' for l in r.get('layers',[])): n+=1
print(n)"; }
all_enforced() { [ "$(not_enforced)" = 0 ]; }
mnp_versions() { k -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.resourceVersion}{"\n"}{end}' | sort; }
mnp_summary() { k -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o json | python3 -c "
import json,sys
items=json.load(sys.stdin)['items']
blocks=sum(1 for p in items for d in ('ingress','egress') for r in p['spec'].get(d,[]) for x in r.get('from',[])+r.get('to',[]) if 'ipBlock' in x)
print(f'{len(items)} objects, {blocks} address entries')"; }
ovn_summary() {
  local p
  for p in $(k -n openshift-ovn-kubernetes get pod -l app=ovnkube-node -o name); do
    k -n openshift-ovn-kubernetes exec "$p" -c nbdb -- sh -c \
      'echo "$(hostname | tail -c 6): $(ovn-nbctl --no-leader-only --columns=_uuid list ACL | grep -c _uuid) ACLs, NB DB $(($(stat -c %s /etc/ovn/ovnnb_db.db) / 1024)) KiB"' 2>/dev/null
  done
}
op_restarts() { k -n $OP_NS get pod -l app.kubernetes.io/component=operator -o jsonpath='{range .items[*]}{.status.containerStatuses[0].restartCount}{"\n"}{end}' | awk '{s+=$1} END {print s+0}'; }
op_top() { k adm top pod -n $OP_NS -l app.kubernetes.io/component=operator --no-headers 2>/dev/null | awk '{printf "%s cpu=%s mem=%s; ", $1, $2, $3}'; echo; }
node_top() { k adm top nodes --no-headers 2>/dev/null | awk '{printf "%s cpu=%s mem=%s; ", substr($1, length($1)-3), $3, $5}'; echo; }

# stable <seconds>: no generated rule changes over the period.
stable() { local a b; a=$(mnp_versions); sleep "$1"; b=$(mnp_versions); [ -n "$a" ] && [ "$a" = "$b" ]; }

snapshot() {
  note "  rules:     $(mnp_summary)"
  ovn_summary | sed 's/^/  ovn:       /' | tee -a "$RESULTS"
  note "  VPC layer: $(vpc_layer | cut -c1-160)"
  note "  operator:  $(op_top)"
  note "  hosts:     $(node_top)"
}

# timed <seconds> <command...>: wait, and print the seconds it took or TIMEOUT.
timed() { local t0=$SECONDS; if wait_for "$@"; then echo $((SECONDS - t0)); else echo TIMEOUT; fi; }

# grow <total>: add fillers until there are <total> VMs, then measure.
grow() {
  local total=$1 have n t0 build mem enf errs
  have=$(vm_count)
  t0=$SECONDS
  # seq counts down when the start is past the end, so check first.
  [ $((have - 2)) -le $((total - 3)) ] && for n in $(seq $((have - 2)) $((total - 3))); do filler "$n"; echo ---; done | k apply -f - >/dev/null
  note "== Step: $total VMs"
  build=$(timed "$STEP_LIMIT" all_have_ip "$total")
  errs=$(vni_errors)
  note "  build:     ${build} s until all $total VMs have an address ($(with_ip) have one)"
  [ -n "$errs" ] && note "  VPC errors: $errs"
  mem=$(timed 600 all_members "$total"); note "  members:   ${mem} s more until all groups list them"
  enf=$(timed 600 all_enforced); note "  enforced:  ${enf} s more until all 50 rules are Enforced on OVN ($(not_enforced) not)"
  note "  total:     $((SECONDS - t0)) s for this step"
  snapshot
  check "$total VMs: every VM has an address" all_have_ip "$total"
  check "$total VMs: every group lists every member" all_members "$total"
  check "$total VMs: every rule is Enforced on OVN" all_enforced
  check "$total VMs: no generated rule changes over 70 s" stable 70
  [ "$build" != TIMEOUT ] && [ -z "$errs" ]
}

# srv_rule_has <ip>: a generated rule on srv lets the address in on TCP 8000.
srv_rule_has() { k -n $NS get multi-networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o json | python3 -c "
import json,sys,ipaddress as i
a=i.ip_address('$1')
for p in json.load(sys.stdin)['items']:
    sel=json.dumps(p['spec'].get('podSelector',{}))
    if '\"srv\"' not in sel: continue
    for r in p['spec'].get('ingress',[]):
        if not any(x.get('port') in (8000,'8000') for x in r.get('ports',[])): continue
        if any('ipBlock' in x and a in i.ip_network(x['ipBlock']['cidr']) for x in r.get('from',[])): sys.exit(0)
sys.exit(1)"; }
srv_rule_lacks() { ! srv_rule_has "$1"; }

sg_rule_count() {
  local id
  id=$(ibmcloud is security-groups --vpc "$VPC_ID" --output json | python3 -c "
import json,sys
for g in json.load(sys.stdin):
    if g['name'].startswith('$SG_PREFIX') and '$G' in g['name']: print(g['id'])" | head -1)
  [ -n "$id" ] && ibmcloud is security-group "$id" --output json | python3 -c "import json,sys;r=json.load(sys.stdin)['rules'];print(len(r), ','.join(sorted(x['id'] for x in r)))"
}
# vpc_layer: the VPC layer state and reason of the one PerimeterToo rule.
vpc_layer() { k get fwp $G-p0 -o jsonpath='{range .status.rules[?(@.name=="tcp-8000")].layers[?(@.layer=="VPC SG")]}{.state} {.reason}{end}'; }
# vpc_layer_settled: the layer is Enforced, or NotEnforceable with a reason. A
# Pending layer at full size means the group is stuck part-way.
vpc_layer_settled() { vpc_layer | grep -Eq '^(Enforced|NotEnforceable )'; }
sg_fits() { [ "$(sg_rule_count | cut -d' ' -f1)" -lt 250 ]; }
sg_stable() { local a b; a=$(sg_rule_count); sleep 70; b=$(sg_rule_count); [ -n "$a" ] && [ "$a" = "$b" ]; }

settled() { wait_for 400 has_probe $NS "$1" "$2" "$3"; }

run_checks() {
  k -n $NS get vvm srv >/dev/null 2>&1 || { echo "run up first"; exit 2; }
  : > "$RESULTS"
  note "T17d firewall scale test, $(date -u '+%Y-%m-%d %H:%M') UTC, steps: $STEPS"
  local restarts0 total ok=yes
  restarts0=$(op_restarts)
  note "== Start: $(vm_count) VMs"
  snapshot
  for total in $STEPS; do
    grow "$total" || { note "STOP: step $total did not finish; no more VMs added"; ok=no; break; }
  done
  [ $ok = yes ] || { echo "== result: $PASSED passed, $((FAILED + 1)) failed"; return 1; }

  note "== Re-apply all eleven policies at $(vm_count) VMs"
  policy_names | xargs oc --context "$CTX" delete fwp --wait=true >/dev/null
  local t0=$SECONDS; policies | k apply -f - >/dev/null
  local enf; enf=$(timed 900 all_enforced)
  note "  enforced:  ${enf} s until all 50 rules are Enforced on OVN"
  check "re-applied rules are all Enforced" all_enforced
  snapshot

  note "== Tag move: f007 from g7 to g1"
  local fip; fip=$(ip_of f007)
  check "f007 is not let in to srv:8000 before the move" srv_rule_lacks "$fip"
  t0=$SECONDS
  k -n $NS label vvm f007 scale=g1 --overwrite >/dev/null
  local mv; mv=$(timed 300 srv_rule_has "$fip")
  note "  tag move:  ${mv} s until srv's rule holds $fip"
  check "tag move reaches srv's rule within 120 s" test "$mv" != TIMEOUT -a "${mv/TIMEOUT/999}" -le 120
  k -n $NS label vvm f007 scale=g7 --overwrite >/dev/null

  note "== Traffic"
  for v in web other; do wait_for 1500 has_probe $NS $v "http http://$SRV:8000/" || note "$v never reported"; done
  local ts; ts=$(now_utc)
  settled web "http http://$SRV:8001/" "$ts"; settled other "http http://$SRV:8000/" "$ts"
  check "web -> srv:8000 allowed"   has_probe $NS web   "http http://$SRV:8000/ 200" "$ts"
  check "web -> srv:8001 blocked"   has_probe $NS web   "http http://$SRV:8001/ 000" "$ts"
  check "other -> srv:8000 blocked" has_probe $NS other "http http://$SRV:8000/ 000" "$ts"

  note "== VPC security group"
  note "  rules:     $(sg_rule_count | cut -d' ' -f1)"
  check "VPC layer is settled, not stuck Pending" wait_for 300 vpc_layer_settled
  check "security group leaves a free place under the VPC limit" sg_fits
  check "security group does not change over 70 s" sg_stable
  check "operator did not restart" test "$(op_restarts)" = "$restarts0"
  note "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  policy_names | xargs oc --context "$CTX" delete fwp --ignore-not-found --wait=true >/dev/null
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=1800s
  wait_for 1800 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || echo "VNIs still present; not deleting the network"
  k -n $NS get virtualnetworkinterface -o name 2>/dev/null | grep -q . && exit 1
  groups | k delete -f - --ignore-not-found --wait=true >/dev/null
  wait_for 600 sh -c "! ibmcloud is security-groups --vpc '$VPC_ID' --output json | grep -q '\"$SG_PREFIX.*$G'" || echo "firewall security group still present"
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=600s
  echo "leftover VPC objects named nrt-e2e-t17d:"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print(' VNI',v['name'],v['id']) for v in json.load(sys.stdin) if 'nrt-e2e-t17d' in v['name']]"
  # The LocalNet subnet is named after a hash of the network, not the test, so match its range.
  ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;[print(' subnet',s['name'],s['id']) for s in json.load(sys.stdin) if 'nrt-e2e-t17d' in s['name'] or i.ip_network(s['ipv4_cidr_block']).overlaps(i.ip_network('$NET.0/24'))]"
  ibmcloud is security-groups --vpc "$VPC_ID" --output json | python3 -c "import json,sys;[print(' SG',g['name'],g['id']) for g in json.load(sys.stdin) if g['name'].startswith('$SG_PREFIX') and 'nrt-e2e-t17d' in g['name']]"
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
