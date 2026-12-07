package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func cudnObj(topology string, annots map[string]string, fins []string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1",
		"kind":       "ClusterUserDefinedNetwork",
		"metadata":   map[string]interface{}{"name": "n1"},
		"spec":       map[string]interface{}{"network": map[string]interface{}{"topology": topology}},
	}}
	if annots != nil {
		obj.SetAnnotations(annots)
	}
	if fins != nil {
		obj.SetFinalizers(fins)
	}
	return obj
}

func TestNetworkManagement_SubnetIDAnnotationIsManaged(t *testing.T) {
	obj := cudnObj("Localnet", map[string]string{annotations.SubnetID: "subnet-1"}, nil)
	if got := NetworkManagement(obj); got != ManagementManaged {
		t.Fatalf("got %q, want %q", got, ManagementManaged)
	}
}

func TestNetworkManagement_AdoptedFlagIsManagedAdopted(t *testing.T) {
	obj := cudnObj("Localnet", map[string]string{annotations.SubnetID: "subnet-1", annotations.SubnetAdopted: "true"}, nil)
	if got := NetworkManagement(obj); got != ManagementAdopted {
		t.Fatalf("got %q, want %q", got, ManagementAdopted)
	}
}

func TestNetworkManagement_CleanupFinalizerWithoutSubnetIsManaged(t *testing.T) {
	obj := cudnObj("Localnet", nil, []string{finalizers.CUDNCleanup})
	if got := NetworkManagement(obj); got != ManagementManaged {
		t.Fatalf("got %q, want %q", got, ManagementManaged)
	}
}

func TestNetworkManagement_OptInAnnotationsOnlyIsNotManaged(t *testing.T) {
	obj := cudnObj("Localnet", map[string]string{annotations.VLANID: "100"}, nil)
	if got := NetworkManagement(obj); got != ManagementNotManaged {
		t.Fatalf("got %q, want %q", got, ManagementNotManaged)
	}
}

func TestNetworkManagement_Layer2IsLayer2(t *testing.T) {
	cudn := cudnObj("Layer2", nil, nil)
	if got := NetworkManagement(cudn); got != ManagementLayer2 {
		t.Fatalf("cudn: got %q, want %q", got, ManagementLayer2)
	}
	udn := &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": "u1", "namespace": "ns"},
		"spec":     map[string]interface{}{"topology": "Layer2"},
	}}
	if got := NetworkManagement(udn); got != ManagementLayer2 {
		t.Fatalf("udn: got %q, want %q", got, ManagementLayer2)
	}
}

func TestListCUDNs_NotManagedHasNoReadiness(t *testing.T) {
	ctx := context.Background()
	client := newFakeDynamicClient()
	obj := cudnObj("Localnet", map[string]string{annotations.VLANID: "100"}, nil)
	if _, err := client.Resource(cudnGVR).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h := NewNetworkHandler(nil, client, nil, ClusterInfo{})

	w := httptest.NewRecorder()
	h.ListCUDNs(w, httptest.NewRequest(http.MethodGet, "/api/v1/cudns", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got []model.NetworkDefinition
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d networks", len(got))
	}
	if got[0].Management != ManagementNotManaged {
		t.Errorf("management = %q, want %q", got[0].Management, ManagementNotManaged)
	}
	if got[0].Readiness != nil {
		t.Errorf("readiness = %+v, want nil", got[0].Readiness)
	}
}
