package networkgateway

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwlb"
)

func volume(pod *corev1.Pod, name string) *corev1.Volume {
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == name {
			return &pod.Spec.Volumes[i]
		}
	}
	return nil
}

func mount(pod *corev1.Pod, name string) *corev1.VolumeMount {
	for i := range pod.Spec.Containers[0].VolumeMounts {
		if pod.Spec.Containers[0].VolumeMounts[i].Name == name {
			return &pod.Spec.Containers[0].VolumeMounts[i]
		}
	}
	return nil
}

func TestBuildPod_LBConfigVolume(t *testing.T) {
	pod := buildPod(makeTestVNG("gw", "default"), testRouterImage, "c", "")
	v := volume(pod, "gw-lb")
	if v == nil || v.ConfigMap == nil || v.ConfigMap.Name != "gw-lb" || v.ConfigMap.Optional == nil || !*v.ConfigMap.Optional {
		t.Fatalf("want an optional ConfigMap volume gw-lb, got %+v", v)
	}
	if m := mount(pod, "gw-lb"); m == nil || m.MountPath != "/etc/gw-lb" || !m.ReadOnly {
		t.Fatalf("want gw-lb mounted read-only at /etc/gw-lb, got %+v", m)
	}
	if volume(pod, "gw-lb-tls") != nil {
		t.Fatal("no certificate, no gw-lb-tls volume")
	}
}

func TestAddLBCerts(t *testing.T) {
	pod := buildPod(makeTestVNG("gw", "default"), testRouterImage, "c", "")
	addLBCerts(pod, []gwlb.Cert{{Secret: "web-tls", File: "web_https.pem"}})
	v := volume(pod, "gw-lb-tls")
	if v == nil || v.Projected == nil || len(v.Projected.Sources) != 1 {
		t.Fatalf("want a projected volume, got %+v", v)
	}
	s := v.Projected.Sources[0].Secret
	if s == nil || s.Name != "web-tls" || len(s.Items) != 2 ||
		s.Items[0] != (corev1.KeyToPath{Key: "tls.crt", Path: "web_https.pem"}) ||
		s.Items[1] != (corev1.KeyToPath{Key: "tls.key", Path: "web_https.pem.key"}) {
		t.Fatalf("got %+v", s)
	}
	if m := mount(pod, "gw-lb-tls"); m == nil || m.MountPath != "/etc/gw-lb-tls" || !m.ReadOnly {
		t.Fatalf("mount %+v", m)
	}
}

func TestMissingVolume_CertChange(t *testing.T) {
	gw := makeTestVNG("gw", "default")
	a := buildPod(gw, testRouterImage, "c", "")
	b := buildPod(gw, testRouterImage, "c", "")
	addLBCerts(a, []gwlb.Cert{{Secret: "web-tls", File: "web_https.pem"}})
	addLBCerts(b, []gwlb.Cert{{Secret: "web-tls", File: "web_https.pem"}})
	if missingVolume(a, b) {
		t.Fatal("the same certificates need no new pod")
	}
	c := buildPod(gw, testRouterImage, "c", "")
	addLBCerts(c, []gwlb.Cert{{Secret: "web-tls", File: "web_https.pem"}, {Secret: "api-tls", File: "api_https.pem"}})
	if !missingVolume(a, c) {
		t.Fatal("a new certificate needs a new pod")
	}
}

func TestInitScript_StartsLBD(t *testing.T) {
	script := buildVNGInitScript(makeTestVNG("gw", "default"), "")
	i := strings.Index(script, "gw-lbd &")
	j := strings.LastIndex(script[:max(i, 0)], `if [ "$ROLE" = active ]`)
	if i < 0 || j < 0 || strings.Contains(script[j:i], "\nfi\n") {
		t.Fatalf("gw-lbd must start in the active branch, got:\n%s", script)
	}
}

func TestFirewallScript_AcceptsLBFlows(t *testing.T) {
	script := buildVNGFirewallScript(&v1alpha1.GatewayFirewall{Enabled: true}, "net1")
	lines := strings.Split(script, "\n")
	for i, l := range lines {
		if strings.Contains(l, "ct state established,related accept") {
			if i+1 >= len(lines) || lines[i+1] != "nft add rule ip filter forward ct mark 0x4c42 accept" {
				t.Fatalf("the load balancer accept must follow the established rule, got:\n%s", script)
			}
			return
		}
	}
	t.Fatal("no established rule")
}

func TestParseSnapshot_Hosts(t *testing.T) {
	snap, err := parseSnapshot([]byte(`{"segments":{"net2":{"running":true,"hosts":[["02:00:00:00:00:01","10.1.0.20"]]}},"lb":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if h := snap["net2"].Hosts; len(h) != 1 || h[0] != [2]string{"02:00:00:00:00:01", "10.1.0.20"} {
		t.Fatalf("hosts %v", h)
	}
	if maxSnapshotBytes != 1<<20 {
		t.Fatalf("maxSnapshotBytes = %d, want 1 MiB", maxSnapshotBytes)
	}
}
