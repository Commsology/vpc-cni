package vpc

import (
	"context"
	"fmt"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// CreateVLANAttachment creates a VLAN interface on a bare metal server's PCI interface.
func (c *vpcClient) CreateVLANAttachment(ctx context.Context, opts CreateVLANAttachmentOptions) (*VLANAttachment, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	vlanID := opts.VLANID
	// nil means "caller does not care" and keeps the historical default.
	allowToFloat := true
	if opts.AllowToFloat != nil {
		allowToFloat = *opts.AllowToFloat
	}

	createOpts := &vpcv1.CreateBareMetalServerNetworkAttachmentOptions{
		BareMetalServerID: &opts.BMServerID,
		BareMetalServerNetworkAttachmentPrototype: &vpcv1.BareMetalServerNetworkAttachmentPrototypeBareMetalServerNetworkAttachmentByVlanPrototype{
			Name:                    &opts.Name,
			InterfaceType:           core.StringPtr("vlan"),
			Vlan:                    &vlanID,
			AllowToFloat:            &allowToFloat,
			VirtualNetworkInterface: buildVLANAttachmentVNIPrototype(opts, c.resourceGroupID),
		},
	}

	result, _, err := c.service.CreateBareMetalServerNetworkAttachmentWithContext(ctx, createOpts)
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateVLANAttachment: %w", err)
	}

	return vlanAttachmentFromSDKIntf(result, opts.BMServerID), nil
}

// buildVLANAttachmentVNIPrototype builds the inline VNI for a shared VLAN
// attachment.
func buildVLANAttachmentVNIPrototype(opts CreateVLANAttachmentOptions, resourceGroupID string) *vpcv1.BareMetalServerNetworkAttachmentPrototypeVirtualNetworkInterface {
	allowIPSpoofing := false
	enableInfraNat := false
	vniProto := &vpcv1.BareMetalServerNetworkAttachmentPrototypeVirtualNetworkInterface{
		Subnet:                  &vpcv1.SubnetIdentityByID{ID: &opts.SubnetID},
		AllowIPSpoofing:         &allowIPSpoofing,
		EnableInfrastructureNat: &enableInfraNat,
	}
	if resourceGroupID != "" {
		vniProto.ResourceGroup = &vpcv1.ResourceGroupIdentityByID{ID: &resourceGroupID}
	}
	return vniProto
}

// buildVMAttachmentVNIPrototype builds the inline, auto-deleting VNI for a
// per-VM VLAN attachment.
func buildVMAttachmentVNIPrototype(opts CreateVMAttachmentOptions, resourceGroupID string) *vpcv1.BareMetalServerNetworkAttachmentPrototypeVirtualNetworkInterface {
	allowIPSpoofing := true
	enableInfraNat := true
	autoDelete := true

	sgIdentities := make([]vpcv1.SecurityGroupIdentityIntf, 0, len(opts.SecurityGroupIDs))
	for _, sgID := range opts.SecurityGroupIDs {
		id := sgID
		sgIdentities = append(sgIdentities, &vpcv1.SecurityGroupIdentityByID{ID: &id})
	}

	vniProto := &vpcv1.BareMetalServerNetworkAttachmentPrototypeVirtualNetworkInterface{
		Name:                    &opts.VNIName,
		Subnet:                  &vpcv1.SubnetIdentityByID{ID: &opts.SubnetID},
		AllowIPSpoofing:         &allowIPSpoofing,
		EnableInfrastructureNat: &enableInfraNat,
		AutoDelete:              &autoDelete,
	}
	if len(sgIdentities) > 0 {
		vniProto.SecurityGroups = sgIdentities
	}
	if resourceGroupID != "" {
		vniProto.ResourceGroup = &vpcv1.ResourceGroupIdentityByID{ID: &resourceGroupID}
	}
	return vniProto
}

// CreateVMAttachment creates a per-VM VLAN attachment with an inline VNI on a
// bare metal server. The VNI is created as part of the attachment (one API call),
// then GetVNI fetches MAC + primary IP with polling until ready.
// The inline VNI has auto_delete: true so deleting the attachment cleans up the VNI.
func (c *vpcClient) CreateVMAttachment(ctx context.Context, opts CreateVMAttachmentOptions) (*VMAttachmentResult, error) {
	attachmentID, vniID, err := c.createVMAttachmentAPI(ctx, opts)
	if err != nil {
		return nil, err
	}

	// Poll GetVNI until MAC and primary IP are populated (up to 30s).
	// GetVNI handles its own rate limiting.
	for i := 0; i < 30; i++ {
		vni, err := c.GetVNI(ctx, vniID)
		if err == nil && vni.MACAddress != "" && vni.PrimaryIP.Address != "" && vni.PrimaryIP.Address != "0.0.0.0" {
			return &VMAttachmentResult{
				AttachmentID: attachmentID,
				BMServerID:   opts.BMServerID,
				VNI:          *vni,
			}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}
	return nil, fmt.Errorf("VNI %s did not become ready within 30s after VM attachment creation", vniID)
}

// createVMAttachmentAPI performs the VPC API call to create the VLAN attachment
// with inline VNI and returns the attachment ID and VNI ID.
func (c *vpcClient) createVMAttachmentAPI(ctx context.Context, opts CreateVMAttachmentOptions) (string, string, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return "", "", err
	}
	defer c.limiter.Release()

	vlanID := opts.VLANID
	allowToFloat := true
	vniProto := buildVMAttachmentVNIPrototype(opts, c.resourceGroupID)

	createOpts := &vpcv1.CreateBareMetalServerNetworkAttachmentOptions{
		BareMetalServerID: &opts.BMServerID,
		BareMetalServerNetworkAttachmentPrototype: &vpcv1.BareMetalServerNetworkAttachmentPrototypeBareMetalServerNetworkAttachmentByVlanPrototype{
			Name:                    &opts.Name,
			InterfaceType:           core.StringPtr("vlan"),
			Vlan:                    &vlanID,
			AllowToFloat:            &allowToFloat,
			VirtualNetworkInterface: vniProto,
		},
	}

	result, _, err := c.service.CreateBareMetalServerNetworkAttachmentWithContext(ctx, createOpts)
	if err != nil {
		return "", "", fmt.Errorf("VPC API CreateVMAttachment: %w", err)
	}

	att, ok := result.(*vpcv1.BareMetalServerNetworkAttachment)
	if !ok || att == nil {
		return "", "", fmt.Errorf("VPC API CreateVMAttachment: unexpected response type")
	}

	attachmentID := derefString(att.ID)

	vniID := ""
	if att.VirtualNetworkInterface != nil {
		vniID = derefString(att.VirtualNetworkInterface.ID)
	}
	if vniID == "" {
		return "", "", fmt.Errorf("VPC API CreateVMAttachment: no VNI ID in response")
	}

	return attachmentID, vniID, nil
}

// CreateVLANAttachmentForExistingVNI creates a VLAN attachment on a bare metal server
// that references a pre-existing VNI by ID rather than creating a new inline VNI.
// Used when a network admin has pre-reserved a VNI for a VM.
func (c *vpcClient) CreateVLANAttachmentForExistingVNI(ctx context.Context, opts CreateVLANAttachmentForExistingVNIOptions) (*VMAttachmentResult, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	vlanID := opts.VLANID
	allowToFloat := true

	createOpts := &vpcv1.CreateBareMetalServerNetworkAttachmentOptions{
		BareMetalServerID: &opts.BMServerID,
		BareMetalServerNetworkAttachmentPrototype: &vpcv1.BareMetalServerNetworkAttachmentPrototypeBareMetalServerNetworkAttachmentByVlanPrototype{
			Name:          &opts.Name,
			InterfaceType: core.StringPtr("vlan"),
			Vlan:          &vlanID,
			AllowToFloat:  &allowToFloat,
			VirtualNetworkInterface: &vpcv1.BareMetalServerNetworkAttachmentPrototypeVirtualNetworkInterfaceVirtualNetworkInterfaceIdentityVirtualNetworkInterfaceIdentityByID{
				ID: &opts.VNIID,
			},
		},
	}

	result, _, err := c.service.CreateBareMetalServerNetworkAttachmentWithContext(ctx, createOpts)
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateVLANAttachmentForExistingVNI: %w", err)
	}

	att, ok := result.(*vpcv1.BareMetalServerNetworkAttachment)
	if !ok || att == nil {
		return nil, fmt.Errorf("VPC API CreateVLANAttachmentForExistingVNI: unexpected response type")
	}

	return &VMAttachmentResult{
		AttachmentID: derefString(att.ID),
		BMServerID:   opts.BMServerID,
		VNI:          VNI{ID: opts.VNIID},
	}, nil
}

// DeleteVLANAttachment removes a VLAN interface from a bare metal server.
func (c *vpcClient) DeleteVLANAttachment(ctx context.Context, bmServerID, attachmentID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	resp, err := c.service.DeleteBareMetalServerNetworkAttachmentWithContext(ctx, &vpcv1.DeleteBareMetalServerNetworkAttachmentOptions{
		BareMetalServerID: &bmServerID,
		ID:                &attachmentID,
	})
	if err != nil {
		// Treat 404 as success — the attachment was already deleted out-of-band.
		if resp != nil && resp.StatusCode == 404 {
			return nil
		}
		// Also match common "not found" error text patterns from the VPC API.
		if IsNotFoundError(err) {
			return nil
		}
		return fmt.Errorf("VPC API DeleteVLANAttachment(%s/%s): %w", bmServerID, attachmentID, err)
	}

	return nil
}

// ListVLANAttachments lists all network attachments on a bare metal server.
func (c *vpcClient) ListVLANAttachments(ctx context.Context, bmServerID string) ([]VLANAttachment, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var attachments []VLANAttachment
	var start *string
	for {
		result, _, err := c.service.ListBareMetalServerNetworkAttachmentsWithContext(ctx, &vpcv1.ListBareMetalServerNetworkAttachmentsOptions{
			BareMetalServerID: &bmServerID,
			Start:             start,
		})
		if err != nil {
			return nil, fmt.Errorf("VPC API ListVLANAttachments(%s): %w", bmServerID, err)
		}

		for _, attIntf := range result.NetworkAttachments {
			att := vlanAttachmentFromSDKIntf(attIntf, bmServerID)
			if att != nil {
				attachments = append(attachments, *att)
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

	return attachments, nil
}

// EnsurePCIAllowedVLAN ensures the given VLAN ID is in the allowed_vlans list of a
// PCI network attachment on the bare metal server. If no PCI attachment allows the
// VLAN, it picks the first PCI attachment found (preferring secondary) and adds it.
func (c *vpcClient) EnsurePCIAllowedVLAN(ctx context.Context, bmServerID string, vlanID int64) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	result, _, err := c.service.ListBareMetalServerNetworkAttachmentsWithContext(ctx, &vpcv1.ListBareMetalServerNetworkAttachmentsOptions{
		BareMetalServerID: &bmServerID,
	})
	if err != nil {
		return fmt.Errorf("VPC API ListBareMetalServerNetworkAttachments: %w", err)
	}

	// Find PCI attachments and check if any already allows this VLAN.
	type pciInfo struct {
		id           string
		isPrimary    bool
		allowedVlans []int64
	}
	var pciAttachments []pciInfo

	for _, attIntf := range result.NetworkAttachments {
		att, ok := attIntf.(*vpcv1.BareMetalServerNetworkAttachment)
		if !ok || att.InterfaceType == nil || *att.InterfaceType != "pci" {
			continue
		}
		pi := pciInfo{
			id:           derefString(att.ID),
			isPrimary:    att.Type != nil && *att.Type == "primary",
			allowedVlans: att.AllowedVlans,
		}
		// Check if VLAN already allowed
		for _, v := range pi.allowedVlans {
			if v == vlanID {
				return nil // Already allowed, nothing to do
			}
		}
		pciAttachments = append(pciAttachments, pi)
	}

	if len(pciAttachments) == 0 {
		return fmt.Errorf("no PCI network attachment found on bare metal server %s", bmServerID)
	}

	// Prefer a secondary PCI attachment over primary
	target := pciAttachments[0]
	for _, pi := range pciAttachments {
		if !pi.isPrimary {
			target = pi
			break
		}
	}

	// Build new allowed VLANs list (existing + new)
	newAllowed := append(target.allowedVlans, vlanID)

	patch := &vpcv1.BareMetalServerNetworkAttachmentPatch{
		AllowedVlans: newAllowed,
	}
	patchMap, err := patch.AsPatch()
	if err != nil {
		return fmt.Errorf("failed to build PCI attachment patch: %w", err)
	}

	_, _, err = c.service.UpdateBareMetalServerNetworkAttachmentWithContext(ctx, &vpcv1.UpdateBareMetalServerNetworkAttachmentOptions{
		BareMetalServerID:                     &bmServerID,
		ID:                                    &target.id,
		BareMetalServerNetworkAttachmentPatch: patchMap,
	})
	if err != nil {
		return fmt.Errorf("VPC API UpdateBareMetalServerNetworkAttachment (add VLAN %d): %w", vlanID, err)
	}

	return nil
}

func vlanAttachmentFromSDKIntf(attIntf vpcv1.BareMetalServerNetworkAttachmentIntf, bmServerID string) *VLANAttachment {
	if attIntf == nil {
		return nil
	}

	switch att := attIntf.(type) {
	case *vpcv1.BareMetalServerNetworkAttachment:
		// Only include VLAN types
		if att.InterfaceType != nil && *att.InterfaceType != "vlan" {
			return nil
		}
		va := &VLANAttachment{
			ID:         derefString(att.ID),
			Name:       derefString(att.Name),
			BMServerID: bmServerID,
		}
		if att.Vlan != nil {
			va.VLANID = *att.Vlan
		}
		return va
	}

	return nil
}
