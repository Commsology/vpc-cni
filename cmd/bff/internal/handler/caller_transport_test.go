package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// seenServer records the Authorization header of each request that reaches the server.
func seenServer(t *testing.T, seen *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// sendVia sends a request through the wrapped transport the way client-go would:
// its own service account credential is already on the request.
func sendVia(t *testing.T, base *rest.Config, ctx context.Context, method, path string) error {
	t.Helper()
	rt := base.WrapTransport(http.DefaultTransport)
	req, err := http.NewRequestWithContext(ctx, method, base.Host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer service-account")
	resp, err := rt.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return err
}

func TestAsCaller_ReadsCarryTheCallersToken(t *testing.T) {
	var seen []string
	srv := seenServer(t, &seen)
	cfg := AsCaller(&rest.Config{Host: srv.URL})
	ctx := auth.WithToken(context.Background(), "user-token")

	if err := sendVia(t, cfg, ctx, http.MethodGet, "/api/v1/namespaces"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "Bearer user-token" {
		t.Errorf("server saw %v, want the caller's token and not the service account's", seen)
	}
}

func TestAsCaller_NoCallerNoRequest(t *testing.T) {
	var seen []string
	srv := seenServer(t, &seen)
	cfg := AsCaller(&rest.Config{Host: srv.URL})

	if err := sendVia(t, cfg, context.Background(), http.MethodGet, "/api/v1/namespaces"); err == nil {
		t.Error("a request with no caller token was sent")
	}
	if len(seen) != 0 {
		t.Errorf("the server received %v; nothing should be sent without a caller", seen)
	}
}

func TestAsCaller_ReviewsStayWithTheServiceAccount(t *testing.T) {
	var seen []string
	srv := seenServer(t, &seen)
	cfg := AsCaller(&rest.Config{Host: srv.URL})
	ctx := auth.WithToken(context.Background(), "user-token")

	// Asking whether someone may do something, or who a token belongs to, is
	// the BFF's own question; the caller usually has no right to ask it.
	for _, path := range []string{
		"/apis/authorization.k8s.io/v1/subjectaccessreviews",
		"/apis/authentication.k8s.io/v1/tokenreviews",
	} {
		seen = nil
		if err := sendVia(t, cfg, ctx, http.MethodPost, path); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(seen) != 1 || seen[0] != "Bearer service-account" {
			t.Errorf("%s: server saw %v, want the service account's token", path, seen)
		}
	}
	// The token review that identifies the caller happens before any token is known.
	seen = nil
	if err := sendVia(t, cfg, context.Background(), http.MethodPost, "/apis/authentication.k8s.io/v1/tokenreviews"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "Bearer service-account" {
		t.Errorf("token review without a caller: server saw %v", seen)
	}
}
