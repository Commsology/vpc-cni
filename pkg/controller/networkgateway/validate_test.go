package networkgateway

import (
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func int32Ptr(v int32) *int32 { return &v }

// TestValidateGateway_RejectsShellMetacharacters verifies that every spec field
// that reaches the router script is rejected when it carries shell syntax, and
// that the error names the field.
func TestValidateGateway_RejectsShellMetacharacters(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(gw *v1alpha1.VPCNetworkGateway)
		field  string
	}{
		{"network address", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].Address = "10.0.0.1/24 dev net1; reboot #"
		}, "spec.networks[0].address"},
		{"firewall source", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
				{Name: "r", Action: "allow", Direction: "ingress", Protocol: "tcp", Source: "0.0.0.0/0;id"}}}
		}, "spec.firewall.rules[0].source"},
		{"firewall destination", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
				{Name: "r", Action: "allow", Direction: "ingress", Protocol: "tcp", Destination: "1.1.1.1 drop"}}}
		}, "spec.firewall.rules[0].destination"},
		{"firewall action", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
				{Name: "r", Action: "accept; id", Direction: "ingress", Protocol: "tcp"}}}
		}, "spec.firewall.rules[0].action"},
		{"firewall protocol", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
				{Name: "r", Action: "allow", Direction: "ingress", Protocol: "tcp; id"}}}
		}, "spec.firewall.rules[0].protocol"},
		{"firewall port", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
				{Name: "r", Action: "allow", Direction: "ingress", Protocol: "tcp", Port: int32Ptr(70000)}}}
		}, "spec.firewall.rules[0].port"},
		{"dnat internal address", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{DNAT: []v1alpha1.DNATRule{
				{ExternalPort: 443, InternalAddress: "$(id)", InternalPort: 443, Protocol: "tcp"}}}
		}, "spec.nat.dnat[0].internalAddress"},
		{"dnat external address", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{DNAT: []v1alpha1.DNATRule{
				{ExternalAddress: "1.2.3.4`id`", ExternalPort: 443, InternalAddress: "10.0.0.5", InternalPort: 443, Protocol: "tcp"}}}
		}, "spec.nat.dnat[0].externalAddress"},
		{"dnat protocol", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{DNAT: []v1alpha1.DNATRule{
				{ExternalPort: 443, InternalAddress: "10.0.0.5", InternalPort: 443, Protocol: "tcp;id"}}}
		}, "spec.nat.dnat[0].protocol"},
		{"dnat port", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{DNAT: []v1alpha1.DNATRule{
				{ExternalPort: 0, InternalAddress: "10.0.0.5", InternalPort: 443, Protocol: "tcp"}}}
		}, "spec.nat.dnat[0].externalPort"},
		{"snat source", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.0.0.0/24; id"}}}
		}, "spec.nat.snat[0].source"},
		{"snat translated address", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.0.0.0/24", TranslatedAddress: "1.1.1.1 #"}}}
		}, "spec.nat.snat[0].translatedAddress"},
		{"nonat source", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{NoNAT: []v1alpha1.NoNATRule{{Source: "x;id", Destination: "10.0.0.0/8"}}}
		}, "spec.nat.noNAT[0].source"},
		{"nonat destination", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.NAT = &v1alpha1.GatewayNAT{NoNAT: []v1alpha1.NoNATRule{{Source: "10.0.0.0/8", Destination: "x;id"}}}
		}, "spec.nat.noNAT[0].destination"},
		{"vpc route destination", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "u", VPCRoutes: []v1alpha1.VPCRouteSpec{{Destination: "10.0.0.0/8;id"}}}
		}, "spec.uplink.vpcRoutes[0].destination"},
		{"global nameserver", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, DNS: &v1alpha1.DHCPDNSConfig{Nameservers: []string{"1.1.1.1`id`"}}}
		}, "spec.dhcp.dns.nameservers[0]"},
		{"search domain", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, DNS: &v1alpha1.DHCPDNSConfig{SearchDomains: []string{"a b"}}}
		}, "spec.dhcp.dns.searchDomains[0]"},
		{"local domain", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, DNS: &v1alpha1.DHCPDNSConfig{LocalDomain: "x;y"}}
		}, "spec.dhcp.dns.localDomain"},
		{"custom option", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, Options: &v1alpha1.DHCPOptions{Custom: []string{"dhcp-script=/bin/sh"}}}
		}, "spec.dhcp.options.custom[0]"},
		{"router option", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, Options: &v1alpha1.DHCPOptions{Router: "1.1.1.1;id"}}
		}, "spec.dhcp.options.router"},
		{"ntp server", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, Options: &v1alpha1.DHCPOptions{NTPServers: []string{"a;b"}}}
		}, "spec.dhcp.options.ntpServers[0]"},
		{"mtu", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, Options: &v1alpha1.DHCPOptions{MTU: int32Ptr(-1)}}
		}, "spec.dhcp.options.mtu"},
		{"global lease time", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, LeaseTime: "12h;id"}
		}, "spec.dhcp.leaseTime"},
		{"network lease time", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{LeaseTime: "1h 2"}
		}, "spec.networks[0].dhcp.leaseTime"},
		{"range start", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Range: &v1alpha1.NetworkDHCPRange{Start: "10.0.0.1,x", End: "10.0.0.9"}}
		}, "spec.networks[0].dhcp.range.start"},
		{"range end", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Range: &v1alpha1.NetworkDHCPRange{Start: "10.0.0.1", End: "$(id)"}}
		}, "spec.networks[0].dhcp.range.end"},
		{"reservation hostname", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Reservations: []v1alpha1.DHCPStaticReservation{
				{MAC: "fa:16:3e:aa:bb:cc", IP: "10.0.0.5", Hostname: "x;y"}}}
		}, "spec.networks[0].dhcp.reservations[0].hostname"},
		{"reservation mac", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Reservations: []v1alpha1.DHCPStaticReservation{
				{MAC: "fa:16:3e:aa:bb:cc;id", IP: "10.0.0.5"}}}
		}, "spec.networks[0].dhcp.reservations[0].mac"},
		{"reservation ip", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Reservations: []v1alpha1.DHCPStaticReservation{
				{MAC: "fa:16:3e:aa:bb:cc", IP: "10.0.0.5,ignore"}}}
		}, "spec.networks[0].dhcp.reservations[0].ip"},
		{"network nameserver override", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{DNS: &v1alpha1.DHCPDNSConfig{Nameservers: []string{"$(id)"}}}
		}, "spec.networks[0].dhcp.dns.nameservers[0]"},
		{"metrics port", func(gw *v1alpha1.VPCNetworkGateway) {
			gw.Spec.Metrics = &v1alpha1.MetricsSpec{Enabled: true, Port: 70000}
		}, "spec.metrics.port"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gw := makeTestVNG("gw", "default")
			tc.mutate(gw)
			err := validateGateway(gw)
			if err == nil {
				t.Fatalf("expected an error naming %s, got nil", tc.field)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("expected the error to name %q, got %q", tc.field, err.Error())
			}
		})
	}
}

// TestValidateGateway_AcceptsValidSpec verifies the shapes used by the e2e
// plan scenarios (T2 internal router with DHCP, T7 PAR + firewall + DNAT,
// T10 variants) all pass.
func TestValidateGateway_AcceptsValidSpec(t *testing.T) {
	t.Run("T2b internal router with DHCP", func(t *testing.T) {
		gw := makeTestVNG("gw", "default")
		gw.Spec.Networks = []v1alpha1.NetworkAttachment{
			{Name: "a", Kind: "ClusterUserDefinedNetwork", Address: "10.224.0.1/24"},
			{Name: "b", Kind: "ClusterUserDefinedNetwork", Address: "10.225.0.1/24", DHCP: &v1alpha1.NetworkDHCP{
				Range: &v1alpha1.NetworkDHCPRange{Start: "10.225.0.100", End: "10.225.0.200"},
			}},
		}
		gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, LeaseTime: "1h"}
		if err := validateGateway(gw); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("T7 PAR with firewall and DNAT", func(t *testing.T) {
		gw := makeTestVNG("gw", "default")
		gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink", VPCRoutes: []v1alpha1.VPCRouteSpec{{Destination: "10.223.0.0/24"}}}
		gw.Spec.NAT = &v1alpha1.GatewayNAT{
			SNAT:  []v1alpha1.SNATRule{{Source: "10.223.0.0/24"}},
			DNAT:  []v1alpha1.DNATRule{{ExternalPort: 443, InternalAddress: "10.223.0.10", InternalPort: 443, Protocol: "tcp"}},
			NoNAT: []v1alpha1.NoNATRule{{Source: "10.223.0.0/24", Destination: "10.0.0.0/8"}},
		}
		gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
			{Name: "https", Action: "allow", Direction: "ingress", Protocol: "tcp", Port: int32Ptr(443)},
			{Name: "ssh", Action: "deny", Direction: "ingress", Protocol: "tcp", Port: int32Ptr(22)},
			{Name: "any", Action: "allow", Direction: "egress", Protocol: "any", Source: "10.223.0.0/24", Destination: "0.0.0.0/0"},
		}}
		gw.Spec.Metrics = &v1alpha1.MetricsSpec{Enabled: true, Port: 9100}
		if err := validateGateway(gw); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("T10e full DHCP options", func(t *testing.T) {
		gw := makeTestVNG("gw", "default")
		gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, LeaseTime: "infinite",
			DNS: &v1alpha1.DHCPDNSConfig{
				Nameservers: []string{"161.26.0.7", "161.26.0.8"}, SearchDomains: []string{"corp.example.com"}, LocalDomain: "lab.local"},
			Options: &v1alpha1.DHCPOptions{
				Router: "10.100.0.1", MTU: int32Ptr(1400), NTPServers: []string{"10.0.0.2", "time.example.com"},
				Custom: []string{"option:domain-search,a.example.com", "dhcp-option=121,10.1.0.0/16,10.100.0.2", "252,http://wpad"}},
		}
		gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{
			LeaseTime: "30m",
			Reservations: []v1alpha1.DHCPStaticReservation{
				{MAC: "fa:16:3e:aa:bb:cc", IP: "10.100.0.50", Hostname: "vm-a"}},
		}
		if err := validateGateway(gw); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

// TestValidateGateway_CustomDHCPOptionAllowlist verifies only plain option
// forms pass; options that make dnsmasq run programs or read files are refused.
func TestValidateGateway_CustomDHCPOptionAllowlist(t *testing.T) {
	validate := func(opt string) error {
		gw := makeTestVNG("gw", "default")
		gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, Options: &v1alpha1.DHCPOptions{Custom: []string{opt}}}
		return validateGateway(gw)
	}
	for _, ok := range []string{"option:ntp-server,1.2.3.4", "dhcp-option=6,1.1.1.1", "121,10.1.0.0/16,10.0.0.1"} {
		if err := validate(ok); err != nil {
			t.Errorf("%q should be allowed, got %v", ok, err)
		}
	}
	for _, bad := range []string{"dhcp-script=/bin/sh", "conf-file=/etc/passwd", "conf-dir=/tmp", "option:router,1.1.1.1;id", "dhcp-option=6,$(id)", ""} {
		if err := validate(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
