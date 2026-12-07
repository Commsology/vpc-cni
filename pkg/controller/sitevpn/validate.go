package sitevpn

import (
	"fmt"
	"net/netip"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpnrules"
)

const (
	maxConnections = 10
	// maxSubnetPrefix is the longest prefix a VPN gateway subnet may have.
	maxSubnetPrefix = 28
)

// Validate checks a VPCSiteVPN and the subnet it names. The error text is the
// status message. It does no I/O.
func Validate(vpn *v1alpha1.VPCSiteVPN, subnet *v1alpha1.VPCSubnet) error {
	spec := vpn.Spec

	if subnet == nil {
		return fmt.Errorf("subnetRef %q does not name a VPCSubnet in this namespace", spec.SubnetRef)
	}
	prefix, err := netip.ParsePrefix(subnet.Spec.IPv4CIDRBlock)
	if err != nil {
		return fmt.Errorf("subnet %q has no valid CIDR: %w", spec.SubnetRef, err)
	}
	if prefix.Bits() > maxSubnetPrefix {
		return fmt.Errorf("subnet %q is /%d; the VPN gateway needs a subnet of at least /%d",
			spec.SubnetRef, prefix.Bits(), maxSubnetPrefix)
	}

	if len(spec.Connections) > maxConnections {
		return fmt.Errorf("%d connections; a VPN gateway holds at most %d connections",
			len(spec.Connections), maxConnections)
	}

	local, err := vpnrules.ParsePrefixes("localNetworks", spec.LocalNetworks)
	if err != nil {
		return err
	}
	if spec.Mode == "policy" && len(local) == 0 {
		return fmt.Errorf("localNetworks is required in policy mode")
	}

	for _, c := range spec.Connections {
		if c.PSKRef == nil {
			return fmt.Errorf("provider vpc needs pskRef on every connection (connection %q has none)", c.Name)
		}
	}

	return vpnrules.CheckConnections(spec.Connections, local, false)
}
