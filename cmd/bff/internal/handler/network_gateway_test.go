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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

const leaseGatewayUID = "gw-uid-1"

// leaseFixture creates gateway "x" in namespace "team-a" with two networks
// and DHCP on, optionally with an uplink, plus a router pod "vng-x" that
// carries the given owner references. It returns the handler and a pointer
// to the pod addresses the handler asked for the router status.
func leaseFixture(t *testing.T, uplink bool, owners []metav1.OwnerReference) (*NetworkGatewayHandler, *[]string) {
	t.Helper()
	spec := map[string]interface{}{
		"networks": []interface{}{
			map[string]interface{}{"name": "a", "address": "10.0.1.1/24"},
			map[string]interface{}{"name": "b", "address": "10.0.2.1/24"},
		},
		"dhcp": map[string]interface{}{"enabled": true},
	}
	if uplink {
		spec["uplink"] = map[string]interface{}{"network": "up"}
	}
	dyn := newFakeDynamicClient()
	_, err := dyn.Resource(vpcNetworkGatewayGVR).Namespace("team-a").Create(context.Background(), &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
			"kind":       "VPCNetworkGateway",
			"metadata":   map[string]interface{}{"name": "x", "namespace": "team-a", "uid": leaseGatewayUID},
			"spec":       spec,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	k8s := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "vng-x", Namespace: "team-a",
			Labels:          map[string]string{"app": "x"},
			OwnerReferences: owners,
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.128.0.9"},
	})

	h := NewNetworkGatewayHandler(dyn, k8s)
	var asked []string
	h.fetchStatus = func(_ context.Context, podIP string) ([]byte, error) {
		asked = append(asked, podIP)
		return []byte(`{"segments":{` +
			`"net1":{"lines":["1700000000 aa:bb:cc:dd:ee:01 10.0.1.5 vm1 *"]},` +
			`"net2":{"lines":["1700000001 aa:bb:cc:dd:ee:02 10.0.2.6 vm2 *"]},` +
			`"net3":{"lines":["1700000002 aa:bb:cc:dd:ee:03 10.0.3.7 vm3 *"]}}}`), nil
	}
	return h, &asked
}

func getLeases(h *NetworkGatewayHandler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.HandleGetNetworkGatewayLeases(rec, httptest.NewRequest(http.MethodGet,
		"/api/v1/network-gateways/x/leases?namespace=team-a", nil))
	return rec
}

func ownedBy(uid string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "x", UID: types.UID(uid),
	}}
}

func TestLeases_RequiresOwnedPod(t *testing.T) {
	for name, owners := range map[string][]metav1.OwnerReference{
		"no owner":        nil,
		"another gateway": ownedBy("some-other-uid"),
	} {
		h, asked := leaseFixture(t, false, owners)
		rec := getLeases(h)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", name, rec.Code)
		}
		if len(*asked) != 0 {
			t.Errorf("%s: must not read a pod the gateway does not own, asked %v", name, *asked)
		}
	}
}

func TestLeases_UnknownGatewayIs404(t *testing.T) {
	h, asked := leaseFixture(t, false, ownedBy(leaseGatewayUID))
	rec := httptest.NewRecorder()
	h.HandleGetNetworkGatewayLeases(rec, httptest.NewRequest(http.MethodGet,
		"/api/v1/network-gateways/missing/leases?namespace=team-a", nil))
	if rec.Code != http.StatusNotFound || len(*asked) != 0 {
		t.Fatalf("got %d, asked %v; want 404 and no read", rec.Code, *asked)
	}
}

func TestLeases_ReadsStatusOfOwnedPod(t *testing.T) {
	h, asked := leaseFixture(t, false, ownedBy(leaseGatewayUID))
	rec := getLeases(h)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if want := []string{"10.128.0.9"}; len(*asked) != 1 || (*asked)[0] != want[0] {
		t.Fatalf("asked %v, want the pod address %v", *asked, want)
	}
	body := rec.Body.String()
	for _, ip := range []string{"10.0.1.5", "10.0.2.6"} {
		if !strings.Contains(body, ip) {
			t.Errorf("response lacks the lease %s: %s", ip, body)
		}
	}
	if strings.Contains(body, "10.0.3.7") {
		t.Errorf("response holds a lease of a network with no DHCP: %s", body)
	}
}

func TestLeases_UplinkTakesNet1(t *testing.T) {
	h, _ := leaseFixture(t, true, ownedBy(leaseGatewayUID))
	rec := getLeases(h)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "10.0.1.5") || !strings.Contains(body, "10.0.2.6") || !strings.Contains(body, "10.0.3.7") {
		t.Errorf("with an uplink the workload networks are net2 and net3: %s", body)
	}
}

func TestLeases_PodWithoutAddressIs404(t *testing.T) {
	h, asked := leaseFixture(t, false, ownedBy(leaseGatewayUID))
	pod, err := h.k8sClient.CoreV1().Pods("team-a").Get(context.Background(), "vng-x", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod.Status.PodIP = ""
	if _, err := h.k8sClient.CoreV1().Pods("team-a").UpdateStatus(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if rec := getLeases(h); rec.Code != http.StatusNotFound || len(*asked) != 0 {
		t.Fatalf("got %d, asked %v; want 404 and no read", rec.Code, *asked)
	}
}
