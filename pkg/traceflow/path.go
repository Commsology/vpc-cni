package traceflow

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// VMRef names one interface of a VM.
type VMRef struct{ Namespace, Name, Interface string }

// End is one end of a trace: a VM interface, or a bare address.
type End struct {
	VM      *VMRef
	Address string
	// Topology is "localnet", "layer2", "primary", or "" for an address.
	Topology string
	// Network is the interface's "ns/nad" as policies name it ("" on the
	// primary network); FWNetwork is the network as the firewall plan names it.
	Network, FWNetwork string
	// NetworkKey names the network itself ("cudn/<name>"); one CUDN has a
	// NAD in each namespace, so two ends share a network when keys match.
	NetworkKey string
	// VNI is the VPC interface behind a LocalNet interface, when known.
	VNI *vpc.VNI
	// Gateway is the "ns/name" of the gateway that serves a Layer2 network.
	Gateway string
	// Node is the worker the VM runs on, "" when not running.
	Node                    string
	Labels, NamespaceLabels map[string]string
}

// VPCView is the VPC data a trace reads, from the BFF's snapshot.
type VPCView struct {
	Subnets     map[string]vpc.Subnet
	ACLs        map[string]vpc.NetworkACL
	Groups      map[string]SecurityGroup
	Tables      map[string]vpc.RoutingTable
	Routes      map[string][]vpc.Route // by routing table ID
	FloatingIPs []vpc.FloatingIP
	VNIs        map[string]vpc.VNI // gateway uplinks, by ID
	FetchedAt   time.Time
}

// Inputs is everything a trace reads.
type Inputs struct {
	Src, Dst End
	Packet   Packet
	VPC      VPCView
	Plan     firewall.Plan
	Policies []Policy
	// AdminCount is the number of admin network policies that select a VM
	// with these labels in this namespace and have a rule that could match
	// this packet with this peer on this side (dir "in" or "out"). Nil means none.
	AdminCount func(ns string, labels map[string]string, dir, peer string, p Packet) int
	// Admin are the admin and baseline admin network policies. They are judged
	// for a VM on the pod network only: whether OVN-Kubernetes applies them to
	// a LocalNet port is not settled (issue 242), so those VMs keep the
	// AdminCount "not checked" hop.
	Admin []AdminPolicy
	// Transit are the Transit Gateways this VPC is connected to, with their
	// filters and the prefixes each connection announces. Nil means not read.
	Transit []TGWView
	// TransitNote is why Transit is empty when the BFF tried to read it: no
	// permission, no Transit Gateway known, data still loading. The beyond hop
	// says it. Empty means the read was not tried.
	TransitNote string
	// AdminUnreadable is true when the admin policies could not be read, so
	// nothing is known about what they decide.
	AdminUnreadable bool
	Gateways        map[string]*v1alpha1.VPCNetworkGateway
	// SiteVPNs are the site VPNs; a provider gateway VPN sends traffic for
	// its peer networks into a tunnel from its gateway.
	SiteVPNs []*v1alpha1.VPCSiteVPN
	// SiteVPNsUnreadable is true when the site VPNs could not be listed, so a
	// hop that needs them says "not checked" instead of guessing.
	SiteVPNsUnreadable bool
	// Known is every VM interface, so a bare address that belongs to a VM is
	// traced as that VM.
	Known []End
}

type tracer struct{ in Inputs }

// Trace works out the path from Src to Dst for Packet and judges every hop.
func Trace(in Inputs) Result {
	t := tracer{in: in}
	src, dst := t.resolve(in.Src), t.resolve(in.Dst)
	p := in.Packet
	p.SrcIP, p.DstIP = src.Address, dst.Address
	var hops []Hop
	path := "a VM with no address"
	if e, ok := noAddress(src, dst); ok {
		hops = []Hop{notChecked("ovn", "address", e.VM.Namespace+"/"+e.VM.Name, "the VM has no IP address on this interface yet, so its path cannot be worked out")}
	} else {
		hops, path = t.path(src, dst, p)
	}
	r := Conclude(append(hops, GuestHop()))
	r.Path, r.VPCDataAt = path, in.VPC.FetchedAt
	return r
}

// resolve traces an address as the VM that owns it, when exactly one does.
func (t tracer) resolve(e End) End {
	if e.VM != nil {
		return e
	}
	var found []End
	for _, k := range t.in.Known {
		if k.Address == e.Address {
			found = append(found, k)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return e
}

func noAddress(ends ...End) (End, bool) {
	for _, e := range ends {
		if e.VM != nil && e.Address == "" {
			return e, true
		}
	}
	return End{}, false
}

// sameNetwork: by network key when both ends have one, else by NAD name.
func sameNetwork(a, b End) bool {
	if a.NetworkKey != "" && b.NetworkKey != "" {
		return a.NetworkKey == b.NetworkKey
	}
	return a.Network == b.Network
}

func (t tracer) path(src, dst End, p Packet) ([]Hop, string) {
	switch {
	case src.Topology == "primary":
		h := t.ovn(src, "out", p, dst)
		return append(h, beyond("the pod network leaves through the node's own address; VPC rules on the worker are not checked")), "VM on the pod network"
	case src.VM == nil && isPublic(src.Address):
		return t.fromInternet(dst, p)
	case src.VM == nil:
		return []Hop{notChecked("vpc", "source", src.Address, "the source is not a VM this tool knows, so its side of the path is not checked")}, "from an address"
	case src.Topology == "layer2":
		return t.fromLayer2(src, dst, p)
	default:
		return t.fromLocalNet(src, dst, p)
	}
}

func (t tracer) fromLocalNet(src, dst End, p Packet) ([]Hop, string) {
	hops := t.ovn(src, "out", p, dst)
	if stopped(hops) {
		return hops, "LocalNet VM"
	}
	if src.VNI == nil {
		return append(hops, notChecked("vpc", "securityGroup", "VPC interface", "no VPC interface was found for this VM interface, so the VPC part of the path is not checked")), "LocalNet VM"
	}
	if dst.VNI != nil && dst.VNI.SubnetID == src.VNI.SubnetID && src.Node != "" && src.Node == dst.Node {
		h := hop("vpc", "securityGroup", "security groups", "out")
		h.Decision = Allow
		h.Reason = fmt.Sprintf("both VMs run on worker %s, so the packet stays on that worker and the VPC security groups do not filter it", src.Node)
		hops = append(hops, h)
		return append(hops, t.ovn(dst, "in", p, src)...), "within one LocalNet subnet, on one worker"
	}
	if dst.VNI != nil && dst.VNI.SubnetID == src.VNI.SubnetID {
		hops = append(hops, EvalSecurityGroups(t.groups(src.VNI), "outbound", p, t.groupSet(dst.VNI)))
		if stopped(hops) {
			return hops, "within one LocalNet subnet"
		}
		hops = append(hops, EvalSecurityGroups(t.groups(dst.VNI), "inbound", p, t.groupSet(src.VNI)))
		if stopped(hops) {
			return hops, "within one LocalNet subnet"
		}
		return append(hops, t.ovn(dst, "in", p, src)...), "within one LocalNet subnet"
	}
	exit := func() Hop { return t.vniExit(*src.VNI) }
	return t.vpcLeg(hops, *src.VNI, src, dst, p, exit, "LocalNet VM")
}

func (t tracer) fromLayer2(src, dst End, p Packet) ([]Hop, string) {
	hops := t.ovn(src, "out", p, dst)
	if stopped(hops) {
		return hops, "Layer2 VM"
	}
	if dst.Topology == "layer2" && sameNetwork(src, dst) {
		return append(hops, t.ovn(dst, "in", p, src)...), "within one Layer2 network"
	}
	gw := t.in.Gateways[src.Gateway]
	if gw == nil {
		h := hop("gateway", "gatewayFirewall", "gateway", "out")
		h.Decision, h.Reason = Deny, "no gateway serves this Layer2 network, so traffic cannot leave it"
		return append(hops, h), "Layer2 VM"
	}
	hasUplink := gw.Spec.Uplink != nil
	if dst.Topology == "layer2" && dst.Gateway == src.Gateway {
		hops = append(hops, EvalGatewayFirewall(gw.Spec.Firewall, hasUplink, "internal", p))
		if stopped(hops) {
			return hops, "between two Layer2 networks on one gateway"
		}
		return append(hops, t.ovn(dst, "in", p, src)...), "between two Layer2 networks on one gateway"
	}
	if !hasUplink {
		h := hop("gateway", "gatewayFirewall", gwName(gw), "out")
		h.Decision, h.Reason = Deny, "the gateway has no uplink, so traffic cannot leave its networks"
		return append(hops, h), "Layer2 VM"
	}
	hops = append(hops, EvalGatewayFirewall(gw.Spec.Firewall, true, "egress", p))
	if stopped(hops) {
		return hops, "Layer2 VM through its gateway"
	}
	if t.in.SiteVPNsUnreadable && dst.VNI == nil && t.subnetOf(p.DstIP) == nil {
		hops = append(hops, t.vpnUnreadableHop(p))
	}
	if vpn, conn := peerTunnel(gw, t.in.SiteVPNs, p.DstIP); vpn != nil {
		return append(hops, tunnelNATHop(gw, conn, p.SrcIP), tunnelHop(vpn, conn, p.SrcIP, p.DstIP)), "Layer2 VM through its gateway into a tunnel"
	}
	addr, how := GatewayEgressAddress(gw, p.SrcIP, p.DstIP)
	nat := hop("gateway", "gatewayNAT", gwName(gw), "out")
	nat.Decision, nat.Rule = Forward, how
	if addr == "" {
		nat.Reason = fmt.Sprintf("leaves with the uplink's own address (%s)", how)
	} else {
		nat.Reason = fmt.Sprintf("leaves as %s (%s)", addr, how)
		p.SrcIP = addr
	}
	hops = append(hops, nat)
	exitVNI := gw.Status.UplinkVNIID
	if viaRouteVNI(gw, p.DstIP) {
		exitVNI = gw.Status.RouteVNIID
	}
	uplink, ok := t.in.VPC.VNIs[exitVNI]
	if !ok {
		return append(hops, notChecked("vpc", "securityGroup", "uplink", "the gateway's uplink VPC interface is not in the VPC data, so the VPC part of the path is not checked")), "Layer2 VM through its gateway"
	}
	leaving := p.SrcIP
	if addr == "" {
		leaving = ""
	}
	exit := func() Hop { return gatewayExit(gw, leaving) }
	return t.vpcLeg(hops, uplink, End{Address: p.SrcIP}, dst, p, exit, "Layer2 VM through its gateway")
}

// intoTunnel follows a packet that a VPC route delivers to a gateway's VPC
// interface when the gateway sends it into a tunnel: the uplink's ACL and
// security groups, the gateway firewall, then the tunnel. It reports false
// when the route does not lead to a gateway with a tunnel to the destination.
func (t tracer) intoTunnel(hops []Hop, from vpc.VNI, route vpc.Route, p Packet) ([]Hop, bool) {
	for _, gw := range t.in.Gateways {
		entryVNI := gw.Status.UplinkVNIID
		if hasRouteVNI(gw) {
			entryVNI = gw.Status.RouteVNIID
		}
		entry, ok := t.in.VPC.VNIs[entryVNI]
		if !ok || route.NextHop != entry.PrimaryIP.Address {
			continue
		}
		vpn, conn := peerTunnel(gw, t.in.SiteVPNs, p.DstIP)
		if vpn == nil {
			return hops, false
		}
		hops = append(hops, t.acl(t.in.VPC.Subnets[entry.SubnetID], "inbound", p))
		if stopped(hops) {
			return hops, true
		}
		hops = append(hops, EvalSecurityGroups(t.groups(&entry), "inbound", p, t.groupSet(&from)))
		if stopped(hops) {
			return hops, true
		}
		hops = append(hops, EvalGatewayFirewall(gw.Spec.Firewall, true, "ingress", p))
		if stopped(hops) {
			return hops, true
		}
		return append(hops, tunnelHop(vpn, conn, p.SrcIP, p.DstIP)), true
	}
	return hops, false
}

// vpcLeg follows a packet that leaves the VPC interface from: its security
// groups, its subnet's ACL, the route, and then the target's side.
func (t tracer) vpcLeg(hops []Hop, from vpc.VNI, src, dst End, p Packet, exit func() Hop, path string) ([]Hop, string) {
	sub := t.in.VPC.Subnets[from.SubnetID]
	hops = append(hops, EvalSecurityGroups(t.groups(&from), "outbound", p, t.groupSet(dst.VNI)))
	if stopped(hops) {
		return hops, path
	}
	hops = append(hops, t.acl(sub, "outbound", p))
	if stopped(hops) {
		return hops, path
	}
	table, known := t.in.VPC.Tables[sub.RoutingTableID]
	if !known {
		return append(hops, notChecked("vpc", "route", "routing table", fmt.Sprintf("the routing table of subnet %s is not in the VPC data yet", sub.Name))), path
	}
	route, found := LookupRoute(t.in.VPC.Routes[sub.RoutingTableID], sub.Zone, p.DstIP)
	hops = append(hops, RouteHop(table, route, found, p.DstIP))
	if stopped(hops) {
		return hops, path
	}
	if found && route.Action == "deliver" && route.NextHopVPNConnectionID != "" {
		if note, ok := t.vpnRouteNotUsed(route, p); ok {
			// The VPC skips a route whose VPN connection is not Up and takes the
			// next one: here the Transit Gateway that announces the target.
			hops[len(hops)-1].Reason += "; " + note
			return append(hops, t.transitHops(p)...), path + " to beyond the VPC"
		}
		return append(hops, t.managedRouteHop(route, p)), path + " into a VPN connection"
	}
	if found && route.Action == "deliver" && dst.Topology != "layer2" {
		if hops, ok := t.intoTunnel(hops, from, route, p); ok {
			return hops, path + " into a tunnel"
		}
		hops[len(hops)-1] = notChecked("vpc", "route", table.Name, fmt.Sprintf("route %s sends %s to next hop %s, a device this tool cannot see into", route.Name, p.DstIP, route.NextHop))
		return hops, path
	}
	replyOut := func(target vpc.Subnet) []Hop {
		return []Hop{reply(t.acl(target, "outbound", Reply(p))), reply(t.acl(sub, "inbound", Reply(p)))}
	}
	switch {
	case dst.Topology == "layer2":
		gw := t.in.Gateways[dst.Gateway]
		if gw == nil {
			return append(hops, deny("vpc", "route", dst.Address, "no gateway serves the target's Layer2 network")), path + " to a Layer2 VM"
		}
		// The VPC route delivers to the route VNI when the gateway has one.
		entryVNI := gw.Status.UplinkVNIID
		if hasRouteVNI(gw) {
			entryVNI = gw.Status.RouteVNIID
		}
		uplink, ok := t.in.VPC.VNIs[entryVNI]
		if !ok || !found || route.Action != "deliver" || route.NextHop != uplink.PrimaryIP.Address {
			return append(hops, deny("vpc", "route", table.Name, fmt.Sprintf("no route sends %s to gateway %s", p.DstIP, gwName(gw)))), path + " to a Layer2 VM"
		}
		usub := t.in.VPC.Subnets[uplink.SubnetID]
		hops = append(hops, t.acl(usub, "inbound", p))
		if stopped(hops) {
			return hops, path + " to a Layer2 VM"
		}
		hops = append(hops, EvalSecurityGroups(t.groups(&uplink), "inbound", p, t.groupSet(&from)))
		if stopped(hops) {
			return hops, path + " to a Layer2 VM"
		}
		hops = append(hops, EvalGatewayFirewall(gw.Spec.Firewall, true, "ingress", p))
		if stopped(hops) {
			return hops, path + " to a Layer2 VM"
		}
		hops = append(hops, t.ovn(dst, "in", p, src)...)
		if stopped(hops) {
			return hops, path + " to a Layer2 VM"
		}
		return append(hops, replyOut(usub)...), path + " to a Layer2 VM"
	case dst.VNI != nil || t.subnetOf(p.DstIP) != nil:
		target := t.subnetFor(dst, p.DstIP)
		hops = append(hops, t.acl(target, "inbound", p))
		if stopped(hops) {
			return hops, path + " to an address in the VPC"
		}
		if dst.VNI == nil {
			hops = append(hops, notChecked("vpc", "securityGroup", p.DstIP, "the target is not a VM this tool knows, so its security groups are not checked"))
		} else {
			hops = append(hops, EvalSecurityGroups(t.groups(dst.VNI), "inbound", p, t.groupSet(&from)))
		}
		if stopped(hops) {
			return hops, path + " to an address in the VPC"
		}
		if dst.VM != nil {
			hops = append(hops, t.ovn(dst, "in", p, src)...)
			if stopped(hops) {
				return hops, path + " to an address in the VPC"
			}
		}
		return append(hops, replyOut(target)...), path + " to an address in the VPC"
	case isPublic(p.DstIP):
		hops = append(hops, exit())
		if stopped(hops) {
			return hops, path + " to the internet"
		}
		return append(hops, reply(t.acl(sub, "inbound", Reply(p)))), path + " to the internet"
	default:
		name := "the VPC system route"
		if found {
			name = "route " + route.Name
		}
		if h, ok := t.policyVPNHop(p); ok {
			return append(hops, h), path + " into a VPN connection"
		}
		if t.in.SiteVPNsUnreadable {
			hops = append(hops, t.vpnUnreadableHop(p))
		}
		if len(t.in.Transit) > 0 {
			return append(hops, t.transitHops(p)...), path + " to beyond the VPC"
		}
		if t.in.TransitNote != "" {
			return append(hops, beyond(fmt.Sprintf("%s is outside this VPC; %s", p.DstIP, t.in.TransitNote))), path + " to beyond the VPC"
		}
		return append(hops, beyond(fmt.Sprintf("%s is outside this VPC; the packet leaves through %s and is not checked beyond", p.DstIP, name))), path + " to beyond the VPC"
	}
}

func (t tracer) fromInternet(dst End, p Packet) ([]Hop, string) {
	switch {
	case dst.Topology == "localnet" && dst.VNI != nil:
		fip := t.fipFor(*dst.VNI)
		h := hop("vpc", "floatingIP", "floating IP", "in")
		if fip == nil {
			h.Decision, h.Reason = Deny, "the VM's interface has no floating IP, so the internet cannot reach it"
			return []Hop{h}, "internet to a LocalNet VM"
		}
		h.Name, h.Decision, h.Reason = fip.Address, Allow, fmt.Sprintf("floating IP %s maps to %s", fip.Address, dst.Address)
		sub := t.in.VPC.Subnets[dst.VNI.SubnetID]
		hops := []Hop{h, t.acl(sub, "inbound", p)}
		if stopped(hops) {
			return hops, "internet to a LocalNet VM"
		}
		hops = append(hops, EvalSecurityGroups(t.groups(dst.VNI), "inbound", p, nil))
		if stopped(hops) {
			return hops, "internet to a LocalNet VM"
		}
		hops = append(hops, t.ovn(dst, "in", p, End{Address: p.SrcIP})...)
		if stopped(hops) {
			return hops, "internet to a LocalNet VM"
		}
		return append(hops, reply(t.acl(sub, "outbound", Reply(p)))), "internet to a LocalNet VM"
	case dst.Topology == "layer2":
		return t.internetToLayer2(dst, p)
	}
	return []Hop{notChecked("vpc", "floatingIP", dst.Address, "the internet reaches only VMs with a floating IP or behind a gateway; this target is neither")}, "internet to an address"
}

func (t tracer) internetToLayer2(dst End, p Packet) ([]Hop, string) {
	const path = "internet to a Layer2 VM through its gateway"
	gw := t.in.Gateways[dst.Gateway]
	h := hop("vpc", "floatingIP", "public address", "in")
	public := ""
	if gw != nil {
		public = egressSNATAddress(gw)
		if gw.Spec.NAT != nil {
			for _, m := range gw.Spec.NAT.OneToOne {
				if m.InternalAddress == dst.Address {
					public = m.ExternalAddress
				}
			}
		}
	}
	if public == "" || gw.Spec.Uplink == nil {
		h.Decision, h.Reason = Deny, "the VM's gateway has no public address"
		return []Hop{h}, path
	}
	h.Name, h.Decision, h.Reason = public, Allow, fmt.Sprintf("the gateway's public address is %s", public)
	p.DstIP = public
	hops := []Hop{h}
	uplink, ok := t.in.VPC.VNIs[gw.Status.UplinkVNIID]
	if !ok {
		return append(hops, notChecked("vpc", "securityGroup", "uplink", "the gateway's uplink VPC interface is not in the VPC data")), path
	}
	usub := t.in.VPC.Subnets[uplink.SubnetID]
	hops = append(hops, t.acl(usub, "inbound", p))
	if stopped(hops) {
		return hops, path
	}
	hops = append(hops, EvalSecurityGroups(t.groups(&uplink), "inbound", p, nil))
	if stopped(hops) {
		return hops, path
	}
	nat := hop("gateway", "gatewayNAT", gwName(gw), "in")
	target, port, how, ok := GatewayInbound(gw, p)
	switch {
	case !ok:
		nat.Decision, nat.Reason = Deny, fmt.Sprintf("no port forward or one-to-one mapping takes %s on %s", describe(p), public)
		return append(hops, nat), path
	case target != dst.Address:
		nat.Decision, nat.Rule, nat.Reason = Deny, how, fmt.Sprintf("%s sends it to %s, not to this VM", how, target)
		return append(hops, nat), path
	}
	nat.Decision, nat.Rule, nat.Reason = Forward, how, fmt.Sprintf("%s sends it to %s:%d", how, target, port)
	hops = append(hops, nat)
	inner := p
	inner.DstIP, inner.DstPort = target, port
	hops = append(hops, EvalGatewayFirewall(gw.Spec.Firewall, true, "ingress", inner))
	if stopped(hops) {
		return hops, path
	}
	hops = append(hops, t.ovn(dst, "in", inner, End{Address: p.SrcIP})...)
	if stopped(hops) {
		return hops, path
	}
	return append(hops, reply(t.acl(usub, "outbound", Reply(p)))), path
}

// ovn is the OVN hops at a VM end: its firewall policies, other network
// policies, and admin policies that could apply.
func (t tracer) ovn(e End, dir string, p Packet, peer End) []Hop {
	if e.VM == nil {
		return nil
	}
	var hops []Hop
	if e.Topology != "primary" && e.FWNetwork != "" {
		hops = append(hops, EvalFirewallPolicy(t.in.Plan, e.VM.Namespace, e.VM.Name, e.FWNetwork, dir, p))
	}
	if e.Topology == "primary" {
		return append(hops, t.podNetworkOVN(e, dir, p, peer)...)
	}
	hops = append(hops, EvalPolicies(t.in.Policies, e.Network, dir, endpoint(e), endpoint(peer), p))
	if t.in.AdminCount != nil {
		peerAddr := p.SrcIP
		if dir == "out" {
			peerAddr = p.DstIP
		}
		if h, ok := AdminPolicyHop(t.in.AdminCount(e.VM.Namespace, e.Labels, dir, peerAddr, p)); ok {
			hops = append(hops, h)
		}
	}
	return hops
}

// podNetworkOVN is the hops at a VM on the pod network, in the order OVN
// applies them: admin network policies first (Allow and Deny end the matter,
// Pass hands it on), then network policies, then the baseline policy when no
// network policy selects the VM.
func (t tracer) podNetworkOVN(e End, dir string, p Packet, peer End) []Hop {
	if t.in.AdminUnreadable {
		h := hop("ovn", "adminPolicy", "admin network policies", dir)
		h.Decision, h.Reason = NotChecked, "the admin network policies could not be read, so what they decide is not known"
		return []Hop{h, EvalPolicies(t.in.Policies, e.Network, dir, endpoint(e), endpoint(peer), p)}
	}
	self, other := endpoint(e), endpoint(peer)
	var hops []Hop
	v := EvalAdmin(t.in.Admin, KindAdminNetworkPolicy, dir, self, other, p)
	switch v.Outcome {
	case AdminDenied, AdminAllowed:
		h := adminHop(dir, v, "admin network policy")
		h.Decision = Deny
		if v.Outcome == AdminAllowed {
			h.Decision = Allow
			h.Reason += "; network policies are not consulted"
		}
		return []Hop{h}
	case AdminUnknown:
		hops = append(hops, adminHop(dir, v, "admin network policy"))
		hops[0].Decision = NotChecked
	case AdminPassed:
		h := adminHop(dir, v, "admin network policy")
		h.Decision = Forward
		hops = append(hops, h)
	}
	np := EvalPolicies(t.in.Policies, e.Network, dir, self, other, p)
	hops = append(hops, np)
	if np.selected || np.Decision == NotChecked {
		return hops
	}
	b := EvalAdmin(t.in.Admin, KindBaselineAdminNetworkPolicy, dir, self, other, p)
	switch b.Outcome {
	case AdminDenied:
		h := adminHop(dir, b, "baseline admin network policy")
		h.Decision = Deny
		hops = append(hops, h)
	case AdminAllowed:
		h := adminHop(dir, b, "baseline admin network policy")
		h.Decision = Allow
		hops = append(hops, h)
	case AdminUnknown:
		h := adminHop(dir, b, "baseline admin network policy")
		h.Decision = NotChecked
		hops = append(hops, h)
	}
	return hops
}

// adminHop is a hop for what an admin policy decided; the caller sets the decision.
func adminHop(dir string, v AdminVerdict, what string) Hop {
	h := hop("ovn", "adminPolicy", v.Policy, dir)
	h.Rule = v.Policy
	if v.Rule != "" {
		h.Rule = v.Policy + "/" + v.Rule
	}
	switch v.Outcome {
	case AdminDenied:
		h.Reason = fmt.Sprintf("%s %s denies it (rule %s)", what, v.Policy, v.Rule)
	case AdminAllowed:
		h.Reason = fmt.Sprintf("%s %s allows it (rule %s)", what, v.Policy, v.Rule)
	case AdminPassed:
		h.Reason = fmt.Sprintf("%s %s passes it to the network policies (rule %s)", what, v.Policy, v.Rule)
	default:
		h.Reason = fmt.Sprintf("%s %s might apply (rule %s): %s", what, v.Policy, v.Rule, v.Reason)
	}
	return h
}

func endpoint(e End) Endpoint {
	ep := Endpoint{IP: e.Address, Labels: e.Labels, NamespaceLabels: e.NamespaceLabels, Known: e.VM != nil}
	if e.VM != nil {
		ep.Namespace = e.VM.Namespace
	}
	return ep
}

func (t tracer) acl(sub vpc.Subnet, dir string, p Packet) Hop {
	a, ok := t.in.VPC.ACLs[sub.NetworkACLID]
	if !ok {
		return notChecked("vpc", "networkACL", sub.NetworkACLName, fmt.Sprintf("the network ACL of subnet %s is not in the VPC data yet", sub.Name))
	}
	return EvalACL(a, dir, p)
}

func (t tracer) groups(v *vpc.VNI) []SecurityGroup {
	var out []SecurityGroup
	for _, id := range v.SecurityGroupIDs {
		g, ok := t.in.VPC.Groups[id]
		if !ok {
			g = SecurityGroup{ID: id}
		}
		out = append(out, g)
	}
	return out
}

func (t tracer) groupSet(v *vpc.VNI) map[string]bool {
	if v == nil {
		return nil
	}
	set := map[string]bool{}
	for _, id := range v.SecurityGroupIDs {
		set[id] = true
	}
	return set
}

func (t tracer) fipFor(v vpc.VNI) *vpc.FloatingIP {
	for i, f := range t.in.VPC.FloatingIPs {
		if f.Target == v.ID {
			return &t.in.VPC.FloatingIPs[i]
		}
	}
	return nil
}

func (t tracer) vniExit(v vpc.VNI) Hop {
	h := hop("vpc", "exit", "way out", "out")
	if fip := t.fipFor(v); fip != nil {
		h.Name, h.Decision, h.Reason = fip.Address, Allow, fmt.Sprintf("leaves from floating IP %s", fip.Address)
		return h
	}
	sub := t.in.VPC.Subnets[v.SubnetID]
	if sub.PublicGatewayID != "" {
		h.Name, h.Decision, h.Reason = sub.PublicGatewayName, Allow, fmt.Sprintf("leaves through public gateway %s", sub.PublicGatewayName)
		return h
	}
	h.Decision, h.Reason = Deny, "the VM's interface has no floating IP and its subnet has no public gateway, so there is no way out"
	return h
}

// gatewayExit: the uplink does not translate addresses, so a packet reaches
// the internet only if it already leaves with one of the gateway's public
// addresses.
func gatewayExit(gw *v1alpha1.VPCNetworkGateway, src string) Hop {
	h := hop("vpc", "exit", "way out", "out")
	if gatewayOwns(gw, src) {
		h.Name, h.Decision, h.Reason = src, Allow, fmt.Sprintf("leaves from the gateway's public address %s", src)
		return h
	}
	if src == "" {
		src = "the uplink's own private address"
	}
	h.Decision, h.Reason = Deny, fmt.Sprintf("the packet leaves with %s, which is not one of the gateway's public addresses, and the uplink does not translate it; add an SNAT rule for its network", src)
	return h
}

func gatewayOwns(gw *v1alpha1.VPCNetworkGateway, addr string) bool {
	if addr == "" {
		return false
	}
	if addr == gw.Status.FloatingIP || cidrHas(gw.Status.PublicAddressRangeCIDR, addr) && gw.Status.PublicAddressRangeCIDR != "" {
		return true
	}
	if gw.Spec.NAT != nil {
		for _, m := range gw.Spec.NAT.OneToOne {
			if m.ExternalAddress == addr {
				return true
			}
		}
	}
	return false
}

func (t tracer) subnetOf(ip string) *vpc.Subnet {
	for _, s := range t.in.VPC.Subnets {
		if s.CIDR != "" && cidrHas(s.CIDR, ip) {
			s := s
			return &s
		}
	}
	return nil
}

func (t tracer) subnetFor(e End, ip string) vpc.Subnet {
	if e.VNI != nil {
		return t.in.VPC.Subnets[e.VNI.SubnetID]
	}
	if s := t.subnetOf(ip); s != nil {
		return *s
	}
	return vpc.Subnet{}
}

func gwName(gw *v1alpha1.VPCNetworkGateway) string { return gw.Namespace + "/" + gw.Name }

func stopped(hops []Hop) bool { return len(hops) > 0 && hops[len(hops)-1].Decision == Deny }

func reply(h Hop) Hop {
	h.Direction = "reply"
	h.Reason = "reply: " + h.Reason
	return h
}

func deny(layer, kind, name, reason string) Hop {
	h := hop(layer, kind, name, "out")
	h.Decision, h.Reason = Deny, reason
	return h
}

func notChecked(layer, kind, name, reason string) Hop {
	h := hop(layer, kind, name, "out")
	h.Decision, h.Reason = NotChecked, reason
	return h
}

func beyond(reason string) Hop { return notChecked("vpc", "beyond", "beyond this VPC", reason) }

// isPublic: an address outside the private, shared and link-local ranges.
func isPublic(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	return !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast() && !netip.MustParsePrefix("100.64.0.0/10").Contains(a)
}
