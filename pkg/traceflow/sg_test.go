package traceflow

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func i64(v int64) *int64 { return &v }

func sgRule(id, dir, proto string, lo, hi int64, cidr string) vpc.SecurityGroupRule {
	r := vpc.SecurityGroupRule{ID: id, Direction: dir, Protocol: proto, Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: cidr}}
	if lo > 0 {
		r.PortMin, r.PortMax = i64(lo), i64(hi)
	}
	return r
}

var web = Packet{Proto: "tcp", SrcIP: "10.0.0.5", DstIP: "1.2.3.4", DstPort: 443}

func TestConclude_DenyWinsAndMarksTheFirst(t *testing.T) {
	r := Conclude([]Hop{
		{Decision: Allow}, {Decision: NotChecked, decides: true}, {Decision: Deny}, {Decision: Deny},
	})
	if r.Verdict != Blocked || r.FirstBlock != 2 {
		t.Fatalf("got %s first %d", r.Verdict, r.FirstBlock)
	}
}

func TestConclude_UncheckedDecidingHopCannotTell(t *testing.T) {
	r := Conclude([]Hop{{Decision: Allow}, {Decision: NotChecked, decides: true}})
	if r.Verdict != CannotTell || r.FirstBlock != -1 {
		t.Fatalf("got %s first %d", r.Verdict, r.FirstBlock)
	}
}

func TestConclude_GuestHopAloneStillAllowed(t *testing.T) {
	r := Conclude([]Hop{{Decision: Allow}, GuestHop()})
	if r.Verdict != Allowed {
		t.Fatalf("got %s", r.Verdict)
	}
}

func TestSG_MatchingRuleAllows(t *testing.T) {
	g := []SecurityGroup{{ID: "sg-a", Name: "a", Rules: []vpc.SecurityGroupRule{sgRule("r1", "outbound", "tcp", 443, 443, "0.0.0.0/0")}}}
	h := EvalSecurityGroups(g, "outbound", web, nil)
	if h.Decision != Allow || h.Rule != "r1" || h.Evidence != "simulated" || h.Layer != "vpc" || h.Kind != "securityGroup" {
		t.Fatalf("hop %+v", h)
	}
}

func TestSG_NoMatchDeniesNamingEveryGroup(t *testing.T) {
	g := []SecurityGroup{
		{ID: "sg-a", Name: "a", Rules: []vpc.SecurityGroupRule{sgRule("r1", "outbound", "tcp", 443, 443, "0.0.0.0/0")}},
		{ID: "sg-b", Name: "b"},
	}
	p := web
	p.DstPort = 22
	h := EvalSecurityGroups(g, "outbound", p, nil)
	if h.Decision != Deny || !strings.Contains(h.Reason, "a, b") || !strings.Contains(h.Reason, "TCP 22") || !strings.Contains(h.Reason, "1.2.3.4") {
		t.Fatalf("hop %+v", h)
	}
}

func TestSG_ProtocolAllMatchesAny(t *testing.T) {
	g := []SecurityGroup{{ID: "sg-a", Rules: []vpc.SecurityGroupRule{sgRule("r1", "outbound", "all", 0, 0, "")}}}
	for _, proto := range []string{"tcp", "udp", "icmp"} {
		p := web
		p.Proto = proto
		if h := EvalSecurityGroups(g, "outbound", p, nil); h.Decision != Allow {
			t.Errorf("%s: %+v", proto, h)
		}
	}
}

// The VPC returns "any" for rules the distributed firewall writes.
func TestSG_ProtocolAnyMatchesAny(t *testing.T) {
	g := []SecurityGroup{{ID: "sg-a", Rules: []vpc.SecurityGroupRule{sgRule("r1", "outbound", "any", 0, 0, "")}}}
	for _, proto := range []string{"tcp", "udp", "icmp"} {
		p := web
		p.Proto = proto
		if h := EvalSecurityGroups(g, "outbound", p, nil); h.Decision != Allow {
			t.Errorf("%s: %+v", proto, h)
		}
	}
}

func TestSG_ICMPIgnoresPort(t *testing.T) {
	g := []SecurityGroup{{ID: "sg-a", Rules: []vpc.SecurityGroupRule{sgRule("r1", "outbound", "icmp", 0, 0, "0.0.0.0/0")}}}
	p := Packet{Proto: "icmp", SrcIP: "10.0.0.5", DstIP: "1.2.3.4", DstPort: 9999}
	if h := EvalSecurityGroups(g, "outbound", p, nil); h.Decision != Allow {
		t.Fatalf("hop %+v", h)
	}
}

func TestSG_RemoteSecurityGroup(t *testing.T) {
	r := vpc.SecurityGroupRule{ID: "r1", Direction: "inbound", Protocol: "tcp", Remote: vpc.SecurityGroupRuleRemote{SecurityGroupID: "sg-x"}}
	g := []SecurityGroup{{ID: "sg-a", Rules: []vpc.SecurityGroupRule{r}}}
	if h := EvalSecurityGroups(g, "inbound", web, map[string]bool{"sg-x": true}); h.Decision != Allow {
		t.Fatalf("with peer group: %+v", h)
	}
	if h := EvalSecurityGroups(g, "inbound", web, nil); h.Decision != Deny {
		t.Fatalf("without peer group: %+v", h)
	}
}

func TestSG_RemoteCIDRMustContainTheRemote(t *testing.T) {
	g := []SecurityGroup{{ID: "sg-a", Rules: []vpc.SecurityGroupRule{sgRule("r1", "outbound", "tcp", 443, 443, "10.0.0.0/24")}}}
	p := web
	p.DstIP = "10.0.1.5"
	if h := EvalSecurityGroups(g, "outbound", p, nil); h.Decision != Deny {
		t.Fatalf("hop %+v", h)
	}
}

func TestSG_InboundUsesTheSource(t *testing.T) {
	g := []SecurityGroup{{ID: "sg-a", Rules: []vpc.SecurityGroupRule{sgRule("r1", "inbound", "tcp", 443, 443, "10.0.0.0/24")}}}
	if h := EvalSecurityGroups(g, "inbound", web, nil); h.Decision != Allow {
		t.Fatalf("hop %+v", h)
	}
}

func TestSG_RemoteAddressMatchesOnlyThatAddress(t *testing.T) {
	r := vpc.SecurityGroupRule{ID: "r1", Direction: "inbound", Protocol: "tcp", Remote: vpc.SecurityGroupRuleRemote{Address: "203.0.113.5"}}
	g := []SecurityGroup{{ID: "sg-a", Rules: []vpc.SecurityGroupRule{r}}}
	p := Packet{Proto: "tcp", SrcIP: "198.51.100.9", DstIP: "10.0.0.5", DstPort: 22}
	if h := EvalSecurityGroups(g, "inbound", p, nil); h.Decision != Deny {
		t.Fatalf("another address: %+v", h)
	}
	p.SrcIP = "203.0.113.5"
	if h := EvalSecurityGroups(g, "inbound", p, nil); h.Decision != Allow {
		t.Fatalf("that address: %+v", h)
	}
}
