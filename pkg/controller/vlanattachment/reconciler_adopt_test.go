package vlanattachment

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
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// reconcileUnrecorded reconciles a VLANAttachment whose status holds no ID, as
// after a create that succeeded but whose status write was lost.
func reconcileUnrecorded(t *testing.T, mockVPC *vpc.MockClient) *v1alpha1.VLANAttachment {
	t.Helper()
	scheme := newTestScheme()
	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vla", Namespace: "default"},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     100,
			SubnetID:   "subnet-123",
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
		Build()
	r := &Reconciler{Client: fakeClient, Scheme: scheme, VPC: mockVPC, ClusterID: "cluster-abc", Mode: rovs.ModeUnmanaged}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "test-vla", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	updated := &v1alpha1.VLANAttachment{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-vla", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get VLANAttachment: %v", err)
	}
	return updated
}

func TestReconcileNormal_AdoptsExistingAttachmentByName(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		if bmServerID != "bm-server-1" {
			t.Errorf("expected lookup on bm-server-1, got %q", bmServerID)
		}
		return []vpc.VLANAttachment{
			{ID: "att-other", Name: "other"},
			{ID: "att-existing", Name: network.VPCName("cluster-abc", "vla", "default", "test-vla"), VLANID: 100},
		}, nil
	}

	updated := reconcileUnrecorded(t, mockVPC)

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called when the named attachment exists, got %d calls", n)
	}
	if updated.Status.AttachmentID != "att-existing" || updated.Status.AttachmentStatus != "attached" {
		t.Errorf("expected att-existing/attached, got %q/%q", updated.Status.AttachmentID, updated.Status.AttachmentStatus)
	}
}

func TestReconcileNormal_AttachmentLookupErrorDoesNotCreate(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}

	updated := reconcileUnrecorded(t, mockVPC)

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called when the lookup failed, got %d calls", n)
	}
	if updated.Status.AttachmentID != "" {
		t.Errorf("expected no attachment recorded, got %q", updated.Status.AttachmentID)
	}
}

func TestReconcileNormal_AttachmentWithOtherVLANIsNotAdopted(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{{ID: "att-foreign", Name: network.VPCName("cluster-abc", "vla", "default", "test-vla"), VLANID: 200}}, nil
	}

	updated := reconcileUnrecorded(t, mockVPC)

	if updated.Status.AttachmentID != "" {
		t.Errorf("an attachment on another VLAN must not be adopted, got %q", updated.Status.AttachmentID)
	}
	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called on a name conflict, got %d calls", n)
	}
	if !strings.Contains(updated.Status.Message, "name conflict") {
		t.Errorf("expected a name conflict message, got %q", updated.Status.Message)
	}
}
