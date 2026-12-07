package flow

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"time"
)

const dialTimeout = 10 * time.Second

// dialTarget opens a connection for the exporters that speak over a socket.
// network is "tcp", "udp" or "tls" (TCP with TLS, verified against cfg).
func dialTarget(ctx context.Context, network, addr string, cfg *tls.Config) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	switch network {
	case "tcp", "udp":
		return d.DialContext(ctx, network, addr)
	case "tls":
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		td := tls.Dialer{NetDialer: &d, Config: cfg}
		return td.DialContext(ctx, "tcp", addr)
	}
	return nil, fmt.Errorf("unknown network %q: use tcp, udp or tls", network)
}
