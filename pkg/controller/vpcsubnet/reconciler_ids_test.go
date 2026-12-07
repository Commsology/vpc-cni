package vpcsubnet

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	idsVPC  = "vpc-123"
	idsZone = "us-south-1"
)

func idsSpec() v1alpha1.VPCSubnetSpec {
	return v1alpha1.VPCSubnetSpec{VPCID: idsVPC, Zone: idsZone, IPv4CIDRBlock: "10.240.0.0/24"}
}

// reconcileIDs reconciles one VPCSubnet with an ID checker for vpc-123 /
// rg-ours / cluster-abc and returns the result and the stored object.
func reconcileIDs(t *testing.T, subnet *v1alpha1.VPCSubnet, m *vpc.MockClient) (ctrl.Result, *v1alpha1.VPCSubnet) {
	t.Helper()
	scheme := newTestScheme()
	subnet.Name, subnet.Namespace = "test-subnet", "default"
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(subnet).WithStatusSubresource(subnet).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, VPC: m, ClusterID: "cluster-abc",
		IDs: &idcheck.Checker{VPC: m, Nodes: cl, VPCID: idsVPC, Zone: idsZone, ResourceGroupID: "rg-ours", ClusterID: "cluster-abc"},
	}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "test-subnet", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	got := &v1alpha1.VPCSubnet{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "test-subnet", Namespace: "default"}, got); err != nil {
		if subnet.DeletionTimestamp != nil {
			return res, nil
		}
		t.Fatalf("get VPCSubnet: %v", err)
	}
	return res, got
}

func wantRefusedSubnet(t *testing.T, got *v1alpha1.VPCSubnet, m *vpc.MockClient, msg string) {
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
	for _, call := range []string{"CreateSubnet", "ListSubnets", "DeleteSubnet"} {
		if m.Calls[call] != 0 {
			t.Errorf("%s called %d times, want 0", call, m.Calls[call])
		}
	}
}

func TestReconcile_VPCSubnetOtherVPCFails(t *testing.T) {
	m := vpc.NewMockClient()
	spec := idsSpec()
	spec.VPCID = "r010-other"
	_, got := reconcileIDs(t, &v1alpha1.VPCSubnet{Spec: spec}, m)
	wantRefusedSubnet(t, got, m, `spec.vpcID: "r010-other" is not this cluster's VPC`)
	if got.Status.LastSyncTime == nil {
		t.Error("LastSyncTime must be set on a refusal")
	}
}

func TestReconcile_VPCSubnetOtherResourceGroupFails(t *testing.T) {
	m := vpc.NewMockClient()
	spec := idsSpec()
	spec.ResourceGroupID = "rg-other"
	_, got := reconcileIDs(t, &v1alpha1.VPCSubnet{Spec: spec}, m)
	wantRefusedSubnet(t, got, m, `spec.resourceGroupID: "rg-other" is not this cluster's resource group ("rg-ours")`)
}

func TestReconcile_VPCSubnetOtherClusterIDFails(t *testing.T) {
	m := vpc.NewMockClient()
	spec := idsSpec()
	spec.ClusterID = "cluster-other"
	_, got := reconcileIDs(t, &v1alpha1.VPCSubnet{Spec: spec}, m)
	wantRefusedSubnet(t, got, m, `spec.clusterID: "cluster-other" is not this cluster's cluster ID ("cluster-abc")`)
}

func TestReconcile_VPCSubnetACLInOtherVPCFails(t *testing.T) {
	m := vpc.NewMockClient()
	m.GetNetworkACLFn = func(_ context.Context, id string) (*vpc.NetworkACL, error) {
		return &vpc.NetworkACL{ID: id, VPCID: "r010-other"}, nil
	}
	spec := idsSpec()
	spec.ACLID = "acl-x"
	_, got := reconcileIDs(t, &v1alpha1.VPCSubnet{Spec: spec}, m)
	wantRefusedSubnet(t, got, m, `spec.aclID: network ACL "acl-x" is not in this cluster's VPC`)
}

func TestReconcile_VPCSubnetTagUsesOperatorClusterID(t *testing.T) {
	m := vpc.NewMockClient()
	var opts vpc.CreateSubnetOptions
	m.CreateSubnetFn = func(_ context.Context, o vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		opts = o
		return &vpc.Subnet{ID: "subnet-1", Name: o.Name, CIDR: o.CIDR, Zone: o.Zone, Status: "available"}, nil
	}
	_, got := reconcileIDs(t, &v1alpha1.VPCSubnet{Spec: idsSpec()}, m)
	if got.Status.SyncStatus != "Synced" {
		t.Fatalf("SyncStatus = %q (%s), want Synced", got.Status.SyncStatus, got.Status.Message)
	}
	if opts.ClusterID != "cluster-abc" {
		t.Errorf("CreateSubnetOptions.ClusterID = %q, want cluster-abc", opts.ClusterID)
	}
}

func TestReconcile_TransientCheckErrorIsPending(t *testing.T) {
	m := vpc.NewMockClient()
	m.GetNetworkACLFn = func(_ context.Context, _ string) (*vpc.NetworkACL, error) {
		return nil, fmt.Errorf("VPC API GetNetworkACL: 500 Internal Server Error")
	}
	spec := idsSpec()
	spec.ACLID = "acl-1"
	res, got := reconcileIDs(t, &v1alpha1.VPCSubnet{Spec: spec}, m)
	if got.Status.SyncStatus != "Pending" {
		t.Errorf("SyncStatus = %q, want Pending", got.Status.SyncStatus)
	}
	if !strings.HasPrefix(got.Status.Message, "could not check spec.aclID:") {
		t.Errorf("Message = %q, want prefix %q", got.Status.Message, "could not check spec.aclID:")
	}
	if res.RequeueAfter != 30*time.Second {
		t.Errorf("RequeueAfter = %v, want 30s", res.RequeueAfter)
	}
	if m.Calls["CreateSubnet"] != 0 || m.Calls["ListSubnets"] != 0 {
		t.Errorf("no subnet lookup or create may run: %v", m.Calls)
	}
}

// A subnet that already exists and now breaks a rule is left as it is: the
// resource shows Failed and the operator neither re-reads nor deletes it.
func TestReconcile_ExistingVPCSubnetBreakingRuleKeepsSubnet(t *testing.T) {
	m := vpc.NewMockClient()
	spec := idsSpec()
	spec.VPCID = "r010-other"
	subnet := &v1alpha1.VPCSubnet{
		ObjectMeta: metav1.ObjectMeta{Finalizers: []string{"vpc.rovs.ibm.com/subnet-protection"}},
		Spec:       spec,
		Status:     v1alpha1.VPCSubnetStatus{SubnetID: "subnet-live", SyncStatus: "Synced"},
	}
	_, got := reconcileIDs(t, subnet, m)
	wantRefusedSubnet(t, got, m, `spec.vpcID: "r010-other" is not this cluster's VPC`)
	if got.Status.SubnetID != "subnet-live" {
		t.Errorf("SubnetID = %q, want subnet-live kept", got.Status.SubnetID)
	}
	if m.Calls["GetSubnet"] != 0 {
		t.Errorf("GetSubnet called %d times, want 0", m.Calls["GetSubnet"])
	}
}

func TestDelete_SkipsChecks(t *testing.T) {
	m := vpc.NewMockClient()
	m.DeleteSubnetFn = func(_ context.Context, _ string) error { return nil }
	spec := idsSpec()
	spec.VPCID = "r010-other"
	spec.ACLID = "acl-x"
	now := metav1.Now()
	subnet := &v1alpha1.VPCSubnet{
		ObjectMeta: metav1.ObjectMeta{Finalizers: []string{"vpc.rovs.ibm.com/subnet-protection"}, DeletionTimestamp: &now},
		Spec:       spec,
		Status:     v1alpha1.VPCSubnetStatus{SubnetID: "subnet-live"},
	}
	reconcileIDs(t, subnet, m)
	if m.Calls["DeleteSubnet"] != 1 {
		t.Errorf("DeleteSubnet called %d times, want 1", m.Calls["DeleteSubnet"])
	}
	if m.Calls["GetNetworkACL"] != 0 {
		t.Errorf("delete must not run checks; GetNetworkACL called %d times", m.Calls["GetNetworkACL"])
	}
}
