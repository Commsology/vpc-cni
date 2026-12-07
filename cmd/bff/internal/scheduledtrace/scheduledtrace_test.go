package scheduledtrace

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
)

func TestParseConfig(t *testing.T) {
	good := `[{"name":"web-to-db","src":"apps/web","dst":"apps/db","proto":"tcp","port":5432},
	          {"name":"ping","src":"apps/web","dst":"10.0.0.5","proto":"icmp"}]`
	ts, err := ParseConfig([]byte(good))
	if err != nil || len(ts) != 2 {
		t.Fatalf("good config: %v %v", ts, err)
	}
	if got := ts[0].Query().Encode(); got != "dst=apps%2Fdb&port=5432&proto=tcp&src=apps%2Fweb" {
		t.Fatalf("query %q", got)
	}
	bad := map[string]string{
		"not json":       `nope`,
		"no name":        `[{"src":"a/b","dst":"c/d","proto":"icmp"}]`,
		"bad name":       `[{"name":"Bad Name","src":"a/b","dst":"c/d","proto":"icmp"}]`,
		"duplicate name": `[{"name":"x","src":"a/b","dst":"c/d","proto":"icmp"},{"name":"x","src":"a/b","dst":"c/d","proto":"icmp"}]`,
		"no source":      `[{"name":"x","dst":"c/d","proto":"icmp"}]`,
		"no target":      `[{"name":"x","src":"a/b","proto":"icmp"}]`,
		"bad protocol":   `[{"name":"x","src":"a/b","dst":"c/d","proto":"sctp"}]`,
		"tcp, no port":   `[{"name":"x","src":"a/b","dst":"c/d","proto":"tcp"}]`,
		"port too big":   `[{"name":"x","src":"a/b","dst":"c/d","proto":"tcp","port":70000}]`,
		"unknown field":  `[{"name":"x","src":"a/b","dst":"c/d","proto":"icmp","run":"rm -rf /"}]`,
	}
	for name, c := range bad {
		if _, err := ParseConfig([]byte(c)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var many []string
	for i := 0; i < MaxTraces+1; i++ {
		many = append(many, `{"name":"t`+strings.Repeat("a", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26))+`","src":"a/b","dst":"c/d","proto":"icmp"}`)
	}
	if _, err := ParseConfig([]byte("[" + strings.Join(many, ",") + "]")); err == nil {
		t.Error("more than MaxTraces accepted")
	}
}

type fakeEval struct {
	verdict traceflow.Verdict
	err     error
	seen    []url.Values
}

func (f *fakeEval) Evaluate(_ context.Context, q url.Values) (traceflow.Result, error) {
	f.seen = append(f.seen, q)
	return traceflow.Result{Verdict: f.verdict}, f.err
}

func newRunner(t *testing.T, ev *fakeEval, logs *bytes.Buffer) *Runner {
	t.Helper()
	traces := []Trace{{Name: "web-to-db", Src: "apps/web", Dst: "apps/db", Proto: "tcp", Port: 5432}}
	r := NewRunner(traces, ev, time.Minute, slog.New(slog.NewJSONHandler(logs, nil)))
	r.now = func() time.Time { return time.Unix(1000, 0) }
	return r
}

func gauge(t *testing.T, r *Runner, name string) float64 {
	t.Helper()
	return testutil.ToFloat64(r.metric(name).WithLabelValues("web-to-db"))
}

func TestRunOnce_AllowedBlockedAndFailed(t *testing.T) {
	var logs bytes.Buffer
	ev := &fakeEval{verdict: traceflow.Allowed}
	r := newRunner(t, ev, &logs)
	r.RunOnce(context.Background())
	if gauge(t, r, "scheduled_trace_blocked") != 0 || gauge(t, r, "scheduled_trace_failed") != 0 || gauge(t, r, "scheduled_trace_last_run_timestamp_seconds") != 1000 {
		t.Fatal("allowed run should read blocked 0, failed 0, last run 1000")
	}
	ev.verdict = traceflow.Blocked
	r.RunOnce(context.Background())
	if gauge(t, r, "scheduled_trace_blocked") != 1 {
		t.Fatal("blocked verdict should set blocked 1")
	}
	ev.verdict = traceflow.CannotTell
	r.RunOnce(context.Background())
	if gauge(t, r, "scheduled_trace_blocked") != 0 || gauge(t, r, "scheduled_trace_cannot_tell") != 1 {
		t.Fatal("cannot-tell should clear blocked and set cannot_tell")
	}
	ev.err = errors.New("snapshot not ready")
	r.RunOnce(context.Background())
	if gauge(t, r, "scheduled_trace_failed") != 1 {
		t.Fatal("an error should set failed 1")
	}
	ev.err, ev.verdict = nil, traceflow.Allowed
	r.RunOnce(context.Background())
	if gauge(t, r, "scheduled_trace_failed") != 0 || gauge(t, r, "scheduled_trace_cannot_tell") != 0 {
		t.Fatal("a good run should clear failed and cannot_tell")
	}
}

func TestRunOnce_AuditsOnlyChanges(t *testing.T) {
	var logs bytes.Buffer
	ev := &fakeEval{verdict: traceflow.Allowed}
	r := newRunner(t, ev, &logs)
	r.RunOnce(context.Background())
	r.RunOnce(context.Background())
	if n := strings.Count(logs.String(), "scheduled-trace-verdict"); n != 1 {
		t.Fatalf("two identical runs wrote %d audit lines, want 1:\n%s", n, logs.String())
	}
	ev.verdict = traceflow.Blocked
	r.RunOnce(context.Background())
	if n := strings.Count(logs.String(), "scheduled-trace-verdict"); n != 2 {
		t.Fatalf("a change wrote %d audit lines in total, want 2", n)
	}
	if !strings.Contains(logs.String(), `"audit":true`) || !strings.Contains(logs.String(), `"trace":"web-to-db"`) {
		t.Fatalf("audit line lacks audit flag or trace name:\n%s", logs.String())
	}
}

func TestAnnounce_RecordsTheSchedule(t *testing.T) {
	var logs bytes.Buffer
	r := newRunner(t, &fakeEval{verdict: traceflow.Allowed}, &logs)
	r.Announce()
	out := logs.String()
	for _, want := range []string{"scheduled-trace-configured", `"audit":true`, "web-to-db", "apps/web", "apps/db", "5432", "1m0s"} {
		if !strings.Contains(out, want) {
			t.Errorf("announce lacks %q:\n%s", want, out)
		}
	}
}

func TestRunOnce_SendsOnlyTheNamedEndpoints(t *testing.T) {
	var logs bytes.Buffer
	ev := &fakeEval{verdict: traceflow.Allowed}
	r := newRunner(t, ev, &logs)
	r.RunOnce(context.Background())
	if len(ev.seen) != 1 || ev.seen[0].Get("src") != "apps/web" || ev.seen[0].Get("dst") != "apps/db" || ev.seen[0].Get("port") != "5432" {
		t.Fatalf("evaluator saw %v", ev.seen)
	}
}
