package vpcvm

import "net"

// prefixAndGatewayFromCIDR returns the prefix length and the first host address
// (network + 1, the VPC subnet gateway convention) for a CIDR like 10.0.0.0/24.
func prefixAndGatewayFromCIDR(cidr string) (int, string) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return 0, ""
	}
	ones, _ := ipnet.Mask.Size()
	gw := make(net.IP, len(ipnet.IP))
	copy(gw, ipnet.IP)
	gw[len(gw)-1]++ // network + 1
	return ones, gw.String()
}
