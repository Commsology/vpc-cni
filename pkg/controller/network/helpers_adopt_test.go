package network

import (
	"context"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestEnsureVLANAttachments_AdoptsExistingAttachmentByName(t *testing.T) {
	obj := makeTestObj("test-cudn", map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	})
	node := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	fakeClient := fake.NewClientBuilder().
		WithScheme(newTestScheme()).
		WithObjects(obj, node).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		if bmServerID != "server-1" {
			t.Errorf("expected lookup on server-1, got %q", bmServerID)
		}
		return []vpc.VLANAttachment{
			{ID: "vla-other", Name: NetworkAttachmentName("cluster-abc", "", "other", 100)},
			{ID: "vla-existing", Name: NetworkAttachmentName("cluster-abc", "", "test-cudn", 100), VLANID: 100},
		}, nil
	}

	if err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123"); err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called when the named attachment exists, got %d calls", n)
	}
	updated := makeTestObj("test-cudn", nil)
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-cudn"}, updated); err != nil {
		t.Fatalf("get object: %v", err)
	}
	got := ParseAttachments(updated.GetAnnotations()[annotations.VLANAttachments])
	if got["bm-node-1"] != "vla-existing" {
		t.Errorf("expected bm-node-1 mapped to 'vla-existing', got %q", got["bm-node-1"])
	}
}

func TestEnsureVLANAttachments_LookupErrorDoesNotCreate(t *testing.T) {
	obj := makeTestObj("test-cudn", map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	})
	node := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	fakeClient := fake.NewClientBuilder().
		WithScheme(newTestScheme()).
		WithObjects(obj, node).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}

	if err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123"); err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called when the lookup failed, got %d calls", n)
	}
	updated := makeTestObj("test-cudn", nil)
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-cudn"}, updated); err != nil {
		t.Fatalf("get object: %v", err)
	}
	if got := ParseAttachments(updated.GetAnnotations()[annotations.VLANAttachments]); len(got) != 0 {
		t.Errorf("expected no attachment recorded, got %v", got)
	}
}

func TestEnsureVLANAttachments_UDNAttachmentNameIncludesNamespace(t *testing.T) {
	obj := makeTestObj("test-udn", map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	})
	obj.SetNamespace("tenant-a")
	node := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	fakeClient := fake.NewClientBuilder().
		WithScheme(newTestScheme()).
		WithObjects(obj, node).
		Build()

	var createdName string
	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		createdName = opts.Name
		return &vpc.VLANAttachment{ID: "vla-1", Name: opts.Name}, nil
	}

	if err := ensureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "ns"); err != nil {
		t.Fatalf("ensureVLANAttachments() error = %v", err)
	}
	if createdName != NetworkAttachmentName("cluster-abc", "tenant-a", "test-udn", 100) {
		t.Errorf("expected namespace in the attachment name, got %q", createdName)
	}
}

func TestEnsureVLANAttachments_AttachmentWithOtherVLANIsNotAdopted(t *testing.T) {
	obj := makeTestObj("test-cudn", map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	})
	node := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	fakeClient := fake.NewClientBuilder().
		WithScheme(newTestScheme()).
		WithObjects(obj, node).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{{ID: "vla-foreign", Name: NetworkAttachmentName("cluster-abc", "", "test-cudn", 100), VLANID: 200}}, nil
	}

	if err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123"); err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called on a name conflict, got %d calls", n)
	}
	updated := makeTestObj("test-cudn", nil)
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-cudn"}, updated); err != nil {
		t.Fatalf("get object: %v", err)
	}
	if got := ParseAttachments(updated.GetAnnotations()[annotations.VLANAttachments]); len(got) != 0 {
		t.Errorf("expected no attachment recorded, got %v", got)
	}
}
