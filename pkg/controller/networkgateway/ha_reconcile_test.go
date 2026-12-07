package networkgateway

import (
	"context"
	"fmt"
	"sort"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// haRig is a ROVS-mode reconciler over a fake cluster with the given workers.
type haRig struct {
	r      *Reconciler
	cl     client.Client
	vpc    *vpc.MockClient
	rovs   *fakeROVS
	vnis   []string // names CreateVNI was called with, in order
	nextID int
}

func newHARig(t *testing.T, vng *v1alpha1.VPCNetworkGateway, workers ...string) *haRig {
	t.Helper()
	scheme := rovsTestScheme()
	objs := []client.Object{vng}
	for _, w := range workers {
		objs = append(objs, &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: w, Labels: map[string]string{"node-role.kubernetes.io/worker": ""}},
			Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
		})
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(vng).Build()
	rig := &haRig{cl: cl, vpc: vpc.NewMockClient(), rovs: &fakeROVS{}}
	rig.vpc.GetVNIByNameFn = func(context.Context, string) (*vpc.VNI, error) { return nil, nil }
	rig.vpc.CreateVNIFn = func(_ context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
		rig.nextID++
		rig.vnis = append(rig.vnis, o.Name)
		return &vpc.VNI{ID: fmt.Sprintf("vni-%d", rig.nextID), MACAddress: fmt.Sprintf("fa:16:3e:00:00:%02d", rig.nextID),
			PrimaryIP: vpc.ReservedIP{ID: "rip", Address: fmt.Sprintf("10.240.2.%d", rig.nextID)}}, nil
	}
	rig.vpc.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: id, MACAddress: "fa:16:3e:aa:aa:aa", PrimaryIP: vpc.ReservedIP{Address: "10.240.2.9"}}, nil
	}
	rig.vpc.ListRoutingTablesFn = defaultRoutingTableMock(t)
	rig.vpc.ListRoutesFn = emptyRouteListMock()
	rig.r = &Reconciler{
		Client: cl, Scheme: scheme, VPC: rig.vpc, ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		Mode: rovs.ModeROVS, ROVS: rig.rovs, NetworkResolver: func(context.Context, string, string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 311, VPCID: "vpc-1", CIDR: "10.240.2.0/24"}, nil
		}, GatewayImage: testRouterImage,
	}
	return rig
}

func (g *haRig) reconcile(t *testing.T, name, ns string) {
	t.Helper()
	if _, err := g.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func (g *haRig) gateway(t *testing.T, name, ns string) *v1alpha1.VPCNetworkGateway {
	t.Helper()
	gw := &v1alpha1.VPCNetworkGateway{}
	if err := g.cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, gw); err != nil {
		t.Fatal(err)
	}
	return gw
}

func (g *haRig) podNames(t *testing.T, ns string) []string {
	t.Helper()
	var list corev1.PodList
	if err := g.cl.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list.Items {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	return names
}

// schedule gives every pod a node, as the scheduler would.
func (g *haRig) schedule(t *testing.T, ns string, nodes map[string]string) {
	t.Helper()
	for name, node := range nodes {
		p := &corev1.Pod{}
		if err := g.cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, p); err != nil {
			t.Fatalf("pod %s: %v", name, err)
		}
		p.Spec.NodeName = node
		if err := g.cl.Update(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
}

func uplinkGateway(name, ns string, ha *v1alpha1.GatewayHA) *v1alpha1.VPCNetworkGateway {
	gw := makeVNG(name, ns, &v1alpha1.UplinkSpec{Network: "vlan311", Namespace: ns})
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{{Name: "l2", Kind: "ClusterUserDefinedNetwork", Address: "10.99.0.1/24"}}
	gw.Spec.HighAvailability = ha
	return gw
}

func TestMembers_NoHAIsOnePodAndMatchesToday(t *testing.T) {
	rig := newHARig(t, uplinkGateway("gw", "ns", nil), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if got := rig.podNames(t, "ns"); len(got) != 1 || got[0] != "vng-gw" {
		t.Errorf("pods = %v, want only vng-gw", got)
	}
	gw := rig.gateway(t, "gw", "ns")
	if gw.Status.HighAvailability != nil {
		t.Errorf("a single-pod gateway has no HA status: %+v", gw.Status.HighAvailability)
	}
	if len(rig.vnis) != 1 {
		t.Errorf("one uplink VNI, got %v", rig.vnis)
	}
}

func TestMembers_HAMakesTwoPodsAndTwoVNIsEachWithItsOwnName(t *testing.T) {
	rig := newHARig(t, uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if got := rig.podNames(t, "ns"); len(got) != 2 || got[0] != "vng-gw" || got[1] != "vngb-gw" {
		t.Errorf("pods = %v, want vng-gw and vng-gw-1", got)
	}
	if len(rig.vnis) != 2 || rig.vnis[0] == rig.vnis[1] {
		t.Errorf("two uplink VNIs with different names, got %v", rig.vnis)
	}
	ha := rig.gateway(t, "gw", "ns").Status.HighAvailability
	if ha == nil || len(ha.Members) != 2 || ha.Members[0].UplinkVNIID == "" || ha.Members[1].UplinkVNIID == "" || ha.Members[0].UplinkVNIID == ha.Members[1].UplinkVNIID {
		t.Fatalf("members must hold different VNIs: %+v", ha)
	}
	if ha.Members[0].PodName != "vng-gw" || ha.Members[1].PodName != "vngb-gw" {
		t.Errorf("member pods = %q, %q", ha.Members[0].PodName, ha.Members[1].PodName)
	}
}

func TestMembers_EachMemberIsAttachedToItsOwnPodsNode(t *testing.T) {
	rig := newHARig(t, uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.schedule(t, "ns", map[string]string{"vng-gw": "node-a", "vngb-gw": "node-b"})
	rig.reconcile(t, "gw", "ns")
	ha := rig.gateway(t, "gw", "ns").Status.HighAvailability
	want := map[string]string{ha.Members[0].UplinkVNIID: "node-a", ha.Members[1].UplinkVNIID: "node-b"}
	if len(rig.rovs.attachCalls) != 2 {
		t.Fatalf("want two attaches, got %+v", rig.rovs.attachCalls)
	}
	for _, c := range rig.rovs.attachCalls {
		if want[c.VNIID] != c.WorkerID {
			t.Errorf("VNI %s attached to %s, want %s", c.VNIID, c.WorkerID, want[c.VNIID])
		}
	}
	if ha.Members[0].UplinkWorkerID != "node-a" || ha.Members[1].UplinkWorkerID != "node-b" {
		t.Errorf("members record their own workers: %+v", ha.Members)
	}
}

func TestMembers_FlatStatusMirrorsTheActiveMember(t *testing.T) {
	rig := newHARig(t, uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby", PreferredMember: 1}), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	gw := rig.gateway(t, "gw", "ns")
	m := gw.Status.HighAvailability.Members[gw.Status.HighAvailability.ActiveMember]
	if gw.Status.HighAvailability.ActiveMember != 1 || gw.Status.UplinkVNIID != m.UplinkVNIID || gw.Status.UplinkIP != m.UplinkIP || gw.Status.PodName != "vngb-gw" {
		t.Errorf("flat status must describe active member 1: flat vni %q ip %q pod %q, member %+v", gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.PodName, m)
	}
}

func TestMembers_TurningHAOnKeepsTheRunningVNIAsMember0(t *testing.T) {
	gw := uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"})
	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.UplinkMAC, gw.Status.UplinkNetwork = "vni-old", "10.240.2.9", "fa:16:3e:aa:aa:aa", "vlan311/ns"
	rig := newHARig(t, gw, "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	ha := rig.gateway(t, "gw", "ns").Status.HighAvailability
	if ha.Members[0].UplinkVNIID != "vni-old" || ha.ActiveMember != 0 {
		t.Errorf("the running VNI stays member 0 and active: %+v", ha)
	}
	if len(rig.vnis) != 1 {
		t.Errorf("only the standby's VNI is new, got creates %v", rig.vnis)
	}
}

func TestMembers_FewerThanTwoSchedulableWorkersFailsAdmission(t *testing.T) {
	rig := newHARig(t, uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a")
	rig.reconcile(t, "gw", "ns")
	gw := rig.gateway(t, "gw", "ns")
	if gw.Status.Phase != "Failed" && gw.Status.Phase != "Error" {
		t.Errorf("phase = %q, want a refusal", gw.Status.Phase)
	}
	if len(rig.vnis) != 0 || len(rig.podNames(t, "ns")) != 0 {
		t.Errorf("a refused gateway creates nothing: vnis %v pods %v", rig.vnis, rig.podNames(t, "ns"))
	}
}

func twoMemberStatus(net string) *v1alpha1.GatewayHAStatus {
	return &v1alpha1.GatewayHAStatus{ActiveMember: 0, Members: []v1alpha1.HAMember{
		{Index: 0, Role: "Active", UplinkVNIID: "vni-a", UplinkIP: "10.240.2.4", UplinkMAC: "fa:16:3e:00:00:0a", PodName: "vng-gw"},
		{Index: 1, Role: "Standby", UplinkVNIID: "vni-b", UplinkIP: "10.240.2.5", UplinkMAC: "fa:16:3e:00:00:0b", PodName: "vngb-gw"},
	}}
}

func TestMembers_ChangingTheUplinkNetworkOfAnHAGatewayIsRefused(t *testing.T) {
	gw := uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"})
	gw.Status.HighAvailability = twoMemberStatus("old/ns")
	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.UplinkNetwork = "vni-a", "10.240.2.4", "other/ns"
	rig := newHARig(t, gw, "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	got := rig.gateway(t, "gw", "ns")
	if got.Status.Phase != "Error" && got.Status.Phase != "Failed" {
		t.Errorf("phase = %q, want a refusal", got.Status.Phase)
	}
	if rig.vpc.CallCount("DeleteVNI") != 0 || len(rig.vnis) != 0 {
		t.Errorf("a refused change touches nothing: deletes %d creates %v", rig.vpc.CallCount("DeleteVNI"), rig.vnis)
	}
}

func TestMembers_AStandbyVNIGoneIsRecreatedWithoutTouchingTheFloatingIP(t *testing.T) {
	gw := uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"})
	gw.Spec.Uplink.FloatingIP = &v1alpha1.GatewayFloatingIP{Enabled: true}
	gw.Status.HighAvailability = twoMemberStatus("vlan311/ns")
	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.UplinkNetwork = "vni-a", "10.240.2.4", "vlan311/ns"
	gw.Status.FloatingIPID, gw.Status.FloatingIP = "fip-1", "150.1.1.1"
	rig := newHARig(t, gw, "node-a", "node-b")
	rig.vpc.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		if id == "vni-b" {
			return nil, fmt.Errorf("not found: 404 Not Found")
		}
		return &vpc.VNI{ID: id, MACAddress: "fa:16:3e:00:00:0a", PrimaryIP: vpc.ReservedIP{Address: "10.240.2.4"}}, nil
	}
	rig.vpc.DeleteVNIFn = func(context.Context, string) error { return nil }
	rig.vpc.GetFloatingIPFn = func(_ context.Context, id string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Address: "150.1.1.1", Target: "vni-a"}, nil
	}
	rig.reconcile(t, "gw", "ns")
	if len(rig.vnis) != 1 {
		t.Errorf("the standby's VNI is created again, got %v", rig.vnis)
	}
	if rig.vpc.CallCount("DeleteFloatingIP") != 0 || rig.vpc.CallCount("UpdateFloatingIP") != 0 {
		t.Errorf("the floating IP belongs to the active member and must not be touched: delete %d update %d",
			rig.vpc.CallCount("DeleteFloatingIP"), rig.vpc.CallCount("UpdateFloatingIP"))
	}
	if got := rig.gateway(t, "gw", "ns").Status.FloatingIPID; got != "fip-1" {
		t.Errorf("the gateway must still know its floating IP, got %q", got)
	}
	if got := rig.gateway(t, "gw", "ns").Status.HighAvailability.Members[0].UplinkVNIID; got != "vni-a" {
		t.Errorf("member 0 keeps its VNI, got %q", got)
	}
}

func TestEnsurePod_RefusesAPodThatAnotherObjectOwns(t *testing.T) {
	gw := uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"})
	foreign := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "vngb-gw", Namespace: "ns"}} // no controller: not ours
	rig := newHARig(t, gw, "node-a", "node-b")
	if err := rig.cl.Create(context.Background(), foreign); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	got := rig.gateway(t, "gw", "ns")
	if got.Status.Phase != "Error" && got.Status.Phase != "Failed" {
		t.Errorf("phase = %q, want a refusal: the pod name is taken", got.Status.Phase)
	}
	var left corev1.Pod
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "vngb-gw", Namespace: "ns"}, &left); err != nil {
		t.Errorf("the foreign pod must be left alone: %v", err)
	}
}
