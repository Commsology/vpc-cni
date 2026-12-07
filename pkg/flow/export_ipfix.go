package flow

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"net/netip"
	"sync"
	"time"
)

// IPFIX as RFC 7011 defines it. The message carries a template set and data
// sets. The elements are IANA ones: flowStartMilliseconds (152),
// flowEndMilliseconds (153), source and destination IPv4 (8, 12) or IPv6
// (27, 28) address, source and destination transport port (7, 11),
// protocolIdentifier (4), octetDeltaCount (1) and packetDeltaCount (2). The
// IANA registry has no element for a firewall rule, so three enterprise
// elements carry it, under the configured private enterprise number:
// 1 = rule name (string), 2 = verdict (unsigned8: 0 deny, 1 allow, 255 no
// policy or not exported), 3 = VM as namespace/name (string).
const (
	ipfixVersion   = 10
	ipfixTemplate4 = 256
	ipfixTemplate6 = 257
	ipfixVarLen    = 65535

	ipfixUDPMax = 1400  // stays under a common 1500-byte MTU
	ipfixTCPMax = 60000 // the 16-bit length field allows 65535

	// DefaultIPFIXEnterprise is 32473, the number RFC 5612 reserves for
	// documentation. Set your own registered number for production.
	DefaultIPFIXEnterprise = 32473

	ieRule    = 1
	ieVerdict = 2
	ieVM      = 3
	maxVarStr = 1000
)

// IPFIXConfig configures the IPFIX sink.
type IPFIXConfig struct {
	Network    string // tcp, udp or tls
	Addr       string
	TLS        *tls.Config
	Enterprise uint32 // private enterprise number of the rule elements
	Domain     uint32 // observation domain ID
	Now        func() time.Time
}

// IPFIXSink exports each row as two flow records, one for each direction.
type IPFIXSink struct {
	cfg IPFIXConfig
	mu  sync.Mutex
	seq uint32 // data records sent on the UDP stream
}

// NewIPFIXSink builds the sink.
func NewIPFIXSink(c IPFIXConfig) *IPFIXSink {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Enterprise == 0 {
		c.Enterprise = DefaultIPFIXEnterprise
	}
	return &IPFIXSink{cfg: c}
}

// Name implements Sink.
func (s *IPFIXSink) Name() string { return "ipfix" }

type ipfixSpec struct {
	ie     uint16
	length uint16
	pen    bool
}

func ipfixSpecs(v6 bool) []ipfixSpec {
	addr, addrLen := [2]uint16{8, 12}, uint16(4)
	if v6 {
		addr, addrLen = [2]uint16{27, 28}, 16
	}
	return []ipfixSpec{
		{152, 8, false}, {153, 8, false},
		{addr[0], addrLen, false}, {addr[1], addrLen, false},
		{7, 2, false}, {11, 2, false}, {4, 1, false},
		{1, 8, false}, {2, 8, false},
		{ieRule, ipfixVarLen, true}, {ieVerdict, 1, true}, {ieVM, ipfixVarLen, true},
	}
}

func (s *IPFIXSink) templateSet() []byte {
	var body []byte
	for _, t := range []struct {
		id uint16
		v6 bool
	}{{ipfixTemplate4, false}, {ipfixTemplate6, true}} {
		specs := ipfixSpecs(t.v6)
		body = binary.BigEndian.AppendUint16(body, t.id)
		body = binary.BigEndian.AppendUint16(body, uint16(len(specs)))
		for _, sp := range specs {
			ie := sp.ie
			if sp.pen {
				ie |= 0x8000
			}
			body = binary.BigEndian.AppendUint16(body, ie)
			body = binary.BigEndian.AppendUint16(body, sp.length)
			if sp.pen {
				body = binary.BigEndian.AppendUint32(body, s.cfg.Enterprise)
			}
		}
	}
	return setOf(2, body)
}

func setOf(id uint16, body []byte) []byte {
	out := binary.BigEndian.AppendUint16(nil, id)
	out = binary.BigEndian.AppendUint16(out, uint16(4+len(body)))
	return append(out, body...)
}

func appendVarString(b []byte, s string) []byte {
	if len(s) > maxVarStr {
		s = s[:maxVarStr]
	}
	if len(s) < 255 {
		b = append(b, byte(len(s)))
	} else {
		b = append(b, 255)
		b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
	}
	return append(b, s...)
}

type ipfixRecord struct {
	v6   bool
	data []byte
}

func (s *IPFIXSink) records(r ExportRow) []ipfixRecord {
	row := r.Row
	vm, peer := row.VMAddr, row.Peer
	v6 := vm.Is6() && !vm.Is4In6()
	verdict := byte(255)
	if r.Allowed != nil {
		verdict = 0
		if *r.Allowed {
			verdict = 1
		}
	}
	vmName := row.VM.Namespace + "/" + row.VM.Name
	start := uint64(row.Minute.UnixMilli())
	end := uint64(row.Minute.Add(time.Minute).UnixMilli())

	// The client opened the conversation; the server has the service port.
	client, server := vm, peer
	fwdBytes, fwdPackets, revBytes, revPackets := row.BytesOut, row.PacketsOut, row.BytesIn, row.PacketsIn
	if row.Initiator == InitiatorPeer {
		client, server = peer, vm
		fwdBytes, fwdPackets, revBytes, revPackets = row.BytesIn, row.PacketsIn, row.BytesOut, row.PacketsOut
	}
	one := func(src, dst netip.Addr, sport, dport uint16, bytes, packets uint64) ipfixRecord {
		var b []byte
		b = binary.BigEndian.AppendUint64(b, start)
		b = binary.BigEndian.AppendUint64(b, end)
		b = append(b, src.AsSlice()...)
		b = append(b, dst.AsSlice()...)
		b = binary.BigEndian.AppendUint16(b, sport)
		b = binary.BigEndian.AppendUint16(b, dport)
		b = append(b, row.Proto)
		b = binary.BigEndian.AppendUint64(b, bytes)
		b = binary.BigEndian.AppendUint64(b, packets)
		b = appendVarString(b, r.Rule)
		b = append(b, verdict)
		b = appendVarString(b, vmName)
		return ipfixRecord{v6: v6, data: b}
	}
	return []ipfixRecord{
		one(client, server, 0, row.ServicePort, fwdBytes, fwdPackets),
		one(server, client, row.ServicePort, 0, revBytes, revPackets),
	}
}

// Deliver sends the rows. A row whose two addresses are of different families
// is skipped: IPFIX has no record for it.
func (s *IPFIXSink) Deliver(ctx context.Context, rows []ExportRow) error {
	c, err := dialTarget(ctx, s.cfg.Network, s.cfg.Addr, s.cfg.TLS)
	if err != nil {
		return fmt.Errorf("ipfix connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	udp := s.cfg.Network == "udp"
	limit := ipfixTCPMax
	if udp {
		limit = ipfixUDPMax
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var seq uint32
	if udp {
		seq = s.seq
	}
	tpl := s.templateSet()
	sentTemplate := false

	var pending []ipfixRecord
	for _, r := range rows {
		if r.Row.VMAddr.Is4() != r.Row.Peer.Is4() || !r.Row.VMAddr.IsValid() || !r.Row.Peer.IsValid() {
			continue
		}
		pending = append(pending, s.records(r)...)
	}
	for len(pending) > 0 {
		var sets []byte
		if udp || !sentTemplate {
			sets = append(sets, tpl...)
			sentTemplate = true
		}
		var v4, v6 []byte
		n := 0
		for len(pending) > 0 {
			rec := pending[0]
			size := 16 + len(sets) + 4 + len(v4) + 4 + len(v6) + len(rec.data)
			if n > 0 && size > limit {
				break
			}
			if rec.v6 {
				v6 = append(v6, rec.data...)
			} else {
				v4 = append(v4, rec.data...)
			}
			pending = pending[1:]
			n++
		}
		if len(v4) > 0 {
			sets = append(sets, setOf(ipfixTemplate4, v4)...)
		}
		if len(v6) > 0 {
			sets = append(sets, setOf(ipfixTemplate6, v6)...)
		}
		msg := binary.BigEndian.AppendUint16(nil, ipfixVersion)
		msg = binary.BigEndian.AppendUint16(msg, uint16(16+len(sets)))
		msg = binary.BigEndian.AppendUint32(msg, uint32(s.cfg.Now().Unix()))
		msg = binary.BigEndian.AppendUint32(msg, seq)
		msg = binary.BigEndian.AppendUint32(msg, s.cfg.Domain)
		msg = append(msg, sets...)
		if dl, ok := ctx.Deadline(); ok {
			_ = c.SetWriteDeadline(dl)
		} else {
			_ = c.SetWriteDeadline(time.Now().Add(dialTimeout))
		}
		if _, err := c.Write(msg); err != nil {
			return fmt.Errorf("ipfix write: %w", err)
		}
		seq += uint32(n)
		if udp {
			s.seq = seq
		}
	}
	return nil
}
