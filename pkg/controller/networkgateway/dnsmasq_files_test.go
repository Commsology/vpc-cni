package networkgateway

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func baseSegment() segmentConfig {
	return segmentConfig{
		DHCP:        true,
		Iface:       "net2",
		Address:     "10.1.0.1",
		Range:       "10.1.0.10,10.1.0.254",
		LeaseTime:   "12h",
		Nameservers: []string{"161.26.0.7", "161.26.0.8"},
	}
}

func hasLine(conf, line string) bool {
	for _, l := range strings.Split(conf, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

func TestRenderSegmentConf_DNSOff_PortZero(t *testing.T) {
	conf := renderSegmentConf(baseSegment())
	for _, want := range []string{
		"port=0",
		"interface=net2",
		"listen-address=10.1.0.1",
		"bind-interfaces",
		"no-resolv",
		"dhcp-range=10.1.0.10,10.1.0.254,12h",
		"dhcp-hostsdir=/run/gw/net2/hosts.d",
		"dhcp-optsdir=/run/gw/net2/opts.d",
		"dhcp-leasefile=/var/lib/dnsmasq/dnsmasq-net2.leases",
		"dhcp-option=6,161.26.0.7,161.26.0.8",
	} {
		if !hasLine(conf, want) {
			t.Errorf("conf is missing line %q\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "server=") {
		t.Errorf("DNS off must not name upstream servers\n%s", conf)
	}
}

func TestRenderSegmentConf_DNSOn_ZonesLocalDomainListenOnSegmentOnly(t *testing.T) {
	seg := baseSegment()
	seg.DNS = &segmentDNS{
		Upstream:  []string{"161.26.0.7"},
		Zones:     []v1alpha1.DNSZone{{Name: "corp.example.com", Servers: []string{"10.1.0.53", "10.1.0.54"}}},
		CacheSize: 1000,
		Domain:    "vms.internal",
	}
	conf := renderSegmentConf(seg)
	for _, want := range []string{
		"listen-address=10.1.0.1",
		"server=161.26.0.7",
		"server=/corp.example.com/10.1.0.53",
		"server=/corp.example.com/10.1.0.54",
		"local=/vms.internal/",
		"domain=vms.internal",
		"expand-hosts",
		"cache-size=1000",
	} {
		if !hasLine(conf, want) {
			t.Errorf("conf is missing line %q\n%s", want, conf)
		}
	}
	if hasLine(conf, "port=0") {
		t.Errorf("DNS on must not disable the port\n%s", conf)
	}
}

func TestRenderSegmentConf_CacheOff(t *testing.T) {
	seg := baseSegment()
	seg.DNS = &segmentDNS{Upstream: []string{"161.26.0.7"}, CacheSize: 0}
	if conf := renderSegmentConf(seg); !hasLine(conf, "cache-size=0") {
		t.Errorf("cache size 0 must render cache-size=0\n%s", conf)
	}
}

func TestRenderSegmentConf_ExistingDHCPOptionsKept(t *testing.T) {
	seg := baseSegment()
	seg.SearchDomains = []string{"a.example.com", "b.example.com"}
	seg.LocalDomain = "lab.internal"
	seg.Options = &v1alpha1.DHCPOptions{
		Router:     "10.1.0.254",
		MTU:        int32Ptr(1400),
		NTPServers: []string{"10.1.0.123"},
		Custom:     []string{"dhcp-option=option:domain-search,x.example.com", "252,http://wpad"},
	}
	conf := renderSegmentConf(seg)
	for _, want := range []string{
		"dhcp-option=119,a.example.com,b.example.com",
		"domain=lab.internal",
		"expand-hosts",
		"dhcp-option=3,10.1.0.254",
		"dhcp-option=26,1400",
		"dhcp-option=42,10.1.0.123",
		"dhcp-option=option:domain-search,x.example.com",
		"dhcp-option=252,http://wpad",
	} {
		if !hasLine(conf, want) {
			t.Errorf("conf is missing line %q\n%s", want, conf)
		}
	}
}

func TestRenderHostsFile(t *testing.T) {
	got := renderHostsFile([]binding{
		{MAC: "aa:bb:cc:dd:ee:01", IP: "10.1.0.50", Hostname: "vm1"},
		{MAC: "aa:bb:cc:dd:ee:02", IP: "10.1.0.51"},
	})
	want := "aa:bb:cc:dd:ee:01,10.1.0.50,vm1\naa:bb:cc:dd:ee:02,10.1.0.51\n"
	if got != want {
		t.Errorf("hosts file\n got: %q\nwant: %q", got, want)
	}
	if renderHostsFile(nil) != "" {
		t.Errorf("no bindings must render an empty file")
	}
}

func TestRenderConfigMap_OwnedByGateway(t *testing.T) {
	gw := &v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "team-a", UID: "u-1"}}
	cm := renderConfigMap(gw, []segmentConfig{baseSegment()}, map[string][]binding{
		"net2": {{MAC: "aa:bb:cc:dd:ee:01", IP: "10.1.0.50", Hostname: "vm1"}},
	})
	if cm.Name != "gw-dnsmasq" || cm.Namespace != "team-a" {
		t.Errorf("name/namespace = %s/%s", cm.Namespace, cm.Name)
	}
	if len(cm.OwnerReferences) != 1 || cm.OwnerReferences[0].UID != "u-1" || cm.OwnerReferences[0].Controller == nil || !*cm.OwnerReferences[0].Controller {
		t.Errorf("ConfigMap must be controlled by the gateway, got %+v", cm.OwnerReferences)
	}
	if _, ok := cm.Data["net2.conf"]; !ok {
		t.Errorf("missing net2.conf, keys: %v", cm.Data)
	}
	if got := cm.Data["net2.hosts"]; got != "aa:bb:cc:dd:ee:01,10.1.0.50,vm1\n" {
		t.Errorf("net2.hosts = %q", got)
	}
}

func TestSegmentConfigFor_DHCPDefaults(t *testing.T) {
	gw := &v1alpha1.VPCNetworkGateway{}
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	net := v1alpha1.NetworkAttachment{Name: "seg", Kind: "ClusterUserDefinedNetwork", Address: "10.1.0.1/24"}
	seg := segmentConfigFor(gw, net, "net2", []string{"161.26.0.7"})
	if seg == nil {
		t.Fatal("DHCP enabled must give a segment config")
	}
	if seg.Address != "10.1.0.1" || seg.Range != "10.1.0.10,10.1.0.254" || seg.LeaseTime != "12h" {
		t.Errorf("segment = %+v", seg)
	}
	if len(seg.Nameservers) != 1 || seg.Nameservers[0] != "161.26.0.7" {
		t.Errorf("nameservers must fall back to the operator resolvers, got %v", seg.Nameservers)
	}

	gw.Spec.DHCP.Enabled = false
	if segmentConfigFor(gw, net, "net2", nil) != nil {
		t.Errorf("DHCP off for the segment must give no config")
	}
}

// A newline in any value would start a new dnsmasq directive (dhcp-script runs
// a program). Validation refuses such values; the renderer must not trust that.
func TestRender_NewlineInAValueCannotAddADirective(t *testing.T) {
	evil := "x\ndhcp-script=/bin/sh"
	seg := baseSegment()
	seg.Nameservers = []string{evil}
	seg.SearchDomains = []string{evil}
	seg.LocalDomain = evil
	seg.Options = &v1alpha1.DHCPOptions{Router: evil, NTPServers: []string{evil}, Custom: []string{evil}}
	seg.DNS = &segmentDNS{Upstream: []string{evil}, Zones: []v1alpha1.DNSZone{{Name: evil, Servers: []string{evil}}}, Domain: evil}
	for _, line := range strings.Split(renderSegmentConf(seg), "\n") {
		if strings.HasPrefix(line, "dhcp-script") {
			t.Errorf("a value injected the directive %q", line)
		}
	}
	hosts := renderHostsFile([]binding{{MAC: evil, IP: evil, Hostname: evil}})
	if strings.Count(hosts, "\n") != 1 {
		t.Errorf("a binding must stay on one line, got %q", hosts)
	}
}

// Without this, any guest could name itself after another VM or the gateway in
// its DHCP request and dnsmasq would answer DNS for that name. Only the names
// the operator wrote in the hosts file may resolve.
func TestRenderSegmentConf_DNSOn_IgnoresClientSuppliedNames(t *testing.T) {
	seg := baseSegment()
	seg.DNS = &segmentDNS{Upstream: []string{"161.26.0.7"}, CacheSize: 1000}
	if conf := renderSegmentConf(seg); !hasLine(conf, "dhcp-ignore-names") {
		t.Errorf("DNS on must ignore names that guests send\n%s", conf)
	}
}

// dnsmasq puts a dhcp-host name into DNS only while that client holds a lease.
// A VM with a static address never asks for one, so its name never resolved.
// Bound names are served from a hosts-format file that needs no lease.
func TestRenderSegmentConf_DNSOn_ServesBoundNamesWithoutALease(t *testing.T) {
	seg := baseSegment()
	seg.DNS = &segmentDNS{Upstream: []string{"161.26.0.7"}, CacheSize: 1000}
	if conf := renderSegmentConf(seg); !hasLine(conf, "addn-hosts=/run/gw/net2/dns.d") {
		t.Errorf("DNS on must read the bound names file\n%s", conf)
	}
	if conf := renderSegmentConf(baseSegment()); strings.Contains(conf, "addn-hosts") {
		t.Errorf("DNS off must not read a names file\n%s", conf)
	}
}

func TestRenderDNSHostsFile_DuplicateNameKeepsFirst(t *testing.T) {
	got := renderDNSHostsFile([]binding{
		{MAC: "aa:bb:cc:dd:ee:01", IP: "10.1.0.50", Hostname: "vm1"},
		{MAC: "aa:bb:cc:dd:ee:02", IP: "10.1.0.51", Hostname: "vm1"},
		{MAC: "aa:bb:cc:dd:ee:03", IP: "10.1.0.52", Hostname: "vm3"},
	})
	if want := "10.1.0.50 vm1\n10.1.0.52 vm3\n"; got != want {
		t.Errorf("a name already written must not point at a second address\n got: %q\nwant: %q", got, want)
	}
}

func TestRenderDNSHostsFile(t *testing.T) {
	got := renderDNSHostsFile([]binding{
		{MAC: "aa:bb:cc:dd:ee:01", IP: "10.1.0.50", Hostname: "vm1"},
		{MAC: "aa:bb:cc:dd:ee:02", IP: "10.1.0.51"},
		{MAC: "aa:bb:cc:dd:ee:03", IP: "10.1.0.52", Hostname: "web.prod"},
		{MAC: "aa:bb:cc:dd:ee:04", IP: "10.1.0.53", Hostname: "vm4\n10.9.9.9 gateway"},
		{MAC: "aa:bb:cc:dd:ee:05", IP: "10.1.0.54 gateway", Hostname: "vm5"},
	})
	if want := "10.1.0.50 vm1\n"; got != want {
		t.Errorf("only valid IPv4 addresses with single-label names may reach DNS\n got: %q\nwant: %q", got, want)
	}
	if renderDNSHostsFile(nil) != "" {
		t.Errorf("no bindings must render an empty file")
	}
}

func TestRenderConfigMap_BoundNamesFile(t *testing.T) {
	gw := &v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "team-a"}}
	cm := renderConfigMap(gw, []segmentConfig{baseSegment()}, map[string][]binding{
		"net2": {{MAC: "aa:bb:cc:dd:ee:01", IP: "10.1.0.50", Hostname: "vm1"}},
	})
	if got := cm.Data["net2.dns"]; got != "10.1.0.50 vm1\n" {
		t.Errorf("net2.dns = %q", got)
	}
}
