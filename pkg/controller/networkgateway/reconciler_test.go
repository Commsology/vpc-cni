package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return s
}

// makeVNG constructs a minimal VPCNetworkGateway for tests.
func makeVNG(name, namespace string, uplink *v1alpha1.UplinkSpec) *v1alpha1.VPCNetworkGateway {
	return &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Uplink: uplink,
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
	}
}

// defaultRoutingTableMock returns a ListRoutingTablesFn that yields one default table.
func defaultRoutingTableMock(t *testing.T) func(ctx context.Context, vpcID string) ([]vpc.RoutingTable, error) {
	t.Helper()
	return func(ctx context.Context, vpcID string) ([]vpc.RoutingTable, error) {
		return []vpc.RoutingTable{
			{ID: "rt-default", Name: "default", IsDefault: true},
		}, nil
	}
}

// emptyRouteListMock returns a ListRoutesFn that yields no existing routes.
func emptyRouteListMock() func(ctx context.Context, vpcID, routingTableID string) ([]vpc.Route, error) {
	return func(ctx context.Context, vpcID, routingTableID string) ([]vpc.Route, error) {
		return []vpc.Route{}, nil
	}
}

// TestReconcile_WithUplink_CreatesVNI verifies that a first reconcile with an
// uplink spec calls VPC.CreateVNI and populates uplinkVNIID, uplinkMAC, and
// uplinkIP in status.
func TestReconcile_WithUplink_CreatesVNI(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("test-vng", "default", &v1alpha1.UplinkSpec{
		Network:   "uplink-net",
		VPCRoutes: []v1alpha1.VPCRouteSpec{},
	})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		if opts.OwnerKind != "networkgateway" {
			t.Errorf("expected OwnerKind 'networkgateway', got %q", opts.OwnerKind)
		}
		if opts.OwnerName != "test-vng" {
			t.Errorf("expected OwnerName 'test-vng', got %q", opts.OwnerName)
		}
		return &vpc.VNI{
			ID:         "vni-ng-001",
			MACAddress: "fa:16:3e:11:22:33",
			PrimaryIP: vpc.ReservedIP{
				ID:      "rip-ng-001",
				Address: "10.240.2.1",
			},
		}, nil
	}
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

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "test-vng", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	// Phase is Provisioning (pod creation comes in Task 11), so requeue after short interval
	if result.RequeueAfter == 0 {
		t.Error("expected non-zero requeue after")
	}

	if mockVPC.CallCount("CreateVNI") != 1 {
		t.Errorf("expected CreateVNI called once, got %d", mockVPC.CallCount("CreateVNI"))
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VPCNetworkGateway: %v", err)
	}

	if updated.Status.UplinkVNIID != "vni-ng-001" {
		t.Errorf("expected UplinkVNIID='vni-ng-001', got %q", updated.Status.UplinkVNIID)
	}
	if updated.Status.UplinkMAC != "fa:16:3e:11:22:33" {
		t.Errorf("expected UplinkMAC='fa:16:3e:11:22:33', got %q", updated.Status.UplinkMAC)
	}
	if updated.Status.UplinkIP != "10.240.2.1" {
		t.Errorf("expected UplinkIP='10.240.2.1', got %q", updated.Status.UplinkIP)
	}
	if updated.Status.Phase != "Provisioning" {
		t.Errorf("expected Phase='Provisioning', got %q", updated.Status.Phase)
	}
}

// TestReconcile_WithUplink_FloatingIP verifies that CreateFloatingIP is called
// when spec.uplink.floatingIP is set with Enabled=true, and that FloatingIPID
// and FloatingIP are populated in status.
func TestReconcile_WithUplink_FloatingIP(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("fip-vng", "default", &v1alpha1.UplinkSpec{
		Network: "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{
			Enabled: true,
		},
	})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{
			ID:         "vni-fip-001",
			MACAddress: "fa:16:3e:aa:bb:cc",
			PrimaryIP:  vpc.ReservedIP{ID: "rip-fip-001", Address: "10.240.2.5"},
		}, nil
	}
	mockVPC.CreateFloatingIPFn = func(ctx context.Context, opts vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		if opts.VNIID != "vni-fip-001" {
			t.Errorf("expected VNIID='vni-fip-001', got %q", opts.VNIID)
		}
		if opts.OwnerKind != "networkgateway" {
			t.Errorf("expected OwnerKind='networkgateway', got %q", opts.OwnerKind)
		}
		if opts.OwnerName != "fip-vng" {
			t.Errorf("expected OwnerName='fip-vng', got %q", opts.OwnerName)
		}
		return &vpc.FloatingIP{
			ID:      "fip-001",
			Address: "52.116.1.100",
		}, nil
	}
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

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "fip-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateFloatingIP") != 1 {
		t.Errorf("expected CreateFloatingIP called once, got %d", mockVPC.CallCount("CreateFloatingIP"))
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "fip-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VPCNetworkGateway: %v", err)
	}

	if updated.Status.FloatingIPID != "fip-001" {
		t.Errorf("expected FloatingIPID='fip-001', got %q", updated.Status.FloatingIPID)
	}
	if updated.Status.FloatingIP != "52.116.1.100" {
		t.Errorf("expected FloatingIP='52.116.1.100', got %q", updated.Status.FloatingIP)
	}
}

// TestReconcile_WithUplink_VPCRoutes verifies that CreateRoute is called once
// for each route in spec.uplink.vpcRoutes and that VPCRouteIDs is populated.
func TestReconcile_WithUplink_VPCRoutes(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("routes-vng", "default", &v1alpha1.UplinkSpec{
		Network: "uplink-net",
		VPCRoutes: []v1alpha1.VPCRouteSpec{
			{Destination: "10.100.0.0/24"},
			{Destination: "10.200.0.0/24"},
		},
	})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{
			ID:         "vni-routes-001",
			MACAddress: "fa:16:3e:cc:dd:ee",
			PrimaryIP:  vpc.ReservedIP{ID: "rip-routes-001", Address: "10.240.3.1"},
		}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	var createdDests []string
	mockVPC.CreateRouteFn = func(ctx context.Context, vpcID, routingTableID string, opts vpc.CreateRouteOptions) (*vpc.Route, error) {
		if routingTableID != "rt-default" {
			t.Errorf("expected routingTableID='rt-default', got %q", routingTableID)
		}
		if opts.NextHopIP != "10.240.3.1" {
			t.Errorf("expected NextHopIP='10.240.3.1', got %q", opts.NextHopIP)
		}
		if opts.Action != "deliver" {
			t.Errorf("expected Action='deliver', got %q", opts.Action)
		}
		createdDests = append(createdDests, opts.Destination)
		return &vpc.Route{
			ID:          fmt.Sprintf("route-%d", len(createdDests)),
			Destination: opts.Destination,
			NextHop:     opts.NextHopIP,
			Action:      opts.Action,
		}, nil
	}

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "routes-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateRoute") != 2 {
		t.Errorf("expected CreateRoute called twice, got %d", mockVPC.CallCount("CreateRoute"))
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "routes-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VPCNetworkGateway: %v", err)
	}

	if len(updated.Status.VPCRouteIDs) != 2 {
		t.Errorf("expected 2 VPCRouteIDs, got %d: %v", len(updated.Status.VPCRouteIDs), updated.Status.VPCRouteIDs)
	}
}

// TestReconcile_WithUplink_Idempotent verifies that a second reconcile with
// UplinkVNIID already populated in status does not call CreateVNI again.
func TestReconcile_WithUplink_Idempotent(t *testing.T) {
	scheme := newTestScheme()

	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "idem-vng",
			Namespace:  "default",
			Finalizers: []string{"vpc.rovs.ibm.com/networkgateway-cleanup"},
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Uplink: &v1alpha1.UplinkSpec{
				Network: "uplink-net",
				VPCRoutes: []v1alpha1.VPCRouteSpec{
					{Destination: "10.100.0.0/24"},
				},
			},
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			UplinkVNIID: "vni-existing-001",
			UplinkMAC:   "fa:16:3e:ff:ee:dd",
			UplinkIP:    "10.240.4.1",
			// vpcRoutes is set, so the gateway also holds a route VNI.
			RouteVNIID: "rvni-existing-001",
			RouteMAC:   "fa:16:3e:ff:ee:de",
			RouteIP:    "10.240.4.2",
			Phase:      "Provisioning",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	// CreateVNI must NOT be called
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		t.Error("CreateVNI must not be called when UplinkVNIID is already populated")
		return nil, fmt.Errorf("unexpected CreateVNI call")
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	// Return the existing route so CreateRoute is not called either
	mockVPC.ListRoutesFn = func(ctx context.Context, vpcID, routingTableID string) ([]vpc.Route, error) {
		return []vpc.Route{
			{ID: "route-existing-1", Destination: "10.100.0.0/24", NextHop: "10.240.4.1"},
		}, nil
	}

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "idem-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateVNI") != 0 {
		t.Errorf("CreateVNI must not be called on idempotent reconcile, got %d calls", mockVPC.CallCount("CreateVNI"))
	}
	if mockVPC.CallCount("CreateRoute") != 0 {
		t.Errorf("CreateRoute must not be called when route already exists, got %d calls", mockVPC.CallCount("CreateRoute"))
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "idem-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VPCNetworkGateway: %v", err)
	}
	// Should still be Provisioning (pod not yet created — that's Task 11)
	if updated.Status.Phase != "Provisioning" {
		t.Errorf("expected Phase='Provisioning', got %q", updated.Status.Phase)
	}
	// UplinkVNIID must be preserved
	if updated.Status.UplinkVNIID != "vni-existing-001" {
		t.Errorf("expected UplinkVNIID='vni-existing-001', got %q", updated.Status.UplinkVNIID)
	}
}

// TestReconcile_NoUplink verifies that reconcile succeeds when spec.uplink is
// nil without calling any VPC API methods.
func TestReconcile_NoUplink(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("no-uplink-vng", "default", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	// No VPC calls expected

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "no-uplink-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateVNI") != 0 {
		t.Errorf("CreateVNI must not be called when uplink is nil, got %d", mockVPC.CallCount("CreateVNI"))
	}
}

// TestReconcile_NotFound verifies graceful handling of a missing CR.
func TestReconcile_NotFound(t *testing.T) {
	scheme := newTestScheme()

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		Build()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             vpc.NewMockClient(),
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "ghost", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v for not-found resource", err)
	}
	if result.Requeue || result.RequeueAfter != 0 {
		t.Error("should not requeue for not-found resource")
	}
}

// TestReconcile_NoUplink_ZeroVPCCalls verifies the internal router mode (spec.uplink == nil)
// in detail: reconcile must complete successfully, set status to Provisioning, and make
// absolutely zero VPC API calls regardless of what spec.networks contains.
func TestReconcile_NoUplink_ZeroVPCCalls(t *testing.T) {
	scheme := newTestScheme()

	// Two network attachments — the reconciler must not touch VPC APIs for either.
	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "internal-router-vng",
			Namespace: "default",
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Uplink: nil,
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net-a", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
				{Name: "app-net-b", Kind: "ClusterUserDefinedNetwork", Address: "10.101.0.1/24"},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	// Configure all VPC Fn fields to fail the test if called — this proves the
	// internal router path makes zero VPC API calls.
	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		t.Fatal("CreateVNI must not be called in internal router mode")
		return nil, nil
	}
	mockVPC.CreateFloatingIPFn = func(ctx context.Context, opts vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		t.Fatal("CreateFloatingIP must not be called in internal router mode")
		return nil, nil
	}
	mockVPC.ListRoutingTablesFn = func(ctx context.Context, vpcID string) ([]vpc.RoutingTable, error) {
		t.Fatal("ListRoutingTables must not be called in internal router mode")
		return nil, nil
	}
	mockVPC.ListRoutesFn = func(ctx context.Context, vpcID, routingTableID string) ([]vpc.Route, error) {
		t.Fatal("ListRoutes must not be called in internal router mode")
		return nil, nil
	}
	mockVPC.CreateRouteFn = func(ctx context.Context, vpcID, routingTableID string, opts vpc.CreateRouteOptions) (*vpc.Route, error) {
		t.Fatal("CreateRoute must not be called in internal router mode")
		return nil, nil
	}

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "internal-router-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected non-zero RequeueAfter — reconciler should schedule a re-check")
	}

	// Confirm no VPC method was tracked at all.
	totalCalls := 0
	for _, n := range mockVPC.Calls {
		totalCalls += n
	}
	if totalCalls != 0 {
		t.Errorf("expected zero VPC API calls, got %d total: %v", totalCalls, mockVPC.Calls)
	}

	// Verify status fields that belong exclusively to the uplink path are unset.
	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "internal-router-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VPCNetworkGateway: %v", err)
	}

	if updated.Status.UplinkVNIID != "" {
		t.Errorf("expected UplinkVNIID to be empty, got %q", updated.Status.UplinkVNIID)
	}
	if updated.Status.FloatingIPID != "" {
		t.Errorf("expected FloatingIPID to be empty, got %q", updated.Status.FloatingIPID)
	}
	if len(updated.Status.VPCRouteIDs) != 0 {
		t.Errorf("expected VPCRouteIDs to be nil/empty, got %v", updated.Status.VPCRouteIDs)
	}
	if updated.Status.Phase != "Provisioning" {
		t.Errorf("expected Phase='Provisioning', got %q", updated.Status.Phase)
	}
}

// TestReconcile_CreatesPod verifies that reconcile creates a gateway pod and sets
// PodName in status.
func TestReconcile_CreatesPod(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("pod-vng", "default", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             vpc.NewMockClient(),
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "pod-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	// Verify pod was created
	pod := &corev1.Pod{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-pod-vng", Namespace: "default"}, pod); err != nil {
		t.Fatalf("expected gateway pod to be created, got error: %v", err)
	}

	// Verify pod name in status
	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "pod-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("failed to get updated VNG: %v", err)
	}
	if updated.Status.PodName != "vng-pod-vng" {
		t.Errorf("expected PodName='vng-pod-vng', got %q", updated.Status.PodName)
	}
	// Phase is Provisioning because pod was just created (not yet Running)
	if updated.Status.Phase != "Provisioning" {
		t.Errorf("expected Phase='Provisioning', got %q", updated.Status.Phase)
	}
}

// TestReconcile_PodOwnerReference verifies the pod has an owner reference to the VNG.
func TestReconcile_PodOwnerReference(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("ownerref-vng", "default", nil)
	vng.UID = "uid-ownerref-test"

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             vpc.NewMockClient(),
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "ownerref-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	pod := &corev1.Pod{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-ownerref-vng", Namespace: "default"}, pod); err != nil {
		t.Fatalf("expected gateway pod to be created: %v", err)
	}

	if len(pod.OwnerReferences) != 1 {
		t.Fatalf("expected 1 owner reference, got %d", len(pod.OwnerReferences))
	}
	ref := pod.OwnerReferences[0]
	if ref.Kind != "VPCNetworkGateway" {
		t.Errorf("expected Kind='VPCNetworkGateway', got %q", ref.Kind)
	}
	if ref.Name != "ownerref-vng" {
		t.Errorf("expected owner Name='ownerref-vng', got %q", ref.Name)
	}
}

// TestReconcile_PodIdempotent verifies that a second reconcile does not recreate the pod.
func TestReconcile_PodIdempotent(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("idem-pod-vng", "default", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             vpc.NewMockClient(),
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "idem-pod-vng", Namespace: "default"}}

	// First reconcile — creates the pod
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("first Reconcile() error = %v", err)
	}

	// Second reconcile — pod already exists
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second Reconcile() error = %v", err)
	}

	// Confirm only one pod exists (no duplicate created)
	podList := &corev1.PodList{}
	if err := fakeClient.List(context.Background(), podList, client.InNamespace("default")); err != nil {
		t.Fatalf("failed to list pods: %v", err)
	}
	podCount := 0
	for _, p := range podList.Items {
		if p.Name == "vng-idem-pod-vng" {
			podCount++
		}
	}
	if podCount != 1 {
		t.Errorf("expected exactly 1 gateway pod, found %d", podCount)
	}
}

// TestReconcile_PodReady_SetsPhaseReady verifies that when the pod is Running,
// the reconciler sets phase=Ready and podReady=true.
func TestReconcile_PodReady_SetsPhaseReady(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("ready-vng", "default", nil)

	// Build the desired pod spec so the Multus annotation matches exactly,
	// avoiding a spurious podNeedsRecreation=true.
	desiredPod := buildPod(vng, testRouterImage, "cluster-abc", "")

	// Pre-create a Running pod to simulate a pod that is already ready
	runningPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "vng-ready-vng",
			Namespace:       "default",
			Annotations:     desiredPod.Annotations,
			OwnerReferences: desiredPod.OwnerReferences,
		},
		Spec: desiredPod.Spec,
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			PodIP:             "10.244.1.5",
			ContainerStatuses: []corev1.ContainerStatus{{Name: "gateway", Ready: true}},
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng, runningPod).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             vpc.NewMockClient(),
		ClusterID:       "cluster-abc",
		GatewayImage:    testRouterImage,
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "ready-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "ready-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("failed to get updated VNG: %v", err)
	}

	if updated.Status.Phase != "Ready" {
		t.Errorf("expected Phase='Ready', got %q", updated.Status.Phase)
	}
	if !updated.Status.PodReady {
		t.Error("expected PodReady=true")
	}
	if updated.Status.PodIP != "10.244.1.5" {
		t.Errorf("expected PodIP='10.244.1.5', got %q", updated.Status.PodIP)
	}
}

// TestReconcile_Deletion_CleansUpVPCResources verifies that reconcileDelete calls
// DeleteFloatingIP, DeleteRoute for each route, and DeleteVNI before removing the finalizer.
func TestReconcile_Deletion_CleansUpVPCResources(t *testing.T) {
	scheme := newTestScheme()

	now := metav1.Now()
	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "del-vng",
			Namespace:         "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/networkgateway-cleanup"},
			DeletionTimestamp: &now,
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			UplinkVNIID:  "vni-del-001",
			FloatingIPID: "fip-del-001",
			VPCRouteIDs:  []string{"route-del-001", "route-del-002"},
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()

	mockVPC.GetFloatingIPFn = ownedFIP("fip-del-001", "default", "del-vng", "vni-del-001")
	var deletedFIPID string
	mockVPC.DeleteFloatingIPFn = func(ctx context.Context, fipID string) error {
		deletedFIPID = fipID
		return nil
	}

	var deletedRouteIDs []string
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	// Only routes carrying this gateway's generated name are deleted.
	mockVPC.ListRoutesFn = func(ctx context.Context, vpcID, routingTableID string) ([]vpc.Route, error) {
		return []vpc.Route{
			{ID: "route-del-001", Destination: "10.0.0.0/8", Name: network.VPCName("cluster-abc", "ng-route", "default", "del-vng/10.0.0.0/8")},
			{ID: "route-del-002", Destination: "10.1.0.0/16", Name: network.VPCName("cluster-abc", "ng-route", "default", "del-vng/10.1.0.0/16")},
		}, nil
	}
	mockVPC.DeleteRouteFn = func(ctx context.Context, vpcID, routingTableID, routeID string) error {
		if routingTableID != "rt-default" {
			t.Errorf("DeleteRoute: expected routingTableID='rt-default', got %q", routingTableID)
		}
		deletedRouteIDs = append(deletedRouteIDs, routeID)
		return nil
	}

	var deletedVNIID string
	mockVPC.DeleteVNIFn = func(ctx context.Context, vniID string) error {
		deletedVNIID = vniID
		return nil
	}

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "del-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.Requeue || result.RequeueAfter != 0 {
		t.Error("expected no requeue after successful deletion")
	}

	// Verify DeleteFloatingIP was called with the correct ID
	if mockVPC.CallCount("DeleteFloatingIP") != 1 {
		t.Errorf("expected DeleteFloatingIP called once, got %d", mockVPC.CallCount("DeleteFloatingIP"))
	}
	if deletedFIPID != "fip-del-001" {
		t.Errorf("expected DeleteFloatingIP('fip-del-001'), got %q", deletedFIPID)
	}

	// Verify DeleteRoute was called for each route
	if mockVPC.CallCount("DeleteRoute") != 2 {
		t.Errorf("expected DeleteRoute called twice, got %d", mockVPC.CallCount("DeleteRoute"))
	}
	if len(deletedRouteIDs) != 2 {
		t.Fatalf("expected 2 deleted route IDs, got %d: %v", len(deletedRouteIDs), deletedRouteIDs)
	}
	routeSet := map[string]bool{"route-del-001": false, "route-del-002": false}
	for _, id := range deletedRouteIDs {
		if _, ok := routeSet[id]; !ok {
			t.Errorf("unexpected route ID deleted: %q", id)
		}
		routeSet[id] = true
	}
	for id, seen := range routeSet {
		if !seen {
			t.Errorf("expected route %q to be deleted but it was not", id)
		}
	}

	// Verify DeleteVNI was called with the correct ID
	if mockVPC.CallCount("DeleteVNI") != 1 {
		t.Errorf("expected DeleteVNI called once, got %d", mockVPC.CallCount("DeleteVNI"))
	}
	if deletedVNIID != "vni-del-001" {
		t.Errorf("expected DeleteVNI('vni-del-001'), got %q", deletedVNIID)
	}

	// Verify finalizer was removed — when the finalizer is removed from a resource
	// with a DeletionTimestamp set and no other finalizers remain, the fake client
	// garbage-collects the object. A NotFound result confirms the finalizer was removed.
	updated := &v1alpha1.VPCNetworkGateway{}
	getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "del-vng", Namespace: "default"}, updated)
	if getErr == nil {
		for _, f := range updated.Finalizers {
			if f == "vpc.rovs.ibm.com/networkgateway-cleanup" {
				t.Error("expected finalizer to be removed, but it is still present")
			}
		}
	}
	// NotFound is also acceptable — it means the object was garbage-collected after finalizer removal.
}

// TestReconcile_Deletion_NoUplink_OnlyRemovesFinalizer verifies that when there
// are no uplink status fields set, reconcileDelete makes no VPC API calls and only
// removes the finalizer.
func TestReconcile_Deletion_NoUplink_OnlyRemovesFinalizer(t *testing.T) {
	scheme := newTestScheme()

	now := metav1.Now()
	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "del-nouplink-vng",
			Namespace:         "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/networkgateway-cleanup"},
			DeletionTimestamp: &now,
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			// No UplinkVNIID, no FloatingIPID, no VPCRouteIDs
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.DeleteFloatingIPFn = func(ctx context.Context, fipID string) error {
		t.Error("DeleteFloatingIP must not be called when FloatingIPID is empty")
		return nil
	}
	mockVPC.DeleteRouteFn = func(ctx context.Context, vpcID, routingTableID, routeID string) error {
		t.Error("DeleteRoute must not be called when VPCRouteIDs is empty")
		return nil
	}
	mockVPC.DeleteVNIFn = func(ctx context.Context, vniID string) error {
		t.Error("DeleteVNI must not be called when UplinkVNIID is empty")
		return nil
	}

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "del-nouplink-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.Requeue || result.RequeueAfter != 0 {
		t.Error("expected no requeue after successful deletion")
	}

	// Verify no VPC calls were made
	if mockVPC.CallCount("DeleteFloatingIP") != 0 {
		t.Errorf("expected zero DeleteFloatingIP calls, got %d", mockVPC.CallCount("DeleteFloatingIP"))
	}
	if mockVPC.CallCount("DeleteRoute") != 0 {
		t.Errorf("expected zero DeleteRoute calls, got %d", mockVPC.CallCount("DeleteRoute"))
	}
	if mockVPC.CallCount("DeleteVNI") != 0 {
		t.Errorf("expected zero DeleteVNI calls, got %d", mockVPC.CallCount("DeleteVNI"))
	}

	// Verify finalizer was removed — when the finalizer is removed from a resource
	// with a DeletionTimestamp set and no other finalizers remain, the fake client
	// garbage-collects the object. A NotFound result confirms the finalizer was removed.
	updated := &v1alpha1.VPCNetworkGateway{}
	getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "del-nouplink-vng", Namespace: "default"}, updated)
	if getErr == nil {
		// Object still exists — check that the finalizer is gone
		for _, f := range updated.Finalizers {
			if f == "vpc.rovs.ibm.com/networkgateway-cleanup" {
				t.Error("expected finalizer to be removed, but it is still present")
			}
		}
	}
	// NotFound is also acceptable — it means the object was garbage-collected after the finalizer was removed.
}

// TestReconcile_WithUplink_PAR verifies that when spec.uplink.publicAddressRange.enabled=true,
// the reconciler calls CreatePublicAddressRange and CreateRoutingTable, and populates
// PublicAddressRangeID, PublicAddressRangeCIDR, and IngressRoutingTableID in status.
func TestReconcile_WithUplink_PAR(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("par-vng", "default", &v1alpha1.UplinkSpec{
		Network: "uplink-net",
		PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{
			Enabled:      true,
			PrefixLength: 32,
		},
	})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{
			ID:         "vni-par-001",
			MACAddress: "fa:16:3e:aa:bb:01",
			PrimaryIP:  vpc.ReservedIP{ID: "rip-par-001", Address: "10.240.5.1"},
		}, nil
	}
	mockVPC.ListPublicAddressRangesFn = func(ctx context.Context, vpcID string) ([]vpc.PublicAddressRange, error) {
		return []vpc.PublicAddressRange{}, nil
	}
	mockVPC.CreatePublicAddressRangeFn = func(ctx context.Context, opts vpc.CreatePublicAddressRangeOptions) (*vpc.PublicAddressRange, error) {
		if opts.VPCID != "vpc-123" {
			t.Errorf("expected VPCID='vpc-123', got %q", opts.VPCID)
		}
		if opts.PrefixLength != 32 {
			t.Errorf("expected PrefixLength=32, got %d", opts.PrefixLength)
		}
		return &vpc.PublicAddressRange{
			ID:   "par-001",
			CIDR: "52.116.10.0/32",
		}, nil
	}
	mockVPC.CreateRoutingTableFn = func(ctx context.Context, vpcID string, opts vpc.CreateRoutingTableOptions) (*vpc.RoutingTable, error) {
		if !opts.RouteInternetIngress {
			t.Error("expected RouteInternetIngress=true for PAR ingress routing table")
		}
		return &vpc.RoutingTable{
			ID:                   "rt-ingress-001",
			RouteInternetIngress: true,
		}, nil
	}
	mockVPC.CreateRouteFn = func(ctx context.Context, vpcID, routingTableID string, opts vpc.CreateRouteOptions) (*vpc.Route, error) {
		if routingTableID != "rt-ingress-001" {
			t.Errorf("expected ingress routingTableID='rt-ingress-001', got %q", routingTableID)
		}
		if opts.Destination != "52.116.10.0/32" {
			t.Errorf("expected Destination='52.116.10.0/32', got %q", opts.Destination)
		}
		if opts.NextHopIP != "10.240.5.1" {
			t.Errorf("expected NextHopIP='10.240.5.1' (uplink VNI IP), got %q", opts.NextHopIP)
		}
		return &vpc.Route{ID: "route-ingress-001", Destination: opts.Destination}, nil
	}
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

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "par-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreatePublicAddressRange") != 1 {
		t.Errorf("expected CreatePublicAddressRange called once, got %d", mockVPC.CallCount("CreatePublicAddressRange"))
	}
	if mockVPC.CallCount("CreateRoutingTable") != 1 {
		t.Errorf("expected CreateRoutingTable called once, got %d", mockVPC.CallCount("CreateRoutingTable"))
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "par-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VPCNetworkGateway: %v", err)
	}

	if updated.Status.PublicAddressRangeID != "par-001" {
		t.Errorf("expected PublicAddressRangeID='par-001', got %q", updated.Status.PublicAddressRangeID)
	}
	if updated.Status.PublicAddressRangeCIDR != "52.116.10.0/32" {
		t.Errorf("expected PublicAddressRangeCIDR='52.116.10.0/32', got %q", updated.Status.PublicAddressRangeCIDR)
	}
	if updated.Status.IngressRoutingTableID != "rt-ingress-001" {
		t.Errorf("expected IngressRoutingTableID='rt-ingress-001', got %q", updated.Status.IngressRoutingTableID)
	}
}

// TestReconcile_Deletion_CleansPAR verifies that when a VPCNetworkGateway with
// DeletionTimestamp has PAR status fields set, reconcileDelete calls DeleteRoute
// (ingress), DeleteRoutingTable, and DeletePublicAddressRange before removing the finalizer.
func TestReconcile_Deletion_CleansPAR(t *testing.T) {
	scheme := newTestScheme()

	now := metav1.Now()
	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "del-par-vng",
			Namespace:         "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/networkgateway-cleanup"},
			DeletionTimestamp: &now,
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Uplink: &v1alpha1.UplinkSpec{
				Network: "uplink-net",
				PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{
					Enabled:      true,
					PrefixLength: 32,
				},
			},
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			UplinkVNIID:           "vni-del-par-001",
			PublicAddressRangeID:  "par-del-001",
			IngressRoutingTableID: "rt-del-ingress-001",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.DeleteVNIFn = func(ctx context.Context, vniID string) error { return nil }

	var deletedRTID string
	mockVPC.DeleteRoutingTableFn = func(ctx context.Context, vpcID, routingTableID string) error {
		deletedRTID = routingTableID
		return nil
	}

	var deletedPARID string
	mockVPC.DeletePublicAddressRangeFn = func(ctx context.Context, parID string) error {
		deletedPARID = parID
		return nil
	}

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "del-par-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.Requeue || result.RequeueAfter != 0 {
		t.Error("expected no requeue after successful deletion")
	}

	if mockVPC.CallCount("DeleteRoutingTable") != 1 {
		t.Errorf("expected DeleteRoutingTable called once, got %d", mockVPC.CallCount("DeleteRoutingTable"))
	}
	if deletedRTID != "rt-del-ingress-001" {
		t.Errorf("expected DeleteRoutingTable('rt-del-ingress-001'), got %q", deletedRTID)
	}

	if mockVPC.CallCount("DeletePublicAddressRange") != 1 {
		t.Errorf("expected DeletePublicAddressRange called once, got %d", mockVPC.CallCount("DeletePublicAddressRange"))
	}
	if deletedPARID != "par-del-001" {
		t.Errorf("expected DeletePublicAddressRange('par-del-001'), got %q", deletedPARID)
	}

	// Finalizer removal check
	updated := &v1alpha1.VPCNetworkGateway{}
	getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "del-par-vng", Namespace: "default"}, updated)
	if getErr == nil {
		for _, f := range updated.Finalizers {
			if f == "vpc.rovs.ibm.com/networkgateway-cleanup" {
				t.Error("expected finalizer to be removed, but it is still present")
			}
		}
	}
}

// Ensure the test binary references the time, corev1, and client packages.
var _ = time.Minute
var _ = corev1.PodRunning
var _ client.InNamespace

// stubResolver returns a NetworkResolver that reports a LocalNet network
// backed by the given VPC subnet id, mirroring a provisioned uplink CUDN.
func stubResolver(subnetID string) func(ctx context.Context, ref, namespace string) (network.ResolvedNetwork, error) {
	return func(_ context.Context, _ string, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: subnetID, CIDR: "10.240.2.0/24"}, nil
	}
}

// TestReconcile_WithUplink_PassesResolvedSubnetID verifies the uplink VNI is
// created in the uplink network's VPC subnet: the reconciler must resolve the
// CUDN's subnet-id annotation and pass it in CreateVNIOptions — the VPC API
// rejects a VNI prototype with no subnet (oneOf validation, live incident
// 2026-07-13: "Expected only one oneOf fields to be set: got 0").
func TestReconcile_WithUplink_PassesResolvedSubnetID(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("subnet-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	var gotOpts vpc.CreateVNIOptions
	mockVPC.CreateVNIFn = func(_ context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		gotOpts = opts
		return &vpc.VNI{ID: "vni-1", MACAddress: "fa:16:3e:00:00:01", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.240.64.4"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-uplink-123"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "subnet-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if gotOpts.SubnetID != "subnet-uplink-123" {
		t.Errorf("expected CreateVNI SubnetID='subnet-uplink-123', got %q", gotOpts.SubnetID)
	}
}

// TestReconcile_WithUplink_SetsInfrastructureNatExplicitly verifies the uplink
// VNI is created with enable_infrastructure_nat=false and allow_ip_spoofing=false.
//
// Both fields were previously left unset, so the VPC API applied its own
// default of true (pkg/vpc/client.go: "nil defaults to true"). That silently
// contradicted pod.go, the tutorials and the project notes, all of which state the
// gateway uplink runs with infrastructure NAT disabled. Live evidence
// 2026-07-27: uplink VNI 02d7-4488f2fd reported infra_nat=true, spoof=true.
//
// The API also rejects allow_ip_spoofing=true when enable_infrastructure_nat
// is false, so the two must be set together.
func TestReconcile_WithUplink_SetsInfrastructureNatExplicitly(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("nat-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	var gotOpts vpc.CreateVNIOptions
	mockVPC.CreateVNIFn = func(_ context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		gotOpts = opts
		return &vpc.VNI{ID: "vni-nat-1", MACAddress: "fa:16:3e:00:00:03", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.240.64.11"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-uplink-123"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nat-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if gotOpts.EnableInfrastructureNat == nil {
		t.Fatal("expected CreateVNI EnableInfrastructureNat to be set explicitly, got nil (VPC API defaults it to true)")
	}
	if *gotOpts.EnableInfrastructureNat {
		t.Error("expected CreateVNI EnableInfrastructureNat=false for a gateway uplink, got true")
	}
	if gotOpts.AllowIPSpoofing == nil {
		t.Fatal("expected CreateVNI AllowIPSpoofing to be set explicitly, got nil (VPC API defaults it to true)")
	}
	if *gotOpts.AllowIPSpoofing {
		t.Error("expected CreateVNI AllowIPSpoofing=false (API rejects true when infrastructure NAT is disabled), got true")
	}
}

// TestReconcile_WithUplink_AttachesVNIToBMServer verifies the uplink VNI is
// bound to the bare metal server via a VLAN attachment using the uplink
// network's VLAN — without it the VPC fabric drops the VNI's traffic (live
// incident 2026-07-13: router had addresses but no connectivity).
func TestReconcile_WithUplink_AttachesVNIToBMServer(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("attach-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-att-1", MACAddress: "fa:16:3e:00:00:02", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.240.64.9"}}, nil
	}
	var gotAttach vpc.CreateVLANAttachmentForExistingVNIOptions
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, opts vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		gotAttach = opts
		return &vpc.VMAttachmentResult{AttachmentID: "att-1", BMServerID: opts.BMServerID}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker:  func(_ context.Context) (string, error) { return "bm-server-1", nil },
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "attach-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if gotAttach.VNIID != "vni-att-1" {
		t.Errorf("expected attach VNIID 'vni-att-1', got %q", gotAttach.VNIID)
	}
	if gotAttach.VLANID != 300 {
		t.Errorf("expected attach VLANID 300, got %d", gotAttach.VLANID)
	}
	if gotAttach.BMServerID != "bm-server-1" {
		t.Errorf("expected attach BMServerID 'bm-server-1', got %q", gotAttach.BMServerID)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "attach-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if !updated.Status.UplinkAttached {
		t.Error("expected Status.UplinkAttached=true after attach")
	}
}

// localnetResolver returns a resolver for a LocalNet network with a full set of
// VPC annotations (subnet, VLAN, CIDR).
func localnetResolver(subnetID string, vlanID int64, cidr string) func(ctx context.Context, ref, namespace string) (network.ResolvedNetwork, error) {
	return func(_ context.Context, _ string, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: subnetID, VLANID: vlanID, CIDR: cidr}, nil
	}
}

// TestReconcile_ModeROVS_SkipsUplinkVLANAttach verifies the dual-mode contract:
// in ROVS mode the reconciler must never create a VPC VLAN attachment (the VLAN
// binding is carried by the ROVS containers API), even when a BMServerPicker is
// wired.
func TestReconcile_ModeROVS_SkipsUplinkVLANAttach(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("rovs-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-rovs-1", MACAddress: "fa:16:3e:00:00:09", PrimaryIP: vpc.ReservedIP{Address: "10.240.64.12"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		Mode:            rovs.ModeROVS,
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker: func(_ context.Context) (string, error) {
			t.Error("BMServerPicker must not be called in ROVS mode")
			return "", nil
		},
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		VPCID:     "vpc-123",
		Zone:      "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "rovs-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if got := mockVPC.CallCount("CreateVLANAttachmentForExistingVNI"); got != 0 {
		t.Errorf("expected 0 CreateVLANAttachmentForExistingVNI calls in ROVS mode, got %d", got)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "rovs-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if updated.Status.UplinkAttached {
		t.Error("UplinkAttached must remain false in ROVS mode")
	}
	if updated.Status.Phase == "Error" {
		t.Errorf("expected non-error phase in ROVS mode, got %q (message %q)", updated.Status.Phase, updated.Status.Message)
	}
}

// TestReconcile_WithUplink_AttachRecordsIdentity verifies the attach step names
// the attachment uniquely (cluster + namespace + name + VLAN) and records the
// attachment ID and BM server ID in status so teardown can delete by identity.
func TestReconcile_WithUplink_AttachRecordsIdentity(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("id-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-id-1", MACAddress: "fa:16:3e:00:00:02", PrimaryIP: vpc.ReservedIP{Address: "10.240.64.9"}}, nil
	}
	var gotAttach vpc.CreateVLANAttachmentForExistingVNIOptions
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, opts vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		gotAttach = opts
		return &vpc.VMAttachmentResult{AttachmentID: "att-id-1", BMServerID: opts.BMServerID}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker:  func(_ context.Context) (string, error) { return "bm-server-1", nil },
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "id-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	wantName := "vng-cluster-abc-default-id-vng-vlan300"
	if gotAttach.Name != wantName {
		t.Errorf("expected attachment name %q, got %q", wantName, gotAttach.Name)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "id-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if updated.Status.UplinkAttachmentID != "att-id-1" {
		t.Errorf("expected UplinkAttachmentID='att-id-1', got %q", updated.Status.UplinkAttachmentID)
	}
	if updated.Status.UplinkBMServerID != "bm-server-1" {
		t.Errorf("expected UplinkBMServerID='bm-server-1', got %q", updated.Status.UplinkBMServerID)
	}
}

// TestReconcile_WithUplink_AttachPersistedBeforeLaterSteps verifies the
// attachment identity is persisted to the API server immediately after the
// attach succeeds — before any later uplink step runs — so an operator crash
// mid-reconcile cannot leave a live VPC attachment invisible to teardown.
func TestReconcile_WithUplink_AttachPersistedBeforeLaterSteps(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("persist-vng", "default", &v1alpha1.UplinkSpec{
		Network:    "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true},
	})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-p-1", MACAddress: "fa:16:3e:00:00:03", PrimaryIP: vpc.ReservedIP{Address: "10.240.64.10"}}, nil
	}
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, opts vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return &vpc.VMAttachmentResult{AttachmentID: "att-p-1", BMServerID: opts.BMServerID}, nil
	}
	mockVPC.CreateFloatingIPFn = func(ctx context.Context, _ vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		// By the time the next uplink step runs, the attach must already be durable.
		persisted := &v1alpha1.VPCNetworkGateway{}
		if err := fakeClient.Get(ctx, types.NamespacedName{Name: "persist-vng", Namespace: "default"}, persisted); err != nil {
			t.Fatalf("get VNG during FIP create: %v", err)
		}
		if persisted.Status.UplinkAttachmentID != "att-p-1" {
			t.Errorf("attachment identity not persisted before floating IP step: %q", persisted.Status.UplinkAttachmentID)
		}
		if !persisted.Status.UplinkAttached {
			t.Error("UplinkAttached not persisted before floating IP step")
		}
		return &vpc.FloatingIP{ID: "fip-p-1", Address: "150.240.1.1"}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker:  func(_ context.Context) (string, error) { return "bm-server-1", nil },
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "persist-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if mockVPC.CallCount("CreateFloatingIP") != 1 {
		t.Fatalf("expected CreateFloatingIP called once, got %d", mockVPC.CallCount("CreateFloatingIP"))
	}
}

// TestReconcile_WithUplink_AttachAlreadyExists_AdoptsExactName verifies that an
// "already exists" create error is tolerated only when an attachment with our
// exact deterministic name exists on the server — and that its ID is adopted.
func TestReconcile_WithUplink_AttachAlreadyExists_AdoptsExactName(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("adopt-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-a-1", MACAddress: "fa:16:3e:00:00:04", PrimaryIP: vpc.ReservedIP{Address: "10.240.64.11"}}, nil
	}
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, _ vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return nil, fmt.Errorf("an attachment with that name already exists")
	}
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "att-other", Name: "vng-cluster-abc-other-ns-adopt-vng-vlan300", VLANID: 300, BMServerID: bmServerID},
			{ID: "att-mine", Name: "vng-cluster-abc-default-adopt-vng-vlan300", VLANID: 300, BMServerID: bmServerID},
		}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker:  func(_ context.Context) (string, error) { return "bm-server-1", nil },
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "adopt-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "adopt-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if !updated.Status.UplinkAttached {
		t.Error("expected UplinkAttached=true after adopting the exact-name attachment")
	}
	if updated.Status.UplinkAttachmentID != "att-mine" {
		t.Errorf("expected adopted UplinkAttachmentID='att-mine', got %q", updated.Status.UplinkAttachmentID)
	}
}

// TestReconcile_WithUplink_AttachNameConflictNotOurs_Errors verifies that an
// "already exists" error with no matching attachment on the server is a real
// failure — the gateway must go to Error, not silently claim attached.
func TestReconcile_WithUplink_AttachNameConflictNotOurs_Errors(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("conflict-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-c-1", MACAddress: "fa:16:3e:00:00:05", PrimaryIP: vpc.ReservedIP{Address: "10.240.64.13"}}, nil
	}
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, _ vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return nil, fmt.Errorf("an attachment with that name already exists")
	}
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "att-other", Name: "vng-unrelated-vlan300", VLANID: 300, BMServerID: bmServerID},
		}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker:  func(_ context.Context) (string, error) { return "bm-server-1", nil },
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "conflict-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v (expected error surfaced via status + requeue)", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected requeue after attach conflict")
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "conflict-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if updated.Status.UplinkAttached {
		t.Error("UplinkAttached must not be set when the conflicting attachment is not ours")
	}
	if updated.Status.Phase != "Error" {
		t.Errorf("expected Phase='Error', got %q", updated.Status.Phase)
	}
}

// TestReconcile_Deletion_DetachesByRecordedIdentity verifies teardown uses the
// recorded attachment ID + BM server ID — no BMServerPicker re-pick, no listing.
func TestReconcile_Deletion_DetachesByRecordedIdentity(t *testing.T) {
	scheme := newTestScheme()
	now := metav1.Now()
	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "del-id-vng",
			Namespace:         "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/networkgateway-cleanup"},
			DeletionTimestamp: &now,
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			UplinkVNIID:        "vni-del-9",
			UplinkAttached:     true,
			UplinkAttachmentID: "att-del-9",
			UplinkBMServerID:   "bm-A",
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	var gotBM, gotAtt string
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, bmServerID, attachmentID string) error {
		gotBM, gotAtt = bmServerID, attachmentID
		return nil
	}
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, _ string) ([]vpc.VLANAttachment, error) {
		t.Error("ListVLANAttachments must not be called when the attachment ID is recorded")
		return nil, nil
	}
	mockVPC.DeleteVNIFn = func(_ context.Context, _ string) error { return nil }

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker: func(_ context.Context) (string, error) {
			t.Error("BMServerPicker must not be called when the BM server ID is recorded")
			return "bm-B", nil
		},
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		VPCID:     "vpc-123",
		Zone:      "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "del-id-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if gotBM != "bm-A" || gotAtt != "att-del-9" {
		t.Errorf("expected DeleteVLANAttachment(bm-A, att-del-9), got (%s, %s)", gotBM, gotAtt)
	}
	if mockVPC.CallCount("DeleteVNI") != 1 {
		t.Errorf("expected DeleteVNI called once, got %d", mockVPC.CallCount("DeleteVNI"))
	}
}

// TestReconcile_Deletion_FallbackScanMatchesExactFormsOnly verifies the
// no-recorded-identity fallback deletes only attachments whose names match the
// gateway's deterministic forms exactly — never an open prefix that would also
// match another gateway ("gw" must not delete "gw-2"'s attachment).
func TestReconcile_Deletion_FallbackScanMatchesExactFormsOnly(t *testing.T) {
	scheme := newTestScheme()
	now := metav1.Now()
	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "gw",
			Namespace:         "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/networkgateway-cleanup"},
			DeletionTimestamp: &now,
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			UplinkVNIID:    "vni-gw",
			UplinkAttached: true,
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "att-legacy-mine", Name: "vng-gw-vlan300", VLANID: 300, BMServerID: bmServerID},
			{ID: "att-other-gw", Name: "vng-gw-2-vlan200", VLANID: 200, BMServerID: bmServerID},
			{ID: "att-new-mine", Name: "vng-cluster-abc-default-gw-vlan300", VLANID: 300, BMServerID: bmServerID},
			{ID: "att-not-digits", Name: "vng-gw-vlanX", VLANID: 300, BMServerID: bmServerID},
		}, nil
	}
	var deleted []string
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, _, attachmentID string) error {
		deleted = append(deleted, attachmentID)
		return nil
	}
	mockVPC.DeleteVNIFn = func(_ context.Context, _ string) error { return nil }

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker:  func(_ context.Context) (string, error) { return "bm-1", nil },
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	want := map[string]bool{"att-legacy-mine": false, "att-new-mine": false}
	for _, id := range deleted {
		if _, ok := want[id]; !ok {
			t.Errorf("unexpected attachment deleted: %q", id)
			continue
		}
		want[id] = true
	}
	for id, seen := range want {
		if !seen {
			t.Errorf("expected attachment %q to be deleted", id)
		}
	}
}

// TestReconcile_Deletion_ListErrorBlocksVNIDelete verifies a VLAN attachment
// list failure during fallback teardown aborts the delete (requeue) instead of
// proceeding to a DeleteVNI that would fail "in use" forever.
func TestReconcile_Deletion_ListErrorBlocksVNIDelete(t *testing.T) {
	scheme := newTestScheme()
	now := metav1.Now()
	vng := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "del-err-vng",
			Namespace:         "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/networkgateway-cleanup"},
			DeletionTimestamp: &now,
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			UplinkVNIID:    "vni-err",
			UplinkAttached: true,
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, _ string) ([]vpc.VLANAttachment, error) {
		return nil, fmt.Errorf("transient VPC API failure")
	}
	mockVPC.DeleteVNIFn = func(_ context.Context, _ string) error {
		t.Error("DeleteVNI must not be called when the attachment scan failed")
		return nil
	}

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		BMServerPicker:  func(_ context.Context) (string, error) { return "bm-1", nil },
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "del-err-vng", Namespace: "default"},
	}); err == nil {
		t.Fatal("expected error when attachment listing fails during teardown")
	}

	// Finalizer must still be present.
	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "del-err-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	found := false
	for _, f := range updated.Finalizers {
		if f == "vpc.rovs.ibm.com/networkgateway-cleanup" {
			found = true
		}
	}
	if !found {
		t.Error("finalizer must remain until teardown succeeds")
	}
}

// TestReconcile_UplinkMissingCIDR_SetsError verifies a gateway whose uplink
// network resolves without a CIDR goes to Error (no default route can be
// derived) instead of silently reporting Ready with broken egress.
func TestReconcile_UplinkMissingCIDR_SetsError(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("nocidr-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-nc-1", MACAddress: "fa:16:3e:00:00:06", PrimaryIP: vpc.ReservedIP{Address: "10.240.64.14"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, ""), // no CIDR annotation
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nocidr-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "nocidr-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if updated.Status.Phase != "Error" {
		t.Errorf("expected Phase='Error' for missing uplink CIDR, got %q", updated.Status.Phase)
	}
	if !strings.Contains(strings.ToLower(updated.Status.Message), "cidr") {
		t.Errorf("expected status message to mention the missing CIDR, got %q", updated.Status.Message)
	}

	// No pod should have been created for a gateway that cannot route egress.
	pod := &corev1.Pod{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-nocidr-vng", Namespace: "default"}, pod); err == nil {
		t.Error("expected no gateway pod for a gateway with unroutable uplink")
	}
}

// TestReconcile_ExistingPod_ResolverFailure_KeepsPodStatus verifies a resolver
// failure while the router pod is already running does not flip a healthy
// gateway to Error or disable pod status reporting.
func TestReconcile_ExistingPod_ResolverFailure_KeepsPodStatus(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("live-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status = v1alpha1.VPCNetworkGatewayStatus{
		UplinkVNIID:        "vni-live-1",
		UplinkMAC:          "fa:16:3e:00:00:07",
		UplinkIP:           "10.240.64.15",
		UplinkAttached:     true,
		UplinkAttachmentID: "att-live-1",
		UplinkBMServerID:   "bm-1",
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-live-vng", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(vng, v1alpha1.GroupVersion.WithKind("VPCNetworkGateway"))}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning, PodIP: "10.128.0.9",
			ContainerStatuses: []corev1.ContainerStatus{{Name: "gateway", Ready: true}},
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng, pod).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		NetworkResolver: func(_ context.Context, ref, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{}, fmt.Errorf("network %q not found", ref)
		},
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		VPCID:     "vpc-123",
		Zone:      "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "live-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "live-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if updated.Status.Phase != "Ready" {
		t.Errorf("expected Phase='Ready' while the pod runs despite resolver failure, got %q (message %q)", updated.Status.Phase, updated.Status.Message)
	}
	if updated.Status.PodIP != "10.128.0.9" {
		t.Errorf("expected PodIP kept, got %q", updated.Status.PodIP)
	}
}

// TestReconcile_MissingPod_ResolverFailure_Errors verifies that when the pod
// does not exist and the uplink cannot be resolved, the gateway reports Error
// (the pod cannot be built without the uplink CIDR).
func TestReconcile_MissingPod_ResolverFailure_Errors(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("nopod-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status = v1alpha1.VPCNetworkGatewayStatus{
		UplinkVNIID:        "vni-np-1",
		UplinkMAC:          "fa:16:3e:00:00:08",
		UplinkIP:           "10.240.64.16",
		UplinkAttached:     true,
		UplinkAttachmentID: "att-np-1",
		UplinkBMServerID:   "bm-1",
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		NetworkResolver: func(_ context.Context, ref, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{}, fmt.Errorf("network %q not found", ref)
		},
		Client:    fakeClient,
		Scheme:    newTestScheme(),
		VPC:       vpc.NewMockClient(),
		ClusterID: "cluster-abc",
		VPCID:     "vpc-123",
		Zone:      "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nopod-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "nopod-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get updated VNG: %v", err)
	}
	if updated.Status.Phase != "Error" {
		t.Errorf("expected Phase='Error' when the pod is missing and the uplink cannot resolve, got %q", updated.Status.Phase)
	}
}

// TestPodNeedsRecreation_InitScriptDrift verifies a pod whose init script
// differs from the current build (e.g. created by an older operator version)
// is recreated even when the Multus annotation and image are unchanged.
func TestPodNeedsRecreation_InitScriptDrift(t *testing.T) {
	vng := makeVNG("drift-vng", "default", nil)
	r := &Reconciler{ClusterID: "cluster-abc", GatewayImage: testRouterImage}

	current := buildPod(vng, testRouterImage, "cluster-abc", "")
	if r.podNeedsRecreation(current, vng, "") {
		t.Error("identical pod must not need recreation")
	}

	stale := current.DeepCopy()
	stale.Spec.Containers[0].Command = []string{"/bin/bash", "-c", "echo old init script; sleep infinity"}
	if !r.podNeedsRecreation(stale, vng, "") {
		t.Error("changed init script must trigger recreation")
	}
}

// TestReconcile_EnsuresRouterSAAndSCCBinding verifies the reconciler creates a
// dedicated router ServiceAccount and an SCC RoleBinding in the gateway's
// namespace before the pod, and runs the pod under that ServiceAccount —
// gateways in fresh namespaces must not depend on a hand-run `oc adm policy`
// grant (and the namespace's default SA must never be elevated).
func TestReconcile_EnsuresRouterSAAndSCCBinding(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("scc-vng", "fresh-ns", nil) // internal router: simplest pod path
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		Client:         fakeClient,
		Scheme:         scheme,
		VPC:            vpc.NewMockClient(),
		ClusterID:      "cluster-abc",
		VPCID:          "vpc-123",
		Zone:           "eu-de-1",
		SCCClusterRole: "lite-gateway-scc",
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "scc-vng", Namespace: "fresh-ns"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	// Second reconcile must be idempotent (SA/RoleBinding already exist).
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second Reconcile() error = %v", err)
	}

	sa := &corev1.ServiceAccount{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-router", Namespace: "fresh-ns"}, sa); err != nil {
		t.Fatalf("expected ServiceAccount vng-router in fresh-ns: %v", err)
	}

	// Tenants can impersonate ServiceAccounts in their namespace, so the SA
	// must hold no SCC rights. Admission uses the operator's rights instead.
	rbs := &rbacv1.RoleBindingList{}
	if err := fakeClient.List(context.Background(), rbs); err != nil {
		t.Fatalf("list RoleBindings: %v", err)
	}
	if len(rbs.Items) != 0 {
		t.Errorf("expected no RoleBindings to be created, got %d", len(rbs.Items))
	}
	if sa.AutomountServiceAccountToken == nil || *sa.AutomountServiceAccountToken {
		t.Error("expected vng-router ServiceAccount to have automountServiceAccountToken=false")
	}

	pod := &corev1.Pod{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-scc-vng", Namespace: "fresh-ns"}, pod); err != nil {
		t.Fatalf("expected gateway pod: %v", err)
	}
	if pod.Spec.ServiceAccountName != "vng-router" {
		t.Errorf("expected pod ServiceAccountName 'vng-router', got %q", pod.Spec.ServiceAccountName)
	}
	if got := pod.Annotations["openshift.io/required-scc"]; got != "rovs-vpc-cni-lite-router" {
		t.Errorf("required-scc annotation = %q, want rovs-vpc-cni-lite-router", got)
	}
}

// A RoleBinding written by an earlier operator version granted the SCC to the
// namespace's vng-router ServiceAccount. It must be removed.
func TestReconcile_RemovesStaleSCCRoleBinding(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("stale-vng", "ns-stale", nil)
	stale := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-router-scc", Namespace: "ns-stale"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "lite-gateway-scc"},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, stale).WithStatusSubresource(vng).Build()
	r := &Reconciler{
		Client: fakeClient, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		SCCClusterRole: "lite-gateway-scc",
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "stale-vng", Namespace: "ns-stale"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-router-scc", Namespace: "ns-stale"}, &rbacv1.RoleBinding{})
	if err == nil {
		t.Error("stale vng-router-scc RoleBinding should be deleted")
	}
}

// TestReconcile_NoSCCRole_UsesDefaultSA verifies that without a configured SCC
// ClusterRole the reconciler manages no RBAC and leaves the pod on the
// namespace default ServiceAccount (pre-SCC-templating behaviour).
func TestReconcile_NoSCCRole_UsesDefaultSA(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("nossc-vng", "default", nil)
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       vpc.NewMockClient(),
		ClusterID: "cluster-abc",
		VPCID:     "vpc-123",
		Zone:      "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nossc-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	sa := &corev1.ServiceAccount{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-router", Namespace: "default"}, sa); err == nil {
		t.Error("expected no vng-router ServiceAccount when SCCClusterRole is unset")
	}
	pod := &corev1.Pod{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-nossc-vng", Namespace: "default"}, pod); err != nil {
		t.Fatalf("expected gateway pod: %v", err)
	}
	if pod.Spec.ServiceAccountName != "" {
		t.Errorf("expected default ServiceAccount (empty), got %q", pod.Spec.ServiceAccountName)
	}
}

// TestPodNeedsRecreation_ServiceAccountDrift verifies a pod running under the
// wrong ServiceAccount (e.g. default, from before SCC templating) is replaced.
func TestPodNeedsRecreation_ServiceAccountDrift(t *testing.T) {
	vng := makeVNG("sa-drift-vng", "default", nil)
	r := &Reconciler{ClusterID: "cluster-abc", SCCClusterRole: "lite-gateway-scc"}

	current := r.buildDesiredPod(vng, "")
	if r.podNeedsRecreation(current, vng, "") {
		t.Error("identical pod must not need recreation")
	}

	stale := current.DeepCopy()
	stale.Spec.ServiceAccountName = ""
	if !r.podNeedsRecreation(stale, vng, "") {
		t.Error("ServiceAccount drift must trigger recreation")
	}
}

// TestReconcile_UplinkIPPending_NoRoutesCreated verifies no VPC route is
// created while the VNI's primary IP is still the 0.0.0.0 placeholder — a
// route with next hop 0.0.0.0 would be permanently wrong (idempotency keys on
// destination only).
func TestReconcile_UplinkIPPending_NoRoutesCreated(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("pending-vng", "default", &v1alpha1.UplinkSpec{
		Network:   "uplink-net",
		VPCRoutes: []v1alpha1.VPCRouteSpec{{Destination: "10.0.0.0/8"}},
	})
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-pend-1", MACAddress: "fa:16:3e:00:00:0a", PrimaryIP: vpc.ReservedIP{Address: "0.0.0.0"}}, nil
	}
	mockVPC.GetVNIFn = func(_ context.Context, _ string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-pend-1", MACAddress: "fa:16:3e:00:00:0a", PrimaryIP: vpc.ReservedIP{Address: "0.0.0.0"}}, nil
	}
	mockVPC.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mockVPC.ListRoutesFn = emptyRouteListMock()
	mockVPC.CreateRouteFn = func(_ context.Context, _, _ string, opts vpc.CreateRouteOptions) (*vpc.Route, error) {
		t.Errorf("CreateRoute must not be called while the uplink IP is 0.0.0.0 (got next hop %q)", opts.NextHopIP)
		return &vpc.Route{ID: "route-bad"}, nil
	}

	r := &Reconciler{
		NetworkResolver: localnetResolver("subnet-1", 300, "10.240.64.0/24"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "pending-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected requeue while waiting for the uplink IP")
	}
	if mockVPC.CallCount("CreateRoute") != 0 {
		t.Errorf("expected 0 CreateRoute calls, got %d", mockVPC.CallCount("CreateRoute"))
	}
}

// TestReconcile_DHCPLeasePersistence_CreatesPVC verifies the PVC the router pod
// mounts is actually created. buildPod attaches a volume referencing a claim
// named "<gateway>-dhcp-leases", but nothing created it, so enabling lease
// persistence left the pod Pending on an unbound claim indefinitely. The
// operator already held persistentvolumeclaims RBAC for this.
func TestReconcile_DHCPLeasePersistence_CreatesPVC(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("pvc-vng", "default", nil)
	vng.Spec.DHCP = &v1alpha1.RouterDHCP{
		Enabled: true,
		LeasePersistence: &v1alpha1.DHCPLeasePersistence{
			Enabled:          true,
			StorageSize:      "250Mi",
			StorageClassName: "fast-rbd",
		},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       vpc.NewMockClient(),
		ClusterID: "cluster-abc",
		VPCID:     "vpc-123",
		Zone:      "eu-de-1",
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "pvc-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	var pvc corev1.PersistentVolumeClaim
	key := types.NamespacedName{Name: "pvc-vng-dhcp-leases", Namespace: "default"}
	if err := fakeClient.Get(context.Background(), key, &pvc); err != nil {
		t.Fatalf("expected PVC %s to be created, got: %v", key.Name, err)
	}

	if sc := pvc.Spec.StorageClassName; sc == nil || *sc != "fast-rbd" {
		t.Errorf("expected storageClassName 'fast-rbd', got %v", sc)
	}
	if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "250Mi" {
		t.Errorf("expected 250Mi request, got %s", got.String())
	}
}

// TestReconcile_DHCPLeasePersistence_DisabledCreatesNoPVC verifies no claim is
// created when persistence is off — the pod mounts no volume in that case.
func TestReconcile_DHCPLeasePersistence_DisabledCreatesNoPVC(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("nopvc-vng", "default", nil)
	vng.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).WithObjects(vng).WithStatusSubresource(vng).Build()

	r := &Reconciler{
		Client: fakeClient, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nopvc-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	var pvc corev1.PersistentVolumeClaim
	err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "nopvc-vng-dhcp-leases", Namespace: "default"}, &pvc)
	if err == nil {
		t.Error("expected no PVC when lease persistence is disabled")
	}
}

// TestReconcile_PopulatesNetworkStatus verifies status.networks is filled in.
// It never was, so the console's gateway detail page rendered a red
// "not connected" badge for every network (NetworkGatewayDetailPage.tsx reads
// statusEntry.connected) and showed no DHCP pool, because the Go zero value of
// an unpopulated struct is false/empty.
func TestReconcile_PopulatesNetworkStatus(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("netstatus-vng", "default", nil)
	vng.Spec.Networks = []v1alpha1.NetworkAttachment{
		{
			Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24",
			DHCP: &v1alpha1.NetworkDHCP{
				Reservations: []v1alpha1.DHCPStaticReservation{
					{MAC: "02:00:00:00:00:01", IP: "10.100.0.50"},
				},
			},
		},
	}
	vng.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).WithObjects(vng).WithStatusSubresource(vng).Build()

	r := &Reconciler{
		Client: fakeClient, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "netstatus-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	var got v1alpha1.VPCNetworkGateway
	if err := fakeClient.Get(context.Background(),
		types.NamespacedName{Name: "netstatus-vng", Namespace: "default"}, &got); err != nil {
		t.Fatalf("Get: %v", err)
	}

	if len(got.Status.Networks) != 1 {
		t.Fatalf("expected 1 network status entry, got %d", len(got.Status.Networks))
	}
	ns := got.Status.Networks[0]
	if ns.Name != "app-net" {
		t.Errorf("expected name 'app-net', got %q", ns.Name)
	}
	if ns.Address != "10.100.0.1/24" {
		t.Errorf("expected address '10.100.0.1/24', got %q", ns.Address)
	}
	if ns.DHCP == nil {
		t.Fatal("expected DHCP status for a DHCP-enabled network")
	}
	if !ns.DHCP.Enabled {
		t.Error("expected DHCP.Enabled true")
	}
	if ns.DHCP.PoolStart == "" || ns.DHCP.PoolEnd == "" {
		t.Errorf("expected a reported DHCP pool, got start=%q end=%q", ns.DHCP.PoolStart, ns.DHCP.PoolEnd)
	}
	if ns.DHCP.ReservationCount != 1 {
		t.Errorf("expected ReservationCount 1, got %d", ns.DHCP.ReservationCount)
	}
}

// TestReconcile_NetworkStatus_NoDHCP verifies a network without DHCP reports no
// DHCP block rather than an empty one implying a broken server.
func TestReconcile_NetworkStatus_NoDHCP(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("nodhcp-vng", "default", nil)
	vng.Spec.Networks = []v1alpha1.NetworkAttachment{
		{Name: "plain-net", Kind: "ClusterUserDefinedNetwork", Address: "10.101.0.1/24"},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).WithObjects(vng).WithStatusSubresource(vng).Build()

	r := &Reconciler{
		Client: fakeClient, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nodhcp-vng", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	var got v1alpha1.VPCNetworkGateway
	_ = fakeClient.Get(context.Background(),
		types.NamespacedName{Name: "nodhcp-vng", Namespace: "default"}, &got)
	if len(got.Status.Networks) != 1 {
		t.Fatalf("expected 1 network status entry, got %d", len(got.Status.Networks))
	}
	if got.Status.Networks[0].DHCP != nil {
		t.Error("expected no DHCP block when DHCP is not enabled")
	}
}

// TestReconcile_InvalidSpecSetsErrorAndCreatesNothing verifies a gateway with
// shell syntax in a spec value is refused before any VPC call or pod exists.
func TestReconcile_InvalidSpecSetsErrorAndCreatesNothing(t *testing.T) {
	scheme := newTestScheme()

	vng := makeVNG("bad-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Spec.Networks[0].Address = "10.0.0.1/24 dev net1; reboot #"

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vng).
		WithStatusSubresource(vng).
		Build()
	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          fakeClient,
		Scheme:          scheme,
		VPC:             mockVPC,
		ClusterID:       "cluster-abc",
		GatewayImage:    testRouterImage,
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "bad-vng", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter != 0 || result.Requeue {
		t.Errorf("an invalid spec must not requeue, got %+v", result)
	}

	updated := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "bad-vng", Namespace: "default"}, updated); err != nil {
		t.Fatalf("get gateway: %v", err)
	}
	if updated.Status.Phase != "Error" {
		t.Errorf("expected Phase=Error, got %q", updated.Status.Phase)
	}
	if want := "invalid spec: spec.networks[0].address: "; !strings.HasPrefix(updated.Status.Message, want) {
		t.Errorf("expected message starting %q, got %q", want, updated.Status.Message)
	}
	if n := mockVPC.CallCount("CreateVNI"); n != 0 {
		t.Errorf("expected no CreateVNI calls, got %d", n)
	}
	pods := &corev1.PodList{}
	if err := fakeClient.List(context.Background(), pods); err != nil {
		t.Fatalf("list pods: %v", err)
	}
	if len(pods.Items) != 0 {
		t.Errorf("expected no pods, got %d", len(pods.Items))
	}
}

// TestSetFailedStatus_RecordsReasonAndReturnsUpdateError verifies the reason
// becomes the Ready condition's reason and a failed status write is returned
// so the controller retries.
func TestSetFailedStatus_RecordsReasonAndReturnsUpdateError(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("fail-vng", "default", nil)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vng).WithStatusSubresource(vng).Build()
	r := &Reconciler{Client: fakeClient, Scheme: scheme}

	if err := r.setFailedStatus(context.Background(), vng, "PodFailed", "boom"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := &v1alpha1.VPCNetworkGateway{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "fail-vng", Namespace: "default"}, got); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range got.Status.Conditions {
		if c.Type == "Ready" && c.Status == metav1.ConditionFalse && c.Reason == "PodFailed" && c.Message == "boom" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a Ready=False condition with reason PodFailed, got %+v", got.Status.Conditions)
	}

	gone := makeVNG("gone-vng", "default", nil)
	if err := r.setFailedStatus(context.Background(), gone, "PodFailed", "boom"); err == nil {
		t.Error("expected the status update error to be returned")
	}
}
