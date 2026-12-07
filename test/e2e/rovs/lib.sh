# Helpers for run.sh. Sourced, not executed.

k() { oc --context "$CTX" "$@"; }

# wait_for <seconds> <command...>: retry the command every 10 s until it succeeds.
wait_for() {
  local limit=$1; shift
  local end=$((SECONDS + limit))
  # WAIT_FOR_ERR, when set, is a file that keeps the last stderr of the command, for check to print.
  until "$@" >/dev/null 2>"${WAIT_FOR_ERR:-/dev/null}"; do
    [ $SECONDS -ge $end ] && return 1
    sleep 10
  done
}

PASSED=0
FAILED=0
SKIPPED=0
# check <name> <command...>: record PASS or FAIL for one assertion.
check() {
  local name=$1; shift
  [ -z "${WAIT_FOR_ERR:-}" ] || : > "$WAIT_FOR_ERR"
  if "$@" >/dev/null 2>&1; then
    echo "PASS  $name"; PASSED=$((PASSED + 1))
  else
    echo "FAIL  $name"; FAILED=$((FAILED + 1))
    # wait_for inside the command ran with its stderr in this file: show why it failed.
    [ -z "${WAIT_FOR_ERR:-}" ] || [ ! -s "$WAIT_FOR_ERR" ] || echo "      last error: $(tail -1 "$WAIT_FOR_ERR")"
  fi
}

# check_not <name> <command...>: PASS when the command fails. check runs "$@", so a
# bare "!" cannot be passed to it.
check_not() {
  local name=$1; shift
  check "$name" _negate "$@"
}
_negate() { ! "$@"; }

# skip <name> <reason>: record a case that cannot run here; it is neither PASS nor FAIL.
skip() {
  echo "SKIP  $1 ($2)"; SKIPPED=$((SKIPPED + 1))
}

# addr_reserved_in_vpc <vpc id> <address>: some VNI in a subnet of that VPC holds the
# address as its primary IP. A VNI has no vpc field, so the VPC comes from its subnet.
addr_reserved_in_vpc() {
  local subnets vnis
  subnets=$(ibmcloud is subnets --vpc "$1" --output json 2>/dev/null) || return 1
  vnis=$(ibmcloud is virtual-network-interfaces --output json 2>/dev/null) || return 1
  jq -en --arg a "$2" --argjson s "$subnets" --argjson v "$vnis" \
    '[$s[].id] as $ids | [$v[] | select(.subnet.id as $i | $ids | index($i)) | .primary_ip.address] | index($a) != null' >/dev/null
}

# probe_log <ns> <vm>: the guest's E2E lines from the serial console.
probe_log() {
  local pod
  pod=$(k -n "$1" get pod -l "kubevirt.io/domain=$2" -o name 2>/dev/null | tail -1)
  [ -n "$pod" ] && k -n "$1" logs "$pod" -c guest-console-log 2>/dev/null | grep -a '^E2E'
}

# probe_since <ns> <vm> <HH:MM:SS>: E2E lines written after a time stamp.
probe_since() { probe_log "$1" "$2" | awk -v t="$3" '$2 > t'; }

# has_probe <ns> <vm> <pattern> [since]: a probe line matches. Wait for one
# with: wait_for 900 has_probe <ns> <vm> <pattern>
has_probe() { probe_since "$1" "$2" "${4:-00:00:00}" | grep -q -- "$3"; }
lacks_probe() { ! has_probe "$@"; }

# one_default_route <ns> <vm>: the latest route line names exactly one default.
one_default_route() {
  [ "$(probe_log "$1" "$2" | grep ' route ' | tail -1 | grep -o default | wc -l | tr -d ' ')" = 1 ]
}

now_utc() { date -u +%H:%M:%S; }

# vm <name> <ns> <networks-yaml> <ping-targets> <http-targets> [extra runcmd lines] [probe: yes|no] [udp host:port targets]
# Prints a VPCVirtualMachine whose guest runs the E2E probe every 2 minutes. With probe=no the
# guest has no probe (ha.sh's client reports through its own loops and needs the cloud-init room).
# KubeVirt refuses a VM whose inline cloud-init user data is over 2048 bytes;
# the VPCVirtualMachine then fails with no KubeVirt VM but still gets an IP.
# vm stops here instead, naming the VM, so a test does not wait on a VM that
# can never start. Use probe=no, or less runcmd, to fit.
vm() {
  local y size
  y=$(vm_yaml "$@") || return 1
  size=$(printf '%s\n' "$y" | awk '/^              userData: \|$/ {on=1; next} on && /^                / {n += length(substr($0, 17)) + 1; next} on {on=0} END {print n+0}')
  if [ "$size" -gt 2048 ]; then
    echo "vm $1: cloud-init user data is $size bytes; KubeVirt allows 2048" >&2
    return 1
  fi
  printf '%s\n' "$y"
}

vm_yaml() {
  local name=$1 ns=$2 networks=$3 ping=$4 http=$5 extra=${6:-} probe=${7:-yes} udp=${8:-}
  cat <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCVirtualMachine
metadata:
  name: $name
  namespace: $ns
spec:
  networks:
$networks
  virtualMachineTemplate:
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
        domain:
          cpu: { cores: 2 }
          memory: { guest: 4Gi }
          devices:
            disks:
              - name: rootdisk
                disk: { bus: virtio }
              - name: cloudinitdisk
                disk: { bus: virtio }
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
EOF
  # The UDP check is written only for a VM with UDP targets: every byte counts
  # against KubeVirt's 2048-byte limit.
  local udp_loop="" udp_env=""
  if [ -n "$udp" ]; then
    udp_loop=$(cat <<'EOT'
                      for u in ${E2E_UDP}; do
                        out "udp $u $(python3 -c 'import socket,sys;h,p=sys.argv[1].rsplit(chr(58),1);s=socket.socket(2,2);s.settimeout(3);s.sendto(bytes(3),(h,int(p)));print(s.recv(100).decode().strip())' $u 2>/dev/null || echo FAIL)"
                      done
EOT
)
    udp_loop=$udp_loop$'\n'
    udp_env=$'\n'"                      E2E_UDP=\"$udp\""
  fi
  if [ "$probe" = yes ]; then
    cat <<EOF
                write_files:
                  - path: /usr/local/bin/e2e-probe
                    permissions: "0755"
                    content: |
                      #!/bin/bash
                      out() { echo "E2E \$(date -u +%H:%M:%S) \$*" > /dev/ttyS0; }
                      out route "\$(ip route show default | tr '\\n' ';')"
                      out dns "\$(resolvectl dns | tr -s ' ' | tr '\\n' ';')"
                      out addr "\$(ip -4 -br addr | grep -v '^lo' | tr -s ' ' | tr '\\n' ';')"
                      for t in \${E2E_PING}; do
                        if ping -c 3 -W 2 -q "\$t" >/dev/null; then out "ping \$t PASS"; else out "ping \$t FAIL"; fi
                      done
                      for u in \${E2E_HTTP}; do
                        out "http \$u \$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "\$u" || true)"
                      done
${udp_loop}                      out egress "\$(curl -sS --max-time 8 https://1.1.1.1/cdn-cgi/trace 2>/dev/null | grep -E '^ip=' || echo FAIL)"
                      out resolve "\$(getent hosts ibm.com >/dev/null && echo PASS || echo FAIL)"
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
                      E2E_PING="$ping"
                      E2E_HTTP="$http"${udp_env}
EOF
  fi
  cat <<EOF
                runcmd:
$extra
EOF
  if [ "$probe" = yes ]; then
    cat <<EOF
                  - [systemctl, daemon-reload]
                  - [systemctl, enable, --now, e2e-probe.timer]
EOF
  fi
}

# serve_ports <port...>: runcmd lines that serve a marker page on each port.
serve_ports() {
  echo "                  - [mkdir, -p, /srv/www]"
  echo "                  - [sh, -c, 'echo nrt-e2e marker > /srv/www/index.html']"
  echo "                  - [sh, -c, 'for p in $*; do nohup python3 -m http.server \$p --directory /srv/www --bind 0.0.0.0 >/dev/null 2>&1 & done']"
}

# localnet_cudn <name> <ns> <vlan> <cidr> [extra annotations yaml]
localnet_cudn() {
  cat <<EOF
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: $1
  annotations:
    vpc.rovs.ibm.com/cidr: "$4"
    vpc.rovs.ibm.com/vlan-id: "$3"
    vpc.rovs.ibm.com/security-group-ids: "$DEFAULT_SG"
    vpc.rovs.ibm.com/acl-id: "$DEFAULT_ACL"
    vpc.rovs.ibm.com/public-gateway-id: "$PGW_ID"
${5:-}
spec:
  namespaceSelector:
    matchExpressions:
      - {key: kubernetes.io/metadata.name, operator: In, values: ["$2"]}
  network:
    topology: Localnet
    localnet:
      role: Secondary
      physicalNetworkName: vpc-vlans
      ipam: { mode: Disabled }
      vlan: { mode: Access, access: { id: $3 } }
EOF
}

# l2_cudn <name> <ns>
l2_cudn() {
  cat <<EOF
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: $1
spec:
  namespaceSelector:
    matchExpressions:
      - {key: kubernetes.io/metadata.name, operator: In, values: ["$2"]}
  network:
    topology: Layer2
    layer2: { role: Secondary, ipam: { mode: Disabled } }
EOF
}

ns() { printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n' "$1"; }
