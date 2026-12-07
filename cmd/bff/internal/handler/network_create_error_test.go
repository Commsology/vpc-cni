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
	"k8s.io/apimachinery/pkg/util/validation/field"
	k8stesting "k8s.io/client-go/testing"
)

const (
	createCUDNBody = `{"name":"new-cudn","topology":"Layer2","role":"Secondary","target_namespaces":["team-a"]}`
	createUDNBody  = `{"name":"new-udn","namespace":"team-a","topology":"Layer2","role":"Secondary"}`
)

func createWithFailure(t *testing.T, resource string, fail error) map[string]*httptest.ResponseRecorder {
	t.Helper()
	out := map[string]*httptest.ResponseRecorder{}
	for kind, call := range map[string]struct {
		body string
		run  func(h *NetworkHandler, w http.ResponseWriter, r *http.Request)
	}{
		"cudn": {createCUDNBody, func(h *NetworkHandler, w http.ResponseWriter, r *http.Request) { h.CreateCUDN(w, r) }},
		"udn":  {createUDNBody, func(h *NetworkHandler, w http.ResponseWriter, r *http.Request) { h.CreateUDN(w, r) }},
	} {
		dyn := newFakeDynClient()
		dyn.PrependReactor("create", "*", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, fail })
		h := NewNetworkHandler(nil, dyn, nil, ClusterInfo{Mode: "unmanaged"})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/"+resource, strings.NewReader(call.body))
		rec := httptest.NewRecorder()
		call.run(h, rec, req)
		out[kind] = rec
	}
	return out
}

func TestCreateNetwork_RefusedByKubernetesAnswers403(t *testing.T) {
	deny := apierrors.NewForbidden(schema.GroupResource{Resource: "clusteruserdefinednetworks"}, "x", errors.New("user cannot create networks"))
	for kind, rec := range createWithFailure(t, "networks", deny) {
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403; body %s", kind, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "user cannot create networks") {
			t.Errorf("%s: body leaks the raw Kubernetes message: %s", kind, rec.Body.String())
		}
	}
}

func TestCreateNetwork_OtherFailureIs500WithFixedMessage(t *testing.T) {
	for kind, rec := range createWithFailure(t, "networks", errors.New("etcd at 10.0.0.9:2379 refused")) {
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500", kind, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "10.0.0.9") {
			t.Errorf("%s: body leaks the raw error: %s", kind, rec.Body.String())
		}
	}
}

func TestCreateNetwork_InvalidIs422WithTheReason(t *testing.T) {
	invalid := apierrors.NewInvalid(
		schema.GroupKind{Group: "k8s.ovn.org", Kind: "ClusterUserDefinedNetwork"}, "new-cudn",
		field.ErrorList{field.Invalid(field.NewPath("spec", "network", "layer2", "subnets"), "10.0.0.0/99", "not a valid CIDR")})
	for kind, rec := range createWithFailure(t, "networks", invalid) {
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, want 422; body %s", kind, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "not a valid CIDR") {
			t.Errorf("%s: body does not give the reason: %s", kind, rec.Body.String())
		}
	}
}
