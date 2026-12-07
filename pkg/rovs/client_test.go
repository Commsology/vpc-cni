package rovs

import (
	"context"
	"errors"
	"testing"
)

func TestNewClient_ReturnsStub(t *testing.T) {
	c, err := NewClient(ROVSClientConfig{ClusterID: "c-1"})
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}
	if c == nil {
		t.Fatal("NewClient returned nil client")
	}
	if c.IsAvailable(context.Background()) {
		t.Error("stub client from NewClient should report IsAvailable=false")
	}
}

func TestStubClient_AllMethodsReturnNotAvailable(t *testing.T) {
	c := NewStubClient("cluster-1")
	ctx := context.Background()

	if _, err := c.ListAttachments(ctx, "cluster-1"); !errors.Is(err, ErrROVSAPINotAvailable) {
		t.Errorf("ListAttachments: want ErrROVSAPINotAvailable, got %v", err)
	}
	if _, err := c.ListAttachmentsByWorker(ctx, "worker-1"); !errors.Is(err, ErrROVSAPINotAvailable) {
		t.Errorf("ListAttachmentsByWorker: want ErrROVSAPINotAvailable, got %v", err)
	}
	if _, err := c.AttachVNI(ctx, AttachOptions{VNIID: "v", VLANID: 10, ClusterID: "c"}); !errors.Is(err, ErrROVSAPINotAvailable) {
		t.Errorf("AttachVNI: want ErrROVSAPINotAvailable, got %v", err)
	}
	if err := c.DetachVNI(ctx, DetachOptions{VNIID: "v", ClusterID: "c"}); !errors.Is(err, ErrROVSAPINotAvailable) {
		t.Errorf("DetachVNI: want ErrROVSAPINotAvailable, got %v", err)
	}
	if c.IsAvailable(ctx) {
		t.Error("stub IsAvailable should be false")
	}
}
