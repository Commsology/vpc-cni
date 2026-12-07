package networkgateway

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
)

// The trace's gateway evaluator must give the same answers as the nftables
// rules the router really runs. These tests read the generated script with a
// small interpreter and compare.

type nftPacket struct {
	iif, oif, proto, saddr, daddr string
	dport                         int32
}

// nftWords splits a rule line, dropping the shell quotes the generator adds.
func nftWords(line string) []string {
	var out []string
	for _, w := range strings.Fields(line) {
		out = append(out, strings.Trim(w, `'"`))
	}
	return out
}

func addrIn(set, addr string) bool {
	a := netip.MustParseAddr(addr)
	if !strings.Contains(set, "/") {
		return netip.MustParseAddr(set) == a
	}
	return netip.MustParsePrefix(set).Contains(a)
}

// nftMatch reads the match part of one rule and reports whether the packet
// matches, and the words left after the matches (the action).
func nftMatch(words []string, p nftPacket) (bool, []string) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "iifname":
			if words[i+1] != p.iif {
				return false, nil
			}
			i++
		case w == "oifname":
			if words[i+1] != p.oif {
				return false, nil
			}
			i++
		case w == "ip" && words[i+1] == "saddr":
			if !addrIn(words[i+2], p.saddr) {
				return false, nil
			}
			i += 2
		case w == "ip" && words[i+1] == "daddr":
			if !addrIn(words[i+2], p.daddr) {
				return false, nil
			}
			i += 2
		case w == "meta" && words[i+1] == "l4proto":
			if words[i+2] != p.proto {
				return false, nil
			}
			i += 2
		case w == "th" && words[i+1] == "dport", (w == "tcp" || w == "udp") && words[i+1] == "dport":
			if (w == "tcp" || w == "udp") && w != p.proto {
				return false, nil
			}
			if words[i+2] != fmt.Sprint(p.dport) {
				return false, nil
			}
			i += 2
		case w == "counter":
		default:
			return true, words[i:]
		}
	}
	return true, nil
}

// nftForward runs the forward chain for a new connection: "accept" or "drop".
func nftForward(script string, p nftPacket) (verdict string) {
	for _, line := range strings.Split(script, "\n") {
		const pfx = "nft add rule ip filter forward "
		if !strings.HasPrefix(line, pfx) || strings.Contains(line, "ct state") || strings.Contains(line, "ct mark") {
			continue
		}
		if ok, action := nftMatch(nftWords(strings.TrimPrefix(line, pfx)), p); ok && len(action) > 0 {
			return action[0]
		}
	}
	return "drop"
}

// The router applies rules lowest priority first; a tie keeps list order.
func TestFirewallScript_PriorityOrder(t *testing.T) {
	fw := &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		{Name: "block", Action: "deny", Direction: "ingress", Protocol: "tcp", Port: i32(8080), Priority: 200},
		{Name: "open", Action: "allow", Direction: "ingress", Protocol: "any", Priority: 1},
	}}
	p := nftPacket{iif: "net1", oif: "net2", proto: "tcp", saddr: "1.2.3.4", daddr: "10.254.51.10", dport: 8080}
	if got := nftForward(buildVNGFirewallScript(fw, "net1"), p); got != "accept" {
		t.Errorf("priority 1 allow before priority 200 deny: got %s", got)
	}
	fw.Rules[0].Priority, fw.Rules[1].Priority = 100, 100
	if got := nftForward(buildVNGFirewallScript(fw, "net1"), p); got != "drop" {
		t.Errorf("tie keeps list order: got %s", got)
	}
}

func TestTraceflowMatchesNFTablesFirewall(t *testing.T) {
	r := func(name, action, dir, proto string, port int32, src, dst string) v1alpha1.FirewallRule {
		fr := v1alpha1.FirewallRule{Name: name, Action: action, Direction: dir, Protocol: proto, Source: src, Destination: dst}
		if port > 0 {
			fr.Port = &port
		}
		return fr
	}
	firewalls := []*v1alpha1.GatewayFirewall{
		{Enabled: true, Rules: []v1alpha1.FirewallRule{r("ssh", "allow", "ingress", "tcp", 22, "", ""), r("web", "allow", "ingress", "tcp", 8080, "", "10.254.51.10")}},
		{Enabled: true, Rules: []v1alpha1.FirewallRule{r("block", "deny", "ingress", "tcp", 8080, "1.2.3.0/24", ""), r("rest", "allow", "ingress", "any", 0, "", "")}},
		{Enabled: true, Rules: []v1alpha1.FirewallRule{r("dns", "allow", "egress", "udp", 53, "", ""), r("ping", "allow", "ingress", "icmp", 0, "", "")}},
		// Priority against list order: "open" (priority 1) applies before "block".
		{Enabled: true, Rules: []v1alpha1.FirewallRule{
			{Name: "block", Action: "deny", Direction: "ingress", Protocol: "tcp", Port: i32(8080), Priority: 200},
			{Name: "open", Action: "allow", Direction: "ingress", Protocol: "any", Priority: 1},
		}},
	}
	packets := []traceflow.Packet{
		{Proto: "tcp", SrcIP: "1.2.3.4", DstIP: "10.254.51.10", DstPort: 8080},
		{Proto: "tcp", SrcIP: "9.9.9.9", DstIP: "10.254.51.10", DstPort: 8080},
		{Proto: "tcp", SrcIP: "1.2.3.4", DstIP: "10.254.51.11", DstPort: 22},
		{Proto: "udp", SrcIP: "10.254.51.10", DstIP: "8.8.8.8", DstPort: 53},
		{Proto: "tcp", SrcIP: "10.254.51.10", DstIP: "8.8.8.8", DstPort: 443},
		{Proto: "icmp", SrcIP: "1.2.3.4", DstIP: "10.254.51.10"},
	}
	ifaces := map[string][2]string{"ingress": {"net1", "net2"}, "egress": {"net2", "net1"}, "internal": {"net2", "net3"}}
	for fi, fw := range firewalls {
		for _, uplink := range []string{"net1", ""} {
			script := buildVNGFirewallScript(fw, uplink)
			for dir, io := range ifaces {
				for _, p := range packets {
					want := nftForward(script, nftPacket{iif: io[0], oif: io[1], proto: p.Proto, saddr: p.SrcIP, daddr: p.DstIP, dport: p.DstPort})
					got := traceflow.EvalGatewayFirewall(fw, uplink != "", dir, p)
					if (got.Decision == traceflow.Allow) != (want == "accept") {
						t.Errorf("firewall %d uplink %q %s %+v: trace %s (%s), nftables %s", fi, uplink, dir, p, got.Decision, got.Rule, want)
					}
				}
			}
		}
	}
}

// nftNAT runs a NAT chain: the first matching rule's action words.
func nftNAT(script, chain string, p nftPacket) []string {
	pfx := "nft add rule ip nat " + chain + " "
	for _, line := range strings.Split(script, "\n") {
		if !strings.HasPrefix(line, pfx) {
			continue
		}
		if ok, action := nftMatch(nftWords(strings.TrimPrefix(line, pfx)), p); ok && len(action) > 0 {
			return action
		}
	}
	return nil
}

func TestTraceflowMatchesNFTablesNAT(t *testing.T) {
	gw := &v1alpha1.VPCNetworkGateway{}
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "up"}
	gw.Status.FloatingIP = "150.1.1.1"
	gw.Status.PublicAddressRangeCIDR = "150.2.2.0/29"
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		NoNAT:    []v1alpha1.NoNATRule{{Source: "10.254.51.0/24", Destination: "10.250.0.0/16"}},
		OneToOne: []v1alpha1.OneToOneRule{{InternalAddress: "10.254.51.20", ExternalAddress: "150.2.2.3"}},
		SNAT:     []v1alpha1.SNATRule{{Source: "10.254.51.0/24"}},
		DNAT: []v1alpha1.DNATRule{
			{Protocol: "tcp", ExternalPort: 80, InternalAddress: "10.254.51.10", InternalPort: 8080},
			{Protocol: "udp", ExternalPort: 5000, ExternalAddress: "150.2.2.4", InternalAddress: "10.254.51.11", InternalPort: 5000},
		},
	}
	script := buildVNGNATScript(gw.Spec.NAT, egressSNATAddress(gw), "")

	for _, c := range []struct{ src, dst string }{
		{"10.254.51.20", "1.2.3.4"}, {"10.254.51.10", "1.2.3.4"}, {"10.254.51.20", "10.250.0.9"}, {"10.9.9.9", "1.2.3.4"},
	} {
		want := c.src
		if a := nftNAT(script, "postrouting", nftPacket{proto: "tcp", saddr: c.src, daddr: c.dst}); len(a) >= 3 && a[0] == "snat" {
			want = a[2]
		}
		if got, _ := traceflow.GatewayEgressAddress(gw, c.src, c.dst); got != want {
			t.Errorf("egress %s to %s: trace %s, nftables %s", c.src, c.dst, got, want)
		}
	}

	for _, p := range []traceflow.Packet{
		{Proto: "tcp", DstIP: "150.1.1.1", DstPort: 80},
		{Proto: "tcp", DstIP: "150.2.2.4", DstPort: 80},
		{Proto: "udp", DstIP: "150.2.2.4", DstPort: 5000},
		{Proto: "udp", DstIP: "150.2.2.3", DstPort: 5000},
		{Proto: "tcp", DstIP: "150.1.1.1", DstPort: 81},
	} {
		want := ""
		if a := nftNAT(script, "prerouting", nftPacket{proto: p.Proto, saddr: "1.2.3.4", daddr: p.DstIP, dport: p.DstPort}); len(a) >= 3 && a[0] == "dnat" {
			want = a[2]
		}
		target, port, _, ok := traceflow.GatewayInbound(gw, p)
		got := ""
		if ok {
			got = target
			if !strings.Contains(want, ":") {
				port = 0
			}
			if port != 0 {
				got = fmt.Sprintf("%s:%d", target, port)
			}
		}
		if got != want {
			t.Errorf("inbound %+v: trace %q, nftables %q", p, got, want)
		}
	}
}

// With a route VNI the router translates only what leaves through the uplink
// (net1); private destinations leave through the route VNI and keep the source.
// The trace must give the address the generated rules give.
func TestTraceflowMatchesNFTablesNATWithRouteVNI(t *testing.T) {
	gw := routePodGateway()
	gw.Spec.NAT.OneToOne = []v1alpha1.OneToOneRule{{InternalAddress: "10.99.0.20", ExternalAddress: "150.2.2.3"}}
	gw.Status.PublicAddressRangeCIDR = "150.2.2.0/29"
	script := buildVNGNATScript(gw.Spec.NAT, egressSNATAddress(gw), snatInterface(gw))
	for _, c := range []struct{ src, dst string }{
		{"10.99.0.20", "1.2.3.4"}, {"10.99.0.10", "1.2.3.4"}, {"10.99.0.20", "10.7.7.7"}, {"10.99.0.10", "172.20.1.1"},
		{"10.99.0.10", "192.168.4.4"}, {"10.98.0.10", "8.8.8.8"}, {"10.98.0.10", "10.250.0.9"}, {"10.99.0.10", "10.250.0.9"},
	} {
		oif := "net1"
		if a := netip.MustParseAddr(c.dst); netip.MustParsePrefix("10.0.0.0/8").Contains(a) || netip.MustParsePrefix("172.16.0.0/12").Contains(a) || netip.MustParsePrefix("192.168.0.0/16").Contains(a) {
			oif = routeIface(gw)
		}
		want := c.src
		if a := nftNAT(script, "postrouting", nftPacket{proto: "tcp", oif: oif, saddr: c.src, daddr: c.dst}); len(a) >= 3 && a[0] == "snat" {
			want = a[2]
		}
		if got, _ := traceflow.GatewayEgressAddress(gw, c.src, c.dst); got != want {
			t.Errorf("egress %s to %s: trace %s, nftables %s", c.src, c.dst, got, want)
		}
	}
}
