package network

import (
	"context"
	"fmt"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestEnsureVPCSubnet_ListErrorDoesNotCreate(t *testing.T) {
	obj := makeTestObj("flaky-cudn", map[string]string{annotations.CIDR: "10.240.0.0/24"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(newTestScheme()).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		t.Error("CreateSubnet must not be called when the lookup fails")
		return nil, fmt.Errorf("should not be called")
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err == nil {
		t.Error("expected the lookup error to be returned so the reconcile is retried")
	}
	if created {
		t.Error("expected created=false when the lookup failed")
	}
	if n := mockVPC.CallCount("CreateSubnet"); n != 0 {
		t.Errorf("expected CreateSubnet not called, got %d calls", n)
	}
}

func TestTruncateVPCName_LongNamesDifferingPastLimitStayDistinct(t *testing.T) {
	prefix := "rovs-cluster-abc-ng-tenant-with-a-very-long-namespace-name-and-"
	a := TruncateVPCName(prefix + "gateway-one-fip")
	b := TruncateVPCName(prefix + "gateway-two-fip")
	if a == b {
		t.Errorf("names differing only past the limit must stay distinct, both became %q", a)
	}
	if len(a) > 63 || len(b) > 63 {
		t.Errorf("truncated names must fit 63 characters, got %d and %d", len(a), len(b))
	}
}
