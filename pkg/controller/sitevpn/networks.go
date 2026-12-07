package sitevpn

import (
	"context"
	"fmt"
	"slices"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpnrules"
)

// checkNetworks refuses what a namespace user must not be able to ask of the
// whole VPC. A peer network that overlaps an address prefix or a subnet of the
// VPC, or an IBM service range, would put a route in front of someone else's
// traffic, so it is refused. A range that cannot be read is refused too: the
// check must not pass because it could not be made. A routing table must
// belong to this VPC and must not be the internet-ingress table. It runs
// before the VPN gateway is made, so a refused spec costs nothing.
func (r *Reconciler) checkNetworks(ctx context.Context, vpn *v1alpha1.VPCSiteVPN) error {
	subnets, err := r.VPC.ListSubnets(ctx, r.VPCID)
	if err != nil {
		return err
	}
	prefixes, err := r.VPC.ListVPCAddressPrefixes(ctx, r.VPCID)
	if err != nil {
		return err
	}
	if err := vpnrules.CheckPeerNetworksAgainstVPC(vpn.Spec.Connections, subnets, prefixes); err != nil {
		return refusal(err.Error())
	}

	if vpn.Spec.Mode != "route" || vpn.Spec.RoutingTableID == "" {
		return nil
	}
	if !slices.Contains(r.AllowedRoutingTableIDs, vpn.Spec.RoutingTableID) {
		return refusal(fmt.Sprintf("routingTableID %s is not on the admin's allow-list of routing tables (siteVpn.allowedRoutingTableIDs)", vpn.Spec.RoutingTableID))
	}
	tables, err := r.VPC.ListRoutingTables(ctx, r.VPCID)
	if err != nil {
		return err
	}
	for _, t := range tables {
		if t.ID != vpn.Spec.RoutingTableID {
			continue
		}
		if t.RouteInternetIngress {
			return refusal(fmt.Sprintf("routingTableID %s is the internet-ingress table; routes to a site belong in an egress table", t.ID))
		}
		return nil
	}
	return refusal(fmt.Sprintf("routingTableID %s is not a routing table of this VPC", vpn.Spec.RoutingTableID))
}
