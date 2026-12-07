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

func setOneToOne(h *NetworkGatewayHandler, method, ns, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.HandleSetOneToOne(rec, httptest.NewRequest(method, "/api/v1/network-gateways/gw/one-to-one?namespace="+ns, strings.NewReader(body)))
	return rec
}

func parGatewaySpec() map[string]interface{} {
	return map[string]interface{}{
		"uplink": map[string]interface{}{"network": "up", "publicAddressRange": map[string]interface{}{"enabled": true}},
		"nat":    map[string]interface{}{"snat": []interface{}{map[string]interface{}{"source": "10.1.0.0/24"}}},
	}
}

func natOf(t *testing.T, h *NetworkGatewayHandler) map[string]interface{} {
	t.Helper()
	obj, err := h.dynClient.Resource(vpcNetworkGatewayGVR).Namespace("team-a").Get(context.Background(), "gw", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	nat, _, _ := unstructured.NestedMap(obj.Object, "spec", "nat")
	return nat
}

const oneMapping = `{"mappings":[{"externalAddress":"163.1.2.10","internalAddress":"10.1.0.20"}]}`

func TestOneToOne_SetsTheMappingsAndKeepsTheOtherNATRules(t *testing.T) {
	h := haGatewayFixture(t, parGatewaySpec(), nil)
	rec := setOneToOne(h, http.MethodPut, "team-a", oneMapping)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	nat := natOf(t, h)
	list, _ := nat["oneToOne"].([]interface{})
	if len(list) != 1 {
		t.Fatalf("oneToOne = %v", nat["oneToOne"])
	}
	m := list[0].(map[string]interface{})
	if m["externalAddress"] != "163.1.2.10" || m["internalAddress"] != "10.1.0.20" {
		t.Errorf("mapping = %v", m)
	}
	if _, ok := nat["snat"]; !ok {
		t.Error("the snat rules must stay")
	}
}

func TestOneToOne_AnEmptyListRemovesTheMappings(t *testing.T) {
	spec := parGatewaySpec()
	spec["nat"].(map[string]interface{})["oneToOne"] = []interface{}{map[string]interface{}{"externalAddress": "163.1.2.10", "internalAddress": "10.1.0.20"}}
	h := haGatewayFixture(t, spec, nil)
	if rec := setOneToOne(h, http.MethodPut, "team-a", `{"mappings":[]}`); rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	nat := natOf(t, h)
	if _, ok := nat["oneToOne"]; ok {
		t.Errorf("oneToOne must be gone: %v", nat)
	}
	if _, ok := nat["snat"]; !ok {
		t.Error("the snat rules must stay")
	}
}

func TestOneToOne_RefusesWhatCannotBeRight(t *testing.T) {
	cases := map[string]string{
		"not an address":       `{"mappings":[{"externalAddress":"163.1.2","internalAddress":"10.1.0.20"}]}`,
		"external used twice":  `{"mappings":[{"externalAddress":"163.1.2.10","internalAddress":"10.1.0.20"},{"externalAddress":"163.1.2.10","internalAddress":"10.1.0.21"}]}`,
		"internal used twice":  `{"mappings":[{"externalAddress":"163.1.2.10","internalAddress":"10.1.0.20"},{"externalAddress":"163.1.2.11","internalAddress":"10.1.0.20"}]}`,
		"same address in both": `{"mappings":[{"externalAddress":"163.1.2.10","internalAddress":"163.1.2.10"}]}`,
		"no body":              ``,
		"not JSON":             `nope`,
		"mappings missing":     `{}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			h := haGatewayFixture(t, parGatewaySpec(), nil)
			if rec := setOneToOne(h, http.MethodPut, "team-a", body); rec.Code != http.StatusBadRequest {
				t.Errorf("got %d, want 400: %s", rec.Code, rec.Body)
			}
			if _, ok := natOf(t, h)["oneToOne"]; ok {
				t.Error("a refused request must change nothing")
			}
		})
	}
}

func TestOneToOne_NeedsAPublicAddressRange(t *testing.T) {
	h := haGatewayFixture(t, map[string]interface{}{"uplink": map[string]interface{}{"network": "up"}}, nil)
	rec := setOneToOne(h, http.MethodPut, "team-a", oneMapping)
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d, want 409: %s", rec.Code, rec.Body)
	}
}

func TestOneToOne_UnknownGatewayAndWrongMethod(t *testing.T) {
	h := haGatewayFixture(t, parGatewaySpec(), nil)
	if rec := setOneToOne(h, http.MethodPut, "elsewhere", oneMapping); rec.Code != http.StatusNotFound {
		t.Errorf("unknown gateway: got %d, want 404", rec.Code)
	}
	if rec := setOneToOne(h, http.MethodPost, "team-a", oneMapping); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: got %d, want 405", rec.Code)
	}
	if rec := setOneToOne(h, http.MethodPut, "", oneMapping); rec.Code != http.StatusBadRequest {
		t.Errorf("no namespace: got %d, want 400", rec.Code)
	}
}
