package flow

import (
	"net/netip"
	"sort"
)

// The sums below are shared by the store's queries and by the collector, which
// adds the rows still in memory to what the store returns. Every counter is
// additive, so summing already-summed rows or talkers gives the same answer as
// summing the raw rows.

type queryKey struct {
	network     string
	peer        netip.Addr
	peerVM      VMRef
	hasPeerVM   bool
	servicePort uint16
	proto       uint8
	initiator   Initiator
}

// vmSum sums one VM's rows per conversation.
type vmSum map[queryKey]*Row

func (s vmSum) add(r Row) {
	k := queryKey{network: r.VM.Network, peer: r.Peer, servicePort: r.ServicePort, proto: r.Proto, initiator: r.Initiator}
	if r.PeerVM != nil {
		k.peerVM, k.hasPeerVM = *r.PeerVM, true
	}
	cur, ok := s[k]
	if !ok {
		c := r
		s[k] = &c
		return
	}
	if r.Minute.Before(cur.Minute) {
		cur.Minute = r.Minute
	}
	cur.BytesOut += r.BytesOut
	cur.BytesIn += r.BytesIn
	cur.PacketsOut += r.PacketsOut
	cur.PacketsIn += r.PacketsIn
	cur.Conns += r.Conns
	cur.Node = r.Node
}

func (s vmSum) rows() []Row {
	out := make([]Row, 0, len(s))
	for _, r := range s {
		out = append(out, *r)
	}
	sortRows(out)
	return out
}

// SumVM sums one VM's rows per conversation, the way QueryVM does. The input
// may mix rows from QueryVM with per-minute rows from the aggregator.
func SumVM(lists ...[]Row) []Row {
	s := vmSum{}
	for _, l := range lists {
		for _, r := range l {
			s.add(r)
		}
	}
	return s.rows()
}

// talkerSum counts each conversation once, the way Top does.
type talkerSum map[ConversationKey]*Talker

func (s talkerSum) get(key ConversationKey) *Talker {
	t, ok := s[key]
	if !ok {
		t = &Talker{Key: key}
		s[key] = t
	}
	return t
}

// add counts one row. A conversation between two VMs has a mirrored row on
// each side, so only the outbound counters are taken (each record is outbound
// on exactly one side), and Conns comes from the client side's view. A
// conversation with a peer that is not a VM has one row, and both directions
// are taken.
func (s talkerSum) add(r Row) {
	own := r.VMAddr
	key := newConversationKey(own, r.Peer, r.ServicePort, r.Proto)
	t := s.get(key)
	if !t.Server.IsValid() && r.ServicePort != 0 {
		t.Server = r.Peer
		if r.Initiator == InitiatorPeer {
			t.Server = own // the peer started it: the VM serves the port
		}
	}
	vm := r.VM
	if own == key.A {
		t.AVM = &vm
	} else {
		t.BVM = &vm
	}
	if r.PeerVM != nil {
		peer := *r.PeerVM
		if r.Peer == key.A {
			t.AVM = &peer
		} else {
			t.BVM = &peer
		}
		t.Bytes += r.BytesOut
		t.Packets += r.PacketsOut
		if r.Initiator == InitiatorVM {
			t.Conns += r.Conns
		}
		return
	}
	t.Bytes += r.BytesOut + r.BytesIn
	t.Packets += r.PacketsOut + r.PacketsIn
	t.Conns += r.Conns
}

func (s talkerSum) addTalker(x Talker) {
	t := s.get(x.Key)
	if !t.Server.IsValid() {
		t.Server = x.Server
	}
	if x.AVM != nil {
		vm := *x.AVM
		t.AVM = &vm
	}
	if x.BVM != nil {
		vm := *x.BVM
		t.BVM = &vm
	}
	t.Bytes += x.Bytes
	t.Packets += x.Packets
	t.Conns += x.Conns
}

func (s talkerSum) list(limit int) []Talker {
	out := make([]Talker, 0, len(s))
	for _, t := range s {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		if c := out[i].Key.A.Compare(out[j].Key.A); c != 0 {
			return c < 0
		}
		if c := out[i].Key.B.Compare(out[j].Key.B); c != 0 {
			return c < 0
		}
		return out[i].Key.ServicePort < out[j].Key.ServicePort
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// MergeTop adds per-minute rows to talkers from Top and returns the busiest
// conversations, at most limit (all when limit <= 0). Take the stored talkers
// with no limit, or a conversation that is busy right now can be missed.
func MergeTop(stored []Talker, live []Row, limit int) []Talker {
	s := talkerSum{}
	for _, t := range stored {
		s.addTalker(t)
	}
	for _, r := range live {
		s.add(r)
	}
	return s.list(limit)
}
