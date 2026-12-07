package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/thanos"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// SubnetMetricsResponse holds combined metrics for a subnet. The router pod
// exports only the bytes it receives on each interface, so only ThroughputRx is
// filled; the other fields stay empty until the router exports them.
type SubnetMetricsResponse struct {
	ThroughputRx []DataPoint `json:"throughputRx"`
	ThroughputTx []DataPoint `json:"throughputTx"`
	DHCPPoolSize int         `json:"dhcpPoolSize"`
	DHCPActive   int         `json:"dhcpActiveLeases"`
	DHCPUtilPct  float64     `json:"dhcpUtilizationPct"`
}

// SubnetMetricsHandler serves per-subnet metrics from Thanos/Prometheus
// by cross-referencing VPCNetworkGateway networks with the queried subnet.
type SubnetMetricsHandler struct {
	thanos    *thanos.Client
	access    MetricsAccess
	dynClient dynamic.Interface
}

// NewSubnetMetricsHandler creates a handler. Returns nil if thanos is nil.
func NewSubnetMetricsHandler(thanosClient *thanos.Client, dynClient dynamic.Interface, access MetricsAccess) *SubnetMetricsHandler {
	if thanosClient == nil {
		return nil
	}
	return &SubnetMetricsHandler{
		thanos:    thanosClient,
		access:    access,
		dynClient: dynClient,
	}
}

// GetSubnetMetrics handles GET /api/v1/subnets/{name}/metrics
// Query params: namespace, range (default 1h), step (default 1m)
func (h *SubnetMetricsHandler) GetSubnetMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	// Extract subnet name from path: /api/v1/subnets/{name}/metrics
	subnetName := extractSubnetNameFromMetricsPath(r.URL.Path)
	if subnetName == "" {
		WriteError(w, http.StatusBadRequest, "subnet name required", "MISSING_PARAMS")
		return
	}

	namespace := r.URL.Query().Get("namespace")
	if !validName(subnetName) || (namespace != "" && !validName(namespace)) {
		WriteError(w, http.StatusBadRequest, "invalid subnet name or namespace", "INVALID_PARAMS")
		return
	}
	startStr, endStr, step, err := queryWindow(r)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_RANGE")
		return
	}

	// An empty namespace searches every namespace, which needs the right in all.
	if refuseMetrics(w, r, h.access, namespace) {
		return
	}

	ctx := r.Context()
	slog.DebugContext(ctx, "fetching subnet metrics", "subnet", subnetName, "namespace", namespace)

	// Cross-reference subnet → gateway network → interface name
	routerName, routerNS, ifaceName := h.resolveSubnetToInterface(ctx, subnetName, namespace)

	resp := SubnetMetricsResponse{}

	if routerName == "" || ifaceName == "" {
		slog.DebugContext(ctx, "no gateway/interface found for subnet, returning empty metrics", "subnet", subnetName)
		WriteJSON(w, http.StatusOK, resp)
		return
	}

	podSelector := fmt.Sprintf(`namespace=%q,%s`, routerNS, routerPodMatcher(routerName))

	// Throughput RX: the router pod's metrics sidecar exports the bytes received
	// per interface (device), and nothing for transmit or DHCP.
	rxResult, _ := h.thanos.QueryRange(ctx,
		fmt.Sprintf(`rate(node_network_receive_bytes_total{%s,device="%s"}[1m])`, podSelector, ifaceName),
		startStr, endStr, step)
	resp.ThroughputRx = extractTimeSeries(rxResult)

	WriteJSON(w, http.StatusOK, resp)
}

// resolveSubnetToInterface finds the gateway that carries the given network and
// the interface its router pod gives it, by scanning VPCNetworkGateway
// spec.networks[]. Multus names the pod's interfaces net1, net2, ... in
// attachment order; the uplink, when the gateway has one, is net1, so the
// workload networks start at net2 (see the pod's address script in the
// operator).
func (h *SubnetMetricsHandler) resolveSubnetToInterface(ctx context.Context, subnetName, namespace string) (string, string, string) {
	if h.dynClient == nil {
		return "", "", ""
	}

	gateways, err := h.dynClient.Resource(vpcNetworkGatewayGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		slog.DebugContext(ctx, "failed to list VPCNetworkGateways", "error", err)
		return "", "", ""
	}

	for _, gw := range gateways.Items {
		networks, found, _ := unstructured.NestedSlice(gw.Object, "spec", "networks")
		if !found {
			continue
		}
		ifBase := 1
		if _, hasUplink, _ := unstructured.NestedMap(gw.Object, "spec", "uplink"); hasUplink {
			ifBase = 2
		}
		for i, n := range networks {
			netMap, ok := n.(map[string]interface{})
			if !ok {
				continue
			}
			if netName, _ := netMap["name"].(string); netName == subnetName {
				ifaceName := fmt.Sprintf("net%d", i+ifBase)
				slog.DebugContext(ctx, "resolved subnet to interface",
					"subnet", subnetName, "gateway", gw.GetName(), "interface", ifaceName)
				return gw.GetName(), gw.GetNamespace(), ifaceName
			}
		}
	}

	return "", "", ""
}

// extractSubnetNameFromMetricsPath extracts the subnet name from path
// /api/v1/subnets/{name}/metrics -> {name}
func extractSubnetNameFromMetricsPath(path string) string {
	trimmed := strings.TrimPrefix(path, "/api/v1/subnets/")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) >= 1 && parts[0] != "" {
		return parts[0]
	}
	return ""
}
