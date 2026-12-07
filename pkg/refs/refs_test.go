package refs

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	return s
}

// TestResolveSubnetID_ReturnsIDFromReferencedCR verifies a VPCSubnet CR name is
// resolved to the VPC subnet ID recorded in its status — the whole point of the
// ref fields. Previously the reconcilers passed the CR *name* straight to the
// VPC API as if it were an ID.
func TestResolveSubnetID_ReturnsIDFromReferencedCR(t *testing.T) {
	scheme := testScheme(t)
	subnet := &v1alpha1.VPCSubnet{
		ObjectMeta: metav1.ObjectMeta{Name: "my-subnet", Namespace: "ns1"},
		Status:     v1alpha1.VPCSubnetStatus{SubnetID: "02d7-real-subnet-id"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(subnet).Build()

	got, err := ResolveSubnetID(context.Background(), c, "ns1", "my-subnet")
	if err != nil {
		t.Fatalf("ResolveSubnetID() error = %v", err)
	}
	if got != "02d7-real-subnet-id" {
		t.Errorf("expected the VPC subnet ID from status, got %q", got)
	}
}

// TestResolveSubnetID_NotYetProvisioned verifies a referenced subnet that has
// no VPC ID yet reports ErrNotReady, so the caller can requeue rather than
// send an empty or bogus id to the VPC API.
func TestResolveSubnetID_NotYetProvisioned(t *testing.T) {
	scheme := testScheme(t)
	subnet := &v1alpha1.VPCSubnet{
		ObjectMeta: metav1.ObjectMeta{Name: "pending-subnet", Namespace: "ns1"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(subnet).Build()

	if _, err := ResolveSubnetID(context.Background(), c, "ns1", "pending-subnet"); !errors.Is(err, ErrNotReady) {
		t.Errorf("expected ErrNotReady for an unprovisioned subnet, got %v", err)
	}
}

// TestResolveSubnetID_MissingCR verifies a dangling reference surfaces an error
// instead of silently passing the name through to the VPC API.
func TestResolveSubnetID_MissingCR(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()

	if _, err := ResolveSubnetID(context.Background(), c, "ns1", "does-not-exist"); err == nil {
		t.Error("expected an error for a reference to a non-existent VPCSubnet, got nil")
	}
}

// TestResolveVNIID_ReturnsIDFromReferencedCR is the FloatingIP equivalent:
// spec.vniRef names a VirtualNetworkInterface CR, not a VPC VNI id.
func TestResolveVNIID_ReturnsIDFromReferencedCR(t *testing.T) {
	scheme := testScheme(t)
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "my-vni", Namespace: "ns1"},
		Status:     v1alpha1.VNIStatus{VNIID: "02d7-real-vni-id"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vni).Build()

	got, err := ResolveVNIID(context.Background(), c, "ns1", "my-vni")
	if err != nil {
		t.Fatalf("ResolveVNIID() error = %v", err)
	}
	if got != "02d7-real-vni-id" {
		t.Errorf("expected the VPC VNI ID from status, got %q", got)
	}
}

// TestResolveVNIID_NotYetProvisioned mirrors the subnet case.
func TestResolveVNIID_NotYetProvisioned(t *testing.T) {
	scheme := testScheme(t)
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "pending-vni", Namespace: "ns1"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vni).Build()

	if _, err := ResolveVNIID(context.Background(), c, "ns1", "pending-vni"); !errors.Is(err, ErrNotReady) {
		t.Errorf("expected ErrNotReady for an unprovisioned VNI, got %v", err)
	}
}

// TestResolveSubnetID_AcceptsARawVPCID keeps the operator's own callers working.
// network/helpers.go and vpcvm/reconciler.go put a resolved VPC id into the ref
// field (it is Required+MinLength=1, so they must set something), so a value
// that already looks like a VPC id must pass through rather than be looked up
// as a CR name.
func TestResolveSubnetID_AcceptsARawVPCID(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()

	got, err := ResolveSubnetID(context.Background(), c, "ns1", "02d7-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	if err != nil {
		t.Fatalf("ResolveSubnetID() error = %v", err)
	}
	if got != "02d7-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Errorf("expected a raw VPC id to pass through, got %q", got)
	}
}
