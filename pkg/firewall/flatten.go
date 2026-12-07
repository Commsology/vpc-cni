package firewall

import (
	"sort"
	"strconv"
	"strings"
)

// protoOther stands for every protocol that is not TCP, UDP or SCTP, for
// example ICMP. NetworkPolicy cannot name it: it is admitted only by an allow
// entry with no port list.
const protoOther = "OTHER"

var portProtos = []string{"TCP", "UDP", "SCTP"}

const maxPort = 65535

// Service is a protocol with a port or a port range. EndPort 0 means a single port.
type Service struct {
	Proto         string // TCP, UDP or SCTP
	Port, EndPort int32
}

func (s Service) end() int32 {
	if s.EndPort == 0 {
		return s.Port
	}
	return s.EndPort
}

// Rule is one already-ordered rule for one direction. Peers are the addresses
// at the other end. No Services means all protocols, ICMP included.
type Rule struct {
	// ID is the "policy/rule" name the rule came from.
	ID       string
	Allow    bool
	Peers    IPSet
	Services []Service
}

// AllowPort is one entry of an allow list. EndPort 0 means a single port.
type AllowPort struct {
	Proto         string
	Port, EndPort int32
}

// Allow is one allow-only entry: these peers on these ports. No Ports means
// all protocols and ports, ICMP included.
type Allow struct {
	Peers []string
	Ports []AllowPort
}

type portCell struct{ lo, hi int32 }

// Flatten turns ordered first-match rules into the allow-only form that OVN
// can enforce. The first rule that matches a packet decides it; a packet that
// matches no rule gets defaultAllow. restricted is false when the result is
// "allow everything", which needs no policy at all.
//
// A packet of a protocol without ports (ICMP) is admitted only when it would
// be allowed together with every port of every protocol. In a mixed case the
// flattened form blocks it, so the result is never looser than first match.
func Flatten(rules []Rule, defaultAllow bool) (allows []Allow, restricted bool) {
	cells := portCells(rules)

	type span struct {
		proto  string
		lo, hi int32
		set    IPSet
	}
	var spans []span
	for _, proto := range append(append([]string{}, portProtos...), protoOther) {
		cs := cells
		if proto == protoOther {
			cs = []portCell{{0, 0}}
		}
		var cur *span
		for _, c := range cs {
			set := allowedFor(rules, defaultAllow, proto, c)
			if cur != nil && cur.set.Equal(set) && cur.hi+1 == c.lo {
				cur.hi = c.hi
				continue
			}
			if cur != nil {
				spans = append(spans, *cur)
			}
			cur = &span{proto, c.lo, c.hi, set}
		}
		if cur != nil {
			spans = append(spans, *cur)
		}
	}

	// Cut the address space wherever any span starts or ends. Inside one piece
	// every span either holds all the addresses or none, so a piece has one
	// answer. Pieces with the same answer join into one allow entry.
	cutSet := map[uint64]bool{0: true}
	for _, s := range spans {
		for _, x := range s.set.iv {
			cutSet[uint64(x.lo)] = true
			if uint64(x.hi)+1 <= uint64(^uint32(0)) {
				cutSet[uint64(x.hi)+1] = true
			}
		}
	}
	cuts := make([]uint64, 0, len(cutSet))
	for c := range cutSet {
		cuts = append(cuts, c)
	}
	sort.Slice(cuts, func(i, j int) bool { return cuts[i] < cuts[j] })

	type group struct {
		ivs   []interval
		spans []int
	}
	var groups []*group
	byKey := map[string]*group{}
	for i, lo := range cuts {
		hi := uint64(^uint32(0))
		if i+1 < len(cuts) {
			hi = cuts[i+1] - 1
		}
		var sig []int
		var key strings.Builder
		for si, s := range spans {
			if contains(s.set, uint32(lo)) {
				sig = append(sig, si)
				key.WriteString(strconv.Itoa(si))
				key.WriteByte(',')
			}
		}
		if len(sig) == 0 {
			continue
		}
		g := byKey[key.String()]
		if g == nil {
			g = &group{spans: sig}
			byKey[key.String()] = g
			groups = append(groups, g)
		}
		g.ivs = append(g.ivs, interval{uint32(lo), uint32(hi)})
	}

	for _, g := range groups {
		set := IPSet{iv: normalize(g.ivs)}
		a := Allow{Peers: set.CIDRs()}

		ranges := map[string][]portCell{}
		for _, si := range g.spans {
			ranges[spans[si].proto] = append(ranges[spans[si].proto], portCell{spans[si].lo, spans[si].hi})
		}
		for proto, rs := range ranges {
			ranges[proto] = mergeCells(rs)
		}
		full := func(proto string) bool {
			rs := ranges[proto]
			return len(rs) == 1 && rs[0].lo == 1 && rs[0].hi == maxPort
		}
		if full("TCP") && full("UDP") && full("SCTP") && len(ranges[protoOther]) > 0 {
			allows = append(allows, a)
			continue
		}
		for _, proto := range portProtos {
			for _, r := range ranges[proto] {
				p := AllowPort{Proto: proto, Port: r.lo, EndPort: r.hi}
				if r.lo == r.hi {
					p.EndPort = 0
				}
				a.Ports = append(a.Ports, p)
			}
		}
		if len(a.Ports) > 0 {
			allows = append(allows, a)
		}
	}
	sort.SliceStable(allows, func(i, j int) bool {
		return strings.Join(allows[i].Peers, ",") < strings.Join(allows[j].Peers, ",")
	})

	if len(allows) == 1 && len(allows[0].Ports) == 0 && len(allows[0].Peers) == 1 && allows[0].Peers[0] == "0.0.0.0/0" {
		return nil, false
	}
	return allows, true
}

// mergeCells joins overlapping and touching port ranges.
func mergeCells(rs []portCell) []portCell {
	sort.Slice(rs, func(i, j int) bool { return rs[i].lo < rs[j].lo })
	out := []portCell{rs[0]}
	for _, r := range rs[1:] {
		last := &out[len(out)-1]
		if r.lo <= last.hi+1 {
			if r.hi > last.hi {
				last.hi = r.hi
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// portCells splits 1..65535 at every boundary any rule uses, so inside one
// cell every rule either covers all ports or none.
func portCells(rules []Rule) []portCell {
	cuts := map[int32]bool{1: true}
	for _, r := range rules {
		for _, s := range r.Services {
			cuts[s.Port] = true
			if s.end() < maxPort {
				cuts[s.end()+1] = true
			}
		}
	}
	starts := make([]int32, 0, len(cuts))
	for c := range cuts {
		starts = append(starts, c)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	cells := make([]portCell, len(starts))
	for i, lo := range starts {
		hi := int32(maxPort)
		if i+1 < len(starts) {
			hi = starts[i+1] - 1
		}
		cells[i] = portCell{lo, hi}
	}
	return cells
}

// allowedFor walks the rules in order for one protocol and one port cell and
// returns the addresses that end up allowed.
func allowedFor(rules []Rule, defaultAllow bool, proto string, c portCell) IPSet {
	var decided, allowed IPSet
	for _, r := range rules {
		if !covers(r, proto, c) {
			continue
		}
		if r.Allow {
			allowed = allowed.Union(r.Peers.Subtract(decided))
		}
		decided = decided.Union(r.Peers)
	}
	if defaultAllow {
		allowed = allowed.Union(Full().Subtract(decided))
	}
	return allowed
}

func covers(r Rule, proto string, c portCell) bool {
	if len(r.Services) == 0 {
		return true
	}
	if proto == protoOther {
		return false
	}
	for _, s := range r.Services {
		if s.Proto == proto && s.Port <= c.lo && c.hi <= s.end() {
			return true
		}
	}
	return false
}
