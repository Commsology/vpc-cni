#!/usr/bin/env bash
# Read-only pre-check for the cross-team rules. Run it before deploying them.
#
#   export CTX=... CLUSTER_ID=... VPC_ID=... RG_ID=...   # as in README.md
#   test/e2e/rovs/precheck.sh | tee precheck.txt
#
# LIST lines name things an admin may want to tag. STOP lines mean the rollout
# must not go ahead. Exit 0 when there is no STOP line, 1 when there is one.
# It reads only: oc get, ibmcloud list/get, and one tag read. It logs in with the
# operator's own key in a private IBMCLOUD_HOME, so it sees what the operator sees.
set -uo pipefail
cd "$(dirname "$0")" && . ./lib.sh

: "${CTX:?}" "${CLUSTER_ID:?}" "${VPC_ID:?}" "${RG_ID:?}"
ZONE=${ZONE:-eu-de-3}
REGION=${REGION:-eu-de}
OPERATOR_NS=${OPERATOR_NS:-rovs-vpc-cni-lite}
TAGS_URL=https://tags.global-search-tagging.cloud.ibm.com/v3/tags # fixed: the IAM token is sent here
CLUSTER_TAG="rovs-cluster:$(echo "$CLUSTER_ID" | tr '[:upper:]' '[:lower:]')"
SEGMENT=$(echo "$CLUSTER_ID" | tr '[:upper:]' '[:lower:]' | sed 's/[^a-z0-9-]/-/g; s/^-*//; s/-*$//')
PREFIX="rovs-$SEGMENT-"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
# stop writes to a file because most checks run inside pipe loops (subshells).
list() { echo "LIST: $*"; }
stop() { echo "STOP: $*"; echo x >> "$WORK/stops"; }
# A private login, with the caller's plug-ins ("ibmcloud is" is one) but none of its credentials.
PLUGINS="${IBMCLOUD_HOME:-$HOME}/.bluemix/plugins"
export IBMCLOUD_HOME="$WORK/home"
mkdir -p "$IBMCLOUD_HOME/.bluemix"
cp -R "$PLUGINS" "$IBMCLOUD_HOME/.bluemix/plugins"

umask 077
if ! k -n "$OPERATOR_NS" get secret rovs-vpc-cni-lite-credentials -o jsonpath='{.data.IBMCLOUD_API_KEY}' \
  | base64 -d > "$WORK/key" || [ ! -s "$WORK/key" ]; then
  stop "cannot read the operator API key from the cluster"; exit 1
fi
if ! ibmcloud login --apikey @"$WORK/key" -r "$REGION" -q >/dev/null 2>&1; then
  stop "the operator API key cannot log in"; exit 1
fi
# The token goes in a private file, not on the curl command line where ps shows it.
echo "Authorization: $(ibmcloud iam oauth-tokens --output json | jq -r '.iam_token')" > "$WORK/auth"

# tags_of <crn>: the user tags on a resource, one per line. Fails when the tag read fails.
tags_of() {
  curl -sf -H @"$WORK/auth" -G "$TAGS_URL" \
    --data-urlencode "attached_to=$1" --data-urlencode tag_type=user --data-urlencode limit=1000 \
    | jq -r '.items[].name'
}
# is_ours <name> <crn>: generated name, or the cluster tag. Returns 2 when the tag read fails.
is_ours() {
  case "$1" in "$PREFIX"?*) return 0 ;; esac
  local tags
  tags=$(tags_of "$2") || return 2
  echo "$tags" | tr '[:upper:]' '[:lower:]' | tr -d ' ' | grep -qx "$CLUSTER_TAG"
}

# The tag read itself, on the VPC, with the operator's key.
VPC_CRN=$(ibmcloud is vpc "$VPC_ID" --output json | jq -r '.crn // empty')
if [ -z "$VPC_CRN" ]; then stop "the operator key cannot read VPC $VPC_ID"; exit 1; fi
if ! tags_of "$VPC_CRN" >/dev/null; then
  stop "the operator key cannot read tags (Global Tagging, attached_to=$VPC_CRN)"
fi

# ── LIST: things that will change behaviour for an admin ──

ibmcloud is floating-ips --resource-group-id "$RG_ID" --output json \
  | jq -r '.[] | select(.target == null) | [.id, .name, .crn] | @tsv' \
  | while IFS=$'\t' read -r id name crn; do
    is_ours "$name" "$crn"; rc=$?
    [ $rc = 1 ] && list "unbound floating IP $id ($name) has no cluster tag and no generated name; it leaves the console list. To keep it, tag it $CLUSTER_TAG."
    [ $rc = 2 ] && list "could not read tags of floating IP $id"
  done

ibmcloud is public-address-ranges --all-resource-groups --output json \
  | jq -r --arg vpc "$VPC_ID" '.[] | select(.vpc.id == $vpc) | [.id, .name, .crn] | @tsv' \
  | while IFS=$'\t' read -r id name crn; do
    is_ours "$name" "$crn"; rc=$?
    [ $rc = 1 ] && list "public address range $id ($name) has no cluster tag and no generated name; console delete will refuse it. To keep it manageable, tag it $CLUSTER_TAG."
    [ $rc = 2 ] && list "could not read tags of public address range $id"
  done

k get floatingips.vpc.rovs.ibm.com -A -o json \
  | jq -r '.items[] | select((.spec.name // "") != "" and (.status.createdName // "") == "" and (.status.adopted // false) == false) | "\(.metadata.namespace)/\(.metadata.name) (\(.spec.name))"' \
  | while read -r f; do list "FloatingIP $f has a custom spec.name and no recorded created name; its delete will leave the floating IP."; done

k get clusteruserdefinednetworks.k8s.ovn.org -o json 2>/dev/null \
  | jq -r '.items[] | select(.spec.network.topology == "Localnet" and (.metadata.annotations["vpc.rovs.ibm.com/subnet-adopted"] // "") != "true") | [.metadata.name, (.metadata.annotations["vpc.rovs.ibm.com/subnet-id"] // "")] | @tsv' \
  | while IFS=$'\t' read -r name sid; do
    [ -z "$sid" ] && continue
    sname=$(ibmcloud is subnet "$sid" --output json | jq -r '.name')
    case "$sname" in "rovs-$CLUSTER_ID-cudn-subnet-"?*) ;; *) list "LocalNet CUDN $name: subnet $sid is named $sname; its delete will leave the subnet." ;; esac
  done

# ── STOP: existing resources that the new rules would refuse ──

sg_in_vpc() { [ "$(ibmcloud is security-group "$1" --output json 2>/dev/null | jq -r '.vpc.id')" = "$VPC_ID" ]; }
subnet_ok() {
  local j; j=$(ibmcloud is subnet "$1" --output json 2>/dev/null) || return 1
  [ "$(echo "$j" | jq -r '.vpc.id')" = "$VPC_ID" ] && [ "$(echo "$j" | jq -r '.zone.name')" = "$ZONE" ]
}

k get vpcnetworkgateways.vpc.rovs.ibm.com -A -o json | jq -c '.items[]' | while read -r gw; do
  ns=$(echo "$gw" | jq -r '.metadata.namespace'); name=$(echo "$gw" | jq -r '.metadata.name'); who="gateway $ns/$name"
  par=$(echo "$gw" | jq -r '.spec.uplink.publicAddressRange.id // empty')
  if [ -n "$par" ]; then
    j=$(ibmcloud is public-address-range "$par" --output json 2>/dev/null)
    is_ours "" "$(echo "$j" | jq -r '.crn')"; rc=$?
    [ $rc != 0 ] && stop "$who names public address range $par, which is not tagged for this cluster (or unreadable)"
  fi
  fip=$(echo "$gw" | jq -r '.spec.uplink.floatingIP.id // empty')
  if [ -n "$fip" ]; then
    j=$(ibmcloud is floating-ip "$fip" --output json 2>/dev/null)
    is_ours "" "$(echo "$j" | jq -r '.crn')"; rc=$?
    [ $rc != 0 ] && stop "$who names floating IP $fip, which is not tagged for this cluster (or unreadable)"
  fi
  for sg in $(echo "$gw" | jq -r '.spec.uplink.securityGroupIDs[]?'); do
    sg_in_vpc "$sg" || stop "$who names security group $sg outside the VPC"
  done
  up=$(echo "$gw" | jq -r '.spec.uplink.namespace // empty')
  [ -n "$up" ] && [ "$up" != "$ns" ] && stop "$who has uplink.namespace $up, not its own namespace"
  echo "$gw" | jq -r '.spec.networks[]? | [.kind, .name, (.namespace // "")] | @tsv' | while IFS=$'\t' read -r kind nname nns; do
    [ -n "$nns" ] && [ "$nns" != "$ns" ] && stop "$who network $nname names namespace $nns, not its own namespace"
    if [ "$kind" != "UserDefinedNetwork" ]; then
      k -n "$ns" get network-attachment-definitions.k8s.cni.cncf.io "$nname" >/dev/null 2>&1 \
        || stop "$who network $nname has no network attachment in namespace $ns"
    fi
  done
done

k get vpcsubnets.vpc.rovs.ibm.com -A -o json | jq -c '.items[]' | while read -r s; do
  who="VPCSubnet $(echo "$s" | jq -r '"\(.metadata.namespace)/\(.metadata.name)"')"
  [ "$(echo "$s" | jq -r '.spec.vpcID')" != "$VPC_ID" ] && stop "$who has spec.vpcID outside this cluster's VPC"
  rg=$(echo "$s" | jq -r '.spec.resourceGroupID // empty'); [ -n "$rg" ] && [ "$rg" != "$RG_ID" ] && stop "$who has another resource group"
  cl=$(echo "$s" | jq -r '.spec.clusterID // empty'); [ -n "$cl" ] && [ "$cl" != "$CLUSTER_ID" ] && stop "$who has another cluster ID"
  acl=$(echo "$s" | jq -r '.spec.aclID // empty')
  if [ -n "$acl" ]; then
    [ "$(ibmcloud is network-acl "$acl" --output json 2>/dev/null | jq -r '.vpc.id')" = "$VPC_ID" ] || stop "$who has an ACL outside the VPC"
  fi
done

# node names and worker IDs, for the VNI workerID rule
WORKERS=$(k get nodes -o json | jq -r '.items[] | .metadata.name, (.metadata.labels["ibm-cloud.kubernetes.io/worker-id"] // empty)')

k get virtualnetworkinterfaces.vpc.rovs.ibm.com -A -o json | jq -c '.items[]' | while read -r v; do
  ns=$(echo "$v" | jq -r '.metadata.namespace'); who="VNI $ns/$(echo "$v" | jq -r '.metadata.name')"
  sid=$(echo "$v" | jq -r '.spec.subnetID // empty')
  if [ -z "$sid" ]; then
    ref=$(echo "$v" | jq -r '.spec.subnetRef // empty')
    sid=$(k -n "$ns" get vpcsubnets.vpc.rovs.ibm.com "$ref" -o jsonpath='{.status.subnetID}' 2>/dev/null)
  fi
  [ -n "$sid" ] && ! subnet_ok "$sid" && stop "$who uses subnet $sid outside this VPC and zone"
  for sg in $(echo "$v" | jq -r '.spec.securityGroupIDs[]?'); do sg_in_vpc "$sg" || stop "$who names security group $sg outside the VPC"; done
  cl=$(echo "$v" | jq -r '.spec.clusterID // empty'); [ -n "$cl" ] && [ "$cl" != "$CLUSTER_ID" ] && stop "$who has another cluster ID"
  w=$(echo "$v" | jq -r '.spec.workerID // empty')
  [ -n "$w" ] && ! echo "$WORKERS" | grep -qx "$w" && stop "$who pins workerID $w, which is not a worker of this cluster"
done

k get floatingips.vpc.rovs.ibm.com -A -o json | jq -c '.items[]' | while read -r f; do
  ns=$(echo "$f" | jq -r '.metadata.namespace'); who="FloatingIP $ns/$(echo "$f" | jq -r '.metadata.name')"
  vid=$(echo "$f" | jq -r '.spec.vniID // empty')
  if [ -z "$vid" ]; then
    ref=$(echo "$f" | jq -r '.spec.vniRef // empty')
    vid=$(k -n "$ns" get virtualnetworkinterfaces.vpc.rovs.ibm.com "$ref" -o jsonpath='{.status.vniID}' 2>/dev/null)
  fi
  [ -z "$vid" ] && continue
  sid=$(ibmcloud is virtual-network-interface "$vid" --output json 2>/dev/null | jq -r '.subnet.id // empty')
  { [ -n "$sid" ] && subnet_ok "$sid"; } || stop "$who binds VNI $vid, which is not in this VPC"
done

k get vpcvirtualmachines.vpc.rovs.ibm.com -A -o json | jq -r '.items[] | . as $v | .spec.networks | to_entries[] | .key as $i | .value.securityGroups[]? | [$v.metadata.namespace, $v.metadata.name, ($i|tostring), .] | @tsv' \
  | while IFS=$'\t' read -r ns name i sg; do
    sg_in_vpc "$sg" || stop "VPCVirtualMachine $ns/$name network $i names security group $sg outside the VPC"
  done

[ ! -s "$WORK/stops" ]
