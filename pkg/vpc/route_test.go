package vpc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func TestUpdateRoute_PatchesNextHopOnly(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"route-1","name":"r","destination":"10.0.0.0/8","action":"deliver","zone":{"name":"eu-de-3"},"next_hop":{"address":"10.250.0.9"}}`))
	}))
	defer srv.Close()
	svc, err := vpcv1.NewVpcV1(&vpcv1.VpcV1Options{URL: srv.URL, Authenticator: &core.NoAuthAuthenticator{}})
	if err != nil {
		t.Fatal(err)
	}
	c := &vpcClient{service: svc, limiter: NewRateLimiter(2)}

	got, err := c.UpdateRoute(context.Background(), "vpc-1", "rt-1", "route-1", UpdateRouteOptions{NextHopIP: "10.250.0.9"})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPatch || gotPath != "/vpcs/vpc-1/routing_tables/rt-1/routes/route-1" {
		t.Errorf("want PATCH on the route, got %s %s", gotMethod, gotPath)
	}
	if len(gotBody) != 1 {
		t.Errorf("the patch must carry only next_hop, got %v", gotBody)
	}
	nh, _ := gotBody["next_hop"].(map[string]any)
	if nh["address"] != "10.250.0.9" {
		t.Errorf("want next_hop.address 10.250.0.9, got %v", gotBody["next_hop"])
	}
	if got.ID != "route-1" || got.NextHop != "10.250.0.9" {
		t.Errorf("want the updated route back with the same ID, got %+v", got)
	}
}

func TestUpdateRoute_RefusesAnEmptyNextHop(t *testing.T) {
	c := &vpcClient{limiter: NewRateLimiter(2)}
	if _, err := c.UpdateRoute(context.Background(), "v", "rt", "r", UpdateRouteOptions{}); err == nil {
		t.Fatal("an update with no next hop changes nothing and must be refused")
	}
}

func TestRouteFromSDK_KeepsAVPNConnectionNextHop(t *testing.T) {
	id := "conn-1"
	ip := "10.0.0.9"
	r := routeFromSDK(&vpcv1.Route{Destination: strPtr("192.168.0.0/24"), Action: strPtr("deliver"),
		NextHop: &vpcv1.RouteNextHopVPNGatewayConnectionReference{ID: &id}})
	if r.NextHopVPNConnectionID != "conn-1" || r.NextHop != "" {
		t.Fatalf("vpn next hop lost: %+v", r)
	}
	r = routeFromSDK(&vpcv1.Route{NextHop: &vpcv1.RouteNextHopIP{Address: &ip}})
	if r.NextHop != "10.0.0.9" || r.NextHopVPNConnectionID != "" {
		t.Fatalf("ip next hop: %+v", r)
	}
}
