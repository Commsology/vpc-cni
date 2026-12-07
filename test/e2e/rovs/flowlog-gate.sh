#!/bin/bash
# Gate test for flow monitoring (roadmap proof 3, spec T19 test 5):
# do VPC flow logs record traffic of VMs on a ROVS LocalNet subnet?
#
#   CTX=<cluster>/<id>/admin VPC_ID=… RG_ID=… PGW_ID=… COS_INSTANCE_ID=… test/e2e/rovs/flowlog-gate.sh [up|check|down|all]
#
# Everything it creates is named fl-proof or flowproof: a new LocalNet with two
# VMs (fl-b calls fl-a on port 8080 every 2 minutes), one COS bucket, one IAM
# authorization limited to that bucket, and two flow log collectors (one on the
# subnet, one on fl-a's VNI). Not tested: ICMP, rejected flows, cost.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${CTX:?set CTX to the kube context}" "${VPC_ID:?}" "${RG_ID:?}" "${PGW_ID:?}" "${COS_INSTANCE_ID:?}"
NET=${NET:-10.250.3}
VLAN=${VLAN:-322}
REGION=${REGION:-eu-de}
NS=fl-proof
CUDN=fl-proof-vlan$VLAN
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/${CTX%%/*}}
mkdir -p "$WORK" && chmod 700 "$WORK"
STATE=$WORK/flowlog-state
[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -C fl-proof -f "$WORK/key"
E2E_PUBKEY=$(cat "$WORK/key.pub")

[ "$(oc config view -o jsonpath="{.contexts[?(@.name=='$CTX')].name}")" = "$CTX" ] || { echo "no context $CTX"; exit 2; }
DEFAULT_SG=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_security_group"]["id"])')
DEFAULT_ACL=$(ibmcloud is vpc "$VPC_ID" --output json | python3 -c 'import json,sys;print(json.load(sys.stdin)["default_network_acl"]["id"])')
export DEFAULT_SG DEFAULT_ACL E2E_PUBKEY

NET_REF="    - {name: vpcnet, cudnRef: $CUDN}"
jget() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
on_node() { awk -v n="$1" '/^        domain:$/ {print "        nodeSelector: {kubernetes.io/hostname: " n "}"} {print}'; }
web_unit() {
  cat <<'EOT'
                  - [mkdir, -p, /srv/www]
                  - [sh, -c, 'echo fl-proof > /srv/www/index.html']
                  - [sh, -c, 'printf "[Unit]\\nAfter=network-online.target\\n[Service]\\nExecStart=/usr/bin/python3 -m http.server 8080 --directory /srv/www --bind 0.0.0.0\\nRestart=always\\n[Install]\\nWantedBy=multi-user.target\\n" > /etc/systemd/system/fl-web.service']
                  - [systemctl, daemon-reload]
                  - [systemctl, enable, --now, fl-web.service]
EOT
}
save() { echo "$1=${!1}" >> "$STATE"; }
load() { [ -f "$STATE" ] && . "$STATE"; }

up() {
  : > "$STATE"
  local clash
  clash=$(ibmcloud is subnets --output json | python3 -c "import json,sys,ipaddress as i;m=i.ip_network('$NET.0/26');print(' '.join(s['name'] for s in json.load(sys.stdin) if m.overlaps(i.ip_network(s['ipv4_cidr_block']))))")
  [ -z "$clash" ] || { echo "$NET.0/26 overlaps existing subnet: $clash"; exit 2; }
  local nodes; nodes=($(k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'))
  [ "${#nodes[@]}" -ge 2 ] || { echo "need two worker nodes"; exit 2; }

  BUCKET=rovs-flowproof-$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 8); save BUCKET
  ibmcloud cos bucket-create --bucket "$BUCKET" --ibm-service-instance-id "$COS_INSTANCE_ID" --region "$REGION" >/dev/null || { echo "bucket create failed"; exit 1; }
  AUTH=$(ibmcloud iam authorization-policy-create is cloud-object-storage Writer \
    --source-resource-type flow-log-collector --source-service-account "$(ibmcloud account show --output json | jget "d['account_id'] if 'account_id' in d else d['metadata']['guid']")" \
    --target-service-instance-id "$COS_INSTANCE_ID" --target-resource-type bucket --target-resource "$BUCKET" --output json | jget "d['id']") || { echo "authorization failed"; exit 1; }
  save AUTH

  { ns $NS; echo ---; localnet_cudn $CUDN $NS $VLAN "$NET.0/26"; } | k apply -f - >/dev/null
  wait_for 600 sh -c "oc --context '$CTX' get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\\.rovs\\.ibm\\.com/subnet-status}' | grep -qx available" || { echo "subnet never became available"; exit 1; }
  vm fl-a $NS "$NET_REF" "" "" "$(web_unit)" | on_node "${nodes[0]}" | k apply -f - >/dev/null
  wait_for 1200 sh -c "ip=\$(oc --context '$CTX' -n $NS get vvm fl-a -o jsonpath='{.status.networks[0].ip}'); [ -n \"\$ip\" ] && [ \"\$ip\" != 0.0.0.0 ]" || { echo "fl-a has no IP"; exit 1; }
  IP_A=$(k -n $NS get vvm fl-a -o jsonpath='{.status.networks[0].ip}'); save IP_A
  vm fl-b $NS "$NET_REF" "$IP_A" "http://$IP_A:8080/" | on_node "${nodes[1]}" | k apply -f - >/dev/null
  wait_for 1200 sh -c "ip=\$(oc --context '$CTX' -n $NS get vvm fl-b -o jsonpath='{.status.networks[0].ip}'); [ -n \"\$ip\" ] && [ \"\$ip\" != 0.0.0.0 ]" || { echo "fl-b has no IP"; exit 1; }
  IP_B=$(k -n $NS get vvm fl-b -o jsonpath='{.status.networks[0].ip}'); save IP_B

  SUBNET_ID=$(k get clusteruserdefinednetwork $CUDN -o jsonpath='{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-id}')
  VNI_A=$(ibmcloud is virtual-network-interfaces --output json | jget "next(v['id'] for v in d if 'fl-proof-fl-a' in v['name'])")
  ibmcloud is flow-log-create --name fl-proof-subnet --bucket "$BUCKET" --target "$SUBNET_ID" --target-type subnet --active true --resource-group-id "$RG_ID" --output json >/dev/null || { echo "subnet collector failed"; exit 1; }
  ibmcloud is flow-log-create --name fl-proof-vni --bucket "$BUCKET" --target "$VNI_A" --target-type vni --active true --resource-group-id "$RG_ID" --output json >/dev/null || echo "vni collector failed (recorded, not fatal)"
  echo "bucket=$BUCKET a=$IP_A b=$IP_B subnet=$SUBNET_ID vni=$VNI_A"
}

objects_with() { # <ip>: count bucket objects that mention the address
  local n=0 key
  rm -rf "$WORK/fl-objs" && mkdir -p "$WORK/fl-objs"
  for key in $(ibmcloud cos objects --bucket "$BUCKET" --region "$REGION" --json 2>/dev/null | python3 -c "import json,sys;[print(o['Key']) for o in json.load(sys.stdin).get('Contents',[])]"); do
    ibmcloud cos object-get --bucket "$BUCKET" --key "$key" --region "$REGION" "$WORK/fl-objs/obj$n" >/dev/null 2>&1
    n=$((n+1))
  done
  grep -l -a -r "$1" "$WORK/fl-objs" 2>/dev/null | wc -l | tr -d ' '
}

run_checks() {
  load; : "${BUCKET:?run up first}"
  echo "bucket=$BUCKET a=$IP_A b=$IP_B"
  check "collectors active" sh -c "[ \"\$(ibmcloud is flow-logs --output json | python3 -c \"import json,sys;print(sum(1 for f in json.load(sys.stdin) if f['name'].startswith('fl-proof') and f['active']))\")\" -ge 1 ]"
  check "client fl-b reaches fl-a (traffic exists)" wait_for 900 has_probe $NS fl-b "http http://$IP_A:8080/ 200"
  echo "== waiting up to 30 minutes for flow log objects"
  check "bucket has objects" wait_for 1800 sh -c "[ \"\$(ibmcloud cos objects --bucket '$BUCKET' --region '$REGION' --json | python3 -c \"import json,sys;print(len(json.load(sys.stdin).get('Contents',[])))\")\" -gt 0 ]"
  local with_a with_b
  with_a=$(objects_with "$IP_A"); with_b=$(objects_with "$IP_B")
  echo "objects mentioning fl-a ($IP_A): $with_a; fl-b ($IP_B): $with_b"
  check "flow records name the VM addresses" sh -c "[ '$with_a' -gt 0 ] && [ '$with_b' -gt 0 ]"
  echo "== result: $PASSED passed, $FAILED failed"
  [ "$FAILED" = 0 ]
}

down() {
  load
  ibmcloud is flow-logs --output json | python3 -c "import json,sys;[print(f['id']) for f in json.load(sys.stdin) if f['name'].startswith('fl-proof')]" | while read -r id; do
    ibmcloud is flow-log-delete "$id" -f >/dev/null
  done
  [ -z "${AUTH:-}" ] || ibmcloud iam authorization-policy-delete "$AUTH" -f >/dev/null
  if [ -n "${BUCKET:-}" ]; then
    ibmcloud cos objects --bucket "$BUCKET" --region "$REGION" --json 2>/dev/null | python3 -c "import json,sys;[print(o['Key']) for o in json.load(sys.stdin).get('Contents',[])]" | while read -r key; do
      ibmcloud cos object-delete --bucket "$BUCKET" --key "$key" --region "$REGION" --force >/dev/null
    done
    ibmcloud cos bucket-delete --bucket "$BUCKET" --region "$REGION" --force >/dev/null
  fi
  k -n $NS delete vpcvirtualmachine --all --ignore-not-found --wait=true --timeout=600s
  wait_for 600 sh -c "[ -z \"\$(oc --context '$CTX' -n $NS get virtualnetworkinterface -o name 2>/dev/null)\" ]" || { echo "VNIs still present; not deleting the network"; exit 1; }
  k delete clusteruserdefinednetwork $CUDN --ignore-not-found --wait=true --timeout=600s
  k delete ns $NS --ignore-not-found --wait=true --timeout=300s
  echo "leftovers named fl-proof or flowproof:"
  ibmcloud is flow-logs --output json | python3 -c "import json,sys;[print('flow-log',f['name']) for f in json.load(sys.stdin) if 'fl-proof' in f['name']]"
  ibmcloud is virtual-network-interfaces --output json | python3 -c "import json,sys;[print('vni',v['name']) for v in json.load(sys.stdin) if 'fl-proof' in v['name']]"
  ibmcloud is subnets --output json | python3 -c "import json,sys;[print('subnet',s['name']) for s in json.load(sys.stdin) if 'fl-proof' in s['name']]"
  ibmcloud cos buckets 2>/dev/null | grep flowproof || true
}

case ${1:-all} in
  up) up ;;
  check) run_checks ;;
  down) down ;;
  all) up && run_checks; rc=$?; down; exit $rc ;;
  *) echo "usage: $0 [up|check|down|all]"; exit 2 ;;
esac
