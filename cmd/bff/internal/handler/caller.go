package handler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// A change made through the BFF must be one the caller could make directly, so
// the Kubernetes clients for it are built from the caller's own bearer token
// and the API server judges the caller's rights, not the BFF's. The gate keeps
// the token in the request context; WithCallerClients turns it into clients.
// Handlers take their client from DynFor or KubeFor and never use their own
// service account client for a change a user asked for.

type callerClientsKey struct{}

type callerClients struct {
	dyn  dynamic.Interface
	kube kubernetes.Interface
}

// DynFor is the dynamic client to use for this request: the caller's when the
// request was set up with one, else fallback (unit tests, which have no cluster).
//
// A tenant user's client is scoped: it reaches only the namespaces of the
// caller's tenants, and writes only where the caller is an admin. The API
// server still judges the caller's token; this is the second check.
func DynFor(ctx context.Context, fallback dynamic.Interface) dynamic.Interface {
	base := fallback
	if c, ok := ctx.Value(callerClientsKey{}).(*callerClients); ok {
		base = c.dyn
	}
	if ts := auth.TenantsFromContext(ctx); len(ts) > 0 && base != nil {
		return newScopedDyn(base, ts)
	}
	return base
}

// KubeFor is DynFor for the typed client.
func KubeFor(ctx context.Context, fallback kubernetes.Interface) kubernetes.Interface {
	if c, ok := ctx.Value(callerClientsKey{}).(*callerClients); ok {
		return c.kube
	}
	return fallback
}

// reviewPaths are the two questions the BFF asks on its own account: who a token
// belongs to, and whether that person may do something. The caller usually has
// no right to ask them, and the answers show nothing the caller could not see.
var reviewPaths = []string{
	"/apis/authentication.k8s.io/v1/tokenreviews",
	"/apis/authorization.k8s.io/v1/subjectaccessreviews",
}

// maxClusterResponse bounds one answer from the Kubernetes API server, so a
// list of a very large collection cannot fill the BFF's memory. A list over the
// bound fails; it is never cut short.
var maxClusterResponse int64 = 32 << 20

var errClusterResponseTooLarge = errors.New("the cluster answer is larger than the BFF allows")

type cappedBody struct {
	io.ReadCloser
	left int64
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// Only an error if the body really has more bytes.
		var one [1]byte
		if n, _ := b.ReadCloser.Read(one[:]); n > 0 {
			return 0, errClusterResponseTooLarge
		}
		return 0, io.EOF
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}

// capResponse limits how much of the answer to req can be read.
func capResponse(resp *http.Response) *http.Response {
	resp.Body = &cappedBody{ReadCloser: resp.Body, left: maxClusterResponse}
	return resp
}

type callerTransport struct{ next http.RoundTripper }

func (t callerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for _, p := range reviewPaths {
		if req.URL.Path == p {
			return t.next.RoundTrip(req)
		}
	}
	token := auth.TokenFromContext(req.Context())
	if token == "" {
		return nil, errors.New("no caller token: the cluster is read only as the caller")
	}
	out := req.Clone(req.Context())
	out.Header.Set("Authorization", "Bearer "+token)
	resp, err := t.next.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	return capResponse(resp), nil
}

// AsCaller is base with every request to the cluster made on behalf of the
// caller whose token is in the request's context, in place of the service
// account. A request with no caller is not sent. Only the two review questions
// above keep the service account. Clients for background work that has no
// caller must be built from the plain config.
func AsCaller(base *rest.Config) *rest.Config {
	cfg := rest.CopyConfig(base)
	wrap := cfg.WrapTransport
	cfg.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		if wrap != nil {
			rt = wrap(rt)
		}
		return callerTransport{next: rt}
	}
	return cfg
}

// callerConfig is base with the caller's token in place of every credential of
// the service account. Host, CA and rate limits carry over; base is not changed.
func callerConfig(base *rest.Config, token string) *rest.Config {
	cfg := rest.AnonymousClientConfig(base)
	cfg.BearerToken = token
	cfg.QPS, cfg.Burst = base.QPS, base.Burst
	return cfg
}

// WithCallerClients gives every request that changes something (anything but
// GET and HEAD) clients built from the caller's token. A change with no token
// is refused before it reaches a handler. Reads keep the service account's
// clients until they move too.
func WithCallerClients(base *rest.Config, next http.Handler) http.Handler {
	return callerClientsMiddleware(func(token string) (dynamic.Interface, kubernetes.Interface, error) {
		cfg := callerConfig(base, token)
		dyn, err := dynamic.NewForConfig(cfg)
		if err != nil {
			return nil, nil, err
		}
		kube, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return nil, nil, err
		}
		return dyn, kube, nil
	}, next)
}

func callerClientsMiddleware(build func(token string) (dynamic.Interface, kubernetes.Interface, error), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		token := auth.TokenFromContext(r.Context())
		if token == "" {
			WriteError(w, http.StatusUnauthorized, "unauthorized", "UNAUTHORIZED")
			return
		}
		dyn, kube, err := build(token)
		if err != nil {
			slog.ErrorContext(r.Context(), "could not build the caller's Kubernetes clients", "error", err)
			WriteError(w, http.StatusServiceUnavailable, "cluster access unavailable", "CLIENTS_UNAVAILABLE")
			return
		}
		ctx := context.WithValue(r.Context(), callerClientsKey{}, &callerClients{dyn: dyn, kube: kube})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
