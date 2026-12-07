package vpc

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// ListVPCs lists all VPCs in the account.
func (c *vpcClient) ListVPCs(ctx context.Context) ([]VPC, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var allVPCs []VPC
	var start *string

	for {
		listOpts := &vpcv1.ListVpcsOptions{}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListVpcsWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListVPCs: %w", err)
		}

		for i := range result.Vpcs {
			allVPCs = append(allVPCs, *vpcFromSDK(&result.Vpcs[i]))
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allVPCs, nil
}

// GetVPC retrieves a single VPC by ID.
func (c *vpcClient) GetVPC(ctx context.Context, vpcID string) (*VPC, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.GetVPCWithContext(ctx, &vpcv1.GetVPCOptions{
		ID: &vpcID,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API GetVPC(%s): %w", vpcID, err)
	}

	return vpcFromSDK(result), nil
}

// ListSubnets lists all subnets, optionally filtered by VPC.
func (c *vpcClient) ListSubnets(ctx context.Context, vpcID string) ([]Subnet, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var allSubnets []Subnet
	var start *string

	for {
		listOpts := &vpcv1.ListSubnetsOptions{}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListSubnetsWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListSubnets: %w", err)
		}

		for i := range result.Subnets {
			s := &result.Subnets[i]
			// Filter by VPC if provided
			if vpcID != "" && s.VPC != nil && derefString(s.VPC.ID) != vpcID {
				continue
			}
			allSubnets = append(allSubnets, *subnetFromSDK(s))
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allSubnets, nil
}

func vpcFromSDK(v *vpcv1.VPC) *VPC {
	vpc := &VPC{
		ID:     derefString(v.ID),
		Name:   derefString(v.Name),
		Status: derefString(v.Status),
	}
	if v.DefaultSecurityGroup != nil {
		vpc.DefaultSGID = derefString(v.DefaultSecurityGroup.ID)
	}
	if v.DefaultNetworkACL != nil {
		vpc.DefaultACLID = derefString(v.DefaultNetworkACL.ID)
	}
	if v.ResourceGroup != nil {
		vpc.ResourceGroupID = derefString(v.ResourceGroup.ID)
	}
	if v.CreatedAt != nil {
		vpc.CreatedAt = v.CreatedAt.String()
	}
	if v.Dns != nil {
		vpc.DNSServers = dnsServersFromResolver(v.Dns.Resolver)
	}
	return vpc
}

// dnsServersFromResolver extracts the resolver addresses from a VPC's DNS
// resolver. The SDK models the resolver as an interface with several concrete
// shapes (system, manual, delegated), each carrying the same "servers" field,
// so decode generically rather than type-switching — that keeps working if the
// SDK grows another resolver type.
func dnsServersFromResolver(resolver vpcv1.VpcdnsResolverIntf) []string {
	if resolver == nil {
		return nil
	}
	raw, err := json.Marshal(resolver)
	if err != nil {
		return nil
	}
	var decoded struct {
		Servers []struct {
			Address string `json:"address"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil
	}
	servers := make([]string, 0, len(decoded.Servers))
	for _, s := range decoded.Servers {
		if s.Address != "" {
			servers = append(servers, s.Address)
		}
	}
	return servers
}
