package traceflow

import (
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func p32(v int32) *int32 { return &v }

func fwRule(name, action, dir, proto string, port int32, src, dst string) v1alpha1.FirewallRule {
	r := v1alpha1.FirewallRule{Name: name, Action: action, Direction: dir, Protocol: proto, Source: src, Destination: dst}
	if port > 0 {
		r.Port = p32(port)
	}
	return r
}

var toVM = Packet{Proto: "tcp", SrcIP: "1.2.3.4", DstIP: "10.254.51.10", DstPort: 8080}

func TestGatewayFirewall_PriorityDecides(t *testing.T) {
	fw := &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		fwRule("block", "deny", "ingress", "tcp", 8080, "", ""),
		fwRule("open", "allow", "ingress", "any", 0, "", ""),
	}}
	// The lowest priority applies first, whatever the list order.
	fw.Rules[0].Priority, fw.Rules[1].Priority = 200, 1
	h := EvalGatewayFirewall(fw, true, "ingress", toVM)
	if h.Decision != Allow || h.Rule != "open" || h.Kind != "gatewayFirewall" || h.Layer != "gateway" {
		t.Fatalf("hop %+v", h)
	}
	// A tie keeps the list order.
	fw.Rules[0].Priority, fw.Rules[1].Priority = 100, 100
	if h := EvalGatewayFirewall(fw, true, "ingress", toVM); h.Decision != Deny || h.Rule != "block" {
		t.Fatalf("tie: hop %+v", h)
	}
}

func TestGatewayFirewall_NoMatchDrops(t *testing.T) {
	fw := &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("ssh", "allow", "ingress", "tcp", 22, "", "")}}
	if h := EvalGatewayFirewall(fw, true, "ingress", toVM); h.Decision != Deny || h.Rule != "" {
		t.Fatalf("hop %+v", h)
	}
}

func TestGatewayFirewall_OffAllows(t *testing.T) {
	for _, fw := range []*v1alpha1.GatewayFirewall{nil, {Enabled: false, Rules: []v1alpha1.FirewallRule{fwRule("x", "deny", "ingress", "any", 0, "", "")}}, {Enabled: true}} {
		if h := EvalGatewayFirewall(fw, true, "ingress", toVM); h.Decision != Allow {
			t.Fatalf("hop %+v", h)
		}
	}
}

func TestGatewayFirewall_EgressOpenWithoutEgressRules(t *testing.T) {
	fw := &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("ssh", "allow", "ingress", "tcp", 22, "", "")}}
	out := Packet{Proto: "tcp", SrcIP: "10.254.51.10", DstIP: "1.2.3.4", DstPort: 443}
	if h := EvalGatewayFirewall(fw, true, "egress", out); h.Decision != Allow {
		t.Fatalf("hop %+v", h)
	}
	fw.Rules = append(fw.Rules, fwRule("dns-only", "allow", "egress", "udp", 53, "", ""))
	if h := EvalGatewayFirewall(fw, true, "egress", out); h.Decision != Deny {
		t.Fatalf("with an egress rule: %+v", h)
	}
}

func TestGatewayFirewall_InternalDroppedWhenActive(t *testing.T) {
	fw := &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("all-in", "allow", "ingress", "any", 0, "", "")}}
	if h := EvalGatewayFirewall(fw, true, "internal", toVM); h.Decision != Deny {
		t.Fatalf("hop %+v", h)
	}
	if h := EvalGatewayFirewall(fw, false, "internal", toVM); h.Decision != Allow {
		t.Fatalf("no uplink: rules apply to every direction: %+v", h)
	}
}

func TestGatewayFirewall_ICMP(t *testing.T) {
	fw := &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("ping", "allow", "ingress", "icmp", 0, "", "")}}
	if h := EvalGatewayFirewall(fw, true, "ingress", Packet{Proto: "icmp", SrcIP: "1.2.3.4", DstIP: "10.254.51.10"}); h.Decision != Allow {
		t.Fatalf("hop %+v", h)
	}
}

func natGateway() *v1alpha1.VPCNetworkGateway {
	gw := &v1alpha1.VPCNetworkGateway{}
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "up"}
	gw.Status.FloatingIP = "150.1.1.1"
	gw.Status.PublicAddressRangeCIDR = "150.2.2.0/29"
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		NoNAT:    []v1alpha1.NoNATRule{{Source: "10.254.51.0/24", Destination: "10.250.0.0/16"}},
		OneToOne: []v1alpha1.OneToOneRule{{InternalAddress: "10.254.51.20", ExternalAddress: "150.2.2.3"}},
		SNAT:     []v1alpha1.SNATRule{{Source: "10.254.51.0/24"}},
		DNAT:     []v1alpha1.DNATRule{{Protocol: "tcp", ExternalPort: 80, InternalAddress: "10.254.51.10", InternalPort: 8080}},
	}
	return gw
}

func TestGatewayEgress_OneToOneBeforeSNAT(t *testing.T) {
	if addr, how := GatewayEgressAddress(natGateway(), "10.254.51.20", "1.2.3.4"); addr != "150.2.2.3" || how != "one-to-one 10.254.51.20" {
		t.Fatalf("got %q %q", addr, how)
	}
	if addr, how := GatewayEgressAddress(natGateway(), "10.254.51.10", "1.2.3.4"); addr != "150.1.1.1" || how != "SNAT 10.254.51.0/24" {
		t.Fatalf("got %q %q", addr, how)
	}
}

func TestGatewayEgress_NoNAT(t *testing.T) {
	if addr, how := GatewayEgressAddress(natGateway(), "10.254.51.20", "10.250.0.9"); addr != "10.254.51.20" || how != "no-NAT 10.254.51.0/24 to 10.250.0.0/16" {
		t.Fatalf("got %q %q", addr, how)
	}
}

func TestGatewayInbound_PortForward(t *testing.T) {
	p := Packet{Proto: "tcp", SrcIP: "1.2.3.4", DstIP: "150.1.1.1", DstPort: 80}
	target, port, how, ok := GatewayInbound(natGateway(), p)
	if !ok || target != "10.254.51.10" || port != 8080 || how != "port forward tcp 80 to 10.254.51.10:8080" {
		t.Fatalf("got %q %d %q %v", target, port, how, ok)
	}
	p.DstPort = 81
	if _, _, _, ok := GatewayInbound(natGateway(), p); ok {
		t.Fatal("port 81 has no forward")
	}
}

func TestGatewayInbound_OneToOne(t *testing.T) {
	p := Packet{Proto: "udp", SrcIP: "1.2.3.4", DstIP: "150.2.2.3", DstPort: 5000}
	if target, port, how, ok := GatewayInbound(natGateway(), p); !ok || target != "10.254.51.20" || port != 5000 || how != "one-to-one 150.2.2.3" {
		t.Fatalf("got %q %d %q %v", target, port, how, ok)
	}
}

// A gateway with a route VNI sends traffic to private addresses out of the
// route VNI, which does not translate: the VM keeps its own address.
func TestGatewayEgress_RouteVNIKeepsThePrivateSource(t *testing.T) {
	gw := natGateway()
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "10.254.51.0/24"}}
	gw.Status.RouteVNIID = "vni-route"
	for _, c := range []struct{ src, dst, want string }{
		{"10.254.51.20", "10.9.9.9", "10.254.51.20"},    // one-to-one: not for private destinations
		{"10.254.51.10", "172.20.0.4", "10.254.51.10"},  // SNAT: not for private destinations
		{"10.254.51.10", "192.168.1.1", "10.254.51.10"}, // SNAT: not for private destinations
		{"10.254.51.20", "1.2.3.4", "150.2.2.3"},        // public: unchanged
		{"10.254.51.10", "1.2.3.4", "150.1.1.1"},        // public: unchanged
	} {
		if addr, _ := GatewayEgressAddress(gw, c.src, c.dst); addr != c.want {
			t.Errorf("%s to %s: got %s, want %s", c.src, c.dst, addr, c.want)
		}
	}
	// Without a route VNI nothing changes.
	if addr, _ := GatewayEgressAddress(natGateway(), "10.254.51.10", "172.20.0.4"); addr != "150.1.1.1" {
		t.Errorf("no route VNI: got %s, want the SNAT address", addr)
	}
}
