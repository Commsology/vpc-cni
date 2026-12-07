package vpc

import (
	"context"
	"fmt"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// ListSecurityGroups lists security groups optionally filtered by VPC.
// Pass an empty vpcID to list all security groups in the account.
func (c *vpcClient) ListSecurityGroups(ctx context.Context, vpcID string) ([]SecurityGroup, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var allSGs []SecurityGroup
	var start *string

	for {
		listOpts := &vpcv1.ListSecurityGroupsOptions{}
		if vpcID != "" {
			listOpts.VPCID = &vpcID
		}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListSecurityGroupsWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListSecurityGroups: %w", err)
		}

		for i := range result.SecurityGroups {
			allSGs = append(allSGs, *sgFromSDK(&result.SecurityGroups[i]))
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allSGs, nil
}

// GetSecurityGroup retrieves a security group by ID, including all rules.
func (c *vpcClient) GetSecurityGroup(ctx context.Context, sgID string) (*SecurityGroup, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.GetSecurityGroupWithContext(ctx, &vpcv1.GetSecurityGroupOptions{
		ID: &sgID,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API GetSecurityGroup(%s): %w", sgID, err)
	}

	return sgFromSDK(result), nil
}

// ListSecurityGroupRules lists all rules for the given security group ID.
func (c *vpcClient) ListSecurityGroupRules(ctx context.Context, sgID string) ([]SecurityGroupRule, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.ListSecurityGroupRulesWithContext(ctx, &vpcv1.ListSecurityGroupRulesOptions{
		SecurityGroupID: &sgID,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API ListSecurityGroupRules(%s): %w", sgID, err)
	}

	var rules []SecurityGroupRule
	for _, r := range result.Rules {
		rule := sgRuleFromSDKIntf(r)
		if rule != nil {
			rules = append(rules, *rule)
		}
	}

	return rules, nil
}

func sgFromSDK(sg *vpcv1.SecurityGroup) *SecurityGroup {
	s := &SecurityGroup{
		ID:   derefString(sg.ID),
		CRN:  derefString(sg.CRN),
		Name: derefString(sg.Name),
	}
	if sg.VPC != nil {
		s.VPCID = derefString(sg.VPC.ID)
	}
	if sg.CreatedAt != nil {
		s.CreatedAt = sg.CreatedAt.String()
	}

	for i := range sg.Rules {
		rule := sgRuleFromSDKIntf(sg.Rules[i])
		if rule != nil {
			s.Rules = append(s.Rules, *rule)
		}
	}

	return s
}

func sgRuleFromSDKIntf(ruleIntf vpcv1.SecurityGroupRuleIntf) *SecurityGroupRule {
	if ruleIntf == nil {
		return nil
	}

	rule := &SecurityGroupRule{}

	switch r := ruleIntf.(type) {
	case *vpcv1.SecurityGroupRule:
		rule.ID = derefString(r.ID)
		rule.Direction = derefString(r.Direction)
		rule.Protocol = derefString(r.Protocol)
		rule.PortMin = r.PortMin
		rule.PortMax = r.PortMax
		rule.ICMPType = r.Type
		rule.ICMPCode = r.Code
		if r.Remote != nil {
			if remote, ok := r.Remote.(*vpcv1.SecurityGroupRuleRemote); ok {
				rule.Remote.CIDRBlock = derefString(remote.CIDRBlock)
				rule.Remote.SecurityGroupID = derefString(remote.ID)
				rule.Remote.Address = derefString(remote.Address)
			}
		}
	case *vpcv1.SecurityGroupRuleSecurityGroupRuleProtocolTcpudp:
		rule.ID = derefString(r.ID)
		rule.Direction = derefString(r.Direction)
		rule.Protocol = derefString(r.Protocol)
		rule.PortMin = r.PortMin
		rule.PortMax = r.PortMax
		if r.Remote != nil {
			if remote, ok := r.Remote.(*vpcv1.SecurityGroupRuleRemote); ok {
				rule.Remote.CIDRBlock = derefString(remote.CIDRBlock)
				rule.Remote.SecurityGroupID = derefString(remote.ID)
				rule.Remote.Address = derefString(remote.Address)
			}
		}
	case *vpcv1.SecurityGroupRuleSecurityGroupRuleProtocolIcmp:
		rule.ID = derefString(r.ID)
		rule.Direction = derefString(r.Direction)
		rule.Protocol = derefString(r.Protocol)
		rule.ICMPType = r.Type
		rule.ICMPCode = r.Code
		if r.Remote != nil {
			if remote, ok := r.Remote.(*vpcv1.SecurityGroupRuleRemote); ok {
				rule.Remote.CIDRBlock = derefString(remote.CIDRBlock)
				rule.Remote.SecurityGroupID = derefString(remote.ID)
				rule.Remote.Address = derefString(remote.Address)
			}
		}
	case *vpcv1.SecurityGroupRuleProtocolAny:
		rule.ID = derefString(r.ID)
		rule.Direction = derefString(r.Direction)
		rule.Protocol = derefString(r.Protocol)
		if r.Remote != nil {
			if remote, ok := r.Remote.(*vpcv1.SecurityGroupRuleRemote); ok {
				rule.Remote.CIDRBlock = derefString(remote.CIDRBlock)
				rule.Remote.SecurityGroupID = derefString(remote.ID)
				rule.Remote.Address = derefString(remote.Address)
			}
		}
	case *vpcv1.SecurityGroupRuleProtocolIcmptcpudp:
		rule.ID = derefString(r.ID)
		rule.Direction = derefString(r.Direction)
		rule.Protocol = derefString(r.Protocol)
		if r.Remote != nil {
			if remote, ok := r.Remote.(*vpcv1.SecurityGroupRuleRemote); ok {
				rule.Remote.CIDRBlock = derefString(remote.CIDRBlock)
				rule.Remote.SecurityGroupID = derefString(remote.ID)
				rule.Remote.Address = derefString(remote.Address)
			}
		}
	case *vpcv1.SecurityGroupRuleProtocolIndividual:
		rule.ID = derefString(r.ID)
		rule.Direction = derefString(r.Direction)
		rule.Protocol = derefString(r.Protocol)
		if r.Remote != nil {
			if remote, ok := r.Remote.(*vpcv1.SecurityGroupRuleRemote); ok {
				rule.Remote.CIDRBlock = derefString(remote.CIDRBlock)
				rule.Remote.SecurityGroupID = derefString(remote.ID)
				rule.Remote.Address = derefString(remote.Address)
			}
		}
	}

	return rule
}
