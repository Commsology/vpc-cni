package flow

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"
)

type fakeSink struct {
	mu    sync.Mutex
	got   [][]ExportRow
	fails int   // fail this many deliveries first
	err   error // the error to fail with
}

func (f *fakeSink) Name() string { return "fake" }
func (f *fakeSink) Deliver(_ context.Context, rows []ExportRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails > 0 {
		f.fails--
		return f.err
	}
	f.got = append(f.got, rows)
	return nil
}

func newTestExporter(s Sink, r RuleResolver) *Exporter {
	e := NewExporter(s, r, func() time.Time { return t0 })
	e.sleep = func(context.Context, time.Duration) error { return nil }
	return e
}

func exportRows(n int) []Row {
	rows := testRows(n)
	for i := range rows {
		rows[i].VMAddr = netip.MustParseAddr("10.0.0.5")
		rows[i].Peer = netip.MustParseAddr("10.0.0.9")
	}
	return rows
}

func TestExporter_DeliversRowsWithTheirRule(t *testing.T) {
	s := &fakeSink{}
	yes := true
	e := newTestExporter(s, func(Row) (string, *bool) { return "app/web", &yes })
	if err := e.Send(context.Background(), exportRows(2)); err != nil {
		t.Fatal(err)
	}
	if len(s.got) != 1 || len(s.got[0]) != 2 {
		t.Fatalf("got %v", s.got)
	}
	if r := s.got[0][0]; r.Rule != "app/web" || r.Allowed == nil || !*r.Allowed {
		t.Errorf("rule = %q allowed = %v", r.Rule, r.Allowed)
	}
}

func TestExporter_NoResolverLeavesTheRuleOut(t *testing.T) {
	s := &fakeSink{}
	e := newTestExporter(s, nil)
	_ = e.Send(context.Background(), exportRows(1))
	if r := s.got[0][0]; r.Rule != "" || r.Allowed != nil {
		t.Errorf("rule = %q allowed = %v, want none", r.Rule, r.Allowed)
	}
}

func TestExporter_RetriesThenKeepsTheBatchQueued(t *testing.T) {
	s := &fakeSink{fails: 100, err: errors.New("down")}
	e := newTestExporter(s, nil)
	if err := e.Send(context.Background(), exportRows(1)); err == nil {
		t.Fatal("want an error")
	}
	if st := e.Status(); st.Queued != 1 || st.LastErrorText == "" {
		t.Fatalf("status = %+v", st)
	}
	s.mu.Lock()
	s.fails = 0
	s.mu.Unlock()
	if err := e.Send(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if st := e.Status(); st.Queued != 0 || st.LastErrorText != "" || st.LastSend.IsZero() {
		t.Errorf("status after recovery = %+v", st)
	}
}

func TestExporter_DropsABatchTheTargetRejectsForGood(t *testing.T) {
	s := &fakeSink{fails: 1, err: permanentError{errors.New("403")}}
	e := newTestExporter(s, nil)
	if err := e.Send(context.Background(), exportRows(1)); err == nil {
		t.Fatal("want an error")
	}
	if st := e.Status(); st.Queued != 0 || st.Dropped != 1 {
		t.Errorf("status = %+v, want the batch dropped and counted", st)
	}
}

func TestExporter_QueueIsCapped(t *testing.T) {
	s := &fakeSink{fails: 1 << 30, err: errors.New("down")}
	e := newTestExporter(s, nil)
	for i := 0; i < MaxQueuedBatches+5; i++ {
		_ = e.Send(context.Background(), exportRows(1))
	}
	if st := e.Status(); st.Queued != MaxQueuedBatches || st.Dropped != 5 {
		t.Errorf("status = %+v", st)
	}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func asPermanent(err error, target *permanentError) bool { return errors.As(err, target) }
