package networkgateway

import (
	"fmt"
	"net/netip"
	"strings"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// oneToOneOutbound is the postrouting rules of the 1:1 mappings: a VM that has its
// own public address leaves from it. They go after noNAT and before the shared
// SNAT rules, which would otherwise take the VM first.
// snatOif, when set, limits them to traffic leaving through that interface.
func oneToOneOutbound(rules []v1alpha1.OneToOneRule, snatOif string) string {
	var sb strings.Builder
	for _, r := range rules {
		fmt.Fprintf(&sb, "nft add rule ip nat postrouting ip saddr %s%s snat to %s\n", shq(r.InternalAddress), oifMatch(snatOif), shq(r.ExternalAddress))
	}
	return sb.String()
}

// oneToOneInbound is the prerouting rules: every port and protocol sent to the
// public address reaches the VM. They go before the port-forward rules.
func oneToOneInbound(rules []v1alpha1.OneToOneRule) string {
	var sb strings.Builder
	for _, r := range rules {
		fmt.Fprintf(&sb, "nft add rule ip nat prerouting ip daddr %s dnat to %s\n", shq(r.ExternalAddress), shq(r.InternalAddress))
	}
	return sb.String()
}

// validateOneToOne checks the 1:1 mappings against the gateway's public address
// range and networks. A failed check stops the pod from being made or changed, so a
// typo cannot expose the wrong VM.
func validateOneToOne(gw *v1alpha1.VPCNetworkGateway) error {
	if gw.Spec.NAT == nil || len(gw.Spec.NAT.OneToOne) == 0 {
		return nil
	}
	par, err := netip.ParsePrefix(gw.Status.PublicAddressRangeCIDR)
	if err != nil {
		if gw.Spec.Uplink != nil && gw.Spec.Uplink.PublicAddressRange != nil && gw.Spec.Uplink.PublicAddressRange.Enabled {
			return fmt.Errorf("nat.oneToOne is waiting for the gateway's public address range to be allocated")
		}
		return fmt.Errorf("nat.oneToOne needs a public address range: set spec.uplink.publicAddressRange")
	}
	par = par.Masked()
	seen := map[netip.Addr]bool{}
	for i, r := range gw.Spec.NAT.OneToOne {
		ext, err := netip.ParseAddr(r.ExternalAddress)
		if err != nil || !ext.Is4() {
			return fmt.Errorf("nat.oneToOne[%d]: externalAddress %q is not an IPv4 address", i, r.ExternalAddress)
		}
		in, err := netip.ParseAddr(r.InternalAddress)
		if err != nil || !in.Is4() {
			return fmt.Errorf("nat.oneToOne[%d]: internalAddress %q is not an IPv4 address", i, r.InternalAddress)
		}
		if !par.Contains(ext) {
			return fmt.Errorf("nat.oneToOne[%d]: externalAddress %s is not inside the public address range %s", i, ext, par)
		}
		if ext == par.Addr() {
			return fmt.Errorf("nat.oneToOne[%d]: externalAddress %s is the base address of the public address range; it stays the shared address for VMs without a mapping", i, ext)
		}
		if err := internalOnGatewayNetwork(gw, in); err != nil {
			return fmt.Errorf("nat.oneToOne[%d]: %w", i, err)
		}
		for _, a := range []netip.Addr{ext, in} {
			if seen[a] {
				return fmt.Errorf("nat.oneToOne[%d]: address %s is used more than once", i, a)
			}
			seen[a] = true
		}
	}
	return nil
}

// internalOnGatewayNetwork says the address is a VM address on one of the
// gateway's networks, not the gateway's own address on it.
func internalOnGatewayNetwork(gw *v1alpha1.VPCNetworkGateway, in netip.Addr) error {
	for _, n := range gw.Spec.Networks {
		p, err := netip.ParsePrefix(n.Address)
		if err != nil || !p.Masked().Contains(in) {
			continue
		}
		if p.Addr() == in {
			return fmt.Errorf("internalAddress %s is the gateway's own address on network %s", in, n.Name)
		}
		return nil
	}
	return fmt.Errorf("internalAddress %s is not inside any of the gateway's networks", in)
}

// warnOneToOneOpen says, in an event, that a 1:1 mapping on a gateway without
// firewall rules puts every port of the VM on the internet. Without rules the
// gateway forwards everything; only the uplink security group is left to filter.
func (r *Reconciler) warnOneToOneOpen(gw *v1alpha1.VPCNetworkGateway) {
	if r.Recorder == nil || gw.Spec.NAT == nil || len(gw.Spec.NAT.OneToOne) == 0 {
		return
	}
	if fw := gw.Spec.Firewall; fw != nil && fw.Enabled && len(fw.Rules) > 0 {
		return
	}
	r.Recorder.Eventf(gw, "Warning", "OneToOneOpen",
		"nat.oneToOne maps public addresses to VMs, and the gateway has no firewall rules: every port of those VMs is open to what the uplink security group allows")
}
