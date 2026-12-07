package vpc

import (
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func TestBuildVPNGatewayPrototype_CarriesNameModeSubnetAndResourceGroup(t *testing.T) {
	route := buildVPNGatewayPrototype(CreateVPNGatewayOptions{Name: "gw", SubnetID: "sn-1", Mode: "route"}, "rg-1")
	r, ok := route.(*vpcv1.VPNGatewayPrototypeVPNGatewayRouteModePrototype)
	if !ok {
		t.Fatalf("route mode prototype is %T", route)
	}
	if *r.Name != "gw" || *r.Mode != "route" || *r.Subnet.(*vpcv1.SubnetIdentityByID).ID != "sn-1" {
		t.Errorf("route prototype = %+v", r)
	}
	if got := resourceGroupIDOf(t, r.ResourceGroup); got != "rg-1" {
		t.Errorf("resource group = %q", got)
	}

	policy := buildVPNGatewayPrototype(CreateVPNGatewayOptions{Name: "gw", SubnetID: "sn-1", Mode: "policy"}, "")
	p, ok := policy.(*vpcv1.VPNGatewayPrototypeVPNGatewayPolicyModePrototype)
	if !ok {
		t.Fatalf("policy mode prototype is %T", policy)
	}
	if *p.Mode != "policy" || p.ResourceGroup != nil {
		t.Errorf("policy prototype = %+v", p)
	}
}

func TestBuildVPNConnectionPrototype_RouteMode(t *testing.T) {
	proto := buildVPNConnectionPrototype("route", CreateVPNConnectionOptions{Name: "c1", PeerAddress: "203.0.113.5", PSK: "secret", AdminStateUp: true})
	c, ok := proto.(*vpcv1.VPNGatewayConnectionPrototypeVPNGatewayConnectionStaticRouteModePrototype)
	if !ok {
		t.Fatalf("route prototype is %T", proto)
	}
	peer, ok := c.Peer.(*vpcv1.VPNGatewayConnectionStaticRouteModePeerPrototypeVPNGatewayConnectionPeerByAddress)
	if !ok || *peer.Address != "203.0.113.5" {
		t.Errorf("peer = %#v", c.Peer)
	}
	if *c.Name != "c1" || *c.Psk != "secret" || !*c.AdminStateUp || *c.RoutingProtocol != "none" {
		t.Errorf("connection = name %v admin %v proto %v", *c.Name, *c.AdminStateUp, *c.RoutingProtocol)
	}
	if c.Local != nil {
		t.Error("route mode sends no local CIDRs")
	}
}

func TestBuildVPNConnectionPrototype_RoutePeerByNameUsesFqdn(t *testing.T) {
	proto := buildVPNConnectionPrototype("route", CreateVPNConnectionOptions{Name: "c1", PeerAddress: "vpn.example.com", PSK: "s"})
	c := proto.(*vpcv1.VPNGatewayConnectionPrototypeVPNGatewayConnectionStaticRouteModePrototype)
	peer, ok := c.Peer.(*vpcv1.VPNGatewayConnectionStaticRouteModePeerPrototypeVPNGatewayConnectionPeerByFqdn)
	if !ok || *peer.Fqdn != "vpn.example.com" {
		t.Errorf("peer = %#v", c.Peer)
	}
}

func TestBuildVPNConnectionPrototype_PolicyModeSendsBothCIDRLists(t *testing.T) {
	proto := buildVPNConnectionPrototype("policy", CreateVPNConnectionOptions{
		Name: "c1", PeerAddress: "203.0.113.5", PSK: "secret", AdminStateUp: false,
		LocalCIDRs: []string{"10.1.0.0/24"}, PeerCIDRs: []string{"192.168.0.0/24", "192.168.1.0/24"},
	})
	c, ok := proto.(*vpcv1.VPNGatewayConnectionPrototypeVPNGatewayConnectionPolicyModePrototype)
	if !ok {
		t.Fatalf("policy prototype is %T", proto)
	}
	if len(c.Local.CIDRs) != 1 || c.Local.CIDRs[0] != "10.1.0.0/24" {
		t.Errorf("local = %v", c.Local.CIDRs)
	}
	peer := c.Peer.(*vpcv1.VPNGatewayConnectionPolicyModePeerPrototypeVPNGatewayConnectionPeerByAddress)
	if len(peer.CIDRs) != 2 || *peer.Address != "203.0.113.5" {
		t.Errorf("peer = %+v", peer)
	}
	if *c.AdminStateUp {
		t.Error("admin state must follow the option")
	}
}

func TestVPNGatewayFromSDK_ReadsPublicIPsAndStatus(t *testing.T) {
	gw := &vpcv1.VPNGateway{
		ID: core.StringPtr("gw-1"), CRN: core.StringPtr("crn:gw"), Name: core.StringPtr("n"), Mode: core.StringPtr("route"),
		LifecycleState: core.StringPtr("stable"),
		Subnet:         &vpcv1.SubnetReference{ID: core.StringPtr("sn-1")},
		Members: []vpcv1.VPNGatewayMember{
			{PublicIP: &vpcv1.IP{Address: core.StringPtr("1.2.3.4")}},
			{PublicIP: &vpcv1.IP{Address: core.StringPtr("1.2.3.5")}},
		},
	}
	got := vpnGatewayFromSDK(gw)
	if got.ID != "gw-1" || got.Mode != "route" || got.Status != "stable" || got.SubnetID != "sn-1" || got.CRN != "crn:gw" {
		t.Errorf("gateway = %+v", got)
	}
	if len(got.PublicIPs) != 2 || got.PublicIPs[0] != "1.2.3.4" {
		t.Errorf("public IPs = %v", got.PublicIPs)
	}
}

func TestVPNGatewayFromSDK_SkipsThePlaceholderAddressOfAPendingGateway(t *testing.T) {
	gw := &vpcv1.VPNGateway{
		ID: core.StringPtr("gw-1"), Name: core.StringPtr("n"), Mode: core.StringPtr("route"), LifecycleState: core.StringPtr("pending"),
		Members: []vpcv1.VPNGatewayMember{
			{PublicIP: &vpcv1.IP{Address: core.StringPtr("0.0.0.0")}},
			{PublicIP: &vpcv1.IP{Address: core.StringPtr("1.2.3.5")}},
		},
	}
	got := vpnGatewayFromSDK(gw)
	if len(got.PublicIPs) != 1 || got.PublicIPs[0] != "1.2.3.5" {
		t.Errorf("IBM reports 0.0.0.0 until an address is assigned; want only the real one, got %v", got.PublicIPs)
	}
}

func TestVPNConnectionFromSDK_ReadsStatusAndAdminState(t *testing.T) {
	c := &vpcv1.VPNGatewayConnection{
		ID: core.StringPtr("c-1"), Name: core.StringPtr("n"), Status: core.StringPtr("up"), AdminStateUp: core.BoolPtr(true), Mode: core.StringPtr("route"),
	}
	got := vpnConnectionFromSDK(c)
	if got.ID != "c-1" || got.Status != "up" || !got.AdminStateUp || got.Mode != "route" {
		t.Errorf("connection = %+v", got)
	}
}

func TestVPNConnectionFromSDK_ReadsThePSKInEveryShape(t *testing.T) {
	cases := map[string]vpcv1.VPNGatewayConnectionIntf{
		"generic":      &vpcv1.VPNGatewayConnection{ID: core.StringPtr("c"), Psk: core.StringPtr("the-key")},
		"route mode":   &vpcv1.VPNGatewayConnectionRouteMode{ID: core.StringPtr("c"), Psk: core.StringPtr("the-key")},
		"static route": &vpcv1.VPNGatewayConnectionRouteModeVPNGatewayConnectionStaticRouteMode{ID: core.StringPtr("c"), Psk: core.StringPtr("the-key")},
		"policy mode":  &vpcv1.VPNGatewayConnectionPolicyMode{ID: core.StringPtr("c"), Psk: core.StringPtr("the-key")},
	}
	for name, c := range cases {
		if got := vpnConnectionFromSDK(c); got.PSK != "the-key" {
			t.Errorf("%s: PSK = %q, want the-key", name, got.PSK)
		}
	}
}

func TestBuildRouteNextHop(t *testing.T) {
	ip := buildRouteNextHop(CreateRouteOptions{Action: "deliver", NextHopIP: "10.0.0.5", NextHopVPNConnectionID: "c-1"})
	if h, ok := ip.(*vpcv1.RouteNextHopPrototypeRouteNextHopIP); !ok || *h.Address != "10.0.0.5" {
		t.Errorf("an IP next hop wins: %#v", ip)
	}
	vpn := buildRouteNextHop(CreateRouteOptions{Action: "deliver", NextHopVPNConnectionID: "c-1"})
	h, ok := vpn.(*vpcv1.RouteNextHopPrototypeVPNGatewayConnectionIdentityVPNGatewayConnectionIdentityByID)
	if !ok || *h.ID != "c-1" {
		t.Errorf("VPN next hop = %#v", vpn)
	}
	if buildRouteNextHop(CreateRouteOptions{Action: "drop", NextHopVPNConnectionID: "c-1"}) != nil {
		t.Error("only a deliver action has a next hop")
	}
	if buildRouteNextHop(CreateRouteOptions{Action: "deliver"}) != nil {
		t.Error("no next hop given, none built")
	}
}
