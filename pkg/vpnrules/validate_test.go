package vpnrules

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func conn(name, peer string, nets ...string) v1alpha1.VPNConnectionSpec {
	return v1alpha1.VPNConnectionSpec{
		Name:         name,
		PeerAddress:  peer,
		PeerNetworks: nets,
		PSKRef:       &v1alpha1.SecretKeyRef{Name: "psk", Key: "key"},
	}
}

func gwVPN() *v1alpha1.VPCSiteVPN {
	return &v1alpha1.VPCSiteVPN{Spec: v1alpha1.VPCSiteVPNSpec{
		Provider:      "gateway",
		Mode:          "route",
		GatewayRef:    "gw",
		LocalNetworks: []string{"10.10.0.0/24"},
		Connections:   []v1alpha1.VPNConnectionSpec{conn("hq", "203.0.113.10", "192.168.0.0/24")},
	}}
}

func gwWithFIP() *v1alpha1.VPCNetworkGateway {
	return &v1alpha1.VPCNetworkGateway{
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Uplink:   &v1alpha1.UplinkSpec{Network: "uplink"},
			Networks: []v1alpha1.NetworkAttachment{{Name: "a", Kind: "ClusterUserDefinedNetwork", Address: "10.10.0.1/24"}},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{FloatingIP: "169.48.1.1"},
	}
}

func TestValidateGateway(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*v1alpha1.VPCSiteVPN)
		gw      func() *v1alpha1.VPCNetworkGateway
		uplink  string
		wantErr string
	}{
		{name: "valid route with floating IP"},
		{name: "valid with public address range", gw: func() *v1alpha1.VPCNetworkGateway {
			g := gwWithFIP()
			g.Status.FloatingIP = ""
			g.Status.PublicAddressRangeCIDR = "198.51.100.0/28"
			return g
		}},
		{name: "valid policy", mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Mode = "policy" }},
		{name: "gateway missing", gw: func() *v1alpha1.VPCNetworkGateway { return nil },
			wantErr: `gatewayRef "gw" does not name a VPCNetworkGateway in this namespace`},
		{name: "gateway without uplink", wantErr: "uplink", gw: func() *v1alpha1.VPCNetworkGateway {
			g := gwWithFIP()
			g.Spec.Uplink = nil
			return g
		}},
		{name: "no floating IP and no public address range", wantErr: "needs a floating IP or a public address range",
			gw: func() *v1alpha1.VPCNetworkGateway {
				g := gwWithFIP()
				g.Status.FloatingIP = ""
				return g
			}},
		{name: "local network outside the gateway networks", wantErr: "10.99.0.0/24",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.LocalNetworks = []string{"10.99.0.0/24"} }},
		{name: "local network inside a larger gateway network",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.LocalNetworks = []string{"10.10.0.128/25"} }},
		{name: "local network inside the uplink subnet", uplink: "10.50.0.0/24",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.LocalNetworks = []string{"10.50.0.0/25"} }},
		{name: "uplink-only range with unknown uplink subnet", wantErr: "10.50.0.0/25",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.LocalNetworks = []string{"10.50.0.0/25"} }},
		{name: "local network outside gateway networks and uplink subnet", uplink: "10.50.0.0/24", wantErr: "10.60.0.0/24",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.LocalNetworks = []string{"10.60.0.0/24"} }},
		{name: "bad uplink CIDR is ignored", uplink: "junk"},
		{name: "private peer address", wantErr: "public",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerAddress = "10.1.2.3" }},
		{name: "peer host name is refused for provider gateway", wantErr: "peerAddress must be a public IPv4 address for provider gateway",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerAddress = "vpn.example.com" }},
		{name: "bad peer address", wantErr: "peerAddress",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerAddress = "not an address!" }},
		{name: "peer networks overlap each other", wantErr: "overlap",
			mutate: func(v *v1alpha1.VPCSiteVPN) {
				v.Spec.Connections = append(v.Spec.Connections, conn("branch", "203.0.113.11", "192.168.0.128/25"))
			}},
		{name: "peer network overlaps local network", wantErr: "overlap",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerNetworks = []string{"10.10.0.0/16"} }},
		{name: "policy with no local networks", wantErr: "localNetworks",
			mutate: func(v *v1alpha1.VPCSiteVPN) {
				v.Spec.Mode = "policy"
				v.Spec.LocalNetworks = nil
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vpn := gwVPN()
			if tt.mutate != nil {
				tt.mutate(vpn)
			}
			gw := gwWithFIP()
			if tt.gw != nil {
				gw = tt.gw()
			}
			err := ValidateGateway(vpn, gw, tt.uplink)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("want no error, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestCheckConnections_HostNameOnlyForManagedProvider(t *testing.T) {
	conns := []v1alpha1.VPNConnectionSpec{conn("hq", "vpn.example.com", "192.168.0.0/24")}
	if err := CheckConnections(conns, nil, false); err != nil {
		t.Errorf("managed provider must accept a host name: %v", err)
	}
	err := CheckConnections(conns, nil, true)
	if err == nil || !strings.Contains(err.Error(), "peerAddress must be a public IPv4 address for provider gateway") {
		t.Errorf("gateway provider must refuse a host name, got %v", err)
	}
}

func vpnNamed(name string, age time.Duration, conns ...v1alpha1.VPNConnectionSpec) *v1alpha1.VPCSiteVPN {
	v := gwVPN()
	v.Name = name
	v.CreationTimestamp = metav1.NewTime(time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC).Add(-age))
	v.Spec.Connections = conns
	return v
}

func TestOlder(t *testing.T) {
	a, b := vpnNamed("a", time.Hour), vpnNamed("b", time.Minute)
	if !Older(a, b) || Older(b, a) {
		t.Error("the earlier creation time is older")
	}
	x, y := vpnNamed("x", time.Hour), vpnNamed("y", time.Hour)
	if !Older(x, y) || Older(y, x) {
		t.Error("equal creation times fall back to the name")
	}
}

func TestConflictsWith(t *testing.T) {
	hq := vpnNamed("hq", time.Hour, conn("c", "203.0.113.10", "192.168.0.0/24"))
	tests := []struct {
		name    string
		vpn     *v1alpha1.VPCSiteVPN
		wantErr string
	}{
		{name: "disjoint networks, other peer", vpn: vpnNamed("b", 0, conn("c", "203.0.113.11", "192.168.1.0/24"))},
		{name: "same peer, same key, disjoint networks", vpn: vpnNamed("b", 0, conn("c", "203.0.113.10", "192.168.1.0/24"))},
		{name: "overlapping peer networks", wantErr: `"hq"`,
			vpn: vpnNamed("b", 0, conn("c", "203.0.113.11", "192.168.0.128/25"))},
		{name: "same peer, different key", wantErr: `"hq"`,
			vpn: func() *v1alpha1.VPCSiteVPN {
				c := conn("c", "203.0.113.10", "192.168.1.0/24")
				c.PSKRef.Name = "other"
				return vpnNamed("b", 0, c)
			}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ConflictsWith(tt.vpn, []*v1alpha1.VPCSiteVPN{hq})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("want none, got %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("want %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func certConn(name, peer, cert string, nets ...string) v1alpha1.VPNConnectionSpec {
	c := conn(name, peer, nets...)
	c.PSKRef = nil
	c.CertRef = cert
	return c
}

func TestCheckConnections_CertAcceptedForGateway(t *testing.T) {
	conns := []v1alpha1.VPNConnectionSpec{certConn("hq", "203.0.113.10", "hq-cert", "192.168.0.0/24")}
	if err := CheckConnections(conns, nil, true); err != nil {
		t.Fatalf("a certificate connection on a gateway must be accepted: %v", err)
	}
}

func TestCheckConnections_CertRefusedForVPC(t *testing.T) {
	conns := []v1alpha1.VPNConnectionSpec{certConn("hq", "203.0.113.10", "hq-cert", "192.168.0.0/24")}
	err := CheckConnections(conns, nil, false)
	if err == nil || !strings.Contains(err.Error(), "certRef") {
		t.Fatalf("want certRef refused outside a gateway, got %v", err)
	}
}

func TestCheckConnections_PSKAndCertTogetherRefused(t *testing.T) {
	c := certConn("hq", "203.0.113.10", "hq-cert", "192.168.0.0/24")
	c.PSKRef = &v1alpha1.SecretKeyRef{Name: "psk", Key: "key"}
	err := CheckConnections([]v1alpha1.VPNConnectionSpec{c}, nil, true)
	if err == nil || !strings.Contains(err.Error(), "pskRef") || !strings.Contains(err.Error(), "certRef") {
		t.Fatalf("want an error naming both, got %v", err)
	}
}

func mustPrefixes(t *testing.T, in ...string) []netip.Prefix {
	t.Helper()
	out, err := ParsePrefixes("test", in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func translated(local, mapped string, peer ...string) v1alpha1.VPNConnectionSpec {
	c := conn("hq", "203.0.113.10", peer...)
	c.Translate = []v1alpha1.VPNTranslate{{Local: local, Mapped: mapped}}
	return c
}

func TestCheckTranslate_Accepted(t *testing.T) {
	c := translated("10.1.0.0/24", "172.30.0.0/24", "192.168.0.0/24")
	err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24"), mustPrefixes(t, "10.1.0.0/16"))
	if err != nil {
		t.Fatalf("want none, got %v", err)
	}
}

func TestCheckTranslate_LocalOutsideLocalNetworks(t *testing.T) {
	c := translated("10.9.0.0/24", "172.30.0.0/24", "192.168.0.0/24")
	err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24"), nil)
	if err == nil || !strings.Contains(err.Error(), "10.9.0.0/24") {
		t.Fatalf("want the local range named, got %v", err)
	}
}

func TestCheckTranslate_SizeMismatch(t *testing.T) {
	c := translated("10.1.0.0/24", "172.30.0.0/23", "192.168.0.0/24")
	err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24"), nil)
	if err == nil || !strings.Contains(err.Error(), "10.1.0.0/24") || !strings.Contains(err.Error(), "172.30.0.0/23") {
		t.Fatalf("want both ranges named, got %v", err)
	}
}

func TestCheckTranslate_MappedOverlapsPeer(t *testing.T) {
	c := translated("10.1.0.0/24", "192.168.0.0/24", "192.168.0.0/16")
	err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24"), nil)
	if err == nil || !strings.Contains(err.Error(), "192.168.0.0/24") {
		t.Fatalf("want the mapped range named, got %v", err)
	}
}

func TestCheckTranslate_MappedOverlapsSite(t *testing.T) {
	c := translated("10.1.0.0/24", "10.2.0.0/24", "192.168.0.0/24")
	err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24"), mustPrefixes(t, "10.2.0.0/16"))
	if err == nil || !strings.Contains(err.Error(), "10.2.0.0/24") {
		t.Fatalf("want the mapped range named, got %v", err)
	}
}

func TestCheckTranslate_MappedOverlapsAnotherMapped(t *testing.T) {
	c := translated("10.1.0.0/24", "172.30.0.0/24", "192.168.0.0/24")
	c.Translate = append(c.Translate, v1alpha1.VPNTranslate{Local: "10.2.0.0/24", Mapped: "172.30.0.0/24"})
	err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24", "10.2.0.0/24"), nil)
	if err == nil || !strings.Contains(err.Error(), "172.30.0.0/24") {
		t.Fatalf("want the mapped range named, got %v", err)
	}
}

func TestCheckTranslate_BadCIDR(t *testing.T) {
	c := translated("10.1.0.0/24", "nope", "192.168.0.0/24")
	if err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24"), nil); err == nil {
		t.Fatal("want an error for an unreadable mapped range")
	}
}

func TestValidateGateway_ChecksTranslate(t *testing.T) {
	vpn := gwVPN()
	vpn.Spec.Connections[0].Translate = []v1alpha1.VPNTranslate{{Local: "10.10.0.0/24", Mapped: "10.10.0.0/25"}}
	err := ValidateGateway(vpn, gwWithFIP(), "")
	if err == nil || !strings.Contains(err.Error(), "10.10.0.0/25") {
		t.Fatalf("want ValidateGateway to refuse a bad translation, got %v", err)
	}
}

func TestMappedLocal_ReplacesTranslated(t *testing.T) {
	vpn := gwVPN()
	vpn.Spec.LocalNetworks = []string{"10.1.0.0/24", "10.2.0.0/24"}
	c := translated("10.1.0.0/24", "172.30.0.0/24", "192.168.0.0/24")
	got := MappedLocal(vpn, c)
	want := []string{"172.30.0.0/24", "10.2.0.0/24"}
	if !slices.Equal(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestConflictsWith_MappedOverlap(t *testing.T) {
	hq := vpnNamed("hq", time.Hour, translated("10.1.0.0/24", "172.30.0.0/24", "192.168.0.0/24"))
	other := vpnNamed("b", 0, func() v1alpha1.VPNConnectionSpec {
		c := translated("10.2.0.0/24", "172.30.0.0/25", "192.168.1.0/24")
		c.PeerAddress = "203.0.113.11"
		return c
	}())
	err := ConflictsWith(other, []*v1alpha1.VPCSiteVPN{hq})
	if err == nil || !strings.Contains(err.Error(), "mapped range 172.30.0.0/25 overlaps 172.30.0.0/24 of VPN \"hq\"") {
		t.Fatalf("got %v", err)
	}
}

func TestConflictsWith_PeerPSKAndCert(t *testing.T) {
	hqPSK := vpnNamed("hq", time.Hour, conn("c", "203.0.113.10", "192.168.0.0/24"))
	hqCert := vpnNamed("hq", time.Hour, certConn("c", "203.0.113.10", "cert-a", "192.168.0.0/24"))
	tests := []struct {
		name     string
		vpn      *v1alpha1.VPCSiteVPN
		accepted *v1alpha1.VPCSiteVPN
		wantErr  bool
	}{
		{"cert against psk", vpnNamed("b", 0, certConn("c", "203.0.113.10", "cert-a", "192.168.1.0/24")), hqPSK, true},
		{"psk against cert", vpnNamed("b", 0, conn("c", "203.0.113.10", "192.168.1.0/24")), hqCert, true},
		{"different certs", vpnNamed("b", 0, certConn("c", "203.0.113.10", "cert-b", "192.168.1.0/24")), hqCert, true},
		{"same cert", vpnNamed("b", 0, certConn("c", "203.0.113.10", "cert-a", "192.168.1.0/24")), hqCert, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ConflictsWith(tt.vpn, []*v1alpha1.VPCSiteVPN{tt.accepted})
			if (err != nil) != tt.wantErr {
				t.Fatalf("wantErr %v, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestConflictsWith_NilPSKRef(t *testing.T) {
	nilKey := func(peer string) v1alpha1.VPNConnectionSpec {
		c := conn("c", peer, "192.168.1.0/24")
		c.PSKRef = nil
		return c
	}
	withKey := vpnNamed("hq", time.Hour, conn("c", "203.0.113.10", "192.168.0.0/24"))
	noKey := vpnNamed("hq", time.Hour, nilKey("203.0.113.10"))
	noKey.Spec.Connections[0].PeerNetworks = []string{"192.168.0.0/24"}
	tests := []struct {
		name     string
		vpn      *v1alpha1.VPCSiteVPN
		accepted *v1alpha1.VPCSiteVPN
		wantErr  string
	}{
		{"new has none", vpnNamed("b", 0, nilKey("203.0.113.10")), withKey, "no key"},
		{"accepted has none", vpnNamed("b", 0, conn("c", "203.0.113.10", "192.168.1.0/24")), noKey, "no key"},
		{"both have none", vpnNamed("b", 0, nilKey("203.0.113.10")), noKey, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ConflictsWith(tt.vpn, []*v1alpha1.VPCSiteVPN{tt.accepted})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("want none, got %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("want %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestIsPublic_SpecialRanges(t *testing.T) {
	for _, s := range []string{"192.0.0.9", "198.18.1.1", "240.0.0.1"} {
		if isPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s must not count as public", s)
		}
	}
	if !isPublic(netip.MustParseAddr("203.0.113.10")) {
		t.Error("203.0.113.10 must stay public")
	}
}

func TestCheckPeerNetworksAgainstVPC(t *testing.T) {
	subnets := []vpc.Subnet{{Name: "tenant-a", CIDR: "10.250.3.0/24"}}
	prefixes := []vpc.AddressPrefix{{Name: "pfx", CIDR: "10.240.0.0/18"}}
	tests := []struct {
		name     string
		peer     string
		subnets  []vpc.Subnet
		prefixes []vpc.AddressPrefix
		wantErr  []string
	}{
		{name: "inside a subnet", peer: "10.250.3.64/26", subnets: subnets, wantErr: []string{"10.250.3.64/26", "tenant-a"}},
		{name: "contains a subnet", peer: "10.128.0.0/9", subnets: subnets, wantErr: []string{"tenant-a"}},
		{name: "inside an address prefix", peer: "10.240.1.0/24", prefixes: prefixes, wantErr: []string{"pfx"}},
		{name: "IBM service range", peer: "161.26.4.0/24", wantErr: []string{"161.26.0.0/16"}},
		{name: "outside everything", peer: "192.168.0.0/24", subnets: subnets, prefixes: prefixes},
		{name: "unreadable subnet", peer: "192.168.0.0/24", subnets: []vpc.Subnet{{Name: "bad", CIDR: "x"}}, wantErr: []string{"bad", "no readable range"}},
		{name: "unreadable prefix", peer: "192.168.0.0/24", prefixes: []vpc.AddressPrefix{{Name: "badp", CIDR: ""}}, wantErr: []string{"badp", "no readable range"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckPeerNetworksAgainstVPC([]v1alpha1.VPNConnectionSpec{conn("hq", "203.0.113.10", tt.peer)}, tt.subnets, tt.prefixes)
			if len(tt.wantErr) == 0 {
				if err != nil {
					t.Fatalf("want none, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("want an error")
			}
			for _, w := range tt.wantErr {
				if !strings.Contains(err.Error(), w) {
					t.Fatalf("want %q in %v", w, err)
				}
			}
		})
	}
}

func TestMappedLocal_SubsetKeepsTheRest(t *testing.T) {
	vpn := gwVPN()
	vpn.Spec.LocalNetworks = []string{"10.1.0.0/24"}
	c := translated("10.1.0.0/25", "172.30.0.0/25", "192.168.0.0/24")
	got := MappedLocal(vpn, c)
	want := []string{"172.30.0.0/25", "10.1.0.128/25"}
	if !slices.Equal(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestMappedLocal_SubsetSplitsIntoFewestPrefixes(t *testing.T) {
	vpn := gwVPN()
	vpn.Spec.LocalNetworks = []string{"10.1.0.0/24"}
	c := translated("10.1.0.64/26", "172.30.0.0/26", "192.168.0.0/24")
	got := MappedLocal(vpn, c)
	want := []string{"172.30.0.0/26", "10.1.0.0/26", "10.1.0.128/25"}
	if !slices.Equal(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestMappedLocal_ExactMatchGivesOnlyMapped(t *testing.T) {
	vpn := gwVPN()
	vpn.Spec.LocalNetworks = []string{"10.1.0.0/24"}
	c := translated("10.1.0.0/24", "172.30.0.0/24", "192.168.0.0/24")
	got := MappedLocal(vpn, c)
	if !slices.Equal(got, []string{"172.30.0.0/24"}) {
		t.Fatalf("got %v", got)
	}
}

func TestCheckConnections_NeitherPSKNorCertRefused(t *testing.T) {
	c := conn("hq", "203.0.113.10", "192.168.0.0/24")
	c.PSKRef = nil
	err := CheckConnections([]v1alpha1.VPNConnectionSpec{c}, nil, true)
	if err == nil || !strings.Contains(err.Error(), "set pskRef or certRef") {
		t.Fatalf("got %v", err)
	}
}

func TestCheckTranslate_LocalRangesOverlap(t *testing.T) {
	c := translated("10.1.0.0/24", "172.30.0.0/24", "192.168.0.0/24")
	c.Translate = append(c.Translate, v1alpha1.VPNTranslate{Local: "10.1.0.0/25", Mapped: "172.31.0.0/25"})
	err := CheckTranslate(c, mustPrefixes(t, "10.1.0.0/24"), nil)
	if err == nil || !strings.Contains(err.Error(), "10.1.0.0/24") || !strings.Contains(err.Error(), "10.1.0.0/25") {
		t.Fatalf("want both local ranges named, got %v", err)
	}
}

func TestValidateGateway_HostBitsRefused(t *testing.T) {
	cases := map[string]struct {
		mutate func(*v1alpha1.VPCSiteVPN)
		want   string
	}{
		"localNetworks": {func(v *v1alpha1.VPCSiteVPN) { v.Spec.LocalNetworks = []string{"10.10.0.7/24"} },
			"localNetworks: 10.10.0.7/24 has host bits set; use 10.10.0.0/24"},
		"peerNetworks": {func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerNetworks = []string{"192.168.0.9/24"} },
			`connection "hq" peerNetworks: 192.168.0.9/24 has host bits set; use 192.168.0.0/24`},
		"translate local": {func(v *v1alpha1.VPCSiteVPN) {
			v.Spec.Connections[0].Translate = []v1alpha1.VPNTranslate{{Local: "10.10.0.7/24", Mapped: "172.30.0.0/24"}}
		}, `connection "hq" translate local: 10.10.0.7/24 has host bits set; use 10.10.0.0/24`},
		"translate mapped": {func(v *v1alpha1.VPCSiteVPN) {
			v.Spec.Connections[0].Translate = []v1alpha1.VPNTranslate{{Local: "10.10.0.0/24", Mapped: "172.30.0.5/24"}}
		}, `connection "hq" translate mapped: 172.30.0.5/24 has host bits set; use 172.30.0.0/24`},
	}
	for name, tc := range cases {
		vpn := gwVPN()
		tc.mutate(vpn)
		if err := ValidateGateway(vpn, gwWithFIP(), ""); err == nil || err.Error() != tc.want {
			t.Errorf("%s: want %q, got %v", name, tc.want, err)
		}
	}
}

func TestSubtract_NotIPv4LeftAsItIs(t *testing.T) {
	p := netip.MustParsePrefix("2001:db8::/64")
	got := subtract(p, []netip.Prefix{netip.MustParsePrefix("2001:db8::/80")})
	if len(got) != 1 || got[0] != p {
		t.Fatalf("got %v, want %v unchanged", got, p)
	}
}
