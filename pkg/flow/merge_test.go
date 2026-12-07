package flow

import (
	"net/netip"
	"testing"
	"time"
)

func TestSumVM_AddsStoredAndLiveRows(t *testing.T) {
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	stored := storeRow(m, "tf-d", "192.0.2.7", 80, 100, 10)
	stored.Conns = 2
	live1 := storeRow(m.Add(3*time.Minute), "tf-d", "192.0.2.7", 80, 5, 1)
	live1.Conns = 1
	live1.Node = "w9"
	other := storeRow(m.Add(3*time.Minute), "tf-d", "192.0.2.8", 80, 7, 0)

	got := SumVM([]Row{stored}, []Row{live1, other})
	if len(got) != 2 {
		t.Fatalf("want 2 rows, got %d: %+v", len(got), got)
	}
	var sum Row
	for _, r := range got {
		if r.Peer == netip.MustParseAddr("192.0.2.7") {
			sum = r
		}
	}
	if sum.BytesOut != 105 || sum.BytesIn != 11 || sum.Conns != 3 {
		t.Errorf("summed = out %d in %d conns %d, want 105/11/3", sum.BytesOut, sum.BytesIn, sum.Conns)
	}
	if !sum.Minute.Equal(m) {
		t.Errorf("Minute = %v, want the first minute %v", sum.Minute, m)
	}
}

func TestMergeTop_LiveRowsJoinStoredTalkers(t *testing.T) {
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	d := VMRef{Namespace: "ns", Name: "tf-d", Network: "ns/net"}
	b := VMRef{Namespace: "ns", Name: "tf-b", Network: "ns/net"}
	dAddr, bAddr := netip.MustParseAddr("10.0.0.4"), netip.MustParseAddr("10.0.0.2")
	key := ConversationKey{A: bAddr, B: dAddr, ServicePort: 443, Proto: 6}
	stored := []Talker{
		{Key: key, AVM: &b, BVM: &d, Bytes: 1000, Packets: 10, Conns: 1},
		{Key: ConversationKey{A: dAddr, B: netip.MustParseAddr("192.0.2.9"), ServicePort: 80, Proto: 6}, AVM: &d, Bytes: 1500},
	}
	// One more minute of the same VM-to-VM conversation, both mirrored views.
	dView := Row{Minute: m, VM: d, VMAddr: dAddr, Peer: bAddr, PeerVM: &b, ServicePort: 443, Proto: 6,
		Initiator: InitiatorVM, BytesOut: 100, PacketsOut: 1, BytesIn: 900, PacketsIn: 9, Conns: 1}
	bView := Row{Minute: m, VM: b, VMAddr: bAddr, Peer: dAddr, PeerVM: &d, ServicePort: 443, Proto: 6,
		Initiator: InitiatorPeer, BytesOut: 900, PacketsOut: 9, BytesIn: 100, PacketsIn: 1, Conns: 1}
	// A conversation only seen live.
	ext := storeRow(m, "tf-d", "192.0.2.7", 80, 400, 0)
	ext.VMAddr = dAddr

	got := MergeTop(stored, []Row{dView, bView, ext}, 2)
	if len(got) != 2 {
		t.Fatalf("want 2 talkers (limit), got %d: %+v", len(got), got)
	}
	if got[0].Key != key || got[0].Bytes != 2000 || got[0].Packets != 20 || got[0].Conns != 2 {
		t.Errorf("first = %+v, want the VM-to-VM conversation with 2000 bytes, 20 packets, 2 conns", got[0])
	}
	if got[0].AVM == nil || got[0].AVM.Name != "tf-b" || got[0].BVM == nil || got[0].BVM.Name != "tf-d" {
		t.Errorf("AVM/BVM = %+v / %+v", got[0].AVM, got[0].BVM)
	}
	if got[1].Bytes != 1500 {
		t.Errorf("second = %+v, want the 1500-byte stored talker", got[1])
	}
}

// Ruling 26: a talker names its server, the end that owns the service port,
// so the console can put it under "To". ICMP has none.
func TestMergeTop_NamesTheServer(t *testing.T) {
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	vmAddr, peer := netip.MustParseAddr("10.0.0.9"), netip.MustParseAddr("10.0.0.1")
	// The VM at the higher address is the client of the peer's port 443.
	client := Row{Minute: m, VM: VMRef{"ns", "c", "ns/net", false}, VMAddr: vmAddr, Peer: peer,
		ServicePort: 443, Proto: 6, Initiator: InitiatorVM, BytesOut: 10}
	// The VM at the higher address serves port 22 to the peer.
	server := client
	server.ServicePort, server.Initiator = 22, InitiatorPeer
	icmp := client
	icmp.ServicePort, icmp.Proto = 0, 1
	got := MergeTop(nil, []Row{client, server, icmp}, 0)
	byPort := map[uint16]Talker{}
	for _, tk := range got {
		byPort[tk.Key.ServicePort] = tk
	}
	if s := byPort[443].Server; s != peer {
		t.Errorf("443: server = %v, want the peer %v", s, peer)
	}
	if s := byPort[22].Server; s != vmAddr {
		t.Errorf("22: server = %v, want the VM %v", s, vmAddr)
	}
	if s := byPort[0].Server; s.IsValid() {
		t.Errorf("ICMP: server = %v, want none", s)
	}
	// It survives the store's sum and the merge of stored talkers.
	again := MergeTop(got, nil, 0)
	for _, tk := range again {
		if tk.Server != byPort[tk.Key.ServicePort].Server {
			t.Errorf("after merge, port %d: server %v, want %v", tk.Key.ServicePort, tk.Server, byPort[tk.Key.ServicePort].Server)
		}
	}
}
