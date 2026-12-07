package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// PARHandler handles VPC public address range operations.
type PARHandler struct {
	vpcClient vpc.ExtendedClient
	dynClient dynamic.Interface
	vpcID     string
	clusterID string
}

// NewPARHandler creates a new PAR handler.
func NewPARHandler(vpcClient vpc.ExtendedClient, dynClient dynamic.Interface, vpcID, clusterID string) *PARHandler {
	return &PARHandler{
		vpcClient: vpcClient,
		dynClient: dynClient,
		vpcID:     vpcID,
		clusterID: clusterID,
	}
}

// ListPARs handles GET /api/v1/pars
func (h *PARHandler) ListPARs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	slog.DebugContext(r.Context(), "listing PARs")

	pars, err := h.vpcClient.ListPublicAddressRanges(r.Context(), h.vpcID)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list PARs", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to list public address ranges", "LIST_PARS_FAILED")
		return
	}

	// Build gateway cross-reference map: PAR ID → (name, namespace)
	gwMap := h.buildGatewayPARMap(r)

	responses := make([]model.PARResponse, 0, len(pars))
	for _, p := range pars {
		resp := parToResponse(p)
		if gw, ok := gwMap[p.ID]; ok {
			resp.GatewayName = gw.name
			resp.GatewayNS = gw.namespace
		}
		responses = append(responses, resp)
	}

	WriteJSON(w, http.StatusOK, responses)
}

// GetPAR handles GET /api/v1/pars/{id}
func (h *PARHandler) GetPAR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/pars/")
	id = strings.Split(id, "/")[0]

	slog.DebugContext(r.Context(), "getting PAR", "id", id)

	par, err := h.vpcClient.GetPublicAddressRange(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get PAR", "id", id, "error", err)
		WriteError(w, http.StatusNotFound, "public address range not found", "PAR_NOT_FOUND")
		return
	}
	if par.VPCID != h.vpcID {
		WriteError(w, http.StatusNotFound, "public address range not found", "PAR_NOT_FOUND")
		return
	}

	resp := parToResponse(*par)

	// Cross-reference with gateways
	gwMap := h.buildGatewayPARMap(r)
	if gw, ok := gwMap[par.ID]; ok {
		resp.GatewayName = gw.name
		resp.GatewayNS = gw.namespace
	}

	WriteJSON(w, http.StatusOK, resp)
}

// CreatePAR handles POST /api/v1/pars
func (h *PARHandler) CreatePAR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	var req model.CreatePARRequest
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}

	if req.Zone == "" || req.PrefixLength == 0 {
		WriteError(w, http.StatusBadRequest, "zone and prefixLength are required", "INVALID_REQUEST")
		return
	}

	if req.Tenant != "" {
		if msg := checkTenantChoice(r.Context(), h.dynClient, req.Tenant); msg != "" {
			WriteError(w, http.StatusBadRequest, msg, "INVALID_TENANT")
			return
		}
	}

	slog.DebugContext(r.Context(), "creating PAR", "name", req.Name, "zone", req.Zone, "prefixLength", req.PrefixLength)

	par, err := h.vpcClient.CreatePublicAddressRange(r.Context(), vpc.CreatePublicAddressRangeOptions{
		Name:         req.Name,
		VPCID:        h.vpcID,
		Zone:         req.Zone,
		PrefixLength: req.PrefixLength,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to create PAR", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to create public address range", "CREATE_PAR_FAILED")
		return
	}

	// The tag is the proof this range is ours, so a failed tag write is a
	// failed create: delete what was just made rather than leave it hidden.
	if err := h.vpcClient.AttachTags(r.Context(), par.CRN, vpc.WithTenant(vpc.BuildTags(h.clusterID, "par", "", ""), req.Tenant)); err != nil {
		if delErr := h.vpcClient.DeletePublicAddressRange(r.Context(), par.ID); delErr != nil {
			slog.ErrorContext(r.Context(), "failed to tag PAR and failed to delete it",
				"id", par.ID, "tagError", err, "deleteError", delErr)
		} else {
			slog.ErrorContext(r.Context(), "failed to tag PAR; deleted it", "id", par.ID, "error", err)
		}
		WriteError(w, http.StatusBadGateway, "failed to tag public address range; it was deleted", "CREATE_PAR_FAILED")
		return
	}

	WriteJSON(w, http.StatusCreated, parToResponse(*par))
}

// DeletePAR handles DELETE /api/v1/pars/{id}
func (h *PARHandler) DeletePAR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/pars/")
	id = strings.Split(id, "/")[0]

	par, err := h.vpcClient.GetPublicAddressRange(r.Context(), id)
	if err != nil || par.VPCID != h.vpcID {
		WriteError(w, http.StatusNotFound, "public address range not found", "PAR_NOT_FOUND")
		return
	}

	ours, err := vpc.IsOurs(r.Context(), h.vpcClient, par.Name, par.CRN, h.clusterID)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to check PAR ownership", "id", id, "error", err)
		WriteError(w, http.StatusBadGateway, "failed to check public address range ownership", "PAR_OWNERSHIP_CHECK_FAILED")
		return
	}
	if !ours {
		WriteError(w, http.StatusNotFound, "public address range not found", "PAR_NOT_FOUND")
		return
	}

	gw, err := h.gatewaysUsingPAR(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to check gateways using PAR", "id", id, "error", err)
		WriteError(w, http.StatusBadGateway, "failed to check whether the public address range is in use", "PAR_IN_USE_CHECK_FAILED")
		return
	}
	if gw != nil {
		WriteError(w, http.StatusConflict,
			fmt.Sprintf("public address range is in use by gateway %s/%s; delete the gateway first", gw.namespace, gw.name),
			"PAR_IN_USE")
		return
	}

	slog.DebugContext(r.Context(), "deleting PAR", "id", id)

	if err := h.vpcClient.DeletePublicAddressRange(r.Context(), id); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete PAR", "id", id, "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to delete public address range", "DELETE_PAR_FAILED")
		return
	}

	WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

type gatewayRef struct {
	name      string
	namespace string
}

// vpcNetworkGatewayGVR is the GVR for VPCNetworkGateway CRDs (the lite replacement for VPCGateway).
var vpcNetworkGatewayGVR = schema.GroupVersionResource{
	Group:    "vpc.rovs.ibm.com",
	Version:  "v1alpha1",
	Resource: "vpcnetworkgateways",
}

// buildGatewayPARMap lists all VPCNetworkGateways and returns a map from PAR ID → gateway ref.
func (h *PARHandler) buildGatewayPARMap(r *http.Request) map[string]gatewayRef {
	gwMap := make(map[string]gatewayRef)
	if h.dynClient == nil {
		return gwMap
	}

	list, err := h.dynClient.Resource(vpcNetworkGatewayGVR).Namespace("").List(r.Context(), metav1.ListOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list VPCNetworkGateways for PAR cross-reference", "error", err)
		return gwMap
	}

	for _, item := range list.Items {
		parID, found, _ := unstructured.NestedString(item.Object, "status", "publicAddressRangeID")
		if found && parID != "" {
			gwMap[parID] = gatewayRef{
				name:      item.GetName(),
				namespace: item.GetNamespace(),
			}
		}
	}

	return gwMap
}

// gatewaysUsingPAR returns the first gateway that holds the range, either as
// its provisioned range (status) or as the range named in its spec. A list
// error is returned: an unreadable gateway list never means "unused".
func (h *PARHandler) gatewaysUsingPAR(ctx context.Context, parID string) (*gatewayRef, error) {
	if h.dynClient == nil {
		return nil, errors.New("no Kubernetes client to list gateways")
	}
	list, err := h.dynClient.Resource(vpcNetworkGatewayGVR).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, item := range list.Items {
		statusID, _, _ := unstructured.NestedString(item.Object, "status", "publicAddressRangeID")
		specID, _, _ := unstructured.NestedString(item.Object, "spec", "uplink", "publicAddressRange", "id")
		if statusID == parID || specID == parID {
			return &gatewayRef{name: item.GetName(), namespace: item.GetNamespace()}, nil
		}
	}
	return nil, nil
}

func parToResponse(p vpc.PublicAddressRange) model.PARResponse {
	return model.PARResponse{
		ID:             p.ID,
		Name:           p.Name,
		CIDR:           p.CIDR,
		Zone:           p.Zone,
		LifecycleState: p.LifecycleState,
		CreatedAt:      p.CreatedAt,
	}
}
