package traceflow

import (
	"strings"
	"testing"
)

func TestMatchFilters_FirstMatchDecides(t *testing.T) {
	fs := []TGWFilter{
		{Action: "deny", Prefix: "10.254.10.0/24", LE: i64(32)},
		{Action: "permit", Prefix: "10.254.0.0/16", LE: i64(32)},
	}
	if ok, rule := MatchFilters("deny", fs, "10.254.10.0/24"); ok || rule != "deny 10.254.10.0/24" {
		t.Fatalf("ok %v rule %q", ok, rule)
	}
	if ok, rule := MatchFilters("deny", fs, "10.254.20.0/24"); !ok || rule != "permit 10.254.0.0/16" {
		t.Fatalf("ok %v rule %q", ok, rule)
	}
}

func TestMatchFilters_NoMatchUsesTheDefault(t *testing.T) {
	fs := []TGWFilter{{Action: "deny", Prefix: "10.254.10.0/24"}}
	if ok, rule := MatchFilters("permit", fs, "10.1.0.0/16"); !ok || rule != "default permit" {
		t.Fatalf("ok %v rule %q", ok, rule)
	}
	if ok, rule := MatchFilters("deny", nil, "10.1.0.0/16"); ok || rule != "default deny" {
		t.Fatalf("ok %v rule %q", ok, rule)
	}
	if ok, _ := MatchFilters("", nil, "10.1.0.0/16"); !ok {
		t.Fatal("an unset default permits")
	}
}

// With no ge and no le, a filter applies to the exact prefix only.
func TestMatchFilters_ExactUnlessGeLeSet(t *testing.T) {
	fs := []TGWFilter{{Action: "deny", Prefix: "10.254.0.0/16"}}
	if ok, _ := MatchFilters("permit", fs, "10.254.0.0/16"); ok {
		t.Fatal("the exact prefix must match")
	}
	if ok, _ := MatchFilters("permit", fs, "10.254.10.0/24"); !ok {
		t.Fatal("a longer prefix must not match without le")
	}
	fs[0].LE = i64(24)
	if ok, _ := MatchFilters("permit", fs, "10.254.10.0/24"); ok {
		t.Fatal("le 24 must match a /24")
	}
	if ok, _ := MatchFilters("permit", fs, "10.254.10.0/28"); !ok {
		t.Fatal("le 24 must not match a /28")
	}
}

func TestMatchFilters_GeAloneRunsToTheHostMask(t *testing.T) {
	fs := []TGWFilter{{Action: "deny", Prefix: "10.254.0.0/16", GE: i64(24)}}
	if ok, _ := MatchFilters("permit", fs, "10.254.10.0/28"); ok {
		t.Fatal("ge 24 must match a /28")
	}
	if ok, _ := MatchFilters("permit", fs, "10.254.0.0/16"); !ok {
		t.Fatal("ge 24 must not match the /16 itself")
	}
}

func transitWorld() (Inputs, map[string]End) {
	in, e := world()
	in.Transit = []TGWView{{ID: "tgw-1", Name: "tgw-de", Connections: []TGWConnection{
		{ID: "c-own", Name: "this-vpc", Own: true, Default: "permit", Announced: []string{"10.250.0.0/16", "10.254.0.0/20"}},
		{ID: "c-dr", Name: "dr-vpc", Default: "permit", Announced: []string{"192.168.0.0/16"}},
	}}}
	return in, e
}

func TestTrace_TransitGatewayForwardsToTheConnectionThatAnnouncesTheTarget(t *testing.T) {
	in, e := transitWorld()
	r := trace(t, in, e["b"], addr("192.168.5.5"), "tcp", 443)
	hops := kinds(r)
	var tg *Hop
	for i := range r.Hops {
		if r.Hops[i].Kind == "transitGateway" && r.Hops[i].Direction != "reply" {
			tg = &r.Hops[i]
		}
	}
	if tg == nil || tg.Decision != Forward || !strings.Contains(tg.Reason, "dr-vpc") {
		t.Fatalf("hops %v transit %+v", hops, tg)
	}
	if r.Verdict != CannotTell || hops[len(hops)-2] != "beyond" {
		t.Fatalf("beyond the gateway is not checked: verdict %s hops %v", r.Verdict, hops)
	}
}

func TestTrace_TransitGatewayFilterOnTheTargetConnectionBlocks(t *testing.T) {
	in, e := transitWorld()
	in.Transit[0].Connections[1].Filters = []TGWFilter{{Action: "deny", Prefix: "192.168.0.0/16"}}
	r := trace(t, in, e["b"], addr("192.168.5.5"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Kind != "transitGateway" || !strings.Contains(r.Hops[r.FirstBlock].Reason, "deny 192.168.0.0/16") {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

// The way back goes through this VPC's own connection: a deny there stops the reply.
func TestTrace_TransitGatewayFilterOnTheOwnConnectionBlocksTheReply(t *testing.T) {
	in, e := transitWorld()
	in.Transit[0].Connections[0].Filters = []TGWFilter{{Action: "deny", Prefix: "10.250.0.0/16", LE: i64(32)}}
	r := trace(t, in, e["b"], addr("192.168.5.5"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Direction != "reply" || r.Hops[r.FirstBlock].Kind != "transitGateway" {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

func TestTrace_TransitGatewayWithNoAnnouncerIsNotChecked(t *testing.T) {
	in, e := transitWorld()
	r := trace(t, in, e["b"], addr("172.16.0.5"), "tcp", 443)
	if r.Verdict != CannotTell {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
	for _, h := range r.Hops {
		if h.Kind == "transitGateway" && h.Decision != NotChecked {
			t.Fatalf("hop %+v", h)
		}
	}
}

func TestTrace_TransitGatewayAmbiguousAnnouncersAreNotChecked(t *testing.T) {
	in, e := transitWorld()
	in.Transit[0].Connections = append(in.Transit[0].Connections, TGWConnection{ID: "c-x", Name: "other", Default: "permit", Announced: []string{"192.168.0.0/16"}})
	r := trace(t, in, e["b"], addr("192.168.5.5"), "tcp", 443)
	if r.Verdict != CannotTell {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

func TestTrace_NoTransitDataKeepsTheBeyondHop(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["a"], addr("192.168.5.5"), "tcp", 443), CannotTell,
		"firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "beyond", "guest")
}

// When the BFF could not read the gateway, the beyond hop says why.
func TestTrace_TransitNoteIsTheReasonTheBeyondHopGives(t *testing.T) {
	in, e := world()
	in.TransitNote = "not checked: no permission to read the Transit Gateway"
	r := trace(t, in, e["a"], addr("192.168.5.5"), "tcp", 443)
	if r.Verdict != CannotTell {
		t.Fatalf("verdict %s", r.Verdict)
	}
	for _, h := range r.Hops {
		if h.Kind == "beyond" {
			if h.Decision != NotChecked || !strings.Contains(h.Reason, "no permission") {
				t.Fatalf("hop %+v", h)
			}
			return
		}
	}
	t.Fatalf("no beyond hop: %v", kinds(r))
}

// A VPC connection whose prefixes are unknown (the report lists none and the
// VPC could not be read) is named in the hop, so the cause is not a mystery.
func TestTrace_TransitGatewayNamesAConnectionWhosePrefixesAreUnknown(t *testing.T) {
	in, e := transitWorld()
	in.Transit[0].Connections = append(in.Transit[0].Connections, TGWConnection{
		ID: "c-prod", Name: "prod-vpc", Default: "permit",
		AnnounceNote: "its route report lists no routes and its VPC's address prefixes could not be read (the BFF's service ID needs read access to that VPC)",
	})
	r := trace(t, in, e["b"], addr("172.16.0.5"), "tcp", 443)
	var got string
	for _, h := range r.Hops {
		if h.Kind == "beyond" {
			got = h.Reason
		}
	}
	if r.Verdict != CannotTell || !strings.Contains(got, "prod-vpc") || !strings.Contains(got, "could not be read") {
		t.Fatalf("verdict %s reason %q", r.Verdict, got)
	}
}
