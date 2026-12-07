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

// A console user who lacks the right to read something must get 403 "forbidden",
// not a server error, so the console can say they lack access.
func TestReads_ForbiddenByKubernetesAnswers403(t *testing.T) {
	deny := func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "things"}, "x", errors.New("user cannot list things"))
	}
	dyn := newFakeDynamicClient()
	dyn.PrependReactor("*", "*", deny)
	cs := k8sfake.NewSimpleClientset()
	cs.PrependReactor("*", "*", deny)

	cases := map[string]func(w http.ResponseWriter, r *http.Request){
		"namespaces":       NewNamespaceHandler(cs).ListNamespaces,
		"cudns":            NewNetworkHandler(cs, dyn, nil, ClusterInfo{}).ListCUDNs,
		"udns":             NewNetworkHandler(cs, dyn, nil, ClusterInfo{}).ListUDNs,
		"network gateways": NewNetworkGatewayHandler(dyn, cs).HandleListNetworkGateways,
		"sites":            NewSitesHandler(dyn, cs).HandleSites,
		"site vpns":        NewSiteVPNHandler(dyn, cs).HandleSiteVPNs,
		"vpc vms":          NewVPCVMHandler(dyn).List,
		"load balancers":   NewLoadBalancerHandler(dyn, cs, nil, "c1").HandleLoadBalancers,
		"firewall rules":   NewFirewallHandler(dyn, "c1").HandleRules,
		"topology map":     NewTopologyMapHandler(dyn, NewVPCSnapshotCache(mapMock(), testVPC), "rovs").GetMap,
		"tenants":          func(w http.ResponseWriter, r *http.Request) { NewTenantHandler(nil, dyn, "v1", "c1").list(w, r) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
			rec := httptest.NewRecorder()
			call(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "FORBIDDEN") {
				t.Errorf("body has no FORBIDDEN code: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "user cannot list things") {
				t.Errorf("body leaks the raw Kubernetes message: %s", rec.Body.String())
			}
		})
	}
}

// Anything that is not a refusal stays a server error with the handler's own text.
func TestWriteK8sFailure_OtherErrorsStay500(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	writeK8sFailure(rec, req, errors.New("etcd at 10.0.0.9 refused"), "failed to list things", "LIST_FAILED")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "LIST_FAILED") || strings.Contains(rec.Body.String(), "10.0.0.9") {
		t.Errorf("unexpected body: %s", rec.Body.String())
	}
}

func TestWriteK8sFailure_UnauthorizedAnswers401(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	writeK8sFailure(rec, req, apierrors.NewUnauthorized("token expired"), "failed", "LIST_FAILED")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}
