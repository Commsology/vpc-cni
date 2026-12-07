package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ErrTooManyReviews means the BFF is asking the API server to check unknown
// tokens faster than it allows. Tokens already remembered are not affected.
var ErrTooManyReviews = errors.New("too many token reviews")

const (
	// rejectedTTL is how long a rejected token is remembered, so the same bad
	// token sent again does not reach the API server.
	rejectedTTL = 10 * time.Second
	// reviewBurst and reviewRate bound the TokenReviews sent for tokens that are
	// not remembered: a burst, then reviewRate per second.
	reviewBurst = 40
	reviewRate  = 20.0
)

// TokenReviewer resolves a bearer token to a user. It returns nil, nil when
// the token is not valid.
type TokenReviewer interface {
	Review(ctx context.Context, token string) (*UserInfo, error)
}

// Authorizer decides whether a user may use the VPC networking surface.
type Authorizer interface {
	Allowed(ctx context.Context, u *UserInfo, verb string) (bool, error)
}

// Gate authenticates every request with a bearer token and authorises it
// against the cluster-wide vpcnetworking resource: GET and HEAD need "get",
// every other method needs "update". Identity headers are never trusted.
// /healthz and /readyz bypass the gate.
func Gate(next http.Handler, tr TokenReviewer, az Authorizer) http.Handler {
	return GateWithOptions(next, tr, az, GateOptions{})
}

// GateOptions turns on tenant users. With no Tenants resolver the gate lets in
// platform admins only, as before.
type GateOptions struct {
	// Tenants finds the tenants of a caller who is not a platform admin.
	Tenants TenantResolver
	// Class gives the class of a path. Nil means ClassOf.
	Class func(path string) Class
}

// GateWithOptions is Gate with tenant users. A caller allowed on vpcnetworking
// with no resource name is a platform admin and is let in as before. Any other
// caller is let in only on a Tenant-class route, only if they belong to a
// tenant, and only to write if they are an admin of one. A route with no class
// is closed to them. If the tenants cannot be found they get 503: the gate
// fails closed.
func GateWithOptions(next http.Handler, tr TokenReviewer, az Authorizer, opts GateOptions) http.Handler {
	classOf := opts.Class
	if classOf == nil {
		classOf = ClassOf
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}

		token := bearerToken(r.Header.Get("Authorization"))
		if token == "" {
			deny(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		user, err := tr.Review(r.Context(), token)
		if errors.Is(err, ErrTooManyReviews) {
			w.Header().Set("Retry-After", "1")
			deny(w, http.StatusTooManyRequests, "too many requests")
			return
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "token review failed", "error", err)
			deny(w, http.StatusServiceUnavailable, "authentication unavailable")
			return
		}
		if user == nil {
			deny(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		verb := "update"
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			verb = "get"
		}
		allowed, err := az.Allowed(r.Context(), user, verb)
		if err != nil {
			slog.ErrorContext(r.Context(), "authorization check failed", "user", user.Name, "error", err)
			deny(w, http.StatusServiceUnavailable, "authorization unavailable")
			return
		}
		ctx := WithToken(WithUserInfo(r.Context(), user), token)
		if allowed {
			next.ServeHTTP(w, r.WithContext(WithPlatformAdmin(ctx)))
			return
		}

		class := classOf(r.URL.Path)
		if opts.Tenants == nil || (class != Tenant && class != TenantRead) || (class == TenantRead && verb != "get") {
			slog.WarnContext(r.Context(), "authorization denied", "user", user.Name, "verb", verb)
			deny(w, http.StatusForbidden, "forbidden")
			return
		}
		tenants, err := opts.Tenants.Resolve(r.Context(), user)
		if err != nil {
			slog.ErrorContext(r.Context(), "tenant lookup failed", "user", user.Name, "error", err)
			deny(w, http.StatusServiceUnavailable, "authorization unavailable")
			return
		}
		if len(tenants) == 0 || (verb == "update" && !isAdminSomewhere(tenants)) {
			slog.WarnContext(r.Context(), "authorization denied", "user", user.Name, "verb", verb)
			deny(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r.WithContext(WithTenants(ctx, tenants)))
	})
}

// bearerToken returns the token of an "Authorization: Bearer <token>" header,
// matching the scheme case-insensitively, or "" if there is none.
func bearerToken(header string) string {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func deny(w http.ResponseWriter, status int, msg string) {
	http.Error(w, `{"error":"`+msg+`"}`, status)
}

type cachedUser struct {
	user    *UserInfo
	expires time.Time
}

type tokenReviewer struct {
	cs  kubernetes.Interface
	ttl time.Duration
	now func() time.Time

	mu       sync.Mutex
	cache    map[[sha256.Size]byte]cachedUser
	rejected map[[sha256.Size]byte]time.Time // token -> when the memory of it ends
	tokens   float64                         // review budget left
	last     time.Time                       // when the budget was last topped up
}

// NewTokenReviewer returns a TokenReviewer backed by the TokenReview API.
// Accepted tokens are cached for ttl, keyed by the SHA-256 of the token.
func NewTokenReviewer(cs kubernetes.Interface, ttl time.Duration) TokenReviewer {
	return &tokenReviewer{
		cs:       cs,
		ttl:      ttl,
		now:      time.Now,
		cache:    map[[sha256.Size]byte]cachedUser{},
		rejected: map[[sha256.Size]byte]time.Time{},
		tokens:   reviewBurst,
	}
}

// takeReview spends one unit of the review budget and reports whether there was
// one. The caller holds t.mu.
func (t *tokenReviewer) takeReview(now time.Time) bool {
	if !t.last.IsZero() {
		t.tokens += now.Sub(t.last).Seconds() * reviewRate
		if t.tokens > reviewBurst {
			t.tokens = reviewBurst
		}
	}
	t.last = now
	if t.tokens < 1 {
		return false
	}
	t.tokens--
	return true
}

func (t *tokenReviewer) Review(ctx context.Context, token string) (*UserInfo, error) {
	key := sha256.Sum256([]byte(token))
	now := t.now()

	t.mu.Lock()
	if c, ok := t.cache[key]; ok && now.Before(c.expires) {
		t.mu.Unlock()
		return c.user, nil
	}
	if until, ok := t.rejected[key]; ok && now.Before(until) {
		t.mu.Unlock()
		return nil, nil
	}
	if !t.takeReview(now) {
		t.mu.Unlock()
		return nil, ErrTooManyReviews
	}
	t.mu.Unlock()

	result, err := t.cs.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: token},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("token review: %w", err)
	}
	if !result.Status.Authenticated {
		t.mu.Lock()
		defer t.mu.Unlock()
		for k, until := range t.rejected {
			if !now.Before(until) {
				delete(t.rejected, k)
			}
		}
		t.rejected[key] = now.Add(rejectedTTL)
		return nil, nil
	}

	user := &UserInfo{Name: result.Status.User.Username, Groups: result.Status.User.Groups, UID: result.Status.User.UID}
	if len(result.Status.User.Extra) > 0 {
		user.Extra = make(map[string][]string, len(result.Status.User.Extra))
		for k, v := range result.Status.User.Extra {
			user.Extra[k] = []string(v)
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	for k, c := range t.cache {
		if !now.Before(c.expires) {
			delete(t.cache, k)
		}
	}
	t.cache[key] = cachedUser{user: user, expires: now.Add(t.ttl)}
	return user, nil
}

type authorizer struct {
	cs kubernetes.Interface
}

// NewAuthorizer returns an Authorizer that asks the API server whether the
// user holds a verb on the cluster-scoped vpcnetworking resource.
func NewAuthorizer(cs kubernetes.Interface) Authorizer {
	return &authorizer{cs: cs}
}

func (a *authorizer) Allowed(ctx context.Context, u *UserInfo, verb string) (bool, error) {
	result, err := a.cs.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User:   u.Name,
			Groups: u.Groups,
			UID:    u.UID,
			Extra:  u.ReviewExtra(),
			ResourceAttributes: &authzv1.ResourceAttributes{
				Group:    "vpc.rovs.ibm.com",
				Resource: "vpcnetworking",
				Verb:     verb,
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("subject access review: %w", err)
	}
	return result.Status.Allowed, nil
}
