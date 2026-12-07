package traceflow

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func aclRule(name, dir, action, proto, src, dst string, lo, hi int64) vpc.NetworkACLRule {
	r := vpc.NetworkACLRule{ID: "id-" + name, Name: name, Direction: dir, Action: action, Protocol: proto, Source: src, Destination: dst}
	if lo > 0 {
		r.PortMin, r.PortMax = i64(lo), i64(hi)
	}
	return r
}

func acl(rules ...vpc.NetworkACLRule) vpc.NetworkACL {
	return vpc.NetworkACL{ID: "acl-1", Name: "acl-x", Rules: rules}
}

func TestACL_FirstMatchWins(t *testing.T) {
	a := acl(
		aclRule("block-web", "outbound", "deny", "tcp", "0.0.0.0/0", "0.0.0.0/0", 443, 443),
		aclRule("allow-all", "outbound", "allow", "all", "0.0.0.0/0", "0.0.0.0/0", 0, 0),
	)
	h := EvalACL(a, "outbound", web)
	if h.Decision != Deny || h.Rule != "block-web" || h.Kind != "networkACL" || h.Name != "acl-x" {
		t.Fatalf("hop %+v", h)
	}
}

func TestACL_DirectionFilters(t *testing.T) {
	a := acl(aclRule("in-only", "inbound", "allow", "all", "0.0.0.0/0", "0.0.0.0/0", 0, 0))
	if h := EvalACL(a, "outbound", web); h.Decision != Deny {
		t.Fatalf("hop %+v", h)
	}
}

func TestACL_ProtocolAnyMatchesAny(t *testing.T) {
	a := acl(aclRule("allow-any", "outbound", "allow", "any", "0.0.0.0/0", "0.0.0.0/0", 0, 0))
	if h := EvalACL(a, "outbound", web); h.Decision != Allow || h.Rule != "allow-any" {
		t.Fatalf("hop %+v", h)
	}
}

func TestACL_DefaultDeny(t *testing.T) {
	h := EvalACL(acl(), "outbound", web)
	if h.Decision != Deny || !strings.Contains(h.Reason, "denies by default") {
		t.Fatalf("hop %+v", h)
	}
}

func TestACL_SourceAndDestination(t *testing.T) {
	a := acl(aclRule("to-10", "outbound", "allow", "all", "10.0.0.0/24", "10.1.0.0/16", 0, 0))
	p := web
	p.DstIP = "10.1.2.3"
	if h := EvalACL(a, "outbound", p); h.Decision != Allow || h.Rule != "to-10" {
		t.Fatalf("inside: %+v", h)
	}
	if h := EvalACL(a, "outbound", web); h.Decision != Deny {
		t.Fatalf("outside: %+v", h)
	}
}

func TestACL_ICMP(t *testing.T) {
	a := acl(aclRule("ping", "outbound", "allow", "icmp", "0.0.0.0/0", "0.0.0.0/0", 0, 0))
	p := Packet{Proto: "icmp", SrcIP: "10.0.0.5", DstIP: "1.2.3.4"}
	if h := EvalACL(a, "outbound", p); h.Decision != Allow {
		t.Fatalf("hop %+v", h)
	}
}

func TestACL_ReplyNeedsItsOwnRule(t *testing.T) {
	a := acl(aclRule("web-out", "outbound", "allow", "tcp", "0.0.0.0/0", "0.0.0.0/0", 443, 443))
	if h := EvalACL(a, "outbound", web); h.Decision != Allow {
		t.Fatalf("out: %+v", h)
	}
	r := Reply(web)
	if r.SrcIP != web.DstIP || r.DstIP != web.SrcIP || r.SrcPort != 443 {
		t.Fatalf("reply %+v", r)
	}
	h := EvalACL(a, "inbound", r)
	if h.Decision != Deny {
		t.Fatalf("reply: %+v", h)
	}
}

func TestACL_SourcePortsCount(t *testing.T) {
	r := aclRule("from-443", "inbound", "allow", "tcp", "0.0.0.0/0", "0.0.0.0/0", 0, 0)
	r.SourcePortMin, r.SourcePortMax = i64(443), i64(443)
	a := acl(r)
	if h := EvalACL(a, "inbound", Reply(web)); h.Decision != Allow {
		t.Fatalf("reply from 443: %+v", h)
	}
	other := Reply(web)
	other.SrcPort = 8443
	if h := EvalACL(a, "inbound", other); h.Decision != Deny {
		t.Fatalf("from 8443: %+v", h)
	}
}

func TestACL_UnknownClientPortNeedsTheWholeClientRange(t *testing.T) {
	wide := acl(aclRule("replies", "inbound", "allow", "tcp", "0.0.0.0/0", "0.0.0.0/0", 1024, 65535))
	if h := EvalACL(wide, "inbound", Reply(web)); h.Decision != Allow {
		t.Fatalf("1024-65535: %+v", h)
	}
	narrow := acl(aclRule("some", "inbound", "allow", "tcp", "0.0.0.0/0", "0.0.0.0/0", 30000, 40000))
	if h := EvalACL(narrow, "inbound", Reply(web)); h.Decision != Deny {
		t.Fatalf("30000-40000: %+v", h)
	}
}
