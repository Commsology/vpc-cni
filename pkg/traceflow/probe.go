package traceflow

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Outcome is what one real test packet got.
type Outcome string

const (
	// Reached: an echo reply, or a TCP connection made.
	Reached Outcome = "reached"
	// Refused: a TCP reset came back. The packet got through and the target
	// answered, so the path is open; only the port is closed.
	Refused Outcome = "refused"
	// NoAnswer: nothing came back in time, or the router had no route.
	NoAnswer Outcome = "no-answer"
	// Failed: the probe could not run or its output was not understood.
	Failed Outcome = "failed"
)

// Agreement is how a measured outcome sits next to the rules-based verdict.
type Agreement string

const (
	Agrees      Agreement = "agrees"
	Differs     Agreement = "differs"
	NotCompared Agreement = "not-compared"
)

// ProbeNote is shown with every probe result, so nobody reads it as more than it is.
const ProbeNote = "One packet, sent from the gateway's router pod, not from the VM. It leaves from the address " +
	"the gateway's NAT gives the VM's packets when the router holds that address (the floating IP), otherwise from " +
	"the router's own address. It crosses the router's output path and the VPC after it. The hops before the router, " +
	"the router's forward firewall and rules keyed on the VM's own address are not exercised."

// ProbeCommand is the fixed command the router pod runs for a packet: one echo
// request or one TCP connect, to one IPv4 address. It is a plain argument list
// (no shell), and the address and port are checked here, so nothing from the
// request can become a flag or a second command. UDP is refused: a datagram
// that gets no answer says nothing.
func ProbeCommand(p Packet) ([]string, error) { return ProbeCommandFrom(p, "") }

// ProbeCommandFrom is ProbeCommand with the packet sent from one named IPv4
// address that the router holds (ping -I, nc -s). With no address the router
// picks its own, which for a public destination is the uplink's private
// address: the uplink does not translate it, so such a packet gets no answer.
func ProbeCommandFrom(p Packet, from string) ([]string, error) {
	a, err := netip.ParseAddr(p.DstIP)
	switch {
	case err != nil || !a.Is4() || a.String() != p.DstIP:
		return nil, fmt.Errorf("the real test packet goes to one IPv4 address, not %q", p.DstIP)
	case a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return nil, fmt.Errorf("%s is not an address a real test packet may go to", p.DstIP)
	}
	if from != "" {
		f, err := netip.ParseAddr(from)
		switch {
		case err != nil || !f.Is4() || f.String() != from:
			return nil, fmt.Errorf("the real test packet is sent from one IPv4 address, not %q", from)
		case f.IsUnspecified() || f.IsLoopback() || f.IsMulticast() || f == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
			return nil, fmt.Errorf("%s is not an address a real test packet may be sent from", from)
		}
	}
	switch p.Proto {
	case "icmp":
		cmd := []string{"ping", "-n", "-c", "1", "-W", "3"}
		if from != "" {
			cmd = append(cmd, "-I", from)
		}
		return append(cmd, p.DstIP), nil
	case "tcp":
		if p.DstPort < 1 || p.DstPort > 65535 {
			return nil, fmt.Errorf("the port must be from 1 to 65535")
		}
		cmd := []string{"nc", "-z", "-w", "3"}
		if from != "" {
			cmd = append(cmd, "-s", from)
		}
		return append(cmd, p.DstIP, strconv.Itoa(int(p.DstPort))), nil
	}
	return nil, fmt.Errorf("the real test packet supports tcp and icmp; a UDP datagram with no answer says nothing")
}

// ProbeFrom is the address a probe is sent from: the one the gateway's NAT
// gives the VM's own packet to dstIP, when that address is one the gateway owns
// (floating IP, public address range, one-to-one address), so the router holds
// it. Otherwise "": the router's default address, which is also what the VM's
// packet leaves with when no NAT rule changes it or when the rule masquerades.
func ProbeFrom(gw *v1alpha1.VPCNetworkGateway, srcIP, dstIP string) string {
	if gw == nil {
		return ""
	}
	addr, _ := GatewayEgressAddress(gw, srcIP, dstIP)
	if addr == "" || addr == srcIP || !gatewayOwns(gw, addr) {
		return ""
	}
	return addr
}

// ParseProbe reads what ProbeCommand's command printed. The second result is a
// short plain sentence for the console.
func ParseProbe(proto string, exit int, stdout, stderr string) (Outcome, string) {
	out := strings.ToLower(stdout + "\n" + stderr)
	if proto == "icmp" {
		switch {
		case exit == 0:
			return Reached, "an echo reply came back"
		case exit == 1 && strings.Contains(out, "unreachable"):
			return NoAnswer, "a router answered that the address is unreachable"
		case exit == 1:
			return NoAnswer, "no echo reply came back in 3 seconds"
		}
		return Failed, "the ping did not run (exit " + strconv.Itoa(exit) + ")"
	}
	switch {
	case exit == 0:
		return Reached, "the TCP connection was made"
	case strings.Contains(out, "connection refused"):
		return Refused, "the target answered with a reset: the packet got there and the port is closed"
	case strings.Contains(out, "timed out"):
		return NoAnswer, "no answer came back in 3 seconds"
	case strings.Contains(out, "no route to host") || strings.Contains(out, "network is unreachable"):
		return NoAnswer, "the router has no way to the address"
	}
	return Failed, "the connect did not run as expected (exit " + strconv.Itoa(exit) + ")"
}

// Compare puts a measured outcome next to the verdict of the same stretch of
// path. It never changes the verdict.
func Compare(v Verdict, o Outcome) (Agreement, string) {
	switch {
	case o == Failed:
		return NotCompared, "the probe did not run, so there is nothing to compare"
	case v == CannotTell:
		return NotCompared, "the rules could not decide this path, so the packet's result stands alone"
	}
	open := o == Reached || o == Refused
	switch {
	case v == Allowed && open:
		return Agrees, "the rules allow it and the packet got through"
	case v == Allowed:
		return Differs, "the rules allow it but the packet got no answer: something outside the rules may be in the way (a rule not modelled, a down interface, a firewall in the target)"
	case !open:
		return Agrees, "the rules block it and the packet got no answer"
	}
	return Differs, "the rules block it but the packet got through: the trace may be wrong, or the probe's own address is not the one the blocking rule names"
}

// ProbeScope is the part of a path a packet from the router pod crosses: from
// the first gateway hop on. It is false when the path has no gateway.
func ProbeScope(hops []Hop) ([]Hop, bool) {
	for i, h := range hops {
		if h.Layer == "gateway" {
			return hops[i:], true
		}
	}
	return nil, false
}

// Probe is the answer to a real test packet.
type Probe struct {
	Sent         bool      `json:"sent"`
	Evidence     string    `json:"evidence"`
	From         string    `json:"from,omitempty"`
	Command      string    `json:"command,omitempty"`
	Outcome      Outcome   `json:"outcome,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	ScopeVerdict Verdict   `json:"scopeVerdict,omitempty"`
	Agreement    Agreement `json:"agreement"`
	Explanation  string    `json:"explanation"`
	Note         string    `json:"note"`
	At           time.Time `json:"at"`
}

// ProbeSource is the source end as the trace judged it (an address that
// belongs to exactly one known VM is that VM) and the packet with both
// addresses filled in.
func ProbeSource(in Inputs) (End, Packet) {
	t := tracer{in: in}
	src, dst := t.resolve(in.Src), t.resolve(in.Dst)
	p := in.Packet
	p.SrcIP, p.DstIP = src.Address, dst.Address
	return src, p
}
