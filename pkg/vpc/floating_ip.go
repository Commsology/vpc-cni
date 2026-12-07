package vpc

import (
	"context"
	"fmt"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// buildFloatingIPPrototype builds a FIP bound to a VNI target when VNIID is
// set, otherwise an unbound FIP in a zone.
func buildFloatingIPPrototype(opts CreateFloatingIPOptions, resourceGroupID string) vpcv1.FloatingIPPrototypeIntf {
	var rg vpcv1.ResourceGroupIdentityIntf
	if resourceGroupID != "" {
		rg = &vpcv1.ResourceGroupIdentityByID{ID: &resourceGroupID}
	}
	if opts.VNIID != "" {
		return &vpcv1.FloatingIPPrototypeFloatingIPByTarget{
			Name: &opts.Name,
			Target: &vpcv1.FloatingIPTargetPrototypeVirtualNetworkInterfaceIdentity{
				ID: &opts.VNIID,
			},
			ResourceGroup: rg,
		}
	}
	return &vpcv1.FloatingIPPrototypeFloatingIPByZone{
		Name:          &opts.Name,
		Zone:          &vpcv1.ZoneIdentityByName{Name: &opts.Zone},
		ResourceGroup: rg,
	}
}

// CreateFloatingIP creates a floating IP and optionally attaches it to a VNI.
func (c *vpcClient) CreateFloatingIP(ctx context.Context, opts CreateFloatingIPOptions) (*FloatingIP, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.CreateFloatingIPWithContext(ctx, &vpcv1.CreateFloatingIPOptions{
		FloatingIPPrototype: buildFloatingIPPrototype(opts, c.resourceGroupID),
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateFloatingIP: %w", err)
	}

	fip := fipFromSDK(result)

	// Tag for traceability and orphan GC
	if opts.ClusterID != "" || opts.OwnerKind != "" {
		c.tagResource(ctx, derefString(result.CRN), WithTenant(BuildTags(opts.ClusterID, "fip", opts.OwnerKind, opts.OwnerName), opts.Tenant))
	}

	return fip, nil
}

// GetFloatingIP retrieves a floating IP by ID.
func (c *vpcClient) GetFloatingIP(ctx context.Context, fipID string) (*FloatingIP, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.GetFloatingIPWithContext(ctx, &vpcv1.GetFloatingIPOptions{
		ID: &fipID,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API GetFloatingIP(%s): %w", fipID, err)
	}

	return fipFromSDK(result), nil
}

// UpdateFloatingIP binds or unbinds a floating IP. If opts.TargetID is non-empty
// the FIP is attached to that VNI; if empty the FIP is detached from any target.
func (c *vpcClient) UpdateFloatingIP(ctx context.Context, fipID string, opts UpdateFloatingIPOptions) (*FloatingIP, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	patch := &vpcv1.FloatingIPPatch{}
	if opts.TargetID != "" {
		patch.Target = &vpcv1.FloatingIPTargetPatchVirtualNetworkInterfaceIdentityVirtualNetworkInterfaceIdentityByID{
			ID: &opts.TargetID,
		}
	}
	// When TargetID is empty, patch.Target remains nil which tells the API to unbind

	patchMap, err := patch.AsPatch()
	if err != nil {
		return nil, fmt.Errorf("VPC API UpdateFloatingIP(%s) patch: %w", fipID, err)
	}
	// AsPatch omits nil fields; explicitly set target to nil for unbind
	if opts.TargetID == "" {
		patchMap["target"] = nil
	}

	result, _, err := c.service.UpdateFloatingIPWithContext(ctx, &vpcv1.UpdateFloatingIPOptions{
		ID:              &fipID,
		FloatingIPPatch: patchMap,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API UpdateFloatingIP(%s): %w", fipID, err)
	}

	return fipFromSDK(result), nil
}

// DeleteFloatingIP releases and deletes a floating IP.
func (c *vpcClient) DeleteFloatingIP(ctx context.Context, fipID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	_, err := c.service.DeleteFloatingIPWithContext(ctx, &vpcv1.DeleteFloatingIPOptions{
		ID: &fipID,
	})
	if err != nil {
		return fmt.Errorf("VPC API DeleteFloatingIP(%s): %w", fipID, err)
	}

	return nil
}

// ListFloatingIPs lists all floating IPs in the account. Used by the BFF for the Floating IPs tab.
func (c *vpcClient) ListFloatingIPs(ctx context.Context) ([]FloatingIP, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var allFIPs []FloatingIP
	var start *string

	for {
		listOpts := &vpcv1.ListFloatingIpsOptions{}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListFloatingIpsWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListFloatingIPs: %w", err)
		}

		for i := range result.FloatingIps {
			allFIPs = append(allFIPs, *fipFromSDK(&result.FloatingIps[i]))
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allFIPs, nil
}

func fipFromSDK(f *vpcv1.FloatingIP) *FloatingIP {
	fip := &FloatingIP{
		CRN:     derefString(f.CRN),
		ID:      derefString(f.ID),
		Name:    derefString(f.Name),
		Address: derefString(f.Address),
		Status:  derefString(f.Status),
	}
	if f.Zone != nil {
		fip.Zone = derefString(f.Zone.Name)
	}
	if f.Target != nil {
		switch t := f.Target.(type) {
		case *vpcv1.FloatingIPTarget:
			fip.Target = derefString(t.ID)
			fip.TargetName = derefString(t.Name)
		}
	}
	if f.CreatedAt != nil {
		fip.CreatedAt = f.CreatedAt.String()
	}
	return fip
}
