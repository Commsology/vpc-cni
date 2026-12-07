package networkgateway

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	corev1 "k8s.io/api/core/v1"
)

// detectOnlyRig counts every write a heartbeat makes besides the ones the
// rig already records.
type writes struct{ statusUpdates, patches int }

func withWriteCounter(rig *haFailoverRig) *writes {
	w := &writes{}
	base := rig.cl
	rig.cl = interceptor.NewClient(base.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			w.statusUpdates++
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			if _, ok := obj.(*corev1.Pod); ok {
				w.patches++
			}
			return c.Patch(ctx, obj, p, opts...)
		},
	})
	rig.r.Client = rig.cl
	return w
}

func TestDetectOnly_SteadyStateWritesNothing(t *testing.T) {
	rig := newFailoverRig(t)
	rig.r.Now = func() time.Time { return time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC) }
	rig.r.DetectOnly = true
	w := withWriteCounter(rig)
	rig.beats(t, 4)
	if len(rig.members.peers) != 0 || len(rig.members.puts) != 0 {
		t.Errorf("no SetPeer or PutLeases: peers=%v puts=%v", rig.members.peers, rig.members.puts)
	}
	if w.patches != 0 || len(rig.deletes) != 0 || w.statusUpdates != 0 {
		t.Errorf("no label patch, pod delete or status write: %+v deletes=%v", w, rig.deletes)
	}
}

func TestDetectOnly_PromotesLikeTheLeader(t *testing.T) {
	run := func(detectOnly bool) (*haFailoverRig, []roleCall) {
		rig := newFailoverRig(t)
		rig.r.Now = func() time.Time { return time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC) }
		rig.r.DetectOnly = detectOnly
		rig.members.health[ipA] = errors.New("down")
		rig.beats(t, 6)
		return rig, rig.members.promotions()
	}
	lead, leadP := run(false)
	only, onlyP := run(true)
	if len(onlyP) != 1 || onlyP[0].IP != ipB {
		t.Fatalf("detect-only promotes the standby once: %+v", onlyP)
	}
	if !reflect.DeepEqual(leadP, onlyP) {
		t.Errorf("same promotion calls: leader %+v, detect-only %+v", leadP, onlyP)
	}
	if got, want := only.status(t).Status.HighAvailability.Epoch, lead.status(t).Status.HighAvailability.Epoch; got != want || got == 0 {
		t.Errorf("same epoch bump: detect-only %d, leader %d", got, want)
	}
	if !reflect.DeepEqual(only.fipTo, lead.fipTo) || !reflect.DeepEqual(only.moved, lead.moved) {
		t.Errorf("same VPC calls: fip %v/%v routes %v/%v", only.fipTo, lead.fipTo, only.moved, lead.moved)
	}
}
