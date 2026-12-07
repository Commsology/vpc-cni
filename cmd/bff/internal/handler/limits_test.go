package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

func TestLimitConcurrency_RefusesBeyondTheLimit(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	h := LimitConcurrency(2, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		entered <- struct{}{}
		<-release
	}))

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
		}()
	}
	<-entered
	<-entered

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After header")
	}

	health := httptest.NewRecorder()
	h.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code == http.StatusServiceUnavailable {
		t.Error("health check was refused by the limit")
	}

	close(release)
	wg.Wait()

	after := httptest.NewRecorder()
	h.ServeHTTP(after, httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
	if after.Code == http.StatusServiceUnavailable {
		t.Error("slots were not given back")
	}
}

func TestAsCaller_ClusterResponseIsCapped(t *testing.T) {
	old := maxClusterResponse
	maxClusterResponse = 1024
	t.Cleanup(func() { maxClusterResponse = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
	}))
	t.Cleanup(srv.Close)

	cfg := AsCaller(&rest.Config{Host: srv.URL})
	rt := cfg.WrapTransport(http.DefaultTransport)
	ctx := auth.WithToken(context.Background(), "user-token")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/namespaces", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, errClusterResponseTooLarge) {
		t.Fatalf("reading an oversize answer: err = %v, want errClusterResponseTooLarge", err)
	}
}

func TestAsCaller_SmallClusterResponseIsUntouched(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	t.Cleanup(srv.Close)
	rt := AsCaller(&rest.Config{Host: srv.URL}).WrapTransport(http.DefaultTransport)
	req, _ := http.NewRequestWithContext(auth.WithToken(context.Background(), "t"), http.MethodGet, srv.URL+"/api/v1/namespaces", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != "hello" {
		t.Fatalf("got %q, %v", b, err)
	}
}
