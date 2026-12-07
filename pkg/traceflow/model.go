// Package traceflow works out whether a packet can travel from a source to a
// target, hop by hop, across OVN, the gateway and VPC. It reads rules only: no
// packet is sent, so every hop is a prediction and says so.
package traceflow

import "time"

// Packet is the packet a trace follows. DstPort is ignored for ICMP; a
// SrcPort of 0 means any.
type Packet struct {
	Proto   string // "tcp" | "udp" | "icmp"
	SrcIP   string
	DstIP   string
	SrcPort int32
	DstPort int32
}

// Decision is what one hop does with the packet.
type Decision string

const (
	Allow      Decision = "allow"
	Deny       Decision = "deny"
	Forward    Decision = "forward"
	NotChecked Decision = "not-checked"
)

// Verdict is the answer for the whole path.
type Verdict string

const (
	Allowed    Verdict = "allowed"
	Blocked    Verdict = "blocked"
	CannotTell Verdict = "cannot-tell"
)

const simulated = "simulated"

// Hop is one place on the path and what it decided.
type Hop struct {
	Layer     string   `json:"layer"`
	Kind      string   `json:"kind"`
	Name      string   `json:"name"`
	Direction string   `json:"direction"`
	Decision  Decision `json:"decision"`
	Rule      string   `json:"rule,omitempty"`
	Reason    string   `json:"reason"`
	Link      string   `json:"link,omitempty"`
	Evidence  string   `json:"evidence"`
	// decides is false only for a hop that can never change the verdict
	// (the guest's own firewall, which no trace can see).
	decides bool
	// selected is set on a network policy hop when at least one policy
	// selected the VM, so a baseline admin policy does not apply.
	selected bool
}

// Result is a trace's answer.
type Result struct {
	Verdict    Verdict   `json:"verdict"`
	Path       string    `json:"path"`
	Hops       []Hop     `json:"hops"`
	FirstBlock int       `json:"firstBlock"`
	VPCDataAt  time.Time `json:"vpcDataAt"`
}

// hop starts a hop that decides the verdict.
func hop(layer, kind, name, dir string) Hop {
	return Hop{Layer: layer, Kind: kind, Name: name, Direction: dir, Evidence: simulated, decides: true}
}

// GuestHop is the last hop of every path: the VM's own firewall, which the
// operator cannot see.
func GuestHop() Hop {
	h := hop("guest", "guest", "guest OS firewall", "in")
	h.Decision, h.Reason, h.decides = NotChecked, "the firewall inside the VM is not visible to this tool", false
	return h
}

// Conclude gives the verdict: any deny blocks (FirstBlock is the first); an
// unchecked hop that could decide makes it Cannot tell; otherwise Allowed.
func Conclude(hops []Hop) Result {
	r := Result{Verdict: Allowed, Hops: hops, FirstBlock: -1}
	for i, h := range hops {
		if h.Decision == Deny {
			r.Verdict, r.FirstBlock = Blocked, i
			return r
		}
		if h.Decision == NotChecked && h.decides {
			r.Verdict = CannotTell
		}
	}
	return r
}
