package handler

import (
	"log/slog"
	"net/http"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// ZoneHandler handles zone operations
type ZoneHandler struct {
	vpcClient     vpc.ExtendedClient
	defaultRegion string
}

// NewZoneHandler creates a new zone handler
func NewZoneHandler(vpcClient vpc.ExtendedClient, defaultRegion string) *ZoneHandler {
	return &ZoneHandler{
		vpcClient:     vpcClient,
		defaultRegion: defaultRegion,
	}
}

// ListZones handles GET /api/v1/zones
func (h *ZoneHandler) ListZones(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	slog.DebugContext(r.Context(), "listing zones", "region", h.defaultRegion)

	zones, err := h.vpcClient.ListZones(r.Context(), h.defaultRegion)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list zones", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to list zones", "LIST_ZONES_FAILED")
		return
	}

	responses := make([]model.ZoneResponse, 0, len(zones))
	for _, zone := range zones {
		responses = append(responses, model.ZoneResponse{
			Name:   zone.Name,
			Region: zone.Region,
			Status: zone.Status,
		})
	}

	WriteJSON(w, http.StatusOK, responses)
}
