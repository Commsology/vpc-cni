// Package capture builds the ephemeral container that records the headers of a
// VM's traffic. It makes no calls to the cluster.
package capture

import (
	"fmt"
	"net/netip"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
)

const (
	// MaxSeconds is the longest a capture may run: one hour. The BFF refuses
	// more, the container ends itself at this time, and the admission policy
	// refuses a capture container that asks for more.
	MaxSeconds = 3600
	// MaxPackets stops a busy capture early, so the log stays bounded.
	MaxPackets = 100000
	// SnapLen keeps the headers only; payloads are never recorded.
	SnapLen = 128
	// NamePrefix marks the ephemeral containers made by the console.
	NamePrefix = "capture-"
)

var (
	noEscalation = false
	readOnly     = true
	rootUser     = int64(0)
	notNonRoot   = false
)

// Request is what an admin asks for.
type Request struct {
	Namespace string `json:"namespace"`
	VM        string `json:"vm"`
	Seconds   int    `json:"seconds"`
	Proto     string `json:"proto,omitempty"` // tcp, udp, icmp or empty
	Port      int    `json:"port,omitempty"`
	Peer      string `json:"peer,omitempty"` // one address
}

// Validate refuses a request that is incomplete or outside the limits.
func (r Request) Validate() error {
	if r.Namespace == "" || r.VM == "" {
		return fmt.Errorf("namespace and vm are required")
	}
	if r.Seconds < 1 || r.Seconds > MaxSeconds {
		return fmt.Errorf("seconds must be from 1 to %d", MaxSeconds)
	}
	switch r.Proto {
	case "", "tcp", "udp", "icmp":
	default:
		return fmt.Errorf("proto must be tcp, udp or icmp")
	}
	if r.Port != 0 {
		if r.Proto != "tcp" && r.Proto != "udp" {
			return fmt.Errorf("a port needs proto tcp or udp")
		}
		if r.Port < 1 || r.Port > 65535 {
			return fmt.Errorf("port must be from 1 to 65535")
		}
	}
	if r.Peer != "" {
		if _, err := netip.ParseAddr(r.Peer); err != nil {
			return fmt.Errorf("peer must be one address")
		}
	}
	return nil
}

// IsCaptureName reports whether an ephemeral container was made by a capture.
func IsCaptureName(name string) bool {
	return len(name) > len(NamePrefix) && name[:len(NamePrefix)] == NamePrefix
}

// Container is the ephemeral container for the request. The command is an
// argument list, never a shell line, and every part of the filter has been
// validated.
func (r Request) Container(image string, now time.Time) corev1.EphemeralContainer {
	cmd := []string{"timeout", strconv.Itoa(r.Seconds), "tcpdump", "-n", "-l", "-tttt",
		"-s", strconv.Itoa(SnapLen), "-c", strconv.Itoa(MaxPackets), "-i", "any", "-Z", "root"}
	var filter []string
	if r.Peer != "" {
		filter = append(filter, "host", r.Peer)
	}
	if r.Proto != "" {
		if len(filter) > 0 {
			filter = append(filter, "and")
		}
		filter = append(filter, r.Proto)
	}
	if r.Port != 0 {
		filter = append(filter, "and", "port", strconv.Itoa(r.Port))
	}
	cmd = append(cmd, filter...)
	return corev1.EphemeralContainer{EphemeralContainerCommon: corev1.EphemeralContainerCommon{
		Name:    NamePrefix + strconv.FormatInt(now.Unix(), 10),
		Image:   image,
		Command: cmd,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: &noEscalation,
			ReadOnlyRootFilesystem:   &readOnly,
			RunAsUser:                &rootUser,
			RunAsNonRoot:             &notNonRoot,
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				Add:  []corev1.Capability{"NET_RAW"},
			},
		},
	}}
}
