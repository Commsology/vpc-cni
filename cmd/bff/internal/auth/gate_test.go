package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type fakeReviewer struct {
	user *UserInfo
	err  error
}

func (f fakeReviewer) Review(context.Context, string) (*UserInfo, error) { return f.user, f.err }

type fakeAuthorizer struct {
	verbs map[string]bool
	err   error
}

func (f fakeAuthorizer) Allowed(_ context.Context, _ *UserInfo, verb string) (bool, error) {
	return f.verbs[verb], f.err
}

// gateFixture returns the gate and a counter of how often the next handler ran.
func gateFixture(tr TokenReviewer, az Authorizer) (http.Handler, *int) {
	calls := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})
	return Gate(next, tr, az), &calls
}

func serve(h http.Handler, method, path string, hdr map[string]string) int {
	return serveRec(h, method, path, hdr).Code
}

func serveRec(h http.Handler, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var admin = &UserInfo{Name: "alice", Groups: []string{"admins"}}

func TestGate_NoTokenIs401(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{user: admin}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	if code := serve(h, "GET", "/api/v1/subnets", nil); code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", code)
	}
	if *calls != 0 {
		t.Fatal("next handler must not run")
	}
}

func TestGate_InvalidTokenIs401(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	if code := serve(h, "GET", "/api/v1/subnets", map[string]string{"Authorization": "Bearer bad"}); code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", code)
	}
	if *calls != 0 {
		t.Fatal("next handler must not run")
	}
}

func TestGate_IgnoresIdentityHeaders(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{user: admin}, fakeAuthorizer{verbs: map[string]bool{"get": true, "update": true}})
	code := serve(h, "GET", "/api/v1/subnets", map[string]string{
		"X-Remote-User":  "system:admin",
		"X-Remote-Group": "system:masters",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", code)
	}
	if *calls != 0 {
		t.Fatal("next handler must not run")
	}
}

func TestGate_TokenReviewErrorIsUnavailable(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{err: errors.New("api down")}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	if code := serve(h, "GET", "/api/v1/subnets", map[string]string{"Authorization": "Bearer t"}); code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", code)
	}
	if *calls != 0 {
		t.Fatal("next handler must not run")
	}
}

func TestGate_AuthorizerErrorIsUnavailable(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{user: admin}, fakeAuthorizer{err: errors.New("api down")})
	if code := serve(h, "GET", "/api/v1/subnets", map[string]string{"Authorization": "Bearer t"}); code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", code)
	}
	if *calls != 0 {
		t.Fatal("next handler must not run")
	}
}

func TestGate_ReadNeedsGet(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{user: admin}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	hdr := map[string]string{"Authorization": "Bearer t"}
	if code := serve(h, "GET", "/api/v1/subnets", hdr); code != http.StatusOK {
		t.Fatalf("GET got %d, want 200", code)
	}
	if code := serve(h, "POST", "/api/v1/subnets", hdr); code != http.StatusForbidden {
		t.Fatalf("POST got %d, want 403", code)
	}
	if *calls != 1 {
		t.Fatalf("next ran %d times, want 1", *calls)
	}
}

func TestGate_HealthBypasses(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{}, fakeAuthorizer{})
	for _, p := range []string{"/healthz", "/readyz"} {
		if code := serve(h, "GET", p, nil); code != http.StatusOK {
			t.Fatalf("%s got %d, want 200", p, code)
		}
	}
	if *calls != 2 {
		t.Fatalf("next ran %d times, want 2", *calls)
	}
}

func TestGate_PutsUserInContext(t *testing.T) {
	var got *UserInfo
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = GetUserFromContext(r.Context()) })
	h := Gate(next, fakeReviewer{user: admin}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	serve(h, "GET", "/api/v1/subnets", map[string]string{"Authorization": "Bearer t"})
	if got == nil || got.Name != "alice" {
		t.Fatalf("user not in context: %+v", got)
	}
}

func TestGate_PutsCallerTokenInContext(t *testing.T) {
	var got string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = TokenFromContext(r.Context()) })
	h := Gate(next, fakeReviewer{user: admin}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	serve(h, "GET", "/api/v1/subnets", map[string]string{"Authorization": "Bearer abc.def"})
	if got != "abc.def" {
		t.Fatalf("token in context = %q, want the caller's bearer token", got)
	}
	if TokenFromContext(context.Background()) != "" {
		t.Error("a context the gate never touched must hold no token")
	}
}

func TestTokenReviewer_CachesByToken(t *testing.T) {
	cs := fake.NewSimpleClientset()
	reviews := 0
	cs.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		reviews++
		return true, &authnv1.TokenReview{Status: authnv1.TokenReviewStatus{
			Authenticated: true,
			User:          authnv1.UserInfo{Username: "alice", Groups: []string{"admins"}},
		}}, nil
	})
	tr := NewTokenReviewer(cs, time.Minute)
	for i := 0; i < 2; i++ {
		u, err := tr.Review(context.Background(), "tok")
		if err != nil || u == nil || u.Name != "alice" {
			t.Fatalf("review %d: %+v, %v", i, u, err)
		}
	}
	if reviews != 1 {
		t.Fatalf("got %d TokenReviews, want 1", reviews)
	}
	if _, err := tr.Review(context.Background(), "other"); err != nil {
		t.Fatal(err)
	}
	if reviews != 2 {
		t.Fatalf("got %d TokenReviews after a second token, want 2", reviews)
	}
}

func TestTokenReviewer_RejectedTokenIsNil(t *testing.T) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authnv1.TokenReview{}, nil
	})
	u, err := NewTokenReviewer(cs, time.Minute).Review(context.Background(), "bad")
	if err != nil || u != nil {
		t.Fatalf("got %+v, %v; want nil, nil", u, err)
	}
}

func TestAuthorizer_AsksAboutVPCNetworking(t *testing.T) {
	cs := fake.NewSimpleClientset()
	var seen *authzv1.SubjectAccessReview
	cs.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		seen = a.(k8stesting.CreateAction).GetObject().(*authzv1.SubjectAccessReview)
		return true, &authzv1.SubjectAccessReview{Status: authzv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	ok, err := NewAuthorizer(cs).Allowed(context.Background(), admin, "update")
	if err != nil || !ok {
		t.Fatalf("got %v, %v", ok, err)
	}
	ra := seen.Spec.ResourceAttributes
	if seen.Spec.User != "alice" || ra.Group != "vpc.rovs.ibm.com" || ra.Resource != "vpcnetworking" ||
		ra.Verb != "update" || ra.Namespace != "" {
		t.Fatalf("unexpected SAR: %+v", seen.Spec)
	}
}

func TestGate_HeadNeedsGet(t *testing.T) {
	h, calls := gateFixture(fakeReviewer{user: admin}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	if code := serve(h, "HEAD", "/api/v1/subnets", map[string]string{"Authorization": "Bearer t"}); code != http.StatusOK {
		t.Fatalf("HEAD got %d, want 200", code)
	}
	if *calls != 1 {
		t.Fatalf("next ran %d times, want 1", *calls)
	}
}

func TestGate_BearerSchemeIsCaseInsensitive(t *testing.T) {
	h, _ := gateFixture(fakeReviewer{user: admin}, fakeAuthorizer{verbs: map[string]bool{"get": true}})
	for _, v := range []string{"bearer t", "BEARER t", "Bearer t"} {
		if code := serve(h, "GET", "/api/v1/subnets", map[string]string{"Authorization": v}); code != http.StatusOK {
			t.Errorf("%q got %d, want 200", v, code)
		}
	}
	if code := serve(h, "GET", "/api/v1/subnets", map[string]string{"Authorization": "Basic dDp0"}); code != http.StatusUnauthorized {
		t.Errorf("Basic got %d, want 401", code)
	}
}

func authenticated(name string) *authnv1.TokenReview {
	return &authnv1.TokenReview{Status: authnv1.TokenReviewStatus{
		Authenticated: true, User: authnv1.UserInfo{Username: name},
	}}
}

func TestTokenReviewer_CacheExpiresAfterTTL(t *testing.T) {
	cs := fake.NewSimpleClientset()
	reviews := 0
	cs.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		reviews++
		return true, authenticated("alice"), nil
	})
	tr := NewTokenReviewer(cs, time.Minute).(*tokenReviewer)

	for _, at := range []time.Duration{0, 59 * time.Second, 61 * time.Second} {
		tr.now = func() time.Time { return time.Unix(0, 0).Add(at) }
		if _, err := tr.Review(context.Background(), "tok"); err != nil {
			t.Fatal(err)
		}
	}
	if reviews != 2 {
		t.Fatalf("got %d TokenReviews, want 2 (cached at 59s, fresh at 61s)", reviews)
	}
}

func TestTokenReviewer_ErrorIsNotCached(t *testing.T) {
	cs := fake.NewSimpleClientset()
	reviews := 0
	cs.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		reviews++
		if reviews == 1 {
			return true, nil, errors.New("api down")
		}
		return true, authenticated("alice"), nil
	})
	tr := NewTokenReviewer(cs, time.Minute)
	if _, err := tr.Review(context.Background(), "tok"); err == nil {
		t.Fatal("first review must fail")
	}
	u, err := tr.Review(context.Background(), "tok")
	if err != nil || u == nil || u.Name != "alice" {
		t.Fatalf("second review: %+v, %v", u, err)
	}
	if reviews != 2 {
		t.Fatalf("got %d TokenReviews, want 2", reviews)
	}
}

func TestTokenReviewer_TokensDoNotShareIdentity(t *testing.T) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		tok := a.(k8stesting.CreateAction).GetObject().(*authnv1.TokenReview).Spec.Token
		return true, authenticated("user-of-" + tok), nil
	})
	tr := NewTokenReviewer(cs, time.Minute)
	for _, tok := range []string{"a", "b", "a", "b"} {
		u, err := tr.Review(context.Background(), tok)
		if err != nil || u.Name != "user-of-"+tok {
			t.Fatalf("token %q resolved to %+v, %v", tok, u, err)
		}
	}
}

// The token's scopes and UID reach every access review, so a scoped token is
// judged by its scope, not by the user's full rights.
func TestTokenReviewer_KeepsScopesAndUID(t *testing.T) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authnv1.TokenReview{Status: authnv1.TokenReviewStatus{
			Authenticated: true,
			User: authnv1.UserInfo{Username: "alice", UID: "u-1",
				Extra: map[string]authnv1.ExtraValue{"scopes.authorization.openshift.io": {"user:info"}}},
		}}, nil
	})
	u, err := NewTokenReviewer(cs, time.Minute).Review(context.Background(), "tok")
	if err != nil || u.UID != "u-1" || len(u.Extra["scopes.authorization.openshift.io"]) != 1 {
		t.Fatalf("got %+v, %v", u, err)
	}
}

func TestAuthorizer_SendsScopesAndUID(t *testing.T) {
	cs := fake.NewSimpleClientset()
	var seen *authzv1.SubjectAccessReview
	cs.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		seen = a.(k8stesting.CreateAction).GetObject().(*authzv1.SubjectAccessReview)
		return true, &authzv1.SubjectAccessReview{Status: authzv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	u := &UserInfo{Name: "alice", UID: "u-1", Extra: map[string][]string{"scopes.authorization.openshift.io": {"user:info"}}}
	if _, err := NewAuthorizer(cs).Allowed(context.Background(), u, "update"); err != nil {
		t.Fatal(err)
	}
	if seen.Spec.UID != "u-1" || len(seen.Spec.Extra["scopes.authorization.openshift.io"]) != 1 {
		t.Fatalf("access review %+v carries no scopes or UID", seen.Spec)
	}
}
