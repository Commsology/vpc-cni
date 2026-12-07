package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// VNIHandler handles Virtual Network Interface operations.
type VNIHandler struct {
	vpcClient    vpc.ExtendedClient
	defaultVPCID string
}

// NewVNIHandler creates a new VNI handler.
func NewVNIHandler(vpcClient vpc.ExtendedClient, defaultVPCID string) *VNIHandler {
	return &VNIHandler{
		vpcClient:    vpcClient,
		defaultVPCID: defaultVPCID,
	}
}

// ListVNIs handles GET /api/v1/vnis
func (h *VNIHandler) ListVNIs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	slog.DebugContext(r.Context(), "listing VNIs")

	vnis, err := h.vpcClient.ListVNIs(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list VNIs", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to list VNIs", "LIST_VNIS_FAILED")
		return
	}

	vnis, err = h.filterVNIsByVPC(r.Context(), vnis)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list subnets for VNI filtering", "error", err)
		WriteError(w, http.StatusBadGateway, "failed to filter VNIs", "FILTER_FAILED")
		return
	}

	responses := make([]model.VNIResponse, 0, len(vnis))
	for _, v := range vnis {
		responses = append(responses, vniToResponse(v))
	}

	WriteJSON(w, http.StatusOK, responses)
}

// GetVNI handles GET /api/v1/vnis/{id}
func (h *VNIHandler) GetVNI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/vnis/")
	id = strings.Split(id, "/")[0]

	slog.DebugContext(r.Context(), "getting VNI", "id", id)

	vni, err := h.vpcClient.GetVNI(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get VNI", "id", id, "error", err)
		WriteError(w, http.StatusNotFound, "VNI not found", "VNI_NOT_FOUND")
		return
	}
	subnet, err := h.vpcClient.GetSubnet(r.Context(), vni.SubnetID)
	if err != nil || subnet.VPCID != h.defaultVPCID {
		WriteError(w, http.StatusNotFound, "VNI not found", "VNI_NOT_FOUND")
		return
	}

	WriteJSON(w, http.StatusOK, vniToResponse(*vni))
}

// filterVNIsByVPC keeps only VNIs whose subnet belongs to the cluster's VPC.
// If the subnets cannot be listed it returns an error rather than all VNIs.
func (h *VNIHandler) filterVNIsByVPC(ctx context.Context, vnis []vpc.VNI) ([]vpc.VNI, error) {
	subnets, err := h.vpcClient.ListSubnets(ctx, h.defaultVPCID)
	if err != nil {
		return nil, err
	}
	subnetSet := make(map[string]bool, len(subnets))
	for _, s := range subnets {
		subnetSet[s.ID] = true
	}

	filtered := make([]vpc.VNI, 0, len(vnis))
	for _, v := range vnis {
		if subnetSet[v.SubnetID] {
			filtered = append(filtered, v)
		}
	}
	return filtered, nil
}

func vniToResponse(v vpc.VNI) model.VNIResponse {
	resp := model.VNIResponse{
		ID:                      v.ID,
		Name:                    v.Name,
		AllowIPSpoofing:         v.AllowIPSpoofing,
		EnableInfrastructureNat: v.EnableInfrastructureNat,
		Status:                  v.Status,
		CreatedAt:               v.CreatedAt,
	}
	if v.SubnetID != "" {
		resp.Subnet = &model.RefResponse{ID: v.SubnetID, Name: v.SubnetName}
	}
	if v.PrimaryIP.Address != "" {
		resp.PrimaryIP = &model.IPResponse{Address: v.PrimaryIP.Address}
	}
	return resp
}
