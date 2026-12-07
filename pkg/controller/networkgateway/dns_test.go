package networkgateway

import (
	"context"
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func dnsOnGateway(dns *v1alpha1.GatewayDNS) *v1alpha1.VPCNetworkGateway {
	gw := makeTestVNG("gw", "default")
	gw.Spec.DNS = dns
	return gw
}

func TestSegmentConfigFor_DNSOn_UsesGatewaySettings(t *testing.T) {
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{
		Enabled:  true,
		Upstream: []string{"9.9.9.9"},
		Zones:    []v1alpha1.DNSZone{{Name: "corp.example.com", Servers: []string{"10.1.0.53"}}},
		Domain:   "vms.internal",
	})
	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", []string{"161.26.0.7"})
	if seg == nil || seg.DNS == nil {
		t.Fatalf("DNS on must give a DNS section, got %+v", seg)
	}
	if got := seg.DNS.Upstream; len(got) != 1 || got[0] != "9.9.9.9" {
		t.Errorf("upstream = %v", got)
	}
	if len(seg.DNS.Zones) != 1 || seg.DNS.Zones[0].Name != "corp.example.com" {
		t.Errorf("zones = %v", seg.DNS.Zones)
	}
	if seg.DNS.Domain != "vms.internal" || seg.DNS.CacheSize != 1000 {
		t.Errorf("domain=%q cache=%d, want vms.internal and the default 1000", seg.DNS.Domain, seg.DNS.CacheSize)
	}
}

func TestSegmentConfigFor_DNS_UpstreamDefaultsToOperatorResolvers(t *testing.T) {
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{Enabled: true})
	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", []string{"161.26.0.7", "161.26.0.8"})
	if got := strings.Join(seg.DNS.Upstream, ","); got != "161.26.0.7,161.26.0.8" {
		t.Errorf("upstream = %q, want the operator resolvers", got)
	}
}

func TestSegmentConfigFor_DNS_CacheZeroMeansOff(t *testing.T) {
	zero := int32(0)
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{Enabled: true, CacheSize: &zero})
	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", nil)
	if seg.DNS.CacheSize != 0 {
		t.Errorf("cache size = %d, an explicit 0 must stay 0", seg.DNS.CacheSize)
	}
}

func TestSegmentConfigFor_DNS_SegmentOverrideReplacesLists(t *testing.T) {
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{
		Enabled:  true,
		Upstream: []string{"9.9.9.9"},
		Zones:    []v1alpha1.DNSZone{{Name: "corp.example.com", Servers: []string{"10.1.0.53"}}},
	})
	gw.Spec.Networks[0].DNS = &v1alpha1.NetworkDNS{
		Upstream: []string{"1.1.1.1"},
		Zones:    []v1alpha1.DNSZone{{Name: "lab.example.com", Servers: []string{"10.2.0.53"}}},
	}
	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", nil)
	if len(seg.DNS.Upstream) != 1 || seg.DNS.Upstream[0] != "1.1.1.1" {
		t.Errorf("upstream = %v, want the segment's", seg.DNS.Upstream)
	}
	if len(seg.DNS.Zones) != 1 || seg.DNS.Zones[0].Name != "lab.example.com" {
		t.Errorf("zones = %v, want the segment's", seg.DNS.Zones)
	}
}

func TestSegmentConfigFor_DNS_SegmentCanSwitchItOff(t *testing.T) {
	off := false
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{Enabled: true})
	gw.Spec.Networks[0].DNS = &v1alpha1.NetworkDNS{Enabled: &off}
	if seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", nil); seg != nil {
		t.Errorf("DNS off for the segment and no DHCP must give no config, got %+v", seg)
	}
}

func TestSegmentConfigFor_DNSOnlySegmentHasNoDHCPLines(t *testing.T) {
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{Enabled: true, Upstream: []string{"9.9.9.9"}})
	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", nil)
	if seg == nil {
		t.Fatal("DNS-only segment must give a config")
	}
	conf := renderSegmentConf(*seg)
	for _, serving := range []string{"dhcp-range", "dhcp-hostsdir", "dhcp-optsdir", "dhcp-option", "dhcp-leasefile"} {
		if strings.Contains(conf, serving) {
			t.Errorf("a DNS-only segment must render no DHCP serving line (%s):\n%s", serving, conf)
		}
	}
	if !hasLine(conf, "server=9.9.9.9") || !hasLine(conf, "listen-address=10.100.0.1") {
		t.Errorf("DNS settings missing:\n%s", conf)
	}
}

func TestOption6_RouterAddressWhenDNSOnAndNoNameserversNamed(t *testing.T) {
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{Enabled: true})
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", []string{"161.26.0.7"})
	if got := strings.Join(seg.Nameservers, ","); got != "10.100.0.1" {
		t.Errorf("option 6 = %q, want the router address", got)
	}

	gw.Spec.DHCP.DNS = &v1alpha1.DHCPDNSConfig{Nameservers: []string{"9.9.9.9"}}
	seg = segmentConfigFor(gw, gw.Spec.Networks[0], "net1", []string{"161.26.0.7"})
	if got := strings.Join(seg.Nameservers, ","); got != "9.9.9.9" {
		t.Errorf("option 6 = %q, named nameservers must win", got)
	}
}

func TestEnsureConfigMap_RegisterVMsFalseKeepsHostnamesOutOfDNS(t *testing.T) {
	no := false
	gw := dhcpGateway("12h", fakeReservation("fa:16:3e:aa:bb:cc", "10.100.0.50", "vm-1"))
	gw.Spec.DNS = &v1alpha1.GatewayDNS{Enabled: true, RegisterVMs: &no}
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	cm, _ := get()
	if got := cm.Data["net1.hosts"]; got != "fa:16:3e:aa:bb:cc,10.100.0.50\n" {
		t.Errorf("registerVMs=false must write no hostname, got %q", got)
	}
	if got := cm.Data["net1.dns"]; got != "" {
		t.Errorf("registerVMs=false must put no name in DNS, got %q", got)
	}
}

func TestBuildPod_DNSOnlyGatewayMountsConfigAndNoLeaseVolume(t *testing.T) {
	gw := dnsOnGateway(&v1alpha1.GatewayDNS{Enabled: true, Upstream: []string{"9.9.9.9"}})
	pod := buildPod(gw, testRouterImage, "cluster-abc", "")
	if findVolume(pod, "gw-config") == nil || findVolume(pod, "gw-run") == nil {
		t.Errorf("DNS-only gateway needs the config and run volumes")
	}
	if findVolume(pod, "dhcp-leases") != nil {
		t.Errorf("no spec.dhcp block means no lease volume")
	}
}
