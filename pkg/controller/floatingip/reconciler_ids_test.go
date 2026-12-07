package floatingip

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// vniElsewhere answers VNI reads with a VNI on a subnet in another VPC.
func vniElsewhere() *vpc.MockClient {
	m := vpc.NewMockClient()
	m.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: id, SubnetID: "sub-other"}, nil
	}
	m.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: id, VPCID: "r010-other", Zone: "z"}, nil
	}
	return m
}

func withIDs(r *Reconciler, m *vpc.MockClient) {
	r.IDs = &idcheck.Checker{VPC: m, Nodes: r.Client, VPCID: "r010-ours", Zone: "z", ResourceGroupID: "rg-ours", ClusterID: testCluster}
}

func wantRefusedFIP(t *testing.T, got *v1alpha1.FloatingIP, msg string) {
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
}

func TestReconcile_FloatingIPVNIInOtherVPCFails(t *testing.T) {
	m := vniElsewhere()
	r, _, get := newReconciler(t, m, unrecorded(""))
	withIDs(r, m)
	reconcileOnce(t, r)

	wantRefusedFIP(t, get(), `spec.vniID: network interface "vni-123" is not in this cluster's VPC`)
	for _, call := range []string{"CreateFloatingIP", "ListFloatingIPs", "UpdateFloatingIP", "DeleteFloatingIP"} {
		if m.Calls[call] != 0 {
			t.Errorf("%s called %d times, want 0", call, m.Calls[call])
		}
	}
}

// A floating IP that already exists and now names a foreign VNI keeps its
// recorded identity: the resource shows Failed and nothing in VPC changes.
func TestReconcile_ExistingFloatingIPWithForeignVNIKeepsIt(t *testing.T) {
	m := vniElsewhere()
	fip := unrecorded("")
	fip.Finalizers = []string{"vpc.rovs.ibm.com/fip-protection"}
	fip.Status = v1alpha1.FloatingIPStatus{FIPID: "fip-live", Address: "1.2.3.4", SyncStatus: "Synced"}
	r, _, get := newReconciler(t, m, fip)
	withIDs(r, m)
	reconcileOnce(t, r)

	got := get()
	wantRefusedFIP(t, got, `spec.vniID: network interface "vni-123" is not in this cluster's VPC`)
	if got.Status.FIPID != "fip-live" {
		t.Errorf("FIPID = %q, want fip-live kept", got.Status.FIPID)
	}
	for _, call := range []string{"CreateFloatingIP", "UpdateFloatingIP", "DeleteFloatingIP"} {
		if m.Calls[call] != 0 {
			t.Errorf("%s called %d times, want 0", call, m.Calls[call])
		}
	}
}
