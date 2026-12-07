package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// A capture is done by the BFF's own account after the BFF checks the caller's
// right. The BFF's ordinary client acts as the caller, so the capture route must
// be given the account's own client, or the caller would need pod rights.
func TestCaptures_PodCallsUseTheBFFAccountNotTheCaller(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{} // "METHOD path" -> bearer used
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			_, _ = w.Write([]byte(`{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":true}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"virt-launcher-vm1-abc","namespace":"ns","labels":{"kubevirt.io":"virt-launcher","vm.kubevirt.io/name":"vm1"}},"status":{"phase":"Running"}}]}`))
		default:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(body)
		}
	}))
	defer api.Close()

	plain := &rest.Config{Host: api.URL, BearerToken: "sa-token"}
	asCaller, err := kubernetes.NewForConfig(AsCaller(plain))
	if err != nil {
		t.Fatal(err)
	}
	own, err := kubernetes.NewForConfig(plain)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), asCaller, newFakeDynClient(),
		ClusterInfo{Mode: "unmanaged", VPCID: testVPC, CaptureImage: "img", CaptureKube: own})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/captures", bytes.NewBufferString(`{"namespace":"ns","vm":"vm1","seconds":60}`))
	ctx := auth.WithToken(auth.WithUserInfo(req.Context(), &auth.UserInfo{Name: "alice"}), "caller-token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	for call, bearer := range seen {
		if strings.Contains(call, "/pods") && bearer != "Bearer sa-token" {
			t.Errorf("%s used %q, want the BFF account's token", call, bearer)
		}
	}
	if seen["PUT /api/v1/namespaces/ns/pods/virt-launcher-vm1-abc/ephemeralcontainers"] == "" {
		t.Fatalf("the container was not added: %v", seen)
	}
}
