package flow

import (
	"net/netip"
	"sort"
	"sync"
	"time"
)

// aggKey is what makes two rows the same line: the minute, the VM and its
// address, the conversation and who started it.
type aggKey struct {
	minute      time.Time
	vm          VMRef
	vmAddr      netip.Addr
	peer        netip.Addr
	peerVM      VMRef
	hasPeerVM   bool
	servicePort uint16
	proto       uint8
	initiator   Initiator
}

type aggEntry struct {
	row   Row
	ports map[uint16]struct{}
}

// Aggregator sums rows per minute and counts the distinct client ports behind
// each line. It is safe for concurrent use.
type Aggregator struct {
	mu      sync.Mutex
	entries map[aggKey]*aggEntry
}

// NewAggregator returns an empty Aggregator.
func NewAggregator() *Aggregator {
	return &Aggregator{entries: map[aggKey]*aggEntry{}}
}

// Add sums rows into their minute. Conns on the input is ignored; the
// aggregator derives it from ClientPort.
func (a *Aggregator) Add(rows []Row) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range rows {
		r.Minute = r.Minute.UTC().Truncate(time.Minute)
		k := aggKey{
			minute: r.Minute, vm: r.VM, vmAddr: r.VMAddr, peer: r.Peer,
			servicePort: r.ServicePort, proto: r.Proto, initiator: r.Initiator,
		}
		if r.PeerVM != nil {
			k.peerVM, k.hasPeerVM = *r.PeerVM, true
		}
		e, ok := a.entries[k]
		if !ok {
			r.Conns = 0
			e = &aggEntry{row: r, ports: map[uint16]struct{}{}}
			e.row.BytesOut, e.row.BytesIn, e.row.PacketsOut, e.row.PacketsIn = 0, 0, 0, 0
			a.entries[k] = e
		}
		e.row.BytesOut += r.BytesOut
		e.row.BytesIn += r.BytesIn
		e.row.PacketsOut += r.PacketsOut
		e.row.PacketsIn += r.PacketsIn
		e.row.Node = r.Node
		e.ports[r.ClientPort] = struct{}{}
	}
}

// Flush returns the rows of every minute before the given time and removes
// them. Rows still in an open minute stay.
func (a *Aggregator) Flush(before time.Time) []Row {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Row
	for k, e := range a.entries {
		if k.minute.Before(before) {
			out = append(out, finish(e))
			delete(a.entries, k)
		}
	}
	sortRows(out)
	return out
}

// Live returns the rows of every minute at or after since, without removing
// them.
func (a *Aggregator) Live(since time.Time) []Row {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Row
	for k, e := range a.entries {
		if !k.minute.Before(since) {
			out = append(out, finish(e))
		}
	}
	sortRows(out)
	return out
}

func finish(e *aggEntry) Row {
	r := e.row
	r.Conns = uint64(len(e.ports))
	if r.PeerVM != nil {
		p := *r.PeerVM
		r.PeerVM = &p
	}
	return r
}

func sortRows(rows []Row) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if !a.Minute.Equal(b.Minute) {
			return a.Minute.Before(b.Minute)
		}
		if a.VM != b.VM {
			return vmLess(a.VM, b.VM)
		}
		if c := a.Peer.Compare(b.Peer); c != 0 {
			return c < 0
		}
		if a.ServicePort != b.ServicePort {
			return a.ServicePort < b.ServicePort
		}
		if a.Proto != b.Proto {
			return a.Proto < b.Proto
		}
		return a.Initiator < b.Initiator
	})
}

func vmLess(a, b VMRef) bool {
	if a.Namespace != b.Namespace {
		return a.Namespace < b.Namespace
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	return a.Network < b.Network
}

// newConversationKey orders the two addresses so that A < B.
func newConversationKey(x, y netip.Addr, servicePort uint16, proto uint8) ConversationKey {
	if y.Compare(x) < 0 {
		x, y = y, x
	}
	return ConversationKey{A: x, B: y, ServicePort: servicePort, Proto: proto}
}
