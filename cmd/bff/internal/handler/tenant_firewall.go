package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// maxTenantFirewallBody caps a group or policy request body.
const maxTenantFirewallBody = 1 << 20

// WithTenantWrites gives the handler the BFF's own account, which a tenant
// user's reads and writes of groups and policies go through: the cluster-scoped
// kinds are not the tenant user's to touch, so the BFF acts after it checks the
// caller. Writes are available only when on is true (the chart turns it on
// together with the admission policy that limits this account).
func (h *FirewallHandler) WithTenantWrites(own dynamic.Interface, on bool) *FirewallHandler {
	h.own, h.writes = own, on
	return h
}

// fwKind describes the two kinds a tenant manages.
type fwKind struct {
	gvr  schema.GroupVersionResource
	kind string
}

var (
	kindGroup  = fwKind{workloadGroupGVR, "WorkloadGroup"}
	kindPolicy = fwKind{firewallPolicyGVR, "FirewallPolicy"}
)

// HandleGroup handles /api/v1/firewall/groups/{name}.
func (h *FirewallHandler) HandleGroup(w http.ResponseWriter, r *http.Request) {
	h.serveObject(w, r, kindGroup, strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/firewall/groups/"), "/"))
}

// HandlePolicies handles /api/v1/firewall/policies.
func (h *FirewallHandler) HandlePolicies(w http.ResponseWriter, r *http.Request) {
	h.serveObject(w, r, kindPolicy, "")
}

// HandlePolicy handles /api/v1/firewall/policies/{name}.
func (h *FirewallHandler) HandlePolicy(w http.ResponseWriter, r *http.Request) {
	h.serveObject(w, r, kindPolicy, strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/firewall/policies/"), "/"))
}

// serveObject serves the object routes. They are for tenant users; a platform
// admin writes these objects as before, with kubectl or from Git, and may list
// and read them here.
func (h *FirewallHandler) serveObject(w http.ResponseWriter, r *http.Request, k fwKind, name string) {
	if strings.Contains(name, "/") {
		h.fail(w, r, http.StatusNotFound, "not found", "NOT_FOUND")
		return
	}
	if !tenantUser(r.Context()) {
		if r.Method == http.MethodGet {
			h.platformRead(w, r, k, name)
			return
		}
		h.fail(w, r, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	if h.own == nil {
		h.fail(w, r, http.StatusServiceUnavailable, "tenant firewall is not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	switch {
	case r.Method == http.MethodGet && name == "":
		h.tenantList(w, r, k)
	case r.Method == http.MethodGet:
		h.tenantGet(w, r, k, name)
	case !h.writes:
		h.fail(w, r, http.StatusNotFound, "not found", "NOT_FOUND")
	case r.Method == http.MethodPost && name == "":
		h.tenantWrite(w, r, k, "")
	case r.Method == http.MethodPut && name != "":
		h.tenantWrite(w, r, k, name)
	case r.Method == http.MethodDelete && name != "":
		h.tenantDelete(w, r, k, name)
	default:
		h.fail(w, r, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

func tenantNames(ts []auth.TenantAccess) map[string]auth.TenantAccess {
	out := map[string]auth.TenantAccess{}
	for _, t := range ts {
		out[t.Name] = t
	}
	return out
}

func specTenantOf(o *unstructured.Unstructured) string {
	v, _, _ := unstructured.NestedString(o.Object, "spec", "tenant")
	return v
}

// tenantList lists the objects of the caller's tenants only.
func (h *FirewallHandler) tenantList(w http.ResponseWriter, r *http.Request, k fwKind) {
	mine := tenantNames(auth.TenantsFromContext(r.Context()))
	list, err := h.own.Resource(k.gvr).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		h.failK8s(w, r, err, "failed to load firewall state", "LIST_FAILED")
		return
	}
	items := []unstructured.Unstructured{}
	for _, o := range list.Items {
		if _, ok := mine[specTenantOf(&o)]; ok {
			items = append(items, o)
		}
	}
	h.reply(w, r, http.StatusOK, items)
}

// tenantGet reads one object. Another tenant's object, a platform object and a
// missing one all answer 404.
func (h *FirewallHandler) tenantGet(w http.ResponseWriter, r *http.Request, k fwKind, name string) {
	o, ok := h.ownObject(w, r, k, name)
	if !ok {
		return
	}
	h.reply(w, r, http.StatusOK, o.Object)
}

// ownObject reads an object with the BFF's account and returns it only if it
// belongs to one of the caller's tenants. It has already answered otherwise.
func (h *FirewallHandler) ownObject(w http.ResponseWriter, r *http.Request, k fwKind, name string) (*unstructured.Unstructured, bool) {
	o, err := h.own.Resource(k.gvr).Get(r.Context(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		h.fail(w, r, http.StatusNotFound, k.kind+" not found", "NOT_FOUND")
		return nil, false
	}
	if err != nil {
		h.failK8s(w, r, err, "failed to read "+k.kind, "GET_FAILED")
		return nil, false
	}
	if _, mine := tenantNames(auth.TenantsFromContext(r.Context()))[specTenantOf(o)]; !mine {
		h.fail(w, r, http.StatusNotFound, k.kind+" not found", "NOT_FOUND")
		return nil, false
	}
	return o, true
}

// adminOf answers 403 unless the caller is an admin of the tenant.
func (h *FirewallHandler) adminOf(w http.ResponseWriter, r *http.Request, tenantName string) bool {
	if t, ok := tenantNames(auth.TenantsFromContext(r.Context()))[tenantName]; !ok || t.Role != "admin" {
		h.fail(w, r, http.StatusForbidden, "you are not an admin of tenant "+tenantName, "FORBIDDEN")
		return false
	}
	return true
}

func (h *FirewallHandler) tenantDelete(w http.ResponseWriter, r *http.Request, k fwKind, name string) {
	o, ok := h.ownObject(w, r, k, name)
	if !ok || !h.adminOf(w, r, specTenantOf(o)) {
		return
	}
	if k.kind == "WorkloadGroup" {
		policies, err := listAs[v1alpha1.FirewallPolicy](r.Context(), h.own, firewallPolicyGVR)
		if err != nil {
			h.failK8s(w, r, err, "failed to load firewall state", "LIST_FAILED")
			return
		}
		if named := policiesNaming(policies, name); len(named) > 0 {
			h.fail(w, r, http.StatusConflict, "the group is still used by "+describeOwners(r, named)+": change or delete "+pluralPolicy(named)+" first", "IN_USE")
			return
		}
	}
	if err := h.own.Resource(k.gvr).Delete(r.Context(), name, metav1.DeleteOptions{}); err != nil {
		h.failK8s(w, r, err, "failed to delete "+k.kind, "DELETE_FAILED")
		return
	}
	h.reply(w, r, http.StatusOK, map[string]string{"status": "deleted"})
}

// policiesNaming lists the policies that apply to a group or name it as a peer.
func policiesNaming(policies []v1alpha1.FirewallPolicy, group string) []v1alpha1.FirewallPolicy {
	var out []v1alpha1.FirewallPolicy
	for _, p := range policies {
		named := false
		for _, g := range p.Spec.AppliedTo {
			named = named || g == group
		}
		for _, r := range p.Spec.Rules {
			for _, peer := range r.Peers {
				named = named || peer.Group == group
			}
		}
		if named {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// describeOwners says which policies there are without naming one that is not
// the caller's: a policy of one of the caller's tenants is named; the platform's
// are "a platform policy" and any other tenant's are "a policy you cannot see".
func describeOwners(r *http.Request, ps []v1alpha1.FirewallPolicy) string {
	mine := tenantNames(auth.TenantsFromContext(r.Context()))
	var names []string
	platform, hidden := false, false
	for _, p := range ps {
		switch _, ok := mine[p.Spec.Tenant]; {
		case ok:
			names = append(names, "policy "+p.Name)
		case p.Spec.Tenant == "":
			platform = true
		default:
			hidden = true
		}
	}
	if platform {
		names = append(names, "a platform policy")
	}
	if hidden {
		names = append(names, "a policy you cannot see")
	}
	return strings.Join(names, ", ")
}

func pluralPolicy(ps []v1alpha1.FirewallPolicy) string {
	if len(ps) == 1 {
		return "that policy"
	}
	return "those policies"
}

// msgGroupNotYours is the one answer for a group that does not exist, that
// belongs to another tenant, or that is the platform's: a tenant user cannot
// tell these apart.
const msgGroupNotYours = "the policy names a group that does not exist or is not yours"

// scrubber knows which policies and groups belong to the caller's tenants. It
// fails closed: a name it does not know is hidden.
type scrubber struct{ policies, groups map[string]bool }

var (
	policyInText = regexp.MustCompile(`(the )?(older |newer |platform )?policy "([^"]*)"`)
	groupInText  = regexp.MustCompile(`the group "([^"]*)"(, which [^;:]*)?`)
)

// scrubWith rewrites text so it never names or hints at an object that is not
// the caller's: another principal's policy becomes "a policy you cannot see" (the
// platform's, "a platform policy"), and a group that is not the caller's reads
// as one that does not exist.
func scrubWith(s scrubber, msg string) string {
	msg = policyInText.ReplaceAllStringFunc(msg, func(m string) string {
		sub := policyInText.FindStringSubmatch(m)
		switch {
		case s.policies[sub[3]]:
			return m
		case sub[2] == "platform ":
			return "a platform policy"
		}
		return "a policy you cannot see"
	})
	return groupInText.ReplaceAllStringFunc(msg, func(m string) string {
		if s.groups[groupInText.FindStringSubmatch(m)[1]] {
			return m
		}
		return "a group that does not exist or is not yours"
	})
}

// scrubberFor builds the scrubber of a request from the objects of its tenants.
func scrubberFor(r *http.Request, groups []v1alpha1.WorkloadGroup, policies []v1alpha1.FirewallPolicy) scrubber {
	mine := tenantNames(auth.TenantsFromContext(r.Context()))
	s := scrubber{policies: map[string]bool{}, groups: map[string]bool{}}
	for _, g := range groups {
		if _, ok := mine[g.Spec.Tenant]; ok {
			s.groups[g.Name] = true
		}
	}
	for _, p := range policies {
		if _, ok := mine[p.Spec.Tenant]; ok {
			s.policies[p.Name] = true
		}
	}
	return s
}

// ownScrubber reads the groups and policies with the BFF's account and builds
// the caller's scrubber.
func (h *FirewallHandler) ownScrubber(r *http.Request) (scrubber, error) {
	groups, err := listAs[v1alpha1.WorkloadGroup](r.Context(), h.own, workloadGroupGVR)
	if err != nil {
		return scrubber{}, err
	}
	policies, err := listAs[v1alpha1.FirewallPolicy](r.Context(), h.own, firewallPolicyGVR)
	if err != nil {
		return scrubber{}, err
	}
	return scrubberFor(r, groups, policies), nil
}

// tenantWrite creates (name == "") or replaces a group or policy. The tenant is
// read from the caller's token, never from the body, and the object is rebuilt
// from the name and the spec alone. The same checks the operator makes are run
// first, so a request that would be Invalid is refused with the reason and
// nothing is written.
func (h *FirewallHandler) tenantWrite(w http.ResponseWriter, r *http.Request, k fwKind, name string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxTenantFirewallBody)
	var body struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec map[string]interface{} `json:"spec"`
	}
	if err := ReadJSON(r, &body); err != nil {
		h.failBody(w, r, err)
		return
	}
	if name != "" && body.Metadata.Name != name {
		h.fail(w, r, http.StatusBadRequest, "the body names a different object than the path", "INVALID_REQUEST")
		return
	}
	name = body.Metadata.Name

	var existing *unstructured.Unstructured
	var tenantName string
	if r.Method == http.MethodPut {
		var ok bool
		if existing, ok = h.ownObject(w, r, k, name); !ok {
			return
		}
		tenantName = specTenantOf(existing)
	} else {
		var ok bool
		if tenantName, ok = h.chooseTenant(w, r); !ok {
			return
		}
	}
	if !h.adminOf(w, r, tenantName) {
		return
	}
	if !validName(name) || !strings.HasPrefix(name, tenantName+"--") {
		h.fail(w, r, http.StatusBadRequest, fmt.Sprintf("the name must start with %q", tenantName+"--"), "INVALID_REQUEST")
		return
	}
	if body.Spec == nil {
		body.Spec = map[string]interface{}{}
	}
	body.Spec["tenant"] = tenantName
	if strings.Contains(tenantName, "--") {
		h.fail(w, r, http.StatusBadRequest, "a tenant name with two dashes cannot own firewall objects: the name prefix would be ambiguous", "INVALID_REQUEST")
		return
	}
	// An update starts from the object as it is and replaces the spec alone, so
	// finalizers, labels, annotations and owner references are kept.
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": k.kind,
		"metadata": map[string]interface{}{"name": name},
		"spec":     body.Spec,
	}}
	if existing != nil {
		if existing.GetDeletionTimestamp() != nil {
			h.fail(w, r, http.StatusConflict, k.kind+" is being deleted", "CONFLICT")
			return
		}
		obj = existing.DeepCopy()
		obj.Object["spec"] = body.Spec
		delete(obj.Object, "status")
	}

	if msg, err := h.refusal(r, k, obj); err != nil {
		h.failK8s(w, r, err, "failed to load firewall state", "LIST_FAILED")
		return
	} else if msg != "" {
		h.fail(w, r, http.StatusUnprocessableEntity, msg, "INVALID")
		return
	}

	res := h.own.Resource(k.gvr)
	var saved *unstructured.Unstructured
	var err error
	if existing != nil {
		saved, err = res.Update(r.Context(), obj, metav1.UpdateOptions{})
	} else {
		saved, err = res.Create(r.Context(), obj, metav1.CreateOptions{})
	}
	if err != nil {
		h.failK8s(w, r, err, "failed to save "+k.kind, "SAVE_FAILED")
		return
	}
	status := http.StatusOK
	if existing == nil {
		status = http.StatusCreated
	}
	h.reply(w, r, status, saved.Object)
}

// chooseTenant picks the tenant a new object belongs to: the one tenant the
// caller belongs to, or the one named by ?tenant= among those the caller holds.
// A name the token does not hold answers 404, like a tenant that does not exist.
func (h *FirewallHandler) chooseTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	ts := auth.TenantsFromContext(r.Context())
	if want := r.URL.Query().Get("tenant"); want != "" {
		if _, ok := tenantNames(ts)[want]; !ok {
			h.fail(w, r, http.StatusNotFound, "tenant not found", "NOT_FOUND")
			return "", false
		}
		return want, true
	}
	if len(ts) == 1 {
		return ts[0].Name, true
	}
	h.fail(w, r, http.StatusBadRequest, "you belong to more than one tenant: say which with ?tenant=", "INVALID_REQUEST")
	return "", false
}

// refusal runs the operator's checks on the object as it would be saved, with
// everything else as it is in the cluster. It returns why the object would be
// Invalid, or "".
func (h *FirewallHandler) refusal(r *http.Request, k fwKind, obj *unstructured.Unstructured) (string, error) {
	ctx := r.Context()
	tenants, err := listAs[v1alpha1.Tenant](ctx, h.own, tenantGVR)
	if err != nil {
		return "", err
	}
	groups, err := listAs[v1alpha1.WorkloadGroup](ctx, h.own, workloadGroupGVR)
	if err != nil {
		return "", err
	}
	policies, err := listAs[v1alpha1.FirewallPolicy](ctx, h.own, firewallPolicyGVR)
	if err != nil {
		return "", err
	}
	sc := scrubberFor(r, groups, policies)
	switch k.kind {
	case "WorkloadGroup":
		var cand v1alpha1.WorkloadGroup
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &cand); err != nil {
			return "the group is not valid: " + err.Error(), nil
		}
		before := firewall.NewPlanFor(groups, policies, nil, firewall.CheckTenants(groups, policies, tenants))
		groups = replaceByName(groups, cand, func(g v1alpha1.WorkloadGroup) string { return g.Name })
		plan := firewall.NewPlanFor(groups, policies, nil, firewall.CheckTenants(groups, policies, tenants))
		if r, ok := plan.Resolved[cand.Name]; ok && r.Invalid != nil {
			return scrubWith(sc, r.Invalid.Error()), nil
		}
		// The change must not break a policy that works now. Only the caller's
		// own policies are named, with their reasons.
		mine := tenantNames(auth.TenantsFromContext(ctx))
		for _, p := range policies {
			_, own := mine[p.Spec.Tenant]
			who := "a policy you cannot see"
			if p.Spec.Tenant == "" {
				who = "a platform policy"
			} else if own {
				who = "policy " + p.Name
			}
			if before.Invalid[p.Name] == nil && plan.Invalid[p.Name] != nil {
				if own {
					return scrubWith(sc, fmt.Sprintf("%s would become invalid: %v", who, plan.Invalid[p.Name])), nil
				}
				return who + " would become invalid", nil
			}
			if _, was := before.Conflicts[p.Name]; !was {
				if _, now := plan.Conflicts[p.Name]; now {
					return who + " would be in conflict", nil
				}
			}
		}
	default:
		var cand v1alpha1.FirewallPolicy
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &cand); err != nil {
			return "the policy is not valid: " + err.Error(), nil
		}
		// First, always: every group the policy names must be one of the
		// caller's. A group that does not exist, that is another tenant's and
		// that is the platform's all get this one answer, whatever else is wrong.
		if !namesOnlyGroups(cand, sc.groups) {
			return msgGroupNotYours, nil
		}
		policies = replaceByName(policies, cand, func(p v1alpha1.FirewallPolicy) string { return p.Name })
		plan := firewall.NewPlanFor(groups, policies, nil, firewall.CheckTenants(groups, policies, tenants))
		if err := plan.Invalid[cand.Name]; err != nil {
			return scrubWith(sc, err.Error()), nil
		}
		if why, dropped := plan.Conflicts[cand.Name]; dropped {
			return scrubWith(sc, why), nil
		}
	}
	return "", nil
}

// namesOnlyGroups reports whether every group a policy applies to or names as a
// peer is in the set.
func namesOnlyGroups(p v1alpha1.FirewallPolicy, ok map[string]bool) bool {
	for _, g := range p.Spec.AppliedTo {
		if !ok[g] {
			return false
		}
	}
	for _, r := range p.Spec.Rules {
		for _, peer := range r.Peers {
			if peer.Group != "" && !ok[peer.Group] {
				return false
			}
		}
	}
	return true
}

func replaceByName[T any](list []T, cand T, name func(T) string) []T {
	out := make([]T, 0, len(list)+1)
	for _, x := range list {
		if name(x) != name(cand) {
			out = append(out, x)
		}
	}
	return append(out, cand)
}

// tenantRules answers GET /api/v1/firewall/rules for a tenant user: the rules of
// their own tenants' policies, in the order they run, with the problems found.
// The plan is worked out over everything so that a tenant policy is judged
// where it sits among the others, and only the caller's rows are returned.
func (h *FirewallHandler) tenantRules(w http.ResponseWriter, r *http.Request) {
	if h.own == nil {
		h.fail(w, r, http.StatusServiceUnavailable, "tenant firewall is not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	ctx := r.Context()
	mine := tenantNames(auth.TenantsFromContext(ctx))
	tenants, err := listAs[v1alpha1.Tenant](ctx, h.own, tenantGVR)
	if err != nil {
		h.failK8s(w, r, err, "failed to load firewall state", "LIST_FAILED")
		return
	}
	groups, err := listAs[v1alpha1.WorkloadGroup](ctx, h.own, workloadGroupGVR)
	if err != nil {
		h.failK8s(w, r, err, "failed to load firewall state", "LIST_FAILED")
		return
	}
	policies, err := listAs[v1alpha1.FirewallPolicy](ctx, h.own, firewallPolicyGVR)
	if err != nil {
		h.failK8s(w, r, err, "failed to load firewall state", "LIST_FAILED")
		return
	}
	plan := firewall.NewPlanFor(groups, policies, nil, firewall.CheckTenants(groups, policies, tenants))
	sc := scrubberFor(r, groups, policies)
	ownPolicy := map[string]bool{}
	for _, p := range policies {
		if _, ok := mine[p.Spec.Tenant]; ok {
			ownPolicy[p.Name] = true
		}
	}
	rows := []ruleRowWithKinds{}
	for _, row := range withKinds(firewall.Rows(plan, policies), nil) {
		if ownPolicy[row.Policy] {
			row.Problem = scrubWith(sc, row.Problem)
			rows = append(rows, row)
		}
	}
	problems := []FirewallProblem{}
	for _, p := range planProblems(plan) {
		if ownPolicy[p.Policy] {
			p.Reason = scrubWith(sc, p.Reason)
			problems = append(problems, p)
		}
	}
	sort.Slice(problems, func(i, j int) bool { return problems[i].Policy < problems[j].Policy })
	h.reply(w, r, http.StatusOK, map[string]interface{}{"rows": rows, "gateway": []GatewayRuleRow{}, "problems": problems})
}

// The central path for everything a tenant user is sent. Nothing in this file
// writes a response any other way (a test checks): reply and fail scrub every
// string with the caller's scrubber, and if the scrubber cannot be built they
// send nothing from the object or the message, never the raw text.

// reply sends a tenant user a JSON answer after scrubbing every string in it.
func (h *FirewallHandler) reply(w http.ResponseWriter, r *http.Request, status int, v interface{}) {
	sc, err := h.ownScrubber(r)
	if err != nil {
		WriteError(w, http.StatusServiceUnavailable, "the request could not be completed", "UNAVAILABLE")
		return
	}
	var tree interface{}
	b, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(b, &tree)
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "internal error", "INTERNAL")
		return
	}
	WriteJSON(w, status, scrubTree(sc, tree))
}

// fail sends a tenant user an error after scrubbing its message.
func (h *FirewallHandler) fail(w http.ResponseWriter, r *http.Request, status int, msg, code string) {
	if sc, err := h.ownScrubber(r); err == nil {
		msg = scrubWith(sc, msg)
	} else {
		msg = "the request could not be completed"
	}
	WriteError(w, status, msg, code)
}

// failBody answers a body that could not be read.
func (h *FirewallHandler) failBody(w http.ResponseWriter, r *http.Request, err error) {
	h.fail(w, r, http.StatusBadRequest, "invalid request body: "+err.Error(), "INVALID_REQUEST")
}

// failK8s answers a failed read or write of the cluster with fixed wording,
// as writeK8sFailure does.
func (h *FirewallHandler) failK8s(w http.ResponseWriter, r *http.Request, err error, msg, code string) {
	slog.ErrorContext(r.Context(), msg, "method", r.Method, "path", r.URL.Path, "error", err)
	switch {
	case apierrors.IsForbidden(err):
		h.fail(w, r, http.StatusForbidden, "you do not have the right to do this", "FORBIDDEN")
	case apierrors.IsUnauthorized(err):
		h.fail(w, r, http.StatusUnauthorized, "unauthorized", "UNAUTHORIZED")
	case apierrors.IsNotFound(err):
		h.fail(w, r, http.StatusNotFound, "not found", "NOT_FOUND")
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		h.fail(w, r, http.StatusConflict, "the object changed or already exists: read it again and retry", "CONFLICT")
	default:
		h.fail(w, r, http.StatusInternalServerError, msg, code)
	}
}

// scrubTree scrubs every string in a decoded JSON tree.
func scrubTree(s scrubber, v interface{}) interface{} {
	switch t := v.(type) {
	case string:
		return scrubWith(s, t)
	case []interface{}:
		for i := range t {
			t[i] = scrubTree(s, t[i])
		}
		return t
	case map[string]interface{}:
		for k := range t {
			t[k] = scrubTree(s, t[k])
		}
		return t
	}
	return v
}
