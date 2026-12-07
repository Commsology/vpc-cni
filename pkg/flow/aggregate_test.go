package flow

import (
	"net/netip"
	"testing"
	"time"
)

func testRow(min time.Time, port uint16, bytesOut uint64) Row {
	return Row{
		Minute:      min,
		VM:          VMRef{Namespace: "ns", Name: "tf-d", Network: "ns/net"},
		Peer:        netip.MustParseAddr("10.0.0.9"),
		ServicePort: 443,
		Proto:       6,
		Initiator:   InitiatorVM,
		BytesOut:    bytesOut,
		PacketsOut:  1,
		ClientPort:  port,
		Node:        "w1",
	}
}

func TestAggregator_SumsPerMinuteAndCountsClientPorts(t *testing.T) {
	min := time.Date(2026, 10, 29, 10, 5, 0, 0, time.UTC)
	a := NewAggregator()
	a.Add([]Row{testRow(min, 1, 100), testRow(min, 2, 200), testRow(min, 2, 50)})

	got := a.Flush(min.Add(time.Minute))
	if len(got) != 1 {
		t.Fatalf("want 1 row, got %d", len(got))
	}
	if got[0].Conns != 2 {
		t.Errorf("Conns = %d, want 2", got[0].Conns)
	}
	if got[0].BytesOut != 350 || got[0].PacketsOut != 3 {
		t.Errorf("bytes/packets = %d/%d, want 350/3", got[0].BytesOut, got[0].PacketsOut)
	}
}

func TestAggregator_FlushOnlyClosedMinutes(t *testing.T) {
	m1 := time.Date(2026, 10, 29, 10, 5, 0, 0, time.UTC)
	m2 := m1.Add(time.Minute)
	a := NewAggregator()
	a.Add([]Row{testRow(m1, 1, 10), testRow(m2, 1, 20)})

	if live := a.Live(m1); len(live) != 2 {
		t.Fatalf("Live before flush = %d rows, want 2", len(live))
	}
	got := a.Flush(m2) // m1 is closed, m2 is still open
	if len(got) != 1 || !got[0].Minute.Equal(m1) {
		t.Fatalf("Flush returned %+v, want only minute %v", got, m1)
	}
	if again := a.Flush(m2); len(again) != 0 {
		t.Errorf("second Flush returned %d rows, want 0", len(again))
	}
	live := a.Live(m1)
	if len(live) != 1 || !live[0].Minute.Equal(m2) {
		t.Errorf("Live after flush = %+v, want only minute %v", live, m2)
	}
	if live := a.Live(m2.Add(time.Minute)); len(live) != 0 {
		t.Errorf("Live(since after m2) = %d rows, want 0", len(live))
	}
}

// A VM with two addresses on one network has a line per address: Top keys
// conversations by the VM's own address.
func TestAggregator_KeysByVMAddress(t *testing.T) {
	min := time.Date(2026, 10, 29, 10, 5, 0, 0, time.UTC)
	r1, r2 := testRow(min, 1, 100), testRow(min, 1, 200)
	r1.VMAddr, r2.VMAddr = netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2")
	a := NewAggregator()
	a.Add([]Row{r1, r2})
	if got := a.Flush(min.Add(time.Minute)); len(got) != 2 {
		t.Fatalf("want a row per VM address, got %+v", got)
	}
}
