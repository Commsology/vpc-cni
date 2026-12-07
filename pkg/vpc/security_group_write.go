package vpc

import (
	"context"
	"fmt"
	"strings"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// protocolAny is how the VPC API names the "all protocols" rule.
const protocolAny = "any"

// SecurityGroupRuleKey names what a rule allows, without its ID, so that a
// wanted rule and a rule read back from the VPC can be compared. "all" and
// "any" are the same protocol.
func SecurityGroupRuleKey(r SecurityGroupRule) string {
	proto := strings.ToLower(r.Protocol)
	if proto == "all" {
		proto = protocolAny
	}
	return fmt.Sprintf("%s|%s|%d-%d|%d/%d|%s", r.Direction, proto, derefInt64(r.PortMin), derefInt64(r.PortMax),
		derefInt64(r.ICMPType), derefInt64(r.ICMPCode), r.Remote.CIDRBlock)
}

// buildSecurityGroupRulePrototype builds the create request for one rule whose
// remote is a CIDR block.
func buildSecurityGroupRulePrototype(r SecurityGroupRule) vpcv1.SecurityGroupRulePrototypeIntf {
	direction := r.Direction
	remote := &vpcv1.SecurityGroupRuleRemotePrototypeCIDR{CIDRBlock: &r.Remote.CIDRBlock}
	switch strings.ToLower(r.Protocol) {
	case "tcp", "udp":
		proto := strings.ToLower(r.Protocol)
		return &vpcv1.SecurityGroupRulePrototypeSecurityGroupRuleProtocolTcpudp{
			Direction: &direction, Protocol: &proto, PortMin: r.PortMin, PortMax: r.PortMax, Remote: remote,
		}
	case "icmp":
		proto := "icmp"
		return &vpcv1.SecurityGroupRulePrototypeSecurityGroupRuleProtocolIcmp{
			Direction: &direction, Protocol: &proto, Type: r.ICMPType, Code: r.ICMPCode, Remote: remote,
		}
	default:
		proto := protocolAny
		return &vpcv1.SecurityGroupRulePrototypeSecurityGroupRuleProtocolAnyPrototype{
			Direction: &direction, Protocol: &proto, Remote: remote,
		}
	}
}

// CreateSecurityGroup creates a security group with its rules in one call, so
// the group is never visible without them.
func (c *vpcClient) CreateSecurityGroup(ctx context.Context, opts CreateSecurityGroupOptions) (*SecurityGroup, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	create := &vpcv1.CreateSecurityGroupOptions{
		VPC:  &vpcv1.VPCIdentityByID{ID: &opts.VPCID},
		Name: &opts.Name,
	}
	if opts.ResourceGroupID != "" {
		create.ResourceGroup = &vpcv1.ResourceGroupIdentityByID{ID: &opts.ResourceGroupID}
	}
	for _, r := range opts.Rules {
		create.Rules = append(create.Rules, buildSecurityGroupRulePrototype(r))
	}
	result, _, err := c.service.CreateSecurityGroupWithContext(ctx, create)
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateSecurityGroup(%s): %w", opts.Name, err)
	}
	c.tagResource(ctx, derefString(result.CRN), opts.Tags)
	return sgFromSDK(result), nil
}

// DeleteSecurityGroup deletes a security group. The VPC refuses while the group has targets.
func (c *vpcClient) DeleteSecurityGroup(ctx context.Context, sgID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	if _, err := c.service.DeleteSecurityGroupWithContext(ctx, &vpcv1.DeleteSecurityGroupOptions{ID: &sgID}); err != nil {
		return fmt.Errorf("VPC API DeleteSecurityGroup(%s): %w", sgID, err)
	}
	return nil
}

// CreateSecurityGroupRule adds one rule to a security group.
func (c *vpcClient) CreateSecurityGroupRule(ctx context.Context, sgID string, rule SecurityGroupRule) (*SecurityGroupRule, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.CreateSecurityGroupRuleWithContext(ctx, &vpcv1.CreateSecurityGroupRuleOptions{
		SecurityGroupID:            &sgID,
		SecurityGroupRulePrototype: buildSecurityGroupRulePrototype(rule),
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateSecurityGroupRule(%s): %w", sgID, err)
	}
	return sgRuleFromSDKIntf(result), nil
}

// DeleteSecurityGroupRule removes one rule from a security group.
func (c *vpcClient) DeleteSecurityGroupRule(ctx context.Context, sgID, ruleID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	if _, err := c.service.DeleteSecurityGroupRuleWithContext(ctx, &vpcv1.DeleteSecurityGroupRuleOptions{
		SecurityGroupID: &sgID, ID: &ruleID,
	}); err != nil {
		return fmt.Errorf("VPC API DeleteSecurityGroupRule(%s, %s): %w", sgID, ruleID, err)
	}
	return nil
}
