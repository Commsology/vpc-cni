package vpcvm

import "testing"

func TestPrefixAndGatewayFromCIDR(t *testing.T) {
	p, gw := prefixAndGatewayFromCIDR("10.240.64.0/24")
	if p != 24 || gw != "10.240.64.1" {
		t.Fatalf("got %d %q", p, gw)
	}
	p, gw = prefixAndGatewayFromCIDR("192.168.8.0/22")
	if p != 22 || gw != "192.168.8.1" {
		t.Fatalf("got %d %q", p, gw)
	}
}
