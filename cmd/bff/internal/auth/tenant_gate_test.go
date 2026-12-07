package auth

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type fakeResolver struct {
	tenants []TenantAccess
	err     error
	calls   int
}

func (f *fakeResolver) Resolve(context.Context, *UserInfo) ([]TenantAccess, error) {
	f.calls++
	return f.tenants, f.err
}

// tenantGate builds the gate with the class table replaced, so the tests do not
// depend on which real routes are open to tenants.
func tenantGate(res TenantResolver, az Authorizer, classes map[string]Class) (http.Handler, *[]context.Context) {
	var seen []context.Context
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Context())
		w.WriteHeader(http.StatusOK)
	})
	opts := GateOptions{
		Tenants: res,
		Class: func(path string) Class {
			if c, ok := classes[path]; ok {
				return c
			}
			return Platform
		},
	}
	return GateWithOptions(next, fakeReviewer{user: &UserInfo{Name: "tess"}}, az, opts), &seen
}

var noPlatformRights = fakeAuthorizer{verbs: map[string]bool{}}
var bearer = map[string]string{"Authorization": "Bearer t"}

func TestTenantGate_WithoutResolverATenantUserIsRefusedEverywhere(t *testing.T) {
	h, seen := tenantGate(nil, noPlatformRights, map[string]Class{"/api/v1/vpcvms": Tenant})
	if code := serve(h, "GET", "/api/v1/vpcvms", bearer); code != http.StatusForbidden {
		t.Fatalf("got %d, want 403 (today's behaviour)", code)
	}
	if len(*seen) != 0 {
		t.Fatal("next handler must not run")
	}
}

func TestTenantGate_PlatformAdminPassesAndTheResolverIsNotAsked(t *testing.T) {
	res := &fakeResolver{}
	h, seen := tenantGate(res, fakeAuthorizer{verbs: map[string]bool{"get": true}}, map[string]Class{"/api/v1/vpcvms": Tenant})
	if code := serve(h, "GET", "/api/v1/vpcvms", bearer); code != http.StatusOK {
		t.Fatalf("got %d, want 200", code)
	}
	if res.calls != 0 {
		t.Fatal("a platform admin needs no tenant lookup")
	}
	if !IsPlatformAdmin((*seen)[0]) || len(TenantsFromContext((*seen)[0])) != 0 {
		t.Fatal("context must say platform admin with no tenant list")
	}
}

func TestTenantGate_TenantUserOnATenantRouteGetsTheirTenants(t *testing.T) {
	res := &fakeResolver{tenants: []TenantAccess{{Name: "blue", Role: "admin", Namespaces: []string{"blue-a"}}}}
	h, seen := tenantGate(res, noPlatformRights, map[string]Class{"/api/v1/vpcvms": Tenant})
	if code := serve(h, "GET", "/api/v1/vpcvms", bearer); code != http.StatusOK {
		t.Fatalf("got %d, want 200", code)
	}
	ctx := (*seen)[0]
	got := TenantsFromContext(ctx)
	if IsPlatformAdmin(ctx) || len(got) != 1 || got[0].Name != "blue" || got[0].Namespaces[0] != "blue-a" {
		t.Fatalf("context = platform %v tenants %+v", IsPlatformAdmin(ctx), got)
	}
}

func TestTenantGate_TenantUserOnAPlatformOrPendingRouteIsRefusedWithoutALookup(t *testing.T) {
	for _, c := range []Class{Platform, Pending} {
		res := &fakeResolver{tenants: []TenantAccess{{Name: "blue", Role: "admin"}}}
		h, seen := tenantGate(res, noPlatformRights, map[string]Class{"/api/v1/subnets": c})
		if code := serve(h, "GET", "/api/v1/subnets", bearer); code != http.StatusForbidden {
			t.Fatalf("class %v: got %d, want 403", c, code)
		}
		if res.calls != 0 || len(*seen) != 0 {
			t.Fatalf("class %v: resolver called %d times, handler ran %d times", c, res.calls, len(*seen))
		}
	}
}

func TestTenantGate_ARouteWithNoClassIsClosedToTenants(t *testing.T) {
	res := &fakeResolver{tenants: []TenantAccess{{Name: "blue", Role: "admin"}}}
	h, _ := tenantGate(res, noPlatformRights, map[string]Class{})
	if code := serve(h, "GET", "/api/v1/brand-new", bearer); code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", code)
	}
}

func TestTenantGate_ResolverFailureIs503ForTenantRoutesAndPlatformAdminsCarryOn(t *testing.T) {
	res := &fakeResolver{err: errors.New("tenant list unreadable")}
	classes := map[string]Class{"/api/v1/vpcvms": Tenant}
	h, _ := tenantGate(res, noPlatformRights, classes)
	if code := serve(h, "GET", "/api/v1/vpcvms", bearer); code != http.StatusServiceUnavailable {
		t.Fatalf("tenant user: got %d, want 503", code)
	}
	h2, _ := tenantGate(res, fakeAuthorizer{verbs: map[string]bool{"get": true}}, classes)
	if code := serve(h2, "GET", "/api/v1/vpcvms", bearer); code != http.StatusOK {
		t.Fatalf("platform admin: got %d, want 200", code)
	}
}

func TestTenantGate_NoTenantsIs403(t *testing.T) {
	h, _ := tenantGate(&fakeResolver{}, noPlatformRights, map[string]Class{"/api/v1/vpcvms": Tenant})
	if code := serve(h, "GET", "/api/v1/vpcvms", bearer); code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", code)
	}
}

func TestTenantGate_ViewerCannotWrite_AdminCan(t *testing.T) {
	classes := map[string]Class{"/api/v1/vpcvms": Tenant}
	viewer := &fakeResolver{tenants: []TenantAccess{{Name: "blue", Role: "viewer"}}}
	h, _ := tenantGate(viewer, noPlatformRights, classes)
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if code := serve(h, m, "/api/v1/vpcvms", bearer); code != http.StatusForbidden {
			t.Errorf("viewer %s: got %d, want 403", m, code)
		}
	}
	if code := serve(h, "GET", "/api/v1/vpcvms", bearer); code != http.StatusOK {
		t.Errorf("viewer GET: got %d, want 200", code)
	}
	adm := &fakeResolver{tenants: []TenantAccess{{Name: "blue", Role: "admin"}}}
	h2, _ := tenantGate(adm, noPlatformRights, classes)
	if code := serve(h2, "POST", "/api/v1/vpcvms", bearer); code != http.StatusOK {
		t.Errorf("admin POST: got %d, want 200", code)
	}
}

func TestTenantGate_ViewerInOneTenantAndAdminInAnotherMayWrite(t *testing.T) {
	// The handler decides which tenant a write belongs to; the gate only lets
	// through a caller who is an admin somewhere.
	res := &fakeResolver{tenants: []TenantAccess{{Name: "a", Role: "viewer"}, {Name: "b", Role: "admin"}}}
	h, _ := tenantGate(res, noPlatformRights, map[string]Class{"/api/v1/vpcvms": Tenant})
	if code := serve(h, "POST", "/api/v1/vpcvms", bearer); code != http.StatusOK {
		t.Fatalf("got %d, want 200", code)
	}
}

func TestTenantAccess_CanWriteIn(t *testing.T) {
	ts := []TenantAccess{{Name: "a", Role: "viewer", Namespaces: []string{"a1"}}, {Name: "b", Role: "admin", Namespaces: []string{"b1"}}}
	if CanWriteInNamespace(ts, "a1") || !CanWriteInNamespace(ts, "b1") || CanWriteInNamespace(ts, "other") {
		t.Fatal("CanWriteInNamespace wrong")
	}
	if !CanReadNamespace(ts, "a1") || CanReadNamespace(ts, "other") {
		t.Fatal("CanReadNamespace wrong")
	}
}

// --- the resolver ---

type fakeTenantLister struct {
	tenants []TenantInfo
	err     error
	calls   int
}

func (f *fakeTenantLister) List(context.Context) ([]TenantInfo, error) {
	f.calls++
	return f.tenants, f.err
}

type fakeAccessChecker struct {
	allowed map[string]bool // "tenant/verb"
	err     error
	asked   []string
}

func (f *fakeAccessChecker) AllowedFor(_ context.Context, _ *UserInfo, tenant, verb string) (bool, error) {
	f.asked = append(f.asked, tenant+"/"+verb)
	return f.allowed[tenant+"/"+verb], f.err
}

func newResolver(l *fakeTenantLister, c *fakeAccessChecker, now *time.Time) TenantResolver {
	return NewTenantResolver(l, c, 30*time.Second, func() time.Time { return *now })
}

func TestTenantResolver_ReturnsOnlyTenantsTheUserMayGet(t *testing.T) {
	l := &fakeTenantLister{tenants: []TenantInfo{{Name: "blue", Namespaces: []string{"b1"}}, {Name: "red", Namespaces: []string{"r1"}}, {Name: "green", Namespaces: []string{"g1"}}}}
	c := &fakeAccessChecker{allowed: map[string]bool{"blue/get": true, "blue/update": true, "red/get": true}}
	now := time.Now()
	got, err := newResolver(l, c, &now).Resolve(context.Background(), &UserInfo{Name: "u"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range got {
		names = append(names, g.Name+":"+g.Role)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "blue:admin,red:viewer" {
		t.Fatalf("got %v", names)
	}
}

func TestTenantResolver_AnswersAreCachedForThirtySecondsThenRefreshed(t *testing.T) {
	l := &fakeTenantLister{tenants: []TenantInfo{{Name: "blue"}}}
	c := &fakeAccessChecker{allowed: map[string]bool{"blue/get": true}}
	now := time.Now()
	r := newResolver(l, c, &now)
	u := &UserInfo{Name: "u"}
	for i := 0; i < 3; i++ {
		if _, err := r.Resolve(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	if l.calls != 1 || len(c.asked) != 2 {
		t.Fatalf("within 30 s: list %d, checks %d (want 1 and 2: get and update)", l.calls, len(c.asked))
	}
	now = now.Add(31 * time.Second)
	c.allowed = map[string]bool{} // member removed
	got, _ := r.Resolve(context.Background(), u)
	if len(got) != 0 {
		t.Fatalf("a removed member still has access after the cache expired: %+v", got)
	}
}

func TestTenantResolver_CacheIsPerUser(t *testing.T) {
	l := &fakeTenantLister{tenants: []TenantInfo{{Name: "blue"}}}
	c := &fakeAccessChecker{allowed: map[string]bool{"blue/get": true}}
	now := time.Now()
	r := newResolver(l, c, &now)
	if _, err := r.Resolve(context.Background(), &UserInfo{Name: "u1"}); err != nil {
		t.Fatal(err)
	}
	c.allowed = map[string]bool{}
	got, _ := r.Resolve(context.Background(), &UserInfo{Name: "u2"})
	if len(got) != 0 {
		t.Fatal("u2 received u1's cached answer")
	}
}

func TestUserKey_TokensWithDifferentScopesAreDifferentUsers(t *testing.T) {
	a := &UserInfo{Name: "u", UID: "1", Groups: []string{"g"}, Extra: map[string][]string{"scopes.authorization.openshift.io": {"user:info"}}}
	b := &UserInfo{Name: "u", UID: "1", Groups: []string{"g"}, Extra: map[string][]string{"scopes.authorization.openshift.io": {"user:full"}}}
	none := &UserInfo{Name: "u", UID: "1", Groups: []string{"g"}}
	if userKey(a) == userKey(b) || userKey(a) == userKey(none) || userKey(b) == userKey(none) {
		t.Fatal("tokens with different scopes share one cache key")
	}
}

func TestUserKey_ExtraOrderDoesNotMatter(t *testing.T) {
	a := &UserInfo{Name: "u", Extra: map[string][]string{"x": {"b", "a"}, "y": {"c"}, "z": {"d"}}}
	b := &UserInfo{Name: "u", Extra: map[string][]string{"z": {"d"}, "y": {"c"}, "x": {"a", "b"}}}
	for i := 0; i < 20; i++ {
		if userKey(a) != userKey(b) {
			t.Fatal("same extra in a different order gave a different key")
		}
	}
}

func TestUserKey_NilAndEmptyExtraAreTheSame(t *testing.T) {
	if userKey(&UserInfo{Name: "u"}) != userKey(&UserInfo{Name: "u", Extra: map[string][]string{}}) {
		t.Fatal("nil and empty extra differ")
	}
}

func TestUserKey_ExtraBoundariesCannotBeForged(t *testing.T) {
	a := &UserInfo{Name: "u", Extra: map[string][]string{"x": {"a", "b"}}}
	b := &UserInfo{Name: "u", Extra: map[string][]string{"x": {"a"}, "b": {}}}
	c := &UserInfo{Name: "u", Extra: map[string][]string{"x": {"ab"}}}
	if userKey(a) == userKey(b) || userKey(a) == userKey(c) {
		t.Fatal("different extra maps produced the same key")
	}
}

func TestTenantResolver_CacheIsPerScope(t *testing.T) {
	l := &fakeTenantLister{tenants: []TenantInfo{{Name: "blue"}}}
	c := &fakeAccessChecker{allowed: map[string]bool{"blue/get": true}}
	now := time.Now()
	r := newResolver(l, c, &now)
	wide := &UserInfo{Name: "u", Extra: map[string][]string{"scopes": {"user:full"}}}
	if _, err := r.Resolve(context.Background(), wide); err != nil {
		t.Fatal(err)
	}
	c.allowed = map[string]bool{}
	narrow := &UserInfo{Name: "u", Extra: map[string][]string{"scopes": {"user:info"}}}
	got, _ := r.Resolve(context.Background(), narrow)
	if len(got) != 0 {
		t.Fatal("a narrowly scoped token received the answer cached for a wider one")
	}
}

func TestTenantResolver_FailsClosed(t *testing.T) {
	now := time.Now()
	l := &fakeTenantLister{err: errors.New("cannot list")}
	if _, err := newResolver(l, &fakeAccessChecker{}, &now).Resolve(context.Background(), &UserInfo{Name: "u"}); err == nil {
		t.Fatal("an unreadable tenant list must be an error")
	}
	l2 := &fakeTenantLister{tenants: []TenantInfo{{Name: "blue"}}}
	if _, err := newResolver(l2, &fakeAccessChecker{err: errors.New("sar down")}, &now).Resolve(context.Background(), &UserInfo{Name: "u"}); err == nil {
		t.Fatal("a failed access review must be an error, not an empty list")
	}
}

func TestAccessChecker_AsksWithTheResourceNameAndTheUsersScopes(t *testing.T) {
	cs := fake.NewSimpleClientset()
	var seen *authzv1.SubjectAccessReview
	cs.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		seen = a.(k8stesting.CreateAction).GetObject().(*authzv1.SubjectAccessReview)
		return true, &authzv1.SubjectAccessReview{Status: authzv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	u := &UserInfo{Name: "u", Groups: []string{"g"}, UID: "uid-1", Extra: map[string][]string{"scopes": {"user:full"}}}
	ok, err := NewTenantAccessChecker(cs).AllowedFor(context.Background(), u, "blue", "update")
	if err != nil || !ok {
		t.Fatalf("ok %v err %v", ok, err)
	}
	ra := seen.Spec.ResourceAttributes
	if ra.Resource != "vpcnetworking" || ra.Name != "blue" || ra.Verb != "update" || ra.Group != "vpc.rovs.ibm.com" {
		t.Fatalf("review asked %+v", ra)
	}
	if seen.Spec.User != "u" || seen.Spec.UID != "uid-1" || len(seen.Spec.Extra["scopes"]) != 1 {
		t.Fatalf("the review must carry the caller's identity and scopes: %+v", seen.Spec)
	}
}

func TestClassOf_UnknownIsPlatform_PrefixAndExactMatch(t *testing.T) {
	if ClassOf("/api/v1/never-heard-of-it") != Platform {
		t.Fatal("an unclassified path must be Platform")
	}
	if ClassOf("/api/v1/pars") != Pending || ClassOf("/api/v1/pars/abc") != Pending {
		t.Fatal("pars and its subtree are Pending")
	}
	if ClassOf("/api/v1/vpcvms") != Tenant || ClassOf("/api/v1/vpcvms/ns/abc") != Tenant {
		t.Fatal("vpcvms and its subtree are open to tenants")
	}
	if ClassOf("/api/v1/vpcvmsX") != Platform {
		t.Fatal("a path that only starts with a pattern's text must not match an exact pattern")
	}
	if ClassOf("/api/v1/subnets/s1/metrics") != Platform {
		t.Fatal("subnets subtree is Platform")
	}
}

func TestClassOf_RoutesOpenToTenantsAreExactlyTheScopedOnes(t *testing.T) {
	// A route joins this list only together with the tests that show another
	// tenant's items stay out of its answers (handler/tenant_isolation_test.go).
	open := map[string]bool{}
	for _, rc := range routeClasses {
		if rc.class == Tenant || rc.class == TenantRead {
			open[rc.pattern] = true
		}
	}
	want := []string{
		"/api/v1/vpcvms", "/api/v1/vpcvms/", "/api/v1/network-gateways", "/api/v1/network-gateways/",
		"/api/v1/loadbalancers", "/api/v1/loadbalancers/", "/api/v1/site-vpns", "/api/v1/site-vpns/",
		"/api/v1/floating-ips", "/api/v1/floating-ips/", "/api/v1/security-groups", "/api/v1/security-groups/",
		"/api/v1/namespaces", "/api/v1/tenants", "/api/v1/tenants/", "/api/v1/cluster-info",
		"/api/v1/firewall/rules", "/api/v1/firewall/groups", "/api/v1/firewall/groups/",
		"/api/v1/firewall/policies", "/api/v1/firewall/policies/",
	}
	if len(open) != len(want) {
		t.Fatalf("routes open to tenants: %v", open)
	}
	for _, w := range want {
		if !open[w] {
			t.Errorf("%s should be open to tenants", w)
		}
	}
}

func TestTenantLister_ReadsNamesAndNamespaces(t *testing.T) {
	scheme := runtime.NewScheme()
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "Tenant",
		"metadata": map[string]interface{}{"name": "blue"},
		"spec":     map[string]interface{}{"namespaces": []interface{}{"blue-a", "blue-b"}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{tenantGVR: "TenantList"}, obj)
	got, err := NewTenantLister(dyn).List(context.Background())
	if err != nil || len(got) != 1 || got[0].Name != "blue" || strings.Join(got[0].Namespaces, ",") != "blue-a,blue-b" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestTenantGate_TenantReadRouteLetsATenantUserReadButNeverWrite(t *testing.T) {
	res := &fakeResolver{tenants: []TenantAccess{{Name: "blue", Role: "admin", Namespaces: []string{"b"}}}}
	h, _ := tenantGate(res, noPlatformRights, map[string]Class{"/api/v1/floating-ips": TenantRead})
	if code := serve(h, "GET", "/api/v1/floating-ips", bearer); code != http.StatusOK {
		t.Errorf("GET: got %d, want 200", code)
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if code := serve(h, m, "/api/v1/floating-ips", bearer); code != http.StatusForbidden {
			t.Errorf("%s by a tenant admin: got %d, want 403", m, code)
		}
	}
}

func TestClassOf_SubroutesThatStayWithThePlatform(t *testing.T) {
	for _, p := range []string{
		"/api/v1/network-gateways/gw1/leases",
		"/api/v1/tenants/unassigned",
		"/api/v1/tenants/blue/assign",
	} {
		if got := ClassOf(p); got != Platform {
			t.Errorf("%s = %v, want Platform", p, got)
		}
	}
	if ClassOf("/api/v1/network-gateways/gw1") != Tenant || ClassOf("/api/v1/network-gateways/gw1/metrics/summary") != Tenant {
		t.Error("a gateway and its metrics are open to tenants")
	}
	if ClassOf("/api/v1/tenants") != TenantRead || ClassOf("/api/v1/tenants/blue") != TenantRead {
		t.Error("a tenant user may read their own tenants")
	}
}

func TestTenantResolver_CarriesTheSecurityGroupsATenantMayUse(t *testing.T) {
	l := &fakeTenantLister{tenants: []TenantInfo{{Name: "blue", Namespaces: []string{"b"}, SecurityGroupIDs: []string{"sg-1", "sg-2"}}}}
	c := &fakeAccessChecker{allowed: map[string]bool{"blue/get": true}}
	now := time.Now()
	got, err := newResolver(l, c, &now).Resolve(context.Background(), &UserInfo{Name: "u"})
	if err != nil || len(got) != 1 || strings.Join(got[0].SecurityGroupIDs, ",") != "sg-1,sg-2" {
		t.Fatalf("got %+v err %v", got, err)
	}
}
