package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

const metricsPage = `# HELP ebpf_agent_dropped_flows_total Number of dropped flows
# TYPE ebpf_agent_dropped_flows_total counter
ebpf_agent_dropped_flows_total{reason="CannotUpdateFlowsHashMap",source="flow-fetcher"} %d
ebpf_agent_dropped_flows_total{reason="full",source="limiter"} 2
ebpf_agent_dropped_flows_total_other 99
ebpf_agent_evictions_total 7
`

func TestParseDroppedFlows(t *testing.T) {
	got, err := parseDroppedFlows([]byte(fmt.Sprintf(metricsPage, 5)))
	if err != nil || got != 7 {
		t.Errorf("parse = %v, %v; want 7 (5 + 2, other metrics left out)", got, err)
	}
	if got, err := parseDroppedFlows([]byte("ebpf_agent_evictions_total 1\n")); err != nil || got != 0 {
		t.Errorf("a page without the counter = %v, %v; want 0 (the agent has dropped nothing yet)", got, err)
	}
	if _, err := parseDroppedFlows([]byte("ebpf_agent_dropped_flows_total{a=\"b\"} x\n")); err == nil {
		t.Error("a bad value: want an error")
	}
}

func agentPodAt(name, node, hostIP string) *corev1.Pod {
	p := agentPod(name, node, true, t0)
	p.Status.HostIP = hostIP
	return p
}

// Item 4: the collector reads each Ready agent's dropped-flow counter and sums
// the growth per node, across agent restarts. The first reading of an agent is
// only its baseline: its total since it started is not new. A node it cannot read is an error, never
// a quiet 0.
func TestDropScraper_PerNodeAcrossRestarts(t *testing.T) {
	var mu sync.Mutex
	values := map[string]int{"10.240.0.21": 5}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		v, ok := values[r.URL.Query().Get("host")]
		if !ok || r.URL.Path != "/metrics" {
			http.Error(w, "no", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintf(w, metricsPage, v)
	}))
	t.Cleanup(srv.Close)
	cov := openTestCoverage(t)
	agents := newAgentTracker(cov, (&clock{t: t0}).now)
	agents.upsert(agentPodAt("agent-1", "n1", "10.240.0.21"))
	agents.upsert(agentPodAt("agent-2", "n2", "10.240.0.22"))
	d := newDropScraper(agents, 9400)
	d.url = func(host string, port int) string { return srv.URL + "/metrics?host=" + host }

	d.scrapeOnce(context.Background())
	drops, errs := d.state()
	if drops["n1"] != 0 || len(drops) != 1 {
		t.Errorf("drops = %v, want n1 0 (the first reading is only the baseline) and nothing for n2", drops)
	}
	if errs["n2"] == "" || errs["n1"] != "" {
		t.Errorf("errors = %v, want one for n2 only", errs)
	}

	mu.Lock()
	values["10.240.0.21"] = 8 // 3 more
	values["10.240.0.22"] = 0
	mu.Unlock()
	d.scrapeOnce(context.Background())
	mu.Lock()
	values["10.240.0.21"] = 1 // the agent restarted: its counter began again
	mu.Unlock()
	d.scrapeOnce(context.Background())
	drops, errs = d.state()
	// n1: baseline 7, then +3, then the restarted agent's 1 + 2 = 3 more.
	// n2: its first good reading (2) is only the baseline.
	if drops["n1"] != 6 || drops["n2"] != 0 {
		t.Errorf("drops = %v, want n1 6 and n2 0", drops)
	}
	if len(errs) != 0 {
		t.Errorf("errors = %v, want none once n2 reads", errs)
	}

	tc := newTestCollector(t)
	tc.drops = d
	var status struct {
		AgentDroppedFlows  map[string]uint64 `json:"agentDroppedFlows"`
		AgentMetricsErrors map[string]string `json:"agentMetricsErrors"`
	}
	get(t, tc.routes(), "/v1/status", &status)
	if status.AgentDroppedFlows["n1"] != 6 || status.AgentMetricsErrors == nil {
		t.Errorf("status = %+v, want n1 6 and an (empty) error map", status)
	}
}
