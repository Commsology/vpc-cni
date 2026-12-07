#!/bin/bash
# Scenario T17c: the distributed firewall on primary networks, live.
#
#   CTX=<cluster>/<id>/admin test/e2e/rovs/firewall-primary.sh [up|check|down|all]
#
# Two namespaces, each with three plain KubeVirt VMs (not VPCVirtualMachine):
#   fw-t17c-pod  the default pod network
#   fw-t17c-udn  a primary Layer2 UserDefinedNetwork "blue" (namespace labelled at create)
# Per namespace: srv (tier=db, serves 8080 and 8081) and web (tier=web) on one
# worker, other (tier=other) on another. web and other probe srv. Policies:
# web may reach db on TCP 8080 (enforce PerimeterToo), a Default deny on db,
# then a deny above the allow, then no policies at all. On a primary network
# OVN enforces through a NetworkPolicy and the VPC layer must say NotEnforceable.
#
# Policy order is cluster-wide. The slots used (Application and Default,
# 1710-1712 for the pod network and 1720-1722 for the UDN) belong to this
# script; up refuses to run if another policy holds one.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}"
POD_NS=fw-t17c-pod
UDN_NS=fw-t17c-udn
UDN=blue
UDN_SUBNET=${UDN_SUBNET:-10.240.0.0/24}
# The interface binding for a VM on a primary UDN. OpenShift 4.21 registers the
# "l2bridge" network binding plugin in HyperConverged. If a VM never gets an
# address, change this (see the interface status the script prints).
BINDING=${BINDING:-l2bridge}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nrt-e2e -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }

# tag_of <ns>: pod or udn. net_of <ns>: the network name the firewall uses.
tag_of() { [ "$1" = $POD_NS ] && echo pod || echo udn; }
net_of() { [ "$1" = $POD_NS ] && echo default || echo "$UDN_NS/$UDN"; }
g_of() { echo "fw-t17c-$(tag_of "$1")"; }
seq_base() { [ "$1" = $POD_NS ] && echo 1710 || echo 1720; }
NAMESPACES="$POD_NS $UDN_NS"

# pvm <name> <ns> <tier> <node> <http-targets>: a plain KubeVirt VM whose guest
# runs the E2E probe every 2 minutes; srv (no targets) serves 8080 and 8081.
pvm() {
  local name=$1 ns=$2 tier=$3 node=$4 http=$5 iface
  if [ "$ns" = $POD_NS ]; then iface="masquerade: {}"; else iface="binding: {name: $BINDING}"; fi
  cat <<EOF
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: $name
  namespace: $ns
  labels: {tier: $tier}
spec:
  runStrategy: Always
  dataVolumeTemplates:
    - metadata:
        name: $name-disk
      spec:
        sourceRef:
          kind: DataSource
          name: fedora
          namespace: openshift-virtualization-os-images
        storage:
          resources:
            requests:
              storage: 30Gi
  template:
    metadata:
      labels:
        kubevirt.io/domain: $name
    spec:
      nodeSelector: {kubernetes.io/hostname: $node}
      domain:
        cpu: { cores: 1 }
        memory: { guest: 2Gi }
        devices:
          disks:
            - name: rootdisk
              disk: { bus: virtio }
            - name: cloudinitdisk
              disk: { bus: virtio }
          interfaces:
            - name: default
              $iface
      networks:
        - name: default
          pod: {}
      terminationGracePeriodSeconds: 30
      volumes:
        - name: rootdisk
          dataVolume:
            name: $name-disk
        - name: cloudinitdisk
          cloudInitNoCloud:
            userData: |
              #cloud-config
              user: fedora
              ssh_authorized_keys:
                - $E2E_PUBKEY
              write_files:
                - path: /usr/local/bin/e2e-probe
                  permissions: "0755"
                  content: |
                    #!/bin/bash
                    out() { echo "E2E \$(date -u +%H:%M:%S) \$*" > /dev/ttyS0; }
                    out addr "\$(ip -4 -br addr | grep -v '^lo' | tr -s ' ' | tr '\\n' ';')"
                    for u in \${E2E_HTTP}; do
                      out "http \$u \$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "\$u" || true)"
                    done
                - path: /etc/systemd/system/e2e-probe.service
                  content: |
                    [Service]
                    Type=oneshot
                    EnvironmentFile=-/etc/e2e-probe.env
                    ExecStart=/usr/local/bin/e2e-probe
                - path: /etc/systemd/system/e2e-probe.timer
                  content: |
                    [Timer]
                    OnBootSec=60
                    OnUnitActiveSec=120
                    [Install]
                    WantedBy=timers.target
                - path: /etc/e2e-probe.env
                  content: |
                    E2E_HTTP="$http"
              runcmd:
EOF
  if [ -z "$http" ]; then serve_ports 8080 8081 | sed 's/^                  /                /'; fi
  cat <<EOF
                - [systemctl, daemon-reload]
                - [systemctl, enable, --now, e2e-probe.timer]
EOF
}

udn_yaml() {
  cat <<EOF
apiVersion: k8s.ovn.org/v1
kind: UserDefinedNetwork
metadata: {name: $UDN, namespace: $UDN_NS}
spec:
  topology: Layer2
  layer2:
    role: Primary
    subnets: ["$UDN_SUBNET"]
    ipam: {lifecycle: Persistent}
EOF
}

# groups <ns>: the web and db groups for one namespace.
groups() {
  local g; g=$(g_of "$1")
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: $g-web}
spec: {selector: {matchLabels: {tier: web}}, namespaces: [$1]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: $g-db}
spec: {selector: {matchLabels: {tier: db}}, namespaces: [$1]}
EOF
}

# allow_policies <ns>: web may reach db on 8080; Default deny on db.
allow_policies() {
  local g s; g=$(g_of "$1"); s=$(seq_base "$1")
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $g-allow}
spec:
  category: Application
  sequence: $((s + 1))
  appliedTo: [$g-db]
  rules:
  - {name: web-8080, action: allow, direction: in, peers: [{group: $g-web}], services: [{protocol: TCP, port: 8080}], enforce: PerimeterToo}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $g-default}
spec: {category: Default, sequence: $((s + 2)), appliedTo: [$g-db], defaultAction: deny, acknowledge: true}
EOF
}

# deny_policy <ns>: a deny of web -> db:8080 that runs before the allow.
deny_policy() {
  local g s; g=$(g_of "$1"); s=$(seq_base "$1")
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: $g-deny}
spec:
  category: Application
  sequence: $s
  appliedTo: [$g-db]
  rules:
  - {name: deny-web-8080, action: deny, direction: in, peers: [{group: $g-web}], services: [{protocol: TCP, port: 8080}]}
EOF
}

# slot_holders prints the policies, other than this script's, that hold one of
# the slots in Application or Default.
slot_holders() {
  k get fwp -o json | python3 -c "
import json,sys
for p in json.load(sys.stdin).get('items',[]):
    n,s=p['metadata']['name'],p.get('spec',{})
    if not n.startswith('fw-t17c-') and s.get('sequence') in (1710,1711,1712,1720,1721,1722) and s.get('category') in ('Application','Default'):
        print(n, s['category'], s['sequence'])"
}

member_ip() { k get wlg "$1" -o jsonpath='{range .status.members[*]}{.vm}={.network}={.ip}{"\n"}{end}' | grep -E "^$2=$3=[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$" | sed -E 's/.*=//'; }
has_member() { [ -n "$(member_ip "$1" "$2" "$3")" ]; }
vmi_ready() { [ "$(k -n "$1" get vmi "$2" -o jsonpath='{.status.phase}' 2>/dev/null)" = Running ]; }
udn_ready() { [ "$(k -n $UDN_NS get userdefinednetwork $UDN -o jsonpath='{.status.conditions[?(@.type=="NetworkCreated")].status}')" = True ]; }
has_claim() { k -n "$1" get ipamclaims -o jsonpath='{range .items[*]}{.metadata.ownerReferences[0].name}{"\n"}{end}' 2>/dev/null | grep -qx "$2"; }
np_label() { k -n "$1" get networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o name 2>/dev/null; }
has_np() { [ -n "$(np_label "$1")" ]; }
no_np() { [ -z "$(np_label "$1")" ]; }
np_rv() { k -n "$1" get networkpolicy -l vpc.rovs.ibm.com/managed-by=firewall -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.resourceVersion}{"\n"}{end}'; }
rule_state() {
  k get fwp "$1" -o json | python3 -c "
import json,sys
for r in json.load(sys.stdin).get('status',{}).get('rules',[]):
    if r['name']=='$2':
        for l in r.get('layers',[]):
            if l['layer']=='$3': print(l['state'], l.get('reason',''))"
}
state_is() { rule_state "$1" "$2" "$3" | grep -q "^$4"; }
same_rv() { [ -n "$1" ] && [ "$1" = "$2" ]; }

# diag <ns> <vm>: what the VM's interfaces report, for a failed address.
diag() {
  echo "  $1/$2 interfaces: $(k -n "$1" get vmi "$2" -o jsonpath='{.status.interfaces}' 2>/dev/null)"
}

# preflight refuses to start when the cluster is not ready for this run or
# something it would use is taken. It changes nothing, so "all" runs it before
# it sets the trap that tears down: a refusal must never delete what it found.
preflight() {
  [ "$(k get nodes -l node-role.kubernetes.io/worker -o name | wc -l)" -ge 2 ] || { echo "need two worker nodes"; exit 2; }
  k get crd firewallpolicies.vpc.rovs.ibm.com >/dev/null 2>&1 || { echo "FirewallPolicy CRD missing: deploy the firewall build"; exit 2; }
  for n in $NAMESPACES; do
    if k get ns "$n" >/dev/null 2>&1; then echo "namespace $n already exists: run down first"; exit 2; fi
  done
  local held; held=$(slot_holders) || { echo "could not list firewall policies"; exit 2; }
  [ -z "$held" ] || { echo "a policy slot is already used by another policy, so this run would put policies in conflict:"; echo "$held"; exit 2; }
}

up() {
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  ns $POD_NS | k apply -f - >/dev/null
  # The label that makes the namespace use its primary network must be there at create.
  ns $UDN_NS | awk '{print} /^metadata:/ {print "  labels: {k8s.ovn.org/primary-user-defined-network: \"\"}"}' | k apply -f - >/dev/null
  udn_yaml | k apply -f - >/dev/null
  wait_for 300 udn_ready || { echo "UDN $UDN never became ready: $(k -n $UDN_NS get userdefinednetwork $UDN -o jsonpath='{.status.conditions}')"; exit 1; }
  { groups $POD_NS; echo ---; groups $UDN_NS; } | k apply -f - >/dev/null

  # srv first: web and other need its address in their probe list.
  local n g srv
  for n in $NAMESPACES; do
    pvm srv $n db "${nodes[0]}" "" | k apply -f - >/dev/null
  done
  for n in $NAMESPACES; do
    g=$(g_of $n)
    wait_for 1500 has_member $g-db srv "$(net_of $n)" || { echo "srv in $n never got an address on $(net_of $n)"; diag $n srv; exit 1; }
    srv=$(member_ip $g-db srv "$(net_of $n)")
    pvm web $n web "${nodes[0]}" "http://$srv:8080/ http://$srv:8081/" | k apply -f - >/dev/null
    pvm other $n other "${nodes[1]}" "http://$srv:8080/" | k apply -f - >/dev/null
    echo "$n: srv=$srv on ${nodes[0]} (network $(net_of $n)); web on ${nodes[0]}, other on ${nodes[1]}"
  done
}

srv_ip() { member_ip "$(g_of "$1")-db" srv "$(net_of "$1")"; }
all_ns() { local n; for n in $NAMESPACES; do "$@" "$n"; done; }

run_checks() {
  k -n $POD_NS get vm srv >/dev/null 2>&1 || { echo "run up first"; exit 2; }
  local n g srv v t0
  for n in $NAMESPACES; do
    for v in srv web other; do
      wait_for 1500 vmi_ready $n $v || { echo "$n/$v is not running"; diag $n $v; exit 1; }
    done
  done

  echo "== Members (each VM listed with an address on its primary network)"
  for n in $NAMESPACES; do
    g=$(g_of $n); srv=$(srv_ip $n)
    check "$n: srv is a member of the db group on $(net_of $n)"  has_member $g-db srv "$(net_of $n)"
    check "$n: web is a member of the web group on $(net_of $n)" has_member $g-web web "$(net_of $n)"
    [ -n "$srv" ] || { echo "no address for srv in $n"; diag $n srv; exit 1; }
  done
  # On a primary UDN the operator trusts an address only from the VM's IPAMClaim.
  echo "  IPAMClaims in $UDN_NS (the address source on the UDN):"
  k -n $UDN_NS get ipamclaims -o jsonpath='{range .items[*]}    {.metadata.name} {.status.ips}{"\n"}{end}' 2>&1
  check "$UDN_NS: srv has an IPAMClaim" has_claim $UDN_NS srv

  echo "== Baseline: no policy, everyone reaches srv"
  for n in $NAMESPACES; do
    srv=$(srv_ip $n)
    for v in web other; do wait_for 1500 has_probe $n $v "http http://$srv:8080/ " || { echo "$n/$v never reported"; diag $n $v; exit 1; }; done
    check "$n: web -> srv:8080 open"   has_probe $n web "http http://$srv:8080/ 200"
    check "$n: web -> srv:8081 open"   has_probe $n web "http http://$srv:8081/ 200"
    check "$n: other -> srv:8080 open" has_probe $n other "http http://$srv:8080/ 200"
  done

  echo "== Policies: web may reach srv:8080 only, default deny on srv"
  for n in $NAMESPACES; do allow_policies $n | k apply -f - >/dev/null; done
  t0=$(now_utc)
  for n in $NAMESPACES; do
    wait_for 300 has_np $n
    check "$n: a NetworkPolicy with the firewall label exists" has_np $n
    check "$n: web-8080 is Enforced in OVN" state_is $(g_of $n)-allow web-8080 OVN Enforced
    check "$n: VPC SG layer is NotEnforceable" state_is $(g_of $n)-allow web-8080 "VPC SG" "NotEnforceable .*no VPC interface"
    echo "  $n VPC SG state: $(rule_state $(g_of $n)-allow web-8080 "VPC SG")"
  done
  for n in $NAMESPACES; do
    srv=$(srv_ip $n)
    for v in web other; do wait_for 400 has_probe $n $v "http http://$srv:8080/ " "$t0"; done
    check "$n: web -> srv:8080 allowed"        has_probe $n web "http http://$srv:8080/ 200" "$t0"
    check "$n: web -> srv:8081 blocked"        has_probe $n web "http http://$srv:8081/ 000" "$t0"
    check "$n: other -> srv:8080 blocked"      has_probe $n other "http http://$srv:8080/ 000" "$t0"
  done

  echo "== No rewrite churn: resourceVersion unchanged after 70 seconds"
  local rv_pod rv_udn
  rv_pod=$(np_rv $POD_NS); rv_udn=$(np_rv $UDN_NS)
  sleep 70
  check "$POD_NS: NetworkPolicy resourceVersion unchanged" same_rv "$rv_pod" "$(np_rv $POD_NS)"
  check "$UDN_NS: NetworkPolicy resourceVersion unchanged" same_rv "$rv_udn" "$(np_rv $UDN_NS)"

  echo "== Order: a deny above the allow wins"
  for n in $NAMESPACES; do deny_policy $n | k apply -f - >/dev/null; done
  t0=$(now_utc)
  for n in $NAMESPACES; do
    srv=$(srv_ip $n)
    wait_for 400 has_probe $n web "http http://$srv:8080/ " "$t0"
    check "$n: web -> srv:8080 blocked by the deny" has_probe $n web "http http://$srv:8080/ 000" "$t0"
  done

  echo "== Removing the policies removes the NetworkPolicy"
  for n in $NAMESPACES; do
    g=$(g_of $n)
    k delete fwp $g-deny $g-allow $g-default --ignore-not-found --wait=true >/dev/null
  done
  for n in $NAMESPACES; do
    wait_for 300 no_np $n
    check "$n: no firewall NetworkPolicy is left" no_np $n
  done
  t0=$(now_utc)
  for n in $NAMESPACES; do
    srv=$(srv_ip $n)
    wait_for 400 has_probe $n other "http http://$srv:8080/ " "$t0"
    check "$n: other -> srv:8080 flows again" has_probe $n other "http http://$srv:8080/ 200" "$t0"
  done

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  local n g
  for n in $NAMESPACES; do
    g=$(g_of $n)
    k delete fwp $g-deny $g-allow $g-default --ignore-not-found --wait=true >/dev/null
    k delete wlg $g-web $g-db --ignore-not-found --wait=true >/dev/null
  done
  k delete ns $POD_NS $UDN_NS --ignore-not-found --wait=true --timeout=600s
}

case ${1:-all} in
  up) preflight; up ;;
  check) run_checks ;;
  down) down ;;
  all) preflight; trap down EXIT; up && run_checks; rc=$?; trap - EXIT; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
