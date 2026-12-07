package vpc

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// buildVPNGatewayPrototype builds the create request for a route-mode or
// policy-mode VPN gateway in a subnet.
func buildVPNGatewayPrototype(opts CreateVPNGatewayOptions, resourceGroupID string) vpcv1.VPNGatewayPrototypeIntf {
	var rg vpcv1.ResourceGroupIdentityIntf
	if resourceGroupID != "" {
		rg = &vpcv1.ResourceGroupIdentityByID{ID: &resourceGroupID}
	}
	subnet := &vpcv1.SubnetIdentityByID{ID: &opts.SubnetID}
	mode := opts.Mode
	if mode == "policy" {
		return &vpcv1.VPNGatewayPrototypeVPNGatewayPolicyModePrototype{Name: &opts.Name, Subnet: subnet, Mode: &mode, ResourceGroup: rg}
	}
	mode = "route"
	return &vpcv1.VPNGatewayPrototypeVPNGatewayRouteModePrototype{Name: &opts.Name, Subnet: subnet, Mode: &mode, ResourceGroup: rg}
}

// isIPAddress says whether a peer address is an IP address rather than a host name.
func isIPAddress(s string) bool {
	_, err := netip.ParseAddr(s)
	return err == nil
}

// buildVPNConnectionPrototype builds the create request for a connection of the
// given gateway mode. A route-mode connection carries no CIDRs: routes decide what
// enters the tunnel. A policy-mode connection carries both CIDR lists.
func buildVPNConnectionPrototype(mode string, opts CreateVPNConnectionOptions) vpcv1.VPNGatewayConnectionPrototypeIntf {
	admin := opts.AdminStateUp
	if mode == "policy" {
		peer := vpcv1.VPNGatewayConnectionPolicyModePeerPrototypeIntf(&vpcv1.VPNGatewayConnectionPolicyModePeerPrototypeVPNGatewayConnectionPeerByFqdn{Fqdn: &opts.PeerAddress, CIDRs: opts.PeerCIDRs})
		if isIPAddress(opts.PeerAddress) {
			peer = &vpcv1.VPNGatewayConnectionPolicyModePeerPrototypeVPNGatewayConnectionPeerByAddress{Address: &opts.PeerAddress, CIDRs: opts.PeerCIDRs}
		}
		return &vpcv1.VPNGatewayConnectionPrototypeVPNGatewayConnectionPolicyModePrototype{
			Name: &opts.Name, Psk: &opts.PSK, AdminStateUp: &admin,
			Local: &vpcv1.VPNGatewayConnectionPolicyModeLocalPrototype{CIDRs: opts.LocalCIDRs},
			Peer:  peer,
		}
	}
	none := vpcv1.VPNGatewayConnectionPrototypeVPNGatewayConnectionStaticRouteModePrototypeRoutingProtocolNoneConst
	peer := vpcv1.VPNGatewayConnectionStaticRouteModePeerPrototypeIntf(&vpcv1.VPNGatewayConnectionStaticRouteModePeerPrototypeVPNGatewayConnectionPeerByFqdn{Fqdn: &opts.PeerAddress})
	if isIPAddress(opts.PeerAddress) {
		peer = &vpcv1.VPNGatewayConnectionStaticRouteModePeerPrototypeVPNGatewayConnectionPeerByAddress{Address: &opts.PeerAddress}
	}
	return &vpcv1.VPNGatewayConnectionPrototypeVPNGatewayConnectionStaticRouteModePrototype{
		Name: &opts.Name, Psk: &opts.PSK, AdminStateUp: &admin, RoutingProtocol: &none, Peer: peer,
	}
}

// vpnGatewayFromSDK reads a route-mode or policy-mode gateway.
func vpnGatewayFromSDK(g vpcv1.VPNGatewayIntf) VPNGateway {
	var (
		id, crn, name, mode, state *string
		subnet                     *vpcv1.SubnetReference
		members                    []vpcv1.VPNGatewayMember
	)
	switch v := g.(type) {
	case *vpcv1.VPNGateway:
		id, crn, name, mode, state, subnet, members = v.ID, v.CRN, v.Name, v.Mode, v.LifecycleState, v.Subnet, v.Members
	case *vpcv1.VPNGatewayRouteMode:
		id, crn, name, mode, state, subnet, members = v.ID, v.CRN, v.Name, v.Mode, v.LifecycleState, v.Subnet, v.Members
	case *vpcv1.VPNGatewayPolicyMode:
		id, crn, name, mode, state, subnet, members = v.ID, v.CRN, v.Name, v.Mode, v.LifecycleState, v.Subnet, v.Members
	default:
		return VPNGateway{}
	}
	out := VPNGateway{ID: derefString(id), CRN: derefString(crn), Name: derefString(name), Mode: derefString(mode), Status: derefString(state)}
	if subnet != nil {
		out.SubnetID = derefString(subnet.ID)
	}
	for _, m := range members {
		// IBM reports 0.0.0.0 for a member until its address is assigned.
		if m.PublicIP != nil && m.PublicIP.Address != nil && *m.PublicIP.Address != "0.0.0.0" {
			out.PublicIPs = append(out.PublicIPs, *m.PublicIP.Address)
		}
	}
	return out
}

// vpnConnectionFromSDK reads a route-mode or policy-mode connection.
func vpnConnectionFromSDK(c vpcv1.VPNGatewayConnectionIntf) VPNConnection {
	switch v := c.(type) {
	case *vpcv1.VPNGatewayConnection:
		return VPNConnection{ID: derefString(v.ID), Name: derefString(v.Name), Mode: derefString(v.Mode), Status: derefString(v.Status), AdminStateUp: v.AdminStateUp != nil && *v.AdminStateUp, PSK: derefString(v.Psk)}
	case *vpcv1.VPNGatewayConnectionRouteMode:
		return routeModeConnection(v.ID, v.Name, v.Mode, v.Status, v.Psk, v.AdminStateUp, v.Peer)
	case *vpcv1.VPNGatewayConnectionRouteModeVPNGatewayConnectionStaticRouteMode:
		return routeModeConnection(v.ID, v.Name, v.Mode, v.Status, v.Psk, v.AdminStateUp, v.Peer)
	case *vpcv1.VPNGatewayConnectionPolicyMode:
		out := VPNConnection{ID: derefString(v.ID), Name: derefString(v.Name), Mode: derefString(v.Mode), Status: derefString(v.Status), AdminStateUp: v.AdminStateUp != nil && *v.AdminStateUp, PSK: derefString(v.Psk)}
		if v.Local != nil {
			out.LocalCIDRs = v.Local.CIDRs
		}
		if peer, ok := v.Peer.(*vpcv1.VPNGatewayConnectionPolicyModePeer); ok && peer != nil {
			out.PeerCIDRs = peer.CIDRs
			out.PeerAddress = derefString(peer.Address)
			if out.PeerAddress == "" {
				out.PeerAddress = derefString(peer.Fqdn)
			}
		}
		return out
	}
	return VPNConnection{}
}

// routeModeConnection reads the fields a route-mode connection shares across its SDK shapes.
func routeModeConnection(id, name, mode, status, psk *string, admin *bool, peer vpcv1.VPNGatewayConnectionStaticRouteModePeerIntf) VPNConnection {
	out := VPNConnection{ID: derefString(id), Name: derefString(name), Mode: derefString(mode), Status: derefString(status), AdminStateUp: admin != nil && *admin, PSK: derefString(psk)}
	if p, ok := peer.(*vpcv1.VPNGatewayConnectionStaticRouteModePeer); ok && p != nil {
		out.PeerAddress = derefString(p.Address)
		if out.PeerAddress == "" {
			out.PeerAddress = derefString(p.Fqdn)
		}
	}
	return out
}

// CreateVPNGateway creates a VPN gateway in a subnet and tags it.
func (c *vpcClient) CreateVPNGateway(ctx context.Context, opts CreateVPNGatewayOptions) (*VPNGateway, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.CreateVPNGatewayWithContext(ctx, &vpcv1.CreateVPNGatewayOptions{
		VPNGatewayPrototype: buildVPNGatewayPrototype(opts, c.resourceGroupID),
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateVPNGateway: %w", err)
	}
	gw := vpnGatewayFromSDK(result)
	if opts.ClusterID != "" || opts.OwnerKind != "" {
		c.tagResource(ctx, gw.CRN, BuildTags(opts.ClusterID, "vpngw", opts.OwnerKind, opts.OwnerName))
	}
	return &gw, nil
}

// GetVPNGateway retrieves a VPN gateway by ID.
func (c *vpcClient) GetVPNGateway(ctx context.Context, gatewayID string) (*VPNGateway, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.GetVPNGatewayWithContext(ctx, &vpcv1.GetVPNGatewayOptions{ID: &gatewayID})
	if err != nil {
		return nil, fmt.Errorf("VPC API GetVPNGateway(%s): %w", gatewayID, err)
	}
	gw := vpnGatewayFromSDK(result)
	return &gw, nil
}

// ListVPNGateways lists the VPN gateways of the account's region.
func (c *vpcClient) ListVPNGateways(ctx context.Context) ([]VPNGateway, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	var all []VPNGateway
	var start *string
	for {
		result, _, err := c.service.ListVPNGatewaysWithContext(ctx, &vpcv1.ListVPNGatewaysOptions{Start: start})
		if err != nil {
			return nil, fmt.Errorf("VPC API ListVPNGateways: %w", err)
		}
		for _, g := range result.VPNGateways {
			all = append(all, vpnGatewayFromSDK(g))
		}
		if result.Next == nil || result.Next.Href == nil {
			break
		}
		if start = nextPageStart(result.Next.Href); start == nil {
			break
		}
	}
	return all, nil
}

// DeleteVPNGateway deletes a VPN gateway.
func (c *vpcClient) DeleteVPNGateway(ctx context.Context, gatewayID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	if _, err := c.service.DeleteVPNGatewayWithContext(ctx, &vpcv1.DeleteVPNGatewayOptions{ID: &gatewayID}); err != nil {
		return fmt.Errorf("VPC API DeleteVPNGateway(%s): %w", gatewayID, err)
	}
	return nil
}

// CreateVPNConnection creates a connection on a VPN gateway.
func (c *vpcClient) CreateVPNConnection(ctx context.Context, gatewayID string, opts CreateVPNConnectionOptions) (*VPNConnection, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.CreateVPNGatewayConnectionWithContext(ctx, &vpcv1.CreateVPNGatewayConnectionOptions{
		VPNGatewayID:                  &gatewayID,
		VPNGatewayConnectionPrototype: buildVPNConnectionPrototype(opts.Mode, opts),
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateVPNConnection(%s): %w", gatewayID, err)
	}
	conn := vpnConnectionFromSDK(result)
	return &conn, nil
}

// ListVPNConnections lists the connections of a VPN gateway.
func (c *vpcClient) ListVPNConnections(ctx context.Context, gatewayID string) ([]VPNConnection, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	result, _, err := c.service.ListVPNGatewayConnectionsWithContext(ctx, &vpcv1.ListVPNGatewayConnectionsOptions{VPNGatewayID: &gatewayID})
	if err != nil {
		return nil, fmt.Errorf("VPC API ListVPNConnections(%s): %w", gatewayID, err)
	}
	conns := make([]VPNConnection, 0, len(result.Connections))
	for _, conn := range result.Connections {
		conns = append(conns, vpnConnectionFromSDK(conn))
	}
	return conns, nil
}

// SetVPNConnectionAdminState brings a connection administratively up or down.
func (c *vpcClient) SetVPNConnectionAdminState(ctx context.Context, gatewayID, connectionID string, up bool) (*VPNConnection, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	patch, err := (&vpcv1.VPNGatewayConnectionPatch{AdminStateUp: &up}).AsPatch()
	if err != nil {
		return nil, fmt.Errorf("VPC API SetVPNConnectionAdminState(%s/%s): build patch: %w", gatewayID, connectionID, err)
	}
	result, _, err := c.service.UpdateVPNGatewayConnectionWithContext(ctx, &vpcv1.UpdateVPNGatewayConnectionOptions{
		VPNGatewayID: &gatewayID, ID: &connectionID, VPNGatewayConnectionPatch: patch,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API SetVPNConnectionAdminState(%s/%s): %w", gatewayID, connectionID, err)
	}
	conn := vpnConnectionFromSDK(result)
	return &conn, nil
}

// SetVPNConnectionPSK replaces the pre-shared key of a connection in place.
func (c *vpcClient) SetVPNConnectionPSK(ctx context.Context, gatewayID, connectionID, psk string) (*VPNConnection, error) {
	if err := c.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	defer c.limiter.Release()

	patch, err := (&vpcv1.VPNGatewayConnectionPatch{Psk: &psk}).AsPatch()
	if err != nil {
		return nil, fmt.Errorf("VPC API SetVPNConnectionPSK(%s/%s): build patch: %w", gatewayID, connectionID, err)
	}
	result, _, err := c.service.UpdateVPNGatewayConnectionWithContext(ctx, &vpcv1.UpdateVPNGatewayConnectionOptions{
		VPNGatewayID: &gatewayID, ID: &connectionID, VPNGatewayConnectionPatch: patch,
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API SetVPNConnectionPSK(%s/%s): %w", gatewayID, connectionID, err)
	}
	conn := vpnConnectionFromSDK(result)
	return &conn, nil
}

// DeleteVPNConnection deletes a connection from a VPN gateway.
func (c *vpcClient) DeleteVPNConnection(ctx context.Context, gatewayID, connectionID string) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()

	if _, err := c.service.DeleteVPNGatewayConnectionWithContext(ctx, &vpcv1.DeleteVPNGatewayConnectionOptions{VPNGatewayID: &gatewayID, ID: &connectionID}); err != nil {
		return fmt.Errorf("VPC API DeleteVPNConnection(%s/%s): %w", gatewayID, connectionID, err)
	}
	return nil
}
