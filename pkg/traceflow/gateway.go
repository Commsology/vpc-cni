package traceflow

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// EvalGatewayFirewall judges a new connection in the gateway's forward chain,
// as the router's nftables rules do (pkg/controller/networkgateway/pod.go,
// buildVNGFirewallScript). dir is "ingress" (it arrives through the uplink),
// "egress" (it leaves through the uplink) or "internal" (between two of the
// gateway's networks). The packet is the one after port forwarding, as the
// forward chain sees it. Rules apply lowest priority first, list order for a
// tie, as the router applies them. No match drops.
func EvalGatewayFirewall(fw *v1alpha1.GatewayFirewall, hasUplink bool, dir string, p Packet) Hop {
	h := hop("gateway", "gatewayFirewall", "gateway firewall", dir)
	if fw == nil || !fw.Enabled || len(fw.Rules) == 0 {
		h.Decision, h.Reason = Allow, "the gateway firewall is off"
		return h
	}
	if hasUplink && dir == "egress" && !hasEgressRule(fw.Rules) {
		h.Decision, h.Reason = Allow, "the firewall has no egress rules, so new connections out through the uplink are accepted"
		return h
	}
	for _, r := range fw.OrderedRules() {
		if !gwRuleMatches(r, hasUplink, dir, p) {
			continue
		}
		h.Rule = r.Name
		if r.Action == "allow" {
			h.Decision, h.Reason = Allow, fmt.Sprintf("gateway firewall rule %s allows %s", r.Name, describe(p))
		} else {
			h.Decision, h.Reason = Deny, fmt.Sprintf("gateway firewall rule %s denies %s", r.Name, describe(p))
		}
		return h
	}
	h.Decision = Deny
	h.Reason = fmt.Sprintf("no gateway firewall rule matches %s; the gateway drops by default", describe(p))
	if dir == "internal" && hasUplink {
		h.Reason = "the gateway firewall is on and its rules only match traffic through the uplink, so traffic between its networks is dropped"
	}
	return h
}

func hasEgressRule(rules []v1alpha1.FirewallRule) bool {
	for _, r := range rules {
		if r.Direction == "egress" {
			return true
		}
	}
	return false
}

func gwRuleMatches(r v1alpha1.FirewallRule, hasUplink bool, dir string, p Packet) bool {
	if hasUplink {
		want := "egress"
		if r.Direction == "ingress" {
			want = "ingress"
		}
		if dir != want {
			return false
		}
	}
	if (r.Source != "" && !cidrHas(r.Source, p.SrcIP)) || (r.Destination != "" && !cidrHas(r.Destination, p.DstIP)) {
		return false
	}
	if r.Protocol != "" && r.Protocol != "any" {
		if r.Protocol != p.Proto {
			return false
		}
		if r.Port != nil && *r.Port != p.DstPort {
			return false
		}
	}
	return true
}

// GatewayEgressAddress is the source address a packet from src to dst has
// after the gateway's NAT, and the rule that set it. The router's order is:
// no-NAT, then one-to-one, then SNAT (buildVNGNATScript).
func GatewayEgressAddress(gw *v1alpha1.VPCNetworkGateway, src, dst string) (addr, how string) {
	nat := gw.Spec.NAT
	if nat == nil || gw.Spec.Uplink == nil {
		return src, "no NAT"
	}
	for _, r := range nat.NoNAT {
		if cidrHas(r.Source, src) && cidrHas(r.Destination, dst) {
			return src, fmt.Sprintf("no-NAT %s to %s", r.Source, r.Destination)
		}
	}
	if viaRouteVNI(gw, dst) {
		// The router sends private destinations out of the route VNI and
		// translates only what leaves through the uplink.
		return src, "leaves through the route VNI, which does not translate"
	}
	for _, r := range nat.OneToOne {
		if r.InternalAddress == src {
			return r.ExternalAddress, "one-to-one " + r.InternalAddress
		}
	}
	for _, r := range nat.SNAT {
		if !cidrHas(r.Source, src) {
			continue
		}
		to := r.TranslatedAddress
		if to == "" {
			to = egressSNATAddress(gw)
		}
		if to == "" {
			return "", "SNAT " + r.Source + " (masquerade to the uplink address)"
		}
		return to, "SNAT " + r.Source
	}
	return src, "no NAT rule matches"
}

// hasRouteVNI reports whether the gateway has a route VNI: a second VNI, with
// infrastructure NAT on, that carries the traffic the VPC routes to it
// (uplink.vpcRoutes) and the gateway's traffic to private addresses.
func hasRouteVNI(gw *v1alpha1.VPCNetworkGateway) bool {
	return gw.Spec.Uplink != nil && len(gw.Spec.Uplink.VPCRoutes) > 0 && gw.Status.RouteVNIID != ""
}

var privatePrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16")}

// viaRouteVNI reports whether the router sends a packet to dst out of the route
// VNI: the gateway has one and dst is a private address.
func viaRouteVNI(gw *v1alpha1.VPCNetworkGateway, dst string) bool {
	if !hasRouteVNI(gw) {
		return false
	}
	a, err := netip.ParseAddr(dst)
	if err != nil {
		return false
	}
	for _, p := range privatePrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// GatewayInbound is where the gateway sends a packet that arrives on a public
// address: one-to-one first, then the port forwards in order.
func GatewayInbound(gw *v1alpha1.VPCNetworkGateway, p Packet) (target string, port int32, how string, ok bool) {
	nat := gw.Spec.NAT
	if nat == nil || gw.Spec.Uplink == nil {
		return "", 0, "", false
	}
	for _, r := range nat.OneToOne {
		if r.ExternalAddress == p.DstIP {
			return r.InternalAddress, p.DstPort, "one-to-one " + r.ExternalAddress, true
		}
	}
	for _, r := range nat.DNAT {
		external := r.ExternalAddress
		if external == "" {
			external = egressSNATAddress(gw)
		}
		if (external != "" && external != p.DstIP) || r.Protocol != p.Proto || r.ExternalPort != p.DstPort {
			continue
		}
		return r.InternalAddress, r.InternalPort, fmt.Sprintf("port forward %s %d to %s:%d", r.Protocol, r.ExternalPort, r.InternalAddress, r.InternalPort), true
	}
	return "", 0, "", false
}

// egressSNATAddress is the gateway's own public address: the floating IP, or
// the first address of its public address range.
func egressSNATAddress(gw *v1alpha1.VPCNetworkGateway) string {
	if gw.Status.FloatingIP != "" {
		return gw.Status.FloatingIP
	}
	if pfx, err := netip.ParsePrefix(gw.Status.PublicAddressRangeCIDR); err == nil {
		return pfx.Addr().String()
	}
	return ""
}

// peerTunnel finds the enabled connection of a provider gateway VPN that runs
// on gw and whose peer networks hold dst. A connection whose VPN is up (Ready
// or Degraded) wins over one that is not, so the result says "down" only when
// nothing carries the traffic.
func peerTunnel(gw *v1alpha1.VPCNetworkGateway, vpns []*v1alpha1.VPCSiteVPN, dst string) (vpn *v1alpha1.VPCSiteVPN, conn *v1alpha1.VPNConnectionSpec) {
	for _, v := range vpns {
		if v.Spec.Provider != "gateway" || v.Spec.GatewayRef != gw.Name || v.Namespace != gw.Namespace {
			continue
		}
		for i := range v.Spec.Connections {
			c := &v.Spec.Connections[i]
			if c.Enabled != nil && !*c.Enabled {
				continue
			}
			for _, n := range c.PeerNetworks {
				if !cidrHas(n, dst) {
					continue
				}
				if tunnelUp(v) {
					return v, c
				}
				if vpn == nil {
					vpn, conn = v, c
				}
			}
		}
	}
	return vpn, conn
}

func tunnelUp(v *v1alpha1.VPCSiteVPN) bool {
	return v.Status.Phase == "Ready" || v.Status.Phase == "Degraded"
}

// connStatus is the reported status of one connection, by name.
func connStatus(v *v1alpha1.VPCSiteVPN, name string) (v1alpha1.VPNConnectionStatus, bool) {
	for _, c := range v.Status.Connections {
		if c.Name == name {
			return c, true
		}
	}
	return v1alpha1.VPNConnectionStatus{}, false
}

// tunnelHop is the hop where a packet enters the tunnel, or is dropped because
// the tunnel is not up. It reads the connection's own state when the VPN
// reports one (Up is the only state that carries traffic), otherwise the whole
// VPN's phase. src is the packet's source before any translation.
func tunnelHop(vpn *v1alpha1.VPCSiteVPN, conn *v1alpha1.VPNConnectionSpec, src, dst string) Hop {
	h := hop("gateway", "ipsecTunnel", vpn.Name+"/"+conn.Name, "out")
	if st, ok := connStatus(vpn, conn.Name); ok && st.State != "" {
		if st.State != "Up" {
			h.Decision, h.Reason = Deny, fmt.Sprintf("the tunnel %s/%s is %s%s", vpn.Name, conn.Name, st.State, statusMessage(st))
			return h
		}
	} else if !tunnelUp(vpn) {
		phase := vpn.Status.Phase
		if phase == "" {
			phase = "Pending"
		}
		h.Decision, h.Reason = Deny, fmt.Sprintf("the tunnel %s/%s is not up (phase %s)", vpn.Name, conn.Name, phase)
		return h
	}
	if len(vpn.Spec.LocalNetworks) > 0 && !inLocalNetworks(vpn, conn, src) {
		h.Decision, h.Reason = Deny, fmt.Sprintf("source %s is not in the local networks of the tunnel (%s), so the tunnel does not carry it", src, strings.Join(vpn.Spec.LocalNetworks, ", "))
		return h
	}
	h.Decision, h.Reason = Forward, fmt.Sprintf("enters the tunnel to %s; the peer site decides the rest", conn.PeerAddress)
	if n := peerNetworkOf(conn, dst); n != "" {
		h.Rule = "peer network " + n
	}
	return h
}

func statusMessage(st v1alpha1.VPNConnectionStatus) string {
	if st.Message != "" {
		return " (" + st.Message + ")"
	}
	return ""
}

// inLocalNetworks: src is in a local network of the VPN, or in the local side
// of a translate entry (which maps it into the range the peer sees).
func inLocalNetworks(vpn *v1alpha1.VPCSiteVPN, conn *v1alpha1.VPNConnectionSpec, src string) bool {
	for _, n := range vpn.Spec.LocalNetworks {
		if cidrHas(n, src) {
			return true
		}
	}
	for _, tr := range conn.Translate {
		if cidrHas(tr.Local, src) {
			return true
		}
	}
	return false
}

func peerNetworkOf(conn *v1alpha1.VPNConnectionSpec, dst string) string {
	for _, n := range conn.PeerNetworks {
		if cidrHas(n, dst) {
			return n
		}
	}
	return ""
}

// tunnelNATHop shows the source address the peer sees: the gateway does not
// NAT tunnel traffic, but a translate entry maps the source's network onto the
// mapped range, keeping the source's place within it.
func tunnelNATHop(gw *v1alpha1.VPCNetworkGateway, conn *v1alpha1.VPNConnectionSpec, src string) Hop {
	h := hop("gateway", "gatewayNAT", gwName(gw), "out")
	h.Decision, h.Reason = Forward, "keeps its own address into the tunnel"
	for _, tr := range conn.Translate {
		if mapped, ok := translateAddress(tr, src); ok {
			h.Rule = "translate " + tr.Local
			h.Reason = fmt.Sprintf("leaves as %s (translate %s to %s)", mapped, tr.Local, tr.Mapped)
			break
		}
	}
	return h
}

// translateAddress maps src from tr.Local to the same place in tr.Mapped.
func translateAddress(tr v1alpha1.VPNTranslate, src string) (string, bool) {
	local, err1 := netip.ParsePrefix(tr.Local)
	mapped, err2 := netip.ParsePrefix(tr.Mapped)
	a, err3 := netip.ParseAddr(src)
	if err1 != nil || err2 != nil || err3 != nil || !a.Is4() || !local.Contains(a) || !mapped.Addr().Is4() {
		return "", false
	}
	base, from, to := local.Masked().Addr().As4(), a.As4(), mapped.Masked().Addr().As4()
	offset := binary.BigEndian.Uint32(from[:]) - binary.BigEndian.Uint32(base[:])
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], binary.BigEndian.Uint32(to[:])+offset)
	return netip.AddrFrom4(out).String(), true
}
