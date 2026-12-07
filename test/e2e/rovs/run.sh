#!/bin/bash
# End-to-end data-path suite for a ROVS cluster (clusterMode: rovs).
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/run.sh [up|check|down|all]
#
# Creates every test object with the nrt-e2e prefix, checks each scenario from
# outside and from inside the guests, and tears everything down. Guests report
# through a cloud-init probe on the serial console, because virtctl ssh does not
# reach LocalNet-only VMs on ROVS. The PAR and floating IPs it creates are
# billable until "down" runs.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.1}        # four free /26 blocks: .0 .64 .128 .192
T12_CIDR=${T12_CIDR:-10.250.2.192/26}  # free /26 inside the VPC prefix for the T12 uplink
T12_VLAN=${T12_VLAN:-315}
ZONE=${ZONE:-eu-de-3}
CLUSTER=${CTX%%/*}
NS=(nrt-e2e-t1 nrt-e2e-t2 nrt-e2e-t7 nrt-e2e-t10 nrt-e2e-t12)
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/$CLUSTER}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -O "$WORK" ] || { echo "$WORK is not owned by you"; exit 2; }
STATE=$WORK/state
# State is data, not code: KEY=VALUE lines, keys and values checked before use.
if [ -f "$STATE" ]; then
  while IFS='=' read -r key value; do
    [[ $key =~ ^[A-Z0-9_]+$ && $value =~ ^[A-Za-z0-9._:/-]*$ ]] || { echo "bad state line: $key"; exit 2; }
    printf -v "$key" '%s' "$value"
  done < "$STATE"
fi
save() { echo "$1=${!1}" >> "$STATE"; }

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
ibmcloud target -r "${ZONE%-*}" -g "$(ibmcloud resource groups --output json | python3 -c "import json,sys;print([g['name'] for g in json.load(sys.stdin) if g['id']=='$RG_ID'][0])")" >/dev/null

DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
PGW_IP=$(ibmcloud is public-gateway "$PGW_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["floating_ip"]["address"])')

sg_create() { # <name> <rules: "dir proto port remote" ...>
  local id; id=$(ibmcloud is security-group-create "$1" "$VPC_ID" --resource-group-id "$RG_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])')
  shift
  local r; for r in "$@"; do
    set -- $r
    if [ "$3" = - ]; then ibmcloud is security-group-rule-add "$id" "$1" "$2" --remote "$4" >/dev/null
    else ibmcloud is security-group-rule-add "$id" "$1" "$2" --port-min "$3" --port-max "$3" --remote "$4" >/dev/null; fi
  done
  echo "$id"
}

# t12_block_free: no VPC subnet overlaps T12_CIDR and no network uses T12_VLAN.
t12_block_free() {
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$T12_CIDR');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))") || return 1
  [ -z "$clash" ] || { echo "$T12_CIDR overlaps existing subnet: $clash"; return 1; }
  ! k get clusteruserdefinednetworks.k8s.ovn.org -o json | grep -q "\"vpc.rovs.ibm.com/vlan-id\": \"$T12_VLAN\""
}

# t12_srv_unit: runcmd lines for the T12 helper VM. It installs dnsmasq and
# serves the corp.nrt-e2e.test zone (T12f) and DHCP for the relay segment (T12k).
t12_srv_unit() {
  cat <<'EOT'
                  - [sh, -c, 'for i in $(seq 1 30); do dnf install -y dnsmasq && break; sleep 20; done']
                  - [systemd-run, --unit=nrt-e2e-dns, -p, Restart=always, /usr/sbin/dnsmasq, -k, --interface=enp1s0, --bind-interfaces, --listen-address=10.82.0.10, --no-resolv, --address=/srv.corp.nrt-e2e.test/10.82.0.10, '--dhcp-range=10.83.0.100,10.83.0.150,255.255.255.0,10m', '--dhcp-option=3,10.83.0.1']
                  - [sh, -c, 'sleep 5; systemctl is-active -q nrt-e2e-dns && r=PASS || r=FAIL; echo "E2E $(date -u +%T) srv dnsmasq $r" > /dev/ttyS0']
EOT
}

up() {
  t12_block_free || { echo "T12: $T12_CIDR or VLAN $T12_VLAN is in use; set T12_CIDR and T12_VLAN"; exit 2; }
  : > "$STATE"
  [ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C nrt-e2e -f "$WORK/key"
  E2E_PUBKEY=$(cat "$WORK/key.pub")
  T7_SG=$(sg_create nrt-e2e-t7-uplink "inbound tcp 443 0.0.0.0/0" "inbound tcp 8443 0.0.0.0/0" "outbound icmp_tcp_udp - 0.0.0.0/0"); save T7_SG
  T9_SG=$(sg_create nrt-e2e-t9-vm "inbound tcp 443 0.0.0.0/0" "inbound icmp - $NET.0/26" "inbound tcp 8443 $NET.0/26" "outbound icmp_tcp_udp - 0.0.0.0/0"); save T9_SG
  T10D_SUBNET=$(ibmcloud is subnet-create nrt-e2e-t10d-manual "$VPC_ID" --zone "$ZONE" --ipv4-cidr-block "$NET.192/26" --resource-group-id "$RG_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])'); save T10D_SUBNET

  { for n in "${NS[@]}"; do ns "$n"; echo ---; done
    localnet_cudn nrt-e2e-t1-vlan310 nrt-e2e-t1 310 "$NET.0/26"; echo ---
    l2_cudn nrt-e2e-t10b-l2 nrt-e2e-t1; echo ---
    localnet_cudn nrt-e2e-t2-vlan311 nrt-e2e-t2 311 "$NET.64/26"; echo ---
    l2_cudn nrt-e2e-t2-l2 nrt-e2e-t2; echo ---
    localnet_cudn nrt-e2e-t7-vlan312 nrt-e2e-t7 312 "$NET.128/26"; echo ---
    l2_cudn nrt-e2e-t7-l2 nrt-e2e-t7; echo ---
    l2_cudn nrt-e2e-t10-red nrt-e2e-t10; echo ---
    l2_cudn nrt-e2e-t10-blue nrt-e2e-t10; echo ---
    localnet_cudn "nrt-e2e-t12-vlan$T12_VLAN" nrt-e2e-t12 "$T12_VLAN" "$T12_CIDR"; echo ---
    l2_cudn nrt-e2e-t12-a nrt-e2e-t12; echo ---
    l2_cudn nrt-e2e-t12-b nrt-e2e-t12; echo ---
    l2_cudn nrt-e2e-t12-c nrt-e2e-t12; echo ---
    cat <<EOF
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: nrt-e2e-t10d-adopt
  annotations:
    vpc.rovs.ibm.com/existing-subnet-id: "$T10D_SUBNET"
    vpc.rovs.ibm.com/vlan-id: "313"
spec:
  namespaceSelector:
    matchExpressions:
      - {key: kubernetes.io/metadata.name, operator: In, values: ["nrt-e2e-t1"]}
  network:
    topology: Localnet
    localnet: {role: Secondary, physicalNetworkName: vpc-vlans, ipam: {mode: Disabled}, vlan: {mode: Access, access: {id: 313}}}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: nrt-e2e-t2-gw, namespace: nrt-e2e-t2}
spec:
  uplink: {network: nrt-e2e-t2-vlan311, namespace: nrt-e2e-t2, floatingIP: {enabled: true}}
  networks: [{name: nrt-e2e-t2-l2, kind: ClusterUserDefinedNetwork, address: 10.99.0.1/24}]
  nat: {snat: [{source: 10.99.0.0/24, priority: 100}]}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: nrt-e2e-t7-gw, namespace: nrt-e2e-t7}
spec:
  uplink:
    network: nrt-e2e-t7-vlan312
    namespace: nrt-e2e-t7
    securityGroupIDs: ["$T7_SG"]
    publicAddressRange: {enabled: true, prefixLength: 29}
  networks: [{name: nrt-e2e-t7-l2, kind: ClusterUserDefinedNetwork, address: 10.98.0.1/24}]
  nat:
    snat: [{source: 10.98.0.0/24, priority: 100}]
    dnat:
      - {externalPort: 443, internalAddress: 10.98.0.10, internalPort: 443, protocol: tcp, priority: 100}
      - {externalPort: 8080, internalAddress: 10.98.0.10, internalPort: 8080, protocol: tcp, priority: 100}
      - {externalPort: 8443, internalAddress: 10.98.0.10, internalPort: 8443, protocol: tcp, priority: 100}
  firewall:
    enabled: true
    rules:
      - {name: allow-https-in, action: allow, direction: ingress, protocol: tcp, port: 443}
      - {name: allow-8080-in, action: allow, direction: ingress, protocol: tcp, port: 8080}
      - {name: deny-8443-in, action: deny, direction: ingress, protocol: tcp, port: 8443}
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: nrt-e2e-t10-router, namespace: nrt-e2e-t10}
spec:
  dhcp: {enabled: true, leaseTime: 1h, dns: {nameservers: ["161.26.0.7", "161.26.0.8"]}, leasePersistence: {enabled: true, storageSize: 1Gi}}
  networks:
    - {name: nrt-e2e-t10-red, kind: ClusterUserDefinedNetwork, address: 10.71.0.1/24, dhcp: {range: {start: "10.71.0.100", end: "10.71.0.200"}}}
    - {name: nrt-e2e-t10-blue, kind: ClusterUserDefinedNetwork, address: 10.72.0.1/24}
---
# T12: a serves DHCP and DNS (net2), b holds the zone and relay server (net3),
# c relays DHCP to it (net4). The short lease keeps renewals and the drain short.
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata: {name: nrt-e2e-t12-gw, namespace: nrt-e2e-t12}
spec:
  uplink: {network: nrt-e2e-t12-vlan$T12_VLAN, namespace: nrt-e2e-t12, floatingIP: {enabled: true}}
  dhcp: {enabled: true, leaseTime: 4m, autoReservations: true, leasePersistence: {enabled: true, storageSize: 1Gi}}
  dns:
    enabled: true
    domain: t12.nrt-e2e.test
    zones: [{name: corp.nrt-e2e.test, servers: ["10.82.0.10"]}]
  networks:
    - {name: nrt-e2e-t12-a, kind: ClusterUserDefinedNetwork, address: 10.81.0.1/24, dhcp: {range: {start: "10.81.0.100", end: "10.81.0.200"}}}
    - {name: nrt-e2e-t12-b, kind: ClusterUserDefinedNetwork, address: 10.82.0.1/24, dhcp: {enabled: false}, dns: {enabled: false}}
    - {name: nrt-e2e-t12-c, kind: ClusterUserDefinedNetwork, address: 10.83.0.1/24, dhcp: {mode: Relay, relay: {servers: ["10.82.0.10"]}}, dns: {enabled: false}}
  nat: {snat: [{source: 10.81.0.0/24, priority: 100}, {source: 10.82.0.0/24, priority: 101}]}
EOF
  } | k apply -f - >/dev/null

  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork nrt-e2e-t1-vlan310 -o jsonpath='{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-status}' | grep -qx available"
  vm nrt-e2e-t9-vm nrt-e2e-t1 "    - {name: vpcnet, cudnRef: nrt-e2e-t1-vlan310, floatingIP: true, securityGroups: [\"$T9_SG\"]}" "1.1.1.1" "http://127.0.0.1:443/" "$(serve_ports 443 8443)" | k apply -f - >/dev/null
  wait_for 900 sh -c "oc --context '$CTX' -n nrt-e2e-t1 get vvm nrt-e2e-t9-vm -o jsonpath='{.status.networks[0].fipAddress}' | grep -q ."
  T9_IP=$(k -n nrt-e2e-t1 get vvm nrt-e2e-t9-vm -o jsonpath='{.status.networks[0].ip}'); save T9_IP
  T9_FIP=$(k -n nrt-e2e-t1 get vvm nrt-e2e-t9-vm -o jsonpath='{.status.networks[0].fipAddress}'); save T9_FIP

  { vm nrt-e2e-t1-vm nrt-e2e-t1 "    - {name: vpcnet, cudnRef: nrt-e2e-t1-vlan310}" "1.1.1.1 $T9_IP" "http://$T9_IP:443/ http://$T9_IP:8443/"; echo ---
    vm nrt-e2e-t10b-vm nrt-e2e-t1 "    - {name: vpcnet, cudnRef: nrt-e2e-t1-vlan310}
    - {name: l2net, cudnRef: nrt-e2e-t10b-l2, ipConfig: {mode: static, address: \"10.76.0.20\", prefixLength: 24}}" "1.1.1.1" ""; echo ---
    vm nrt-e2e-t10d-vm nrt-e2e-t1 "    - {name: vpcnet, cudnRef: nrt-e2e-t10d-adopt}" "" ""; echo ---
    vm nrt-e2e-t2-vma nrt-e2e-t2 "    - {name: l2net, cudnRef: nrt-e2e-t2-l2, ipConfig: {mode: static, address: \"10.99.0.10\", prefixLength: 24, gateway: \"10.99.0.1\"}}" "1.1.1.1 10.99.0.1 10.99.0.11" ""; echo ---
    vm nrt-e2e-t2-vmb nrt-e2e-t2 "    - {name: l2net, cudnRef: nrt-e2e-t2-l2, ipConfig: {mode: static, address: \"10.99.0.11\", prefixLength: 24, gateway: \"10.99.0.1\"}}" "1.1.1.1 10.99.0.1 10.99.0.10" ""; echo ---
    vm nrt-e2e-t7-vm nrt-e2e-t7 "    - {name: l2net, cudnRef: nrt-e2e-t7-l2, ipConfig: {mode: static, address: \"10.98.0.10\", prefixLength: 24, gateway: \"10.98.0.1\"}}" "1.1.1.1" "" "$(serve_ports 443 8080 8443)"; echo ---
    vm nrt-e2e-t10-red nrt-e2e-t10 "    - {name: l2net, cudnRef: nrt-e2e-t10-red}" "10.71.0.1 10.72.0.10" ""; echo ---
    vm nrt-e2e-t10-blue nrt-e2e-t10 "    - {name: l2net, cudnRef: nrt-e2e-t10-blue, ipConfig: {mode: static, address: \"10.72.0.10\", prefixLength: 24, gateway: \"10.72.0.1\"}}" "10.72.0.1" ""; echo ---
    vm nrt-e2e-t12-dhcp nrt-e2e-t12 "    - {name: l2net, cudnRef: nrt-e2e-t12-a}" "10.81.0.1 srv.corp.nrt-e2e.test nrt-e2e-t12-late.t12.nrt-e2e.test" ""; echo ---
    vm nrt-e2e-t12-srv nrt-e2e-t12 "    - {name: l2net, cudnRef: nrt-e2e-t12-b, ipConfig: {mode: static, address: \"10.82.0.10\", prefixLength: 24, gateway: \"10.82.0.1\"}}" "1.1.1.1" "" "$(t12_srv_unit)"; echo ---
    vm nrt-e2e-t12-relay nrt-e2e-t12 "    - {name: l2net, cudnRef: nrt-e2e-t12-c}" "10.83.0.1" ""
  } | k apply -f - >/dev/null
  echo "up: done (state in $STATE)"
}

gw_ready() { [ "$(k -n "$1" get vng "$2" -o jsonpath='{.status.phase}')" = Ready ]; }
curl_code() { curl -s -o /dev/null -w '%{http_code}' --max-time "${2:-10}" "$1"; }
attach_rows() { ibmcloud ks vni ls -c "$CLUSTER_ID" | grep -c " $1 "; }

# T12 helpers. Segment a is net2 on the router (the uplink is net1).
T12NS=nrt-e2e-t12
T12POD=vng-nrt-e2e-t12-gw
t12x() { k -n "$T12NS" exec "$T12POD" -c gateway -- "$@"; }
t12_pod_uid() { k -n "$T12NS" get pod "$T12POD" -o jsonpath='{.metadata.uid}'; }
t12_restarts() { k -n "$T12NS" get pod "$T12POD" -o jsonpath='{.status.containerStatuses[?(@.name=="gateway")].restartCount}'; }
t12_ready() { [ "$(k -n "$T12NS" get pod "$T12POD" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = "$1" ]; }
t12_podready() { [ "$(k -n "$T12NS" get vng nrt-e2e-t12-gw -o jsonpath='{.status.podReady}')" = "$1" ]; }
t12_drain() { k -n "$T12NS" get vng nrt-e2e-t12-gw -o jsonpath='{.status.drainUntil}'; }
t12_draining() { [ -n "$(t12_drain)" ]; }
t12_not_draining() { [ -z "$(t12_drain)" ]; }
t12_mac() { k -n "$T12NS" get vvm "$1" -o jsonpath='{.status.networks[0].mac}'; }
# t12_bound <mac> <ip>: the binding is in the hosts file the running dnsmasq reads.
t12_bound() { t12x cat /run/gw/net2/hosts.d/hosts | grep -iq -- "^$1,.*$2"; }
# t12_conf_has <iface> <ERE>: the config the running dnsmasq uses has a matching line.
t12_conf_has() { t12x cat "/run/gw/$1/dnsmasq.conf" | grep -Eq -- "$2"; }
t12_opt6_upstream() { t12x cat /run/gw/net2/dnsmasq.conf | grep '^dhcp-option=6,' | grep -vq '10\.81\.0\.1'; }
t12_relay_only() { t12_conf_has net4 '^dhcp-relay=10\.83\.0\.1,10\.82\.0\.10' && ! t12_conf_has net4 '^dhcp-range='; }
t12_lease_exp() { t12x cat /var/lib/dnsmasq/dnsmasq-net2.leases | awk -v m="$1" 'tolower($2) == tolower(m) {print $1}' | head -1; }
t12_lease_newer() { local e; e=$(t12_lease_exp "$1"); [ -n "$e" ] && [ "$e" -gt "$2" ]; }
t12_lease_pairs() { t12x cat /var/lib/dnsmasq/dnsmasq-net2.leases | awk '{print tolower($2), $3}' | sort; }
same_nonempty() { [ -n "$1" ] && [ "$1" = "$2" ]; }
t12_sockets() { { t12x ss -H -lun; t12x ss -H -ltn; } | awk '{print $4}'; }
t12_dns_bound() { t12_sockets | grep -Eq '^10\.81\.0\.1(%[a-z0-9]+)?:53$'; }
t12_dns_unbound() { local s; s=$(t12_sockets) || return 1; printf '%s\n' "$s" | grep -Eq ':67$' && ! printf '%s\n' "$s" | grep -Eq '^10\.81\.0\.1(%[a-z0-9]+)?:53$'; }
# t12_no_dns_on <uplink ip>: 53 is bound on the segment address and on nothing the uplink reaches.
t12_no_dns_on() {
  local s
  [ -n "$1" ] || return 1
  s=$(t12_sockets) || return 1
  printf '%s\n' "$s" | grep -Eq '^10\.81\.0\.1(%[a-z0-9]+)?:53$' || return 1
  ! printf '%s\n' "$s" | grep -Eq "^(${1//./\\.}|0\\.0\\.0\\.0|\\*|\\[::\\])(%[a-z0-9]+)?:53\$|%net1:53\$"
}
t12_status_restarts() { [ "$(k -n "$T12NS" get vng nrt-e2e-t12-gw -o jsonpath='{.status.networks[?(@.name=="nrt-e2e-t12-a")].dnsmasq.restarts}')" -ge 1 ] 2>/dev/null; }
# T12_KILL runs in the router: kill segment a's dnsmasq and print the milliseconds
# until a new one runs and holds UDP 67 again.
# shellcheck disable=SC2016  # expands inside the router, not here
T12_KILL='d=/run/gw/net2; old=$(cat $d/dnsmasq.child); t0=$(date +%s%N); kill "$old" || exit 1
while :; do
  new=$(cat $d/dnsmasq.child 2>/dev/null)
  if [ "$new" != "$old" ] && kill -0 "$new" 2>/dev/null && ss -H -lun | grep -Eq "(%net2|10\.81\.0\.1):67( |$)"; then
    echo $(( ($(date +%s%N) - t0) / 1000000 )); exit 0
  fi
  [ $(( $(date +%s%N) - t0 )) -lt 10000000000 ] || { echo 99999; exit 1; }
  sleep 0.1
done'
secs_until() { python3 -c 'import datetime as d,sys;t=d.datetime.fromisoformat(sys.argv[1].replace("Z","+00:00"));print(max(0,int((t-d.datetime.now(d.timezone.utc)).total_seconds())))' "$1"; }

check_all() {
  for g in nrt-e2e-t2/nrt-e2e-t2-gw nrt-e2e-t7/nrt-e2e-t7-gw nrt-e2e-t10/nrt-e2e-t10-router nrt-e2e-t12/nrt-e2e-t12-gw; do wait_for 900 gw_ready "${g%/*}" "${g#*/}"; done
  for v in nrt-e2e-t1/nrt-e2e-t1-vm nrt-e2e-t1/nrt-e2e-t10b-vm nrt-e2e-t1/nrt-e2e-t10d-vm nrt-e2e-t2/nrt-e2e-t2-vma nrt-e2e-t2/nrt-e2e-t2-vmb nrt-e2e-t7/nrt-e2e-t7-vm nrt-e2e-t10/nrt-e2e-t10-red nrt-e2e-t10/nrt-e2e-t10-blue nrt-e2e-t12/nrt-e2e-t12-dhcp nrt-e2e-t12/nrt-e2e-t12-srv nrt-e2e-t12/nrt-e2e-t12-relay; do
    wait_for 900 has_probe "${v%/*}" "${v#*/}" ' resolve '
  done
  T2_FIP=$(k -n nrt-e2e-t2 get vng nrt-e2e-t2-gw -o jsonpath='{.status.floatingIP}')
  PAR=$(k -n nrt-e2e-t7 get vng nrt-e2e-t7-gw -o jsonpath='{.status.publicAddressRangeCIDR}'); PAR=${PAR%/*}

  echo "== T1 LocalNet VM"
  check "T1 internet"           has_probe nrt-e2e-t1 nrt-e2e-t1-vm 'ping 1.1.1.1 PASS'
  check "T1 egress via PGW"     has_probe nrt-e2e-t1 nrt-e2e-t1-vm "ip=$PGW_IP"
  check "T1 DNS"                has_probe nrt-e2e-t1 nrt-e2e-t1-vm 'resolve PASS'

  echo "== T2 L2 behind gateway"
  for v in vma vmb; do
    check "T2 $v internet"        has_probe nrt-e2e-t2 nrt-e2e-t2-$v 'ping 1.1.1.1 PASS'
    check "T2 $v gateway"         has_probe nrt-e2e-t2 nrt-e2e-t2-$v 'ping 10.99.0.1 PASS'
    check "T2 $v egress via FIP"  has_probe nrt-e2e-t2 nrt-e2e-t2-$v "ip=$T2_FIP"
  done
  check "T2 east-west"          has_probe nrt-e2e-t2 nrt-e2e-t2-vma 'ping 10.99.0.11 PASS'

  echo "== T7 PAR ingress, SG and firewall"
  check "T7 443 from internet"  sh -c "curl -s --max-time 20 http://$PAR:443/ | grep -q marker"
  check "T7 8080 blocked"       sh -c "[ \"\$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 http://$PAR:8080/)\" = 000 ]"
  check "T7 8443 blocked"       sh -c "[ \"\$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 http://$PAR:8443/)\" = 000 ]"
  local fw; fw=$(k -n nrt-e2e-t7 exec vng-nrt-e2e-t7-gw -c gateway -- nft list ruleset)
  check "T7 8080 stopped by SG (0 at router)"   sh -c "echo '$fw' | grep 'dport 8080' | grep -q 'packets 0 '"
  check "T7 8443 stopped by firewall"           sh -c "echo '$fw' | grep 'dport 8443' | grep -v 'packets 0 ' | grep -q drop"
  check "T7 VM egress via PAR"  has_probe nrt-e2e-t7 nrt-e2e-t7-vm "ip=$PAR"

  echo "== T9 VM FIP, SG and MultiNetworkPolicy"
  check "T9 443 from internet"  sh -c "curl -s --max-time 20 http://$T9_FIP:443/ | grep -q marker"
  check "T9 8443 blocked by SG" sh -c "[ \"\$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 http://$T9_FIP:8443/)\" = 000 ]"
  check "T9 baseline on-segment 8443" has_probe nrt-e2e-t1 nrt-e2e-t1-vm "http http://$T9_IP:8443/ 200"
  k apply -f - >/dev/null <<EOF
apiVersion: k8s.cni.cncf.io/v1beta1
kind: MultiNetworkPolicy
metadata:
  name: nrt-e2e-only-443
  namespace: nrt-e2e-t1
  annotations: {k8s.v1.cni.cncf.io/policy-for: nrt-e2e-t1/nrt-e2e-t1-vlan310}
spec:
  podSelector: {matchLabels: {kubevirt.io/domain: nrt-e2e-t9-vm}}
  policyTypes: ["Ingress"]
  ingress: [{ports: [{protocol: TCP, port: 443}]}]
EOF
  local t0; t0=$(now_utc)
  wait_for 400 has_probe nrt-e2e-t1 nrt-e2e-t1-vm "http http://$T9_IP:8443/" "$t0"
  check "T9 MNP blocks ping"    has_probe nrt-e2e-t1 nrt-e2e-t1-vm "ping $T9_IP FAIL" "$t0"
  check "T9 MNP blocks 8443"    lacks_probe nrt-e2e-t1 nrt-e2e-t1-vm "http http://$T9_IP:8443/ 200" "$t0"
  check "T9 MNP keeps 443"      has_probe nrt-e2e-t1 nrt-e2e-t1-vm "http http://$T9_IP:443/ 200" "$t0"
  check "T9 FIP 443 under MNP"  sh -c "curl -s --max-time 20 http://$T9_FIP:443/ | grep -q marker"
  k -n nrt-e2e-t1 delete multi-networkpolicy nrt-e2e-only-443 >/dev/null
  t0=$(now_utc); wait_for 400 has_probe nrt-e2e-t1 nrt-e2e-t1-vm "http http://$T9_IP:8443/" "$t0"
  check "T9 restored after MNP" has_probe nrt-e2e-t1 nrt-e2e-t1-vm "http http://$T9_IP:8443/ 200" "$t0"

  echo "== T8 resilience"
  local cur target
  cur=$(k -n nrt-e2e-t2 get pod vng-nrt-e2e-t2-gw -o jsonpath='{.spec.nodeName}')
  target=$(k get nodes -o name | sed 's|node/||' | grep -v "$cur" | head -1)
  k -n nrt-e2e-t2 patch vng nrt-e2e-t2-gw --type=merge -p "{\"spec\":{\"pod\":{\"nodeSelector\":{\"kubernetes.io/hostname\":\"$target\"}}}}" >/dev/null
  check "T8a gateway follows pod" wait_for 300 sh -c "[ \"\$(oc --context '$CTX' -n nrt-e2e-t2 get vng nrt-e2e-t2-gw -o jsonpath='{.status.uplinkWorkerID}/{.status.phase}')\" = '$target/Ready' ]"
  check "T8a one attachment"    sh -c "[ \"\$(ibmcloud ks vni ls -c $CLUSTER_ID | grep -c ' 311 ')\" = 1 ]"
  t0=$(now_utc); wait_for 400 has_probe nrt-e2e-t2 nrt-e2e-t2-vma ' egress ' "$t0"
  check "T8a egress after move" has_probe nrt-e2e-t2 nrt-e2e-t2-vma "ip=$T2_FIP" "$t0"
  k -n nrt-e2e-t2 patch vng nrt-e2e-t2-gw --type=json -p '[{"op":"remove","path":"/spec/pod/nodeSelector"}]' >/dev/null
  local from ok=0 i
  from=$(k -n nrt-e2e-t1 get vmi nrt-e2e-t9-vm -o jsonpath='{.status.nodeName}')
  ( for i in $(seq 1 240); do curl -s -o /dev/null -w '%{http_code}\n' --max-time 1 "http://$T9_FIP:443/"; sleep 0.5; done ) > "$WORK/t8b.log" &
  sleep 10; k -n nrt-e2e-t1 create -f - >/dev/null <<EOF
apiVersion: kubevirt.io/v1
kind: VirtualMachineInstanceMigration
metadata: {generateName: nrt-e2e-mig-, namespace: nrt-e2e-t1}
spec: {vmiName: nrt-e2e-t9-vm}
EOF
  wait; ok=$(grep -c '^200$' "$WORK/t8b.log")
  check "T8b VM moved"          sh -c "[ \"\$(oc --context '$CTX' -n nrt-e2e-t1 get vmi nrt-e2e-t9-vm -o jsonpath='{.status.nodeName}')\" != '$from' ]"
  check "T8b ≥95% served during migration ($ok/240)" [ "$ok" -ge 228 ]

  echo "== T10 topology variants"
  check "T10a red→blue routed"  has_probe nrt-e2e-t10 nrt-e2e-t10-red 'ping 10.72.0.10 PASS'
  check "T10a no uplink VNI"    sh -c "[ -z \"\$(oc --context '$CTX' -n nrt-e2e-t10 get vng nrt-e2e-t10-router -o jsonpath='{.status.uplinkVNIID}')\" ]"
  check "T10e DHCP address"     has_probe nrt-e2e-t10 nrt-e2e-t10-red 'addr enp1s0 UP 10.71.0.1[0-9][0-9]/24'
  check "T10e DHCP route"       has_probe nrt-e2e-t10 nrt-e2e-t10-red 'via 10.71.0.1 dev enp1s0 proto dhcp'
  local before after
  before=$(k -n nrt-e2e-t10 exec vng-nrt-e2e-t10-router -c gateway -- cat /var/lib/dnsmasq/dnsmasq-net1.leases 2>/dev/null)
  k -n nrt-e2e-t10 delete pod vng-nrt-e2e-t10-router --wait=true >/dev/null
  wait_for 300 sh -c "[ \"\$(oc --context '$CTX' -n nrt-e2e-t10 get pod vng-nrt-e2e-t10-router -o jsonpath='{.status.containerStatuses[0].ready}')\" = true ]"
  after=$(k -n nrt-e2e-t10 exec vng-nrt-e2e-t10-router -c gateway -- cat /var/lib/dnsmasq/dnsmasq-net1.leases 2>/dev/null)
  check "T10e lease survives restart" sh -c "[ -n '$before' ] && [ '$before' = '$after' ]"
  check "T10b one default route" one_default_route nrt-e2e-t1 nrt-e2e-t10b-vm
  check "T10b L2 static address" sh -c "oc --context '$CTX' -n nrt-e2e-t1 get vmi nrt-e2e-t10b-vm -o jsonpath='{.status.interfaces[*].ipAddresses}' | grep -q 10.76.0.20"
  check "T10d subnet adopted"   sh -c "oc --context '$CTX' get clusteruserdefinednetwork nrt-e2e-t10d-adopt -o jsonpath='{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-adopted}' | grep -qx true"
  check "T10d VM on adopted subnet" has_probe nrt-e2e-t1 nrt-e2e-t10d-vm "via $NET.193 "

  echo "== T12 DNS and DHCP"
  # The zone server installs dnsmasq at boot; wait for it, then for a fresh probe.
  wait_for 900 has_probe $T12NS nrt-e2e-t12-srv ' srv dnsmasq '
  check "T12f zone server running" has_probe $T12NS nrt-e2e-t12-srv 'srv dnsmasq PASS'
  t0=$(now_utc); wait_for 400 has_probe $T12NS nrt-e2e-t12-dhcp ' resolve ' "$t0"
  check "T12f DHCP address"             has_probe $T12NS nrt-e2e-t12-dhcp 'addr enp1s0 UP 10.81.0.[12][0-9][0-9]/24'
  check "T12f guest DNS is the router"  has_probe $T12NS nrt-e2e-t12-dhcp ' dns .*10\.81\.0\.1' "$t0"
  check "T12f zone name via zone server" has_probe $T12NS nrt-e2e-t12-dhcp 'ping srv.corp.nrt-e2e.test PASS' "$t0"
  check "T12f public name via upstream" has_probe $T12NS nrt-e2e-t12-dhcp 'resolve PASS' "$t0"
  local upip; upip=$(k -n $T12NS get vng nrt-e2e-t12-gw -o jsonpath='{.status.uplinkIP}')
  check "T12f no DNS listener on the uplink ($upip)" t12_no_dns_on "$upip"

  E2E_PUBKEY=$(cat "$WORK/key.pub")
  local uid0 rc0 late_mac
  uid0=$(t12_pod_uid); rc0=$(t12_restarts)
  t0=$(now_utc)
  vm nrt-e2e-t12-late $T12NS "    - {name: l2net, cudnRef: nrt-e2e-t12-a, ipConfig: {mode: static, address: \"10.81.0.50\", prefixLength: 24, gateway: \"10.81.0.1\"}}" "10.81.0.1" "" | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' -n $T12NS get vvm nrt-e2e-t12-late -o jsonpath='{.status.networks[0].mac}' | grep -q ."
  late_mac=$(t12_mac nrt-e2e-t12-late)
  check "T12g binding reaches dnsmasq"  wait_for 300 t12_bound "$late_mac" 10.81.0.50
  check "T12g router pod not recreated" same_nonempty "$uid0" "$(t12_pod_uid)"
  check "T12g router not restarted"     [ "$(t12_restarts)" = "$rc0" ]
  wait_for 900 has_probe $T12NS nrt-e2e-t12-late ' resolve ' "$t0"
  t0=$(now_utc); wait_for 400 has_probe $T12NS nrt-e2e-t12-dhcp ' resolve ' "$t0"
  check "T12g VM name answers"          has_probe $T12NS nrt-e2e-t12-dhcp 'ping nrt-e2e-t12-late.t12.nrt-e2e.test PASS' "$t0"

  local dhcp_mac exp0 ms sup
  dhcp_mac=$(t12_mac nrt-e2e-t12-dhcp)
  exp0=$(t12_lease_exp "$dhcp_mac")
  ms=$(t12x bash -c "$T12_KILL")
  check "T12h dnsmasq back in under 5 s (${ms:-none} ms)" [ "${ms:-99999}" -lt 5000 ]
  check "T12h DHCP renew after restart" wait_for 300 t12_lease_newer "$dhcp_mac" "${exp0:-0}"
  check "T12h restart counted in status" wait_for 180 t12_status_restarts
  # Hold the supervisor so dnsmasq stays down long enough for the 5 s readiness probe.
  sup=$(t12x cat /run/gw/net2/supervisor.pid)
  t12x sh -c "kill -STOP $sup && kill \$(cat /run/gw/net2/dnsmasq.child)" >/dev/null
  check "T12h readiness drops"          wait_for 90 t12_ready False
  check "T12h gateway says not ready"   wait_for 120 t12_podready false
  t12x sh -c "kill -CONT $sup"
  check "T12h readiness recovers"       wait_for 120 t12_ready True
  check "T12h gateway Ready again"      wait_for 180 t12_podready true

  local before after ip
  before=$(t12_lease_pairs)
  ip=$(printf '%s\n' "$before" | awk -v m="$(printf '%s' "$dhcp_mac" | tr 'A-F' 'a-f')" '$1 == m {print $2}')
  k -n $T12NS delete pod $T12POD --wait=true >/dev/null
  wait_for 300 t12_ready True
  after=$(t12_lease_pairs)
  check "T12i lease survives restart"   same_nonempty "$before" "$after"
  t0=$(now_utc); wait_for 400 has_probe $T12NS nrt-e2e-t12-dhcp ' addr ' "$t0"
  check "T12i guest keeps its address ($ip)" has_probe $T12NS nrt-e2e-t12-dhcp "addr enp1s0 UP ${ip:-none}/24" "$t0"

  local tj secs
  tj=$(now_utc)
  k -n $T12NS patch vng nrt-e2e-t12-gw --type=merge -p '{"spec":{"dns":{"enabled":false}}}' >/dev/null
  check "T12j drain starts"             wait_for 120 t12_draining
  check "T12j option 6 back to upstreams" wait_for 180 t12_opt6_upstream
  check "T12j forwarder serves during drain" t12_dns_bound
  secs=$(secs_until "$(t12_drain)")
  check "T12j drain ends"               wait_for $(( ${secs:-0} + 300 )) t12_not_draining
  check "T12j forwarder stopped"        wait_for 180 t12_dns_unbound
  t0=$(now_utc); wait_for 400 has_probe $T12NS nrt-e2e-t12-dhcp ' resolve ' "$t0"
  check "T12j guest moved to upstreams" lacks_probe $T12NS nrt-e2e-t12-dhcp ' dns .*10\.81\.0\.1' "$t0"
  check "T12j guest resolves after drain" has_probe $T12NS nrt-e2e-t12-dhcp 'resolve PASS' "$t0"
  check "T12j no failed lookup since DNS off" lacks_probe $T12NS nrt-e2e-t12-dhcp 'resolve FAIL' "$tj"

  check "T12k relay segment has no pool" t12_relay_only
  check "T12k relayed address"          has_probe $T12NS nrt-e2e-t12-relay 'addr enp1s0 UP 10.83.0.1[0-5][0-9]/24'
  check "T12k relayed route"            has_probe $T12NS nrt-e2e-t12-relay 'via 10.83.0.1 dev enp1s0 proto dhcp'
  check "T12k guest reaches router"     has_probe $T12NS nrt-e2e-t12-relay 'ping 10.83.0.1 PASS'

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" -eq 0 ]
}

down() {
  local n
  for n in "${NS[@]}"; do k -n "$n" delete vvm --all --wait=true --timeout=600s >/dev/null 2>&1; done
  for n in "${NS[@]}"; do k -n "$n" delete vng --all --wait=true --timeout=600s >/dev/null 2>&1; done
  k get clusteruserdefinednetwork -o name | grep '/nrt-e2e-' | xargs -r oc --context "$CTX" delete --wait=true --timeout=600s >/dev/null
  if [ -n "${T10D_SUBNET:-}" ]; then
    check "T10d subnet kept after CUDN delete" sh -c "ibmcloud is subnet $T10D_SUBNET --output json | grep -q '\"available\"'"
    ibmcloud is subnet-delete "$T10D_SUBNET" -f >/dev/null
  fi
  k delete ns "${NS[@]}" --wait=true --timeout=600s >/dev/null 2>&1
  for s in ${T7_SG:-} ${T9_SG:-}; do ibmcloud is security-group-delete "$s" -f >/dev/null; done
  local left
  left=$( { ibmcloud is subnets --vpc "$VPC_ID" --output json; ibmcloud is virtual-network-interfaces --output json; ibmcloud is floating-ips --output json; ibmcloud is public-address-ranges --output json; ibmcloud is vpc-routing-tables "$VPC_ID" --output json; } | python3 -c '
import json,sys
dec=json.JSONDecoder(); s=sys.stdin.read(); i=0; n=0
while i < len(s):
    s2=s[i:].lstrip()
    if not s2: break
    o,j=dec.raw_decode(s2); i=len(s)-len(s2)+j
    n+=sum(1 for x in o if x.get("name","").startswith(("rovs-","nrt-e2e")))
print(n)')
  check "teardown: no test resources left ($left)" [ "$left" = 0 ]
  echo "== down: $PASSED passed, $FAILED failed"
}

case ${1:-all} in
  up) up ;;
  check) check_all ;;
  down) down ;;
  all) up && check_all; rc=$?; down; exit $(( rc || FAILED > 0 )) ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
