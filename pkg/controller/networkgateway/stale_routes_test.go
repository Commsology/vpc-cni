package networkgateway

import (
	"context"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// routeBook is a VPC's default routing table the mock reads and writes.
type routeBook struct {
	routes  []vpc.Route
	deleted []string
	nextID  int
}

func newRouteMock(t *testing.T, book *routeBook) *vpc.MockClient {
	t.Helper()
	m := vpc.NewMockClient()
	m.CreateVNIFn = func(context.Context, vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-1", MACAddress: "fa:16:3e:cc:dd:ee", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.240.3.1"}}, nil
	}
	m.DeleteVNIFn = func(context.Context, string) error { return nil }
	m.ListRoutingTablesFn = defaultRoutingTableMock(t)
	m.ListRoutesFn = func(context.Context, string, string) ([]vpc.Route, error) { return book.routes, nil }
	m.CreateRouteFn = func(_ context.Context, _, _ string, o vpc.CreateRouteOptions) (*vpc.Route, error) {
		book.nextID++
		rt := vpc.Route{ID: fmt.Sprintf("route-%d", book.nextID), Name: o.Name, Destination: o.Destination, NextHop: o.NextHopIP, Action: o.Action}
		book.routes = append(book.routes, rt)
		return &rt, nil
	}
	m.DeleteRouteFn = func(_ context.Context, _, _, id string) error {
		book.deleted = append(book.deleted, id)
		kept := book.routes[:0]
		for _, rt := range book.routes {
			if rt.ID != id {
				kept = append(kept, rt)
			}
		}
		book.routes = kept
		return nil
	}
	return m
}

func setRoutes(t *testing.T, r *Reconciler, name string, dests ...string) {
	t.Helper()
	vng := &v1alpha1.VPCNetworkGateway{}
	key := types.NamespacedName{Name: name, Namespace: "default"}
	if err := r.Get(context.Background(), key, vng); err != nil {
		t.Fatal(err)
	}
	vng.Spec.Uplink.VPCRoutes = nil
	for _, d := range dests {
		vng.Spec.Uplink.VPCRoutes = append(vng.Spec.Uplink.VPCRoutes, v1alpha1.VPCRouteSpec{Destination: d})
	}
	if err := r.Update(context.Background(), vng); err != nil {
		t.Fatal(err)
	}
}

func recordedRouteIDs(t *testing.T, r *Reconciler, name string) []string {
	t.Helper()
	vng := &v1alpha1.VPCNetworkGateway{}
	if err := r.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, vng); err != nil {
		t.Fatal(err)
	}
	return vng.Status.VPCRouteIDs
}

func routeFixture(t *testing.T, dests ...string) (*Reconciler, *routeBook) {
	t.Helper()
	routes := make([]v1alpha1.VPCRouteSpec, 0, len(dests))
	for _, d := range dests {
		routes = append(routes, v1alpha1.VPCRouteSpec{Destination: d})
	}
	vng := makeVNG("rt-vng", "default", &v1alpha1.UplinkSpec{Network: "uplink-net", VPCRoutes: routes})
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng).WithStatusSubresource(vng).Build()
	book := &routeBook{}
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"), Client: c, Scheme: newTestScheme(), VPC: newRouteMock(t, book),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
	}
	reconcileOnce(t, r, "rt-vng", "default")
	return r, book
}

func TestReconcile_RemovesRoutesTheSpecNoLongerNames(t *testing.T) {
	r, book := routeFixture(t, "10.100.0.0/24", "10.200.0.0/24")
	if len(book.routes) != 2 {
		t.Fatalf("setup: %d routes, want 2", len(book.routes))
	}

	setRoutes(t, r, "rt-vng", "10.100.0.0/24")
	reconcileOnce(t, r, "rt-vng", "default")

	if len(book.routes) != 1 || book.routes[0].Destination != "10.100.0.0/24" {
		t.Fatalf("routes after the change = %+v, want only 10.100.0.0/24", book.routes)
	}
	if ids := recordedRouteIDs(t, r, "rt-vng"); len(ids) != 1 || ids[0] != book.routes[0].ID {
		t.Errorf("status holds %v, want only %s", ids, book.routes[0].ID)
	}
}

func TestReconcile_RemovesAllRoutesWhenTheSpecListsNone(t *testing.T) {
	r, book := routeFixture(t, "10.100.0.0/24", "10.200.0.0/24")

	setRoutes(t, r, "rt-vng")
	reconcileOnce(t, r, "rt-vng", "default")

	if len(book.routes) != 0 {
		t.Fatalf("routes left = %+v, want none", book.routes)
	}
	if ids := recordedRouteIDs(t, r, "rt-vng"); len(ids) != 0 {
		t.Errorf("status still holds %v", ids)
	}
}

// A route the gateway only adopted (it had another name) is not the gateway's
// to delete, even when the spec stops naming it.
func TestReconcile_KeepsARouteItDidNotCreate(t *testing.T) {
	vng := makeVNG("rt-vng", "default", &v1alpha1.UplinkSpec{
		Network: "uplink-net", VPCRoutes: []v1alpha1.VPCRouteSpec{{Destination: "10.100.0.0/24"}},
	})
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng).WithStatusSubresource(vng).Build()
	book := &routeBook{routes: []vpc.Route{{ID: "route-theirs", Name: "someone-elses", Destination: "10.100.0.0/24", Action: "deliver"}}}
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"), Client: c, Scheme: newTestScheme(), VPC: newRouteMock(t, book),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
	}
	reconcileOnce(t, r, "rt-vng", "default")
	if ids := recordedRouteIDs(t, r, "rt-vng"); len(ids) != 1 || ids[0] != "route-theirs" {
		t.Fatalf("setup: status holds %v, want the adopted route", ids)
	}

	setRoutes(t, r, "rt-vng")
	reconcileOnce(t, r, "rt-vng", "default")

	if len(book.deleted) != 0 {
		t.Fatalf("deleted %v, a route the gateway did not create", book.deleted)
	}
}
