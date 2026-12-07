package loadbalancer

import (
	"fmt"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestDesired_PoolsListenersPolicies(t *testing.T) {
	s := spec()
	s.Pools[0].Persistence = "cookie"
	api := s.Pools[0]
	api.Name = "api"
	api.Persistence = ""
	api.ProxyProtocol = "v2"
	api.Monitor = v1alpha1.LBMonitor{Type: "tcp", IntervalSeconds: 10, TimeoutSeconds: 3, MaxRetries: 4, Port: 9000}
	s.Pools = append(s.Pools, api)
	s.Listeners[0].MaxConnections = 100
	s.Listeners[0].IdleTimeoutSeconds = 30
	s.Listeners[0].Rules = []v1alpha1.LBRule{
		{Name: "api-host", Match: v1alpha1.LBMatch{Host: "api.example.com"}, Action: "forward", Pool: "api"},
		{Name: "old", Match: v1alpha1.LBMatch{Path: "/old"}, Action: "redirect", RedirectURL: "https://new.example.com", RedirectCode: 301},
		{Name: "block", Match: v1alpha1.LBMatch{Header: "X-Bad", HeaderValue: "1"}, Action: "reject"},
	}
	members := map[string][]vpc.LBMemberSpec{"web": {{Address: "10.0.0.1", Port: 8080, Weight: 50}}}

	pools, ls, policies := Desired(s, members)

	wantWeb := vpc.LBPoolSpec{Name: "web", Protocol: "http", Algorithm: "round_robin", Persistence: "http_cookie", ProxyProtocol: "disabled",
		Monitor: vpc.LBMonitorSpec{Type: "http", URLPath: "/health", Delay: 5, Timeout: 2, MaxRetries: 2},
		Members: []vpc.LBMemberSpec{{Address: "10.0.0.1", Port: 8080, Weight: 50}}}
	wantAPI := vpc.LBPoolSpec{Name: "api", Protocol: "http", Algorithm: "round_robin", ProxyProtocol: "v2",
		Monitor: vpc.LBMonitorSpec{Type: "tcp", Port: 9000, Delay: 10, Timeout: 3, MaxRetries: 4}}
	if len(pools) != 2 || fmt.Sprint(pools[0]) != fmt.Sprint(wantWeb) || fmt.Sprint(pools[1]) != fmt.Sprint(wantAPI) {
		t.Errorf("pools = %+v\nwant %+v\n     %+v", pools, wantWeb, wantAPI)
	}
	wantL := vpc.LBListenerSpec{Protocol: "http", Port: 80, ConnectionLimit: 100, IdleTimeout: 30, DefaultPool: "web"}
	if len(ls) != 1 || ls[0] != wantL {
		t.Errorf("listeners = %+v; want %+v", ls, wantL)
	}
	want := []vpc.LBPolicySpec{
		{Name: "api-host", Action: "forward", Priority: 1, TargetPool: "api",
			Rules: []vpc.LBPolicyRuleSpec{{Type: "hostname", Condition: "equals", Value: "api.example.com"}}},
		{Name: "old", Action: "redirect", Priority: 2, RedirectURL: "https://new.example.com", RedirectCode: 301,
			Rules: []vpc.LBPolicyRuleSpec{{Type: "path", Condition: "matches_regex", Value: "^/old"}}},
		{Name: "block", Action: "reject", Priority: 3,
			Rules: []vpc.LBPolicyRuleSpec{{Type: "header", Condition: "equals", Field: "X-Bad", Value: "1"}}},
	}
	if fmt.Sprint(policies["http"]) != fmt.Sprint(want) {
		t.Errorf("policies = %+v\nwant %+v", policies["http"], want)
	}
}

func TestDesired_HTTPSCarriesTheCertificateAndListenerWithoutRulesHasNoPolicies(t *testing.T) {
	s := spec()
	s.Listeners[0].Protocol = "https"
	s.Listeners[0].Port = 443
	s.Listeners[0].TLS = &v1alpha1.LBTLS{SecretsManagerCRN: "crn:cert"}
	_, ls, policies := Desired(s, nil)
	if ls[0].CertificateCRN != "crn:cert" {
		t.Errorf("listener = %+v", ls[0])
	}
	if len(policies["http"]) != 0 {
		t.Errorf("policies = %+v", policies)
	}
}

func TestDesired_PathIsMatchedAsAPrefixWithItsCharactersQuoted(t *testing.T) {
	s := spec()
	s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Path: "/a.b"}, Action: "reject"}}
	_, _, policies := Desired(s, nil)
	if got := policies["http"][0].Rules[0].Value; got != `^/a\.b` {
		t.Errorf("value = %q", got)
	}
}

func TestDesired_HTTPMonitorWithoutAPathChecksSlash(t *testing.T) {
	// The VPC stores "/" when no path is sent; the desired value must match it.
	s := spec()
	s.Pools[0].Monitor.Path = ""
	pools, _, _ := Desired(s, nil)
	if pools[0].Monitor.URLPath != "/" {
		t.Errorf("url path = %q", pools[0].Monitor.URLPath)
	}
}
