package networkgateway

import (
	"context"
	"fmt"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// wiredHeartbeat builds a Heartbeat the way cmd/manager/main.go does, with a
// fresh Lease that nothing renews, and a failing member A.
func wiredHeartbeat(t *testing.T, elected <-chan struct{}) (*haFailoverRig, *Heartbeat, *lwClock) {
	t.Helper()
	rig := newFailoverRig(t)
	clk := &lwClock{now: time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)}
	rig.r.Now = clk.Now
	s := rovsTestScheme()
	if err := coordinationv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	lc := fake.NewClientBuilder().WithScheme(s).WithObjects(lwLease("operator-leader", clk.now)).Build()
	hb, err := NewHeartbeat(rig.r, elected, lc, lwNS, lwName)
	if err != nil {
		t.Fatal(err)
	}
	rig.members.health[ipA] = fmt.Errorf("down")
	return rig, hb, clk
}

func TestNewHeartbeat_BeforeElectionItDoesNoLeaderWork(t *testing.T) {
	rig, hb, clk := wiredHeartbeat(t, make(chan struct{}))
	if hb.NeedLeaderElection() {
		t.Fatal("the heartbeat runs on every replica")
	}
	// The Lease is never renewed, but it is fresh for the first 2.5 s.
	for i := 0; i < 2; i++ {
		clk.now = clk.now.Add(time.Second)
		hb.Tick(context.Background())
	}
	if got := rig.status(t).Status.HighAvailability; got.Epoch != 0 || got.ActiveMember != 0 {
		t.Errorf("a replica that is not the leader and sees a fresh Lease must not promote: %+v", got)
	}
}

func TestNewHeartbeat_ClosedElectedMakesItTheLeader(t *testing.T) {
	elected := make(chan struct{})
	rig, hb, clk := wiredHeartbeat(t, elected)
	close(elected)
	for i := 0; i < 3; i++ {
		clk.now = clk.now.Add(time.Second)
		hb.Tick(context.Background())
	}
	if got := rig.status(t).Status.HighAvailability; got.Epoch != 1 || got.ActiveMember != 1 {
		t.Errorf("the leader promotes on three misses: %+v", got)
	}
}

func TestNewHeartbeat_NilElectedIsNeverTheLeader(t *testing.T) {
	rig, hb, clk := wiredHeartbeat(t, make(chan struct{}))
	hb.Elected = nil
	for i := 0; i < 2; i++ {
		clk.now = clk.now.Add(time.Second)
		hb.Tick(context.Background())
	}
	if got := rig.status(t).Status.HighAvailability; got.Epoch != 0 {
		t.Errorf("a half-wired heartbeat fails closed: %+v", got)
	}
}

func TestNewHeartbeat_RefusesMissingParts(t *testing.T) {
	if _, err := NewHeartbeat(nil, make(chan struct{}), nil, lwNS, lwName); err == nil {
		t.Error("a heartbeat without a reconciler or a Lease reader is refused")
	}
	rig := newFailoverRig(t)
	if _, err := NewHeartbeat(rig.r, nil, rig.r.Client, lwNS, lwName); err == nil {
		t.Error("a heartbeat without the elected channel is refused")
	}
}
