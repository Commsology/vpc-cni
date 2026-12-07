// Package gwlb holds the logic of the gateway load balancer engine that needs
// no API call: which load balancers a gateway serves, their members, and the
// router config they render to.
package gwlb

import (
	"fmt"
	"net/netip"
	"sort"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
)

// Bind is where a load balancer listens in the router: an address on a
// segment interface, or the floating IP on the uplink for a public one. The
// floating IP is bound on the uplink, so a public listener takes only traffic
// to it, not to the one-to-one NAT addresses that share the interface.
type Bind struct {
	Iface   string
	Address string
	Public  bool
}

// Admitted is a load balancer the gateway serves, and where.
type Admitted struct {
	LB        v1alpha1.VPCLoadBalancer
	Bind      Bind
	Reachable string // segment, vpc or internet
	// VIP is true when the address is not the gateway's own, so the router
	// must add it to the interface.
	VIP bool
}

// Ifaces returns the router's interface name of each gateway network, in spec
// order. The uplink, when present, is net1, so networks start at net2.
func Ifaces(gw *v1alpha1.VPCNetworkGateway) []string {
	base := 1
	if gw.Spec.Uplink != nil {
		base = 2
	}
	names := make([]string, len(gw.Spec.Networks))
	for i := range gw.Spec.Networks {
		names[i] = fmt.Sprintf("net%d", i+base)
	}
	return names
}

// Iface returns the router's interface on a gateway network.
func Iface(gw *v1alpha1.VPCNetworkGateway, network string) (string, bool) {
	for i, n := range gw.Spec.Networks {
		if n.Name == network {
			return Ifaces(gw)[i], true
		}
	}
	return "", false
}

// gatewayAddress is the gateway's own address on a network and its prefix.
// The prefix is invalid when the address has none.
func gatewayAddress(gw *v1alpha1.VPCNetworkGateway, network string) (netip.Addr, netip.Prefix) {
	for _, n := range gw.Spec.Networks {
		if n.Name != network {
			continue
		}
		if p, err := netip.ParsePrefix(n.Address); err == nil {
			return p.Addr(), p.Masked()
		}
		a, _ := netip.ParseAddr(n.Address)
		return a, netip.Prefix{}
	}
	return netip.Addr{}, netip.Prefix{}
}

// reserved are the gateway's own services on its address on each network.
var reserved = map[string]string{"udp/53": "DNS", "tcp/53": "DNS", "udp/67": "DHCP"}

// Admit says which load balancers of the gateway's namespace it serves and
// where each listens. Load balancers that name another gateway, are being
// deleted, or use another engine are left out. The rest are taken oldest
// first (then by name); one that cannot be served is refused with the reason,
// keyed by name. A port belongs to the first load balancer that claims it.
//
// inUse names the addresses already taken, keyed "<network>/<address>", with
// who holds each: VMs and DHCP leases. A VIP may not take one of them, nor an
// address of the gateway's DHCP pool or reservations, because the router
// would answer ARP for another machine's address.
func Admit(gw *v1alpha1.VPCNetworkGateway, lbs []v1alpha1.VPCLoadBalancer, networkKinds, inUse map[string]string) ([]Admitted, map[string]string) {
	var mine []v1alpha1.VPCLoadBalancer
	for _, l := range lbs {
		if l.Namespace == gw.Namespace && l.Spec.Placement.Gateway == gw.Name && l.DeletionTimestamp.IsZero() && lbpkg.IsGateway(l.Spec) {
			mine = append(mine, l)
		}
	}
	sort.SliceStable(mine, func(i, j int) bool {
		ti, tj := mine[i].CreationTimestamp.Time, mine[j].CreationTimestamp.Time
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return mine[i].Name < mine[j].Name
	})
	claimed := map[string]string{} // "<where> <proto>/<port>" → load balancer
	var out []Admitted
	refused := map[string]string{}
	for _, l := range mine {
		a, err := place(gw, l, networkKinds, inUse)
		if err == nil {
			err = claimPorts(gw, a, claimed)
		}
		if err != nil {
			refused[l.Name] = err.Error()
			continue
		}
		out = append(out, a)
	}
	return out, refused
}

func place(gw *v1alpha1.VPCNetworkGateway, l v1alpha1.VPCLoadBalancer, networkKinds, inUse map[string]string) (Admitted, error) {
	// Spec values reach the router config: check them here, whatever the
	// load balancer controller made of them.
	if err := lbpkg.Validate(l.Spec); err != nil {
		return Admitted{}, err
	}
	for i, p := range l.Spec.Pools {
		if _, ok := Iface(gw, p.Members.Network); !ok {
			return Admitted{}, fmt.Errorf("pools[%d].members.network: gateway %s is not attached to network %s, so it cannot reach the members", i, gw.Name, p.Members.Network)
		}
	}
	if l.Spec.Exposure == "public" {
		if gw.Spec.Uplink == nil || gw.Status.FloatingIP == "" {
			return Admitted{}, fmt.Errorf("placement.gateway: gateway %s has no floating IP", gw.Name)
		}
		return Admitted{LB: l, Bind: Bind{Iface: "net1", Address: gw.Status.FloatingIP, Public: true}, Reachable: "internet"}, nil
	}
	network := l.Spec.Placement.Network
	if l.Spec.SourceNAT == "transparent" && l.Spec.Exposure == "segment" {
		for _, p := range l.Spec.Pools {
			if p.Members.Network == network {
				return Admitted{}, fmt.Errorf("sourceNAT: clients on network %s reach pool %s's VMs directly, so their replies would skip the gateway; use sourceNAT automap", network, p.Name)
			}
		}
	}
	iface, ok := Iface(gw, network)
	if !ok {
		return Admitted{}, fmt.Errorf("placement.network: gateway %s is not attached to network %s", gw.Name, network)
	}
	own, prefix := gatewayAddress(gw, network)
	addr := own
	if l.Spec.Placement.VIP != "" {
		vip, err := netip.ParseAddr(l.Spec.Placement.VIP)
		switch {
		case err != nil:
			return Admitted{}, fmt.Errorf("placement.vip: %q is not an IPv4 address", l.Spec.Placement.VIP)
		case !prefix.IsValid():
			return Admitted{}, fmt.Errorf("placement.vip: the gateway's address on network %s has no prefix; write it as a CIDR to use a vip", network)
		case !prefix.Contains(vip) || vip == prefix.Addr() || vip == lastAddr(prefix):
			return Admitted{}, fmt.Errorf("placement.vip: %s is not a host address of network %s (%s)", vip, network, prefix)
		}
		if vip != own {
			if err := vipFree(gw, network, vip, networkKinds, inUse); err != nil {
				return Admitted{}, err
			}
		}
		addr = vip
	}
	reach := "segment"
	if l.Spec.Exposure == "vpc" {
		if networkKinds[network] != "LocalNet" && !routed(gw, prefix) {
			return Admitted{}, fmt.Errorf("placement.network: VPC clients cannot reach Layer2 network %s; add a VPC route through the gateway or use exposure segment", network)
		}
		reach = "vpc"
	}
	return Admitted{LB: l, Bind: Bind{Iface: iface, Address: addr.String()}, Reachable: reach, VIP: addr != own}, nil
}

// vipFree refuses a VIP that may belong to another machine. On a LocalNet
// network the VPC hands out addresses the gateway cannot see, so a VIP there
// waits for a VPC reserved IP (spec decision 40).
func vipFree(gw *v1alpha1.VPCNetworkGateway, network string, vip netip.Addr, networkKinds, inUse map[string]string) error {
	if networkKinds[network] == "LocalNet" {
		return fmt.Errorf("placement.vip: a VIP on LocalNet network %s is not supported yet; leave vip empty to use the gateway's address", network)
	}
	for _, n := range gw.Status.Networks {
		if n.Name != network || n.DHCP == nil || !n.DHCP.Enabled {
			continue
		}
		start, err1 := netip.ParseAddr(n.DHCP.PoolStart)
		end, err2 := netip.ParseAddr(n.DHCP.PoolEnd)
		if err1 == nil && err2 == nil && vip.Compare(start) >= 0 && vip.Compare(end) <= 0 {
			return fmt.Errorf("placement.vip: %s is in the DHCP pool of network %s (%s-%s); pick an address outside it", vip, network, start, end)
		}
	}
	for _, n := range gw.Spec.Networks {
		if n.Name != network || n.DHCP == nil {
			continue
		}
		for _, r := range n.DHCP.Reservations {
			if r.IP == vip.String() {
				return fmt.Errorf("placement.vip: %s is a DHCP reservation on network %s", vip, network)
			}
		}
	}
	if who := inUse[network+"/"+vip.String()]; who != "" {
		return fmt.Errorf("placement.vip: %s is used by %s on network %s", vip, who, network)
	}
	return nil
}

// routed says whether a gateway VPC route covers the network.
func routed(gw *v1alpha1.VPCNetworkGateway, network netip.Prefix) bool {
	if gw.Spec.Uplink == nil || !network.IsValid() {
		return false
	}
	for _, r := range gw.Spec.Uplink.VPCRoutes {
		if d, err := netip.ParsePrefix(r.Destination); err == nil && d.Bits() <= network.Bits() && d.Contains(network.Addr()) {
			return true
		}
	}
	return false
}

func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Addr().As4()
	host := uint32(1)<<(32-p.Bits()) - 1
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v |= host
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// claimPorts takes the listeners' ports at the load balancer's address, or
// fails naming the one that holds a port. Ports 53 and 67 on the gateway's own
// address belong to its DNS and DHCP.
func claimPorts(gw *v1alpha1.VPCNetworkGateway, a Admitted, claimed map[string]string) error {
	where, shown := a.Bind.Address, a.Bind.Address
	if a.Bind.Public {
		where, shown = "public", "the floating IP"
	}
	own, _ := gatewayAddress(gw, a.LB.Spec.Placement.Network)
	ownAddr := !a.Bind.Public && own.String() == a.Bind.Address
	for i, l := range a.LB.Spec.Listeners {
		proto := l.Protocol
		if proto != "udp" {
			proto = "tcp"
		}
		port := fmt.Sprintf("%s/%d", proto, l.Port)
		if who, ok := reserved[port]; ok && ownAddr {
			return fmt.Errorf("listeners[%d].port: %s port %d on %s is used by the gateway's %s", i, proto, l.Port, shown, who)
		}
		if a.Bind.Public && gw.Spec.NAT != nil {
			for _, d := range gw.Spec.NAT.DNAT {
				if (d.ExternalAddress == "" || d.ExternalAddress == a.Bind.Address) && d.ExternalPort == l.Port && d.Protocol == proto {
					return fmt.Errorf("listeners[%d].port: %s port %d on the floating IP is used by the gateway's port forward to %s", i, proto, l.Port, d.InternalAddress)
				}
			}
		}
		if holder, ok := claimed[where+" "+port]; ok && holder != a.LB.Name {
			return fmt.Errorf("listeners[%d].port: %s port %d on %s is used by load balancer %s", i, proto, l.Port, shown, holder)
		}
	}
	for _, l := range a.LB.Spec.Listeners {
		proto := l.Protocol
		if proto != "udp" {
			proto = "tcp"
		}
		claimed[fmt.Sprintf("%s %s/%d", where, proto, l.Port)] = a.LB.Name
	}
	return nil
}

// CheckStatic allows a static member only in the subnet of one of the
// gateway's LocalNet networks, or in a range the admin allows, and never on a
// VM of another namespace. Anything else, such as a worker node, could
// otherwise be put behind a public load balancer (spec decision 22). subnets
// are the networks' subnets as the cluster admin set them on the networks; the
// gateway's own address prefix does not count, because whoever edits the
// gateway sets it. foreign maps an address to the namespaces whose VMs hold it.
func CheckStatic(gw *v1alpha1.VPCNetworkGateway, l v1alpha1.VPCLoadBalancer, admin []netip.Prefix, subnets map[string]netip.Prefix, foreign map[string]map[string]bool) error {
	allowed := append([]netip.Prefix(nil), admin...)
	for _, n := range gw.Spec.Networks {
		if p, ok := subnets[n.Name]; ok {
			allowed = append(allowed, p)
		}
	}
	for i, p := range l.Spec.Pools {
		for j, s := range p.Members.Static {
			field := fmt.Sprintf("pools[%d].members.static[%d].address", i, j)
			addr, err := netip.ParseAddr(s.Address)
			if err != nil {
				return fmt.Errorf("%s: %q is not an IPv4 address", field, s.Address)
			}
			var others []string
			for ns := range foreign[addr.String()] {
				if ns != l.Namespace {
					others = append(others, ns)
				}
			}
			if len(others) > 0 {
				sort.Strings(others)
				return fmt.Errorf("%s: %s belongs to a VM in namespace %s", field, s.Address, others[0])
			}
			in := false
			for _, a := range allowed {
				if a.Contains(addr) {
					in = true
				}
			}
			if !in {
				return fmt.Errorf("%s: %s is not in the subnet of a LocalNet network of gateway %s, nor in a range the admin allows (loadBalancer.staticMemberCIDRs)", field, s.Address, gw.Name)
			}
		}
	}
	return nil
}
