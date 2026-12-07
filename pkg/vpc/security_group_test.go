package vpc

import (
	"testing"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func TestSGRuleFromSDK_KeepsARemoteAddress(t *testing.T) {
	id, dir, proto, addr := "r1", "inbound", "tcp", "203.0.113.5"
	r := sgRuleFromSDKIntf(&vpcv1.SecurityGroupRuleSecurityGroupRuleProtocolTcpudp{
		ID: &id, Direction: &dir, Protocol: &proto, Remote: &vpcv1.SecurityGroupRuleRemote{Address: &addr},
	})
	if r.Remote.Address != "203.0.113.5" {
		t.Fatalf("remote %+v", r.Remote)
	}
}
