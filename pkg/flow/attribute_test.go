package flow

import (
	"net/netip"
	"testing"
	"time"
)

var (
	refA = VMRef{"ns", "tf-a", "ns/ln", false}
	refB = VMRef{"ns", "tf-b", "ns/ln", false}
	refD = VMRef{"ns", "tf-d", "ns/ln", false}
)

func observe(x *VMIndex, ref VMRef, node, ip string, at time.Time) {
	x.Observe(VMISnapshot{
		VMRef:      VMRef{Namespace: ref.Namespace, Name: ref.Name},
		Node:       node,
		Interfaces: []VMIInterface{{Network: ref.Network, Addrs: []netip.Addr{addr(ip)}}},
		At:         at,
	})
}

func testIndex() *VMIndex {
	x := NewVMIndex()
	observe(x, refA, "n2", "10.250.3.10", t0)
	observe(x, refB, "n1", "10.250.3.11", t0)
	observe(x, refD, "n1", "10.250.3.12", t0)
	return x
}

func rec(node, src string, sp uint16, dst string, dp uint16, proto uint8, at time.Time) Record {
	return Record{Node: node, End: at, Src: addr(src), SrcPort: sp, Dst: addr(dst), DstPort: dp, Proto: proto, Bytes: 1000, Packets: 10}
}

func TestAttribute_SameWorkerVMtoVMCountedOnce(t *testing.T) {
	x := testIndex()
	rows := rowsOf(rec("n1", "10.250.3.12", 53054, "10.250.3.11", 8080, 6, t0.Add(time.Minute+5*time.Second)), x)
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	for _, r := range rows {
		want := map[VMRef]string{refD: "10.250.3.12", refB: "10.250.3.11"}[r.VM]
		if r.VMAddr != addr(want) {
			t.Errorf("%s VMAddr = %v, want %s", r.VM.Name, r.VMAddr, want)
		}
	}
	var d, b Row
	for _, r := range rows {
		switch r.VM {
		case refD:
			d = r
		case refB:
			b = r
		}
	}
	if d.Initiator != "vm" || d.BytesOut != 1000 || d.BytesIn != 0 || d.PacketsOut != 10 {
		t.Fatalf("tf-d row: %+v", d)
	}
	if b.Initiator != "peer" || b.BytesIn != 1000 || b.BytesOut != 0 || b.PacketsIn != 10 {
		t.Fatalf("tf-b row: %+v", b)
	}
	if d.ServicePort != 8080 || b.ServicePort != 8080 || d.Node != "n1" || b.Node != "n1" {
		t.Fatalf("port/node: %+v %+v", d, b)
	}
	if d.PeerVM == nil || *d.PeerVM != refB || b.PeerVM == nil || *b.PeerVM != refD {
		t.Fatalf("peer VMs: %+v %+v", d.PeerVM, b.PeerVM)
	}
	if d.Peer != addr("10.250.3.11") || b.Peer != addr("10.250.3.12") {
		t.Fatalf("peers: %v %v", d.Peer, b.Peer)
	}
	if !d.Minute.Equal(t0.Add(time.Minute)) {
		t.Fatalf("minute: %v", d.Minute)
	}
}

func TestAttribute_AcrossWorkersOnlySourceNode(t *testing.T) {
	x := testIndex()
	at := t0.Add(time.Minute)
	rows := rowsOf(rec("n2", "10.250.3.10", 40000, "10.250.3.11", 8080, 6, at), x)
	if len(rows) != 2 {
		t.Fatalf("source node copy: want 2 rows, got %d", len(rows))
	}
	if rows := rowsOf(rec("n1", "10.250.3.10", 40000, "10.250.3.11", 8080, 6, at), x); rows != nil {
		t.Fatalf("destination node copy should be dropped: %+v", rows)
	}
}

func TestAttribute_InternetToVMCountedAtDestNode(t *testing.T) {
	x := testIndex()
	rows := rowsOf(rec("n1", "198.51.100.73", 55984, "10.250.3.11", 8080, 6, t0.Add(time.Minute)), x)
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	r := rows[0]
	if r.VM != refB || r.PeerVM != nil || r.Initiator != "peer" || r.BytesIn != 1000 || r.Peer != addr("198.51.100.73") {
		t.Fatalf("row: %+v", r)
	}
}

func TestAttribute_ReplyRecordJoinsSameConversation(t *testing.T) {
	x := testIndex()
	rows := rowsOf(rec("n1", "10.250.3.11", 8080, "198.51.100.73", 55984, 6, t0.Add(time.Minute)), x)
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	r := rows[0]
	if r.VM != refB || r.ServicePort != 8080 || r.Initiator != "peer" || r.BytesOut != 1000 || r.BytesIn != 0 {
		t.Fatalf("row: %+v", r)
	}
}

func TestAttribute_NeitherEndManagedDropped(t *testing.T) {
	x := testIndex()
	if rows := rowsOf(rec("n1", "10.250.0.40", 40000, "1.1.1.1", 443, 6, t0.Add(time.Minute)), x); rows != nil {
		t.Fatalf("want nil, got %+v", rows)
	}
}

func TestAttribute_ICMPServicePortZero(t *testing.T) {
	x := testIndex()
	rows := rowsOf(rec("n1", "10.250.3.12", 0, "10.250.3.11", 0, 1, t0.Add(time.Minute)), x)
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	for _, r := range rows {
		if r.ServicePort != 0 || r.Proto != 1 {
			t.Fatalf("row: %+v", r)
		}
	}
}

func TestAttribute_LiveMigrationCountsBothNodesOnce(t *testing.T) {
	x := testIndex()
	mv := t0.Add(time.Hour)
	observe(x, refB, "n3", "10.250.3.11", mv)

	before := rec("n1", "198.51.100.73", 55984, "10.250.3.11", 8080, 6, mv.Add(-10*time.Second))
	after := rec("n3", "198.51.100.73", 55984, "10.250.3.11", 8080, 6, mv.Add(10*time.Second))
	late := rec("n1", "198.51.100.73", 55984, "10.250.3.11", 8080, 6, mv.Add(90*time.Second))

	if rows := rowsOf(before, x); len(rows) != 1 || rows[0].Node != "n1" {
		t.Fatalf("before: %+v", rows)
	}
	if rows := rowsOf(after, x); len(rows) != 1 || rows[0].Node != "n3" {
		t.Fatalf("after: %+v", rows)
	}
	if rows := rowsOf(late, x); rows != nil {
		t.Fatalf("late copy from old node should be dropped: %+v", rows)
	}
}

func TestAttribute_SetsClientPort(t *testing.T) {
	x := testIndex()
	rows := rowsOf(rec("n1", "10.250.3.12", 53054, "10.250.3.11", 8080, 6, t0.Add(time.Minute)), x)
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	for _, r := range rows {
		if r.ClientPort != 53054 || r.Conns != 0 {
			t.Fatalf("row: %+v", r)
		}
	}
	reply := rowsOf(rec("n1", "10.250.3.11", 8080, "198.51.100.73", 55984, 6, t0.Add(time.Minute)), x)
	if len(reply) != 1 || reply[0].ClientPort != 55984 {
		t.Fatalf("reply: %+v", reply)
	}
}

// rowsOf is Attribute's rows, for tests that never see an ambiguous address.
func rowsOf(r Record, x *VMIndex) []Row {
	rows, _ := Attribute(r, x)
	return rows
}

// twoNetworks puts 10.0.0.5 on two networks: VM first on n1 (netA) and VM
// second on n2 (netB). Peer 10.0.0.9 is on netA, on n3.
func twoNetworks() *VMIndex {
	x := NewVMIndex()
	observe(x, VMRef{"ns", "first", "ns/netA", false}, "n1", "10.0.0.5", t0)
	observe(x, VMRef{"ns", "second", "ns/netB", false}, "n2", "10.0.0.5", t0)
	return x
}

// Ruling 23: the record's node chooses which VM held the address.
func TestAttribute_SameAddressTwoNetworksNodeChooses(t *testing.T) {
	x := twoNetworks()
	at := t0.Add(time.Minute)
	for node, want := range map[string]string{"n1": "first", "n2": "second"} {
		rows, amb := Attribute(rec(node, "10.0.0.5", 40000, "1.1.1.1", 443, 6, at), x)
		if amb || len(rows) != 1 || rows[0].VM.Name != want {
			t.Fatalf("record on %s: rows %+v ambiguous %v, want one row for %s", node, rows, amb, want)
		}
	}
}

// Ruling 23: two holders on the record's node cannot be told apart, so the
// record is dropped and said to be ambiguous.
func TestAttribute_SameAddressSameNodeAmbiguous(t *testing.T) {
	x := NewVMIndex()
	observe(x, VMRef{"ns", "first", "ns/netA", false}, "n1", "10.0.0.5", t0)
	observe(x, VMRef{"ns", "second", "ns/netB", false}, "n1", "10.0.0.5", t0)
	rows, amb := Attribute(rec("n1", "10.0.0.5", 40000, "1.1.1.1", 443, 6, t0.Add(time.Minute)), x)
	if !amb || rows != nil {
		t.Fatalf("rows %+v ambiguous %v, want none and ambiguous", rows, amb)
	}
}

// The far end of a record runs on another node, so the node cannot choose it:
// the holder on the counted end's network is taken.
func TestAttribute_PeerWithTwoHoldersTakesSameNetwork(t *testing.T) {
	x := twoNetworks()
	observe(x, VMRef{"ns", "peer", "ns/netA", false}, "n3", "10.0.0.9", t0)
	rows, amb := Attribute(rec("n3", "10.0.0.9", 40000, "10.0.0.5", 8080, 6, t0.Add(time.Minute)), x)
	if amb || len(rows) != 2 {
		t.Fatalf("rows %+v ambiguous %v, want 2 rows", rows, amb)
	}
	for _, r := range rows {
		switch r.VM.Name {
		case "peer":
			if r.PeerVM == nil || r.PeerVM.Name != "first" {
				t.Fatalf("peer row names %+v, want first", r.PeerVM)
			}
		case "first":
		default:
			t.Fatalf("row for %s, want first or peer", r.VM.Name)
		}
	}
}

// The far end with two holders, neither on the counted end's network, is
// ambiguous.
func TestAttribute_PeerWithTwoHoldersOtherNetworksAmbiguous(t *testing.T) {
	x := twoNetworks()
	observe(x, VMRef{"ns", "peer", "ns/netC", false}, "n3", "10.0.0.9", t0)
	rows, amb := Attribute(rec("n3", "10.0.0.9", 40000, "10.0.0.5", 8080, 6, t0.Add(time.Minute)), x)
	if !amb || rows != nil {
		t.Fatalf("rows %+v ambiguous %v, want none and ambiguous", rows, amb)
	}
}

// Spec decision 5: the agent's interface name is kept with the row as evidence.
func TestAttribute_KeepsFirstInterface(t *testing.T) {
	x := testIndex()
	r := rec("n1", "198.51.100.73", 55984, "10.250.3.11", 8080, 6, t0.Add(time.Minute))
	r.Interfaces = []string{"ens1f0", "br-ex"}
	rows := rowsOf(r, x)
	if len(rows) != 1 || rows[0].Iface != "ens1f0" {
		t.Fatalf("rows %+v, want iface ens1f0", rows)
	}
}

// Sequential holders of one address on one node are not ambiguous: the span
// covering the record's time chooses, even inside the migration slack.
func TestAttribute_SequentialHoldersSameNodeNotAmbiguous(t *testing.T) {
	x := NewVMIndex()
	observe(x, VMRef{"ns", "first", "ns/netA", false}, "n1", "10.0.0.5", t0)
	x.Forget("ns", "first", t0.Add(time.Hour))
	observe(x, VMRef{"ns", "second", "ns/netA", false}, "n1", "10.0.0.5", t0.Add(time.Hour))
	for at, want := range map[time.Time]string{
		t0.Add(time.Hour - 10*time.Second): "first",
		t0.Add(time.Hour + 10*time.Second): "second",
	} {
		rows, amb := Attribute(rec("n1", "10.0.0.5", 40000, "1.1.1.1", 443, 6, at), x)
		if amb || len(rows) != 1 || rows[0].VM.Name != want {
			t.Fatalf("at %s: rows %+v ambiguous %v, want one row for %s", at, rows, amb, want)
		}
	}
}

// The same VM first seen without and then with the VVM flag is one VM.
func TestAttribute_VVMFlagFlipNotAmbiguous(t *testing.T) {
	x := NewVMIndex()
	snap := func(vvm bool, at time.Time) VMISnapshot {
		return VMISnapshot{
			VMRef:      VMRef{Namespace: "ns", Name: "vm", VVM: vvm},
			Node:       "n1",
			Interfaces: []VMIInterface{{Network: "ns/netA", Addrs: []netip.Addr{addr("10.0.0.5")}}},
			At:         at,
		}
	}
	x.Observe(snap(false, t0))
	x.Observe(snap(true, t0.Add(time.Hour)))
	for at, vvm := range map[time.Time]bool{
		t0.Add(time.Hour - 10*time.Second): false,
		t0.Add(time.Hour + 10*time.Second): true,
	} {
		rows, amb := Attribute(rec("n1", "10.0.0.5", 40000, "1.1.1.1", 443, 6, at), x)
		if amb || len(rows) != 1 || rows[0].VM.VVM != vvm {
			t.Fatalf("at %s: rows %+v ambiguous %v, want one row with VVM %v", at, rows, amb, vvm)
		}
	}
}
