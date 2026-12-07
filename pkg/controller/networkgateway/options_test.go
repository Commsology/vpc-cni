package networkgateway

import (
	"context"
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func gwWithOptions(o *v1alpha1.DHCPOptions) *v1alpha1.VPCNetworkGateway {
	gw := dnsGateway(nil)
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, Options: o}
	return gw
}

func TestValidate_DHCPOptions_NewFields(t *testing.T) {
	cases := map[string]struct {
		o     *v1alpha1.DHCPOptions
		field string
	}{
		"route destination": {&v1alpha1.DHCPOptions{Routes: []v1alpha1.ClasslessRoute{{Destination: "10.2.0.0", Via: "10.1.0.254"}}}, "spec.dhcp.options.routes[0].destination"},
		"route via":         {&v1alpha1.DHCPOptions{Routes: []v1alpha1.ClasslessRoute{{Destination: "10.2.0.0/24", Via: "x;id"}}}, "spec.dhcp.options.routes[0].via"},
		"domain name":       {&v1alpha1.DHCPOptions{DomainName: "a b"}, "spec.dhcp.options.domainName"},
		"tftp server":       {&v1alpha1.DHCPOptions{TFTPServer: "x y"}, "spec.dhcp.options.tftpServer"},
		"boot file":         {&v1alpha1.DHCPOptions{BootFile: "a,b"}, "spec.dhcp.options.bootFile"},
	}
	for name, tc := range cases {
		err := validateGateway(gwWithOptions(tc.o))
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: want an error naming %s, got %v", name, tc.field, err)
		}
	}
	ok := &v1alpha1.DHCPOptions{
		Routes:     []v1alpha1.ClasslessRoute{{Destination: "10.2.0.0/24", Via: "10.1.0.254"}},
		DomainName: "lab.internal", TFTPServer: "10.1.0.9", BootFile: "pxe/pxelinux.0",
	}
	if err := validateGateway(gwWithOptions(ok)); err != nil {
		t.Errorf("valid options refused: %v", err)
	}
}

func TestValidate_Reservation_PerBindingFields(t *testing.T) {
	bad := map[string]v1alpha1.DHCPStaticReservation{
		"gateway":   {MAC: "fa:16:3e:aa:bb:cc", IP: "10.1.0.50", Gateway: "x"},
		"dns":       {MAC: "fa:16:3e:aa:bb:cc", IP: "10.1.0.50", DNS: []string{"1.1.1.1", "1.0.0.1", "8.8.8.8", "8.8.4.4"}},
		"leaseTime": {MAC: "fa:16:3e:aa:bb:cc", IP: "10.1.0.50", LeaseTime: "soon"},
		"options":   {MAC: "fa:16:3e:aa:bb:cc", IP: "10.1.0.50", Options: []string{"dhcp-script=/bin/sh"}},
	}
	for field, res := range bad {
		gw := dnsGateway(nil)
		gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
		gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Reservations: []v1alpha1.DHCPStaticReservation{res}}
		err := validateGateway(gw)
		if err == nil || !strings.Contains(err.Error(), "reservations[0]."+strings.ToLower(field[:1])+field[1:]) {
			t.Errorf("%s: want an error naming reservations[0].%s, got %v", field, field, err)
		}
	}
}

func TestRender_ClasslessRoutesDomainTFTPBoot(t *testing.T) {
	seg := baseSegment()
	seg.Options = &v1alpha1.DHCPOptions{
		Routes:     []v1alpha1.ClasslessRoute{{Destination: "10.2.0.0/24", Via: "10.1.0.254"}, {Destination: "10.3.0.0/24", Via: "10.1.0.253"}},
		DomainName: "lab.internal", TFTPServer: "10.1.0.9", BootFile: "pxelinux.0",
	}
	conf := renderSegmentConf(seg)
	for _, want := range []string{
		"dhcp-option=121,10.2.0.0/24,10.1.0.254,10.3.0.0/24,10.1.0.253",
		"dhcp-option=15,lab.internal",
		"dhcp-option=66,10.1.0.9",
		"dhcp-option=67,pxelinux.0",
	} {
		if !hasLine(conf, want) {
			t.Errorf("missing %q\n%s", want, conf)
		}
	}
}

func TestRenderHostsAndOptsFiles_PerBinding(t *testing.T) {
	b := binding{
		MAC: "aa:bb:cc:dd:ee:01", IP: "10.1.0.50", Hostname: "vm1", LeaseTime: "6h",
		Gateway: "10.1.0.254", DNS: []string{"9.9.9.9", "8.8.8.8"}, Options: []string{"option:ntp-server,10.1.0.123"},
	}
	plain := binding{MAC: "aa:bb:cc:dd:ee:02", IP: "10.1.0.51"}
	hosts := renderHostsFile([]binding{b, plain})
	if want := "aa:bb:cc:dd:ee:01,set:baabbccddee01,10.1.0.50,vm1,6h\naa:bb:cc:dd:ee:02,10.1.0.51\n"; hosts != want {
		t.Errorf("hosts\n got: %q\nwant: %q", hosts, want)
	}
	opts := renderOptsFile([]binding{b, plain})
	want := "tag:baabbccddee01,option:router,10.1.0.254\n" +
		"tag:baabbccddee01,option:dns-server,9.9.9.9,8.8.8.8\n" +
		"tag:baabbccddee01,option:ntp-server,10.1.0.123\n"
	if opts != want {
		t.Errorf("opts\n got: %q\nwant: %q", opts, want)
	}
	if renderOptsFile([]binding{plain}) != "" {
		t.Errorf("bindings with no per-binding settings must render an empty opts file")
	}
}

func TestRenderConfigMap_HasOptsKey(t *testing.T) {
	gw := dhcpGateway("12h")
	cm := renderConfigMap(gw, []segmentConfig{baseSegment()}, map[string][]binding{
		"net2": {{MAC: "aa:bb:cc:dd:ee:01", IP: "10.1.0.50", Gateway: "10.1.0.254"}},
	})
	if got := cm.Data["net2.opts"]; !strings.Contains(got, "option:router,10.1.0.254") {
		t.Errorf("net2.opts = %q", got)
	}
}

func TestSegmentConfigFor_RelaySegment(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true, Upstream: []string{"9.9.9.9"}})
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Mode: "Relay", Relay: &v1alpha1.DHCPRelay{Servers: []string{"10.2.0.5", "10.2.0.6"}}}
	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", nil)
	if seg == nil || seg.DHCP || seg.DNS != nil || len(seg.Relay) != 2 {
		t.Fatalf("a relay segment relays and serves nothing else, got %+v", seg)
	}
	conf := renderSegmentConf(*seg)
	for _, want := range []string{"dhcp-relay=10.1.0.1,10.2.0.5", "dhcp-relay=10.1.0.1,10.2.0.6", "port=0"} {
		if !hasLine(conf, want) {
			t.Errorf("missing %q\n%s", want, conf)
		}
	}
	for _, banned := range []string{"dhcp-range", "dhcp-hostsdir", "server="} {
		if strings.Contains(conf, banned) {
			t.Errorf("a relay segment must not render %s\n%s", banned, conf)
		}
	}
}

func TestDiscoverBindings_VMDHCPOptionsFlowAndAreChecked(t *testing.T) {
	good := vvmWith("vm-a", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50")
	good.Spec.Networks[0].DHCPOptions = []string{"option:ntp-server,10.100.0.123"}
	evil := vvmWith("vm-b", "default", "app-net", "fa:16:3e:10:20:31", "10.100.0.51")
	evil.Spec.Networks[0].DHCPOptions = []string{"dhcp-script=/bin/sh"}

	got, rejected, err := discoverBindings(context.Background(), bindingsClient(good, evil), "default", "app-net", testCIDR, testRouter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Hostname != "vm-a" || len(got[0].Options) != 1 || got[0].Options[0] != "option:ntp-server,10.100.0.123" {
		t.Errorf("bindings = %+v", got)
	}
	if len(rejected) != 1 || rejected[0].VM != "vm-b" || !strings.Contains(strings.ToLower(rejected[0].Reason), "option") {
		t.Errorf("a VM with a disallowed DHCP option must be rejected, got %+v", rejected)
	}
}

func TestEnsureConfigMap_ManualReservationFieldsReachTheFiles(t *testing.T) {
	gw := dhcpGateway("12h", v1alpha1.DHCPStaticReservation{
		MAC: "fa:16:3e:aa:bb:cc", IP: "10.100.0.50", Hostname: "vm-1", Gateway: "10.100.0.254", LeaseTime: "2h",
	})
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	cm, _ := get()
	if got := cm.Data["net1.hosts"]; got != "fa:16:3e:aa:bb:cc,set:bfa163eaabbcc,10.100.0.50,vm-1,2h\n" {
		t.Errorf("net1.hosts = %q", got)
	}
	if got := cm.Data["net1.opts"]; got != "tag:bfa163eaabbcc,option:router,10.100.0.254\n" {
		t.Errorf("net1.opts = %q", got)
	}
}
