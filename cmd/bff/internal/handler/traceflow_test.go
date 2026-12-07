package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestVPCSnapshot_ReadsACLsAndRoutes(t *testing.T) {
	m := snapshotMock(0)
	m.ListNetworkACLsFn = func(context.Context, string) ([]vpc.NetworkACL, error) {
		return []vpc.NetworkACL{{ID: "acl-1", Name: "a"}}, nil
	}
	m.ListNetworkACLRulesFn = func(_ context.Context, id string) ([]vpc.NetworkACLRule, error) {
		return []vpc.NetworkACLRule{{Name: "r1"}, {Name: "r2"}}, nil
	}
	m.ListRoutingTablesFn = func(context.Context, string) ([]vpc.RoutingTable, error) {
		return []vpc.RoutingTable{{ID: "rt-1", Name: "main"}}, nil
	}
	m.ListRoutesFn = func(_ context.Context, _, table string) ([]vpc.Route, error) {
		return []vpc.Route{{Name: "x", Destination: "10.0.0.0/8"}}, nil
	}
	snap, err := NewVPCSnapshotCache(m, testVPC).fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.ACLs["acl-1"].Rules) != 2 || snap.RoutingTables["rt-1"].Name != "main" || len(snap.Routes["rt-1"]) != 1 {
		t.Fatalf("acls %+v tables %+v routes %+v", snap.ACLs, snap.RoutingTables, snap.Routes)
	}
}

// The Topology page must not fail because the trace's extra reads did.
func TestVPCSnapshot_ACLAndRouteErrorsDoNotFailTheSnapshot(t *testing.T) {
	m := snapshotMock(0)
	m.ListNetworkACLsFn = func(context.Context, string) ([]vpc.NetworkACL, error) { return nil, errors.New("boom") }
	m.ListRoutingTablesFn = func(context.Context, string) ([]vpc.RoutingTable, error) { return nil, errors.New("boom") }
	snap, err := NewVPCSnapshotCache(m, testVPC).fetch(context.Background())
	if err != nil || len(snap.Subnets) == 0 {
		t.Fatalf("snapshot %v err %v", snap, err)
	}
	if snap.ACLs != nil || snap.RoutingTables != nil {
		t.Fatalf("failed reads left data: %+v %+v", snap.ACLs, snap.RoutingTables)
	}
}

func TestParseTraceQuery_BadInputs(t *testing.T) {
	for name, q := range map[string]string{
		"no source":      "dst=1.1.1.1&proto=tcp&port=443",
		"no target":      "src=a/b&proto=tcp&port=443",
		"bad protocol":   "src=a/b&dst=1.1.1.1&proto=sctp&port=443",
		"port too big":   "src=a/b&dst=1.1.1.1&proto=tcp&port=70000",
		"no port on tcp": "src=a/b&dst=1.1.1.1&proto=tcp",
		"a range":        "src=a/b&dst=10.0.0.0/24&proto=tcp&port=443",
		"not an address": "src=a/b&dst=nonsense&proto=tcp&port=443",
		"bad srcPort":    "src=a/b&dst=1.1.1.1&proto=tcp&port=443&srcPort=x",
	} {
		v, _ := url.ParseQuery(q)
		if _, err := parseTraceQuery(v); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	v, _ := url.ParseQuery("src=vms/b-vm/nic1&dst=1.1.1.1&proto=icmp")
	q, err := parseTraceQuery(v)
	if err != nil || q.src.vm == nil || q.src.vm.Interface != "nic1" || q.dst.addr != "1.1.1.1" || q.packet.Proto != "icmp" {
		t.Fatalf("query %+v err %v", q, err)
	}
}

func newTraceHandler(t *testing.T) *TraceflowHandler {
	return NewTraceflowHandler(mapFixture(t), NewVPCSnapshotCache(mapMock(), testVPC))
}

func getTrace(h *TraceflowHandler, method, query string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.Get(rec, httptest.NewRequest(method, "/api/v1/traceflow?"+query, nil))
	return rec
}

func TestTraceflow_IsGET(t *testing.T) {
	if rec := getTrace(newTraceHandler(t), http.MethodPost, "src=vms/b-vm&dst=1.1.1.1&proto=tcp&port=443"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestTraceflow_BadInputIs400(t *testing.T) {
	rec := getTrace(newTraceHandler(t), http.MethodGet, "src=vms/b-vm&dst=1.1.1.1&proto=tcp")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestTraceflow_UnknownVMIs404(t *testing.T) {
	if rec := getTrace(newTraceHandler(t), http.MethodGet, "src=vms/nope&dst=1.1.1.1&proto=tcp&port=443"); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestTraceflow_ReturnsResult(t *testing.T) {
	h := newTraceHandler(t)
	rec := getTrace(h, http.MethodGet, "src=vms/b-vm&dst=1.1.1.1&proto=tcp&port=443")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var r traceflow.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	snap, _ := h.vpc.Get(context.Background(), false)
	if len(r.Hops) == 0 || r.Hops[len(r.Hops)-1].Kind != "guest" || r.VPCDataAt.IsZero() || !r.VPCDataAt.Equal(snap.FetchedAt) {
		t.Fatalf("result %+v", r)
	}
	for _, hp := range r.Hops {
		if hp.Evidence != "simulated" {
			t.Fatalf("hop %+v", hp)
		}
	}
}

// IBM's managed clusters carry an admin policy that allows egress TCP 2040 to
// anywhere. It can only matter for that packet.
func TestAdminRuleCouldMatch(t *testing.T) {
	kas := map[string]interface{}{
		"egress": []interface{}{map[string]interface{}{
			"action": "Allow", "name": "kas",
			"ports": []interface{}{map[string]interface{}{"portNumber": map[string]interface{}{"port": int64(2040), "protocol": "TCP"}}},
			"to":    []interface{}{map[string]interface{}{"networks": []interface{}{"0.0.0.0/0"}}},
		}},
	}
	for _, c := range []struct {
		dir, peer string
		p         traceflow.Packet
		want      bool
	}{
		{"out", "1.1.1.1", traceflow.Packet{Proto: "tcp", DstPort: 443}, false},
		{"out", "1.1.1.1", traceflow.Packet{Proto: "tcp", DstPort: 2040}, true},
		{"out", "1.1.1.1", traceflow.Packet{Proto: "icmp"}, false},
		{"in", "1.1.1.1", traceflow.Packet{Proto: "tcp", DstPort: 2040}, false},
	} {
		if got := adminRulesCouldMatch(kas, c.dir, c.peer, c.p); got != c.want {
			t.Errorf("%s %s %+v: got %v", c.dir, c.peer, c.p, got)
		}
	}
	narrow := map[string]interface{}{"ingress": []interface{}{map[string]interface{}{
		"action": "Deny", "from": []interface{}{map[string]interface{}{"networks": []interface{}{"10.0.0.0/8"}}},
	}}}
	if adminRulesCouldMatch(narrow, "in", "1.1.1.1", traceflow.Packet{Proto: "tcp", DstPort: 22}) {
		t.Error("a rule for 10.0.0.0/8 matched 1.1.1.1")
	}
	if !adminRulesCouldMatch(narrow, "in", "10.1.2.3", traceflow.Packet{Proto: "tcp", DstPort: 22}) {
		t.Error("a rule for 10.0.0.0/8 did not match 10.1.2.3")
	}
	selectorPeer := map[string]interface{}{"ingress": []interface{}{map[string]interface{}{
		"action": "Deny", "from": []interface{}{map[string]interface{}{"namespaces": map[string]interface{}{}}},
	}}}
	if !adminRulesCouldMatch(selectorPeer, "in", "10.1.2.3", traceflow.Packet{Proto: "udp", DstPort: 53}) {
		t.Error("a selector peer must count as could match")
	}
}

func launcher(ns, vm string, labels map[string]string) corev1.Pod {
	l := map[string]string{"kubevirt.io": "virt-launcher", "vm.kubevirt.io/name": vm}
	for k, v := range labels {
		l[k] = v
	}
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "virt-launcher-" + vm + "-abcde", Labels: l}}
}

func oneVM() *ClusterSnapshot {
	return &ClusterSnapshot{
		VMs:      []VMInfo{{Namespace: "app", Name: "web", Interfaces: []VMInterface{{Name: "nic1", NetworkKey: "cudn/l2", NADRef: "app/l2", IP: "10.254.51.10"}}}},
		Networks: map[string]NetworkInfo{"cudn/l2": {Key: "cudn/l2", Name: "l2", Topology: "Layer2"}},
	}
}

// Policies select the launcher pod, so its labels are the ones that count.
func TestKnownEnds_UsesLauncherPodLabels(t *testing.T) {
	pods := []corev1.Pod{launcher("app", "web", map[string]string{"app": "web"})}
	ends := knownEnds(oneVM(), &VPCSnapshot{}, nil, pods, nil)
	if len(ends) != 1 || ends[0].Labels["app"] != "web" || ends[0].Labels["vm.kubevirt.io/name"] != "web" || ends[0].NetworkKey != "cudn/l2" {
		t.Fatalf("ends %+v", ends)
	}
}

func TestKnownEnds_NoPodMeansUnknownLabels(t *testing.T) {
	ends := knownEnds(oneVM(), &VPCSnapshot{}, nil, nil, nil)
	if len(ends) != 1 || ends[0].Labels != nil {
		t.Fatalf("ends %+v", ends)
	}
}

// The trace needs the worker: two VMs on one worker bypass the VPC.
func TestKnownEnds_CarriesWorker(t *testing.T) {
	c := oneVM()
	c.VMs[0].Node = "w1"
	if ends := knownEnds(c, &VPCSnapshot{}, nil, nil, nil); len(ends) != 1 || ends[0].Node != "w1" {
		t.Fatalf("ends %+v", ends)
	}
}

func TestTraceflow_InputsCarryTheSiteVPNs(t *testing.T) {
	dyn := mapFixture(t)
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "VPCSiteVPN",
		"metadata": map[string]interface{}{"name": "hq", "namespace": "vms"},
		"spec": map[string]interface{}{
			"provider": "gateway", "mode": "route", "gatewayRef": "gw",
			"connections": []interface{}{map[string]interface{}{"name": "c1", "peerAddress": "203.0.113.9", "peerNetworks": []interface{}{"192.168.50.0/24"}}},
		},
	}}
	if _, err := dyn.Resource(vpcSiteVPNGVR).Namespace("vms").Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h := NewTraceflowHandler(dyn, NewVPCSnapshotCache(mapMock(), testVPC))
	q, err := parseTraceQuery(url.Values{"src": {"vms/b-vm"}, "dst": {"1.1.1.1"}, "proto": {"tcp"}, "port": {"443"}})
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := h.vpc.Get(context.Background(), false)
	in, _, err := h.inputs(context.Background(), q, snap)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.SiteVPNs) != 1 || in.SiteVPNs[0].Name != "hq" || in.SiteVPNs[0].Spec.GatewayRef != "gw" {
		t.Fatalf("site VPNs %+v", in.SiteVPNs)
	}
}

// A site VPN list that fails must not fail the trace: hops that need it say so.
func TestTraceflow_UnreadableSiteVPNsDegrade(t *testing.T) {
	dyn := mapFixture(t)
	dyn.PrependReactor("list", "vpcsitevpns", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	h := NewTraceflowHandler(dyn, NewVPCSnapshotCache(mapMock(), testVPC))
	q, _ := parseTraceQuery(url.Values{"src": {"vms/b-vm"}, "dst": {"1.1.1.1"}, "proto": {"tcp"}, "port": {"443"}})
	snap, _ := h.vpc.Get(context.Background(), false)
	in, status, err := h.inputs(context.Background(), q, snap)
	if err != nil || status != 0 || !in.SiteVPNsUnreadable {
		t.Fatalf("status %d err %v unreadable %v", status, err, in.SiteVPNsUnreadable)
	}
}

// Evaluate is the trace without the HTTP: the scheduled-trace runner calls it
// with its own service account's clients.
func TestTraceflow_EvaluateGivesTheSameResultAsTheEndpoint(t *testing.T) {
	h := newTraceHandler(t)
	v, _ := url.ParseQuery("src=vms/b-vm&dst=1.1.1.1&proto=tcp&port=443")
	r, err := h.Evaluate(context.Background(), v)
	if err != nil || len(r.Hops) == 0 || r.Hops[len(r.Hops)-1].Kind != "guest" {
		t.Fatalf("result %+v err %v", r, err)
	}
	bad, _ := url.ParseQuery("src=vms/b-vm&dst=1.1.1.1&proto=tcp")
	if _, err := h.Evaluate(context.Background(), bad); !errors.Is(err, errBadTrace) {
		t.Fatalf("a bad query should give errBadTrace, got %v", err)
	}
	gone, _ := url.ParseQuery("src=vms/nope&dst=1.1.1.1&proto=tcp&port=443")
	if _, err := h.Evaluate(context.Background(), gone); err == nil {
		t.Fatal("an unknown VM should be an error")
	}
}
