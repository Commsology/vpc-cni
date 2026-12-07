package gwlb

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

var kinds = map[string]string{"l2a": "Layer2", "ln": "LocalNet"}

func gateway() *v1alpha1.VPCNetworkGateway {
	return &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{Name: "gw1", Namespace: "a"},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Uplink: &v1alpha1.UplinkSpec{Network: "up"},
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "l2a", Kind: "ClusterUserDefinedNetwork", Address: "10.1.0.1/24"},
				{Name: "ln", Kind: "ClusterUserDefinedNetwork", Address: "10.2.0.1/24"},
			},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{FloatingIP: "149.81.1.2"},
	}
}

// lb is a segment load balancer in namespace a on gw1 and network l2a, tcp/80,
// created at minute m.
func lb(name string, m int) v1alpha1.VPCLoadBalancer {
	return v1alpha1.VPCLoadBalancer{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "a", CreationTimestamp: metav1.NewTime(time.Date(2026, 10, 25, 10, m, 0, 0, time.UTC))},
		Spec: v1alpha1.VPCLoadBalancerSpec{
			Exposure:  "segment",
			Placement: v1alpha1.LBPlacement{Gateway: "gw1", Network: "l2a"},
			Listeners: []v1alpha1.LBListener{{Name: "web", Protocol: "tcp", Port: 80, Pool: "web"}},
			Pools: []v1alpha1.LBPool{{Name: "web", Protocol: "tcp",
				Members: v1alpha1.LBMembers{Selector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, Network: "l2a", Port: 8080},
				Monitor: v1alpha1.LBMonitor{Type: "tcp"}}},
		},
	}
}

// inUse is the addresses tests treat as taken on each network.
var inUse = map[string]string{"l2a/10.1.0.30": "VM web9"}

func admitOne(t *testing.T, gw *v1alpha1.VPCNetworkGateway, l v1alpha1.VPCLoadBalancer) (Admitted, string) {
	t.Helper()
	ad, refused := Admit(gw, []v1alpha1.VPCLoadBalancer{l}, kinds, inUse)
	if r, ok := refused[l.Name]; ok {
		return Admitted{}, r
	}
	if len(ad) != 1 {
		t.Fatalf("admitted %d, refused %v", len(ad), refused)
	}
	return ad[0], ""
}

func TestAdmit_SkipsOthers(t *testing.T) {
	other := lb("other-ns", 0)
	other.Namespace = "b"
	otherGW := lb("other-gw", 0)
	otherGW.Spec.Placement.Gateway = "gw2"
	gone := lb("gone", 0)
	now := metav1.Now()
	gone.DeletionTimestamp = &now
	alb := lb("alb", 0)
	alb.Spec.Engine = "vpc-alb"
	ad, refused := Admit(gateway(), []v1alpha1.VPCLoadBalancer{other, otherGW, gone, alb}, kinds, inUse)
	if len(ad) != 0 || len(refused) != 0 {
		t.Fatalf("admitted %v refused %v", ad, refused)
	}
}

func TestAdmit_SegmentBind(t *testing.T) {
	a, why := admitOne(t, gateway(), lb("web", 0))
	if why != "" || a.Bind != (Bind{Iface: "net2", Address: "10.1.0.1"}) || a.Reachable != "segment" {
		t.Fatalf("got %+v %q", a, why)
	}
	l := lb("web", 0)
	l.Spec.Placement.VIP = "10.1.0.10"
	if a, _ := admitOne(t, gateway(), l); a.Bind.Address != "10.1.0.10" {
		t.Fatalf("vip: %+v", a.Bind)
	}
	l.Spec.Placement.Network = "ln"
	l.Spec.Placement.VIP = ""
	l.Spec.Pools[0].Members.Network = "ln"
	if a, _ := admitOne(t, gateway(), l); a.Bind != (Bind{Iface: "net3", Address: "10.2.0.1"}) {
		t.Fatalf("ln: %+v", a.Bind)
	}
}

func TestAdmit_VPCReachable(t *testing.T) {
	l := lb("web", 0)
	l.Spec.Exposure = "vpc"
	l.Spec.Placement.Network = "ln"
	if a, why := admitOne(t, gateway(), l); why != "" || a.Reachable != "vpc" {
		t.Fatalf("LocalNet: %+v %q", a, why)
	}
	l.Spec.Placement.Network = "l2a"
	_, why := admitOne(t, gateway(), l)
	if !strings.HasPrefix(why, "placement.network: VPC clients cannot reach Layer2 network l2a") {
		t.Fatalf("Layer2 without route: %q", why)
	}
	gw := gateway()
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "10.1.0.0/16"}}
	if a, why := admitOne(t, gw, l); why != "" || a.Reachable != "vpc" {
		t.Fatalf("Layer2 with route: %+v %q", a, why)
	}
}

func TestAdmit_NetworkNotOnGateway(t *testing.T) {
	l := lb("web", 0)
	l.Spec.Placement.Network = "x"
	if _, why := admitOne(t, gateway(), l); why != "placement.network: gateway gw1 is not attached to network x" {
		t.Fatalf("got %q", why)
	}
	l = lb("web", 0)
	l.Spec.Pools[0].Members.Network = "x"
	if _, why := admitOne(t, gateway(), l); !strings.HasPrefix(why, "pools[0].members.network: gateway gw1 is not attached to network x") {
		t.Fatalf("got %q", why)
	}
}

func TestAdmit_VIPOutsideNetwork(t *testing.T) {
	for _, vip := range []string{"10.9.0.5", "10.1.0.0", "10.1.0.255"} {
		l := lb("web", 0)
		l.Spec.Placement.VIP = vip
		if _, why := admitOne(t, gateway(), l); !strings.HasPrefix(why, "placement.vip: ") {
			t.Errorf("%s: got %q", vip, why)
		}
	}
	gw := gateway()
	gw.Spec.Networks[0].Address = "10.1.0.1"
	l := lb("web", 0)
	l.Spec.Placement.VIP = "10.1.0.10"
	if _, why := admitOne(t, gw, l); !strings.HasPrefix(why, "placement.vip: ") {
		t.Errorf("no prefix: got %q", why)
	}
}

func TestAdmit_VIPTaken(t *testing.T) {
	gw := gateway()
	gw.Status.Networks = []v1alpha1.RouterNetworkStatus{{Name: "l2a", DHCP: &v1alpha1.DHCPNetworkStatus{Enabled: true, PoolStart: "10.1.0.100", PoolEnd: "10.1.0.200"}}}
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Reservations: []v1alpha1.DHCPStaticReservation{{MAC: "02:00:00:00:00:09", IP: "10.1.0.40"}}}
	cases := map[string]string{
		"10.1.0.150": "placement.vip: 10.1.0.150 is in the DHCP pool of network l2a (10.1.0.100-10.1.0.200); pick an address outside it",
		"10.1.0.40":  "placement.vip: 10.1.0.40 is a DHCP reservation on network l2a",
		"10.1.0.30":  "placement.vip: 10.1.0.30 is used by VM web9 on network l2a",
	}
	for vip, want := range cases {
		l := lb("web", 0)
		l.Spec.Placement.VIP = vip
		if _, why := admitOne(t, gw, l); why != want {
			t.Errorf("%s: got %q", vip, why)
		}
	}
	l := lb("web", 0)
	l.Spec.Placement.Network, l.Spec.Placement.VIP = "ln", "10.2.0.10"
	l.Spec.Pools[0].Members.Network = "ln"
	if _, why := admitOne(t, gw, l); why != "placement.vip: a VIP on LocalNet network ln is not supported yet; leave vip empty to use the gateway's address" {
		t.Errorf("LocalNet vip: got %q", why)
	}
}

func TestAdmit_Public(t *testing.T) {
	l := lb("web", 0)
	l.Spec.Exposure = "public"
	l.Spec.Placement.Network = ""
	l.Spec.Listeners[0].Port = 80
	a, why := admitOne(t, gateway(), l)
	if why != "" || a.Bind != (Bind{Iface: "net1", Address: "149.81.1.2", Public: true}) || a.Reachable != "internet" {
		t.Fatalf("got %+v %q", a, why)
	}
	fwd := gateway()
	fwd.Spec.NAT = &v1alpha1.GatewayNAT{DNAT: []v1alpha1.DNATRule{{ExternalPort: 80, InternalAddress: "10.1.0.5", InternalPort: 80, Protocol: "tcp"}}}
	if _, why := admitOne(t, fwd, l); why != "listeners[0].port: tcp port 80 on the floating IP is used by the gateway's port forward to 10.1.0.5" {
		t.Fatalf("port forward clash: got %q", why)
	}
	fwd.Spec.NAT.DNAT[0].ExternalAddress = "149.81.9.9"
	if _, why := admitOne(t, fwd, l); why != "" {
		t.Fatalf("a forward on another address does not clash: %q", why)
	}
	gw := gateway()
	gw.Status.FloatingIP = ""
	if _, why := admitOne(t, gw, l); why != "placement.gateway: gateway gw1 has no floating IP" {
		t.Fatalf("got %q", why)
	}
}

func TestAdmit_PortClash(t *testing.T) {
	a, b := lb("a", 1), lb("b", 2)
	ad, refused := Admit(gateway(), []v1alpha1.VPCLoadBalancer{b, a}, kinds, inUse)
	if len(ad) != 1 || ad[0].LB.Name != "a" {
		t.Fatalf("admitted %v", ad)
	}
	if refused["b"] != "listeners[0].port: tcp port 80 on 10.1.0.1 is used by load balancer a" {
		t.Fatalf("got %q", refused["b"])
	}

	same1, same2 := lb("y", 1), lb("x", 1) // equal times: name decides
	_, refused = Admit(gateway(), []v1alpha1.VPCLoadBalancer{same1, same2}, kinds, inUse)
	if _, ok := refused["y"]; !ok {
		t.Fatalf("want y refused, got %v", refused)
	}

	u := lb("u", 2)
	u.Spec.Listeners[0].Protocol = "udp"
	u.Spec.Pools[0].Protocol = "udp"
	u.Spec.Pools[0].Monitor.Type = "udp"
	if _, refused := Admit(gateway(), []v1alpha1.VPCLoadBalancer{a, u}, kinds, inUse); len(refused) != 0 {
		t.Fatalf("udp/80 and tcp/80 must not clash: %v", refused)
	}

	for _, c := range []struct {
		proto string
		port  int32
		who   string
	}{{"udp", 53, "DNS"}, {"tcp", 53, "DNS"}, {"udp", 67, "DHCP"}} {
		d := lb("d", 0)
		d.Spec.Listeners[0].Protocol, d.Spec.Listeners[0].Port = c.proto, c.port
		d.Spec.Pools[0].Protocol = c.proto
		if c.proto == "udp" {
			d.Spec.Pools[0].Monitor.Type = "udp"
		}
		if _, why := admitOne(t, gateway(), d); why != "listeners[0].port: "+c.proto+" port "+fmt.Sprint(c.port)+" on 10.1.0.1 is used by the gateway's "+c.who {
			t.Errorf("%s/%d: got %q", c.proto, c.port, why)
		}
	}
	d := lb("d", 0)
	d.Spec.Placement.VIP = "10.1.0.10"
	d.Spec.Listeners[0].Port = 53
	if _, why := admitOne(t, gateway(), d); why != "" {
		t.Errorf("port 53 on a VIP is free: %q", why)
	}

	p1, p2 := lb("p1", 1), lb("p2", 2)
	for _, p := range []*v1alpha1.VPCLoadBalancer{&p1, &p2} {
		p.Spec.Exposure, p.Spec.Placement.Network = "public", ""
	}
	if _, refused := Admit(gateway(), []v1alpha1.VPCLoadBalancer{p1, p2}, kinds, inUse); refused["p2"] != "listeners[0].port: tcp port 80 on the floating IP is used by load balancer p1" {
		t.Fatalf("public clash: %v", refused)
	}
}

// The gateway renders spec values into the router config, so it runs the same
// checks as the load balancer controller and never trusts that one ran.
func TestAdmit_InvalidSpecRefused(t *testing.T) {
	l := lb("web", 0)
	l.Spec.Listeners[0].Protocol, l.Spec.Pools[0].Protocol = "http", "http"
	l.Spec.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "r", Match: v1alpha1.LBMatch{Path: "/x\n    external-check command /bin/sh"}, Action: "reject"}}
	if _, why := admitOne(t, gateway(), l); !strings.HasPrefix(why, "listeners[0].rules[0].match.path: ") {
		t.Fatalf("got %q", why)
	}
}

// A static member must be on one of the gateway's networks, or in a range the
// admin allows, and never another namespace's VM: else a public load balancer
// could publish a worker node or another team's VM (spec decision 22).
func TestCheckStatic(t *testing.T) {
	admin := []netip.Prefix{netip.MustParsePrefix("192.168.50.0/24")}
	// Only the cluster admin's subnet of a LocalNet network counts; a gateway's
	// own address prefix is set by whoever edits the gateway.
	subnets := map[string]netip.Prefix{"ln": netip.MustParsePrefix("10.2.0.0/24")}
	foreign := map[string]map[string]bool{"10.2.0.77": {"a": true, "b": true}}
	cases := map[string]string{
		"10.2.0.50":    "",
		"192.168.50.9": "",
		"10.1.0.50":    "pools[0].members.static[0].address: 10.1.0.50 is not in the subnet of a LocalNet network of gateway gw1, nor in a range the admin allows (loadBalancer.staticMemberCIDRs)",
		"10.243.0.4":   "pools[0].members.static[0].address: 10.243.0.4 is not in the subnet of a LocalNet network of gateway gw1, nor in a range the admin allows (loadBalancer.staticMemberCIDRs)",
		"10.2.0.77":    "pools[0].members.static[0].address: 10.2.0.77 belongs to a VM in namespace b",
	}
	for addr, want := range cases {
		l := lb("web", 0)
		l.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: addr}}
		got := ""
		if err := CheckStatic(gateway(), l, admin, subnets, foreign); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s: got %q want %q", addr, got, want)
		}
	}
	// A gateway that widens its own prefix gains nothing.
	gw := gateway()
	gw.Spec.Networks[0].Address = "10.1.0.1/8"
	l := lb("web", 0)
	l.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.243.0.4"}}
	if CheckStatic(gw, l, admin, subnets, foreign) == nil {
		t.Error("a wide gateway prefix must not allow a worker address")
	}
}

// On its own network a client reaches the members directly, so with the
// client's address kept their replies skip the gateway and the client drops
// them.
func TestAdmit_TransparentOnTheMembersNetworkRefused(t *testing.T) {
	l := lb("web", 0)
	l.Spec.SourceNAT = "transparent"
	if _, why := admitOne(t, gateway(), l); why != "sourceNAT: clients on network l2a reach pool web's VMs directly, so their replies would skip the gateway; use sourceNAT automap" {
		t.Fatalf("got %q", why)
	}
	l.Spec.Exposure, l.Spec.Placement.Network = "public", ""
	if _, why := admitOne(t, gateway(), l); why != "" {
		t.Fatalf("public: %q", why)
	}
}
