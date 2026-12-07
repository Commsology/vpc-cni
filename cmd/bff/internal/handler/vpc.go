package handler

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// VPCHandler handles VPC operations
type VPCHandler struct {
	vpcClient    vpc.ExtendedClient
	defaultVPCID string
}

// NewVPCHandler creates a new VPC handler. The handler only ever exposes the
// cluster's own VPC, defaultVPCID.
func NewVPCHandler(vpcClient vpc.ExtendedClient, defaultVPCID string) *VPCHandler {
	return &VPCHandler{
		vpcClient:    vpcClient,
		defaultVPCID: defaultVPCID,
	}
}

// ListVPCs handles GET /api/v1/vpcs. It returns only the cluster's VPC.
func (h *VPCHandler) ListVPCs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	slog.DebugContext(r.Context(), "listing VPCs", "defaultVPCID", h.defaultVPCID)

	vpcObj, err := h.vpcClient.GetVPC(r.Context(), h.defaultVPCID)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get cluster VPC", "vpcID", h.defaultVPCID, "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to list VPCs", "LIST_VPCS_FAILED")
		return
	}

	WriteJSON(w, http.StatusOK, []model.VPCResponse{{
		ID:        vpcObj.ID,
		Name:      vpcObj.Name,
		Region:    vpcObj.Region,
		CreatedAt: vpcObj.CreatedAt,
		Status:    vpcObj.Status,
	}})
}

// GetVPC handles GET /api/v1/vpcs/{id}
func (h *VPCHandler) GetVPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/vpcs/")
	id = strings.Split(id, "/")[0]

	if id != h.defaultVPCID {
		WriteError(w, http.StatusNotFound, "VPC not found", "VPC_NOT_FOUND")
		return
	}

	slog.DebugContext(r.Context(), "getting VPC", "id", id)

	vpcObj, err := h.vpcClient.GetVPC(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get VPC", "id", id, "error", err)
		WriteError(w, http.StatusNotFound, "VPC not found", "VPC_NOT_FOUND")
		return
	}

	resp := model.VPCResponse{
		ID:        vpcObj.ID,
		Name:      vpcObj.Name,
		Region:    vpcObj.Region,
		CreatedAt: vpcObj.CreatedAt,
		Status:    vpcObj.Status,
	}

	WriteJSON(w, http.StatusOK, resp)
}
