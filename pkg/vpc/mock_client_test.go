package vpc_test

import (
	"context"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestMockClient_CreateVLANAttachmentForExistingVNI_TracksCall(t *testing.T) {
	m := vpc.NewMockClient()
	m.CreateVLANAttachmentForExistingVNIFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return &vpc.VMAttachmentResult{
			AttachmentID: "att-123",
			BMServerID:   opts.BMServerID,
			VNI:          vpc.VNI{ID: opts.VNIID},
		}, nil
	}

	result, err := m.CreateVLANAttachmentForExistingVNI(context.Background(), vpc.CreateVLANAttachmentForExistingVNIOptions{
		BMServerID: "bm-1",
		Name:       "test-att",
		VLANID:     100,
		VNIID:      "vni-existing-1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.AttachmentID != "att-123" {
		t.Errorf("expected AttachmentID att-123, got %s", result.AttachmentID)
	}
	if result.VNI.ID != "vni-existing-1" {
		t.Errorf("expected VNI.ID vni-existing-1, got %s", result.VNI.ID)
	}
	if m.CallCount("CreateVLANAttachmentForExistingVNI") != 1 {
		t.Errorf("expected 1 call, got %d", m.CallCount("CreateVLANAttachmentForExistingVNI"))
	}
}

func TestMockClient_CreateVLANAttachmentForExistingVNI_NotConfigured(t *testing.T) {
	m := vpc.NewMockClient()
	_, err := m.CreateVLANAttachmentForExistingVNI(context.Background(), vpc.CreateVLANAttachmentForExistingVNIOptions{})
	if err == nil {
		t.Error("expected error when Fn not configured")
	}
}
