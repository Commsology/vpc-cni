package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// vpcNetworkGatewayGVR is the GVR for VPCNetworkGateway CRs.
// NOTE: par.go also declares this var in the same package; keeping it here
// as a package-level alias so both files can reference the same value
// without a compile-time conflict.  The actual declaration lives in par.go.

// NetworkGatewayHandler performs CRUD on VPCNetworkGateway CRs via the
// dynamic client and exposes a leases endpoint that reads dnsmasq state from
// the gateway pod.
type NetworkGatewayHandler struct {
	dynClient dynamic.Interface
	k8sClient kubernetes.Interface
	// fetchStatus reads the status the router serves on its pod address.
	fetchStatus func(ctx context.Context, podIP string) ([]byte, error)
}

// NewNetworkGatewayHandler creates a new handler.
func NewNetworkGatewayHandler(
	dynClient dynamic.Interface,
	k8sClient kubernetes.Interface,
) *NetworkGatewayHandler {
	return &NetworkGatewayHandler{
		dynClient:   dynClient,
		k8sClient:   k8sClient,
		fetchStatus: dialRouterStatus,
	}
}

// HandleListNetworkGateways handles GET /api/v1/network-gateways
// Optional query param: namespace
func (h *NetworkGatewayHandler) HandleListNetworkGateways(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	ns := r.URL.Query().Get("namespace")

	ctx := r.Context()
	slog.DebugContext(ctx, "listing VPCNetworkGateways", "namespace", ns)

	var list *unstructured.UnstructuredList
	var err error
	if ns != "" {
		list, err = DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
	} else {
		list, err = DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace("").List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list network gateways", "LIST_FAILED")
		return
	}

	WriteJSON(w, http.StatusOK, list.Items)
}

// HandleGetNetworkGateway handles GET /api/v1/network-gateways/{name}
// Required query params: namespace
func (h *NetworkGatewayHandler) HandleGetNetworkGateway(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	name, ns := extractGatewayNameNS(r)
	if name == "" || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}

	ctx := r.Context()
	slog.DebugContext(ctx, "getting VPCNetworkGateway", "name", name, "namespace", ns)

	obj, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to get VPCNetworkGateway", "name", name, "error", err)
		WriteError(w, http.StatusNotFound, "network gateway not found", "NOT_FOUND")
		return
	}

	WriteJSON(w, http.StatusOK, obj)
}

// HandleCreateNetworkGateway handles POST /api/v1/network-gateways
// Body must be a valid VPCNetworkGateway JSON.
func (h *NetworkGatewayHandler) HandleCreateNetworkGateway(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	var body map[string]interface{}
	if err := ReadJSON(r, &body); err != nil {
		writeBadBody(w, err)
		return
	}

	if msg := checkGatewayBody(body); msg != "" {
		WriteError(w, http.StatusBadRequest, msg, "INVALID_REQUEST")
		return
	}
	obj := &unstructured.Unstructured{Object: body}

	// Ensure the right GVK is set
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vpcNetworkGatewayGVR.Group,
		Version: vpcNetworkGatewayGVR.Version,
		Kind:    "VPCNetworkGateway",
	})

	ns := obj.GetNamespace()
	if ns == "" {
		ns = r.URL.Query().Get("namespace")
	}
	if ns == "" {
		WriteError(w, http.StatusBadRequest, "namespace is required", "MISSING_PARAMS")
		return
	}
	obj.SetNamespace(ns)

	ctx := r.Context()
	slog.DebugContext(ctx, "creating VPCNetworkGateway", "name", obj.GetName(), "namespace", ns)

	created, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to create VPCNetworkGateway", "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to create network gateway: %s", k8sErrorMessage(err)), code)
		return
	}

	WriteJSON(w, http.StatusCreated, created)
}

// checkGatewayBody returns what is wrong with a gateway create body, or "". A
// gateway has an object header, metadata and a spec; status is the operator's
// report and cannot be sent.
func checkGatewayBody(body map[string]interface{}) string {
	for k := range body {
		switch k {
		case "apiVersion", "kind", "metadata", "spec":
		case "status":
			return "status is the operator's report and cannot be sent"
		default:
			return fmt.Sprintf("unknown field %q", k)
		}
	}
	return ""
}

// HandleDeleteNetworkGateway handles DELETE /api/v1/network-gateways/{name}
// Required query params: namespace
func (h *NetworkGatewayHandler) HandleDeleteNetworkGateway(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	name, ns := extractGatewayNameNS(r)
	if name == "" || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}

	ctx := r.Context()
	slog.DebugContext(ctx, "deleting VPCNetworkGateway", "name", name, "namespace", ns)

	err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to delete VPCNetworkGateway", "name", name, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to delete network gateway %q: %s", name, k8sErrorMessage(err)), code)
		return
	}

	WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// HandleGetNetworkGatewayLeases handles GET /api/v1/network-gateways/{name}/leases
// Required query params: namespace
// Reads the DHCP leases from the status the gateway's own router pod serves.
func (h *NetworkGatewayHandler) HandleGetNetworkGatewayLeases(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	name, ns := extractGatewayNameNS(r)
	if name == "" || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}

	ctx := r.Context()
	slog.DebugContext(ctx, "fetching dnsmasq leases", "gateway", name, "namespace", ns)

	gw, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to get VPCNetworkGateway", "name", name, "error", err)
		WriteError(w, http.StatusNotFound, "network gateway not found", "NOT_FOUND")
		return
	}

	leases, err := h.readLeasesFromPod(ctx, gw)
	if errors.Is(err, errPodNotFound) {
		WriteError(w, http.StatusNotFound, "gateway pod not found", "POD_NOT_FOUND")
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "failed to read leases from pod", "gateway", name, "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to read leases", "LEASES_READ_FAILED")
		return
	}

	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"gateway": name,
		"leases":  parseLeaseLines(leases),
		"raw":     leases,
	})
}

var errPodNotFound = errors.New("gateway pod not found")

// routerPodName is the name the operator gives a gateway's router pod:
// "vng-<gateway-name>" cut to 63 characters.
func routerPodName(gatewayName string) string {
	name := "vng-" + gatewayName
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

// leaseNets lists the router segments (net1, net2, ...) that hold DHCP leases
// for a gateway, one per network with DHCP on. Multus names the pod's
// interfaces net1, net2, ... in order; the uplink, when there is one, takes
// net1, so workload networks start at net2.
func leaseNets(gw *unstructured.Unstructured) []string {
	ifBase := 1
	if _, found, _ := unstructured.NestedMap(gw.Object, "spec", "uplink"); found {
		ifBase = 2
	}
	globalDHCP, _, _ := unstructured.NestedBool(gw.Object, "spec", "dhcp", "enabled")
	networks, _, _ := unstructured.NestedSlice(gw.Object, "spec", "networks")

	var nets []string
	for i, n := range networks {
		network, ok := n.(map[string]interface{})
		if !ok {
			continue
		}
		enabled := globalDHCP
		if perNet, found, _ := unstructured.NestedBool(network, "dhcp", "enabled"); found {
			enabled = perNet
		}
		if enabled {
			nets = append(nets, fmt.Sprintf("net%d", i+ifBase))
		}
	}
	return nets
}

// routerStatusPort is where the router serves its read-only status.
const routerStatusPort = 9102

// maxRouterStatusBytes caps what is read from one router status.
const maxRouterStatusBytes = 1 << 20

// dialRouterStatus reads the status the router serves on its pod address. The
// router only reads it out; nothing can be run in the pod this way.
func dialRouterStatus(ctx context.Context, podIP string) ([]byte, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(podIP, strconv.Itoa(routerStatusPort)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	return io.ReadAll(io.LimitReader(conn, maxRouterStatusBytes))
}

// readLeasesFromPod reads the lease lines from the gateway's router pod. The
// pod is found by its name and must be controlled by this gateway and be
// running with an address; a pod that merely carries a matching label is never
// used. The pod address comes from the live pod, not from a stored status.
func (h *NetworkGatewayHandler) readLeasesFromPod(ctx context.Context, gw *unstructured.Unstructured) (string, error) {
	if h.k8sClient == nil {
		return "", fmt.Errorf("kubernetes client not configured")
	}

	nets := leaseNets(gw)
	if len(nets) == 0 {
		return "", nil
	}

	pod, err := h.k8sClient.CoreV1().Pods(gw.GetNamespace()).Get(ctx, routerPodName(gw.GetName()), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", errPodNotFound
	}
	if err != nil {
		return "", fmt.Errorf("failed to get pod: %w", err)
	}
	if !ownedByGateway(pod, gw) || pod.Status.Phase != corev1.PodRunning || pod.Status.PodIP == "" {
		return "", errPodNotFound
	}

	raw, err := h.fetchStatus(ctx, pod.Status.PodIP)
	if err != nil {
		return "", fmt.Errorf("failed to read router status: %w", err)
	}
	var doc struct {
		Segments map[string]struct {
			Lines []string `json:"lines"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("router status is not valid: %w", err)
	}
	var out strings.Builder
	for _, n := range nets {
		for _, line := range doc.Segments[n].Lines {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String(), nil
}

// ownedByGateway reports whether the pod has an owner reference to the gateway.
func ownedByGateway(pod *corev1.Pod, gw *unstructured.Unstructured) bool {
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "VPCNetworkGateway" && ref.UID == gw.GetUID() {
			return true
		}
	}
	return false
}

// DHCPLease represents a single dnsmasq lease entry.
type DHCPLease struct {
	Expiry   string `json:"expiry"`
	MAC      string `json:"mac"`
	IP       string `json:"ip"`
	Host     string `json:"host"`
	ClientID string `json:"clientId"`
}

// parseLeaseLines parses the dnsmasq lease file format:
// <expiry-timestamp> <mac> <ip> <hostname> <client-id>
func parseLeaseLines(raw string) []DHCPLease {
	var leases []DHCPLease
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		lease := DHCPLease{
			Expiry: fields[0],
			MAC:    fields[1],
			IP:     fields[2],
			Host:   fields[3],
		}
		if len(fields) >= 5 {
			lease.ClientID = fields[4]
		}
		leases = append(leases, lease)
	}
	return leases
}

// HandleAddNetworkToGateway handles POST /api/v1/network-gateways/{name}/networks
// Appends a network entry to an existing VPCNetworkGateway's spec.networks[].
// Required query params: namespace
// Body: { "name": "...", "kind": "...", "namespace": "...", "address": "..." }
func (h *NetworkGatewayHandler) HandleAddNetworkToGateway(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	name, ns := extractGatewayNameNS(r)
	if name == "" || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}

	var body struct {
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Namespace string `json:"namespace,omitempty"`
		Address   string `json:"address"`
	}
	if err := ReadJSON(r, &body); err != nil {
		writeBadBody(w, err)
		return
	}
	if body.Name == "" || body.Address == "" {
		WriteError(w, http.StatusBadRequest, "name and address are required", "MISSING_PARAMS")
		return
	}
	if body.Kind == "" {
		body.Kind = "ClusterUserDefinedNetwork"
	}

	ctx := r.Context()
	slog.DebugContext(ctx, "adding network to VPCNetworkGateway", "gateway", name, "network", body.Name)

	// Get existing gateway
	obj, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to get VPCNetworkGateway", "name", name, "error", err)
		WriteError(w, http.StatusNotFound, "network gateway not found", "NOT_FOUND")
		return
	}

	// Build the new network entry
	newNetwork := map[string]interface{}{
		"networkRef": map[string]interface{}{
			"name": body.Name,
			"kind": body.Kind,
		},
		"address": body.Address,
	}
	if body.Namespace != "" {
		ref := newNetwork["networkRef"].(map[string]interface{})
		ref["namespace"] = body.Namespace
	}

	// Append to spec.networks[]
	networks, _, _ := unstructured.NestedSlice(obj.Object, "spec", "networks")
	networks = append(networks, newNetwork)
	if err := unstructured.SetNestedSlice(obj.Object, networks, "spec", "networks"); err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to update networks", "UPDATE_FAILED")
		return
	}

	// Update with optimistic locking (resourceVersion)
	updated, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Update(ctx, obj, metav1.UpdateOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to update VPCNetworkGateway", "name", name, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to update network gateway %q: %s", name, k8sErrorMessage(err)), code)
		return
	}

	WriteJSON(w, http.StatusOK, updated)
}

// extractGatewayNameNS extracts the gateway name from the URL path and
// namespace from the query parameter.
// Path patterns:
//
//	/api/v1/network-gateways/{name}
//	/api/v1/network-gateways/{name}/leases
//	/api/v1/network-gateways/{name}/metrics/{endpoint}
//	/api/v1/network-gateways/{name}/networks
func extractGatewayNameNS(r *http.Request) (string, string) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/v1/network-gateways/")
	parts := strings.SplitN(trimmed, "/", 2)
	name := ""
	if len(parts) >= 1 {
		name = parts[0]
	}
	ns := r.URL.Query().Get("namespace")
	return name, ns
}

// switchoverAnnotation asks the operator for a planned switch of a high
// availability gateway to its standby (the operator clears it once taken).
const switchoverAnnotation = "vpc.rovs.ibm.com/switchover"

// HandleSwitchoverNetworkGateway handles POST /api/v1/network-gateways/{name}/switchover
// Required query params: namespace. It asks for a planned switch of the active
// member; the operator does the work and clears the request. 409 when the
// gateway has no high availability or its standby is not ready.
func (h *NetworkGatewayHandler) HandleSwitchoverNetworkGateway(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	name, ns := extractGatewayNameNS(r)
	if name == "" || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}
	ctx := r.Context()
	obj, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		WriteError(w, http.StatusNotFound, "network gateway not found", "NOT_FOUND")
		return
	}
	if _, found, _ := unstructured.NestedMap(obj.Object, "spec", "highAvailability"); !found {
		WriteError(w, http.StatusConflict, "this gateway does not use high availability", "NO_HIGH_AVAILABILITY")
		return
	}
	if ready, _, _ := unstructured.NestedBool(obj.Object, "status", "highAvailability", "standbyReady"); !ready {
		WriteError(w, http.StatusConflict, "the standby is not ready", "NO_STANDBY")
		return
	}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, switchoverAnnotation, strconv.FormatInt(time.Now().UnixMilli(), 10))
	if _, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		writeK8sFailure(w, r, err, "failed to request the switchover", "SWITCHOVER_FAILED")
		return
	}
	WriteJSON(w, http.StatusAccepted, map[string]bool{"requested": true})
}

// maxOneToOneMappings keeps a request to a size one gateway could serve: a /28
// public address range holds 16 addresses.
const maxOneToOneMappings = 16

type oneToOneMapping struct {
	ExternalAddress string `json:"externalAddress"`
	InternalAddress string `json:"internalAddress"`
}

// HandleSetOneToOne handles PUT /api/v1/network-gateways/{name}/one-to-one
// Required query params: namespace. Body: {"mappings":[{"externalAddress","internalAddress"}]}.
// It replaces spec.nat.oneToOne and leaves the other NAT rules alone; an empty
// list removes the mappings. It checks only what the request itself shows (valid
// addresses, no address twice, a public address range on the gateway); the
// operator checks the rest against the range and the networks and says so in the
// gateway's status. Adding or removing a mapping rebuilds the gateway pods.
func (h *NetworkGatewayHandler) HandleSetOneToOne(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	name, ns := extractGatewayNameNS(r)
	if name == "" || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}
	var body struct {
		Mappings *[]oneToOneMapping `json:"mappings"`
	}
	if err := ReadJSON(r, &body); err != nil || body.Mappings == nil {
		WriteError(w, http.StatusBadRequest, "the body must be {\"mappings\": [...]}", "INVALID_REQUEST")
		return
	}
	if msg := checkOneToOneMappings(*body.Mappings); msg != "" {
		WriteError(w, http.StatusBadRequest, msg, "INVALID_MAPPING")
		return
	}
	ctx := r.Context()
	obj, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		WriteError(w, http.StatusNotFound, "network gateway not found", "NOT_FOUND")
		return
	}
	enabled, _, _ := unstructured.NestedBool(obj.Object, "spec", "uplink", "publicAddressRange", "enabled")
	adopted, _, _ := unstructured.NestedString(obj.Object, "spec", "uplink", "publicAddressRange", "id")
	if len(*body.Mappings) > 0 && !enabled && adopted == "" {
		WriteError(w, http.StatusConflict, "this gateway has no public address range; turn on spec.uplink.publicAddressRange first", "NO_PUBLIC_ADDRESS_RANGE")
		return
	}
	var value interface{} // null removes the key in a merge patch
	if len(*body.Mappings) > 0 {
		list := make([]interface{}, 0, len(*body.Mappings))
		for _, m := range *body.Mappings {
			list = append(list, map[string]interface{}{"externalAddress": m.ExternalAddress, "internalAddress": m.InternalAddress})
		}
		value = list
	}
	patch, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"nat": map[string]interface{}{"oneToOne": value}}})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to build the update", "UPDATE_FAILED")
		return
	}
	updated, err := DynFor(ctx, h.dynClient).Resource(vpcNetworkGatewayGVR).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to set the one-to-one mappings", "gateway", name, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to update network gateway %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

// checkOneToOneMappings returns what is wrong with a list of mappings, or "".
func checkOneToOneMappings(list []oneToOneMapping) string {
	if len(list) > maxOneToOneMappings {
		return fmt.Sprintf("at most %d mappings", maxOneToOneMappings)
	}
	seen := map[netip.Addr]bool{}
	for i, m := range list {
		for _, v := range []string{m.ExternalAddress, m.InternalAddress} {
			a, err := netip.ParseAddr(v)
			if err != nil || !a.Is4() {
				return fmt.Sprintf("mapping %d: %q is not an IPv4 address", i+1, v)
			}
			if seen[a] {
				return fmt.Sprintf("mapping %d: address %s is used more than once", i+1, a)
			}
			seen[a] = true
		}
	}
	return ""
}
