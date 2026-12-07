package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// callerBuild returns a build function that records the token it was given and
// hands out the same two clients each time.
func callerBuild(dyn dynamic.Interface, kube kubernetes.Interface, tokens *[]string) func(string) (dynamic.Interface, kubernetes.Interface, error) {
	return func(token string) (dynamic.Interface, kubernetes.Interface, error) {
		*tokens = append(*tokens, token)
		return dyn, kube, nil
	}
}

func serveCaller(h http.Handler, method, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1/x", nil)
	if token != "" {
		req = req.WithContext(auth.WithToken(req.Context(), token))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCallerClients_WriteUsesClientsBuiltFromTheCallersToken(t *testing.T) {
	saDyn, saKube := newFakeDynamicClient(), fake.NewSimpleClientset()
	callerDyn, callerKube := newFakeDynamicClient(), fake.NewSimpleClientset()
	var tokens []string
	var gotDyn dynamic.Interface
	var gotKube kubernetes.Interface
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotDyn, gotKube = DynFor(r.Context(), saDyn), KubeFor(r.Context(), saKube)
	})
	h := callerClientsMiddleware(callerBuild(callerDyn, callerKube, &tokens), next)

	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		tokens, gotDyn, gotKube = nil, nil, nil
		if rec := serveCaller(h, m, "user-token"); rec.Code != http.StatusOK {
			t.Fatalf("%s: got %d", m, rec.Code)
		}
		if len(tokens) != 1 || tokens[0] != "user-token" {
			t.Errorf("%s: clients built with %v, want the caller's token", m, tokens)
		}
		if gotDyn != dynamic.Interface(callerDyn) || gotKube != kubernetes.Interface(callerKube) {
			t.Errorf("%s: the handler did not get the caller's clients", m)
		}
	}
}

func TestCallerClients_WriteWithoutATokenIsRefused(t *testing.T) {
	var tokens []string
	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	h := callerClientsMiddleware(callerBuild(newFakeDynamicClient(), fake.NewSimpleClientset(), &tokens), next)
	rec := serveCaller(h, http.MethodPost, "")
	if rec.Code != http.StatusUnauthorized || called {
		t.Fatalf("got %d, handler called %v; a write with no token must be refused before the handler", rec.Code, called)
	}
	if len(tokens) != 0 {
		t.Errorf("clients were built without a token: %v", tokens)
	}
}

func TestCallerClients_BuildFailureIsRefused(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	h := callerClientsMiddleware(func(string) (dynamic.Interface, kubernetes.Interface, error) {
		return nil, nil, http.ErrAbortHandler
	}, next)
	rec := serveCaller(h, http.MethodPost, "t")
	if rec.Code != http.StatusServiceUnavailable || called {
		t.Fatalf("got %d, handler called %v; want 503 and no handler", rec.Code, called)
	}
}

func TestCallerClients_ReadsKeepTheServiceClientsForNow(t *testing.T) {
	saDyn := newFakeDynamicClient()
	var tokens []string
	var gotDyn dynamic.Interface
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gotDyn = DynFor(r.Context(), saDyn) })
	h := callerClientsMiddleware(callerBuild(newFakeDynamicClient(), fake.NewSimpleClientset(), &tokens), next)
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		tokens, gotDyn = nil, nil
		serveCaller(h, m, "user-token")
		if gotDyn != dynamic.Interface(saDyn) || len(tokens) != 0 {
			t.Errorf("%s: reads are not moved to the caller yet (built %v)", m, tokens)
		}
	}
}

func TestDynFor_WithoutCallerClientsUsesTheFallback(t *testing.T) {
	sa := newFakeDynamicClient()
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	if DynFor(req.Context(), sa) != dynamic.Interface(sa) {
		t.Error("with no caller clients in the context the fallback is used (unit tests, no cluster)")
	}
}

func TestCallerConfig_CarriesOnlyTheCallersToken(t *testing.T) {
	sa := &rest.Config{
		Host:            "https://api.example:6443",
		BearerToken:     "service-account-token",
		BearerTokenFile: "/var/run/secrets/token",
		Username:        "u",
		Password:        "p",
		TLSClientConfig: rest.TLSClientConfig{
			CAFile: "/ca.crt", CertFile: "/c.crt", KeyFile: "/c.key",
			CertData: []byte("c"), KeyData: []byte("k"),
		},
		QPS: 30,
	}
	got := callerConfig(sa, "user-token")
	if got.BearerToken != "user-token" {
		t.Errorf("BearerToken = %q, want the caller's", got.BearerToken)
	}
	if got.BearerTokenFile != "" || got.Username != "" || got.Password != "" ||
		got.CertFile != "" || got.KeyFile != "" || len(got.CertData) != 0 || len(got.KeyData) != 0 {
		t.Errorf("the service account's credentials must not carry over: %+v", got)
	}
	if got.Host != sa.Host || got.CAFile != "/ca.crt" || got.QPS != 30 {
		t.Errorf("host, CA and rate limit must carry over: %+v", got)
	}
	if sa.BearerToken != "service-account-token" {
		t.Error("the shared config must not be changed")
	}
}

// End to end for one handler: with the middleware in front, the namespace is
// created with the caller's client and the BFF's own client is never touched.
func TestCreateNamespace_ActsAsTheCaller(t *testing.T) {
	saKube, callerKube := fake.NewSimpleClientset(), fake.NewSimpleClientset()
	var tokens []string
	h := NewNamespaceHandler(saKube)
	chain := callerClientsMiddleware(callerBuild(newFakeDynamicClient(), callerKube, &tokens), http.HandlerFunc(h.CreateNamespace))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/namespaces", strings.NewReader(`{"name":"team-x"}`))
	req = req.WithContext(auth.WithToken(req.Context(), "user-token"))
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := callerKube.CoreV1().Namespaces().Get(context.Background(), "team-x", metav1.GetOptions{}); err != nil {
		t.Errorf("the caller's client did not create the namespace: %v", err)
	}
	if list, _ := saKube.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{}); len(list.Items) != 0 {
		t.Errorf("the BFF's own client created %d namespaces; it must not", len(list.Items))
	}
}
