package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
)

type captureSink struct {
	mu   sync.Mutex
	rows []flow.ExportRow
}

func (s *captureSink) Name() string { return "capture" }
func (s *captureSink) Deliver(_ context.Context, rows []flow.ExportRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, rows...)
	return nil
}
func (s *captureSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

func newExportCollector(t *testing.T, sink flow.Sink, resolve flow.RuleResolver) *testCollector {
	t.Helper()
	tc := newTestCollector(t)
	exp := flow.NewExporter(sink, resolve, tc.clock.now)
	tc.exporters = newExportLanes([]*flow.Exporter{exp})
	return tc
}

func TestCollector_ExportsEveryFlushedRowWithItsRule(t *testing.T) {
	sink := &captureSink{}
	yes := true
	tc := newExportCollector(t, sink, func(flow.Row) (string, *bool) { return "app/web", &yes })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); tc.runExporters(ctx) }()

	tc.ingestLive()
	tc.clock.t = tc.clock.t.Add(2 * time.Minute)
	tc.flush()
	deadline := time.Now().Add(3 * time.Second)
	for sink.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if sink.count() != 1 {
		t.Fatalf("exported %d rows, want 1", sink.count())
	}
	if r := sink.rows[0]; r.Rule != "app/web" || r.Allowed == nil || !*r.Allowed {
		t.Errorf("row = %+v, want the rule on it", r)
	}
}

func TestCollector_StatusListsTheExporters(t *testing.T) {
	tc := newExportCollector(t, &captureSink{}, nil)
	var status struct {
		Exports []flow.ExportStatus `json:"exports"`
	}
	get(t, tc.routes(), "/v1/status", &status)
	if len(status.Exports) != 1 || status.Exports[0].Name != "capture" {
		t.Errorf("exports = %+v", status.Exports)
	}
}

func TestCollector_FullExportQueueDropsAndCounts(t *testing.T) {
	tc := newExportCollector(t, &captureSink{}, nil)
	rows := []flow.Row{{Minute: t0}}
	// Nothing drains the lane (no runExporters), so it fills and then drops.
	for i := 0; i < flow.MaxQueuedBatches+3; i++ {
		tc.queueExports(rows)
	}
	if st := tc.exportStatuses(); len(st) != 1 || st[0].Dropped != 3 {
		t.Errorf("status = %+v, want 3 dropped", st)
	}
}

func TestCollector_NoExportersStatusHasNoExportsKey(t *testing.T) {
	tc := newTestCollector(t)
	var status map[string]any
	get(t, tc.routes(), "/v1/status", &status)
	if _, ok := status["exports"]; ok {
		t.Errorf("exports present with none configured: %v", status["exports"])
	}
}
