package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

var cudnGVR = schema.GroupVersionResource{
	Group:    "k8s.ovn.org",
	Version:  "v1",
	Resource: "clusteruserdefinednetworks",
}

var udnGVR = schema.GroupVersionResource{
	Group:    "k8s.ovn.org",
	Version:  "v1",
	Resource: "userdefinednetworks",
}

// NetworkHandler handles CUDN and UDN API operations
type NetworkHandler struct {
	k8sClient         kubernetes.Interface
	dynamicClient     dynamic.Interface
	vpcClient         vpc.ExtendedClient
	clusterInfo       ClusterInfo
	readinessResolver *NetworkReadinessResolver
}

// NewNetworkHandler creates a new network handler
func NewNetworkHandler(k8sClient kubernetes.Interface, dynamicClient dynamic.Interface, vpcClient vpc.ExtendedClient, clusterInfo ClusterInfo) *NetworkHandler {
	var resolver *NetworkReadinessResolver
	if dynamicClient != nil {
		resolver = NewNetworkReadinessResolver(dynamicClient)
	}
	return &NetworkHandler{
		k8sClient:         k8sClient,
		dynamicClient:     dynamicClient,
		vpcClient:         vpcClient,
		clusterInfo:       clusterInfo,
		readinessResolver: resolver,
	}
}

// ListCUDNs handles GET /api/v1/cudns
func (h *NetworkHandler) ListCUDNs(w http.ResponseWriter, r *http.Request) {
	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	list, err := h.dynamicClient.Resource(cudnGVR).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list CUDNs", "LIST_FAILED")
		return
	}

	networks := make([]model.NetworkDefinition, 0, len(list.Items))
	for _, item := range list.Items {
		networks = append(networks, unstructuredToNetworkDef(&item, "ClusterUserDefinedNetwork"))
	}

	if h.readinessResolver != nil && r.URL.Query().Get("readiness") != "false" {
		readinessMap := h.readinessResolver.Resolve(r.Context(), networks)
		for i := range networks {
			networks[i].Readiness = readinessMap[networks[i].Name]
		}
	}

	WriteJSON(w, http.StatusOK, networks)
}

// GetCUDN handles GET /api/v1/cudns/:name
func (h *NetworkHandler) GetCUDN(w http.ResponseWriter, r *http.Request) {
	name := extractLastPathSegment(r.URL.Path, "/api/v1/cudns/")
	if name == "" {
		WriteError(w, http.StatusBadRequest, "missing CUDN name", "MISSING_NAME")
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	item, err := h.dynamicClient.Resource(cudnGVR).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get CUDN", "name", name, "error", err)
		WriteError(w, http.StatusNotFound, "CUDN not found", "NOT_FOUND")
		return
	}

	network := unstructuredToNetworkDef(item, "ClusterUserDefinedNetwork")
	if h.readinessResolver != nil && r.URL.Query().Get("readiness") != "false" {
		network.Readiness = h.readinessResolver.ResolveOne(r.Context(), network)
	}
	WriteJSON(w, http.StatusOK, network)
}

// CreateCUDN handles POST /api/v1/cudns
func (h *NetworkHandler) CreateCUDN(w http.ResponseWriter, r *http.Request) {
	var req model.CreateNetworkRequest
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	if err := h.checkCUDNTargets(r.Context(), req); err != nil {
		if errors.Is(err, errClientNotConfigured) {
			WriteError(w, http.StatusServiceUnavailable, err.Error(), "CLIENT_NOT_CONFIGURED")
			return
		}
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_REQUEST")
		return
	}

	if req.Topology == "LocalNet" {
		if err := h.checkVPCRefs(r.Context(), req); err != nil {
			WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_REQUEST")
			return
		}
	}

	obj, err := buildCUDNUnstructured(req, h.clusterInfo.VPCID)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_REQUEST")
		return
	}
	created, err := DynFor(r.Context(), h.dynamicClient).Resource(cudnGVR).Create(r.Context(), obj, metav1.CreateOptions{})
	if err != nil {
		writeK8sFailure(w, r, err, "failed to create CUDN", "CREATE_FAILED")
		return
	}

	network := unstructuredToNetworkDef(created, "ClusterUserDefinedNetwork")
	WriteJSON(w, http.StatusCreated, network)
}

// DeleteCUDN handles DELETE /api/v1/cudns/:name
func (h *NetworkHandler) DeleteCUDN(w http.ResponseWriter, r *http.Request) {
	name := extractLastPathSegment(r.URL.Path, "/api/v1/cudns/")
	if name == "" {
		WriteError(w, http.StatusBadRequest, "missing CUDN name", "MISSING_NAME")
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	if err := DynFor(r.Context(), h.dynamicClient).Resource(cudnGVR).Delete(r.Context(), name, metav1.DeleteOptions{}); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete CUDN", "name", name, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to delete CUDN %q: %s", name, k8sErrorMessage(err)), code)
		return
	}

	WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// ListUDNs handles GET /api/v1/udns
func (h *NetworkHandler) ListUDNs(w http.ResponseWriter, r *http.Request) {
	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	namespace := r.URL.Query().Get("namespace")
	var list *unstructured.UnstructuredList
	var err error
	if namespace != "" {
		list, err = h.dynamicClient.Resource(udnGVR).Namespace(namespace).List(r.Context(), metav1.ListOptions{})
	} else {
		list, err = h.dynamicClient.Resource(udnGVR).List(r.Context(), metav1.ListOptions{})
	}
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list UDNs", "LIST_FAILED")
		return
	}

	networks := make([]model.NetworkDefinition, 0, len(list.Items))
	for _, item := range list.Items {
		networks = append(networks, unstructuredToNetworkDef(&item, "UserDefinedNetwork"))
	}

	if h.readinessResolver != nil && r.URL.Query().Get("readiness") != "false" {
		readinessMap := h.readinessResolver.Resolve(r.Context(), networks)
		for i := range networks {
			networks[i].Readiness = readinessMap[networks[i].Name]
		}
	}

	WriteJSON(w, http.StatusOK, networks)
}

// CreateUDN handles POST /api/v1/udns
func (h *NetworkHandler) CreateUDN(w http.ResponseWriter, r *http.Request) {
	var req model.CreateNetworkRequest
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	obj, err := buildUDNUnstructured(req)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_REQUEST")
		return
	}
	created, err := DynFor(r.Context(), h.dynamicClient).Resource(udnGVR).Namespace(req.Namespace).Create(r.Context(), obj, metav1.CreateOptions{})
	if err != nil {
		writeK8sFailure(w, r, err, "failed to create UDN", "CREATE_FAILED")
		return
	}

	network := unstructuredToNetworkDef(created, "UserDefinedNetwork")
	WriteJSON(w, http.StatusCreated, network)
}

// DeleteUDN handles DELETE /api/v1/udns/:namespace/:name
func (h *NetworkHandler) DeleteUDN(w http.ResponseWriter, r *http.Request) {
	// Path: /api/v1/udns/namespace/name
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/udns/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		WriteError(w, http.StatusBadRequest, "path must be /api/v1/udns/{namespace}/{name}", "INVALID_PATH")
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	if err := DynFor(r.Context(), h.dynamicClient).Resource(udnGVR).Namespace(parts[0]).Delete(r.Context(), parts[1], metav1.DeleteOptions{}); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete UDN", "namespace", parts[0], "name", parts[1], "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to delete UDN %s/%s: %s", parts[0], parts[1], k8sErrorMessage(err)), code)
		return
	}

	WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// GetUDN handles GET /api/v1/udns/:namespace/:name
func (h *NetworkHandler) GetUDN(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/udns/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		WriteError(w, http.StatusBadRequest, "path must be /api/v1/udns/{namespace}/{name}", "INVALID_PATH")
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	item, err := h.dynamicClient.Resource(udnGVR).Namespace(parts[0]).Get(r.Context(), parts[1], metav1.GetOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get UDN", "namespace", parts[0], "name", parts[1], "error", err)
		WriteError(w, http.StatusNotFound, "UDN not found", "NOT_FOUND")
		return
	}

	network := unstructuredToNetworkDef(item, "UserDefinedNetwork")
	if h.readinessResolver != nil && r.URL.Query().Get("readiness") != "false" {
		network.Readiness = h.readinessResolver.ResolveOne(r.Context(), network)
	}
	WriteJSON(w, http.StatusOK, network)
}

// GetNetworkTypes handles GET /api/v1/network-types
func (h *NetworkHandler) GetNetworkTypes(w http.ResponseWriter, _ *http.Request) {
	allCombinations := []model.NetworkCombination{
		// Recommended tier — cluster-wide secondary networks
		{
			ID: "localnet-cudn-secondary", Topology: "LocalNet", Scope: "ClusterUserDefinedNetwork", Role: "Secondary",
			Tier: model.TierRecommended, IPMode: model.IPModeStaticReserved, RequiresVPC: true,
			Label:       "LocalNet Cluster Secondary",
			Description: "Cluster-wide secondary network backed by a VPC subnet. Best for VMs that need VPC-routable IPs.",
			IPModeDesc:  "VPC API reserves a static IP from the subnet when the VNI is created. IP and MAC are injected into the VM via cloud-init.",
		},
		{
			ID: "layer2-cudn-secondary", Topology: "Layer2", Scope: "ClusterUserDefinedNetwork", Role: "Secondary",
			Tier: model.TierRecommended, IPMode: model.IPModeDHCP, RequiresVPC: false,
			Label:       "Layer2 Cluster Secondary",
			Description: "Cluster-wide secondary L2 network with OVN DHCP. Best for isolated VM-to-VM traffic without VPC integration.",
			IPModeDesc:  "OVN's built-in DHCP server assigns IPs from the configured subnet range.",
		},
		// Advanced tier — namespace-scoped secondary networks
		{
			ID: "layer2-udn-secondary", Topology: "Layer2", Scope: "UserDefinedNetwork", Role: "Secondary",
			Tier: model.TierAdvanced, IPMode: model.IPModeDHCP, RequiresVPC: false,
			Label:       "Layer2 Namespace Secondary",
			Description: "Namespace-scoped secondary L2 network with OVN DHCP. Use for namespace-isolated VM-to-VM traffic.",
			IPModeDesc:  "OVN's built-in DHCP server assigns IPs from the configured subnet range.",
		},
		// Expert tier — primary network replacements
		{
			ID: "layer2-cudn-primary", Topology: "Layer2", Scope: "ClusterUserDefinedNetwork", Role: "Primary",
			Tier: model.TierExpert, IPMode: model.IPModeDHCP, RequiresVPC: false,
			Label:       "Layer2 Cluster Primary",
			Description: "Replaces the default pod network cluster-wide with an L2 network. Requires a subnet CIDR for persistent IPAM.",
			IPModeDesc:  "OVN assigns IPs from the configured subnet with persistent IPAM so VM addresses survive restarts.",
		},
	}

	// LocalNet is available in both cluster modes; only the VNI/VLAN attach
	// method differs (RYO: VPC VLAN-attachment resource; ROVS: containers
	// API), which the operator handles per clusterMode. No mode-based gating here.
	combinations := allCombinations
	topologies := []string{"LocalNet", "Layer2"}

	WriteJSON(w, http.StatusOK, model.NetworkTypesResponse{
		Topologies:   topologies,
		Scopes:       []string{"ClusterUserDefinedNetwork", "UserDefinedNetwork"},
		Roles:        []string{"Primary", "Secondary"},
		Combinations: combinations,
	})
}

// topologyToCRD maps our display topology name to the OVN CRD value.
// OVN CRD uses "Localnet" (lowercase 'n'), we use "LocalNet" everywhere else.
func topologyToCRD(t string) string {
	if t == "LocalNet" {
		return "Localnet"
	}
	return t
}

// topologyFromCRD maps the OVN CRD topology value back to our display name.
func topologyFromCRD(t string) string {
	if strings.EqualFold(t, "localnet") {
		return "LocalNet"
	}
	return t
}

// Helper functions

func unstructuredToNetworkDef(obj *unstructured.Unstructured, kind string) model.NetworkDefinition {
	// UDN: spec.topology, CUDN: spec.network.topology
	rawTopology, _, _ := unstructured.NestedString(obj.Object, "spec", "topology")
	if rawTopology == "" {
		rawTopology, _, _ = unstructured.NestedString(obj.Object, "spec", "network", "topology")
	}
	topology := topologyFromCRD(rawTopology)
	// UDN: role is in spec.<topology>.role, CUDN: spec.network.<topology>.role
	lc := strings.ToLower(rawTopology)
	role, _, _ := unstructured.NestedString(obj.Object, "spec", "role")
	if role == "" {
		role, _, _ = unstructured.NestedString(obj.Object, "spec", lc, "role")
		if role == "" {
			role, _, _ = unstructured.NestedString(obj.Object, "spec", "network", lc, "role")
		}
	}
	// IPAM mode lives alongside role: UDN spec.<topology>.ipam.mode,
	// CUDN spec.network.<topology>.ipam.mode. Absent means OVN's default (Enabled).
	ipamMode, _, _ := unstructured.NestedString(obj.Object, "spec", lc, "ipam", "mode")
	if ipamMode == "" {
		ipamMode, _, _ = unstructured.NestedString(obj.Object, "spec", "network", lc, "ipam", "mode")
	}
	annots := obj.GetAnnotations()

	nd := model.NetworkDefinition{
		Name:       obj.GetName(),
		Namespace:  obj.GetNamespace(),
		Kind:       kind,
		Topology:   topology,
		Role:       role,
		Management: NetworkManagement(obj),
	}

	if annots != nil {
		nd.SubnetID = annots["vpc.rovs.ibm.com/subnet-id"]
		nd.SubnetName = annots["vpc.rovs.ibm.com/subnet-name"]
		nd.SubnetStatus = annots["vpc.rovs.ibm.com/subnet-status"]
		nd.SubnetError = annots["vpc.rovs.ibm.com/subnet-error"]
		nd.VPCID = annots["vpc.rovs.ibm.com/vpc-id"]
		nd.Zone = annots["vpc.rovs.ibm.com/zone"]
		nd.CIDR = annots["vpc.rovs.ibm.com/cidr"]
		nd.VLANID = annots["vpc.rovs.ibm.com/vlan-id"]
		nd.VLANAttachments = annots["vpc.rovs.ibm.com/vlan-attachments"]
	}

	// A LocalNet the operator does not manage has no vlan-id annotation; its VLAN is only in the
	// OVN spec. Report it, so a new network cannot be given a VLAN that is already in use.
	if nd.VLANID == "" {
		vlan, found, _ := unstructured.NestedInt64(obj.Object, "spec", "localnet", "vlan", "access", "id")
		if !found {
			vlan, found, _ = unstructured.NestedInt64(obj.Object, "spec", "network", "localnet", "vlan", "access", "id")
		}
		if found {
			nd.VLANID = strconv.FormatInt(vlan, 10)
		}
	}

	nd.Tier = computeTier(kind, nd.Role)
	nd.IPMode = computeIPMode(topology, nd.Role, ipamMode)

	return nd
}

func computeTier(kind, role string) model.NetworkTier {
	if role == "Primary" {
		return model.TierExpert
	}
	if kind == "UserDefinedNetwork" {
		return model.TierAdvanced
	}
	return model.TierRecommended
}

func computeIPMode(topology, role, ipamMode string) model.IPAssignmentMode {
	if topology == "LocalNet" {
		// VPC API reserves the IP; OVN IPAM is always Disabled in the CRD but the
		// network is not "no IP" — report the VPC static-reserved mode regardless.
		return model.IPModeStaticReserved
	}
	// Layer2/Layer3: an explicitly Disabled IPAM means OVN assigns no address
	// (static or external DHCP), regardless of role.
	if strings.EqualFold(ipamMode, "Disabled") {
		return model.IPModeNone
	}
	// Otherwise OVN's built-in DHCP hands out IPs (default when IPAM is absent);
	// a primary network still gets none.
	if role == "Primary" {
		return model.IPModeNone
	}
	return model.IPModeDHCP
}

func buildCUDNUnstructured(req model.CreateNetworkRequest, vpcID string) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "ClusterUserDefinedNetwork",
	})
	obj.SetName(req.Name)

	// Build the topology-specific network config
	networkSpec, err := buildNetworkSpec(req)
	if err != nil {
		return nil, err
	}

	// Build namespace selector from the named namespaces. CreateCUDN refuses a
	// request with none, so an empty selector (all namespaces) is never built.
	nsSelector := map[string]interface{}{}
	if len(req.TargetNamespaces) > 0 {
		values := make([]interface{}, len(req.TargetNamespaces))
		for i, ns := range req.TargetNamespaces {
			values[i] = ns
		}
		nsSelector["matchExpressions"] = []interface{}{
			map[string]interface{}{
				"key":      "kubernetes.io/metadata.name",
				"operator": "In",
				"values":   values,
			},
		}
	}

	obj.Object["spec"] = map[string]interface{}{
		"namespaceSelector": nsSelector,
		"network":           networkSpec,
	}

	// Set VPC annotations for the operator to act on
	if req.Topology == "LocalNet" {
		setVPCAnnotations(obj, req, vpcID)
	}

	return obj, nil
}

func buildUDNUnstructured(req model.CreateNetworkRequest) (*unstructured.Unstructured, error) {
	// UDN does not support LocalNet topology — only CUDNs have the localnet field
	if req.Topology == "LocalNet" {
		return nil, fmt.Errorf("UDN does not support LocalNet topology; use ClusterUserDefinedNetwork instead")
	}
	// UDN Layer2 only supports Secondary role
	if req.Topology == "Layer2" && req.Role == "Primary" {
		return nil, fmt.Errorf("UDN Layer2 only supports Secondary role; use ClusterUserDefinedNetwork for Primary")
	}

	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "UserDefinedNetwork",
	})
	obj.SetName(req.Name)
	obj.SetNamespace(req.Namespace)

	// UDN has topology + config directly under spec (no "network" wrapper)
	spec, err := buildTopologySpec(req)
	if err != nil {
		return nil, err
	}
	obj.Object["spec"] = spec

	return obj, nil
}

// buildNetworkSpec builds the spec.network object for CUDNs
func buildNetworkSpec(req model.CreateNetworkRequest) (map[string]interface{}, error) {
	topologySpec, err := buildTopologySpec(req)
	if err != nil {
		return nil, err
	}
	crdTopology := topologyToCRD(req.Topology)
	// CUDN wraps topology config inside spec.network
	result := map[string]interface{}{
		"topology": crdTopology,
	}
	switch req.Topology {
	case "LocalNet":
		result["localnet"] = topologySpec["localnet"]
	case "Layer2":
		result["layer2"] = topologySpec["layer2"]
	}
	return result, nil
}

// buildTopologySpec builds the topology-specific config (shared by CUDN and UDN)
func buildTopologySpec(req model.CreateNetworkRequest) (map[string]interface{}, error) {
	crdTopology := topologyToCRD(req.Topology)
	spec := map[string]interface{}{
		"topology": crdTopology,
	}

	role := req.Role
	if role == "" {
		role = "Secondary"
	}

	switch req.Topology {
	case "LocalNet":
		localnet := map[string]interface{}{
			"role": role,
			// physicalNetworkName is required — use the network name as default
			"physicalNetworkName": req.Name,
			// VPC API manages IPs, not OVN — always disable IPAM in the CRD.
			// The CIDR is only stored in VPC annotations (via setVPCAnnotations).
			"ipam": map[string]interface{}{
				"mode": "Disabled",
			},
		}
		if req.VLANID != "" {
			vlanID, err := strconv.Atoi(req.VLANID)
			if err != nil {
				return nil, fmt.Errorf("invalid VLAN ID %q: %w", req.VLANID, err)
			}
			localnet["vlan"] = map[string]interface{}{
				"mode": "Access",
				"access": map[string]interface{}{
					"id": int64(vlanID),
				},
			}
		}
		spec["localnet"] = localnet

	case "Layer2":
		layer2 := map[string]interface{}{
			"role": role,
		}
		if role == "Primary" {
			// Primary Layer2 requires a CIDR for OVN to assign IPs
			if req.CIDR == "" {
				return nil, fmt.Errorf("Layer2 Primary requires a subnet CIDR")
			}
			layer2["subnets"] = []interface{}{req.CIDR}
			layer2["ipam"] = map[string]interface{}{
				"lifecycle": "Persistent",
			}
		} else if req.CIDR != "" {
			// Secondary with user-provided CIDR — persistent IPAM
			layer2["subnets"] = []interface{}{req.CIDR}
			layer2["ipam"] = map[string]interface{}{
				"lifecycle": "Persistent",
			}
		} else {
			// Secondary without CIDR — disable IPAM
			layer2["ipam"] = map[string]interface{}{
				"mode": "Disabled",
			}
		}
		spec["layer2"] = layer2

	default:
		return nil, fmt.Errorf("unsupported topology %q", req.Topology)
	}

	return spec, nil
}

// checkVPCRefs rejects a request that names a subnet, security group, network
// ACL or public gateway outside the cluster VPC.
func (h *NetworkHandler) checkVPCRefs(ctx context.Context, req model.CreateNetworkRequest) error {
	var sgIDs []string
	for _, id := range strings.Split(req.SecurityGroupIDs, ",") {
		if id = strings.TrimSpace(id); id != "" {
			sgIDs = append(sgIDs, id)
		}
	}
	existingSubnet := strings.TrimSpace(req.ExistingSubnetID)
	if existingSubnet == "" && len(sgIDs) == 0 && req.ACLID == "" && req.PublicGatewayID == "" {
		return nil
	}
	if h.vpcClient == nil {
		return fmt.Errorf("cannot verify VPC references: VPC client not configured")
	}
	vpcID := h.clusterInfo.VPCID

	if existingSubnet != "" {
		if s, err := h.vpcClient.GetSubnet(ctx, existingSubnet); err != nil || s.VPCID != vpcID {
			return fmt.Errorf("existing_subnet_id %q is not in the cluster VPC", existingSubnet)
		}
	}
	for _, id := range sgIDs {
		if sg, err := h.vpcClient.GetSecurityGroup(ctx, id); err != nil || sg.VPCID != vpcID {
			return fmt.Errorf("security group %q is not in the cluster VPC", id)
		}
	}
	if req.ACLID != "" {
		if acl, err := h.vpcClient.GetNetworkACL(ctx, req.ACLID); err != nil || acl.VPCID != vpcID {
			return fmt.Errorf("acl_id %q is not in the cluster VPC", req.ACLID)
		}
	}
	if req.PublicGatewayID != "" {
		pgws, err := h.vpcClient.ListPublicGateways(ctx, vpcID)
		if err != nil {
			return fmt.Errorf("cannot verify public_gateway_id")
		}
		found := false
		for _, p := range pgws {
			found = found || p.ID == req.PublicGatewayID
		}
		if !found {
			return fmt.Errorf("public_gateway_id %q is not in the cluster VPC", req.PublicGatewayID)
		}
	}
	return nil
}

// setVPCAnnotations adds vpc.rovs.ibm.com/* annotations for the operator
func setVPCAnnotations(obj *unstructured.Unstructured, req model.CreateNetworkRequest, vpcID string) {
	annots := map[string]string{}
	if vpcID != "" {
		annots["vpc.rovs.ibm.com/vpc-id"] = vpcID
	}
	if req.Zone != "" {
		annots["vpc.rovs.ibm.com/zone"] = req.Zone
	}
	if req.ExistingSubnetID != "" {
		annots["vpc.rovs.ibm.com/existing-subnet-id"] = strings.TrimSpace(req.ExistingSubnetID)
	} else if req.CIDR != "" {
		annots["vpc.rovs.ibm.com/cidr"] = strings.TrimSpace(req.CIDR)
	}
	if req.VLANID != "" {
		annots["vpc.rovs.ibm.com/vlan-id"] = req.VLANID
	}
	if req.SecurityGroupIDs != "" {
		annots["vpc.rovs.ibm.com/security-group-ids"] = req.SecurityGroupIDs
	}
	if req.ACLID != "" {
		annots["vpc.rovs.ibm.com/acl-id"] = req.ACLID
	}
	if req.PublicGatewayID != "" {
		annots["vpc.rovs.ibm.com/public-gateway-id"] = req.PublicGatewayID
	}
	if len(annots) > 0 {
		obj.SetAnnotations(annots)
	}
}

func extractLastPathSegment(path, prefix string) string {
	rest := strings.TrimPrefix(path, prefix)
	// Remove trailing slash
	rest = strings.TrimSuffix(rest, "/")
	// Return the first segment after the prefix
	if idx := strings.Index(rest, "/"); idx >= 0 {
		return rest[:idx]
	}
	return rest
}
