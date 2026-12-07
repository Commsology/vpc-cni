package handler

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/thanos"
)

// ObservabilitySummary is the cluster-wide observability overview payload.
type ObservabilitySummary struct {
	ThanosAvailable   bool              `json:"thanosAvailable"`
	GatewaysReporting int               `json:"gatewaysReporting"`
	Throughput        ThroughputSummary `json:"throughput"`
	ErrorRate         ErrorRateSummary  `json:"errorRate"`
	Conntrack         []ConntrackEntry  `json:"conntrack"`
	DHCP              []DHCPEntry       `json:"dhcp"`
}

type ThroughputSummary struct {
	RxBps    float64     `json:"rxBps"`
	TxBps    float64     `json:"txBps"`
	RxSeries []DataPoint `json:"rxSeries"`
	TxSeries []DataPoint `json:"txSeries"`
}

type ErrorRateSummary struct {
	RxPerSec float64     `json:"rxPerSec"`
	TxPerSec float64     `json:"txPerSec"`
	Series   []DataPoint `json:"series"`
}

type ConntrackEntry struct {
	Gateway string  `json:"gateway"`
	Entries float64 `json:"entries"`
	Max     float64 `json:"max"`
	Pct     float64 `json:"pct"`
}

type DHCPEntry struct {
	Network        string  `json:"network"`
	Active         float64 `json:"active"`
	PoolSize       float64 `json:"poolSize"`
	UtilizationPct float64 `json:"utilizationPct"`
}

// ObservabilityHandler serves the cluster-wide observability summary. It keeps a
// possibly-nil Thanos client so it can answer with thanosAvailable=false rather
// than 404 when metrics are not wired.
type ObservabilityHandler struct {
	thanos *thanos.Client
	access MetricsAccess
}

// NewObservabilityHandler builds the handler. The summary adds up every
// gateway in the cluster, so it needs the caller's right to read gateways in
// all namespaces.
func NewObservabilityHandler(thanosClient *thanos.Client, access MetricsAccess) *ObservabilityHandler {
	return &ObservabilityHandler{thanos: thanosClient, access: access}
}

// GetSummary handles GET /api/v1/observability/summary?range=1h&step=1m
func (h *ObservabilityHandler) GetSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.thanos == nil {
		WriteJSON(w, http.StatusOK, ObservabilitySummary{ThanosAvailable: false})
		return
	}
	if refuseMetrics(w, r, h.access, "") {
		return
	}
	ctx := r.Context()
	start, end, step, err := queryWindow(r)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_RANGE")
		return
	}

	summary := ObservabilitySummary{ThanosAvailable: true}
	summary.Throughput = h.queryThroughput(ctx, start, end, step)
	summary.ErrorRate = h.queryErrorRate(ctx, start, end, step)
	summary.Conntrack = h.queryConntrack(ctx)
	summary.DHCP = h.queryDHCP(ctx)
	summary.GatewaysReporting = h.queryGatewaysReporting(ctx)

	WriteJSON(w, http.StatusOK, summary)
}

func (h *ObservabilityHandler) queryThroughput(ctx context.Context, start, end, step string) ThroughputSummary {
	var out ThroughputSummary
	if rx, err := h.thanos.QueryInstant(ctx, `sum(rate(router_interface_rx_bytes_total[5m]))`); err == nil {
		out.RxBps = extractFirstValue(rx)
	}
	if tx, err := h.thanos.QueryInstant(ctx, `sum(rate(router_interface_tx_bytes_total[5m]))`); err == nil {
		out.TxBps = extractFirstValue(tx)
	}
	if rxs, err := h.thanos.QueryRange(ctx, `sum(rate(router_interface_rx_bytes_total[1m]))`, start, end, step); err == nil {
		out.RxSeries = extractTimeSeries(rxs)
	}
	if txs, err := h.thanos.QueryRange(ctx, `sum(rate(router_interface_tx_bytes_total[1m]))`, start, end, step); err == nil {
		out.TxSeries = extractTimeSeries(txs)
	}
	return out
}

func (h *ObservabilityHandler) queryErrorRate(ctx context.Context, start, end, step string) ErrorRateSummary {
	var out ErrorRateSummary
	if rx, err := h.thanos.QueryInstant(ctx, `sum(rate(router_interface_rx_errors_total[5m]))`); err == nil {
		out.RxPerSec = extractFirstValue(rx)
	}
	if tx, err := h.thanos.QueryInstant(ctx, `sum(rate(router_interface_tx_errors_total[5m]))`); err == nil {
		out.TxPerSec = extractFirstValue(tx)
	}
	if s, err := h.thanos.QueryRange(ctx, `sum(rate(router_interface_rx_errors_total[1m])) + sum(rate(router_interface_tx_errors_total[1m]))`, start, end, step); err == nil {
		out.Series = extractTimeSeries(s)
	}
	return out
}

// seriesByLabel maps each result series' given label value to its scalar sample.
func seriesByLabel(result *thanos.QueryResult, label string) map[string]float64 {
	out := map[string]float64{}
	if result == nil {
		return out
	}
	for _, s := range result.Data.Result {
		key := s.Metric[label]
		if key == "" || len(s.Value) < 2 {
			continue
		}
		out[key] = parseValueString(s.Value[1])
	}
	return out
}

func (h *ObservabilityHandler) queryConntrack(ctx context.Context) []ConntrackEntry {
	// Always a non-nil slice so it serialises as JSON [] (not null) — the page
	// treats these arrays as always-present; a null would crash it on partial failure.
	out := []ConntrackEntry{}
	entries, err1 := h.thanos.QueryInstant(ctx, `router_conntrack_entries`)
	max, err2 := h.thanos.QueryInstant(ctx, `router_conntrack_max`)
	if err1 != nil || err2 != nil {
		return out
	}
	byPodEntries := seriesByLabel(entries, "pod")
	byPodMax := seriesByLabel(max, "pod")
	for pod, e := range byPodEntries {
		m := byPodMax[pod]
		pct := 0.0
		if m > 0 {
			pct = e / m
		}
		out = append(out, ConntrackEntry{
			Gateway: strings.TrimPrefix(pod, "vng-"),
			Entries: e, Max: m, Pct: pct,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pct > out[j].Pct })
	return out
}

func (h *ObservabilityHandler) queryDHCP(ctx context.Context) []DHCPEntry {
	// Always a non-nil slice so it serialises as JSON [] (not null).
	out := []DHCPEntry{}
	active, err1 := h.thanos.QueryInstant(ctx, `router_dhcp_active_leases`)
	pool, err2 := h.thanos.QueryInstant(ctx, `router_dhcp_pool_size`)
	if err1 != nil || err2 != nil {
		return out
	}
	byIfActive := seriesByLabel(active, "interface")
	byIfPool := seriesByLabel(pool, "interface")
	for iface, a := range byIfActive {
		p := byIfPool[iface]
		util := 0.0
		if p > 0 {
			util = a / p
		}
		out = append(out, DHCPEntry{Network: iface, Active: a, PoolSize: p, UtilizationPct: util})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UtilizationPct > out[j].UtilizationPct })
	return out
}

func (h *ObservabilityHandler) queryGatewaysReporting(ctx context.Context) int {
	res, err := h.thanos.QueryInstant(ctx, `count(count by (pod)(router_process_running))`)
	if err != nil {
		return 0
	}
	return int(extractFirstValue(res))
}
