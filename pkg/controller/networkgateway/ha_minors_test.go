package networkgateway

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"strings"
	"time"

	"context"
	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"

	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"fmt"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"testing"
)

// A standby that is alive but fails its probes would stay a broken standby for
// ever: nothing replaced it. After the usual run of misses its pod is deleted
// and the member loop makes a new one.
func TestHA_AStandbyThatKeepsFailingItsProbeIsRecreated(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipB] = fmt.Errorf("agent hung")
	rig.beats(t, 4)
	if !contains(rig.deletes, "vngb-gw") {
		t.Errorf("the failing standby pod is deleted so it is rebuilt, deletes = %v", rig.deletes)
	}
	if contains(rig.deletes, "vng-gw") || contains(rig.deletes, "vng-gw!0") {
		t.Errorf("the active must not be touched, deletes = %v", rig.deletes)
	}
	if ha := rig.status(t).Status.HighAvailability; ha.ActiveMember != 0 || ha.Epoch != 0 {
		t.Errorf("no failover for a bad standby: %+v", ha)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (g *haFailoverRig) roleLabel(t *testing.T, pod string) string {
	t.Helper()
	p := &corev1.Pod{}
	if err := g.cl.Get(context.Background(), types.NamespacedName{Name: pod, Namespace: "ns"}, p); err != nil {
		t.Fatal(err)
	}
	return p.Labels["vpc.rovs.ibm.com/ha-role"]
}

// The role label is set when a pod is made, so after a failover it named the
// wrong member. It follows the role.
func TestHA_TheRoleLabelFollowsTheRoleAfterASwitch(t *testing.T) {
	rig := newFailoverRig(t)
	rig.beat(t)
	if a, b := rig.roleLabel(t, "vng-gw"), rig.roleLabel(t, "vngb-gw"); a != "active" || b != "standby" {
		t.Fatalf("labels before the switch = %q, %q", a, b)
	}
	rig.annotate(t, switchoverAnnotation, "1")
	rig.beat(t)
	rig.beat(t)
	if a, b := rig.roleLabel(t, "vng-gw"), rig.roleLabel(t, "vngb-gw"); a != "standby" || b != "active" {
		t.Errorf("labels after the switch = %q (member 0), %q (member 1)", a, b)
	}
}

// The operator kept a miss counter, a peer note, a lease timer and a standby
// gauge for every HA gateway it ever saw, and never dropped them.
func TestHA_ForgetGatewayDropsEveryRecordOfIt(t *testing.T) {
	rig := newFailoverRig(t)
	rig.beat(t) // fills the probe, peer, lease records and the gauge
	gw := rig.status(t)
	series := testutil.CollectAndCount(operatormetrics.HAStandbyReady)
	rig.r.forgetGateway(gw)
	if n := len(rig.r.haProbes) + len(rig.r.haPeers) + len(rig.r.haLeases); n != 0 {
		t.Errorf("records left: probes %d peers %d leases %d", len(rig.r.haProbes), len(rig.r.haPeers), len(rig.r.haLeases))
	}
	if n := testutil.CollectAndCount(operatormetrics.HAStandbyReady); n != series-1 {
		t.Errorf("the gateway's standby gauge series stays: %d series, was %d", n, series)
	}
}

func TestHA_TurningHAOffForgetsTheRecords(t *testing.T) {
	rig := newFailoverRig(t)
	rig.clearSharedVPCState(t)
	rig.vpc.DeleteVNIFn = func(context.Context, string) error { return nil }
	rig.beat(t)
	gw := rig.status(t)
	gw.Spec.HighAvailability = nil
	if done, err := rig.r.releaseHA(context.Background(), gw); err != nil || !done {
		t.Fatalf("releaseHA: %v %v", done, err)
	}
	if n := len(rig.r.haProbes) + len(rig.r.haPeers) + len(rig.r.haLeases); n != 0 {
		t.Errorf("records of a gateway without HA remain: %d", n)
	}
}

func TestHA_DeletingTheGatewayForgetsTheRecords(t *testing.T) {
	rig := newFailoverRig(t)
	rig.clearSharedVPCState(t)
	rig.vpc.DeleteVNIFn = func(context.Context, string) error { return nil }
	rig.beat(t)
	gw := rig.status(t)
	gw.Finalizers = []string{"vpc.rovs.ibm.com/networkgateway-cleanup"}
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if err := rig.cl.Delete(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.r.Reconcile(context.Background(), reqOf("gw", "ns")); err != nil {
		t.Fatal(err)
	}
	if n := len(rig.r.haProbes) + len(rig.r.haPeers) + len(rig.r.haLeases); n != 0 {
		t.Errorf("records of a deleted gateway remain: %d", n)
	}
}

// Pod names are cut at 63 characters and the pod label holds "vng-<name>", so a
// long gateway name made two gateways share a member pod, or no pod at all.
// High availability refuses such a name up front.
func TestHA_ANameTooLongForTheMemberPodsIsRefused(t *testing.T) {
	long := strings.Repeat("g", 59)
	rig := newHARig(t, uplinkGateway(long, "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	err := rig.r.admitHA(context.Background(), rig.gateway(t, long, "ns"))
	if err == nil || !strings.Contains(err.Error(), "name") {
		t.Errorf("a 59-character gateway name is refused for HA, got %v", err)
	}
	ok := strings.Repeat("g", 58)
	rig = newHARig(t, uplinkGateway(ok, "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	if err := rig.r.admitHA(context.Background(), rig.gateway(t, ok, "ns")); err != nil {
		t.Errorf("a 58-character name is fine: %v", err)
	}
}

// One member that never answers must not stop the heartbeat for other gateways:
// a tick that finds a gateway's beat still running skips that gateway and goes on.
func TestHeartbeat_AHungBeatDoesNotHoldUpALaterTick(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.hold = make(chan struct{})
	rig.members.entered = make(chan struct{}, 8)
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	hb := &Heartbeat{R: rig.r}

	done := make(chan struct{})
	go func() { hb.Tick(context.Background()); close(done) }()
	select {
	case <-rig.members.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first beat never reached the member")
	}

	clock = clock.Add(5 * time.Second) // well past the heartbeat interval
	second := make(chan struct{})
	go func() { hb.Tick(context.Background()); close(second) }()
	select {
	case <-second:
	case <-time.After(3 * time.Second):
		t.Fatal("a later tick waited for the hung beat")
	}
	if n := len(rig.members.entered); n > 1 {
		t.Errorf("the gateway's beat must not overlap itself, %d probes waiting", n+1)
	}
	close(rig.members.hold)
	<-done
}

// A planned switch demotes the old active so the two never hold the segment
// address together. When the old active's agent cannot be told, the old pod is
// removed, as in an unplanned failover, rather than left to share the segment.
func TestHA_APlannedSwitchRemovesTheOldActiveWhenItCannotBeDemoted(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.roleErr[ipA] = fmt.Errorf("agent unreachable")
	rig.annotate(t, switchoverAnnotation, "1")
	rig.beat(t)
	if !contains(rig.deletes, "vng-gw!0") {
		t.Errorf("the old active that could not be demoted is removed at once, deletes = %v", rig.deletes)
	}
	if ha := rig.status(t).Status.HighAvailability; ha.ActiveMember != 1 {
		t.Errorf("the switch still completes: %+v", ha)
	}
}

func TestHA_AHealthyDemoteLeavesTheOldActivePodAlone(t *testing.T) {
	rig := newFailoverRig(t)
	rig.annotate(t, switchoverAnnotation, "1")
	rig.beat(t)
	if contains(rig.deletes, "vng-gw!0") || contains(rig.deletes, "vng-gw") {
		t.Errorf("a demoted old active becomes the standby, deletes = %v", rig.deletes)
	}
}

// interrupted puts the gateway in the state an operator crash leaves: the roles
// are written (member 1 active at epoch 1) but the old active was neither
// demoted nor removed.
func interrupted(t *testing.T, oldPodCreated time.Time) *haFailoverRig {
	t.Helper()
	rig := newFailoverRig(t)
	failedAt := metav1.NewTime(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC))
	rig.r.Now = func() time.Time { return failedAt.Add(time.Minute) }
	gw := rig.status(t)
	ha := gw.Status.HighAvailability
	ha.ActiveMember, ha.Epoch, ha.FailoverStage = 1, 1, "Segment"
	ha.Members[0].Role, ha.Members[0].Ready = "Down", false
	ha.Members[1].Role = "Active"
	ha.LastFailoverTime, ha.LastFailoverReason = &failedAt, "ProbeFailed"
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{}
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns"}, pod); err != nil {
		t.Fatal(err)
	}
	pod.CreationTimestamp = metav1.NewTime(oldPodCreated)
	if err := rig.cl.Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	return rig
}

func TestHA_ResumingAnInterruptedFailoverRemovesTheOldActive(t *testing.T) {
	rig := interrupted(t, time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC))
	rig.beat(t)
	if !contains(rig.deletes, "vng-gw!0") {
		t.Errorf("the old active is fenced when the failover resumes, deletes = %v", rig.deletes)
	}
	if ha := rig.status(t).Status.HighAvailability; ha.FailoverStage != "" {
		t.Errorf("the failover still finishes: %+v", ha)
	}
}

// A pod made after the failover began is the new standby, not the old active.
func TestHA_ResumingLeavesAPodMadeAfterTheFailoverAlone(t *testing.T) {
	rig := interrupted(t, time.Date(2026, 10, 21, 12, 0, 30, 0, time.UTC))
	rig.beat(t)
	if contains(rig.deletes, "vng-gw!0") || contains(rig.deletes, "vng-gw") {
		t.Errorf("the new standby pod must stay, deletes = %v", rig.deletes)
	}
}
