package networkgateway

import (
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// dnsGateway is a gateway with an uplink and one segment, plus the DNS block
// the test supplies.
func dnsGateway(dns *v1alpha1.GatewayDNS) *v1alpha1.VPCNetworkGateway {
	gw := &v1alpha1.VPCNetworkGateway{}
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink"}
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{{Name: "seg", Kind: "ClusterUserDefinedNetwork", Address: "10.1.0.1/24"}}
	gw.Spec.DNS = dns
	return gw
}

func TestValidate_DNS_FourUpstreamsRefused(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true, Upstream: []string{"1.1.1.1", "1.0.0.1", "8.8.8.8", "8.8.4.4"}})
	err := validateGateway(gw)
	if err == nil || !strings.Contains(err.Error(), "spec.dns.upstream") {
		t.Fatalf("want an error naming spec.dns.upstream, got %v", err)
	}
}

func TestValidate_DNS_NoUplinkEmptyUpstreamRefused(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true})
	gw.Spec.Uplink = nil
	err := validateGateway(gw)
	if err == nil || !strings.Contains(err.Error(), "spec.dns.upstream") {
		t.Fatalf("want an error naming spec.dns.upstream, got %v", err)
	}
}

func TestValidate_DNS_NoUplinkWithZonesAccepted(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true, Zones: []v1alpha1.DNSZone{{Name: "corp.example.com", Servers: []string{"10.1.0.53"}}}})
	gw.Spec.Uplink = nil
	if err := validateGateway(gw); err != nil {
		t.Fatalf("no uplink with a zone server should be accepted, got %v", err)
	}
}

func TestValidate_DNS_BadZoneName(t *testing.T) {
	for _, name := range []string{"corp example.com", "corp.example.com;id", "-bad.example.com", ""} {
		gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true, Zones: []v1alpha1.DNSZone{{Name: name, Servers: []string{"10.1.0.53"}}}})
		err := validateGateway(gw)
		if err == nil || !strings.Contains(err.Error(), "spec.dns.zones[0].name") {
			t.Errorf("zone name %q: want an error naming spec.dns.zones[0].name, got %v", name, err)
		}
	}
}

func TestValidate_DNS_ZoneServerCount(t *testing.T) {
	for _, servers := range [][]string{nil, {"1.1.1.1", "1.0.0.1", "8.8.8.8", "8.8.4.4"}, {"not-an-ip"}} {
		gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true, Zones: []v1alpha1.DNSZone{{Name: "corp.example.com", Servers: servers}}})
		err := validateGateway(gw)
		if err == nil || !strings.Contains(err.Error(), "spec.dns.zones[0].servers") {
			t.Errorf("servers %v: want an error naming spec.dns.zones[0].servers, got %v", servers, err)
		}
	}
}

func TestValidate_DNS_AcceptsValid(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{
		Enabled:  true,
		Upstream: []string{"161.26.0.7", "161.26.0.8"},
		Zones:    []v1alpha1.DNSZone{{Name: "corp.example.com", Servers: []string{"10.1.0.53"}}},
		Domain:   "vms.internal",
	})
	if err := validateGateway(gw); err != nil {
		t.Fatalf("valid DNS block refused: %v", err)
	}
}

func TestValidate_DNS_SegmentOverrideChecked(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true, Upstream: []string{"1.1.1.1"}})
	gw.Spec.Networks[0].DNS = &v1alpha1.NetworkDNS{Upstream: []string{"1.1.1.1", "1.0.0.1", "8.8.8.8", "8.8.4.4"}}
	err := validateGateway(gw)
	if err == nil || !strings.Contains(err.Error(), "spec.networks[0].dns.upstream") {
		t.Fatalf("want an error naming spec.networks[0].dns.upstream, got %v", err)
	}
}

func TestValidate_DHCP_RelayWithBindingsRefused(t *testing.T) {
	gw := dnsGateway(nil)
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{
		Mode:         "Relay",
		Relay:        &v1alpha1.DHCPRelay{Servers: []string{"10.2.0.5"}},
		Reservations: []v1alpha1.DHCPStaticReservation{{MAC: "fa:16:3e:aa:bb:cc", IP: "10.1.0.50"}},
	}
	err := validateGateway(gw)
	if err == nil || !strings.Contains(err.Error(), "spec.networks[0].dhcp") {
		t.Fatalf("want an error naming spec.networks[0].dhcp, got %v", err)
	}
}

func TestValidate_DHCP_RelayNeedsServers(t *testing.T) {
	gw := dnsGateway(nil)
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Mode: "Relay"}
	err := validateGateway(gw)
	if err == nil || !strings.Contains(err.Error(), "spec.networks[0].dhcp.relay.servers") {
		t.Fatalf("want an error naming spec.networks[0].dhcp.relay.servers, got %v", err)
	}
}

func TestValidate_DHCP_UnknownModeRefused(t *testing.T) {
	gw := dnsGateway(nil)
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Mode: "Proxy"}
	err := validateGateway(gw)
	if err == nil || !strings.Contains(err.Error(), "spec.networks[0].dhcp.mode") {
		t.Fatalf("want an error naming spec.networks[0].dhcp.mode, got %v", err)
	}
}
