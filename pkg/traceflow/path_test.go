package traceflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var snapAt = time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

func openACL(id string) vpc.NetworkACL {
	return vpc.NetworkACL{ID: id, Name: id, Rules: []vpc.NetworkACLRule{
		{Name: "all-out", Direction: "outbound", Action: "allow", Protocol: "all", Source: "0.0.0.0/0", Destination: "0.0.0.0/0"},
		{Name: "all-in", Direction: "inbound", Action: "allow", Protocol: "all", Source: "0.0.0.0/0", Destination: "0.0.0.0/0"},
	}}
}

func vni(id, ip, subnet string) vpc.VNI {
	return vpc.VNI{ID: id, Name: id, PrimaryIP: vpc.ReservedIP{Address: ip}, SubnetID: subnet, SecurityGroupIDs: []string{"sg-open"}}
}

// world: LocalNet subnet sA (no public gateway) with VMs a (floating IP) and
// a2; LocalNet subnet sB (public gateway) with VM b; the gateway app/gw with
// uplink VNI vU in sU, a floating IP and a port forward tcp 80 -> c:8080; Layer2
// VMs c and c2 on app/l2 and d on app/l2b behind it; VM p on the pod network.
func world() (Inputs, map[string]End) {
	vA, vA2, vB, vU := vni("vA", "10.254.50.10", "sA"), vni("vA2", "10.254.50.11", "sA"), vni("vB", "10.250.0.5", "sB"), vni("vU", "10.251.3.245", "sU")
	gw := &v1alpha1.VPCNetworkGateway{}
	gw.Namespace, gw.Name = "app", "gw"
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "up"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		SNAT: []v1alpha1.SNATRule{{Source: "10.254.51.0/22"}},
		DNAT: []v1alpha1.DNATRule{{Protocol: "tcp", ExternalPort: 80, InternalAddress: "10.254.51.10", InternalPort: 8080}},
	}
	gw.Status.FloatingIP, gw.Status.UplinkVNIID = "150.1.1.1", "vU"
	in := Inputs{
		VPC: VPCView{
			Subnets: map[string]vpc.Subnet{
				"sA": {ID: "sA", Name: "sA", CIDR: "10.254.50.0/24", NetworkACLID: "aclA", RoutingTableID: "rt", Zone: "eu-de-3"},
				"sB": {ID: "sB", Name: "sB", CIDR: "10.250.0.0/24", NetworkACLID: "aclB", RoutingTableID: "rt", Zone: "eu-de-3", PublicGatewayID: "pgw-1", PublicGatewayName: "pgw"},
				"sU": {ID: "sU", Name: "sU", CIDR: "10.251.3.240/28", NetworkACLID: "aclU", RoutingTableID: "rt", Zone: "eu-de-3"},
			},
			ACLs:        map[string]vpc.NetworkACL{"aclA": openACL("aclA"), "aclB": openACL("aclB"), "aclU": openACL("aclU")},
			Groups:      map[string]SecurityGroup{"sg-open": {ID: "sg-open", Name: "open", Rules: []vpc.SecurityGroupRule{{ID: "o", Direction: "outbound", Protocol: "all"}, {ID: "i", Direction: "inbound", Protocol: "all"}}}},
			Tables:      map[string]vpc.RoutingTable{"rt": {ID: "rt", Name: "main"}},
			Routes:      map[string][]vpc.Route{"rt": {{Name: "to-l2", Destination: "10.254.51.0/22", Action: "deliver", NextHop: "10.251.3.245", Zone: "eu-de-3"}}},
			FloatingIPs: []vpc.FloatingIP{{Address: "150.1.1.10", Target: "vA", Name: "fip-a"}},
			VNIs:        map[string]vpc.VNI{"vU": vU},
			FetchedAt:   snapAt,
		},
		Gateways: map[string]*v1alpha1.VPCNetworkGateway{"app/gw": gw},
	}
	lab := func(n string) map[string]string { return map[string]string{"kubevirt.io/domain": n} }
	vm := func(name, ip, topo, nad string, v *vpc.VNI) End {
		e := End{VM: &VMRef{Namespace: "app", Name: name, Interface: "nic1"}, Address: ip, Topology: topo, Network: nad, FWNetwork: nad, VNI: v, Labels: lab(name)}
		if topo == "layer2" {
			e.Gateway = "app/gw"
		}
		return e
	}
	ends := map[string]End{
		"a":  vm("a", "10.254.50.10", "localnet", "app/vlan50", &vA),
		"a2": vm("a2", "10.254.50.11", "localnet", "app/vlan50", &vA2),
		"b":  vm("b", "10.250.0.5", "localnet", "app/vlan10", &vB),
		"c":  vm("c", "10.254.51.10", "layer2", "app/l2", nil),
		"c2": vm("c2", "10.254.51.11", "layer2", "app/l2", nil),
		"d":  vm("d", "10.254.52.10", "layer2", "app/l2b", nil),
		"p":  vm("p", "10.128.0.9", "primary", "", nil),
	}
	for _, e := range ends {
		in.Known = append(in.Known, e)
	}
	return in, ends
}

func kinds(r Result) []string {
	var out []string
	for _, h := range r.Hops {
		k := h.Kind
		if h.Direction == "reply" {
			k += "(reply)"
		}
		out = append(out, k)
	}
	return out
}

func trace(t *testing.T, in Inputs, src, dst End, proto string, port int32) Result {
	t.Helper()
	in.Src, in.Dst, in.Packet = src, dst, Packet{Proto: proto, DstPort: port}
	return Trace(in)
}

func want(t *testing.T, r Result, verdict Verdict, ks ...string) {
	t.Helper()
	if got := kinds(r); !reflect.DeepEqual(got, ks) {
		t.Errorf("hops\n got %v\nwant %v", got, ks)
	}
	if r.Verdict != verdict {
		t.Errorf("verdict %s, want %s (path %q)", r.Verdict, verdict, r.Path)
	}
	if r.VPCDataAt != snapAt {
		t.Errorf("vpcDataAt %v", r.VPCDataAt)
	}
}

func addr(a string) End { return End{Address: a} }

func TestTrace_LocalNetToVPCAddress(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["a"], e["b"], "tcp", 443), Allowed,
		"firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "networkACL", "securityGroup",
		"firewallPolicy", "ovnPolicy", "networkACL(reply)", "networkACL(reply)", "guest")
}

func TestTrace_LocalNetToInternet_FloatingIP(t *testing.T) {
	in, e := world()
	r := trace(t, in, e["a"], addr("1.1.1.1"), "tcp", 443)
	want(t, r, Allowed, "firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "exit", "networkACL(reply)", "guest")
	if !strings.Contains(r.Hops[5].Reason, "150.1.1.10") {
		t.Errorf("exit %+v", r.Hops[5])
	}
}

func TestTrace_LocalNetToInternet_PublicGateway(t *testing.T) {
	in, e := world()
	r := trace(t, in, e["b"], addr("1.1.1.1"), "tcp", 443)
	want(t, r, Allowed, "firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "exit", "networkACL(reply)", "guest")
	if !strings.Contains(r.Hops[5].Reason, "pgw") {
		t.Errorf("exit %+v", r.Hops[5])
	}
}

func TestTrace_LocalNetToInternet_NoWayOut(t *testing.T) {
	in, e := world()
	r := trace(t, in, e["a2"], addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Kind != "exit" {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

func TestTrace_InternetToLocalNet(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, addr("1.1.1.1"), e["a"], "tcp", 443), Allowed,
		"floatingIP", "networkACL", "securityGroup", "firewallPolicy", "ovnPolicy", "networkACL(reply)", "guest")
}

func TestTrace_InternetToLocalNet_NoFloatingIP(t *testing.T) {
	in, e := world()
	r := trace(t, in, addr("1.1.1.1"), e["a2"], "tcp", 443)
	if r.Verdict != Blocked || r.FirstBlock != 0 || r.Hops[0].Kind != "floatingIP" {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

func TestTrace_Layer2ToInternet(t *testing.T) {
	in, e := world()
	r := trace(t, in, e["c"], addr("1.1.1.1"), "tcp", 443)
	want(t, r, Allowed, "firewallPolicy", "ovnPolicy", "gatewayFirewall", "gatewayNAT", "securityGroup", "networkACL", "route", "exit", "networkACL(reply)", "guest")
	if !strings.Contains(r.Hops[3].Reason, "150.1.1.1") {
		t.Errorf("NAT %+v", r.Hops[3])
	}
}

func TestTrace_InternetToLayer2_PortForward(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, addr("1.1.1.1"), e["c"], "tcp", 80), Allowed,
		"floatingIP", "networkACL", "securityGroup", "gatewayNAT", "gatewayFirewall", "firewallPolicy", "ovnPolicy", "networkACL(reply)", "guest")
	r := trace(t, in, addr("1.1.1.1"), e["c"], "tcp", 81)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Kind != "gatewayNAT" {
		t.Fatalf("port 81: %s %v", r.Verdict, kinds(r))
	}
}

func TestTrace_SameLayer2(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["c"], e["c2"], "tcp", 22), Allowed, "firewallPolicy", "ovnPolicy", "firewallPolicy", "ovnPolicy", "guest")
}

func TestTrace_SameLocalNetSubnet(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["a"], e["a2"], "tcp", 22), Allowed,
		"firewallPolicy", "ovnPolicy", "securityGroup", "securityGroup", "firewallPolicy", "ovnPolicy", "guest")
}

// Two VMs in one LocalNet subnet on one worker: the packet stays on that
// worker, so the VPC security groups never see it (measured on ROVS
// 2026-10-19 and in T19 case 2). On two workers the groups apply.
func TestTrace_SameLocalNetSubnet_SameWorkerSkipsSecurityGroups(t *testing.T) {
	in, e := world()
	in.VPC.Groups["sg-shut"] = SecurityGroup{ID: "sg-shut", Name: "shut", Rules: []vpc.SecurityGroupRule{{ID: "o", Direction: "outbound", Protocol: "all"}}}
	shut := *e["a2"].VNI
	shut.SecurityGroupIDs = []string{"sg-shut"}
	a, a2 := e["a"], e["a2"]
	a2.VNI = &shut
	a.Node, a2.Node = "w1", "w1"
	r := trace(t, in, a, a2, "tcp", 22)
	want(t, r, Allowed, "firewallPolicy", "ovnPolicy", "securityGroup", "firewallPolicy", "ovnPolicy", "guest")
	if h := r.Hops[2]; h.Decision != Allow || !strings.Contains(h.Reason, "w1") {
		t.Errorf("security group hop %+v", h)
	}
	a2.Node = "w2"
	want(t, trace(t, in, a, a2, "tcp", 22), Blocked, "firewallPolicy", "ovnPolicy", "securityGroup", "securityGroup", "guest")
}

func TestTrace_BetweenLayer2OnOneGateway(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["c"], e["d"], "tcp", 22), Allowed,
		"firewallPolicy", "ovnPolicy", "gatewayFirewall", "firewallPolicy", "ovnPolicy", "guest")
}

func TestTrace_LocalNetToLayer2(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["a"], e["c"], "tcp", 8080), Allowed,
		"firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "networkACL", "securityGroup", "gatewayFirewall",
		"firewallPolicy", "ovnPolicy", "networkACL(reply)", "networkACL(reply)", "guest")
}

// With a route VNI the VPC route delivers to it, not to the uplink VNI.
func TestTrace_LocalNetToLayer2_ThroughTheRouteVNI(t *testing.T) {
	in, e := world()
	gw := in.Gateways["app/gw"]
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "10.254.51.0/22"}}
	gw.Status.RouteVNIID = "vR"
	in.VPC.VNIs["vR"] = vni("vR", "10.251.3.246", "sU")
	in.VPC.Routes["rt"][0].NextHop = "10.251.3.246"
	want(t, trace(t, in, e["a"], e["c"], "tcp", 8080), Allowed,
		"firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "networkACL", "securityGroup", "gatewayFirewall",
		"firewallPolicy", "ovnPolicy", "networkACL(reply)", "networkACL(reply)", "guest")
	in.VPC.Routes["rt"][0].NextHop = "10.251.3.245" // still the uplink: the route is stale
	if r := trace(t, in, e["a"], e["c"], "tcp", 8080); r.Verdict != Blocked {
		t.Errorf("a route to the uplink VNI of a gateway with a route VNI must not pass: %s", r.Verdict)
	}
}

func TestTrace_PrimaryNetwork(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["p"], addr("1.1.1.1"), "tcp", 443), CannotTell, "ovnPolicy", "beyond", "guest")
}

func TestTrace_BeyondVPC(t *testing.T) {
	in, e := world()
	want(t, trace(t, in, e["a"], addr("192.168.5.5"), "tcp", 443), CannotTell,
		"firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "beyond", "guest")
}

func TestTrace_NoVNIIsCannotTell(t *testing.T) {
	in, e := world()
	a := e["a"]
	a.VNI = nil
	r := trace(t, in, a, addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != CannotTell {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

func TestTrace_AddressResolvesToVM(t *testing.T) {
	in, e := world()
	r := trace(t, in, e["a"], addr("10.250.0.5"), "tcp", 443)
	if got := kinds(r); len(got) < 8 || got[7] != "firewallPolicy" {
		t.Fatalf("the address of VM b was not traced as VM b: %v", got)
	}
}

func TestTrace_ACLReplyHops(t *testing.T) {
	in, e := world()
	acl := in.VPC.ACLs["aclA"]
	acl.Rules = []vpc.NetworkACLRule{{Name: "out-443", Direction: "outbound", Action: "allow", Protocol: "tcp", Source: "0.0.0.0/0", Destination: "0.0.0.0/0", PortMin: i64(443), PortMax: i64(443)}}
	in.VPC.ACLs["aclA"] = acl
	r := trace(t, in, e["a"], addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Direction != "reply" {
		t.Fatalf("the reply had no inbound rule but got %s %v", r.Verdict, kinds(r))
	}
}

func TestTrace_GuestHopLast(t *testing.T) {
	in, e := world()
	r := trace(t, in, e["a"], e["b"], "tcp", 443)
	if last := r.Hops[len(r.Hops)-1]; last.Kind != "guest" {
		t.Fatalf("last hop %+v", last)
	}
}

func TestTrace_NoRouteDataIsNotChecked(t *testing.T) {
	in, e := world()
	in.VPC.Tables = nil
	r := trace(t, in, e["a"], e["b"], "tcp", 443)
	if r.Verdict != CannotTell || r.Hops[4].Kind != "route" || r.Hops[4].Decision != NotChecked {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

// The admin policy count is asked for the side, the peer and the packet, so a
// policy that cannot touch this packet adds no hop.
func TestTrace_AdminCountSeesDirectionAndPacket(t *testing.T) {
	in, e := world()
	var asked []string
	in.AdminCount = func(ns string, _ map[string]string, dir, peer string, p Packet) int {
		asked = append(asked, dir+" "+peer+" "+p.Proto)
		return 0
	}
	trace(t, in, e["a"], e["b"], "tcp", 443)
	if len(asked) != 2 || asked[0] != "out 10.250.0.5 tcp" || asked[1] != "in 10.254.50.10 tcp" {
		t.Fatalf("asked %v", asked)
	}
}

// The uplink has no infrastructure NAT: a packet still carrying a private
// source cannot reach the internet.
func TestTrace_Layer2WithoutSNATCannotReachInternet(t *testing.T) {
	in, e := world()
	in.Gateways["app/gw"].Spec.NAT.SNAT = nil
	r := trace(t, in, e["c"], addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Kind != "exit" {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

// A deliver route to a device this tool cannot see into ends what can be checked.
func TestTrace_DeliverRouteToApplianceNotChecked(t *testing.T) {
	in, e := world()
	in.VPC.Routes["rt"] = append(in.VPC.Routes["rt"], vpc.Route{Name: "via-fw", Destination: "0.0.0.0/0", Action: "deliver", NextHop: "10.250.0.99", Zone: "eu-de-3"})
	r := trace(t, in, e["a"], addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != CannotTell || kinds(r)[4] != "route" || r.Hops[4].Decision != NotChecked {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

// One Layer2 CUDN has one NAD per namespace: VMs in two namespaces on it share
// one network and never pass the gateway.
func TestTrace_SameLayer2CUDNAcrossNamespaces(t *testing.T) {
	in, e := world()
	c, c2 := e["c"], e["c2"]
	c.NetworkKey, c2.NetworkKey = "cudn/l2", "cudn/l2"
	c2.Network = "other/l2"
	want(t, trace(t, in, c, c2, "tcp", 22), Allowed, "firewallPolicy", "ovnPolicy", "firewallPolicy", "ovnPolicy", "guest")
}

func TestTrace_AmbiguousAddressIsNotAVM(t *testing.T) {
	in, e := world()
	twin := e["b"]
	twin.VM = &VMRef{Namespace: "other", Name: "b-twin", Interface: "nic1"}
	in.Known = append(in.Known, twin)
	r := trace(t, in, e["a"], addr("10.250.0.5"), "tcp", 443)
	for _, h := range r.Hops[2:] {
		if h.Kind == "firewallPolicy" {
			t.Fatalf("an address two VMs share was traced as one of them: %v", kinds(r))
		}
	}
}

func TestTrace_VMWithoutAddressCannotTell(t *testing.T) {
	in, e := world()
	a := e["a"]
	a.Address = ""
	r := trace(t, in, a, addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != CannotTell {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}
