package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const switchoverAnnotationKey = "vpc.rovs.ibm.com/switchover"

func haGatewayFixture(t *testing.T, spec map[string]interface{}, status map[string]interface{}) *NetworkGatewayHandler {
	t.Helper()
	dyn := newFakeDynamicClient()
	obj := map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCNetworkGateway",
		"metadata":   map[string]interface{}{"name": "gw", "namespace": "team-a"},
		"spec":       spec,
	}
	if status != nil {
		obj["status"] = status
	}
	if _, err := dyn.Resource(vpcNetworkGatewayGVR).Namespace("team-a").Create(context.Background(), &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	return NewNetworkGatewayHandler(dyn, nil)
}

func switchover(h *NetworkGatewayHandler, method, ns string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.HandleSwitchoverNetworkGateway(rec, httptest.NewRequest(method, "/api/v1/network-gateways/gw/switchover?namespace="+ns, strings.NewReader("")))
	return rec
}

func readyHA() (map[string]interface{}, map[string]interface{}) {
	return map[string]interface{}{"highAvailability": map[string]interface{}{"mode": "ActiveStandby"}},
		map[string]interface{}{"highAvailability": map[string]interface{}{"activeMember": int64(0), "standbyReady": true}}
}

func TestSwitchover_SetsTheAnnotationAndAnswers202(t *testing.T) {
	spec, status := readyHA()
	h := haGatewayFixture(t, spec, status)
	rec := switchover(h, http.MethodPost, "team-a")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
	}
	obj, err := h.dynClient.Resource(vpcNetworkGatewayGVR).Namespace("team-a").Get(context.Background(), "gw", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if obj.GetAnnotations()[switchoverAnnotationKey] == "" {
		t.Errorf("the operator is asked through %s, annotations = %v", switchoverAnnotationKey, obj.GetAnnotations())
	}
}

func TestSwitchover_Answers409WithoutHighAvailability(t *testing.T) {
	h := haGatewayFixture(t, map[string]interface{}{}, nil)
	if rec := switchover(h, http.MethodPost, "team-a"); rec.Code != http.StatusConflict {
		t.Errorf("got %d, want 409", rec.Code)
	}
}

func TestSwitchover_Answers409WithoutAReadyStandby(t *testing.T) {
	spec, _ := readyHA()
	h := haGatewayFixture(t, spec, map[string]interface{}{"highAvailability": map[string]interface{}{"activeMember": int64(0), "standbyReady": false}})
	rec := switchover(h, http.MethodPost, "team-a")
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d, want 409", rec.Code)
	}
	obj, _ := h.dynClient.Resource(vpcNetworkGatewayGVR).Namespace("team-a").Get(context.Background(), "gw", metav1.GetOptions{})
	if obj.GetAnnotations()[switchoverAnnotationKey] != "" {
		t.Error("a refused request leaves nothing behind")
	}
}

func TestSwitchover_UnknownGatewayIs404AndGetIs405AndNamespaceIsRequired(t *testing.T) {
	spec, status := readyHA()
	h := haGatewayFixture(t, spec, status)
	rec := httptest.NewRecorder()
	h.HandleSwitchoverNetworkGateway(rec, httptest.NewRequest(http.MethodPost, "/api/v1/network-gateways/nope/switchover?namespace=team-a", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown gateway: got %d, want 404", rec.Code)
	}
	if rec := switchover(h, http.MethodGet, "team-a"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: got %d, want 405", rec.Code)
	}
	if rec := switchover(h, http.MethodPost, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("no namespace: got %d, want 400", rec.Code)
	}
}

func TestGatewayDetail_CarriesTheHighAvailabilityStatus(t *testing.T) {
	spec, status := readyHA()
	status["highAvailability"].(map[string]interface{})["epoch"] = int64(3)
	h := haGatewayFixture(t, spec, status)
	rec := httptest.NewRecorder()
	h.HandleGetNetworkGateway(rec, httptest.NewRequest(http.MethodGet, "/api/v1/network-gateways/gw?namespace=team-a", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"standbyReady":true`) || !strings.Contains(rec.Body.String(), `"epoch":3`) {
		t.Errorf("the detail must carry status.highAvailability: %d %s", rec.Code, rec.Body)
	}
}
