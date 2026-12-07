package networkgateway

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// makeTestVNG returns a minimal VPCNetworkGateway for pod builder tests.
func makeTestVNG(name, namespace string) *v1alpha1.VPCNetworkGateway {
	return &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			UID:       types.UID("test-uid-1234"),
		},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Networks: []v1alpha1.NetworkAttachment{
				{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
			},
		},
	}
}

// TestBuildPod_BasicStructure verifies name, namespace, owner reference, and labels.
func TestBuildPod_BasicStructure(t *testing.T) {
	gw := makeTestVNG("my-gateway", "default")
	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	// Name: "vng-<name>" truncated to 63 chars
	expectedName := "vng-my-gateway"
	if pod.Name != expectedName {
		t.Errorf("expected pod name %q, got %q", expectedName, pod.Name)
	}

	// Namespace matches CR
	if pod.Namespace != "default" {
		t.Errorf("expected namespace 'default', got %q", pod.Namespace)
	}

	// Owner reference
	if len(pod.OwnerReferences) != 1 {
		t.Fatalf("expected 1 owner reference, got %d", len(pod.OwnerReferences))
	}
	ref := pod.OwnerReferences[0]
	if ref.Kind != "VPCNetworkGateway" {
		t.Errorf("expected owner Kind 'VPCNetworkGateway', got %q", ref.Kind)
	}
	if ref.Name != "my-gateway" {
		t.Errorf("expected owner Name 'my-gateway', got %q", ref.Name)
	}
	if string(ref.UID) != "test-uid-1234" {
		t.Errorf("expected owner UID 'test-uid-1234', got %q", ref.UID)
	}
	if ref.Controller == nil || !*ref.Controller {
		t.Error("expected Controller=true on owner reference")
	}

	// Labels
	if pod.Labels["app"] != "vng-my-gateway" {
		t.Errorf("expected label app='vng-my-gateway', got %q", pod.Labels["app"])
	}
	if pod.Labels["vpc.rovs.ibm.com/managed-by"] != "networkgateway" {
		t.Errorf("expected label managed-by='networkgateway', got %q", pod.Labels["vpc.rovs.ibm.com/managed-by"])
	}

	// Single container
	if len(pod.Spec.Containers) != 1 {
		t.Fatalf("expected 1 container, got %d", len(pod.Spec.Containers))
	}
}

// TestBuildPod_NameTruncation verifies long names are truncated to 63 characters.
func TestBuildPod_NameTruncation(t *testing.T) {
	gw := makeTestVNG("this-is-a-very-long-gateway-name-that-would-exceed-the-limit-for-a-kubernetes-pod-name", "default")
	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	if len(pod.Name) > 63 {
		t.Errorf("pod name exceeds 63 chars: len=%d name=%q", len(pod.Name), pod.Name)
	}
}

// TestBuildPod_MultusAnnotations verifies the Multus annotation with 2 networks + uplink.
func TestBuildPod_MultusAnnotations(t *testing.T) {
	gw := makeTestVNG("gw1", "ns1")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{
		Network:   "uplink-net",
		Namespace: "infra",
	}
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{
		{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
		{Name: "db-net", Kind: "ClusterUserDefinedNetwork", Namespace: "data", Address: "10.200.0.1/24"},
	}

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	raw := pod.Annotations["k8s.v1.cni.cncf.io/networks"]
	if raw == "" {
		t.Fatal("expected k8s.v1.cni.cncf.io/networks annotation to be present")
	}

	var attachments []map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &attachments); err != nil {
		t.Fatalf("failed to parse Multus annotation JSON: %v", err)
	}

	// 2 workload networks + 1 uplink = 3 total
	if len(attachments) != 3 {
		t.Fatalf("expected 3 network attachments, got %d: %v", len(attachments), attachments)
	}

	// uplink entry (first)
	if attachments[0]["name"] != "uplink-net" {
		t.Errorf("expected uplink attachment name 'uplink-net', got %q", attachments[0]["name"])
	}
	if attachments[0]["namespace"] != "infra" {
		t.Errorf("expected uplink namespace 'infra', got %q", attachments[0]["namespace"])
	}

	// workload entries
	foundAppNet := false
	foundDbNet := false
	for _, a := range attachments[1:] {
		if a["name"] == "app-net" {
			foundAppNet = true
		}
		if a["name"] == "db-net" {
			foundDbNet = true
			if a["namespace"] != "data" {
				t.Errorf("expected db-net namespace 'data', got %q", a["namespace"])
			}
		}
	}
	if !foundAppNet {
		t.Error("expected app-net in Multus attachments")
	}
	if !foundDbNet {
		t.Error("expected db-net in Multus attachments")
	}
}

// TestBuildPod_MultusAnnotations_NoUplink verifies Multus annotation when no uplink.
func TestBuildPod_MultusAnnotations_NoUplink(t *testing.T) {
	gw := makeTestVNG("gw-no-uplink", "default")
	gw.Spec.Uplink = nil
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{
		{Name: "net-a", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"},
		{Name: "net-b", Kind: "ClusterUserDefinedNetwork", Address: "10.101.0.1/24"},
	}

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	raw := pod.Annotations["k8s.v1.cni.cncf.io/networks"]
	var attachments []map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &attachments); err != nil {
		t.Fatalf("failed to parse Multus annotation JSON: %v", err)
	}

	// Only workload networks — no uplink
	if len(attachments) != 2 {
		t.Fatalf("expected 2 network attachments, got %d", len(attachments))
	}

	names := []interface{}{attachments[0]["name"], attachments[1]["name"]}
	for _, expected := range []string{"net-a", "net-b"} {
		found := false
		for _, n := range names {
			if n == expected {
				found = true
			}
		}
		if !found {
			t.Errorf("expected network %q in attachments", expected)
		}
	}
}

// TestBuildPod_InitScript_Firewall verifies nftables rules from spec.firewall appear in the init script.
func TestBuildPod_InitScript_Firewall(t *testing.T) {
	gw := makeTestVNG("gw-fw", "default")
	port := int32(80)
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{
		Enabled: true,
		Rules: []v1alpha1.FirewallRule{
			{
				Name:      "block-ingress-80",
				Action:    "deny",
				Direction: "ingress",
				Protocol:  "tcp",
				Port:      &port,
			},
		},
	}

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")
	script := pod.Spec.Containers[0].Command[2]

	if !strings.Contains(script, "nft") {
		t.Errorf("expected nftables commands in init script, got:\n%s", script)
	}
	if !strings.Contains(script, "drop") {
		t.Errorf("expected 'drop' action in firewall rule, got:\n%s", script)
	}
}

// TestBuildPod_InitScript_NAT verifies SNAT, DNAT, and NoNAT rules in the init script.
func TestBuildPod_InitScript_NAT(t *testing.T) {
	gw := makeTestVNG("gw-nat", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{
		Network: "uplink-net",
	}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		SNAT: []v1alpha1.SNATRule{
			{Source: "10.100.0.0/24", TranslatedAddress: "52.116.1.1"},
		},
		DNAT: []v1alpha1.DNATRule{
			{ExternalPort: 8080, InternalAddress: "10.100.0.10", InternalPort: 80, Protocol: "tcp"},
		},
		NoNAT: []v1alpha1.NoNATRule{
			{Source: "10.100.0.0/24", Destination: "192.168.0.0/16"},
		},
	}

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")
	script := pod.Spec.Containers[0].Command[2]

	// SNAT rule
	if !strings.Contains(script, "snat") {
		t.Errorf("expected 'snat' in init script, got:\n%s", script)
	}
	if !strings.Contains(script, "10.100.0.0/24") {
		t.Errorf("expected source CIDR '10.100.0.0/24' in SNAT rule, got:\n%s", script)
	}

	// DNAT rule
	if !strings.Contains(script, "dnat") {
		t.Errorf("expected 'dnat' in init script, got:\n%s", script)
	}
	if !strings.Contains(script, "10.100.0.10") {
		t.Errorf("expected internal address '10.100.0.10' in DNAT rule, got:\n%s", script)
	}

	// NoNAT rule — verifies the accept rule is present
	if !strings.Contains(script, "192.168.0.0/16") {
		t.Errorf("expected NoNAT dest '192.168.0.0/16' in init script, got:\n%s", script)
	}
}

// TestBuildPod_InitScript_SNATDefaultsToFloatingIP verifies an SNAT rule with
// no TranslatedAddress translates to the gateway's floating IP, as the CRD
// field documents ("If empty, the gateway's floating IP is used").
//
// It previously rendered as `masquerade`, which sources from the uplink
// interface's *private* address. That only worked because the uplink VNI was
// silently running with infrastructure NAT enabled. With infrastructure NAT
// correctly disabled the fabric no longer translates the private address, so
// masquerading breaks egress outright. Measured live 2026-07-27 on
// a lab cluster: egress sourced from 172.22.194.8 timed out,
// while the same request sourced from the floating IP or the PAR succeeded.
func TestBuildPod_InitScript_SNATDefaultsToFloatingIP(t *testing.T) {
	gw := makeTestVNG("gw-snat-fip", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		SNAT: []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}},
	}
	gw.Status.FloatingIP = "203.0.113.118"
	gw.Status.PublicAddressRangeCIDR = "198.51.100.192/28"

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if !strings.Contains(script, "snat to '203.0.113.118'") {
		t.Errorf("expected SNAT to the floating IP, got:\n%s", script)
	}
	if strings.Contains(script, "masquerade") {
		t.Errorf("expected no masquerade when a public egress address exists, got:\n%s", script)
	}
}

// TestBuildPod_InitScript_SNATFallsBackToPAR verifies that with no floating IP
// the SNAT source becomes the public address range's base address, which is
// the address actually configured on the uplink interface.
func TestBuildPod_InitScript_SNATFallsBackToPAR(t *testing.T) {
	gw := makeTestVNG("gw-snat-par", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		SNAT: []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}},
	}
	gw.Status.PublicAddressRangeCIDR = "198.51.100.192/28"

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if !strings.Contains(script, "snat to '198.51.100.192'") {
		t.Errorf("expected SNAT to the PAR base address, got:\n%s", script)
	}
}

// TestBuildPod_InitScript_SNATMasqueradesWithoutPublicAddress verifies the
// masquerade fallback survives for a gateway that has an uplink but no public
// address yet — during the window before the floating IP is allocated there is
// nothing better to translate to.
func TestBuildPod_InitScript_SNATMasqueradesWithoutPublicAddress(t *testing.T) {
	gw := makeTestVNG("gw-snat-none", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		SNAT: []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}},
	}

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if !strings.Contains(script, "masquerade") {
		t.Errorf("expected masquerade fallback when no public address is known, got:\n%s", script)
	}
}

// TestBuildPod_InitScript_SNATExplicitAddressWins verifies an operator-supplied
// TranslatedAddress still takes precedence over the derived default.
func TestBuildPod_InitScript_SNATExplicitAddressWins(t *testing.T) {
	gw := makeTestVNG("gw-snat-explicit", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		SNAT: []v1alpha1.SNATRule{{Source: "10.99.0.0/24", TranslatedAddress: "52.116.1.1"}},
	}
	gw.Status.FloatingIP = "203.0.113.118"

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if !strings.Contains(script, "snat to '52.116.1.1'") {
		t.Errorf("expected explicit TranslatedAddress to win, got:\n%s", script)
	}
}

// TestBuildPod_InitScript_DHCP verifies the script starts a supervisor for the
// DHCP segment and that its pool comes from the segment's rendered config.
func TestBuildPod_InitScript_DHCP(t *testing.T) {
	trueVal := true
	gw := makeTestVNG("gw-dhcp", "default")
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{
		{
			Name:    "app-net",
			Kind:    "ClusterUserDefinedNetwork",
			Address: "10.100.0.1/24",
			DHCP: &v1alpha1.NetworkDHCP{
				Enabled: &trueVal,
				Range: &v1alpha1.NetworkDHCPRange{
					Start: "10.100.0.20",
					End:   "10.100.0.200",
				},
			},
		},
	}
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{
		Enabled:   true,
		LeaseTime: "6h",
	}

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]
	if !strings.Contains(script, "gw-dhcpd net1 &") {
		t.Errorf("expected the supervisor for net1 in the init script, got:\n%s", script)
	}
	conf := renderSegmentConf(*segmentConfigFor(gw, gw.Spec.Networks[0], "net1", nil))
	if !hasLine(conf, "dhcp-range=10.100.0.20,10.100.0.200,6h") {
		t.Errorf("expected the pool 10.100.0.20-10.100.0.200 with a 6h lease in the config, got:\n%s", conf)
	}
}

// TestBuildPod_NodeSelectorAndTolerations verifies pod scheduling fields are applied.
func TestBuildPod_NodeSelectorAndTolerations(t *testing.T) {
	gw := makeTestVNG("gw-sched", "default")
	gw.Spec.Pod = &v1alpha1.RouterPodSpec{
		NodeSelector: map[string]string{
			"node-role.kubernetes.io/worker": "",
		},
	}

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	if _, ok := pod.Spec.NodeSelector["node-role.kubernetes.io/worker"]; !ok {
		t.Errorf("expected nodeSelector to be set on pod")
	}
}

// TestBuildPod_MetricsSidecar verifies that enabling metrics injects a second container.
func TestBuildPod_MetricsSidecar(t *testing.T) {
	gw := makeTestVNG("gw-metrics", "default")
	gw.Spec.Metrics = &v1alpha1.MetricsSpec{
		Enabled: true,
		Port:    9100,
	}

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	if len(pod.Spec.Containers) != 2 {
		t.Fatalf("expected 2 containers (gateway + metrics-exporter), got %d", len(pod.Spec.Containers))
	}

	found := false
	for _, c := range pod.Spec.Containers {
		if c.Name == metricsContainerName {
			found = true
		}
	}
	if !found {
		t.Errorf("expected container named %q in pod spec", metricsContainerName)
	}
}

// TestBuildPod_NoMetricsSidecar verifies that when metrics is nil, only the gateway container is present.
func TestBuildPod_NoMetricsSidecar(t *testing.T) {
	gw := makeTestVNG("gw-no-metrics", "default")
	// spec.Metrics is nil by default from makeTestVNG

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	if len(pod.Spec.Containers) != 1 {
		t.Fatalf("expected 1 container, got %d", len(pod.Spec.Containers))
	}
}

// TestBuildPod_UplinkBindsVNIAddressAndRoutes verifies the full uplink data
// path wiring (live incident 2026-07-13): the uplink Multus attachment binds
// the VNI's MAC, the init script sets the VNI's IP (with the subnet's prefix)
// and each workload's spec address, routes egress via the uplink subnet's
// implicit router, and dnsmasq binds net2 (net1 is the uplink).
func TestBuildPod_UplinkBindsVNIAddressAndRoutes(t *testing.T) {
	gw := makeTestVNG("gw-uplink", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	gw.Status.UplinkIP = "10.240.64.4"
	gw.Status.UplinkMAC = "02:00:00:aa:bb:cc"

	pod := buildPod(gw, testRouterImage, "cluster-abc", "10.240.64.0/24")

	// Uplink binds its VNI MAC; no attachment carries an IP in the Multus
	// request (OVN IP port security would blackhole forwarded traffic) — the
	// addresses are configured in-pod instead.
	multus := pod.Annotations["k8s.v1.cni.cncf.io/networks"]
	for _, want := range []string{
		`"name":"uplink-net"`,
		`"mac":"02:00:00:aa:bb:cc"`,
	} {
		if !strings.Contains(multus, want) {
			t.Errorf("expected multus annotation to contain %s, got:\n%s", want, multus)
		}
	}
	if strings.Contains(multus, `"ips":["10.100.0.1/24"]`) {
		t.Errorf("workload segment must NOT bind its IP in Multus (OVN port security), got:\n%s", multus)
	}

	if strings.Contains(multus, `"ips"`) {
		t.Errorf("no attachment may bind an IP in Multus (OVN port security), got:\n%s", multus)
	}

	script := pod.Spec.Containers[0].Command[2]
	if !strings.Contains(script, "ip addr replace '10.240.64.4/24' dev net1") {
		t.Errorf("expected in-pod uplink address config on net1, got:\n%s", script)
	}
	if !strings.Contains(script, "ip addr replace '10.100.0.1/24' dev net2") {
		t.Errorf("expected in-pod workload address config on net2, got:\n%s", script)
	}
	if !strings.Contains(script, "ip route replace default via '10.240.64.1' dev net1") {
		t.Errorf("expected uplink default route in init script, got:\n%s", script)
	}
	if !strings.Contains(script, "--interface=net2") && !strings.Contains(script, "net2") {
		t.Errorf("expected dnsmasq bound to net2 (workload nets start after the uplink), got:\n%s", script)
	}
	if strings.Contains(script, "net0") {
		t.Errorf("dnsmasq must not bind net0 (multus interfaces start at net1), got:\n%s", script)
	}
}

// TestBuildPod_UplinkIncludesPublicAddresses verifies the router also sets
// the gateway's public addresses (PAR CIDR, FIP) on the uplink. The uplink VNI
// runs EnableInfrastructureNat=false, so inbound public traffic arrives
// un-NAT'd (dst = the public IP) and the DNAT'd return path leaves with
// src = the public IP; the pod must own both (live incident 2026-07-15: PAR
// curl timed out with 0 packets captured on net1, when OVN port security
// lacked the addresses).
func TestBuildPod_UplinkIncludesPublicAddresses(t *testing.T) {
	gw := makeTestVNG("gw-pub", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Status.UplinkIP = "10.51.51.5"
	gw.Status.UplinkMAC = "02:00:02:cc:12:ea"
	gw.Status.PublicAddressRangeCIDR = "198.51.100.3/32"
	gw.Status.FloatingIP = "150.240.10.10"

	pod := buildPod(gw, testRouterImage, "cluster-abc", "10.51.51.0/24")

	script := pod.Spec.Containers[0].Command[2]
	for _, a := range []string{"10.51.51.5/24", "198.51.100.3/32", "150.240.10.10/32"} {
		if !strings.Contains(script, "ip addr replace '"+a+"' dev net1") {
			t.Errorf("expected the uplink to get %s, got:\n%s", a, script)
		}
	}
}

// TestBuildPod_UplinkNoPublicAddresses verifies nothing extra is bound when
// neither a PAR nor a FIP is provisioned.
func TestBuildPod_UplinkNoPublicAddresses(t *testing.T) {
	gw := makeTestVNG("gw-nopub", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Status.UplinkIP = "10.51.51.5"
	gw.Status.UplinkMAC = "02:00:02:cc:12:ea"

	pod := buildPod(gw, testRouterImage, "cluster-abc", "10.51.51.0/24")

	script := pod.Spec.Containers[0].Command[2]
	if got := strings.Count(script, "dev net1\n") - strings.Count(script, "ip route replace default via"); got != 1 ||
		!strings.Contains(script, "ip addr replace '10.51.51.5/24' dev net1") {
		t.Errorf("expected the uplink to get exactly the VNI IP, got:\n%s", script)
	}
}

// The firewall chain runs with policy drop, so its rules must match the real
// interface. Multus names attachments net1, net2, … and the uplink is net1 —
// the rest of the init script already uses that. Emitting a literal "uplink"
// matches nothing, so every forwarded packet hits the drop policy: enabling the
// firewall silently breaks the whole gateway, inbound and outbound.
// Verified live on a lab cluster: inbound via PAR timed out with
// the accept rule showing counter packets 0.
func TestBuildPod_InitScript_FirewallUsesRealUplinkInterface(t *testing.T) {
	gw := makeTestVNG("gw-fw-iface", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	port := int32(443)
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{
		Enabled: true,
		Rules: []v1alpha1.FirewallRule{
			{Name: "allow-443", Action: "allow", Direction: "ingress", Protocol: "tcp", Port: &port},
		},
	}

	script := buildPod(gw, testRouterImage, "cluster-abc", "10.0.0.0/24").Spec.Containers[0].Command[2]

	if strings.Contains(script, `"uplink"`) {
		t.Errorf(`firewall must not reference a literal "uplink" interface — no such interface exists:\n%s`, script)
	}
	if !strings.Contains(script, `iifname "net1"`) {
		t.Errorf(`expected the ingress rule to match iifname "net1", got:\n%s`, script)
	}
}

// An internal router has no uplink, so an interface match would name a segment
// arbitrarily. Omit it rather than emitting a rule that cannot match.
func TestBuildPod_InitScript_FirewallWithoutUplinkOmitsInterfaceMatch(t *testing.T) {
	gw := makeTestVNG("gw-fw-nouplink", "default")
	gw.Spec.Uplink = nil
	port := int32(443)
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{
		Enabled: true,
		Rules: []v1alpha1.FirewallRule{
			{Name: "allow-443", Action: "allow", Direction: "ingress", Protocol: "tcp", Port: &port},
		},
	}

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if strings.Contains(script, "iifname") || strings.Contains(script, "oifname") {
		t.Errorf("with no uplink there is no interface to match on:\n%s", script)
	}
	if !strings.Contains(script, "accept") {
		t.Errorf("the rule itself should still be emitted:\n%s", script)
	}
}

// DHCP guests get no cloud-init networkData, so the only way they learn a
// resolver is DHCP option 6. Without a default they boot with an address and a
// default route but no DNS — name resolution silently fails while IP traffic
// works, the same failure the static path had before a155bcd.
// Verified live on a lab cluster (T10e): the guest got
// 10.75.0.113 and a default route, and "resolvectl dns" showed no servers.
func TestBuildPod_DHCP_DefaultsNameserversToVPCResolvers(t *testing.T) {
	gw := makeTestVNG("gw-dhcp-dns", "default")
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{
		Range: &v1alpha1.NetworkDHCPRange{Start: "10.75.0.100", End: "10.75.0.200"},
	}

	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", []string{"161.26.0.7", "161.26.0.8"})
	if conf := renderSegmentConf(*seg); !hasLine(conf, "dhcp-option=6,161.26.0.7,161.26.0.8") {
		t.Errorf("expected DHCP option 6 with the VPC resolvers, got:\n%s", conf)
	}
}

// An explicit spec.dhcp.dns.nameservers must win over the operator default.
func TestBuildPod_DHCP_ExplicitNameserversWin(t *testing.T) {
	gw := makeTestVNG("gw-dhcp-dns2", "default")
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{
		Enabled: true,
		DNS:     &v1alpha1.DHCPDNSConfig{Nameservers: []string{"9.9.9.9"}},
	}
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{
		Range: &v1alpha1.NetworkDHCPRange{Start: "10.75.0.100", End: "10.75.0.200"},
	}

	seg := segmentConfigFor(gw, gw.Spec.Networks[0], "net1", []string{"161.26.0.7"})
	conf := renderSegmentConf(*seg)
	if !hasLine(conf, "dhcp-option=6,9.9.9.9") {
		t.Errorf("explicit nameservers must win, got:\n%s", conf)
	}
	if strings.Contains(conf, "161.26.0.7") {
		t.Errorf("operator default must not be appended when the user set nameservers:\n%s", conf)
	}
}

// TestBuildPod_DNAT_MatchesExplicitExternalAddress verifies a DNAT rule that
// names an externalAddress matches on it. Previously the generator emitted
// protocol + dport only, so the address was silently ignored — one rule
// captured that port on every public address bound to the uplink.
//
// This matters now that PAR ingress works (ff48766): a PAR is a /28 or /29, so
// several public addresses share one uplink and must map to different backends.
func TestBuildPod_DNAT_MatchesExplicitExternalAddress(t *testing.T) {
	gw := makeTestVNG("gw-dnat-addr", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		DNAT: []v1alpha1.DNATRule{
			{ExternalAddress: "198.51.100.193", ExternalPort: 443, InternalAddress: "10.99.0.10", InternalPort: 443, Protocol: "tcp"},
			{ExternalAddress: "198.51.100.194", ExternalPort: 443, InternalAddress: "10.99.0.11", InternalPort: 443, Protocol: "tcp"},
		},
	}
	gw.Status.FloatingIP = "203.0.113.118"

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if !strings.Contains(script, "ip daddr '198.51.100.193' 'tcp' dport 443 dnat to '10.99.0.10:443'") {
		t.Errorf("expected first PAR address to map to its own backend, got:\n%s", script)
	}
	if !strings.Contains(script, "ip daddr '198.51.100.194' 'tcp' dport 443 dnat to '10.99.0.11:443'") {
		t.Errorf("expected second PAR address to map to its own backend, got:\n%s", script)
	}
}

// TestBuildPod_DNAT_DefaultsToFloatingIP verifies an empty externalAddress
// matches the gateway's floating IP, as the CRD field documents.
func TestBuildPod_DNAT_DefaultsToFloatingIP(t *testing.T) {
	gw := makeTestVNG("gw-dnat-default", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		DNAT: []v1alpha1.DNATRule{
			{ExternalPort: 2222, InternalAddress: "10.99.0.10", InternalPort: 22, Protocol: "tcp"},
		},
	}
	gw.Status.FloatingIP = "203.0.113.118"

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if !strings.Contains(script, "ip daddr '203.0.113.118' 'tcp' dport 2222") {
		t.Errorf("expected DNAT to default to the floating IP, got:\n%s", script)
	}
}

// TestBuildPod_DNAT_NoPublicAddressOmitsMatch verifies that with no floating IP
// and no PAR there is nothing to match on, so the rule stays port-only rather
// than being emitted with an empty address.
func TestBuildPod_DNAT_NoPublicAddressOmitsMatch(t *testing.T) {
	gw := makeTestVNG("gw-dnat-none", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		DNAT: []v1alpha1.DNATRule{
			{ExternalPort: 443, InternalAddress: "10.99.0.10", InternalPort: 443, Protocol: "tcp"},
		},
	}

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if strings.Contains(script, "ip daddr  ") || strings.Contains(script, "ip daddr ''") || strings.Contains(script, "ip daddr 'tcp'") {
		t.Errorf("expected no empty daddr match, got:\n%s", script)
	}
	if !strings.Contains(script, "'tcp' dport 443 dnat to '10.99.0.10:443'") {
		t.Errorf("expected a port-only DNAT rule, got:\n%s", script)
	}
}

// TestBuildPod_Firewall_IngressOnlyStillAllowsEgress verifies that a rule list
// containing only ingress rules does not silently kill outbound traffic.
//
// The chain is policy drop with `ct state established,related accept`, so
// replies pass but *new* outbound connections from the segments fall through to
// the drop. Measured live 2026-07-27: 29 packets from an L2 VM hit the policy.
// With no egress rule of the user's own, the generator now accepts new
// outbound flows leaving via the uplink.
func TestBuildPod_Firewall_IngressOnlyStillAllowsEgress(t *testing.T) {
	gw := makeTestVNG("gw-fw-egress", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	port := int32(443)
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{
		Enabled: true,
		Rules: []v1alpha1.FirewallRule{
			{Name: "allow-https-in", Action: "allow", Direction: "ingress", Protocol: "tcp", Port: &port},
		},
	}

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if !strings.Contains(script, `oifname "net1" counter accept`) {
		t.Errorf("expected a default egress accept for an ingress-only rule list, got:\n%s", script)
	}
}

// TestBuildPod_Firewall_ExplicitEgressRuleSuppressesDefault verifies the
// default is not added when the user has written egress policy of their own —
// a blanket accept would silently defeat it.
func TestBuildPod_Firewall_ExplicitEgressRuleSuppressesDefault(t *testing.T) {
	gw := makeTestVNG("gw-fw-explicit-egress", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	port := int32(53)
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{
		Enabled: true,
		Rules: []v1alpha1.FirewallRule{
			{Name: "only-dns-out", Action: "allow", Direction: "egress", Protocol: "udp", Port: &port},
		},
	}

	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]

	if strings.Contains(script, `oifname "net1" counter accept`) {
		t.Errorf("must not add a blanket egress accept when the user wrote egress rules, got:\n%s", script)
	}
}

// testRouterImage is the operator-owned image the builders are given in tests.
const testRouterImage = "registry.example/rovs/router@sha256:0123456789abcdef"

// TestBuildPod_UsesOperatorImage verifies the router and exporter run the
// image the operator passes in, not one named by the gateway.
func TestBuildPod_UsesOperatorImage(t *testing.T) {
	gw := makeTestVNG("gw-img", "default")
	gw.Spec.Metrics = &v1alpha1.MetricsSpec{Enabled: true}

	pod := buildPod(gw, testRouterImage, "cluster-abc", "")

	for _, c := range pod.Spec.Containers {
		if c.Image != testRouterImage {
			t.Errorf("container %q: expected image %q, got %q", c.Name, testRouterImage, c.Image)
		}
	}
	if len(pod.Spec.InitContainers) != 1 || pod.Spec.InitContainers[0].Image != testRouterImage {
		t.Errorf("expected the init container to use %q, got %+v", testRouterImage, pod.Spec.InitContainers)
	}
}

// TestBuildPod_InitContainerEnablesForwarding verifies the only privileged
// step is a one-line init container that turns on IP forwarding.
func TestBuildPod_InitContainerEnablesForwarding(t *testing.T) {
	pod := buildPod(makeTestVNG("gw-init", "default"), testRouterImage, "cluster-abc", "")

	if len(pod.Spec.InitContainers) != 1 {
		t.Fatalf("expected 1 init container, got %d", len(pod.Spec.InitContainers))
	}
	init := pod.Spec.InitContainers[0]
	if init.Name != "enable-forwarding" {
		t.Errorf("expected init container name %q, got %q", "enable-forwarding", init.Name)
	}
	want := []string{"/bin/sh", "-c", "echo 1 > /proc/sys/net/ipv4/ip_forward"}
	if strings.Join(init.Command, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("expected command %q, got %q", want, init.Command)
	}
	if init.SecurityContext == nil || init.SecurityContext.Privileged == nil || !*init.SecurityContext.Privileged {
		t.Error("expected the init container to be privileged")
	}
}

// TestBuildPod_RouterContainerIsNotPrivileged verifies the long-running router
// container holds only the capabilities it needs.
func TestBuildPod_RouterContainerIsNotPrivileged(t *testing.T) {
	pod := buildPod(makeTestVNG("gw-sc", "default"), testRouterImage, "cluster-abc", "")

	sc := pod.Spec.Containers[0].SecurityContext
	if sc == nil {
		t.Fatal("expected a security context on the router container")
	}
	if sc.Privileged != nil && *sc.Privileged {
		t.Error("router container must not be privileged")
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Error("expected AllowPrivilegeEscalation=false")
	}
	if sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("expected seccomp RuntimeDefault, got %+v", sc.SeccompProfile)
	}
	if sc.Capabilities == nil {
		t.Fatal("expected capabilities")
	}
	if len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
		t.Errorf("expected drop [ALL], got %v", sc.Capabilities.Drop)
	}
	want := []corev1.Capability{"NET_ADMIN", "NET_RAW", "NET_BIND_SERVICE"}
	if len(sc.Capabilities.Add) != len(want) {
		t.Fatalf("expected add %v, got %v", want, sc.Capabilities.Add)
	}
	for i := range want {
		if sc.Capabilities.Add[i] != want[i] {
			t.Errorf("expected add %v, got %v", want, sc.Capabilities.Add)
			break
		}
	}
}

// TestInitScript_NoPackageInstallOrProcWrite verifies the router script
// installs nothing and does not write /proc (the image and init container own
// those jobs).
func TestInitScript_NoPackageInstallOrProcWrite(t *testing.T) {
	pod := buildPod(makeTestVNG("gw-script", "default"), testRouterImage, "cluster-abc", "")

	script := pod.Spec.Containers[0].Command[2]
	for _, banned := range []string{"dnf", "/proc/sys"} {
		if strings.Contains(script, banned) {
			t.Errorf("script must not contain %q, got:\n%s", banned, script)
		}
	}
}

// outsideSingleQuotes returns the parts of a shell script that a POSIX shell
// would NOT treat as single-quoted data.
func outsideSingleQuotes(script string) string {
	var out strings.Builder
	inQuote := false
	escaped := false
	for _, r := range script {
		switch {
		case escaped:
			escaped = false
		case inQuote:
			if r == '\'' {
				inQuote = false
			}
		case r == '\'':
			inQuote = true
		case r == '\\':
			escaped = true
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// TestBuildPod_ScriptQuotesEverySpecValue puts shell syntax into every value
// that reaches the script (even ones validation would refuse) and verifies none
// of it ends up outside single quotes.
func TestBuildPod_ScriptQuotesEverySpecValue(t *testing.T) {
	const evil = "x' ;INJECT $(INJECT) `INJECT`"
	gw := makeTestVNG("gw-evil", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink"}
	gw.Status.FloatingIP = evil
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{{
		Name: "n", Kind: "ClusterUserDefinedNetwork", Address: evil,
		DHCP: &v1alpha1.NetworkDHCP{
			Range:        &v1alpha1.NetworkDHCPRange{Start: evil, End: evil},
			LeaseTime:    evil,
			Reservations: []v1alpha1.DHCPStaticReservation{{MAC: evil, IP: evil, Hostname: evil}, {MAC: evil, IP: evil}},
			DNS:          &v1alpha1.DHCPDNSConfig{Nameservers: []string{evil}, SearchDomains: []string{evil}, LocalDomain: evil},
			Options:      &v1alpha1.DHCPOptions{Router: evil, NTPServers: []string{evil}, Custom: []string{evil}},
		},
	}}
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		{Name: "r", Action: evil, Direction: "ingress", Protocol: evil, Source: evil, Destination: evil},
	}}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{
		SNAT:  []v1alpha1.SNATRule{{Source: evil, TranslatedAddress: evil}, {Source: evil}},
		DNAT:  []v1alpha1.DNATRule{{ExternalAddress: evil, ExternalPort: 1, InternalAddress: evil, InternalPort: 2, Protocol: evil}, {ExternalPort: 1, InternalAddress: evil, InternalPort: 2, Protocol: evil}},
		NoNAT: []v1alpha1.NoNATRule{{Source: evil, Destination: evil}},
	}
	gw.Spec.DHCP.AutoReservations = true

	pod := buildPod(gw, testRouterImage, "cluster-abc", "10.0.0.0/24")
	script := pod.Spec.Containers[0].Command[2]

	if !strings.Contains(script, "INJECT") {
		t.Fatal("test is not exercising the script: payload missing")
	}
	if outside := outsideSingleQuotes(script); strings.Contains(outside, "INJECT") {
		t.Errorf("spec value reached the shell unquoted; unquoted text:\n%s", outside)
	}
}

func findVolume(pod *corev1.Pod, name string) *corev1.Volume {
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == name {
			return &pod.Spec.Volumes[i]
		}
	}
	return nil
}

func mountPath(c corev1.Container, volume string) string {
	for _, m := range c.VolumeMounts {
		if m.Name == volume {
			return m.MountPath
		}
	}
	return ""
}

// TestBuildPod_DnsmasqStateIsWritable verifies dnsmasq's lease and working
// files live on volumes: with every capability dropped, root cannot write into
// a directory the package left owned by the dnsmasq user.
func TestBuildPod_DnsmasqStateIsWritable(t *testing.T) {
	t.Run("persistence off uses emptyDir", func(t *testing.T) {
		gw := makeTestVNG("gw-dhcp", "default")
		gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
		pod := buildPod(gw, testRouterImage, "cluster-abc", "")

		leases := findVolume(pod, "dhcp-leases")
		if leases == nil || leases.EmptyDir == nil {
			t.Fatalf("expected an emptyDir dhcp-leases volume, got %+v", leases)
		}
		if got := mountPath(pod.Spec.Containers[0], "dhcp-leases"); got != "/var/lib/dnsmasq" {
			t.Errorf("expected lease mount at /var/lib/dnsmasq, got %q", got)
		}
		run := findVolume(pod, "gw-run")
		if run == nil || run.EmptyDir == nil {
			t.Fatalf("expected an emptyDir gw-run volume, got %+v", run)
		}
		if got := mountPath(pod.Spec.Containers[0], "gw-run"); got != "/run/gw" {
			t.Errorf("expected working directory mount at /run/gw, got %q", got)
		}
	})

	t.Run("persistence on uses the PVC at the same path", func(t *testing.T) {
		gw := makeTestVNG("gw-dhcp", "default")
		gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, LeasePersistence: &v1alpha1.DHCPLeasePersistence{Enabled: true}}
		pod := buildPod(gw, testRouterImage, "cluster-abc", "")

		leases := findVolume(pod, "dhcp-leases")
		if leases == nil || leases.PersistentVolumeClaim == nil {
			t.Fatalf("expected a PVC dhcp-leases volume, got %+v", leases)
		}
		if got := mountPath(pod.Spec.Containers[0], "dhcp-leases"); got != "/var/lib/dnsmasq" {
			t.Errorf("expected lease mount at /var/lib/dnsmasq, got %q", got)
		}
		if findVolume(pod, "gw-run") == nil {
			t.Error("expected the working directory volume with persistence on too")
		}
	})

	t.Run("no spec.dhcp block adds no lease volume", func(t *testing.T) {
		pod := buildPod(makeTestVNG("gw-nodhcp", "default"), testRouterImage, "cluster-abc", "")
		if findVolume(pod, "dhcp-leases") != nil {
			t.Errorf("expected no lease volume, got %+v", pod.Spec.Volumes)
		}
	})

	t.Run("a disabled spec.dhcp block keeps the lease volume", func(t *testing.T) {
		gw := makeTestVNG("gw-dhcp-off", "default")
		gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: false}
		if findVolume(buildPod(gw, testRouterImage, "cluster-abc", ""), "dhcp-leases") == nil {
			t.Errorf("switching DHCP off must not change the pod, so the lease volume stays")
		}
	})
}

// Turning spec.dhcp on writes dhcp-leasefile into the ConfigMap. A running pod
// built without the lease volume cannot write there, so it must be replaced.
func TestPodNeedsRecreation_MissingLeaseVolume(t *testing.T) {
	r := &Reconciler{GatewayImage: testRouterImage}
	before := makeTestVNG("gw", "default")
	existing := r.buildDesiredPod(before, "")
	after := makeTestVNG("gw", "default")
	after.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	if !r.podNeedsRecreation(existing, after, "") {
		t.Errorf("a pod without the lease volume DHCP needs must be recreated")
	}
}

func TestPodNeedsRecreation_LeaseVolumeSourceChanged(t *testing.T) {
	r := &Reconciler{GatewayImage: testRouterImage}
	gw := makeTestVNG("gw", "default")
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	existing := r.buildDesiredPod(gw, "")
	gw.Spec.DHCP.LeasePersistence = &v1alpha1.DHCPLeasePersistence{Enabled: true}
	if !r.podNeedsRecreation(existing, gw, "") {
		t.Errorf("switching lease persistence on must move the leases onto the claim")
	}
}

// Only a real difference counts: volumes the API server adds (the service
// account token) and a volume the spec no longer needs do not recreate the pod.
// The second matters: removing spec.dhcp starts a drain that this pod serves.
func TestPodNeedsRecreation_ExtraVolumesDoNotRecreate(t *testing.T) {
	r := &Reconciler{GatewayImage: testRouterImage}
	gw := makeTestVNG("gw", "default")
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	existing := r.buildDesiredPod(gw, "")
	existing.Spec.Volumes = append(existing.Spec.Volumes, corev1.Volume{Name: "kube-api-access-x", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{}}})
	mode := int32(420)
	for i := range existing.Spec.Volumes {
		if cm := existing.Spec.Volumes[i].ConfigMap; cm != nil {
			cm.DefaultMode = &mode // the API server defaults this
		}
	}
	if r.podNeedsRecreation(existing, gw, "") {
		t.Errorf("server-added volumes and defaults must not recreate the pod")
	}
	gw.Spec.DHCP = nil
	if r.podNeedsRecreation(existing, gw, "") {
		t.Errorf("a lease volume the spec no longer needs must not recreate the pod")
	}
}

// betweenGuard returns the part of script inside `if [ "$ROLE" = active ]; then … fi`.
func betweenGuard(t *testing.T, script string) string {
	t.Helper()
	const guard = "if [ \"$ROLE\" = active ]; then\n"
	var out strings.Builder
	rest := script
	for {
		i := strings.Index(rest, guard)
		if i < 0 {
			break
		}
		rest = rest[i+len(guard):]
		j := strings.Index(rest, "\nfi\n")
		if j < 0 {
			t.Fatalf("an active-only block has no closing fi:\n%s", script)
		}
		out.WriteString(rest[:j])
		rest = rest[j:]
	}
	return out.String()
}

func TestInitScript_RoleComesFromTheRunDirThenTheEnvironment(t *testing.T) {
	script := buildVNGInitScript(makeTestVNG("gw", "ns"), "")
	want := `ROLE=$(cat /run/gw/role 2>/dev/null || echo "${GW_ROLE:-active}")`
	if !strings.Contains(script, want) {
		t.Errorf("a container restart must keep a promotion, so the role is read from /run/gw/role first; missing %q in:\n%s", want, script)
	}
}

func TestInitScript_SegmentAddressesAndSupervisorsOnlyWhenActive(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{{Name: "app-net", Kind: "ClusterUserDefinedNetwork", Address: "10.100.0.1/24"}}
	script := buildVNGInitScript(gw, "")
	guarded := betweenGuard(t, script)
	for _, line := range []string{"ip addr replace '10.100.0.1/24' dev net1", "gw-dhcpd net1 &"} {
		if !strings.Contains(guarded, line) {
			t.Errorf("%q must sit inside the active-only block; block was:\n%s", line, guarded)
		}
		if strings.Count(script, line) != 1 {
			t.Errorf("%q must appear once in the script", line)
		}
	}
}

func TestInitScript_StandbyStillGetsRulesAndRoutes(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink", Namespace: "ns"}
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{{Name: "r", Action: "allow", Direction: "ingress", Protocol: "tcp"}}}
	script := buildVNGInitScript(gw, "10.240.64.0/24")
	guarded := betweenGuard(t, script)
	for _, line := range []string{"ip route replace default via", "nft"} {
		if strings.Contains(guarded, line) {
			t.Errorf("%q must run on a standby too, so it must stay outside the active-only block", line)
		}
		if !strings.Contains(script, line) {
			t.Errorf("%q missing from the script", line)
		}
	}
}

func TestInitScript_StartsTheAgentOnThePodIPOnly(t *testing.T) {
	script := buildVNGInitScript(makeTestVNG("gw", "ns"), "")
	want := `ncat -lk "$POD_IP" 9103 --max-conns 4 --sh-exec /usr/local/bin/gw-agent &`
	if !strings.Contains(script, want) {
		t.Errorf("missing %q in:\n%s", want, script)
	}
}

func TestBuildPod_AgentEnvCarriesSegmentAddressesWithPrefixAndTheStartRole(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink", Namespace: "ns"}
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{
		{Name: "a", Kind: "ClusterUserDefinedNetwork", Address: "10.1.0.1/24"},
		{Name: "b", Kind: "ClusterUserDefinedNetwork", Address: "10.2.0.1/24"},
	}
	env := map[string]string{}
	for _, e := range buildPod(gw, testRouterImage, "c", "").Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["GW_SEGMENT_ADDRS"] != "net2=10.1.0.1/24 net3=10.2.0.1/24" {
		t.Errorf("GW_SEGMENT_ADDRS = %q", env["GW_SEGMENT_ADDRS"])
	}
	if env["GW_ROLE"] != "active" {
		t.Errorf("a single pod starts active, got GW_ROLE=%q", env["GW_ROLE"])
	}
}

func TestInitScript_AgentStartsOnlyWhenTheEnvironmentTurnsItOn(t *testing.T) {
	script := buildVNGInitScript(makeTestVNG("gw", "ns"), "")
	guard := `if [ "${GW_AGENT:-}" = on ]; then`
	agent := "gw-agent &"
	gi, ai := strings.Index(script, guard), strings.Index(script, agent)
	if gi < 0 || ai < 0 || gi > ai {
		t.Errorf("the agent line must sit behind %q:\n%s", guard, script)
	}
}

func TestBuildPod_AgentIsOnOnlyForHighAvailabilityGateways(t *testing.T) {
	env := func(gw *v1alpha1.VPCNetworkGateway) string {
		for _, e := range buildPod(gw, testRouterImage, "c", "").Spec.Containers[0].Env {
			if e.Name == "GW_AGENT" {
				return e.Value
			}
		}
		return ""
	}
	single := makeTestVNG("gw", "ns")
	if got := env(single); got != "" {
		t.Errorf("a single-pod gateway must not run the agent, got GW_AGENT=%q", got)
	}
	ha := makeTestVNG("gw", "ns")
	ha.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	if got := env(ha); got != "on" {
		t.Errorf("an HA gateway runs the agent, got GW_AGENT=%q", got)
	}
}

func TestPodNeedsRecreation_WhenTheAgentSwitchFlips(t *testing.T) {
	r := &Reconciler{GatewayImage: testRouterImage, ClusterID: "c"}
	single := makeTestVNG("gw", "ns")
	existing := r.buildDesiredPod(single, "")
	ha := makeTestVNG("gw", "ns")
	ha.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	if !r.podNeedsRecreation(existing, ha, "") {
		t.Error("turning HA on must recreate the pod: the agent starts only when GW_AGENT is on")
	}
	existingHA := r.buildDesiredPod(ha, "")
	if !r.podNeedsRecreation(existingHA, single, "") {
		t.Error("turning HA off must recreate the pod so it stops serving the agent")
	}
	if r.podNeedsRecreation(existing, single, "") {
		t.Error("an unchanged gateway must not be recreated")
	}
}

func TestBuildPod_StateSyncEnvFollowsTheSpec(t *testing.T) {
	val := func(gw *v1alpha1.VPCNetworkGateway) string {
		for _, e := range buildPod(gw, testRouterImage, "c", "").Spec.Containers[0].Env {
			if e.Name == "GW_STATESYNC" {
				return e.Value
			}
		}
		return ""
	}
	single := makeTestVNG("gw", "ns")
	if val(single) != "" {
		t.Error("a single pod runs no state sync")
	}
	ha := makeTestVNG("gw", "ns")
	ha.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	if val(ha) != "on" {
		t.Errorf("state sync is on by default under HA, got %q", val(ha))
	}
	ha.Spec.HighAvailability.StateSync = &v1alpha1.HAStateSync{Enabled: false}
	if val(ha) != "" {
		t.Errorf("state sync off: the variable is absent, got %q", val(ha))
	}
	r := &Reconciler{GatewayImage: testRouterImage, ClusterID: "c"}
	on := makeTestVNG("gw", "ns")
	on.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	existing := r.buildDesiredPod(on, "")
	off := on.DeepCopy()
	off.Spec.HighAvailability.StateSync = &v1alpha1.HAStateSync{Enabled: false}
	if !r.podNeedsRecreation(existing, off, "") {
		t.Error("switching state sync changes what the pod runs, so the pod is recreated")
	}
}

func TestBuildPod_HAGatewayTranslatesOutboundToThePublicAddress(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}}}
	gw.Status.FloatingIP = "203.0.113.118"
	script := buildPod(gw, testRouterImage, "c", "").Spec.Containers[0].Command[2]
	if !strings.Contains(script, "snat to '203.0.113.118'") || strings.Contains(script, "masquerade") {
		t.Errorf("a synced flow survives only if its source is the public address, not a member's own uplink IP:\n%s", script)
	}
	gw.Status.FloatingIP = ""
	script = buildPod(gw, testRouterImage, "c", "").Spec.Containers[0].Command[2]
	if !strings.Contains(script, "masquerade") {
		t.Errorf("with no public address masquerade stays, and its flows reset on failover:\n%s", script)
	}
}

// Linux delivers a packet for the pod address whichever interface it came in on,
// and a NetworkPolicy only filters the primary interface. A guest on a segment
// could otherwise send role orders to the member agent (review of the HA branch).
func TestInitScript_AgentAndSyncPortsAreClosedOnEveryInterfaceButThePodNetwork(t *testing.T) {
	script := buildVNGInitScript(makeTestVNG("gw", "ns"), "")
	for _, want := range []string{
		`nft add chain inet gwagent in '{ type filter hook input priority -5; policy accept; }'`,
		`nft add rule inet gwagent in iif != "eth0" tcp dport 9103 drop`,
		`nft add rule inet gwagent in iif != "eth0" udp dport 3780 drop`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q in:\n%s", want, script)
		}
	}
	// The rules come before the agent starts listening, and only for gateways that run it.
	if strings.Index(script, "tcp dport 9103 drop") > strings.Index(script, "--sh-exec /usr/local/bin/gw-agent") {
		t.Error("the agent port must be closed before the agent starts")
	}
	if !strings.Contains(script, `if [ "${GW_AGENT:-}" = on ]; then`+"\nnft add table inet gwagent") {
		t.Error("the rules belong inside the GW_AGENT=on block")
	}
}

// uplinkTestVNG is a gateway whose uplink owns a private address, a floating
// IP, a public address range and one one-to-one address.
func uplinkTestVNG() *v1alpha1.VPCNetworkGateway {
	gw := makeTestVNG("gw-up", "ns1")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net", Namespace: "infra"}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{OneToOne: []v1alpha1.OneToOneRule{{ExternalAddress: "150.1.1.18", InternalAddress: "10.100.0.10"}}}
	gw.Status.UplinkIP = "10.240.0.4"
	gw.Status.UplinkMAC = "02:00:01:00:00:04"
	gw.Status.FloatingIP = "149.81.1.2"
	gw.Status.PublicAddressRangeCIDR = "150.1.1.16/28"
	return gw
}

// A VPC route sends packets to the uplink whose destination is not one of the
// uplink's own addresses. OVN drops those when the Multus request names IPs, so
// the uplink, like every workload network, carries its MAC and no IP.
func TestBuildVNGMultusAttachments_UplinkCarriesMACOnly(t *testing.T) {
	atts := buildVNGMultusAttachments(uplinkTestVNG(), "10.240.0.0/24")
	if atts[0].Name != "uplink-net" || atts[0].MAC != "02:00:01:00:00:04" {
		t.Fatalf("uplink attachment = %+v, want uplink-net with the VNI MAC", atts[0])
	}
	if len(atts[0].IPs) != 0 {
		t.Errorf("uplink attachment names IPs %v; OVN would drop routed traffic", atts[0].IPs)
	}
}

// The router sets every uplink address itself, before the default route that
// needs the first one.
func TestBuildVNGInitScript_SetsUplinkAddresses(t *testing.T) {
	script := buildVNGInitScript(uplinkTestVNG(), "10.240.0.0/24")
	route := strings.Index(script, "ip route replace default via")
	for _, want := range []string{
		"ip addr replace '10.240.0.4/24' dev net1",
		"ip addr replace '150.1.1.16/28' dev net1",
		"ip addr replace '149.81.1.2/32' dev net1",
		"ip addr replace '150.1.1.18/32' dev net1",
	} {
		i := strings.Index(script, want)
		if i < 0 {
			t.Errorf("script lacks %q", want)
		} else if route >= 0 && i > route {
			t.Errorf("%q comes after the default route", want)
		}
	}
}

// The pod network namespace outlives a container restart, so the start-up
// script runs again over rules it added before. Each table it adds is emptied
// right after it is added, so the rules do not pile up. The table itself and
// its base chains are kept: a deleted table would leave the router forwarding
// with no firewall until the rules are built again.
func TestBuildVNGInitScript_FlushesTablesInPlaceNeverDeletesThem(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{}
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{{Name: "r", Action: "deny", Direction: "ingress", Protocol: "tcp"}}}
	script := buildVNGInitScript(gw, "")

	for _, table := range []string{"ip filter", "ip nat", "inet gwagent"} {
		add := "nft add table " + table + "\n"
		if !strings.Contains(script, add) {
			continue
		}
		if !strings.Contains(script, add+"nft flush table "+table+"\n") {
			t.Errorf("table %q is not flushed right after it is added", table)
		}
		if strings.Contains(script, "nft delete table "+table) {
			t.Errorf("table %q is deleted, which leaves a gap with no firewall", table)
		}
	}
}
