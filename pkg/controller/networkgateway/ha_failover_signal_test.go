package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
)

// conflictOnRoleChange makes the status write that records the new roles fail
// with a conflict, as if another replica wrote first.
func conflictOnRoleChange(rig *haFailoverRig, enabled *bool) {
	base := rig.cl
	rig.cl = interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if g, ok := obj.(*v1alpha1.VPCNetworkGateway); ok && *enabled && g.Status.HighAvailability != nil &&
				g.Status.HighAvailability.Epoch == 1 && g.Status.HighAvailability.FailoverStage == "Segment" {
				return apierrors.NewConflict(schema.GroupResource{Group: "vpc.rovs.ibm.com", Resource: "vpcnetworkgateways"}, g.Name, fmt.Errorf("stale"))
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
	rig.r.Client = rig.cl
}

// A lost status write means another replica decided first: no metric, no
// event, no error, and the heartbeat comes back.
func TestHA_RoleChangeConflictCountsNothingAndSaysNothing(t *testing.T) {
	rig := newFailoverRig(t)
	rig.r.Now = guardNow
	rec := record.NewFakeRecorder(50)
	rig.r.Recorder = rec
	on := true
	conflictOnRoleChange(rig, &on)
	rig.members.health[ipA] = fmt.Errorf("down")
	before := testutil.ToFloat64(operatormetrics.HAFailoverTotal.WithLabelValues("ProbeFailed"))
	for i := 0; i < 6; i++ {
		gw := rig.status(t)
		res, err := rig.r.reconcileHA(context.Background(), gw)
		if err != nil {
			t.Fatalf("a lost status write is not an error: %v", err)
		}
		if res.RequeueAfter == 0 {
			t.Fatal("it should look again on the next beat")
		}
	}
	if got := testutil.ToFloat64(operatormetrics.HAFailoverTotal.WithLabelValues("ProbeFailed")) - before; got != 0 {
		t.Errorf("failover metric rose by %v after a lost write, want 0", got)
	}
	if ev := eventsOf(rec); len(ev) != 0 {
		t.Errorf("no event after a lost write: %v", ev)
	}
	if p := rig.members.promotions(); len(p) != 0 {
		t.Errorf("no promotion after a lost write: %+v", p)
	}
}

// A recorded role change gives exactly one metric and one Failover event.
func TestHA_RoleChangeSuccessCountsOnceAndSaysOnce(t *testing.T) {
	rig := newFailoverRig(t)
	rig.r.Now = guardNow
	rec := record.NewFakeRecorder(50)
	rig.r.Recorder = rec
	rig.members.health[ipA] = fmt.Errorf("down")
	before := testutil.ToFloat64(operatormetrics.HAFailoverTotal.WithLabelValues("ProbeFailed"))
	rig.beats(t, 8)
	if got := testutil.ToFloat64(operatormetrics.HAFailoverTotal.WithLabelValues("ProbeFailed")) - before; got != 1 {
		t.Errorf("failover metric rose by %v, want exactly 1", got)
	}
	n := 0
	for _, e := range eventsOf(rec) {
		if strings.Contains(e, "Warning Failover") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("want exactly one Failover event, got %d", n)
	}
}
