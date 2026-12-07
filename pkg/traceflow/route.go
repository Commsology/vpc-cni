package traceflow

import (
	"fmt"
	"net/netip"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// LookupRoute picks the route a VPC routing table uses for dst in a zone: the
// longest matching prefix, and on a tie the lower priority value.
func LookupRoute(routes []vpc.Route, zone, dst string) (vpc.Route, bool) {
	addr, err := netip.ParseAddr(dst)
	if err != nil {
		return vpc.Route{}, false
	}
	var best vpc.Route
	bits := -1
	for _, r := range routes {
		if r.Zone != "" && r.Zone != zone {
			continue
		}
		pfx, err := netip.ParsePrefix(r.Destination)
		if err != nil || !pfx.Contains(addr) {
			continue
		}
		if pfx.Bits() > bits || pfx.Bits() == bits && r.Priority < best.Priority {
			best, bits = r, pfx.Bits()
		}
	}
	return best, bits >= 0
}

// RouteHop says what the routing table does with a packet for dst: a drop
// route denies; deliver forwards to its next hop; delegate, or no custom
// route, leaves it to the VPC's system routes.
func RouteHop(t vpc.RoutingTable, r vpc.Route, found bool, dst string) Hop {
	h := hop("vpc", "route", t.Name, "out")
	if !found {
		h.Decision, h.Reason = Forward, fmt.Sprintf("no custom route in %s matches %s; the VPC system route applies", t.Name, dst)
		return h
	}
	h.Rule = r.Name
	switch r.Action {
	case "drop":
		h.Decision, h.Reason = Deny, fmt.Sprintf("route %s in %s drops traffic to %s", r.Name, t.Name, r.Destination)
	case "deliver":
		h.Decision, h.Reason = Forward, fmt.Sprintf("route %s in %s sends %s to next hop %s", r.Name, t.Name, r.Destination, r.NextHop)
	default:
		h.Decision, h.Reason = Forward, fmt.Sprintf("route %s in %s delegates %s to the VPC system route", r.Name, t.Name, r.Destination)
	}
	return h
}
