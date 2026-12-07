package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var tenantGVR = schema.GroupVersionResource{Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "tenants"}
var floatingIPCRGVR = schema.GroupVersionResource{Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "floatingips"}

const unassignedTTL = 60 * time.Second

// TenantHandler serves the Tenant routes. Tenants are read straight from the
// cluster; the unassigned list and the assign call work on VPC tags.
type TenantHandler struct {
	vpcClient vpc.ExtendedClient
	dyn       dynamic.Interface
	own       dynamic.Interface // the BFF's own account; see WithOwn
	vpcID     string
	clusterID string
	now       func() time.Time

	mu         sync.Mutex
	cachedAt   time.Time
	cachedList []model.UnassignedResourceResponse
}

// NewTenantHandler creates the handler.
func NewTenantHandler(vpcClient vpc.ExtendedClient, dyn dynamic.Interface, vpcID, clusterID string) *TenantHandler {
	return &TenantHandler{vpcClient: vpcClient, dyn: dyn, vpcID: vpcID, clusterID: clusterID, now: time.Now}
}

// Serve routes /api/v1/tenants and everything under it.
func (h *TenantHandler) Serve(w http.ResponseWriter, r *http.Request) {
	if h.dyn == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/tenants"), "/")
	seg := []string{}
	if rest != "" {
		seg = strings.Split(rest, "/")
	}
	if ts := auth.TenantsFromContext(r.Context()); len(ts) > 0 {
		h.serveOwnTenants(w, r, ts, seg)
		return
	}
	switch {
	case len(seg) == 0 && r.Method == http.MethodGet:
		h.list(w, r)
	case len(seg) == 1 && seg[0] == "unassigned" && r.Method == http.MethodGet:
		h.unassigned(w, r)
	case len(seg) == 1 && r.Method == http.MethodGet:
		h.get(w, r, seg[0])
	case len(seg) == 2 && seg[1] == "assign" && r.Method == http.MethodPost:
		h.assign(w, r, seg[0])
	case len(seg) <= 2:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	default:
		WriteError(w, http.StatusNotFound, "not found", "NOT_FOUND")
	}
}

// serveOwnTenants answers a tenant user: only the tenants they belong to, and
// only what the gate learned about them. Another tenant answers 404, the same
// as a name that does not exist.
func (h *TenantHandler) serveOwnTenants(w http.ResponseWriter, r *http.Request, ts []auth.TenantAccess, seg []string) {
	if r.Method != http.MethodGet || len(seg) > 1 {
		WriteError(w, http.StatusNotFound, "not found", "NOT_FOUND")
		return
	}
	own := make([]model.TenantResponse, 0, len(ts))
	for _, t := range ts {
		resp := model.TenantResponse{Name: t.Name, Namespaces: t.Namespaces, Role: t.Role}
		h.addLimits(r, &resp)
		own = append(own, resp)
	}
	sort.Slice(own, func(i, j int) bool { return own[i].Name < own[j].Name })
	if len(seg) == 0 {
		WriteJSON(w, http.StatusOK, own)
		return
	}
	for _, t := range own {
		if t.Name == seg[0] {
			WriteJSON(w, http.StatusOK, model.TenantDetailResponse{TenantResponse: t, Untagged: []string{}, WouldRefuse: []string{}})
			return
		}
	}
	WriteError(w, http.StatusNotFound, "tenant not found", "TENANT_NOT_FOUND")
}

// WithOwn gives the handler the BFF's own account, which a tenant user's view of
// their quota and allow lists is read with: a tenant user has no right to read
// a Tenant themselves.
func (h *TenantHandler) WithOwn(own dynamic.Interface) *TenantHandler {
	h.own = own
	return h
}

// addLimits adds what a tenant user needs to fill in a form: the networks and
// security groups the tenant may use, its quota and what it uses now. The
// account's headroom, the conditions (which can name other tenants), the
// tenant's other allow lists and its dry-run flag are left out. If the Tenant
// cannot be read the response stays as it is.
func (h *TenantHandler) addLimits(r *http.Request, resp *model.TenantResponse) {
	if h.own == nil {
		return
	}
	u, err := h.own.Resource(tenantGVR).Get(r.Context(), resp.Name, metav1.GetOptions{})
	if err != nil {
		return
	}
	t, err := tenantFrom(u)
	if err != nil {
		return
	}
	resp.Allow = v1alpha1.TenantAllow{
		Networks:         t.Spec.Allow.Networks,
		SharedNetworks:   t.Spec.Allow.SharedNetworks,
		SecurityGroupIDs: t.Spec.Allow.SecurityGroupIDs,
	}
	resp.Quota, resp.Used = t.Spec.Quota, t.Status.Used
}

func tenantFrom(u *unstructured.Unstructured) (*v1alpha1.Tenant, error) {
	var t v1alpha1.Tenant
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

func tenantToResponse(t *v1alpha1.Tenant) model.TenantResponse {
	conds := make([]model.TenantConditionResponse, 0, len(t.Status.Conditions))
	for _, c := range t.Status.Conditions {
		conds = append(conds, model.TenantConditionResponse{Type: c.Type, Status: string(c.Status), Reason: c.Reason, Message: c.Message})
	}
	return model.TenantResponse{
		Name: t.Name, Namespaces: t.Spec.Namespaces, Allow: t.Spec.Allow, Quota: t.Spec.Quota,
		Used: t.Status.Used, Headroom: t.Status.Headroom, Conditions: conds, DryRun: t.Spec.DryRun,
	}
}

func (h *TenantHandler) listTenants(ctx context.Context) ([]v1alpha1.Tenant, error) {
	list, err := h.dyn.Resource(tenantGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]v1alpha1.Tenant, 0, len(list.Items))
	for i := range list.Items {
		t, err := tenantFrom(&list.Items[i])
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (h *TenantHandler) getTenant(ctx context.Context, name string) (*v1alpha1.Tenant, error) {
	u, err := h.dyn.Resource(tenantGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return tenantFrom(u)
}

func (h *TenantHandler) list(w http.ResponseWriter, r *http.Request) {
	tenants, err := h.listTenants(r.Context())
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list tenants", "LIST_FAILED")
		return
	}
	out := make([]model.TenantResponse, 0, len(tenants))
	for i := range tenants {
		out = append(out, tenantToResponse(&tenants[i]))
	}
	WriteJSON(w, http.StatusOK, out)
}

func (h *TenantHandler) get(w http.ResponseWriter, r *http.Request, name string) {
	t, err := h.getTenant(r.Context(), name)
	if apierrors.IsNotFound(err) {
		WriteError(w, http.StatusNotFound, "tenant not found", "TENANT_NOT_FOUND")
		return
	}
	if err != nil {
		writeK8sFailure(w, r, err, "failed to get tenant", "GET_FAILED")
		return
	}
	resp := model.TenantDetailResponse{TenantResponse: tenantToResponse(t), Untagged: t.Status.Untagged, WouldRefuse: t.Status.WouldRefuse}
	if resp.Untagged == nil {
		resp.Untagged = []string{}
	}
	if resp.WouldRefuse == nil {
		resp.WouldRefuse = []string{}
	}
	WriteJSON(w, http.StatusOK, resp)
}

// referencedAddresses returns the floating IP and range IDs that a custom
// resource already owns, so they are not offered for assignment.
func (h *TenantHandler) referencedAddresses(ctx context.Context) (map[string]bool, error) {
	ref := map[string]bool{}
	fips, err := h.dyn.Resource(floatingIPCRGVR).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, f := range fips.Items {
		if id, _, _ := unstructured.NestedString(f.Object, "status", "fipID"); id != "" {
			ref[id] = true
		}
	}
	gws, err := h.dyn.Resource(vpcNetworkGatewayGVR).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, g := range gws.Items {
		for _, key := range []string{"floatingIPID", "publicAddressRangeID"} {
			if id, _, _ := unstructured.NestedString(g.Object, "status", key); id != "" {
				ref[id] = true
			}
		}
	}
	return ref, nil
}

func (h *TenantHandler) unassigned(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cachedList != nil && h.now().Sub(h.cachedAt) < unassignedTTL {
		WriteJSON(w, http.StatusOK, h.cachedList)
		return
	}
	list, err := h.buildUnassigned(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to build the unassigned list", "error", err)
		WriteError(w, http.StatusBadGateway, "failed to list unassigned addresses", "UNASSIGNED_FAILED")
		return
	}
	h.cachedList, h.cachedAt = list, h.now()
	WriteJSON(w, http.StatusOK, list)
}

func (h *TenantHandler) buildUnassigned(ctx context.Context) ([]model.UnassignedResourceResponse, error) {
	tenants, err := h.listTenants(ctx)
	if err != nil {
		return nil, err
	}
	exists := map[string]bool{}
	for _, t := range tenants {
		exists[t.Name] = true
	}
	referenced, err := h.referencedAddresses(ctx)
	if err != nil {
		return nil, err
	}
	out := []model.UnassignedResourceResponse{}
	// consider adds the address if it is ours, not made by a custom resource,
	// and has no live tenant.
	consider := func(kind, id, name, crn, address string) error {
		if referenced[id] {
			return nil
		}
		tags, err := h.vpcClient.ListAttachedTags(ctx, crn)
		if err != nil {
			return err
		}
		if !vpc.HasClusterTag(tags, h.clusterID) && !vpc.HasGeneratedName(name, h.clusterID) {
			return nil
		}
		owner, err := vpc.TenantOf(tags)
		if err != nil {
			return nil // two tenant tags: nobody may act on it, so it is not offered
		}
		item := model.UnassignedResourceResponse{Kind: kind, ID: id, Name: name, Address: address}
		switch {
		case owner == "":
		case exists[owner]:
			return nil
		default:
			item.Orphaned, item.FormerTenant = true, owner
		}
		out = append(out, item)
		return nil
	}
	fips, err := h.vpcClient.ListFloatingIPs(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range fips {
		if err := consider("floatingIP", f.ID, f.Name, f.CRN, f.Address); err != nil {
			return nil, err
		}
	}
	pars, err := h.vpcClient.ListPublicAddressRanges(ctx, h.vpcID)
	if err != nil {
		return nil, err
	}
	for _, p := range pars {
		if err := consider("publicAddressRange", p.ID, p.Name, p.CRN, p.CIDR); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (h *TenantHandler) assign(w http.ResponseWriter, r *http.Request, name string) {
	var req model.AssignTenantRequest
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}
	if req.Kind != "floatingIP" && req.Kind != "publicAddressRange" {
		WriteError(w, http.StatusBadRequest, `kind must be "floatingIP" or "publicAddressRange"`, "INVALID_REQUEST")
		return
	}
	ctx := r.Context()
	if _, err := h.getTenant(ctx, name); apierrors.IsNotFound(err) {
		WriteError(w, http.StatusNotFound, "tenant not found", "TENANT_NOT_FOUND")
		return
	} else if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to get tenant", "GET_FAILED")
		return
	}
	resName, crn, ok := h.lookup(ctx, req.Kind, req.ID)
	if !ok {
		WriteError(w, http.StatusNotFound, "address not found", "ADDRESS_NOT_FOUND")
		return
	}
	ours, err := vpc.IsOurs(ctx, h.vpcClient, resName, crn, h.clusterID)
	if err != nil {
		WriteError(w, http.StatusBadGateway, "failed to check ownership", "OWNERSHIP_CHECK_FAILED")
		return
	}
	if !ours {
		WriteError(w, http.StatusNotFound, "address not found", "ADDRESS_NOT_FOUND")
		return
	}
	tags, err := h.vpcClient.ListAttachedTags(ctx, crn)
	if err != nil {
		WriteError(w, http.StatusBadGateway, "failed to read tags", "TAG_READ_FAILED")
		return
	}
	owner, terr := vpc.TenantOf(tags)
	switch {
	case errors.Is(terr, vpc.ErrTwoTenantTags):
		WriteError(w, http.StatusConflict, "address carries tags for more than one tenant", "ALREADY_ASSIGNED")
		return
	case owner == strings.TrimPrefix(vpc.TenantTag(name), vpc.TagTenantPrefix):
		w.WriteHeader(http.StatusNoContent) // already this tenant's
		return
	case owner != "":
		if _, err := h.getTenant(ctx, owner); err == nil {
			WriteError(w, http.StatusConflict, "address already belongs to tenant "+owner, "ALREADY_ASSIGNED")
			return
		} else if !apierrors.IsNotFound(err) {
			WriteError(w, http.StatusInternalServerError, "failed to get tenant", "GET_FAILED")
			return
		}
		// The former tenant is gone: release the address so this tenant can claim it.
		if err := h.vpcClient.DetachTenantTag(ctx, crn, owner); err != nil {
			slog.ErrorContext(ctx, "failed to release orphaned address", "id", req.ID, "former", owner, "error", err)
			WriteError(w, http.StatusBadGateway, "failed to release address from former tenant", "TAG_FAILED")
			return
		}
	}
	if err := h.vpcClient.AttachTags(ctx, crn, []string{vpc.TenantTag(name)}); err != nil {
		slog.ErrorContext(ctx, "failed to tag address for tenant", "id", req.ID, "tenant", name, "error", err)
		WriteError(w, http.StatusBadGateway, "failed to tag address", "TAG_FAILED")
		return
	}
	h.mu.Lock()
	h.cachedList = nil
	h.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// lookup finds the name and CRN of a floating IP or range in the cluster VPC.
func (h *TenantHandler) lookup(ctx context.Context, kind, id string) (name, crn string, ok bool) {
	if kind == "floatingIP" {
		f, err := h.vpcClient.GetFloatingIP(ctx, id)
		if err != nil || f == nil {
			return "", "", false
		}
		return f.Name, f.CRN, true
	}
	p, err := h.vpcClient.GetPublicAddressRange(ctx, id)
	if err != nil || p == nil || p.VPCID != h.vpcID {
		return "", "", false
	}
	return p.Name, p.CRN, true
}

// checkTenantChoice returns "" when name is a Tenant that exists and is not in
// conflict, and otherwise a message for a 400. A tenant that cannot be looked
// up is refused, not ignored: the caller asked for a tag it cannot vouch for.
func checkTenantChoice(ctx context.Context, dyn dynamic.Interface, name string) string {
	if dyn == nil {
		return "tenants are not available"
	}
	u, err := dyn.Resource(tenantGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "tenant " + name + " does not exist"
	}
	if err != nil {
		return "tenant " + name + " could not be checked"
	}
	t, err := tenantFrom(u)
	if err != nil {
		return "tenant " + name + " could not be read"
	}
	for _, c := range t.Status.Conditions {
		if c.Type == "Conflict" && c.Status == metav1.ConditionTrue {
			return "tenant " + name + " is in conflict: " + c.Message
		}
	}
	return ""
}
