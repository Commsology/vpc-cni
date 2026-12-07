package handler

import (
	"log/slog"
	"net/http"

	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// MetricsAccess decides whether the caller may read the metrics of the
// gateways in a namespace. The BFF reads Thanos with its own account, so
// without this check any signed-in console user could read the metrics of any
// namespace by naming it.
type MetricsAccess interface {
	// Check returns 0 when the caller may read gateway metrics in the
	// namespace, or the HTTP status, error code and message to answer with.
	// An empty namespace means every namespace.
	Check(r *http.Request, namespace string) (int, string, string)
}

type metricsAccess struct{ k8s kubernetes.Interface }

// NewMetricsAccess returns a MetricsAccess that asks the API server whether the
// caller may "get" VPCNetworkGateways in the namespace. With no client it
// refuses everything.
func NewMetricsAccess(k8s kubernetes.Interface) MetricsAccess { return &metricsAccess{k8s: k8s} }

func (a *metricsAccess) Check(r *http.Request, namespace string) (int, string, string) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		return http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized"
	}
	if a.k8s == nil {
		return http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE", "cannot check access"
	}
	res, err := a.k8s.AuthorizationV1().SubjectAccessReviews().Create(r.Context(), &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User: user.Name, Groups: user.Groups, UID: user.UID, Extra: user.ReviewExtra(),
			ResourceAttributes: &authzv1.ResourceAttributes{
				Group: "vpc.rovs.ibm.com", Resource: "vpcnetworkgateways", Verb: "get", Namespace: namespace,
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "metrics access review failed", "error", err)
		return http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE", "cannot check access"
	}
	if !res.Status.Allowed {
		slog.WarnContext(r.Context(), "metrics access refused", "user", user.Name, "namespace", namespace)
		return http.StatusForbidden, "FORBIDDEN", "you cannot read gateways in this namespace"
	}
	return 0, "", ""
}

// refuseMetrics runs the access check and writes the refusal. It reports true
// when the request must stop. A nil checker refuses, so a handler built
// without one can never skip the check.
func refuseMetrics(w http.ResponseWriter, r *http.Request, access MetricsAccess, namespace string) bool {
	if access == nil {
		WriteError(w, http.StatusServiceUnavailable, "cannot check access", "AUTHORIZATION_UNAVAILABLE")
		return true
	}
	if status, code, msg := access.Check(r, namespace); status != 0 {
		WriteError(w, status, msg, code)
		return true
	}
	return false
}
