package loadbalancer

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func TestValidate_AcceptsAValidSpec(t *testing.T) {
	if err := Validate(spec()); err != nil {
		t.Fatal(err)
	}
}

func TestValidate_Refusals(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*v1alpha1.VPCLoadBalancerSpec)
		field string // the error must start with "<field>: "
	}{
		{"unknown listener pool", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Listeners[0].Pool = "nope" }, "listeners[0].pool"},
		{"unknown rule pool", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Path: "/a"}, Action: "forward", Pool: "nope"}}
		}, "listeners[0].rules[0].pool"},
		{"duplicate listener port", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners = append(s.Listeners, v1alpha1.LBListener{Name: "b", Protocol: "http", Port: 80, Pool: "web"})
		}, "listeners[1].port"},
		{"duplicate listener name", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners = append(s.Listeners, v1alpha1.LBListener{Name: "http", Protocol: "http", Port: 81, Pool: "web"})
		}, "listeners[1].name"},
		{"duplicate pool name", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools = append(s.Pools, s.Pools[0]) }, "pools[1].name"},
		{"https without a certificate", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Listeners[0].Protocol = "https" }, "listeners[0].tls"},
		{"tls secretRef", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Protocol = "https"
			s.Listeners[0].TLS = &v1alpha1.LBTLS{SecretsManagerCRN: "crn:x", SecretRef: "s"}
		}, "listeners[0].tls.secretRef"},
		{"sourceNAT", func(s *v1alpha1.VPCLoadBalancerSpec) { s.SourceNAT = "automap" }, "sourceNAT"},
		{"backupPool", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].BackupPool = "web" }, "pools[0].backupPool"},
		{"udp monitor", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.Type = "udp" }, "pools[0].monitor.type"},
		{"expected codes", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.ExpectedCodes = "200-299" }, "pools[0].monitor.expectedCodes"},
		{"11 listeners", func(s *v1alpha1.VPCLoadBalancerSpec) {
			for i := 1; i <= 10; i++ {
				s.Listeners = append(s.Listeners, v1alpha1.LBListener{Name: "l" + string(rune('a'+i)), Protocol: "tcp", Port: int32(1000 + i), Pool: "web"})
			}
		}, "listeners"},
		{"11 pools", func(s *v1alpha1.VPCLoadBalancerSpec) {
			for i := 1; i <= 10; i++ {
				p := s.Pools[0]
				p.Name = "p" + string(rune('a'+i))
				s.Pools = append(s.Pools, p)
			}
		}, "pools"},
		{"11 rules", func(s *v1alpha1.VPCLoadBalancerSpec) {
			for i := 0; i <= 10; i++ {
				s.Listeners[0].Rules = append(s.Listeners[0].Rules, v1alpha1.LBRule{Name: "r" + string(rune('a'+i)), Match: v1alpha1.LBMatch{Path: "/x"}, Action: "reject"})
			}
		}, "listeners[0].rules"},
		{"rules on tcp", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Protocol = "tcp"
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Path: "/a"}, Action: "reject"}}
		}, "listeners[0].rules"},
		{"static member not IPv4", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.0.0.300"}}
		}, "pools[0].members.static[0].address"},
		{"bad selector", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Pools[0].Members.Selector = metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: "Bogus"}}}
		}, "pools[0].members.selector"},
		{"redirect without url", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Host: "a"}, Action: "redirect"}}
		}, "listeners[0].rules[0].redirectURL"},
		{"placement gateway", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Engine = "vpc-alb"; s.Placement.Gateway = "gw" }, "placement.gateway"},
		{"placement vip", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Placement.VIP = "10.0.0.9" }, "placement.vip"},
		{"header value without header", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{HeaderValue: "1"}, Action: "reject"}}
		}, "listeners[0].rules[0].match"},
		{"rule with no match", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Action: "reject"}}
		}, "listeners[0].rules[0].match"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := spec()
			c.edit(&s)
			err := Validate(s)
			if err == nil || !strings.HasPrefix(err.Error(), c.field+": ") {
				t.Errorf("err = %v; want it to start with %q", err, c.field+": ")
			}
		})
	}
}

// gwSpec is a valid segment load balancer in gateway gw1 on network l2a.
func gwSpec() v1alpha1.VPCLoadBalancerSpec {
	s := spec()
	s.Exposure = "segment"
	s.Placement = v1alpha1.LBPlacement{Gateway: "gw1", Network: "l2a"}
	s.Pools[0].Members.Network = "l2a"
	return s
}

func TestValidate_GatewayAcceptsAValidSpec(t *testing.T) {
	ok := []func(*v1alpha1.VPCLoadBalancerSpec){
		func(s *v1alpha1.VPCLoadBalancerSpec) {},
		func(s *v1alpha1.VPCLoadBalancerSpec) { s.Placement.VIP = "10.1.0.10" },
		func(s *v1alpha1.VPCLoadBalancerSpec) { s.Exposure = "public"; s.Placement.Network = "" },
		func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Protocol = "https"
			s.Listeners[0].TLS = &v1alpha1.LBTLS{SecretRef: "web-tls"}
		},
		func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners = append(s.Listeners, v1alpha1.LBListener{Name: "dns", Protocol: "udp", Port: 53, Pool: "dns"})
			p := s.Pools[0]
			p.Name, p.Protocol, p.Monitor = "dns", "udp", v1alpha1.LBMonitor{Type: "udp"}
			s.Pools = append(s.Pools, p)
		},
		func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{
				{Name: "a", Match: v1alpha1.LBMatch{Host: "api.example.com", Path: "/v1/items"}, Action: "reject"},
				{Name: "b", Match: v1alpha1.LBMatch{Header: "X-Tenant", HeaderValue: "blue-1"}, Action: "redirect", RedirectURL: "https://example.com/new"},
			}
		},
		func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.ExpectedCodes = "200-299" },
		func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.ExpectedCodes = "200,301" },
		func(s *v1alpha1.VPCLoadBalancerSpec) { s.SourceNAT = "transparent"; s.Pools[0].BackupPool = "web" },
	}
	for i, edit := range ok {
		s := gwSpec()
		edit(&s)
		if err := Validate(s); err != nil {
			t.Errorf("case %d: %v", i, err)
		}
	}
}

func TestValidate_GatewayRefusals(t *testing.T) {
	udpPool := func(s *v1alpha1.VPCLoadBalancerSpec) {
		s.Listeners[0].Protocol = "udp"
		s.Pools[0].Protocol = "udp"
		s.Pools[0].Monitor = v1alpha1.LBMonitor{Type: "udp"}
	}
	rule := func(m v1alpha1.LBMatch) func(*v1alpha1.VPCLoadBalancerSpec) {
		return func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: m, Action: "reject"}}
		}
	}
	cases := []struct {
		name  string
		edit  func(*v1alpha1.VPCLoadBalancerSpec)
		field string
	}{
		{"no gateway", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Placement.Gateway = "" }, "placement.gateway"},
		{"no network", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Placement.Network = "" }, "placement.network"},
		{"subnetID", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Placement.SubnetID = "s" }, "placement.subnetID"},
		{"public with network", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Exposure = "public" }, "placement"},
		{"public with vip", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Exposure, s.Placement.Network, s.Placement.VIP = "public", "", "10.1.0.10"
		}, "placement"},
		{"vip not IPv4", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Placement.VIP = "10.1.0" }, "placement.vip"},
		{"https without secretRef", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Listeners[0].Protocol = "https" }, "listeners[0].tls.secretRef"},
		{"https with secrets manager", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Protocol = "https"
			s.Listeners[0].TLS = &v1alpha1.LBTLS{SecretRef: "t", SecretsManagerCRN: "crn:x"}
		}, "listeners[0].tls.secretsManagerCRN"},
		{"udp listener on http pool", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Listeners[0].Protocol = "udp" }, "listeners[0].pool"},
		{"http listener on tcp pool", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Protocol = "tcp"; s.Pools[0].Monitor.Type = "tcp" }, "listeners[0].pool"},
		{"forward rule to a tcp pool", func(s *v1alpha1.VPCLoadBalancerSpec) {
			p := s.Pools[0]
			p.Name, p.Protocol, p.Monitor = "db", "tcp", v1alpha1.LBMonitor{Type: "tcp"}
			s.Pools = append(s.Pools, p)
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Path: "/a"}, Action: "forward", Pool: "db"}}
		}, "listeners[0].rules[0].pool"},
		{"tcp listener on udp pool", func(s *v1alpha1.VPCLoadBalancerSpec) { udpPool(s); s.Listeners[0].Protocol = "tcp" }, "listeners[0].pool"},
		{"udp least connections", func(s *v1alpha1.VPCLoadBalancerSpec) { udpPool(s); s.Pools[0].Algorithm = "least_connections" }, "pools[0].algorithm"},
		{"udp cookie", func(s *v1alpha1.VPCLoadBalancerSpec) { udpPool(s); s.Pools[0].Persistence = "cookie" }, "pools[0].persistence"},
		{"udp proxy protocol", func(s *v1alpha1.VPCLoadBalancerSpec) { udpPool(s); s.Pools[0].ProxyProtocol = "v1" }, "pools[0].proxyProtocol"},
		{"udp monitor on http pool", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.Type = "udp" }, "pools[0].monitor.type"},
		{"http monitor on udp pool", func(s *v1alpha1.VPCLoadBalancerSpec) { udpPool(s); s.Pools[0].Monitor.Type = "http" }, "pools[0].monitor.type"},
		{"host with space", rule(v1alpha1.LBMatch{Host: "a b"}), "listeners[0].rules[0].match.host"},
		{"host with a star inside", rule(v1alpha1.LBMatch{Host: "a*.example.com"}), "listeners[0].rules[0].match.host"},
		{"path with quote", rule(v1alpha1.LBMatch{Path: "/x\"y"}), "listeners[0].rules[0].match.path"},
		{"path with hash", rule(v1alpha1.LBMatch{Path: "/x#y"}), "listeners[0].rules[0].match.path"},
		{"header with space", rule(v1alpha1.LBMatch{Header: "X Y"}), "listeners[0].rules[0].match.header"},
		{"header value with quote", rule(v1alpha1.LBMatch{Header: "X", HeaderValue: "a\"b"}), "listeners[0].rules[0].match.headerValue"},
		{"redirect with newline", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Path: "/a"}, Action: "redirect", RedirectURL: "http://a/\n"}}
		}, "listeners[0].rules[0].redirectURL"},
		{"listener name with space", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Listeners[0].Name = "a b" }, "listeners[0].name"},
		{"pool name with colon", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Name = "x:y"; s.Listeners[0].Pool = "x:y" }, "pools[0].name"},
		{"monitor path with space", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.Path = "/a b" }, "pools[0].monitor.path"},
		{"secretRef not a name", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Protocol = "https"
			s.Listeners[0].TLS = &v1alpha1.LBTLS{SecretRef: "Bad_Name"}
		}, "listeners[0].tls.secretRef"},
		{"redirect with a percent sign", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Path: "/a"}, Action: "redirect", RedirectURL: "https://a.example/x%20y"}}
		}, "listeners[0].rules[0].redirectURL"},
		{"expected codes reversed", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.ExpectedCodes = "500-200" }, "pools[0].monitor.expectedCodes"},
		{"static member mapped IPv6", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "::ffff:10.1.0.20"}}
		}, "pools[0].members.static[0].address"},
		{"expected codes 2xx", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Pools[0].Monitor.ExpectedCodes = "2xx" }, "pools[0].monitor.expectedCodes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := gwSpec()
			c.edit(&s)
			err := Validate(s)
			if err == nil || !strings.HasPrefix(err.Error(), c.field+": ") {
				t.Errorf("err = %v; want it to start with %q", err, c.field+": ")
			}
		})
	}
}
