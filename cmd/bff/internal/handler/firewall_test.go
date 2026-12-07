package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// fwObject turns a typed CR into the unstructured form the cluster returns.
func fwObject(t *testing.T, kind string, obj interface{}) *unstructured.Unstructured {
	t.Helper()
	// Typed values are passed by value in the callers; take the address here.
	var ptr interface{}
	switch v := obj.(type) {
	case v1alpha1.FirewallPolicy:
		ptr = &v
	case v1alpha1.WorkloadGroup:
		ptr = &v
	case v1alpha1.VPCVirtualMachine:
		ptr = &v
	default:
		ptr = obj
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(ptr)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetAPIVersion("vpc.rovs.ibm.com/v1alpha1")
	u.SetKind(kind)
	return u
}

func fwCreate(t *testing.T, c *fakeDynamic, gvr schema.GroupVersionResource, u *unstructured.Unstructured) {
	t.Helper()
	var err error
	if u.GetNamespace() != "" {
		_, err = c.Resource(gvr).Namespace(u.GetNamespace()).Create(context.Background(), u, metav1.CreateOptions{})
	} else {
		_, err = c.Resource(gvr).Create(context.Background(), u, metav1.CreateOptions{})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func fwPolicy(name, category string, seq int32, appliedTo ...string) v1alpha1.FirewallPolicy {
	return v1alpha1.FirewallPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.FirewallPolicySpec{
			Category: category, Sequence: seq, AppliedTo: appliedTo,
			Rules: []v1alpha1.FWRule{{
				Name: "r", Action: "allow", Direction: "in",
				Peers: []v1alpha1.FWPeer{{Any: true}},
			}},
		},
	}
}

func fwGroup(name, tier string) v1alpha1.WorkloadGroup {
	return v1alpha1.WorkloadGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.WorkloadGroupSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": tier}}},
	}
}

func fwVM(ns, name, tier, ip string) v1alpha1.VPCVirtualMachine {
	v := v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"tier": tier}}}
	v.Status.VirtualMachineName = name
	v.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "vlan250"}}
	v.Status.Networks = []v1alpha1.VPCVMNetworkStatus{{Name: "n0", IP: ip}}
	return v
}

func fwGateway(ns, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCNetworkGateway",
		"metadata":   map[string]interface{}{"name": name, "namespace": ns},
		"spec": map[string]interface{}{"firewall": map[string]interface{}{
			"enabled": true,
			"rules": []interface{}{map[string]interface{}{
				"name": "ssh", "action": "allow", "direction": "ingress",
				"source": "10.0.0.0/8", "protocol": "tcp", "port": int64(22), "priority": int64(100),
			}},
		}},
	}}
}

func fwServe(c *fakeDynamic, method, target, body string) *httptest.ResponseRecorder {
	h := NewFirewallHandler(c, "cl1")
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/firewall/rules", h.HandleRules)
	mux.HandleFunc("/api/v1/firewall/groups", h.HandleGroups)
	mux.HandleFunc("/api/v1/firewall/effective", h.HandleEffective)
	mux.HandleFunc("/api/v1/firewall/preview", h.HandlePreview)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

func fwWorld(t *testing.T) *fakeDynamic {
	c := newFakeDynamicClient()
	fwCreate(t, c, firewallPolicyGVR, fwObject(t, "FirewallPolicy", fwPolicy("late", "Application", 20, "web")))
	fwCreate(t, c, firewallPolicyGVR, fwObject(t, "FirewallPolicy", fwPolicy("early", "Emergency", 5, "web")))
	fwCreate(t, c, workloadGroupGVR, fwObject(t, "WorkloadGroup", fwGroup("web", "web")))
	fwCreate(t, c, vpcvmGVR, fwObject(t, "VPCVirtualMachine", fwVM("a", "web1", "web", "10.0.0.5")))
	fwCreate(t, c, vpcNetworkGatewayGVR, fwGateway("a", "gw1"))
	return c
}

func TestFirewallRules_ListsInOrderWithGatewayRows(t *testing.T) {
	rec := fwServe(fwWorld(t), http.MethodGet, "/api/v1/firewall/rules", "")
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Rows []struct {
			Position int
			Policy   string
		}
		Gateway []map[string]interface{}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 2 || got.Rows[0].Policy != "early" || got.Rows[1].Policy != "late" {
		t.Fatalf("rows = %+v", got.Rows)
	}
	if len(got.Gateway) != 1 {
		t.Fatalf("gateway rows = %v", got.Gateway)
	}
	g := got.Gateway[0]
	if g["gateway"] != "gw1" || g["namespace"] != "a" || g["name"] != "ssh" || g["action"] != "allow" ||
		g["direction"] != "ingress" || g["source"] != "10.0.0.0/8" || g["protocol"] != "tcp" || g["port"] != float64(22) {
		t.Fatalf("gateway row = %v", g)
	}
}

func TestFirewallRules_ProblemsListed(t *testing.T) {
	c := fwWorld(t)
	// Same category and sequence as "early": a conflict.
	fwCreate(t, c, firewallPolicyGVR, fwObject(t, "FirewallPolicy", fwPolicy("clash", "Emergency", 5, "web")))
	// Names a group that does not exist: invalid.
	fwCreate(t, c, firewallPolicyGVR, fwObject(t, "FirewallPolicy", fwPolicy("bad", "Application", 30, "nogroup")))
	rec := fwServe(c, http.MethodGet, "/api/v1/firewall/rules", "")
	var got struct {
		Problems []struct{ Policy, Reason string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, p := range got.Problems {
		seen[p.Policy] = p.Reason
	}
	if seen["bad"] == "" || (seen["clash"] == "" && seen["early"] == "") {
		t.Fatalf("problems = %v", got.Problems)
	}
}

func TestFirewallRules_NoProblemsIsEmptyList(t *testing.T) {
	rec := fwServe(fwWorld(t), http.MethodGet, "/api/v1/firewall/rules", "")
	if !strings.Contains(rec.Body.String(), `"problems":[]`) {
		t.Fatalf("body = %s", rec.Body)
	}
}

func TestFirewallGroups_ReturnsGroups(t *testing.T) {
	rec := fwServe(fwWorld(t), http.MethodGet, "/api/v1/firewall/groups", "")
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	var got []map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 {
		t.Fatalf("body = %s (%v)", rec.Body, err)
	}
}

func TestFirewallEffective_RequiresNamespaceAndVM(t *testing.T) {
	rec := fwServe(fwWorld(t), http.MethodGet, "/api/v1/firewall/effective?namespace=a", "")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "MISSING_PARAMS") {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
}

func TestFirewallEffective_ForVM(t *testing.T) {
	rec := fwServe(fwWorld(t), http.MethodGet, "/api/v1/firewall/effective?namespace=a&vm=web1", "")
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Groups []string
		In     []struct{ Policy string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 1 || got.Groups[0] != "web" || len(got.In) != 2 {
		t.Fatalf("effective = %s", rec.Body)
	}
}

func TestFirewallPreview_Policy(t *testing.T) {
	cand := fwObject(t, "FirewallPolicy", fwPolicy("new", "Application", 40, "web"))
	body, _ := json.Marshal(map[string]interface{}{"policy": cand.Object})
	rec := fwServe(fwWorld(t), http.MethodPost, "/api/v1/firewall/preview", string(body))
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Rules   []interface{}
		Objects struct{ Added int }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Rules) != 1 {
		t.Fatalf("preview = %s (%v)", rec.Body, err)
	}
}

// previewVPCWhy previews a PerimeterToo rule on vlan250 and returns the explanation of its VPC layer.
func previewVPCWhy(t *testing.T, c *fakeDynamic) string {
	t.Helper()
	cand := fwPolicy("new", "Application", 40, "web")
	cand.Spec.Rules[0].Enforce = v1alpha1.FWEnforcePerimeter
	body, _ := json.Marshal(map[string]interface{}{"policy": fwObject(t, "FirewallPolicy", cand).Object})
	rec := fwServe(c, http.MethodPost, "/api/v1/firewall/preview", string(body))
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Rules []struct {
			Layers []struct{ Layer, Why string }
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Rules) != 1 {
		t.Fatalf("preview = %s (%v)", rec.Body, err)
	}
	for _, l := range got.Rules[0].Layers {
		if l.Layer == v1alpha1.FWLayerVPCSG {
			return l.Why
		}
	}
	t.Fatalf("no VPC layer in %s", rec.Body)
	return ""
}

func TestFirewallPreview_Layer2NetworkHasNoSecurityGroup(t *testing.T) {
	c := fwWorld(t)
	createTestCUDN(t, context.Background(), c, "vlan250", "Layer2")
	if why := previewVPCWhy(t, c); !strings.Contains(why, "vlan250 is Layer2") || strings.Contains(why, "Security group") {
		t.Errorf("why = %q", why)
	}
}

func TestFirewallPreview_LocalNetKeepsItsSecurityGroup(t *testing.T) {
	c := fwWorld(t)
	createTestCUDN(t, context.Background(), c, "vlan250", "LocalNet")
	if why := previewVPCWhy(t, c); !strings.Contains(why, "Security group") {
		t.Errorf("why = %q", why)
	}
}

func TestFirewallPreview_Group(t *testing.T) {
	g := fwObject(t, "WorkloadGroup", fwGroup("cand", "web"))
	body, _ := json.Marshal(map[string]interface{}{"group": g.Object})
	rec := fwServe(fwWorld(t), http.MethodPost, "/api/v1/firewall/preview", string(body))
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	var got struct{ Members []struct{ VM string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Members) != 1 || got.Members[0].VM != "web1" {
		t.Fatalf("members = %s (%v)", rec.Body, err)
	}
}

func TestFirewallPreview_RejectsBoth(t *testing.T) {
	p := fwObject(t, "FirewallPolicy", fwPolicy("new", "Application", 40, "web"))
	g := fwObject(t, "WorkloadGroup", fwGroup("cand", "web"))
	body, _ := json.Marshal(map[string]interface{}{"policy": p.Object, "group": g.Object})
	rec := fwServe(fwWorld(t), http.MethodPost, "/api/v1/firewall/preview", string(body))
	if rec.Code != 400 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
}

func TestFirewallPreview_RejectsNeitherAndBadJSON(t *testing.T) {
	for _, body := range []string{`{}`, `not json`} {
		if rec := fwServe(fwWorld(t), http.MethodPost, "/api/v1/firewall/preview", body); rec.Code != 400 {
			t.Errorf("body %q: code %d", body, rec.Code)
		}
	}
}

func TestFirewallPreview_RejectsHugeBody(t *testing.T) {
	body := `{"policy":{"pad":"` + strings.Repeat("x", 2<<20) + `"}}`
	if rec := fwServe(fwWorld(t), http.MethodPost, "/api/v1/firewall/preview", body); rec.Code != 400 {
		t.Fatalf("code %d", rec.Code)
	}
}

func TestFirewall_MethodNotAllowed(t *testing.T) {
	for _, path := range []string{"rules", "groups", "effective", "preview"} {
		rec := fwServe(fwWorld(t), http.MethodPut, "/api/v1/firewall/"+path, "")
		if rec.Code != 405 {
			t.Errorf("PUT %s: code %d, want 405", path, rec.Code)
		}
	}
	// preview is POST only; the reads are GET only.
	if rec := fwServe(fwWorld(t), http.MethodGet, "/api/v1/firewall/preview", ""); rec.Code != 405 {
		t.Errorf("GET preview: code %d", rec.Code)
	}
	if rec := fwServe(fwWorld(t), http.MethodPost, "/api/v1/firewall/rules", "{}"); rec.Code != 405 {
		t.Errorf("POST rules: code %d", rec.Code)
	}
}

func TestFirewall_NoDynamicClient(t *testing.T) {
	h := NewFirewallHandler(nil, "cl1")
	for name, fn := range map[string]http.HandlerFunc{
		"rules": h.HandleRules, "groups": h.HandleGroups, "effective": h.HandleEffective, "preview": h.HandlePreview,
	} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), "CLIENT_NOT_CONFIGURED") {
			t.Errorf("%s: code %d: %s", name, rec.Code, rec.Body)
		}
	}
}

// The router pod applies a gateway's rules lowest priority first (spec order
// for a tie), so the rows come in that order.
func TestGatewayRuleRows_EnabledAndPriorityOrder(t *testing.T) {
	gw := v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "gw1"}}
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{
		Enabled: false,
		Rules: []v1alpha1.FirewallRule{
			{Name: "second-by-priority", Action: "deny", Direction: "ingress", Protocol: "any", Priority: 200},
			{Name: "first-by-priority", Action: "allow", Direction: "ingress", Protocol: "tcp", Priority: 10},
		},
	}
	rows := gatewayRuleRows([]v1alpha1.VPCNetworkGateway{gw})
	if len(rows) != 2 || rows[0].Name != "first-by-priority" || rows[1].Name != "second-by-priority" {
		t.Fatalf("rows = %+v, want priority order", rows)
	}
	if rows[0].Enabled || rows[1].Enabled {
		t.Fatalf("enabled = %v/%v, want false", rows[0].Enabled, rows[1].Enabled)
	}
	if rows[0].Priority != 10 || rows[1].Priority != 200 {
		t.Fatalf("priority = %d/%d", rows[0].Priority, rows[1].Priority)
	}
	b, _ := json.Marshal(rows[1])
	if !strings.Contains(string(b), `"enabled":false`) || !strings.Contains(string(b), `"priority":200`) {
		t.Fatalf("json = %s", b)
	}
}

func TestGatewayRuleRows_CarryTheGatewayPhase(t *testing.T) {
	gw := v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "gw1"}}
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{{Name: "r", Action: "allow", Direction: "ingress", Protocol: "any"}}}
	gw.Status.Phase = "Provisioning"
	rows := gatewayRuleRows([]v1alpha1.VPCNetworkGateway{gw})
	if len(rows) != 1 || rows[0].Phase != "Provisioning" {
		t.Fatalf("rows = %+v, want phase Provisioning", rows)
	}
	gw.Status.Phase = ""
	b, _ := json.Marshal(gatewayRuleRows([]v1alpha1.VPCNetworkGateway{gw})[0])
	if !strings.Contains(string(b), `"phase":""`) {
		t.Fatalf("json = %s, want the phase always present", b)
	}
}

// fwNamespace makes a Namespace; udn adds the primary-UDN label.
func fwNamespace(t *testing.T, c *fakeDynamic, name string, udn bool) {
	t.Helper()
	u := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "Namespace"}}
	u.SetName(name)
	if udn {
		u.SetLabels(map[string]string{"k8s.ovn.org/primary-user-defined-network": ""})
	}
	fwCreate(t, c, firewallNamespaceGVR, u)
}

// fwPlainVM makes namespace ns (pod network), a plain KubeVirt VM on the pod
// network, its running launcher pod and the VMI that vouches for the pod.
func fwPlainVM(t *testing.T, c *fakeDynamic, ns, name, tier, ip string) {
	t.Helper()
	fwNamespace(t, c, ns, false)
	fwPodVM(t, c, ns, name, tier, ip)
}

// fwPodVM makes a VM like fwPlainVM, with a given pod-networks annotation,
// kubelet podIP and VMI-reported interface addresses, and no namespace.
func fwPodVM(t *testing.T, c *fakeDynamic, ns, name, tier, podIP string) {
	t.Helper()
	vm := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine",
		"metadata": map[string]interface{}{"namespace": ns, "name": name, "uid": "uid-vm-" + name, "labels": map[string]interface{}{"tier": tier}},
		"spec": map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{
			"networks": []interface{}{map[string]interface{}{"name": "default", "pod": map[string]interface{}{}}},
		}}},
	}}
	vmi := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachineInstance",
		"metadata": map[string]interface{}{"namespace": ns, "name": name},
		"spec": map[string]interface{}{
			"networks": []interface{}{map[string]interface{}{"name": "default", "pod": map[string]interface{}{}}},
		},
		"status": map[string]interface{}{"activePods": map[string]interface{}{"uid-1": "node1"}},
	}}
	pod := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]interface{}{
			"namespace": ns, "name": "virt-launcher-" + name, "uid": "uid-1",
			"labels": map[string]interface{}{"kubevirt.io": "virt-launcher", "vm.kubevirt.io/name": name},
		},
		"status": map[string]interface{}{"phase": "Running", "podIPs": []interface{}{map[string]interface{}{"ip": podIP}}},
	}}
	fwCreate(t, c, kubevirtVMGVR, vm)
	fwCreate(t, c, kubevirtVMIGVR, vmi)
	fwCreate(t, c, firewallPodGVR, pod)
}

func TestFirewallEffective_PlainVMOnPodNetwork(t *testing.T) {
	c := newFakeDynamicClient()
	fwCreate(t, c, firewallPolicyGVR, fwObject(t, "FirewallPolicy", fwPolicy("p", "Application", 20, "web")))
	fwCreate(t, c, workloadGroupGVR, fwObject(t, "WorkloadGroup", fwGroup("web", "web")))
	fwPlainVM(t, c, "ns", "web", "web", "10.128.0.9")

	rec := fwServe(c, http.MethodGet, "/api/v1/firewall/effective?namespace=ns&vm=web", "")
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Groups []string
		In     []struct{ Policy string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 1 || got.Groups[0] != "web" || len(got.In) != 1 || got.In[0].Policy != "p" {
		t.Fatalf("effective = %s", rec.Body)
	}

	rec = fwServe(c, http.MethodPost, "/api/v1/firewall/preview", `{"group":`+mustJSON(t, fwObject(t, "WorkloadGroup", fwGroup("web", "web")).Object)+`}`)
	var prev struct {
		Members []struct {
			VM, Network string
			Primary     bool
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if len(prev.Members) != 1 || prev.Members[0].Network != "default" || !prev.Members[0].Primary {
		t.Fatalf("members = %s", rec.Body)
	}
}

// previewMembers asks the preview endpoint who is in group web.
func previewMembers(t *testing.T, c *fakeDynamic) []v1alpha1.GroupMember {
	t.Helper()
	rec := fwServe(c, http.MethodPost, "/api/v1/firewall/preview", `{"group":`+mustJSON(t, fwObject(t, "WorkloadGroup", fwGroup("web", "web")).Object)+`}`)
	var prev struct{ Members []v1alpha1.GroupMember }
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return prev.Members
}

func TestFirewallPreview_PrimaryUDNMember(t *testing.T) {
	c := newFakeDynamicClient()
	fwNamespace(t, c, "ns", true)
	udn := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1", "kind": "UserDefinedNetwork",
		"metadata": map[string]interface{}{"namespace": "ns", "name": "blue"},
		"spec": map[string]interface{}{"topology": "Layer2", "layer2": map[string]interface{}{
			"role": "Primary", "subnets": []interface{}{"10.100.0.0/16"},
		}},
	}}
	fwCreate(t, c, udnGVR, udn)
	fwPodVM(t, c, "ns", "web", "web", "10.128.0.9")
	// The address on a primary UDN comes only from the IPAMClaim the VM owns.
	fwCreate(t, c, ipamClaimGVR, &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.cni.cncf.io/v1alpha1", "kind": "IPAMClaim",
		"metadata": map[string]interface{}{"namespace": "ns", "name": "web.blue", "ownerReferences": []interface{}{map[string]interface{}{
			"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine", "name": "web", "uid": "uid-vm-web",
		}}},
		"status": map[string]interface{}{"ips": []interface{}{"10.100.0.5/16"}},
	}})

	m := previewMembers(t, c)
	if len(m) != 1 || m[0].Network != "ns/blue" || m[0].IP != "10.100.0.5" || !m[0].Primary {
		t.Fatalf("members = %+v", m)
	}
}

func TestFirewallPreview_UnknownNamespaceIsPending(t *testing.T) {
	c := newFakeDynamicClient()
	fwPodVM(t, c, "ns", "web", "web", "10.128.0.9")
	m := previewMembers(t, c)
	if len(m) != 1 || m[0].Network != "" || !m[0].Pending {
		t.Fatalf("members = %+v", m)
	}
}

func TestFirewallLoad_NoKubeVirtIsEmpty(t *testing.T) {
	// The fake cluster serves no pods or KubeVirt kinds here; a missing
	// resource must not fail the load.
	c := fwWorld(t)
	rec := fwServe(c, http.MethodGet, "/api/v1/firewall/rules", "")
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
}

func mustJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFirewallRules_RowsNameTheObjectKinds(t *testing.T) {
	c := newFakeDynamicClient()
	pol := fwPolicy("p", "Application", 20, "web")
	// A deny of everything restricts the port, so an object is written.
	pol.Spec.Rules[0].Action = "deny"
	pol.Status.Rules = []v1alpha1.FWRuleStatus{{Name: "r", Layers: []v1alpha1.FWLayerStatus{{Layer: "OVN", State: "Enforced"}}}}
	fwCreate(t, c, firewallPolicyGVR, fwObject(t, "FirewallPolicy", pol))
	fwCreate(t, c, workloadGroupGVR, fwObject(t, "WorkloadGroup", fwGroup("web", "web")))
	fwPlainVM(t, c, "ns", "web", "web", "10.128.0.9")

	rec := fwServe(c, http.MethodGet, "/api/v1/firewall/rules", "")
	var got struct {
		Rows []struct {
			ObjectKinds map[string]string `json:"objectKinds"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 1 || len(got.Rows[0].ObjectKinds) == 0 {
		t.Fatalf("rows = %s", rec.Body)
	}
	for name, kind := range got.Rows[0].ObjectKinds {
		if kind != "NetworkPolicy" {
			t.Fatalf("%s is %s, want NetworkPolicy", name, kind)
		}
	}
}
