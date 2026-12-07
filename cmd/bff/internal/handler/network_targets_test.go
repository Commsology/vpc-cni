package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
)

const primaryLabel = "k8s.ovn.org/primary-user-defined-network"

func labelledNS(name string, labelled bool) *corev1.Namespace {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   name,
		Labels: map[string]string{"kubernetes.io/metadata.name": name},
	}}
	if labelled {
		ns.Labels[primaryLabel] = ""
	}
	return ns
}

func postCUDN(t *testing.T, h *NetworkHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/cudns", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h.CreateCUDN(rec, req)
	return rec
}

func errMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp struct {
		Error struct{ Message string } `json:"error"`
	}
	decodeJSON(t, rec, &resp)
	return resp.Error.Message
}

func wantRefused(t *testing.T, rec *httptest.ResponseRecorder, dyn *fakeDynamic, msg string) {
	t.Helper()
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if got := errMessage(t, rec); got != msg {
		t.Fatalf("message %q, want %q", got, msg)
	}
	if n := cudnCount(t, dyn); n != 0 {
		t.Fatalf("%d CUDNs created, want none", n)
	}
}

func targetsHandler(dyn *fakeDynamic, nss ...*corev1.Namespace) *NetworkHandler {
	cs := fake.NewSimpleClientset()
	for _, ns := range nss {
		_, _ = cs.CoreV1().Namespaces().Create(context.Background(), ns, metav1.CreateOptions{})
	}
	return NewNetworkHandler(cs, dyn, nil, ClusterInfo{Mode: "unmanaged"})
}

func TestCreateCUDN_NoTargetsRefused(t *testing.T) {
	for _, body := range []string{
		`{"name":"n","topology":"Layer2","role":"Secondary"}`,
		`{"name":"n","topology":"Layer2","role":"Secondary","target_namespaces":[]}`,
		`{"name":"n","topology":"Layer2","role":"Secondary","target_namespaces":["", "  "]}`,
	} {
		dyn := newFakeDynClient()
		rec := postCUDN(t, targetsHandler(dyn), body)
		wantRefused(t, rec, dyn, "at least one target namespace is required")
	}
}

func TestCreateCUDN_BlankNamespaceRefused(t *testing.T) {
	dyn := newFakeDynClient()
	rec := postCUDN(t, targetsHandler(dyn), `{"name":"n","topology":"Layer2","role":"Secondary","target_namespaces":["","team-a"]}`)
	wantRefused(t, rec, dyn, "target namespace names cannot be blank")
}

func TestCreateCUDN_DuplicateNamespacesOK(t *testing.T) {
	dyn := newFakeDynClient()
	rec := postCUDN(t, targetsHandler(dyn), `{"name":"n","topology":"Layer2","role":"Secondary","target_namespaces":["team-a","team-a"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCreateCUDN_LocalNetPrimaryRefused(t *testing.T) {
	dyn := newFakeDynClient()
	rec := postCUDN(t, targetsHandler(dyn, labelledNS("team-a", true)), `{"name":"n","topology":"LocalNet","role":"Primary","cidr":"10.0.0.0/24","target_namespaces":["team-a"]}`)
	wantRefused(t, rec, dyn, "a LocalNet network cannot have the Primary role")
}

func TestCreateCUDN_PrimaryUnlabelledNamespaceRefused(t *testing.T) {
	dyn := newFakeDynClient()
	rec := postCUDN(t, targetsHandler(dyn, labelledNS("team-a", false)), `{"name":"n","topology":"Layer2","role":"Primary","cidr":"10.0.0.0/24","target_namespaces":["team-a"]}`)
	wantRefused(t, rec, dyn, `namespace "team-a" cannot take a Primary network: it was not created with the label k8s.ovn.org/primary-user-defined-network`)
}

func TestCreateCUDN_PrimaryMissingNamespaceRefused(t *testing.T) {
	dyn := newFakeDynClient()
	rec := postCUDN(t, targetsHandler(dyn), `{"name":"n","topology":"Layer2","role":"Primary","cidr":"10.0.0.0/24","target_namespaces":["team-a"]}`)
	wantRefused(t, rec, dyn, `namespace "team-a" does not exist`)
}

func seedPrimaryCUDN(t *testing.T, dyn *fakeDynamic, name, ns string) {
	t.Helper()
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1",
		"kind":       "ClusterUserDefinedNetwork",
		"metadata":   map[string]interface{}{"name": name},
		"spec": map[string]interface{}{
			"namespaceSelector": map[string]interface{}{
				"matchExpressions": []interface{}{map[string]interface{}{
					"key": "kubernetes.io/metadata.name", "operator": "In", "values": []interface{}{ns},
				}},
			},
			"network": map[string]interface{}{
				"topology": "Layer2",
				"layer2":   map[string]interface{}{"role": "Primary"},
			},
		},
	}}
	if _, err := dyn.Resource(cudnGVR).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateCUDN_PrimaryAlreadyTakenByCUDN(t *testing.T) {
	dyn := newFakeDynClient()
	seedPrimaryCUDN(t, dyn, "existing", "team-a")
	rec := postCUDN(t, targetsHandler(dyn, labelledNS("team-a", true)), `{"name":"n","topology":"Layer2","role":"Primary","cidr":"10.0.0.0/24","target_namespaces":["team-a"]}`)
	if rec.Code != http.StatusBadRequest || errMessage(t, rec) != `namespace "team-a" already has a Primary network: ClusterUserDefinedNetwork existing` {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	if n := cudnCount(t, dyn); n != 1 {
		t.Fatalf("%d CUDNs, want only the seeded one", n)
	}
}

func TestCreateCUDN_PrimaryAlreadyTakenByUDN(t *testing.T) {
	dyn := newFakeDynClient()
	createTestUDN(t, context.Background(), dyn, "team-a", "mine", "Layer2")
	udn, err := dyn.Resource(udnGVR).Namespace("team-a").Get(context.Background(), "mine", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(udn.Object, "Primary", "spec", "layer2", "role")
	if _, err := dyn.Resource(udnGVR).Namespace("team-a").Update(context.Background(), udn, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	rec := postCUDN(t, targetsHandler(dyn, labelledNS("team-a", true)), `{"name":"n","topology":"Layer2","role":"Primary","cidr":"10.0.0.0/24","target_namespaces":["team-a"]}`)
	if rec.Code != http.StatusBadRequest || errMessage(t, rec) != `namespace "team-a" already has a Primary network: UserDefinedNetwork mine` {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCreateCUDN_SecondaryOnTakenNamespaceOK(t *testing.T) {
	dyn := newFakeDynClient()
	seedPrimaryCUDN(t, dyn, "existing", "team-a")
	rec := postCUDN(t, targetsHandler(dyn, labelledNS("team-a", true)), `{"name":"n","topology":"Layer2","role":"Secondary","target_namespaces":["team-a"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCreateCUDN_PrimaryRecreateAfterDeleteOK(t *testing.T) {
	dyn := newFakeDynClient()
	h := targetsHandler(dyn, labelledNS("team-a", true))
	body := `{"name":"n","topology":"Layer2","role":"Primary","cidr":"10.0.0.0/24","target_namespaces":["team-a"]}`
	if rec := postCUDN(t, h, body); rec.Code != http.StatusCreated {
		t.Fatalf("first create: %d: %s", rec.Code, rec.Body.String())
	}
	if err := dyn.Resource(cudnGVR).Delete(context.Background(), "n", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if rec := postCUDN(t, h, body); rec.Code != http.StatusCreated {
		t.Fatalf("second create: %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCreateCUDN_PrimaryWithoutK8sClientIs503(t *testing.T) {
	dyn := newFakeDynClient()
	h := NewNetworkHandler(nil, dyn, nil, ClusterInfo{Mode: "unmanaged"})
	rec := postCUDN(t, h, `{"name":"n","topology":"Layer2","role":"Primary","cidr":"10.0.0.0/24","target_namespaces":["team-a"]}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CLIENT_NOT_CONFIGURED") {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	if n := cudnCount(t, dyn); n != 0 {
		t.Fatalf("%d CUDNs created", n)
	}
}
