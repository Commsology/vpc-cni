package networkgateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// supervisorAllows runs the supervisor's real conf_allowed function (taken from
// router/bin/gw-dhcpd) over conf for the interface net1.
func supervisorAllows(t *testing.T, conf string) bool {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "router", "bin", "gw-dhcpd"))
	if err != nil {
		t.Fatal(err)
	}
	fn := regexp.MustCompile(`(?s)conf_allowed\(\) \{.*?\n\}\n`).Find(src)
	if fn == nil {
		t.Fatal("conf_allowed not found in router/bin/gw-dhcpd")
	}
	file := filepath.Join(t.TempDir(), "net1.conf")
	if err := os.WriteFile(file, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", "IF=net1\n"+string(fn)+"\nconf_allowed \"$1\"", "_", file)
	return cmd.Run() == nil
}

// supervisorAllowsNames runs the supervisor's real dns_allowed function over a
// bound names file.
func supervisorAllowsNames(t *testing.T, names string) bool {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "router", "bin", "gw-dhcpd"))
	if err != nil {
		t.Fatal(err)
	}
	fn := regexp.MustCompile(`(?s)dns_allowed\(\) \{.*?\n\}\n`).Find(src)
	if fn == nil {
		t.Fatal("dns_allowed not found in router/bin/gw-dhcpd")
	}
	file := filepath.Join(t.TempDir(), "net1.dns")
	if err := os.WriteFile(file, []byte(names), 0o600); err != nil {
		t.Fatal(err)
	}
	return exec.Command("bash", "-c", string(fn)+"\ndns_allowed \"$1\"", "_", file).Run() == nil
}

func TestSupervisorNamesAllowList_AcceptsWhatTheRendererWritesOnly(t *testing.T) {
	names := renderDNSHostsFile([]binding{
		{IP: "10.1.0.50", Hostname: "vm1"},
		{IP: "10.1.0.51", Hostname: strings.Repeat("a", 62) + "9"},
		{IP: "10.1.0.52", Hostname: "web-01"},
	})
	if !supervisorAllowsNames(t, names) {
		t.Errorf("the supervisor refuses the names file the renderer writes:\n%s", names)
	}
	if !supervisorAllowsNames(t, "") {
		t.Errorf("the supervisor must accept an empty names file")
	}
	for _, bad := range []string{"10.1.0.50 web.prod\n", "10.1.0.50 vm1 vm2\n", "10.1.0.50\tvm1\n", "::1 vm1\n", "10.1.0.50 -vm\n", "10.1.0.50 VM1\n", "10.1.0.50 " + strings.Repeat("a", 64) + "\n"} {
		if supervisorAllowsNames(t, names+bad) {
			t.Errorf("the supervisor must refuse a names file with %q", bad)
		}
	}
}

func TestSupervisorAllowList_HarnessRejectsADangerousLine(t *testing.T) {
	if supervisorAllows(t, "interface=net1\ndhcp-script=/bin/sh\n") {
		t.Fatal("the harness must reject dhcp-script, or it proves nothing")
	}
}

// If the renderer and the supervisor's allow-list drift apart, a legitimate
// config is refused on a live gateway. Render every shape and ask the supervisor.
func TestSupervisorAllowList_AcceptsEverythingTheRendererWrites(t *testing.T) {
	mtu := int32(1400)
	full := baseSegment()
	full.Iface = "net1"
	full.SearchDomains = []string{"a.example.com"}
	full.LocalDomain = "lab.internal"
	full.Options = &v1alpha1.DHCPOptions{
		Router: "10.1.0.254", MTU: &mtu, NTPServers: []string{"10.1.0.123"},
		Custom:     []string{"dhcp-option=option:domain-search,x.example.com", "252,http://wpad"},
		Routes:     []v1alpha1.ClasslessRoute{{Destination: "10.2.0.0/24", Via: "10.1.0.254"}, {Destination: "10.3.0.0/16", Via: "10.1.0.253"}},
		DomainName: "lab.internal", TFTPServer: "boot.lab.internal", BootFile: "pxe/pxelinux.0",
	}
	full.DNS = &segmentDNS{
		Upstream:  []string{"161.26.0.7", "161.26.0.8"},
		Zones:     []v1alpha1.DNSZone{{Name: "corp.example.com", Servers: []string{"10.1.0.53", "10.1.0.54"}}},
		CacheSize: 1000,
		Domain:    "vms.internal",
	}
	dhcpOnly := baseSegment()
	dhcpOnly.Iface = "net1"
	dnsOnly := segmentConfig{Iface: "net1", Address: "10.1.0.1", DNS: &segmentDNS{Upstream: []string{"9.9.9.9"}, CacheSize: 0}}
	infinite := baseSegment()
	infinite.Iface = "net1"
	infinite.LeaseTime = "infinite"

	relay := segmentConfig{Iface: "net1", Address: "10.1.0.1", Relay: []string{"10.2.0.5", "10.2.0.6"}}

	for name, seg := range map[string]segmentConfig{"full": full, "dhcp only": dhcpOnly, "dns only": dnsOnly, "infinite lease": infinite, "relay": relay} {
		if conf := renderSegmentConf(seg); !supervisorAllows(t, conf) {
			t.Errorf("%s: the supervisor refuses what the renderer writes:\n%s", name, conf)
		}
	}
}

// longName is a valid DNS name of exactly n characters (n <= 255).
func longName(n int) string {
	s := []byte(strings.Repeat(strings.Repeat("a", 63)+".", 4)[:n])
	s[n-1] = 'a'
	return string(s)
}

// The supervisor refuses any line over 900 characters. No spec the API accepts
// may render one: render the largest valid spec and ask the supervisor.
func TestSupervisorAllowList_AcceptsTheLargestValidSpec(t *testing.T) {
	ip := "255.255.255.255"
	name := longName(253)
	routes := make([]v1alpha1.ClasslessRoute, maxDHCPRoutes)
	for i := range routes {
		routes[i] = v1alpha1.ClasslessRoute{Destination: ip + "/32", Via: ip}
	}
	fill := func(n int, v string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = v
		}
		return out
	}
	mtu := int32(65535)
	opts := &v1alpha1.DHCPOptions{
		Router: ip, MTU: &mtu, NTPServers: fill(maxDHCPNTPServers, name), Routes: routes,
		DomainName: name, TFTPServer: name, BootFile: strings.Repeat("b", 128),
		Custom: []string{"dhcp-option=" + "252," + strings.Repeat("c", 128-len("dhcp-option=252,"))},
	}
	dhcpDNS := &v1alpha1.DHCPDNSConfig{Nameservers: fill(maxDHCPNameservers, ip), SearchDomains: fill(maxDHCPSearchDomains, name), LocalDomain: name}
	if err := validateDHCPOptions("options", opts); err != nil {
		t.Fatalf("precondition: the options are valid, got %v", err)
	}
	if err := validateDHCPDNS("dns", dhcpDNS); err != nil {
		t.Fatalf("precondition: the DNS settings are valid, got %v", err)
	}
	zones := make([]v1alpha1.DNSZone, 32)
	for i := range zones {
		zones[i] = v1alpha1.DNSZone{Name: name, Servers: fill(3, ip)}
	}
	seg := segmentConfig{
		DHCP: true, Iface: "net1", Address: ip, Range: ip + "," + ip, LeaseTime: "999999999w",
		Nameservers: dhcpDNS.Nameservers, SearchDomains: dhcpDNS.SearchDomains, LocalDomain: dhcpDNS.LocalDomain, Options: opts,
		DNS: &segmentDNS{Upstream: fill(3, ip), Zones: zones, CacheSize: 10000, Domain: name},
	}
	if conf := renderSegmentConf(seg); !supervisorAllows(t, conf) {
		for _, l := range strings.Split(conf, "\n") {
			if len(l) > 900 {
				t.Errorf("line of %d characters: %.60s...", len(l), l)
			}
		}
		t.Errorf("the supervisor refuses the largest valid spec")
	}
}

// Go validation holds the same item limits as the CRD, so a stored state
// re-checked on read cannot exceed them either.
func TestValidate_DHCPListLimits(t *testing.T) {
	ips := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "10.0.0.1"
		}
		return out
	}
	names := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "a.example.com"
		}
		return out
	}
	routes := make([]v1alpha1.ClasslessRoute, maxDHCPRoutes+1)
	for i := range routes {
		routes[i] = v1alpha1.ClasslessRoute{Destination: "10.2.0.0/24", Via: "10.1.0.254"}
	}
	for name, err := range map[string]error{
		"routes":        validateDHCPOptions("o", &v1alpha1.DHCPOptions{Routes: routes}),
		"ntpServers":    validateDHCPOptions("o", &v1alpha1.DHCPOptions{NTPServers: ips(maxDHCPNTPServers + 1)}),
		"custom length": validateDHCPOptions("o", &v1alpha1.DHCPOptions{Custom: []string{"252," + strings.Repeat("c", 130)}}),
		"nameservers":   validateDHCPDNS("d", &v1alpha1.DHCPDNSConfig{Nameservers: ips(maxDHCPNameservers + 1)}),
		"searchDomains": validateDHCPDNS("d", &v1alpha1.DHCPDNSConfig{SearchDomains: names(maxDHCPSearchDomains + 1)}),
	} {
		if err == nil {
			t.Errorf("%s: one more than the limit must be refused", name)
		}
	}
}
