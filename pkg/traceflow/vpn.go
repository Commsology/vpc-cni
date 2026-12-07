package traceflow

import (
	"fmt"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// managed is a VPCSiteVPN run by the VPC VPN service (provider vpc, the
// default), as opposed to one a gateway's router pod runs.
func managed(v *v1alpha1.VPCSiteVPN) bool { return v.Spec.Provider != "gateway" }

// managedConn is one connection of a managed VPN: its spec, reported status and
// owner.
type managedConn struct {
	vpn    *v1alpha1.VPCSiteVPN
	spec   *v1alpha1.VPNConnectionSpec
	status v1alpha1.VPNConnectionStatus
	hasSt  bool
}

// connByID finds, among managed VPNs, the connection the VPC knows by id. The
// id comes from the connection's reported status.
func (t tracer) connByID(id string) (managedConn, bool) {
	for _, v := range t.in.SiteVPNs {
		if !managed(v) {
			continue
		}
		for _, st := range v.Status.Connections {
			if st.ID != id {
				continue
			}
			mc := managedConn{vpn: v, status: st, hasSt: true}
			for i := range v.Spec.Connections {
				if v.Spec.Connections[i].Name == st.Name {
					mc.spec = &v.Spec.Connections[i]
				}
			}
			return mc, mc.spec != nil
		}
	}
	return managedConn{}, false
}

// managedRouteHop is the hop for a VPC route whose next hop is a VPN
// connection: the connection's reported state, and whether the destination is
// in its peer networks and the source in the VPN's local networks. It reads
// the VPCSiteVPN status only; the VPC is not asked.
func (t tracer) managedRouteHop(route vpc.Route, p Packet) Hop {
	if t.in.SiteVPNsUnreadable {
		return notChecked("vpc", "vpnConnection", route.NextHopVPNConnectionID, fmt.Sprintf("route %s sends %s into VPN connection %s, but the site VPNs could not be read, so its state and networks are not checked", route.Name, p.DstIP, route.NextHopVPNConnectionID))
	}
	mc, ok := t.connByID(route.NextHopVPNConnectionID)
	if !ok {
		return notChecked("vpc", "vpnConnection", route.NextHopVPNConnectionID, fmt.Sprintf("route %s sends %s into VPN connection %s, which no VPCSiteVPN reports, so its state and networks are not checked", route.Name, p.DstIP, route.NextHopVPNConnectionID))
	}
	return mc.hop(p, false)
}

// vpnRouteNotUsed says, with a note for the route hop, that the VPC does not
// use a VPN route because its connection is not Up, when a Transit Gateway
// connection announces the destination, so the packet has somewhere to go. With
// no other known way, the route's own hop stands and blocks.
func (t tracer) vpnRouteNotUsed(route vpc.Route, p Packet) (string, bool) {
	if t.in.SiteVPNsUnreadable {
		return "", false
	}
	mc, ok := t.connByID(route.NextHopVPNConnectionID)
	if !ok || !mc.hasSt || mc.status.State == "" || mc.status.State == "Up" {
		return "", false
	}
	if _, _, _, found, _ := announcer(t.in.Transit, false, p.DstIP); !found {
		return "", false
	}
	name := mc.vpn.Namespace + "/" + mc.vpn.Name + "/" + mc.spec.Name
	return fmt.Sprintf("its VPN connection %s is %s, so the route is not used and the next route applies", name, mc.status.State), true
}

// policyVPNHop is the hop for a policy-mode managed VPN whose peer networks
// hold the destination. Policy mode has no route: the VPN gateway picks up the
// traffic by its CIDR pairs. When a policy VPN matches, it wins over a Transit
// Gateway that also announces the address. A connection that is Up wins over
// one that is not.
func (t tracer) policyVPNHop(p Packet) (Hop, bool) {
	var best *managedConn
	for _, v := range t.in.SiteVPNs {
		if !managed(v) || v.Spec.Mode != "policy" {
			continue
		}
		for i := range v.Spec.Connections {
			c := &v.Spec.Connections[i]
			if (c.Enabled != nil && !*c.Enabled) || peerNetworkOf(c, p.DstIP) == "" {
				continue
			}
			mc := managedConn{vpn: v, spec: c}
			mc.status, mc.hasSt = connStatus(v, c.Name)
			if best == nil || (mc.status.State == "Up" && best.status.State != "Up") {
				best = &mc
			}
		}
	}
	if best == nil {
		return Hop{}, false
	}
	if t.in.SiteVPNsUnreadable {
		return Hop{}, false
	}
	return best.hop(p, true), true
}

// hop judges the connection for the packet. In policy mode a source outside the
// local networks is not carried (the CIDR pair does not match); in route mode
// the route, not the local networks, sends traffic in, so it is only a note.
func (mc managedConn) hop(p Packet, policyFound bool) Hop {
	name := mc.vpn.Namespace + "/" + mc.vpn.Name + "/" + mc.spec.Name
	h := hop("vpc", "vpnConnection", name, "out")
	state := mc.status.State
	switch {
	case !mc.hasSt || state == "":
		h.Decision, h.Reason = NotChecked, fmt.Sprintf("VPN connection %s has not reported a state yet", name)
		return h
	case state != "Up":
		h.Decision, h.Reason = Deny, fmt.Sprintf("VPN connection %s is %s%s", name, state, statusMessage(mc.status))
		return h
	}
	peer := peerNetworkOf(mc.spec, p.DstIP)
	if peer == "" {
		h.Decision, h.Reason = Deny, fmt.Sprintf("%s is not in the peer networks of VPN connection %s (%s), so the connection does not carry it", p.DstIP, name, strings.Join(mc.spec.PeerNetworks, ", "))
		return h
	}
	h.Rule = "peer network " + peer
	local := len(mc.vpn.Spec.LocalNetworks) == 0 || inLocalNetworks(mc.vpn, mc.spec, p.SrcIP)
	switch {
	case !local && mc.vpn.Spec.Mode == "policy":
		h.Decision, h.Reason = Deny, fmt.Sprintf("source %s is not in the local networks of VPN connection %s (%s), so its policy does not match", p.SrcIP, name, strings.Join(mc.vpn.Spec.LocalNetworks, ", "))
	case !local:
		h.Decision, h.Reason = Forward, fmt.Sprintf("VPN connection %s is Up and %s is in its peer network %s; note: source %s is not in the local networks (%s), which the peer may not accept", name, p.DstIP, peer, p.SrcIP, strings.Join(mc.vpn.Spec.LocalNetworks, ", "))
	default:
		h.Decision, h.Reason = Forward, fmt.Sprintf("VPN connection %s is Up and %s is in its peer network %s; enters the tunnel to %s", name, p.DstIP, peer, mc.spec.PeerAddress)
	}
	return h
}

// vpnUnreadableHop stands in for a tunnel the trace cannot rule out because the
// site VPNs could not be listed.
func (t tracer) vpnUnreadableHop(p Packet) Hop {
	return notChecked("vpc", "vpnConnection", "site VPNs", fmt.Sprintf("the site VPNs could not be read, so whether %s goes into a VPN tunnel is not checked", p.DstIP))
}
