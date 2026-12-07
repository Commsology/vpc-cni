package traceflow

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// SecurityGroup is one VPC security group with its rules.
type SecurityGroup struct {
	ID, Name string
	Rules    []vpc.SecurityGroupRule
}

// EvalSecurityGroups judges a packet against all groups on a VNI. dir is
// "outbound" (the remote is the destination) or "inbound" (the remote is the
// source). Any matching rule in any group allows; no match denies.
// peerGroups holds the group IDs on the remote VNI, for rules whose remote is
// a security group.
func EvalSecurityGroups(groups []SecurityGroup, dir string, p Packet, peerGroups map[string]bool) Hop {
	remote, out := p.SrcIP, "in"
	if dir == "outbound" {
		remote, out = p.DstIP, "out"
	}
	h := hop("vpc", "securityGroup", groupNames(groups), out)
	for _, g := range groups {
		for _, r := range g.Rules {
			if r.Direction == dir && protoMatches(r.Protocol, p.Proto) && portsMatch(p, r.PortMin, r.PortMax) &&
				icmpMatches(p, r.ICMPType, r.ICMPCode) && sgRemoteMatches(r.Remote, remote, peerGroups) {
				h.Decision, h.Rule = Allow, r.ID
				h.Reason = fmt.Sprintf("security group %s allows %s", nameOr(g), describe(p))
				return h
			}
		}
	}
	h.Decision = Deny
	h.Reason = fmt.Sprintf("no rule in %s allows %s %s %s", h.Name, describe(p), toFrom(dir), remote)
	return h
}

func groupNames(groups []SecurityGroup) string {
	names := make([]string, 0, len(groups))
	for _, g := range groups {
		names = append(names, nameOr(g))
	}
	return strings.Join(names, ", ")
}

func nameOr(g SecurityGroup) string {
	if g.Name != "" {
		return g.Name
	}
	return g.ID
}

func toFrom(dir string) string {
	if dir == "outbound" {
		return "to"
	}
	return "from"
}

// describe names a packet in plain words: "TCP 443", "ICMP".
func describe(p Packet) string {
	if p.Proto == "icmp" {
		return "ICMP"
	}
	return fmt.Sprintf("%s %d", strings.ToUpper(p.Proto), p.DstPort)
}

// protoMatches: "all" and "any" (the same protocol, as the VPC names it in
// newer API versions) match every protocol and "icmp_tcp_udp" each of the three.
func protoMatches(rule, proto string) bool {
	switch rule {
	case "all", "any", "", proto:
		return true
	case "icmp_tcp_udp":
		return proto == "icmp" || proto == "tcp" || proto == "udp"
	}
	return false
}

// portsMatch: no range means any port; ICMP has no port.
func portsMatch(p Packet, lo, hi *int64) bool {
	if p.Proto == "icmp" || lo == nil || hi == nil {
		return true
	}
	return portInRange(p.DstPort, *lo, *hi)
}

// ephemeralLow is the bottom of the client port range a reply goes back to.
const ephemeralLow = 1024

// portInRange: port 0 is a client's port, not known in advance; it matches
// only a range that holds the whole client range, 1024-65535.
func portInRange(port int32, lo, hi int64) bool {
	if port == 0 {
		return lo <= ephemeralLow && hi >= 65535
	}
	return int64(port) >= lo && int64(port) <= hi
}

// icmpMatches: a nil type or code means any.
func icmpMatches(p Packet, typ, code *int64) bool {
	if p.Proto != "icmp" {
		return true
	}
	// A trace's ICMP is an echo request: type 8, code 0.
	return (typ == nil || *typ == 8) && (code == nil || *code == 0)
}

func sgRemoteMatches(r vpc.SecurityGroupRuleRemote, addr string, peerGroups map[string]bool) bool {
	if r.SecurityGroupID != "" {
		return peerGroups[r.SecurityGroupID]
	}
	if r.Address != "" {
		return r.Address == addr
	}
	return cidrHas(r.CIDRBlock, addr)
}

// cidrHas: an empty CIDR matches everything; a bare address matches itself.
func cidrHas(cidr, addr string) bool {
	if cidr == "" {
		return true
	}
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	if !strings.Contains(cidr, "/") {
		b, err := netip.ParseAddr(cidr)
		return err == nil && a == b
	}
	pfx, err := netip.ParsePrefix(cidr)
	return err == nil && pfx.Contains(a)
}
