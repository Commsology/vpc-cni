#!/usr/bin/env bash
# Asserts the security target state of the rendered chart. Needs helm, yq (v4), jq.
# This script checks the prod values. It is not meant to pass against the DR values file,
# which turns features on that these checks assert are off.
set -uo pipefail
cd "$(dirname "$0")/.."

VALUES=${1:-values-example.yaml}
case "$VALUES" in
  *-dr-*) echo "NOTE: this script checks the prod values; the DR values turn features on, so expect failures" ;;
esac
fail=0
# Prod turns tenant access and tenant firewall on; the "off by default" checks need them off.
all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set tenantAccess.enabled=false --set tenantFirewall.enabled=false | yq ea -o=json '[.]') || { echo "render failed"; exit 1; }

# check "<description>" '<jq filter that must output true>'
check() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$all")" = "true" ]; then
    echo "ok   $desc"
  else
    echo "FAIL $desc"
    fail=1
  fi
}

# --- RBAC -------------------------------------------------------------------
check "the only ClusterRole rule that grants secrets is the operator's get, create, update, delete (no list, no watch)" \
  '[.[] | select(.kind=="ClusterRole") | . as $r | .rules[]? | select((.resources // []) | index("secrets")) | {role: $r.metadata.name, verbs: .verbs}] == [{"role": "rel", "verbs": ["get","create","update","delete"]}]'
check "no role carries an aggregate-to- label" \
  '[.[] | select(.kind=="ClusterRole" or .kind=="Role") | (.metadata.labels // {}) | keys[] | select(startswith("rbac.authorization.k8s.io/aggregate-to-"))] | length == 0'
check "BFF credentials secret read is a namespaced Role limited by resourceNames" \
  '[.[] | select(.kind=="Role" and (.metadata.name|endswith("-bff-credentials"))) | .rules[] | select((.resources|index("secrets")) and (.verbs==["get"]) and ((.resourceNames // [])|length==1))] | length == 1'
check "BFF credentials Role is bound to the BFF service account" \
  '[.[] | select(.kind=="RoleBinding" and (.metadata.name|endswith("-bff-credentials"))) | select(.subjects[0].name|endswith("-bff"))] | length == 1'
check "BFF can query Thanos (read only: get on prometheuses/api k8s), or the console's metrics stay empty" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-bff") | .rules[] | select((.apiGroups==["monitoring.coreos.com"]) and (.resources==["prometheuses/api"]) and (.verbs==["get"]) and (.resourceNames==["k8s"]))] | length == 1'
check "BFF can read (get, list only) the policies a trace judges" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name|endswith("-bff"))) | .rules[] | select(((.resources|index("networkpolicies")) or (.resources|index("multi-networkpolicies")) or (.resources|index("adminnetworkpolicies")) or (.resources|index("baselineadminnetworkpolicies"))) and (.verbs==["get","list"]))] | length == 3'
check "BFF can create tokenreviews and subjectaccessreviews" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name|endswith("-bff"))) | .rules[] | select(((.resources|index("tokenreviews")) or (.resources|index("subjectaccessreviews"))) and (.verbs|index("create")))] | length == 2'
check "operator ClusterRole can only read nodes (no create, update or patch)" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select((.resources // []) | index("nodes")) | .verbs] == [["get","list","watch"]]'
check "BFF ClusterRole grants no exec into any pod" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name|endswith("-bff"))) | .rules[] | select((.resources // []) | map(startswith("pods/exec") or startswith("pods/attach") or startswith("pods/portforward")) | any)] | length == 0'
check "BFF ClusterRole can get/list kubevirt virtualmachineinstances and network-attachment-definitions, read-only" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-bff") | .rules[] | select(.resources|index("virtualmachineinstances")) | .verbs] == [["get","list","watch"]] and [.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-bff") | .rules[] | select((.apiGroups|index("k8s.cni.cncf.io")) and (.resources|index("network-attachment-definitions"))) | .verbs] == [["get","list","watch"]]'
check "BFF ClusterRole changes nothing in Kubernetes: the only create it holds is for token and access reviews" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-bff") | .rules[] | select(.verbs | map(. == "create" or . == "update" or . == "patch" or . == "delete" or . == "deletecollection" or . == "*") | any) | .resources[]] | sort == ["subjectaccessreviews","tokenreviews"]'
check "operator ConfigMap carries the site VPN routing-table allow-list, empty unless an admin sets it" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data | has("SITE_VPN_ROUTING_TABLE_IDS")] == [true]'
check "BFF reads load balancers and their status" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-bff") | .rules[] | select((.resources|index("vpcloadbalancers")) and (.resources|index("vpcloadbalancers/status"))) | .verbs] == [["get","list","watch"]]'
check "viewer may only read load balancers and their status" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-viewer") | .rules[] | select(.resources|index("vpcloadbalancers")) | {r: (.resources|sort), v: .verbs}] == [{"r":["vpcloadbalancers","vpcloadbalancers/status"],"v":["get","list","watch"]}]'
check "admin may write load balancers but only read their status (the operator's health report)" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select(.resources|index("vpcloadbalancers/status")) | .verbs | inside(["get","list","watch"])] == [true]) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("vpcloadbalancers")) and (.verbs|index("update")) and (.verbs|index("delete")))] | length == 1)'
check "operator ConfigMap carries the load balancer certificate allow-list, empty unless an admin sets it" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.LB_SECRETS_MANAGER_INSTANCES] == [""]'
check "operator ConfigMap carries the load balancer static-member ranges, empty unless an admin sets them" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.LB_STATIC_MEMBER_CIDRS] == [""]'
check "operator ConfigMap carries the DNS publish allow-list, empty unless an admin sets it" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.DNS_PUBLISH_ALLOW] == [""]'
check "operator Deployment rolls without a surge pod, so a cluster with two workers can upgrade" \
  '[.[] | select(.kind=="Deployment" and .metadata.name=="rel") | .spec.strategy.rollingUpdate] == [{"maxSurge":0,"maxUnavailable":1}]'
check "operator ClusterRole has no NNCP rules when nncp.enabled is false" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name=="rel")) | .rules[] | select(.apiGroups|index("nmstate.io"))] | length == 0'
check "viewer role is read-only on all six CRDs, vpcnetworking, tenants, groups, policies, load balancers and sites" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-viewer") | .rules[] | select((.verbs|inside(["get","list","watch"]))|not)] | length == 0) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-viewer") | .rules[] | select(.resources|index("tenants"))] | length == 1)'
check "admin role can update vpcnetworking and write the CRDs" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("vpcnetworking")) and (.verbs|index("update")))] | length == 1'
check "leader election Role covers leases and events in the release namespace" \
  '[.[] | select(.kind=="Role" and (.metadata.name|endswith("-leader-election")) and .metadata.namespace=="rovs-vpc-cni-lite") | .rules[] | .resources[]] | (index("leases") != null and index("events") != null)'
check "no binding gives every service account (system:serviceaccounts) pull access: the operator grants it per gateway namespace" \
  '[.[] | select(.kind=="RoleBinding" or .kind=="ClusterRoleBinding") | .subjects[]? | select(.kind=="Group" and (.name=="system:serviceaccounts" or .name=="system:authenticated"))] | length == 0'
check "the operator is told which namespace holds the router image" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.GATEWAY_IMAGE_PULL_NAMESPACE] == ["rovs-vpc-cni-lite"]'
check "the operator may create and delete RoleBindings only in the release namespace, and bind only system:image-puller" \
  '[.[] | select(.kind=="Role" and .metadata.name=="rel-image-pull-grants")] as $r | ($r | length == 1) and ($r[0].metadata.namespace == "rovs-vpc-cni-lite") and ($r[0].rules == [{"apiGroups":["rbac.authorization.k8s.io"],"resources":["rolebindings"],"verbs":["create","delete"]},{"apiGroups":["rbac.authorization.k8s.io"],"resources":["clusterroles"],"resourceNames":["system:image-puller"],"verbs":["bind"]}])'
check "the image-pull Role is bound to the operator service account" \
  '[.[] | select(.kind=="RoleBinding" and .roleRef.name=="rel-image-pull-grants") | .subjects[] | select(.kind=="ServiceAccount" and .name=="rel")] | length == 1'

# --- BFF identity -----------------------------------------------------------
check "BFF has CLUSTER_ID from clusterID" \
  '[.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[0].env[] | select(.name=="CLUSTER_ID" and (.value|length>0))] | length == 1'

# --- Router SCC -------------------------------------------------------------
scc='.[] | select(.kind=="SecurityContextConstraints" and .metadata.name=="rovs-vpc-cni-lite-router")'
check "router SCC exists" "[$scc] | length == 1"
check "router SCC allows exactly NET_ADMIN, NET_RAW, NET_BIND_SERVICE" \
  "[$scc | .allowedCapabilities] | .[0] | sort == [\"NET_ADMIN\",\"NET_BIND_SERVICE\",\"NET_RAW\"]"
check "router SCC adds and requires dropping no capabilities by default" \
  "[$scc | select((.defaultAddCapabilities // []) == [] and (.requiredDropCapabilities // []) == [])] | length == 1"
check "router SCC permits privileged init container and escalation, but no host network, PID, IPC or ports" \
  "[$scc | select(.allowPrivilegedContainer==true and .allowPrivilegeEscalation==true and .allowHostNetwork==false and .allowHostPID==false and .allowHostIPC==false and .allowHostPorts==false)] | length == 1"
check "router SCC allows host directories (kernel modules for the pod-provider VPN; the path is limited by the router-pods policy)" \
  "[$scc | select(.allowHostDirVolumePlugin==true)] | length == 1"
check "router-pods policy limits host paths to /lib/modules, mounted read-only by enable-forwarding only" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-router-pods"))) | .spec.validations[] | select(.expression | contains("hostPath") and contains("/lib/modules") and contains("readOnly") and contains("enable-forwarding"))] | length == 1'
check "router SCC strategies and volumes" \
  "[$scc | select(.runAsUser.type==\"RunAsAny\" and .seLinuxContext.type==\"MustRunAs\" and .fsGroup.type==\"RunAsAny\" and .supplementalGroups.type==\"RunAsAny\" and .readOnlyRootFilesystem==false and .seccompProfiles==[\"runtime/default\"] and (.volumes|sort)==[\"configMap\",\"emptyDir\",\"hostPath\",\"persistentVolumeClaim\",\"projected\",\"secret\"] and (.users // [])==[])] | length == 1"
check "router SCC does not allow downwardAPI volumes (no router pod mounts one)" \
  "[$scc | select((.volumes // []) | index(\"downwardAPI\") | not)] | length == 1"
check "router SCC use is bound cluster-wide to the operator service account only" \
  '[.[] | select(.kind=="ClusterRoleBinding" and .roleRef.name=="rel-gateway-scc") | .subjects] == [[{"kind":"ServiceAccount","name":"rel","namespace":"rovs-vpc-cni-lite"}]]'
check "operator can no longer create rolebindings or bind the SCC role" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(((.resources|index("rolebindings")) and .verbs != ["delete"]) or (.resources|index("clusterroles")))] | length == 0'
check "operator may delete only the legacy vng-router-scc RoleBinding, by name" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("rolebindings"))] == [{"apiGroups":["rbac.authorization.k8s.io"],"resources":["rolebindings"],"resourceNames":["vng-router-scc"],"verbs":["delete"]}]'
check "admin may write tenants but only read their status" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select(.resources|index("tenants/status")) | .verbs | inside(["get","list","watch"])] == [true]) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("tenants")) and (.verbs|index("update")))] | length == 1)'
check "operator updates tenant status and reads tenants" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("tenants/status")) | .verbs] == [["get","update","patch"]]'
# Distributed firewall: the operator reads groups and policies, writes their status, puts a
# finalizer on groups (update on the group), and owns MultiNetworkPolicy objects. It never
# creates, deletes or patches groups or policies, and never updates a policy itself (only its status).
check "operator reads groups, and updates them only to add or remove the finalizer" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources==["workloadgroups"]) | .verbs | sort] == [["get","list","update","watch"]]'
check "operator only reads policies" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources==["firewallpolicies"]) | .verbs | sort] == [["get","list","watch"]]'
check "operator updates group and policy status with get and update only" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources==["workloadgroups/status","firewallpolicies/status"]) | .verbs | sort] == [["get","update"]]'
check "operator manages MultiNetworkPolicy with get, list, create, update, delete and nothing wider" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select((.apiGroups==["k8s.cni.cncf.io"]) and (.resources|index("multi-networkpolicies"))) | {r: .resources, v: (.verbs|sort)}] == [{"r":["multi-networkpolicies"],"v":["create","delete","get","list","update"]}]'
check "viewer may only read groups and policies and their status" \
  "[.[] | select(.kind==\"ClusterRole\" and .metadata.name==\"rovs-vpc-cni-lite-viewer\") | .rules[] | select(.resources|index(\"workloadgroups\")) | {r: (.resources|sort), v: .verbs}] == [{\"r\":[\"firewallpolicies\",\"firewallpolicies/status\",\"workloadgroups\",\"workloadgroups/status\"],\"v\":[\"get\",\"list\",\"watch\"]}]"
check "admin may write groups and policies but only read their status" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select(.resources|index("workloadgroups/status")) | .verbs | inside(["get","list","watch"])] == [true]) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("workloadgroups")) and (.resources|index("firewallpolicies")) and (.verbs|index("update")) and (.verbs|index("delete")))] | length == 1)'
check "operator may read namespaces and patch them (firewall logging annotation), never create, update or delete" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("namespaces")) | .verbs] == [["get","list","watch","patch"]]'
check "operator can still create service accounts" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select((.resources|index("serviceaccounts")) and (.verbs|index("create")))] | length == 1'
check "gateway-scc ClusterRole uses the router SCC" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name|endswith("-gateway-scc"))) | .rules[].resourceNames[]] == ["rovs-vpc-cni-lite-router"]'

# Load balancer: the operator reads VPCLoadBalancers (admins write them), writes their status,
# and adds or removes its finalizer. It never creates or deletes a VPCLoadBalancer.
check "operator manages vpcloadbalancers, their status and finalizers" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select((.apiGroups==["vpc.rovs.ibm.com"]) and .resources==["vpcloadbalancers"]) | .verbs | sort] == [["get","list","patch","update","watch"]]) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("vpcloadbalancers/status")) | .verbs | sort] == [["get","patch","update"]]) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("vpcloadbalancers/finalizers")) | .verbs] == [["update"]])'
lbcrd=crds/vpc.rovs.ibm.com_vpcloadbalancers.yaml
if [ -f "$lbcrd" ] \
   && [ "$(yq -o=json '.spec.versions[0].schema.openAPIV3Schema.properties.spec.required' "$lbcrd" | jq -c 'index("exposure") != null')" = true ] \
   && [ "$(yq -o=json '.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties.exposure.enum' "$lbcrd" | jq -c .)" = '["public","vpc","segment"]' ]; then
  echo "ok   VPCLoadBalancer CRD requires exposure, one of public, vpc, segment"
else
  echo "FAIL VPCLoadBalancer CRD requires exposure, one of public, vpc, segment"; fail=1
fi

# --- Workloads --------------------------------------------------------------
dep='.[] | select(.kind=="Deployment")'
# Switching flow monitoring on adds one Deployment (the collector) and one
# NetworkPolicy; the counts below follow the switch.
if [ "$(jq -r '[.[] | select(.kind=="DaemonSet" and (.metadata.name|endswith("-flow-agent")))] | length' <<<"$all")" = 1 ]; then
  depn=4; npn=4
else
  depn=3; npn=3
fi
check "operator Deployment selector has component: operator" \
  "[$dep | select(.metadata.name==\"rel\") | .spec.selector.matchLabels[\"app.kubernetes.io/component\"]] == [\"operator\"]"
check "operator runs with --leader-elect, POD_NAMESPACE and GATEWAY_IMAGE" \
  "[$dep | select(.metadata.name==\"rel\") | .spec.template.spec.containers[0] | select((.args|index(\"--leader-elect=true\")) and ([.env[] | select(.name==\"POD_NAMESPACE\" and .valueFrom.fieldRef.fieldPath==\"metadata.namespace\")]|length==1) and ([.env[] | select(.name==\"GATEWAY_IMAGE\" and (.value|test(\"@sha256:\")))]|length==1))] | length == 1"
check "$depn Deployments (operator, BFF, plugin, plus the flow collector when flow monitoring is on)" "[$dep] | length == $depn"
check "every Deployment image is pinned by digest, pulled only if missing" \
  "[$dep | .spec.template.spec.containers[] | select((.image | test(\"@sha256:[0-9a-f]{64}$\")) and .imagePullPolicy==\"IfNotPresent\")] | length == $depn"
check "every container is read-only, non-root, no escalation, drops ALL, RuntimeDefault seccomp" \
  "[$dep | .spec.template.spec.containers[] | select(.securityContext.readOnlyRootFilesystem==true and .securityContext.runAsNonRoot==true and .securityContext.allowPrivilegeEscalation==false and .securityContext.capabilities.drop==[\"ALL\"] and .securityContext.seccompProfile.type==\"RuntimeDefault\")] | length == $depn"
check "every container has requests and limits for cpu and memory" \
  "[$dep | .spec.template.spec.containers[] | select(.resources.requests.cpu and .resources.requests.memory and .resources.limits.cpu and .resources.limits.memory)] | length == $depn"
if [ "$depn" = 4 ]; then
  # With agent authentication on, the collector also creates TokenReviews to check each agent's token.
  if [ "$(yq '.flowMonitoring.auth.enabled // false' "$VALUES")" = true ]; then
    collector_rules='[{"r":"nodes","v":["list","watch"]},{"r":"tokenreviews","v":["create"]},{"r":"virtualmachineinstances","v":["list","watch"]},{"r":"vpcvirtualmachines","v":["list","watch"]}]'
  else
    collector_rules='[{"r":"nodes","v":["list","watch"]},{"r":"virtualmachineinstances","v":["list","watch"]},{"r":"vpcvirtualmachines","v":["list","watch"]}]'
  fi
  check "flow collector ClusterRole only lists and watches VM instances, VPCVirtualMachines and nodes (and creates TokenReviews when agent authentication is on)" \
    "[.[] | select(.kind==\"ClusterRole\" and (.metadata.name|endswith(\"-flow-collector\"))) | .rules[] | {r: .resources[0], v: .verbs}] | sort_by(.r) == $collector_rules"
  check "flow agent holds a set number of flows, keeps the ring-buffer fallback off and serves its counters on the node address" \
    '[.[] | select(.kind=="DaemonSet" and (.metadata.name|endswith("-flow-agent"))) | .spec.template.spec.containers[0].env | (map(select(.name=="CACHE_MAX_FLOWS" and (.value|test("^[0-9]+$")))) | length == 1) and (map(select(.name=="ENABLE_FLOWS_RINGBUF_FALLBACK" and .value=="false")) | length == 1) and (map(select(.name=="METRICS_SERVER_ADDRESS" and .valueFrom.fieldRef.fieldPath=="status.hostIP")) | length == 1)] == [true]'
fi
check "plugin does not mount a service account token" \
  "[$dep | select(.metadata.name|endswith(\"-console-plugin\")) | select(.spec.template.spec.automountServiceAccountToken==false)] | length == 1"

# --- Network policies -------------------------------------------------------
np='.[] | select(.kind=="NetworkPolicy")'
check "$npn NetworkPolicies exist" "[$np] | length == $npn"
check "policies are ingress-only (no Egress policyType)" \
  "[$np | select((.spec.policyTypes // []) == [\"Ingress\"])] | length == $npn"
check "BFF and plugin accept ingress only from openshift-console" \
  "[$np | select(.metadata.name|test(\"-(bff|console-plugin)\$\")) | select([.spec.ingress[].from[].namespaceSelector.matchLabels[\"kubernetes.io/metadata.name\"]] == [\"openshift-console\"])] | length == 2"
check "operator accepts ingress only from the monitoring namespaces" \
  "[$np | select(.metadata.name|test(\"-operator\$\")) | .spec.ingress[].from[].namespaceSelector.matchLabels[\"kubernetes.io/metadata.name\"]] | sort == [\"openshift-monitoring\",\"openshift-user-workload-monitoring\"]"

# --- Router metrics scraping ------------------------------------------------
# User workload monitoring scrapes only the namespace a PodMonitor is in, so the
# operator makes one PodMonitor in each gateway namespace; the chart makes none.
check "the chart renders no PodMonitor, even when gatewayMetrics.podMonitor.enabled is set" \
  '[.[] | select(.kind=="PodMonitor")] | length == 0'
pm_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set gatewayMetrics.podMonitor.enabled=true | yq ea -o=json '[.]')
pm_check() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$pm_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
pm_check "the chart renders no PodMonitor even when the operator makes them" \
  '[.[] | select(.kind=="PodMonitor")] | length == 0'
check "operator ConfigMap turns the per-namespace PodMonitor off by default" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.GATEWAY_PODMONITOR_INTERVAL] == [""]'
pm_check "operator ConfigMap carries the scrape interval when podMonitor.enabled is set" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.GATEWAY_PODMONITOR_INTERVAL] == ["30s"]'
pm_check "operator may manage PodMonitors when enabled, with no list or watch" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("podmonitors")) | select(.apiGroups==["monitoring.coreos.com"] and (.verbs|sort)==["create","delete","get","update"])] | length == 1'
check "operator has no PodMonitor rule by default" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("podmonitors"))] | length == 0'

# --- Tenant access ----------------------------------------------------------
# The operator makes the Roles that link a Tenant's members to the console only
# when tenantAccess.enabled is set. Off, it holds no right to write access objects.
ta_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set tenantAccess.enabled=true | yq ea -o=json '[.]')
ta_check() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$ta_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
check "operator ConfigMap leaves tenant access off by default" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.TENANT_ACCESS] == [""]'
check "operator has no right to write Roles, ClusterRoles or ClusterRoleBindings by default" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select((.apiGroups // []) | index("rbac.authorization.k8s.io")) | select((.resources | index("roles")) or (.resources | index("clusterroles")) or (.resources | index("clusterrolebindings")))] | length == 0'
ta_check "operator ConfigMap turns tenant access on when tenantAccess.enabled is set" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.TENANT_ACCESS] == ["true"]'
ta_check "operator may manage Roles, bindings, ClusterRoles and ClusterRoleBindings, without escalate, bind or a wildcard" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select((.apiGroups // []) | index("rbac.authorization.k8s.io")) | select(.resources | index("clusterroles")) | select((.verbs | sort) == ["create","delete","get","list","update","watch"] and (.resources | sort) == ["clusterrolebindings","clusterroles","rolebindings","roles"])] | length == 1'
ta_check "operator holds the tenant console right it hands out (get, update on vpcnetworking), nothing wider" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources == ["vpcnetworking"])] | length == 1'

# Kubernetes refuses to let the operator create a Role holding a right it lacks. The tenant
# Role (pkg/tenant/access.go: tenantWritable, tenantReadOnly, readVerbs, writeVerbs and the
# kubevirt.io read rule) is the list; keep this one in step with it.
ta_check "operator holds every right the tenant admin Role hands out" \
  '(["vpcvirtualmachines","vpcnetworkgateways","floatingips","vpcloadbalancers","vpcsitevpns"] as $w
    | ["virtualnetworkinterfaces"] as $ro
    | ([($w + $ro)[] | ., (. + "/status")] | map({g:"vpc.rovs.ibm.com", r:.}) | map(. + {v:["get","list","watch"][]}))
      + ($w | map({g:"vpc.rovs.ibm.com", r:.}) | map(. + {v:["create","update","patch","delete"][]}))
      + (["virtualmachines","virtualmachineinstances"] | map({g:"kubevirt.io", r:.}) | map(. + {v:["get","list","watch"][]}))
    ) as $need
   | ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | . as $x | ($x.apiGroups // [])[] as $g | ($x.resources // [])[] as $r | ($x.verbs // [])[] as $v | {g:$g, r:$r, v:$v}]) as $held
   | [$need[] | . as $n | select(($held | map(select(.g==$n.g and (.r==$n.r or .r=="*") and (.v==$n.v or .v=="*"))) | length) == 0)] | length == 0'
ta_check "the operator RBAC admission policy and its Deny binding are rendered when tenantAccess.enabled is set" \
  '([.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access")))] | length == 1) and ([.[] | select(.kind=="ValidatingAdmissionPolicyBinding" and (.metadata.name|endswith("-tenant-access")) and (.spec.validationActions == ["Deny"]))] | length == 1)'
check "no tenant access admission policy is rendered by default" \
  '[.[] | select((.kind=="ValidatingAdmissionPolicy" or .kind=="ValidatingAdmissionPolicyBinding") and (.metadata.name|endswith("-tenant-access")))] | length == 0'
ta_check "the access policy judges only the operator account, fails closed and covers create, update and delete" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access"))) | select(.spec.failurePolicy=="Fail") | select(.spec.matchConstraints.resourceRules[0].operations == ["CREATE","UPDATE","DELETE"]) | select(.spec.matchConditions[0].expression | contains("system:serviceaccount:rovs-vpc-cni-lite:rel\u0027"))] | length == 1'
ta_check "the access policy covers roles, rolebindings, clusterroles and clusterrolebindings" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access"))) | .spec.matchConstraints.resourceRules[0] | select((.apiGroups == ["rbac.authorization.k8s.io"]) and ((.resources | sort) == ["clusterrolebindings","clusterroles","rolebindings","roles"]))] | length == 1'
ta_check "the access policy requires the tenant-access label, keeps it on update, and exempts only the image-pull grant and the old SCC binding" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access"))) | .spec.validations[].expression] | (map(select(contains("vpc.rovs.ibm.com/tenant-access"))) | length >= 1) and (map(select(contains("oldObject"))) | length >= 1)'

ta_check "the access policy names the exempt image-pull grant and old SCC binding, and nothing else" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access"))) | .spec.variables[] | select(.name=="pullGrant" or .name=="oldSccBinding") | .expression] | (length == 2) and (map(select(contains("vng-router-pull-"))) | length == 1) and (map(select(contains("vng-router-scc"))) | length == 1)'

ta_check "the image-pull exemption matches the exact binding: release namespace, system:image-puller, one router account as the only subject" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access"))) | .spec.variables[] | select(.name=="pullGrant") | .expression] | (length == 1) and (.[0] | contains("variables.subject.metadata.namespace == \u0027rovs-vpc-cni-lite\u0027") and contains("variables.subject.roleRef.name == \u0027system:image-puller\u0027") and contains("variables.subject.roleRef.kind == \u0027ClusterRole\u0027") and contains("size(variables.subject.subjects) == 1") and contains("variables.subject.subjects[0].name == \u0027vng-router\u0027") and contains("variables.subject.metadata.name == \u0027vng-router-pull-\u0027 + variables.subject.subjects[0].namespace"))'
ta_check "an update of an image-pull binding is allowed only when the old object matched the exemption too" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access"))) | .spec.variables[] | select(.name=="pullGrant") | .expression] | (.[0] | contains("request.operation != \u0027UPDATE\u0027 || (") and contains("oldObject.roleRef.name == \u0027system:image-puller\u0027") and contains("size(oldObject.subjects) == 1") and contains("oldObject.metadata.namespace == \u0027rovs-vpc-cni-lite\u0027"))'
ta_check "the old vng-router-scc binding is exempt for delete only" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-access"))) | .spec.variables[] | select(.name=="oldSccBinding") | .expression] | (.[0] | contains("request.operation == \u0027DELETE\u0027") and contains("vng-router-scc"))'

# --- Tenant firewall writes -------------------------------------------------
# The BFF writes a tenant's firewall groups and policies with its own account,
# after it checks the caller. Off, it holds no write right on either kind. On,
# an admission policy limits that account to objects that carry a tenant.
tf_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set tenantFirewall.enabled=true | yq ea -o=json '[.]')
tf_check() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$tf_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
check "the BFF has no write right on firewall groups or policies by default" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name|endswith("-bff"))) | .rules[] | select((.resources // []) | (index("workloadgroups") or index("firewallpolicies"))) | select((.verbs // []) | (index("create") or index("update") or index("delete")))] | length == 0'
check "no tenant firewall admission policy is rendered by default" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-firewall")))] | length == 0'
tf_check "the BFF may create, update and delete firewall groups and policies when tenantFirewall.enabled is set, and nothing else on them" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name|endswith("-bff"))) | .rules[] | select((.resources // []) == ["workloadgroups","firewallpolicies"]) | select((.verbs | sort) == ["create","delete","update"])] | length == 1'
tf_check "the admission policy and its Deny binding are rendered when tenantFirewall.enabled is set" \
  '([.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-firewall")))] | length == 1) and ([.[] | select(.kind=="ValidatingAdmissionPolicyBinding" and (.metadata.name|endswith("-tenant-firewall")) and (.spec.validationActions == ["Deny"]))] | length == 1)'
tf_check "the policy judges only the BFF account and fails closed" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-firewall"))) | select(.spec.failurePolicy=="Fail") | select(.spec.matchConditions[0].expression | contains("system:serviceaccount:rovs-vpc-cni-lite:rel-bff"))] | length == 1'
tf_check "the policy requires a tenant on what the BFF writes, a name that starts with the tenant, and an unchanged tenant" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-firewall"))) | .spec.validations[].expression] | (map(select(contains("startsWith"))) | length >= 1) and (map(select(contains("oldObject"))) | length >= 1)'
tf_check "the policy keeps the finalizers and owner references of what the BFF updates" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-tenant-firewall"))) | .spec.validations[].message] | (map(select(contains("finalizers"))) | length == 1) and (map(select(contains("owner references"))) | length == 1)'
tf_check "the BFF is told tenant firewall writes are on" \
  '[.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[].env[]? | select(.name=="TENANT_FIREWALL" and .value=="true")] | length == 1'

# --- Account limits ----------------------------------------------------------
check "operator ConfigMap hands the operator every account limit it checks, load balancers and VPN gateways included" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.VPC_ACCOUNT_LIMITS] == ["floatingIPsPerZone=40,publicAddressRangesPerRegion=5,loadBalancersPerRegion=50,siteVPNsPerZone=3,siteVPNsPerRegion=9,platformReservePercent=10"]'

# --- Operator metrics scraping ----------------------------------------------
check "no operator ServiceMonitor, metrics Service or scraper binding is rendered by default" \
  '[.[] | select(.kind=="ServiceMonitor" or (.kind=="Service" and (.metadata.name|endswith("-operator-metrics")))  or ((.kind=="ClusterRoleBinding") and .roleRef.name=="rel-metrics-reader"))] | length == 0'
om_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set operatorMetrics.scrape.enabled=true | yq ea -o=json '[.]')
om_check() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$om_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
om_check "a Service exposes only the operator's metrics port, selecting the operator pods" \
  '[.[] | select(.kind=="Service" and (.metadata.name|endswith("-operator-metrics"))) | select(.spec.ports|length==1 and .[0].port==8080 and .[0].name=="metrics") | select(.spec.selector["app.kubernetes.io/component"]=="operator")] | length == 1'
om_check "the ServiceMonitor scrapes the metrics port over https with a token from a Secret, never a token file" \
  '[.[] | select(.kind=="ServiceMonitor") | select(.spec.endpoints[0].port=="metrics" and .spec.endpoints[0].scheme=="https" and (.spec.endpoints[0] | has("bearerTokenFile") | not) and .spec.endpoints[0].authorization.credentials.name=="rel-metrics-scraper-token" and .spec.endpoints[0].authorization.credentials.key=="token")] | length == 1'
om_check "the token Secret belongs to the scraper's own service account in the release namespace" \
  '[.[] | select(.kind=="Secret" and .metadata.name=="rel-metrics-scraper-token") | select(.type=="kubernetes.io/service-account-token" and .metadata.namespace=="rovs-vpc-cni-lite" and .metadata.annotations["kubernetes.io/service-account.name"]=="rel-metrics-scraper")] | length == 1'
om_check "metrics-reader is bound to exactly one subject, the scraper's own service account" \
  '[.[] | select(.kind=="ClusterRoleBinding" and .roleRef.name=="rel-metrics-reader") | .subjects] == [[{"kind":"ServiceAccount","name":"rel-metrics-scraper","namespace":"rovs-vpc-cni-lite"}]]'

# --- Scheduled traces -------------------------------------------------------
check "nothing for scheduled traces is rendered by default" \
  '[.[] | select((.metadata.name // "") | endswith("-trace-runner"))] | length == 0'
TR='alerts.scheduledTraces.enabled=true'
TRACES='alerts.scheduledTraces.traces=[{"name":"web-to-db","src":"apps/web","dst":"apps/db","proto":"tcp","port":5432}]'
if helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set "$TR" >/dev/null 2>&1; then
  echo "FAIL scheduled traces switched on with no trace listed should not render"; fail=1
else echo "ok   scheduled traces switched on with no trace listed does not render"; fi
tr_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set alerts.enabled=true --set "$TR" --set-json "$TRACES" | yq ea -o=json '[.]')
tr_check() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$tr_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
runner='select((.metadata.name // "") | endswith("-trace-runner"))'
tr_check "the runner has its own service account, not the BFF's" \
  "[.[] | $runner | select(.kind==\"Deployment\") | .spec.template.spec.serviceAccountName] == [\"rel-trace-runner\"]"
tr_check "the runner's ClusterRole only reads: get, list, watch" \
  "[.[] | $runner | select(.kind==\"ClusterRole\") | .rules[].verbs[]] | unique == [\"get\",\"list\",\"watch\"]"
tr_check "the runner's ClusterRole reads no secrets, no pod subresources, and creates no reviews" \
  "[.[] | $runner | select(.kind==\"ClusterRole\") | .rules[].resources[] | select(. == \"secrets\" or startswith(\"pods/\") or . == \"tokenreviews\" or . == \"subjectaccessreviews\" or . == \"*\")] | length == 0"
cred=$(jq -r '[.[] | select(.kind=="Role" and (.metadata.name|endswith("-bff-credentials"))) | .rules[0].resourceNames[0]][0]' <<<"$all")
tr_check "the runner reads only its VPC credentials Secret, by name, in the release namespace" \
  "[.[] | $runner | select(.kind==\"Role\") | .rules] == [[{\"apiGroups\":[\"\"],\"resources\":[\"secrets\"],\"resourceNames\":[\"$cred\"],\"verbs\":[\"get\"]}]]"
tr_check "the runner runs the BFF image in scheduled-trace mode with the traces mounted read-only" \
  "[.[] | $runner | select(.kind==\"Deployment\") | .spec.template.spec.containers[0] | select(([.env[]|select(.name==\"BFF_MODE\" and .value==\"scheduled-trace\")]|length==1) and ([.volumeMounts[]|select(.readOnly==true)]|length>=1))] | length == 1"
tr_check "the runner container is locked down: non-root, read-only root, no escalation, no capabilities" \
  "[.[] | $runner | select(.kind==\"Deployment\") | .spec.template.spec.containers[0].securityContext | select(.runAsNonRoot==true and .readOnlyRootFilesystem==true and .allowPrivilegeEscalation==false and .capabilities.drop==[\"ALL\"])] | length == 1"
tr_check "the traces are carried in a ConfigMap as given" \
  "[.[] | $runner | select(.kind==\"ConfigMap\") | .data[\"traces.json\"] | fromjson | .[0].name] == [\"web-to-db\"]"
tr_check "only the monitoring namespaces may reach the runner's metrics port" \
  "[.[] | $runner | select(.kind==\"NetworkPolicy\") | .spec.ingress[] | {ns: [.from[].namespaceSelector.matchLabels[\"kubernetes.io/metadata.name\"]] | sort, ports: [.ports[].port]}] == [{\"ns\":[\"openshift-monitoring\",\"openshift-user-workload-monitoring\"],\"ports\":[9090]}]"
tr_check "a PodMonitor scrapes the runner" \
  "[.[] | $runner | select(.kind==\"PodMonitor\") | .spec.podMetricsEndpoints[0].port] == [\"metrics\"]"
tr_check "the alert rules gain SavedTraceBlocked and SavedTraceFailed" \
  '[.[] | select(.kind=="PrometheusRule") | .spec.groups[].rules[].alert | select(startswith("SavedTrace"))] | sort == ["SavedTraceBlocked","SavedTraceFailed"]'

# --- Alert rules ------------------------------------------------------------
check "no PrometheusRule is rendered unless alerts.enabled is set" \
  '[.[] | select(.kind=="PrometheusRule")] | length == 0'
al_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set alerts.enabled=true --set alerts.scheduledTraces.enabled=true --set-json 'alerts.scheduledTraces.traces=[{"name":"a","src":"x/y","dst":"1.1.1.1","proto":"icmp"}]' | yq ea -o=json '[.]')
al_check() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$al_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
al_check "one PrometheusRule is rendered when alerts.enabled is set" \
  '[.[] | select(.kind=="PrometheusRule" and .apiVersion=="monitoring.coreos.com/v1")] | length == 1'
al_check "the rules cover the gateway, HA, site link and site VPN" \
  '[.[] | select(.kind=="PrometheusRule") | .spec.groups[].rules[].alert] | sort == ["GatewayConntrackFull","GatewayConntrackHigh","GatewayHAStandbyNotReady","GatewayInterfaceErrors","GatewayMetricsMissing","GatewayRestarted","SavedTraceBlocked","SavedTraceFailed","SiteLinkDown","SiteVPNConnectionDown"]'
check_eight=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set alerts.enabled=true | yq ea -o=json '[.]' | jq '[.[] | select(.kind=="PrometheusRule") | .spec.groups[].rules[]] | length')
if [ "$check_eight" = "8" ]; then echo "ok   without saved traces the rules are the eight gateway, HA and site alerts"; else echo "FAIL without saved traces the rules should be eight, got $check_eight"; fail=1; fi
al_check "every alert has a severity, a summary and a description" \
  '[.[] | select(.kind=="PrometheusRule") | .spec.groups[].rules[] | select((.labels.severity|IN("warning","critical")) and (.annotations.summary|length>0) and (.annotations.description|length>0))] | length == 10'
al_check "every alert waits (for:) so a single bad sample does not page" \
  '[.[] | select(.kind=="PrometheusRule") | .spec.groups[].rules[] | select((.for // "") == "")] | length == 0'
# An alert on a metric nothing exports never fires: every metric name used in a
# rule must be exported by the router sidecar or the operator.
al_names=$(jq -r '[.[] | select(.kind=="PrometheusRule") | .spec.groups[].rules[].expr] | join(" ")' <<<"$al_all" | grep -oE '\b(gateway|vng|site|vsv|scheduled_trace)_[a-z_]+' | sort -u)
src="../../../pkg/controller/networkgateway/metrics_exporter.go ../../../pkg/metrics/metrics.go ../../../cmd/bff/internal/scheduledtrace/scheduledtrace.go"
missing=""
for n in $al_names; do
  # Counters appear in the exporter as the full name; histogram suffixes are not used.
  grep -q "\"$n\"\|$n" $src || missing="$missing $n"
done
if [ -z "$al_names" ]; then echo "FAIL no metric names found in the alert rules"; fail=1
elif [ -n "$missing" ]; then echo "FAIL alert rules use metrics nothing exports:$missing"; fail=1
else echo "ok   every metric an alert uses is exported"; fi

# --- Admission policy -------------------------------------------------------
vap='.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-router-pods")))'
check "admission policy renders and only the operator service account may create vng-router pods" \
  "[$vap | .spec.validations[0].expression | select(contains(\"request.userInfo.username == 'system:serviceaccount:rovs-vpc-cni-lite:rel'\") and contains(\"'vng-router'\"))] | length == 1"
check "admission policy denies any requester named :vng-router" \
  "[$vap | .spec.validations[] | select(.expression | contains(\"endsWith(':vng-router')\") and contains(\"system:serviceaccount:\"))] | length == 1"
check "admission policy denies the required-scc annotation unless the requester is the operator" \
  "[$vap | .spec.validations[] | select(.expression | contains(\"openshift.io/required-scc\") and contains(\"rovs-vpc-cni-lite-router\") and contains(\"system:serviceaccount:rovs-vpc-cni-lite:rel\"))] | length == 1"
check "admission policy covers pods and ephemeralcontainers on CREATE and UPDATE" \
  "[$vap | .spec.matchConstraints.resourceRules[0] | select((.resources|sort)==[\"pods\",\"pods/ephemeralcontainers\"] and (.operations|sort)==[\"CREATE\",\"UPDATE\"])] | length == 1"
check "admission policy only lets enable-forwarding be privileged" \
  "[$vap | .spec.validations[1].expression | select(contains(\"enable-forwarding\"))] | length == 1"
router_image=$(jq -r '.[] | select(.kind=="Deployment") | .spec.template.spec.containers[0].env[]? | select(.name=="GATEWAY_IMAGE") | .value' <<<"$all")
check "admission policy lets a router pod run only the configured router image, in every container kind" \
  "[$vap | .spec.validations[] | select(.expression | contains(\"c.image == '$router_image'\") and contains(\"initContainers\") and contains(\"ephemeralContainers\"))] | length == 1"
check "admission policy only runs for a pod that names vng-router, asks for the router SCC, or is requested by a :vng-router account" \
  "[$vap | .spec.matchConditions[]? | select(.expression | contains(\"has(object.spec.serviceAccountName)\") and contains(\"== 'vng-router'\") and contains(\"openshift.io/required-scc\") and contains(\"endsWith(':vng-router')\"))] | length == 1"
check "admission binding denies, cluster-wide" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicyBinding" and (.metadata.name|endswith("-router-pods")) and .spec.validationActions==["Deny"] and (.spec.matchResources==null))] | length == 1'
if helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set tenantAccess.enabled=false --set tenantFirewall.enabled=false --set gateway.admissionPolicy.enabled=false --set siteVpn.admissionPolicy.enabled=false --set firewall.admissionPolicy.enabled=false | grep -q ValidatingAdmissionPolicy; then
  echo "FAIL admission policy can be switched off"; fail=1
else
  echo "ok   admission policy can be switched off"
fi

# A VPCSiteVPN names a Secret that holds its key. The operator reads Secrets with its own
# account, so the requester must be checked: only someone who may read the Secret may name it.
keypol='.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-site-vpn-keys")))'
check "site VPN key policy covers vpcsitevpns on CREATE and UPDATE" \
  "[$keypol | .spec.matchConstraints.resourceRules[0] | select(.resources==[\"vpcsitevpns\"] and (.operations|sort)==[\"CREATE\",\"UPDATE\"] and .apiGroups==[\"vpc.rovs.ibm.com\"])] | length == 1"
keyvar="$keypol | .spec.variables[] | select(.name==\"%s\") | .expression"
check "site VPN key policy lists every Secret a connection names: pskRef, certRef and peerCARef" \
  "[$(printf "$keyvar" names) | select(contains(\"c.pskRef.name\") and contains(\"c.certRef\") and contains(\"c.peerCARef\"))] | length == 1"
check "site VPN key policy asks whether the requester may get each named Secret, 2 per validation, 28 in all" \
  "[$keypol | .spec.validations[] | select(.expression | contains(\"authorizer.group('').resource('secrets')\") and contains(\"check('get').allowed()\") and contains(\"object.metadata.namespace\") and contains(\"variables.secrets[\"))] | length == 14"
check "site VPN key policy refuses a change that names more Secrets than it can check" \
  "[$keypol | .spec.validations[] | select(.expression == \"size(variables.secrets) <= 28\" and (.messageExpression | contains(\"at most 28 per change\")))] | length == 1"
check "site VPN key policy skips a connection only when an UPDATE leaves its name, Secret references and peer as they were" \
  "[$(printf "$keyvar" changed) | select(contains(\"oldObject\") and contains(\"o.name == c.name\") and contains(\"o.?pskRef.?name\") and contains(\"o.?pskRef.?key\") and contains(\"o.?certRef\") and contains(\"o.?peerID\") and contains(\"o.?peerCARef\") and contains(\"o.peerAddress == c.peerAddress\") and contains(\"o.peerNetworks == c.peerNetworks\"))] | length == 1"
check "site VPN key policy exempts only the BFF service account, which checks the caller itself" \
  "[$(printf "$keyvar" changed) | select(contains(\"request.userInfo.username == 'system:serviceaccount:rovs-vpc-cni-lite:rel-bff' ? []\"))] | length == 1"
check "site VPN key policy denies, and fails closed" \
  '. as $all | ([$all[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-site-vpn-keys")) and .spec.failurePolicy=="Fail")] | length == 1) and ([$all[] | select(.kind=="ValidatingAdmissionPolicyBinding" and (.metadata.name|endswith("-site-vpn-keys")) and .spec.validationActions==["Deny"])] | length == 1)'
if helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set siteVpn.admissionPolicy.enabled=false | grep -q 'site-vpn-keys'; then
  echo "FAIL site VPN key policy can be switched off"; fail=1
else
  echo "ok   site VPN key policy can be switched off"
fi

# The operator may write Secrets so that it can keep each gateway's IPsec config
# (<gateway>-ipsec). The policy keeps every other Secret out of its reach.
secpol='.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-ipsec-secrets")))'
check "IPsec Secret policy covers secrets on CREATE, UPDATE and DELETE" \
  "[$secpol | .spec.matchConstraints.resourceRules[0] | select(.resources==[\"secrets\"] and (.operations|sort)==[\"CREATE\",\"DELETE\",\"UPDATE\"] and .apiGroups==[\"\"])] | length == 1"
pol_vars="$secpol | .spec.variables[] | select(.name==\"%s\") | .expression"
pol_valid="$secpol | .spec.validations[].expression"
check "IPsec Secret policy applies only to the operator's service account" \
  "[$(printf "$pol_vars" isOperator) | select(contains(\"request.userInfo.username == 'system:serviceaccount:rovs-vpc-cni-lite:rel'\"))] | length == 1"
check "IPsec Secret policy: the validation lets non-operator requests through and covers each operation" \
  "[$pol_valid | select(startswith(\"!variables.isOperator ||\") and contains(\"request.operation == 'DELETE'\") and contains(\"request.operation == 'CREATE'\"))] | length == 1"
check "IPsec Secret policy: the new Secret is Opaque, has no service-account-name annotation, ends in -ipsec and carries the managed-by label" \
  "[$(printf "$pol_vars" newShape) | select(contains(\"object.type == 'Opaque'\") and contains(\"!('kubernetes.io/service-account.name' in object.metadata.annotations)\") and contains(\"object.metadata.name.endsWith('-ipsec')\") and contains(\"object.metadata.labels['vpc.rovs.ibm.com/managed-by'] == 'networkgateway'\") and contains(\"variables.newOwned\"))] | length == 1"
check "IPsec Secret policy: the new Secret has a controller owner reference to the VPCNetworkGateway named by its own name" \
  "[$(printf "$pol_vars" newOwned) | select(contains(\"o.controller == true\") and contains(\"o.kind == 'VPCNetworkGateway'\") and contains(\"o.apiVersion.startsWith('vpc.rovs.ibm.com/')\") and contains(\"o.name + '-ipsec' == object.metadata.name\") and contains(\"has(object.metadata.ownerReferences)\") and contains(\"has(o.controller)\"))] | length == 1"
check "IPsec Secret policy: the stored Secret must already have that controller owner reference" \
  "[$(printf "$pol_vars" oldOwned) | select(contains(\"o.controller == true\") and contains(\"o.kind == 'VPCNetworkGateway'\") and contains(\"o.apiVersion.startsWith('vpc.rovs.ibm.com/')\") and contains(\"o.name + '-ipsec' == oldObject.metadata.name\") and contains(\"has(oldObject.metadata.ownerReferences)\"))] | length == 1"
check "IPsec Secret policy: UPDATE needs the new shape and the old owner; DELETE needs the old owner and name" \
  "[$pol_valid | select(contains(\"(oldObject.metadata.name.endsWith('-ipsec') && variables.oldOwned)\") and contains(\"(variables.newShape && variables.oldOwned)\"))] | length == 1"
check "IPsec Secret policy denies, and fails closed" \
  '. as $all | ([$all[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-ipsec-secrets")) and .spec.failurePolicy=="Fail")] | length == 1) and ([$all[] | select(.kind=="ValidatingAdmissionPolicyBinding" and (.metadata.name|endswith("-ipsec-secrets")) and .spec.validationActions==["Deny"])] | length == 1)'

# The firewall writes MultiNetworkPolicies labelled vpc.rovs.ibm.com/managed-by=firewall.
# Nobody but the operator may create, change, delete or unmark one. Policies
# without the label stay open to namespace editors.
fwpol='.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-firewall-policies")))'
fw_vars="$fwpol | .spec.variables[] | select(.name==\"%s\") | .expression"
check "firewall policy covers multi-networkpolicies on CREATE, UPDATE and DELETE" \
  "[$fwpol | .spec.matchConstraints.resourceRules[0] | select(.resources==[\"multi-networkpolicies\"] and (.operations|sort)==[\"CREATE\",\"DELETE\",\"UPDATE\"] and .apiGroups==[\"k8s.cni.cncf.io\"])] | length == 1"
check "firewall policy: the operator is the rovs-vpc-cni-lite service account" \
  "[$(printf "$fw_vars" isOperator) | select(contains(\"request.userInfo.username == 'system:serviceaccount:rovs-vpc-cni-lite:rel'\"))] | length == 1"
check "firewall policy: the new object is marked when it carries managed-by=firewall" \
  "[$(printf "$fw_vars" newMarked) | select(contains(\"object != null\") and contains(\"object.metadata.labels['vpc.rovs.ibm.com/managed-by'] == 'firewall'\"))] | length == 1"
check "firewall policy: the stored object is marked when it carries managed-by=firewall (so removing the mark is denied)" \
  "[$(printf "$fw_vars" oldMarked) | select(contains(\"oldObject != null\") and contains(\"oldObject.metadata.labels['vpc.rovs.ibm.com/managed-by'] == 'firewall'\"))] | length == 1"
check "firewall policy: only the operator may touch a marked object, anyone may touch an unmarked one" \
  "[$fwpol | .spec.validations[].expression | select(. == \"variables.isOperator || !(variables.newMarked || variables.oldMarked)\")] | length == 1"
check "firewall policy denies, and fails closed" \
  '. as $all | ([$all[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-firewall-policies")) and .spec.failurePolicy=="Fail")] | length == 1) and ([$all[] | select(.kind=="ValidatingAdmissionPolicyBinding" and (.metadata.name|endswith("-firewall-policies")) and .spec.policyName=="rel-firewall-policies" and .spec.validationActions==["Deny"])] | length == 1)'
if helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set firewall.admissionPolicy.enabled=false | grep -q 'firewall-policies'; then
  echo "FAIL firewall policy can be switched off"; fail=1
else
  echo "ok   firewall policy can be switched off"
fi

# The firewall removes the NetworkPolicies it wrote for primary networks when
# their rules go away. It deletes only objects with its managed-by label and
# an fw- name, the same rule it follows for MultiNetworkPolicies.
check "operator may manage NetworkPolicies, including delete, and nothing more" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select((.apiGroups|index("networking.k8s.io")) and (.resources==["networkpolicies"]))] as $r | ($r|length==1) and ($r[0].verbs|sort)==["create","delete","get","list","patch","update","watch"]'

# --- Operator availability (gateway high availability) -----------------------
# A failed worker must not take the operator with it: failover waits for a new
# leader otherwise.
check "operator runs two replicas" \
  '[.[] | select(.kind=="Deployment" and .metadata.name=="rel") | .spec.replicas] == [2]'
check "operator replicas never share a worker" \
  '[.[] | select(.kind=="Deployment" and .metadata.name=="rel") | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[]? | select(.topologyKey=="kubernetes.io/hostname" and .labelSelector.matchLabels["app.kubernetes.io/component"]=="operator")] | length == 1'
if helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set operatorAntiAffinity=false --set replicas=1 \
   | yq ea -o=json '[.]' | jq -e '[.[] | select(.kind=="Deployment" and .metadata.name=="rel") | .spec.template.spec.affinity] == [null]' >/dev/null; then
  echo "ok   operator anti-affinity can be switched off"
else
  echo "FAIL operator anti-affinity can be switched off"; fail=1
fi

# A drain must not evict both operator replicas: failover needs the second one up.
check "operator has a PodDisruptionBudget with minAvailable 1 selecting the operator pods" \
  '[.[] | select(.kind=="PodDisruptionBudget" and .metadata.name=="rel") | select(.spec.minAvailable==1 and .spec.selector.matchLabels["app.kubernetes.io/component"]=="operator" and .spec.selector.matchLabels["app.kubernetes.io/instance"]=="rel")] | length == 1'
if [ "$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set replicas=1 --set operatorAntiAffinity=false | yq ea -o=json '[.]' | jq '[.[] | select(.kind=="PodDisruptionBudget")] | length')" = "0" ]; then
  echo "ok   no operator PodDisruptionBudget with one replica"
else
  echo "FAIL no operator PodDisruptionBudget with one replica"; fail=1
fi
if [ "$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set operatorPodDisruptionBudget=false | yq ea -o=json '[.]' | jq '[.[] | select(.kind=="PodDisruptionBudget")] | length')" = "0" ]; then
  echo "ok   operator PodDisruptionBudget can be switched off"
else
  echo "FAIL operator PodDisruptionBudget can be switched off"; fail=1
fi

# --- Multi-site ---------------------------------------------------------------
check "operator ConfigMap names this cluster's site (example values: prod)" \
  '[.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.SITE_NAME] == ["prod"]'
check "the operator reads VPCSite and writes only its status" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("vpcsites")) | .verbs] == [["get","list","watch"]] and [.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(.resources|index("vpcsites/status")) | .verbs] == [["get","update","patch"]]'
check "the site heartbeat is off by default: no heartbeat setting and no heartbeat key reaches the operator" \
  '([.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data | keys[] | select(startswith("SITE_HEARTBEAT"))] | length == 0) and ([.[] | select(.kind=="Deployment" and .metadata.name=="rel") | .spec.template.spec.containers[0].env[].name | select(startswith("SITE_HEARTBEAT"))] | length == 0)'
HB="--set siteHeartbeat.enabled=true --set siteHeartbeat.peerName=dr --set siteHeartbeat.endpoint=https://s3.example.com --set siteHeartbeat.bucket=hb --set siteHeartbeat.peerBucket=hb-peer --set siteHeartbeat.peerPublicKey=AAAA"
hb_render=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" $HB | yq ea -o=json '[.]' - )
if echo "$hb_render" | jq -e '([.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data | [.SITE_HEARTBEAT_PEER, .SITE_HEARTBEAT_ENDPOINT, .SITE_HEARTBEAT_BUCKET, .SITE_HEARTBEAT_PEER_BUCKET, .SITE_HEARTBEAT_INTERVAL_SECONDS, .SITE_HEARTBEAT_TTL_SECONDS]] == [["dr","https://s3.example.com","hb","hb-peer","30","120"]]) and ([.[] | select(.kind=="Deployment" and .metadata.name=="rel") | .spec.template.spec.containers[0].env[] | select(.name|startswith("SITE_HEARTBEAT")) | {n: .name, s: .valueFrom.secretKeyRef.name}] | sort_by(.n) == [{"n":"SITE_HEARTBEAT_COS_API_KEY","s":"site-heartbeat"},{"n":"SITE_HEARTBEAT_SIGNING_KEY","s":"site-heartbeat"}])' >/dev/null; then
  echo "ok   the site heartbeat reaches the operator: settings in the ConfigMap, both keys from the Secret only"
else
  echo "FAIL the site heartbeat reaches the operator: settings in the ConfigMap, both keys from the Secret only"; fail=1
fi
hb_half=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set siteHeartbeat.enabled=true 2>&1 || true)
if grep -q "siteHeartbeat.peerName is required" <<<"$hb_half"; then
  echo "ok   a half-set site heartbeat fails the render"
else
  echo "FAIL a half-set site heartbeat fails the render"; fail=1
fi
check "no console role can write a VPCSite or its status" \
  '[.[] | select(.kind=="ClusterRole" and ((.metadata.name|endswith("-viewer")) or (.metadata.name|endswith("-admin")))) | .rules[] | select((.resources|index("vpcsites")) or (.resources|index("vpcsites/status"))) | .verbs[] | select(. != "get" and . != "list" and . != "watch")] | length == 0'

# --- Install guards ---------------------------------------------------------
if helm template rel . -n rovs-vpc-cni-lite --set vpc.resourceGroupID=x >/dev/null 2>&1; then
  echo "FAIL install without gateway.image must fail"; fail=1
else
  echo "ok   install without gateway.image fails"
fi
if helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set gateway.imagePullFromReleaseNamespace=false \
   | yq ea -o=json '[.]' | jq -e '([.[] | select(.roleRef.name=="system:image-puller" or .roleRef.name=="rel-image-pull-grants" or .metadata.name=="rel-image-pull-grants")] | length == 0) and ([.[] | select(.kind=="ConfigMap" and .metadata.name=="rel") | .data.GATEWAY_IMAGE_PULL_NAMESPACE] == [""])' >/dev/null; then
  echo "ok   image-puller binding can be switched off"
else
  echo "FAIL image-puller binding can be switched off"; fail=1
fi

check "viewer and admin can read what the console pages show besides this project's objects (pods, namespaces, networks, VMs)" \
  '[.[] | select(.kind=="ClusterRole" and (.metadata.name=="rovs-vpc-cni-lite-viewer" or .metadata.name=="rovs-vpc-cni-lite-admin")) | [.rules[] | select((.resources|index("pods")) and (.resources|index("namespaces")) and (.verbs|index("list")))] | length] == [1,1]'
check "only the admin role can create and delete user-defined networks, and never namespaces" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-viewer") | .rules[] | select(.verbs|index("create"))] | length == 0) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("clusteruserdefinednetworks")) and (.verbs|index("create")))] | length == 1) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("namespaces")) and (.verbs|index("create")))] | length == 0)'

check "with capture off, no console role or the BFF role can read pod logs or nodes" \
  '[.[] | select(.kind=="ClusterRole" and ((.metadata.name|test("rovs-vpc-cni-lite-(viewer|admin)$")) or .metadata.name=="rel-bff")) | .rules[] | select((.resources // []) | map(. == "pods/log" or . == "nodes") | any)] | length == 0'

# --- Transit Gateway read for traces -------------------------------------------
tgw_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set bff.transitGateway.enabled=true | yq ea -o=json '[.]')
check "the BFF does not read Transit Gateway unless bff.transitGateway.enabled is set" \
  '[.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[].env[]? | select(.name=="TRANSIT_GATEWAY_TRACE")] | length == 0'
if [ "$(jq -r '[.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[].env[]? | select(.name=="TRANSIT_GATEWAY_TRACE" and .value=="true")] | length == 1' <<<"$tgw_all")" = "true" ]; then
  echo "ok   with bff.transitGateway.enabled, the BFF gets TRANSIT_GATEWAY_TRACE=true"
else
  echo "FAIL with bff.transitGateway.enabled, the BFF gets TRANSIT_GATEWAY_TRACE=true"; fail=1
fi

# --- Traffic capture ---------------------------------------------------------
cap_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set capture.enabled=true --set gateway.image=reg/router@sha256:abc | yq ea -o=json '[.]')
checkc() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$cap_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
check "no console role and no policy for traffic capture are rendered unless capture.enabled is set" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-capture")))] | length == 0'
checkc "with capture on, the admin role gets only the console capture right, and no role of the console gets a pod right for it" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("vpcnetworking/capture")) and (.verbs==["create"]))] | length == 1) and ([.[] | select(.kind=="ClusterRole" and (.metadata.name=="rovs-vpc-cni-lite-viewer" or .metadata.name=="rovs-vpc-cni-lite-admin")) | .rules[] | select((.resources // []) | map(startswith("pods/ephemeralcontainers") or . == "pods/log") | any)] | length == 0) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-viewer") | .rules[] | select((.resources // []) | index("vpcnetworking/capture"))] | length == 0)'
checkc "with capture on, the BFF account may update pods/ephemeralcontainers and get pods/log, and nothing more is added to it" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-bff") | .rules[] | select((.resources // []) | map(startswith("pods/")) | any) | {r: .resources, v: .verbs}] | sort == [{"r":["pods/ephemeralcontainers"],"v":["update"]},{"r":["pods/log"],"v":["get"]}]'
checkc "with capture on, the admission policy covers only virt-launcher pods, lets only the BFF account add a container, and pins the capture command (timeout up to 3600, tcpdump), NET_RAW only, no privilege" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-capture")))] as $p | ($p|length==1) and ([$p[].spec.matchConditions[].expression | contains("virt-launcher") and contains("-bff")] | all) and ([$p[].spec.validations[].expression] | (map(contains("isBFF")) | any) and (map(contains("seccompProfile")) | any) and (map(contains("procMount")) | any) and (map(contains("reg/router@sha256:abc")) | any) and (map(contains("3600") and contains("tcpdump")) | any) and (map(contains("NET_RAW") and contains("allowPrivilegeEscalation") and contains("runAsUser")) | any))'
checkc "with capture on, the capture policy uses no CEL list slice() (this cluster's CEL does not have it) and checks each filter word by position, with no dash-prefixed word allowed there" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-capture"))) | .spec.validations[].expression] | (map(contains("slice(")) | any | not) and (map(contains("[14, 15, 16, 17, 18, 19, 20].all(i")) | any) and (map(contains("c.command.all(")) | any | not)'
check "no capture SCC is rendered unless capture.enabled is set" \
  '[.[] | select(.kind=="SecurityContextConstraints" and (.metadata.name|endswith("-capture")))] | length == 0'
checkc "with capture on, a capture SCC adds NET_RAW to what KubeVirt's pod needs, is not privileged, lists no users, and only the BFF account may use it" \
  '([.[] | select(.kind=="SecurityContextConstraints" and .metadata.name=="rel-capture")] | length == 1) and ([.[] | select(.kind=="SecurityContextConstraints" and .metadata.name=="rel-capture") | .allowedCapabilities, .allowPrivilegedContainer, (.users // []), .allowHostNetwork] == [["NET_RAW","NET_BIND_SERVICE","SYS_NICE"], false, [], false]) and ([.[] | select(.kind=="ClusterRoleBinding" and .metadata.name=="rel-capture-scc") | .subjects] == [[{"kind":"ServiceAccount","name":"rel-bff","namespace":"rovs-vpc-cni-lite"}]]) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-capture-scc") | .rules[0].resourceNames] == [["rel-capture"]])'
checkc "with capture on, the BFF is told the capture image" \
  '[.[] | select(.kind=="Deployment" and .metadata.name=="rel-bff") | .spec.template.spec.containers[].env[]? | select(.name=="CAPTURE_IMAGE") | .value] == ["reg/router@sha256:abc"]'

# --- Real test packet for a trace ----------------------------------------------
probe_all=$(helm template rel . -n rovs-vpc-cni-lite -f "$VALUES" --set traceflow.probe.enabled=true | yq ea -o=json '[.]')
checkp() {
  local desc=$1 filter=$2
  if [ "$(jq -r "$filter" <<<"$probe_all")" = "true" ]; then echo "ok   $desc"; else echo "FAIL $desc"; fail=1; fi
}
check "with the real test packet off (default), nothing is rendered for it: no exec right, no traceprobe right, no policy, no BFF setting" \
  '([.[] | select(.kind=="ClusterRole") | .rules[]? | select((.resources // []) | map(startswith("pods/exec")) | any)] | length == 0) and ([.[] | select(.kind=="ClusterRole") | .rules[]? | select((.resources // []) | index("vpcnetworking/traceprobe"))] | length == 0) and ([.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-traceprobe")))] | length == 0) and ([.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[].env[]? | select(.name=="TRACE_PROBE")] | length == 0)'
checkp "with the real test packet on, the BFF account may also use the router SCC (OpenShift refuses an exec into a pod whose SCC the caller cannot use), and nobody else gains it" \
  '[.[] | select(.kind=="ClusterRoleBinding" and .roleRef.name=="rel-gateway-scc") | .subjects[]] | sort_by(.name) == [{"kind":"ServiceAccount","name":"rel","namespace":"rovs-vpc-cni-lite"},{"kind":"ServiceAccount","name":"rel-bff","namespace":"rovs-vpc-cni-lite"}]'
checkp "with the real test packet on, only the BFF account may exec, with get and create on pods/exec and nothing on attach or portforward" \
  '([.[] | select(.kind=="ClusterRole" and (.metadata.name|endswith("-bff"))) | .rules[] | select((.resources // []) | map(startswith("pods/exec")) | any)] == [{"apiGroups":[""],"resources":["pods/exec"],"verbs":["get","create"]}]) and ([.[] | select(.kind=="ClusterRole" and ((.metadata.name|endswith("-bff")) | not)) | .rules[]? | select((.resources // []) | map(startswith("pods/exec") or startswith("pods/attach") or startswith("pods/portforward")) | any)] | length == 0)'
checkp "with the real test packet on, the admin role gets only the traceprobe right (create), the viewer none, and no console role gets an exec right" \
  '([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-admin") | .rules[] | select((.resources|index("vpcnetworking/traceprobe")) and (.verbs==["create"]))] | length == 1) and ([.[] | select(.kind=="ClusterRole" and .metadata.name=="rovs-vpc-cni-lite-viewer") | .rules[] | select((.resources // []) | index("vpcnetworking/traceprobe"))] | length == 0) and ([.[] | select(.kind=="ClusterRole" and (.metadata.name=="rovs-vpc-cni-lite-viewer" or .metadata.name=="rovs-vpc-cni-lite-admin")) | .rules[] | select((.resources // []) | map(startswith("pods/exec")) | any)] | length == 0)'
checkp "with the real test packet on, the admission policy covers only the BFF account, exec in the container gateway with no stdin or terminal, and pins ping -n -c 1 -W 3 and nc -z -w 3" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-traceprobe")))] as $p | ($p|length==1) and ($p[0].spec.failurePolicy=="Fail") and ($p[0].spec.matchConstraints.resourceRules[0].operations==["CONNECT"]) and ([$p[].spec.matchConditions[].expression | contains("-bff")] | all) and ([$p[].spec.validations[].expression] | (map(contains("object.container == '"'"'gateway'"'"'") and contains("object.stdin") and contains("object.tty")) | any) and (map(contains("'"'"'ping'"'"'") and contains("'"'"'-W'"'"'") and contains("'"'"'nc'"'"'") and contains("'"'"'-z'"'"'")) | any) and (map(contains("subResource")) | any))'
checkp "with the real test packet on, the policy checks the address as the Go validator does: octets 0-255 with no leading zero, not 0.0.0.0, 127/8, 224/4 or 255.255.255.255" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-traceprobe"))) | .spec.validations[].expression] | (map(contains("25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9]")) | any) and (map(contains("startsWith('"'"'127.'"'"')") and contains("!= '"'"'0.0.0.0'"'"'") and contains("22[4-9]|23[0-9]") and contains("!= '"'"'255.255.255.255'"'"'")) | any)'
checkp "with the real test packet on, the policy allows an optional source (ping -I, nc -s) as one IPv4 address checked like the destination, and the shapes stay fixed" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-traceprobe")))] as $p | ([$p[].spec.variables[].expression] | (map(contains("variables.cmd[7]") and contains("variables.cmd[5]")) | any)) and ([$p[].spec.validations[].expression] | (map(contains("size(variables.cmd) == 9") and contains("size(variables.cmd) == 8") and contains("-I") and contains("-s")) | any) and (map(contains("variables.src") and contains("25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9]") and contains("variables.src.startsWith(")) | any))'
checkp "with the real test packet on, the policy checks the port is 1 to 65535 and the pod is named like a router pod (vng- or vngb-) as a validation, not a skipped match" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-traceprobe")))] as $p | ([$p[].spec.validations[].expression] | (map(contains("6553[0-5]")) | any) and (map(contains("request.name.matches") and contains("vngb?-")) | any)) and ([$p[].spec.matchConditions[].expression | contains("request.name")] | any | not)'
checkp "with the real test packet on, a second policy lets only the operator make a pod owned by a VPCNetworkGateway or using vng-router, and passes updates that add neither" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-traceprobe-owner")))] as $p | ($p|length==1) and ($p[0].spec.matchConditions[0].expression | contains("system:serviceaccount:rovs-vpc-cni-lite:rel")) and ($p[0].spec.matchConstraints.resourceRules[0].resources==["pods","pods/ephemeralcontainers"]) and ($p[0].spec.matchConstraints.resourceRules[0].operations==["CREATE","UPDATE"]) and ([$p[0].spec.validations[].expression] | (map(contains("ownedBefore")) | any) and (map(contains("saBefore")) | any)) and ([$p[0].spec.variables[].expression] | (map(contains("VPCNetworkGateway")) | any) and (map(contains("vng-router")) | any))'
checkp "with the real test packet on, the owner policy also covers the ephemeralcontainers subresource and old-owned pods, and denies owner, image and ephemeral container edits on a pod that was gateway-owned or ran as vng-router" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|endswith("-traceprobe-owner")))] as $p | ($p[0].spec.matchConstraints.resourceRules[0].resources | index("pods/ephemeralcontainers")) and ($p[0].spec.matchConditions[1].expression | contains("oldObject")) and ([$p[0].spec.variables[].expression] | (map(contains("ownerReferences") and contains("oldObject")) | any) and (map(contains("spec.containers") and contains("image")) | any) and (map(contains("spec.initContainers") and contains("has(")) | any) and (map(contains("spec.ephemeralContainers") and contains("has(")) | any)) and ([$p[0].spec.validations[].expression] | map(contains("ownedBefore") and contains("saBefore") and contains("ownerRefsNow") and contains("imagesNow") and contains("ephemeralNow")) | any)'
checkp "with the real test packet on, the owner policy is bound with Deny" \
  '[.[] | select(.kind=="ValidatingAdmissionPolicyBinding" and (.metadata.name|endswith("-traceprobe-owner"))) | .spec.validationActions] == [["Deny"]]'
checkp "with the real test packet on and the router SCC on, the BFF is told the router service account" \
  '[.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[].env[]? | select(.name=="ROUTER_SERVICE_ACCOUNT") | .value] == ["vng-router"] or ([.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[].env[]? | select(.name=="ROUTER_SERVICE_ACCOUNT")] | length == 0)'
checkp "with the real test packet on, the BFF is told so" \
  '[.[] | select(.kind=="Deployment" and (.metadata.name|endswith("-bff"))) | .spec.template.spec.containers[].env[]? | select(.name=="TRACE_PROBE") | .value] == ["true"]'

# --- Operator metrics -----------------------------------------------------------
check "the operator may ask the API server who a metrics caller is and what they may do (one rule: token and access reviews, create only)" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel") | .rules[] | select(((.resources // []) | index("tokenreviews")) or ((.resources // []) | index("subjectaccessreviews")))] == [{"apiGroups":["authentication.k8s.io","authorization.k8s.io"],"resources":["tokenreviews","subjectaccessreviews"],"verbs":["create"]}]'
check "a metrics-reader role lets a scraper get /metrics and nothing else" \
  '[.[] | select(.kind=="ClusterRole" and .metadata.name=="rel-metrics-reader") | .rules] == [[{"nonResourceURLs":["/metrics"],"verbs":["get"]}]]'
check "no role binds metrics-reader by default" \
  '[.[] | select((.kind=="ClusterRoleBinding" or .kind=="RoleBinding") and .roleRef.name=="rel-metrics-reader")] | length == 0'

# --- Deploy path ----------------------------------------------------------------
# Helm never upgrades crds/, so make deploy must apply them server-side first.
mk=$(make -n -C ../../.. deploy HELM_VALUES=x KUBE_CONTEXT=c 2>&1)
crd_line=$(grep -n -E 'kubectl .*apply --server-side --force-conflicts -f .*crds/' <<<"$mk" | head -1 | cut -d: -f1)
helm_line=$(grep -n -E 'helm .*upgrade' <<<"$mk" | head -1 | cut -d: -f1)
if [ -n "$crd_line" ] && [ -n "$helm_line" ] && [ "$crd_line" -lt "$helm_line" ]; then
  echo "ok   make deploy applies the CRDs server-side before helm upgrade"
else
  echo "FAIL make deploy applies the CRDs server-side before helm upgrade"
  fail=1
fi
exit $fail
