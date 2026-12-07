package vpc

import (
	"context"
	"fmt"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// ListNetworkACLs lists network ACLs optionally filtered by VPC.
// Pass an empty vpcID to list all network ACLs in the account.
func (c *vpcClient) ListNetworkACLs(ctx context.Context, vpcID string) ([]NetworkACL, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var allACLs []NetworkACL
	var start *string

	for {
		listOpts := &vpcv1.ListNetworkAclsOptions{}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListNetworkAclsWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListNetworkACLs: %w", err)
		}

		for i := range result.NetworkAcls {
			acl := &result.NetworkAcls[i]
			// Filter by VPC if provided
			if vpcID != "" && acl.VPC != nil && derefString(acl.VPC.ID) != vpcID {
				continue
			}
			allACLs = append(allACLs, *aclFromSDK(acl))
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allACLs, nil
}

// GetNetworkACL retrieves a network ACL by ID.
func (c *vpcClient) GetNetworkACL(ctx context.Context, aclID string) (*NetworkACL, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.GetNetworkACLWithContext(ctx, &vpcv1.GetNetworkACLOptions{
		ID: &aclID,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API GetNetworkACL(%s): %w", aclID, err)
	}

	return aclFromSDK(result), nil
}

// ListNetworkACLRules lists all rules for the given network ACL ID.
func (c *vpcClient) ListNetworkACLRules(ctx context.Context, aclID string) ([]NetworkACLRule, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var allRules []NetworkACLRule
	var start *string

	for {
		listOpts := &vpcv1.ListNetworkACLRulesOptions{
			NetworkACLID: &aclID,
		}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListNetworkACLRulesWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListNetworkACLRules(%s): %w", aclID, err)
		}

		for i := range result.Rules {
			rule := aclRuleFromSDKIntf(result.Rules[i])
			if rule != nil {
				allRules = append(allRules, *rule)
			}
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allRules, nil
}

func aclFromSDK(acl *vpcv1.NetworkACL) *NetworkACL {
	a := &NetworkACL{
		ID:   derefString(acl.ID),
		Name: derefString(acl.Name),
	}
	if acl.VPC != nil {
		a.VPCID = derefString(acl.VPC.ID)
	}
	if acl.CreatedAt != nil {
		a.CreatedAt = acl.CreatedAt.String()
	}
	for _, subnet := range acl.Subnets {
		if subnet.ID != nil {
			a.Subnets = append(a.Subnets, *subnet.ID)
		}
	}
	return a
}

func aclRuleFromSDKIntf(ruleIntf vpcv1.NetworkACLRuleItemIntf) *NetworkACLRule {
	if ruleIntf == nil {
		return nil
	}

	rule := &NetworkACLRule{}

	switch r := ruleIntf.(type) {
	case *vpcv1.NetworkACLRuleItem:
		rule.ID = derefString(r.ID)
		rule.Name = derefString(r.Name)
		rule.Direction = derefString(r.Direction)
		rule.Action = derefString(r.Action)
		rule.Protocol = derefString(r.Protocol)
		rule.Source = derefString(r.Source)
		rule.Destination = derefString(r.Destination)
		rule.PortMin = r.DestinationPortMin
		rule.PortMax = r.DestinationPortMax
		rule.SourcePortMin = r.SourcePortMin
		rule.SourcePortMax = r.SourcePortMax
		rule.ICMPType = r.Type
		rule.ICMPCode = r.Code
	case *vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolAny:
		rule.ID = derefString(r.ID)
		rule.Name = derefString(r.Name)
		rule.Direction = derefString(r.Direction)
		rule.Action = derefString(r.Action)
		rule.Protocol = derefString(r.Protocol)
		rule.Source = derefString(r.Source)
		rule.Destination = derefString(r.Destination)
	case *vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolTcpudp:
		rule.ID = derefString(r.ID)
		rule.Name = derefString(r.Name)
		rule.Direction = derefString(r.Direction)
		rule.Action = derefString(r.Action)
		rule.Protocol = derefString(r.Protocol)
		rule.Source = derefString(r.Source)
		rule.Destination = derefString(r.Destination)
		rule.PortMin = r.DestinationPortMin
		rule.PortMax = r.DestinationPortMax
		rule.SourcePortMin = r.SourcePortMin
		rule.SourcePortMax = r.SourcePortMax
	case *vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolIcmp:
		rule.ID = derefString(r.ID)
		rule.Name = derefString(r.Name)
		rule.Direction = derefString(r.Direction)
		rule.Action = derefString(r.Action)
		rule.Protocol = derefString(r.Protocol)
		rule.Source = derefString(r.Source)
		rule.Destination = derefString(r.Destination)
		rule.ICMPType = r.Type
		rule.ICMPCode = r.Code
	case *vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolIcmptcpudp:
		rule.ID = derefString(r.ID)
		rule.Name = derefString(r.Name)
		rule.Direction = derefString(r.Direction)
		rule.Action = derefString(r.Action)
		rule.Protocol = derefString(r.Protocol)
		rule.Source = derefString(r.Source)
		rule.Destination = derefString(r.Destination)
	case *vpcv1.NetworkACLRuleItemNetworkACLRuleProtocolIndividual:
		rule.ID = derefString(r.ID)
		rule.Name = derefString(r.Name)
		rule.Direction = derefString(r.Direction)
		rule.Action = derefString(r.Action)
		rule.Protocol = derefString(r.Protocol)
		rule.Source = derefString(r.Source)
		rule.Destination = derefString(r.Destination)
	}

	return rule
}
