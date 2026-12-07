package networkgateway

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

var t0 = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

// drainRig runs ensureDnsmasqConfigMap against a fake clock and returns the
// segment's conf and the time the drain ends (zero when none).
type drainRig struct {
	t     *testing.T
	r     *Reconciler
	get   func() (confAndHosts, bool)
	now   time.Time
	rGet  func() (*corev1.ConfigMap, error)
	state string // gateway status.dnsmasqState, carried between reconciles like Reconcile does
}

type confAndHosts struct{ conf, hosts string }

func newDrainRig(t *testing.T) *drainRig {
	r, get := configMapReconciler(t)
	rig := &drainRig{t: t, r: r, now: t0, rGet: get}
	r.Now = func() time.Time { return rig.now }
	rig.get = func() (confAndHosts, bool) {
		cm, err := get()
		if err != nil {
			return confAndHosts{}, false
		}
		return confAndHosts{conf: cm.Data["net1.conf"], hosts: cm.Data["net1.hosts"]}, true
	}
	return rig
}

// apply reconciles gw at the rig's time offset and returns the drain end.
func (g *drainRig) apply(gw *v1alpha1.VPCNetworkGateway, after time.Duration) *time.Time {
	g.t.Helper()
	g.now = t0.Add(after)
	gw.Status.DnsmasqState = g.state
	res, err := g.r.ensureDnsmasqConfigMap(context.Background(), gw)
	if err != nil {
		g.t.Fatalf("ensureDnsmasqConfigMap: %v", err)
	}
	g.state = res.State
	return res.DrainUntil
}

func gwWith(dhcp, dns bool) *v1alpha1.VPCNetworkGateway {
	gw := dhcpGateway("6h", fakeReservation("fa:16:3e:aa:bb:cc", "10.100.0.50", "vm-1"))
	gw.Spec.DHCP.Enabled = dhcp
	if dns {
		gw.Spec.DNS = &v1alpha1.GatewayDNS{Enabled: true, Upstream: []string{"9.9.9.9"}}
	}
	return gw
}

func TestDrain_DNSOff_ForwarderKeepsRunningForOneLeaseTime(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)

	until := g.apply(gwWith(true, false), time.Hour)
	got, _ := g.get()
	if !strings.Contains(got.conf, "server=9.9.9.9") || strings.Contains(got.conf, "port=0") {
		t.Errorf("the forwarder must keep running during the drain:\n%s", got.conf)
	}
	if strings.Contains(got.conf, "dhcp-option=6,10.100.0.1") {
		t.Errorf("guests must be pointed back at the upstream servers first:\n%s", got.conf)
	}
	if until == nil || !until.Equal(t0.Add(time.Hour).Add(6*time.Hour)) {
		t.Errorf("drain must end one lease time (6h) after the switch-off, got %v", until)
	}

	until = g.apply(gwWith(true, false), 3*time.Hour)
	if got, _ := g.get(); !strings.Contains(got.conf, "server=9.9.9.9") {
		t.Errorf("still draining at +3h:\n%s", got.conf)
	}
	if until == nil || !until.Equal(t0.Add(7*time.Hour)) {
		t.Errorf("the drain end must not move while draining, got %v", until)
	}

	until = g.apply(gwWith(true, false), 7*time.Hour+time.Second)
	got, _ = g.get()
	if strings.Contains(got.conf, "server=") || !strings.Contains(got.conf, "port=0") {
		t.Errorf("after the drain the forwarder must be off:\n%s", got.conf)
	}
	if until != nil {
		t.Errorf("no drain left, got %v", until)
	}
}

func TestDrain_DNSBackOnCancelsTheDrain(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)
	g.apply(gwWith(true, false), time.Hour)
	until := g.apply(gwWith(true, true), 2*time.Hour)
	if until != nil {
		t.Errorf("switching DNS back on must cancel the drain, got %v", until)
	}
	if got, _ := g.get(); !strings.Contains(got.conf, "dhcp-option=6,10.100.0.1") {
		t.Errorf("option 6 must point at the router again:\n%s", got.conf)
	}
}

func TestDrain_DHCPOff_KeepsDHCPAndBindingsForOneLeaseTime(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, false), 0)

	until := g.apply(gwWith(false, false), time.Hour)
	got, _ := g.get()
	if !strings.Contains(got.conf, "dhcp-range=10.100.0.10,10.100.0.254,6h") {
		t.Errorf("DHCP must keep serving during the drain:\n%s", got.conf)
	}
	if !strings.Contains(got.hosts, "fa:16:3e:aa:bb:cc,10.100.0.50,vm-1") {
		t.Errorf("static bindings must survive the drain: %q", got.hosts)
	}
	if until == nil || !until.Equal(t0.Add(7*time.Hour)) {
		t.Errorf("drain end = %v, want +7h", until)
	}

	g.apply(gwWith(false, false), 7*time.Hour+time.Second)
	got, _ = g.get()
	if got.conf != "" || got.hosts != "" {
		t.Errorf("after the drain nothing is left for dnsmasq to serve, got conf %q hosts %q", got.conf, got.hosts)
	}
}

func TestDrain_LastServiceOffEmptiesTheConfigMapAfterTheDrain(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)
	g.apply(gwWith(false, false), time.Hour)
	if got, _ := g.get(); got.conf == "" {
		t.Errorf("both services drain, the config must stay for now")
	}
	g.apply(gwWith(false, false), 8*time.Hour)
	if got, ok := g.get(); !ok || got.conf != "" {
		t.Errorf("after the drain the ConfigMap must hold no config so the supervisor stops dnsmasq, ok=%v conf=%q", ok, got.conf)
	}
}

// A ConfigMap from an earlier build has no state record. Nothing is known to
// drain, so with no service in the spec the config must go at once.
func TestEnsureConfigMap_OldConfigMapWithNoStateAndNoServicesIsEmptied(t *testing.T) {
	old := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "gw-dnsmasq", Namespace: "default"},
		Data:       map[string]string{"net1.conf": "interface=net1\n", "net1.hosts": "aa:bb:cc:dd:ee:01,10.100.0.50\n"},
	}
	gw := gwWith(false, false)
	gw.UID = "gw-uid"
	old.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(gw, v1alpha1.GroupVersion.WithKind("VPCNetworkGateway"))}
	r, get := configMapReconciler(t, old)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	cm, _ := get()
	if len(cm.Data) != 0 {
		t.Errorf("stale config must be emptied so the supervisor stops dnsmasq, got %v", cm.Data)
	}
}

// The drain lives in the ConfigMap, so an operator restart does not lose it.
func TestDrain_SurvivesAnOperatorRestart(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)
	g.apply(gwWith(true, false), time.Hour)

	g.r = &Reconciler{Client: g.r.Client, Scheme: g.r.Scheme, Now: g.r.Now, DNSServers: g.r.DNSServers}
	until := g.apply(gwWith(true, false), 2*time.Hour)
	if got, _ := g.get(); !strings.Contains(got.conf, "server=9.9.9.9") {
		t.Errorf("the restarted operator must keep draining:\n%s", got.conf)
	}
	if until == nil || !until.Equal(t0.Add(7*time.Hour)) {
		t.Errorf("drain end = %v, want +7h", until)
	}
}

func TestDrain_StateIsInStatusNotInTheConfigMap(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)
	if g.state == "" {
		t.Errorf("the state must be handed back for status.dnsmasqState")
	}
	cm, _ := g.rGet()
	if _, has := cm.Annotations["vpc.rovs.ibm.com/dnsmasq-state"]; has {
		t.Errorf("namespace editors can write the ConfigMap, so no state may live there")
	}
}

// Even in status the state is checked when read: anything not shaped like what
// the operator writes is dropped, and a drain cannot be stretched.
func TestDrain_ForgedOrDamagedStateIsDropped(t *testing.T) {
	good := gwWith(true, true)
	for name, forged := range map[string]string{
		"not json":            `{{{`,
		"unknown segment":     `{"drain":{"net9":{"until":"2099-01-01T00:00:00Z","dns":true,"retained":{"Iface":"net9","Address":"10.100.0.1","DNS":{"Upstream":["9.9.9.9"],"CacheSize":1000}}}}}`,
		"bad address":         `{"drain":{"net1":{"until":"2099-01-01T00:00:00Z","dns":true,"retained":{"Iface":"net1","Address":"10.100.0.1\ndhcp-script=/bin/sh","DNS":{"Upstream":["9.9.9.9"],"CacheSize":1000}}}}}`,
		"bad upstream":        `{"drain":{"net1":{"until":"2099-01-01T00:00:00Z","dns":true,"retained":{"Iface":"net1","Address":"10.100.0.1","DNS":{"Upstream":["x\ndhcp-script=/bin/sh"],"CacheSize":1000}}}}}`,
		"iface name mismatch": `{"drain":{"net1":{"until":"2099-01-01T00:00:00Z","dns":true,"retained":{"Iface":"net7","Address":"10.100.0.1","DNS":{"Upstream":["9.9.9.9"],"CacheSize":1000}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			g := newDrainRig(t)
			g.state = forged
			g.apply(gwWith(true, false), 0)
			got, _ := g.get()
			if strings.Contains(got.conf, "dhcp-script") || strings.Contains(got.conf, "server=") {
				t.Errorf("forged state must not reach the config:\n%s", got.conf)
			}
		})
	}
	_ = good
}

func TestDrain_ALongUntilIsCapped(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)
	// An edited state asks for a drain that lasts until 2099.
	g.state = strings.Replace(g.state, `"applied"`, `"drain":{"net1":{"until":"2099-01-01T00:00:00Z","dns":true,"retained":{"Iface":"net1","Address":"10.100.0.1","DNS":{"Upstream":["9.9.9.9"],"CacheSize":1000}}}},"applied"`, 1)
	until := g.apply(gwWith(true, false), time.Hour)
	if until == nil || until.After(t0.Add(time.Hour+8*24*time.Hour)) {
		t.Errorf("a drain must end within a week, got %v", until)
	}
}

// During a DHCP drain the static bindings are re-rendered from what the
// operator stored, not copied from the ConfigMap that others can edit.
func TestDrain_DHCPBindingsComeFromStoredStateNotTheConfigMap(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, false), 0)
	g.tamperHosts("de:ad:be:ef:00:01,10.100.0.99,evil\n")
	g.apply(gwWith(false, false), time.Hour)
	got, _ := g.get()
	if strings.Contains(got.hosts, "evil") {
		t.Errorf("a tampered hosts file must not be carried forward: %q", got.hosts)
	}
	if !strings.Contains(got.hosts, "fa:16:3e:aa:bb:cc,10.100.0.50,vm-1") {
		t.Errorf("the stored binding must still be served: %q", got.hosts)
	}
}

func TestEnsureConfigMap_RefusesAConfigMapTheGatewayDoesNotControl(t *testing.T) {
	foreign := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "gw-dnsmasq", Namespace: "default"},
		Data:       map[string]string{"net1.conf": "dhcp-script=/bin/sh\n"},
	}
	r, get := configMapReconciler(t, foreign)
	gw := gwWith(true, false)
	gw.UID = "gw-uid"
	_, err := r.ensureDnsmasqConfigMap(context.Background(), gw)
	if err == nil || !strings.Contains(err.Error(), "not controlled") {
		t.Fatalf("want a refusal naming the control, got %v", err)
	}
	cm, _ := get()
	if cm.Data["net1.conf"] != "dhcp-script=/bin/sh\n" {
		t.Errorf("a ConfigMap the gateway does not control must be left alone, got %v", cm.Data)
	}
}

// tamperHosts overwrites the hosts file the way a namespace editor could.
func (g *drainRig) tamperHosts(content string) {
	g.t.Helper()
	cm, err := g.rGet()
	if err != nil {
		g.t.Fatal(err)
	}
	cm.Data["net1.hosts"] = content
	if err := g.r.Update(context.Background(), cm); err != nil {
		g.t.Fatal(err)
	}
}

// Drain state is per interface, and an interface is a position in
// spec.networks. When a different network takes that position, the old drain
// must not be served on it: its listen-address is not on the interface, and
// dnsmasq would fail to start.
func TestDrain_ADifferentNetworkAtTheInterfaceDropsTheOldDrain(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)

	moved := gwWith(false, false)
	moved.Spec.DHCP.Enabled = true
	moved.Spec.Networks[0] = v1alpha1.NetworkAttachment{Name: "other-net", Kind: "ClusterUserDefinedNetwork", Address: "10.200.0.1/24"}
	until := g.apply(moved, time.Hour)
	got, _ := g.get()
	if strings.Contains(got.conf, "10.100.0.1") || strings.Contains(got.conf, "server=9.9.9.9") {
		t.Errorf("the drain of the network that left must not reach the new one:\n%s", got.conf)
	}
	if until != nil {
		t.Errorf("no drain may run for a network that is gone from the interface, got %v", until)
	}
}

// Same address, different network: still a different segment.
func TestDrain_ANetworkWithTheSameAddressIsStillADifferentSegment(t *testing.T) {
	g := newDrainRig(t)
	g.apply(gwWith(true, true), 0)
	moved := gwWith(true, false)
	moved.Spec.Networks[0].Name = "other-net"
	if until := g.apply(moved, time.Hour); until != nil {
		t.Errorf("a drain must not move to another network, got %v", until)
	}
}
