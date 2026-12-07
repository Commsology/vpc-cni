package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// metricsCall sends a request as alice, the way the gate leaves it.
func metricsCall(h http.HandlerFunc, target string, signedIn bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if signedIn {
		req = req.WithContext(auth.WithUserInfo(req.Context(), &auth.UserInfo{Name: "alice", Groups: []string{"team-a"}}))
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func onlyNamespace(ns string) func(authzv1.ResourceAttributes) bool {
	return func(a authzv1.ResourceAttributes) bool { return a.Namespace == ns }
}

func TestGatewayMetrics_CallerWithoutTheNamespaceGets403AndNoQuery(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	cs, _ := k8sAllowing(onlyNamespace("team-a"))
	h := NewNetworkGatewayMetricsHandler(client, NewMetricsAccess(cs))

	for name, fn := range map[string]http.HandlerFunc{
		"summary": h.GetSummary, "interfaces": h.GetInterfaces, "conntrack": h.GetConntrack,
		"dhcp": h.GetDHCP, "nft": h.GetNFT,
	} {
		rec := metricsCall(fn, "/api/v1/network-gateways/gw/metrics/"+name+"?namespace=team-b", true)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", name, rec.Code)
		}
	}
	if len(recorded) != 0 {
		t.Fatalf("no query may be sent for a namespace the caller cannot read, got %v", recorded)
	}
}

func TestGatewayMetrics_AsksForGetOnGatewaysInThatNamespace(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	cs, asked := k8sAllowing(onlyNamespace("team-a"))
	h := NewNetworkGatewayMetricsHandler(client, NewMetricsAccess(cs))

	rec := metricsCall(h.GetSummary, "/api/v1/network-gateways/gw/metrics/summary?namespace=team-a", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	if len(*asked) != 1 {
		t.Fatalf("want one access review, got %d", len(*asked))
	}
	sar := (*asked)[0]
	ra := sar.Spec.ResourceAttributes
	if sar.Spec.User != "alice" || len(sar.Spec.Groups) != 1 {
		t.Errorf("review must carry the caller's identity: %+v", sar.Spec)
	}
	if ra.Group != "vpc.rovs.ibm.com" || ra.Resource != "vpcnetworkgateways" || ra.Verb != "get" || ra.Namespace != "team-a" {
		t.Errorf("wrong attributes: %+v", ra)
	}
	if len(recorded) == 0 {
		t.Fatal("an allowed caller must get the metrics")
	}
}

func TestSubnetMetrics_CallerWithoutTheNamespaceGets403AndNoQuery(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	cs, _ := k8sAllowing(onlyNamespace("team-a"))
	h := NewSubnetMetricsHandler(client, newFakeDynamicClient(), NewMetricsAccess(cs))

	rec := metricsCall(h.GetSubnetMetrics, "/api/v1/subnets/app-net/metrics?namespace=team-b", true)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
	if len(recorded) != 0 {
		t.Fatalf("no query may be sent, got %v", recorded)
	}
}

func TestSubnetMetrics_NoNamespaceNeedsTheClusterWideRight(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	cs, asked := k8sAllowing(onlyNamespace("team-a"))
	h := NewSubnetMetricsHandler(client, newFakeDynamicClient(), NewMetricsAccess(cs))

	rec := metricsCall(h.GetSubnetMetrics, "/api/v1/subnets/app-net/metrics", true)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a caller limited to one namespace must not search all of them: got %d", rec.Code)
	}
	if len(*asked) != 1 || (*asked)[0].Spec.ResourceAttributes.Namespace != "" {
		t.Fatalf("want one cluster-wide review, got %+v", *asked)
	}
}

func TestObservabilitySummary_NeedsTheClusterWideRight(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	cs, asked := k8sAllowing(onlyNamespace("team-a"))
	h := NewObservabilityHandler(client, NewMetricsAccess(cs))

	rec := metricsCall(h.GetSummary, "/api/v1/observability/summary", true)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("the all-gateway summary needs the cluster-wide right: got %d", rec.Code)
	}
	if len(recorded) != 0 || len(*asked) != 1 {
		t.Fatalf("queries %v, reviews %d", recorded, len(*asked))
	}
}

func TestMetricsAccess_NoUserIs401AndNoReviewFailureIs503(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	h := NewNetworkGatewayMetricsHandler(client, NewMetricsAccess(cs))
	if rec := metricsCall(h.GetSummary, "/api/v1/network-gateways/gw/metrics/summary?namespace=team-a", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("no user: got %d, want 401", rec.Code)
	}

	// No access checker wired: refuse, never skip the check.
	h = NewNetworkGatewayMetricsHandler(client, nil)
	if rec := metricsCall(h.GetSummary, "/api/v1/network-gateways/gw/metrics/summary?namespace=team-a", true); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no checker: got %d, want 503", rec.Code)
	}
	h = NewNetworkGatewayMetricsHandler(client, NewMetricsAccess(nil))
	if rec := metricsCall(h.GetSummary, "/api/v1/network-gateways/gw/metrics/summary?namespace=team-a", true); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no cluster client: got %d, want 503", rec.Code)
	}
	if len(recorded) != 0 {
		t.Fatalf("no query may be sent, got %v", recorded)
	}
}

// allowAllMetrics lets every request through, for tests of what the handler
// does after the access check.
type allowAllMetrics struct{}

func (allowAllMetrics) Check(*http.Request, string) (int, string, string) { return 0, "", "" }
