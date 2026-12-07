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

func gatewayWithNetworks(name, ns string, withUplink bool, networks ...string) *unstructured.Unstructured {
	nets := make([]interface{}, 0, len(networks))
	for _, n := range networks {
		nets = append(nets, map[string]interface{}{"name": n, "kind": "ClusterUserDefinedNetwork", "address": "10.0.0.1/24"})
	}
	spec := map[string]interface{}{"networks": nets}
	if withUplink {
		spec["uplink"] = map[string]interface{}{"subnet": "s"}
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCNetworkGateway",
		"metadata":   map[string]interface{}{"name": name, "namespace": ns},
		"spec":       spec,
	}}
}

// Subnet metrics find the gateway that carries the network in a VPCNetworkGateway
// (the only router object this project has) and the interface the pod gives it:
// Multus names them net1, net2, ... in attachment order, and the uplink, when
// there is one, takes net1.
func TestSubnetMetrics_FindsTheGatewayAndTheInterfaceItsPodUses(t *testing.T) {
	cases := map[string]struct {
		uplink bool
		want   string
	}{
		"with an uplink the first workload network is net2": {true, "net2"},
		"without an uplink it is net1":                      {false, "net1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dyn := newFakeDynamicClient()
			if _, err := dyn.Resource(vpcNetworkGatewayGVR).Namespace("team-a").
				Create(context.Background(), gatewayWithNetworks("gw1", "team-a", c.uplink, "app-net"), metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			h := &SubnetMetricsHandler{dynClient: dyn}
			gw, ns, iface := h.resolveSubnetToInterface(context.Background(), "app-net", "")
			if gw != "gw1" || ns != "team-a" || iface != c.want {
				t.Fatalf("got gateway %q in %q interface %q, want gw1 in team-a interface %q", gw, ns, iface, c.want)
			}
		})
	}
}

func TestSubnetMetrics_AskForTheMetricsTheRouterPodExposes(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	dyn := newFakeDynamicClient()
	if _, err := dyn.Resource(vpcNetworkGatewayGVR).Namespace("team-a").
		Create(context.Background(), gatewayWithNetworks("gw1", "team-a", true, "app-net"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h := NewSubnetMetricsHandler(client, dyn, allowAllMetrics{})
	rec := httptest.NewRecorder()
	h.GetSubnetMetrics(rec, httptest.NewRequest(http.MethodGet, "/api/v1/subnets/app-net/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(recorded) == 0 {
		t.Fatal("no metric query was sent: the gateway was not found")
	}
	for _, q := range recorded {
		if strings.Contains(q, "router_") {
			t.Errorf("query %q asks for a router_ metric, which nothing exports", q)
		}
		if !strings.Contains(q, `device="net2"`) || !strings.Contains(q, `pod="vng-gw1"`) || !strings.Contains(q, `namespace="team-a"`) {
			t.Errorf("query %q does not select net2 of pod vng-gw1 in team-a", q)
		}
	}
}
