package handler

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
)

// lbInfo is a load balancer in "demo" whose pool web (network lan) has the
// member 10.0.0.5 with the given health. Listener 443 sends to web by
// default; listener 80 sends to web by a rule.
func lbInfo(phase, health string) LoadBalancerInfo {
	return LoadBalancerInfo{
		Namespace: "demo", Name: "web", Exposure: "public", Phase: phase, Address: "lb.example",
		PoolNetworks: map[string]string{"web": "lan", "other": "lan"},
		Listeners: []v1alpha1.LBListener{
			{Name: "https", Protocol: "https", Port: 443, Pool: "web"},
			{Name: "http", Protocol: "http", Port: 80, Pool: "other", Rules: []v1alpha1.LBRule{
				{Name: "r", Action: "forward", Pool: "web"},
			}},
		},
		Pools: []v1alpha1.LBPoolStatus{{Name: "web", Members: []v1alpha1.LBMemberStatus{
			{VM: "vm1", Address: "10.0.0.5", Port: 8080, Health: health},
		}}},
	}
}

func lbHops(t *testing.T, cl *ClusterSnapshot, vm VMInfo) model.InterfacePath {
	t.Helper()
	return onlyIface(t, BuildVMPath(vm, cl, nil, nil))
}

func TestTopologyMap_ListsLoadBalancersWithMemberVMs(t *testing.T) {
	cases := map[string]struct {
		phase, health, want string
	}{
		"ready and healthy": {"Ready", "ok", model.HopOK},
		"failed":            {"Failed", "ok", model.HopBroken},
		"faulted member":    {"Ready", "faulted", model.HopBroken},
		"degraded":          {"Degraded", "ok", model.HopWarning},
		"provisioning":      {"Provisioning", "unknown", model.HopNotChecked},
		"pending":           {"", "", model.HopNotChecked},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, cl, _ := localNetFixture()
			cl.LoadBalancers = []LoadBalancerInfo{lbInfo(c.phase, c.health)}

			got := mapLoadBalancers(cl)

			if len(got) != 1 {
				t.Fatalf("want 1, got %d", len(got))
			}
			m := got[0]
			if m.State != c.want || m.Name != "web" || m.Exposure != "public" || m.Address != "lb.example" {
				t.Fatalf("want state %s, got %+v", c.want, m)
			}
			if len(m.MemberVMs) != 1 || m.MemberVMs[0] != "demo/vm1" {
				t.Fatalf("want member demo/vm1, got %v", m.MemberVMs)
			}
		})
	}
}

func TestVMPath_MemberHopPerListener(t *testing.T) {
	vm, cl, _ := localNetFixture()
	cl.LoadBalancers = []LoadBalancerInfo{lbInfo("Ready", "ok")}

	ip := lbHops(t, cl, vm)

	if len(ip.LoadBalancers) != 2 {
		t.Fatalf("want 2 load balancer hops, got %+v", ip.LoadBalancers)
	}
	reasons := map[string]bool{}
	for _, h := range ip.LoadBalancers {
		if h.Kind != "load-balancer" || h.Name != "web" || h.State != model.HopOK || h.Link != "/vpc-networking/load-balancers/web?namespace=demo" {
			t.Fatalf("wrong hop %+v", h)
		}
		reasons[h.Reason] = true
	}
	if !reasons["listener 443, member healthy"] || !reasons["listener 80, member healthy"] {
		t.Fatalf("want one hop per listener, got %v", reasons)
	}
}

func TestVMPath_FailingMemberIsBroken(t *testing.T) {
	vm, cl, _ := localNetFixture()
	cl.LoadBalancers = []LoadBalancerInfo{lbInfo("Ready", "faulted")}

	ip := lbHops(t, cl, vm)

	h := ip.LoadBalancers[0]
	if h.State != model.HopBroken || h.Reason != "listener 443, member failing its health check" {
		t.Fatalf("wrong hop %+v", h)
	}
	if ip.State != model.HopBroken {
		t.Fatalf("a failing member makes the interface broken, got %s", ip.State)
	}
}

func TestVMPath_UnknownHealthIsNotChecked(t *testing.T) {
	vm, cl, _ := localNetFixture()
	cl.LoadBalancers = []LoadBalancerInfo{lbInfo("Provisioning", "unknown")}

	h := lbHops(t, cl, vm).LoadBalancers[0]

	if h.State != model.HopNotChecked || h.Reason != "listener 443, member health unknown" {
		t.Fatalf("wrong hop %+v", h)
	}
}

func TestVMPath_SameAddressInAnotherNamespaceIsNotAMember(t *testing.T) {
	vm, cl, _ := localNetFixture()
	other := lbInfo("Ready", "ok")
	other.Namespace = "elsewhere"
	cl.LoadBalancers = []LoadBalancerInfo{other}

	ip := lbHops(t, cl, vm)

	if ip.LoadBalancers == nil || len(ip.LoadBalancers) != 0 {
		t.Fatalf("want an empty, non-nil list, got %#v", ip.LoadBalancers)
	}
}

func TestVMPath_SameAddressOnAnotherNetworkIsNotAMember(t *testing.T) {
	vm, cl, _ := localNetFixture()
	lb := lbInfo("Ready", "ok")
	lb.PoolNetworks = map[string]string{"web": "other-net", "other": "other-net"}
	cl.LoadBalancers = []LoadBalancerInfo{lb}

	if n := len(lbHops(t, cl, vm).LoadBalancers); n != 0 {
		t.Fatalf("want no hops, got %d", n)
	}
}

func TestReadClusterSnapshot_ReadsLoadBalancers(t *testing.T) {
	dyn := newFakeDynClient()
	o := lbObject("demo", "web")
	o.Object["status"] = map[string]interface{}{
		"phase":           "Ready",
		"vpcLoadBalancer": map[string]interface{}{"hostname": "lb.example", "privateIPs": []interface{}{"10.0.0.9"}},
	}
	if _, err := dyn.Resource(vpcLoadBalancerGVR).Namespace("demo").Create(t.Context(), o, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	cl, err := ReadClusterSnapshot(t.Context(), dyn)

	if err != nil {
		t.Fatal(err)
	}
	if len(cl.LoadBalancers) != 1 {
		t.Fatalf("want 1 load balancer, got %d", len(cl.LoadBalancers))
	}
	got := cl.LoadBalancers[0]
	if got.Name != "web" || got.Phase != "Ready" || got.Address != "lb.example" || got.PoolNetworks["web"] != "vlan100" || len(got.Listeners) != 1 {
		t.Fatalf("wrong info %+v", got)
	}
}

func TestTopologyMap_GatewayLoadBalancer(t *testing.T) {
	lb := &v1alpha1.VPCLoadBalancer{
		ObjectMeta: metav1.ObjectMeta{Namespace: "demo", Name: "dns"},
		Spec:       v1alpha1.VPCLoadBalancerSpec{Exposure: "segment"},
		Status: v1alpha1.VPCLoadBalancerStatus{Engine: "gateway", Phase: "Ready",
			Gateway: &v1alpha1.LBGatewayStatus{Name: "gw1", Address: "10.1.0.10", Reachable: "segment"}},
	}
	info := loadBalancerInfoFrom(lb)
	if info.Gateway != "gw1" || info.Address != "10.1.0.10" {
		t.Fatalf("info %+v", info)
	}
	_, cl, _ := localNetFixture()
	cl.LoadBalancers = []LoadBalancerInfo{info}
	if m := mapLoadBalancers(cl)[0]; m.Gateway != "gw1" || m.Address != "10.1.0.10" {
		t.Fatalf("map %+v", m)
	}
}
