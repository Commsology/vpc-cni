package traceflow

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func routeTo(name, dst, next string) vpc.Route {
	return vpc.Route{Name: name, Destination: dst, Action: "deliver", NextHop: next, Zone: "eu-de-3"}
}

func siteVPN(phase string, conn v1alpha1.VPNConnectionSpec) *v1alpha1.VPCSiteVPN {
	v := &v1alpha1.VPCSiteVPN{}
	v.Namespace, v.Name = "app", "hq"
	v.Spec.Provider, v.Spec.GatewayRef = "gateway", "gw"
	v.Spec.Connections = []v1alpha1.VPNConnectionSpec{conn}
	v.Status.Phase = phase
	return v
}

func peerConn() v1alpha1.VPNConnectionSpec {
	return v1alpha1.VPNConnectionSpec{Name: "c1", PeerAddress: "203.0.113.9", PeerNetworks: []string{"192.168.50.0/24"}}
}

func hopOf(t *testing.T, r Result, kind string) Hop {
	t.Helper()
	for _, h := range r.Hops {
		if h.Kind == kind {
			return h
		}
	}
	t.Fatalf("no %s hop in %v", kind, kinds(r))
	return Hop{}
}

func TestTrace_Layer2ToPeerNetworkEntersTunnel(t *testing.T) {
	in, e := world()
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{siteVPN("Ready", peerConn())}
	r := trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	want(t, r, Allowed, "firewallPolicy", "ovnPolicy", "gatewayFirewall", "gatewayNAT", "ipsecTunnel", "guest")
	nat, tun := hopOf(t, r, "gatewayNAT"), hopOf(t, r, "ipsecTunnel")
	if nat.Decision != Forward || nat.Reason != "keeps its own address into the tunnel" {
		t.Errorf("nat hop %+v", nat)
	}
	if tun.Layer != "gateway" || tun.Name != "hq/c1" || tun.Decision != Forward ||
		tun.Reason != "enters the tunnel to 203.0.113.9; the peer site decides the rest" {
		t.Errorf("tunnel hop %+v", tun)
	}
}

func TestTrace_TranslatedSourceShown(t *testing.T) {
	in, e := world()
	conn := peerConn()
	conn.Translate = []v1alpha1.VPNTranslate{{Local: "10.254.51.0/24", Mapped: "100.64.7.0/24"}}
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{siteVPN("Ready", conn)}
	r := trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	nat := hopOf(t, r, "gatewayNAT")
	if nat.Reason != "leaves as 100.64.7.10 (translate 10.254.51.0/24 to 100.64.7.0/24)" {
		t.Errorf("nat hop %+v", nat)
	}
	conn.Translate = nil
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{siteVPN("Ready", conn)}
	if nat := hopOf(t, trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443), "gatewayNAT"); nat.Reason != "keeps its own address into the tunnel" {
		t.Errorf("untranslated nat hop %+v", nat)
	}
}

func TestTrace_TunnelDownDenied(t *testing.T) {
	in, e := world()
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{siteVPN("Failed", peerConn())}
	r := trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	if r.Verdict != Blocked {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
	tun := hopOf(t, r, "ipsecTunnel")
	if tun.Decision != Deny || tun.Reason != "the tunnel hq/c1 is not up (phase Failed)" {
		t.Errorf("tunnel hop %+v", tun)
	}
}

func TestTrace_DisabledConnectionNotUsed(t *testing.T) {
	in, e := world()
	off := false
	conn := peerConn()
	conn.Enabled = &off
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{siteVPN("Ready", conn)}
	r := trace(t, in, e["c"], addr("192.168.50.7"), "tcp", 443)
	for _, k := range kinds(r) {
		if k == "ipsecTunnel" {
			t.Fatalf("disabled connection used: %v", kinds(r))
		}
	}
	want(t, r, CannotTell, "firewallPolicy", "ovnPolicy", "gatewayFirewall", "gatewayNAT", "securityGroup", "networkACL", "route", "beyond", "guest")
}

func TestTrace_LocalNetToPeerViaRouteVNI(t *testing.T) {
	in, e := world()
	gw := in.Gateways["app/gw"]
	gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "192.168.50.0/24"}}
	gw.Status.RouteVNIID = "vR"
	in.VPC.VNIs["vR"] = vni("vR", "10.251.3.246", "sU")
	in.VPC.Routes["rt"] = append(in.VPC.Routes["rt"], routeTo("to-hq", "192.168.50.0/24", "10.251.3.246"))
	in.SiteVPNs = []*v1alpha1.VPCSiteVPN{siteVPN("Ready", peerConn())}
	r := trace(t, in, e["a"], addr("192.168.50.7"), "tcp", 443)
	want(t, r, Allowed, "firewallPolicy", "ovnPolicy", "securityGroup", "networkACL", "route", "networkACL", "securityGroup", "gatewayFirewall", "ipsecTunnel", "guest")
	if tun := hopOf(t, r, "ipsecTunnel"); !strings.Contains(tun.Reason, "203.0.113.9") || tun.Name != "hq/c1" {
		t.Errorf("tunnel hop %+v", tun)
	}
}
