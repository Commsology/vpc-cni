package networkgateway

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// snatGateway has an uplink, no route VNI and one SNAT rule for its segment.
func snatGateway() *v1alpha1.VPCNetworkGateway {
	gw := makeTestVNG("gw-snat", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{
		{Name: "l2a", Kind: "ClusterUserDefinedNetwork", Address: "10.99.0.1/24"},
		{Name: "l2b", Kind: "ClusterUserDefinedNetwork", Address: "10.98.0.1/24"},
	}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.99.0.0/24", TranslatedAddress: "163.1.2.10"}}}
	return gw
}

// Source NAT must apply only to traffic that leaves by the uplink. Without the
// interface match, traffic from one segment to another through the gateway has
// its source address rewritten to the public address.
func TestSNAT_AppliesOnlyToTheUplink(t *testing.T) {
	script := buildPod(snatGateway(), testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]
	want := `nft add rule ip nat postrouting ip saddr '10.99.0.0/24' oifname "net1" snat to '163.1.2.10'`
	if !strings.Contains(script, want) {
		t.Errorf("missing %q in:\n%s", want, script)
	}
}

func TestSNAT_OneToOneOutboundAppliesOnlyToTheUplink(t *testing.T) {
	gw := snatGateway()
	gw.Spec.NAT = &v1alpha1.GatewayNAT{OneToOne: []v1alpha1.OneToOneRule{{ExternalAddress: "163.1.2.10", InternalAddress: "10.99.0.20"}}}
	gw.Status.PublicAddressRangeCIDR = "163.1.2.8/29"
	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]
	want := `nft add rule ip nat postrouting ip saddr '10.99.0.20' oifname "net1" snat to '163.1.2.10'`
	if !strings.Contains(script, want) {
		t.Errorf("missing %q in:\n%s", want, script)
	}
}

// An internal router has no uplink: no interface to match on.
func TestSNAT_WithoutUplinkHasNoInterfaceMatch(t *testing.T) {
	gw := snatGateway()
	gw.Spec.Uplink = nil
	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]
	if i := strings.Index(script, "ip nat postrouting ip saddr '10.99.0.0/24'"); i >= 0 && strings.Contains(script[i:i+120], "oifname") {
		t.Errorf("no uplink, so no interface match expected:\n%s", script)
	}
}
