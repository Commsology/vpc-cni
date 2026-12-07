package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestMapK8sError_UnknownIsInternal(t *testing.T) {
	if status, code := mapK8sError(errors.New("etcd timeout")); status != http.StatusInternalServerError || code != "INTERNAL_ERROR" {
		t.Fatalf("got %d %s, want 500 INTERNAL_ERROR", status, code)
	}
}

func TestK8sErrorMessage_HidesRawErrorText(t *testing.T) {
	raw := "Internal error occurred: failed calling webhook \"x.example.svc:443\": dial tcp 10.0.0.9:443"
	cases := []struct {
		name string
		err  error
	}{
		{"internal", apierrors.NewInternalError(errors.New(raw))},
		{"timeout", apierrors.NewTimeoutError(raw, 1)},
		{"plain", errors.New(raw)},
	}
	for _, tc := range cases {
		if msg := k8sErrorMessage(tc.err); strings.Contains(msg, "10.0.0.9") || strings.Contains(msg, "webhook") {
			t.Errorf("%s: message leaks raw error text: %q", tc.name, msg)
		}
	}
}

func TestK8sErrorMessage_KeepsActionableClasses(t *testing.T) {
	gr := schema.GroupResource{Group: "vpc.rovs.ibm.com", Resource: "vpcnetworkgateways"}
	cases := map[string]error{
		"not found":      apierrors.NewNotFound(gr, "gw"),
		"already exists": apierrors.NewAlreadyExists(gr, "gw"),
		"forbidden":      apierrors.NewForbidden(gr, "gw", errors.New("denied")),
	}
	for want, err := range cases {
		if msg := k8sErrorMessage(err); !strings.Contains(msg, want) {
			t.Errorf("message %q does not say %q", msg, want)
		}
	}
}

func TestCreateNamespace_DoesNotLeakRawError(t *testing.T) {
	cs := k8sfake.NewSimpleClientset()
	cs.PrependReactor("create", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("etcd at 10.0.0.9:2379 refused")
	})
	h := NewNamespaceHandler(cs)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/namespaces", strings.NewReader(`{"name":"team-a"}`))
	rec := httptest.NewRecorder()
	h.CreateNamespace(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "10.0.0.9") {
		t.Errorf("body leaks raw error: %s", rec.Body.String())
	}
}

func TestSecurityHeaders_SetOnEveryResponse(t *testing.T) {
	h := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
	want := map[string]string{
		"Cache-Control":             "no-store",
		"Content-Security-Policy":   "default-src 'none'; frame-ancestors 'none'",
		"Strict-Transport-Security": "max-age=31536000; includeSubDomains",
		"X-Content-Type-Options":    "nosniff",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}
