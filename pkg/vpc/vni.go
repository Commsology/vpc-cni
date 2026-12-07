package vpc

import (
	"context"
	"fmt"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// buildPrimaryIPPrototype returns a primary-IP prototype. When requestedIP is
// non-empty the reserved IP is created at that address; otherwise the VPC API
// auto-allocates from the subnet.
func buildPrimaryIPPrototype(requestedIP string) *vpcv1.VirtualNetworkInterfacePrimaryIPPrototype {
	p := &vpcv1.VirtualNetworkInterfacePrimaryIPPrototype{
		AutoDelete: core.BoolPtr(true),
	}
	if requestedIP != "" {
		p.Address = &requestedIP
	}
	return p
}

// CreateVNI creates a floating Virtual Network Interface.
// CRITICAL settings:
//   - auto_delete: false
//   - allow_ip_spoofing: true
//   - enable_infrastructure_nat: configurable (default true; gateway VNIs use false)
// normalizeSpoofing resolves the VPC API rule that IP spoofing is only valid
// when infrastructure NAT is enabled. It is the single source of truth for the
// spoofing/NAT relationship; CreateVNI applies it so callers pass spec values
// as-is instead of duplicating the derivation.
func normalizeSpoofing(allowSpoofing, enableInfraNat bool) bool {
	return allowSpoofing && enableInfraNat
}

func (c *vpcClient) CreateVNI(ctx context.Context, opts CreateVNIOptions) (*VNI, error) {
	// Resolve defaults and enforce VPC API constraint before acquiring the
	// rate limiter so that a zero-value client can be used in unit tests.
	enableInfraNat := true
	if opts.EnableInfrastructureNat != nil {
		enableInfraNat = *opts.EnableInfrastructureNat
	}
	allowSpoofing := true
	if opts.AllowIPSpoofing != nil {
		allowSpoofing = *opts.AllowIPSpoofing
	}
	// The VPC API rejects allow_ip_spoofing=true when enable_infrastructure_nat
	// is false. Normalize here so this is the single authority for the rule and
	// callers (both reconciler modes) can pass spec values through unchanged.
	allowSpoofing = normalizeSpoofing(allowSpoofing, enableInfraNat)

	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	createOpts := &vpcv1.CreateVirtualNetworkInterfaceOptions{
		Name:                    &opts.Name,
		Subnet:                  &vpcv1.SubnetIdentityByID{ID: &opts.SubnetID},
		AllowIPSpoofing:         core.BoolPtr(allowSpoofing),
		EnableInfrastructureNat: core.BoolPtr(enableInfraNat),
		AutoDelete:              core.BoolPtr(false),
		PrimaryIP:               buildPrimaryIPPrototype(opts.RequestedIP),
	}

	// Build security group list
	if len(opts.SecurityGroupIDs) > 0 {
		sgIdentities := make([]vpcv1.SecurityGroupIdentityIntf, len(opts.SecurityGroupIDs))
		for i, sgID := range opts.SecurityGroupIDs {
			id := sgID
			sgIdentities[i] = &vpcv1.SecurityGroupIdentityByID{ID: &id}
		}
		createOpts.SecurityGroups = sgIdentities
	}

	if c.resourceGroupID != "" {
		createOpts.ResourceGroup = &vpcv1.ResourceGroupIdentityByID{ID: &c.resourceGroupID}
	}

	result, _, err := c.service.CreateVirtualNetworkInterfaceWithContext(ctx, createOpts)
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateVNI: %w", err)
	}

	// Tag for idempotency and orphan GC
	ownerKind := opts.OwnerKind
	ownerName := opts.OwnerName
	if ownerKind == "" && opts.VMName != "" {
		ownerKind = "vm"
		ownerName = opts.VMName
	}
	if opts.ClusterID != "" || ownerKind != "" {
		tags := WithTenant(BuildTags(opts.ClusterID, "vni", ownerKind, ownerName), opts.Tenant)
		// Preserve legacy namespace/vm tags for orphan GC backward compatibility
		if opts.Namespace != "" {
			tags = append(tags, fmt.Sprintf("rovs-ns:%s", opts.Namespace))
		}
		if opts.VMName != "" {
			tags = append(tags, fmt.Sprintf("rovs-vm:%s", opts.VMName))
		}
		c.tagResource(ctx, derefString(result.CRN), tags)
	}

	vni := vniFromSDK(result)

	// The VPC API may silently ignore the name field for VNIs, returning a
	// random-word name. If that happens, PATCH the VNI to set our expected name.
	if vni.Name != opts.Name {
		renamed, err := c.UpdateVNI(ctx, vni.ID, opts.Name)
		if err != nil {
			// Non-fatal: the VNI was created, just with the wrong name.
			// The VM reconciler drift check will retry the rename.
			fmt.Printf("WARN: VNI %s created with name %q instead of %q, rename failed: %v\n", vni.ID, vni.Name, opts.Name, err)
		} else {
			vni = renamed
		}
	}

	return vni, nil
}

// UpdateVNI renames a VNI by PATCHing its name field.
// Used to fix VNIs that the VPC API created with random-word names.
func (c *vpcClient) UpdateVNI(ctx context.Context, vniID, name string) (*VNI, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	patch := map[string]interface{}{
		"name": name,
	}

	result, _, err := c.service.UpdateVirtualNetworkInterfaceWithContext(ctx,
		c.service.NewUpdateVirtualNetworkInterfaceOptions(vniID, patch))
	if err != nil {
		return nil, fmt.Errorf("VPC API UpdateVNI(%s): %w", vniID, err)
	}

	return vniFromSDK(result), nil
}

// AttachVNISecurityGroup makes the VNI a target of the group. A VNI can gain
// groups after it is created.
func (c *vpcClient) AttachVNISecurityGroup(ctx context.Context, vniID, sgID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	_, _, err := c.service.CreateSecurityGroupTargetBindingWithContext(ctx,
		&vpcv1.CreateSecurityGroupTargetBindingOptions{SecurityGroupID: &sgID, ID: &vniID})
	if err != nil {
		return fmt.Errorf("VPC API CreateSecurityGroupTargetBinding(%s, %s): %w", sgID, vniID, err)
	}
	return nil
}

// DetachVNISecurityGroup removes the VNI from the group's targets.
func (c *vpcClient) DetachVNISecurityGroup(ctx context.Context, vniID, sgID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	_, err := c.service.DeleteSecurityGroupTargetBindingWithContext(ctx,
		&vpcv1.DeleteSecurityGroupTargetBindingOptions{SecurityGroupID: &sgID, ID: &vniID})
	if err != nil {
		return fmt.Errorf("VPC API DeleteSecurityGroupTargetBinding(%s, %s): %w", sgID, vniID, err)
	}
	return nil
}

// GetVNI retrieves a VNI by ID. Used for drift detection.
func (c *vpcClient) GetVNI(ctx context.Context, vniID string) (*VNI, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.GetVirtualNetworkInterfaceWithContext(ctx, &vpcv1.GetVirtualNetworkInterfaceOptions{
		ID: &vniID,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API GetVNI(%s): %w", vniID, err)
	}

	return vniFromSDK(result), nil
}

// GetVNIByName finds a VNI by exact name. Returns nil if not found or if the
// VNI is being deleted (treat as absent for idempotency purposes).
// Used by the VNI reconciler to adopt an existing VNI when the status update
// failed after a successful CreateVNI call (prevents "name not unique" errors
// on retry).
func (c *vpcClient) GetVNIByName(ctx context.Context, name string) (*VNI, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var start *string
	for {
		listOpts := &vpcv1.ListVirtualNetworkInterfacesOptions{}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListVirtualNetworkInterfacesWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API GetVNIByName(%s): %w", name, err)
		}

		for i := range result.VirtualNetworkInterfaces {
			v := &result.VirtualNetworkInterfaces[i]
			if derefString(v.Name) == name {
				state := derefString(v.LifecycleState)
				if state == "deleting" || state == "deleting_failed" {
					return nil, nil
				}
				return vniFromSDK(v), nil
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
	return nil, nil
}

// DeleteVNI deletes a VNI.
func (c *vpcClient) DeleteVNI(ctx context.Context, vniID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	_, _, err := c.service.DeleteVirtualNetworkInterfacesWithContext(ctx, &vpcv1.DeleteVirtualNetworkInterfacesOptions{
		ID: &vniID,
	})
	if err != nil {
		return fmt.Errorf("VPC API DeleteVNI(%s): %w", vniID, err)
	}

	return nil
}

// ListVNIsByTag finds VNIs tagged with the given cluster/namespace/vm identifiers.
// Used by the webhook for idempotency and by orphan GC for cleanup.
func (c *vpcClient) ListVNIsByTag(ctx context.Context, clusterID, namespace, vmName string) ([]VNI, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	// List all VNIs and filter by name convention: "rovs-{clusterID}-{namespace}-{vmName}"
	var allVNIs []VNI
	var start *string

	for {
		listOpts := &vpcv1.ListVirtualNetworkInterfacesOptions{}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListVirtualNetworkInterfacesWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListVNIs: %w", err)
		}

		for i := range result.VirtualNetworkInterfaces {
			vni := &result.VirtualNetworkInterfaces[i]
			name := derefString(vni.Name)

			// Match by name convention
			expectedPrefix := fmt.Sprintf("rovs-%s", clusterID)
			if clusterID != "" && len(name) < len(expectedPrefix) {
				continue
			}
			if clusterID != "" && name[:len(expectedPrefix)] != expectedPrefix {
				continue
			}
			if namespace != "" && vmName != "" {
				expected := fmt.Sprintf("rovs-%s-%s-%s", clusterID, namespace, vmName)
				if name != expected {
					continue
				}
			}

			allVNIs = append(allVNIs, *vniFromSDK(vni))
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allVNIs, nil
}

// ListVNIs lists all VNIs in the account. Used by the BFF for the VNIs tab.
func (c *vpcClient) ListVNIs(ctx context.Context) ([]VNI, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var allVNIs []VNI
	var start *string

	for {
		listOpts := &vpcv1.ListVirtualNetworkInterfacesOptions{}
		if start != nil {
			listOpts.Start = start
		}

		result, _, err := c.service.ListVirtualNetworkInterfacesWithContext(ctx, listOpts)
		if err != nil {
			return nil, fmt.Errorf("VPC API ListVNIs: %w", err)
		}

		for i := range result.VirtualNetworkInterfaces {
			allVNIs = append(allVNIs, *vniFromSDK(&result.VirtualNetworkInterfaces[i]))
		}

		if result.Next == nil || result.Next.Href == nil {
			break
		}
		start = nextPageStart(result.Next.Href)
		if start == nil {
			break
		}
	}

	return allVNIs, nil
}

func vniFromSDK(v *vpcv1.VirtualNetworkInterface) *VNI {
	vni := &VNI{
		CRN:                     derefString(v.CRN),
		ID:                      derefString(v.ID),
		Name:                    derefString(v.Name),
		MACAddress:              derefString(v.MacAddress),
		AllowIPSpoofing:         v.AllowIPSpoofing != nil && *v.AllowIPSpoofing,
		EnableInfrastructureNat: v.EnableInfrastructureNat != nil && *v.EnableInfrastructureNat,
		Status:                  derefString(v.LifecycleState),
	}
	if v.PrimaryIP != nil {
		vni.PrimaryIP = ReservedIP{
			ID:      derefString(v.PrimaryIP.ID),
			Address: derefString(v.PrimaryIP.Address),
		}
	}
	if v.Subnet != nil {
		vni.SubnetID = derefString(v.Subnet.ID)
		vni.SubnetName = derefString(v.Subnet.Name)
	}
	for i := range v.SecurityGroups {
		if id := derefString(v.SecurityGroups[i].ID); id != "" {
			vni.SecurityGroupIDs = append(vni.SecurityGroupIDs, id)
		}
	}
	if v.CreatedAt != nil {
		vni.CreatedAt = v.CreatedAt.String()
	}
	return vni
}
