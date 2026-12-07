package firewall

import (
	"math/rand"
	"reflect"
	"testing"
)

func rule(t *testing.T, allow bool, peers []string, svcs ...Service) Rule {
	t.Helper()
	return Rule{Allow: allow, Peers: mustSet(t, peers...), Services: svcs}
}

func tcp(port int32, end ...int32) Service {
	s := Service{Proto: "TCP", Port: port}
	if len(end) > 0 {
		s.EndPort = end[0]
	}
	return s
}

func TestFlatten_AllowThenDenyInside(t *testing.T) {
	rules := []Rule{
		rule(t, true, []string{"10.0.0.0/24"}),
		rule(t, false, []string{"10.0.0.5/32"}),
	}
	// The deny comes second, so it never matters: first match already allowed .5.
	allows, restricted := Flatten(rules, false)
	if !restricted || len(allows) != 1 || !reflect.DeepEqual(allows[0].Peers, []string{"10.0.0.0/24"}) || len(allows[0].Ports) != 0 {
		t.Fatalf("allow /24 then deny .5 = %+v restricted=%v, want one all-ports allow of the whole /24", allows, restricted)
	}

	// With the deny first, .5 is carved out.
	allows, _ = Flatten([]Rule{rules[1], rules[0]}, false)
	want := mustSet(t, "10.0.0.0/24").Subtract(mustSet(t, "10.0.0.5/32")).CIDRs()
	if len(allows) != 1 || !reflect.DeepEqual(allows[0].Peers, want) || len(allows[0].Ports) != 0 {
		t.Fatalf("deny .5 then allow /24 = %+v, want the /24 without .5", allows)
	}
}

func TestFlatten_DenyThenAllowAll(t *testing.T) {
	rules := []Rule{
		rule(t, false, []string{"10.0.0.5/32"}, tcp(22)),
		rule(t, true, []string{"0.0.0.0/0"}),
	}
	allows, restricted := Flatten(rules, false)
	if !restricted {
		t.Fatal("a deny inside allow-all is a restriction")
	}
	// .5 may use everything except TCP 22; everyone else may use everything.
	for _, ip := range []uint32{ipOf("10.0.0.5"), ipOf("10.0.0.6")} {
		for _, port := range []int32{21, 22, 23} {
			want := decide(rules, false, ip, "TCP", port)
			if got := admits(allows, restricted, ip, "TCP", port); got != want {
				t.Errorf("ip %d port %d: flattened %v, reference %v", ip, port, got, want)
			}
		}
	}
	if admits(allows, restricted, ipOf("10.0.0.5"), "TCP", 22) {
		t.Error("TCP 22 from .5 must be blocked")
	}
	if !admits(allows, restricted, ipOf("10.0.0.5"), "UDP", 22) {
		t.Error("UDP 22 from .5 must pass")
	}
}

func TestFlatten_DefaultAllowNoRulesIsUnrestricted(t *testing.T) {
	allows, restricted := Flatten(nil, true)
	if restricted || len(allows) != 0 {
		t.Errorf("no rules and default allow must need no policy, got %+v restricted=%v", allows, restricted)
	}
}

func TestFlatten_DefaultDenyNoRulesIsRestrictedAndEmpty(t *testing.T) {
	allows, restricted := Flatten(nil, false)
	if !restricted || len(allows) != 0 {
		t.Errorf("no rules and default deny must block everything, got %+v restricted=%v", allows, restricted)
	}
}

func TestFlatten_AllowAllEverywhereIsUnrestricted(t *testing.T) {
	allows, restricted := Flatten([]Rule{rule(t, true, []string{"0.0.0.0/0"})}, false)
	if restricted || len(allows) != 0 {
		t.Errorf("allow everything from everywhere needs no policy, got %+v restricted=%v", allows, restricted)
	}
}

func TestFlatten_PortRangesAreMerged(t *testing.T) {
	allows, _ := Flatten([]Rule{
		rule(t, true, []string{"10.0.0.0/24"}, tcp(80, 90), tcp(91, 100)),
	}, false)
	want := []AllowPort{{Proto: "TCP", Port: 80, EndPort: 100}}
	if len(allows) != 1 || !reflect.DeepEqual(allows[0].Ports, want) {
		t.Errorf("adjacent ranges 80-90 and 91-100 = %+v, want one range 80-100", allows)
	}
}

func TestFlatten_OutputIsStable(t *testing.T) {
	rules := []Rule{
		rule(t, true, []string{"10.0.0.0/25"}, tcp(443)),
		rule(t, true, []string{"10.0.0.128/25"}, tcp(443)),
		rule(t, true, []string{"10.0.1.0/24"}, tcp(80)),
	}
	a, _ := Flatten(rules, false)
	b, _ := Flatten(rules, false)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("same input, different output:\n%+v\n%+v", a, b)
	}
}

func ipOf(s string) uint32 {
	set, err := ParseCIDR(s + "/32")
	if err != nil {
		panic(err)
	}
	return set.iv[0].lo
}

// TestFlatten_MatchesReference is the guard for the whole design: for random
// policies, the allow-only result must give the same answer as walking the
// rules in order, for every address and port probed. For ICMP and similar
// ("OTHER") the flattened form may be stricter but never looser.
func TestFlatten_MatchesReference(t *testing.T) {
	pool := []string{
		"10.0.0.0/28", "10.0.0.0/29", "10.0.0.8/29", "10.0.0.0/30",
		"10.0.0.5/32", "10.0.0.9/32", "10.0.0.13/32", "0.0.0.0/0",
	}
	serviceSets := [][]Service{
		nil,
		{tcp(22)},
		{tcp(1, 1024)},
		{{Proto: "UDP", Port: 53}},
		{tcp(8000, 8100)},
		{tcp(22), {Proto: "SCTP", Port: 7000, EndPort: 7100}},
	}
	probeIPs := []uint32{ipOf("10.0.0.200"), ipOf("192.168.1.1")}
	for i := uint32(0); i < 16; i++ {
		probeIPs = append(probeIPs, ipOf("10.0.0.0")+i)
	}
	probePorts := []int32{1, 21, 22, 23, 53, 80, 1024, 1025, 7000, 7100, 7999, 8000, 8050, 8100, 8101, 65535}
	protos := []string{"TCP", "UDP", "SCTP", protoOther}

	rng := rand.New(rand.NewSource(20261022))
	for n := 0; n < 2000; n++ {
		var rules []Rule
		for i, count := 0, rng.Intn(7); i < count; i++ {
			rules = append(rules, rule(t, rng.Intn(2) == 0, []string{pool[rng.Intn(len(pool))]}, serviceSets[rng.Intn(len(serviceSets))]...))
		}
		defaultAllow := rng.Intn(2) == 0
		allows, restricted := Flatten(rules, defaultAllow)

		for _, ip := range probeIPs {
			for _, proto := range protos {
				for _, port := range probePorts {
					want := decide(rules, defaultAllow, ip, proto, port)
					got := admits(allows, restricted, ip, proto, port)
					if proto == protoOther {
						if got && !want {
							t.Fatalf("case %d: flattened form admits %s from %d but the reference blocks it\nrules=%+v default=%v\nallows=%+v", n, proto, ip, rules, defaultAllow, allows)
						}
						continue
					}
					if got != want {
						t.Fatalf("case %d: %s %d from %d: flattened %v, reference %v\nrules=%+v default=%v\nallows=%+v restricted=%v", n, proto, port, ip, got, want, rules, defaultAllow, allows, restricted)
					}
				}
			}
		}
	}
}
