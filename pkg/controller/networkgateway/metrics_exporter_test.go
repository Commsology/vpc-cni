package networkgateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func TestBuildMetricsSidecar(t *testing.T) {
	spec := &v1alpha1.MetricsSpec{
		Enabled: true,
		Port:    9100,
	}

	c := buildMetricsSidecar(spec, testRouterImage)

	if c.Name != "metrics-exporter" {
		t.Errorf("expected container name %q, got %q", "metrics-exporter", c.Name)
	}

	if len(c.Ports) == 0 {
		t.Fatal("expected at least one container port, got none")
	}
	if c.Ports[0].ContainerPort != 9100 {
		t.Errorf("expected container port 9100, got %d", c.Ports[0].ContainerPort)
	}
}

func TestBuildMetricsSidecar_DefaultPort(t *testing.T) {
	spec := &v1alpha1.MetricsSpec{
		Enabled: true,
		Port:    0, // unset — should default to 9100
	}

	c := buildMetricsSidecar(spec, testRouterImage)

	if len(c.Ports) == 0 {
		t.Fatal("expected at least one container port, got none")
	}
	if c.Ports[0].ContainerPort != 9100 {
		t.Errorf("expected default port 9100, got %d", c.Ports[0].ContainerPort)
	}
}

// TestBuildPod_ExporterOnlyHasNetAdmin verifies the exporter drops everything
// except NET_ADMIN, which reading nftables rules requires.
func TestBuildPod_ExporterOnlyHasNetAdmin(t *testing.T) {
	c := buildMetricsSidecar(&v1alpha1.MetricsSpec{Enabled: true}, testRouterImage)

	if c.Image != testRouterImage {
		t.Errorf("expected image %q, got %q", testRouterImage, c.Image)
	}
	sc := c.SecurityContext
	if sc == nil {
		t.Fatal("expected a security context")
	}
	if sc.Privileged != nil && *sc.Privileged {
		t.Error("exporter must not be privileged")
	}
	if sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("expected capabilities drop [ALL], got %+v", sc.Capabilities)
	}
	if len(sc.Capabilities.Add) != 1 || sc.Capabilities.Add[0] != "NET_ADMIN" {
		t.Errorf("expected add [NET_ADMIN], got %v", sc.Capabilities.Add)
	}
}

// TestBuildMetricsSidecar_ServesWithNcat verifies the listener uses ncat
// (nmap-ncat has no nc -q) and answers each connection with an HTTP response.
func TestBuildMetricsSidecar_ServesWithNcat(t *testing.T) {
	c := buildMetricsSidecar(&v1alpha1.MetricsSpec{Enabled: true, Port: 9200}, testRouterImage)
	script := c.Command[2]

	if !strings.Contains(script, "ncat -lk -p 9200 --sh-exec") {
		t.Errorf("expected an ncat listener on port 9200, got:\n%s", script)
	}
	if strings.Contains(script, "nc -l") || strings.Contains(script, "-q 1") {
		t.Errorf("script must not use nc -l / -q, got:\n%s", script)
	}
	if !strings.Contains(script, "HTTP/1.0 200 OK") {
		t.Errorf("expected an HTTP response header, got:\n%s", script)
	}
}

// The sidecar shares the pod network namespace, so ncat on all interfaces
// would answer a guest on a workload segment. The port is dropped on every
// interface but the pod network before ncat starts.
func TestBuildMetricsSidecar_DropsMetricsPortOffThePodNetwork(t *testing.T) {
	c := buildMetricsSidecar(&v1alpha1.MetricsSpec{Enabled: true, Port: 9100}, testRouterImage)
	script := c.Command[len(c.Command)-1]

	drop := strings.Index(script, `nft add rule inet gwmetrics in iif != "eth0" tcp dport 9100 drop`)
	listen := strings.Index(script, "ncat -lk")
	if drop < 0 {
		t.Fatal("script has no rule dropping the metrics port off eth0")
	}
	if listen < 0 || drop > listen {
		t.Error("the drop rule must come before ncat starts")
	}
	if !strings.Contains(script, "nft delete table inet gwmetrics 2>/dev/null || true") {
		t.Error("the table must be deleted first so a restart does not repeat the rule")
	}
}

// The console reads these metric names (cmd/bff/internal/handler/network_gateway_metrics.go).
// The exporter must produce exactly them, or the gateway health panel stays empty.
func TestBuildMetricsSidecar_ExportsTheNamesTheConsoleReads(t *testing.T) {
	script := buildMetricsSidecar(&v1alpha1.MetricsSpec{Enabled: true}, testRouterImage).Command[2]
	for _, name := range []string{
		"gateway_uptime_seconds",
		"gateway_interface_rx_bytes_total", "gateway_interface_tx_bytes_total",
		"gateway_interface_rx_packets_total", "gateway_interface_tx_packets_total",
		"gateway_interface_rx_errors_total", "gateway_interface_tx_errors_total",
		"gateway_interface_rx_dropped_total",
		"gateway_conntrack_entries", "gateway_conntrack_max",
		"gateway_nft_rule_packets_total", "gateway_nft_rule_bytes_total",
	} {
		if !strings.Contains(script, name) {
			t.Errorf("the exporter does not produce %s", name)
		}
	}
	if !strings.Contains(script, `{interface="`) {
		t.Error("interface metrics must carry the label interface, which the console groups by")
	}
}

// /proc/net/dev starts with two header lines. The first version of the loop
// printed them as a device, and Prometheus rejected the whole scrape ("parsing
// Receive: invalid syntax"). Run the loop on a real-shaped file.
func TestBuildMetricsSidecar_DeviceLoopSkipsTheProcHeader(t *testing.T) {
	script := buildMetricsSidecar(&v1alpha1.MetricsSpec{Enabled: true}, testRouterImage).Command[2]
	start := strings.Index(script, "while IFS= read -r line; do")
	end := strings.Index(script, "done < /proc/net/dev")
	if start < 0 || end < start {
		t.Fatal("device loop not found in the exporter script")
	}
	dev := filepath.Join(t.TempDir(), "dev")
	sample := "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		"  eth0: 1234567   100    0    0    0     0          0         0   7654321   90    0    0    0     0       0          0\n" +
		"   lo:      10     1    0    0    0     0          0         0        10    1    0    0    0     0       0          0\n"
	if err := os.WriteFile(dev, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	loop := script[start:end] + "done < " + dev
	out, err := exec.Command("bash", "-c", loop).CombinedOutput()
	if err != nil {
		t.Fatalf("loop failed: %v\n%s", err, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			t.Errorf("not a sample line: %q", line)
			continue
		}
		for _, c := range f[1] {
			if c < '0' || c > '9' {
				t.Errorf("value is not a number: %q", line)
				break
			}
		}
	}
	if !strings.Contains(string(out), `device="eth0"} 1234567`) {
		t.Errorf("eth0 is missing from %q", out)
	}
}
