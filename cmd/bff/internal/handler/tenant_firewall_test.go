package handler

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func tenantObjFor(name string, age time.Duration, namespaces []any, extra map[string]any) *unstructured.Unstructured {
	spec := map[string]any{"namespaces": namespaces}
	for k, v := range extra {
		spec[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "Tenant",
		"metadata": map[string]any{"name": name, "creationTimestamp": metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(age)).Format(time.RFC3339)},
		"spec":     spec,
	}}
}

func fwObj(kind, name, tenant string, spec map[string]any) *unstructured.Unstructured {
	if spec == nil {
		spec = map[string]any{}
	}
	if tenant != "" {
		spec["tenant"] = tenant
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": kind,
		"metadata": map[string]any{"name": name},
		"spec":     spec,
	}}
}

type fwRig struct {
	h   http.Handler
	dyn *dynamicfake.FakeDynamicClient
}

// fwServer runs the real routes behind the real gate with tenant firewall
// writes switched on. The cluster holds two tenants and a platform group.
func fwServer(t *testing.T, writes bool, ts ...auth.TenantAccess) fwRig {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		workloadGroupGVR: "WorkloadGroupList", firewallPolicyGVR: "FirewallPolicyList", tenantGVR: "TenantList",
		vpcvmGVR: "VPCVirtualMachineList", vpcNetworkGatewayGVR: "VPCNetworkGatewayList",
		vpcLoadBalancerGVR: "VPCLoadBalancerList", vpcSiteVPNGVR: "VPCSiteVPNList", floatingIPCRGVR: "FloatingIPList",
	})
	ctx := context.Background()
	for _, o := range []*unstructured.Unstructured{
		tenantObjFor("blue", 0, []any{"blue-a", "blue-b"}, nil),
		tenantObjFor("red", time.Hour, []any{"red-a"}, nil),
	} {
		if _, err := dyn.Resource(tenantGVR).Create(ctx, o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for gvr, objs := range map[schema.GroupVersionResource][]*unstructured.Unstructured{
		workloadGroupGVR: {
			fwObj("WorkloadGroup", "blue--db", "blue", map[string]any{"namespaces": []any{"blue-a"}}),
			fwObj("WorkloadGroup", "red--db", "red", map[string]any{"namespaces": []any{"red-a"}}),
			fwObj("WorkloadGroup", "platform-db", "", map[string]any{}),
		},
		firewallPolicyGVR: {
			fwObj("FirewallPolicy", "blue--p", "blue", map[string]any{"category": "Application", "appliedTo": []any{"blue--db"}}),
			fwObj("FirewallPolicy", "red--p", "red", map[string]any{"category": "Application", "appliedTo": []any{"red--db"}}),
			fwObj("FirewallPolicy", "platform-p", "", map[string]any{"category": "Emergency", "appliedTo": []any{"platform-db"}}),
		},
	} {
		for _, o := range objs {
			if _, err := dyn.Resource(gvr).Create(ctx, o, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), kubefake.NewSimpleClientset(), dyn,
		ClusterInfo{Mode: "unmanaged", VPCID: testVPC, ClusterID: "abc", OwnDyn: dyn, TenantFirewall: writes})
	return fwRig{h: auth.GateWithOptions(mux, stubReviewer{user: &auth.UserInfo{Name: "tess"}}, denyAll{}, auth.GateOptions{Tenants: staticResolver{ts: ts}}), dyn: dyn}
}

func (f fwRig) group(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	g, err := f.dyn.Resource(workloadGroupGVR).Get(t.Context(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (f fwRig) policy(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	p, err := f.dyn.Resource(firewallPolicyGVR).Get(t.Context(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func jsonBody(v any) string { b, _ := json.Marshal(v); return string(b) }

func groupBody(name string, spec map[string]any) string {
	return jsonBody(map[string]any{"metadata": map[string]any{"name": name}, "spec": spec})
}

func specTenant(o *unstructured.Unstructured) string {
	v, _, _ := unstructured.NestedString(o.Object, "spec", "tenant")
	return v
}

func TestTenantFirewall_CreateGroupStampsTheTenantFromTheToken(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	rec := asTenant(f.h, "POST", "/api/v1/firewall/groups", groupBody("blue--web", map[string]any{
		"tenant": "red", "namespaces": []any{"blue-a"}, "selector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	got := f.group(t, "blue--web")
	if got == nil || specTenant(got) != "blue" {
		t.Fatalf("the tenant comes from the token, not the body: %+v", got)
	}
}

func TestTenantFirewall_CreateGroupRefusals(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	sel := map[string]any{"matchLabels": map[string]any{"app": "web"}}
	for name, tc := range map[string]struct {
		body string
		code int
		want string
	}{
		"name without the tenant prefix": {groupBody("web", map[string]any{"namespaces": []any{"blue-a"}, "selector": sel}), 400, "must start with"},
		"another tenant's prefix":        {groupBody("red--web", map[string]any{"namespaces": []any{"blue-a"}, "selector": sel}), 400, "must start with"},
		"no namespaces":                  {groupBody("blue--web", map[string]any{"selector": sel}), 422, "must list its namespaces"},
		"a foreign namespace":            {groupBody("blue--web", map[string]any{"namespaces": []any{"blue-a", "red-a"}, "selector": sel}), 422, `namespace "red-a" is not in tenant "blue"`},
		"not json":                       {`{`, 400, ""},
	} {
		rec := asTenant(f.h, "POST", "/api/v1/firewall/groups", tc.body)
		if rec.Code != tc.code || !strings.Contains(answerMessage(rec.Body.Bytes()), tc.want) {
			t.Errorf("%s: %d %s, want %d mentioning %q", name, rec.Code, rec.Body, tc.code, tc.want)
		}
		if f.group(t, "blue--web") != nil || f.group(t, "web") != nil || f.group(t, "red--web") != nil {
			t.Errorf("%s: nothing may be written", name)
		}
	}
}

func TestTenantFirewall_CreatePolicyRefusals(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	app := func(extra map[string]any) map[string]any {
		s := map[string]any{"category": "Application", "sequence": 5, "appliedTo": []any{"blue--db"},
			"rules": []any{map[string]any{"name": "r", "action": "allow", "direction": "in", "peers": []any{map[string]any{"any": true}}}}}
		for k, v := range extra {
			s[k] = v
		}
		return s
	}
	foreignPeer := app(nil)
	foreignPeer["rules"] = []any{map[string]any{"name": "r", "action": "allow", "direction": "in", "peers": []any{map[string]any{"group": "red--db"}}}}
	for name, tc := range map[string]struct {
		spec map[string]any
		want string
	}{
		"emergency category":             {app(map[string]any{"category": "Emergency"}), "Application category only"},
		"default category":               {app(map[string]any{"category": "Default", "defaultAction": "deny", "acknowledge": true}), "Application category only"},
		"another tenant's group applied": {app(map[string]any{"appliedTo": []any{"red--db"}}), genericGroupMsg},
		"a platform group applied":       {app(map[string]any{"appliedTo": []any{"platform-db"}}), genericGroupMsg},
		"another tenant's group as peer": {foreignPeer, genericGroupMsg},
		"a group that does not exist":    {app(map[string]any{"appliedTo": []any{"blue--ghost"}}), genericGroupMsg},
	} {
		rec := asTenant(f.h, "POST", "/api/v1/firewall/policies", groupBody("blue--new", tc.spec))
		if rec.Code != 422 || !strings.Contains(answerMessage(rec.Body.Bytes()), tc.want) {
			t.Errorf("%s: %d %s, want 422 mentioning %q", name, rec.Code, rec.Body, tc.want)
		}
		if f.policy(t, "blue--new") != nil {
			t.Errorf("%s: nothing may be written", name)
		}
	}
	rec := asTenant(f.h, "POST", "/api/v1/firewall/policies", groupBody("blue--new", app(nil)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("a policy inside the limits: %d %s", rec.Code, rec.Body)
	}
	if got := f.policy(t, "blue--new"); got == nil || specTenant(got) != "blue" {
		t.Fatalf("stored = %+v", got)
	}
}

func TestTenantFirewall_ListsShowOnlyTheCallersTenant(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	if got := nameList(t, asTenant(f.h, "GET", "/api/v1/firewall/groups", "")); len(got) != 1 || got[0] != "blue--db" {
		t.Errorf("groups = %v", got)
	}
	if got := nameList(t, asTenant(f.h, "GET", "/api/v1/firewall/policies", "")); len(got) != 1 || got[0] != "blue--p" {
		t.Errorf("policies = %v", got)
	}
}

func TestTenantFirewall_AnotherTenantsOrAPlatformObjectIsNotFound(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/v1/firewall/groups/red--db", ""},
		{"GET", "/api/v1/firewall/groups/platform-db", ""},
		{"PUT", "/api/v1/firewall/groups/red--db", groupBody("red--db", map[string]any{"namespaces": []any{"blue-a"}})},
		{"PUT", "/api/v1/firewall/groups/platform-db", groupBody("platform-db", map[string]any{"namespaces": []any{"blue-a"}})},
		{"DELETE", "/api/v1/firewall/groups/red--db", ""},
		{"DELETE", "/api/v1/firewall/groups/platform-db", ""},
		{"GET", "/api/v1/firewall/policies/red--p", ""},
		{"DELETE", "/api/v1/firewall/policies/platform-p", ""},
		{"DELETE", "/api/v1/firewall/policies/red--p", ""},
	} {
		if rec := asTenant(f.h, tc.method, tc.path, tc.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 (%s)", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
	for _, name := range []string{"red--db", "platform-db"} {
		if f.group(t, name) == nil {
			t.Errorf("%s was deleted", name)
		}
	}
	if f.policy(t, "red--p") == nil || f.policy(t, "platform-p") == nil {
		t.Error("a policy that is not the caller's was deleted")
	}
}

func TestTenantFirewall_UpdateKeepsTheTenant_DeleteWorksOnOwn(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	rec := asTenant(f.h, "PUT", "/api/v1/firewall/groups/blue--db", groupBody("blue--db", map[string]any{"tenant": "red", "namespaces": []any{"blue-b"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	got := f.group(t, "blue--db")
	ns, _, _ := unstructured.NestedStringSlice(got.Object, "spec", "namespaces")
	if specTenant(got) != "blue" || len(ns) != 1 || ns[0] != "blue-b" {
		t.Fatalf("stored = %+v", got.Object["spec"])
	}
	if rec := asTenant(f.h, "PUT", "/api/v1/firewall/groups/blue--db", groupBody("blue--other", map[string]any{"namespaces": []any{"blue-a"}})); rec.Code != http.StatusBadRequest {
		t.Errorf("a body that names another object = %d, want 400", rec.Code)
	}
	if rec := asTenant(f.h, "DELETE", "/api/v1/firewall/policies/blue--p", ""); rec.Code != http.StatusOK {
		t.Fatalf("delete the policy that names the group: %d", rec.Code)
	}
	if rec := asTenant(f.h, "DELETE", "/api/v1/firewall/groups/blue--db", ""); rec.Code != http.StatusOK || f.group(t, "blue--db") != nil {
		t.Errorf("delete own = %d, still there: %v", rec.Code, f.group(t, "blue--db") != nil)
	}
}

func TestTenantFirewall_AViewerCannotWrite_AnAdminOfAnotherTenantCannotWriteHere(t *testing.T) {
	viewer := auth.TenantAccess{Name: "blue", Role: "viewer", Namespaces: []string{"blue-a", "blue-b"}}
	redAdmin := auth.TenantAccess{Name: "red", Role: "admin", Namespaces: []string{"red-a"}}
	f := fwServer(t, true, viewer, redAdmin)
	body := groupBody("blue--web", map[string]any{"namespaces": []any{"blue-a"}})
	if rec := asTenant(f.h, "POST", "/api/v1/firewall/groups?tenant=blue", body); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer of blue = %d, want 403", rec.Code)
	}
	if rec := asTenant(f.h, "POST", "/api/v1/firewall/groups", body); rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden {
		t.Errorf("with two tenants and no choice, got %d", rec.Code)
	}
	if rec := asTenant(f.h, "DELETE", "/api/v1/firewall/groups/blue--db", ""); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("deleting blue's group as red's admin = %d", rec.Code)
	}
	if f.group(t, "blue--web") != nil || f.group(t, "blue--db") == nil {
		t.Error("nothing may be written or deleted")
	}
}

func TestTenantFirewall_ATenantParameterIsCheckedAgainstTheToken(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	body := groupBody("red--web", map[string]any{"namespaces": []any{"red-a"}})
	if rec := asTenant(f.h, "POST", "/api/v1/firewall/groups?tenant=red", body); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("naming a tenant the token does not hold = %d", rec.Code)
	}
	if f.group(t, "red--web") != nil {
		t.Error("written")
	}
}

func TestTenantFirewall_WritesAreOffUnlessTheChartTurnsThemOn(t *testing.T) {
	f := fwServer(t, false, blueTenant)
	body := groupBody("blue--web", map[string]any{"namespaces": []any{"blue-a"}})
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/v1/firewall/groups"}, {"PUT", "/api/v1/firewall/groups/blue--db"}, {"DELETE", "/api/v1/firewall/groups/blue--db"},
		{"POST", "/api/v1/firewall/policies"}, {"DELETE", "/api/v1/firewall/policies/blue--p"},
	} {
		if rec := asTenant(f.h, tc.method, tc.path, body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 with writes off", tc.method, tc.path, rec.Code)
		}
	}
	if f.group(t, "blue--db") == nil || f.group(t, "blue--web") != nil {
		t.Error("nothing may change")
	}
	if rec := asTenant(f.h, "GET", "/api/v1/firewall/groups", ""); rec.Code != http.StatusOK {
		t.Errorf("reading stays available: %d", rec.Code)
	}
}

func TestTenantFirewall_PlatformAdminViewIsUnchanged(t *testing.T) {
	// A platform admin lists every group, whatever the tenant.
	dyn := fwServer(t, true, blueTenant).dyn
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), kubefake.NewSimpleClientset(), dyn, ClusterInfo{Mode: "unmanaged", VPCID: testVPC, OwnDyn: dyn, TenantFirewall: true})
	h := auth.GateWithOptions(mux, stubReviewer{user: &auth.UserInfo{Name: "root"}}, rootAuthorizer{}, auth.GateOptions{})
	if got := nameList(t, asTenant(h, "GET", "/api/v1/firewall/groups", "")); len(got) != 3 {
		t.Errorf("a platform admin sees all 3 groups, got %v", got)
	}
}

type rootAuthorizer struct{}

func (rootAuthorizer) Allowed(context.Context, *auth.UserInfo, string) (bool, error) {
	return true, nil
}

// answerMessage is the message of an error answer, as the client reads it.
func answerMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Error.Message
}

func policyNaming(name, tenant string, applied string, peer string) *unstructured.Unstructured {
	rules := []any{}
	if peer != "" {
		rules = append(rules, map[string]any{"name": "r", "action": "allow", "direction": "in", "peers": []any{map[string]any{"group": peer}}})
	}
	return fwObj("FirewallPolicy", name, tenant, map[string]any{"category": "Application", "appliedTo": []any{applied}, "rules": rules})
}

func TestTenantFirewall_ADeleteOfAGroupAPolicyStillNamesIsRefused(t *testing.T) {
	f := fwServer(t, true, blueTenant) // blue--p applies to blue--db
	if rec := asTenant(f.h, "DELETE", "/api/v1/firewall/groups/blue--db", ""); rec.Code != http.StatusConflict || !strings.Contains(answerMessage(rec.Body.Bytes()), "blue--p") {
		t.Fatalf("delete of a named group = %d %s, want 409 naming the policy", rec.Code, rec.Body)
	}
	if f.group(t, "blue--db") == nil {
		t.Fatal("the group must stay")
	}
	if rec := asTenant(f.h, "DELETE", "/api/v1/firewall/policies/blue--p", ""); rec.Code != http.StatusOK {
		t.Fatalf("delete the policy first: %d %s", rec.Code, rec.Body)
	}
	if rec := asTenant(f.h, "DELETE", "/api/v1/firewall/groups/blue--db", ""); rec.Code != http.StatusOK {
		t.Fatalf("then the group: %d %s", rec.Code, rec.Body)
	}
}

func TestTenantFirewall_AnUpdateThatWouldBreakAPolicyIsRefused(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	// Moving blue--db to a namespace blue does not own makes the group, and so blue--p, invalid.
	rec := asTenant(f.h, "PUT", "/api/v1/firewall/groups/blue--db", groupBody("blue--db", map[string]any{"namespaces": []any{"red-a"}}))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("got %d %s, want 422", rec.Code, rec.Body)
	}
	// A change that keeps every policy valid is fine.
	rec = asTenant(f.h, "PUT", "/api/v1/firewall/groups/blue--db", groupBody("blue--db", map[string]any{"namespaces": []any{"blue-a", "blue-b"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s, want 200", rec.Code, rec.Body)
	}
}

func TestTenantFirewall_AnUpdateKeepsFinalizersLabelsAndAnnotations(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	g := f.group(t, "blue--db")
	g.SetFinalizers([]string{"vpc.rovs.ibm.com/group-protection"})
	g.SetLabels(map[string]string{"keep": "me"})
	g.SetAnnotations(map[string]string{"note": "x"})
	g.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "v1", Kind: "Tenant", Name: "blue", UID: "u"}})
	if _, err := f.dyn.Resource(workloadGroupGVR).Update(t.Context(), g, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	rec := asTenant(f.h, "PUT", "/api/v1/firewall/groups/blue--db", groupBody("blue--db", map[string]any{"namespaces": []any{"blue-b"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := f.group(t, "blue--db")
	if len(got.GetFinalizers()) != 1 || got.GetLabels()["keep"] != "me" || got.GetAnnotations()["note"] != "x" || len(got.GetOwnerReferences()) != 1 {
		t.Fatalf("metadata was dropped: finalizers %v labels %v annotations %v owners %v", got.GetFinalizers(), got.GetLabels(), got.GetAnnotations(), got.GetOwnerReferences())
	}
	ns, _, _ := unstructured.NestedStringSlice(got.Object, "spec", "namespaces")
	if len(ns) != 1 || ns[0] != "blue-b" {
		t.Fatalf("the spec was not replaced: %v", ns)
	}
}

func TestTenantFirewall_AnObjectBeingDeletedCannotBeChanged(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	g := f.group(t, "blue--db")
	now := metav1.Now()
	g.SetDeletionTimestamp(&now)
	if _, err := f.dyn.Resource(workloadGroupGVR).Update(t.Context(), g, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	rec := asTenant(f.h, "PUT", "/api/v1/firewall/groups/blue--db", groupBody("blue--db", map[string]any{"namespaces": []any{"blue-b"}}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("got %d %s, want 409", rec.Code, rec.Body)
	}
}

func TestTenantFirewall_ATenantNameWithTwoDashesIsRefused(t *testing.T) {
	// "a--b" and "a" would share the prefix "a--"; the CRD forbids the name and the BFF does too.
	f := fwServer(t, true, auth.TenantAccess{Name: "blue--x", Role: "admin", Namespaces: []string{"blue-a"}})
	rec := asTenant(f.h, "POST", "/api/v1/firewall/groups", groupBody("blue--x--g", map[string]any{"namespaces": []any{"blue-a"}}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s, want 400", rec.Code, rec.Body)
	}
}

func addPolicy(t *testing.T, f fwRig, o *unstructured.Unstructured) {
	t.Helper()
	if _, err := f.dyn.Resource(firewallPolicyGVR).Create(t.Context(), o, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestTenantFirewall_NoMessageNamesAPolicyOfAnotherPrincipal(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	addPolicy(t, f, policyNaming("platform-secret-policy", "", "blue--db", ""))
	addPolicy(t, f, policyNaming("red--secret-policy", "red", "blue--db", ""))
	// blue's own policy is removed so only the other principals' policies name the group.
	if rec := asTenant(f.h, "DELETE", "/api/v1/firewall/policies/blue--p", ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	rec := asTenant(f.h, "DELETE", "/api/v1/firewall/groups/blue--db", "")
	msg := answerMessage(rec.Body.Bytes())
	if rec.Code != http.StatusConflict || strings.Contains(msg, "secret-policy") {
		t.Fatalf("delete = %d %q: must refuse without naming another principal's policy", rec.Code, msg)
	}
	if !strings.Contains(msg, "platform policy") || !strings.Contains(msg, "policy you cannot see") {
		t.Errorf("message = %q, want the generic wording for both a platform policy and one you cannot see", msg)
	}
	// An update that would break them is refused the same way.
	rec = asTenant(f.h, "PUT", "/api/v1/firewall/groups/blue--db", groupBody("blue--db", map[string]any{"namespaces": []any{"red-a"}}))
	if strings.Contains(answerMessage(rec.Body.Bytes()), "secret-policy") {
		t.Errorf("update message %q names another principal's policy", answerMessage(rec.Body.Bytes()))
	}
}

func TestTenantFirewall_AGroupThatExistsForAnotherTenantReadsLikeOneThatDoesNot(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	policy := func(applied string) string {
		return groupBody("blue--new", map[string]any{"category": "Application", "sequence": 5, "appliedTo": []any{applied}})
	}
	foreign := answerMessage(asTenant(f.h, "POST", "/api/v1/firewall/policies", policy("red--db")).Body.Bytes())
	missing := answerMessage(asTenant(f.h, "POST", "/api/v1/firewall/policies", policy("no-such-group")).Body.Bytes())
	norm := func(m, g string) string { return strings.ReplaceAll(m, g, "G") }
	if norm(foreign, "red--db") != norm(missing, "no-such-group") {
		t.Fatalf("a caller could learn which groups exist:\n  foreign: %q\n  missing: %q", foreign, missing)
	}
}

func TestTenantFirewall_ASlotTakenByAPlatformPolicyIsNotNamed(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	p := policyNaming("platform-secret-slot", "", "platform-db", "")
	_ = unstructured.SetNestedField(p.Object, int64(5), "spec", "sequence")
	addPolicy(t, f, p)
	rec := asTenant(f.h, "POST", "/api/v1/firewall/policies", groupBody("blue--new", map[string]any{"category": "Application", "sequence": 5, "appliedTo": []any{"blue--db"}}))
	msg := answerMessage(rec.Body.Bytes())
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(msg, "secret-slot") || !strings.Contains(msg, "platform policy") {
		t.Fatalf("got %d %q, want 422 saying a platform policy holds the slot without naming it", rec.Code, msg)
	}
}

func TestTenantFirewall_TheRulesViewScrubsItsProblems(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	// blue's own policy names red's group, as a platform admin could have left it.
	addPolicy(t, f, policyNaming("blue--stale", "blue", "red--db", ""))
	rec := asTenant(f.h, "GET", "/api/v1/firewall/rules", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if strings.Contains(body, "which is not tenant") {
		t.Errorf("the view tells a tenant that the group exists for someone else: %s", body)
	}
	if !strings.Contains(body, "blue--stale") || !strings.Contains(body, "does not exist") {
		t.Errorf("the view should show the problem as a missing group: %s", body)
	}
	if strings.Contains(body, "red--p") || strings.Contains(body, "platform-p") {
		t.Errorf("another principal's policy leaked into the view: %s", body)
	}
}

const genericGroupMsg = "the policy names a group that does not exist or is not yours"

func TestTenantFirewall_ForeignAndMissingGroupsGiveExactlyTheSameAnswer(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	refs := []string{"red--db", "platform-db", "blue--ghost"}
	var answers []string
	for _, ref := range refs {
		// Whatever else is wrong with the policy, the group answer comes first.
		rec := asTenant(f.h, "POST", "/api/v1/firewall/policies", groupBody("blue--new", map[string]any{"category": "Emergency", "sequence": 5, "appliedTo": []any{ref}}))
		answers = append(answers, rec.Body.String()+"|"+http.StatusText(rec.Code))
	}
	for i := 1; i < len(answers); i++ {
		if answers[i] != answers[0] {
			t.Fatalf("the answers differ, so a caller can tell which groups exist:\n  %s\n  %s", answers[0], answers[i])
		}
	}
	if !strings.Contains(answers[0], genericGroupMsg) {
		t.Errorf("answer = %s", answers[0])
	}
}

func TestTenantFirewall_AMessageNeverNamesAPolicyThatIsNotTheCallers(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	for _, msg := range []string{
		`category Application sequence 5 is already used by the older policy "red--secret"`,
		`category Application sequence 5 is also used by the newer policy "red--secret", which is not enforced`,
		`category Application sequence 5 is already used by the platform policy "platform-secret"`,
		`policy "weird--secret" is odd`,
	} {
		got := scrubWith(scrubber{policies: map[string]bool{"blue--p": true}}, msg)
		if strings.Contains(got, "secret") {
			t.Errorf("%q -> %q", msg, got)
		}
	}
	own := scrubWith(scrubber{policies: map[string]bool{"blue--p": true}}, `already used by the older policy "blue--p"`)
	if !strings.Contains(own, "blue--p") {
		t.Errorf("the caller's own policy may be named: %q", own)
	}
	_ = f
}

func TestTenantFirewall_StatusTextInAnObjectIsScrubbed(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	p := f.policy(t, "blue--p")
	_ = unstructured.SetNestedSlice(p.Object, []any{map[string]any{
		"type": "Invalid", "status": "True", "reason": "Invalid",
		"message": `appliedTo names the group "red--db", which is not tenant "blue"'s; sequence is used by the platform policy "platform-secret"`,
	}}, "status", "conditions")
	_ = unstructured.SetNestedSlice(p.Object, []any{map[string]any{
		"name": "r", "layers": []any{map[string]any{"layer": "OVN", "state": "NotEnforceable", "reason": `rule "r" names the group "red--db", which is invalid`}},
	}}, "status", "rules")
	if _, err := f.dyn.Resource(firewallPolicyGVR).Update(t.Context(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/firewall/policies/blue--p", "/api/v1/firewall/policies"} {
		body := asTenant(f.h, "GET", path, "").Body.String()
		for _, leak := range []string{"red--db", "platform-secret", "not tenant"} {
			if strings.Contains(body, leak) {
				t.Errorf("GET %s leaks %q: %s", path, leak, body)
			}
		}
	}
}

// --- the class: nothing a tenant user is sent may come from anywhere but the
// central helpers, and nothing from another principal may get through them ---

// Every response of the tenant firewall code is written by reply or fail, which
// scrub; a handler that called WriteJSON, WriteError, writeBadBody or
// writeK8sFailure directly would bypass the scrubber, and this test says so.
func TestTenantFirewall_EveryOutputGoesThroughTheCentralHelpers(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "tenant_firewall.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	banned := map[string]bool{"WriteJSON": true, "WriteError": true, "writeBadBody": true, "writeK8sFailure": true, "loadFailed": true, "WriteHeader": true}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name.Name == "reply" || fn.Name.Name == "fail" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			}
			if banned[name] {
				t.Errorf("%s calls %s directly: send tenant users answers with h.reply or h.fail", fn.Name.Name, name)
			}
			return true
		})
	}
}

// foreignNames are the names of objects that are not blue's.
var foreignNames = []string{"red--db", "red--p", "platform-db", "platform-p", "red--secret"}

func assertNoForeignName(t *testing.T, what string, body string) {
	t.Helper()
	for _, n := range foreignNames {
		if strings.Contains(body, n) {
			t.Errorf("%s: the answer contains %q: %s", what, n, body)
		}
	}
}

// poison writes the names of other principals' objects into the status of
// blue's own policy, as the operator would.
func poison(t *testing.T, f fwRig) {
	t.Helper()
	p := f.policy(t, "blue--p")
	_ = unstructured.SetNestedSlice(p.Object, []any{map[string]any{
		"type": "Invalid", "status": "True", "reason": "Invalid",
		"message": `appliedTo names the group "red--db", which is not tenant "blue"'s; the older policy "red--secret" and the platform policy "platform-p" hold the slot`,
	}}, "status", "conditions")
	_ = unstructured.SetNestedSlice(p.Object, []any{map[string]any{
		"name": "r", "layers": []any{map[string]any{"layer": "OVN", "state": "NotEnforceable", "reason": `rule "r" names the group "platform-db", which is invalid`}},
	}}, "status", "rules")
	if _, err := f.dyn.Resource(firewallPolicyGVR).Update(t.Context(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestTenantFirewall_NoRouteAnswersWithAnotherPrincipalsName(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	poison(t, f)
	own := map[string]any{"namespaces": []any{"blue-a"}}
	policy := func(applied, peer, category string) string {
		rules := []any{}
		if peer != "" {
			rules = append(rules, map[string]any{"name": "r", "action": "allow", "direction": "in", "peers": []any{map[string]any{"group": peer}}})
		}
		return groupBody("blue--new", map[string]any{"category": category, "sequence": 5, "appliedTo": []any{applied}, "rules": rules})
	}
	type call struct{ method, path, body string }
	var calls []call
	for _, p := range []string{"/api/v1/firewall/groups", "/api/v1/firewall/policies", "/api/v1/firewall/rules"} {
		calls = append(calls, call{"GET", p, ""})
	}
	for _, n := range []string{"blue--db", "red--db", "platform-db", "ghost"} {
		calls = append(calls, call{"GET", "/api/v1/firewall/groups/" + n, ""}, call{"DELETE", "/api/v1/firewall/groups/" + n, ""},
			call{"PUT", "/api/v1/firewall/groups/" + n, groupBody(n, own)})
	}
	for _, n := range []string{"blue--p", "red--p", "platform-p", "ghost"} {
		calls = append(calls, call{"GET", "/api/v1/firewall/policies/" + n, ""}, call{"DELETE", "/api/v1/firewall/policies/" + n, ""},
			call{"PUT", "/api/v1/firewall/policies/" + n, policy("blue--db", "", "Application")})
	}
	for _, g := range []string{"red--db", "platform-db", "ghost", "blue--db"} {
		for _, cat := range []string{"Application", "Emergency"} {
			calls = append(calls, call{"POST", "/api/v1/firewall/policies", policy(g, "", cat)}, call{"POST", "/api/v1/firewall/policies", policy("blue--db", g, cat)})
		}
	}
	calls = append(calls,
		call{"POST", "/api/v1/firewall/groups", groupBody("red--db", own)},
		call{"POST", "/api/v1/firewall/groups", groupBody("platform-db", own)},
		call{"POST", "/api/v1/firewall/groups", groupBody("blue--x", map[string]any{"namespaces": []any{"red-a"}})},
		call{"POST", "/api/v1/firewall/groups", `{"metadata":{"name":"red--db"},"spec":`},
		call{"POST", "/api/v1/firewall/policies?tenant=red", policy("red--db", "", "Application")})
	// A second pass after a policy that names blue's group exists, so the in-use answers are covered.
	for _, c := range calls {
		rec := asTenant(f.h, c.method, c.path, c.body)
		assertNoForeignName(t, c.method+" "+c.path, rec.Body.String())
		if rec.Code >= 500 && rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d: %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
}

func TestTenantFirewall_WhenTheScrubberCannotBeBuiltNothingRawIsSent(t *testing.T) {
	f := fwServer(t, true, blueTenant)
	poison(t, f)
	f.dyn.PrependReactor("list", "workloadgroups", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/v1/firewall/policies/blue--p", ""},
		{"GET", "/api/v1/firewall/policies", ""},
		{"GET", "/api/v1/firewall/rules", ""},
		{"DELETE", "/api/v1/firewall/policies/ghost", ""},
	} {
		rec := asTenant(f.h, c.method, c.path, c.body)
		body := rec.Body.String()
		assertNoForeignName(t, c.method+" "+c.path, body)
		if strings.Contains(body, "which is not tenant") || strings.Contains(body, "NotEnforceable") {
			t.Errorf("%s %s sent raw status text when the scrubber failed: %s", c.method, c.path, body)
		}
	}
}
