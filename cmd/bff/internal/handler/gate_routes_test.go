package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type stubReviewer struct{ user *auth.UserInfo }

func (s stubReviewer) Review(_ context.Context, token string) (*auth.UserInfo, error) {
	if token == "good" {
		return s.user, nil
	}
	return nil, nil
}

type denyAll struct{}

func (denyAll) Allowed(context.Context, *auth.UserInfo, string) (bool, error) { return false, nil }

// registeredPaths reads the patterns registered on the mux from router.go, so
// a route added later is covered without editing this test.
func registeredPaths(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("router.go")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, m := range regexp.MustCompile(`mux\.HandleFunc\("(/[^"]*)"`).FindAllStringSubmatch(string(src), -1) {
		if m[1] != "/healthz" && m[1] != "/readyz" {
			paths = append(paths, m[1])
		}
	}
	return paths
}

func TestEveryRouteIsBehindTheGate(t *testing.T) {
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), nil, nil, ClusterInfo{Mode: "unmanaged", VPCID: testVPC})
	h := auth.Gate(mux, stubReviewer{user: &auth.UserInfo{Name: "alice"}}, denyAll{})

	paths := registeredPaths(t)
	if len(paths) < 20 {
		t.Fatalf("found only %d registered paths; the router.go pattern is stale", len(paths))
	}
	for _, p := range paths {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(method, p, nil))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s without a token: got %d, want 401", method, p, rec.Code)
			}

			req := httptest.NewRequest(method, p, nil)
			req.Header.Set("Authorization", "Bearer good")
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s with a token the authorizer denies: got %d, want 403", method, p, rec.Code)
			}
		}
	}
}

func TestRouter_SubresourcesMatchWholeSegments(t *testing.T) {
	dyn := newFakeDynClient()
	for _, name := range []string{"networks", "leases"} {
		_, err := dyn.Resource(vpcNetworkGatewayGVR).Namespace("team-a").Create(context.Background(), &unstructured.Unstructured{
			Object: map[string]interface{}{
				"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
				"kind":       "VPCNetworkGateway",
				"metadata":   map[string]interface{}{"name": name, "namespace": "team-a"},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), nil, dyn, ClusterInfo{Mode: "unmanaged", VPCID: testVPC})

	// A gateway whose name equals a sub-resource name is still a plain gateway.
	for _, name := range []string{"networks", "leases"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/network-gateways/"+name+"?namespace=team-a", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET gateway %q: got %d, want 200", name, rec.Code)
		}
	}
}
