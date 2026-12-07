package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

type staticResolver struct{ ts []auth.TenantAccess }

func (s staticResolver) Resolve(context.Context, *auth.UserInfo) ([]auth.TenantAccess, error) {
	return s.ts, nil
}

func crObj(kind, ns, name string, status map[string]interface{}) *unstructured.Unstructured {
	o := map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": kind,
		"metadata": map[string]interface{}{"name": name, "namespace": ns},
	}
	if status != nil {
		o["status"] = status
	}
	return &unstructured.Unstructured{Object: o}
}

// isolationServer builds the real routes behind the real gate. The cluster holds
// objects of two tenants, blue (blue-a, blue-b) and red (red-a), and a platform
// namespace.
func isolationServer(t *testing.T, ts ...auth.TenantAccess) http.Handler {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			vpcvmGVR: "VPCVirtualMachineList", vpcNetworkGatewayGVR: "VPCNetworkGatewayList",
			vpcLoadBalancerGVR: "VPCLoadBalancerList", vpcSiteVPNGVR: "VPCSiteVPNList",
			floatingIPCRGVR: "FloatingIPList", tenantGVR: "TenantList",
		},
	)
	// Objects go in through the client, so each lands under the resource name the
	// handlers use (the fake would guess "vpcnetworkgatewies" for a gateway).
	for gvr, objs := range map[schema.GroupVersionResource][]*unstructured.Unstructured{
		vpcvmGVR:             {crObj("VPCVirtualMachine", "blue-a", "b-vm", nil), crObj("VPCVirtualMachine", "red-a", "r-vm", nil), crObj("VPCVirtualMachine", "kube-system", "k-vm", nil)},
		vpcNetworkGatewayGVR: {crObj("VPCNetworkGateway", "blue-a", "b-gw", nil), crObj("VPCNetworkGateway", "red-a", "r-gw", nil)},
		vpcLoadBalancerGVR:   {crObj("VPCLoadBalancer", "blue-a", "b-lb", nil), crObj("VPCLoadBalancer", "red-a", "r-lb", nil)},
		vpcSiteVPNGVR:        {crObj("VPCSiteVPN", "blue-a", "b-vpn", nil), crObj("VPCSiteVPN", "red-a", "r-vpn", nil)},
		floatingIPCRGVR: {
			crObj("FloatingIP", "blue-a", "b-fip", map[string]interface{}{"fipID": "fip-blue"}),
			crObj("FloatingIP", "red-a", "r-fip", map[string]interface{}{"fipID": "fip-red"}),
		},
	} {
		for _, o := range objs {
			if _, err := dyn.Resource(gvr).Namespace(o.GetNamespace()).Create(t.Context(), o, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	kube := kubefake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "blue-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "blue-b"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "red-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}},
	)
	mock := vpc.NewMockClient()
	mock.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "fip-blue", Name: "bf", Address: "1.1.1.1"}, {ID: "fip-red", Name: "rf", Address: "2.2.2.2"}, {ID: "fip-none", Name: "nf", Address: "3.3.3.3"}}, nil
	}
	mock.GetFloatingIPFn = func(_ context.Context, id string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Name: id}, nil
	}
	mock.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) {
		return []vpc.SecurityGroup{{ID: "sg-blue", Name: "bsg", VPCID: testVPC}, {ID: "sg-red", Name: "rsg", VPCID: testVPC}}, nil
	}
	mock.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		return &vpc.SecurityGroup{ID: id, Name: id, VPCID: testVPC}, nil
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, mock, kube, dyn, ClusterInfo{Mode: "unmanaged", VPCID: testVPC, ClusterID: "abc"})
	return auth.GateWithOptions(mux, stubReviewer{user: &auth.UserInfo{Name: "tess"}}, denyAll{}, auth.GateOptions{Tenants: staticResolver{ts: ts}})
}

func asTenant(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer good")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func nameList(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var items []map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("not a list: %s", rec.Body)
	}
	var out []string
	for _, it := range items {
		if m, ok := it["metadata"].(map[string]interface{}); ok {
			out = append(out, m["name"].(string))
		} else if n, ok := it["name"].(string); ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

var blueTenant = auth.TenantAccess{Name: "blue", Role: "admin", Namespaces: []string{"blue-a", "blue-b"}, SecurityGroupIDs: []string{"sg-blue"}}

func TestIsolation_ListsShowOnlyTheCallersTenant(t *testing.T) {
	h := isolationServer(t, blueTenant)
	for path, want := range map[string]string{
		"/api/v1/vpcvms":           "b-vm",
		"/api/v1/network-gateways": "b-gw",
		"/api/v1/loadbalancers":    "b-lb",
		"/api/v1/site-vpns":        "b-vpn",
	} {
		got := nameList(t, asTenant(h, "GET", path, ""))
		if len(got) != 1 || got[0] != want {
			t.Errorf("GET %s = %v, want only %s", path, got, want)
		}
	}
}

func TestIsolation_AnotherTenantsObjectsAnswerNotFound(t *testing.T) {
	h := isolationServer(t, blueTenant)
	for _, path := range []string{
		"/api/v1/vpcvms?namespace=red-a",
		"/api/v1/vpcvms/red-a/r-vm",
		"/api/v1/vpcvms/kube-system/k-vm",
		"/api/v1/network-gateways?namespace=red-a",
		"/api/v1/network-gateways/r-gw?namespace=red-a",
		"/api/v1/loadbalancers?namespace=red-a",
		"/api/v1/loadbalancers/r-lb?namespace=red-a",
		"/api/v1/site-vpns?namespace=red-a",
		"/api/v1/site-vpns/r-vpn?namespace=red-a",
	} {
		if rec := asTenant(h, "GET", path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (%s)", path, rec.Code, rec.Body)
		}
	}
	// A missing ID in the caller's own namespace answers the same.
	if rec := asTenant(h, "GET", "/api/v1/vpcvms/blue-a/nope", ""); rec.Code != http.StatusNotFound {
		t.Errorf("own missing = %d, want 404", rec.Code)
	}
	if rec := asTenant(h, "GET", "/api/v1/vpcvms/blue-a/b-vm", ""); rec.Code != http.StatusOK {
		t.Errorf("own object = %d, want 200", rec.Code)
	}
}

func TestIsolation_WritesIntoAnotherTenantAreRefused(t *testing.T) {
	h := isolationServer(t, blueTenant)
	if rec := asTenant(h, "DELETE", "/api/v1/vpcvms/red-a/r-vm", ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete red VM = %d, want 404", rec.Code)
	}
	if rec := asTenant(h, "DELETE", "/api/v1/network-gateways/r-gw?namespace=red-a", ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete red gateway = %d, want 404", rec.Code)
	}
	body := `{"name":"x","namespace":"red-a","networks":[],"virtualMachineTemplate":{}}`
	if rec := asTenant(h, "POST", "/api/v1/vpcvms", body); rec.Code != http.StatusNotFound {
		t.Errorf("create VM in red-a = %d, want 404 (%s)", rec.Code, rec.Body)
	}
	if rec := asTenant(h, "POST", "/api/v1/network-gateways?namespace=red-a", `{"apiVersion":"vpc.rovs.ibm.com/v1alpha1","kind":"VPCNetworkGateway","metadata":{"name":"x"},"spec":{}}`); rec.Code != http.StatusNotFound {
		t.Errorf("create gateway in red-a = %d, want 404 (%s)", rec.Code, rec.Body)
	}
}

func TestIsolation_AViewerCannotWrite_EvenInTheirOwnNamespace(t *testing.T) {
	viewerOfBlue := auth.TenantAccess{Name: "blue", Role: "viewer", Namespaces: []string{"blue-a"}}
	adminOfGreen := auth.TenantAccess{Name: "green", Role: "admin", Namespaces: []string{"green-a"}}
	h := isolationServer(t, viewerOfBlue, adminOfGreen)
	if rec := asTenant(h, "DELETE", "/api/v1/vpcvms/blue-a/b-vm", ""); rec.Code != http.StatusForbidden {
		t.Errorf("viewer delete = %d, want 403", rec.Code)
	}
	onlyViewer := isolationServer(t, viewerOfBlue)
	if rec := asTenant(onlyViewer, "DELETE", "/api/v1/vpcvms/blue-a/b-vm", ""); rec.Code != http.StatusForbidden {
		t.Errorf("viewer-only delete = %d, want 403 at the gate", rec.Code)
	}
	if rec := asTenant(onlyViewer, "GET", "/api/v1/vpcvms/blue-a/b-vm", ""); rec.Code != http.StatusOK {
		t.Errorf("viewer read = %d, want 200", rec.Code)
	}
}

func TestIsolation_PlatformOnlySubroutesAreClosed(t *testing.T) {
	h := isolationServer(t, blueTenant)
	for _, path := range []string{
		"/api/v1/network-gateways/b-gw/leases?namespace=blue-a",
		"/api/v1/tenants/unassigned",
		"/api/v1/subnets",
		"/api/v1/pars",
		"/api/v1/captures",
	} {
		if rec := asTenant(h, "GET", path, ""); rec.Code != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/v1/floating-ips", "/api/v1/security-groups", "/api/v1/namespaces", "/api/v1/tenants"} {
		if rec := asTenant(h, "POST", path, `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s = %d, want 403", path, rec.Code)
		}
	}
}

func TestIsolation_TenantsAndNamespacesShowOnlyTheCallers(t *testing.T) {
	h := isolationServer(t, blueTenant)
	if got := nameList(t, asTenant(h, "GET", "/api/v1/tenants", "")); len(got) != 1 || got[0] != "blue" {
		t.Errorf("tenants = %v", got)
	}
	if rec := asTenant(h, "GET", "/api/v1/tenants/blue", ""); rec.Code != http.StatusOK {
		t.Errorf("own tenant = %d", rec.Code)
	}
	if rec := asTenant(h, "GET", "/api/v1/tenants/red", ""); rec.Code != http.StatusNotFound {
		t.Errorf("another tenant = %d, want 404", rec.Code)
	}
	if got := nameList(t, asTenant(h, "GET", "/api/v1/namespaces", "")); strings.Join(got, ",") != "blue-a,blue-b" {
		t.Errorf("namespaces = %v, want blue-a,blue-b only", got)
	}
}

func TestIsolation_FloatingIPsAreThoseOfTheCallersFloatingIPObjects(t *testing.T) {
	h := isolationServer(t, blueTenant)
	if got := nameList(t, asTenant(h, "GET", "/api/v1/floating-ips", "")); len(got) != 1 || got[0] != "bf" {
		t.Errorf("floating IPs = %v, want only bf", got)
	}
	if rec := asTenant(h, "GET", "/api/v1/floating-ips/fip-red", ""); rec.Code != http.StatusNotFound {
		t.Errorf("another tenant's floating IP = %d, want 404", rec.Code)
	}
	if rec := asTenant(h, "GET", "/api/v1/floating-ips/fip-blue", ""); rec.Code != http.StatusOK {
		t.Errorf("own floating IP = %d, want 200", rec.Code)
	}
}

func TestIsolation_SecurityGroupsAreTheAllowedOnes(t *testing.T) {
	h := isolationServer(t, blueTenant)
	if got := nameList(t, asTenant(h, "GET", "/api/v1/security-groups", "")); len(got) != 1 || got[0] != "bsg" {
		t.Errorf("security groups = %v, want only bsg", got)
	}
	if rec := asTenant(h, "GET", "/api/v1/security-groups/sg-red", ""); rec.Code != http.StatusNotFound {
		t.Errorf("a group not on the allow list = %d, want 404", rec.Code)
	}
	if rec := asTenant(h, "GET", "/api/v1/security-groups/sg-blue", ""); rec.Code != http.StatusOK {
		t.Errorf("an allowed group = %d, want 200", rec.Code)
	}
}

func TestIsolation_ClusterInfoHidesTheVPCForATenantUser(t *testing.T) {
	h := isolationServer(t, blueTenant)
	rec := asTenant(h, "GET", "/api/v1/cluster-info", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), testVPC) {
		t.Errorf("the VPC ID reached a tenant user: %s", rec.Body)
	}
}

func TestIsolation_AnOwnTenantCarriesItsAllowListsQuotaAndUse_NotTheAccountOrOtherTenants(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{tenantGVR: "TenantList", vpcvmGVR: "VPCVirtualMachineList"})
	blue := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "Tenant", "metadata": map[string]interface{}{"name": "blue"},
		"spec": map[string]interface{}{
			"namespaces": []interface{}{"blue-a"},
			"allow":      map[string]interface{}{"networks": []interface{}{"net-1"}, "sharedNetworks": []interface{}{"common"}, "securityGroupIDs": []interface{}{"sg-1"}, "floatingIPIDs": []interface{}{"fip-secret"}},
			"quota":      map[string]interface{}{"vms": int64(5), "loadBalancers": int64(1)},
		},
		"status": map[string]interface{}{
			"used":       map[string]interface{}{"vms": int64(2)},
			"headroom":   map[string]interface{}{"floatingIPs": int64(7)},
			"conditions": []interface{}{map[string]interface{}{"type": "Conflict", "status": "True", "message": `namespace "x" is already in tenant "red"`}},
		},
	}}
	if _, err := dyn.Resource(tenantGVR).Create(t.Context(), blue, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), kubefake.NewSimpleClientset(), dyn, ClusterInfo{Mode: "unmanaged", VPCID: testVPC, OwnDyn: dyn})
	h := auth.GateWithOptions(mux, stubReviewer{user: &auth.UserInfo{Name: "tess"}}, denyAll{}, auth.GateOptions{Tenants: staticResolver{ts: []auth.TenantAccess{{Name: "blue", Role: "viewer", Namespaces: []string{"blue-a"}}}}})
	for _, path := range []string{"/api/v1/tenants", "/api/v1/tenants/blue"} {
		rec := asTenant(h, "GET", path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body)
		}
		body := rec.Body.String()
		for _, want := range []string{`"role":"viewer"`, `"net-1"`, `"common"`, `"sg-1"`, `"vms":5`, `"loadBalancers":1`, `"vms":2`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %s: %s", path, want, body)
			}
		}
		for _, leak := range []string{"fip-secret", `"floatingIPs":7`, "already in tenant", `"message"`} {
			if strings.Contains(body, leak) {
				t.Errorf("%s leaks %q: %s", path, leak, body)
			}
		}
	}
}
