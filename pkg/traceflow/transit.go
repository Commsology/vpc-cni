package traceflow

import (
	"fmt"
	"net/netip"
)

// TGWFilter is one prefix filter on a Transit Gateway connection. Action is
// "permit" or "deny".
type TGWFilter struct {
	Action, Prefix string
	GE, LE         *int64
}

// TGWConnection is one network on a Transit Gateway. Filters control which of
// the connection's prefixes the other connections can reach: they run in
// order, the first match decides, and Default (permit unless it says deny)
// applies when none matches. Announced are the prefixes the connection's
// network announces: the gateway's route report plus, for a VPC, its address
// prefixes (a report leaves out denied prefixes). Own marks this VPC's
// connection.
type TGWConnection struct {
	ID, Name, Default string
	Own               bool
	Filters           []TGWFilter
	Announced         []string
	// AnnounceNote says why Announced is empty, when the connection should
	// announce something and nothing says what.
	AnnounceNote string
}

// TGWView is a Transit Gateway as a trace reads it.
type TGWView struct {
	ID, Name    string
	Connections []TGWConnection
}

// MatchFilters judges one announced prefix against a connection's filters. A
// filter matches a prefix inside its own, whose length is between GE and LE.
// With neither set, only the exact prefix matches; with LE alone the range
// starts at the filter's own length; with GE alone it runs to /32. The rule is
// the filter that decided, or "default permit" / "default deny".
func MatchFilters(def string, filters []TGWFilter, route string) (permit bool, rule string) {
	rp, err := netip.ParsePrefix(route)
	if err == nil {
		rp = rp.Masked()
		for _, f := range filters {
			if filterMatches(f, rp) {
				return f.Action == "permit", f.Action + " " + f.Prefix
			}
		}
	}
	if def == "deny" {
		return false, "default deny"
	}
	return true, "default permit"
}

func filterMatches(f TGWFilter, rp netip.Prefix) bool {
	fp, err := netip.ParsePrefix(f.Prefix)
	if err != nil {
		return false
	}
	fp = fp.Masked()
	lo, hi := int64(fp.Bits()), int64(fp.Bits())
	if f.GE != nil {
		lo, hi = *f.GE, 32
	}
	if f.LE != nil {
		hi = *f.LE
		if f.GE == nil {
			lo = int64(fp.Bits())
		}
	}
	bits := int64(rp.Bits())
	return rp.Bits() >= fp.Bits() && fp.Contains(rp.Addr()) && bits >= lo && bits <= hi
}

// announcer finds, among the connections of the given kind (own or not), the
// longest announced prefix that holds addr. ambiguous is true when two
// connections announce a prefix of that same longest length.
func announcer(views []TGWView, own bool, addr string) (gw TGWView, conn TGWConnection, prefix string, found, ambiguous bool) {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return
	}
	best := -1
	for _, v := range views {
		for _, c := range v.Connections {
			if c.Own != own {
				continue
			}
			for _, raw := range c.Announced {
				p, err := netip.ParsePrefix(raw)
				if err != nil || !p.Contains(a) {
					continue
				}
				switch {
				case p.Bits() > best:
					best, gw, conn, prefix, found, ambiguous = p.Bits(), v, c, raw, true, false
				case p.Bits() == best && c.ID != conn.ID:
					ambiguous = true
				}
			}
		}
	}
	return
}

// transitHops follows a packet that the VPC sends to an address outside it:
// to the Transit Gateway connection that announces the target, whose filters
// must permit that prefix, and back through this VPC's own connection. It
// never claims to know the network beyond the gateway.
func (t tracer) transitHops(p Packet) []Hop {
	gw, conn, prefix, found, ambiguous := announcer(t.in.Transit, false, p.DstIP)
	switch {
	case !found:
		reason := fmt.Sprintf("%s is outside this VPC and no Transit Gateway connection is known to announce it, so the path beyond is not checked", p.DstIP)
		for _, v := range t.in.Transit {
			for _, c := range v.Connections {
				if !c.Own && c.AnnounceNote != "" {
					reason += fmt.Sprintf("; connection %s: %s", c.Name, c.AnnounceNote)
				}
			}
		}
		return []Hop{beyond(reason)}
	case ambiguous:
		return []Hop{beyond(fmt.Sprintf("more than one Transit Gateway connection announces a prefix this long for %s, so which one it reaches is not known", p.DstIP))}
	}
	fwd := hop("vpc", "transitGateway", gw.Name+"/"+conn.Name, "out")
	permit, rule := MatchFilters(conn.Default, conn.Filters, prefix)
	fwd.Rule = rule
	if !permit {
		fwd.Decision = Deny
		fwd.Reason = fmt.Sprintf("connection %s announces %s, but its prefix filter (%s) keeps it from the other connections", conn.Name, prefix, rule)
		return []Hop{fwd}
	}
	fwd.Decision = Forward
	fwd.Reason = fmt.Sprintf("connection %s announces %s and its prefix filter permits it (%s)", conn.Name, prefix, rule)
	hops := []Hop{fwd}
	ogw, own, oprefix, ok, _ := announcer(t.in.Transit, true, p.SrcIP)
	rh := hop("vpc", "transitGateway", ogw.Name+"/"+own.Name, "out")
	switch {
	case !ok:
		rh = hop("vpc", "transitGateway", gw.Name, "out")
		rh.Decision = NotChecked
		rh.Reason = fmt.Sprintf("no prefix announced by this VPC's connection is known to hold %s, so the way back is not checked", p.SrcIP)
	default:
		okp, orule := MatchFilters(own.Default, own.Filters, oprefix)
		rh.Rule = orule
		if okp {
			rh.Decision = Forward
			rh.Reason = fmt.Sprintf("this VPC's connection %s announces %s and its prefix filter permits it (%s)", own.Name, oprefix, orule)
		} else {
			rh.Decision = Deny
			rh.Reason = fmt.Sprintf("this VPC's connection %s announces %s, but its prefix filter (%s) keeps the reply from reaching the other connections", own.Name, oprefix, orule)
		}
	}
	hops = append(hops, reply(rh))
	return append(hops, beyond(fmt.Sprintf("%s is reached through Transit Gateway connection %s; the network beyond is not checked", p.DstIP, conn.Name)))
}
