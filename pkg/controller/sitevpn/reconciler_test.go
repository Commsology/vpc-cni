package sitevpn

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const testCluster = "c1"

func newScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return s
}

func siteVPN() *v1alpha1.VPCSiteVPN {
	v := validVPN()
	v.Name, v.Namespace = "hq", "ns"
	return v
}

func syncedSubnet() *v1alpha1.VPCSubnet {
	s := subnetOf("10.20.0.0/28")
	s.Name, s.Namespace = "vpn-subnet", "ns"
	s.Status = v1alpha1.VPCSubnetStatus{SyncStatus: "Synced", SubnetID: "subnet-1"}
	return s
}

// vpcWithSubnet is a mock whose VPC has one empty subnet in zone z1.
func vpcWithSubnet() *vpc.MockClient {
	m := vpc.NewMockClient()
	m.GetSubnetFn = func(context.Context, string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "subnet-1", Zone: "z1"}, nil
	}
	m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{{ID: "subnet-1", CIDR: "10.20.0.0/28", Zone: "z1"}, {ID: "subnet-2", CIDR: "10.20.0.16/28", Zone: "z2"}}, nil
	}
	m.ListSubnetReservedIPsFn = func(context.Context, string) ([]vpc.ReservedIP, error) { return nil, nil }
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) { return nil, nil }
	m.ListRoutingTablesFn = func(context.Context, string) ([]vpc.RoutingTable, error) {
		return []vpc.RoutingTable{{ID: "rt-1", IsDefault: true}}, nil
	}
	m.ListVPCAddressPrefixesFn = func(context.Context, string) ([]vpc.AddressPrefix, error) {
		return []vpc.AddressPrefix{{Name: "prefix-z1", CIDR: "10.20.0.0/24"}}, nil
	}
	return m
}

func newReconciler(m *vpc.MockClient, objs ...*v1alpha1.VPCSiteVPN) *Reconciler {
	b := fake.NewClientBuilder().WithScheme(newScheme())
	for _, o := range objs {
		b = b.WithObjects(o).WithStatusSubresource(o)
	}
	return &Reconciler{Client: b.Build(), Scheme: newScheme(), VPC: m, ClusterID: testCluster, VPCID: "vpc-1"}
}

func TestEnsureGateway_CreatesWithTheGeneratedName(t *testing.T) {
	m := vpcWithSubnet()
	var got vpc.CreateVPNGatewayOptions
	m.CreateVPNGatewayFn = func(_ context.Context, o vpc.CreateVPNGatewayOptions) (*vpc.VPNGateway, error) {
		got = o
		return &vpc.VPNGateway{ID: "gw-1", Name: o.Name, Mode: o.Mode}, nil
	}
	r := newReconciler(m)

	gw, err := r.ensureGateway(context.Background(), siteVPN(), "subnet-1")
	if err != nil {
		t.Fatal(err)
	}
	if gw.ID != "gw-1" || got.SubnetID != "subnet-1" || got.Mode != "route" {
		t.Fatalf("unexpected create: gw=%+v opts=%+v", gw, got)
	}
	if !strings.HasPrefix(got.Name, "rovs-c1-vpngw-ns-hq-") || !vpc.HasGeneratedName(got.Name, testCluster) {
		t.Fatalf("name %q is not the generated name", got.Name)
	}
	if got.ClusterID != testCluster {
		t.Fatalf("gateway not tagged for the cluster: %+v", got)
	}
}

func TestEnsureGateway_FindsAnExistingOneByNameAndDoesNotCreate(t *testing.T) {
	m := vpcWithSubnet()
	r := newReconciler(m)
	name := r.gatewayName(siteVPN())
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) {
		return []vpc.VPNGateway{{ID: "gw-9", Name: name, Mode: "route", SubnetID: "subnet-1"}}, nil
	}

	gw, err := r.ensureGateway(context.Background(), siteVPN(), "subnet-1")
	if err != nil {
		t.Fatal(err)
	}
	if gw.ID != "gw-9" || m.CallCount("CreateVPNGateway") != 0 {
		t.Fatalf("want the existing gateway and no create, got %+v, creates=%d", gw, m.CallCount("CreateVPNGateway"))
	}
}

func TestEnsureGateway_ZoneOccupiedByAnotherResource_FailsNamingTheOwner(t *testing.T) {
	m := vpcWithSubnet()
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) {
		return []vpc.VPNGateway{{ID: "gw-other", Name: "rovs-c1-vpngw-other-abc123", Mode: "route", SubnetID: "subnet-1"}}, nil
	}
	r := newReconciler(m)

	_, err := r.ensureGateway(context.Background(), siteVPN(), "subnet-1")
	if err == nil || !strings.Contains(err.Error(), "rovs-c1-vpngw-other-abc123") {
		t.Fatalf("want an error naming the owner, got %v", err)
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("must not create when the zone is taken")
	}
}

func TestEnsureGateway_AdoptsOnlyATaggedID(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.GatewayID = "gw-adopt"
	for _, tc := range []struct {
		name    string
		tags    []string
		wantErr bool
	}{
		{"tagged", []string{vpc.ClusterTag(testCluster)}, false},
		{"untagged", []string{"env:prod"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := vpcWithSubnet()
			m.GetVPNGatewayFn = func(context.Context, string) (*vpc.VPNGateway, error) {
				return &vpc.VPNGateway{ID: "gw-adopt", Name: "theirs", CRN: "crn:gw", Mode: "route", SubnetID: "subnet-1"}, nil
			}
			m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return tc.tags, nil }
			r := newReconciler(m)

			gw, err := r.ensureGateway(context.Background(), vpn, "subnet-1")
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "tag") {
					t.Fatalf("want a tag error, got %v", err)
				}
				return
			}
			if err != nil || gw.ID != "gw-adopt" {
				t.Fatalf("want adopted gw-adopt, got %+v, %v", gw, err)
			}
			if m.CallCount("CreateVPNGateway") != 0 {
				t.Fatal("adoption must not create")
			}
		})
	}
}

func TestEnsureGateway_RefusesASubnetWithOtherResources(t *testing.T) {
	m := vpcWithSubnet()
	m.ListSubnetReservedIPsFn = func(context.Context, string) ([]vpc.ReservedIP, error) {
		return []vpc.ReservedIP{{ID: "rip-1", Name: "vni-ip", TargetID: "vni-1"}}, nil
	}
	r := newReconciler(m)

	_, err := r.ensureGateway(context.Background(), siteVPN(), "subnet-1")
	if err == nil || !strings.Contains(err.Error(), "other resource") {
		t.Fatalf("want an 'other resource' error, got %v", err)
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("must not create in a shared subnet")
	}
}

func reconcileOnce(t *testing.T, r *Reconciler) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "hq"}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

func TestReconcile_ValidationErrorSetsFailedAndCreatesNothing(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.Connections[0].PSKRef = nil
	m := vpcWithSubnet()
	r := newReconciler(m, vpn)
	if err := r.Create(context.Background(), syncedSubnet()); err != nil {
		t.Fatal(err)
	}

	reconcileOnce(t, r)

	got := &v1alpha1.VPCSiteVPN{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "hq"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, "pskRef") {
		t.Fatalf("want Failed naming pskRef, got %q %q", got.Status.Phase, got.Status.Message)
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("a spec that fails validation must create nothing")
	}
}

func TestReconcile_WaitsForTheSubnetToBeSynced(t *testing.T) {
	m := vpcWithSubnet()
	r := newReconciler(m, siteVPN())
	pending := syncedSubnet()
	pending.Status = v1alpha1.VPCSubnetStatus{SyncStatus: "Pending"}
	if err := r.Create(context.Background(), pending); err != nil {
		t.Fatal(err)
	}

	res := reconcileOnce(t, r)

	if res.RequeueAfter == 0 {
		t.Fatal("want a requeue while the subnet is not synced")
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("must not create before the subnet exists in VPC")
	}
}

func TestReconcile_RecordsTheGatewayAtOnceAndRequeuesWhileItIsNotStable(t *testing.T) {
	m := vpcWithSubnet()
	m.CreateVPNGatewayFn = func(_ context.Context, o vpc.CreateVPNGatewayOptions) (*vpc.VPNGateway, error) {
		return &vpc.VPNGateway{ID: "gw-1", Name: o.Name, Mode: o.Mode, Status: "pending", Zone: "z1"}, nil
	}
	r := newReconciler(m, siteVPN())
	if err := r.Create(context.Background(), syncedSubnet()); err != nil {
		t.Fatal(err)
	}

	res := reconcileOnce(t, r)

	got := &v1alpha1.VPCSiteVPN{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "hq"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.VPNGatewayID != "gw-1" || !vpc.HasGeneratedName(got.Status.CreatedName, testCluster) {
		t.Fatalf("gateway not recorded: %+v", got.Status)
	}
	if got.Status.Phase != "Provisioning" || res.RequeueAfter == 0 {
		t.Fatalf("want Provisioning with a requeue, got %q %v", got.Status.Phase, res)
	}
}

func vpnWithStates(states ...string) *v1alpha1.VPCSiteVPN {
	vpn := siteVPN()
	for i, s := range states {
		vpn.Status.Connections = append(vpn.Status.Connections,
			v1alpha1.VPNConnectionStatus{Name: fmt.Sprintf("c%d", i), State: s})
	}
	return vpn
}

func TestPhase_ReadyOnlyWhenEveryEnabledConnectionIsUp(t *testing.T) {
	for _, tc := range []struct {
		states []string
		want   string
	}{
		{[]string{"Up", "Up"}, "Ready"},
		{[]string{"Up", "Connecting"}, "Provisioning"},
		{[]string{"Connecting"}, "Provisioning"},
	} {
		if got, _ := phaseOf(vpnWithStates(tc.states...)); got != tc.want {
			t.Errorf("%v: want %s, got %s", tc.states, tc.want, got)
		}
	}
}

func TestPhase_DegradedWhenOneEnabledConnectionIsDown(t *testing.T) {
	got, msg := phaseOf(vpnWithStates("Up", "Down"))
	if got != "Degraded" || !strings.Contains(msg, "1 of 2") {
		t.Fatalf("want Degraded saying 1 of 2 are up, got %s %q", got, msg)
	}
}

func TestPhase_DisabledConnectionsDoNotCount(t *testing.T) {
	if got, _ := phaseOf(vpnWithStates("Up", "Disabled")); got != "Ready" {
		t.Fatalf("a disabled connection must not hold the phase back, got %s", got)
	}
	if got, _ := phaseOf(vpnWithStates("Disabled")); got != "Ready" {
		t.Fatalf("all connections disabled is a deliberate state, got %s", got)
	}
}

// stableRig is a reconciler whose VPN gateway exists, is stable and holds one
// connection in the given VPC status.
func stableRig(t *testing.T, connStatus string) (*Reconciler, *v1alpha1.VPCSiteVPN) {
	t.Helper()
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-1"
	m := vpcWithSubnet()
	r := newReconciler(m, vpn)
	r.AllowedRoutingTableIDs = []string{"rt-1"}
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) {
		return []vpc.VPNGateway{{ID: "gw-1", Name: r.gatewayName(vpn), Mode: "route", SubnetID: "subnet-1", Status: "stable", PublicIPs: []string{"169.1.2.3"}}}, nil
	}
	m.ListVPNConnectionsFn = func(context.Context, string) ([]vpc.VPNConnection, error) {
		return []vpc.VPNConnection{{ID: "vc-1", Name: r.connectionName(vpn, "hq"), Status: connStatus, AdminStateUp: true, PeerAddress: "203.0.113.10"}}, nil
	}
	m.ListRoutesFn = func(context.Context, string, string) ([]vpc.Route, error) { return nil, nil }
	m.CreateRouteFn = func(_ context.Context, _, _ string, o vpc.CreateRouteOptions) (*vpc.Route, error) {
		return &vpc.Route{ID: "route-1", Name: o.Name}, nil
	}
	if err := r.Create(context.Background(), syncedSubnet()); err != nil {
		t.Fatal(err)
	}
	return r, vpn
}

func TestStatus_PublicIPsFromTheGateway(t *testing.T) {
	r, _ := stableRig(t, "up")

	res := reconcileOnce(t, r)

	got := &v1alpha1.VPCSiteVPN{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "hq"}, got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Status.PublicIPs, []string{"169.1.2.3"}) || got.Status.Phase != "Ready" {
		t.Fatalf("want the gateway's public IP and Ready, got %v %q", got.Status.PublicIPs, got.Status.Phase)
	}
	if !slices.Equal(got.Status.RouteIDs, []string{"route-1"}) {
		t.Fatalf("want the route recorded by ID, got %v", got.Status.RouteIDs)
	}
	if res.RequeueAfter != quietInterval {
		t.Fatalf("a Ready VPN is looked at every %v, got %v", quietInterval, res.RequeueAfter)
	}
}

func TestStatus_RequeuesSoonWhileAConnectionIsNotUp(t *testing.T) {
	r, _ := stableRig(t, "down")
	if res := reconcileOnce(t, r); res.RequeueAfter != busyInterval {
		t.Fatalf("want a requeue after %v, got %v", busyInterval, res.RequeueAfter)
	}
}

func TestMetrics_ConnectionStateGauge(t *testing.T) {
	t.Run("set from the connection state", func(t *testing.T) {
		r, _ := stableRig(t, "up")
		reconcileOnce(t, r)
		if got := testutil.ToFloat64(metrics.SiteVPNConnectionUp.WithLabelValues("ns", "hq", "hq")); got != 1 {
			t.Fatalf("want 1 for an Up connection, got %v", got)
		}
	})
	t.Run("removed on delete", func(t *testing.T) {
		f := newDeleteFixture(t, nil)
		metrics.SiteVPNConnectionUp.WithLabelValues("ns", "hq", "hq").Set(1)
		before := testutil.CollectAndCount(metrics.SiteVPNConnectionUp)
		f.run(t)
		if after := testutil.CollectAndCount(metrics.SiteVPNConnectionUp); after != before-1 {
			t.Fatalf("want the series removed, series before=%d after=%d", before, after)
		}
	})
}

func TestGeneratedName_HashIsLongEnoughAndSeparatesNamesThatCleanUpAlike(t *testing.T) {
	r := newReconciler(vpc.NewMockClient())
	a, b := siteVPN(), siteVPN()
	a.Namespace, a.Name = "team.a", "vpn"
	b.Namespace, b.Name = "team-a", "vpn"

	na, nb := r.gatewayName(a), r.gatewayName(b)

	if na == nb {
		t.Fatalf("two different objects got the same name %q", na)
	}
	hash := na[strings.LastIndex(na, "-")+1:]
	if len(hash) != 10 {
		t.Fatalf("want a 10-character hash, got %q in %q", hash, na)
	}
}

func TestEnsureGateway_AGatewayFoundInAnotherModeIsRefused(t *testing.T) {
	m := vpcWithSubnet()
	r := newReconciler(m)
	vpn := siteVPN()
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) {
		return []vpc.VPNGateway{{ID: "gw-9", Name: r.gatewayName(vpn), Mode: "policy", SubnetID: "subnet-1"}}, nil
	}

	_, err := r.ensureGateway(context.Background(), vpn, "subnet-1")

	if err == nil || !strings.Contains(err.Error(), "mode") {
		t.Fatalf("want a mode refusal, got %v", err)
	}
}

func TestReconcile_GatewayIDCannotChangeAfterTheGatewayIsRecorded(t *testing.T) {
	r, vpn := stableRig(t, "up")
	reconcileOnce(t, r)

	cur := &v1alpha1.VPCSiteVPN{}
	key := types.NamespacedName{Namespace: "ns", Name: "hq"}
	if err := r.Get(context.Background(), key, cur); err != nil {
		t.Fatal(err)
	}
	cur.Spec.GatewayID = "gw-someone-else"
	if err := r.Update(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
	_ = vpn

	reconcileOnce(t, r)

	if err := r.Get(context.Background(), key, cur); err != nil {
		t.Fatal(err)
	}
	if cur.Status.Phase != "Failed" || !strings.Contains(cur.Status.Message, "gatewayID") {
		t.Fatalf("want Failed naming gatewayID, got %q %q", cur.Status.Phase, cur.Status.Message)
	}
}

func TestReconcile_RecordsTheGatewayBeforeTheConnectionsRun(t *testing.T) {
	r, _ := stableRig(t, "up")
	m := r.VPC.(*vpc.MockClient)
	m.ListVPNConnectionsFn = func(context.Context, string) ([]vpc.VPNConnection, error) {
		return nil, errors.New("VPC API unavailable")
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "hq"}}); err == nil {
		t.Fatal("the list error should be returned")
	}

	got := &v1alpha1.VPCSiteVPN{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "hq"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.VPNGatewayID != "gw-1" {
		t.Fatalf("the gateway ID must be saved before later steps can fail, got %+v", got.Status)
	}
}
