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
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// adoptHarness reconciles a gateway whose status holds no IDs, as after a
// create that succeeded but whose status write was lost.
func adoptHarness(t *testing.T, vng *v1alpha1.VPCNetworkGateway, mockVPC *vpc.MockClient) (*Reconciler, *v1alpha1.VPCNetworkGateway) {
	t.Helper()
	scheme := newTestScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}
	return r, vng
}

func reconcileAndGet(t *testing.T, r *Reconciler, vng *v1alpha1.VPCNetworkGateway) (*v1alpha1.VPCNetworkGateway, error) {
	t.Helper()
	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: vng.Name, Namespace: vng.Namespace},
	})
	updated := &v1alpha1.VPCNetworkGateway{}
	if gerr := r.Get(context.Background(), types.NamespacedName{Name: vng.Name, Namespace: vng.Namespace}, updated); gerr != nil {
		t.Fatalf("get gateway: %v", gerr)
	}
	return updated, err
}

func uplinkVNIMock(mockVPC *vpc.MockClient) {
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-new", MACAddress: "fa:16:3e:00:00:99", PrimaryIP: vpc.ReservedIP{Address: "10.240.9.9"}}, nil
	}
}

func TestReconcile_WithUplink_AdoptsExistingFloatingIPByName(t *testing.T) {
	vng := makeVNG("adopt-fip", "default", &v1alpha1.UplinkSpec{
		Network:    "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true},
	})
	fipName := network.VPCName("cluster-abc", "ng-fip", vng.Namespace, vng.Name)

	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{
			{ID: "fip-other", Name: fipName + "-x", Address: "1.1.1.1"},
			{ID: "fip-existing", Name: fipName, Address: "52.116.1.77", Target: "vni-new"},
		}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, err := reconcileAndGet(t, r, vng)
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if n := mockVPC.CallCount("CreateFloatingIP"); n != 0 {
		t.Errorf("CreateFloatingIP must not be called when the named FIP exists, got %d calls", n)
	}
	if updated.Status.FloatingIPID != "fip-existing" || updated.Status.FloatingIP != "52.116.1.77" {
		t.Errorf("expected FIP fip-existing/52.116.1.77 adopted, got %q/%q", updated.Status.FloatingIPID, updated.Status.FloatingIP)
	}
}

func TestReconcile_WithUplink_FloatingIPLookupErrorDoesNotCreate(t *testing.T) {
	vng := makeVNG("fip-lookup-err", "default", &v1alpha1.UplinkSpec{
		Network:    "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true},
	})
	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, _ := reconcileAndGet(t, r, vng)

	if n := mockVPC.CallCount("CreateFloatingIP"); n != 0 {
		t.Errorf("CreateFloatingIP must not be called when the lookup failed, got %d calls", n)
	}
	if updated.Status.FloatingIPID != "" {
		t.Errorf("expected no FIP recorded, got %q", updated.Status.FloatingIPID)
	}
}

func TestReconcile_WithUplink_AdoptsExistingUplinkVNIByName(t *testing.T) {
	vng := makeVNG("adopt-vni", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	vniName := network.VPCName("cluster-abc", "ng", vng.Namespace, vng.Name)

	mockVPC := vpc.NewMockClient()
	mockVPC.GetVNIByNameFn = func(ctx context.Context, name string) (*vpc.VNI, error) {
		if name != vniName {
			return nil, nil
		}
		return &vpc.VNI{ID: "vni-existing", SubnetID: "subnet-test-1", MACAddress: "fa:16:3e:aa:aa:aa", PrimaryIP: vpc.ReservedIP{Address: "10.240.7.7"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, err := reconcileAndGet(t, r, vng)
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if n := mockVPC.CallCount("CreateVNI"); n != 0 {
		t.Errorf("CreateVNI must not be called when the named VNI exists, got %d calls", n)
	}
	if updated.Status.UplinkVNIID != "vni-existing" || updated.Status.UplinkMAC != "fa:16:3e:aa:aa:aa" || updated.Status.UplinkIP != "10.240.7.7" {
		t.Errorf("expected VNI adopted with MAC and IP, got %q/%q/%q", updated.Status.UplinkVNIID, updated.Status.UplinkMAC, updated.Status.UplinkIP)
	}
}

func TestReconcile_WithUplink_UplinkVNILookupErrorDoesNotCreate(t *testing.T) {
	vng := makeVNG("vni-lookup-err", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.GetVNIByNameFn = func(ctx context.Context, name string) (*vpc.VNI, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, err := reconcileAndGet(t, r, vng)

	if err == nil && updated.Status.UplinkVNIID != "" {
		t.Errorf("expected no VNI recorded, got %q", updated.Status.UplinkVNIID)
	}
	if n := mockVPC.CallCount("CreateVNI"); n != 0 {
		t.Errorf("CreateVNI must not be called when the lookup failed, got %d calls", n)
	}
}

func parGatewayWithState(name string) *v1alpha1.VPCNetworkGateway {
	vng := makeVNG(name, "default", &v1alpha1.UplinkSpec{
		Network:            "uplink-net",
		PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, PrefixLength: 32},
	})
	vng.Status.PublicAddressRangeID = "par-001"
	vng.Status.PublicAddressRangeCIDR = "52.116.10.0/32"
	return vng
}

func TestReconcile_WithUplink_AdoptsExistingIngressRoutingTableByName(t *testing.T) {
	vng := parGatewayWithState("adopt-rt")
	rtName := network.VPCName("cluster-abc", "ng-ingress", vng.Namespace, vng.Name)

	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.ListRoutingTablesFn = func(ctx context.Context, vpcID string) ([]vpc.RoutingTable, error) {
		return []vpc.RoutingTable{
			{ID: "rt-default", Name: "default", IsDefault: true},
			{ID: "rt-existing", Name: rtName, RouteInternetIngress: true},
		}, nil
	}
	mockVPC.ListRoutesFn = emptyRouteListMock()
	mockVPC.CreateRouteFn = func(ctx context.Context, vpcID, routingTableID string, opts vpc.CreateRouteOptions) (*vpc.Route, error) {
		return &vpc.Route{ID: "route-1", Destination: opts.Destination}, nil
	}

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, err := reconcileAndGet(t, r, vng)
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if n := mockVPC.CallCount("CreateRoutingTable"); n != 0 {
		t.Errorf("CreateRoutingTable must not be called when the named table exists, got %d calls", n)
	}
	if updated.Status.IngressRoutingTableID != "rt-existing" {
		t.Errorf("expected IngressRoutingTableID='rt-existing', got %q", updated.Status.IngressRoutingTableID)
	}
}

func TestReconcile_WithUplink_IngressRoutingTableLookupErrorDoesNotCreate(t *testing.T) {
	vng := parGatewayWithState("rt-lookup-err")
	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.ListRoutingTablesFn = func(ctx context.Context, vpcID string) ([]vpc.RoutingTable, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, _ := reconcileAndGet(t, r, vng)

	if n := mockVPC.CallCount("CreateRoutingTable"); n != 0 {
		t.Errorf("CreateRoutingTable must not be called when the lookup failed, got %d calls", n)
	}
	if updated.Status.IngressRoutingTableID != "" {
		t.Errorf("expected no routing table recorded, got %q", updated.Status.IngressRoutingTableID)
	}
}

func TestReconcile_WithUplink_FloatingIPBoundElsewhereIsNotAdopted(t *testing.T) {
	vng := makeVNG("conflict-fip", "default", &v1alpha1.UplinkSpec{
		Network:    "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true},
	})
	fipName := network.VPCName("cluster-abc", "ng-fip", vng.Namespace, vng.Name)

	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "fip-foreign", Name: fipName, Address: "52.116.1.50", Target: "vni-someone-else"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, _ := reconcileAndGet(t, r, vng)

	if updated.Status.FloatingIPID != "" {
		t.Errorf("a FIP bound to another VNI must not be adopted, got %q", updated.Status.FloatingIPID)
	}
	if n := mockVPC.CallCount("CreateFloatingIP"); n != 0 {
		t.Errorf("CreateFloatingIP must not be called on a name conflict, got %d calls", n)
	}
	if !strings.Contains(updated.Status.Message, "name conflict") {
		t.Errorf("expected a name conflict message, got %q", updated.Status.Message)
	}
}

func TestReconcile_WithUplink_AdoptsUnboundFloatingIP(t *testing.T) {
	vng := makeVNG("unbound-fip", "default", &v1alpha1.UplinkSpec{
		Network:    "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true},
	})
	fipName := network.VPCName("cluster-abc", "ng-fip", vng.Namespace, vng.Name)

	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "fip-unbound", Name: fipName, Address: "52.116.1.60"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, _ := reconcileAndGet(t, r, vng)

	if updated.Status.FloatingIPID != "fip-unbound" {
		t.Errorf("an unbound FIP with our name is ours from an interrupted create, got %q", updated.Status.FloatingIPID)
	}
}

func TestReconcile_WithUplink_UplinkVNIInOtherSubnetIsNotAdopted(t *testing.T) {
	vng := makeVNG("conflict-vni", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.GetVNIByNameFn = func(ctx context.Context, name string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-foreign", SubnetID: "subnet-elsewhere", MACAddress: "fa:16:3e:bb:bb:bb", PrimaryIP: vpc.ReservedIP{Address: "10.9.9.9"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, _ := reconcileAndGet(t, r, vng)

	if updated.Status.UplinkVNIID != "" {
		t.Errorf("a VNI in another subnet must not be adopted, got %q", updated.Status.UplinkVNIID)
	}
	if n := mockVPC.CallCount("CreateVNI"); n != 0 {
		t.Errorf("CreateVNI must not be called on a name conflict, got %d calls", n)
	}
	if !strings.Contains(updated.Status.Message, "name conflict") {
		t.Errorf("expected a name conflict message, got %q", updated.Status.Message)
	}
}

func TestReconcile_WithUplink_NonIngressRoutingTableIsNotAdopted(t *testing.T) {
	vng := parGatewayWithState("conflict-rt")
	rtName := network.VPCName("cluster-abc", "ng-ingress", vng.Namespace, vng.Name)

	mockVPC := vpc.NewMockClient()
	uplinkVNIMock(mockVPC)
	mockVPC.ListRoutingTablesFn = func(ctx context.Context, vpcID string) ([]vpc.RoutingTable, error) {
		return []vpc.RoutingTable{
			{ID: "rt-default", Name: "default", IsDefault: true},
			{ID: "rt-foreign", Name: rtName, RouteInternetIngress: false},
		}, nil
	}
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r, vng := adoptHarness(t, vng, mockVPC)
	updated, _ := reconcileAndGet(t, r, vng)

	if updated.Status.IngressRoutingTableID != "" {
		t.Errorf("a non-ingress table must not be adopted, got %q", updated.Status.IngressRoutingTableID)
	}
	if n := mockVPC.CallCount("CreateRoutingTable"); n != 0 {
		t.Errorf("CreateRoutingTable must not be called on a name conflict, got %d calls", n)
	}
	if !strings.Contains(updated.Status.Message, "name conflict") {
		t.Errorf("expected a name conflict message, got %q", updated.Status.Message)
	}
}
