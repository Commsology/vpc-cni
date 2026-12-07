package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// SecurityGroupHandler handles security group read operations
type SecurityGroupHandler struct {
	vpcClient    vpc.ExtendedClient
	defaultVPCID string
}

// NewSecurityGroupHandler creates a new security group handler
func NewSecurityGroupHandler(vpcClient vpc.ExtendedClient, defaultVPCID string) *SecurityGroupHandler {
	return &SecurityGroupHandler{
		vpcClient:    vpcClient,
		defaultVPCID: defaultVPCID,
	}
}

// ListSecurityGroups handles GET /api/v1/security-groups
func (h *SecurityGroupHandler) ListSecurityGroups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	slog.DebugContext(r.Context(), "listing security groups", "vpc_id", h.defaultVPCID)

	sgs, err := h.vpcClient.ListSecurityGroups(r.Context(), h.defaultVPCID)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list security groups", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to list security groups", "LIST_SG_FAILED")
		return
	}

	if tenantUser(r.Context()) {
		allowed := allowedSecurityGroups(r.Context())
		kept := sgs[:0:0]
		for _, sg := range sgs {
			if allowed[sg.ID] {
				kept = append(kept, sg)
			}
		}
		sgs = kept
	}

	responses := make([]model.SecurityGroupResponse, 0, len(sgs))
	for _, sg := range sgs {
		responses = append(responses, model.SecurityGroupResponse{
			ID:          sg.ID,
			Name:        sg.Name,
			VPC:         model.RefResponse{ID: sg.VPCID},
			Description: sg.Description,
			Status:      "available",
			CreatedAt:   sg.CreatedAt,
		})
	}

	WriteJSON(w, http.StatusOK, responses)
}

// allowedSecurityGroups are the security groups the caller's tenants may use.
func allowedSecurityGroups(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	for _, t := range auth.TenantsFromContext(ctx) {
		for _, id := range t.SecurityGroupIDs {
			out[id] = true
		}
	}
	return out
}

// GetSecurityGroup handles GET /api/v1/security-groups/{id}
func (h *SecurityGroupHandler) GetSecurityGroup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/security-groups/")
	id = strings.Split(id, "/")[0]

	slog.DebugContext(r.Context(), "getting security group", "id", id)

	if tenantUser(r.Context()) && !allowedSecurityGroups(r.Context())[id] {
		WriteError(w, http.StatusNotFound, "security group not found", "SG_NOT_FOUND")
		return
	}

	sg, err := h.vpcClient.GetSecurityGroup(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get security group", "id", id, "error", err)
		WriteError(w, http.StatusNotFound, "security group not found", "SG_NOT_FOUND")
		return
	}
	if sg.VPCID != h.defaultVPCID {
		WriteError(w, http.StatusNotFound, "security group not found", "SG_NOT_FOUND")
		return
	}

	ruleResponses := make([]model.RuleResponse, 0, len(sg.Rules))
	for _, rule := range sg.Rules {
		ruleResponses = append(ruleResponses, ruleToResponse(&rule))
	}

	resp := model.SecurityGroupResponse{
		ID:          sg.ID,
		Name:        sg.Name,
		VPC:         model.RefResponse{ID: sg.VPCID},
		Description: sg.Description,
		Status:      "available",
		CreatedAt:   sg.CreatedAt,
		Rules:       ruleResponses,
	}

	WriteJSON(w, http.StatusOK, resp)
}

// ruleToResponse converts a VPC SecurityGroupRule to a RuleResponse with
// unified Remote/RemoteType fields matching the frontend SecurityGroupRule interface.
func ruleToResponse(rule *vpc.SecurityGroupRule) model.RuleResponse {
	resp := model.RuleResponse{
		ID:        rule.ID,
		Direction: rule.Direction,
		Protocol:  rule.Protocol,
		PortMin:   rule.PortMin,
		PortMax:   rule.PortMax,
	}
	if rule.Remote.CIDRBlock != "" {
		resp.Remote = rule.Remote.CIDRBlock
		resp.RemoteType = "cidr"
	} else if rule.Remote.SecurityGroupID != "" {
		resp.Remote = rule.Remote.SecurityGroupID
		resp.RemoteType = "sg"
	}
	return resp
}
