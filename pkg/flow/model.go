// Package flow holds the flow monitoring core: the record and row model, the
// index that names a VM from an address, and the rule that counts each record
// once.
package flow

import (
	"net/netip"
	"time"
)

// Record is one agent record, after decoding.
type Record struct {
	Node             string    // node name, from the agent's AgentIP
	End              time.Time // TimeFlowEndMs
	Src, Dst         netip.Addr
	SrcPort, DstPort uint16
	Proto            uint8 // 1 icmp, 6 tcp, 17 udp
	Bytes, Packets   uint64
	Interfaces       []string
}

// VMRef names a VM on one of its networks. Network is the NAD "ns/name".
type VMRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Network   string `json:"network"`
	// VVM is true when the VM is made by a VPCVirtualMachine, so the console
	// links to that page. Set when the row is written, never looked up later.
	VVM bool `json:"vvm,omitempty"`
}

// Initiator says which side opened the conversation: "vm" or "peer".
type Initiator string

const (
	InitiatorVM   Initiator = "vm"
	InitiatorPeer Initiator = "peer"
)

// Row is one VM's view of one conversation in one minute.
type Row struct {
	Minute      time.Time  `json:"minute"` // UTC, truncated to the minute
	VM          VMRef      `json:"vm"`     // the VM whose view this row is
	VMAddr      netip.Addr `json:"vmAddr"` // the VM's own address on that interface
	Peer        netip.Addr `json:"peer"`
	PeerVM      *VMRef     `json:"peerVM"`      // nil when the peer is not a managed VM
	ServicePort uint16     `json:"servicePort"` // 0 for ICMP
	Proto       uint8      `json:"proto"`
	Initiator   Initiator  `json:"initiator"`
	BytesOut    uint64     `json:"bytesOut"` // from the VM's side
	BytesIn     uint64     `json:"bytesIn"`
	PacketsOut  uint64     `json:"packetsOut"`
	PacketsIn   uint64     `json:"packetsIn"`
	Conns       uint64     `json:"conns"` // distinct client ports in the minute
	Node        string     `json:"node"`  // where the record was counted
	// Iface is the first interface the agent saw the record on, kept as
	// evidence of where the traffic was seen.
	Iface string `json:"iface,omitempty"`
	// ClientPort is the client side's port, 0 for ICMP. The aggregator uses it
	// to count distinct client ports; it is not part of the payload.
	ClientPort uint16 `json:"-"`
}

// ConversationKey identifies a conversation between two addresses. A < B.
type ConversationKey struct {
	A           netip.Addr `json:"a"`
	B           netip.Addr `json:"b"`
	ServicePort uint16     `json:"servicePort"`
	Proto       uint8      `json:"proto"`
}
