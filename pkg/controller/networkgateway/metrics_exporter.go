package networkgateway

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

const (
	defaultMetricsPort   int32 = 9100
	metricsContainerName       = "metrics-exporter"
)

// buildMetricsSidecar returns a container that exposes interface stats,
// conntrack count, and nftables counters as Prometheus text format on the
// configured port. A snapshot is rebuilt every 15 seconds and served by ncat.
func buildMetricsSidecar(spec *v1alpha1.MetricsSpec, image string) corev1.Container {
	port := spec.Port
	if port == 0 {
		port = defaultMetricsPort
	}

	isFalse := false

	script := fmt.Sprintf(`
set -e

# ncat listens on every address, and this container shares the pod network
# namespace with the workload segments. Drop the port on every interface but the
# pod network so a guest cannot reach it through the router. The table is
# deleted first so a restart does not add the rule twice.
nft delete table inet gwmetrics 2>/dev/null || true
nft add table inet gwmetrics
nft add chain inet gwmetrics in '{ type filter hook input priority -5; policy accept; }'
nft add rule inet gwmetrics in iif != "eth0" tcp dport %[1]d drop

scrape() {
  {
    echo "# HELP node_network_receive_bytes_total Network interface receive bytes"
    echo "# TYPE node_network_receive_bytes_total counter"
    while IFS= read -r line; do
      iface=$(echo "$line" | awk -F: '{print $1}' | tr -d ' ')
      rx=$(echo "$line" | awk '{print $2}')
      case "$rx" in ''|*[!0-9]*) continue ;; esac
      [ -n "$iface" ] && echo "node_network_receive_bytes_total{device=\"$iface\"} $rx"
    done < /proc/net/dev

    echo "# HELP node_nf_conntrack_entries Number of conntrack entries"
    echo "# TYPE node_nf_conntrack_entries gauge"
    ct=$(cat /proc/sys/net/netfilter/nf_conntrack_count 2>/dev/null || echo 0)
    echo "node_nf_conntrack_entries $ct"

    echo "# HELP node_nftables_rule_packets_total nftables rule packet counter"
    echo "# TYPE node_nftables_rule_packets_total counter"
    nft -j list ruleset 2>/dev/null | python3 -c "
import sys, json
try:
    d = json.load(sys.stdin)
    for obj in d.get('nftables', []):
        r = obj.get('rule', {})
        for e in r.get('expr', []):
            ctr = e.get('counter', {})
            if 'packets' in ctr:
                print('node_nftables_rule_packets_total{family=\"' + r.get('family','') + '\",table=\"' + r.get('table','') + '\"} ' + str(ctr['packets']))
except Exception:
    pass
" || true

    # The gateway_* names are the ones the console reads (network_gateway_metrics.go).
    python3 - "$START" <<'PYEOF' || true
import json, subprocess, sys, time
start = int(sys.argv[1])
print("gateway_uptime_seconds", int(time.time()) - start)
cols = [("gateway_interface_rx_bytes_total", 0), ("gateway_interface_rx_packets_total", 1),
        ("gateway_interface_rx_errors_total", 2), ("gateway_interface_rx_dropped_total", 3),
        ("gateway_interface_tx_bytes_total", 8), ("gateway_interface_tx_packets_total", 9),
        ("gateway_interface_tx_errors_total", 10), ("gateway_interface_tx_dropped_total", 11)]
with open("/proc/net/dev") as f:
    for line in list(f)[2:]:
        name, _, rest = line.partition(":")
        name, vals = name.strip(), rest.split()
        if not name or len(vals) < 12 or name == "lo":
            continue
        for metric, i in cols:
            print(metric + '{interface="' + name + '"}', vals[i])
def num(path):
    try:
        with open(path) as f:
            return int(f.read().strip())
    except Exception:
        return 0
print("gateway_conntrack_entries", num("/proc/sys/net/netfilter/nf_conntrack_count"))
print("gateway_conntrack_max", num("/proc/sys/net/netfilter/nf_conntrack_max"))
try:
    d = json.loads(subprocess.run(["nft", "-j", "list", "ruleset"], capture_output=True, text=True, timeout=10).stdout)
    for obj in d.get("nftables", []):
        r = obj.get("rule", {})
        for e in r.get("expr", []):
            c = e.get("counter", {})
            if "packets" in c:
                labels = 'table="' + r.get("table", "") + '",chain="' + r.get("chain", "") + '",comment="' + str(r.get("comment", "")).replace('"', "") + '"'
                print("gateway_nft_rule_packets_total{" + labels + "}", c["packets"])
                print("gateway_nft_rule_bytes_total{" + labels + "}", c.get("bytes", 0))
except Exception:
    pass
PYEOF
  }
}

# ncat answers every connection with the latest snapshot as a complete HTTP
# response; the snapshot is rebuilt every 15 seconds and swapped in whole.
refresh() {
  {
    printf 'HTTP/1.0 200 OK\r\nContent-Type: text/plain; version=0.0.4\r\n\r\n'
    scrape
  } > /tmp/metrics.http.new
  mv /tmp/metrics.http.new /tmp/metrics.http
}

START=$(date +%%s)
refresh
while true; do
  sleep 15
  refresh
done &

exec ncat -lk -p %[1]d --sh-exec 'cat /tmp/metrics.http'
`, port)

	return corev1.Container{
		Name:    metricsContainerName,
		Image:   image,
		Command: []string{"/bin/bash", "-c", script},
		Ports: []corev1.ContainerPort{
			{
				Name:          "metrics",
				ContainerPort: port,
				Protocol:      corev1.ProtocolTCP,
			},
		},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: &isFalse,
			// Reading nftables rules (nft -j list ruleset) needs NET_ADMIN even
			// though nothing is changed, so it is the one capability kept.
			Capabilities:   &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{"NET_ADMIN"}},
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
	}
}
