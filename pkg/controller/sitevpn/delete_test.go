package sitevpn

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// deleteFixture is a VPN that has built a gateway, one connection and one
// route, and is now being deleted.
type deleteFixture struct {
	*connFixture
	vpn     *v1alpha1.VPCSiteVPN
	calls   []string
	gwName  string
	gwAlive bool
}

func newDeleteFixture(t *testing.T, mutate func(*v1alpha1.VPCSiteVPN)) *deleteFixture {
	t.Helper()
	f := &deleteFixture{connFixture: newConnFixture(), gwAlive: true}
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-1"
	f.gwName = f.r.gatewayName(vpn)
	vpn.Finalizers = []string{finalizers.SiteVPNCleanup}
	vpn.Status = v1alpha1.VPCSiteVPNStatus{VPNGatewayID: "gw-1", CreatedName: f.gwName, RouteIDs: []string{"route-1"}}
	if mutate != nil {
		mutate(vpn)
	}

	f.conns = []vpc.VPNConnection{{ID: "vc-1", Name: f.r.connectionName(vpn, "hq")}}
	f.routes = []vpc.Route{{ID: "route-1", Name: f.r.routeName(vpn, "hq", "192.168.0.0/24")}}

	f.m.DeleteRouteFn = func(_ context.Context, _, _, id string) error {
		f.calls = append(f.calls, "DeleteRoute")
		f.routes = nil
		return nil
	}
	f.m.DeleteVPNConnectionFn = func(_ context.Context, _, id string) error {
		f.calls = append(f.calls, "DeleteVPNConnection")
		f.conns = nil
		return nil
	}
	f.m.DeleteVPNGatewayFn = func(context.Context, string) error {
		f.calls = append(f.calls, "DeleteVPNGateway")
		f.gwAlive = false
		return nil
	}
	f.m.GetVPNGatewayFn = func(context.Context, string) (*vpc.VPNGateway, error) {
		if !f.gwAlive {
			return nil, errors.New("VPC API GetVPNGateway: not_found")
		}
		return &vpc.VPNGateway{ID: "gw-1", Name: f.gwName, Mode: "route"}, nil
	}
	f.m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) { return nil, nil }

	ctx := context.Background()
	if err := f.r.Create(ctx, vpn); err != nil {
		t.Fatal(err)
	}
	if err := f.r.Delete(ctx, vpn); err != nil {
		t.Fatal(err)
	}
	f.vpn = vpn
	return f
}

// run reconciles the delete and says whether the object is gone.
func (f *deleteFixture) run(t *testing.T) (gone bool, res ctrlResult) {
	t.Helper()
	ctx := context.Background()
	key := types.NamespacedName{Namespace: "ns", Name: "hq"}
	cur := &v1alpha1.VPCSiteVPN{}
	if err := f.r.Get(ctx, key, cur); err != nil {
		t.Fatal(err)
	}
	r, err := f.r.reconcileDelete(ctx, cur)
	if err != nil {
		t.Fatalf("reconcileDelete: %v", err)
	}
	err = f.r.Get(ctx, key, cur)
	return apierrors.IsNotFound(err), ctrlResult{r.RequeueAfter > 0, cur.Status.Message}
}

type ctrlResult struct {
	requeued bool
	message  string
}

func TestDelete_RemovesRoutesThenConnectionsThenTheGateway(t *testing.T) {
	f := newDeleteFixture(t, nil)

	gone, _ := f.run(t)

	want := []string{"DeleteRoute", "DeleteVPNConnection", "DeleteVPNGateway"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("want order %v, got %v", want, f.calls)
	}
	if !gone {
		t.Fatal("finalizer should be removed once everything is deleted")
	}
}

func TestDelete_AdoptedGatewayIsLeftButItsConnectionsAreRemoved(t *testing.T) {
	f := newDeleteFixture(t, func(v *v1alpha1.VPCSiteVPN) {
		v.Spec.GatewayID = "gw-1"
		v.Status.Adopted = true
		v.Status.CreatedName = ""
	})

	gone, _ := f.run(t)

	if slices.Contains(f.calls, "DeleteVPNGateway") {
		t.Fatalf("an adopted gateway must be left, calls: %v", f.calls)
	}
	if !slices.Contains(f.calls, "DeleteVPNConnection") || !gone {
		t.Fatalf("its connections must go and the finalizer clear, calls=%v gone=%v", f.calls, gone)
	}
}

func TestDelete_GatewayRenamedByAnotherTeamIsLeft(t *testing.T) {
	f := newDeleteFixture(t, nil)
	f.gwName = "renamed-by-another-team"

	gone, _ := f.run(t)

	if slices.Contains(f.calls, "DeleteVPNGateway") {
		t.Fatalf("a renamed gateway is not ours to delete, calls: %v", f.calls)
	}
	if !gone {
		t.Fatal("the finalizer should clear: nothing of ours is left")
	}
}

func TestDelete_StuckGatewayKeepsTheFinalizerAndSaysSo(t *testing.T) {
	f := newDeleteFixture(t, nil)
	f.m.DeleteVPNGatewayFn = func(context.Context, string) error {
		return errors.New("VPC API: gateway is updating")
	}

	gone, res := f.run(t)

	if gone {
		t.Fatal("the finalizer must stay while the gateway exists")
	}
	if !res.requeued || !strings.Contains(res.message, "gw-1") || !strings.Contains(res.message, "bills") {
		t.Fatalf("want a requeue and a message naming gw-1 and billing, got %+v", res)
	}
}

func TestDelete_RouteAlreadyGoneIsFine(t *testing.T) {
	f := newDeleteFixture(t, nil)
	f.m.DeleteRouteFn = func(context.Context, string, string, string) error {
		return errors.New("route not found")
	}

	gone, _ := f.run(t)

	if !gone {
		t.Fatal("a route that is already gone must not block the delete")
	}
}

func TestDelete_NothingCreatedYetRemovesTheFinalizer(t *testing.T) {
	f := newDeleteFixture(t, func(v *v1alpha1.VPCSiteVPN) { v.Status = v1alpha1.VPCSiteVPNStatus{} })

	gone, _ := f.run(t)

	if len(f.calls) != 0 || !gone {
		t.Fatalf("want no VPC deletes and the finalizer cleared, calls=%v gone=%v", f.calls, gone)
	}
}

func TestDelete_LeavesAnotherObjectsConnectionsAndRemovesItsOwnUnrecordedRoute(t *testing.T) {
	f := newDeleteFixture(t, nil)
	vpn := f.vpn
	gone := f.r.connectionName(vpn, "gone")
	f.conns = []vpc.VPNConnection{
		{ID: "vc-1", Name: f.r.connectionName(vpn, "hq")},
		{ID: "vc-gone", Name: gone},
		{ID: "vc-theirs", Name: f.r.connectionName(otherVPN(), "hq")},
	}
	// A route of a connection that left the spec, never recorded in status.
	f.routes = append(f.routes, vpc.Route{ID: "route-orphan", Name: f.r.routeName(vpn, "gone", "10.9.0.0/24")})
	var deletedConns, deletedRoutes []string
	f.m.DeleteVPNConnectionFn = func(_ context.Context, _, id string) error {
		f.calls = append(f.calls, "DeleteVPNConnection")
		deletedConns = append(deletedConns, id)
		return nil
	}
	f.m.DeleteRouteFn = func(_ context.Context, _, _, id string) error {
		f.calls = append(f.calls, "DeleteRoute")
		deletedRoutes = append(deletedRoutes, id)
		return nil
	}

	f.run(t)

	if slices.Contains(deletedConns, "vc-theirs") || !slices.Contains(deletedConns, "vc-gone") {
		t.Fatalf("want ours deleted and the other object's kept, deleted %v", deletedConns)
	}
	if !slices.Contains(deletedRoutes, "route-orphan") {
		t.Fatalf("an unrecorded route of ours must go before its connection, deleted %v", deletedRoutes)
	}
}

func TestDelete_DoesNotCallDeleteAgainWhileTheGatewayIsAlreadyDeleting(t *testing.T) {
	f := newDeleteFixture(t, nil)
	f.m.GetVPNGatewayFn = func(context.Context, string) (*vpc.VPNGateway, error) {
		return &vpc.VPNGateway{ID: "gw-1", Name: f.gwName, Status: "deleting"}, nil
	}

	gone, res := f.run(t)

	if slices.Contains(f.calls, "DeleteVPNGateway") {
		t.Fatalf("IBM is already deleting it: %v", f.calls)
	}
	if gone || !res.requeued {
		t.Fatalf("want the finalizer kept and a requeue, gone=%v res=%+v", gone, res)
	}
}
