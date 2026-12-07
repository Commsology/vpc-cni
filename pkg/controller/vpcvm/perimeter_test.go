package vpcvm

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var inboundTCP = vpc.SecurityGroupRule{Direction: "inbound", Protocol: "tcp", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "10.0.0.5/32"}}

// firewallGroupName is the group the firewall makes for network vlan250 on cluster c-1.
func firewallGroupName() string { return firewall.PerimeterGroupName("c-1", "vlan250") }

// reconcileOnce runs one pass for a new VM with the given security groups and returns its child VNI.
func reconcileOnce(t *testing.T, mock *vpc.MockClient, userGroups []string) (*v1alpha1.VirtualNetworkInterface, error) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", SecurityGroups: userGroups}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm).WithStatusSubresource(vvm).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS, VPC: mock, VPCID: "vpc-1",
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	vni := &v1alpha1.VirtualNetworkInterface{}
	if getErr := cl.Get(context.Background(), types.NamespacedName{Name: "web01-blue", Namespace: "team-a"}, vni); getErr != nil {
		return nil, err
	}
	return vni, err
}

func mockWithFirewallGroup(rules ...vpc.SecurityGroupRule) *vpc.MockClient {
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) {
		return []vpc.SecurityGroup{{ID: "sg-other", Name: "unrelated"}, {ID: "sg-fw", Name: firewallGroupName()}}, nil
	}
	m.ListSecurityGroupRulesFn = func(context.Context, string) ([]vpc.SecurityGroupRule, error) { return rules, nil }
	return m
}

func TestReconcile_NewVNICarriesTheFirewallGroup(t *testing.T) {
	vni, err := reconcileOnce(t, mockWithFirewallGroup(inboundTCP), nil)
	if err != nil || vni == nil {
		t.Fatalf("reconcile: %v", err)
	}
	// Alone, because the VPC default group would allow more than the firewall does.
	if !reflect.DeepEqual(vni.Spec.SecurityGroupIDs, []string{"sg-fw"}) {
		t.Errorf("security groups = %v, want [sg-fw]", vni.Spec.SecurityGroupIDs)
	}
}

func TestReconcile_TheUsersGroupsStayAndTheFirewallGroupIsAdded(t *testing.T) {
	vni, err := reconcileOnce(t, mockWithFirewallGroup(inboundTCP), []string{"sg-user"})
	if err != nil || vni == nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !reflect.DeepEqual(vni.Spec.SecurityGroupIDs, []string{"sg-user", "sg-fw"}) {
		t.Errorf("security groups = %v, want [sg-user sg-fw]", vni.Spec.SecurityGroupIDs)
	}
}

func TestReconcile_AnEmptyFirewallGroupIsNeverAttached(t *testing.T) {
	// The group exists but has no inbound rule yet. A VM born with it would be cut off for good,
	// because the VPC does not let a running VM change its groups.
	vni, err := reconcileOnce(t, mockWithFirewallGroup(), nil)
	if err != nil || vni == nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(vni.Spec.SecurityGroupIDs) != 0 {
		t.Errorf("security groups = %v, want none", vni.Spec.SecurityGroupIDs)
	}
}

func TestReconcile_AnOpenFirewallGroupIsNotAttached(t *testing.T) {
	open := vpc.SecurityGroupRule{Direction: "inbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}
	vni, err := reconcileOnce(t, mockWithFirewallGroup(open), nil)
	if err != nil || vni == nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(vni.Spec.SecurityGroupIDs) != 0 {
		t.Errorf("an open group would widen the VPC default group, got %v", vni.Spec.SecurityGroupIDs)
	}
}

func TestReconcile_NoFirewallGroupLeavesTheUsersListAlone(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) {
		return []vpc.SecurityGroup{{ID: "sg-other", Name: "rovs-other-fwsg-vlan250-abc123"}}, nil
	}
	vni, err := reconcileOnce(t, m, []string{"sg-user"})
	if err != nil || vni == nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !reflect.DeepEqual(vni.Spec.SecurityGroupIDs, []string{"sg-user"}) {
		t.Errorf("security groups = %v, want [sg-user]", vni.Spec.SecurityGroupIDs)
	}
}

func TestReconcile_ACouldNotReadTheGroupsFailsInsteadOfCreatingAnUnprotectedVNI(t *testing.T) {
	// The group cannot be added to a running VM later, so a VNI made now without it stays without it.
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) { return nil, errors.New("vpc is down") }
	vni, err := reconcileOnce(t, m, nil)
	if err == nil {
		t.Error("the pass must fail so it is retried")
	}
	if vni != nil {
		t.Errorf("no VNI may be created while the firewall group is unknown, got %+v", vni.Spec)
	}
}

// The firewall builds a network's group only after it sees a VM that a
// PerimeterToo rule applies to, and it does not add the group to a VM that
// already exists. So such a VM waits for the group that covers it (seen live, T17, 2026-10-24).

var https443 = func() vpc.SecurityGroupRule {
	lo, hi := int64(443), int64(443)
	return vpc.SecurityGroupRule{Direction: "inbound", Protocol: "tcp", PortMin: &lo, PortMax: &hi, Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "10.0.0.5/32"}}
}()

// perimeterWorld: web01 (tier=db, new) and peer (tier=web, 10.0.0.5) on vlan250.
// Peer may reach db on TCP 443 at both layers; a Default deny covers both.
func perimeterWorld(open bool) []client.Object { return perimeterWorldOn(open, "localnet") }

// perimeterWorldOn is perimeterWorld with vlan250 made a network of the given topology.
func perimeterWorldOn(open bool, topology string) []client.Object {
	ts := metav1.NewTime(time.Unix(1700000000, 0))
	peer := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "peer", Namespace: "team-a", Labels: map[string]string{"tier": "web"}},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}}},
		Status:     v1alpha1.VPCVirtualMachineStatus{Networks: []v1alpha1.VPCVMNetworkStatus{{Name: "blue", IP: "10.0.0.5"}}},
	}
	web := &v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: "web"}, Spec: v1alpha1.WorkloadGroupSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "web"}}}}
	db := &v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: "db"}, Spec: v1alpha1.WorkloadGroupSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "db"}}}}
	allow := &v1alpha1.FirewallPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "web-to-db", CreationTimestamp: ts},
		Spec: v1alpha1.FirewallPolicySpec{Category: v1alpha1.FWCategoryApplication, Sequence: 1, AppliedTo: []string{"db"}, Rules: []v1alpha1.FWRule{{
			Name: "https", Action: "allow", Direction: "in", Peers: []v1alpha1.FWPeer{{Group: "web"}},
			Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 443}}, Enforce: v1alpha1.FWEnforcePerimeter,
		}}},
	}
	closed := []string{"db", "web"}
	if open {
		closed = []string{"db"} // peer accepts everything, so the shared group must allow everything
	}
	deny := &v1alpha1.FirewallPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "default", CreationTimestamp: ts},
		Spec:       v1alpha1.FirewallPolicySpec{Category: v1alpha1.FWCategoryDefault, AppliedTo: closed, DefaultAction: "deny", Acknowledge: true},
	}
	l := &unstructured.Unstructured{Object: map[string]interface{}{
		"spec": map[string]interface{}{"network": map[string]interface{}{"topology": topology}},
	}}
	l.SetAPIVersion("k8s.ovn.org/v1")
	l.SetKind("ClusterUserDefinedNetwork")
	l.SetName("vlan250")
	return []client.Object{peer, web, db, allow, deny, l}
}

// reconcileDB runs one pass for the new VM web01 (tier=db) among the objects.
func reconcileDB(t *testing.T, mock *vpc.MockClient, objs []client.Object) (*v1alpha1.VPCVirtualMachine, *v1alpha1.VirtualNetworkInterface, ctrl.Result, error) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1", Labels: map[string]string{"tier": "db"}},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}}},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs, vvm)...).WithStatusSubresource(vvm).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS, VPC: mock, VPCID: "vpc-1",
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	got := &v1alpha1.VPCVirtualMachine{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got)
	vni := &v1alpha1.VirtualNetworkInterface{}
	if cl.Get(context.Background(), types.NamespacedName{Name: "web01-blue", Namespace: "team-a"}, vni) != nil {
		vni = nil
	}
	return got, vni, res, err
}

func TestReconcile_AVMThatNeedsTheGroupWaitsUntilItExists(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) { return nil, nil }
	got, vni, res, err := reconcileDB(t, m, perimeterWorld(false))
	if err != nil {
		t.Fatalf("waiting is not an error: %v", err)
	}
	if vni != nil {
		t.Fatalf("no VNI may be made before its firewall group exists, got %+v", vni.Spec)
	}
	if got.Status.Phase != "Provisioning" || res.RequeueAfter == 0 {
		t.Errorf("phase %q, requeue %v: want Provisioning and a requeue", got.Status.Phase, res.RequeueAfter)
	}
	if c := got.Status.Conditions; len(c) == 0 || !strings.Contains(c[0].Message, firewallGroupName()) {
		t.Errorf("the message must name the group it waits for, got %+v", c)
	}
}

func TestReconcile_AVMWaitsUntilTheGroupCoversIt(t *testing.T) {
	// The group exists but the firewall has not yet added the rule this VM needs.
	_, vni, _, err := reconcileDB(t, mockWithFirewallGroup(inboundTCP), perimeterWorld(false))
	if err != nil {
		t.Fatal(err)
	}
	if vni != nil {
		t.Errorf("no VNI may be made with a group that does not cover it yet, got %+v", vni.Spec)
	}
}

func TestReconcile_AVMGetsTheGroupOnceItCoversIt(t *testing.T) {
	_, vni, _, err := reconcileDB(t, mockWithFirewallGroup(https443, inboundTCP), perimeterWorld(false))
	if err != nil || vni == nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !reflect.DeepEqual(vni.Spec.SecurityGroupIDs, []string{"sg-fw"}) {
		t.Errorf("security groups = %v, want [sg-fw]", vni.Spec.SecurityGroupIDs)
	}
}

func TestReconcile_AVMWhoseNetworkGroupIsOpenDoesNotWait(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) { return nil, nil }
	_, vni, _, err := reconcileDB(t, m, perimeterWorld(true))
	if err != nil || vni == nil {
		t.Fatalf("an open group restricts nothing, so the VM is made without it: %v", err)
	}
	if len(vni.Spec.SecurityGroupIDs) != 0 {
		t.Errorf("security groups = %v, want none", vni.Spec.SecurityGroupIDs)
	}
}

func TestReconcile_ANetworkWithoutVPCInterfacesNeverWaitsForAGroup(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) { return nil, nil }
	_, vni, _, err := reconcileDB(t, m, perimeterWorldOn(false, "Layer2"))
	if err != nil {
		t.Fatal(err)
	}
	if vni == nil {
		t.Fatal("no group will ever be made for a Layer2 network, so the VM must not wait for one")
	}
}

func TestReconcile_ALocalNetVMStillWaitsWhenItsNetworkKindIsUnreadable(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) { return nil, nil }
	objs := perimeterWorld(false)
	objs = objs[:len(objs)-1] // drop the CUDN, so the kind is unknown
	_, vni, _, err := reconcileDB(t, m, objs)
	if err != nil || vni != nil {
		t.Fatalf("a LocalNet VM must wait for its group even when the kind is unknown; vni=%v err=%v", vni, err)
	}
}

// A spec change that arrives while the firewall is still building its group is
// kept, not dropped: the pass requeues and leaves the Ready condition at the old
// generation, so the next pass tries the change again.
func TestReconcile_GroupChangeWaitsForTheFirewallAndRetries(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1", Generation: 2, Labels: map[string]string{"tier": "db"}},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", SecurityGroups: []string{"sg-new"}}}},
		Status: v1alpha1.VPCVirtualMachineStatus{
			Phase:      "Ready",
			Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Ready", ObservedGeneration: 1, LastTransitionTime: metav1.Now()}},
		},
	}
	child := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Spec:       v1alpha1.VNISpec{SubnetRef: "subnet-1", SubnetID: "subnet-1", VLANID: 250, SecurityGroupIDs: []string{"sg-old"}},
	}
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) { return nil, nil }
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(perimeterWorld(false), vvm, child)...).WithStatusSubresource(vvm, child).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS, VPC: m, VPCID: "vpc-1",
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("waiting is not an error: %v", err)
	}
	if res.RequeueAfter == 0 {
		t.Error("the pass must requeue while the firewall builds its group")
	}
	gotVNI := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "web01-blue", Namespace: "team-a"}, gotVNI)
	if fmt.Sprint(gotVNI.Spec.SecurityGroupIDs) != "[sg-old]" {
		t.Errorf("child VNI groups = %v, want [sg-old] until the firewall group exists", gotVNI.Spec.SecurityGroupIDs)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got)
	if c := apimeta.FindStatusCondition(got.Status.Conditions, "Ready"); c == nil || c.ObservedGeneration != 1 {
		t.Errorf("Ready condition must stay at generation 1 so the change is retried, got %+v", c)
	}
}
