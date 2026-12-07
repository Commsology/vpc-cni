package networkgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const routePodCIDR = "10.240.2.0/24"

// routePodGateway is a gateway with an uplink VNI and a route VNI, one workload
// network (so net1 is the uplink, net2 the workload, net3 the route VNI).
func routePodGateway() *v1alpha1.VPCNetworkGateway {
	gw := routedGateway("gw", "ns", nil)
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		NoNAT: []v1alpha1.NoNATRule{{Source: "10.99.0.0/24", Destination: "10.250.0.0/16"}},
		SNAT:  []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}, {Source: "10.98.0.0/24", TranslatedAddress: "150.1.1.9"}},
		DNAT:  []v1alpha1.DNATRule{{Protocol: "tcp", ExternalPort: 80, InternalAddress: "10.99.0.5", InternalPort: 8080}},
	}
	gw.Status.UplinkMAC, gw.Status.UplinkIP = "fa:16:3e:00:00:01", "10.240.2.4"
	gw.Status.FloatingIP = "150.1.1.1"
	gw.Status.RouteVNIID, gw.Status.RouteMAC, gw.Status.RouteIP = "vni-route", "fa:16:3e:00:00:02", "10.240.2.5"
	return gw
}

func withoutRouteVNI(gw *v1alpha1.VPCNetworkGateway) *v1alpha1.VPCNetworkGateway {
	c := gw.DeepCopy()
	c.Status.RouteVNIID, c.Status.RouteMAC, c.Status.RouteIP = "", "", ""
	return c
}

func TestRoutePod_RouteVNIIsTheLastMACOnlyAttachment(t *testing.T) {
	gw := routePodGateway()
	var atts []multusAttachment
	if err := json.Unmarshal([]byte(buildPod(gw, "img", "c", routePodCIDR).Annotations["k8s.v1.cni.cncf.io/networks"]), &atts); err != nil {
		t.Fatal(err)
	}
	if len(atts) != 3 {
		t.Fatalf("want uplink, workload and route attachments, got %+v", atts)
	}
	if atts[0].MAC != "fa:16:3e:00:00:01" || atts[1].Name != "l2" {
		t.Errorf("net1 stays the uplink and net2 the workload: %+v", atts)
	}
	last := atts[2]
	if last.Name != routeNADName(gw) || last.Namespace != gw.Spec.Uplink.Namespace || last.MAC != "fa:16:3e:00:00:02" || len(last.IPs) != 0 {
		t.Errorf("route attachment must be the route NAD, MAC only: %+v", last)
	}
	if got := routeIface(gw); got != "net3" {
		t.Errorf("routeIface = %q, want net3", got)
	}
	if got := routeIface(withoutRouteVNI(gw)); got != "" {
		t.Errorf("routeIface without a route VNI = %q, want empty", got)
	}
}

// A gateway without a route VNI must build the same pod whatever the route
// status says: byte for byte what it built before the route VNI existed.
func TestRoutePod_WithoutRouteVNIThePodIsUnchanged(t *testing.T) {
	plain := withoutRouteVNI(routePodGateway())
	noRoutes := routePodGateway()
	noRoutes.Spec.Uplink.VPCRoutes = nil // stale route status must be ignored
	halfKnown := withoutRouteVNI(routePodGateway())
	halfKnown.Status.RouteMAC = "fa:16:3e:00:00:02" // the address is not known yet

	want := buildPod(plain, "img", "c", routePodCIDR)
	for name, gw := range map[string]*v1alpha1.VPCNetworkGateway{"no vpcRoutes": noRoutes, "address unknown": halfKnown} {
		got := buildPod(gw, "img", "c", routePodCIDR)
		a, _ := json.Marshal(want.Spec)
		b, _ := json.Marshal(got.Spec)
		if string(a) != string(b) || want.Annotations["k8s.v1.cni.cncf.io/networks"] != got.Annotations["k8s.v1.cni.cncf.io/networks"] {
			t.Errorf("%s: pod differs from the plain gateway's", name)
		}
	}
	if cmd := want.Spec.InitContainers[0].Command[2]; cmd != "echo 1 > /proc/sys/net/ipv4/ip_forward" {
		t.Errorf("init container command changed: %q", cmd)
	}
	script := want.Spec.Containers[0].Command[2]
	for _, bad := range []string{"10.0.0.0/8", "onlink"} {
		if strings.Contains(script, bad) {
			t.Errorf("script of a gateway without a route VNI contains %q", bad)
		}
	}
	// Source NAT is limited to the uplink; no other interface is matched.
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "oifname") && !strings.Contains(line, `ip nat postrouting`) {
			t.Errorf("an interface match outside source NAT: %q", line)
		}
		if strings.Contains(line, "oifname") && !strings.Contains(line, `oifname "net1"`) {
			t.Errorf("source NAT must match the uplink net1 only: %q", line)
		}
	}
	if strings.Count(script, "dev net1") == 0 || strings.Contains(script, "dev net3") {
		t.Errorf("script must only use net1 and net2:\n%s", script)
	}
}

func TestRoutePod_InitScriptAddressesAndRoutesTheRouteVNI(t *testing.T) {
	script := strings.ReplaceAll(buildVNGInitScript(routePodGateway(), routePodCIDR), "'", "")
	for _, want := range []string{
		"ip addr replace 10.240.2.5/24 dev net3",
		"ip route replace default via 10.240.2.1 dev net1 onlink",
		"ip route replace 10.0.0.0/8 via 10.240.2.1 dev net3 onlink",
		"ip route replace 172.16.0.0/12 via 10.240.2.1 dev net3 onlink",
		"ip route replace 192.168.0.0/16 via 10.240.2.1 dev net3 onlink",
		"ip route replace 10.240.2.0/24 dev net3",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	// The subnet route is swapped last, after both addresses and the default route.
	if strings.Index(script, "ip route replace 10.240.2.0/24 dev net3") < strings.Index(script, "ip route replace 192.168.0.0/16") {
		t.Error("the uplink subnet must move to the route VNI after the other routes are set")
	}
}

func TestRoutePod_SNATOnlyLeavingThroughTheUplink(t *testing.T) {
	script := strings.ReplaceAll(buildVNGInitScript(routePodGateway(), routePodCIDR), "'", "")
	for _, want := range []string{
		`ip saddr 10.99.0.0/24 oifname "net1" snat to 150.1.1.1`,
		`ip saddr 10.98.0.0/24 oifname "net1" snat to 150.1.1.9`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "prerouting") && strings.Contains(line, "oifname") {
			t.Errorf("port forwards are not tied to an output interface: %q", line)
		}
		if strings.Contains(line, "10.250.0.0/16") && strings.Contains(line, "oifname") {
			t.Errorf("no-NAT rules are unchanged: %q", line)
		}
	}
	// Masquerade fallback and one-to-one outbound are tied to the uplink as well.
	gw := routePodGateway()
	gw.Status.FloatingIP = ""
	gw.Spec.NAT.OneToOne = []v1alpha1.OneToOneRule{{InternalAddress: "10.99.0.7", ExternalAddress: "150.2.2.3"}}
	s := strings.ReplaceAll(buildVNGNATScript(gw.Spec.NAT, egressSNATAddress(gw), "net1"), "'", "")
	if !strings.Contains(s, `ip saddr 10.99.0.0/24 oifname "net1" masquerade`) || !strings.Contains(s, `ip saddr 10.99.0.7 oifname "net1" snat to 150.2.2.3`) {
		t.Errorf("masquerade and one-to-one outbound must match the uplink:\n%s", s)
	}
}

// The route VNI may send any source into the VPC, so the router must not pass
// on a source a VM could fake: reverse-path checks stay strict on the gateway's
// own networks (loose only on the two VPC-facing interfaces, where VPC traffic
// can arrive on either), and anything leaving through the route VNI must come
// from one of the gateway's own networks.
func TestRoutePod_SourceChecksStayStrictOnTheGatewaysNetworks(t *testing.T) {
	gw := routePodGateway()
	cmd := buildPod(gw, "img", "c", routePodCIDR).Spec.InitContainers[0].Command[2]
	for _, want := range []string{
		"echo 1 > /proc/sys/net/ipv4/ip_forward",
		"echo 0 > /proc/sys/net/ipv4/conf/all/rp_filter",
		"echo 1 > /proc/sys/net/ipv4/conf/default/rp_filter",
		"echo 2 > /proc/sys/net/ipv4/conf/net1/rp_filter",
		"echo 2 > /proc/sys/net/ipv4/conf/net3/rp_filter",
		"echo 1 > /proc/sys/net/ipv4/conf/net2/rp_filter",
		"/proc/sys/net/ipv4/conf/net1/arp_ignore",
		"/proc/sys/net/ipv4/conf/net3/arp_ignore",
		"/proc/sys/net/ipv4/conf/net3/arp_announce",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("init command lacks %q: %s", want, cmd)
		}
	}
	script := buildVNGInitScript(gw, routePodCIDR)
	var nets []string
	for _, n := range gw.Spec.Networks {
		nets = append(nets, netip.MustParsePrefix(n.Address).Masked().String())
	}
	want := `nft add rule ip gwroute forward oifname "net3" ip saddr != { ` + strings.Join(nets, ", ") + ` } drop`
	if !strings.Contains(script, want) {
		t.Errorf("script lacks %q:\n%s", want, script)
	}
	if strings.Contains(buildVNGInitScript(withoutRouteVNI(gw), routePodCIDR), "gwroute") {
		t.Error("a gateway without a route VNI gets no source filter")
	}
}

func TestRoutePod_AppearingRouteVNIRecreatesThePod(t *testing.T) {
	r := &Reconciler{ClusterID: "c", GatewayImage: "img"}
	gw := withoutRouteVNI(routePodGateway())
	existing := r.buildDesiredPod(gw, routePodCIDR)
	if r.podNeedsRecreation(existing, gw, routePodCIDR) {
		t.Fatal("an unchanged gateway must not churn")
	}
	gw.Status.RouteVNIID, gw.Status.RouteMAC, gw.Status.RouteIP = "vni-route", "fa:16:3e:00:00:02", "10.240.2.5"
	if !r.podNeedsRecreation(existing, gw, routePodCIDR) {
		t.Error("a route VNI that appears must recreate the pod")
	}
	changed := r.buildDesiredPod(gw, routePodCIDR)
	gw.Status.RouteMAC = "fa:16:3e:00:00:99"
	if !r.podNeedsRecreation(changed, gw, routePodCIDR) {
		t.Error("a route VNI that changes must recreate the pod")
	}
}

func TestRoutePod_PodWaitsForTheRouteVNIAddress(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.vpc.CreateVNIFn = func(_ context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
		ip := "10.240.2.4"
		if strings.Contains(o.Name, "rvni") {
			ip = "0.0.0.0"
		}
		return &vpc.VNI{ID: o.Name, MACAddress: "fa:16:3e:00:00:0" + fmt.Sprint(len(o.Name)%9), PrimaryIP: vpc.ReservedIP{Address: ip}}, nil
	}
	rig.vpc.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: id, MACAddress: "fa:16:3e:aa:aa:aa", PrimaryIP: vpc.ReservedIP{Address: "0.0.0.0"}}, nil
	}
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if got := rig.podNames(t, "ns"); len(got) != 0 {
		t.Errorf("no pod before the route VNI has an address, got %v", got)
	}
}

// vpcRoutes next hop

func nextHopRig(t *testing.T) (*haRig, *[]vpc.CreateRouteOptions) {
	t.Helper()
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	var got []vpc.CreateRouteOptions
	rig.vpc.CreateRouteFn = func(_ context.Context, _, _ string, o vpc.CreateRouteOptions) (*vpc.Route, error) {
		got = append(got, o)
		return &vpc.Route{ID: "route-" + o.Destination, Destination: o.Destination}, nil
	}
	return rig, &got
}

func TestRouteNextHop_VPCRoutesPointAtTheRouteVNI(t *testing.T) {
	rig, created := nextHopRig(t)
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	gw := rig.gateway(t, "gw", "ns")
	if len(*created) == 0 {
		t.Fatal("no VPC route was created")
	}
	for _, o := range *created {
		if o.NextHopIP != gw.Status.RouteIP || o.NextHopIP == gw.Status.UplinkIP {
			t.Errorf("route %s next hop = %s, want the route VNI address %s (uplink %s)", o.Destination, o.NextHopIP, gw.Status.RouteIP, gw.Status.UplinkIP)
		}
	}
}

func TestRouteNextHop_NoRouteVNIKeepsTheUplinkAddress(t *testing.T) {
	gw := uplinkGateway("gw2", "ns", nil)
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "10.254.30.0/24"}}
	gw.Status.UplinkIP = "10.240.2.4" // a gateway that predates the route VNI
	if got := vpcRouteNextHop(gw); got != "10.240.2.4" {
		t.Errorf("without a route VNI the next hop is the uplink address, got %q", got)
	}
}

func TestRouteNextHop_NotCreatedWhileTheRouteAddressIsUnknown(t *testing.T) {
	rig, created := nextHopRig(t)
	gw := routePodGateway()
	gw.Status.RouteIP = ""
	rig.r.VPCID = "vpc-123"
	if err := rig.r.reconcileUplinkShared(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(*created) != 0 {
		t.Errorf("a VPC route must not be created before the route VNI address is known: %+v", *created)
	}
}

func TestRouteNextHop_PARIngressRouteStaysOnTheUplink(t *testing.T) {
	rig, created := nextHopRig(t)
	gw := routePodGateway()
	gw.Status.IngressRoutingTableID, gw.Status.PublicAddressRangeCIDR = "rt-ingress", "150.2.2.0/29"
	if err := rig.r.ensureIngressRoute(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if len(*created) != 1 || (*created)[0].NextHopIP != "10.240.2.4" {
		t.Errorf("the public address range route delivers to the uplink VNI: %+v", *created)
	}
}

func TestRouteNextHop_FailoverMovesVPCRoutesToTheNewActivesRouteAddress(t *testing.T) {
	rig := newFailoverRig(t)
	ctx := context.Background()
	gw := &v1alpha1.VPCNetworkGateway{}
	if err := rig.cl.Get(ctx, types.NamespacedName{Name: "gw", Namespace: "ns"}, gw); err != nil {
		t.Fatal(err)
	}
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "10.254.30.0/24"}}
	if err := rig.cl.Update(ctx, gw); err != nil {
		t.Fatal(err)
	}
	gw.Status.HighAvailability.Members[0].RouteIP, gw.Status.HighAvailability.Members[1].RouteIP = "10.240.2.14", "10.240.2.15"
	gw.Status.RouteIP = "10.240.2.14"
	if err := rig.cl.Status().Update(ctx, gw); err != nil {
		t.Fatal(err)
	}
	hop := map[string]string{"route-1": "10.240.2.14", "route-p": "10.240.2.4"}
	rig.vpc.ListRoutesFn = func(_ context.Context, _, rt string) ([]vpc.Route, error) {
		if rt == "rt-ingress" {
			return []vpc.Route{{ID: "route-p", NextHop: hop["route-p"]}}, nil
		}
		return []vpc.Route{{ID: "route-1", NextHop: hop["route-1"]}}, nil
	}
	rig.vpc.UpdateRouteFn = func(_ context.Context, _, _, id string, o vpc.UpdateRouteOptions) (*vpc.Route, error) {
		hop[id] = o.NextHopIP
		rig.moved = append(rig.moved, id+"->"+o.NextHopIP)
		return &vpc.Route{ID: id, NextHop: o.NextHopIP}, nil
	}
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3)
	want := map[string]bool{"route-1->10.240.2.15": true, "route-p->10.240.2.5": true}
	for _, m := range rig.moved {
		delete(want, m)
	}
	if len(want) != 0 {
		t.Errorf("routes not moved as expected: missing %v (moved: %v)", want, rig.moved)
	}
}
