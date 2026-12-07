package handler

import (
	"fmt"
	"log/slog"
	"net/http"

	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// vpcSiteGVR is the GVR for the cluster-scoped VPCSite CRs.
var vpcSiteGVR = schema.GroupVersionResource{
	Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "vpcsites",
}

// SitesHandler reads VPCSite objects and activates or stands down a site. The
// BFF acts with its own identity, so before a change it asks the cluster
// whether the caller may update that VPCSite: the console admin role may not.
type SitesHandler struct {
	dynClient dynamic.Interface
	k8sClient kubernetes.Interface
}

// NewSitesHandler creates a new handler.
func NewSitesHandler(dynClient dynamic.Interface, k8sClient kubernetes.Interface) *SitesHandler {
	return &SitesHandler{dynClient: dynClient, k8sClient: k8sClient}
}

// HandleSites handles GET /api/v1/sites.
func (h *SitesHandler) HandleSites(w http.ResponseWriter, r *http.Request) {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	list, err := h.dynClient.Resource(vpcSiteGVR).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list sites", "LIST_FAILED")
		return
	}
	WriteJSON(w, http.StatusOK, list.Items)
}

// HandleSite handles GET /api/v1/sites/{name} and POST
// /api/v1/sites/{name}/activate and /deactivate.
func (h *SitesHandler) HandleSite(w http.ResponseWriter, r *http.Request) {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	seg := pathSegments(r.URL.Path, "/api/v1/sites/")
	if len(seg) == 0 {
		WriteError(w, http.StatusBadRequest, "a site name is required", "MISSING_PARAMS")
		return
	}
	switch {
	case len(seg) == 1 && r.Method == http.MethodGet:
		h.get(w, r, seg[0])
	case len(seg) == 2 && seg[1] == "activate" && r.Method == http.MethodPost:
		h.setState(w, r, seg[0], "Active")
	case len(seg) == 2 && seg[1] == "deactivate" && r.Method == http.MethodPost:
		h.setState(w, r, seg[0], "Standby")
	default:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

func (h *SitesHandler) get(w http.ResponseWriter, r *http.Request, name string) {
	obj, err := h.dynClient.Resource(vpcSiteGVR).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("site %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	WriteJSON(w, http.StatusOK, obj)
}

// setState sets spec.state and raises spec.epoch by one, in one update that
// carries the read resourceVersion, so two admins cannot raise it twice.
func (h *SitesHandler) setState(w http.ResponseWriter, r *http.Request, name, state string) {
	// Access comes first: a caller with no right to change sites hears that,
	// not a complaint about the name typed.
	if status, code, msg := h.mayUpdate(r, name); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if err := ReadJSON(r, &body); err != nil {
		writeBadBody(w, err)
		return
	}
	res := DynFor(r.Context(), h.dynClient).Resource(vpcSiteGVR)
	obj, err := res.Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("site %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	siteName, _, _ := unstructured.NestedString(obj.Object, "spec", "name")
	if body.Confirm != siteName {
		WriteError(w, http.StatusBadRequest, fmt.Sprintf("type the site name %s to confirm", siteName), "CONFIRM_MISMATCH")
		return
	}
	current, _, _ := unstructured.NestedString(obj.Object, "spec", "state")
	if current == state {
		WriteError(w, http.StatusConflict, fmt.Sprintf("site %s is already %s", siteName, state), "ALREADY_IN_STATE")
		return
	}
	epoch, _, _ := unstructured.NestedInt64(obj.Object, "spec", "epoch")
	if err := unstructured.SetNestedField(obj.Object, state, "spec", "state"); err != nil {
		WriteError(w, http.StatusInternalServerError, "cannot set the state", "UPDATE_FAILED")
		return
	}
	if err := unstructured.SetNestedField(obj.Object, epoch+1, "spec", "epoch"); err != nil {
		WriteError(w, http.StatusInternalServerError, "cannot raise the epoch", "UPDATE_FAILED")
		return
	}
	updated, err := res.Update(r.Context(), obj, metav1.UpdateOptions{})
	if err != nil {
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("site %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	user := auth.GetUserFromContext(r.Context())
	slog.InfoContext(r.Context(), "site state changed", "site", siteName, "state", state, "epoch", epoch+1, "user", user.Name)
	WriteJSON(w, http.StatusOK, updated)
}

// mayUpdate asks the cluster whether the caller may update this VPCSite.
func (h *SitesHandler) mayUpdate(r *http.Request, name string) (int, string, string) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		return http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized"
	}
	if h.k8sClient == nil {
		return http.StatusServiceUnavailable, "CLIENT_NOT_CONFIGURED", "cannot check access to sites: cluster client not configured"
	}
	result, err := h.k8sClient.AuthorizationV1().SubjectAccessReviews().Create(r.Context(), &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User:   user.Name,
			Groups: user.Groups,
			UID:    user.UID,
			Extra:  user.ReviewExtra(),
			ResourceAttributes: &authzv1.ResourceAttributes{
				Verb: "update", Group: vpcSiteGVR.Group, Resource: vpcSiteGVR.Resource, Name: name,
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "site access review failed", "error", err)
		return http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE", "cannot check access to sites"
	}
	if !result.Status.Allowed {
		return http.StatusForbidden, "SITE_UPDATE_FORBIDDEN", "you need the right to update VPCSite objects to change a site"
	}
	return 0, "", ""
}
