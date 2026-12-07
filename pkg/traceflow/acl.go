package traceflow

import (
	"fmt"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// EvalACL judges a packet against a subnet's network ACL in one direction
// ("outbound" or "inbound"). The rules are taken in the order the VPC API
// returns them, which is the order the VPC applies; the first match decides,
// and no match denies.
func EvalACL(a vpc.NetworkACL, dir string, p Packet) Hop {
	h := hop("vpc", "networkACL", a.Name, "in")
	if dir == "outbound" {
		h.Direction = "out"
	}
	for _, r := range a.Rules {
		if r.Direction != dir || !protoMatches(r.Protocol, p.Proto) || !cidrHas(r.Source, p.SrcIP) ||
			!cidrHas(r.Destination, p.DstIP) || !portsMatch(p, r.PortMin, r.PortMax) ||
			!srcPortsMatch(p, r.SourcePortMin, r.SourcePortMax) || !icmpMatches(p, r.ICMPType, r.ICMPCode) {
			continue
		}
		h.Rule = r.Name
		if r.Action == "allow" {
			h.Decision = Allow
			h.Reason = fmt.Sprintf("network ACL %s rule %s allows %s", a.Name, r.Name, describe(p))
		} else {
			h.Decision = Deny
			h.Reason = fmt.Sprintf("network ACL %s rule %s denies %s %s %s", a.Name, r.Name, describe(p), toFrom(dir), remoteOf(dir, p))
		}
		return h
	}
	h.Decision = Deny
	h.Reason = fmt.Sprintf("no rule in network ACL %s matched %s; a network ACL denies by default", a.Name, describe(p))
	return h
}

// Reply is the packet that answers p.
func Reply(p Packet) Packet {
	return Packet{Proto: p.Proto, SrcIP: p.DstIP, DstIP: p.SrcIP, SrcPort: p.DstPort, DstPort: p.SrcPort}
}

func remoteOf(dir string, p Packet) string {
	if dir == "outbound" {
		return p.DstIP
	}
	return p.SrcIP
}

// srcPortsMatch: no range means any; see portInRange for an unknown port.
func srcPortsMatch(p Packet, lo, hi *int64) bool {
	if p.Proto == "icmp" || lo == nil || hi == nil {
		return true
	}
	return portInRange(p.SrcPort, *lo, *hi)
}
