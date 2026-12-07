package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// TestReconcile_SuccessClearsStaleErrorMessage verifies that status.message
// does not keep the error from a failed reconcile once a later one succeeds.
func TestReconcile_SuccessClearsStaleErrorMessage(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("msg-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	lookupFails := true
	mockVPC := vpc.NewMockClient()
	mockVPC.GetVNIByNameFn = func(ctx context.Context, name string) (*vpc.VNI, error) {
		if lookupFails {
			return nil, fmt.Errorf("vpc api unavailable")
		}
		return nil, nil
	}
	uplinkVNIMock(mockVPC)
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "msg-vng", Namespace: "default"}}
	get := func() *v1alpha1.VPCNetworkGateway {
		got := &v1alpha1.VPCNetworkGateway{}
		if err := fakeClient.Get(context.Background(), req.NamespacedName, got); err != nil {
			t.Fatalf("get gateway: %v", err)
		}
		return got
	}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("first Reconcile() error = %v", err)
	}
	failed := get()
	if failed.Status.Phase != "Error" || !strings.Contains(failed.Status.Message, "vpc api unavailable") {
		t.Fatalf("setup: expected Error phase carrying the failure, got phase %q message %q", failed.Status.Phase, failed.Status.Message)
	}

	lookupFails = false
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second Reconcile() error = %v", err)
	}
	recovered := get()
	if recovered.Status.Phase == "Error" {
		t.Fatalf("setup: expected the second reconcile to leave the Error phase, got %q", recovered.Status.Phase)
	}
	if strings.Contains(recovered.Status.Message, "vpc api unavailable") {
		t.Errorf("status.message still holds the old error after a successful reconcile: %q", recovered.Status.Message)
	}
}
