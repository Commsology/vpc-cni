package floatingip

import (
	"context"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// reconcileUnrecorded reconciles a FloatingIP whose status holds no ID, as
// after a create that succeeded but whose status write was lost.
func reconcileUnrecorded(t *testing.T, mockVPC *vpc.MockClient, specName string) *v1alpha1.FloatingIP {
	t.Helper()
	scheme := newTestScheme()
	fip := &v1alpha1.FloatingIP{
		ObjectMeta: metav1.ObjectMeta{Name: "test-fip", Namespace: "default"},
		Spec:       v1alpha1.FloatingIPSpec{Zone: "us-south-1", VNIID: "vni-123", Name: specName},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(fip).
		WithStatusSubresource(fip).
		Build()
	r := &Reconciler{Client: fakeClient, Scheme: scheme, VPC: mockVPC, ClusterID: "cluster-abc"}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "test-fip", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	updated := &v1alpha1.FloatingIP{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-fip", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get FloatingIP: %v", err)
	}
	return updated
}

func TestReconcileNormal_AdoptsExistingFloatingIPByName(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	generated := network.VPCName("cluster-abc", "fip", "default", "test-fip")
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{
			{ID: "fip-other", Name: "other", Address: "1.1.1.1"},
			{ID: "fip-existing", Name: generated, Address: "169.48.100.9", Target: "vni-123"},
		}, nil
	}

	updated := reconcileUnrecorded(t, mockVPC, "")

	if n := mockVPC.CallCount("CreateFloatingIP"); n != 0 {
		t.Errorf("CreateFloatingIP must not be called when the named FIP exists, got %d calls", n)
	}
	if updated.Status.FIPID != "fip-existing" || updated.Status.Address != "169.48.100.9" || updated.Status.TargetVNIID != "vni-123" {
		t.Errorf("expected existing FIP adopted, got %q/%q/%q", updated.Status.FIPID, updated.Status.Address, updated.Status.TargetVNIID)
	}
}

func TestReconcileNormal_FloatingIPLookupErrorDoesNotCreate(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}

	updated := reconcileUnrecorded(t, mockVPC, "my-fip")

	if n := mockVPC.CallCount("CreateFloatingIP"); n != 0 {
		t.Errorf("CreateFloatingIP must not be called when the lookup failed, got %d calls", n)
	}
	if updated.Status.FIPID != "" {
		t.Errorf("expected no FIP recorded, got %q", updated.Status.FIPID)
	}
}

func TestReconcileNormal_GeneratedFloatingIPNameIncludesNamespace(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{
			{ID: "fip-other-ns", Name: network.VPCName("cluster-abc", "fip", "other-ns", "test-fip"), Address: "1.1.1.1"},
		}, nil
	}
	mockVPC.CreateFloatingIPFn = func(ctx context.Context, opts vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-new", Name: opts.Name, Address: "2.2.2.2"}, nil
	}

	scheme := newTestScheme()
	fip := &v1alpha1.FloatingIP{
		ObjectMeta: metav1.ObjectMeta{Name: "test-fip", Namespace: "tenant-a"},
		Spec:       v1alpha1.FloatingIPSpec{Zone: "us-south-1", VNIID: "vni-123"},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fip).WithStatusSubresource(fip).Build()
	r := &Reconciler{Client: fakeClient, Scheme: scheme, VPC: mockVPC, ClusterID: "cluster-abc"}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "test-fip", Namespace: "tenant-a"}}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	updated := &v1alpha1.FloatingIP{}
	_ = fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-fip", Namespace: "tenant-a"}, updated)
	if updated.Status.FIPID != "fip-new" {
		t.Errorf("a FIP generated for another namespace must not be adopted; got FIPID %q", updated.Status.FIPID)
	}
}

func TestReconcileNormal_FloatingIPBoundElsewhereIsNotAdopted(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "fip-foreign", Name: "my-fip", Address: "1.1.1.1", Target: "vni-someone-else"}}, nil
	}

	updated := reconcileUnrecorded(t, mockVPC, "my-fip")

	if updated.Status.FIPID != "" {
		t.Errorf("a FIP bound to another VNI must not be adopted, got %q", updated.Status.FIPID)
	}
	if n := mockVPC.CallCount("CreateFloatingIP"); n != 0 {
		t.Errorf("CreateFloatingIP must not be called on a name conflict, got %d calls", n)
	}
	if !strings.Contains(updated.Status.Message, "name conflict") {
		t.Errorf("expected a name conflict message, got %q", updated.Status.Message)
	}
}
