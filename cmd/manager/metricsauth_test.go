package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// metricsFixture serves a metrics page behind the filter. The fake cluster knows
// the token "good" (user alice) and lets alice get /metrics only when allowed.
func metricsFixture(t *testing.T, allowed bool) (http.Handler, *authzv1.SubjectAccessReview) {
	t.Helper()
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		tr := a.(k8stesting.CreateAction).GetObject().(*authnv1.TokenReview)
		if tr.Spec.Token != "good" {
			return true, &authnv1.TokenReview{}, nil
		}
		return true, &authnv1.TokenReview{Status: authnv1.TokenReviewStatus{
			Authenticated: true, User: authnv1.UserInfo{Username: "alice", Groups: []string{"g"}}}}, nil
	})
	asked := &authzv1.SubjectAccessReview{}
	cs.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		sar := a.(k8stesting.CreateAction).GetObject().(*authzv1.SubjectAccessReview)
		*asked = *sar
		sar.Status.Allowed = allowed
		return true, sar, nil
	})
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("metrics")) })
	return requireMetricsToken(cs, page), asked
}

func scrape(h http.Handler, auth string) int {
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestMetricsAuth_NoTokenIs401(t *testing.T) {
	h, _ := metricsFixture(t, true)
	if got := scrape(h, ""); got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", got)
	}
}

func TestMetricsAuth_UnknownTokenIs401(t *testing.T) {
	h, _ := metricsFixture(t, true)
	if got := scrape(h, "Bearer nope"); got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", got)
	}
}

func TestMetricsAuth_KnownUserWithoutTheRightIs403(t *testing.T) {
	h, _ := metricsFixture(t, false)
	if got := scrape(h, "Bearer good"); got != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", got)
	}
}

func TestMetricsAuth_AllowedUserGetsTheMetricsAndTheClusterIsAskedAboutMetrics(t *testing.T) {
	h, asked := metricsFixture(t, true)
	if got := scrape(h, "bearer good"); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	na := asked.Spec.NonResourceAttributes
	if na == nil || na.Path != "/metrics" || na.Verb != "get" || asked.Spec.User != "alice" {
		t.Fatalf("access review = %+v, want user alice getting /metrics", asked.Spec)
	}
}
