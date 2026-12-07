package handler

import (
	"encoding/json"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// flowFirewall is added to a flow row. It names the firewall rule that decides
// this conversation under the policies as they are now (history is not
// replayed: a policy edited since the flow ran can give a different answer).
type flowFirewall struct {
	// Rule is "policy/rule", "default deny", or empty when the default allows.
	Rule    string `json:"rule,omitempty"`
	Allowed bool   `json:"allowed"`
	// NotEnforced is set when the rule is in force nowhere (for example multi-network
	// policy is off), so it denies nothing. Allowed is then true and Reason says why.
	NotEnforced bool   `json:"notEnforced,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type flowRowKey struct {
	VM struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Network   string `json:"network"`
	} `json:"vm"`
	Peer        string `json:"peer"`
	ServicePort int32  `json:"servicePort"`
	Proto       int    `json:"proto"`
	Initiator   string `json:"initiator"`
}

var flowProtos = map[int]string{1: "icmp", 6: "TCP", 17: "UDP"}

// annotateFirewall adds a "firewall" field to every row of a /v1/vm reply that
// a firewall policy governs. A body that is not a reply with a rows array is
// returned unchanged, and so is a row that cannot be read.
func annotateFirewall(body []byte, plan firewall.Plan) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(obj["rows"], &rows); err != nil {
		return body
	}
	for i, raw := range rows {
		var k flowRowKey
		if json.Unmarshal(raw, &k) != nil || k.Peer == "" {
			continue
		}
		proto, ok := flowProtos[k.Proto]
		if !ok {
			continue
		}
		// The conversation was opened by the VM: its outbound rules decide it.
		// Opened by the peer: its inbound rules decide it.
		dir := "in"
		if k.Initiator == "vm" {
			dir = "out"
		}
		network := k.VM.Network
		if i := strings.LastIndex(network, "/"); i >= 0 {
			network = network[i+1:]
		}
		allow, governed, rule := firewall.Decide(plan, k.VM.Namespace, k.VM.Name, network, k.Peer, proto, k.ServicePort, dir)
		if !governed {
			continue
		}
		var row map[string]json.RawMessage
		if json.Unmarshal(raw, &row) != nil {
			continue
		}
		out := flowFirewall{Rule: rule, Allowed: allow}
		if off, reason := firewall.NotEnforcedAt(plan, k.VM.Namespace, k.VM.Name, network, rule); off {
			out = flowFirewall{Rule: rule, Allowed: true, NotEnforced: true, Reason: reason}
		}
		fw, _ := json.Marshal(out)
		row["firewall"] = fw
		if out, err := json.Marshal(row); err == nil {
			rows[i] = out
		}
	}
	out, err := json.Marshal(rows)
	if err != nil {
		return body
	}
	obj["rows"] = out
	if res, err := json.Marshal(obj); err == nil {
		return res
	}
	return body
}
