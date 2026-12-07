package traceflow

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// managedVPN is a managed (provider vpc) VPCSiteVPN with one connection c1 whose
// VPC connection ID is conn-1, reported in the state given.
func managedVPN(mode, state string) *v1alpha1.VPCSiteVPN {
	v := &v1alpha1.VPCSiteVPN{}
	v.Namespace, v.Name = "app", "site"
	v.Spec.Provider, v.Spec.Mode = "vpc", mode
	v.Spec.LocalNetworks = []string{"10.254.50.0/24"}
	v.Spec.Connections = []v1alpha1.VPNConnectionSpec{{Name: "c1", PeerAddress: "203.0.113.9", PeerNetworks: []string{"192.168.50.0/24"}}}
	v.Status.Phase = "Ready"
	if state != "" {
		v.Status.Connections = []v1alpha1.VPNConnectionStatus{{Name: "c1", ID: "conn-1", State: state, Message: "peer not answering"}}
	}
	return v
}

func withVPNRoute(in *Inputs) {
	r := routeTo("to-site", "192.168.50.0/24", "")
	r.NextHopVPNConnectionID = "conn-1"
	in.VPC.Routes["rt"] = append(in.VPC.Routes["rt"], r)
}

func TestTrace_ManagedVPNRouteUp(t *testing.T) {
	in, e := world()
	withVPNRoute(&in)
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("route", "Up")}
	r := trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	want(t, r, Allowed, "firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "vpnConnection", "guest")
	h := hopOf(t, r, "vpnConnection")
	if h.Decision != Forward || h.Name != "app/site/c1" || !strings.Contains(h.Reason, "Up") ||
		!strings.Contains(h.Reason, "192.168.50.0/24") || !strings.Contains(h.Reason, "203.0.113.9") {
		t.Errorf("hop %+v", h)
	}
}

func TestTrace_ManagedVPNRouteDownIsBlockedWithTheMessage(t *testing.T) {
	for _, state := range []string{"Down", "Connecting", "Disabled"} {
		in, e := world()
		withVPNRoute(&in)
		in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("route", state)}
		r := trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
		h := hopOf(t, r, "vpnConnection")
		if r.Verdict != Blocked || h.Decision != Deny || !strings.Contains(h.Reason, state) || !strings.Contains(h.Reason, "peer not answering") {
			t.Errorf("%s: verdict %s hop %+v", state, r.Verdict, h)
		}
	}
}

func TestTrace_ManagedVPNNoStateIsNotChecked(t *testing.T) {
	in, e := world()
	withVPNRoute(&in)
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("route", "")}
	r := trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	if h := hopOf(t, r, "vpnConnection"); h.Decision != NotChecked || r.Verdict != CannotTell {
		t.Errorf("verdict %s hop %+v", r.Verdict, h)
	}
}

func TestTrace_VPNRouteWithNoOwnerIsNotChecked(t *testing.T) {
	in, e := world()
	withVPNRoute(&in)
	r := trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	h := hopOf(t, r, "vpnConnection")
	if h.Decision != NotChecked || !strings.Contains(h.Reason, "conn-1") || r.Verdict != CannotTell {
		t.Errorf("verdict %s hop %+v", r.Verdict, h)
	}
}

func TestTrace_VPNRouteWithUnreadableSiteVPNsIsNotChecked(t *testing.T) {
	in, e := world()
	withVPNRoute(&in)
	in.SiteVPNsUnreadable = true
	r := trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	h := hopOf(t, r, "vpnConnection")
	if h.Decision != NotChecked || !strings.Contains(h.Reason, "could not be read") {
		t.Errorf("hop %+v", h)
	}
}

func TestTrace_ManagedVPNDestinationOutsidePeerNetworksIsDenied(t *testing.T) {
	in, e := world()
	r0 := routeTo("wide", "192.168.0.0/16", "")
	r0.NextHopVPNConnectionID = "conn-1"
	in.VPC.Routes["rt"] = append(in.VPC.Routes["rt"], r0)
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("route", "Up")}
	r := trace(t, in, e["a"], addr("192.168.99.7"), "tcp", 443)
	h := hopOf(t, r, "vpnConnection")
	if h.Decision != Deny || !strings.Contains(h.Reason, "not in the peer networks") {
		t.Errorf("hop %+v", h)
	}
}

func TestTrace_ManagedVPNSourceOutsideLocalNetworks(t *testing.T) {
	// Route mode: only a note. Policy mode: the tunnel does not carry it.
	in, e := world()
	withVPNRoute(&in)
	v := managedVPN("route", "Up")
	v.Spec.LocalNetworks = []string{"10.99.0.0/24"}
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{v}
	h := hopOf(t, trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443), "vpnConnection")
	if h.Decision != Forward || !strings.Contains(h.Reason, "not in the local networks") {
		t.Errorf("route mode hop %+v", h)
	}
	in2, e2 := world()
	v2 := managedVPN("policy", "Up")
	v2.Spec.LocalNetworks = []string{"10.99.0.0/24"}
	in2.SiteVPNs = []*v1alpha1.VPCSiteVPN{v2}
	r := trace(t, in2, e2["a"], addr("192.168.50.7"), "tcp", 443)
	h = hopOf(t, r, "vpnConnection")
	if h.Decision != Deny || r.Verdict != Blocked || !strings.Contains(h.Reason, "local networks") {
		t.Errorf("policy mode hop %+v", h)
	}
}

func TestTrace_PolicyModeVPNWinsOverTransitGatewayForItsPeerNetworks(t *testing.T) {
	in, e := world()
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("policy", "Up")}
	in.Transit = []TGWView{{ID: "tg", Name: "tgw", Connections: []TGWConnection{{ID: "c", Name: "peer", Announced: []string{"192.168.50.0/24"}}}}}
	r := trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	h := hopOf(t, r, "vpnConnection")
	if h.Decision != Forward || r.Verdict != Allowed {
		t.Errorf("verdict %s hop %+v", r.Verdict, h)
	}
	for _, k := range kinds(r) {
		if k == "transitGateway" {
			t.Fatalf("transit used: %v", kinds(r))
		}
	}
}

func TestTrace_PolicyVPNNotUsedForOtherAddressesOrRouteMode(t *testing.T) {
	in, e := world()
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("policy", "Up")}
	r := trace(t, in, e["a"], addr("172.20.0.5"), "tcp", 443)
	for _, k := range kinds(r) {
		if k == "vpnConnection" {
			t.Fatalf("vpn hop for an address outside its peer networks: %v", kinds(r))
		}
	}
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("route", "Up")}
	r = trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	for _, k := range kinds(r) {
		if k == "vpnConnection" {
			t.Fatalf("route-mode VPN without a route used: %v", kinds(r))
		}
	}
}

func TestTrace_PodProviderUsesTheConnectionState(t *testing.T) {
	in, e := world()
	v := siteVPN("Degraded", peerConn())
	v.Status.Connections = []v1alpha1.VPNConnectionStatus{{Name: "c1", ID: "x", State: "Down", Message: "no IKE answer"}}
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{v}
	r := trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	h := hopOf(t, r, "ipsecTunnel")
	if r.Verdict != Blocked || h.Decision != Deny || !strings.Contains(h.Reason, "Down") || !strings.Contains(h.Reason, "no IKE answer") {
		t.Errorf("verdict %s hop %+v", r.Verdict, h)
	}
	v.Status.Connections[0].State = "Up"
	r = trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	if h := hopOf(t, r, "ipsecTunnel"); h.Decision != Forward || h.Rule != "peer network 192.168.50.0/24" {
		t.Errorf("up hop %+v", h)
	}
}

func TestTrace_PodProviderSourceOutsideLocalNetworksIsDenied(t *testing.T) {
	in, e := world()
	v := siteVPN("Ready", peerConn())
	v.Spec.LocalNetworks = []string{"10.99.0.0/24"}
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{v}
	r := trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	if h := hopOf(t, r, "ipsecTunnel"); h.Decision != Deny || !strings.Contains(h.Reason, "local networks") {
		t.Errorf("hop %+v", h)
	}
	v.Spec.LocalNetworks = []string{"10.254.51.0/24"}
	r = trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	if h := hopOf(t, r, "ipsecTunnel"); h.Decision != Forward {
		t.Errorf("in local networks: %+v", h)
	}
}

func TestTrace_UnreadableSiteVPNsMakeATunnelPossibilityNotChecked(t *testing.T) {
	in, e := world()
	in.SiteVPNsUnreadable = true
	r := trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	h := hopOf(t, r, "vpnConnection")
	if h.Decision != NotChecked || r.Verdict != CannotTell || !strings.Contains(h.Reason, "could not be read") {
		t.Errorf("layer2: verdict %s hop %+v", r.Verdict, h)
	}
	in, e = world()
	in.SiteVPNsUnreadable = true
	r = trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	if h := hopOf(t, r, "vpnConnection"); h.Decision != NotChecked {
		t.Errorf("beyond: hop %+v", h)
	}
	in, e = world()
	in.SiteVPNsUnreadable = true
	for _, k := range kinds(trace(t, in, e["a"], e["b"], "tcp", 443)) {
		if k == "vpnConnection" {
			t.Fatal("a target inside the VPC needs no VPN hop")
		}
	}
}

// A VPN route whose connection is not Up is not used by the VPC: the packet
// takes the next route, here the Transit Gateway that announces the same range
// (seen live: a route-mode VPN down, the real packet still arrived).
func TestTrace_ManagedVPNRouteDownFallsBackToATransitGatewayThatAnnouncesTheTarget(t *testing.T) {
	for _, state := range []string{"Down", "Connecting"} {
		in, e := transitWorld()
		withVPNRoute(&in)
		in.SiteVPNs = []*v1alpha1.VPCSiteVPN{managedVPN("route", state)}
		r := trace(t, in, e["b"], addr("192.168.50.7"), "tcp", 443)
		if r.Verdict == Blocked {
			t.Fatalf("%s: blocked, but the Transit Gateway carries the packet: %v", state, kinds(r))
		}
		var route, tgw *Hop
		for i := range r.Hops {
			switch r.Hops[i].Kind {
			case "route":
				route = &r.Hops[i]
			case "transitGateway":
				if r.Hops[i].Direction != "reply" && tgw == nil {
					tgw = &r.Hops[i]
				}
			case "vpnConnection":
				t.Errorf("%s: no vpnConnection hop expected, the VPC does not use the route: %+v", state, r.Hops[i])
			}
		}
		if route == nil || !strings.Contains(route.Reason, "app/site/c1") || !strings.Contains(route.Reason, state) || !strings.Contains(route.Reason, "not used") {
			t.Errorf("%s: the route hop must say why it is not used: %+v", state, route)
		}
		if tgw == nil || tgw.Decision != Forward {
			t.Errorf("%s: the Transit Gateway hop must forward: %+v", state, tgw)
		}
	}
}
