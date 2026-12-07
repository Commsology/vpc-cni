package handler

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// registeredPatterns lists the route patterns router.go gives to the mux.
func registeredPatterns(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "router.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
			return true
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			s, err := strconv.Unquote(lit.Value)
			if err == nil {
				out = append(out, s)
			}
		}
		return true
	})
	return out
}

// A route added later is closed to tenant users until someone decides. The
// decision is a line in the class table; this test fails until it is there.
func TestEveryRegisteredRouteHasAClass(t *testing.T) {
	patterns := registeredPatterns(t)
	if len(patterns) < 40 {
		t.Fatalf("found only %d routes in router.go; the parser is probably missing them", len(patterns))
	}
	for _, p := range patterns {
		if !auth.HasClass(p) {
			t.Errorf("route %s has no class: add it to routeClasses in cmd/bff/internal/auth/tenants.go", p)
		}
	}
}

type tenantUserReviewer struct{}

func (tenantUserReviewer) Review(context.Context, string) (*auth.UserInfo, error) {
	return &auth.UserInfo{Name: "tess"}, nil
}

type noPlatformRights struct{}

func (noPlatformRights) Allowed(context.Context, *auth.UserInfo, string) (bool, error) {
	return false, nil
}

type everyoneIsAdminOfBlue struct{ asked int }

func (r *everyoneIsAdminOfBlue) Resolve(context.Context, *auth.UserInfo) ([]auth.TenantAccess, error) {
	r.asked++
	return []auth.TenantAccess{{Name: "blue", Role: "admin", Namespaces: []string{"blue-a"}}}, nil
}

// With the real class table, a tenant user who belongs to a tenant is refused on
// every route that is not open to tenants. The open routes are tested one by one
// in tenant_isolation_test.go.
func TestTenantUserIsRefusedOnEveryRoute_ThatIsNotOpenToTenants(t *testing.T) {
	res := &everyoneIsAdminOfBlue{}
	ran := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran++ })
	gate := auth.GateWithOptions(next, tenantUserReviewer{}, noPlatformRights{}, auth.GateOptions{Tenants: res})
	for _, p := range registeredPatterns(t) {
		if p == "/healthz" || p == "/readyz" {
			continue // the gate lets the probes through for everyone
		}
		if c := auth.ClassOf(p); c == auth.Tenant || c == auth.TenantRead {
			continue
		}
		for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			req := httptest.NewRequest(m, p, nil)
			req.Header.Set("Authorization", "Bearer t")
			rec := httptest.NewRecorder()
			gate.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: got %d, want 403", m, p, rec.Code)
			}
		}
	}
	if ran != 0 || res.asked != 0 {
		t.Fatalf("a handler ran %d times and the tenant lookup ran %d times", ran, res.asked)
	}
}
