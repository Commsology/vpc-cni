package handler

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/thanos"
)

// NetworkGatewayMetricsHandler serves per-gateway metrics from Thanos/Prometheus.
type NetworkGatewayMetricsHandler struct {
	thanos *thanos.Client
	access MetricsAccess
}

// NewNetworkGatewayMetricsHandler creates a handler. Returns nil if thanos is nil.
// Every request is checked with access before any query: the BFF reads Thanos
// with its own account, so the caller's right to the namespace is the only gate.
func NewNetworkGatewayMetricsHandler(thanos *thanos.Client, access MetricsAccess) *NetworkGatewayMetricsHandler {
	if thanos == nil {
		return nil
	}
	return &NetworkGatewayMetricsHandler{thanos: thanos, access: access}
}

// --- Response types ---

type GatewayHealthSummary struct {
	Status         string             `json:"status"`
	Reasons        []string           `json:"reasons"`
	UptimeSeconds  float64            `json:"uptimeSeconds"`
	Interfaces     []InterfaceSummary `json:"interfaces"`
	ConntrackPct   float64            `json:"conntrackPct"`
	Processes      map[string]bool    `json:"processes"`
	MetricsEnabled bool               `json:"metricsEnabled"`
}

type InterfaceSummary struct {
	Name   string  `json:"name"`
	RxBps  float64 `json:"rxBps"`
	TxBps  float64 `json:"txBps"`
	RxErrs float64 `json:"rxErrors"`
	TxErrs float64 `json:"txErrors"`
}

type InterfaceTimeSeries struct {
	Interface string      `json:"interface"`
	RxBps     []DataPoint `json:"rxBps"`
	TxBps     []DataPoint `json:"txBps"`
	RxPps     []DataPoint `json:"rxPps"`
	TxPps     []DataPoint `json:"txPps"`
}

type DataPoint struct {
	T int64   `json:"t"`
	V float64 `json:"v"`
}

type ConntrackTimeSeries struct {
	Entries    []DataPoint `json:"entries"`
	Max        float64     `json:"max"`
	Percentage float64     `json:"percentage"`
}

type DHCPPoolMetrics struct {
	Interface    string  `json:"interface"`
	ActiveLeases float64 `json:"activeLeases"`
	PoolSize     float64 `json:"poolSize"`
	Utilization  float64 `json:"utilization"`
}

type NFTRuleMetrics struct {
	Table   string  `json:"table"`
	Chain   string  `json:"chain"`
	Comment string  `json:"comment"`
	Packets float64 `json:"packets"`
	Bytes   float64 `json:"bytes"`
}

// --- Handlers ---

// GetSummary returns aggregated health for a network gateway.
// GET /api/v1/network-gateways/{name}/metrics/summary?namespace=...
func (h *NetworkGatewayMetricsHandler) GetSummary(w http.ResponseWriter, r *http.Request) {
	gateway, ns, ok := h.params(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	podSelector := gatewaySelector(gateway, ns)

	// Uptime
	uptimeResult, _ := h.thanos.QueryInstant(ctx, fmt.Sprintf(`gateway_uptime_seconds%s`, podSelector))
	uptime := extractFirstValue(uptimeResult)

	// Interface rates
	rxRateResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`rate(gateway_interface_rx_bytes_total%s[1m])`, podSelector))
	txRateResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`rate(gateway_interface_tx_bytes_total%s[1m])`, podSelector))

	interfaces := buildInterfaceSummaries(rxRateResult, txRateResult)
	// Errors and drops per second over the last five minutes, per interface.
	rxErrResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`rate(gateway_interface_rx_errors_total%s[5m]) + rate(gateway_interface_rx_dropped_total%s[5m])`, podSelector, podSelector))
	txErrResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`rate(gateway_interface_tx_errors_total%s[5m])`, podSelector))
	applyInterfaceErrors(interfaces, rxErrResult, txErrResult)

	// Conntrack
	ctCountResult, _ := h.thanos.QueryInstant(ctx, fmt.Sprintf(`gateway_conntrack_entries%s`, podSelector))
	ctMaxResult, _ := h.thanos.QueryInstant(ctx, fmt.Sprintf(`gateway_conntrack_max%s`, podSelector))
	ctCount := extractFirstValue(ctCountResult)
	ctMax := extractFirstValue(ctMaxResult)
	ctPct := 0.0
	if ctMax > 0 {
		ctPct = (ctCount / ctMax) * 100
	}

	// Processes
	processResult, _ := h.thanos.QueryInstant(ctx, fmt.Sprintf(`gateway_process_running%s`, podSelector))
	processes := extractProcessStatus(processResult)

	status, reasons := gatewayHealth(ctPct, interfaces)
	summary := GatewayHealthSummary{
		Status:         status,
		Reasons:        reasons,
		UptimeSeconds:  uptime,
		Interfaces:     interfaces,
		ConntrackPct:   ctPct,
		Processes:      processes,
		MetricsEnabled: true,
	}

	WriteJSON(w, http.StatusOK, summary)
}

// GetInterfaces returns per-interface time series.
// GET /api/v1/network-gateways/{name}/metrics/interfaces?namespace=...&range=1h&step=1m
func (h *NetworkGatewayMetricsHandler) GetInterfaces(w http.ResponseWriter, r *http.Request) {
	gateway, ns, ok := h.params(w, r)
	if !ok {
		return
	}

	startStr, endStr, step, err := queryWindow(r)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_RANGE")
		return
	}

	ctx := r.Context()
	podSelector := gatewaySelector(gateway, ns)

	rxResult, _ := h.thanos.QueryRange(ctx,
		fmt.Sprintf(`rate(gateway_interface_rx_bytes_total%s[1m])`, podSelector),
		startStr, endStr, step)
	txResult, _ := h.thanos.QueryRange(ctx,
		fmt.Sprintf(`rate(gateway_interface_tx_bytes_total%s[1m])`, podSelector),
		startStr, endStr, step)
	rxPpsResult, _ := h.thanos.QueryRange(ctx,
		fmt.Sprintf(`rate(gateway_interface_rx_packets_total%s[1m])`, podSelector),
		startStr, endStr, step)
	txPpsResult, _ := h.thanos.QueryRange(ctx,
		fmt.Sprintf(`rate(gateway_interface_tx_packets_total%s[1m])`, podSelector),
		startStr, endStr, step)

	series := buildInterfaceTimeSeries(rxResult, txResult, rxPpsResult, txPpsResult)

	WriteJSON(w, http.StatusOK, series)
}

// GetConntrack returns conntrack time series.
// GET /api/v1/network-gateways/{name}/metrics/conntrack?namespace=...&range=1h&step=1m
func (h *NetworkGatewayMetricsHandler) GetConntrack(w http.ResponseWriter, r *http.Request) {
	gateway, ns, ok := h.params(w, r)
	if !ok {
		return
	}

	startStr, endStr, step, err := queryWindow(r)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_RANGE")
		return
	}

	ctx := r.Context()
	podSelector := gatewaySelector(gateway, ns)

	entriesResult, _ := h.thanos.QueryRange(ctx,
		fmt.Sprintf(`gateway_conntrack_entries%s`, podSelector),
		startStr, endStr, step)
	maxResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`gateway_conntrack_max%s`, podSelector))

	maxVal := extractFirstValue(maxResult)
	entries := extractTimeSeries(entriesResult)
	pct := 0.0
	if maxVal > 0 && len(entries) > 0 {
		lastVal := entries[len(entries)-1].V
		pct = (lastVal / maxVal) * 100
	}

	WriteJSON(w, http.StatusOK, ConntrackTimeSeries{
		Entries:    entries,
		Max:        maxVal,
		Percentage: pct,
	})
}

// GetDHCP returns per-interface DHCP pool utilization.
// GET /api/v1/network-gateways/{name}/metrics/dhcp?namespace=...
func (h *NetworkGatewayMetricsHandler) GetDHCP(w http.ResponseWriter, r *http.Request) {
	gateway, ns, ok := h.params(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	podSelector := gatewaySelector(gateway, ns)

	leasesResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`gateway_dhcp_active_leases%s`, podSelector))
	poolResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`gateway_dhcp_pool_size%s`, podSelector))

	pools := buildDHCPPools(leasesResult, poolResult)

	WriteJSON(w, http.StatusOK, pools)
}

// GetNFT returns nftables rule counters.
// GET /api/v1/network-gateways/{name}/metrics/nft?namespace=...
func (h *NetworkGatewayMetricsHandler) GetNFT(w http.ResponseWriter, r *http.Request) {
	gateway, ns, ok := h.params(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	podSelector := gatewaySelector(gateway, ns)

	packetsResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`gateway_nft_rule_packets_total%s`, podSelector))
	bytesResult, _ := h.thanos.QueryInstant(ctx,
		fmt.Sprintf(`gateway_nft_rule_bytes_total%s`, podSelector))

	rules := buildNFTRules(packetsResult, bytesResult)

	WriteJSON(w, http.StatusOK, rules)
}

// --- Helpers ---

// params reads the gateway and namespace of a request and refuses it unless the
// caller may read gateways in that namespace.
func (h *NetworkGatewayMetricsHandler) params(w http.ResponseWriter, r *http.Request) (name, ns string, ok bool) {
	name, ns, ok = gatewayParams(w, r)
	if !ok || refuseMetrics(w, r, h.access, ns) {
		return "", "", false
	}
	return name, ns, true
}

// gatewayParams returns the gateway name and namespace for a metrics request.
// Both must be DNS-1123 labels: they go into PromQL selectors, so anything
// else is refused with 400.
func gatewayParams(w http.ResponseWriter, r *http.Request) (name, ns string, ok bool) {
	name, ns = extractGatewayNameNSFromMetrics(r)
	if name == "" || ns == "" {
		WriteError(w, http.StatusBadRequest, "gateway name and namespace required", "MISSING_PARAMS")
		return "", "", false
	}
	if !validName(name) || !validName(ns) {
		WriteError(w, http.StatusBadRequest, "invalid gateway name or namespace", "INVALID_PARAMS")
		return "", "", false
	}
	return name, ns, true
}

// routerPodMatcher matches the router pod of a gateway or router by its
// exact name, vng-<name>, as the operator names it.
func routerPodMatcher(name string) string {
	return fmt.Sprintf(`pod=%q`, routerPodName(name))
}

// gatewaySelector selects a gateway's router pod metrics, pinned to the
// gateway's namespace so a same-named gateway elsewhere cannot match.
func gatewaySelector(gateway, ns string) string {
	return fmt.Sprintf(`{namespace=%q,%s}`, ns, routerPodMatcher(gateway))
}

// extractGatewayNameNSFromMetrics extracts the gateway name from the URL path.
// URL pattern: /api/v1/network-gateways/{name}/metrics/{endpoint}
func extractGatewayNameNSFromMetrics(r *http.Request) (string, string) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/network-gateways/")
	parts := strings.SplitN(path, "/", 3) // name, "metrics", endpoint
	name := ""
	if len(parts) >= 1 {
		name = parts[0]
	}
	ns := r.URL.Query().Get("namespace")
	return name, ns
}

func extractFirstValue(result *thanos.QueryResult) float64 {
	if result == nil || len(result.Data.Result) == 0 {
		return 0
	}
	ds := result.Data.Result[0]
	if len(ds.Value) >= 2 {
		return parseValueString(ds.Value[1])
	}
	return 0
}

func parseValueString(v interface{}) float64 {
	switch val := v.(type) {
	case string:
		f, _ := strconv.ParseFloat(val, 64)
		return f
	case float64:
		return val
	default:
		return 0
	}
}

func extractTimeSeries(result *thanos.QueryResult) []DataPoint {
	if result == nil || len(result.Data.Result) == 0 {
		return nil
	}
	var points []DataPoint
	for _, vals := range result.Data.Result[0].Values {
		if len(vals) >= 2 {
			t := int64(0)
			if ts, ok := vals[0].(float64); ok {
				t = int64(ts)
			}
			v := parseValueString(vals[1])
			points = append(points, DataPoint{T: t, V: v})
		}
	}
	return points
}

func buildInterfaceSummaries(rxResult, txResult *thanos.QueryResult) []InterfaceSummary {
	rxMap := make(map[string]float64)
	txMap := make(map[string]float64)

	if rxResult != nil {
		for _, ds := range rxResult.Data.Result {
			iface := ds.Metric["interface"]
			rxMap[iface] = parseValueString(ds.Value[1])
		}
	}
	if txResult != nil {
		for _, ds := range txResult.Data.Result {
			iface := ds.Metric["interface"]
			txMap[iface] = parseValueString(ds.Value[1])
		}
	}

	// Merge
	allIfaces := make(map[string]bool)
	for k := range rxMap {
		allIfaces[k] = true
	}
	for k := range txMap {
		allIfaces[k] = true
	}

	var summaries []InterfaceSummary
	for iface := range allIfaces {
		summaries = append(summaries, InterfaceSummary{
			Name:  iface,
			RxBps: rxMap[iface],
			TxBps: txMap[iface],
		})
	}
	return summaries
}

func buildInterfaceTimeSeries(rxResult, txResult, rxPpsResult, txPpsResult *thanos.QueryResult) []InterfaceTimeSeries {
	seriesMap := make(map[string]*InterfaceTimeSeries)

	extractSeries := func(result *thanos.QueryResult, field string) {
		if result == nil {
			return
		}
		for _, ds := range result.Data.Result {
			iface := ds.Metric["interface"]
			ts, ok := seriesMap[iface]
			if !ok {
				ts = &InterfaceTimeSeries{Interface: iface}
				seriesMap[iface] = ts
			}
			var points []DataPoint
			for _, vals := range ds.Values {
				if len(vals) >= 2 {
					t := int64(0)
					if tsVal, ok := vals[0].(float64); ok {
						t = int64(tsVal)
					}
					points = append(points, DataPoint{T: t, V: parseValueString(vals[1])})
				}
			}
			switch field {
			case "rxBps":
				ts.RxBps = points
			case "txBps":
				ts.TxBps = points
			case "rxPps":
				ts.RxPps = points
			case "txPps":
				ts.TxPps = points
			}
		}
	}

	extractSeries(rxResult, "rxBps")
	extractSeries(txResult, "txBps")
	extractSeries(rxPpsResult, "rxPps")
	extractSeries(txPpsResult, "txPps")

	var result []InterfaceTimeSeries
	for _, ts := range seriesMap {
		result = append(result, *ts)
	}
	return result
}

func extractProcessStatus(result *thanos.QueryResult) map[string]bool {
	processes := make(map[string]bool)
	if result == nil {
		return processes
	}
	for _, ds := range result.Data.Result {
		name := ds.Metric["process"]
		val := parseValueString(ds.Value[1])
		processes[name] = val == 1
	}
	return processes
}

func buildDHCPPools(leasesResult, poolResult *thanos.QueryResult) []DHCPPoolMetrics {
	leaseMap := make(map[string]float64)
	poolMap := make(map[string]float64)

	if leasesResult != nil {
		for _, ds := range leasesResult.Data.Result {
			iface := ds.Metric["interface"]
			leaseMap[iface] = parseValueString(ds.Value[1])
		}
	}
	if poolResult != nil {
		for _, ds := range poolResult.Data.Result {
			iface := ds.Metric["interface"]
			poolMap[iface] = parseValueString(ds.Value[1])
		}
	}

	allIfaces := make(map[string]bool)
	for k := range leaseMap {
		allIfaces[k] = true
	}
	for k := range poolMap {
		allIfaces[k] = true
	}

	var pools []DHCPPoolMetrics
	for iface := range allIfaces {
		leases := leaseMap[iface]
		size := poolMap[iface]
		util := 0.0
		if size > 0 {
			util = (leases / size) * 100
		}
		pools = append(pools, DHCPPoolMetrics{
			Interface:    iface,
			ActiveLeases: leases,
			PoolSize:     size,
			Utilization:  util,
		})
	}
	return pools
}

func buildNFTRules(packetsResult, bytesResult *thanos.QueryResult) []NFTRuleMetrics {
	type ruleKey struct {
		table, chain, comment string
	}
	pktMap := make(map[ruleKey]float64)
	byteMap := make(map[ruleKey]float64)

	if packetsResult != nil {
		for _, ds := range packetsResult.Data.Result {
			key := ruleKey{
				table:   ds.Metric["table"],
				chain:   ds.Metric["chain"],
				comment: ds.Metric["comment"],
			}
			pktMap[key] = parseValueString(ds.Value[1])
		}
	}
	if bytesResult != nil {
		for _, ds := range bytesResult.Data.Result {
			key := ruleKey{
				table:   ds.Metric["table"],
				chain:   ds.Metric["chain"],
				comment: ds.Metric["comment"],
			}
			byteMap[key] = parseValueString(ds.Value[1])
		}
	}

	allKeys := make(map[ruleKey]bool)
	for k := range pktMap {
		allKeys[k] = true
	}
	for k := range byteMap {
		allKeys[k] = true
	}

	var rules []NFTRuleMetrics
	for key := range allKeys {
		rules = append(rules, NFTRuleMetrics{
			Table:   key.table,
			Chain:   key.chain,
			Comment: key.comment,
			Packets: pktMap[key],
			Bytes:   byteMap[key],
		})
	}
	return rules
}

// Conntrack fill that raises a warning and a critical state.
const (
	conntrackWarnPct     = 80.0
	conntrackCriticalPct = 95.0
)

// gatewayHealth is the state of a gateway's router from its own metrics: ok,
// warning or critical, with a plain reason for each thing found. A full
// connection table drops new connections; interface errors and drops point to a
// bad link. The worst reason sets the state.
func gatewayHealth(conntrackPct float64, ifaces []InterfaceSummary) (string, []string) {
	status := "ok"
	reasons := []string{}
	switch {
	case conntrackPct >= conntrackCriticalPct:
		status = "critical"
		reasons = append(reasons, fmt.Sprintf("connection table %.0f%% full: new connections are dropped", conntrackPct))
	case conntrackPct >= conntrackWarnPct:
		status = "warning"
		reasons = append(reasons, fmt.Sprintf("connection table %.0f%% full", conntrackPct))
	}
	for _, i := range ifaces {
		if i.RxErrs > 0 || i.TxErrs > 0 {
			if status == "ok" {
				status = "warning"
			}
			reasons = append(reasons, fmt.Sprintf("errors or drops on %s", i.Name))
		}
	}
	return status, reasons
}

// applyInterfaceErrors copies per-interface error rates into the summaries.
func applyInterfaceErrors(ifaces []InterfaceSummary, rx, tx *thanos.QueryResult) {
	rates := func(res *thanos.QueryResult) map[string]float64 {
		m := map[string]float64{}
		if res != nil {
			for _, ds := range res.Data.Result {
				m[ds.Metric["interface"]] = parseValueString(ds.Value[1])
			}
		}
		return m
	}
	rxm, txm := rates(rx), rates(tx)
	for i := range ifaces {
		ifaces[i].RxErrs = rxm[ifaces[i].Name]
		ifaces[i].TxErrs = txm[ifaces[i].Name]
	}
}
