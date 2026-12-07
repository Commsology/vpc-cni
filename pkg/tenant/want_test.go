package tenant

import (
	"context"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func TestWantVM_Layer2CountsNoVNI(t *testing.T) {
	vvm := &v1alpha1.VPCVirtualMachine{Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{
		{Name: "a", CUDNRef: "localnet-1", FloatingIP: true, SecurityGroups: []string{"sg-1"}},
		{Name: "b", CUDNRef: "l2-1", FloatingIP: true, SecurityGroups: []string{"sg-2"}},
	}}}
	counts, uses := WantVM(vvm, map[string]string{"localnet-1": "LocalNet", "l2-1": "Layer2"})
	if want := (v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1}); counts != want {
		t.Errorf("counts = %+v, want %+v", counts, want)
	}
	if !reflect.DeepEqual(uses.SecurityGroupIDs, []string{"sg-1", "sg-2"}) {
		t.Errorf("every listed security group is a use, whatever the topology, got %v", uses.SecurityGroupIDs)
	}
	wantNets := []NetworkRef{{Name: "localnet-1", Kind: "ClusterUserDefinedNetwork"}, {Name: "l2-1", Kind: "ClusterUserDefinedNetwork"}}
	if !reflect.DeepEqual(uses.Networks, wantNets) {
		t.Errorf("networks = %v, want %v", uses.Networks, wantNets)
	}
}

func TestWantGateway_AdoptedFIPCountsZeroAndIsUsed(t *testing.T) {
	vng := &v1alpha1.VPCNetworkGateway{Spec: v1alpha1.VPCNetworkGatewaySpec{
		Uplink: &v1alpha1.UplinkSpec{
			Network:            "up",
			SecurityGroupIDs:   []string{"sg-u"},
			FloatingIP:         &v1alpha1.GatewayFloatingIP{Enabled: true, ID: "fip-9"},
			PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, ID: "par-9"},
		},
		Networks: []v1alpha1.NetworkAttachment{{Name: "n1", Kind: "ClusterUserDefinedNetwork"}, {Name: "n2", Kind: "UserDefinedNetwork", Namespace: "ns"}},
	}}
	counts, uses := WantGateway(vng)
	if want := (v1alpha1.TenantCounts{Gateways: 1, VNIs: 1}); counts != want {
		t.Errorf("counts = %+v, want %+v (an adopted address and range count zero)", counts, want)
	}
	if !reflect.DeepEqual(uses.FloatingIPIDs, []string{"fip-9"}) || !reflect.DeepEqual(uses.PublicAddressRangeIDs, []string{"par-9"}) {
		t.Errorf("adopted ids must be listed as uses, got fip=%v par=%v", uses.FloatingIPIDs, uses.PublicAddressRangeIDs)
	}
	if !reflect.DeepEqual(uses.SecurityGroupIDs, []string{"sg-u"}) {
		t.Errorf("security groups = %v", uses.SecurityGroupIDs)
	}
	if len(uses.Networks) != 3 {
		t.Errorf("want the uplink and both attached networks, got %v", uses.Networks)
	}
}

func TestWantGateway_NewFIPAndRangeCountOne(t *testing.T) {
	vng := &v1alpha1.VPCNetworkGateway{Spec: v1alpha1.VPCNetworkGatewaySpec{
		Uplink: &v1alpha1.UplinkSpec{Network: "up", FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true}, PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true}},
	}}
	counts, _ := WantGateway(vng)
	if want := (v1alpha1.TenantCounts{Gateways: 1, VNIs: 1, FloatingIPs: 1, PublicAddressRanges: 1}); counts != want {
		t.Errorf("counts = %+v, want %+v", counts, want)
	}
}

func TestWantGateway_NoUplinkOnlyGateway(t *testing.T) {
	vng := &v1alpha1.VPCNetworkGateway{Spec: v1alpha1.VPCNetworkGatewaySpec{
		Networks: []v1alpha1.NetworkAttachment{{Name: "n1", Kind: "ClusterUserDefinedNetwork"}},
	}}
	counts, _ := WantGateway(vng)
	if want := (v1alpha1.TenantCounts{Gateways: 1}); counts != want {
		t.Errorf("an internal router holds no VPC resource, counts = %+v", counts)
	}
}

func TestWantFloatingIP(t *testing.T) {
	if got := WantFloatingIP(&v1alpha1.FloatingIP{}); got != (v1alpha1.TenantCounts{FloatingIPs: 1}) {
		t.Errorf("counts = %+v", got)
	}
}

func TestWantVNI(t *testing.T) {
	counts, uses := WantVNI(&v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{SecurityGroupIDs: []string{"sg-1", "sg-2"}}})
	if counts != (v1alpha1.TenantCounts{VNIs: 1}) || !reflect.DeepEqual(uses.SecurityGroupIDs, []string{"sg-1", "sg-2"}) {
		t.Errorf("counts = %+v, uses = %+v", counts, uses)
	}
}

func vmParent(uid string) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "ns", UID: types.UID(uid)},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue"}}},
	}
}

func childOf(kind, group, uid string) *v1alpha1.VirtualNetworkInterface {
	yes := true
	return &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "vm-blue", OwnerReferences: []metav1.OwnerReference{
		{APIVersion: group + "/v1alpha1", Kind: kind, Name: "vm", UID: types.UID(uid), Controller: &yes}}}}
}

func readerWith(t *testing.T, objs ...client.Object) client.Reader {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func TestCountedByParent_RealVMChildTrue(t *testing.T) {
	r := readerWith(t, vmParent("u1"))
	got, err := CountedByParent(context.Background(), r, childOf("VPCVirtualMachine", "vpc.rovs.ibm.com", "u1"))
	if err != nil || !got {
		t.Errorf("a VNI controlled by a real VPCVirtualMachine is counted by the VM, got %v, %v", got, err)
	}
}

func TestCountedByParent_ForgedOwnerRefIsNotTrusted(t *testing.T) {
	r := readerWith(t, vmParent("u1"))
	for name, child := range map[string]*v1alpha1.VirtualNetworkInterface{
		"no parent in the cluster": childOf("VPCVirtualMachine", "vpc.rovs.ibm.com", "u9"),
		"wrong group":              childOf("VPCVirtualMachine", "evil.example.com", "u1"),
		"wrong kind":               childOf("VPCNetworkGateway", "vpc.rovs.ibm.com", "u1"),
		"no owner":                 {ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}},
	} {
		got, err := CountedByParent(context.Background(), r, child)
		if err != nil || got {
			t.Errorf("%s: a child that is not controlled by a real VM must count on its own, got %v, %v", name, got, err)
		}
	}
}

func TestWantVM_UnknownTopologyCountsAsLocalNet(t *testing.T) {
	vvm := &v1alpha1.VPCVirtualMachine{Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{
		{Name: "a", CUDNRef: "missing", FloatingIP: true, SecurityGroups: []string{"sg-1"}},
	}}}
	counts, uses := WantVM(vvm, map[string]string{})
	if want := (v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1}); counts != want {
		t.Errorf("an unknown network type must count in full, counts = %+v, want %+v", counts, want)
	}
	if !reflect.DeepEqual(uses.SecurityGroupIDs, []string{"sg-1"}) {
		t.Errorf("security groups = %v", uses.SecurityGroupIDs)
	}
}

func TestHeldVM(t *testing.T) {
	if got := HeldVM(&v1alpha1.VPCVirtualMachine{}); got != nil {
		t.Errorf("a VM with nothing in the VPC holds nothing, got %+v", got)
	}
	vm := &v1alpha1.VPCVirtualMachine{Status: v1alpha1.VPCVirtualMachineStatus{Networks: []v1alpha1.VPCVMNetworkStatus{
		{Name: "a", VNIName: "vm-a", FIPAddress: "1.2.3.4"},
		{Name: "b", VNIName: "vm-b"},
		{Name: "c", MAC: "02:00:00:00:00:01"}, // Layer2: no VNI
	}}}
	if got, want := HeldVM(vm), (&v1alpha1.TenantCounts{VMs: 1, VNIs: 2, FloatingIPs: 1}); got == nil || *got != *want {
		t.Errorf("HeldVM = %+v, want %+v", got, want)
	}
}

func TestHeldGateway(t *testing.T) {
	if got := HeldGateway(&v1alpha1.VPCNetworkGateway{}); got != nil {
		t.Errorf("a new gateway holds nothing, got %+v", got)
	}
	g := &v1alpha1.VPCNetworkGateway{Status: v1alpha1.VPCNetworkGatewayStatus{
		UplinkVNIID: "v", FloatingIPID: "f", FloatingIPAdopted: true, PublicAddressRangeID: "p"}}
	if got, want := HeldGateway(g), (&v1alpha1.TenantCounts{Gateways: 1, VNIs: 1, PublicAddressRanges: 1}); got == nil || *got != *want {
		t.Errorf("HeldGateway = %+v, want %+v (an adopted floating IP is not held)", got, want)
	}
	up := &v1alpha1.VPCNetworkGateway{Status: v1alpha1.VPCNetworkGatewayStatus{Phase: "Ready"}}
	if got := HeldGateway(up); got == nil || got.Gateways != 1 {
		t.Errorf("a running router with no uplink still holds a gateway, got %+v", got)
	}
}

func TestHeldFloatingIPAndVNI(t *testing.T) {
	if HeldFloatingIP(&v1alpha1.FloatingIP{}) != nil || HeldVNI(&v1alpha1.VirtualNetworkInterface{}) != nil {
		t.Error("nothing created, nothing held")
	}
	f := &v1alpha1.FloatingIP{Status: v1alpha1.FloatingIPStatus{FIPID: "f"}}
	if got := HeldFloatingIP(f); got == nil || got.FloatingIPs != 1 {
		t.Errorf("HeldFloatingIP = %+v", got)
	}
	f.Status.Adopted = true
	if HeldFloatingIP(f) != nil {
		t.Error("an adopted floating IP is not held")
	}
	v := &v1alpha1.VirtualNetworkInterface{Status: v1alpha1.VNIStatus{VNIID: "v"}}
	if got := HeldVNI(v); got == nil || got.VNIs != 1 {
		t.Errorf("HeldVNI = %+v", got)
	}
}

func TestChildOf_OnlyNamesTheVMWouldMake(t *testing.T) {
	yes := true
	parent := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "x", UID: "vm-uid"},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", FloatingIP: true}}},
	}
	owner := []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: "vm-uid", Controller: &yes}}
	vni := func(name string) *v1alpha1.VirtualNetworkInterface {
		return &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: name, OwnerReferences: owner}}
	}
	fip := func(name string) *v1alpha1.FloatingIP {
		return &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: name, OwnerReferences: owner}}
	}
	r := readerWith(t, parent)
	for _, c := range []struct {
		name string
		obj  client.Object
		want bool
	}{
		{"the VM's own VNI", vni("vm-blue"), true},
		{"the VM's own floating IP", fip("vm-blue-fip"), true},
		{"an extra VNI the owner reference claims", vni("extra"), false},
		{"an extra floating IP the owner reference claims", fip("vm-blue-fip-2"), false},
		{"a VNI named like a floating IP", vni("vm-blue-fip"), false},
	} {
		got, err := CountedByParent(context.Background(), r, c.obj)
		if err != nil || got != c.want {
			t.Errorf("%s: CountedByParent = %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

func TestWantGateway_HACountsTwoUplinkVNIs(t *testing.T) {
	vng := &v1alpha1.VPCNetworkGateway{Spec: v1alpha1.VPCNetworkGatewaySpec{
		Uplink:           &v1alpha1.UplinkSpec{Network: "up"},
		HighAvailability: &v1alpha1.GatewayHA{Mode: "ActiveStandby"},
	}}
	counts, _ := WantGateway(vng)
	if want := (v1alpha1.TenantCounts{Gateways: 1, VNIs: 2}); counts != want {
		t.Errorf("counts = %+v, want %+v: the standby holds its own VNI", counts, want)
	}
}

func TestWantGateway_HAWithoutUplinkHoldsNoVNI(t *testing.T) {
	vng := &v1alpha1.VPCNetworkGateway{Spec: v1alpha1.VPCNetworkGatewaySpec{HighAvailability: &v1alpha1.GatewayHA{Mode: "ActiveStandby"}}}
	counts, _ := WantGateway(vng)
	if want := (v1alpha1.TenantCounts{Gateways: 1}); counts != want {
		t.Errorf("counts = %+v, want %+v", counts, want)
	}
}

func TestHeldGateway_HACountsEveryMemberWithARecordedVNI(t *testing.T) {
	vng := &v1alpha1.VPCNetworkGateway{
		Spec: v1alpha1.VPCNetworkGatewaySpec{HighAvailability: &v1alpha1.GatewayHA{Mode: "ActiveStandby"}},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			Phase: "Ready", UplinkVNIID: "vni-0",
			HighAvailability: &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0, UplinkVNIID: "vni-0"}, {Index: 1, UplinkVNIID: "vni-1"}}},
		},
	}
	held := HeldGateway(vng)
	if held == nil || held.VNIs != 2 {
		t.Errorf("held = %+v, want 2 VNIs", held)
	}
	vng.Status.HighAvailability.Members[1].UplinkVNIID = ""
	if held := HeldGateway(vng); held == nil || held.VNIs != 1 {
		t.Errorf("a standby with no VNI yet holds none: %+v", held)
	}
}

func TestHeldGateway_CountsMembersStillRecordedAfterHAIsRemovedFromTheSpec(t *testing.T) {
	vng := &v1alpha1.VPCNetworkGateway{Status: v1alpha1.VPCNetworkGatewayStatus{
		Phase: "Ready", UplinkVNIID: "vni-0",
		HighAvailability: &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0, UplinkVNIID: "vni-0"}, {Index: 1, UplinkVNIID: "vni-1"}}},
	}}
	if held := HeldGateway(vng); held == nil || held.VNIs != 2 {
		t.Errorf("held = %+v: the standby's VNI exists until the operator releases it, whatever the spec says", held)
	}
}
