package flow

import (
	"net/netip"
	"testing"
	"time"
)

func addr(s string) netip.Addr { return netip.MustParseAddr(s) }

func TestIndex_TwoInterfacesOneVM(t *testing.T) {
	x := NewVMIndex()
	x.Observe(VMISnapshot{
		VMRef: VMRef{Namespace: "ns", Name: "vm1"},
		Node:  "n1",
		Interfaces: []VMIInterface{
			{Network: "ns/ln", Addrs: []netip.Addr{addr("10.250.3.11")}},
			{Network: "ns/l2", Addrs: []netip.Addr{addr("10.254.51.10")}},
		},
		At: t0,
	})
	at := t0.Add(time.Minute)
	if h := one(t, x, addr("10.250.3.11"), at); h.Node != "n1" || h.Ref != (VMRef{"ns", "vm1", "ns/ln", false}) {
		t.Fatalf("localnet lookup: %+v", h)
	}
	if h := one(t, x, addr("10.254.51.10"), at); h.Ref != (VMRef{"ns", "vm1", "ns/l2", false}) {
		t.Fatalf("layer2 lookup: %+v", h)
	}
}

func TestIndex_ForgetKeepsPast(t *testing.T) {
	x := NewVMIndex()
	x.Observe(VMISnapshot{
		VMRef:      VMRef{Namespace: "ns", Name: "vm1"},
		Node:       "n1",
		Interfaces: []VMIInterface{{Network: "ns/ln", Addrs: []netip.Addr{addr("10.250.3.11")}}},
		At:         t0,
	})
	x.Forget("ns", "vm1", t0.Add(10*time.Minute))
	if len(x.Lookup(addr("10.250.3.11"), t0.Add(5*time.Minute))) != 1 {
		t.Fatal("past lookup should still find the VM")
	}
	if len(x.Lookup(addr("10.250.3.11"), t0.Add(11*time.Minute))) != 0 {
		t.Fatal("lookup after forget should not find the VM")
	}
}

// one returns the only live holder of a, failing the test otherwise.
func one(t *testing.T, x *VMIndex, a netip.Addr, at time.Time) Holder {
	t.Helper()
	h := x.Lookup(a, at)
	if len(h) != 1 {
		t.Fatalf("%v at %v: want one holder, got %+v", a, at, h)
	}
	return h[0]
}

// Ruling 23: the same address on two networks is two live holders. A second
// VM on another network no longer closes the first.
func TestIndex_SameAddressTwoNetworksBothLive(t *testing.T) {
	x := NewVMIndex()
	a := addr("10.0.0.5")
	x.Observe(VMISnapshot{
		VMRef:      VMRef{Namespace: "ns", Name: "first"},
		Node:       "n1",
		Interfaces: []VMIInterface{{Network: "ns/netA", Addrs: []netip.Addr{a}}},
		At:         t0,
	})
	x.Observe(VMISnapshot{
		VMRef:      VMRef{Namespace: "ns", Name: "second"},
		Node:       "n2",
		Interfaces: []VMIInterface{{Network: "ns/netB", Addrs: []netip.Addr{a}}},
		At:         t0.Add(time.Hour),
	})
	got := x.Lookup(a, t0.Add(2*time.Hour))
	want := []Holder{
		{Ref: VMRef{"ns", "first", "ns/netA", false}, Node: "n1"},
		{Ref: VMRef{"ns", "second", "ns/netB", false}, Node: "n2"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("holders = %+v, want %+v", got, want)
	}
	if h := one(t, x, a, t0.Add(30*time.Minute)); h.Ref.Name != "first" {
		t.Fatalf("earlier: %+v", h)
	}
}

// On one network an address has one holder: a new VM takes it over.
func TestIndex_SameAddressSameNetworkNewHolderClosesOld(t *testing.T) {
	x := NewVMIndex()
	a := addr("10.0.0.5")
	observe(x, VMRef{"ns", "first", "ns/netA", false}, "n1", "10.0.0.5", t0)
	observe(x, VMRef{"ns", "second", "ns/netA", false}, "n2", "10.0.0.5", t0.Add(time.Hour))
	if h := one(t, x, a, t0.Add(2*time.Hour)); h.Ref.Name != "second" || h.Node != "n2" {
		t.Fatalf("latest: %+v", h)
	}
	if h := one(t, x, a, t0.Add(30*time.Minute)); h.Ref.Name != "first" || h.Node != "n1" {
		t.Fatalf("earlier: %+v", h)
	}
}

// A VM's nodes are kept even when it has no address, so gaps can be shown for
// the nodes that ran it.
func TestIndex_VMNodes(t *testing.T) {
	x := NewVMIndex()
	x.Observe(VMISnapshot{VMRef: VMRef{Namespace: "ns", Name: "vm1"}, Node: "n1", At: t0})
	x.Observe(VMISnapshot{VMRef: VMRef{Namespace: "ns", Name: "vm1"}, Node: "n2", At: t0.Add(time.Hour)})
	nodes := x.VMNodes("ns", "vm1", t0.Add(2*time.Hour), t0.Add(3*time.Hour))
	if len(nodes) != 1 || nodes[0] != "n2" {
		t.Fatalf("later window: %v", nodes)
	}
	nodes = x.VMNodes("ns", "vm1", t0, t0.Add(3*time.Hour))
	if len(nodes) != 2 || nodes[0] != "n1" || nodes[1] != "n2" {
		t.Fatalf("whole window: %v", nodes)
	}
	x.Forget("ns", "vm1", t0.Add(4*time.Hour))
	if nodes := x.VMNodes("ns", "vm1", t0.Add(5*time.Hour), t0.Add(6*time.Hour)); len(nodes) != 0 {
		t.Fatalf("after forget: %v", nodes)
	}
	if nodes := x.VMNodes("ns", "never", t0, t0.Add(time.Hour)); nodes != nil {
		t.Fatalf("unknown VM: %v", nodes)
	}
}

// The VPCVirtualMachine flag is kept on the VM's name, so a peer link can go
// to the right page without looking the VM up again.
func TestIndex_KeepsVVMFlag(t *testing.T) {
	x := NewVMIndex()
	x.Observe(VMISnapshot{
		VMRef:      VMRef{Namespace: "ns", Name: "vm1", VVM: true},
		Node:       "n1",
		Interfaces: []VMIInterface{{Network: "ns/ln", Addrs: []netip.Addr{addr("10.0.0.5")}}},
		At:         t0,
	})
	if h := one(t, x, addr("10.0.0.5"), t0); !h.Ref.VVM {
		t.Fatalf("holder = %+v, want the vvm flag", h)
	}
}
