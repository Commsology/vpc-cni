package traceflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func TestProbeCommand_FixedShapes(t *testing.T) {
	got, err := ProbeCommand(Packet{Proto: "icmp", DstIP: "10.1.2.3"})
	if err != nil || !reflect.DeepEqual(got, []string{"ping", "-n", "-c", "1", "-W", "3", "10.1.2.3"}) {
		t.Fatalf("icmp: %v %v", got, err)
	}
	got, err = ProbeCommand(Packet{Proto: "tcp", DstIP: "203.0.113.9", DstPort: 443})
	if err != nil || !reflect.DeepEqual(got, []string{"nc", "-z", "-w", "3", "203.0.113.9", "443"}) {
		t.Fatalf("tcp: %v %v", got, err)
	}
}

func TestProbeCommand_RefusesWhatItCannotSendSafely(t *testing.T) {
	for name, p := range map[string]Packet{
		"udp gives no answer":    {Proto: "udp", DstIP: "10.1.2.3", DstPort: 53},
		"not an address":         {Proto: "icmp", DstIP: "10.1.2.3; reboot"},
		"a host name":            {Proto: "icmp", DstIP: "example.com"},
		"a range":                {Proto: "icmp", DstIP: "10.1.2.0/24"},
		"ipv6":                   {Proto: "icmp", DstIP: "2001:db8::1"},
		"multicast":              {Proto: "icmp", DstIP: "224.0.0.1"},
		"limited broadcast":      {Proto: "icmp", DstIP: "255.255.255.255"},
		"unspecified":            {Proto: "icmp", DstIP: "0.0.0.0"},
		"loopback":               {Proto: "tcp", DstIP: "127.0.0.1", DstPort: 22},
		"port zero":              {Proto: "tcp", DstIP: "10.1.2.3", DstPort: 0},
		"port too big":           {Proto: "tcp", DstIP: "10.1.2.3", DstPort: 70000},
		"an address with a dash": {Proto: "tcp", DstIP: "-10.1.2.3", DstPort: 80},
	} {
		if cmd, err := ProbeCommand(p); err == nil {
			t.Errorf("%s: built %v", name, cmd)
		}
	}
}

func TestParseProbe(t *testing.T) {
	for _, c := range []struct {
		name, proto  string
		exit         int
		stdout, errs string
		want         Outcome
	}{
		{"echo reply", "icmp", 0, "1 packets transmitted, 1 received", "", Reached},
		{"no echo reply", "icmp", 1, "1 packets transmitted, 0 received", "", NoAnswer},
		{"unreachable from a router", "icmp", 1, "From 10.0.0.1 icmp_seq=1 Destination Host Unreachable", "", NoAnswer},
		{"ping failed to run", "icmp", 2, "", "ping: socket: Operation not permitted", Failed},
		{"tcp connect", "tcp", 0, "", "Ncat: Connected to 10.1.2.3:443.", Reached},
		{"tcp refused", "tcp", 1, "", "Ncat: Connection refused.", Refused},
		{"tcp timeout", "tcp", 1, "", "Ncat: Connection timed out.", NoAnswer},
		{"tcp no route", "tcp", 1, "", "Ncat: No route to host.", NoAnswer},
		{"tcp unknown", "tcp", 1, "", "Ncat: something odd", Failed},
	} {
		got, detail := ParseProbe(c.proto, c.exit, c.stdout, c.errs)
		if got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, detail, c.want)
		}
		if detail == "" {
			t.Errorf("%s: no detail", c.name)
		}
	}
}

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		v    Verdict
		o    Outcome
		want Agreement
	}{
		{Allowed, Reached, Agrees},
		{Allowed, Refused, Agrees},
		{Allowed, NoAnswer, Differs},
		{Blocked, NoAnswer, Agrees},
		{Blocked, Reached, Differs},
		{Blocked, Refused, Differs},
		{CannotTell, Reached, NotCompared},
		{CannotTell, NoAnswer, NotCompared},
		{Allowed, Failed, NotCompared},
		{Blocked, Failed, NotCompared},
	} {
		got, why := Compare(c.v, c.o)
		if got != c.want || why == "" {
			t.Errorf("%s/%s: %s %q, want %s", c.v, c.o, got, why, c.want)
		}
	}
}

func TestProbeScope_StartsAtTheFirstGatewayHop(t *testing.T) {
	ovnDeny := hop("ovn", "ovnPolicy", "egress", "out")
	ovnDeny.Decision = Deny
	gw := hop("gateway", "gatewayFirewall", "gw", "out")
	gw.Decision = Allow
	vpcHop := hop("vpc", "securityGroup", "sg", "out")
	vpcHop.Decision = Deny
	scope, ok := ProbeScope([]Hop{ovnDeny, gw, vpcHop, GuestHop()})
	if !ok || len(scope) != 3 || scope[0].Layer != "gateway" {
		t.Fatalf("scope %+v ok %v", scope, ok)
	}
	if Conclude(scope).Verdict != Blocked {
		t.Fatal("the VPC deny after the gateway is in scope")
	}
	scope, _ = ProbeScope([]Hop{ovnDeny, gw, GuestHop()})
	if Conclude(scope).Verdict != Allowed {
		t.Fatal("a deny before the gateway is outside what the router probe crosses")
	}
}

func TestProbeScope_NoGatewayNoProbe(t *testing.T) {
	a := hop("ovn", "ovnPolicy", "egress", "out")
	a.Decision = Allow
	if _, ok := ProbeScope([]Hop{a, GuestHop()}); ok {
		t.Fatal("a path with no gateway has no router to send from")
	}
}

func TestProbeNoteSaysWhatTheRouterProbeIs(t *testing.T) {
	for _, w := range []string{"router", "own address", "one packet"} {
		if !strings.Contains(strings.ToLower(ProbeNote), w) {
			t.Errorf("note lacks %q: %s", w, ProbeNote)
		}
	}
}

func TestProbeCommandFrom_NamesTheSourceAddress(t *testing.T) {
	got, err := ProbeCommandFrom(Packet{Proto: "icmp", DstIP: "1.1.1.1"}, "203.0.113.204")
	if err != nil || !reflect.DeepEqual(got, []string{"ping", "-n", "-c", "1", "-W", "3", "-I", "203.0.113.204", "1.1.1.1"}) {
		t.Fatalf("icmp: %v %v", got, err)
	}
	got, err = ProbeCommandFrom(Packet{Proto: "tcp", DstIP: "1.1.1.1", DstPort: 443}, "203.0.113.204")
	if err != nil || !reflect.DeepEqual(got, []string{"nc", "-z", "-w", "3", "-s", "203.0.113.204", "1.1.1.1", "443"}) {
		t.Fatalf("tcp: %v %v", got, err)
	}
	got, err = ProbeCommandFrom(Packet{Proto: "icmp", DstIP: "1.1.1.1"}, "")
	if err != nil || !reflect.DeepEqual(got, []string{"ping", "-n", "-c", "1", "-W", "3", "1.1.1.1"}) {
		t.Fatalf("no source: %v %v", got, err)
	}
}

func TestProbeCommandFrom_RefusesASourceThatIsNotOneAddress(t *testing.T) {
	for _, from := range []string{"-I", "10.1.2.3; reboot", "example.com", "10.0.0.0/24", "2001:db8::1", "127.0.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255", "010.1.2.3"} {
		if cmd, err := ProbeCommandFrom(Packet{Proto: "icmp", DstIP: "1.1.1.1"}, from); err == nil {
			t.Errorf("source %q: built %v", from, cmd)
		}
	}
}

func TestProbeFrom_IsTheAddressTheGatewayGivesTheVMsPacket(t *testing.T) {
	gw := func(nat *v1alpha1.GatewayNAT) *v1alpha1.VPCNetworkGateway {
		g := &v1alpha1.VPCNetworkGateway{}
		g.Spec.Uplink = &v1alpha1.UplinkSpec{}
		g.Spec.NAT = nat
		g.Status.FloatingIP = "203.0.113.204"
		return g
	}
	snat := &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.254.52.0/24"}}}
	for _, c := range []struct {
		name string
		gw   *v1alpha1.VPCNetworkGateway
		src  string
		dst  string
		want string
	}{
		{"snat to the floating IP", gw(snat), "10.254.52.10", "1.1.1.1", "203.0.113.204"},
		{"a source no rule covers", gw(snat), "10.254.99.10", "1.1.1.1", ""},
		{"no NAT block", gw(nil), "10.254.52.10", "1.1.1.1", ""},
		{"a no-NAT rule leaves the address alone", gw(&v1alpha1.GatewayNAT{SNAT: snat.SNAT, NoNAT: []v1alpha1.NoNATRule{{Source: "10.254.52.0/24", Destination: "10.0.0.0/8"}}}), "10.254.52.10", "10.1.2.3", ""},
		{"one-to-one external address, held by the router", gw(&v1alpha1.GatewayNAT{OneToOne: []v1alpha1.OneToOneRule{{InternalAddress: "10.254.52.10", ExternalAddress: "158.176.10.205"}}}), "10.254.52.10", "1.1.1.1", "158.176.10.205"},
	} {
		if got := ProbeFrom(c.gw, c.src, c.dst); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// A translated address the router does not hold is never named: the packet could not be sent from it.
	g := gw(&v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.254.52.0/24", TranslatedAddress: "203.0.113.7"}}})
	if got := ProbeFrom(g, "10.254.52.10", "1.1.1.1"); got != "" {
		t.Errorf("an address the gateway does not own: %q", got)
	}
}
