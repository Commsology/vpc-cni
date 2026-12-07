package handler

import "testing"

func tptr(b bool) *bool { return &b }

func servicesFixture(dhcp, dns bool, dhcpOverride, dnsOverride map[string]*bool) (*ClusterSnapshot, NetworkInfo) {
	n := NetworkInfo{Key: "cudn/l2", Name: "l2"}
	return &ClusterSnapshot{Gateways: []GatewayInfo{{
		Namespace: "ns", Name: "gw", NetworkKeys: []string{"cudn/l2"},
		DHCPEnabled: dhcp, DNSEnabled: dns, NetworkDHCP: dhcpOverride, NetworkDNS: dnsOverride,
	}}}, n
}

func TestNetworkServices_NoGatewayNoBadges(t *testing.T) {
	cl := &ClusterSnapshot{}
	if got := networkServices(NetworkInfo{Key: "cudn/x"}, cl); got != nil {
		t.Fatalf("want nil for a network no gateway serves, got %+v", got)
	}
}

func TestNetworkServices_FollowsTheGateway(t *testing.T) {
	cl, n := servicesFixture(true, false, nil, nil)
	got := networkServices(n, cl)
	if got == nil || got.DHCP != "on" || got.DNS != "off" {
		t.Fatalf("got %+v, want dhcp on, dns off", got)
	}
}

func TestNetworkServices_PerNetworkOverrideWins(t *testing.T) {
	cl, n := servicesFixture(true, true, map[string]*bool{"cudn/l2": tptr(false)}, map[string]*bool{"cudn/l2": tptr(false)})
	got := networkServices(n, cl)
	if got == nil || got.DHCP != "off" || got.DNS != "off" {
		t.Fatalf("got %+v, want both off by override", got)
	}
	cl, n = servicesFixture(false, false, map[string]*bool{"cudn/l2": tptr(true)}, map[string]*bool{"cudn/l2": tptr(true)})
	got = networkServices(n, cl)
	if got == nil || got.DHCP != "on" || got.DNS != "on" {
		t.Fatalf("got %+v, want both on by override", got)
	}
}
