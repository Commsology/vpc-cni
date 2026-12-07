package networkgateway

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

type roomyHeadroom struct{}

func (roomyHeadroom) Headroom(context.Context) (v1alpha1.AccountHeadroom, error) {
	n := int32(100)
	return v1alpha1.AccountHeadroom{FloatingIPs: &n, PublicAddressRanges: &n}, nil
}

func i32(n int32) *int32 { return &n }

func teamA(spec v1alpha1.TenantSpec) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: spec}
}

func netsAllowed() v1alpha1.TenantAllow {
	return v1alpha1.TenantAllow{Networks: []string{"uplink-net", "app-net"}}
}

// seenTenants records the Tenant field of every create call.
type seenTenants struct {
	mu   sync.Mutex
	vni  []string
	fip  []string
	par  []string
	rtab []string
}

func tenantGW(t *testing.T, uplink *v1alpha1.UplinkSpec, tn *v1alpha1.Tenant) (*Reconciler, client.Client, *vpc.MockClient, *seenTenants) {
	t.Helper()
	scheme := newTestScheme()
	vng := makeVNG("gw", "team-a", uplink)
	b := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vng).WithStatusSubresource(vng)
	if tn != nil {
		b = b.WithObjects(tn)
	}
	cl := b.Build()
	seen := &seenTenants{}
	m := vpc.NewMockClient()
	m.CreateVNIFn = func(_ context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
		seen.mu.Lock()
		seen.vni = append(seen.vni, o.Tenant)
		seen.mu.Unlock()
		return &vpc.VNI{ID: "vni-1", MACAddress: "fa:16:3e:aa:bb:01", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.240.5.1"}}, nil
	}
	m.CreateFloatingIPFn = func(_ context.Context, o vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		seen.mu.Lock()
		seen.fip = append(seen.fip, o.Tenant)
		seen.mu.Unlock()
		return &vpc.FloatingIP{ID: "fip-1", Address: "52.116.1.1"}, nil
	}
	m.ListPublicAddressRangesFn = func(context.Context, string) ([]vpc.PublicAddressRange, error) { return nil, nil }
	m.CreatePublicAddressRangeFn = func(_ context.Context, o vpc.CreatePublicAddressRangeOptions) (*vpc.PublicAddressRange, error) {
		seen.mu.Lock()
		seen.par = append(seen.par, o.Tenant)
		seen.mu.Unlock()
		return &vpc.PublicAddressRange{ID: "par-1", CIDR: "52.116.10.0/32"}, nil
	}
	m.CreateRoutingTableFn = func(_ context.Context, _ string, o vpc.CreateRoutingTableOptions) (*vpc.RoutingTable, error) {
		seen.mu.Lock()
		seen.rtab = append(seen.rtab, o.Tenant)
		seen.mu.Unlock()
		return &vpc.RoutingTable{ID: "rt-1", RouteInternetIngress: true}, nil
	}
	m.CreateRouteFn = func(_ context.Context, _, _ string, o vpc.CreateRouteOptions) (*vpc.Route, error) {
		return &vpc.Route{ID: "route-1", Destination: o.Destination}, nil
	}
	m.ListRoutingTablesFn = defaultRoutingTableMock(t)
	m.ListRoutesFn = emptyRouteListMock()
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          cl, Scheme: scheme, VPC: m, ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		Tenants: &tenant.Admitter{Dir: &tenant.Directory{Reader: cl}, Reader: cl, Headroom: roomyHeadroom{}},
	}
	return r, cl, m, seen
}

func reconcileTenantGW(t *testing.T, r *Reconciler) (ctrl.Result, error) {
	t.Helper()
	return r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "team-a"}})
}

func gwNow(t *testing.T, cl client.Client) *v1alpha1.VPCNetworkGateway {
	t.Helper()
	var got v1alpha1.VPCNetworkGateway
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "team-a"}, &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

func TestReconcile_GatewayTenantAdoptFIPNotListedRefused(t *testing.T) {
	up := &v1alpha1.UplinkSpec{Network: "uplink-net", FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true, ID: "fip-x"}}
	r, cl, m, _ := tenantGW(t, up, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: netsAllowed()}))
	if _, err := reconcileTenantGW(t, r); err != nil {
		t.Fatal(err)
	}
	got := gwNow(t, cl)
	if got.Status.Phase != "Error" || !strings.Contains(got.Status.Message, `tenant "a" may not use floating IP fip-x`) {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
	if n := m.CallCount("CreateVNI"); n != 0 {
		t.Fatalf("CreateVNI called %d times for a refused gateway", n)
	}
}

func TestReconcile_GatewayQuotaPendingNoVNI(t *testing.T) {
	up := &v1alpha1.UplinkSpec{Network: "uplink-net"}
	r, cl, m, _ := tenantGW(t, up, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: netsAllowed(), Quota: v1alpha1.TenantQuota{Gateways: i32(0)}}))
	res, err := reconcileTenantGW(t, r)
	if err != nil || res.RequeueAfter != 5*time.Minute {
		t.Fatalf("Reconcile = %+v, %v; want a 5 minute wait", res, err)
	}
	got := gwNow(t, cl)
	if got.Status.Phase != "Pending" || got.Status.Message != "QuotaExceeded: gateways 0/0" {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
	if m.CallCount("CreateVNI") != 0 {
		t.Fatal("no VNI may be made while the gateway waits for quota")
	}
}

func TestReconcile_GatewayCreatesTaggedForTenant(t *testing.T) {
	up := &v1alpha1.UplinkSpec{
		Network:            "uplink-net",
		FloatingIP:         &v1alpha1.GatewayFloatingIP{Enabled: true},
		PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, PrefixLength: 32},
	}
	r, cl, _, seen := tenantGW(t, up, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: netsAllowed()}))
	if _, err := reconcileTenantGW(t, r); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]string{"VNI": seen.vni, "floating IP": seen.fip, "address range": seen.par, "routing table": seen.rtab} {
		if len(got) != 1 || got[0] != "a" {
			t.Errorf("%s created with tenants %v, want [a]", name, got)
		}
	}
	want := v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{Gateways: 1, VNIs: 1, FloatingIPs: 1, PublicAddressRanges: 1}}
	if g := gwNow(t, cl).Status.Tenant; g == nil || *g != want {
		t.Fatalf("grant = %+v, want %+v", g, want)
	}
}

func TestReconcile_GatewayNoUplinkCountsOnlyGateway(t *testing.T) {
	r, cl, m, _ := tenantGW(t, nil, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: netsAllowed(),
		Quota: v1alpha1.TenantQuota{VNIs: i32(0), FloatingIPs: i32(0), PublicAddressRanges: i32(0)}}))
	if _, err := reconcileTenantGW(t, r); err != nil {
		t.Fatal(err)
	}
	want := v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{Gateways: 1}}
	if g := gwNow(t, cl).Status.Tenant; g == nil || *g != want {
		t.Fatalf("grant = %+v, want %+v: a router with no uplink holds no VPC resource", g, want)
	}
	if m.CallCount("CreateVNI") != 0 {
		t.Fatal("no uplink, no VNI")
	}
}

func TestReconcile_GatewayPlatformNoTenantTag(t *testing.T) {
	up := &v1alpha1.UplinkSpec{Network: "uplink-net", FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true}}
	r, cl, _, seen := tenantGW(t, up, teamA(v1alpha1.TenantSpec{Namespaces: []string{"other-ns"}}))
	if _, err := reconcileTenantGW(t, r); err != nil {
		t.Fatal(err)
	}
	if len(seen.vni) != 1 || seen.vni[0] != "" || len(seen.fip) != 1 || seen.fip[0] != "" {
		t.Fatalf("platform creates carried tenants vni=%v fip=%v, want empty", seen.vni, seen.fip)
	}
	if gwNow(t, cl).Status.Tenant != nil {
		t.Fatal("a platform gateway holds no grant")
	}
}
