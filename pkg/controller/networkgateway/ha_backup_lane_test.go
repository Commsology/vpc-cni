package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// backupLane is a Heartbeat on a replica that is not the leader, with a Lease
// the test can leave fresh or let go stale.
type backupLane struct {
	rig     *haFailoverRig
	hb      *Heartbeat
	clk     *lwClock
	elected chan struct{}
	leaseCl client.Client
	rec     *record.FakeRecorder
}

func newBackupLane(t *testing.T) *backupLane {
	t.Helper()
	rig := newFailoverRig(t)
	clk := &lwClock{now: time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)}
	rig.r.Now = clk.Now
	rig.r.PodName = "operator-backup"
	rec := record.NewFakeRecorder(50)
	rig.r.Recorder = rec
	s := rovsTestScheme()
	if err := coordinationv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	lc := fake.NewClientBuilder().WithScheme(s).WithObjects(lwLease("operator-leader", clk.now)).Build()
	elected := make(chan struct{})
	return &backupLane{rig: rig, clk: clk, elected: elected, leaseCl: lc, rec: rec,
		hb: &Heartbeat{R: rig.r, Elected: elected, Lease: newLeaseWatch(lc, lwNS, lwName, clk.Now, defaultLeaseStaleAfter)}}
}

// tick moves the clock one heartbeat and runs a tick.
func (b *backupLane) tick() {
	b.clk.now = b.clk.now.Add(time.Second)
	b.hb.Tick(context.Background())
}

// renew has the leader renew the Lease.
func (b *backupLane) renew(t *testing.T) {
	t.Helper()
	l := &coordinationv1.Lease{}
	if err := b.leaseCl.Get(context.Background(), types.NamespacedName{Namespace: lwNS, Name: lwName}, l); err != nil {
		t.Fatal(err)
	}
	mt := lwLease("operator-leader", b.clk.now).Spec.RenewTime
	l.Spec.RenewTime = mt
	if err := b.leaseCl.Update(context.Background(), l); err != nil {
		t.Fatal(err)
	}
}

func TestBackupLane_FreshLeaseNeverPromotes(t *testing.T) {
	b := newBackupLane(t)
	b.rig.members.health[ipA] = fmt.Errorf("down")
	for i := 0; i < 8; i++ {
		b.renew(t)
		b.tick()
	}
	if got := b.rig.status(t).Status.HighAvailability; got.Epoch != 0 || got.ActiveMember != 0 {
		t.Errorf("the leader is renewing, so the backup must not promote: %+v", got)
	}
	if len(b.rig.members.probes) == 0 {
		t.Error("the backup still probes the members to keep its counters warm")
	}
}

func TestBackupLane_StaleLeaseAndThreeMissesPromoteOnce(t *testing.T) {
	b := newBackupLane(t)
	b.rig.members.health[ipA] = fmt.Errorf("down")
	b.tick() // first sight of the Lease starts the stale timer
	for i := 0; i < 8; i++ {
		b.clk.now = b.clk.now.Add(time.Second)
		b.hb.Tick(context.Background())
	}
	got := b.rig.status(t).Status.HighAvailability
	if got.Epoch != 1 || got.ActiveMember != 1 || got.FailoverStage != "" {
		t.Errorf("exactly one promotion, finished: %+v", got)
	}
	if n := len(b.rig.members.promotions()); n != 1 {
		t.Errorf("one member is told to become active, got %d", n)
	}
}

func TestBackupLane_ResumesAFailoverTheDeadLeaderLeftUnfinished(t *testing.T) {
	b := newBackupLane(t)
	b.rig.members.health[ipA] = fmt.Errorf("down")
	// The leader dies in the VPC half of a failover.
	b.rig.vpc.UpdateFloatingIPFn = func(context.Context, string, vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return nil, fmt.Errorf("API down")
	}
	b.rig.beats(t, 3)
	if st := b.rig.status(t).Status.HighAvailability.FailoverStage; st == "" {
		t.Fatal("setup: the failover should be left unfinished")
	}
	b.rig.vpc.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		b.rig.fipTo = append(b.rig.fipTo, o.TargetID)
		return &vpc.FloatingIP{ID: id, Target: o.TargetID}, nil
	}
	b.rig.fipTo = nil

	b.renew(t)
	b.tick()
	b.tick()
	if st := b.rig.status(t).Status.HighAvailability.FailoverStage; st == "" {
		t.Fatal("while the Lease is fresh the backup leaves the unfinished failover to the leader")
	}
	for i := 0; i < 4; i++ {
		b.tick()
	}
	if st := b.rig.status(t).Status.HighAvailability.FailoverStage; st != "" {
		t.Errorf("the Lease went stale, so the backup finishes the failover, stage = %q", st)
	}
	if len(b.rig.fipTo) != 1 || b.rig.fipTo[0] != "vni-b" {
		t.Errorf("the floating IP follows the new active member, got %v", b.rig.fipTo)
	}
}

func TestBackupLane_CountersCarryOverWhenItBecomesLeader(t *testing.T) {
	b := newBackupLane(t)
	b.rig.members.health[ipA] = fmt.Errorf("down")
	for i := 0; i < 3; i++ {
		b.renew(t)
		b.tick()
	}
	if got := b.rig.status(t).Status.HighAvailability; got.Epoch != 0 {
		t.Fatalf("setup: no promotion while the lease is fresh: %+v", got)
	}
	close(b.elected) // now the leader
	b.clk.now = b.clk.now.Add(time.Second)
	b.hb.Tick(context.Background())
	got := b.rig.status(t).Status.HighAvailability
	if got.Epoch != 1 || got.ActiveMember != 1 {
		t.Errorf("the misses counted as a backup carry over: the first leader beat promotes: %+v", got)
	}
}

func TestBackupLane_LeaderPathIsUnchanged(t *testing.T) {
	b := newBackupLane(t)
	close(b.elected)
	b.hb.Lease = nil // a leader never reads the Lease
	b.rig.members.health[ipA] = fmt.Errorf("down")
	for i := 0; i < 3; i++ {
		b.tick()
	}
	got := b.rig.status(t).Status.HighAvailability
	if got.Epoch != 1 || got.ActiveMember != 1 {
		t.Errorf("the leader promotes on three misses: %+v", got)
	}
}

func TestBackupLane_FailoverEventNamesTheActor(t *testing.T) {
	b := newBackupLane(t)
	b.rig.members.health[ipA] = fmt.Errorf("down")
	b.tick()
	for i := 0; i < 8; i++ {
		b.tick()
	}
	events := strings.Join(eventsOf(b.rec), "\n")
	if !strings.Contains(events, "Warning Failover") || !strings.Contains(events, "operator-backup") {
		t.Errorf("the Failover event names the pod that acted, got:\n%s", events)
	}
}

func TestActorFallsBackToTheHostname(t *testing.T) {
	r := &Reconciler{}
	if r.actor() == "" {
		t.Error("with no PodName the actor is the hostname")
	}
	r.PodName = "p"
	if r.actor() != "p" {
		t.Errorf("actor = %q", r.actor())
	}
}
