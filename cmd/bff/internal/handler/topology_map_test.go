package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func mapFixture(t *testing.T) *fakeDynamic {
	t.Helper()
	c := newFakeDynamicClient()
	ctx := context.Background()
	for _, n := range []struct {
		name  string
		annot map[string]interface{}
	}{
		{"zeta", map[string]interface{}{annotations.SubnetID: "sn-1", annotations.CIDR: "10.0.0.0/24"}},
		{"alpha", map[string]interface{}{}},
	} {
		obj := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "k8s.ovn.org/v1", "kind": "ClusterUserDefinedNetwork",
			"metadata": map[string]interface{}{"name": n.name, "annotations": n.annot},
			"spec":     map[string]interface{}{"network": map[string]interface{}{"topology": "Localnet"}},
		}}
		if _, err := c.Resource(cudnGVR).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		snapCreate(t, c, snapNAD("vms", n.name, "ClusterUserDefinedNetwork", n.name), "nad")
	}
	snapCreate(t, c, snapVM("vms", "b-vm", vmWithNet("zeta")), "vm")
	snapCreate(t, c, snapVMI("vms", "b-vm"), "vmi")
	snapCreate(t, c, snapVM("vms", "a-vm", vmWithNet("alpha")), "vm")
	snapCreate(t, c, snapVMI("vms", "a-vm"), "vmi")
	return c
}

func mapMock() *vpc.MockClient {
	m := snapshotMock(0)
	m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{{ID: "sn-2", Name: "b", CIDR: "10.0.1.0/24"}, {ID: "sn-1", Name: "a", CIDR: "10.0.0.0/24", PublicGatewayName: "pgw", NetworkACLName: "acl-a"}}, nil
	}
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "f1", Address: "1.2.3.4"}}, nil
	}
	return m
}

func newMapHandler(dyn *fakeDynamic, m *vpc.MockClient) *TopologyMapHandler {
	return NewTopologyMapHandler(dyn, NewVPCSnapshotCache(m, testVPC), "rovs")
}

func TestTopologyMap_PassesClusterModeToTheEngine(t *testing.T) {
	for _, mode := range []string{"rovs", "unmanaged"} {
		h := NewTopologyMapHandler(mapFixture(t), NewVPCSnapshotCache(mapMock(), testVPC), mode)
		cl, _, _, err := h.snapshots(httptest.NewRequest(http.MethodGet, "/api/v1/topology/map", nil))
		if err != nil {
			t.Fatal(err)
		}
		if cl.Mode != mode {
			t.Errorf("cluster snapshot mode = %q, want %q", cl.Mode, mode)
		}
	}
}

func getMap(t *testing.T, h *TopologyMapHandler, query string) (*httptest.ResponseRecorder, model.TopologyMap) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.GetMap(rec, httptest.NewRequest(http.MethodGet, "/api/v1/topology/map"+query, nil))
	var out model.TopologyMap
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec, out
}

func TestTopologyMap_ReturnsEveryVMWithState(t *testing.T) {
	rec, out := getMap(t, newMapHandler(mapFixture(t), mapMock()), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if len(out.VMs) != 2 || out.VMs[0].Name != "a-vm" || out.VMs[1].Name != "b-vm" {
		t.Fatalf("VMs not complete and sorted: %+v", out.VMs)
	}
	for _, vm := range out.VMs {
		if vm.State == "" || !vm.Running || len(vm.Interfaces) != 1 || vm.Interfaces[0].IP != "10.0.0.5" {
			t.Errorf("VM %s incomplete: %+v", vm.Name, vm)
		}
	}
	if out.VMs[0].State == model.HopBroken {
		t.Errorf("VM on a not-managed network must not be broken: %+v", out.VMs[0])
	}
	if len(out.Networks) != 2 || out.Networks[0].Key != "cudn/alpha" || out.Networks[1].Key != "cudn/zeta" {
		t.Fatalf("networks not sorted: %+v", out.Networks)
	}
	if out.Networks[0].State != model.HopNone {
		t.Errorf("not-managed network state = %q, want none", out.Networks[0].State)
	}
	if out.Networks[1].State != model.HopOK || out.Networks[1].CIDR != "10.0.0.0/24" {
		t.Errorf("managed network: %+v", out.Networks[1])
	}
	if len(out.Subnets) != 2 || out.Subnets[0].ID != "sn-1" || out.Subnets[0].PublicGatewayName != "pgw" || out.Subnets[0].NetworkACLName != "acl-a" {
		t.Errorf("subnets: %+v", out.Subnets)
	}
	if len(out.Internet.FloatingIPs) != 1 || out.Internet.FloatingIPs[0] != "1.2.3.4" {
		t.Errorf("internet: %+v", out.Internet)
	}
	if out.VPCError != "" {
		t.Errorf("unexpected vpcError %q", out.VPCError)
	}
}

func TestTopologyMap_VPCErrorStillReturnsClusterData(t *testing.T) {
	m := mapMock()
	m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		return nil, errors.New("vpc down https://secret.example/req-123")
	}
	rec, out := getMap(t, newMapHandler(mapFixture(t), m), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if out.VPCError != "VPC data unavailable" || len(out.VMs) != 2 || len(out.Networks) != 2 {
		t.Errorf("want cluster data and vpcError: %+v", out)
	}
	if len(out.Subnets) != 0 {
		t.Errorf("subnets should be empty: %+v", out.Subnets)
	}
}

func TestTopologyMap_VPCErrorTextIsNotSentToTheClient(t *testing.T) {
	m := mapMock()
	m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		return nil, errors.New("GET https://secret.example/req-123 failed")
	}
	h := newMapHandler(mapFixture(t), m)
	rec, out := getMap(t, h, "")
	if out.VPCError != "VPC data unavailable" || strings.Contains(rec.Body.String(), "secret.example") {
		t.Errorf("map leaked or mislabelled the VPC error: %s", rec.Body.String())
	}
	rec = getVMPath(h, "?namespace=vms&name=b-vm")
	if !strings.Contains(rec.Body.String(), `"vpcError":"VPC data unavailable"`) || strings.Contains(rec.Body.String(), "secret.example") {
		t.Errorf("path leaked or mislabelled the VPC error: %s", rec.Body.String())
	}
}

func TestTopologyMap_ScopesFloatingIPsToTheClusterVPC(t *testing.T) {
	m := mapMock()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "a", Address: "1.1.1.1", Target: "vni-1"}, {ID: "b", Address: "9.9.9.9", Target: "vni-other"}}, nil
	}
	_, out := getMap(t, newMapHandler(mapFixture(t), m), "")
	if len(out.Internet.FloatingIPs) != 1 || out.Internet.FloatingIPs[0] != "1.1.1.1" {
		t.Errorf("floating IPs = %v, want only 1.1.1.1", out.Internet.FloatingIPs)
	}
}

func TestTopologyMap_ClusterErrorIs500WithoutDetail(t *testing.T) {
	dyn := mapFixture(t)
	dyn.PrependReactor("list", "clusteruserdefinednetworks", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("secret internal detail")
	})
	rec, _ := getMap(t, newMapHandler(dyn, mapMock()), "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret internal detail") {
		t.Errorf("error detail leaked: %s", rec.Body.String())
	}
}

func TestTopologyMap_RefreshBypassesCache(t *testing.T) {
	m := mapMock()
	h := newMapHandler(mapFixture(t), m)
	clock := newFakeClock()
	h.cache.now = clock.Now
	getMap(t, h, "")
	getMap(t, h, "")
	if got := m.CallCount("ListSubnets"); got != 1 {
		t.Fatalf("cached calls: ListSubnets %d, want 1", got)
	}
	clock.Advance(6 * time.Second)
	getMap(t, h, "?refresh=true")
	if got := m.CallCount("ListSubnets"); got != 2 {
		t.Errorf("refresh=true: ListSubnets %d, want 2", got)
	}
	getMap(t, h, "?refresh=yes")
	if got := m.CallCount("ListSubnets"); got != 2 {
		t.Errorf("refresh=yes must use the cache: ListSubnets %d, want 2", got)
	}
}

func getVMPath(h *TopologyMapHandler, query string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.GetVMPath(rec, httptest.NewRequest(http.MethodGet, "/api/v1/topology/vm-path"+query, nil))
	return rec
}

func TestVMPath_ReturnsPathForVM(t *testing.T) {
	rec := getVMPath(newMapHandler(mapFixture(t), mapMock()), "?namespace=vms&name=b-vm")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var p model.VMPath
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Name != "b-vm" || len(p.Interfaces) != 1 {
		t.Errorf("path: %+v", p)
	}
}

func TestVMPath_NotFoundIs404(t *testing.T) {
	rec := getVMPath(newMapHandler(mapFixture(t), mapMock()), "?namespace=vms&name=nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "VM not found") {
		t.Errorf("body: %s", rec.Body.String())
	}
}

func TestVMPath_MissingParamsIs400(t *testing.T) {
	h := newMapHandler(mapFixture(t), mapMock())
	for _, q := range []string{"", "?namespace=vms", "?name=b-vm"} {
		if rec := getVMPath(h, q); rec.Code != http.StatusBadRequest {
			t.Errorf("query %q: status %d, want 400", q, rec.Code)
		}
	}
}

func TestVMPath_RefreshBypassesCache(t *testing.T) {
	m := mapMock()
	h := newMapHandler(mapFixture(t), m)
	clock := newFakeClock()
	h.cache.now = clock.Now
	getVMPath(h, "?namespace=vms&name=b-vm")
	clock.Advance(6 * time.Second)
	getVMPath(h, "?namespace=vms&name=b-vm&refresh=true")
	if got := m.CallCount("ListSubnets"); got != 2 {
		t.Errorf("ListSubnets %d, want 2", got)
	}
}

func TestTopology_StaleSnapshotCarriesItsFetchTime(t *testing.T) {
	m := mapMock()
	fail := false
	ok := m.ListSubnetsFn
	m.ListSubnetsFn = func(ctx context.Context, id string) ([]vpc.Subnet, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return ok(ctx, id)
	}
	h := newMapHandler(mapFixture(t), m)
	clock := newFakeClock()
	h.cache.now = clock.Now
	want := clock.Now().UTC().Format(time.RFC3339)

	rec, out := getMap(t, h, "")
	if rec.Code != http.StatusOK || out.VPCFetchedAt != want {
		t.Fatalf("fresh map: status %d, vpcFetchedAt %q, want %q", rec.Code, out.VPCFetchedAt, want)
	}

	fail = true
	clock.Advance(2 * time.Minute)
	rec, out = getMap(t, h, "")
	if rec.Code != http.StatusOK || out.VPCFetchedAt != want || out.VPCError != "" {
		t.Errorf("stale map: status %d, vpcFetchedAt %q (want %q), vpcError %q", rec.Code, out.VPCFetchedAt, want, out.VPCError)
	}

	rec = getVMPath(h, "?namespace=vms&name=b-vm")
	var p model.VMPath
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || p.VPCFetchedAt != want || p.VPCError != "" {
		t.Errorf("stale path: status %d, vpcFetchedAt %q (want %q), vpcError %q", rec.Code, p.VPCFetchedAt, want, p.VPCError)
	}
}

func TestTopologyMap_VPCDataLoadingIsPendingNotAnError(t *testing.T) {
	m := mapMock()
	release := make(chan struct{})
	defer close(release)
	blockSubnets(m, make(chan struct{}, 10), release)
	h := newMapHandler(mapFixture(t), m)
	h.cache.pendingWait = 10 * time.Millisecond

	rec, out := getMap(t, h, "")
	if rec.Code != http.StatusOK || !out.VPCPending || out.VPCError != "" || len(out.VMs) != 2 {
		t.Fatalf("map while VPC data loads: status %d, %+v", rec.Code, out)
	}
	if !strings.Contains(rec.Body.String(), `"vpcPending":true`) {
		t.Errorf("map body lacks vpcPending: %s", rec.Body.String())
	}
	for _, vm := range out.VMs {
		if vm.State == "broken" {
			t.Errorf("VM %s is broken while VPC data loads", vm.Name)
		}
	}

	rec = getVMPath(h, "?namespace=vms&name=b-vm")
	var p model.VMPath
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !p.VPCPending || p.VPCError != "" {
		t.Errorf("path while VPC data loads: status %d, %+v", rec.Code, p)
	}

	// Once data is there, the field is gone.
	_, ready := getMap(t, newMapHandler(mapFixture(t), mapMock()), "")
	if ready.VPCPending {
		t.Error("vpcPending set with VPC data present")
	}
}

func TestGetMap_VMHasLines(t *testing.T) {
	rec, _ := getMap(t, newMapHandler(mapFixture(t), mapMock()), "")
	var body struct {
		VMs []struct {
			Name string                 `json:"name"`
			Out  map[string]interface{} `json:"out"`
			In   map[string]interface{} `json:"in"`
		} `json:"vms"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.VMs) != 2 {
		t.Fatalf("vms = %+v", body.VMs)
	}
	for _, vm := range body.VMs {
		for _, l := range []map[string]interface{}{vm.Out, vm.In} {
			if s, _ := l["state"].(string); s == "" {
				t.Errorf("%s: line state missing: %v", vm.Name, l)
			}
			if s, _ := l["text"].(string); s == "" {
				t.Errorf("%s: line text missing: %v", vm.Name, l)
			}
		}
	}
	// a-vm is on a network this tool does not manage.
	if got := body.VMs[0].Out["text"]; got != "not checked: this network is not managed by this tool" {
		t.Errorf("a-vm out text = %v", got)
	}
}

func TestGetMap_NetworkFacts(t *testing.T) {
	c := newFakeDynamicClient()
	ctx := context.Background()
	for _, obj := range []map[string]interface{}{
		{"metadata": map[string]interface{}{"name": "vsrx"}, "spec": map[string]interface{}{"network": map[string]interface{}{
			"topology": "Localnet", "localnet": map[string]interface{}{"vlan": map[string]interface{}{"mode": "Access", "access": map[string]interface{}{"id": int64(190)}}},
		}}},
		{"metadata": map[string]interface{}{"name": "l2"}, "spec": map[string]interface{}{"network": map[string]interface{}{"topology": "Layer2"}}},
	} {
		obj["apiVersion"], obj["kind"] = "k8s.ovn.org/v1", "ClusterUserDefinedNetwork"
		if _, err := c.Resource(cudnGVR).Create(ctx, &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	snapCreate(t, c, snapNAD("vms", "vsrx", "ClusterUserDefinedNetwork", "vsrx"), "nad")
	snapCreate(t, c, snapVM("vms", "fw", vmWithNet("vsrx")), "vm")
	vmi := snapVMI("vms", "fw")
	ifs, _, _ := unstructured.NestedSlice(vmi.Object, "status", "interfaces")
	ifs[0].(map[string]interface{})["mac"] = "FA:16:3E:AA:BB:CC" // vni-1 on sn-1
	_ = unstructured.SetNestedSlice(vmi.Object, ifs, "status", "interfaces")
	snapCreate(t, c, vmi, "vmi")
	for _, name := range []string{"gw-b", "gw-a"} {
		snapCreate(t, c, &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "VPCNetworkGateway",
			"metadata": map[string]interface{}{"name": name, "namespace": "vms"},
			"spec": map[string]interface{}{"networks": []interface{}{
				map[string]interface{}{"name": "l2", "kind": "ClusterUserDefinedNetwork"}}},
		}}, "gw")
	}

	rec, _ := getMap(t, newMapHandler(c, mapMock()), "")
	var body struct {
		Networks []map[string]interface{} `json:"networks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Networks) != 2 {
		t.Fatalf("networks = %v", body.Networks)
	}
	l2, vsrx := body.Networks[0], body.Networks[1]
	for k, want := range map[string]string{"vlan": "190", "subnetName": "a", "subnetSource": "seen-through-vms", "cidr": "10.0.0.0/24", "gatewayName": ""} {
		if got, ok := vsrx[k]; !ok || got != want {
			t.Errorf("vsrx %s = %v (present %v), want %q", k, got, ok, want)
		}
	}
	for k, want := range map[string]string{"vlan": "", "subnetName": "", "subnetSource": "", "gatewayName": "gw-a"} {
		if got, ok := l2[k]; !ok || got != want {
			t.Errorf("l2 %s = %v (present %v), want %q", k, got, ok, want)
		}
	}
}

func wantFacts(t *testing.T, n NetworkInfo, cl *ClusterSnapshot, v *VPCSnapshot, name, cidr, source string) {
	t.Helper()
	gn, gc, gs := networkSubnetFacts(n, cl, v)
	if gn != name || gc != cidr || gs != source {
		t.Errorf("facts = (%q, %q, %q), want (%q, %q, %q)", gn, gc, gs, name, cidr, source)
	}
}

func TestNetworkSubnetFacts_Managed(t *testing.T) {
	_, cl, v := localNetFixture()
	v.Subnets["sn-1"] = vpc.Subnet{ID: "sn-1", Name: "lan-subnet", CIDR: "10.0.0.0/24"}
	wantFacts(t, cl.Networks["cudn/lan"], cl, v, "lan-subnet", "10.0.0.0/24", "managed")
}

func TestNetworkSubnetFacts_SeenThroughVMs(t *testing.T) {
	_, cl, v := notManagedFixture()
	wantFacts(t, cl.Networks["cudn/lan"], cl, v, "lan-subnet", "10.0.0.0/24", "seen-through-vms")
}

func TestNetworkSubnetFacts_Several(t *testing.T) {
	vm, cl, v := notManagedFixture()
	second := vm
	second.Name = "vm2"
	second.Interfaces = []VMInterface{{Name: "nic0", NetworkKey: "cudn/lan", IP: "10.0.0.6", MAC: mac2}}
	cl.VMs = append(cl.VMs, second)
	v.Subnets["sn-2"] = vpc.Subnet{ID: "sn-2", Name: "other", CIDR: "10.0.1.0/24"}
	v.VNIsByMAC[mac2] = vpc.VNI{ID: "vni-2", Name: "vni-two", MACAddress: mac2, SubnetID: "sn-2"}
	wantFacts(t, cl.Networks["cudn/lan"], cl, v, "", "", "several")
}

func TestNetworkSubnetFacts_NotFound(t *testing.T) {
	_, cl, v := notManagedFixture()
	v.VNIsByMAC = map[string]vpc.VNI{}
	wantFacts(t, cl.Networks["cudn/lan"], cl, v, "", "", "not-found")
}

func TestNetworkSubnetFacts_NoVMs(t *testing.T) {
	_, cl, v := notManagedFixture()
	cl.VMs = nil
	wantFacts(t, cl.Networks["cudn/lan"], cl, v, "", "", "no-vms")
}

func TestNetworkSubnetFacts_VPCUnavailable(t *testing.T) {
	_, cl, _ := notManagedFixture()
	wantFacts(t, cl.Networks["cudn/lan"], cl, nil, "", "", "")
	_, cl, _ = localNetFixture()
	wantFacts(t, cl.Networks["cudn/lan"], cl, nil, "", "", "")
}

func TestNetworkSubnetFacts_NotALocalNet(t *testing.T) {
	_, cl, v := gatewayFixture()
	wantFacts(t, cl.Networks["cudn/l2"], cl, v, "", "", "")
}

func TestNetworkSubnetFacts_ManagedSubnetMissingIsNotFound(t *testing.T) {
	_, cl, v := localNetFixture()
	delete(v.Subnets, "sn-1")
	wantFacts(t, cl.Networks["cudn/lan"], cl, v, "", "", "not-found")
}

func TestMapGatewayHA_ListsBothMembersAndMarksTheActiveOne(t *testing.T) {
	g := &GatewayInfo{HA: &v1alpha1.GatewayHAStatus{
		ActiveMember: 1, StandbyReady: false,
		Members: []v1alpha1.HAMember{{Index: 0, NodeName: "w1", Role: "Down"}, {Index: 1, NodeName: "w2", Role: "Active", Ready: true}},
	}}
	got := mapGatewayHA(g)
	if got == nil || got.StandbyReady || len(got.Members) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got.Members[1].Role != "Active" || got.Members[1].NodeName != "w2" || got.Members[0].Role != "Down" {
		t.Errorf("members: %+v", got.Members)
	}
	if mapGatewayHA(&GatewayInfo{}) != nil {
		t.Error("no HA status, no HA block")
	}
}

func TestMap_GatewayCarriesSiteHold(t *testing.T) {
	g := &GatewayInfo{Name: "gw", Phase: "Ready", PodReady: true, SiteHold: "Warm"}
	if got := mapGateway(g, &ClusterSnapshot{}, nil); got.SiteHold != "Warm" {
		t.Fatalf("siteHold %q, want Warm", got.SiteHold)
	}
}

func TestMap_PilotLightGatewayIsNotAFault(t *testing.T) {
	g := &GatewayInfo{Name: "gw", Phase: "Held", HasUplink: true, SiteHold: "PilotLight"}
	if got := mapGatewayState(g, &ClusterSnapshot{}, nil); got != model.HopNone {
		t.Fatalf("state %q, want %q", got, model.HopNone)
	}
}
