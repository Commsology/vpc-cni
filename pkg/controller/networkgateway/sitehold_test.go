package networkgateway

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// drSite is the VPCSite named dr in the given spec and applied states.
func drSite(state, applied, mode string) *v1alpha1.VPCSite {
	return &v1alpha1.VPCSite{
		ObjectMeta: metav1.ObjectMeta{Name: "dr"},
		Spec:       v1alpha1.VPCSiteSpec{Name: "dr", State: state, StandbyMode: mode, Epoch: 2},
		Status:     v1alpha1.VPCSiteStatus{State: applied, Epoch: 1},
	}
}

// holdRig is a gateway with a floating IP, one VPC route and a public range,
// on the dr site, with a VPC mock that records what it was asked to do.
type holdRig struct {
	r       *Reconciler
	vpc     *vpc.MockClient
	cl      client.Client
	vng     *v1alpha1.VPCNetworkGateway
	created []vpc.CreateFloatingIPOptions
	bound   []string // UpdateFloatingIP targets, in order ("" = unbind)
	routes  []string // CreateRoute destinations
	deleted []string // DeleteRoute "table/id"
}

func newHoldRig(t *testing.T, objs ...client.Object) *holdRig {
	t.Helper()
	scheme := newTestScheme()
	vng := makeVNG("gw", "default", &v1alpha1.UplinkSpec{
		Network:            "uplink-net",
		FloatingIP:         &v1alpha1.GatewayFloatingIP{Enabled: true},
		PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, PrefixLength: 32},
		VPCRoutes:          []v1alpha1.VPCRouteSpec{{Destination: "10.254.30.0/24"}},
	})
	// The uplink's NAD, which the route VNI's NAD copies.
	objs = append(objs, nadWithConfig("default", "uplink-net", uplinkNADConfig))
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs, vng)...).WithStatusSubresource(vng).Build()
	rig := &holdRig{cl: cl, vng: vng, vpc: vpc.NewMockClient()}
	m := rig.vpc
	m.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-1", MACAddress: "fa:16:3e:aa:bb:cc", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.240.2.5"}}, nil
	}
	target := "" // the created floating IP's target, as the VPC holds it
	m.CreateFloatingIPFn = func(ctx context.Context, opts vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		rig.created = append(rig.created, opts)
		target = opts.VNIID
		return &vpc.FloatingIP{ID: "fip-1", Address: "52.116.1.100", Target: opts.VNIID}, nil
	}
	m.GetFloatingIPFn = func(ctx context.Context, id string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Address: "52.116.1.100", Target: target}, nil
	}
	m.UpdateFloatingIPFn = func(ctx context.Context, id string, opts vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		rig.bound = append(rig.bound, opts.TargetID)
		target = opts.TargetID
		return &vpc.FloatingIP{ID: id, Address: "52.116.1.100", Target: opts.TargetID}, nil
	}
	m.ListRoutingTablesFn = defaultRoutingTableMock(t)
	m.ListRoutesFn = emptyRouteListMock()
	m.CreateRouteFn = func(ctx context.Context, vpcID, rtID string, opts vpc.CreateRouteOptions) (*vpc.Route, error) {
		rig.routes = append(rig.routes, opts.Destination)
		return &vpc.Route{ID: "route-" + opts.Destination, Destination: opts.Destination}, nil
	}
	m.DeleteRouteFn = func(ctx context.Context, vpcID, rtID, id string) error {
		rig.deleted = append(rig.deleted, rtID+"/"+id)
		return nil
	}
	m.ListPublicAddressRangesFn = func(ctx context.Context, vpcID string) ([]vpc.PublicAddressRange, error) { return nil, nil }
	m.CreatePublicAddressRangeFn = func(ctx context.Context, opts vpc.CreatePublicAddressRangeOptions) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: "par-1", CIDR: "150.240.1.0/32"}, nil
	}
	m.CreateRoutingTableFn = func(ctx context.Context, vpcID string, opts vpc.CreateRoutingTableOptions) (*vpc.RoutingTable, error) {
		return &vpc.RoutingTable{ID: "rt-ingress", Name: opts.Name, RouteInternetIngress: true}, nil
	}
	rig.r = &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          cl,
		Scheme:          scheme,
		VPC:             m,
		ClusterID:       "cluster-abc",
		VPCID:           "vpc-123",
		Zone:            "eu-de-1",
		SiteName:        "dr",
	}
	return rig
}

func (h *holdRig) reconcile(t *testing.T) *v1alpha1.VPCNetworkGateway {
	t.Helper()
	key := types.NamespacedName{Name: "gw", Namespace: "default"}
	if _, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCNetworkGateway{}
	if err := h.cl.Get(context.Background(), key, got); err != nil {
		t.Fatal(err)
	}
	return got
}

// liveGateway is the rig's gateway after a pass, with a VNI, a floating IP
// (target given), one route of its own and a public range with its table.
func (h *holdRig) liveGateway(fipTarget string) *v1alpha1.VPCNetworkGateway {
	gw := h.vng.DeepCopy()
	gw.Status.UplinkVNIID, gw.Status.UplinkIP = "vni-1", "10.240.2.5"
	gw.Status.FloatingIPID, gw.Status.FloatingIP = "fip-1", "52.116.1.100"
	gw.Status.VPCRouteIDs = []string{"route-1"}
	gw.Status.PublicAddressRangeID, gw.Status.PublicAddressRangeCIDR = "par-1", "150.240.1.0/32"
	gw.Status.IngressRoutingTableID = "rt-ingress"
	h.vpc.GetFloatingIPFn = func(ctx context.Context, id string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Address: "52.116.1.100", Target: fipTarget}, nil
	}
	h.vpc.ListRoutesFn = func(ctx context.Context, vpcID, rtID string) ([]vpc.Route, error) {
		if rtID == "rt-ingress" {
			return []vpc.Route{{ID: "ing-1", Destination: "150.240.1.0/32"}}, nil
		}
		return []vpc.Route{{ID: "route-1", Destination: "10.254.30.0/24", Name: h.r.vpcName(gw, "ng-route", gw.Name+"/10.254.30.0/24")}}, nil
	}
	return gw
}

func TestGateway_Warm_CreatesUnboundFloatingIP(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", ""))
	got := h.reconcile(t)
	if len(h.created) != 1 || h.created[0].VNIID != "" || h.created[0].Zone != "eu-de-1" {
		t.Fatalf("CreateFloatingIP = %+v, want one call with no VNI in zone eu-de-1", h.created)
	}
	for _, b := range h.bound {
		if b != "" {
			t.Fatalf("floating IP bound to %q on a Warm standby", b)
		}
	}
	if got.Status.SiteHold != "Warm" || got.Status.FloatingIPID != "fip-1" || !got.Status.FloatingIPHeld {
		t.Fatalf("siteHold %q, floatingIPID %q", got.Status.SiteHold, got.Status.FloatingIPID)
	}
}

func TestGateway_Warm_UnbindsOwnFloatingIP(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("vni-1")
	gw.Status.SiteHold = "Warm"
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 1 || h.bound[0] != "" || !gw.Status.FloatingIPHeld {
		t.Fatalf("UpdateFloatingIP targets = %v, held %v; want one unbind, marked held", h.bound, gw.Status.FloatingIPHeld)
	}
}

func TestGateway_Warm_LeavesForeignFloatingIP(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("vni-other")
	gw.Status.SiteHold = "Warm"
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 0 {
		t.Fatalf("UpdateFloatingIP targets = %v, want none", h.bound)
	}
}

func TestGateway_Warm_DeletesOwnRoutesCreatesNone(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("vni-1")
	gw.Status.SiteHold = "Warm"
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if !contains(h.deleted, "rt-default/route-1") || len(h.routes) != 0 || len(gw.Status.VPCRouteIDs) != 0 {
		t.Fatalf("deleted %v, created %v, status %v", h.deleted, h.routes, gw.Status.VPCRouteIDs)
	}
}

func TestGateway_Warm_KeepsRangeAndTableNoIngressRoute(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", ""))
	got := h.reconcile(t)
	if h.vpc.CallCount("CreatePublicAddressRange") != 1 || h.vpc.CallCount("CreateRoutingTable") != 1 {
		t.Fatalf("range %d, table %d, want 1 each", h.vpc.CallCount("CreatePublicAddressRange"), h.vpc.CallCount("CreateRoutingTable"))
	}
	if len(h.routes) != 0 || got.Status.IngressRoutingTableID != "rt-ingress" {
		t.Fatalf("routes created %v, ingress table %q", h.routes, got.Status.IngressRoutingTableID)
	}
}

func TestGateway_Warm_DeletesIngressRoute(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("vni-1")
	gw.Status.SiteHold = "Warm"
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if !contains(h.deleted, "rt-ingress/ing-1") {
		t.Fatalf("deleted %v, want the ingress route", h.deleted)
	}
}

func TestGateway_Active_BindsHeldFloatingIP(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("")
	gw.Status.FloatingIPHeld = true
	gw.Status.VPCRouteIDs = nil
	h.vpc.ListRoutesFn = emptyRouteListMock()
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 1 || h.bound[0] != "vni-1" || gw.Status.FloatingIPHeld {
		t.Fatalf("UpdateFloatingIP targets = %v, held %v; want one bind to vni-1 and the mark cleared", h.bound, gw.Status.FloatingIPHeld)
	}
	if !contains(h.routes, "10.254.30.0/24") || !contains(h.routes, "150.240.1.0/32") {
		t.Fatalf("routes created %v, want the VPC route and the ingress route", h.routes)
	}
}

func TestGateway_BecomingActive_StaysHeld(t *testing.T) {
	h := newHoldRig(t, drSite("Active", "Standby", ""))
	got := h.reconcile(t)
	if got.Status.SiteHold != "Warm" || len(h.routes) != 0 || len(h.created) != 1 || h.created[0].VNIID != "" {
		t.Fatalf("siteHold %q, routes %v, created %+v", got.Status.SiteHold, h.routes, h.created)
	}
}

func TestGateway_ActiveApplied_IsLive(t *testing.T) {
	h := newHoldRig(t, drSite("Active", "Active", ""))
	got := h.reconcile(t)
	if got.Status.SiteHold != "" || len(h.created) != 1 || h.created[0].VNIID != "vni-1" {
		t.Fatalf("siteHold %q, created %+v", got.Status.SiteHold, h.created)
	}
}

func TestGateway_NoSite_Unchanged(t *testing.T) {
	h := newHoldRig(t)
	got := h.reconcile(t)
	if got.Status.SiteHold != "" || len(h.created) != 1 || h.created[0].VNIID != "vni-1" {
		t.Fatalf("siteHold %q, created %+v, want a floating IP bound at create", got.Status.SiteHold, h.created)
	}
	if !contains(h.routes, "10.254.30.0/24") || !contains(h.routes, "150.240.1.0/32") {
		t.Fatalf("routes created %v (phase %s: %s)", h.routes, got.Status.Phase, got.Status.Message)
	}
	if len(h.bound) != 0 {
		t.Fatalf("UpdateFloatingIP targets = %v, want none", h.bound)
	}
}

func TestGateway_Warm_HAFailoverKeepsFloatingIPUnbound(t *testing.T) {
	h := newHoldRig(t)
	gw := haGateway()
	gw.Status.SiteHold = "Warm"
	gw.Status.FloatingIPID = "fip-1"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{
		ActiveMember:  1,
		FailoverStage: "VPC",
		Members: []v1alpha1.HAMember{
			{Index: 0, UplinkVNIID: "vni-a", UplinkIP: "10.240.2.5"},
			{Index: 1, UplinkVNIID: "vni-b", UplinkIP: "10.240.2.6"},
		},
	}
	h.vpc.GetFloatingIPFn = func(ctx context.Context, id string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Target: ""}, nil
	}
	if _, err := h.r.moveVPC(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 0 {
		t.Fatalf("UpdateFloatingIP targets = %v, want none while held", h.bound)
	}
}

func TestSitesToGateways_EnqueuesEveryGateway(t *testing.T) {
	a, b := makeVNG("a", "ns1", nil), makeVNG("b", "ns2", nil)
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(a, b).Build()
	r := &Reconciler{Client: cl}
	if got := r.sitesToGateways(context.Background(), drSite("Standby", "Standby", "")); len(got) != 2 {
		t.Fatalf("requests = %v, want 2", got)
	}
}

func TestGateway_Active_DeletedFloatingIPStillBuildsRoutes(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("")
	gw.Status.FloatingIPHeld = true
	gw.Status.VPCRouteIDs = nil
	h.vpc.ListRoutesFn = emptyRouteListMock()
	h.vpc.GetFloatingIPFn = func(ctx context.Context, id string) (*vpc.FloatingIP, error) {
		return nil, errors.New("VPC API GetFloatingIP(fip-1): Floating IP not found")
	}
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatalf("a deleted floating IP stopped the pass: %v", err)
	}
	if !contains(h.routes, "10.254.30.0/24") || !contains(h.routes, "150.240.1.0/32") {
		t.Fatalf("routes created %v, want the VPC route and the ingress route", h.routes)
	}
}

func TestSiteHoldChanged_OnlyStateFieldsWake(t *testing.T) {
	base := drSite("Standby", "Standby", "")
	same := base.DeepCopy()
	same.Status.Readiness = []string{"waiting for the Transit Gateway route report"}
	same.Status.Link.PeerDeniedEpoch = 2
	if siteHoldChanged(base, same) {
		t.Error("a status write that cannot change the hold woke the gateways")
	}
	for name, change := range map[string]func(s *v1alpha1.VPCSite){
		"spec.state":       func(s *v1alpha1.VPCSite) { s.Spec.State = "Active" },
		"spec.standbyMode": func(s *v1alpha1.VPCSite) { s.Spec.StandbyMode = "PilotLight" },
		"spec.name":        func(s *v1alpha1.VPCSite) { s.Spec.Name = "prod" },
		"status.state":     func(s *v1alpha1.VPCSite) { s.Status.State = "Active" },
	} {
		c := base.DeepCopy()
		change(c)
		if !siteHoldChanged(base, c) {
			t.Errorf("a change of %s did not wake the gateways", name)
		}
	}
}

// Minor 1: a gateway refused before the hold step still drops what makes it live.
func TestGateway_RefusedSpec_StandbyStillDropsLive(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", ""))
	ctx := context.Background()
	gw := &v1alpha1.VPCNetworkGateway{}
	_ = h.cl.Get(ctx, gwKey, gw)
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "not-a-prefix"}}
	if err := h.cl.Update(ctx, gw); err != nil {
		t.Fatal(err)
	}
	live := h.liveGateway("vni-1")
	gw.Status = live.Status
	if err := h.cl.Status().Update(ctx, gw); err != nil {
		t.Fatal(err)
	}
	got := h.reconcile(t)
	if got.Status.Phase != "Failed" && got.Status.Phase != "Error" {
		t.Logf("phase %q", got.Status.Phase)
	}
	if len(h.bound) != 1 || h.bound[0] != "" || !contains(h.deleted, "rt-default/route-1") || !contains(h.deleted, "rt-ingress/ing-1") {
		t.Fatalf("bound %v, deleted %v: a refused gateway kept its binding or routes on a Standby site", h.bound, h.deleted)
	}
}

// Minor 2: a failover reads the site now, not the hold saved by an earlier pass.
func TestGateway_MoveVPCReadsTheSiteNow(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", ""))
	gw := haGateway()
	gw.Status.FloatingIPID = "fip-1"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{
		ActiveMember: 1, FailoverStage: "VPC",
		Members: []v1alpha1.HAMember{{Index: 0, UplinkVNIID: "vni-a", UplinkIP: "10.240.2.5"}, {Index: 1, UplinkVNIID: "vni-b", UplinkIP: "10.240.2.6"}},
	}
	h.vpc.GetFloatingIPFn = func(ctx context.Context, id string) (*vpc.FloatingIP, error) { return &vpc.FloatingIP{ID: id}, nil }
	if _, err := h.r.moveVPC(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 0 {
		t.Fatalf("UpdateFloatingIP targets = %v: the failover bound the floating IP on a Standby site", h.bound)
	}
}

// Minor 4: a floating IP someone unbound by hand stays unbound; only one the
// hold unbound is bound again.
func TestGateway_Active_LeavesHandUnboundFloatingIP(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("")
	gw.Status.VPCRouteIDs = nil
	h.vpc.ListRoutesFn = emptyRouteListMock()
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 0 {
		t.Fatalf("UpdateFloatingIP targets = %v, want none", h.bound)
	}
}

// adoptRig is a gateway whose floating IP was created by an earlier pass that
// lost its status write: status names no floating IP, the VPC holds one by name.
func adoptRig(t *testing.T, hold string) (*holdRig, *v1alpha1.VPCNetworkGateway) {
	h := newHoldRig(t)
	gw := h.liveGateway("")
	gw.Status.FloatingIPID, gw.Status.FloatingIP = "", ""
	gw.Status.SiteHold = hold
	h.vpc.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "fip-1", Name: h.r.vpcName(gw, "ng-fip", gw.Name), Address: "52.116.1.100"}}, nil
	}
	return h, gw
}

func TestGateway_Active_AdoptsUnboundFloatingIPAndBindsIt(t *testing.T) {
	h, gw := adoptRig(t, "")
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 1 || h.bound[0] != "vni-1" || gw.Status.FloatingIPHeld {
		t.Fatalf("UpdateFloatingIP targets = %v, held %v; want one bind to vni-1 and not held", h.bound, gw.Status.FloatingIPHeld)
	}
}

func TestGateway_Warm_AdoptsUnboundFloatingIPAndKeepsItHeld(t *testing.T) {
	h, gw := adoptRig(t, "Warm")
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 0 {
		t.Fatalf("UpdateFloatingIP targets = %v, want none while Warm", h.bound)
	}
	if err := h.r.ensureFloatingIP(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if !gw.Status.FloatingIPHeld {
		t.Fatal("adopted unbound floating IP must be marked held while Warm")
	}
	// The site goes Active: the held floating IP is bound.
	gw.Status.SiteHold = ""
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 1 || h.bound[0] != "vni-1" || gw.Status.FloatingIPHeld {
		t.Fatalf("after activation: targets = %v, held %v; want one bind to vni-1 and not held", h.bound, gw.Status.FloatingIPHeld)
	}
}

// The hold pass unbinds the floating IP, then its status write is lost to a
// conflict. The next pass sees an unbound IP with no held mark: it must still
// treat it as held, and activation must bind it.
func TestGateway_Warm_LostHeldMarkIsRestoredFromUnboundFloatingIP(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("") // already unbound; FloatingIPHeld is false (write lost)
	gw.Status.SiteHold = "Warm"
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if !gw.Status.FloatingIPHeld {
		t.Fatal("an unbound floating IP on a Warm gateway must be marked held")
	}
	if len(h.bound) != 0 {
		t.Fatalf("UpdateFloatingIP targets = %v, want none while Warm", h.bound)
	}
}

func TestGateway_PilotLightToActive_BindsFloatingIPWhoseHeldMarkWasLost(t *testing.T) {
	h := newHoldRig(t)
	gw := h.liveGateway("")
	gw.Status.SiteHold = "Warm"
	if err := h.r.holdUplink(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	gw.Status.SiteHold = ""
	gw.Status.VPCRouteIDs = nil
	h.vpc.ListRoutesFn = emptyRouteListMock()
	if err := h.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(h.bound) != 1 || h.bound[0] != "vni-1" || gw.Status.FloatingIPHeld {
		t.Fatalf("UpdateFloatingIP targets = %v, held %v; want one bind to vni-1", h.bound, gw.Status.FloatingIPHeld)
	}
}
