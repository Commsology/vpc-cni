package networkgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

const (
	// statusPort is where the router serves router/bin/gw-status.
	statusPort = 9102
	// maxRejectedText caps the rejection text that reaches a status condition.
	maxRejectedText = 300
	// maxSnapshotBytes caps what the operator reads from a router pod.
	maxSnapshotBytes = 1 << 20
)

// segmentSnapshot is what gw-status reports for one segment.
type segmentSnapshot struct {
	Running  bool   `json:"running"`
	Restarts int32  `json:"restarts"`
	Leases   int32  `json:"leases"`
	Rejected string `json:"rejected"`
	// Hosts are the segment's DHCP leases as [mac, ip].
	Hosts [][2]string `json:"hosts"`
}

// parseSnapshot reads the JSON gw-status prints. The rejection text can quote a
// line of a ConfigMap that others can edit, so it is cut down to printable
// characters and capped before it goes anywhere near a status condition.
func parseSnapshot(b []byte) (map[string]segmentSnapshot, error) {
	var doc struct {
		Segments map[string]segmentSnapshot `json:"segments"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("parse router status snapshot: %w", err)
	}
	for name, s := range doc.Segments {
		s.Rejected = tameText(s.Rejected, maxRejectedText)
		doc.Segments[name] = s
	}
	return doc.Segments, nil
}

// tameText drops control characters and caps the length.
func tameText(s string, limit int) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+len(string(r)) > limit {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// fetchSnapshot reads the status the router serves on its pod IP.
func fetchSnapshot(ctx context.Context, podIP string) ([]byte, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(podIP, fmt.Sprint(statusPort)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	return io.ReadAll(io.LimitReader(conn, maxSnapshotBytes))
}

// readSnapshot asks the router for its status. The bool is false when it could
// not be asked or did not answer; that is not an error, and it must not be taken
// for "nothing wrong". The address comes from the live router pod, not from
// status.podIP: a stored address can outlive the pod, and by then it may belong
// to something else. The pod must be controlled by this gateway and Running.
// It need not be Ready: gw-health takes it out of Ready exactly when dnsmasq is
// down, and that is what the snapshot must report.
//
// With no segment to serve and no drain, nothing can be rejected or down: the
// answer is known without asking, and it is "nothing".
func (r *Reconciler) readSnapshot(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, draining bool) (map[string]segmentSnapshot, bool) {
	if !draining && !hasDnsmasqSegment(vng) {
		return nil, true
	}
	raw, ok := ActiveRouterStatus(ctx, r.Client, vng, r.Snapshot)
	if !ok {
		return nil, false
	}
	snap, err := parseSnapshot(raw)
	if err != nil {
		return nil, false
	}
	return snap, true
}

// hasDnsmasqSegment reports whether the spec runs DHCP or DNS on any segment.
func hasDnsmasqSegment(vng *v1alpha1.VPCNetworkGateway) bool {
	for i, ifName := range workloadIfaces(vng) {
		if segmentConfigFor(vng, vng.Spec.Networks[i], ifName, nil) != nil {
			return true
		}
	}
	return false
}

// maxConditionMessage caps the DNSConfigRejected message.
const maxConditionMessage = 1000

// setDNSConfigRejected raises the DNSConfigRejected condition when the router
// refused a config, naming each segment, and clears it otherwise. Only the
// gateway's own segments count: the snapshot comes from a pod that others can
// influence through the ConfigMap, so names in it are not trusted. The router
// keeps running the previous config, so the gateway keeps working.
func setDNSConfigRejected(vng *v1alpha1.VPCNetworkGateway, snap map[string]segmentSnapshot) {
	var parts []string
	for _, ifName := range workloadIfaces(vng) {
		if s := snap[ifName]; s.Rejected != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", ifName, s.Rejected))
		}
	}
	if len(parts) == 0 {
		meta.RemoveStatusCondition(&vng.Status.Conditions, "DNSConfigRejected")
		return
	}
	meta.SetStatusCondition(&vng.Status.Conditions, metav1.Condition{
		Type:               "DNSConfigRejected",
		Status:             metav1.ConditionTrue,
		Reason:             "DNSConfigRejected",
		Message:            tameText(strings.Join(parts, "; "), maxConditionMessage),
		ObservedGeneration: vng.Generation,
	})
}

// ActiveRouterStatus reads the status snapshot of the gateway's active router
// pod. The bool is false when it could not be read. The address comes from the
// live pod, which the gateway must control and which must be Running: a stored
// address can outlive its pod. fetch nil means a TCP read of the status port.
func ActiveRouterStatus(ctx context.Context, c client.Reader, gw *v1alpha1.VPCNetworkGateway, fetch func(context.Context, string) ([]byte, error)) ([]byte, bool) {
	pod := &corev1.Pod{}
	if err := c.Get(ctx, types.NamespacedName{Name: activeRouterPodName(gw), Namespace: gw.Namespace}, pod); err != nil {
		return nil, false
	}
	if !metav1.IsControlledBy(pod, gw) || pod.Status.Phase != corev1.PodRunning || pod.Status.PodIP == "" {
		return nil, false
	}
	if fetch == nil {
		fetch = fetchSnapshot
	}
	raw, err := fetch(ctx, pod.Status.PodIP)
	if err != nil {
		return nil, false
	}
	return raw, true
}
