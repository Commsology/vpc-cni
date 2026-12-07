package networkgateway

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func envValue(c corev1.Container, name string) (string, bool) {
	for _, e := range c.Env {
		if e.Name == name {
			return e.Value, true
		}
	}
	return "", false
}

func TestBuildPod_HasHealthProbes(t *testing.T) {
	pod := buildPod(makeTestVNG("gw", "default"), testRouterImage, "cluster-abc", "")
	c := pod.Spec.Containers[0]
	if c.ReadinessProbe == nil || c.ReadinessProbe.Exec == nil {
		t.Fatalf("gateway container needs an exec readiness probe, got %+v", c.ReadinessProbe)
	}
	if got := strings.Join(c.ReadinessProbe.Exec.Command, " "); got != "/usr/local/bin/gw-health --ready" {
		t.Errorf("readiness command = %q", got)
	}
	if c.LivenessProbe == nil || c.LivenessProbe.Exec == nil {
		t.Fatalf("gateway container needs an exec liveness probe, got %+v", c.LivenessProbe)
	}
	if got := strings.Join(c.LivenessProbe.Exec.Command, " "); got != "/usr/local/bin/gw-health --live" {
		t.Errorf("liveness command = %q", got)
	}
	if c.ReadinessProbe.PeriodSeconds != 5 {
		t.Errorf("readiness period = %d, want 5", c.ReadinessProbe.PeriodSeconds)
	}
}

func TestBuildPod_HealthEnvListsSegments(t *testing.T) {
	gw := makeTestVNG("gw", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink"}
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	pod := buildPod(gw, testRouterImage, "cluster-abc", "10.0.0.0/24")
	got, ok := envValue(pod.Spec.Containers[0], "GW_IFACES")
	if !ok || got != "net2=10.100.0.1" {
		t.Errorf("GW_IFACES = %q (set=%v), want net2=10.100.0.1", got, ok)
	}
}

func TestBuildPod_HealthEnvHasNoServiceFlags(t *testing.T) {
	gw := makeTestVNG("gw", "default")
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	gw.Spec.DNS = &v1alpha1.GatewayDNS{Enabled: true}
	pod := buildPod(gw, testRouterImage, "cluster-abc", "")
	got, _ := envValue(pod.Spec.Containers[0], "GW_IFACES")
	if got != "net1=10.100.0.1" {
		t.Errorf("GW_IFACES = %q: whether DHCP or DNS runs belongs in the ConfigMap, not the pod spec", got)
	}
}

func TestBuildPod_HealthEnvListsNftTables(t *testing.T) {
	gw := makeTestVNG("gw", "default")
	gw.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "uplink"}
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		{Name: "r", Action: "allow", Direction: "ingress", Protocol: "tcp"}}}
	gw.Spec.NAT = &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.100.0.0/24", TranslatedAddress: "52.116.1.1"}}}
	pod := buildPod(gw, testRouterImage, "cluster-abc", "10.0.0.0/24")
	got, _ := envValue(pod.Spec.Containers[0], "GW_NFT_TABLES")
	if got != "filter nat" {
		t.Errorf("GW_NFT_TABLES = %q, want \"filter nat\"", got)
	}
}

func TestBuildPod_SupervisorStartedPerSegment(t *testing.T) {
	gw := makeTestVNG("gw", "default")
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{
		Reservations: []v1alpha1.DHCPStaticReservation{{MAC: "fa:16:3e:aa:bb:cc", IP: "10.100.0.50", Hostname: "vm-1"}},
	}
	script := buildPod(gw, testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]
	if !strings.Contains(script, "gw-dhcpd net1 &") {
		t.Errorf("expected the supervisor to start for net1, got:\n%s", script)
	}
	for _, banned := range []string{"--dhcp-host", "--dhcp-range", "fa:16:3e:aa:bb:cc", "dnsmasq --"} {
		if strings.Contains(script, banned) {
			t.Errorf("settings and bindings belong in the ConfigMap, not the script; found %q in:\n%s", banned, script)
		}
	}
}

func TestBuildPod_ConfigMapAndRunVolumes(t *testing.T) {
	gw := makeTestVNG("gw", "default")
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	pod := buildPod(gw, testRouterImage, "cluster-abc", "")
	cm := findVolume(pod, "gw-config")
	if cm == nil || cm.ConfigMap == nil || cm.ConfigMap.Name != "gw-dnsmasq" {
		t.Fatalf("expected a ConfigMap volume gw-config naming gw-dnsmasq, got %+v", cm)
	}
	if cm.ConfigMap.Optional == nil || !*cm.ConfigMap.Optional {
		t.Errorf("the ConfigMap volume must be optional: a gateway with no DHCP or DNS has none")
	}
	c := pod.Spec.Containers[0]
	if got := mountPath(c, "gw-config"); got != "/etc/gw" {
		t.Errorf("gw-config mount = %q, want /etc/gw", got)
	}
	run := findVolume(pod, "gw-run")
	if run == nil || run.EmptyDir == nil {
		t.Fatalf("expected an emptyDir gw-run volume, got %+v", run)
	}
	if got := mountPath(c, "gw-run"); got != "/run/gw" {
		t.Errorf("gw-run mount = %q, want /run/gw", got)
	}
}

func TestGatewayReady_FollowsContainerNotPhase(t *testing.T) {
	pod := &corev1.Pod{Status: corev1.PodStatus{
		Phase:             corev1.PodRunning,
		ContainerStatuses: []corev1.ContainerStatus{{Name: "gateway", Ready: false}},
	}}
	if gatewayReady(pod) {
		t.Errorf("a Running pod whose gateway container is not Ready must not be Ready")
	}
	pod.Status.ContainerStatuses[0].Ready = true
	if !gatewayReady(pod) {
		t.Errorf("a Running pod whose gateway container is Ready must be Ready")
	}
	pod.Status.Phase = corev1.PodPending
	if gatewayReady(pod) {
		t.Errorf("a Pending pod must not be Ready")
	}
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses = nil
	if gatewayReady(pod) {
		t.Errorf("no container status yet must not be Ready")
	}
}

func TestBuildPod_SupervisorForEverySegmentEvenWithoutServices(t *testing.T) {
	script := buildPod(makeTestVNG("gw", "default"), testRouterImage, "cluster-abc", "").Spec.Containers[0].Command[2]
	if !strings.Contains(script, "gw-dhcpd net1 &") {
		t.Errorf("every segment needs a supervisor so DHCP or DNS can start without recreating the pod, got:\n%s", script)
	}
}

// Switching DHCP or DNS on or off must not change the pod spec. If it did, the
// operator would recreate the pod and the drain (keep serving for one lease
// time after the switch-off) could not happen.
func TestBuildPod_TogglingDHCPOrDNSDoesNotChangeThePod(t *testing.T) {
	base := func() *v1alpha1.VPCNetworkGateway { return makeTestVNG("gw", "default") }
	off := base()
	off.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: false}
	dhcpOn := base()
	dhcpOn.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	dnsOn := base()
	dnsOn.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: false}
	dnsOn.Spec.DNS = &v1alpha1.GatewayDNS{Enabled: true}
	both := base()
	both.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	both.Spec.DNS = &v1alpha1.GatewayDNS{Enabled: true}

	r := &Reconciler{GatewayImage: testRouterImage, ClusterID: "cluster-abc"}
	existing := r.buildDesiredPod(off, "")
	for name, gw := range map[string]*v1alpha1.VPCNetworkGateway{"dhcp on": dhcpOn, "dns on": dnsOn, "both on": both} {
		if r.podNeedsRecreation(existing, gw, "") {
			t.Errorf("%s: switching a service must not recreate the pod", name)
		}
	}
}
