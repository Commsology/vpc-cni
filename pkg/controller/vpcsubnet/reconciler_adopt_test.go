package vpcsubnet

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

// reconcileUnrecorded reconciles a VPCSubnet whose status holds no ID, as
// after a create that succeeded but whose status write was lost.
func reconcileUnrecorded(t *testing.T, mockVPC *vpc.MockClient) *v1alpha1.VPCSubnet {
	t.Helper()
	scheme := newTestScheme()
	subnet := &v1alpha1.VPCSubnet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-subnet", Namespace: "default"},
		Spec: v1alpha1.VPCSubnetSpec{
			VPCID:         "vpc-123",
			Zone:          "us-south-1",
			IPv4CIDRBlock: "10.240.0.0/24",
			ClusterID:     "cluster-abc",
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(subnet).
		WithStatusSubresource(subnet).
		Build()
	r := &Reconciler{Client: fakeClient, Scheme: scheme, VPC: mockVPC, ClusterID: "cluster-abc"}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "test-subnet", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	updated := &v1alpha1.VPCSubnet{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-subnet", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get VPCSubnet: %v", err)
	}
	return updated
}

func TestReconcileNormal_AdoptsExistingSubnetByName(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
		if vpcID != "vpc-123" {
			t.Errorf("expected ListSubnets for vpc-123, got %q", vpcID)
		}
		return []vpc.Subnet{
			{ID: "subnet-other", Name: "other"},
			{ID: "subnet-existing", Name: network.VPCName("cluster-abc", "vsn", "default", "test-subnet"), CIDR: "10.240.0.0/24", Zone: "us-south-1", Status: "available"},
		}, nil
	}
	mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: subnetID, Name: network.VPCName("cluster-abc", "vsn", "default", "test-subnet"), CIDR: "10.240.0.0/24", Zone: "us-south-1", Status: "available"}, nil
	}

	updated := reconcileUnrecorded(t, mockVPC)

	if n := mockVPC.CallCount("CreateSubnet"); n != 0 {
		t.Errorf("CreateSubnet must not be called when the named subnet exists, got %d calls", n)
	}
	if updated.Status.SubnetID != "subnet-existing" {
		t.Errorf("expected SubnetID='subnet-existing', got %q", updated.Status.SubnetID)
	}
}

func TestReconcileNormal_SubnetLookupErrorDoesNotCreate(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}

	updated := reconcileUnrecorded(t, mockVPC)

	if n := mockVPC.CallCount("CreateSubnet"); n != 0 {
		t.Errorf("CreateSubnet must not be called when the lookup failed, got %d calls", n)
	}
	if updated.Status.SubnetID != "" {
		t.Errorf("expected no subnet recorded, got %q", updated.Status.SubnetID)
	}
}

func TestReconcileNormal_SubnetWithOtherCIDROrZoneIsNotAdopted(t *testing.T) {
	cases := map[string]vpc.Subnet{
		"cidr": {ID: "subnet-foreign", Name: network.VPCName("cluster-abc", "vsn", "default", "test-subnet"), CIDR: "10.99.0.0/24", Zone: "us-south-1"},
		"zone": {ID: "subnet-foreign", Name: network.VPCName("cluster-abc", "vsn", "default", "test-subnet"), CIDR: "10.240.0.0/24", Zone: "us-south-2"},
	}
	for name, existing := range cases {
		t.Run(name, func(t *testing.T) {
			mockVPC := vpc.NewMockClient()
			mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
				return []vpc.Subnet{existing}, nil
			}
			mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
				e := existing
				return &e, nil
			}

			updated := reconcileUnrecorded(t, mockVPC)

			if updated.Status.SubnetID != "" {
				t.Errorf("a subnet with a different %s must not be adopted, got %q", name, updated.Status.SubnetID)
			}
			if n := mockVPC.CallCount("CreateSubnet"); n != 0 {
				t.Errorf("CreateSubnet must not be called on a name conflict, got %d calls", n)
			}
			if !strings.Contains(updated.Status.Message, "name conflict") {
				t.Errorf("expected a name conflict message, got %q", updated.Status.Message)
			}
		})
	}
}
