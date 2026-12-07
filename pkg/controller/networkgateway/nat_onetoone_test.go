package networkgateway

import (
	"context"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// o2oGateway is a gateway with a /29 public range and one segment 10.99.0.0/24.
func o2oGateway(rules ...v1alpha1.OneToOneRule) *v1alpha1.VPCNetworkGateway {
	gw := makeTestVNG("gw-o2o", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink-net"}
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{{Name: "l2", Kind: "ClusterUserDefinedNetwork", Address: "10.99.0.1/24"}}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{OneToOne: rules}
	gw.Status.PublicAddressRangeCIDR = "163.1.2.8/29"
	return gw
}

func o2o(ext, in string) v1alpha1.OneToOneRule {
	return v1alpha1.OneToOneRule{ExternalAddress: ext, InternalAddress: in}
}

func initScript(gw *v1alpha1.VPCNetworkGateway) string {
	return buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]
}

func TestOneToOne_BothDirectionsAllPorts(t *testing.T) {
	script := initScript(o2oGateway(o2o("163.1.2.10", "10.99.0.20")))
	for _, want := range []string{
		"nft add rule ip nat prerouting ip daddr '163.1.2.10' dnat to '10.99.0.20'",
		`nft add rule ip nat postrouting ip saddr '10.99.0.20' oifname "net1" snat to '163.1.2.10'`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q in:\n%s", want, script)
		}
	}
	if strings.Contains(script, "dport") && strings.Contains(script, "ip daddr '163.1.2.10' 'tcp'") {
		t.Error("a 1:1 mapping must not be limited to a protocol or port")
	}
}

func TestOneToOne_TwoEntriesGetTheirOwnRules(t *testing.T) {
	script := initScript(o2oGateway(o2o("163.1.2.10", "10.99.0.20"), o2o("163.1.2.11", "10.99.0.21")))
	for _, want := range []string{"ip daddr '163.1.2.11' dnat to '10.99.0.21'", `ip saddr '10.99.0.21' oifname "net1" snat to '163.1.2.11'`} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// The outbound rule must come before the general SNAT rules and after noNAT; the
// inbound rule before the port-forward rules. nft takes the first rule that matches.
func TestOneToOne_RulesComeBeforeTheSharedAddressRules(t *testing.T) {
	gw := o2oGateway(o2o("163.1.2.10", "10.99.0.20"))
	gw.Spec.NAT.SNAT = []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}}
	gw.Spec.NAT.DNAT = []v1alpha1.DNATRule{{ExternalAddress: "163.1.2.10", ExternalPort: 443, InternalAddress: "10.99.0.30", InternalPort: 443, Protocol: "tcp"}}
	gw.Spec.NAT.NoNAT = []v1alpha1.NoNATRule{{Source: "10.99.0.0/24", Destination: "10.0.0.0/8"}}
	script := initScript(gw)
	at := func(s string) int { return strings.Index(script, s) }
	noNAT, oneOut, shared := at("ip daddr '10.0.0.0/8' accept"), at("ip saddr '10.99.0.20' oifname \"net1\" snat to"), at("ip saddr '10.99.0.0/24' oifname \"net1\" snat to")
	if noNAT < 0 || oneOut < 0 || shared < 0 {
		t.Fatalf("rules missing (noNAT %d, 1:1 %d, shared %d):\n%s", noNAT, oneOut, shared, script)
	}
	if noNAT >= oneOut || oneOut >= shared {
		t.Errorf("order must be noNAT, 1:1 outbound, shared SNAT; got %d, %d, %d", noNAT, oneOut, shared)
	}
	if at("ip daddr '163.1.2.10' dnat to '10.99.0.20'") >= at("dport 443 dnat") {
		t.Error("the 1:1 inbound rule must come before the port-forward rules")
	}
}

func TestOneToOne_EmptyListChangesNothing(t *testing.T) {
	with := o2oGateway()
	with.Spec.NAT.SNAT = []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}}
	without := o2oGateway()
	without.Spec.NAT = &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.99.0.0/24"}}}
	if initScript(with) != initScript(without) {
		t.Error("an empty oneToOne list must leave the script as it was")
	}
}

func TestValidateOneToOne(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*v1alpha1.VPCNetworkGateway)
		rules   []v1alpha1.OneToOneRule
		wantErr string // "" = valid
	}{
		{"valid", nil, []v1alpha1.OneToOneRule{o2o("163.1.2.10", "10.99.0.20")}, ""},
		{"no rules", nil, nil, ""},
		{"no public range at all", func(g *v1alpha1.VPCNetworkGateway) { g.Status.PublicAddressRangeCIDR = "" },
			[]v1alpha1.OneToOneRule{o2o("163.1.2.10", "10.99.0.20")}, "public address range"},
		{"external outside the range", nil, []v1alpha1.OneToOneRule{o2o("163.1.9.10", "10.99.0.20")}, "inside the public address range"},
		{"external is the base address", nil, []v1alpha1.OneToOneRule{o2o("163.1.2.8", "10.99.0.20")}, "base address"},
		{"internal outside every segment", nil, []v1alpha1.OneToOneRule{o2o("163.1.2.10", "10.50.0.20")}, "gateway's networks"},
		{"internal is the gateway's own address", nil, []v1alpha1.OneToOneRule{o2o("163.1.2.10", "10.99.0.1")}, "gateway's own"},
		{"external twice", nil, []v1alpha1.OneToOneRule{o2o("163.1.2.10", "10.99.0.20"), o2o("163.1.2.10", "10.99.0.21")}, "more than once"},
		{"internal twice", nil, []v1alpha1.OneToOneRule{o2o("163.1.2.10", "10.99.0.20"), o2o("163.1.2.11", "10.99.0.20")}, "more than once"},
		{"not an address", nil, []v1alpha1.OneToOneRule{o2o("163.1.2", "10.99.0.20")}, "not an IPv4 address"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gw := o2oGateway(c.rules...)
			if c.mutate != nil {
				c.mutate(gw)
			}
			err := validateOneToOne(gw)
			switch {
			case c.wantErr == "" && err != nil:
				t.Errorf("want valid, got %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Errorf("want an error with %q, got %v", c.wantErr, err)
			}
		})
	}
}

// A mapping is checked before any pod is made or kept: a bad entry stops the change.
func TestOneToOne_ABadEntryStopsTheGatewayWithAMessage(t *testing.T) {
	gw := o2oGateway(o2o("163.1.9.10", "10.99.0.20"))
	r := &Reconciler{GatewayImage: testRouterImage}
	if _, err := r.ensurePod(t.Context(), gw); err == nil || !strings.Contains(err.Error(), "oneToOne") {
		t.Errorf("ensurePod must refuse a bad oneToOne entry, got %v", err)
	}
}

// Without firewall rules the gateway forwards everything, so a 1:1 mapping puts
// every port of the VM on the internet (limited only by the uplink security group).
// The operator says so in an event; it does not block, and adds no rules of its own.
func TestOneToOne_WithoutAFirewallTheGatewayWarns(t *testing.T) {
	rec := record.NewFakeRecorder(10)
	r := &Reconciler{Recorder: rec}
	gw := o2oGateway(o2o("163.1.2.10", "10.99.0.20"))
	r.warnOneToOneOpen(gw)
	select {
	case ev := <-rec.Events:
		if !strings.Contains(ev, "Warning") || !strings.Contains(ev, "OneToOneOpen") {
			t.Errorf("want a Warning OneToOneOpen event, got %q", ev)
		}
	default:
		t.Error("no event without a firewall")
	}
}

func TestOneToOne_WithAFirewallTheGatewayStaysQuiet(t *testing.T) {
	rec := record.NewFakeRecorder(10)
	r := &Reconciler{Recorder: rec}
	gw := o2oGateway(o2o("163.1.2.10", "10.99.0.20"))
	port := int32(443)
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{{Name: "https", Direction: "ingress", Action: "allow", Protocol: "tcp", Port: &port}}}
	r.warnOneToOneOpen(gw)
	if len(rec.Events) != 0 {
		t.Errorf("a firewall with rules means no warning, got %q", <-rec.Events)
	}
	r.warnOneToOneOpen(o2oGateway()) // no mappings
	if len(rec.Events) != 0 {
		t.Error("no mappings, no warning")
	}
}

func TestOneToOne_EnsurePodRaisesTheWarning(t *testing.T) {
	rec := record.NewFakeRecorder(10)
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(rovsTestScheme()).Build(), Recorder: rec, GatewayImage: testRouterImage}
	_, _ = r.ensurePod(t.Context(), o2oGateway(o2o("163.1.2.10", "10.99.0.20"))) // fails later for want of a network resolver; the event comes first
	if len(rec.Events) == 0 {
		t.Error("ensurePod must raise the OneToOneOpen warning")
	}
}

// A CIDR such as the PAR's gives the pod its first address alone. Live (2026-10-21):
// packets for the base address arrived and packets for the other addresses never
// reached the pod. So each mapped public address is set on the uplink as its own /32.
func TestOneToOne_EachPublicAddressIsBoundToTheUplink(t *testing.T) {
	gw := o2oGateway(o2o("163.1.2.10", "10.99.0.20"), o2o("163.1.2.11", "10.99.0.21"))
	gw.Status.UplinkIP = "10.51.51.5"
	gw.Status.UplinkMAC = "02:00:02:cc:12:ea"
	if got := uplinkAddresses(gw, "10.51.51.0/24"); strings.Join(got, ",") != "10.51.51.5/24,163.1.2.8/29,163.1.2.10/32,163.1.2.11/32" {
		t.Errorf("the uplink must get each mapped public address as a /32, got %v", got)
	}
}

func TestOneToOne_NoMappingLeavesTheUplinkAddressesAlone(t *testing.T) {
	gw := o2oGateway()
	gw.Status.UplinkIP = "10.51.51.5"
	gw.Status.UplinkMAC = "02:00:02:cc:12:ea"
	if got := uplinkAddresses(gw, "10.51.51.0/24"); strings.Join(got, ",") != "10.51.51.5/24,163.1.2.8/29" {
		t.Errorf("without mappings the uplink addresses stay as before, got %v", got)
	}
}

// A failure writes Ready=False with its message, and nothing ever wrote it back:
// a gateway that had recovered went on showing the old error (seen live when a bad
// oneToOne entry was corrected). A ready gateway says Ready=True.
func TestReady_AGatewayThatRecoveredSaysReadyTrue(t *testing.T) {
	rig := newHARig(t, uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.schedule(t, "ns", map[string]string{"vng-gw": "node-a", "vngb-gw": "node-b"})
	rig.readyPods(t, "ns")
	gw := rig.gateway(t, "gw", "ns")
	meta.SetStatusCondition(&gw.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: "PodFailed", Message: "an old error"})
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	got := rig.gateway(t, "gw", "ns")
	c := meta.FindStatusCondition(got.Status.Conditions, "Ready")
	if got.Status.Phase != "Ready" || c == nil || c.Status != metav1.ConditionTrue || c.Message != "" {
		t.Errorf("phase %q, Ready condition %+v: want Ready=True with no old message", got.Status.Phase, c)
	}
}
