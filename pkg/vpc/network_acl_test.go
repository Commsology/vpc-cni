package vpc

import (
	"testing"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func TestACLRuleFromSDK_KeepsSourcePorts(t *testing.T) {
	lo, hi, dlo, dhi := int64(443), int64(443), int64(1024), int64(65535)
	tcp := "tcp"
	r := aclRuleFromSDKIntf(&vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolTcpudp{
		Protocol: &tcp, SourcePortMin: &lo, SourcePortMax: &hi, DestinationPortMin: &dlo, DestinationPortMax: &dhi,
	})
	if r.SourcePortMin == nil || *r.SourcePortMin != 443 || *r.SourcePortMax != 443 || *r.PortMin != 1024 {
		t.Fatalf("rule %+v", r)
	}
}

// The VPC returns a rule with protocol icmp_tcp_udp (and ah, esp, gre, ...)
// as its own type. A rule read as empty matches no packet, so a trace would
// see an allow-all ACL as deny-all.
func TestACLRuleFromSDK_IcmpTcpUdpAndIndividual(t *testing.T) {
	name, dir, act, all := "out-all", "outbound", "allow", "0.0.0.0/0"
	for _, proto := range []string{"icmp_tcp_udp", "gre"} {
		p := proto
		var in vpcv1.NetworkACLRuleItemIntf
		if p == "icmp_tcp_udp" {
			in = &vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolIcmptcpudp{
				Name: &name, Direction: &dir, Action: &act, Protocol: &p, Source: &all, Destination: &all,
			}
		} else {
			in = &vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolIndividual{
				Name: &name, Direction: &dir, Action: &act, Protocol: &p, Source: &all, Destination: &all,
			}
		}
		r := aclRuleFromSDKIntf(in)
		if r.Name != name || r.Direction != dir || r.Action != act || r.Protocol != p ||
			r.Source != all || r.Destination != all {
			t.Fatalf("%s: rule %+v", p, r)
		}
	}
}

func TestSubnetFromSDK_RoutingTable(t *testing.T) {
	id, rt := "sub-1", "rt-9"
	s := subnetFromSDK(&vpcv1.Subnet{ID: &id, RoutingTable: &vpcv1.RoutingTableReference{ID: &rt}})
	if s.RoutingTableID != "rt-9" {
		t.Fatalf("subnet %+v", s)
	}
}
