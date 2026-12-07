package handler

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// NetworkACLHandler handles network ACL read operations
type NetworkACLHandler struct {
	vpcClient    vpc.ExtendedClient
	defaultVPCID string
}

// NewNetworkACLHandler creates a new network ACL handler
func NewNetworkACLHandler(vpcClient vpc.ExtendedClient, defaultVPCID string) *NetworkACLHandler {
	return &NetworkACLHandler{
		vpcClient:    vpcClient,
		defaultVPCID: defaultVPCID,
	}
}

// ListNetworkACLs handles GET /api/v1/network-acls
func (h *NetworkACLHandler) ListNetworkACLs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	slog.DebugContext(r.Context(), "listing network ACLs", "vpc_id", h.defaultVPCID)

	acls, err := h.vpcClient.ListNetworkACLs(r.Context(), h.defaultVPCID)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list network ACLs", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to list network ACLs", "LIST_ACLS_FAILED")
		return
	}

	responses := make([]model.NetworkACLResponse, 0, len(acls))
	for _, acl := range acls {
		subnets := make([]model.RefResponse, 0, len(acl.Subnets))
		for _, sid := range acl.Subnets {
			subnets = append(subnets, model.RefResponse{ID: sid})
		}
		responses = append(responses, model.NetworkACLResponse{
			ID:        acl.ID,
			Name:      acl.Name,
			VPC:       model.RefResponse{ID: acl.VPCID},
			Status:    "available",
			Subnets:   subnets,
			CreatedAt: acl.CreatedAt,
		})
	}

	WriteJSON(w, http.StatusOK, responses)
}

// GetNetworkACL handles GET /api/v1/network-acls/{id}
func (h *NetworkACLHandler) GetNetworkACL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/network-acls/")
	id = strings.Split(id, "/")[0]

	slog.DebugContext(r.Context(), "getting network ACL", "id", id)

	acl, err := h.vpcClient.GetNetworkACL(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get network ACL", "id", id, "error", err)
		WriteError(w, http.StatusNotFound, "network ACL not found", "ACL_NOT_FOUND")
		return
	}
	if acl.VPCID != h.defaultVPCID {
		WriteError(w, http.StatusNotFound, "network ACL not found", "ACL_NOT_FOUND")
		return
	}

	ruleResponses := make([]model.ACLRuleResponse, 0, len(acl.Rules))
	for _, rule := range acl.Rules {
		ruleResponses = append(ruleResponses, model.ACLRuleResponse{
			ID:          rule.ID,
			Name:        rule.Name,
			Action:      rule.Action,
			Direction:   rule.Direction,
			Protocol:    rule.Protocol,
			Source:      rule.Source,
			Destination: rule.Destination,
			PortMin:     rule.PortMin,
			PortMax:     rule.PortMax,
		})
	}

	subnets := make([]model.RefResponse, 0, len(acl.Subnets))
	for _, sid := range acl.Subnets {
		subnets = append(subnets, model.RefResponse{ID: sid})
	}

	resp := model.NetworkACLResponse{
		ID:        acl.ID,
		Name:      acl.Name,
		VPC:       model.RefResponse{ID: acl.VPCID},
		Status:    "available",
		Subnets:   subnets,
		CreatedAt: acl.CreatedAt,
		Rules:     ruleResponses,
	}

	WriteJSON(w, http.StatusOK, resp)
}
