package flow

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

type ipfixMsg struct {
	version, length uint16
	exportTime, seq uint32
	domain          uint32
	sets            []ipfixSet
}
type ipfixSet struct {
	id   uint16
	body []byte
}

func parseIPFIX(t *testing.T, b []byte) ipfixMsg {
	t.Helper()
	if len(b) < 16 {
		t.Fatalf("short message: %d bytes", len(b))
	}
	m := ipfixMsg{
		version: binary.BigEndian.Uint16(b[0:]), length: binary.BigEndian.Uint16(b[2:]),
		exportTime: binary.BigEndian.Uint32(b[4:]), seq: binary.BigEndian.Uint32(b[8:]), domain: binary.BigEndian.Uint32(b[12:]),
	}
	if int(m.length) != len(b) {
		t.Fatalf("header length %d, message is %d bytes", m.length, len(b))
	}
	for off := 16; off < len(b); {
		id := binary.BigEndian.Uint16(b[off:])
		l := int(binary.BigEndian.Uint16(b[off+2:]))
		if l < 4 || off+l > len(b) {
			t.Fatalf("bad set length %d at %d", l, off)
		}
		m.sets = append(m.sets, ipfixSet{id, b[off+4 : off+l]})
		off += l
	}
	return m
}

// field is a template field specifier.
type field struct {
	ie, length uint16
	pen        uint32
}

func parseTemplates(t *testing.T, body []byte) map[uint16][]field {
	t.Helper()
	out := map[uint16][]field{}
	for off := 0; off+4 <= len(body); {
		id := binary.BigEndian.Uint16(body[off:])
		n := int(binary.BigEndian.Uint16(body[off+2:]))
		off += 4
		for i := 0; i < n; i++ {
			ie := binary.BigEndian.Uint16(body[off:])
			f := field{ie: ie & 0x7fff, length: binary.BigEndian.Uint16(body[off+2:])}
			off += 4
			if ie&0x8000 != 0 {
				f.pen = binary.BigEndian.Uint32(body[off:])
				off += 4
			}
			out[id] = append(out[id], f)
		}
	}
	return out
}

func ipfixReadMessages(t *testing.T, c net.Conn, n int) [][]byte {
	t.Helper()
	var out [][]byte
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for len(out) < n {
		hdr := make([]byte, 4)
		if _, err := io.ReadFull(c, hdr); err != nil {
			t.Fatalf("reading header: %v", err)
		}
		l := int(binary.BigEndian.Uint16(hdr[2:]))
		rest := make([]byte, l-4)
		if _, err := io.ReadFull(c, rest); err != nil {
			t.Fatalf("reading body: %v", err)
		}
		out = append(out, append(hdr, rest...))
	}
	return out
}

func TestIPFIX_TCPSendsTemplateThenDataRecords(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	got := make(chan [][]byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		got <- ipfixReadMessages(t, c, 1)
	}()
	s := NewIPFIXSink(IPFIXConfig{Network: "tcp", Addr: ln.Addr().String(), Enterprise: 32473, Domain: 7, Now: func() time.Time { return t0 }})
	yes := true
	row := exportRows(1)[0]
	row.Initiator = InitiatorVM
	row.ServicePort = 443
	row.Proto = 6
	row.BytesOut, row.BytesIn, row.PacketsOut, row.PacketsIn = 1000, 2000, 10, 20
	if err := s.Deliver(context.Background(), []ExportRow{{Row: row, Rule: "app/web", Allowed: &yes}}); err != nil {
		t.Fatal(err)
	}
	m := parseIPFIX(t, (<-got)[0])
	if m.version != 10 || m.domain != 7 || m.exportTime != uint32(t0.Unix()) || m.seq != 0 {
		t.Fatalf("header = %+v", m)
	}
	if len(m.sets) != 2 || m.sets[0].id != 2 || m.sets[1].id < 256 {
		t.Fatalf("sets = %+v", m.sets)
	}
	tpl := parseTemplates(t, m.sets[0].body)
	fields := tpl[m.sets[1].id]
	if len(fields) == 0 {
		t.Fatalf("data set %d has no template: %v", m.sets[1].id, tpl)
	}
	// The data set holds two records, one for each direction.
	body := m.sets[1].body
	off, records := 0, 0
	var firstRule string
	for off < len(body) && len(body)-off >= 20 {
		for _, f := range fields {
			l := int(f.length)
			if f.length == 65535 {
				l = int(body[off])
				off++
				if f.pen == 32473 && f.ie == 1 && records == 0 {
					firstRule = string(body[off : off+l])
				}
			}
			off += l
		}
		records++
	}
	if records != 2 || firstRule != "app/web" {
		t.Errorf("records = %d rule = %q", records, firstRule)
	}
	want := map[uint16]bool{152: false, 153: false, 8: false, 12: false, 7: false, 11: false, 4: false, 1: false, 2: false}
	for _, f := range fields {
		if f.pen == 0 {
			delete(want, f.ie)
		}
	}
	if len(want) != 0 {
		t.Errorf("template misses IANA elements %v", want)
	}
}

func TestIPFIX_UDPRepeatsTheTemplateAndCountsRecords(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	s := NewIPFIXSink(IPFIXConfig{Network: "udp", Addr: pc.LocalAddr().String(), Enterprise: 32473, Now: func() time.Time { return t0 }})
	rows := []ExportRow{{Row: exportRows(1)[0]}}
	for i := 0; i < 2; i++ {
		if err := s.Deliver(context.Background(), rows); err != nil {
			t.Fatal(err)
		}
	}
	var seqs []uint32
	buf := make([]byte, 65535)
	for i := 0; i < 2; i++ {
		_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		m := parseIPFIX(t, append([]byte(nil), buf[:n]...))
		if m.sets[0].id != 2 {
			t.Errorf("message %d has no template set", i)
		}
		seqs = append(seqs, m.seq)
	}
	// Two data records per row (one per direction); templates do not count.
	if seqs[0] != 0 || seqs[1] != 2 {
		t.Errorf("sequence numbers = %v, want [0 2]", seqs)
	}
}

func TestIPFIX_UDPMessagesStayUnderTheSafeSize(t *testing.T) {
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	defer func() { _ = pc.Close() }()
	s := NewIPFIXSink(IPFIXConfig{Network: "udp", Addr: pc.LocalAddr().String(), Enterprise: 32473, Now: func() time.Time { return t0 }})
	rows := make([]ExportRow, 100)
	for i := range rows {
		rows[i] = ExportRow{Row: exportRows(1)[0], Rule: "some-policy/some-rule-name"}
	}
	if err := s.Deliver(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	total, buf := 0, make([]byte, 65535)
	for total < 200 {
		_ = pc.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			break
		}
		if n > 1400 {
			t.Fatalf("datagram of %d bytes, want at most 1400", n)
		}
		m := parseIPFIX(t, append([]byte(nil), buf[:n]...))
		for _, set := range m.sets {
			if set.id >= 256 {
				total++
			}
		}
	}
	if total < 2 {
		t.Errorf("only %d data sets arrived", total)
	}
}

func TestIPFIX_IPv6RowsUseTheirOwnTemplate(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = ln.Close() }()
	got := make(chan [][]byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		got <- ipfixReadMessages(t, c, 1)
	}()
	s := NewIPFIXSink(IPFIXConfig{Network: "tcp", Addr: ln.Addr().String(), Enterprise: 32473, Now: func() time.Time { return t0 }})
	row := exportRows(1)[0]
	row.VMAddr = mustAddr("fd00::5")
	row.Peer = mustAddr("fd00::9")
	if err := s.Deliver(context.Background(), []ExportRow{{Row: row}}); err != nil {
		t.Fatal(err)
	}
	m := parseIPFIX(t, (<-got)[0])
	tpl := parseTemplates(t, m.sets[0].body)
	var v6 bool
	for _, f := range tpl[m.sets[1].id] {
		if f.pen == 0 && f.ie == 27 {
			v6 = true
		}
	}
	if !v6 {
		t.Errorf("no sourceIPv6Address in the template: %v", tpl)
	}
}
