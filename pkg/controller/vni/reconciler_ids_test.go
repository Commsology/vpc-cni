package vni

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	idsVPC  = "r010-ours"
	idsZone = "eu-de-1"
)

// idsVPCMock answers subnet and security group reads: sub-ours and sg-ok are
// in this cluster's VPC; sub-other and sg-x are not.
func idsVPCMock() *vpc.MockClient {
	m := vpc.NewMockClient()
	m.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		if id == "sub-ours" {
			return &vpc.Subnet{ID: id, VPCID: idsVPC, Zone: idsZone}, nil
		}
		return &vpc.Subnet{ID: id, VPCID: "r010-other", Zone: idsZone}, nil
	}
	m.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		if id == "sg-ok" {
			return &vpc.SecurityGroup{ID: id, VPCID: idsVPC}, nil
		}
		return &vpc.SecurityGroup{ID: id, VPCID: "r010-other"}, nil
	}
	m.CreateVNIFn = func(_ context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-1", Name: o.Name, MACAddress: "02:00:00:00:00:01", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.0.0.5"}}, nil
	}
	m.DeleteVNIFn = func(_ context.Context, _ string) error { return nil }
	return m
}

func reconcileVNIIDs(t *testing.T, mode rovs.ClusterMode, vni *v1alpha1.VirtualNetworkInterface, m *vpc.MockClient, ro *rovs.MockROVSClient, objs ...client.Object) *v1alpha1.VirtualNetworkInterface {
	t.Helper()
	scheme := newTestScheme()
	vni.Name, vni.Namespace = "test-vni", "default"
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs, vni)...).WithStatusSubresource(vni).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, VPC: m, ClusterID: "cluster-abc", Mode: mode,
		IDs: &idcheck.Checker{VPC: m, Nodes: cl, VPCID: idsVPC, Zone: idsZone, ResourceGroupID: "rg-ours", ClusterID: "cluster-abc"},
	}
	if ro != nil {
		r.ROVS = ro
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "test-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "test-vni", Namespace: "default"}, got); err != nil {
		return nil // deleted
	}
	return got
}

func wantRefusedVNI(t *testing.T, got *v1alpha1.VirtualNetworkInterface, m *vpc.MockClient, ro *rovs.MockROVSClient, msg string) {
	t.Helper()
	if got.Status.SyncStatus != "Failed" {
		t.Errorf("SyncStatus = %q, want Failed", got.Status.SyncStatus)
	}
	if got.Status.Message != msg {
		t.Errorf("Message:\n got  %s\n want %s", got.Status.Message, msg)
	}
	c := meta.FindStatusCondition(got.Status.Conditions, "Ready")
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "RefusedReference" || c.Message != msg {
		t.Errorf("Ready condition = %+v, want False/RefusedReference/%q", c, msg)
	}
	for _, call := range []string{"CreateVNI", "GetVNIByName", "DeleteVNI"} {
		if m.Calls[call] != 0 {
			t.Errorf("%s called %d times, want 0", call, m.Calls[call])
		}
	}
	if ro != nil && (ro.CallCount("AttachVNI") != 0 || ro.CallCount("DetachVNI") != 0) {
		t.Errorf("AttachVNI/DetachVNI must not be called: attach=%d detach=%d", ro.CallCount("AttachVNI"), ro.CallCount("DetachVNI"))
	}
}

func TestReconcileROVS_SubnetInOtherVPCFails(t *testing.T) {
	m, ro := idsVPCMock(), rovs.NewMockROVSClient()
	got := reconcileVNIIDs(t, rovs.ModeROVS, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{SubnetID: "sub-other", VLANID: 250}}, m, ro)
	wantRefusedVNI(t, got, m, ro, `spec.subnetID: subnet "sub-other" is not in this cluster's VPC`)
}

func TestReconcile_RYO_SubnetInOtherVPCFails(t *testing.T) {
	m := idsVPCMock()
	got := reconcileVNIIDs(t, rovs.ModeUnmanaged, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{SubnetRef: "sub-other", SubnetID: "sub-other"}}, m, nil)
	wantRefusedVNI(t, got, m, nil, `spec.subnetID: subnet "sub-other" is not in this cluster's VPC`)
}

func TestReconcile_RYO_SubnetRefNamedInMessage(t *testing.T) {
	m := idsVPCMock()
	sn := &v1alpha1.VPCSubnet{
		ObjectMeta: metav1.ObjectMeta{Name: "team-subnet", Namespace: "default"},
		Status:     v1alpha1.VPCSubnetStatus{SubnetID: "sub-other"},
	}
	got := reconcileVNIIDs(t, rovs.ModeUnmanaged, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{SubnetRef: "team-subnet"}}, m, nil, sn)
	wantRefusedVNI(t, got, m, nil, `spec.subnetRef: subnet "sub-other" is not in this cluster's VPC`)
}

func TestReconcileROVS_ForeignSecurityGroupFails(t *testing.T) {
	m, ro := idsVPCMock(), rovs.NewMockROVSClient()
	got := reconcileVNIIDs(t, rovs.ModeROVS, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{
		SubnetID: "sub-ours", VLANID: 250, SecurityGroupIDs: []string{"sg-ok", "sg-x"},
	}}, m, ro)
	wantRefusedVNI(t, got, m, ro, `spec.securityGroupIDs[1]: security group "sg-x" is not in this cluster's VPC`)
}

func TestReconcile_RYO_OtherClusterIDFails(t *testing.T) {
	m := idsVPCMock()
	got := reconcileVNIIDs(t, rovs.ModeUnmanaged, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{
		SubnetID: "sub-ours", ClusterID: "cluster-other",
	}}, m, nil)
	wantRefusedVNI(t, got, m, nil, `spec.clusterID: "cluster-other" is not this cluster's cluster ID ("cluster-abc")`)
}

func TestReconcileROVS_UnknownWorkerFails(t *testing.T) {
	m, ro := idsVPCMock(), rovs.NewMockROVSClient()
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "10.0.0.5", Labels: map[string]string{idcheck.WorkerIDLabel: "kube-abc-w1"}}}
	got := reconcileVNIIDs(t, rovs.ModeROVS, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{
		SubnetID: "sub-ours", VLANID: 250, WorkerID: "kube-other-w9",
	}}, m, ro, n)
	wantRefusedVNI(t, got, m, ro, `spec.workerID: "kube-other-w9" is not a node in this cluster`)
}

func TestReconcileROVS_KnownWorkerAttaches(t *testing.T) {
	m, ro := idsVPCMock(), rovs.NewMockROVSClient()
	var opts rovs.AttachOptions
	ro.AttachVNIFn = func(_ context.Context, o rovs.AttachOptions) (*rovs.NetworkAttachment, error) {
		opts = o
		return &rovs.NetworkAttachment{VNIID: o.VNIID, WorkerID: o.WorkerID}, nil
	}
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "10.0.0.5", Labels: map[string]string{idcheck.WorkerIDLabel: "kube-abc-w1"}}}
	got := reconcileVNIIDs(t, rovs.ModeROVS, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{
		SubnetID: "sub-ours", VLANID: 250, WorkerID: "kube-abc-w1", SecurityGroupIDs: []string{"sg-ok"},
	}}, m, ro, n)
	if got.Status.SyncStatus != "Synced" {
		t.Fatalf("SyncStatus = %q (%s), want Synced", got.Status.SyncStatus, got.Status.Message)
	}
	if ro.CallCount("AttachVNI") != 1 || opts.WorkerID != "kube-abc-w1" {
		t.Errorf("AttachVNI calls = %d, WorkerID = %q; want one pinned attach to kube-abc-w1", ro.CallCount("AttachVNI"), opts.WorkerID)
	}
}

func TestReconcile_RYO_TagUsesOperatorClusterID(t *testing.T) {
	m := idsVPCMock()
	var opts vpc.CreateVNIOptions
	m.CreateVNIFn = func(_ context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
		opts = o
		return &vpc.VNI{ID: "vni-1", MACAddress: "02:00:00:00:00:01", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.0.0.5"}}, nil
	}
	got := reconcileVNIIDs(t, rovs.ModeUnmanaged, &v1alpha1.VirtualNetworkInterface{Spec: v1alpha1.VNISpec{SubnetID: "sub-ours"}}, m, nil)
	if got.Status.SyncStatus != "Synced" {
		t.Fatalf("SyncStatus = %q (%s), want Synced", got.Status.SyncStatus, got.Status.Message)
	}
	if opts.ClusterID != "cluster-abc" {
		t.Errorf("CreateVNIOptions.ClusterID = %q, want cluster-abc", opts.ClusterID)
	}
}

func TestDelete_SkipsChecks(t *testing.T) {
	for _, mode := range []rovs.ClusterMode{rovs.ModeUnmanaged, rovs.ModeROVS} {
		t.Run(string(mode), func(t *testing.T) {
			m, ro := idsVPCMock(), rovs.NewMockROVSClient()
			now := metav1.Now()
			vni := &v1alpha1.VirtualNetworkInterface{
				ObjectMeta: metav1.ObjectMeta{Finalizers: []string{"vpc.rovs.ibm.com/vni-protection"}, DeletionTimestamp: &now},
				Spec:       v1alpha1.VNISpec{SubnetID: "sub-other", SecurityGroupIDs: []string{"sg-x"}, ClusterID: "cluster-other", WorkerID: "kube-other-w9"},
				Status:     v1alpha1.VNIStatus{VNIID: "vni-live", Attached: true},
			}
			reconcileVNIIDs(t, mode, vni, m, ro)
			if m.Calls["DeleteVNI"] != 1 {
				t.Errorf("DeleteVNI called %d times, want 1", m.Calls["DeleteVNI"])
			}
			if m.Calls["GetSubnet"] != 0 || m.Calls["GetSecurityGroup"] != 0 {
				t.Errorf("delete must not run checks: %v", m.Calls)
			}
		})
	}
}

// A ROVS VNI refused once and then fixed must end Ready=True, not keep the
// refusal's Ready=False.
func TestReconcileROVS_RefusedThenFixedIsReady(t *testing.T) {
	m, ro := idsVPCMock(), rovs.NewMockROVSClient()
	scheme := newTestScheme()
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vni", Namespace: "default"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-other", VLANID: 250},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vni).WithStatusSubresource(vni).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, VPC: m, ROVS: ro, ClusterID: "cluster-abc", Mode: rovs.ModeROVS,
		IDs: &idcheck.Checker{VPC: m, Nodes: cl, VPCID: idsVPC, Zone: idsZone, ResourceGroupID: "rg-ours", ClusterID: "cluster-abc"},
	}
	key := types.NamespacedName{Name: "test-vni", Namespace: "default"}
	reconcile := func() *v1alpha1.VirtualNetworkInterface {
		t.Helper()
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatalf("Reconcile() error = %v", err)
		}
		got := &v1alpha1.VirtualNetworkInterface{}
		if err := cl.Get(context.Background(), key, got); err != nil {
			t.Fatalf("get: %v", err)
		}
		return got
	}

	got := reconcile()
	if c := meta.FindStatusCondition(got.Status.Conditions, "Ready"); c == nil || c.Reason != "RefusedReference" {
		t.Fatalf("first reconcile: Ready = %+v, want RefusedReference", c)
	}
	got.Spec.SubnetID = "sub-ours"
	if err := cl.Update(context.Background(), got); err != nil {
		t.Fatalf("update spec: %v", err)
	}

	got = reconcile()
	if got.Status.SyncStatus != "Synced" {
		t.Fatalf("SyncStatus = %q (%s), want Synced", got.Status.SyncStatus, got.Status.Message)
	}
	c := meta.FindStatusCondition(got.Status.Conditions, "Ready")
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != "Synced" {
		t.Errorf("Ready = %+v, want True/Synced", c)
	}
}
