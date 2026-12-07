package networkgateway

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// slowDead is a member client whose dead member blocks for a while, then fails like the 2 s client timeout.
type slowDead struct {
	*fakeMembers
	dead  string
	delay time.Duration
}

func (s *slowDead) Health(ctx context.Context, ip string) error {
	if ip == s.dead {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
		}
		return fmt.Errorf("context deadline exceeded (Client.Timeout exceeded while awaiting headers)")
	}
	return s.fakeMembers.Health(ctx, ip)
}

// Ruled out: a beat that blocks on the dead member and the busy skip in Tick,
// on a fresh operator, with a young Ready pod. This passes: it promotes.
func TestHeartbeat_SlowDeadProbeStillPromotes(t *testing.T) {
	rig := newFailoverRig(t)
	rig.r.haProbes = nil
	for _, n := range []string{"vng-gw", "vngb-gw"} {
		pod := getPodNamed(t, rig, n)
		pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-30 * time.Second))
		pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		if err := rig.cl.Update(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
		pod = getPodNamed(t, rig, n)
		pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		if err := rig.cl.Status().Update(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
	}
	gw := rig.status(t)
	gw.Spec.HighAvailability.Timing = &v1alpha1.HATiming{HeartbeatInterval: metav1.Duration{Duration: 50 * time.Millisecond}}
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.r.MemberClient = &slowDead{fakeMembers: rig.members, dead: ipA, delay: 200 * time.Millisecond}
	hb := &Heartbeat{R: rig.r}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); hb.Tick(ctx) }()
		time.Sleep(50 * time.Millisecond)
		if rig.status(t).Status.HighAvailability.ActiveMember == 1 {
			break
		}
	}
	cancel()
	wg.Wait()
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("standby not promoted, active = %d", got)
	}
}

// Issue #140, run 3: a planned switch ran minutes before the active worker was reset. The probe timed out (nothing answered), yet the flap window held the promotion until the node was marked lost.
// while a failover, or a failback, happened less than 5 minutes earlier. The
// flap guard in reconcileHA holds the promotion, logs nothing, and only sets a
// Degraded condition, until the node goes NotReady (NodeLost is not held back).
func TestHA_SilentActiveIsNotHeldByTheFlapWindow(t *testing.T) {
	rig := newFailoverRig(t)
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	gw := rig.status(t)
	recent := metav1.NewTime(clock.Add(-2 * time.Minute))
	gw.Status.HighAvailability.LastFailoverTime = &recent
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.members.health[ipA] = &url.Error{Op: "Get", URL: "http://" + ipA + ":9103/healthz", Err: context.DeadlineExceeded}
	for i := 0; i < 15; i++ { // 15 beats, far past the threshold of 3
		rig.beat(t)
		clock = clock.Add(2 * time.Second)
	}
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("a member that does not answer at all for 30 s is not replaced because of a failover 2 min ago; active = %d", got)
	}
}

func getPodNamed(t *testing.T, rig *haFailoverRig, n string) *corev1.Pod {
	t.Helper()
	pod := &corev1.Pod{}
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: n}, pod); err != nil {
		t.Fatal(err)
	}
	return pod
}
