package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// droppedFlowsMetric is the agent's count of flows it could not record: its
// flow map was full (CACHE_MAX_FLOWS) or its export buffer was. The agent
// serves it on its metrics port with METRICS_ENABLE=true.
const droppedFlowsMetric = "ebpf_agent_dropped_flows_total"

const (
	scrapeEvery   = time.Minute
	scrapeTimeout = 5 * time.Second
	maxMetricPage = 4 << 20
)

// dropScraper reads each Ready agent's dropped-flow counter and keeps a total
// per node since the collector started, across agent restarts. A node whose
// counter cannot be read has an error instead of a number, so a failed read
// never looks like "no drops". It is safe for concurrent use.
type dropScraper struct {
	agents *agentTracker
	port   int
	client *http.Client
	// url builds the metrics address of the agent on a host.
	url func(host string, port int) string

	mu     sync.Mutex
	last   map[string]float64 // agent pod -> the counter at the last read
	totals map[string]uint64  // node -> flows dropped since the collector started
	errs   map[string]string  // node -> why the last read failed
}

func newDropScraper(agents *agentTracker, port int) *dropScraper {
	return &dropScraper{
		agents: agents,
		port:   port,
		client: &http.Client{Timeout: scrapeTimeout},
		url: func(host string, port int) string {
			return "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/metrics"
		},
		last:   map[string]float64{},
		totals: map[string]uint64{},
		errs:   map[string]string{},
	}
}

// run reads every agent once a minute until ctx ends.
func (d *dropScraper) run(ctx context.Context) {
	t := time.NewTicker(scrapeEvery)
	defer t.Stop()
	for {
		d.scrapeOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// scrapeOnce reads the counter of every Ready agent pod.
func (d *dropScraper) scrapeOnce(ctx context.Context) {
	for _, p := range d.agents.readyPods() {
		v, err := d.read(ctx, p.hostIP)
		d.mu.Lock()
		if err != nil {
			if d.errs[p.node] != err.Error() {
				slog.Warn("reading an agent's dropped-flow count failed", "node", p.node, "error", err)
			}
			d.errs[p.node] = err.Error()
			d.mu.Unlock()
			continue
		}
		delete(d.errs, p.node)
		prev, seen := d.last[p.key]
		// The first reading of an agent is only its baseline: the total since
		// it started is not new. A counter that went down means a restart,
		// and the new counter began again from zero.
		var delta float64
		switch {
		case !seen:
		case v >= prev:
			delta = v - prev
		default:
			delta = v
		}
		d.last[p.key] = v
		d.totals[p.node] += uint64(delta)
		d.mu.Unlock()
	}
}

func (d *dropScraper) read(ctx context.Context, host string) (float64, error) {
	if host == "" {
		return 0, fmt.Errorf("the agent pod has no host address yet")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url(host, d.port), nil)
	if err != nil {
		return 0, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("the agent's metrics port answered %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxMetricPage))
	if err != nil {
		return 0, err
	}
	return parseDroppedFlows(b)
}

// state returns the total dropped per node that could be read, and the read
// error of each node that could not.
func (d *dropScraper) state() (map[string]uint64, map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	drops := make(map[string]uint64, len(d.totals))
	for k, v := range d.totals {
		drops[k] = v
	}
	errs := make(map[string]string, len(d.errs))
	for k, v := range d.errs {
		errs[k] = v
	}
	return drops, errs
}

// parseDroppedFlows sums every series of the dropped-flow counter in a
// Prometheus text page. A page without it means nothing was dropped yet: the
// agent registers a series at its first drop.
func parseDroppedFlows(page []byte) (float64, error) {
	var total float64
	sc := bufio.NewScanner(bytes.NewReader(page))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, droppedFlowsMetric) {
			continue
		}
		rest := line[len(droppedFlowsMetric):]
		switch {
		case strings.HasPrefix(rest, "{"):
			i := strings.LastIndex(rest, "}")
			if i < 0 {
				return 0, fmt.Errorf("bad metric line %q", line)
			}
			rest = rest[i+1:]
		case strings.HasPrefix(rest, " "):
		default:
			continue // another metric with this prefix
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			return 0, fmt.Errorf("bad metric line %q", line)
		}
		v, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			return 0, fmt.Errorf("bad metric value in %q", line)
		}
		total += v
	}
	return total, sc.Err()
}
