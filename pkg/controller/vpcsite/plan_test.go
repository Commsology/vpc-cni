package vpcsite

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
)

const shared = "10.254.10.0/24"

var t0 = time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)

func le32() *int64 { v := int64(32); return &v }

func deny(id string, at time.Time) transitgateway.PrefixFilter {
	return transitgateway.PrefixFilter{ID: id, Action: "deny", Prefix: shared, LE: le32(), CreatedAt: at}
}

func permitAll(id string) transitgateway.PrefixFilter {
	return transitgateway.PrefixFilter{ID: id, Action: "permit", Prefix: "10.0.0.0/8"}
}

func at(d time.Duration) *time.Time { v := t0.Add(d); return &v }

func show(steps []Step) string {
	out := "["
	for i, s := range steps {
		if i > 0 {
			out += " "
		}
		out += fmt.Sprintf("%s %s %s %s", s.Kind, s.Side, s.Prefix, s.FilterID)
	}
	return out + "]"
}

func active(v LinkView) LinkView {
	v.State, v.Prefixes, v.PeerConnID = "Active", []string{shared}, "c-peer"
	return v
}

func TestPlanLink_StandbyDeniesEachSharedPrefixFirstInOrder(t *testing.T) {
	got := PlanLink(LinkView{State: "Standby", Prefixes: []string{shared}, Own: []transitgateway.PrefixFilter{permitAll("f0")}, Now: t0})
	if show(got) != "[AddDeny own 10.254.10.0/24 f0]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_StandbyConverged(t *testing.T) {
	got := PlanLink(LinkView{State: "Standby", Prefixes: []string{shared}, Own: []transitgateway.PrefixFilter{deny("d1", t0)}, Now: t0})
	if len(got) != 0 {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_StandbyIgnoresAPermitOrOtherLE(t *testing.T) {
	other := transitgateway.PrefixFilter{ID: "x", Action: "deny", Prefix: shared} // no le: not ours
	got := PlanLink(LinkView{State: "Standby", Prefixes: []string{shared}, Own: []transitgateway.PrefixFilter{other}, Now: t0})
	if show(got) != "[AddDeny own 10.254.10.0/24 x]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_ActiveDeniesPeerFirst(t *testing.T) {
	got := PlanLink(active(LinkView{Own: []transitgateway.PrefixFilter{deny("d1", t0)}, Now: t0.Add(time.Hour)}))
	if len(got) == 0 || got[0].Kind != AddDeny || got[0].Side != Peer {
		t.Fatalf("first step = %s, want AddDeny peer", show(got))
	}
	for _, s := range got {
		if s.Kind == RemoveDeny {
			t.Errorf("own deny removed in the same plan as the peer deny: %s", show(got))
		}
	}
}

// After the peer deny, the own deny goes only on a report requested at least
// 75 s later.
func activating(now time.Duration) LinkView {
	return active(LinkView{
		Own: []transitgateway.PrefixFilter{deny("d1", t0)}, Peer: []transitgateway.PrefixFilter{deny("p1", t0.Add(time.Hour))},
		PeerDeniedAt: at(time.Hour), PeerDeniedThisEpoch: true, Now: t0.Add(time.Hour + now),
	})
}

func TestPlanLink_ActiveWaitsForReportDelay(t *testing.T) {
	got := PlanLink(activating(30 * time.Second))
	if show(got) != "[Wait   ]" || got[0].Reason == "" {
		t.Errorf("got %s %q", show(got), reasonOf(got))
	}
}

func TestPlanLink_ActiveRequestsReportAfterDelay(t *testing.T) {
	got := PlanLink(activating(80 * time.Second))
	if show(got) != "[RequestReport   ]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_ActiveIgnoresReportRequestedTooEarly(t *testing.T) {
	v := activating(5 * time.Minute)
	v.Report = &transitgateway.RouteReport{ID: "r1", Status: "complete", Routes: map[string][]string{}}
	v.RequestedAt = at(time.Hour + 10*time.Second)
	if got := PlanLink(v); show(got) != "[RequestReport   ]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_ActiveRemovesOwnDenyAfterCleanReport(t *testing.T) {
	v := activating(3 * time.Minute)
	v.Report = &transitgateway.RouteReport{ID: "r1", Status: "complete", Routes: map[string][]string{"c-own": {shared}}}
	v.RequestedAt = at(time.Hour + 80*time.Second)
	if got := PlanLink(v); show(got) != "[RemoveDeny own 10.254.10.0/24 d1]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_ActiveReportStillListsPeer(t *testing.T) {
	v := activating(3 * time.Minute)
	v.Report = &transitgateway.RouteReport{ID: "r1", Status: "complete", Routes: map[string][]string{"c-peer": {shared}}}
	v.RequestedAt = at(time.Hour + 80*time.Second)
	if got := PlanLink(v); show(got) != "[RequestReport   ]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_PendingReportWaits(t *testing.T) {
	v := activating(3 * time.Minute)
	v.Report = &transitgateway.RouteReport{ID: "r1", Status: "pending"}
	v.RequestedAt = at(time.Hour + 80*time.Second)
	if got := PlanLink(v); show(got) != "[Wait   ]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_ReportTimeoutRequestsNewOne(t *testing.T) {
	v := activating(13 * time.Minute)
	v.Report = &transitgateway.RouteReport{ID: "r1", Status: "pending"}
	v.RequestedAt = at(time.Hour + 2*time.Minute)
	if got := PlanLink(v); show(got) != "[RequestReport   ]" {
		t.Errorf("got %s", show(got))
	}
}

func TestPlanLink_ForceSkipsReport(t *testing.T) {
	v := activating(10 * time.Second)
	v.Force = true
	if got := PlanLink(v); show(got) != "[RemoveDeny own 10.254.10.0/24 d1]" {
		t.Errorf("got %s", show(got))
	}
}

// With force and the peer not yet denied, the plan holds both steps, so the
// reconciler can skip a peer step that fails and still open this site.
func TestPlanLink_ForceWithPeerUndeniedPlansBoth(t *testing.T) {
	v := active(LinkView{Own: []transitgateway.PrefixFilter{deny("d1", t0)}, Force: true, Now: t0})
	if got := PlanLink(v); show(got) != "[AddDeny peer 10.254.10.0/24  RemoveDeny own 10.254.10.0/24 d1]" {
		t.Errorf("got %s", show(got))
	}
}

// An Active site that already denied the peer in this epoch does not deny it
// again, even if the peer's deny is gone.
func TestPlanLink_PeerDeniedOncePerEpoch(t *testing.T) {
	v := active(LinkView{PeerDeniedThisEpoch: true, Now: t0})
	if got := PlanLink(v); len(got) != 0 {
		t.Errorf("got %s", show(got))
	}
}

// Two sites set Active by mistake: each denies the other once. Only the site
// whose own deny is older than the peer's opens; the other waits. They never
// both open, and they do not trade the range back and forth.
func TestPlanLink_BothActiveNeverSplits(t *testing.T) {
	type site struct{ own, peer []transitgateway.PrefixFilter }
	a := site{own: []transitgateway.PrefixFilter{deny("a-old", t0)}} // A was Standby
	b := site{}                                                      // B was Active
	// A is set Active at +1h and denies B; B (still Active) denied A long ago.
	b.own = []transitgateway.PrefixFilter{deny("b-by-a", t0.Add(time.Hour))}
	a.peer, b.peer = b.own, a.own
	report := &transitgateway.RouteReport{ID: "r", Status: "complete", Routes: map[string][]string{}}
	plan := func(s site) []Step {
		return PlanLink(active(LinkView{Own: s.own, Peer: s.peer, PeerDeniedAt: at(time.Hour), PeerDeniedThisEpoch: true,
			Report: report, RequestedAt: at(time.Hour + 2*time.Minute), Now: t0.Add(time.Hour + 5*time.Minute)}))
	}
	pa, pb := plan(a), plan(b)
	removes := 0
	for _, s := range append(append([]Step{}, pa...), pb...) {
		if s.Kind == RemoveDeny {
			removes++
		}
		if s.Kind == AddDeny {
			t.Errorf("a site denied its peer a second time: %s", show([]Step{s}))
		}
	}
	if removes != 1 {
		t.Fatalf("removes = %d (A %s, B %s), want exactly one site to open", removes, show(pa), show(pb))
	}
	if show(pa) != "[RemoveDeny own 10.254.10.0/24 a-old]" {
		t.Errorf("A (older own deny) should open, got %s", show(pa))
	}
	if len(pb) != 1 || pb[0].Kind != Wait || pb[0].Reason == "" {
		t.Errorf("B should wait with a reason, got %s %q", show(pb), reasonOf(pb))
	}
}

func TestPlanLink_UnlistedPrefixUntouched(t *testing.T) {
	stray := transitgateway.PrefixFilter{ID: "s", Action: "deny", Prefix: "10.9.9.0/24", LE: le32()}
	for _, state := range []string{"Standby", "Active"} {
		v := LinkView{State: state, Prefixes: []string{shared}, Own: []transitgateway.PrefixFilter{stray, deny("d1", t0)},
			Peer: []transitgateway.PrefixFilter{stray, deny("p1", t0.Add(time.Hour))}, PeerConnID: "c-peer", Force: true, Now: t0}
		for _, s := range PlanLink(v) {
			if s.Prefix == "10.9.9.0/24" || s.FilterID == "s" {
				t.Errorf("%s: a step names the unlisted prefix: %s", state, show([]Step{s}))
			}
		}
	}
}

func reasonOf(steps []Step) string {
	if len(steps) == 0 {
		return ""
	}
	return steps[0].Reason
}

// A filter earlier in the list that matches the prefix wins, so a deny behind
// it does nothing: the site must add its own deny first in the list.
func TestPlanLink_DenyBehindAMatchingPermitDoesNotCount(t *testing.T) {
	exact := transitgateway.PrefixFilter{ID: "p1", Action: "permit", Prefix: shared}
	covering := transitgateway.PrefixFilter{ID: "p2", Action: "permit", Prefix: "10.254.0.0/16", LE: le32()}
	for _, permit := range []transitgateway.PrefixFilter{exact, covering} {
		own := []transitgateway.PrefixFilter{permit, deny("d1", t0)}
		got := PlanLink(LinkView{State: "Standby", Prefixes: []string{shared}, Own: own, Now: t0})
		if want := "[AddDeny own 10.254.10.0/24 " + permit.ID + "]"; show(got) != want {
			t.Errorf("behind %s: got %s, want %s", permit.ID, show(got), want)
		}
	}
}

// A permit that does not match the prefix (another length, no le) does not
// hide the deny behind it.
func TestPlanLink_DenyBehindANonMatchingPermitCounts(t *testing.T) {
	own := []transitgateway.PrefixFilter{permitAll("p0"), deny("d1", t0)}
	got := PlanLink(LinkView{State: "Standby", Prefixes: []string{shared}, Own: own, Now: t0})
	if len(got) != 0 {
		t.Errorf("got %s, want converged", show(got))
	}
}

// While the peer still announces, a new report is asked for no sooner than
// ReportDelay after the last one, and the wait says why in plain words.
func TestPlanLink_PeerStillAnnouncesWaitsBeforeNextReport(t *testing.T) {
	v := activating(80*time.Second + 30*time.Second)
	v.Report = &transitgateway.RouteReport{ID: "r1", Status: "complete", Routes: map[string][]string{"c-peer": {shared}}}
	v.RequestedAt = at(time.Hour + 80*time.Second)
	got := PlanLink(v)
	if show(got) != "[Wait   ]" || !strings.Contains(reasonOf(got), "still announces "+shared) {
		t.Errorf("got %s %q", show(got), reasonOf(got))
	}
}

// A filter with no creation time cannot be ordered: both Active sites would
// wait with no reason. Say so.
func TestPlanLink_BothActiveWithoutCreationTimeSaysSo(t *testing.T) {
	v := active(LinkView{
		Own:  []transitgateway.PrefixFilter{deny("d1", time.Time{})},
		Peer: []transitgateway.PrefixFilter{deny("p1", t0)}, PeerDeniedThisEpoch: true, PeerDeniedAt: at(0), Now: t0.Add(time.Hour),
	})
	got := PlanLink(v)
	if show(got) != "[Wait   ]" || !strings.Contains(reasonOf(got), "no creation time") {
		t.Errorf("got %s %q", show(got), reasonOf(got))
	}
}
