package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// FloatingIPHandler handles floating IP operations.
type FloatingIPHandler struct {
	vpcClient    vpc.ExtendedClient
	defaultVPCID string
	clusterID    string
	dyn          dynamic.Interface // reads Tenants; nil when tenants are not wired
}

// NewFloatingIPHandler creates a new floating IP handler.
func NewFloatingIPHandler(vpcClient vpc.ExtendedClient, defaultVPCID, clusterID string) *FloatingIPHandler {
	return &FloatingIPHandler{
		vpcClient:    vpcClient,
		defaultVPCID: defaultVPCID,
		clusterID:    clusterID,
	}
}

// WithTenants lets create accept a tenant. Without it a request that names a
// tenant is refused.
func (h *FloatingIPHandler) WithTenants(dyn dynamic.Interface) *FloatingIPHandler {
	h.dyn = dyn
	return h
}

// ListFloatingIPs handles GET /api/v1/floating-ips
func (h *FloatingIPHandler) ListFloatingIPs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	slog.DebugContext(r.Context(), "listing floating IPs")

	fips, err := h.vpcClient.ListFloatingIPs(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list floating IPs", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to list floating IPs", "LIST_FLOATING_IPS_FAILED")
		return
	}

	// A tenant user sees the floating IPs of their own FloatingIP objects;
	// anyone else, those that sit in the cluster's VPC (+ unbound FIPs).
	if tenantUser(r.Context()) {
		fips, err = h.ownFIPs(r.Context(), fips)
	} else {
		fips, err = h.filterFIPsByVPC(r.Context(), fips)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to filter floating IPs", "error", err)
		WriteError(w, http.StatusBadGateway, "failed to filter floating IPs", "FILTER_FAILED")
		return
	}

	responses := make([]model.FloatingIPResponse, 0, len(fips))
	for _, f := range fips {
		responses = append(responses, fipToResponse(f))
	}

	WriteJSON(w, http.StatusOK, responses)
}

// GetFloatingIP handles GET /api/v1/floating-ips/{id}
func (h *FloatingIPHandler) GetFloatingIP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/floating-ips/")
	id = strings.Split(id, "/")[0]

	slog.DebugContext(r.Context(), "getting floating IP", "id", id)

	fip, err := h.vpcClient.GetFloatingIP(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get floating IP", "id", id, "error", err)
		WriteError(w, http.StatusNotFound, "floating IP not found", "FLOATING_IP_NOT_FOUND")
		return
	}
	var visible bool
	if tenantUser(r.Context()) {
		var own []vpc.FloatingIP
		own, err = h.ownFIPs(r.Context(), []vpc.FloatingIP{*fip})
		visible = len(own) == 1
	} else {
		visible, err = h.fipVisible(r.Context(), fip)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to check floating IP ownership", "id", id, "error", err)
		WriteError(w, http.StatusBadGateway, "failed to filter floating IPs", "FILTER_FAILED")
		return
	}
	if !visible {
		WriteError(w, http.StatusNotFound, "floating IP not found", "FLOATING_IP_NOT_FOUND")
		return
	}

	WriteJSON(w, http.StatusOK, fipToResponse(*fip))
}

// CreateFloatingIP handles POST /api/v1/floating-ips
func (h *FloatingIPHandler) CreateFloatingIP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	var req model.FloatingIPRequest
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}

	if req.Tenant != "" {
		if msg := checkTenantChoice(r.Context(), h.dyn, req.Tenant); msg != "" {
			WriteError(w, http.StatusBadRequest, msg, "INVALID_TENANT")
			return
		}
	}

	slog.DebugContext(r.Context(), "creating floating IP", "name", req.Name, "zone", req.Zone)

	fip, err := h.vpcClient.CreateFloatingIP(r.Context(), vpc.CreateFloatingIPOptions{
		Name: req.Name,
		Zone: req.Zone,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to create floating IP", "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to create floating IP", "CREATE_FLOATING_IP_FAILED")
		return
	}

	// The tag is the proof this floating IP is ours, so a failed tag write is
	// a failed create: delete what was just made rather than leave it hidden.
	if err := h.vpcClient.AttachTags(r.Context(), fip.CRN, vpc.WithTenant(vpc.BuildTags(h.clusterID, "fip", "", ""), req.Tenant)); err != nil {
		if delErr := h.vpcClient.DeleteFloatingIP(r.Context(), fip.ID); delErr != nil {
			slog.ErrorContext(r.Context(), "failed to tag floating IP and failed to delete it",
				"id", fip.ID, "tagError", err, "deleteError", delErr)
		} else {
			slog.ErrorContext(r.Context(), "failed to tag floating IP; deleted it", "id", fip.ID, "error", err)
		}
		WriteError(w, http.StatusBadGateway, "failed to tag floating IP; it was deleted", "CREATE_FLOATING_IP_FAILED")
		return
	}

	WriteJSON(w, http.StatusCreated, fipToResponse(*fip))
}

// UpdateFloatingIP handles PATCH /api/v1/floating-ips/{id}
func (h *FloatingIPHandler) UpdateFloatingIP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPatch {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/floating-ips/")
	id = strings.Split(id, "/")[0]

	var req model.FloatingIPUpdateRequest
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}

	current, err := h.vpcClient.GetFloatingIP(r.Context(), id)
	if err != nil {
		WriteError(w, http.StatusNotFound, "floating IP not found", "FLOATING_IP_NOT_FOUND")
		return
	}
	visible, err := h.fipVisible(r.Context(), current)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to check floating IP ownership", "id", id, "error", err)
		WriteError(w, http.StatusBadGateway, "failed to filter floating IPs", "FILTER_FAILED")
		return
	}
	if !visible {
		WriteError(w, http.StatusNotFound, "floating IP not found", "FLOATING_IP_NOT_FOUND")
		return
	}
	if req.TargetID != "" && !h.vniInVPC(r.Context(), req.TargetID) {
		WriteError(w, http.StatusBadRequest, "target is not in the cluster VPC", "INVALID_TARGET")
		return
	}

	slog.DebugContext(r.Context(), "updating floating IP", "id", id, "target_id", req.TargetID)

	fip, err := h.vpcClient.UpdateFloatingIP(r.Context(), id, vpc.UpdateFloatingIPOptions{
		TargetID: req.TargetID,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to update floating IP", "id", id, "error", err)
		WriteError(w, http.StatusInternalServerError, "failed to update floating IP", "UPDATE_FLOATING_IP_FAILED")
		return
	}

	WriteJSON(w, http.StatusOK, fipToResponse(*fip))
}

// filterFIPsByVPC keeps floating IPs bound to a VNI on a subnet in the
// cluster's VPC, and unbound ones this cluster owns (generated name or cluster
// tag). Tags are read only for unbound floating IPs without a generated name.
// If anything cannot be read it returns an error rather than all FIPs.
func (h *FloatingIPHandler) filterFIPsByVPC(ctx context.Context, fips []vpc.FloatingIP) ([]vpc.FloatingIP, error) {
	// Build set of subnet IDs in this VPC
	subnets, err := h.vpcClient.ListSubnets(ctx, h.defaultVPCID)
	if err != nil {
		return nil, err
	}
	subnetSet := make(map[string]bool, len(subnets))
	for _, s := range subnets {
		subnetSet[s.ID] = true
	}

	// Build set of VNI IDs on those subnets
	allVNIs, err := h.vpcClient.ListVNIs(ctx)
	if err != nil {
		return nil, err
	}
	vniSet := make(map[string]bool, len(allVNIs))
	for _, v := range allVNIs {
		if subnetSet[v.SubnetID] {
			vniSet[v.ID] = true
		}
	}

	filtered := make([]vpc.FloatingIP, 0, len(fips))
	for _, f := range fips {
		if f.Target != "" {
			if vniSet[f.Target] {
				filtered = append(filtered, f)
			}
			continue
		}
		ours, err := vpc.IsOurs(ctx, h.vpcClient, f.Name, f.CRN, h.clusterID)
		if err != nil {
			return nil, err
		}
		if ours {
			filtered = append(filtered, f)
		}
	}
	return filtered, nil
}

// ownFIPs keeps the floating IPs that one of the caller's FloatingIP objects
// names. The objects are read as the caller, scoped to the caller's tenants, so
// another tenant's floating IP never matches.
func (h *FloatingIPHandler) ownFIPs(ctx context.Context, fips []vpc.FloatingIP) ([]vpc.FloatingIP, error) {
	if h.dyn == nil {
		return nil, errors.New("no cluster client to find the caller's floating IPs")
	}
	list, err := DynFor(ctx, h.dyn).Resource(floatingIPCRGVR).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	for i := range list.Items {
		if id, _, _ := unstructured.NestedString(list.Items[i].Object, "status", "fipID"); id != "" {
			mine[id] = true
		}
	}
	out := make([]vpc.FloatingIP, 0, len(fips))
	for _, f := range fips {
		if mine[f.ID] {
			out = append(out, f)
		}
	}
	return out, nil
}

// fipVisible reports whether a floating IP may be shown or changed: bound to a
// VNI in the cluster VPC, or unbound and owned by this cluster.
func (h *FloatingIPHandler) fipVisible(ctx context.Context, f *vpc.FloatingIP) (bool, error) {
	if f.Target != "" {
		return h.vniInVPC(ctx, f.Target), nil
	}
	return vpc.IsOurs(ctx, h.vpcClient, f.Name, f.CRN, h.clusterID)
}

// vniInVPC reports whether a VNI sits on a subnet of the cluster VPC.
func (h *FloatingIPHandler) vniInVPC(ctx context.Context, vniID string) bool {
	vni, err := h.vpcClient.GetVNI(ctx, vniID)
	if err != nil {
		return false
	}
	subnet, err := h.vpcClient.GetSubnet(ctx, vni.SubnetID)
	return err == nil && subnet.VPCID == h.defaultVPCID
}

func fipToResponse(f vpc.FloatingIP) model.FloatingIPResponse {
	resp := model.FloatingIPResponse{
		ID:        f.ID,
		Name:      f.Name,
		Address:   f.Address,
		Status:    f.Status,
		Zone:      model.RefResponse{ID: f.Zone, Name: f.Zone},
		CreatedAt: f.CreatedAt,
	}
	if f.Target != "" {
		resp.Target = &model.RefResponse{ID: f.Target, Name: f.TargetName}
	}
	return resp
}
