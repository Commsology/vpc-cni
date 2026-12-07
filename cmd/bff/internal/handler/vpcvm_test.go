package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
)

// newFakeVPCVMClient creates a fake dynamic client with vpcvirtualmachines registered.
func newFakeVPCVMClient() *fakedynamic.FakeDynamicClient {
	scheme := runtime.NewScheme()
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{
		Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Kind: "VPCVirtualMachineList",
	}, &unstructured.UnstructuredList{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{
		Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Kind: "VPCVirtualMachine",
	}, &unstructured.Unstructured{})

	gvrToListKind := map[schema.GroupVersionResource]string{
		vpcvmGVR: "VPCVirtualMachineList",
	}

	return fakedynamic.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrToListKind)
}

func TestCreateVPCVM(t *testing.T) {
	scheme := runtime.NewScheme()
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{
		Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Kind: "VPCVirtualMachineList",
	}, &unstructured.UnstructuredList{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{
		Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Kind: "VPCVirtualMachine",
	}, &unstructured.Unstructured{})
	gvrToListKind := map[schema.GroupVersionResource]string{
		vpcvmGVR: "VPCVirtualMachineList",
	}
	client := fakedynamic.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrToListKind)
	h := &VPCVMHandler{dynamicClient: client}
	body := `{"name":"web01","namespace":"team-a","virtualMachineTemplate":{"running":false},"networks":[{"name":"blue","cudnRef":"vlan250"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/vpcvms", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.Create(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	_, err := client.Resource(vpcvmGVR).Namespace("team-a").Get(context.Background(), "web01", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("vvm not created: %v", err)
	}
}

func TestListVPCVMs(t *testing.T) {
	client := newFakeVPCVMClient()
	h := &VPCVMHandler{dynamicClient: client}

	// Pre-create two VMs in different namespaces
	for _, item := range []struct{ ns, name string }{{"ns1", "vm1"}, {"ns2", "vm2"}} {
		obj := &unstructured.Unstructured{
			Object: map[string]interface{}{
				"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
				"kind":       "VPCVirtualMachine",
				"metadata": map[string]interface{}{
					"name":      item.name,
					"namespace": item.ns,
				},
			},
		}
		if _, err := client.Resource(vpcvmGVR).Namespace(item.ns).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/vpcvms", nil)
	rec := httptest.NewRecorder()
	h.List(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestGetVPCVM(t *testing.T) {
	client := newFakeVPCVMClient()
	h := &VPCVMHandler{dynamicClient: client}

	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
			"kind":       "VPCVirtualMachine",
			"metadata": map[string]interface{}{
				"name":      "vm1",
				"namespace": "team-a",
			},
		},
	}
	if _, err := client.Resource(vpcvmGVR).Namespace("team-a").Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("setup: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/vpcvms/team-a/vm1", nil)
	rec := httptest.NewRecorder()
	h.Get(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestDeleteVPCVM(t *testing.T) {
	client := newFakeVPCVMClient()
	h := &VPCVMHandler{dynamicClient: client}

	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
			"kind":       "VPCVirtualMachine",
			"metadata": map[string]interface{}{
				"name":      "vm1",
				"namespace": "team-a",
			},
		},
	}
	if _, err := client.Resource(vpcvmGVR).Namespace("team-a").Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("setup: %v", err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/vpcvms/team-a/vm1", nil)
	rec := httptest.NewRecorder()
	h.Delete(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	_, err := client.Resource(vpcvmGVR).Namespace("team-a").Get(context.Background(), "vm1", metav1.GetOptions{})
	if err == nil {
		t.Fatal("expected VPCVirtualMachine to be deleted, but it still exists")
	}
}

func TestBuildVPCVMUnstructured_WritesIPConfig(t *testing.T) {
	req := model.CreateVPCVMRequest{
		Name: "v1", Namespace: "vm-demo",
		Networks: []model.VPCVMNetworkReq{{
			Name: "n0", CUDNRef: "l2",
			IPConfig: &model.VPCVMIPConfigReq{Mode: "static", Address: "192.168.5.10", PrefixLength: 24, Gateway: "192.168.5.1"},
		}},
	}
	obj, err := buildVPCVMUnstructured(req)
	if err != nil {
		t.Fatal(err)
	}
	nets, _, _ := unstructured.NestedSlice(obj.Object, "spec", "networks")
	ic, _, _ := unstructured.NestedMap(nets[0].(map[string]interface{}), "ipConfig")
	if ic["mode"] != "static" || ic["address"] != "192.168.5.10" || ic["gateway"] != "192.168.5.1" {
		t.Fatalf("unexpected ipConfig: %#v", ic)
	}
	if pl, _ := ic["prefixLength"].(int64); pl != 24 {
		t.Fatalf("prefixLength = %v, want 24", ic["prefixLength"])
	}
}

func TestBuildVPCVMUnstructured_OmitsIPConfigWhenNil(t *testing.T) {
	req := model.CreateVPCVMRequest{Name: "v2", Namespace: "vm-demo",
		Networks: []model.VPCVMNetworkReq{{Name: "n0", CUDNRef: "ln"}}}
	obj, _ := buildVPCVMUnstructured(req)
	nets, _, _ := unstructured.NestedSlice(obj.Object, "spec", "networks")
	if _, found := nets[0].(map[string]interface{})["ipConfig"]; found {
		t.Fatal("ipConfig should be omitted when nil")
	}
}

func TestVPCVMHandler_NilClient(t *testing.T) {
	h := &VPCVMHandler{dynamicClient: nil}

	for _, tc := range []struct {
		name    string
		method  string
		path    string
		body    string
		handler func(http.ResponseWriter, *http.Request)
	}{
		{"list", http.MethodGet, "/api/v1/vpcvms", "", h.List},
		{"create", http.MethodPost, "/api/v1/vpcvms", `{"name":"x","namespace":"y"}`, h.Create},
		{"get", http.MethodGet, "/api/v1/vpcvms/ns/name", "", h.Get},
		{"delete", http.MethodDelete, "/api/v1/vpcvms/ns/name", "", h.Delete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bodyReader *strings.Reader
			if tc.body != "" {
				bodyReader = strings.NewReader(tc.body)
			} else {
				bodyReader = strings.NewReader("")
			}
			req := httptest.NewRequest(tc.method, tc.path, bodyReader)
			rec := httptest.NewRecorder()
			tc.handler(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
