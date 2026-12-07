// Package vpnrules holds the checks on a VPCSiteVPN that do not depend on who
// runs the VPN. The site VPN reconciler and the gateway reconciler both use it.
package vpnrules

import (
	"fmt"
	"net/netip"
	"regexp"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwipsec"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var hostNameRE = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// ValidateGateway checks a provider gateway VPCSiteVPN and the gateway it
// names. uplinkCIDR is the CIDR of the gateway's uplink subnet, resolved by the
// caller, or "" when unknown. The error text is the status message. It does no
// I/O.
func ValidateGateway(vpn *v1alpha1.VPCSiteVPN, gw *v1alpha1.VPCNetworkGateway, uplinkCIDR string) error {
	spec := vpn.Spec

	if gw == nil {
		return fmt.Errorf("gatewayRef %q does not name a VPCNetworkGateway in this namespace", spec.GatewayRef)
	}
	if gw.Spec.Uplink == nil {
		return fmt.Errorf("gateway %q has no spec.uplink; a VPN to a peer site needs the gateway's VPC uplink", spec.GatewayRef)
	}
	if gw.Status.FloatingIP == "" && gw.Status.PublicAddressRangeCIDR == "" {
		return fmt.Errorf("gateway %q needs a floating IP or a public address range for the peer to reach", spec.GatewayRef)
	}

	local, err := ParsePrefixes("localNetworks", spec.LocalNetworks)
	if err != nil {
		return err
	}
	if spec.Mode == "policy" && len(local) == 0 {
		return fmt.Errorf("localNetworks is required in policy mode")
	}
	var site []netip.Prefix
	for _, n := range gw.Spec.Networks {
		if p, err := netip.ParsePrefix(n.Address); err == nil {
			site = append(site, p.Masked())
		}
	}
	if p, err := netip.ParsePrefix(uplinkCIDR); err == nil {
		site = append(site, p.Masked())
	}
	for _, l := range local {
		if !insideAny(l, site) {
			return fmt.Errorf("localNetwork %s is not inside any network or the uplink subnet of gateway %q", l, spec.GatewayRef)
		}
	}

	if err := CheckConnections(spec.Connections, local, true); err != nil {
		return err
	}
	for _, c := range spec.Connections {
		if err := CheckTranslate(c, local, site); err != nil {
			return err
		}
	}
	return nil
}

// CheckConnections checks the connections against each other and the local
// networks: unique names, a valid peer address (a public IPv4 literal when
// publicPeer is set, else an IPv4 address or host name), a pre-shared key or certificate reference (a certificate only for a
// provider gateway), and peer networks that overlap nothing.
func CheckConnections(conns []v1alpha1.VPNConnectionSpec, local []netip.Prefix, publicPeer bool) error {
	taken := local
	names := map[string]bool{}
	for _, c := range conns {
		if names[c.Name] {
			return fmt.Errorf("duplicate connection name %q", c.Name)
		}
		names[c.Name] = true

		if !ValidPeerAddress(c.PeerAddress) {
			return fmt.Errorf("connection %q: peerAddress %q is neither an IPv4 address nor a host name",
				c.Name, c.PeerAddress)
		}
		if publicPeer {
			a, err := netip.ParseAddr(c.PeerAddress)
			if err != nil || !a.Is4() {
				return fmt.Errorf("connection %q: peerAddress must be a public IPv4 address for provider gateway, not %q", c.Name, c.PeerAddress)
			}
			if !isPublic(a) {
				return fmt.Errorf("connection %q: peerAddress %s is not a public address", c.Name, a)
			}
		}
		if c.PSKRef == nil && c.CertRef == "" {
			return fmt.Errorf("connection %q: set pskRef or certRef", c.Name)
		}
		if c.PSKRef != nil && c.CertRef != "" {
			return fmt.Errorf("connection %q: set either pskRef or certRef, not both", c.Name)
		}
		if c.CertRef != "" && !publicPeer {
			return fmt.Errorf("connection %q: certRef is for provider gateway only; use pskRef", c.Name)
		}
		if c.PSKRef != nil && (c.PSKRef.Name == "" || c.PSKRef.Key == "") {
			return fmt.Errorf("connection %q: pskRef needs a Secret name and key", c.Name)
		}
		if len(c.PeerNetworks) == 0 {
			return fmt.Errorf("connection %q: peerNetworks must list at least one CIDR", c.Name)
		}
		peer, err := ParsePrefixes(fmt.Sprintf("connection %q peerNetworks", c.Name), c.PeerNetworks)
		if err != nil {
			return err
		}
		for _, p := range peer {
			if p.Bits() == 0 {
				return fmt.Errorf("connection %q: a default route (0.0.0.0/0) cannot be a peer network; it would send all traffic into the tunnel", c.Name)
			}
			for _, other := range taken {
				if p.Overlaps(other) {
					return fmt.Errorf("connection %q: peer network %s and %s overlap", c.Name, p, other)
				}
			}
			taken = append(taken, p)
		}
	}
	return nil
}

// ParsePrefixes parses IPv4 CIDRs. A CIDR with host bits set is refused: the
// strings reach the gateway pod as they are, and the pod refuses its whole
// config over one. field names the spec field in the error.
func ParsePrefixes(field string, in []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(in))
	for _, s := range in {
		p, err := netip.ParsePrefix(s)
		if err != nil || !p.Addr().Is4() {
			return nil, fmt.Errorf("%s: %q is not an IPv4 CIDR", field, s)
		}
		if p != p.Masked() {
			return nil, fmt.Errorf("%s: %s has host bits set; use %s", field, s, p.Masked())
		}
		out = append(out, p)
	}
	return out, nil
}

// ValidPeerAddress is true for an IPv4 address or a host name.
func ValidPeerAddress(s string) bool {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Is4()
	}
	return len(s) <= 253 && hostNameRE.MatchString(s)
}

// notPublic are the IPv4 ranges that are not private, loopback or link-local
// and still cannot be a peer on the internet.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

func isPublic(a netip.Addr) bool {
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func insideAny(p netip.Prefix, in []netip.Prefix) bool {
	for _, o := range in {
		if o.Bits() <= p.Bits() && o.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// Older is true when a is the older VPN (creation time, then name). Where two
// VPNs on one gateway cannot both run, the older one is the one that runs.
func Older(a, b *v1alpha1.VPCSiteVPN) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}

// CheckTranslate checks the address translation of connection c. Each local
// range must lie inside a local network. Its mapped range must be as large as
// it, and must overlap no other mapped range of the connection, no peer
// network and no site network (the gateway's own networks and uplink subnet),
// or the pod could not tell them apart.
func CheckTranslate(c v1alpha1.VPNConnectionSpec, local, site []netip.Prefix) error {
	if len(c.Translate) == 0 {
		return nil
	}
	peer, err := ParsePrefixes(fmt.Sprintf("connection %q peerNetworks", c.Name), c.PeerNetworks)
	if err != nil {
		return err
	}
	var mapped, locals []netip.Prefix
	for _, t := range c.Translate {
		l, err := ParsePrefixes(fmt.Sprintf("connection %q translate local", c.Name), []string{t.Local})
		if err != nil {
			return err
		}
		m, err := ParsePrefixes(fmt.Sprintf("connection %q translate mapped", c.Name), []string{t.Mapped})
		if err != nil {
			return err
		}
		if !insideAny(l[0], local) {
			return fmt.Errorf("connection %q: translate local %s is not inside any of localNetworks", c.Name, l[0])
		}
		if l[0].Bits() != m[0].Bits() {
			return fmt.Errorf("connection %q: translate %s to %s must be the same size", c.Name, l[0], m[0])
		}
		for _, o := range locals {
			if l[0].Overlaps(o) {
				return fmt.Errorf("connection %q: translate local %s overlaps translate local %s", c.Name, l[0], o)
			}
		}
		for _, o := range mapped {
			if m[0].Overlaps(o) {
				return fmt.Errorf("connection %q: mapped range %s overlaps %s of another translation", c.Name, m[0], o)
			}
		}
		for _, o := range peer {
			if m[0].Overlaps(o) {
				return fmt.Errorf("connection %q: mapped range %s overlaps peer network %s", c.Name, m[0], o)
			}
		}
		for _, o := range site {
			if m[0].Overlaps(o) {
				return fmt.Errorf("connection %q: mapped range %s overlaps %s on the gateway side", c.Name, m[0], o)
			}
		}
		mapped = append(mapped, m[0])
		locals = append(locals, l[0])
	}
	return nil
}

// MappedLocal is the local networks of vpn as the peer of connection c sees
// them. For each local network it lists the mapped range of every translation
// inside it, then what is left of the network (as the fewest prefixes, in
// address order). A network with no translation is listed as it is.
func MappedLocal(vpn *v1alpha1.VPCSiteVPN, c v1alpha1.VPNConnectionSpec) []string {
	out := make([]string, 0, len(vpn.Spec.LocalNetworks))
	for _, n := range vpn.Spec.LocalNetworks {
		net, err := netip.ParsePrefix(n)
		if err != nil {
			out = append(out, n)
			continue
		}
		net = net.Masked()
		var holes []netip.Prefix
		var inside []string
		for _, t := range c.Translate {
			l, err := netip.ParsePrefix(t.Local)
			if err != nil || !insideAny(l.Masked(), []netip.Prefix{net}) {
				continue
			}
			holes = append(holes, l.Masked())
			inside = append(inside, t.Mapped)
		}
		if len(holes) == 0 {
			out = append(out, n)
			continue
		}
		out = append(out, inside...)
		for _, r := range subtract(net, holes) {
			out = append(out, r.String())
		}
	}
	return out
}

// subtract is p without the holes, as the fewest prefixes in address order.
// A prefix that is not IPv4 is left as it is.
func subtract(p netip.Prefix, holes []netip.Prefix) []netip.Prefix {
	if !p.Addr().Is4() {
		return []netip.Prefix{p}
	}
	touched := false
	for _, h := range holes {
		if h.Bits() <= p.Bits() && h.Contains(p.Addr()) {
			return nil
		}
		if h.Overlaps(p) {
			touched = true
		}
	}
	if !touched {
		return []netip.Prefix{p}
	}
	lo := netip.PrefixFrom(p.Addr(), p.Bits()+1)
	a := p.Addr().As4()
	bit := p.Bits() // zero-based index of the bit that splits p
	a[bit/8] |= 0x80 >> (bit % 8)
	hi := netip.PrefixFrom(netip.AddrFrom4(a), p.Bits()+1)
	return append(subtract(lo, holes), subtract(hi, holes)...)
}

// ConflictsWith says why vpn cannot run on its gateway next to the VPNs already
// accepted there, or returns nil. Two VPNs conflict when their peer networks
// overlap, when their mapped ranges overlap, or when they use one peer address
// with different pre-shared key Secrets, a key in one and a certificate in the
// other, or different certificates (a peer is told apart by its address alone). The error names the
// other VPN; it is the status message of the VPN that is left out.
func ConflictsWith(vpn *v1alpha1.VPCSiteVPN, accepted []*v1alpha1.VPCSiteVPN) error {
	for _, other := range accepted {
		for _, c := range vpn.Spec.Connections {
			for _, oc := range other.Spec.Connections {
				if c.PeerAddress == oc.PeerAddress {
					if err := sameAuth(other.Name, c, oc); err != nil {
						return err
					}
				}
				if m, o, ok := overlappingMapped(c.Translate, oc.Translate); ok {
					return fmt.Errorf("left out: mapped range %s overlaps %s of VPN %q on the same gateway; the older VPN keeps the gateway",
						m, o, other.Name)
				}
				if c.PeerAddress == oc.PeerAddress && !samePSK(c.PSKRef, oc.PSKRef) {
					return fmt.Errorf("left out: VPN %q already uses peer %s with a different pre-shared key (%s, here %s); a peer address can have only one key on a gateway",
						other.Name, c.PeerAddress, pskLabel(oc.PSKRef), pskLabel(c.PSKRef))
				}
				if p, o, ok := overlapping(c.PeerNetworks, oc.PeerNetworks); ok {
					return fmt.Errorf("left out: peer network %s overlaps %s of VPN %q on the same gateway; the older VPN keeps the gateway",
						p, o, other.Name)
				}
			}
		}
	}
	return nil
}

// sameAuth says why connections c and oc, to one peer address, cannot share a
// gateway when one uses a certificate; it is nil when neither does.
func sameAuth(otherVPN string, c, oc v1alpha1.VPNConnectionSpec) error {
	switch {
	case c.CertRef == "" && oc.CertRef == "":
		return nil
	case c.CertRef != "" && oc.CertRef != "" && c.CertRef != oc.CertRef:
		return fmt.Errorf("left out: VPN %q already uses peer %s with certificate %q (here %q); a peer address can have only one certificate on a gateway",
			otherVPN, c.PeerAddress, oc.CertRef, c.CertRef)
	case c.CertRef != "" && oc.CertRef != "":
		return nil
	}
	return fmt.Errorf("left out: VPN %q already uses peer %s with a different kind of credential (pre-shared key in one, certificate in the other); a peer address can use only one",
		otherVPN, c.PeerAddress)
}

func overlappingMapped(a, b []v1alpha1.VPNTranslate) (string, string, bool) {
	for _, x := range a {
		for _, y := range b {
			px, err := netip.ParsePrefix(x.Mapped)
			if err != nil {
				continue
			}
			if py, err := netip.ParsePrefix(y.Mapped); err == nil && px.Overlaps(py) {
				return x.Mapped, y.Mapped, true
			}
		}
	}
	return "", "", false
}

func overlapping(a, b []string) (string, string, bool) {
	for _, x := range a {
		px, err := netip.ParsePrefix(x)
		if err != nil {
			continue
		}
		for _, y := range b {
			if py, err := netip.ParsePrefix(y); err == nil && px.Overlaps(py) {
				return x, y, true
			}
		}
	}
	return "", "", false
}

// GatewayConn is connection c of vpn as gwipsec renders it, logging in with
// cred. The local networks are the ones the peer sees (MappedLocal); the
// translations themselves go to the pod's nft.
func GatewayConn(vpn *v1alpha1.VPCSiteVPN, c v1alpha1.VPNConnectionSpec, enabled bool, cred gwipsec.Credentials) gwipsec.Conn {
	conn := gwipsec.Conn{
		VPN: vpn.Name, Name: c.Name, Mode: vpn.Spec.Mode, Enabled: enabled,
		PeerAddress: c.PeerAddress, LocalNetworks: MappedLocal(vpn, c), PeerNetworks: c.PeerNetworks,
		Cred: cred, PeerID: c.PeerID,
	}
	for _, t := range c.Translate {
		conn.Translate = append(conn.Translate, gwipsec.Translate{Local: t.Local, Mapped: t.Mapped})
	}
	if c.IKE != nil {
		conn.IKE = c.IKE.Proposals
	}
	if c.ESP != nil {
		conn.ESP = c.ESP.Proposals
	}
	if c.DPD != nil {
		conn.DPDInterval, conn.DPDTimeout = c.DPD.IntervalSeconds, c.DPD.TimeoutSeconds
	}
	return conn
}

// samePSK reports whether two connections name the same key; no key equals no key.
func samePSK(a, b *v1alpha1.SecretKeyRef) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// pskLabel names a key as Secret/key for a message, or "no key" when there is none.
func pskLabel(r *v1alpha1.SecretKeyRef) string {
	if r == nil {
		return "no key"
	}
	return r.Name + "/" + r.Key
}

// CheckPeerNetworksAgainstVPC refuses a peer network that overlaps a subnet or
// an address prefix of the VPC, or an IBM service range: a route to it would
// take someone else's traffic. A range that cannot be read is refused too, so
// the check never passes because it could not be made.
func CheckPeerNetworksAgainstVPC(conns []v1alpha1.VPNConnectionSpec, subnets []vpc.Subnet, prefixes []vpc.AddressPrefix) error {
	type reserved struct {
		what string
		cidr netip.Prefix
	}
	var held []reserved
	for _, s := range subnets {
		p, err := netip.ParsePrefix(s.CIDR)
		if err != nil {
			return fmt.Errorf("subnet %q of this VPC has no readable range (%q); peer networks cannot be checked against it", s.Name, s.CIDR)
		}
		held = append(held, reserved{fmt.Sprintf("subnet %q (%s) of this VPC", s.Name, s.CIDR), p})
	}
	for _, a := range prefixes {
		p, err := netip.ParsePrefix(a.CIDR)
		if err != nil {
			return fmt.Errorf("address prefix %q of this VPC has no readable range (%q); peer networks cannot be checked against it", a.Name, a.CIDR)
		}
		held = append(held, reserved{fmt.Sprintf("address prefix %q (%s) of this VPC", a.Name, a.CIDR), p})
	}
	for _, p := range ibmServiceRanges {
		held = append(held, reserved{fmt.Sprintf("IBM Cloud service range %s", p), p})
	}
	for _, c := range conns {
		for _, cidr := range c.PeerNetworks {
			peer, err := netip.ParsePrefix(cidr)
			if err != nil {
				continue // CheckConnections has already refused it
			}
			for _, h := range held {
				if peer.Masked().Overlaps(h.cidr) {
					return fmt.Errorf("connection %q: peer network %s overlaps %s; a route to it would take that traffic", c.Name, cidr, h.what)
				}
			}
		}
	}
	return nil
}

// ibmServiceRanges are the address ranges IBM Cloud uses for its own private
// services. A route to one would cut the VPC off from them.
var ibmServiceRanges = []netip.Prefix{
	netip.MustParsePrefix("161.26.0.0/16"),
	netip.MustParsePrefix("166.8.0.0/14"),
}
