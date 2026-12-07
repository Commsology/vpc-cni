package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// layer2GatewayWorld is gateway gw in namespace a on Layer2 network app-net
// with its router pod at 10.244.1.5, and web1, a running VM labelled app=web
// on app-net with MAC 02:00:00:00:00:01 and no address of its own.
func layer2GatewayWorld(t *testing.T) client.Reader {
	t.Helper()
	yes := true
	gw := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "a", UID: "gw-uid"},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Networks: []v1alpha1.NetworkAttachment{{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"}},
			DHCP:     &v1alpha1.RouterDHCP{Enabled: true},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-gw", Namespace: "a", OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "gw", UID: "gw-uid", Controller: &yes}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.1.5"},
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "a", Labels: map[string]string{"net": "on"}}}
	cudn := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1", "kind": "ClusterUserDefinedNetwork",
		"metadata": map[string]interface{}{"name": "app-net", "uid": "cudn-uid"},
		"spec": map[string]interface{}{
			"namespaceSelector": map[string]interface{}{"matchLabels": map[string]interface{}{"net": "on"}},
			"network":           map[string]interface{}{"topology": "Layer2"},
		},
	}}
	nad := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "k8s.cni.cncf.io/v1", "kind": "NetworkAttachmentDefinition"}}
	nad.SetName("app-net")
	nad.SetNamespace("a")
	nad.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "k8s.ovn.org/v1", Kind: "ClusterUserDefinedNetwork", Name: "app-net", UID: "cudn-uid", Controller: &yes}})
	vm := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine",
		"metadata": map[string]interface{}{"name": "web1", "namespace": "a", "labels": map[string]interface{}{"app": "web"}}}}
	vmi := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachineInstance",
		"metadata": map[string]interface{}{"name": "web1", "namespace": "a"},
		"spec": map[string]interface{}{"networks": []interface{}{
			map[string]interface{}{"name": "seg", "multus": map[string]interface{}{"networkName": "app-net"}}}},
		"status": map[string]interface{}{"phase": "Running", "interfaces": []interface{}{
			map[string]interface{}{"name": "seg", "mac": "02:00:00:00:00:01"}}},
	}}
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return crfake.NewClientBuilder().WithScheme(s).WithObjects(gw, pod, ns, cudn, nad, vm, vmi).Build()
}

func gatewayPreviewMux(t *testing.T, router func(context.Context, string) ([]byte, error)) *http.ServeMux {
	t.Helper()
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	h := NewLoadBalancerHandler(newFakeDynClient(), cs, nil, "c1")
	h.gateways = layer2GatewayWorld(t)
	h.routerStatus = router
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/loadbalancers/preview", h.HandlePreview)
	return mux
}

func gatewayPreviewBody() string {
	b, _ := json.Marshal(map[string]interface{}{
		"namespace": "a",
		"gateway":   "gw",
		"pool": map[string]interface{}{
			"name": "web", "protocol": "tcp",
			"members": map[string]interface{}{
				"selector": map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}},
				"network":  "app-net", "port": 8080,
			},
			"monitor": map[string]interface{}{"type": "tcp"},
		},
	})
	return string(b)
}

type gatewayPreviewAnswer struct {
	previewAnswer
	LeasesUnreadable bool `json:"leasesUnreadable"`
}

// A VM on a gateway network with no IPAM is found by its DHCP lease, as the
// router finds it.
func TestPreviewMembers_GatewayAddsLayer2LeaseMembers(t *testing.T) {
	mux := gatewayPreviewMux(t, func(_ context.Context, ip string) ([]byte, error) {
		if ip != "10.244.1.5" {
			return nil, fmt.Errorf("asked %s, not the router pod", ip)
		}
		return []byte(`{"segments":{"net1":{"running":true,"hosts":[["02:00:00:00:00:01","10.100.0.30"]]}},"lb":{}}`), nil
	})

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers/preview", gatewayPreviewBody())

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	var got gatewayPreviewAnswer
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Members) != 1 || got.Members[0].VM != "web1" || got.Members[0].Address != "10.100.0.30" || got.LeasesUnreadable {
		t.Fatalf("want web1 at 10.100.0.30, got %s", rec.Body.String())
	}
}

// When the router cannot be read, the preview says that VMs found by DHCP
// lease may be missing, instead of an empty list that looks complete.
func TestPreviewMembers_GatewayRouterUnreadable(t *testing.T) {
	mux := gatewayPreviewMux(t, func(context.Context, string) ([]byte, error) { return nil, fmt.Errorf("refused") })

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers/preview", gatewayPreviewBody())

	var got gatewayPreviewAnswer
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusOK || len(got.Members) != 0 || !got.LeasesUnreadable {
		t.Fatalf("want 200, no members, leasesUnreadable; got %d %s", rec.Code, rec.Body.String())
	}
}
