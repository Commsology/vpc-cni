package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// k8sAllowing is a cluster whose access reviews are answered by allow. It
// records every review it was asked.
func k8sAllowing(allow func(authzv1.ResourceAttributes) bool) (*fake.Clientset, *[]authzv1.SubjectAccessReview) {
	cs := fake.NewSimpleClientset()
	var asked []authzv1.SubjectAccessReview
	cs.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		sar := a.(k8stesting.CreateAction).GetObject().(*authzv1.SubjectAccessReview)
		asked = append(asked, *sar)
		sar.Status.Allowed = allow(*sar.Spec.ResourceAttributes)
		return true, sar, nil
	})
	return cs, &asked
}

func siteVPNObject(ns, name string, extraConn map[string]interface{}) *unstructured.Unstructured {
	conn := func(n, peer string) map[string]interface{} {
		return map[string]interface{}{
			"name": n, "peerAddress": peer, "enabled": true,
			"peerNetworks": []interface{}{"192.168.0.0/24"},
			"pskRef":       map[string]interface{}{"name": "psk", "key": "key"},
		}
	}
	hq := conn("hq", "203.0.113.10")
	for k, v := range extraConn {
		hq[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCSiteVPN",
		"metadata":   map[string]interface{}{"name": name, "namespace": ns},
		"spec": map[string]interface{}{
			"mode": "route", "subnetRef": "vpn-subnet",
			"localNetworks": []interface{}{"10.10.0.0/24"},
			"connections":   []interface{}{hq, conn("branch", "203.0.113.20")},
		},
	}}
}

func siteVPNRig(t *testing.T, objs ...*unstructured.Unstructured) (*http.ServeMux, *fakeDynamic) {
	t.Helper()
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	return siteVPNRigOn(t, cs, objs...)
}

func siteVPNRigOn(t *testing.T, k8s kubernetes.Interface, objs ...*unstructured.Unstructured) (*http.ServeMux, *fakeDynamic) {
	t.Helper()
	dyn := newFakeDynClient()
	for _, o := range objs {
		if _, err := dyn.Resource(vpcSiteVPNGVR).Namespace(o.GetNamespace()).Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), k8s, dyn, ClusterInfo{Mode: "unmanaged", VPCID: testVPC})
	return mux, dyn
}

func call(mux *http.ServeMux, method, target, body string) *httptest.ResponseRecorder {
	return callAs(mux, &auth.UserInfo{Name: "alice", Groups: []string{"team-a"}}, method, target, body)
}

// callAs sends a request the way the BFF gate leaves it: with the caller in the context.
func callAs(mux *http.ServeMux, user *auth.UserInfo, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if user != nil {
		req = req.WithContext(auth.WithUserInfo(req.Context(), user))
	}
	mux.ServeHTTP(rec, req)
	return rec
}

func connectionsOf(t *testing.T, dyn *fakeDynamic, ns, name string) []map[string]interface{} {
	t.Helper()
	obj, err := dyn.Resource(vpcSiteVPNGVR).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	out := make([]map[string]interface{}, 0, len(raw))
	for _, c := range raw {
		out = append(out, c.(map[string]interface{}))
	}
	return out
}

func TestListSiteVPNs_ReturnsTheObjectsOfANamespace(t *testing.T) {
	mux, _ := siteVPNRig(t, siteVPNObject("team-a", "one", nil), siteVPNObject("team-b", "two", nil))

	rec := call(mux, http.MethodGet, "/api/v1/site-vpns?namespace=team-a", "")

	var items []map[string]interface{}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &items) != nil || len(items) != 1 {
		t.Fatalf("want one VPN of team-a, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestGetSiteVPN_ReturnsTheObjectAndUnknownIs404(t *testing.T) {
	mux, _ := siteVPNRig(t, siteVPNObject("team-a", "one", nil))

	if rec := call(mux, http.MethodGet, "/api/v1/site-vpns/one?namespace=team-a", ""); rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	if rec := call(mux, http.MethodGet, "/api/v1/site-vpns/one?namespace=nowhere", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown namespace: want 404, got %d", rec.Code)
	}
	if rec := call(mux, http.MethodGet, "/api/v1/site-vpns/one", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("no namespace: want 400, got %d", rec.Code)
	}
}

func TestGetSiteVPN_NeverReturnsSecretValues(t *testing.T) {
	// A key value that should never be on the object. If it is, it must not leave.
	mux, _ := siteVPNRig(t, siteVPNObject("team-a", "one", map[string]interface{}{"psk": "leaked-value"}))

	for _, target := range []string{"/api/v1/site-vpns/one?namespace=team-a", "/api/v1/site-vpns?namespace=team-a"} {
		rec := call(mux, http.MethodGet, target, "")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "leaked-value") {
			t.Fatalf("%s: want 200 without the value, got %d %s", target, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"pskRef"`) {
			t.Fatalf("%s: the pskRef (a name, not a value) should still show", target)
		}
	}
}

func TestCreateSiteVPN_RefusesAnInlinePSK(t *testing.T) {
	mux, dyn := siteVPNRig(t)
	body, _ := json.Marshal(siteVPNObject("team-a", "new", map[string]interface{}{"psk": "s3cret"}).Object)

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", string(body))

	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("want 400 that does not echo the value, got %d %s", rec.Code, rec.Body.String())
	}
	list, _ := dyn.Resource(vpcSiteVPNGVR).Namespace("team-a").List(context.Background(), metav1.ListOptions{})
	if len(list.Items) != 0 {
		t.Fatal("nothing may be created from a body with an inline PSK")
	}
}

func TestCreateSiteVPN_RefusesAConnectionWithoutAPSKRef(t *testing.T) {
	mux, _ := siteVPNRig(t)
	obj := siteVPNObject("team-a", "new", nil)
	conns, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	delete(conns[0].(map[string]interface{}), "pskRef")
	_ = unstructured.SetNestedSlice(obj.Object, conns, "spec", "connections")
	body, _ := json.Marshal(obj.Object)

	if rec := call(mux, http.MethodPost, "/api/v1/site-vpns", string(body)); rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCreateSiteVPN_Creates(t *testing.T) {
	mux, dyn := siteVPNRig(t)
	body, _ := json.Marshal(siteVPNObject("team-a", "new", nil).Object)

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", string(body))

	if rec.Code != http.StatusCreated {
		t.Fatalf("want 201, got %d %s", rec.Code, rec.Body.String())
	}
	if _, err := dyn.Resource(vpcSiteVPNGVR).Namespace("team-a").Get(context.Background(), "new", metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestSetConnectionEnabled_PatchesOnlyThatConnection(t *testing.T) {
	mux, dyn := siteVPNRig(t, siteVPNObject("team-a", "one", nil))

	rec := call(mux, http.MethodPut, "/api/v1/site-vpns/one/connections/branch/enabled?namespace=team-a", `{"enabled":false}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	conns := connectionsOf(t, dyn, "team-a", "one")
	if conns[0]["enabled"] != true || conns[1]["enabled"] != false {
		t.Fatalf("want hq still enabled and branch disabled, got %v", conns)
	}
	if conns[1]["peerAddress"] != "203.0.113.20" || conns[1]["pskRef"] == nil {
		t.Fatalf("the rest of the connection must be untouched, got %v", conns[1])
	}
}

func TestSetConnectionEnabled_UnknownConnectionOrVPNIs404(t *testing.T) {
	mux, _ := siteVPNRig(t, siteVPNObject("team-a", "one", nil))

	for _, target := range []string{
		"/api/v1/site-vpns/one/connections/nope/enabled?namespace=team-a",
		"/api/v1/site-vpns/absent/connections/hq/enabled?namespace=team-a",
		"/api/v1/site-vpns/one/connections/hq/enabled?namespace=nowhere",
	} {
		if rec := call(mux, http.MethodPut, target, `{"enabled":false}`); rec.Code != http.StatusNotFound {
			t.Errorf("%s: want 404, got %d", target, rec.Code)
		}
	}
}

func TestSetConnectionEnabled_NeedsABooleanBody(t *testing.T) {
	mux, _ := siteVPNRig(t, siteVPNObject("team-a", "one", nil))
	if rec := call(mux, http.MethodPut, "/api/v1/site-vpns/one/connections/hq/enabled?namespace=team-a", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", rec.Code)
	}
}

func TestDeleteSiteVPN_Deletes(t *testing.T) {
	mux, dyn := siteVPNRig(t, siteVPNObject("team-a", "one", nil))

	if rec := call(mux, http.MethodDelete, "/api/v1/site-vpns/one?namespace=team-a", ""); rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if _, err := dyn.Resource(vpcSiteVPNGVR).Namespace("team-a").Get(context.Background(), "one", metav1.GetOptions{}); err == nil {
		t.Fatal("the VPCSiteVPN should be gone")
	}
	if rec := call(mux, http.MethodDelete, "/api/v1/site-vpns/one?namespace=team-a", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("a second delete: want 404, got %d", rec.Code)
	}
}

func createBody(t *testing.T, obj *unstructured.Unstructured) string {
	t.Helper()
	body, err := json.Marshal(obj.Object)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func countSiteVPNs(t *testing.T, dyn *fakeDynamic, ns string) int {
	t.Helper()
	list, err := dyn.Resource(vpcSiteVPNGVR).Namespace(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(list.Items)
}

func TestCreateSiteVPN_RefusesASecretTheCallerCannotRead(t *testing.T) {
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return false })
	mux, dyn := siteVPNRigOn(t, cs)

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", createBody(t, siteVPNObject("team-a", "new", nil)))

	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `Secret \"psk\"`) {
		t.Fatalf("want 403 naming the Secret, got %d %s", rec.Code, rec.Body.String())
	}
	if countSiteVPNs(t, dyn, "team-a") != 0 {
		t.Fatal("nothing may be created when the caller cannot read the Secret")
	}
	if len(*asked) == 0 {
		t.Fatal("the BFF must ask the cluster")
	}
	got := (*asked)[0].Spec
	if got.User != "alice" || len(got.Groups) != 1 || got.Groups[0] != "team-a" ||
		got.ResourceAttributes.Namespace != "team-a" || got.ResourceAttributes.Verb != "get" ||
		got.ResourceAttributes.Resource != "secrets" || got.ResourceAttributes.Name != "psk" {
		t.Fatalf("the review must be for the caller reading that Secret, got %+v", got)
	}
}

func TestCreateSiteVPN_ChecksEverySecretItNames(t *testing.T) {
	cs, _ := k8sAllowing(func(a authzv1.ResourceAttributes) bool { return a.Name != "other-psk" })
	mux, dyn := siteVPNRigOn(t, cs)
	obj := siteVPNObject("team-a", "new", nil)
	conns, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	conns[1].(map[string]interface{})["pskRef"] = map[string]interface{}{"name": "other-psk", "key": "key"}
	_ = unstructured.SetNestedSlice(obj.Object, conns, "spec", "connections")

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", createBody(t, obj))

	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "other-psk") {
		t.Fatalf("want 403 naming the second Secret, got %d %s", rec.Code, rec.Body.String())
	}
	if countSiteVPNs(t, dyn, "team-a") != 0 {
		t.Fatal("nothing may be created")
	}
}

func TestCreateSiteVPN_RefusesWhenTheAccessCheckCannotRun(t *testing.T) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "subjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, context.DeadlineExceeded
	})
	mux, dyn := siteVPNRigOn(t, cs)

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", createBody(t, siteVPNObject("team-a", "new", nil)))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d %s", rec.Code, rec.Body.String())
	}
	if countSiteVPNs(t, dyn, "team-a") != 0 {
		t.Fatal("an unchecked Secret must not be accepted")
	}
}

func TestCreateSiteVPN_RefusesACallerTheGateDidNotIdentify(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	mux, dyn := siteVPNRigOn(t, cs)

	rec := callAs(mux, nil, http.MethodPost, "/api/v1/site-vpns", createBody(t, siteVPNObject("team-a", "new", nil)))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if countSiteVPNs(t, dyn, "team-a") != 0 {
		t.Fatal("nothing may be created")
	}
}

// withCertConnection turns the first connection of a VPN into a certificate
// connection: no pskRef, a certRef, a peer identity and a CA.
func withCertConnection(obj *unstructured.Unstructured, extra map[string]interface{}) *unstructured.Unstructured {
	conns, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	c := conns[0].(map[string]interface{})
	delete(c, "pskRef")
	c["certRef"] = "site-cert"
	c["peerID"] = "CN=peer.example.com"
	c["peerCARef"] = "site-ca"
	for k, v := range extra {
		c[k] = v
	}
	_ = unstructured.SetNestedSlice(obj.Object, conns, "spec", "connections")
	return obj
}

func TestCreateSiteVPN_CertRefAccepted(t *testing.T) {
	mux, dyn := siteVPNRig(t)
	body := createBody(t, withCertConnection(siteVPNObject("team-a", "new", nil), nil))

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", body)

	if rec.Code != http.StatusCreated {
		t.Fatalf("want 201, got %d %s", rec.Code, rec.Body.String())
	}
	if countSiteVPNs(t, dyn, "team-a") != 1 {
		t.Fatal("the VPN should have been created")
	}
}

func TestCreateSiteVPN_InlineCertRefused(t *testing.T) {
	for _, field := range []string{"privateKey", "cert", "certificate", "key", "caCert"} {
		mux, dyn := siteVPNRig(t)
		body := createBody(t, withCertConnection(siteVPNObject("team-a", "new", nil), map[string]interface{}{field: "s3cret-material"}))

		rec := call(mux, http.MethodPost, "/api/v1/site-vpns", body)

		if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "s3cret-material") ||
			!strings.Contains(rec.Body.String(), "a key or certificate cannot be sent here; store it in a Secret and name it") {
			t.Fatalf("%s: want 400 that does not echo the value, got %d %s", field, rec.Code, rec.Body.String())
		}
		if countSiteVPNs(t, dyn, "team-a") != 0 {
			t.Fatalf("%s: nothing may be created", field)
		}
	}
}

func TestCreateSiteVPN_ChecksCertAndCAAccess(t *testing.T) {
	cs, asked := k8sAllowing(func(a authzv1.ResourceAttributes) bool { return a.Name != "site-ca" })
	mux, dyn := siteVPNRigOn(t, cs)
	body := createBody(t, withCertConnection(siteVPNObject("team-a", "new", nil), nil))

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", body)

	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `Secret \"site-ca\"`) {
		t.Fatalf("want 403 naming the CA Secret, got %d %s", rec.Code, rec.Body.String())
	}
	if countSiteVPNs(t, dyn, "team-a") != 0 {
		t.Fatal("nothing may be created")
	}
	names := map[string]int{}
	for _, sar := range *asked {
		names[sar.Spec.ResourceAttributes.Name]++
	}
	if names["site-cert"] != 1 || names["site-ca"] != 1 {
		t.Fatalf("want one review for the certificate and one for the CA, got %v", names)
	}
}

func TestCreateSiteVPN_NeitherPSKNorCertRefused(t *testing.T) {
	mux, dyn := siteVPNRig(t)
	obj := siteVPNObject("team-a", "new", nil)
	conns, _, _ := unstructured.NestedSlice(obj.Object, "spec", "connections")
	delete(conns[0].(map[string]interface{}), "pskRef")
	_ = unstructured.SetNestedSlice(obj.Object, conns, "spec", "connections")

	rec := call(mux, http.MethodPost, "/api/v1/site-vpns", createBody(t, obj))

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "pskRef or certRef") {
		t.Fatalf("want 400 asking for pskRef or certRef, got %d %s", rec.Code, rec.Body.String())
	}
	if countSiteVPNs(t, dyn, "team-a") != 0 {
		t.Fatal("nothing may be created")
	}
}

func TestGetSiteVPN_RedactsInlineCert(t *testing.T) {
	obj := withCertConnection(siteVPNObject("team-a", "one", nil), map[string]interface{}{"privateKey": "leaked-key", "cert": "leaked-cert"})
	mux, _ := siteVPNRig(t, obj)

	for _, target := range []string{"/api/v1/site-vpns/one?namespace=team-a", "/api/v1/site-vpns?namespace=team-a"} {
		rec := call(mux, http.MethodGet, target, "")
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "leaked-key") || strings.Contains(body, "leaked-cert") {
			t.Fatalf("%s: want 200 without the values, got %d %s", target, rec.Code, body)
		}
		if !strings.Contains(body, `"certRef"`) || !strings.Contains(body, `"peerCARef"`) {
			t.Fatalf("%s: the certRef and peerCARef (names, not values) should still show: %s", target, body)
		}
	}
}
