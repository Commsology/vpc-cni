package gwlb

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs; run with -update and review the diff.\ngot:\n%s", name, got)
	}
}

func admitted(l v1alpha1.VPCLoadBalancer, b Bind, vip bool) Admitted {
	return Admitted{LB: l, Bind: b, Reachable: "segment", VIP: vip}
}

func httpLB() v1alpha1.VPCLoadBalancer {
	l := lb("web", 0)
	web := pool("l2a")
	web.Protocol = "http"
	web.Persistence = "cookie"
	web.Monitor = v1alpha1.LBMonitor{Type: "http", Path: "/health", ExpectedCodes: "200-299"}
	api := pool("l2a")
	api.Name, api.Protocol, api.Algorithm = "api", "http", "least_connections"
	api.Monitor = v1alpha1.LBMonitor{Type: "http", IntervalSeconds: 10, MaxRetries: 3}
	l.Spec.Pools = []v1alpha1.LBPool{web, api}
	l.Spec.Listeners = []v1alpha1.LBListener{{Name: "http", Protocol: "http", Port: 80, Pool: "web", MaxConnections: 500, IdleTimeoutSeconds: 30,
		Rules: []v1alpha1.LBRule{
			{Name: "admin", Match: v1alpha1.LBMatch{Path: "/admin"}, Action: "reject"},
			{Name: "api", Match: v1alpha1.LBMatch{Host: "api.example.com", Header: "X-Tenant", HeaderValue: "blue"}, Action: "forward", Pool: "api"},
			{Name: "old", Match: v1alpha1.LBMatch{Path: "/old"}, Action: "redirect", RedirectURL: "https://example.com/new", RedirectCode: 301},
		}}}
	return l
}

func members2(pool string) []Member {
	return []Member{{Name: pool + "1", Address: "10.1.0.20", Port: 8080, Weight: 50}, {Name: pool + "2", Address: "10.1.0.21", Port: 8080, Weight: 50}}
}

func TestRender_HTTP(t *testing.T) {
	r := Render([]Admitted{admitted(httpLB(), Bind{Iface: "net2", Address: "10.1.0.1"}, false)},
		map[string]map[string][]Member{"web": {"web": members2("web"), "api": members2("api")}})
	golden(t, "http.golden", r.HAProxy)
	if len(r.Certs) != 0 {
		t.Errorf("certs %v", r.Certs)
	}
}

func TestRender_HTTPS(t *testing.T) {
	l := lb("web", 0)
	l.Spec.Listeners = []v1alpha1.LBListener{{Name: "https", Protocol: "https", Port: 443, Pool: "web", TLS: &v1alpha1.LBTLS{SecretRef: "web-tls"}}}
	l.Spec.Pools[0].Protocol = "https"
	l.Spec.Pools[0].Monitor = v1alpha1.LBMonitor{Type: "https"}
	r := Render([]Admitted{admitted(l, Bind{Iface: "net2", Address: "10.1.0.10"}, true)}, map[string]map[string][]Member{"web": {"web": members2("web")}})
	golden(t, "https.golden", r.HAProxy)
	if len(r.Certs) != 1 || r.Certs[0] != (Cert{Secret: "web-tls", File: "web_https.pem"}) {
		t.Errorf("certs %v", r.Certs)
	}
}

func TestRender_TCPTransparent(t *testing.T) {
	l := lb("db", 0)
	l.Spec.SourceNAT = "transparent"
	l.Spec.Pools[0].ProxyProtocol = "v2"
	l.Spec.Pools[0].Algorithm = "weighted_round_robin"
	l.Spec.Pools[0].Persistence = "source_ip"
	ms := append(members2("db"), Member{Name: "spare1", Address: "10.1.0.30", Port: 8080, Weight: 50, Backup: true})
	r := Render([]Admitted{admitted(l, Bind{Iface: "net2", Address: "10.1.0.1"}, false)}, map[string]map[string][]Member{"db": {"web": ms}})
	golden(t, "tcp-transparent.golden", r.HAProxy)
}

func TestRender_Public(t *testing.T) {
	l := lb("pub", 0)
	l.Spec.Exposure = "public"
	l.Spec.Listeners[0].Port = 443
	r := Render([]Admitted{{LB: l, Bind: Bind{Iface: "net1", Address: "149.81.1.2", Public: true}, Reachable: "internet"}}, map[string]map[string][]Member{"pub": {"web": members2("web")}})
	golden(t, "public.golden", r.HAProxy)
}

func TestRender_UDP(t *testing.T) {
	l := lb("dns", 0)
	l.Spec.Listeners = []v1alpha1.LBListener{{Name: "dns", Protocol: "udp", Port: 53, Pool: "dns"}}
	p := pool("l2a")
	p.Name, p.Protocol, p.Members.Port = "dns", "udp", 53
	p.Monitor = v1alpha1.LBMonitor{Type: "udp"}
	l.Spec.Pools = []v1alpha1.LBPool{p}
	pub := lb("game", 0)
	pub.Spec.Exposure = "public"
	pub.Spec.SourceNAT = "transparent"
	pub.Spec.Listeners = []v1alpha1.LBListener{{Name: "game", Protocol: "udp", Port: 27015, Pool: "game"}}
	g := pool("l2a")
	g.Name, g.Protocol, g.Algorithm, g.Persistence = "game", "udp", "weighted_round_robin", "source_ip"
	g.Monitor = v1alpha1.LBMonitor{Type: "tcp", Port: 27016, IntervalSeconds: 3, TimeoutSeconds: 1, MaxRetries: 4}
	pub.Spec.Pools = []v1alpha1.LBPool{g}
	r := Render([]Admitted{
		admitted(l, Bind{Iface: "net2", Address: "10.1.0.10"}, true),
		{LB: pub, Bind: Bind{Iface: "net1", Address: "149.81.1.2", Public: true}, Reachable: "internet"},
	}, map[string]map[string][]Member{"dns": {"dns": members2("dns")}, "game": {"game": members2("game")}})
	golden(t, "udp.golden.json", string(r.LBJSON))
	if r.HAProxy != "" {
		t.Errorf("no tcp or http listener: want no haproxy.cfg, got\n%s", r.HAProxy)
	}
}

func TestRender_Empty(t *testing.T) {
	r := Render(nil, nil)
	if r.HAProxy != "" || strings.TrimSpace(string(r.LBJSON)) != `{"vips":[],"udp":[]}` {
		t.Errorf("got %q %s", r.HAProxy, r.LBJSON)
	}
}

func TestExpectRegex(t *testing.T) {
	cases := map[string]string{
		"":            "^(2[0-9][0-9]|3[0-9][0-9])$",
		"200-299":     "^(2[0-9][0-9])$",
		"200,301":     "^(200|301)$",
		"200-219,404": "^(20[0-9]|21[0-9]|404)$",
	}
	for in, want := range cases {
		if got := expectRegex(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

var _ = metav1.Now

// HAProxy runs every http-request rule before any use_backend, whatever their
// order. The first rule that matches must decide, as on a VPC load balancer:
// each rule records its index when it is the first to match, and its action
// runs only on that index.
func TestRender_RulesFirstMatchWins(t *testing.T) {
	l := httpLB()
	l.Spec.Listeners[0].Rules = []v1alpha1.LBRule{
		{Name: "a", Match: v1alpha1.LBMatch{Path: "/a"}, Action: "forward", Pool: "api"},
		{Name: "b", Match: v1alpha1.LBMatch{Path: "/a"}, Action: "reject"},
	}
	cfg := Render([]Admitted{admitted(l, Bind{Iface: "net2", Address: "10.1.0.1"}, false)},
		map[string]map[string][]Member{"web": {"web": members2("web"), "api": members2("api")}}).HAProxy
	for _, want := range []string{
		"http-request set-var(txn.lb_rule) int(0) if !{ var(txn.lb_rule) -m found } r0_0\n",
		"http-request set-var(txn.lb_rule) int(1) if !{ var(txn.lb_rule) -m found } r1_0\n",
		"use_backend be:web:api if { var(txn.lb_rule) -m int 0 }\n",
		"http-request deny deny_status 403 if { var(txn.lb_rule) -m int 1 }\n",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("missing %q in:\n%s", want, cfg)
		}
	}
}

// A client on another port sends "Host: name:port", and a wildcard host is a
// suffix: both must still match.
func TestRender_HostMatchIgnoresPortAndTakesWildcards(t *testing.T) {
	l := httpLB()
	l.Spec.Listeners[0].Rules = []v1alpha1.LBRule{
		{Name: "a", Match: v1alpha1.LBMatch{Host: "api.example.com"}, Action: "reject"},
		{Name: "b", Match: v1alpha1.LBMatch{Host: "*.example.com"}, Action: "reject"},
	}
	cfg := Render([]Admitted{admitted(l, Bind{Iface: "net2", Address: "10.1.0.1"}, false)},
		map[string]map[string][]Member{"web": {"web": members2("web"), "api": members2("api")}}).HAProxy
	for _, want := range []string{
		"acl r0_0 req.hdr(host),field(1,:) -i api.example.com\n",
		"acl r1_0 req.hdr(host),field(1,:) -m end -i .example.com\n",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("missing %q in:\n%s", want, cfg)
		}
	}
}
