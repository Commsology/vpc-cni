package networkgateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var guardNow = func() time.Time { return time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC) }

// frozenReader answers every gateway read with a copy taken earlier: a cache
// that has not seen the other replica's write yet.
type frozenReader struct {
	client.Reader
	gw *v1alpha1.VPCNetworkGateway
}

func (f frozenReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if g, ok := obj.(*v1alpha1.VPCNetworkGateway); ok {
		f.gw.DeepCopyInto(g)
		return nil
	}
	return f.Reader.Get(ctx, key, obj, opts...)
}

// secondReplica is a second operator process on the same cluster: its own
// probe memory, the same API server and the same VPC.
func secondReplica(rig *haFailoverRig) *Reconciler {
	return &Reconciler{Client: rig.cl, Scheme: rig.r.Scheme, VPC: rig.vpc, ClusterID: "cluster-abc", VPCID: "vpc-123",
		Zone: "eu-de-1", MemberClient: rig.members, GatewayImage: testRouterImage, Now: guardNow, DetectOnly: true}
}

func (g *haFailoverRig) load(t *testing.T) *v1alpha1.VPCNetworkGateway {
	t.Helper()
	return g.status(t)
}

// Two replicas see the active down at the same moment, both from a view taken
// before either wrote. One promotion happens; the other makes no VPC call.
func runTwoReplicas(t *testing.T, stale bool) *haFailoverRig {
	rig := newFailoverRig(t)
	rig.r.Now = guardNow
	rig.r.DetectOnly = true
	rig.members.health[ipA] = errors.New("down")
	second := secondReplica(rig)
	for i := 0; i < 8; i++ {
		first, behind := rig.load(t), rig.load(t)
		if stale {
			second.APIReader = frozenReader{Reader: rig.cl, gw: behind}
		}
		if _, err := rig.r.reconcileHA(context.Background(), first); err != nil {
			t.Fatalf("first replica: %v", err)
		}
		if _, err := second.reconcileHA(context.Background(), behind); err != nil {
			t.Fatalf("second replica must stop without an error: %v", err)
		}
	}
	return rig
}

func checkOnePromotion(t *testing.T, rig *haFailoverRig) {
	t.Helper()
	if got := rig.status(t).Status.HighAvailability.Epoch; got != 1 {
		t.Errorf("exactly one epoch bump, got epoch %d", got)
	}
	if p := rig.members.promotions(); len(p) != 1 {
		t.Errorf("one promotion call, got %+v", p)
	}
	if len(rig.fipTo) != 1 || len(rig.moved) != 2 {
		t.Errorf("one set of VPC calls: fip %v routes %v", rig.fipTo, rig.moved)
	}
}

// The second replica reads the gateway uncached before it decides, so a stale
// cache cannot make it promote again.
func TestEpochGuard_UncachedReReadStopsSecondPromotion(t *testing.T) {
	rig := newFailoverRig(t)
	rig.r.Now = guardNow
	rig.r.DetectOnly = true
	rig.members.health[ipA] = errors.New("down")
	second := secondReplica(rig)
	second.APIReader = rig.cl // the live read; the object handed in is stale
	for i := 0; i < 8; i++ {
		first, behind := rig.load(t), rig.load(t)
		if _, err := rig.r.reconcileHA(context.Background(), first); err != nil {
			t.Fatal(err)
		}
		if _, err := second.reconcileHA(context.Background(), behind); err != nil {
			t.Fatalf("second replica: %v", err)
		}
	}
	checkOnePromotion(t, rig)
}

// If even the uncached read is behind, the resourceVersion check on the status
// write is the last line: the loser stops with no VPC call and no error.
func TestEpochGuard_LoserOfTheStatusWriteMakesNoVPCCall(t *testing.T) {
	rig := runTwoReplicas(t, true)
	checkOnePromotion(t, rig)
}

// finisherAt returns a rig whose gateway is mid-failover at epoch 4, stage VPC,
// member 1 active, and the gateway as this pass read it.
func finisherAt(t *testing.T) (*haFailoverRig, *v1alpha1.VPCNetworkGateway) {
	rig := newFailoverRig(t)
	rig.r.Now = guardNow
	gw := rig.load(t)
	ha := gw.Status.HighAvailability
	ha.Epoch, ha.ActiveMember, ha.FailoverStage = 4, 1, "VPC"
	ha.Members[0].Role, ha.Members[1].Role = "Down", "Active"
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	return rig, rig.load(t)
}

// supersede is what another replica does: the roles move on to the next epoch.
func supersede(t *testing.T, rig *haFailoverRig) {
	t.Helper()
	gw := rig.load(t)
	gw.Status.HighAvailability.Epoch++
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
}

func TestEpochGuard_FinisherAbortsBeforeFloatingIP(t *testing.T) {
	rig, gw := finisherAt(t)
	get := rig.vpc.GetFloatingIPFn
	rig.vpc.GetFloatingIPFn = func(ctx context.Context, id string) (*vpc.FloatingIP, error) {
		supersede(t, rig)
		return get(ctx, id)
	}
	if _, err := rig.r.finishFailover(context.Background(), gw); err != nil {
		t.Fatalf("a superseded finisher stops quietly: %v", err)
	}
	if len(rig.fipTo) != 0 || len(rig.moved) != 0 {
		t.Errorf("no VPC write after epoch 5 is in status: fip %v routes %v", rig.fipTo, rig.moved)
	}
	if ha := rig.status(t).Status.HighAvailability; ha.Epoch != 5 || ha.FailoverStage != "VPC" {
		t.Errorf("the stale finisher must not touch status: %+v", ha)
	}
}

func TestEpochGuard_FinisherAbortsBeforeRoutes(t *testing.T) {
	rig, gw := finisherAt(t)
	upd := rig.vpc.UpdateFloatingIPFn
	rig.vpc.UpdateFloatingIPFn = func(ctx context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		defer supersede(t, rig)
		return upd(ctx, id, o)
	}
	if _, err := rig.r.finishFailover(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(rig.fipTo) != 1 || len(rig.moved) != 0 {
		t.Errorf("only the write made before the change: fip %v routes %v", rig.fipTo, rig.moved)
	}
}

func TestEpochGuard_FinisherAbortsBeforeIngressRoute(t *testing.T) {
	rig, gw := finisherAt(t)
	upd := rig.vpc.UpdateRouteFn
	rig.vpc.UpdateRouteFn = func(ctx context.Context, v, rt, id string, o vpc.UpdateRouteOptions) (*vpc.Route, error) {
		defer supersede(t, rig)
		return upd(ctx, v, rt, id, o)
	}
	if _, err := rig.r.finishFailover(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(rig.moved) != 1 || rig.moved[0] != "route-1->10.240.2.5" {
		t.Errorf("the ingress route must not be written after the change: %v", rig.moved)
	}
}

func TestEpochGuard_ActiveMemberChangeAlsoStopsTheFinisher(t *testing.T) {
	rig, gw := finisherAt(t)
	get := rig.vpc.GetFloatingIPFn
	rig.vpc.GetFloatingIPFn = func(ctx context.Context, id string) (*vpc.FloatingIP, error) {
		cur := rig.load(t)
		cur.Status.HighAvailability.ActiveMember = 0
		if err := rig.cl.Status().Update(ctx, cur); err != nil {
			t.Fatal(err)
		}
		return get(ctx, id)
	}
	if _, err := rig.r.finishFailover(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(rig.fipTo) != 0 {
		t.Errorf("no write once the active member differs: %v", rig.fipTo)
	}
}
