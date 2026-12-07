package flow

import (
	"net/netip"
	"time"
)

const protoICMP = 1

// Attribute turns one agent record into rows, applying the count-once rule.
// A record counts at the node of its source VM. If the source is not a
// managed VM, it counts at the node of its destination VM. A record seen
// anywhere else, or with no managed end, returns nil. Each managed end gets
// one row, from its own side.
//
// An address can be live on two networks at once (ruling 23). The counted end
// is the holder on the record's node. The other end may run on another node,
// so it is the only holder, or else the one on the counted end's network.
// When either end still has two or more candidates the record is dropped and
// ambiguous is true.
func Attribute(r Record, x *VMIndex) (rows []Row, ambiguous bool) {
	srcAll := x.Lookup(r.Src, r.End)
	dstAll := x.Lookup(r.Dst, r.End)

	var src, dst *VMRef
	switch {
	case len(srcAll) > 0:
		ref, ok, amb := pickOnNode(x, r.Src, r)
		if !ok {
			return nil, amb
		}
		src = &ref
		if dst, amb = pickFar(dstAll, ref.Network); amb {
			return nil, true
		}
	case len(dstAll) > 0:
		ref, ok, amb := pickOnNode(x, r.Dst, r)
		if !ok {
			return nil, amb
		}
		dst = &ref
	default:
		return nil, false
	}

	port, srcIsServer := servicePort(r)
	if src != nil {
		row := newRow(r, *src, port, srcIsServer)
		row.VMAddr = r.Src
		row.Peer = r.Dst
		if dst != nil {
			p := *dst
			row.PeerVM = &p
		}
		row.Initiator = initiator(srcIsServer)
		row.BytesOut, row.PacketsOut = r.Bytes, r.Packets
		rows = append(rows, row)
	}
	if dst != nil {
		row := newRow(r, *dst, port, srcIsServer)
		row.VMAddr = r.Dst
		row.Peer = r.Src
		if src != nil {
			p := *src
			row.PeerVM = &p
		}
		row.Initiator = initiator(!srcIsServer)
		row.BytesIn, row.PacketsIn = r.Bytes, r.Packets
		rows = append(rows, row)
	}
	return rows, false
}

// pickOnNode chooses the holder of a on the record's node. ok is false when
// none is there (the record counts elsewhere) or when two are (ambiguous).
func pickOnNode(x *VMIndex, a netip.Addr, r Record) (ref VMRef, ok, ambiguous bool) {
	refs := x.onNode(a, r.Node, r.End)
	switch len(refs) {
	case 0:
		return VMRef{}, false, false
	case 1:
		return refs[0], true, false
	default:
		return VMRef{}, false, true
	}
}

// pickFar chooses the far end of a record: no holder (not a VM), the only
// holder, or the one on the counted end's network.
func pickFar(all []Holder, network string) (*VMRef, bool) {
	switch len(all) {
	case 0:
		return nil, false
	case 1:
		ref := all[0].Ref
		return &ref, false
	}
	var found *VMRef
	for _, h := range all {
		if h.Ref.Network != network {
			continue
		}
		if found != nil {
			return nil, true
		}
		ref := h.Ref
		found = &ref
	}
	return found, found == nil
}

func newRow(r Record, vm VMRef, port uint16, srcIsServer bool) Row {
	return Row{
		Minute:      r.End.UTC().Truncate(time.Minute),
		VM:          vm,
		ServicePort: port,
		Proto:       r.Proto,
		ClientPort:  clientPort(r, srcIsServer),
		Node:        r.Node,
		Iface:       firstIface(r.Interfaces),
	}
}

// initiator gives the VM's role: a VM that is the server was reached by a peer.
func initiator(vmIsServer bool) Initiator {
	if vmIsServer {
		return InitiatorPeer
	}
	return InitiatorVM
}

// servicePort is the lower of the two ports, 0 for ICMP. The side that owns
// it is the server. With equal ports the destination is the server. ICMP has
// no server; the source is the client.
func servicePort(r Record) (port uint16, srcIsServer bool) {
	if r.Proto == protoICMP {
		return 0, false
	}
	if r.SrcPort < r.DstPort {
		return r.SrcPort, true
	}
	return r.DstPort, false
}

// clientPort is the port on the client side, 0 for ICMP.
func clientPort(r Record, srcIsServer bool) uint16 {
	if r.Proto == protoICMP {
		return 0
	}
	if srcIsServer {
		return r.DstPort
	}
	return r.SrcPort
}

func firstIface(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}
