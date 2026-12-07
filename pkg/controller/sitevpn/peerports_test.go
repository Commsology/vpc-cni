package sitevpn

import (
	"net/netip"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var peerAddr = netip.MustParseAddr("203.0.113.10")

func i64(v int64) *int64 { return &v }

func inbound(proto string, min, max *int64, remote vpc.SecurityGroupRuleRemote) vpc.SecurityGroupRule {
	return vpc.SecurityGroupRule{Direction: "inbound", Protocol: proto, PortMin: min, PortMax: max, Remote: remote}
}

func TestPeerPorts_UDPRange500to4500Open(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("udp", i64(500), i64(4500), vpc.SecurityGroupRuleRemote{CIDRBlock: "203.0.113.0/24"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); !o500 || !o4500 {
		t.Fatalf("500 %v, 4500 %v, want both open", o500, o4500)
	}
}

func TestPeerPorts_ProtocolAllOpen(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("all", nil, nil, vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); !o500 || !o4500 {
		t.Fatalf("500 %v, 4500 %v, want both open", o500, o4500)
	}
}

func TestPeerPorts_AnyRemoteOpen(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("udp", i64(500), i64(500), vpc.SecurityGroupRuleRemote{}), inbound("udp", i64(4500), i64(4500), vpc.SecurityGroupRuleRemote{Address: "203.0.113.10"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); !o500 || !o4500 {
		t.Fatalf("500 %v, 4500 %v, want both open", o500, o4500)
	}
}

func TestPeerPorts_RemoteSecurityGroupNotCounted(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("all", nil, nil, vpc.SecurityGroupRuleRemote{SecurityGroupID: "sg-other"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); o500 || o4500 {
		t.Fatalf("500 %v, 4500 %v, want both closed", o500, o4500)
	}
}

func TestPeerPorts_Only500Open(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("udp", i64(500), i64(500), vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); !o500 || o4500 {
		t.Fatalf("500 %v, 4500 %v, want 500 open and 4500 closed", o500, o4500)
	}
}

func TestPeerPorts_OtherRulesDoNotOpen(t *testing.T) {
	out := inbound("udp", i64(500), i64(4500), vpc.SecurityGroupRuleRemote{})
	out.Direction = "outbound"
	rules := []vpc.SecurityGroupRule{
		out,
		inbound("tcp", i64(500), i64(4500), vpc.SecurityGroupRuleRemote{}),
		inbound("udp", i64(500), i64(4500), vpc.SecurityGroupRuleRemote{CIDRBlock: "198.51.100.0/24"}),
	}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); o500 || o4500 {
		t.Fatalf("500 %v, 4500 %v, want both closed", o500, o4500)
	}
}

func TestPeerPorts_ProtocolAnyOpen(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("any", nil, nil, vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); !o500 || !o4500 {
		t.Fatalf("500 %v, 4500 %v, want both open", o500, o4500)
	}
}

func TestPeerPorts_ProtocolICMPTCPUDPOpen(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("icmp_tcp_udp", nil, nil, vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); !o500 || !o4500 {
		t.Fatalf("500 %v, 4500 %v, want both open", o500, o4500)
	}
}

func TestPeerPorts_ProtocolICMPTCPUDPRespectsRange(t *testing.T) {
	rules := []vpc.SecurityGroupRule{inbound("icmp_tcp_udp", i64(500), i64(500), vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"})}
	if o500, o4500 := peerPortsOpen(rules, peerAddr); !o500 || o4500 {
		t.Fatalf("500 %v, 4500 %v, want 500 open and 4500 closed", o500, o4500)
	}
}
