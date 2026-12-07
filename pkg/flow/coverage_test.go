package flow

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openCov(t *testing.T) (*Coverage, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "coverage.jsonl")
	c, err := OpenCoverage(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, p
}

func TestCoverage_GapWhileNotReady(t *testing.T) {
	c, _ := openCov(t)
	c.AgentReady("w1", true, t0)
	c.AgentReady("w1", false, t0.Add(10*time.Minute))
	c.AgentReady("w1", true, t0.Add(20*time.Minute))
	got := c.Gaps(t0, t0.Add(30*time.Minute))
	if len(got) != 1 {
		t.Fatalf("gaps = %+v", got)
	}
	g := got[0]
	if g.Node != "w1" || g.Reason != "agent not ready" || !g.From.Equal(t0.Add(10*time.Minute)) || !g.To.Equal(t0.Add(20*time.Minute)) {
		t.Fatalf("gap = %+v", g)
	}
	// A window that does not touch the gap reports none.
	if got := c.Gaps(t0, t0.Add(5*time.Minute)); len(got) != 0 {
		t.Fatalf("unexpected gaps %+v", got)
	}
}

func TestCoverage_NodeWithNoAgentIsAGap(t *testing.T) {
	c, _ := openCov(t)
	c.NodeSeen("w2", t0)
	got := c.Gaps(t0, t0.Add(time.Hour))
	if len(got) != 1 || got[0].Node != "w2" || got[0].Reason != "no agent" ||
		!got[0].From.Equal(t0) || !got[0].To.Equal(t0.Add(time.Hour)) {
		t.Fatalf("gaps = %+v", got)
	}
}

func TestCoverage_GapSurvivesRestart(t *testing.T) {
	c, p := openCov(t)
	c.NodeSeen("w1", t0)
	c.AgentReady("w1", true, t0)
	c.AgentReady("w1", false, t0.Add(10*time.Minute))
	c.AgentReady("w1", true, t0.Add(20*time.Minute))
	c.NodeSeen("w2", t0)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c2, err := OpenCoverage(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	got := c2.Gaps(t0, t0.Add(30*time.Minute))
	if len(got) != 2 || got[0].Node != "w1" || got[0].Reason != "agent not ready" ||
		got[1].Node != "w2" || got[1].Reason != "no agent" {
		t.Fatalf("gaps after restart = %+v", got)
	}
}

func TestCoverage_ReadyButSilentWithVMIsAGap(t *testing.T) {
	c, _ := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	got := c.Gaps(t0, t0.Add(10*time.Minute))
	if len(got) != 1 || got[0].Reason != "agent sends nothing" || got[0].Node != "w1" ||
		!got[0].From.Equal(t0) || !got[0].To.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("gaps = %+v", got)
	}
	// Within 3 minutes of the last record it is not yet a gap.
	c.RecordFrom("w1", t0.Add(10*time.Minute))
	if got := c.Gaps(t0.Add(10*time.Minute), t0.Add(12*time.Minute)); len(got) != 0 {
		t.Fatalf("gaps = %+v", got)
	}
	// The silence that a record ended stays in history.
	got = c.Gaps(t0, t0.Add(12*time.Minute))
	if len(got) != 1 || !got[0].To.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("closed silence = %+v", got)
	}
}

func TestCoverage_SilentWithoutVMIsNotAGap(t *testing.T) {
	c, _ := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", false, t0)
	if got := c.Gaps(t0, t0.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("gaps = %+v", got)
	}
}

func TestCoverage_SilenceBeforeRestartStillAGap(t *testing.T) {
	c, p := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	c.AgentReady("w2", true, t0)
	c.HasManagedVM("w2", true, t0)
	// w2 keeps sending; w1 is silent for 30 minutes.
	for m := 0; m <= 30; m++ {
		c.RecordFrom("w2", t0.Add(time.Duration(m)*time.Minute))
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c2, err := OpenCoverage(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	got := c2.Gaps(t0, t0.Add(30*time.Minute))
	if len(got) != 1 || got[0].Node != "w1" || got[0].Reason != "agent sends nothing" ||
		!got[0].From.Equal(t0) || !got[0].To.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("gaps = %+v", got)
	}
}

func TestCoverage_NotReadyWithVMIsAGap(t *testing.T) {
	c, _ := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	c.RecordFrom("w1", t0.Add(time.Minute))
	c.AgentReady("w1", false, t0.Add(2*time.Minute))
	got := c.Gaps(t0, t0.Add(10*time.Minute))
	if len(got) != 1 || got[0].Reason != "agent not ready" || !got[0].From.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("gaps = %+v", got)
	}
}

func TestCoverage_TornLastLineDoesNotSwallowNextEvent(t *testing.T) {
	c, p := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	c.AgentReady("w1", false, t0.Add(10*time.Minute))
	_ = c.Close()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"t":"2026-10-29T12:00`)
	_ = f.Close()

	end := t0.Add(30 * time.Minute)
	c2, err := OpenCoverage(p)
	if err != nil {
		t.Fatal(err)
	}
	// The first reopen replays the history before the torn line.
	got := c2.Gaps(t0, end)
	if len(got) != 2 || got[0].Reason != "agent sends nothing" || got[1].Reason != "agent not ready" ||
		!got[1].From.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("gaps after first reopen = %+v", got)
	}
	c2.NodeSeen("w9", t0)
	_ = c2.Close()

	c3, err := OpenCoverage(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c3.Close() }()
	got = c3.Gaps(t0, end)
	if len(got) != 3 || got[2].Node != "w9" || got[2].Reason != "no agent" {
		t.Fatalf("gaps after second reopen = %+v", got)
	}
	// Ready and VM state came back too: w1 is not ready, so no open silence.
	c3.AgentReady("w1", true, end)
	if got := c3.Gaps(end, end.Add(time.Minute)); len(got) != 1 || got[0].Node != "w9" {
		t.Fatalf("state after replay = %+v", got)
	}
}

func TestCoverage_ReadyToNotReadyRecordsPriorSilence(t *testing.T) {
	c, _ := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	c.AgentReady("w1", false, t0.Add(10*time.Minute))
	got := c.Gaps(t0, t0.Add(30*time.Minute))
	if len(got) != 2 {
		t.Fatalf("gaps = %+v", got)
	}
	s, n := got[0], got[1]
	if s.Reason != "agent sends nothing" || !s.From.Equal(t0) || !s.To.Equal(t0.Add(10*time.Minute)) ||
		n.Reason != "agent not ready" || !n.From.Equal(t0.Add(10*time.Minute)) || !n.To.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("gaps = %+v", got)
	}
}

func TestCoverage_VMGoneRecordsPriorSilence(t *testing.T) {
	c, _ := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	c.HasManagedVM("w1", false, t0.Add(10*time.Minute))
	got := c.Gaps(t0, t0.Add(30*time.Minute))
	if len(got) != 1 || got[0].Reason != "agent sends nothing" ||
		!got[0].From.Equal(t0) || !got[0].To.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("gaps = %+v", got)
	}
}

func TestCoverage_ReadyReportsReplayedState(t *testing.T) {
	c, path := openCov(t)
	c.NodeSeen("w1", t0)
	c.NodeSeen("w2", t0)
	c.AgentReady("w1", true, t0)
	if !c.Ready("w1") || c.Ready("w2") || c.Ready("nope") {
		t.Errorf("Ready = %v/%v/%v, want true/false/false", c.Ready("w1"), c.Ready("w2"), c.Ready("nope"))
	}
	_ = c.Close()
	r, err := OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if !r.Ready("w1") {
		t.Error("Ready after reopen = false, want the replayed true")
	}
}

func TestCoverage_NodeGoneStopsGaps(t *testing.T) {
	c, path := openCov(t)
	c.NodeSeen("w1", t0)
	c.AgentReady("w1", true, t0)
	c.AgentReady("w1", false, t0.Add(10*time.Minute))
	c.NodeGone("w1", t0.Add(15*time.Minute))
	// The agent pod is removed after the node: it must not reopen a gap.
	c.AgentReady("w1", false, t0.Add(16*time.Minute))

	check := func(c *Coverage, when string) {
		t.Helper()
		got := c.Gaps(t0, t0.Add(time.Hour))
		if len(got) != 1 || got[0].Reason != ReasonNotReady ||
			!got[0].From.Equal(t0.Add(10*time.Minute)) || !got[0].To.Equal(t0.Add(15*time.Minute)) {
			t.Errorf("%s: gaps = %+v, want only the not-ready gap, ending when the node went", when, got)
		}
	}
	check(c, "live")
	_ = c.Close()
	r, err := OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	check(r, "after reopen")

	// A node of the same name that comes back is tracked again.
	r.NodeSeen("w1", t0.Add(30*time.Minute))
	got := r.Gaps(t0.Add(20*time.Minute), t0.Add(40*time.Minute))
	if len(got) != 1 || got[0].Reason != ReasonNoAgent || !got[0].From.Equal(t0.Add(30*time.Minute)) {
		t.Errorf("returned node: gaps = %+v, want a no-agent gap from its return", got)
	}
}

func TestCoverage_NodeGoneEndsOpenSilence(t *testing.T) {
	c, _ := openCov(t)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	c.NodeGone("w1", t0.Add(10*time.Minute))
	got := c.Gaps(t0, t0.Add(time.Hour))
	if len(got) != 1 || got[0].Reason != ReasonSilent || !got[0].To.Equal(t0.Add(10*time.Minute)) {
		t.Errorf("gaps = %+v, want the silence kept up to the node's removal and no later", got)
	}
}

func TestCoverage_NodesListsTrackedNodes(t *testing.T) {
	c, path := openCov(t)
	c.NodeSeen("w2", t0)
	c.NodeSeen("w1", t0)
	c.AgentReady("w3", true, t0)
	c.NodeSeen("w4", t0)
	c.NodeGone("w4", t0.Add(time.Minute))
	c.RecordFrom("w5", t0) // a record alone does not make a node tracked
	want := []string{"w1", "w2", "w3"}
	if got := c.Nodes(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Nodes = %v, want %v", got, want)
	}
	_ = c.Close()
	r, err := OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if got := r.Nodes(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Nodes after reopen = %v, want %v", got, want)
	}
}

func TestCoverage_NodeSeenAfterGoneRevives(t *testing.T) {
	c, path := openCov(t)
	c.NodeSeen("w1", t0)
	c.AgentReady("w1", true, t0)
	c.NodeGone("w1", t0.Add(10*time.Minute))
	c.NodeSeen("w1", t0.Add(20*time.Minute))
	c.AgentReady("w1", true, t0.Add(25*time.Minute))
	c.AgentReady("w1", false, t0.Add(30*time.Minute))

	check := func(c *Coverage, when string) {
		t.Helper()
		if got := c.Nodes(); len(got) != 1 || got[0] != "w1" {
			t.Errorf("%s: Nodes = %v, want [w1]", when, got)
		}
		got := c.Gaps(t0, t0.Add(40*time.Minute))
		if len(got) != 2 ||
			got[0].Reason != ReasonNoAgent || !got[0].From.Equal(t0.Add(20*time.Minute)) || !got[0].To.Equal(t0.Add(25*time.Minute)) ||
			got[1].Reason != ReasonNotReady || !got[1].From.Equal(t0.Add(30*time.Minute)) || !got[1].To.Equal(t0.Add(40*time.Minute)) {
			t.Errorf("%s: gaps = %+v, want no agent 12:20-12:25 and not ready from 12:30", when, got)
		}
	}
	check(c, "live")
	_ = c.Close()
	r, err := OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	check(r, "after reopen")
}

// A short collector restart is a gap on every tracked node, from the last
// heartbeat to the start, and it survives the next restart.
func TestCoverage_RestartIsAGapFromTheLastHeartbeat(t *testing.T) {
	c, p := openCov(t)
	c.NodeSeen("w1", t0)
	c.AgentReady("w1", true, t0)
	c.HasManagedVM("w1", true, t0)
	c.NodeSeen("w2", t0)
	c.AgentReady("w2", true, t0)
	c.NodeSeen("gone", t0)
	c.NodeGone("gone", t0.Add(time.Minute))
	c.RecordFrom("w1", t0.Add(2*time.Minute))
	c.Heartbeat(t0.Add(2 * time.Minute))
	c.Heartbeat(t0.Add(3 * time.Minute))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	start := t0.Add(5 * time.Minute)
	c2, err := OpenCoverage(p)
	if err != nil {
		t.Fatal(err)
	}
	c2.CollectorStarted(start)
	want := []Gap{
		{Node: "w1", From: t0.Add(3 * time.Minute), To: start, Reason: ReasonCollectorDown},
		{Node: "w2", From: t0.Add(3 * time.Minute), To: start, Reason: ReasonCollectorDown},
	}
	check := func(c *Coverage, when string) {
		t.Helper()
		// Up to a minute after the start: the restart is not also a silence.
		// The removed node has its own, older gap and no restart gap.
		var got []Gap
		for _, g := range c.Gaps(t0, start.Add(time.Minute)) {
			if g.Node != "gone" {
				got = append(got, g)
			} else if g.Reason == ReasonCollectorDown {
				t.Errorf("%s: the removed node has a restart gap", when)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: gaps = %+v, want %+v", when, got, want)
		}
	}
	check(c2, "after start")
	if err := c2.Close(); err != nil {
		t.Fatal(err)
	}
	c3, err := OpenCoverage(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c3.Close() })
	check(c3, "after another open")
	// A second start right away adds nothing new: the start was a heartbeat.
	c3.CollectorStarted(start)
	check(c3, "after a second start at the same time")
}

// A fresh file has no heartbeat, so a first start records no gap.
func TestCoverage_FirstStartIsNoGap(t *testing.T) {
	c, _ := openCov(t)
	c.NodeSeen("w1", t0)
	c.AgentReady("w1", true, t0)
	c.CollectorStarted(t0.Add(time.Minute))
	if got := c.Gaps(t0, t0.Add(2*time.Minute)); len(got) != 0 {
		t.Errorf("gaps = %+v, want none", got)
	}
}
