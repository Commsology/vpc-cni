package networkgateway

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

// witnessMembers is a member client whose standby can be asked whether it still
// reaches the active.
type witnessMembers struct {
	*fakeMembers
	mu2       sync.Mutex
	reachable bool  // what the standby answers
	err       error // the standby cannot be asked
	asked     []string
}

func (w *witnessMembers) PeerHealth(_ context.Context, askIP, peerIP string) (bool, error) {
	w.mu2.Lock()
	defer w.mu2.Unlock()
	w.asked = append(w.asked, askIP+"->"+peerIP)
	return w.reachable, w.err
}

func witnessRig(t *testing.T, reachable bool, askErr error) (*haFailoverRig, *witnessMembers) {
	t.Helper()
	rig := newFailoverRig(t)
	w := &witnessMembers{fakeMembers: rig.members, reachable: reachable, err: askErr}
	rig.r.MemberClient = w
	return rig, w
}

func silentActive(rig *haFailoverRig) {
	rig.members.health[ipA] = &url.Error{Op: "Get", URL: "http://" + ipA + ":9103/healthz", Err: context.DeadlineExceeded}
}

func TestWitness_StandbyStillReachesActive_NoPromotionAndALog(t *testing.T) {
	rig, w := witnessRig(t, true, nil)
	silentActive(rig)
	var lines []string
	ctx := logr.NewContext(context.Background(), funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{}))
	for i := 0; i < 6; i++ {
		gw := rig.status(t)
		if _, err := rig.r.reconcileHA(ctx, gw); err != nil {
			t.Fatal(err)
		}
	}
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 0 {
		t.Fatalf("the standby still reaches the active, so nothing moves; active = %d", got)
	}
	if len(rig.members.promotions()) != 0 {
		t.Errorf("no order may be sent: %v", rig.members.promotions())
	}
	if len(w.asked) == 0 || w.asked[0] != ipB+"->"+ipA {
		t.Errorf("the standby is asked about the active, got %v", w.asked)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "Witness vetoed promotion") {
		t.Errorf("a veto is logged, got %v", lines)
	}
}

func TestWitness_StandbyAlsoCannotReachActive_Promotes(t *testing.T) {
	rig, w := witnessRig(t, false, nil)
	silentActive(rig)
	rig.beats(t, 3)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("both sides see the active down, so it is replaced; active = %d", got)
	}
	if len(w.asked) == 0 {
		t.Error("the witness must have been asked")
	}
}

func TestWitness_StandbyCannotBeAsked_PromotesAsBefore(t *testing.T) {
	rig, _ := witnessRig(t, true, fmt.Errorf("connection refused"))
	silentActive(rig)
	rig.beats(t, 3)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("a witness that cannot answer never blocks failover; active = %d", got)
	}
}

func TestWitness_AnsweringAgentNeverAsksTheWitness(t *testing.T) {
	rig, w := witnessRig(t, true, nil)
	rig.members.health[ipA] = fmt.Errorf("member not ready: 503")
	rig.beats(t, 4)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("an agent that answers not-ready is not a network fault the standby can contradict; active = %d", got)
	}
	if len(w.asked) != 0 {
		t.Errorf("the witness is only for a silent active: %v", w.asked)
	}
}

func TestWitness_VetoesAreCappedAtFiveBeats(t *testing.T) {
	rig, w := witnessRig(t, true, nil)
	silentActive(rig)
	var lines []string
	ctx := logr.NewContext(context.Background(), funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{}))
	beat := func() {
		if _, err := rig.r.reconcileHA(ctx, rig.status(t)); err != nil {
			t.Fatal(err)
		}
	}
	// Beats 1-2 only count misses; beats 3-7 are the five vetoes.
	for i := 0; i < 7; i++ {
		beat()
	}
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 0 {
		t.Fatalf("five vetoes in a row are allowed; active = %d", got)
	}
	beat()
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("the sixth consecutive veto is not allowed; active = %d", got)
	}
	if len(w.asked) != 6 {
		t.Errorf("the witness is asked on each of the six beats, got %d", len(w.asked))
	}
	if !strings.Contains(strings.Join(lines, "\n"), "Witness veto limit reached, promoting") {
		t.Errorf("the cap is logged, got %v", lines)
	}
}

func TestWitness_VetoCountResetsWhenTheActiveIsHealthy(t *testing.T) {
	rig, _ := witnessRig(t, true, nil)
	silentActive(rig)
	rig.beats(t, 6) // four vetoes
	rig.members.mu.Lock()
	delete(rig.members.health, ipA)
	rig.members.mu.Unlock()
	rig.beat(t)
	silentActive(rig)
	rig.beats(t, 6) // four more vetoes; eight without a reset would have promoted
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 0 {
		t.Fatalf("a healthy beat starts the count again; active = %d", got)
	}
}

func TestWitness_PodGoneNeverAsksTheWitness(t *testing.T) {
	rig, w := witnessRig(t, true, nil)
	if err := rig.cl.Delete(context.Background(), getPodNamed(t, rig, "vng-gw")); err != nil {
		t.Fatal(err)
	}
	rig.beats(t, 3)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("a deleted pod is authoritative; active = %d", got)
	}
	if len(w.asked) != 0 {
		t.Errorf("the witness must not be consulted for PodGone: %v", w.asked)
	}
}

func TestWitness_NodeLostNeverAsksTheWitness(t *testing.T) {
	rig, w := witnessRig(t, true, nil)
	node := &corev1.Node{}
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "node-a"}, node); err != nil {
		t.Fatal(err)
	}
	node.Status.Conditions[0].Status = corev1.ConditionFalse
	if err := rig.cl.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	rig.members.health[ipA] = fmt.Errorf("timeout")
	rig.beats(t, 3)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("a lost node is authoritative; active = %d", got)
	}
	if len(w.asked) != 0 {
		t.Errorf("the witness must not be consulted for NodeLost: %v", w.asked)
	}
}
