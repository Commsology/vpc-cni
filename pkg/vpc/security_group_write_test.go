package vpc

import (
	"context"
	"testing"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func i64(v int64) *int64 { return &v }

func TestBuildSecurityGroupRulePrototype_AllProtocolsHasNoPorts(t *testing.T) {
	proto := buildSecurityGroupRulePrototype(SecurityGroupRule{
		Direction: "inbound", Protocol: "all", Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.5/32"},
	})
	r, ok := proto.(*vpcv1.SecurityGroupRulePrototypeSecurityGroupRuleProtocolAnyPrototype)
	if !ok {
		t.Fatalf("prototype is %T", proto)
	}
	if *r.Direction != "inbound" || *r.Protocol != "any" {
		t.Errorf("direction %v protocol %v", *r.Direction, *r.Protocol)
	}
	remote, ok := r.Remote.(*vpcv1.SecurityGroupRuleRemotePrototypeCIDR)
	if !ok || *remote.CIDRBlock != "10.0.0.5/32" {
		t.Errorf("remote = %#v", r.Remote)
	}
}

func TestBuildSecurityGroupRulePrototype_TCPCarriesThePortRange(t *testing.T) {
	proto := buildSecurityGroupRulePrototype(SecurityGroupRule{
		Direction: "inbound", Protocol: "tcp", PortMin: i64(5432), PortMax: i64(5432),
		Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.0/24"},
	})
	r, ok := proto.(*vpcv1.SecurityGroupRulePrototypeSecurityGroupRuleProtocolTcpudp)
	if !ok {
		t.Fatalf("prototype is %T", proto)
	}
	if *r.Protocol != "tcp" || *r.PortMin != 5432 || *r.PortMax != 5432 {
		t.Errorf("protocol %v ports %v-%v", *r.Protocol, *r.PortMin, *r.PortMax)
	}
}

func TestBuildSecurityGroupRulePrototype_UDPWithoutPortsAllowsAllPorts(t *testing.T) {
	proto := buildSecurityGroupRulePrototype(SecurityGroupRule{
		Direction: "inbound", Protocol: "udp", Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.0/24"},
	})
	r := proto.(*vpcv1.SecurityGroupRulePrototypeSecurityGroupRuleProtocolTcpudp)
	if r.PortMin != nil || r.PortMax != nil {
		t.Errorf("ports must be unset, got %v-%v", r.PortMin, r.PortMax)
	}
}

func TestSecurityGroupRuleKey_IgnoresIDAndMatchesEqualRules(t *testing.T) {
	a := SecurityGroupRule{ID: "r1", Direction: "inbound", Protocol: "tcp", PortMin: i64(80), PortMax: i64(80), Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.1/32"}}
	b := SecurityGroupRule{ID: "r2", Direction: "inbound", Protocol: "tcp", PortMin: i64(80), PortMax: i64(80), Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.1/32"}}
	c := SecurityGroupRule{Direction: "inbound", Protocol: "tcp", PortMin: i64(81), PortMax: i64(81), Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.1/32"}}
	if SecurityGroupRuleKey(a) != SecurityGroupRuleKey(b) {
		t.Error("rules that differ only by ID must have the same key")
	}
	if SecurityGroupRuleKey(a) == SecurityGroupRuleKey(c) {
		t.Error("rules with different ports must have different keys")
	}
}

func TestSecurityGroupRuleKey_ReadBackAnyIsAll(t *testing.T) {
	// The API reports "all" as "any"; the key must treat both as the same rule.
	a := SecurityGroupRule{Direction: "inbound", Protocol: "all", Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.1/32"}}
	b := SecurityGroupRule{Direction: "inbound", Protocol: "any", Remote: SecurityGroupRuleRemote{CIDRBlock: "10.0.0.1/32"}}
	if SecurityGroupRuleKey(a) != SecurityGroupRuleKey(b) {
		t.Error("protocol all and any are the same rule")
	}
}

func TestMockClient_TracksSecurityGroupWrites(t *testing.T) {
	m := NewMockClient()
	m.CreateSecurityGroupFn = func(_ context.Context, o CreateSecurityGroupOptions) (*SecurityGroup, error) {
		return &SecurityGroup{ID: "sg-1", Name: o.Name}, nil
	}
	sg, err := m.CreateSecurityGroup(context.Background(), CreateSecurityGroupOptions{Name: "rovs-c-fwsg-net"})
	if err != nil || sg.ID != "sg-1" {
		t.Fatalf("create: %v %v", sg, err)
	}
	if m.CallCount("CreateSecurityGroup") != 1 {
		t.Error("create call not tracked")
	}
}
