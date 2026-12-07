package vpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/platform-services-go-sdk/globaltaggingv1"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// lbClient serves the VPC API from routes, keyed "METHOD /path" (path without
// the /v1 prefix the SDK does not add here). Unknown routes fail the test.
func lbClient(t *testing.T, routes map[string]func(body map[string]any) (int, string)) *vpcClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		h, ok := routes[key]
		if !ok {
			t.Errorf("unexpected call %s", key)
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		var body map[string]any
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			var v any
			if err := json.Unmarshal(b, &v); err != nil {
				t.Errorf("%s: body is not JSON: %s", key, b)
			}
			switch x := v.(type) {
			case map[string]any:
				body = x
			default:
				body = map[string]any{"_": x}
			}
		}
		code, out := h(body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = fmt.Fprint(w, out)
	}))
	t.Cleanup(srv.Close)
	svc, err := vpcv1.NewVpcV1(&vpcv1.VpcV1Options{URL: srv.URL, Authenticator: &core.NoAuthAuthenticator{}})
	if err != nil {
		t.Fatal(err)
	}
	return &vpcClient{service: svc, limiter: NewRateLimiter(2)}
}

const lbJSON = `{"id":"lb1","name":"rovs-c1-lb-a-web-abc123","crn":"crn:lb1","hostname":"x.lb.appdomain.cloud",
 "is_public":false,"provisioning_status":"active","operating_status":"online",
 "private_ips":[{"address":"10.250.3.70","href":"h","id":"r1","name":"n","resource_type":"subnet_reserved_ip"}],
 "public_ips":[],"subnets":[{"id":"sub1","href":"h","crn":"c","name":"s","resource_type":"subnet"}],
 "pools":[{"id":"p1","name":"web","href":"h"}],"listeners":[{"id":"l1","href":"h"}]}`

func TestCreateLoadBalancer_SendsPoolsListenersAndMembersInOneCall(t *testing.T) {
	var got map[string]any
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"POST /load_balancers": func(b map[string]any) (int, string) { got = b; return 201, lbJSON },
	})
	lb, err := c.CreateLoadBalancer(context.Background(), CreateLoadBalancerOptions{
		Name: "rovs-c1-lb-a-web-abc123", Public: false, SubnetIDs: []string{"sub1"},
		Pools: []LBPoolSpec{{
			Name: "web", Protocol: "http", Algorithm: "weighted_round_robin", ProxyProtocol: "disabled",
			Monitor: LBMonitorSpec{Type: "http", URLPath: "/health", Delay: 5, Timeout: 2, MaxRetries: 2},
			Members: []LBMemberSpec{{Address: "10.250.3.4", Port: 8080, Weight: 50}},
		}},
		Listeners: []LBListenerSpec{{Protocol: "http", Port: 80, DefaultPool: "web"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if lb.ID != "lb1" {
		t.Errorf("id = %q", lb.ID)
	}
	if got["is_public"] != false {
		t.Errorf("is_public = %v", got["is_public"])
	}
	if _, ok := got["profile"]; ok {
		t.Errorf("no profile may be sent, got %v", got["profile"])
	}
	if s := got["subnets"].([]any)[0].(map[string]any); s["id"] != "sub1" {
		t.Errorf("subnets = %v", got["subnets"])
	}
	pool := got["pools"].([]any)[0].(map[string]any)
	hm := pool["health_monitor"].(map[string]any)
	if hm["type"] != "http" || hm["url_path"] != "/health" || hm["delay"] != float64(5) {
		t.Errorf("health_monitor = %v", hm)
	}
	m := pool["members"].([]any)[0].(map[string]any)
	if m["target"].(map[string]any)["address"] != "10.250.3.4" || m["port"] != float64(8080) || m["weight"] != float64(50) {
		t.Errorf("member = %v", m)
	}
	l := got["listeners"].([]any)[0].(map[string]any)
	if l["default_pool"].(map[string]any)["name"] != "web" || l["port"] != float64(80) || l["protocol"] != "http" {
		t.Errorf("listener = %v", l)
	}
}

func TestReplaceLoadBalancerPoolMembers_SendsTheWholeList(t *testing.T) {
	var got map[string]any
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"PUT /load_balancers/lb1/pools/p1/members": func(b map[string]any) (int, string) {
			got = b
			return 202, `{"members":[]}`
		},
	})
	err := c.ReplaceLoadBalancerPoolMembers(context.Background(), "lb1", "p1", []LBMemberSpec{
		{Address: "10.0.0.1", Port: 80, Weight: 50}, {Address: "10.0.0.2", Port: 80, Weight: 0},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	ms := got["members"].([]any)
	if len(ms) != 2 {
		t.Fatalf("members = %v", ms)
	}
	second := ms[1].(map[string]any)
	if second["target"].(map[string]any)["address"] != "10.0.0.2" || second["port"] != float64(80) || second["weight"] != float64(0) {
		t.Errorf("second member = %v", second)
	}
}

func TestGetLoadBalancer_ReadsAddressesAndSpecsBack(t *testing.T) {
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"GET /load_balancers/lb1": func(map[string]any) (int, string) { return 200, lbJSON },
		"GET /load_balancers/lb1/pools": func(map[string]any) (int, string) {
			return 200, `{"pools":[{"id":"p1","name":"web","href":"h","algorithm":"round_robin","protocol":"http","proxy_protocol":"disabled",
			 "provisioning_status":"active","session_persistence":{"type":"http_cookie"},
			 "health_monitor":{"type":"http","url_path":"/health","delay":5,"timeout":2,"max_retries":2,"port":8080}}]}`
		},
		"GET /load_balancers/lb1/pools/p1/members": func(map[string]any) (int, string) {
			return 200, `{"members":[{"id":"m1","href":"h","port":8080,"weight":50,"health":"ok","provisioning_status":"active","target":{"address":"10.250.3.4"}}]}`
		},
		"GET /load_balancers/lb1/listeners": func(map[string]any) (int, string) {
			return 200, `{"listeners":[{"id":"l1","href":"h","protocol":"http","port":80,"port_min":80,"port_max":80,"accept_proxy_protocol":false,
			 "provisioning_status":"active","connection_limit":100,"idle_connection_timeout":50,
			 "default_pool":{"id":"p1","name":"web","href":"h"},"policies":[{"id":"pol1","href":"h"}]}]}`
		},
		"GET /load_balancers/lb1/listeners/l1/policies": func(map[string]any) (int, string) {
			return 200, `{"policies":[{"id":"pol1","href":"h","name":"api","action":"forward","priority":1,"provisioning_status":"active",
			 "rules":[{"id":"r1","href":"h"}],"target":{"id":"p1","name":"web","href":"h"}}]}`
		},
		"GET /load_balancers/lb1/listeners/l1/policies/pol1/rules": func(map[string]any) (int, string) {
			return 200, `{"rules":[{"id":"r1","href":"h","condition":"equals","type":"hostname","value":"a.example.com","provisioning_status":"active"}]}`
		},
	})
	lb, err := c.GetLoadBalancer(context.Background(), "lb1")
	if err != nil {
		t.Fatal(err)
	}
	if lb.Hostname != "x.lb.appdomain.cloud" || lb.ProvisioningStatus != "active" || lb.IsPublic ||
		len(lb.PrivateIPs) != 1 || lb.PrivateIPs[0] != "10.250.3.70" || len(lb.SubnetIDs) != 1 || lb.SubnetIDs[0] != "sub1" {
		t.Errorf("load balancer = %+v", lb)
	}
	if len(lb.Pools) != 1 {
		t.Fatalf("pools = %+v", lb.Pools)
	}
	p := lb.Pools[0]
	want := LBPoolSpec{Name: "web", Protocol: "http", Algorithm: "round_robin", Persistence: "http_cookie", ProxyProtocol: "disabled",
		Monitor: LBMonitorSpec{Type: "http", URLPath: "/health", Port: 8080, Delay: 5, Timeout: 2, MaxRetries: 2},
		Members: []LBMemberSpec{{Address: "10.250.3.4", Port: 8080, Weight: 50}}}
	if p.ID != "p1" || p.Name != "web" || fmt.Sprint(p.Spec) != fmt.Sprint(want) {
		t.Errorf("pool = %+v\nwant spec %+v", p, want)
	}
	if len(lb.Listeners) != 1 {
		t.Fatalf("listeners = %+v", lb.Listeners)
	}
	l := lb.Listeners[0]
	if l.ID != "l1" || l.Spec != (LBListenerSpec{Protocol: "http", Port: 80, ConnectionLimit: 100, IdleTimeout: 50, DefaultPool: "web"}) {
		t.Errorf("listener = %+v", l)
	}
	wantPol := []LBPolicySpec{{Name: "api", Action: "forward", Priority: 1, TargetPool: "web",
		Rules: []LBPolicyRuleSpec{{Type: "hostname", Condition: "equals", Value: "a.example.com"}}}}
	if len(l.Policies) != 1 || l.Policies[0].ID != "pol1" || fmt.Sprint(l.Policies[0].Spec) != fmt.Sprint(wantPol[0]) {
		t.Errorf("policies = %+v\nwant %+v", l.Policies, wantPol)
	}
}

func TestListLoadBalancerPoolMembers_ReadsHealth(t *testing.T) {
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"GET /load_balancers/lb1/pools/p1/members": func(map[string]any) (int, string) {
			return 200, `{"members":[{"id":"m1","href":"h","port":8080,"weight":50,"health":"faulted","provisioning_status":"active","target":{"address":"10.250.3.4"}}]}`
		},
	})
	got, err := c.ListLoadBalancerPoolMembers(context.Background(), "lb1", "p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Address != "10.250.3.4" || got[0].Health != "faulted" || got[0].Weight != 50 {
		t.Errorf("members = %+v", got)
	}
}

func TestIsConflictError(t *testing.T) {
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"DELETE /load_balancers/busy": func(map[string]any) (int, string) {
			return 409, `{"errors":[{"code":"load_balancer_update_conflict","message":"The load balancer is updating"}]}`
		},
		"DELETE /load_balancers/gone": func(map[string]any) (int, string) {
			return 404, `{"errors":[{"code":"not_found","message":"not found"}]}`
		},
	})
	busy := c.DeleteLoadBalancer(context.Background(), "busy")
	if !IsConflictError(busy) {
		t.Errorf("409 must be a conflict: %v", busy)
	}
	if gone := c.DeleteLoadBalancer(context.Background(), "gone"); IsConflictError(gone) {
		t.Errorf("404 is not a conflict: %v", gone)
	}
	if IsConflictError(nil) || IsConflictError(errors.New("conflict")) {
		t.Error("nil and a plain error are not conflicts")
	}
}

func TestCreateLoadBalancer_TagsTheCRN(t *testing.T) {
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"POST /load_balancers": func(map[string]any) (int, string) { return 201, lbJSON },
	})
	var tagged string
	tsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		tagged = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"results":[]}`)
	}))
	t.Cleanup(tsrv.Close)
	g, err := globaltaggingv1.NewGlobalTaggingV1(&globaltaggingv1.GlobalTaggingV1Options{URL: tsrv.URL, Authenticator: &core.NoAuthAuthenticator{}})
	if err != nil {
		t.Fatal(err)
	}
	c.tagger = g
	if _, err := c.CreateLoadBalancer(context.Background(), CreateLoadBalancerOptions{
		Name: "n", SubnetIDs: []string{"sub1"}, Tags: []string{"rovs-cluster:c1", "rovs-resource-type:load-balancer"},
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tagged, "crn:lb1") || !strings.Contains(tagged, "rovs-resource-type:load-balancer") {
		t.Errorf("tag call body = %s", tagged)
	}
}

func TestCreateLoadBalancerListenerPolicy_ForwardNamesThePoolByID(t *testing.T) {
	var got map[string]any
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"GET /load_balancers/lb1/pools": func(map[string]any) (int, string) {
			return 200, `{"pools":[{"id":"p9","name":"api","href":"h"}]}`
		},
		"POST /load_balancers/lb1/listeners/l1/policies": func(b map[string]any) (int, string) {
			got = b
			return 201, `{"id":"pol1","href":"h","name":"api-host","action":"forward","priority":1,"provisioning_status":"create_pending","rules":[]}`
		},
	})
	ref, err := c.CreateLoadBalancerListenerPolicy(context.Background(), "lb1", "l1", LBPolicySpec{
		Name: "api-host", Action: "forward", Priority: 1, TargetPool: "api",
		Rules: []LBPolicyRuleSpec{{Type: "hostname", Condition: "equals", Value: "api.example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref.ID != "pol1" {
		t.Errorf("ref = %+v", ref)
	}
	if got["target"].(map[string]any)["id"] != "p9" || got["priority"] != float64(1) || got["action"] != "forward" {
		t.Errorf("body = %v", got)
	}
	r := got["rules"].([]any)[0].(map[string]any)
	if r["type"] != "hostname" || r["condition"] != "equals" || r["value"] != "api.example.com" {
		t.Errorf("rule = %v", r)
	}
}

func TestCreateLoadBalancerListenerPolicy_RejectHasNoTargetAndNeedsNoPoolLookup(t *testing.T) {
	var got map[string]any
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"POST /load_balancers/lb1/listeners/l1/policies": func(b map[string]any) (int, string) {
			got = b
			return 201, `{"id":"pol2","href":"h","name":"block","action":"reject","priority":2,"provisioning_status":"create_pending","rules":[]}`
		},
	})
	if _, err := c.CreateLoadBalancerListenerPolicy(context.Background(), "lb1", "l1", LBPolicySpec{
		Name: "block", Action: "reject", Priority: 2,
		Rules: []LBPolicyRuleSpec{{Type: "header", Condition: "equals", Field: "X-Bad", Value: "1"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["target"]; ok {
		t.Errorf("a reject policy has no target: %v", got)
	}
}

func TestDeleteLoadBalancerListenerPolicy_DeletesOnePolicy(t *testing.T) {
	called := false
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"DELETE /load_balancers/lb1/listeners/l1/policies/pol1": func(map[string]any) (int, string) { called = true; return 202, `` },
	})
	if err := c.DeleteLoadBalancerListenerPolicy(context.Background(), "lb1", "l1", "pol1"); err != nil || !called {
		t.Fatalf("called %v, err %v", called, err)
	}
}

func TestLoadBalancerSecurityGroups_AttachDetachAndReadBack(t *testing.T) {
	var calls []string
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"PUT /security_groups/sg2/targets/lb1": func(map[string]any) (int, string) {
			calls = append(calls, "attach")
			return 201, `{"id":"lb1","resource_type":"load_balancer","href":"h","crn":"c","name":"n"}`
		},
		"DELETE /security_groups/sg1/targets/lb1": func(map[string]any) (int, string) { calls = append(calls, "detach"); return 204, `` },
		"GET /load_balancers": func(map[string]any) (int, string) {
			return 200, `{"load_balancers":[{"id":"lb1","name":"n","security_groups":[{"id":"sg1","crn":"c","href":"h","name":"g"}]}],"limit":50,"total_count":1,"first":{"href":"h"}}`
		},
	})
	if err := c.AttachLoadBalancerSecurityGroup(context.Background(), "lb1", "sg2"); err != nil {
		t.Fatal(err)
	}
	if err := c.DetachLoadBalancerSecurityGroup(context.Background(), "lb1", "sg1"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "attach,detach" {
		t.Errorf("calls = %v", calls)
	}
	all, err := c.ListLoadBalancers(context.Background())
	if err != nil || len(all) != 1 || len(all[0].SecurityGroupIDs) != 1 || all[0].SecurityGroupIDs[0] != "sg1" {
		t.Errorf("list = %+v, %v", all, err)
	}
}

func TestPoolMembers_UnweightedPoolSendsNoWeight(t *testing.T) {
	// The VPC takes a member weight only in a weighted_round_robin pool.
	var created, replaced map[string]any
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"POST /load_balancers": func(b map[string]any) (int, string) { created = b; return 201, lbJSON },
		"PUT /load_balancers/lb1/pools/p1/members": func(b map[string]any) (int, string) {
			replaced = b
			return 202, `{"members":[]}`
		},
	})
	ms := []LBMemberSpec{{Address: "10.0.0.1", Port: 80}}
	if _, err := c.CreateLoadBalancer(context.Background(), CreateLoadBalancerOptions{
		Name: "n", SubnetIDs: []string{"s"},
		Pools: []LBPoolSpec{{Name: "web", Protocol: "tcp", Algorithm: "round_robin", Monitor: LBMonitorSpec{Type: "tcp", Delay: 5, Timeout: 2, MaxRetries: 2}, Members: ms}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.ReplaceLoadBalancerPoolMembers(context.Background(), "lb1", "p1", ms, false); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]map[string]any{
		"create":  created["pools"].([]any)[0].(map[string]any),
		"replace": replaced,
	} {
		m := body["members"].([]any)[0].(map[string]any)
		if _, ok := m["weight"]; ok {
			t.Errorf("%s sent a weight: %v", name, m)
		}
	}
}

func TestCreateLoadBalancerListener_SendsItsPoliciesInTheSameCall(t *testing.T) {
	var got map[string]any
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"GET /load_balancers/lb1/pools": func(map[string]any) (int, string) {
			return 200, `{"pools":[{"id":"p9","name":"web","href":"h"}]}`
		},
		"POST /load_balancers/lb1/listeners": func(b map[string]any) (int, string) {
			got = b
			return 201, `{"id":"l1","href":"h","protocol":"http","port":80,"port_min":80,"port_max":80,"accept_proxy_protocol":false,"provisioning_status":"create_pending"}`
		},
	})
	_, err := c.CreateLoadBalancerListener(context.Background(), "lb1", LBListenerSpec{Protocol: "http", Port: 80, DefaultPool: "web"},
		[]LBPolicySpec{
			{Name: "block", Action: "reject", Priority: 1, Rules: []LBPolicyRuleSpec{{Type: "path", Condition: "matches_regex", Value: "^/admin"}}},
			{Name: "api", Action: "forward", Priority: 2, TargetPool: "web", Rules: []LBPolicyRuleSpec{{Type: "hostname", Condition: "equals", Value: "api"}}},
		})
	if err != nil {
		t.Fatal(err)
	}
	pols, _ := got["policies"].([]any)
	if len(pols) != 2 {
		t.Fatalf("policies = %v", got["policies"])
	}
	first := pols[0].(map[string]any)
	second := pols[1].(map[string]any)
	if first["action"] != "reject" || first["priority"] != float64(1) || second["target"].(map[string]any)["id"] != "p9" {
		t.Errorf("policies = %v", pols)
	}
}
