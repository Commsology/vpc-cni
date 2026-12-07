package flow

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// LEEF 2.0 as IBM documents it for QRadar: a header
// LEEF:2.0|Vendor|Product|Version|EventID|DelimiterCharacter| followed by
// key=value attributes separated by the declared delimiter, inside an
// optional RFC 5424 syslog header. Only src, dst and dstPort are predefined
// keys the documentation shows; the other keys are custom properties.
const (
	leefVendor    = "IBM"
	leefProduct   = "rovs-vpc-cni-lite"
	leefVersion   = "1.0"
	leefEventID   = "flow"
	leefDelimiter = "^"
	syslogPri     = 134 // facility local0, severity informational
)

// SyslogConfig configures the QRadar (LEEF over syslog) sink.
type SyslogConfig struct {
	Network string      // tcp, udp or tls
	Addr    string      // host:port of the QRadar log source
	TLS     *tls.Config // for tls; nil uses the system roots
	Host    string      // the syslog hostname; QRadar routes events by it
	Now     func() time.Time
}

// LEEFSink sends one syslog line per row.
type LEEFSink struct{ cfg SyslogConfig }

// NewLEEFSink builds the sink.
func NewLEEFSink(c SyslogConfig) *LEEFSink {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Host == "" {
		c.Host = "-"
	}
	return &LEEFSink{cfg: c}
}

// Name implements Sink.
func (s *LEEFSink) Name() string { return "qradar" }

// Deliver opens one connection, writes every line and closes it. A failure
// part-way gives an error for the whole batch, which is then sent again, so
// delivery is at least once.
func (s *LEEFSink) Deliver(ctx context.Context, rows []ExportRow) error {
	c, err := dialTarget(ctx, s.cfg.Network, s.cfg.Addr, s.cfg.TLS)
	if err != nil {
		return fmt.Errorf("qradar connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	_, isUDP := c.(*net.UDPConn)
	for _, r := range rows {
		line := s.line(r)
		if !isUDP {
			line += "\n"
		}
		if dl, ok := ctx.Deadline(); ok {
			_ = c.SetWriteDeadline(dl)
		} else {
			_ = c.SetWriteDeadline(time.Now().Add(dialTimeout))
		}
		if _, err := c.Write([]byte(line)); err != nil {
			return fmt.Errorf("qradar write: %w", err)
		}
	}
	return nil
}

var leefClean = strings.NewReplacer(leefDelimiter, " ", "\r", " ", "\n", " ", "|", " ")

func leefValue(v string) string { return leefClean.Replace(v) }

func (s *LEEFSink) line(r ExportRow) string {
	row := r.Row
	src, dst := row.VMAddr.String(), row.Peer.String()
	if row.Initiator == InitiatorPeer {
		src, dst = dst, src
	}
	attrs := []string{
		"src=" + src,
		"dst=" + dst,
		"dstPort=" + strconv.Itoa(int(row.ServicePort)),
		"protocol=" + protoName(row.Proto),
		"vmNamespace=" + leefValue(row.VM.Namespace),
		"vmName=" + leefValue(row.VM.Name),
		"network=" + leefValue(row.VM.Network),
		"initiator=" + leefValue(string(row.Initiator)),
		"bytesOut=" + strconv.FormatUint(row.BytesOut, 10),
		"bytesIn=" + strconv.FormatUint(row.BytesIn, 10),
		"packetsOut=" + strconv.FormatUint(row.PacketsOut, 10),
		"packetsIn=" + strconv.FormatUint(row.PacketsIn, 10),
		"conns=" + strconv.FormatUint(row.Conns, 10),
		"node=" + leefValue(row.Node),
		"minute=" + row.Minute.UTC().Format(time.RFC3339),
	}
	if r.Rule != "" {
		attrs = append(attrs, "firewallRule="+leefValue(r.Rule))
	}
	if r.Allowed != nil {
		attrs = append(attrs, "firewallAllowed="+strconv.FormatBool(*r.Allowed))
	}
	return fmt.Sprintf("<%d>1 %s %s %s - - - LEEF:2.0|%s|%s|%s|%s|%s|%s",
		syslogPri, s.cfg.Now().UTC().Format("2006-01-02T15:04:05.000Z"), leefValue(s.cfg.Host), leefProduct,
		leefVendor, leefProduct, leefVersion, leefEventID, leefDelimiter, strings.Join(attrs, leefDelimiter))
}

func protoName(p uint8) string {
	switch p {
	case 1:
		return "icmp"
	case 6:
		return "tcp"
	case 17:
		return "udp"
	}
	return strconv.Itoa(int(p))
}
