// Package scheduledtrace re-runs saved traces on a timer and exports what they
// find as metrics, so an alert can fire when a path that was allowed becomes
// blocked. A trace only reads: it is worked out from the rules, and no packet
// is sent. The schedule comes from the chart, so only an admin can set it.
package scheduledtrace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
)

// MaxTraces is how many saved traces one runner accepts. Each run reads the
// cluster and the VPC snapshot, so the list is kept small.
const MaxTraces = 50

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Trace is one saved trace: a source, a target and a kind of packet. Source and
// target are "namespace/vm", "namespace/vm/interface" or one address, as the
// console's trace takes them.
type Trace struct {
	Name  string `json:"name"`
	Src   string `json:"src"`
	Dst   string `json:"dst"`
	Proto string `json:"proto"`
	Port  int    `json:"port,omitempty"`
}

// ParseConfig reads and checks the saved traces. It refuses an unknown field,
// so a typo cannot turn into a silently weaker trace.
func ParseConfig(data []byte) ([]Trace, error) {
	var ts []Trace
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ts); err != nil {
		return nil, fmt.Errorf("saved traces: %w", err)
	}
	if len(ts) > MaxTraces {
		return nil, fmt.Errorf("saved traces: %d traces, at most %d", len(ts), MaxTraces)
	}
	seen := map[string]bool{}
	for i, t := range ts {
		switch {
		case !nameRE.MatchString(t.Name):
			return nil, fmt.Errorf("saved traces: trace %d needs a name of lower-case letters, digits and dashes", i+1)
		case seen[t.Name]:
			return nil, fmt.Errorf("saved traces: name %q is used twice", t.Name)
		case t.Src == "" || t.Dst == "":
			return nil, fmt.Errorf("saved traces: %q needs a source and a target", t.Name)
		}
		seen[t.Name] = true
		switch t.Proto {
		case "icmp":
		case "tcp", "udp":
			if t.Port < 1 || t.Port > 65535 {
				return nil, fmt.Errorf("saved traces: %q needs a port from 1 to 65535", t.Name)
			}
		default:
			return nil, fmt.Errorf("saved traces: %q has protocol %q, want tcp, udp or icmp", t.Name, t.Proto)
		}
	}
	return ts, nil
}

// Query is the trace as the console's trace endpoint takes it.
func (t Trace) Query() url.Values {
	v := url.Values{"src": {t.Src}, "dst": {t.Dst}, "proto": {t.Proto}}
	if t.Port != 0 {
		v.Set("port", strconv.Itoa(t.Port))
	}
	return v
}

// Evaluator runs one trace.
type Evaluator interface {
	Evaluate(ctx context.Context, q url.Values) (traceflow.Result, error)
}

// Runner re-runs the saved traces every interval.
type Runner struct {
	traces   []Trace
	eval     Evaluator
	interval time.Duration
	log      *slog.Logger
	now      func() time.Time

	reg     *prometheus.Registry
	gauges  map[string]*prometheus.GaugeVec
	verdict map[string]string
}

var gaugeHelp = map[string]string{
	"scheduled_trace_blocked":                    "1 when the saved trace found the path blocked, else 0",
	"scheduled_trace_cannot_tell":                "1 when the saved trace could not decide (a hop it cannot check), else 0",
	"scheduled_trace_failed":                     "1 when the last run of the saved trace failed to run, else 0",
	"scheduled_trace_last_run_timestamp_seconds": "Unix time of the last run of the saved trace",
}

// NewRunner returns a runner and registers its metrics in its own registry.
func NewRunner(traces []Trace, ev Evaluator, interval time.Duration, log *slog.Logger) *Runner {
	r := &Runner{
		traces: traces, eval: ev, interval: interval, log: log, now: time.Now,
		reg: prometheus.NewRegistry(), gauges: map[string]*prometheus.GaugeVec{}, verdict: map[string]string{},
	}
	for name, help := range gaugeHelp {
		g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, []string{"trace"})
		r.reg.MustRegister(g)
		r.gauges[name] = g
	}
	return r
}

// Registry holds the runner's metrics.
func (r *Runner) Registry() *prometheus.Registry { return r.reg }

func (r *Runner) metric(name string) *prometheus.GaugeVec { return r.gauges[name] }

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Announce writes the schedule to the audit log.
func (r *Runner) Announce() {
	for _, t := range r.traces {
		r.log.Info("scheduled-trace-configured", "audit", true, "trace", t.Name,
			"src", t.Src, "dst", t.Dst, "proto", t.Proto, "port", t.Port, "interval", r.interval.String())
	}
}

// RunOnce runs every saved trace once and updates the metrics. A change of
// verdict is written to the audit log.
func (r *Runner) RunOnce(ctx context.Context) {
	for _, t := range r.traces {
		res, err := r.eval.Evaluate(ctx, t.Query())
		r.metric("scheduled_trace_last_run_timestamp_seconds").WithLabelValues(t.Name).Set(float64(r.now().Unix()))
		if err != nil {
			r.metric("scheduled_trace_failed").WithLabelValues(t.Name).Set(1)
			r.log.Warn("scheduled trace failed", "trace", t.Name, "error", err.Error())
			continue
		}
		r.metric("scheduled_trace_failed").WithLabelValues(t.Name).Set(0)
		r.metric("scheduled_trace_blocked").WithLabelValues(t.Name).Set(b2f(res.Verdict == traceflow.Blocked))
		r.metric("scheduled_trace_cannot_tell").WithLabelValues(t.Name).Set(b2f(res.Verdict == traceflow.CannotTell))
		if prev := r.verdict[t.Name]; prev != string(res.Verdict) {
			r.verdict[t.Name] = string(res.Verdict)
			r.log.Info("scheduled-trace-verdict", "audit", true, "trace", t.Name,
				"verdict", string(res.Verdict), "previous", prev, "firstBlock", res.FirstBlock)
		}
	}
}

// Run announces the schedule, then runs the traces now and every interval until
// ctx ends.
func (r *Runner) Run(ctx context.Context) error {
	if r.interval <= 0 {
		return errors.New("scheduled traces: the interval must be above zero")
	}
	r.Announce()
	r.RunOnce(ctx)
	tick := time.NewTicker(r.interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			r.RunOnce(ctx)
		}
	}
}
