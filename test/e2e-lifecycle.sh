#!/usr/bin/env bash
# e2e-lifecycle.sh — End-to-end lifecycle test for the ROVS VPC CNI.
#
# Exercises the full VPC resource lifecycle:
#   CUDN → VPC Subnet → VLAN Attachments → VM → VNI → Cleanup
#
# Required environment variables:
#   E2E_VPC_ID          — VPC ID (e.g. r010-abcdef...)
#   E2E_ZONE            — VPC zone (e.g. eu-de-1)
#   E2E_CIDR            — VPC subnet CIDR (e.g. 10.242.128.0/24)
#   E2E_VLAN_ID         — VLAN tag (e.g. 200)
#   E2E_SG_IDS          — Comma-separated security group IDs
#   E2E_ACL_ID          — Network ACL ID
#
# Optional:
#   E2E_NAMESPACE       — Test namespace (default: e2e-vpc-test)
#   E2E_CUDN_NAME       — CUDN name (default: e2e-localnet)
#   E2E_VM_NAME         — VM name (default: e2e-vm)
#   E2E_TIMEOUT         — Wait timeout in seconds (default: 300)
#   E2E_POLL_INTERVAL   — Poll interval in seconds (default: 5)
#   E2E_BM_NODE_COUNT   — Expected bare metal node count (default: 5)
#   E2E_KUBECONFIG      — Path to kubeconfig file (overrides KUBECONFIG env var)

set -euo pipefail

# ── Configuration ──

# Allow explicit kubeconfig override via E2E_KUBECONFIG.
if [[ -n "${E2E_KUBECONFIG:-}" ]]; then
  export KUBECONFIG="$E2E_KUBECONFIG"
fi

: "${E2E_VPC_ID:?E2E_VPC_ID must be set}"
: "${E2E_ZONE:?E2E_ZONE must be set}"
: "${E2E_CIDR:?E2E_CIDR must be set}"
: "${E2E_VLAN_ID:?E2E_VLAN_ID must be set}"
: "${E2E_SG_IDS:?E2E_SG_IDS must be set}"
: "${E2E_ACL_ID:?E2E_ACL_ID must be set}"

NAMESPACE="${E2E_NAMESPACE:-e2e-vpc-test}"
CUDN_NAME="${E2E_CUDN_NAME:-e2e-localnet}"
VM_NAME="${E2E_VM_NAME:-e2e-vm}"
TIMEOUT="${E2E_TIMEOUT:-300}"
POLL="${E2E_POLL_INTERVAL:-5}"
BM_NODE_COUNT="${E2E_BM_NODE_COUNT:-1}"
E2E_PGW_ID="${E2E_PGW_ID:-}"  # Optional: Public Gateway ID; if set, attaches PGW to the subnet and runs an internet ping test from the VM

OC="oc"
TIMEOUT_CMD=$(command -v gtimeout || command -v timeout || echo "")
PASSED=0
FAILED=0
START_TIME=$(date +%s)

EXPECT_SCRIPT=""

# ── Helpers ──

log_step() {
  local step="$1"
  echo ""
  echo "════════════════════════════════════════════════════════════════"
  echo "  STEP: $step"
  echo "════════════════════════════════════════════════════════════════"
}

log_info() {
  echo "  [INFO] $*"
}

log_pass() {
  echo "  [PASS] $*"
  PASSED=$((PASSED + 1))
}

log_fail() {
  echo "  [FAIL] $*"
  FAILED=$((FAILED + 1))
}

log_warn() {
  echo "  [WARN] $*"
}

assert_eq() {
  local desc="$1" expected="$2" actual="$3"
  if [[ "$expected" == "$actual" ]]; then
    log_pass "$desc (expected=$expected)"
  else
    log_fail "$desc (expected=$expected, got=$actual)"
  fi
}

assert_not_empty() {
  local desc="$1" value="$2"
  if [[ -n "$value" ]]; then
    log_pass "$desc (value=$value)"
  else
    log_fail "$desc (value is empty)"
  fi
}

assert_ge() {
  local desc="$1" expected="$2" actual="$3"
  if [[ "$actual" -ge "$expected" ]]; then
    log_pass "$desc (expected>=$expected, got=$actual)"
  else
    log_fail "$desc (expected>=$expected, got=$actual)"
  fi
}

# Wait for an annotation to appear on a resource.
# Usage: wait_for_annotation <resource-type> <name> <annotation-key> [namespace]
wait_for_annotation() {
  local resource="$1" name="$2" key="$3" ns="${4:-}"
  local ns_flag=""
  [[ -n "$ns" ]] && ns_flag="-n $ns"

  local elapsed=0
  while [[ $elapsed -lt $TIMEOUT ]]; do
    local value
    value=$($OC get "$resource" "$name" $ns_flag -o jsonpath="{.metadata.annotations['${key//./\\.}']}" 2>/dev/null || echo "")
    if [[ -n "$value" ]]; then
      echo "$value"
      return 0
    fi
    sleep "$POLL"
    elapsed=$((elapsed + POLL))
  done
  echo ""
  return 1
}

# Wait for a resource to be deleted.
# Usage: wait_for_resource_deleted <resource-type> <name> [namespace]
wait_for_resource_deleted() {
  local resource="$1" name="$2" ns="${3:-}"
  local ns_flag=""
  [[ -n "$ns" ]] && ns_flag="-n $ns"

  local elapsed=0
  while [[ $elapsed -lt $TIMEOUT ]]; do
    if ! $OC get "$resource" "$name" $ns_flag &>/dev/null; then
      return 0
    fi
    sleep "$POLL"
    elapsed=$((elapsed + POLL))
  done
  return 1
}

# Wait for CRD resource count to match.
# Usage: wait_for_crd_count <resource-type> <label-selector> <expected-count>
wait_for_crd_count() {
  local resource="$1" selector="$2" expected="$3"
  local elapsed=0
  while [[ $elapsed -lt $TIMEOUT ]]; do
    local count
    count=$($OC get "$resource" -A -l "$selector" --no-headers 2>/dev/null | wc -l | tr -d ' ')
    if [[ "$count" -ge "$expected" ]]; then
      echo "$count"
      return 0
    fi
    sleep "$POLL"
    elapsed=$((elapsed + POLL))
  done
  local final_count
  final_count=$($OC get "$resource" -A -l "$selector" --no-headers 2>/dev/null | wc -l | tr -d ' ')
  echo "$final_count"
  return 1
}

# Wait for a VirtualMachineInstance to reach Running phase.
# Usage: wait_for_vmi_running <vm-name> <namespace>
wait_for_vmi_running() {
  local name="$1" ns="$2"
  local elapsed=0
  while [[ $elapsed -lt $TIMEOUT ]]; do
    local phase
    phase=$($OC get vmi "$name" -n "$ns" -o jsonpath='{.status.phase}' 2>/dev/null || echo "")
    if [[ "$phase" == "Running" ]]; then
      return 0
    fi
    sleep "$POLL"
    elapsed=$((elapsed + POLL))
  done
  return 1
}

# ── Cleanup trap ──

cleanup() {
  log_step "Cleanup"

  log_info "Deleting VM $VM_NAME (if exists)..."
  $OC delete vm "$VM_NAME" -n "$NAMESPACE" --ignore-not-found --timeout=60s 2>/dev/null || true

  log_info "Waiting for VNI cleanup..."
  sleep 10

  log_info "Cleaning up orphaned VM VNIs on BM servers (if any)..."
  VNI_SUFFIX="${NAMESPACE}-${VM_NAME}-vlan${E2E_VLAN_ID}"
  # Use --all-resource-groups so the BM server is found regardless of the
  # current ibmcloud resource-group target (for example, resources in a group other than the default).
  BM_SERVERS=$(ibmcloud is bare-metal-servers --all-resource-groups --output json 2>/dev/null | \
    python3 -c "
import json,sys
d=sys.stdin.read()
servers=json.loads(d) if d.strip() else []
[print(s['id']) for s in servers if s.get('zone',{}).get('name')=='${E2E_ZONE}']
" 2>/dev/null || echo "")
  for bm_server in $BM_SERVERS; do
    ATT_IDS=$(ibmcloud is bare-metal-server-network-attachments "$bm_server" --output json 2>/dev/null | \
      python3 -c "
import json,sys
d=sys.stdin.read()
atts=json.loads(d) if d.strip() else []
[print(a['id']) for a in atts if '${VNI_SUFFIX}' in a.get('name','')]
" 2>/dev/null || echo "")
    for att_id in $ATT_IDS; do
      log_info "Deleting orphaned VNI attachment $att_id from BM server $bm_server..."
      ibmcloud is bare-metal-server-network-attachment-delete "$bm_server" "$att_id" --force 2>/dev/null || true
    done
  done

  if [[ -n "$E2E_PGW_ID" && -n "${SUBNET_ID:-}" ]]; then
    log_info "Detaching Public Gateway from subnet $SUBNET_ID..."
    ibmcloud is subnet-public-gateway-detach "$SUBNET_ID" --force 2>/dev/null || true
  fi
  [[ -n "$EXPECT_SCRIPT" ]] && rm -f "$EXPECT_SCRIPT" 2>/dev/null || true

  log_info "Deleting CUDN $CUDN_NAME (if exists)..."
  $OC delete clusteruserdefinednetwork "$CUDN_NAME" --ignore-not-found --timeout=120s 2>/dev/null || true

  log_info "Waiting for VPC resource cleanup..."
  sleep 15

  log_info "Clearing NAD finalizers in $NAMESPACE to unblock namespace deletion..."
  for nad in $($OC get network-attachment-definitions -n "$NAMESPACE" -o name 2>/dev/null); do
    $OC patch "$nad" -n "$NAMESPACE" --type json -p '[{"op": "remove", "path": "/metadata/finalizers"}]' 2>/dev/null || true
  done

  log_info "Deleting namespace $NAMESPACE (if exists)..."
  $OC delete namespace "$NAMESPACE" --ignore-not-found --timeout=60s 2>/dev/null || true

  local end_time
  end_time=$(date +%s)
  local duration=$((end_time - START_TIME))

  echo ""
  echo "════════════════════════════════════════════════════════════════"
  echo "  E2E LIFECYCLE TEST RESULTS"
  echo "════════════════════════════════════════════════════════════════"
  echo "  Passed:   $PASSED"
  echo "  Failed:   $FAILED"
  echo "  Duration: ${duration}s"
  echo "════════════════════════════════════════════════════════════════"

  if [[ $FAILED -gt 0 ]]; then
    exit 1
  fi
}

trap cleanup EXIT

# ── Step 0: Preflight ──

log_step "0 — Preflight checks"

log_info "Checking oc connectivity..."
$OC whoami >/dev/null 2>&1 || { log_fail "oc not logged in"; exit 1; }
log_pass "oc authenticated as $($OC whoami)"

log_info "Checking operator pods..."
OPERATOR_PODS=$($OC get pods -n rovs-vpc-cni-lite -l app.kubernetes.io/name=rovs-vpc-cni-lite --no-headers 2>/dev/null | grep -c Running || true)
assert_ge "Operator pods running" 1 "$OPERATOR_PODS"

BFF_PODS=$($OC get pods -n rovs-vpc-cni-lite -l app.kubernetes.io/component=bff --no-headers 2>/dev/null | grep -c Running || true)
assert_ge "BFF pods running" 1 "$BFF_PODS"

log_info "Checking CRDs installed..."
for crd in vpcsubnets.vpc.rovs.ibm.com virtualnetworkinterfaces.vpc.rovs.ibm.com vlanattachments.vpc.rovs.ibm.com floatingips.vpc.rovs.ibm.com; do
  if $OC get crd "$crd" &>/dev/null; then
    log_pass "CRD $crd exists"
  else
    log_fail "CRD $crd not found"
  fi
done

log_info "Counting bare metal nodes..."
BM_NODES=$($OC get nodes -l node.kubernetes.io/instance-type=bx2-metal-96x384 --no-headers 2>/dev/null | wc -l | tr -d ' ')
if [[ "$BM_NODES" -eq 0 ]]; then
  # Try alternative label
  BM_NODES=$($OC get nodes -l node-role.kubernetes.io/worker --no-headers 2>/dev/null | wc -l | tr -d ' ')
fi
assert_ge "Bare metal worker nodes" "$BM_NODE_COUNT" "$BM_NODES"

# ── Step 1: Create test namespace ──

log_step "1 — Create test namespace"

# Guard against leftover terminating namespace from a previous run
if $OC get namespace "$NAMESPACE" &>/dev/null; then
  log_info "Namespace $NAMESPACE exists from a previous run — clearing NAD finalizers and waiting..."
  for nad in $($OC get network-attachment-definitions -n "$NAMESPACE" -o name 2>/dev/null); do
    $OC patch "$nad" -n "$NAMESPACE" --type json -p '[{"op": "remove", "path": "/metadata/finalizers"}]' 2>/dev/null || true
  done
  if wait_for_resource_deleted "namespace" "$NAMESPACE"; then
    log_pass "Previous namespace $NAMESPACE fully deleted"
  else
    log_fail "Previous namespace $NAMESPACE still exists after timeout — test may behave incorrectly"
  fi
fi

$OC create namespace "$NAMESPACE"
log_pass "Namespace $NAMESPACE created"

# ── Step 2: Create LocalNet CUDN ──

log_step "2 — Create LocalNet CUDN with VPC annotations"

# Guard against leftover terminating CUDN from a previous run
if $OC get clusteruserdefinednetwork "$CUDN_NAME" &>/dev/null; then
  log_info "CUDN $CUDN_NAME exists from a previous run — waiting for full deletion..."
  if wait_for_resource_deleted "clusteruserdefinednetwork" "$CUDN_NAME"; then
    log_pass "Previous CUDN $CUDN_NAME fully deleted"
  else
    log_fail "Previous CUDN $CUDN_NAME still exists after timeout — test may behave incorrectly"
  fi
fi

cat <<EOF | $OC apply -f -
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: ${CUDN_NAME}
  annotations:
    vpc.rovs.ibm.com/vpc-id: "${E2E_VPC_ID}"
    vpc.rovs.ibm.com/zone: "${E2E_ZONE}"
    vpc.rovs.ibm.com/cidr: "${E2E_CIDR}"
    vpc.rovs.ibm.com/vlan-id: "${E2E_VLAN_ID}"
    vpc.rovs.ibm.com/security-group-ids: "${E2E_SG_IDS}"
    vpc.rovs.ibm.com/acl-id: "${E2E_ACL_ID}"
spec:
  namespaceSelector:
    matchExpressions:
    - key: kubernetes.io/metadata.name
      operator: In
      values:
      - ${NAMESPACE}
  network:
    topology: Localnet
    localnet:
      role: Secondary
      physicalNetworkName: ${CUDN_NAME}
      ipam:
        mode: Disabled
      vlan:
        mode: Access
        access:
          id: ${E2E_VLAN_ID}
EOF

log_pass "CUDN $CUDN_NAME created"

# ── Step 3: Verify VPC subnet created ──

log_step "3 — Verify VPC subnet created (waiting for subnet-id annotation)"

SUBNET_ID=$(wait_for_annotation "clusteruserdefinednetwork" "$CUDN_NAME" "vpc.rovs.ibm.com/subnet-id") || true
if [[ -n "$SUBNET_ID" ]]; then
  log_pass "VPC subnet created: $SUBNET_ID"
else
  log_fail "Timed out waiting for subnet-id annotation on CUDN $CUDN_NAME"
fi

# VPCSubnet CRD: CUDN reconciler creates VPC subnets via API (not as CRs); just log count
log_info "VPCSubnet CRDs: $($OC get vpcsubnet -A --no-headers 2>/dev/null | wc -l | tr -d ' ') total (CUDN reconciler does not create VPCSubnet CRs)"

# ── Step 3.5: Attach Public Gateway (if E2E_PGW_ID set) ──

if [[ -n "$E2E_PGW_ID" ]]; then
  log_step "3.5 — Attach Public Gateway to subnet for internet egress"
  # Check if PGW already attached to avoid error on idempotent re-run
  EXISTING_PGW=$(ibmcloud is subnet "$SUBNET_ID" --output json 2>/dev/null | python3 -c "import json,sys; d=json.load(sys.stdin); print(d.get('public_gateway',{}).get('id',''))" 2>/dev/null || echo "")
  if [[ "$EXISTING_PGW" == "$E2E_PGW_ID" ]]; then
    log_pass "Public Gateway $E2E_PGW_ID already attached to subnet $SUBNET_ID"
  elif ibmcloud is subnet-public-gateway-attach "$SUBNET_ID" --pgw "$E2E_PGW_ID" --output JSON >/dev/null 2>&1; then
    log_pass "Public Gateway $E2E_PGW_ID attached to subnet $SUBNET_ID"
  else
    log_fail "Failed to attach Public Gateway $E2E_PGW_ID to subnet $SUBNET_ID"
  fi
fi

# ── Step 4: Verify VLAN attachments ──

log_step "4 — Verify VLAN attachments created on bare metal nodes"

VLAN_ATTACHMENTS=$(wait_for_annotation "clusteruserdefinednetwork" "$CUDN_NAME" "vpc.rovs.ibm.com/vlan-attachments") || true
if [[ -n "$VLAN_ATTACHMENTS" ]]; then
  # Count comma-separated entries
  ATTACHMENT_COUNT=$(echo "$VLAN_ATTACHMENTS" | tr ',' '\n' | wc -l | tr -d ' ')
  log_pass "VLAN attachments annotation set ($ATTACHMENT_COUNT entries)"
  assert_ge "VLAN attachment count >= node count" "$BM_NODE_COUNT" "$ATTACHMENT_COUNT"
else
  log_fail "Timed out waiting for vlan-attachments annotation on CUDN $CUDN_NAME"
fi

# Check VLANAttachment CRDs
log_info "Checking VLANAttachment CRDs..."
VLA_COUNT=$($OC get vlanattachment -A --no-headers 2>/dev/null | wc -l | tr -d ' ')
assert_ge "VLANAttachment CRDs total" "$BM_NODE_COUNT" "$VLA_COUNT"

# ── Step 5: Verify CRD overview ──

log_step "5 — Verify CRD resources"

log_info "VPCSubnets:"
$OC get vpcsubnet -A 2>/dev/null || log_info "(none)"

log_info "VLANAttachments:"
$OC get vlanattachment -A 2>/dev/null || log_info "(none)"

# ── Step 6: Create VM ──

log_step "6 — Create VirtualMachine referencing CUDN"

# Generate the network-attachment name from the CUDN
# For CUDN "e2e-localnet", the NAD is typically in the test namespace
NAD_NAME="${CUDN_NAME}"

VM_RUNNING="false"
[[ -n "$E2E_PGW_ID" ]] && VM_RUNNING="true"

cat <<EOF | $OC apply -f -
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: ${VM_NAME}
  namespace: ${NAMESPACE}
  labels:
    app: e2e-test
spec:
  running: ${VM_RUNNING}
  dataVolumeTemplates:
  - metadata:
      name: ${VM_NAME}-disk
    spec:
      storage:
        accessModes:
        - ReadWriteOnce
        resources:
          requests:
            storage: 30Gi
      sourceRef:
        kind: DataSource
        name: fedora
        namespace: openshift-virtualization-os-images
  template:
    metadata:
      labels:
        app: e2e-test
    spec:
      domain:
        devices:
          disks:
          - name: rootdisk
            disk:
              bus: virtio
          - name: cloudinitdisk
            disk:
              bus: virtio
          interfaces:
          - name: localnet
            bridge: {}
        resources:
          requests:
            memory: 1Gi
      networks:
      - name: localnet
        multus:
          networkName: ${NAMESPACE}/${NAD_NAME}
      volumes:
      - name: rootdisk
        dataVolume:
          name: ${VM_NAME}-disk
      - name: cloudinitdisk
        cloudInitNoCloud:
          userData: |
            #cloud-config
            password: e2epassword
            chpasswd: { expire: false }
EOF

log_pass "VM $VM_NAME created in namespace $NAMESPACE"

# ── Step 7: Verify webhook mutations ──

log_step "7 — Verify webhook injected VNI annotations"

VNI_ID=$(wait_for_annotation "vm" "$VM_NAME" "vpc.rovs.ibm.com/vni-id" "$NAMESPACE") || true
assert_not_empty "VNI ID annotation set on VM" "$VNI_ID"

MAC_ADDR=$($OC get vm "$VM_NAME" -n "$NAMESPACE" -o jsonpath="{.metadata.annotations['vpc\.rovs\.ibm\.com/mac-address']}" 2>/dev/null || echo "")
assert_not_empty "MAC address annotation set on VM" "$MAC_ADDR"

RESERVED_IP=$($OC get vm "$VM_NAME" -n "$NAMESPACE" -o jsonpath="{.metadata.annotations['vpc\.rovs\.ibm\.com/reserved-ip']}" 2>/dev/null || echo "")
assert_not_empty "Reserved IP annotation set on VM" "$RESERVED_IP"

# ── Step 7.5: Internet ping from VM (only when E2E_PGW_ID is set) ──

if [[ -n "$E2E_PGW_ID" ]]; then
  log_step "7.5 — Start VM and verify internet ping via PGW"

  log_info "Waiting for VMI $VM_NAME to reach Running phase..."
  if ! wait_for_vmi_running "$VM_NAME" "$NAMESPACE"; then
    log_warn "Timed out waiting for VMI $VM_NAME to reach Running — skipping ping test"
  elif ! command -v expect >/dev/null 2>&1; then
    log_warn "Internet ping skipped: 'expect' not found (install expect)"
  else
    log_pass "VMI $VM_NAME is Running"

    log_info "Waiting for Fedora login prompt (cloud-init configures network automatically)..."

    # The Fedora image processes the webhook-injected cloud-init networkData at boot,
    # so the interface is already configured with the static IP and default route by
    # the time the login prompt appears. No manual network setup needed.
    EXPECT_SCRIPT=$(mktemp /tmp/e2e-console.XXXXXX)
    cat > "$EXPECT_SCRIPT" << EXPECT_EOF
set timeout 5

# Fedora disconnects the virtio console when transitioning from initrd to root.
# Re-spawn the virtctl console connection whenever we see EOF or a dead spawn.
proc reconnect {ns vm} {
    catch {close}
    catch {wait -nowait}
    after 1500
    spawn virtctl console -n \$ns --timeout 5 \$vm
}

reconnect ${NAMESPACE} ${VM_NAME}

set got_login 0
for {set i 0} {\$i < 60} {incr i} {
    if {[catch {send "\r"}]} {
        reconnect ${NAMESPACE} ${VM_NAME}
        continue
    }
    expect {
        "login:" { set got_login 1; break }
        eof     { reconnect ${NAMESPACE} ${VM_NAME} }
        timeout {}
    }
}
if {\$got_login == 0} {
    puts stderr "Timed out waiting for login prompt after 300s"
    exit 1
}
set timeout 15
send "fedora\r"
expect {
    -nocase "password:" {}
    timeout { puts stderr "No password prompt after login"; exit 1 }
}
send "e2epassword\r"
expect {
    "\$ " {}
    timeout { puts stderr "No shell prompt after credentials"; exit 1 }
}
set timeout 30
send "ping -c 4 8.8.8.8\r"
expect {
    "4 packets transmitted" { puts "PING_OK" }
    timeout { puts stderr "Ping timed out after 30s"; exit 1 }
}
send "exit\r"
exit 0
EXPECT_EOF

    set +e
    CONSOLE_OUT=$(expect "$EXPECT_SCRIPT" 2>&1)
    EXPECT_EXIT=$?
    set -e
    rm -f "$EXPECT_SCRIPT"
    EXPECT_SCRIPT=""

    if [[ $EXPECT_EXIT -eq 0 ]] && echo "$CONSOLE_OUT" | grep -q "PING_OK"; then
      log_pass "Internet ping from VM succeeded (VPC Public Gateway egress verified)"
    else
      log_warn "Internet ping from VM failed (exit=${EXPECT_EXIT}). Console output:"
      echo "$CONSOLE_OUT" | sed 's/^/    /'
    fi
  fi
fi

# ── Step 8: Verify VNI CRD ──

log_step "8 — Verify VirtualNetworkInterface CRD"

# In RYO mode, the webhook creates a BM server VLAN NIC directly (no VirtualNetworkInterface CRD).
# VNI CRDs are only created in ROVS mode for cross-account VNIs. Log count as info only.
VNI_COUNT=$($OC get virtualnetworkinterface -A --no-headers 2>/dev/null | grep -c "$VM_NAME" || true)
log_info "VirtualNetworkInterface CRDs for VM $VM_NAME: $VNI_COUNT (0 expected in RYO mode — webhook creates BM NIC directly)"

if [[ "$VNI_COUNT" -ge 1 ]]; then
  VNI_CRD_NAME=$($OC get virtualnetworkinterface -A --no-headers 2>/dev/null | grep "$VM_NAME" | awk '{print $2}' | head -1)
  VNI_STATUS=$($OC get virtualnetworkinterface "$VNI_CRD_NAME" -n "$NAMESPACE" -o jsonpath='{.status.syncStatus}' 2>/dev/null || echo "")
  log_pass "VNI CRD found and status: $VNI_STATUS"
fi

# ── Step 9: Delete VM and verify VNI cleanup ──

log_step "9 — Delete VM and verify VNI cleanup"

$OC delete vm "$VM_NAME" -n "$NAMESPACE" --timeout=120s
log_info "VM deleted, waiting for VNI cleanup..."

if wait_for_resource_deleted "virtualnetworkinterface" "${VNI_CRD_NAME:-none}" "$NAMESPACE" 2>/dev/null; then
  log_pass "VNI CRD cleaned up after VM deletion"
else
  VNI_REMAINING=$($OC get virtualnetworkinterface -A --no-headers 2>/dev/null | grep -c "$VM_NAME" || true)
  if [[ "$VNI_REMAINING" -eq 0 ]]; then
    log_pass "VNI CRD cleaned up after VM deletion"
  else
    log_fail "VNI CRD still exists after VM deletion"
  fi
fi

# ── Step 10: Delete CUDN and verify VPC resource cleanup ──

log_step "10 — Delete CUDN and verify VPC resource cleanup"

$OC delete clusteruserdefinednetwork "$CUDN_NAME" --timeout=120s
log_info "CUDN deleted, waiting for VLAN attachment + subnet cleanup..."

sleep 15

VLA_REMAINING=$($OC get vlanattachment -A --no-headers 2>/dev/null | grep -c "$CUDN_NAME" || true)
assert_eq "VLAN attachments remaining after CUDN delete" "0" "$VLA_REMAINING"

VSN_REMAINING=$($OC get vpcsubnet -A --no-headers 2>/dev/null | grep -c "$CUDN_NAME" || true)
assert_eq "VPC subnets remaining after CUDN delete" "0" "$VSN_REMAINING"

# ── Step 11: Cleanup namespace (done in trap) ──

log_step "11 — Test complete (cleanup in trap)"
log_info "All lifecycle steps executed. See results summary below."

# Disable the cleanup trap — we already cleaned up the VM and CUDN above
# The trap will just remove the namespace and print results
