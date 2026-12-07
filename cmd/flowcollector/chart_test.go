package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"path"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
)

// These tests render the Helm chart with helm (they skip when helm is missing)
// and check the flow monitoring objects: the agent DaemonSet, the collector
// Deployment, its volume, Service, RBAC, NetworkPolicy and the API token Secret.

const (
	chartDir    = "../../deploy/helm/rovs-vpc-cni-lite"
	chartNS     = "ns"
	agentName   = "r-flow-agent"
	collName    = "r-flow-collector"
	tokenSecret = "r-flow-api-token"
)

// chartBase is the --set arguments every render needs.
var chartBase = []string{
	"--set", "gateway.image=example.invalid/router@sha256:0",
	"--set", "vpc.resourceGroupID=rg",
	"--set", "bff.image.repository=example.invalid/bff",
	"--set", "bff.image.digest=sha256:bff",
}

// flowOn turns flow monitoring on with two internal ranges.
var flowOn = []string{
	"--set", "flowMonitoring.enabled=true",
	"--set", "flowMonitoring.internalRanges={172.23.0.0/16,172.21.0.0/16}",
}

// helmTemplate renders the chart and returns the objects, or the render error.
func helmTemplate(t *testing.T, args ...string) ([]*unstructured.Unstructured, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	all := append([]string{"template", "r", chartDir, "-n", chartNS}, chartBase...)
	all = append(all, args...)
	var out, stderr bytes.Buffer
	cmd := exec.Command("helm", all...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, &renderError{msg: stderr.String()}
	}
	var objs []*unstructured.Unstructured
	dec := k8syaml.NewYAMLOrJSONDecoder(&out, 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil {
			break
		}
		if len(u.Object) > 0 {
			objs = append(objs, u)
		}
	}
	return objs, nil
}

type renderError struct{ msg string }

func (e *renderError) Error() string { return e.msg }

func mustRender(t *testing.T, args ...string) []*unstructured.Unstructured {
	t.Helper()
	objs, err := helmTemplate(t, args...)
	if err != nil {
		t.Fatalf("helm template: %v", err)
	}
	return objs
}

// object finds the object of the given kind and name and converts it into out.
func object(t *testing.T, objs []*unstructured.Unstructured, kind, name string, out any) {
	t.Helper()
	for _, o := range objs {
		if o.GetKind() == kind && o.GetName() == name {
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, out); err != nil {
				t.Fatalf("convert %s %s: %v", kind, name, err)
			}
			return
		}
	}
	t.Fatalf("no %s named %s in the render", kind, name)
}

func envOf(c corev1.Container) map[string]corev1.EnvVar {
	m := map[string]corev1.EnvVar{}
	for _, e := range c.Env {
		m[e.Name] = e
	}
	return m
}

func wantEnv(t *testing.T, who string, env map[string]corev1.EnvVar, name, value string) {
	t.Helper()
	e, ok := env[name]
	if !ok {
		t.Errorf("%s: env %s is not set", who, name)
		return
	}
	if e.Value != value {
		t.Errorf("%s: env %s = %q, want %q", who, name, e.Value, value)
	}
}

func bffDeployment(t *testing.T, objs []*unstructured.Unstructured) appsv1.Deployment {
	t.Helper()
	var d appsv1.Deployment
	object(t, objs, "Deployment", "r-bff", &d)
	return d
}

func TestChart_FlowMonitoringOffRendersNothing(t *testing.T) {
	objs := mustRender(t)
	for _, o := range objs {
		if strings.Contains(strings.ToLower(o.GetName()), "flow") {
			t.Errorf("flow monitoring is off but %s %s is rendered", o.GetKind(), o.GetName())
		}
	}
	bff := bffDeployment(t, objs)
	for _, e := range bff.Spec.Template.Spec.Containers[0].Env {
		if strings.HasPrefix(e.Name, "FLOW_") {
			t.Errorf("flow monitoring is off but the BFF has env %s", e.Name)
		}
	}
	for _, v := range bff.Spec.Template.Spec.Volumes {
		if strings.Contains(v.Name, "flow") {
			t.Errorf("flow monitoring is off but the BFF has volume %s", v.Name)
		}
	}
}

// filterRule is one FLOW_FILTER_RULES entry, as the agent parses it.
type filterRule struct {
	IPCIDR   string `json:"ip_cidr"`
	PeerCIDR string `json:"peer_cidr"`
	Action   string `json:"action"`
}

func TestChart_FlowMonitoringOnRendersAgentAndCollector(t *testing.T) {
	objs := mustRender(t, flowOn...)

	var ds appsv1.DaemonSet
	object(t, objs, "DaemonSet", agentName, &ds)
	pod := ds.Spec.Template.Spec
	if !pod.HostNetwork {
		t.Error("agent: hostNetwork is not true")
	}
	if pod.DNSPolicy != corev1.DNSClusterFirstWithHostNet {
		t.Errorf("agent: dnsPolicy = %q, want ClusterFirstWithHostNet", pod.DNSPolicy)
	}
	if pod.ServiceAccountName != agentName {
		t.Errorf("agent: serviceAccountName = %q, want %s", pod.ServiceAccountName, agentName)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("agent: the service account token is mounted; the agent needs no API access")
	}
	tolerAll := false
	for _, tol := range pod.Tolerations {
		if tol.Operator == corev1.TolerationOpExists && tol.Key == "" {
			tolerAll = true
		}
	}
	if !tolerAll {
		t.Error("agent: does not tolerate every taint; the collector tracks every node, so a node without an agent shows a gap that never closes")
	}
	if got := ds.Spec.Template.Labels["app.kubernetes.io/component"]; got != "flow-agent" {
		t.Errorf("agent: pod label component = %q, want flow-agent (the collector's AGENT_LABEL_SELECTOR)", got)
	}
	if got := ds.Spec.Template.Annotations["openshift.io/required-scc"]; got != agentName {
		t.Errorf("agent: required-scc annotation = %q, want %s", got, agentName)
	}
	if len(pod.Containers) != 1 {
		t.Fatalf("agent: %d containers, want 1", len(pod.Containers))
	}
	c := pod.Containers[0]
	if !strings.HasPrefix(c.Image, "quay.io/netobserv/netobserv-ebpf-agent@sha256:") {
		t.Errorf("agent: image %q is not the netobserv agent pinned by digest", c.Image)
	}
	if c.SecurityContext == nil || c.SecurityContext.Privileged == nil || !*c.SecurityContext.Privileged {
		t.Error("agent: container is not privileged")
	}
	bpf := false
	for _, v := range pod.Volumes {
		if v.HostPath != nil && v.HostPath.Path == "/sys/fs/bpf" {
			for _, m := range c.VolumeMounts {
				if m.Name == v.Name && m.MountPath == "/sys/fs/bpf" {
					bpf = true
				}
			}
		}
	}
	if !bpf {
		t.Error("agent: /sys/fs/bpf is not mounted from the host")
	}
	env := envOf(c)
	wantEnv(t, "agent", env, "EXPORT", "grpc")
	wantEnv(t, "agent", env, "TARGET_HOST", collName+"."+chartNS+".svc")
	wantEnv(t, "agent", env, "TARGET_PORT", "9999")
	wantEnv(t, "agent", env, "SAMPLING", "1")
	wantEnv(t, "agent", env, "CACHE_ACTIVE_TIMEOUT", "5s")
	if _, ok := env["INTERFACES"]; ok {
		t.Error("agent: INTERFACES is set; the narrower attach was not proven for gateway pods")
	}
	if e := env["AGENT_IP"]; e.ValueFrom == nil || e.ValueFrom.FieldRef == nil || e.ValueFrom.FieldRef.FieldPath != "status.hostIP" {
		t.Error("agent: AGENT_IP is not the node's address (status.hostIP); the collector refuses a record whose agent address names another node")
	}

	var rules []filterRule
	if err := json.Unmarshal([]byte(env["FLOW_FILTER_RULES"].Value), &rules); err != nil {
		t.Fatalf("agent: FLOW_FILTER_RULES is not a JSON list: %v (%q)", err, env["FLOW_FILTER_RULES"].Value)
	}
	ranges := []string{"172.23.0.0/16", "172.21.0.0/16"}
	var wantRules []filterRule
	for _, a := range ranges {
		for _, b := range ranges {
			wantRules = append(wantRules, filterRule{IPCIDR: a, PeerCIDR: b, Action: "Reject"})
		}
	}
	wantRules = append(wantRules,
		filterRule{IPCIDR: "0.0.0.0/0", Action: "Accept"},
		filterRule{IPCIDR: "::/0", Action: "Accept"})
	if len(rules) != len(wantRules) {
		t.Fatalf("agent: %d filter rules, want %d: %+v", len(rules), len(wantRules), rules)
	}
	for i := range wantRules {
		if rules[i] != wantRules[i] {
			t.Errorf("agent: filter rule %d = %+v, want %+v", i, rules[i], wantRules[i])
		}
	}

	var pvc corev1.PersistentVolumeClaim
	object(t, objs, "PersistentVolumeClaim", collName, &pvc)
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "10Gi" {
		t.Errorf("PVC: storage = %s, want 10Gi", got)
	}
	if pvc.Spec.StorageClassName != nil {
		t.Errorf("PVC: storageClassName = %q; it must be left out so the default class is used", *pvc.Spec.StorageClassName)
	}

	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 1 {
		t.Error("collector: replicas is not 1")
	}
	if dep.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("collector: strategy = %q, want Recreate (one writer of the volume)", dep.Spec.Strategy.Type)
	}
	cpod := dep.Spec.Template.Spec
	if cpod.ServiceAccountName != collName {
		t.Errorf("collector: serviceAccountName = %q, want %s", cpod.ServiceAccountName, collName)
	}
	cc := cpod.Containers[0]
	if strings.Join(cc.Command, " ") != "/flowcollector" {
		t.Errorf("collector: command = %v, want [/flowcollector]", cc.Command)
	}
	if cc.Image != "example.invalid/bff@sha256:bff" {
		t.Errorf("collector: image = %q, want the BFF image", cc.Image)
	}
	cenv := envOf(cc)
	wantEnv(t, "collector", cenv, "STORE_DIR", "/data")
	wantEnv(t, "collector", cenv, "STORE_MAX_BYTES", "9663676416") // 9/10 of 10Gi
	wantEnv(t, "collector", cenv, "AGENT_LABEL_SELECTOR", "app.kubernetes.io/component=flow-agent")
	wantEnv(t, "collector", cenv, "AGENT_NAMESPACE", chartNS)
	if _, ok := cenv["CLOUD_LOGS_ENDPOINT"]; ok {
		t.Error("collector: CLOUD_LOGS_ENDPOINT is set while Cloud Logs is off")
	}
	data := false
	for _, v := range cpod.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == collName {
			for _, m := range cc.VolumeMounts {
				if m.Name == v.Name && m.MountPath == "/data" {
					data = true
				}
			}
		}
	}
	if !data {
		t.Error("collector: the PVC is not mounted at /data")
	}

	var svc corev1.Service
	object(t, objs, "Service", collName, &svc)
	ports := map[int32]bool{}
	for _, p := range svc.Spec.Ports {
		ports[p.Port] = true
	}
	if !ports[9999] || !ports[8080] {
		t.Errorf("collector Service: ports %v, want 9999 and 8080", svc.Spec.Ports)
	}
	if svc.Spec.Selector["app.kubernetes.io/component"] != "flow-collector" ||
		dep.Spec.Template.Labels["app.kubernetes.io/component"] != "flow-collector" {
		t.Error("collector Service does not select the collector pods")
	}

	bffEnv := envOf(bffDeployment(t, objs).Spec.Template.Spec.Containers[0])
	wantEnv(t, "BFF", bffEnv, "FLOW_COLLECTOR_URL", "http://"+collName+"."+chartNS+".svc:8080")
}

// tokenFile returns the file path, in the container, of the token Secret's key
// "token": the mount path of the volume that holds that Secret, plus the key.
func tokenFile(t *testing.T, who string, pod corev1.PodSpec) string {
	t.Helper()
	for _, v := range pod.Volumes {
		if v.Secret == nil || v.Secret.SecretName != tokenSecret {
			continue
		}
		for _, m := range pod.Containers[0].VolumeMounts {
			if m.Name == v.Name {
				return path.Join(m.MountPath, "token")
			}
		}
	}
	t.Fatalf("%s: the token Secret %s is not mounted", who, tokenSecret)
	return ""
}

func TestChart_FlowAPITokenSharedByCollectorAndBFF(t *testing.T) {
	objs := mustRender(t, flowOn...)

	var s corev1.Secret
	object(t, objs, "Secret", tokenSecret, &s)
	if len(s.Data["token"]) < 32 {
		t.Errorf("token Secret: key token holds %d bytes, want a random token of at least 32", len(s.Data["token"]))
	}

	var coll appsv1.Deployment
	object(t, objs, "Deployment", collName, &coll)
	bff := bffDeployment(t, objs)
	for _, p := range []struct {
		who string
		pod corev1.PodSpec
	}{{"collector", coll.Spec.Template.Spec}, {"BFF", bff.Spec.Template.Spec}} {
		file := tokenFile(t, p.who, p.pod)
		wantEnv(t, p.who, envOf(p.pod.Containers[0]), "FLOW_API_TOKEN_FILE", file)
	}
}

func TestChart_CloudLogsNeedsEndpointAndSecret(t *testing.T) {
	on := append(append([]string{}, flowOn...), "--set", "flowMonitoring.cloudLogs.enabled=true")
	endpoint := "https://abc.ingress.eu-de.logs.cloud.ibm.com"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"neither", nil, "flowMonitoring.cloudLogs.endpoint"},
		{"no secret", []string{"--set", "flowMonitoring.cloudLogs.endpoint=" + endpoint}, "flowMonitoring.cloudLogs.apiKeySecret"},
		{"no endpoint", []string{"--set", "flowMonitoring.cloudLogs.apiKeySecret=cl-key"}, "flowMonitoring.cloudLogs.endpoint"},
		{"not https", []string{"--set", "flowMonitoring.cloudLogs.endpoint=http://abc", "--set", "flowMonitoring.cloudLogs.apiKeySecret=cl-key"}, "https://"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := helmTemplate(t, append(append([]string{}, on...), tc.args...)...)
			if err == nil {
				t.Fatal("render succeeded; want it to fail")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("render error does not name %s:\n%s", tc.want, err)
			}
		})
	}

	t.Run("both given", func(t *testing.T) {
		objs := mustRender(t, append(append([]string{}, on...),
			"--set", "flowMonitoring.cloudLogs.endpoint="+endpoint,
			"--set", "flowMonitoring.cloudLogs.apiKeySecret=cl-key")...)
		var dep appsv1.Deployment
		object(t, objs, "Deployment", collName, &dep)
		pod := dep.Spec.Template.Spec
		env := envOf(pod.Containers[0])
		wantEnv(t, "collector", env, "CLOUD_LOGS_ENDPOINT", endpoint)
		keyFile := ""
		for _, v := range pod.Volumes {
			if v.Secret == nil || v.Secret.SecretName != "cl-key" {
				continue
			}
			for _, it := range v.Secret.Items {
				for _, m := range pod.Containers[0].VolumeMounts {
					if m.Name == v.Name && it.Key == "apikey" {
						keyFile = path.Join(m.MountPath, it.Path)
					}
				}
			}
		}
		if keyFile == "" {
			t.Fatal("collector: key apikey of Secret cl-key is not mounted")
		}
		wantEnv(t, "collector", env, "CLOUD_LOGS_KEY_FILE", keyFile)
	})
}

func TestChart_FlowStorageSizeAndClass(t *testing.T) {
	objs := mustRender(t, append(append([]string{}, flowOn...),
		"--set", "flowMonitoring.collector.storage=20Gi",
		"--set", "flowMonitoring.collector.storageClassName=fast")...)
	var pvc corev1.PersistentVolumeClaim
	object(t, objs, "PersistentVolumeClaim", collName, &pvc)
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "fast" {
		t.Errorf("PVC: storageClassName = %v, want fast", pvc.Spec.StorageClassName)
	}
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	wantEnv(t, "collector", envOf(dep.Spec.Template.Spec.Containers[0]), "STORE_MAX_BYTES", "19327352832") // 9/10 of 20Gi

	_, err := helmTemplate(t, append(append([]string{}, flowOn...), "--set", "flowMonitoring.collector.storage=10G")...)
	if err == nil || !strings.Contains(err.Error(), "flowMonitoring.collector.storage") {
		t.Errorf("storage 10G (not Mi, Gi or Ti): want a render error naming the value, got %v", err)
	}
}

func TestChart_FlowInternalRangesChecked(t *testing.T) {
	// The agent's kernel filter holds 16 entries: one per distinct range, plus
	// the two default accepts.
	var many []string
	for i := 0; i < 15; i++ {
		many = append(many, fmt.Sprintf("10.%d.0.0/16", i))
	}
	_, err := helmTemplate(t, "--set", "flowMonitoring.enabled=true",
		"--set", "flowMonitoring.internalRanges={"+strings.Join(many, ",")+"}")
	if err == nil || !strings.Contains(err.Error(), "at most 14") {
		t.Errorf("15 internal ranges: want a render error saying at most 14, got %v", err)
	}

	_, err = helmTemplate(t, "--set", "flowMonitoring.enabled=true",
		"--set", "flowMonitoring.internalRanges={172.23.0.0}")
	if err == nil || !strings.Contains(err.Error(), "172.23.0.0") {
		t.Errorf("a range without a prefix length: want a render error naming it, got %v", err)
	}

	// No ranges: no filter at all (the agent keeps every flow).
	objs := mustRender(t, "--set", "flowMonitoring.enabled=true")
	var ds appsv1.DaemonSet
	object(t, objs, "DaemonSet", agentName, &ds)
	if _, ok := envOf(ds.Spec.Template.Spec.Containers[0])["FLOW_FILTER_RULES"]; ok {
		t.Error("agent: FLOW_FILTER_RULES is set although internalRanges is empty")
	}

	// A repeated range is listed once (the agent refuses two rules with the
	// same pair).
	objs = mustRender(t, "--set", "flowMonitoring.enabled=true",
		"--set", "flowMonitoring.internalRanges={172.23.0.0/16,172.23.0.0/16}")
	object(t, objs, "DaemonSet", agentName, &ds)
	var rules []filterRule
	if err := json.Unmarshal([]byte(envOf(ds.Spec.Template.Spec.Containers[0])["FLOW_FILTER_RULES"].Value), &rules); err != nil {
		t.Fatal(err)
	}
	if len(rules) != 3 {
		t.Errorf("repeated range: %d rules, want 3 (one reject, two accepts): %+v", len(rules), rules)
	}
}

func TestChart_FlowAccess(t *testing.T) {
	objs := mustRender(t, flowOn...)

	// The agent's SCC: privileged and host network, used only by the agent's
	// service account, through a RoleBinding in the release namespace.
	var scc unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == "SecurityContextConstraints" && o.GetName() == agentName {
			scc = *o
		}
	}
	if scc.Object == nil {
		t.Fatalf("no SecurityContextConstraints %s", agentName)
	}
	for _, f := range []string{"allowPrivilegedContainer", "allowHostNetwork", "allowHostDirVolumePlugin"} {
		if v, _, _ := unstructured.NestedBool(scc.Object, f); !v {
			t.Errorf("agent SCC: %s is not true", f)
		}
	}
	for _, f := range []string{"allowHostPID", "allowHostIPC", "allowHostPorts"} {
		if v, _, _ := unstructured.NestedBool(scc.Object, f); v {
			t.Errorf("agent SCC: %s is true", f)
		}
	}
	if users, _, _ := unstructured.NestedSlice(scc.Object, "users"); len(users) != 0 {
		t.Errorf("agent SCC lists users %v; access is through the RoleBinding only", users)
	}
	var sccRole rbacv1.ClusterRole
	object(t, objs, "ClusterRole", agentName+"-scc", &sccRole)
	if len(sccRole.Rules) != 1 || strings.Join(sccRole.Rules[0].Verbs, ",") != "use" ||
		strings.Join(sccRole.Rules[0].ResourceNames, ",") != agentName {
		t.Errorf("agent SCC ClusterRole: rules %+v, want only use of %s", sccRole.Rules, agentName)
	}
	var sccBind rbacv1.RoleBinding
	object(t, objs, "RoleBinding", agentName+"-scc", &sccBind)
	if sccBind.RoleRef.Kind != "ClusterRole" || sccBind.RoleRef.Name != agentName+"-scc" ||
		len(sccBind.Subjects) != 1 || sccBind.Subjects[0].Kind != "ServiceAccount" ||
		sccBind.Subjects[0].Name != agentName || sccBind.Subjects[0].Namespace != chartNS {
		t.Errorf("agent SCC RoleBinding: %+v, want the agent service account only", sccBind)
	}

	// The collector reads VM instances, VPCVirtualMachines and nodes
	// cluster-wide, pods in its namespace, all read-only.
	var cr rbacv1.ClusterRole
	object(t, objs, "ClusterRole", collName, &cr)
	got := map[string]string{}
	for _, r := range cr.Rules {
		for _, res := range r.Resources {
			got[strings.Join(r.APIGroups, ",")+"/"+res] = strings.Join(r.Verbs, ",")
		}
	}
	want := map[string]string{"kubevirt.io/virtualmachineinstances": "list,watch", "/nodes": "list,watch",
		"vpc.rovs.ibm.com/vpcvirtualmachines": "list,watch"}
	if len(got) != len(want) {
		t.Errorf("collector ClusterRole: %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("collector ClusterRole: %s verbs %q, want %q", k, got[k], v)
		}
	}
	var crb rbacv1.ClusterRoleBinding
	object(t, objs, "ClusterRoleBinding", collName, &crb)
	if crb.RoleRef.Name != collName || len(crb.Subjects) != 1 || crb.Subjects[0].Name != collName || crb.Subjects[0].Namespace != chartNS {
		t.Errorf("collector ClusterRoleBinding: %+v", crb)
	}
	var role rbacv1.Role
	object(t, objs, "Role", collName, &role)
	if role.Namespace != chartNS || len(role.Rules) != 1 || strings.Join(role.Rules[0].Resources, ",") != "pods" ||
		strings.Join(role.Rules[0].Verbs, ",") != "list,watch" {
		t.Errorf("collector Role: %+v, want list,watch on pods in %s", role, chartNS)
	}
	var rb rbacv1.RoleBinding
	object(t, objs, "RoleBinding", collName, &rb)
	if rb.RoleRef.Kind != "Role" || rb.RoleRef.Name != collName || len(rb.Subjects) != 1 || rb.Subjects[0].Name != collName {
		t.Errorf("collector RoleBinding: %+v", rb)
	}

	// Ingress: 9999 from host-network pods (the agents), 8080 from the BFF.
	var np networkingv1.NetworkPolicy
	object(t, objs, "NetworkPolicy", collName, &np)
	if np.Spec.PodSelector.MatchLabels["app.kubernetes.io/component"] != "flow-collector" {
		t.Error("collector NetworkPolicy does not select the collector pods")
	}
	if len(np.Spec.PolicyTypes) != 1 || np.Spec.PolicyTypes[0] != networkingv1.PolicyTypeIngress {
		t.Errorf("collector NetworkPolicy: policyTypes %v, want [Ingress]", np.Spec.PolicyTypes)
	}
	if len(np.Spec.Ingress) != 2 {
		t.Fatalf("collector NetworkPolicy: %d ingress rules, want 2", len(np.Spec.Ingress))
	}
	byPort := map[int]networkingv1.NetworkPolicyIngressRule{}
	for _, r := range np.Spec.Ingress {
		if len(r.Ports) != 1 || len(r.From) != 1 {
			t.Fatalf("collector NetworkPolicy rule %+v: want one port and one peer", r)
		}
		byPort[r.Ports[0].Port.IntValue()] = r
	}
	agents := byPort[9999].From[0]
	if agents.NamespaceSelector == nil || agents.PodSelector != nil {
		t.Errorf("9999: peer %+v, want a namespace selector only", agents)
	} else if v, ok := agents.NamespaceSelector.MatchLabels["policy-group.network.openshift.io/host-network"]; !ok || v != "" {
		t.Errorf("9999: namespace selector %v, want the host-network policy group", agents.NamespaceSelector.MatchLabels)
	}
	bffPeer := byPort[8080].From[0]
	if bffPeer.PodSelector == nil || bffPeer.NamespaceSelector != nil ||
		bffPeer.PodSelector.MatchLabels["app.kubernetes.io/component"] != "bff" ||
		bffPeer.PodSelector.MatchLabels["app.kubernetes.io/instance"] != "r" {
		t.Errorf("8080: peer %+v, want this release's BFF pods only", bffPeer)
	}
}

func TestChart_StorePVCIsKept(t *testing.T) {
	// The store is kept until the admin deletes it: switching flow monitoring
	// off, or uninstalling, must not delete 7 days of history.
	objs := mustRender(t, flowOn...)
	var pvc corev1.PersistentVolumeClaim
	object(t, objs, "PersistentVolumeClaim", collName, &pvc)
	if got := pvc.Annotations["helm.sh/resource-policy"]; got != "keep" {
		t.Errorf("PVC: helm.sh/resource-policy = %q, want keep", got)
	}
	// Turning the switch back on reuses the kept claim, so the claim the
	// collector mounts has a fixed name.
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	found := false
	for _, v := range dep.Spec.Template.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		found = true
		if v.PersistentVolumeClaim.ClaimName != pvc.Name {
			t.Errorf("collector mounts claim %s, want %s", v.PersistentVolumeClaim.ClaimName, pvc.Name)
		}
	}
	if !found {
		t.Error("the collector mounts no claim")
	}
}

// Item 4: the agent keeps up to flowMonitoring.agent.cacheMaxFlows flows
// (default 100000) in its map, keeps the ring-buffer fallback off, and serves
// its dropped-flow count on the host for the collector to read.
func TestChart_AgentCapacityAndMetrics(t *testing.T) {
	check := func(args []string, wantCache, wantPort string) {
		t.Helper()
		objs := mustRender(t, append(append([]string{}, flowOn...), args...)...)
		var ds appsv1.DaemonSet
		object(t, objs, "DaemonSet", agentName, &ds)
		env := envOf(ds.Spec.Template.Spec.Containers[0])
		wantEnv(t, "agent", env, "CACHE_MAX_FLOWS", wantCache)
		wantEnv(t, "agent", env, "ENABLE_FLOWS_RINGBUF_FALLBACK", "false")
		wantEnv(t, "agent", env, "METRICS_ENABLE", "true")
		wantEnv(t, "agent", env, "METRICS_SERVER_PORT", wantPort)
		if e := env["METRICS_SERVER_ADDRESS"]; e.ValueFrom == nil || e.ValueFrom.FieldRef == nil || e.ValueFrom.FieldRef.FieldPath != "status.hostIP" {
			t.Error("agent: METRICS_SERVER_ADDRESS is not the node's address (status.hostIP)")
		}
		var dep appsv1.Deployment
		object(t, objs, "Deployment", collName, &dep)
		wantEnv(t, "collector", envOf(dep.Spec.Template.Spec.Containers[0]), "AGENT_METRICS_PORT", wantPort)
	}
	check(nil, "100000", "9400")
	check([]string{"--set", "flowMonitoring.agent.cacheMaxFlows=250000", "--set", "flowMonitoring.agent.metricsPort=9411"}, "250000", "9411")
}

// The collector warns about VM addresses inside the internal ranges, so it
// is given them.
func TestChart_CollectorGetsInternalRanges(t *testing.T) {
	objs := mustRender(t, flowOn...)
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	wantEnv(t, "collector", envOf(dep.Spec.Template.Spec.Containers[0]), "INTERNAL_RANGES", "172.23.0.0/16,172.21.0.0/16")
}

func TestChart_TokenSecretMountedReadOnly(t *testing.T) {
	objs := mustRender(t, flowOn...)
	var coll appsv1.Deployment
	object(t, objs, "Deployment", collName, &coll)
	bff := bffDeployment(t, objs)
	for _, p := range []struct {
		who string
		pod corev1.PodSpec
	}{{"collector", coll.Spec.Template.Spec}, {"BFF", bff.Spec.Template.Spec}} {
		vol := ""
		for _, v := range p.pod.Volumes {
			if v.Secret != nil && v.Secret.SecretName == tokenSecret {
				vol = v.Name
			}
		}
		found := false
		for _, m := range p.pod.Containers[0].VolumeMounts {
			if m.Name == vol {
				found = true
				if !m.ReadOnly {
					t.Errorf("%s: the token Secret is mounted read-write", p.who)
				}
			}
		}
		if !found {
			t.Errorf("%s: the token Secret is not mounted", p.who)
		}
	}
}
