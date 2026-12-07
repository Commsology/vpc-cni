package flow

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func listenLines(t *testing.T, network string) (addr string, lines chan string) {
	t.Helper()
	lines = make(chan string, 16)
	if network == "udp" {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pc.Close() })
		go func() {
			buf := make([]byte, 65535)
			for {
				n, _, err := pc.ReadFrom(buf)
				if err != nil {
					return
				}
				lines <- strings.TrimRight(string(buf[:n]), "\n")
			}
		}()
		return pc.LocalAddr().String(), lines
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					lines <- sc.Text()
				}
			}()
		}
	}()
	return ln.Addr().String(), lines
}

func nextLine(t *testing.T, ch chan string) string {
	t.Helper()
	select {
	case l := <-ch:
		return l
	case <-time.After(3 * time.Second):
		t.Fatal("no line arrived")
		return ""
	}
}

func TestLEEF_SendsOneLEEF2LinePerRowOverTCPAndUDP(t *testing.T) {
	for _, network := range []string{"tcp", "udp"} {
		addr, lines := listenLines(t, network)
		s := NewLEEFSink(SyslogConfig{Network: network, Addr: addr, Host: "collector"})
		no := false
		row := exportRows(1)[0]
		row.Initiator = InitiatorVM
		row.ServicePort = 443
		row.BytesOut, row.BytesIn = 100, 200
		if err := s.Deliver(context.Background(), []ExportRow{{Row: row, Rule: "app/web", Allowed: &no}}); err != nil {
			t.Fatalf("%s: %v", network, err)
		}
		line := nextLine(t, lines)
		// RFC 5424 header, then the LEEF 2.0 header with the delimiter declared.
		if !strings.HasPrefix(line, "<") || !strings.Contains(line, " collector ") {
			t.Errorf("%s: no syslog header: %q", network, line)
		}
		i := strings.Index(line, "LEEF:2.0|")
		if i < 0 {
			t.Fatalf("%s: no LEEF header: %q", network, line)
		}
		head := strings.SplitN(line[i:], "|", 7)
		if len(head) != 7 || head[1] != "IBM" || head[5] != "^" {
			t.Fatalf("%s: header = %v", network, head)
		}
		attrs := map[string]string{}
		for _, kv := range strings.Split(head[6], "^") {
			k, v, _ := strings.Cut(kv, "=")
			attrs[k] = v
		}
		want := map[string]string{"src": "10.0.0.5", "dst": "10.0.0.9", "dstPort": "443", "bytesOut": "100", "bytesIn": "200",
			"firewallRule": "app/web", "firewallAllowed": "false", "vmName": "vm", "vmNamespace": "ns"}
		for k, v := range want {
			if attrs[k] != v {
				t.Errorf("%s: %s = %q, want %q (line %q)", network, k, attrs[k], v, line)
			}
		}
	}
}

func TestLEEF_ClientIsTheSourceWhenThePeerStartedIt(t *testing.T) {
	addr, lines := listenLines(t, "tcp")
	s := NewLEEFSink(SyslogConfig{Network: "tcp", Addr: addr, Host: "c"})
	row := exportRows(1)[0]
	row.Initiator = InitiatorPeer
	_ = s.Deliver(context.Background(), []ExportRow{{Row: row}})
	line := nextLine(t, lines)
	if !strings.Contains(line, "src=10.0.0.9^") || !strings.Contains(line, "dst=10.0.0.5^") {
		t.Errorf("line = %q", line)
	}
}

func TestLEEF_ValuesCannotBreakTheLine(t *testing.T) {
	addr, lines := listenLines(t, "tcp")
	s := NewLEEFSink(SyslogConfig{Network: "tcp", Addr: addr, Host: "c"})
	row := exportRows(1)[0]
	row.VM.Name = "a^b=c\nd"
	_ = s.Deliver(context.Background(), []ExportRow{{Row: row, Rule: "p/r^x\r\ny"}})
	line := nextLine(t, lines)
	if strings.Contains(line, "a^b") || strings.Contains(line, "r^x") {
		t.Errorf("delimiter leaked into a value: %q", line)
	}
	select {
	case extra := <-lines:
		t.Errorf("a newline in a value made a second line: %q", extra)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestLEEF_ReportsAnUnreachableCollector(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	s := NewLEEFSink(SyslogConfig{Network: "tcp", Addr: addr, Host: "c"})
	if err := s.Deliver(context.Background(), []ExportRow{{Row: exportRows(1)[0]}}); err == nil {
		t.Error("want a connection error")
	}
}
