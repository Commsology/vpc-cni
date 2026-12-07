package networkgateway

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// routedGateway is an uplink gateway whose VPC routes need the route VNI.
func routedGateway(name, ns string, ha *v1alpha1.GatewayHA) *v1alpha1.VPCNetworkGateway {
	gw := uplinkGateway(name, ns, ha)
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "10.254.30.0/24"}}
	return gw
}

// newRoutedRig is newHARig for a gateway with VPC routes, which the mock accepts.
func newRoutedRig(t *testing.T, gw *v1alpha1.VPCNetworkGateway, workers ...string) *haRig {
	t.Helper()
	rig := newHARig(t, gw, workers...)
	// The uplink's NAD, which the CUDN controller owns; the route VNI's NAD copies it.
	if err := rig.cl.Create(context.Background(), nadWithConfig(gw.Namespace, gw.Spec.Uplink.Network, uplinkNADConfig)); err != nil {
		t.Fatal(err)
	}
	rig.vpc.CreateRouteFn = func(_ context.Context, _, _ string, o vpc.CreateRouteOptions) (*vpc.Route, error) {
		return &vpc.Route{ID: "route-" + o.Destination, Destination: o.Destination}, nil
	}
	rig.vpc.DeleteRouteFn = func(context.Context, string, string, string) error { return nil }
	return rig
}

// createdVNIs records every CreateVNI call of the rig, with its options.
func (g *haRig) createdVNIs() *[]vpc.CreateVNIOptions {
	var got []vpc.CreateVNIOptions
	inner := g.vpc.CreateVNIFn
	g.vpc.CreateVNIFn = func(ctx context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
		got = append(got, o)
		return inner(ctx, o)
	}
	return &got
}

func TestRouteVNI_CreatedWithNATAndSpoofingOnlyWhenVPCRoutesSet(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	created := rig.createdVNIs()
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")

	if len(*created) != 2 {
		t.Fatalf("want an uplink VNI and a route VNI, got %d creates", len(*created))
	}
	up, route := (*created)[0], (*created)[1]
	if *up.EnableInfrastructureNat || *up.AllowIPSpoofing {
		t.Errorf("the uplink VNI keeps NAT off and spoofing off: %+v", up)
	}
	if route.EnableInfrastructureNat == nil || !*route.EnableInfrastructureNat || route.AllowIPSpoofing == nil || !*route.AllowIPSpoofing {
		t.Errorf("the route VNI needs NAT on and spoofing on: %+v", route)
	}
	if route.SubnetID != up.SubnetID || route.Name == up.Name {
		t.Errorf("route VNI shares the uplink subnet with its own name: uplink %+v route %+v", up, route)
	}
	gw := rig.gateway(t, "gw", "ns")
	if gw.Status.RouteVNIID != "vni-2" || gw.Status.RouteIP == "" || gw.Status.RouteMAC == "" {
		t.Errorf("route VNI identity not recorded: id %q ip %q mac %q", gw.Status.RouteVNIID, gw.Status.RouteIP, gw.Status.RouteMAC)
	}
	if gw.Status.UplinkVNIID != "vni-1" {
		t.Errorf("uplink VNI = %q, want vni-1", gw.Status.UplinkVNIID)
	}
}

func TestRouteVNI_NotCreatedWithoutVPCRoutes(t *testing.T) {
	rig := newHARig(t, uplinkGateway("gw", "ns", nil), "node-a")
	created := rig.createdVNIs()
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")

	if len(*created) != 1 {
		t.Fatalf("want only the uplink VNI, got %d creates", len(*created))
	}
	if n := rig.vpc.CallCount("GetVNIByName"); n != 1 {
		t.Errorf("GetVNIByName called %d times, want 1 (uplink only)", n)
	}
	if gw := rig.gateway(t, "gw", "ns"); gw.Status.RouteVNIID != "" {
		t.Errorf("RouteVNIID = %q, want empty", gw.Status.RouteVNIID)
	}
}

func TestRouteVNI_AdoptedByNameNotDoubleCreated(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	created := rig.createdVNIs()
	wantName := rig.r.routeVNIName(rig.gateway(t, "gw", "ns"), 0)
	rig.vpc.GetVNIByNameFn = func(_ context.Context, name string) (*vpc.VNI, error) {
		if name != wantName {
			return nil, nil
		}
		return &vpc.VNI{ID: "vni-existing", Name: name, MACAddress: "fa:16:3e:ee:ee:ee",
			SubnetID: "subnet-1", PrimaryIP: vpc.ReservedIP{Address: "10.240.2.77"}}, nil
	}
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")

	if len(*created) != 1 {
		t.Fatalf("only the uplink VNI is created, got %d creates", len(*created))
	}
	gw := rig.gateway(t, "gw", "ns")
	if gw.Status.RouteVNIID != "vni-existing" || gw.Status.RouteIP != "10.240.2.77" {
		t.Errorf("adopted route VNI not recorded: %q %q", gw.Status.RouteVNIID, gw.Status.RouteIP)
	}
}

func TestRouteVNI_AttachedToThePodsWorkerInROVSMode(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.schedule(t, "ns", map[string]string{"vng-gw": "node-a"})
	rig.reconcile(t, "gw", "ns")

	var routeAttach *rovs.AttachOptions
	for i, c := range rig.rovs.attachCalls {
		if c.VNIID == "vni-2" {
			routeAttach = &rig.rovs.attachCalls[i]
		}
	}
	if routeAttach == nil || routeAttach.WorkerID != "node-a" || routeAttach.VLANID != 311 {
		t.Fatalf("route VNI must be attached to node-a on VLAN 311, attaches: %+v", rig.rovs.attachCalls)
	}
	gw := rig.gateway(t, "gw", "ns")
	if !gw.Status.RouteAttached || gw.Status.RouteWorkerID != "node-a" {
		t.Errorf("route attachment not recorded: attached %v worker %q", gw.Status.RouteAttached, gw.Status.RouteWorkerID)
	}
	if !gw.Status.UplinkAttached || gw.Status.UplinkWorkerID != "node-a" {
		t.Errorf("uplink attachment must be unchanged: attached %v worker %q", gw.Status.UplinkAttached, gw.Status.UplinkWorkerID)
	}
}

func TestRouteVNI_RYOAttachUsesItsOwnAttachmentName(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.r.Mode = ""
	rig.r.ROVS = nil
	rig.r.BMServerPicker = func(context.Context) (string, error) { return "bm-1", nil }
	var atts []vpc.CreateVLANAttachmentForExistingVNIOptions
	rig.vpc.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, o vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		atts = append(atts, o)
		return &vpc.VMAttachmentResult{AttachmentID: "att-" + o.VNIID}, nil
	}
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")

	if len(atts) != 2 || atts[0].VNIID != "vni-1" || atts[1].VNIID != "vni-2" {
		t.Fatalf("want attachments for the uplink and the route VNI, got %+v", atts)
	}
	if atts[0].Name == atts[1].Name {
		t.Errorf("the two attachments need different names, both %q", atts[0].Name)
	}
	gw := rig.gateway(t, "gw", "ns")
	if !gw.Status.RouteAttached || gw.Status.RouteAttachmentID != "att-vni-2" || gw.Status.RouteBMServerID != "bm-1" {
		t.Errorf("route attachment identity not recorded: %+v", gw.Status)
	}
}

// deleteOrder wires DeleteVNI to record, for each deleted VNI, whether the
// containers API had already been told to detach it.
func (g *haRig) deleteOrder() *map[string]bool {
	detachedFirst := map[string]bool{}
	g.vpc.DeleteVNIFn = func(_ context.Context, id string) error {
		for _, d := range g.rovs.detachCalls {
			if d.VNIID == id {
				detachedFirst[id] = true
			}
		}
		if _, ok := detachedFirst[id]; !ok {
			detachedFirst[id] = false
		}
		return nil
	}
	return &detachedFirst
}

func TestRouteVNI_DetachedThenDeletedWhenTheGatewayIsDeleted(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.rovs.attachments = []rovs.NetworkAttachment{{VNIID: "vni-1", WorkerID: "node-a"}, {VNIID: "vni-2", WorkerID: "node-a"}}
	order := rig.deleteOrder()

	if err := rig.cl.Delete(context.Background(), rig.gateway(t, "gw", "ns")); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")

	if first, ok := (*order)["vni-2"]; !ok || !first {
		t.Errorf("route VNI must be detached, then deleted: %v", *order)
	}
	if first, ok := (*order)["vni-1"]; !ok || !first {
		t.Errorf("uplink VNI must be detached, then deleted: %v", *order)
	}
	err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "ns"}, &v1alpha1.VPCNetworkGateway{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("gateway should be gone after cleanup, Get err = %v", err)
	}
}

func TestRouteVNI_DeletedWhenVPCRoutesAreRemoved(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.rovs.attachments = []rovs.NetworkAttachment{{VNIID: "vni-1", WorkerID: "node-a"}, {VNIID: "vni-2", WorkerID: "node-a"}}
	order := rig.deleteOrder()

	gw := rig.gateway(t, "gw", "ns")
	gw.Spec.Uplink.VPCRoutes = nil
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")

	if first, ok := (*order)["vni-2"]; !ok || !first {
		t.Errorf("route VNI must be detached, then deleted: %v", *order)
	}
	if _, ok := (*order)["vni-1"]; ok {
		t.Errorf("the uplink VNI must stay: %v", *order)
	}
	got := rig.gateway(t, "gw", "ns")
	if got.Status.RouteVNIID != "" || got.Status.RouteIP != "" || got.Status.RouteAttached || got.Status.RouteWorkerID != "" {
		t.Errorf("route status must be cleared: %+v", got.Status)
	}
	if got.Status.UplinkVNIID != "vni-1" {
		t.Errorf("uplink VNI = %q, want vni-1", got.Status.UplinkVNIID)
	}
}

func TestRouteVNI_HAEachMemberGetsItsOwn(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	created := rig.createdVNIs()
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")

	if len(*created) != 4 {
		t.Fatalf("want 2 uplink + 2 route VNIs, got %d creates", len(*created))
	}
	names := map[string]bool{}
	for _, c := range *created {
		names[c.Name] = true
	}
	if len(names) != 4 {
		t.Errorf("all four VNIs need distinct names: %v", names)
	}
	ha := rig.gateway(t, "gw", "ns").Status.HighAvailability
	m0, m1 := ha.Members[0], ha.Members[1]
	if m0.RouteVNIID == "" || m1.RouteVNIID == "" || m0.RouteVNIID == m1.RouteVNIID {
		t.Fatalf("members must hold different route VNIs: %+v / %+v", m0, m1)
	}
	if m0.RouteVNIID == m0.UplinkVNIID || m1.RouteVNIID == m1.UplinkVNIID {
		t.Errorf("a route VNI is never the uplink VNI: %+v / %+v", m0, m1)
	}
	if m0.RouteIP == "" || m1.RouteIP == "" || m0.RouteMAC == "" || m1.RouteMAC == "" {
		t.Errorf("members record route IP and MAC: %+v / %+v", m0, m1)
	}
}

func TestRouteVNI_HAEachMemberIsAttachedToItsOwnNode(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.schedule(t, "ns", map[string]string{"vng-gw": "node-a", "vngb-gw": "node-b"})
	rig.reconcile(t, "gw", "ns")

	ha := rig.gateway(t, "gw", "ns").Status.HighAvailability
	want := map[string]string{ha.Members[0].RouteVNIID: "node-a", ha.Members[1].RouteVNIID: "node-b"}
	got := 0
	for _, c := range rig.rovs.attachCalls {
		if w, ok := want[c.VNIID]; ok {
			got++
			if w != c.WorkerID {
				t.Errorf("route VNI %s attached to %s, want %s", c.VNIID, c.WorkerID, w)
			}
		}
	}
	if got != 2 {
		t.Fatalf("want two route attaches, got %d in %+v", got, rig.rovs.attachCalls)
	}
	if ha.Members[0].RouteWorkerID != "node-a" || ha.Members[1].RouteWorkerID != "node-b" {
		t.Errorf("members record their route workers: %+v", ha.Members)
	}
}

func TestRouteVNI_HADeleteRemovesBothMembersRouteVNIs(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	var deleted []string
	rig.vpc.DeleteVNIFn = func(_ context.Context, id string) error { deleted = append(deleted, id); return nil }

	if err := rig.cl.Delete(context.Background(), rig.gateway(t, "gw", "ns")); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")

	if len(deleted) != 4 {
		t.Errorf("want all four VNIs deleted, got %v", deleted)
	}
}

func TestStoreAndLoadMember_RoundTripTheRouteFields(t *testing.T) {
	gw := routedGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"})
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0}, {Index: 1}}}
	gw.Status.RouteVNIID, gw.Status.RouteIP, gw.Status.RouteMAC = "vni-r", "10.240.2.8", "fa:16:3e:00:00:08"
	gw.Status.RouteAttached, gw.Status.RouteAttachmentID, gw.Status.RouteBMServerID, gw.Status.RouteWorkerID = true, "att-r", "bm-1", "node-a"
	storeMember(gw, 1)
	m := gw.Status.HighAvailability.Members[1]
	if m.RouteVNIID != "vni-r" || m.RouteIP != "10.240.2.8" || m.RouteMAC != "fa:16:3e:00:00:08" || !m.RouteAttached ||
		m.RouteAttachmentID != "att-r" || m.RouteBMServerID != "bm-1" || m.RouteWorkerID != "node-a" {
		t.Fatalf("storeMember dropped route fields: %+v", m)
	}
	gw.Status.RouteVNIID, gw.Status.RouteIP, gw.Status.RouteAttached, gw.Status.RouteWorkerID = "", "", false, ""
	loadMember(gw, 1)
	if gw.Status.RouteVNIID != "vni-r" || gw.Status.RouteIP != "10.240.2.8" || !gw.Status.RouteAttached || gw.Status.RouteWorkerID != "node-a" {
		t.Fatalf("loadMember dropped route fields: %+v", gw.Status)
	}
}

// PilotLight holds no uplink VNI, so it holds no route VNI either.
func TestRouteVNI_PilotLightCreatesNone(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", "PilotLight"))
	got := h.reconcile(t)
	if n := h.vpc.CallCount("CreateVNI"); n != 0 {
		t.Fatalf("CreateVNI called %d times on a PilotLight standby", n)
	}
	if got.Status.RouteVNIID != "" {
		t.Errorf("RouteVNIID = %q, want empty", got.Status.RouteVNIID)
	}
}

func TestRouteVNI_PilotLightReleasesTheRouteVNIWithTheUplink(t *testing.T) {
	for _, ha := range []bool{false, true} {
		h := newHoldRig(t, drSite("Standby", "Standby", "PilotLight"))
		h.warmState(t, ha)
		gw := &v1alpha1.VPCNetworkGateway{}
		if err := h.cl.Get(context.Background(), gwKey, gw); err != nil {
			t.Fatal(err)
		}
		gw.Status.RouteVNIID = "vni-ra"
		if ha {
			gw.Status.HighAvailability.Members[0].RouteVNIID = "vni-ra"
			gw.Status.HighAvailability.Members[1].RouteVNIID = "vni-rb"
		}
		if err := h.cl.Status().Update(context.Background(), gw); err != nil {
			t.Fatal(err)
		}
		ids := h.deletedVNIs()
		got := h.reconcile(t)
		joined := strings.Join(*ids, ",")
		if !strings.Contains(joined, "vni-ra") || (ha && !strings.Contains(joined, "vni-rb")) {
			t.Errorf("ha=%v: DeleteVNI = %v, want the route VNIs deleted too", ha, *ids)
		}
		if got.Status.RouteVNIID != "" {
			t.Errorf("ha=%v: RouteVNIID = %q, want empty", ha, got.Status.RouteVNIID)
		}
	}
}
