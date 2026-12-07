package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	authzv1 "k8s.io/api/authorization/v1"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// vpcSiteVPNGVR is the GVR for VPCSiteVPN CRs.
var vpcSiteVPNGVR = schema.GroupVersionResource{
	Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "vpcsitevpns",
}

// SiteVPNHandler reads, creates and deletes VPCSiteVPN CRs through the dynamic
// client. Keys and certificates are never accepted or returned: a connection names a
// Secret with pskRef, certRef or peerCARef and the operator reads the Secret. The BFF acts with its
// own identity, so before it accepts a Secret name it asks the cluster whether the
// caller may read that Secret.
type SiteVPNHandler struct {
	dynClient dynamic.Interface
	k8sClient kubernetes.Interface
}

// NewSiteVPNHandler creates a new handler.
func NewSiteVPNHandler(dynClient dynamic.Interface, k8sClient kubernetes.Interface) *SiteVPNHandler {
	return &SiteVPNHandler{dynClient: dynClient, k8sClient: k8sClient}
}

// HandleSiteVPNs handles /api/v1/site-vpns: GET lists, POST creates.
func (h *SiteVPNHandler) HandleSiteVPNs(w http.ResponseWriter, r *http.Request) {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.list(w, r)
	case http.MethodPost:
		h.create(w, r)
	default:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

// HandleSiteVPN handles /api/v1/site-vpns/{name} (GET, DELETE) and
// /api/v1/site-vpns/{name}/connections/{conn}/enabled (PUT).
func (h *SiteVPNHandler) HandleSiteVPN(w http.ResponseWriter, r *http.Request) {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	seg := pathSegments(r.URL.Path, "/api/v1/site-vpns/")
	ns := r.URL.Query().Get("namespace")
	if len(seg) == 0 || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}
	name := seg[0]

	switch {
	case len(seg) == 1 && r.Method == http.MethodGet:
		h.get(w, r, ns, name)
	case len(seg) == 1 && r.Method == http.MethodDelete:
		h.delete(w, r, ns, name)
	case len(seg) == 4 && seg[1] == "connections" && seg[3] == "enabled" && r.Method == http.MethodPut:
		h.setEnabled(w, r, ns, name, seg[2])
	default:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

func (h *SiteVPNHandler) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	list, err := DynFor(ctx, h.dynClient).Resource(vpcSiteVPNGVR).Namespace(r.URL.Query().Get("namespace")).List(ctx, metav1.ListOptions{})
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list site VPNs", "LIST_FAILED")
		return
	}
	for i := range list.Items {
		redactSecrets(&list.Items[i])
	}
	WriteJSON(w, http.StatusOK, list.Items)
}

func (h *SiteVPNHandler) get(w http.ResponseWriter, r *http.Request, ns, name string) {
	obj, err := DynFor(r.Context(), h.dynClient).Resource(vpcSiteVPNGVR).Namespace(ns).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("site VPN %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	redactSecrets(obj)
	WriteJSON(w, http.StatusOK, obj)
}

func (h *SiteVPNHandler) create(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := ReadJSON(r, &body); err != nil {
		writeBadBody(w, err)
		return
	}
	obj := &unstructured.Unstructured{Object: body}
	if msg := checkSiteVPNBody(obj); msg != "" {
		WriteError(w, http.StatusBadRequest, msg, "INVALID_REQUEST")
		return
	}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: vpcSiteVPNGVR.Group, Version: vpcSiteVPNGVR.Version, Kind: "VPCSiteVPN"})
	ns := obj.GetNamespace()
	if ns == "" {
		ns = r.URL.Query().Get("namespace")
	}
	if ns == "" {
		WriteError(w, http.StatusBadRequest, "namespace is required", "MISSING_PARAMS")
		return
	}
	obj.SetNamespace(ns)
	if status, code, msg := h.checkSecretAccess(r, obj, ns); status != 0 {
		WriteError(w, status, msg, code)
		return
	}

	created, err := DynFor(r.Context(), h.dynClient).Resource(vpcSiteVPNGVR).Namespace(ns).Create(r.Context(), obj, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to create VPCSiteVPN", "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to create site VPN: %s", k8sErrorMessage(err)), code)
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

func (h *SiteVPNHandler) delete(w http.ResponseWriter, r *http.Request, ns, name string) {
	if err := DynFor(r.Context(), h.dynClient).Resource(vpcSiteVPNGVR).Namespace(ns).Delete(r.Context(), name, metav1.DeleteOptions{}); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete VPCSiteVPN", "name", name, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to delete site VPN %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// setEnabled switches one connection on or off. The patch tests the
// connection's name at its index first, so a list that changed since the read
// is refused rather than patched in the wrong place.
func (h *SiteVPNHandler) setEnabled(w http.ResponseWriter, r *http.Request, ns, name, conn string) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := ReadJSON(r, &body); err != nil || body.Enabled == nil {
		WriteError(w, http.StatusBadRequest, `the body must be {"enabled": true|false}`, "INVALID_REQUEST")
		return
	}
	ctx := r.Context()
	res := DynFor(r.Context(), h.dynClient).Resource(vpcSiteVPNGVR).Namespace(ns)
	obj, err := res.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("site VPN %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	conns, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	idx := -1
	for i, c := range conns {
		if m, ok := c.(map[string]interface{}); ok && m["name"] == conn {
			idx = i
		}
	}
	if idx < 0 {
		WriteError(w, http.StatusNotFound, fmt.Sprintf("site VPN %q has no connection %q", name, conn), "NOT_FOUND")
		return
	}

	base := fmt.Sprintf("/spec/connections/%d", idx)
	patch, err := json.Marshal([]map[string]interface{}{
		{"op": "test", "path": base + "/name", "value": conn},
		{"op": "add", "path": base + "/enabled", "value": *body.Enabled},
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to build the update", "UPDATE_FAILED")
		return
	}
	updated, err := res.Patch(ctx, name, types.JSONPatchType, patch, metav1.PatchOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "failed to switch a connection", "vpn", name, "connection", conn, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to update site VPN %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	redactSecrets(updated)
	WriteJSON(w, http.StatusOK, updated)
}

// checkSecretAccess asks the cluster whether the caller may read every Secret
// the connections name. It returns a zero status when all of them may be read.
// It fails closed: no caller, no cluster client, or a failed review all refuse.
func (h *SiteVPNHandler) checkSecretAccess(r *http.Request, obj *unstructured.Unstructured, ns string) (int, string, string) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		return http.StatusUnauthorized, "UNAUTHORIZED", "the caller is not identified"
	}
	if h.k8sClient == nil {
		return http.StatusServiceUnavailable, "CLIENT_NOT_CONFIGURED", "cannot check access to Secrets: cluster client not configured"
	}
	for _, name := range secretNames(obj) {
		result, err := h.k8sClient.AuthorizationV1().SubjectAccessReviews().Create(r.Context(), &authzv1.SubjectAccessReview{
			Spec: authzv1.SubjectAccessReviewSpec{
				User:   user.Name,
				Groups: user.Groups,
				ResourceAttributes: &authzv1.ResourceAttributes{
					Namespace: ns, Verb: "get", Resource: "secrets", Name: name,
				},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			slog.ErrorContext(r.Context(), "secret access review failed", "error", err)
			return http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE", "cannot check access to Secret " + fmt.Sprintf("%q", name)
		}
		if !result.Status.Allowed {
			return http.StatusForbidden, "FORBIDDEN", fmt.Sprintf("you may not read Secret %q in namespace %q, so it cannot be used by a VPN", name, ns)
		}
	}
	return 0, "", ""
}

// secretNames lists the Secrets the connections name (pskRef, certRef and
// peerCARef), each once, in the order they first appear.
func secretNames(obj *unstructured.Unstructured) []string {
	conns, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for _, c := range conns {
		m, _ := c.(map[string]interface{})
		ref, _ := m["pskRef"].(map[string]interface{})
		pskName, _ := ref["name"].(string)
		add(pskName)
		certRef, _ := m["certRef"].(string)
		add(certRef)
		caRef, _ := m["peerCARef"].(string)
		add(caRef)
	}
	return names
}

// secretField reports whether a connection field is named like key material.
// pskRef, certRef and peerCARef hold only the name of a Secret and are allowed.
func secretField(k string) bool {
	if k == "pskRef" || k == "certRef" || k == "peerCARef" {
		return false
	}
	lower := strings.ToLower(k)
	for _, word := range []string{"psk", "key", "cert", "private"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

// checkSiteVPNBody returns what is wrong with a new VPCSiteVPN, or "". A key
// or certificate is only ever given as a reference to a Secret.
func checkSiteVPNBody(obj *unstructured.Unstructured) string {
	conns, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	for i, c := range conns {
		m, ok := c.(map[string]interface{})
		if !ok {
			return fmt.Sprintf("connection %d is not an object", i+1)
		}
		for k := range m {
			if secretField(k) {
				return fmt.Sprintf("connection %d: a key or certificate cannot be sent here; store it in a Secret and name it", i+1)
			}
		}
		certRef, _ := m["certRef"].(string)
		ref, hasPSK := m["pskRef"].(map[string]interface{})
		if !hasPSK && certRef == "" {
			return fmt.Sprintf("connection %d: it needs a pskRef or certRef", i+1)
		}
		if hasPSK {
			refName, _ := ref["name"].(string)
			refKey, _ := ref["key"].(string)
			if refName == "" || refKey == "" {
				return fmt.Sprintf("connection %d: pskRef needs the name of a Secret and a key", i+1)
			}
		}
	}
	return ""
}

// redactSecrets removes any key or certificate field from a VPCSiteVPN before
// it leaves the BFF. The CRD has none; this is a guard against one appearing.
func redactSecrets(obj *unstructured.Unstructured) {
	conns, found, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	if !found {
		return
	}
	for _, c := range conns {
		if m, ok := c.(map[string]interface{}); ok {
			for k := range m {
				if secretField(k) {
					delete(m, k)
				}
			}
		}
	}
	_ = unstructured.SetNestedSlice(obj.Object, conns, "spec", "connections")
}
