#!/bin/bash
# Scenario T18: tenants step one (docs/superpowers/plans/archive/2026-10-19-tenants-step-one.md).
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/tenants.sh [up|check|down|all]
#
# Everything it creates is named nrt-e2e-t18*. Two tenants over two namespaces,
# one LocalNet network and two security groups. Checks T18b to T18h need the
# tenant build deployed (Tenant CRD applied, operator and BFF rebuilt). T18a
# (no-tenant mode) is `run.sh check` staying 38/38; run it separately.
# Not tested here: the Activity Tracker view of a refused create.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}"
NET=${NET:-10.250.3}
VLAN=${VLAN:-330}
ZONE=${ZONE:-eu-de-3}
APP=${APP_NS:-rovs-vpc-cni-lite}
PORT=${PORT:-18444}
NSA=nrt-e2e-t18a
NSB=nrt-e2e-t18b
CUDN=nrt-e2e-t18-vlan$VLAN
TA=nrt-e2e-t18a
TB=nrt-e2e-t18b
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C t18 -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_SG DEFAULT_ACL PGW_ID  # read by localnet_cudn in lib.sh

sg_id() { ibmcloud is security-groups --output json | python3 -c "import json,sys;print(next((s['id'] for s in json.load(sys.stdin) if s['name']=='$1'),''))"; }
net_ref() { echo "    - {name: vpcnet, cudnRef: $CUDN, securityGroups: [$1], floatingIP: $2}"; }

tenant() { # <name> <namespace> <sg> <quota yaml> <dryRun> [network]  (a network may belong to one tenant only)
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: Tenant
metadata:
  name: $1
spec:
  namespaces: [$2]
  dryRun: $5
  allow:
    networks: [${6:-}]
    securityGroupIDs: [$3]
  quota: {$4}
EOF
}

phase() { k -n "$1" get vvm "$2" -o jsonpath='{.status.phase}'; }
reason() { k -n "$1" get vvm "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].reason}'; }
message() { k -n "$1" get vvm "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'; }
is_phase() { [ "$(phase "$1" "$2")" = "$3" ]; }
fip_count() { ibmcloud is floating-ips --output json | python3 -c "import json,sys;print(sum(1 for f in json.load(sys.stdin) if '$1' in f['name']))"; }
# Counts what the operator sees: its service ID reads only its own resource group.
zone_fips() { ibmcloud is floating-ips --output json | python3 -c "import json,sys;print(sum(1 for f in json.load(sys.stdin) if f['zone']['name']=='$ZONE' and f['resource_group']['id']=='$RG_ID'))"; }
vni_named() { ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;print(sum(1 for v in json.load(sys.stdin) if '$1' in v['name']))"; }
# tags_of <crn>: the user tags on a resource, one per line (the CLI has no per-resource tag read).
tags_of() {
  ibmcloud iam oauth-tokens --output json | python3 -c 'import json,sys;print("Authorization: "+json.load(sys.stdin)["iam_token"])' > "$TAGHDR"
  curl -sf -H @"$TAGHDR" -G https://tags.global-search-tagging.cloud.ibm.com/v3/tags \
    --data-urlencode "attached_to=$1" --data-urlencode tag_type=user --data-urlencode limit=1000 \
    | python3 -c 'import json,sys;print("\n".join(t["name"] for t in json.load(sys.stdin)["items"]))'
}
TAGHDR=$(mktemp); export TAGHDR; trap 'rm -f "$TAGHDR"' EXIT
export -f tags_of

up() {
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$NET.0/26');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$NET.0/26 overlaps existing subnet: $clash"; exit 2; }
  for s in sga sgb; do
    [ -n "$(sg_id nrt-e2e-t18-$s)" ] || ibmcloud is security-group-create nrt-e2e-t18-$s "$VPC_ID" --resource-group-id "$RG_ID" >/dev/null
  done
  # localnet_cudn quotes one namespace; the closing and opening quotes here make it two.
  { ns $NSA; echo ---; ns $NSB; echo ---
    localnet_cudn $CUDN "$NSA\", \"$NSB" $VLAN "$NET.0/26"
  } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  SGA=$(sg_id nrt-e2e-t18-sga); SGB=$(sg_id nrt-e2e-t18-sgb)
  # Tenant A starts in dry run, as the plan asks: check it, then enforce.
  tenant $TA $NSA "$SGA" "floatingIPs: 1" true $CUDN
  tenant $TB $NSB "$SGB" "floatingIPs: 1" false
  echo "tenants $TA (dry run) and $TB created; sga=$SGA sgb=$SGB"
}

run_checks() {
  SGA=$(sg_id nrt-e2e-t18-sga); SGB=$(sg_id nrt-e2e-t18-sgb)
  [ -n "$SGA" ] && [ -n "$SGB" ] || { echo "run up first"; exit 2; }

  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
  PF=$!
  HDR=$(mktemp -d); chmod 700 "$HDR"
  trap 'kill $PF 2>/dev/null; rm -rf "$HDR"; k delete clusterrolebinding nrt-e2e-t18-admin >/dev/null 2>&1; k -n $APP delete sa nrt-e2e-t18-admin >/dev/null 2>&1' RETURN
  k -n "$APP" create sa nrt-e2e-t18-admin >/dev/null 2>&1
  k create clusterrolebinding nrt-e2e-t18-admin --clusterrole=rovs-vpc-cni-lite-admin --serviceaccount=$APP:nrt-e2e-t18-admin >/dev/null 2>&1
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n $APP create token nrt-e2e-t18-admin --duration=60m)" > "$HDR/admin" )
  sleep 4
  bff() { # <method> <path> [json]: body, then the HTTP status on the last line
    local args=(-sk -w '\n%{http_code}' --max-time 30 -X "$1" -H "@$HDR/admin")
    [ -n "${3:-}" ] && args+=(-H 'Content-Type: application/json' -d "$3")
    local out; out=$(curl "${args[@]}" "https://localhost:$PORT/api/v1$2")
    [ -z "${T18_TRACE:-}" ] || echo "  bff $1 $2 ${3:-} -> $(printf '%s' "$out" | tr '\n' ' ' | cut -c1-300)" >&2
    printf '%s' "$out"
  }
  status_of() { tail -1; }

  echo "== T18b dry run enforces nothing"
  vm t18a-dry $NSA "$(net_ref "$SGB" false)" "" "" | k apply -f - >/dev/null
  check "T18b would-refuse lists the VM naming sgb" wait_for 300 sh -c "oc --context '$CTX' get tenant $TA -o jsonpath='{.status.wouldRefuse}' | grep -q 'may not use security group $SGB'"
  check "T18b the VM still gets its interface" wait_for 900 sh -c "[ -n \"\$(oc --context '$CTX' -n $NSA get vvm t18a-dry -o jsonpath='{.status.networks[0].vniName}')\" ]"
  k -n $NSA delete vpcvirtualmachine t18a-dry --wait=true --timeout=600s >/dev/null
  k patch tenant $TA --type merge -p '{"spec":{"dryRun":false}}' >/dev/null

  echo "== T18c quota: one floating IP"
  vm t18a-vm1 $NSA "$(net_ref "$SGA" true)" "" "" | k apply -f - >/dev/null
  check "T18c vm1 reaches Ready" wait_for 1500 is_phase $NSA t18a-vm1 Ready
  vm t18a-vm2 $NSA "$(net_ref "$SGA" true)" "" "" | k apply -f - >/dev/null
  check "T18c vm2 is Pending, QuotaExceeded" wait_for 300 sh -c "[ \"\$(oc --context '$CTX' -n $NSA get vvm t18a-vm2 -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].reason}')\" = QuotaExceeded ]"
  check "T18c message is 'QuotaExceeded: floatingIPs 1/1'" sh -c "[ \"\$(oc --context '$CTX' -n $NSA get vvm t18a-vm2 -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].message}')\" = 'QuotaExceeded: floatingIPs 1/1' ]"
  check "T18c no floating IP exists for vm2" sh -c "[ \"\$(ibmcloud is floating-ips --output json | python3 -c \"import json,sys;print(sum(1 for f in json.load(sys.stdin) if 't18a-vm2' in f['name']))\")\" = 0 ]"
  k patch tenant $TA --type merge -p '{"spec":{"quota":{"floatingIPs":2}}}' >/dev/null
  check "T18c vm2 reaches Ready after the quota is raised" wait_for 1800 is_phase $NSA t18a-vm2 Ready

  echo "== T18d not allowed"
  vm t18a-bad $NSA "$(net_ref "$SGB" false)" "" "" | k apply -f - >/dev/null
  check "T18d bad VM is Failed, NotAllowed" wait_for 300 sh -c "[ \"\$(oc --context '$CTX' -n $NSA get vvm t18a-bad -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].reason}')\" = NotAllowed ]"
  check "T18d no interface was made for it" sh -c "[ \"\$(ibmcloud is virtual-network-interfaces --output json | python3 -c \"import json,sys;print(sum(1 for v in json.load(sys.stdin) if 't18a-bad' in v['name']))\")\" = 0 ]"
  k -n $NSA delete vpcvirtualmachine t18a-bad --wait=true --timeout=600s >/dev/null

  echo "== T18e tags"
  VNI1=$(k -n $NSA get vni t18a-vm1-vpcnet -o jsonpath='{.status.vniID}')
  FIP1=$(k -n $NSA get floatingip t18a-vm1-vpcnet-fip -o jsonpath='{.status.fipID}')
  VNI_CRN=$(ibmcloud is virtual-network-interface "$VNI1" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["crn"])')
  FIP_CRN=$(ibmcloud is floating-ip "$FIP1" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["crn"])')
  echo "  vni tags: $(tags_of "$VNI_CRN" | tr '\n' ' ')"; echo "  fip tags: $(tags_of "$FIP_CRN" | tr '\n' ' ')"
  check "T18e vm1's VNI carries rovs-tenant:$TA"            bash -c "tags_of '$VNI_CRN' | grep -q 'rovs-tenant:$TA'"
  check "T18e vm1's floating IP carries rovs-tenant:$TA"    bash -c "tags_of '$FIP_CRN' | grep -q 'rovs-tenant:$TA'"

  echo "== T18f console-made addresses"
  R=$(bff POST /floating-ips "{\"name\":\"nrt-e2e-t18-console-b\",\"zone\":\"$ZONE\",\"tenant\":\"$TB\"}")
  CB=$(printf '%s\n' "$R" | sed '$d' | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])' 2>/dev/null)
  check "T18f create with tenant returns 201" [ "$(printf '%s\n' "$R" | status_of)" = 201 ]
  CB_CRN=$(ibmcloud is floating-ip "$CB" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["crn"])')
  check "T18f it carries both the cluster tag and the tenant tag" bash -c "tags_of '$CB_CRN' | grep -q 'rovs-tenant:$TB' && tags_of '$CB_CRN' | grep -q 'rovs-cluster:'"
  R=$(bff POST /floating-ips "{\"name\":\"nrt-e2e-t18-console-a\",\"zone\":\"$ZONE\"}")
  CA=$(printf '%s\n' "$R" | sed '$d' | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])' 2>/dev/null)
  BODY="{\"name\":\"nrt-e2e-t18-x\",\"zone\":\"$ZONE\",\"tenant\":\"no-such\"}"
  S=$(bff POST /floating-ips "$BODY" | status_of)
  check "T18f an unknown tenant is refused with 400" [ "$S" = 400 ]
  BODY="{\"kind\":\"floatingIP\",\"id\":\"$CA\"}"
  S=$(bff POST /tenants/$TA/assign "$BODY" | status_of)
  check "T18f assign tags the untagged address" [ "$S" = 204 ]
  CA_CRN=$(ibmcloud is floating-ip "$CA" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["crn"])')
  check "T18f the assigned address carries rovs-tenant:$TA" bash -c "tags_of '$CA_CRN' | grep -q 'rovs-tenant:$TA'"
  BODY="{\"kind\":\"floatingIP\",\"id\":\"$CB\"}"
  S=$(bff POST /tenants/$TA/assign "$BODY" | status_of)
  check "T18f assigning an address of another tenant is 409" [ "$S" = 409 ]

  echo "== T18g account limit (simulated)"
  USE=$(zone_fips)
  k -n "$APP" set env deploy/rovs-vpc-cni-lite "VPC_ACCOUNT_LIMITS=floatingIPsPerZone=$USE" >/dev/null
  k -n "$APP" rollout status deploy/rovs-vpc-cni-lite --timeout=300s >/dev/null
  k patch tenant $TA --type merge -p '{"spec":{"allow":{"networks":[]}}}' >/dev/null
  k patch tenant $TB --type merge -p "{\"spec\":{\"allow\":{\"networks\":[\"$CUDN\"]},\"quota\":{\"floatingIPs\":null}}}" >/dev/null
  vm t18b-vm1 $NSB "$(net_ref "$SGB" true)" "" "" | k apply -f - >/dev/null
  check "T18g a floating IP past the account limit waits with AccountLimit" wait_for 300 sh -c "[ \"\$(oc --context '$CTX' -n $NSB get vvm t18b-vm1 -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].reason}')\" = AccountLimit ]"
  k -n "$APP" set env deploy/rovs-vpc-cni-lite VPC_ACCOUNT_LIMITS- >/dev/null
  k -n "$APP" rollout status deploy/rovs-vpc-cni-lite --timeout=300s >/dev/null
  k -n $NSB delete vpcvirtualmachine t18b-vm1 --wait=true --timeout=600s >/dev/null

  echo "== T18h deleting a tenant deletes nothing"
  BEFORE="$(k get vvm,vni,floatingip -A -o name | grep -c nrt-e2e-t18) $(fip_count t18a) $(vni_named t18a)"
  k delete tenant $TA >/dev/null
  sleep 20
  AFTER="$(k get vvm,vni,floatingip -A -o name | grep -c nrt-e2e-t18) $(fip_count t18a) $(vni_named t18a)"
  check "T18h counts before and after are equal ($BEFORE)" [ "$BEFORE" = "$AFTER" ]
  check "T18h vm1 stays Ready" is_phase $NSA t18a-vm1 Ready
  sleep 65 # the unassigned list is cached for 60 s
  check "T18h the console-made address shows as orphaned" sh -c "curl -sk -H '@$HDR/admin' https://localhost:$PORT/api/v1/tenants/unassigned | grep -q '\"orphaned\":true'"

  echo "== T18i an orphaned address can go to another tenant"
  BODY="{\"kind\":\"floatingIP\",\"id\":\"$CA\"}"
  S=$(bff POST /tenants/$TB/assign "$BODY" | status_of)
  check "T18i assigning the orphaned address to a live tenant is 204" [ "$S" = 204 ]
  check "T18i it now carries rovs-tenant:$TB" bash -c "tags_of '$CA_CRN' | grep -q 'rovs-tenant:$TB'"
  check "T18i it no longer carries rovs-tenant:$TA" bash -c "! tags_of '$CA_CRN' | grep -q 'rovs-tenant:$TA'"

  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  k delete tenant $TA $TB --ignore-not-found >/dev/null
  for n in $NSA $NSB; do
    k -n $n delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  done
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NSA get virtualnetworkinterface -o name 2>/dev/null)\$(oc --context '$CTX' -n $NSB get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the network"; exit 1; }
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=600s
  k delete ns $NSA $NSB --ignore-not-found --wait=true --timeout=300s
  # console-made test addresses
  ibmcloud is floating-ips --output json | python3 -c "import json,sys;[print(f['id']) for f in json.load(sys.stdin) if f['name'].startswith('nrt-e2e-t18')]" | while read -r id; do
    ibmcloud is floating-ip-release "$id" -f >/dev/null
  done
  for s in sga sgb; do
    id=$(sg_id nrt-e2e-t18-$s); [ -n "$id" ] && ibmcloud is security-group-delete "$id" -f >/dev/null
  done
  echo "leftovers named nrt-e2e-t18:"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print(v['name'],v['id']) for v in json.load(sys.stdin) if 'nrt-e2e-t18' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys;[print(s['name'],s['id']) for s in json.load(sys.stdin) if 'nrt-e2e-t18' in s['name']]"
  echo "resources still tagged for the test tenants (expect none):"
  for t in $TA $TB; do ibmcloud resource search "tags:\"rovs-tenant:$t\"" --output json 2>/dev/null | python3 -c "import json,sys;d=json.load(sys.stdin);[print(i.get('crn')) for i in d.get('items',[])]"; done
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
