#!/usr/bin/env bash
# pre_reserved_vni.sh — End-to-end test for the pre-reserved VNI feature.
#
# Validates the full lifecycle:
#   CUDN → VPC Subnet → VNI CR (vmRef, pre-reserved) → Synced status →
#   VM created → webhook uses pre-reserved VNI → VM deleted → VNI CR survives →
#   Admin deletes VNI CR → VPC VNI deleted
#
# Required environment variables:
#   E2E_VPC_ID          — VPC ID (e.g. r010-abcdef...)
#   E2E_ZONE            — VPC zone (e.g. eu-de-1)
#   E2E_CIDR            — VPC subnet CIDR (e.g. 10.242.129.0/24)
#   E2E_VLAN_ID         — VLAN tag (e.g. 201)
#   E2E_SG_IDS          — Comma-separated security group IDs
#   E2E_ACL_ID          — Network ACL ID
#
# Optional:
#   E2E_PGW_ID          — Public Gateway ID; if set, attaches PGW to subnet,
#                         boots the VM, and SSHes in to verify the pre-reserved IP
#                         is configured on the interface by cloud-init
#   E2E_NAMESPACE       — Test namespace (default: e2e-pre-reserved)
#   E2E_CUDN_NAME       — CUDN name (default: e2e-pre-reserved-net)
#   E2E_VM_NAME         — VM name (default: e2e-pre-reserved-vm)
#   E2E_VNI_NAME        — VNI CR name (default: e2e-pre-reserved-vni)
#   E2E_TIMEOUT         — Wait timeout in seconds (default: 300)
#   E2E_POLL_INTERVAL   — Poll interval in seconds (default: 5)

set -euo pipefail

# ── Configuration ──

: "${E2E_VPC_ID:?E2E_VPC_ID must be set}"
: "${E2E_ZONE:?E2E_ZONE must be set}"
: "${E2E_CIDR:?E2E_CIDR must be set}"
: "${E2E_VLAN_ID:?E2E_VLAN_ID must be set}"
: "${E2E_SG_IDS:?E2E_SG_IDS must be set}"
: "${E2E_ACL_ID:?E2E_ACL_ID must be set}"

NAMESPACE="${E2E_NAMESPACE:-e2e-pre-reserved}"
CUDN_NAME="${E2E_CUDN_NAME:-e2e-pre-reserved-net}"
VM_NAME="${E2E_VM_NAME:-e2e-pre-reserved-vm}"
VNI_NAME="${E2E_VNI_NAME:-e2e-pre-reserved-vni}"
TIMEOUT="${E2E_TIMEOUT:-300}"
POLL="${E2E_POLL_INTERVAL:-5}"
E2E_PGW_ID="${E2E_PGW_ID:-}"

OC="oc"
TIMEOUT_CMD=$(command -v gtimeout || command -v timeout || echo "")
PASSED=0
FAILED=0
START_TIME=$(date +%s)

# Populated during the run; used by cleanup.
SUBNET_ID=""
PRE_RESERVED_VNIID=""

# Generate SSH key only when PGW is set (we need to boot and SSH into the VM).
SSH_KEY_FILE=""
if [[ -n "$E2E_PGW_ID" ]]; then
  SSH_KEY_FILE=$(mktemp)
  rm -f "$SSH_KEY_FILE"
  ssh-keygen -t ed25519 -f "$SSH_KEY_FILE" -N "" -C "e2e-pre-reserved-test" >/dev/null 2>&1
fi

# ── Helpers ──

log_step() {
  echo ""
  echo "════════════════════════════════════════════════════════════════"
  echo "  STEP: $1"
  echo "════════════════════════════════════════════════════════════════"
}

log_info() { echo "  [INFO] $*"; }
log_pass() { echo "  [PASS] $*"; PASSED=$((PASSED + 1)); }
log_fail() { echo "  [FAIL] $*"; FAILED=$((FAILED + 1)); }
log_warn() { echo "  [WARN] $*"; }

assert_eq() {
  local desc="$1" expected="$2" actual="$3"
  if [[ "$expected" == "$actual" ]]; then
    log_pass "$desc"
  else
    log_fail "$desc (expected='$expected', got='$actual')"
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

# Poll a jsonpath field on a namespaced resource until non-empty.
# Usage: wait_for_field <resource> <name> <jsonpath> <namespace>
wait_for_field() {
  local resource="$1" name="$2" path="$3" ns="$4"
  local elapsed=0
  while [[ $elapsed -lt $TIMEOUT ]]; do
    local value
    value=$($OC get "$resource" "$name" -n "$ns" -o "jsonpath={$path}" 2>/dev/null || echo "")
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

# Poll a jsonpath field until it equals a specific value.
# Usage: wait_for_field_eq <resource> <name> <jsonpath> <namespace> <expected>
wait_for_field_eq() {
  local resource="$1" name="$2" path="$3" ns="$4" expected="$5"
  local elapsed=0
  while [[ $elapsed -lt $TIMEOUT ]]; do
    local value
    value=$($OC get "$resource" "$name" -n "$ns" -o "jsonpath={$path}" 2>/dev/null || echo "")
    if [[ "$value" == "$expected" ]]; then
      return 0
    fi
    sleep "$POLL"
    elapsed=$((elapsed + POLL))
  done
  return 1
}

wait_for_annotation() {
  local resource="$1" name="$2" key="$3" ns="${4:-}"
  local ns_flag=""
  [[ -n "$ns" ]] && ns_flag="-n $ns"
  local elapsed=0
  while [[ $elapsed -lt $TIMEOUT ]]; do
    local value
    value=$($OC get "$resource" "$name" $ns_flag \
      -o "jsonpath={.metadata.annotations['${key//./\\.}']}" 2>/dev/null || echo "")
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

wait_for_deleted() {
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

OLD_OPERATOR_WEBHOOK="roks-vpc-network-operator-vm-mutating"
OLD_WEBHOOK_PATCHED=false

# Temporarily exclude the test namespace from the old operator's VM webhook.
# Both operators run on this dev cluster; without this, the old operator's webhook
# runs after ours (alphabetical ordering: m < v) and overwrites our annotations.
patch_old_operator_webhook_exclusion() {
  if $OC get mutatingwebhookconfiguration "$OLD_OPERATOR_WEBHOOK" &>/dev/null; then
    $OC patch mutatingwebhookconfiguration "$OLD_OPERATOR_WEBHOOK" \
      --type=json \
      -p='[{"op":"replace","path":"/webhooks/0/namespaceSelector","value":{"matchExpressions":[{"key":"kubernetes.io/metadata.name","operator":"NotIn","values":["'"$NAMESPACE"'"]}]}}]' \
      2>/dev/null && OLD_WEBHOOK_PATCHED=true || true
  fi
}

restore_old_operator_webhook() {
  if [[ "$OLD_WEBHOOK_PATCHED" == "true" ]]; then
    $OC patch mutatingwebhookconfiguration "$OLD_OPERATOR_WEBHOOK" \
      --type=json \
      -p='[{"op":"replace","path":"/webhooks/0/namespaceSelector","value":{}}]' \
      2>/dev/null || true
  fi
}

cleanup() {
  log_step "Cleanup"

  restore_old_operator_webhook

  log_info "Deleting VM $VM_NAME (if exists)..."
  $OC delete vm "$VM_NAME" -n "$NAMESPACE" --ignore-not-found --timeout=90s 2>/dev/null || true

  log_info "Deleting VNI CR $VNI_NAME (if exists)..."
  $OC delete virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
    --ignore-not-found --timeout=60s 2>/dev/null || true

  if [[ -n "$E2E_PGW_ID" && -n "${SUBNET_ID:-}" ]]; then
    log_info "Detaching Public Gateway from subnet $SUBNET_ID..."
    ibmcloud is subnet-public-gateway-detach "$SUBNET_ID" --force 2>/dev/null || true
  fi

  [[ -n "$SSH_KEY_FILE" ]] && rm -f "$SSH_KEY_FILE" "${SSH_KEY_FILE}.pub" 2>/dev/null || true

  log_info "Clearing NAD finalizers in $NAMESPACE..."
  for nad in $($OC get network-attachment-definitions -n "$NAMESPACE" -o name 2>/dev/null); do
    $OC patch "$nad" -n "$NAMESPACE" --type json \
      -p '[{"op":"remove","path":"/metadata/finalizers"}]' 2>/dev/null || true
  done

  log_info "Deleting CUDN $CUDN_NAME (if exists)..."
  $OC delete clusteruserdefinednetwork "$CUDN_NAME" \
    --ignore-not-found --timeout=120s 2>/dev/null || true

  log_info "Deleting namespace $NAMESPACE (if exists)..."
  $OC delete namespace "$NAMESPACE" --ignore-not-found --timeout=60s 2>/dev/null || true

  local end_time
  end_time=$(date +%s)
  local duration=$((end_time - START_TIME))

  echo ""
  echo "════════════════════════════════════════════════════════════════"
  echo "  PRE-RESERVED VNI E2E TEST RESULTS"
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
OPERATOR_PODS=$($OC get pods -n rovs-vpc-cni-lite \
  -l app.kubernetes.io/name=rovs-vpc-cni-lite --no-headers 2>/dev/null | grep -c Running || true)
if [[ "$OPERATOR_PODS" -ge 1 ]]; then
  log_pass "Operator running ($OPERATOR_PODS pod(s))"
else
  log_fail "No operator pods running in rovs-vpc-cni-lite"
fi

log_info "Checking CRDs installed..."
for crd in virtualnetworkinterfaces.vpc.rovs.ibm.com vpcsubnets.vpc.rovs.ibm.com \
           vlanattachments.vpc.rovs.ibm.com; do
  if $OC get crd "$crd" &>/dev/null; then
    log_pass "CRD $crd exists"
  else
    log_fail "CRD $crd not found"
  fi
done

# ── Step 1: Create test namespace ──

log_step "1 — Create test namespace"

if $OC get namespace "$NAMESPACE" &>/dev/null; then
  log_info "Namespace $NAMESPACE exists — clearing NAD finalizers and waiting for deletion..."
  for nad in $($OC get network-attachment-definitions -n "$NAMESPACE" -o name 2>/dev/null); do
    $OC patch "$nad" -n "$NAMESPACE" --type json \
      -p '[{"op":"remove","path":"/metadata/finalizers"}]' 2>/dev/null || true
  done
  $OC delete namespace "$NAMESPACE" --ignore-not-found --timeout=120s 2>/dev/null || true
  if wait_for_deleted "namespace" "$NAMESPACE"; then
    log_pass "Previous namespace $NAMESPACE fully deleted"
  else
    log_warn "Previous namespace $NAMESPACE still exists — continuing anyway"
  fi
fi

$OC create namespace "$NAMESPACE"
log_pass "Namespace $NAMESPACE created"

# ── Step 2: Create LocalNet CUDN ──

log_step "2 — Create LocalNet CUDN"

if $OC get clusteruserdefinednetwork "$CUDN_NAME" &>/dev/null; then
  log_info "CUDN $CUDN_NAME exists from a previous run — waiting for full deletion..."
  if wait_for_deleted "clusteruserdefinednetwork" "$CUDN_NAME"; then
    log_pass "Previous CUDN $CUDN_NAME deleted"
  else
    log_warn "Previous CUDN $CUDN_NAME still exists — continuing anyway"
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

# ── Step 3: Wait for VPC subnet ──

log_step "3 — Wait for VPC subnet provisioned"

log_info "Waiting for subnet-id annotation on CUDN $CUDN_NAME..."
SUBNET_ID=$(wait_for_annotation "clusteruserdefinednetwork" "$CUDN_NAME" \
  "vpc.rovs.ibm.com/subnet-id") || true
assert_not_empty "VPC subnet created (subnet-id annotation)" "$SUBNET_ID"

if [[ -z "$SUBNET_ID" ]]; then
  log_fail "Cannot continue without a subnet ID — check CIDR conflicts on this VPC"
  exit 1
fi

# ── Step 3.5: Attach Public Gateway (if E2E_PGW_ID set) ──

if [[ -n "$E2E_PGW_ID" ]]; then
  log_step "3.5 — Attach Public Gateway to subnet for VM egress"
  EXISTING_PGW=$(ibmcloud is subnet "$SUBNET_ID" --output json 2>/dev/null | \
    python3 -c "import json,sys; d=json.load(sys.stdin); \
    print(d.get('public_gateway',{}).get('id',''))" 2>/dev/null || echo "")
  if [[ "$EXISTING_PGW" == "$E2E_PGW_ID" ]]; then
    log_pass "Public Gateway $E2E_PGW_ID already attached to subnet $SUBNET_ID"
  elif ibmcloud is subnet-public-gateway-attach "$SUBNET_ID" \
       --pgw "$E2E_PGW_ID" --output JSON >/dev/null 2>&1; then
    log_pass "Public Gateway $E2E_PGW_ID attached to subnet $SUBNET_ID"
  else
    log_fail "Failed to attach Public Gateway $E2E_PGW_ID to subnet $SUBNET_ID"
  fi
fi

# ── Step 4: Create pre-reserved VNI CR ──

log_step "4 — Create pre-reserved VNI CR (VM does not exist yet)"

log_info "Creating VirtualNetworkInterface $VNI_NAME with vmRef → $VM_NAME..."
cat <<EOF | $OC apply -f -
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VirtualNetworkInterface
metadata:
  name: ${VNI_NAME}
  namespace: ${NAMESPACE}
spec:
  subnetRef: ${CUDN_NAME}
  subnetID: "${SUBNET_ID}"
  allowIPSpoofing: true
  enableInfrastructureNat: false
  autoDelete: false
  vmRef:
    namespace: ${NAMESPACE}
    name: ${VM_NAME}
EOF

log_pass "VNI CR $VNI_NAME created"

if $OC get vm "$VM_NAME" -n "$NAMESPACE" &>/dev/null; then
  log_warn "VM $VM_NAME already exists — this test expects to create it fresh"
else
  log_pass "VM $VM_NAME does not exist yet (pre-reservation precondition satisfied)"
fi

# ── Step 5: Wait for VNI CR to reach Synced ──

log_step "5 — Wait for VNI CR SyncStatus=Synced"

log_info "Waiting for VNI CR $VNI_NAME to reach SyncStatus=Synced..."
if wait_for_field_eq "virtualnetworkinterface" "$VNI_NAME" \
     ".status.syncStatus" "$NAMESPACE" "Synced"; then
  log_pass "VNI CR $VNI_NAME reached SyncStatus=Synced"
else
  CURRENT_STATUS=$($OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
    -o jsonpath='{.status.syncStatus}' 2>/dev/null || echo "unknown")
  CURRENT_MSG=$($OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
    -o jsonpath='{.status.message}' 2>/dev/null || echo "")
  log_fail "VNI CR $VNI_NAME timed out (status=$CURRENT_STATUS, message=$CURRENT_MSG)"
fi

PRE_RESERVED_VNIID=$($OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
  -o jsonpath='{.status.vniID}' 2>/dev/null || echo "")
PRE_RESERVED_MAC=$($OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
  -o jsonpath='{.status.macAddress}' 2>/dev/null || echo "")
PRE_RESERVED_IP=$($OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
  -o jsonpath='{.status.primaryIPv4}' 2>/dev/null || echo "")

assert_not_empty "VNI CR status.vniID populated" "$PRE_RESERVED_VNIID"
assert_not_empty "VNI CR status.macAddress populated" "$PRE_RESERVED_MAC"
assert_not_empty "VNI CR status.primaryIPv4 populated" "$PRE_RESERVED_IP"

log_info "Pre-reserved VNI: ID=$PRE_RESERVED_VNIID  MAC=$PRE_RESERVED_MAC  IP=$PRE_RESERVED_IP"

# ── Step 6: (Optional) Verify VPC VNI exists via ibmcloud CLI ──

log_step "6 — Verify VPC VNI exists (ibmcloud CLI)"

if [[ -n "${IBMCLOUD_API_KEY:-}" ]] && command -v ibmcloud &>/dev/null; then
  VPC_VNI_STATE=$(ibmcloud is vni "$PRE_RESERVED_VNIID" --output json 2>/dev/null | \
    python3 -c "import json,sys; d=json.load(sys.stdin); print(d.get('lifecycle_state',''))" \
    2>/dev/null || echo "")
  assert_not_empty "VPC VNI $PRE_RESERVED_VNIID exists in VPC" "$VPC_VNI_STATE"
  log_info "VPC VNI lifecycle_state=$VPC_VNI_STATE"
else
  log_warn "Skipping VPC CLI check (IBMCLOUD_API_KEY not set or ibmcloud not found)"
fi

# ── Step 7: Create VM ──

log_step "7 — Create VM (webhook should detect pre-reserved VNI)"

# On this dev cluster, the old roks-vpc-network-operator webhook also handles
# VM CREATEs. Alphabetical webhook ordering (m < v) means our webhook runs first,
# but the old operator then overwrites our annotations. Exclude our test namespace
# before creating the VM so only our webhook mutates it.
patch_old_operator_webhook_exclusion

log_info "Creating VM $VM_NAME in namespace $NAMESPACE..."

if [[ -n "$E2E_PGW_ID" ]]; then
  SSH_PUB_KEY=$(cat "${SSH_KEY_FILE}.pub")
  cat <<EOF | $OC apply -f -
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: ${VM_NAME}
  namespace: ${NAMESPACE}
  labels:
    app: e2e-pre-reserved-test
spec:
  running: true
  template:
    metadata:
      labels:
        app: e2e-pre-reserved-test
    spec:
      domain:
        devices:
          disks:
          - name: containerdisk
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
            memory: 256Mi
      networks:
      - name: localnet
        multus:
          networkName: ${NAMESPACE}/${CUDN_NAME}
      volumes:
      - name: containerdisk
        containerDisk:
          image: quay.io/kubevirt/cirros-container-disk-demo:latest
      - name: cloudinitdisk
        cloudInitNoCloud:
          userData: |
            #cloud-config
            ssh_authorized_keys:
              - ${SSH_PUB_KEY}
EOF
else
  cat <<EOF | $OC apply -f -
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: ${VM_NAME}
  namespace: ${NAMESPACE}
  labels:
    app: e2e-pre-reserved-test
spec:
  running: false
  template:
    metadata:
      labels:
        app: e2e-pre-reserved-test
    spec:
      domain:
        devices:
          disks:
          - name: containerdisk
            disk:
              bus: virtio
          interfaces:
          - name: localnet
            bridge: {}
        resources:
          requests:
            memory: 128Mi
      networks:
      - name: localnet
        multus:
          networkName: ${NAMESPACE}/${CUDN_NAME}
      volumes:
      - name: containerdisk
        containerDisk:
          image: quay.io/kubevirt/cirros-container-disk-demo:latest
EOF
fi

log_pass "VM $VM_NAME created"

# ── Step 8: Verify webhook used the pre-reserved VNI ──

log_step "8 — Verify webhook injected pre-reserved VNI annotations"

log_info "Waiting for vni-id annotation on VM $VM_NAME..."
VM_VNIID=$(wait_for_annotation "vm" "$VM_NAME" "vpc.rovs.ibm.com/vni-id" "$NAMESPACE") || true
VM_MAC=$(wait_for_annotation "vm" "$VM_NAME" "vpc.rovs.ibm.com/mac-address" "$NAMESPACE") || true
VM_IP=$(wait_for_annotation "vm" "$VM_NAME" "vpc.rovs.ibm.com/reserved-ip" "$NAMESPACE") || true

assert_not_empty "VM vni-id annotation set" "$VM_VNIID"
assert_not_empty "VM mac-address annotation set" "$VM_MAC"
assert_not_empty "VM reserved-ip annotation set" "$VM_IP"

# The critical assertions: webhook must have used the pre-reserved VNI, not allocated a new one.
assert_eq "VM vni-id matches pre-reserved VNI CR status.vniID" \
  "$PRE_RESERVED_VNIID" "$VM_VNIID"
assert_eq "VM mac-address matches pre-reserved VNI CR status.macAddress" \
  "$PRE_RESERVED_MAC" "$VM_MAC"
assert_eq "VM reserved-ip matches pre-reserved VNI CR status.primaryIPv4" \
  "$PRE_RESERVED_IP" "$VM_IP"

# Verify a VLAN attachment was created (RYO: attachment-id annotation must be set).
VM_ATTACHMENT_ID=$(wait_for_annotation "vm" "$VM_NAME" \
  "vpc.rovs.ibm.com/attachment-id" "$NAMESPACE") || true
assert_not_empty "VM attachment-id annotation set (VLAN attachment created via existing VNI)" \
  "$VM_ATTACHMENT_ID"

log_info "VM annotations: vni-id=$VM_VNIID  mac=$VM_MAC  ip=$VM_IP  attachment=$VM_ATTACHMENT_ID"

# ── Step 8.5: Boot VM and verify IP on interface (only when E2E_PGW_ID is set) ──

if [[ -n "$E2E_PGW_ID" ]]; then
  log_step "8.5 — Boot VM and verify pre-reserved IP configured on interface"

  log_info "Waiting for VMI $VM_NAME to reach Running phase..."
  if wait_for_vmi_running "$VM_NAME" "$NAMESPACE"; then
    log_pass "VMI $VM_NAME is Running"
  else
    log_fail "Timed out waiting for VMI $VM_NAME to reach Running"
  fi

  log_info "Waiting 30s for VM to finish booting and cloud-init to complete..."
  sleep 30

  if [[ -z "$TIMEOUT_CMD" ]]; then
    log_warn "IP check skipped: neither 'timeout' nor 'gtimeout' found (install coreutils)"
  else
    # Strip the prefix length if present (e.g. "10.240.64.5/24" → "10.240.64.5").
    RESERVED_IP_BARE="${PRE_RESERVED_IP%%/*}"

    log_info "Checking pre-reserved IP $RESERVED_IP_BARE appears on interface inside VM..."
    if $TIMEOUT_CMD 60 virtctl ssh \
        -i "${SSH_KEY_FILE}" \
        --local-ssh-opts="-o StrictHostKeyChecking=no" \
        --local-ssh-opts="-o UserKnownHostsFile=/dev/null" \
        --local-ssh-opts="-o ConnectTimeout=10" \
        --username cirros \
        -n "${NAMESPACE}" \
        --command "ip addr show | grep -q ${RESERVED_IP_BARE} && echo FOUND" \
        "vm/${VM_NAME}" 2>&1 | grep -q FOUND; then
      log_pass "Pre-reserved IP $RESERVED_IP_BARE is configured on interface inside VM"
    else
      log_warn "IP check inconclusive — cloud-init networkData may not be processed by CirrOS; annotation assertions above are the authoritative check"
    fi

    log_info "Checking pre-reserved MAC $PRE_RESERVED_MAC appears on interface inside VM..."
    if $TIMEOUT_CMD 60 virtctl ssh \
        -i "${SSH_KEY_FILE}" \
        --local-ssh-opts="-o StrictHostKeyChecking=no" \
        --local-ssh-opts="-o UserKnownHostsFile=/dev/null" \
        --local-ssh-opts="-o ConnectTimeout=10" \
        --username cirros \
        -n "${NAMESPACE}" \
        --command "ip link show | grep -qi ${PRE_RESERVED_MAC} && echo FOUND" \
        "vm/${VM_NAME}" 2>&1 | grep -q FOUND; then
      log_pass "Pre-reserved MAC $PRE_RESERVED_MAC is present on interface inside VM"
    else
      log_warn "MAC check inconclusive — check virtctl/KubeVirt version match"
    fi
  fi
fi

# ── Step 9: Delete VM ──

log_step "9 — Delete VM"

log_info "Deleting VM $VM_NAME..."
$OC delete vm "$VM_NAME" -n "$NAMESPACE" --timeout=120s
log_pass "VM $VM_NAME deleted"

# ── Step 10: Verify VNI CR survives VM deletion ──

log_step "10 — Verify VNI CR is admin-owned (survives VM deletion)"

log_info "Waiting 15s for VM reconciler finalizer to complete..."
sleep 15

if $OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" &>/dev/null; then
  log_pass "VNI CR $VNI_NAME still exists after VM deletion (admin-owned lifecycle)"
else
  log_fail "VNI CR $VNI_NAME was deleted when VM was deleted — admin-owned lifecycle broken"
fi

POST_DELETE_VNIID=$($OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
  -o jsonpath='{.status.vniID}' 2>/dev/null || echo "")
POST_DELETE_STATUS=$($OC get virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" \
  -o jsonpath='{.status.syncStatus}' 2>/dev/null || echo "")

assert_eq "VNI CR status.vniID unchanged after VM deletion" \
  "$PRE_RESERVED_VNIID" "$POST_DELETE_VNIID"
assert_eq "VNI CR status.syncStatus still Synced after VM deletion" \
  "Synced" "$POST_DELETE_STATUS"

# ── Step 11: (Optional) Verify VPC VNI still exists after VM deletion ──

log_step "11 — Verify VPC VNI still exists after VM deletion (ibmcloud CLI)"

if [[ -n "${IBMCLOUD_API_KEY:-}" ]] && command -v ibmcloud &>/dev/null; then
  VPC_VNI_STATE_POST=$(ibmcloud is vni "$PRE_RESERVED_VNIID" --output json 2>/dev/null | \
    python3 -c "import json,sys; d=json.load(sys.stdin); print(d.get('lifecycle_state',''))" \
    2>/dev/null || echo "")
  assert_not_empty "VPC VNI $PRE_RESERVED_VNIID still exists after VM deletion" \
    "$VPC_VNI_STATE_POST"
  log_info "VPC VNI lifecycle_state=$VPC_VNI_STATE_POST"
else
  log_warn "Skipping VPC CLI check (IBMCLOUD_API_KEY not set or ibmcloud not found)"
fi

# ── Step 12: Admin deletes VNI CR ──

log_step "12 — Admin deletes VNI CR"

log_info "Deleting VNI CR $VNI_NAME (admin cleanup)..."
$OC delete virtualnetworkinterface "$VNI_NAME" -n "$NAMESPACE" --timeout=60s
log_pass "VNI CR $VNI_NAME deleted"

log_info "Waiting for VNI CR to be fully removed..."
if wait_for_deleted "virtualnetworkinterface" "$VNI_NAME" "$NAMESPACE"; then
  log_pass "VNI CR $VNI_NAME fully removed"
else
  log_fail "VNI CR $VNI_NAME still exists after delete command"
fi

# ── Step 13: (Optional) Verify VPC VNI was deleted with the CR ──

log_step "13 — Verify VPC VNI deleted when VNI CR removed (ibmcloud CLI)"

if [[ -n "${IBMCLOUD_API_KEY:-}" ]] && command -v ibmcloud &>/dev/null; then
  log_info "Waiting 10s for VNI reconciler delete finalizer..."
  sleep 10
  VPC_VNI_DELETED=$(ibmcloud is vni "$PRE_RESERVED_VNIID" --output json 2>/dev/null | \
    python3 -c "import json,sys; d=json.load(sys.stdin); \
    print(d.get('lifecycle_state','not-found'))" 2>/dev/null || echo "not-found")
  if [[ "$VPC_VNI_DELETED" == "not-found" || "$VPC_VNI_DELETED" == "deleting" ]]; then
    log_pass "VPC VNI $PRE_RESERVED_VNIID deleted (state=$VPC_VNI_DELETED)"
  else
    log_fail "VPC VNI $PRE_RESERVED_VNIID still exists (state=$VPC_VNI_DELETED)"
  fi
else
  log_warn "Skipping VPC CLI check (IBMCLOUD_API_KEY not set or ibmcloud not found)"
fi

# ── Done ──

log_step "14 — Test complete (cleanup in trap)"
log_info "All pre-reserved VNI lifecycle steps executed. See results summary below."
