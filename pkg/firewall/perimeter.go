package firewall

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// MaxSecurityGroupRules is how many rules the VPC lets one security group hold.
const MaxSecurityGroupRules = 250

// MaxPerimeterRules is how many inbound rules the firewall puts in its group.
// The group also holds its outbound rule, and keeps one place free so that it
// can always gain the allow-all rule before it loses the others.
const MaxPerimeterRules = MaxSecurityGroupRules - 2

// maxVPCNameLength is the longest name the VPC accepts.
const maxVPCNameLength = 63

// PerimeterRule is one inbound allow rule of a security group. Protocol is
// "tcp", "udp" or "any". PortMin and PortMax are 0 when the protocol has no port.
type PerimeterRule struct {
	Protocol         string
	PortMin, PortMax int32
	CIDR             string
}

// Perimeter is the security group the VPC layer wants for one network.
type Perimeter struct {
	Network string
	// Name is the generated name of the security group.
	Name  string
	Rules []PerimeterRule
	// Open means the group allows all inbound traffic, so the VPC layer
	// restricts nothing on this network. Reason says why.
	Open   bool
	Reason string
	// RuleIDs are the "policy/rule" names that asked for the VPC layer here.
	RuleIDs []string
	// NoVPC means the network cannot carry a security group: its VMs have no VPC
	// interface. No group is made, Name and Rules are empty, and Reason says why.
	NoVPC bool
	// Primary marks a primary network (the pod network or a primary UDN). It is
	// always NoVPC, and keeps the pod network apart from a CUDN named "default".
	Primary bool
	// UnknownKind means the kind of the network could not be read. No group is
	// made, but Name is set so an existing group can be found and left exactly
	// as it is: it may be a real group of a LocalNet whose kind is only
	// unreadable for now. Reason says why.
	UnknownKind bool
}

// NetworkKinds maps a network name to its display kind: "LocalNet", "Layer2",
// "Layer3" or "pod network". A network that is missing has an unknown kind.
type NetworkKinds map[string]string

// LocalNet is true when the network is known to be a LocalNet. Only such a
// network has VMs with a VPC interface, so only it can carry a security group.
// A network of unknown kind is not a LocalNet, so the operator never makes a
// group it cannot place.
func (k NetworkKinds) LocalNet(network string) bool { return k[network] == "LocalNet" }

// KindOfTopology turns the topology OVN stores on a network (the case differs
// between releases) into its display kind. A topology it does not know is
// passed through as given.
func KindOfTopology(topology string) string {
	switch strings.ToLower(topology) {
	case "localnet":
		return "LocalNet"
	case "layer2":
		return "Layer2"
	case "layer3":
		return "Layer3"
	}
	return topology
}

// PerimeterGroupName is the name of the security group for a network:
// rovs-<cluster>-fwsg-<network>-<hash>. The hash keeps two networks apart when
// the VPC drops characters from their names or when the name must be cut.
func PerimeterGroupName(clusterID, network string) string {
	sum := sha256.Sum256([]byte(network))
	suffix := "-" + hex.EncodeToString(sum[:])[:6]
	head := vpc.NamePrefix(clusterID) + "fwsg-"
	seg := vpc.NameSegment(network)
	if room := maxVPCNameLength - len(head) - len(suffix); len(seg) > room {
		seg = seg[:max(room, 0)]
	}
	return head + seg + suffix
}

// IsPerimeterGroup reports whether a security group name is one of this
// cluster's firewall groups.
func IsPerimeterGroup(clusterID, name string) bool {
	return strings.HasPrefix(name, vpc.NamePrefix(clusterID)+"fwsg-")
}

// CompilePerimeter builds the security group for every network where an
// enabled inbound rule asks for the VPC layer. It expects validated policies in
// running order, like Compile.
//
// The group is shared by every VM on the network, and a security group only
// allows. So the group holds the joined inbound allow sets of all VM ports on
// the network, and it is never narrower than what OVN allows. Where the VPC
// cannot say a thing exactly (SCTP), the group allows more and OVN narrows. If
// some VM on the network accepts all inbound traffic, or the rules do not fit
// in one group, the group allows everything and says why.
//
// A network of unknown kind gets no new group, and an existing one is left as
// it is. A network of another known kind gets no group: its VMs have no VPC
// interface, so the group could never apply. It still gets a Perimeter, marked
// NoVPC, so the rule can report why the VPC layer is not in force. A primary
// network (the pod network or a primary UDN) is the same: its Perimeter is
// marked NoVPC and Primary. A pending primary port whose network is not known
// yet gets none.
func CompilePerimeter(clusterID string, policies []v1alpha1.FirewallPolicy, groups map[string]Resolved, vms []Workload, kinds NetworkKinds) []Perimeter {
	byNetwork := map[string][]portKey{}
	primaryPorts := map[string][]portKey{}
	for _, vm := range vms {
		for _, p := range vm.Ports {
			k := portKey{ns: vm.Namespace, vm: vm.Name, net: p.Network, primary: p.Primary}
			switch {
			case !p.Primary:
				byNetwork[p.Network] = append(byNetwork[p.Network], k)
			case p.Network != "":
				primaryPorts[p.Network] = append(primaryPorts[p.Network], k)
			}
		}
	}

	var out []Perimeter
	for network, ports := range primaryPorts {
		asked := map[string]bool{}
		for _, t := range ports {
			for id := range gather(policies, groups, t).perimeter {
				asked[id] = true
			}
		}
		if len(asked) == 0 {
			continue
		}
		kind := "a primary user-defined network"
		if network == PodNetwork {
			kind = "the pod network"
		}
		out = append(out, Perimeter{
			Network: network, RuleIDs: keys(asked), NoVPC: true, Primary: true,
			Reason: fmt.Sprintf("network %s is %s: its VMs have no VPC interface, so OVN alone enforces this rule", network, kind),
		})
	}
	for network, ports := range byNetwork {
		sort.Slice(ports, func(i, j int) bool {
			if ports[i].ns != ports[j].ns {
				return ports[i].ns < ports[j].ns
			}
			return ports[i].vm < ports[j].vm
		})

		asked := map[string]bool{}
		rules := map[PerimeterRule]bool{}
		unrestricted := ""
		for _, t := range ports {
			view := gather(policies, groups, t)
			for id := range view.perimeter {
				asked[id] = true
			}
			allows, restricted := Flatten(view.in, view.defaultAllow)
			if !restricted {
				if unrestricted == "" {
					unrestricted = t.ns + "/" + t.vm
				}
				continue
			}
			for _, a := range allows {
				for _, r := range perimeterRules(a) {
					rules[r] = true
				}
			}
		}
		if len(asked) == 0 {
			continue
		}

		if !kinds.LocalNet(network) {
			kind := kinds[network]
			if kind == "" {
				out = append(out, Perimeter{
					Network: network, Name: PerimeterGroupName(clusterID, network), RuleIDs: keys(asked), UnknownKind: true,
					Reason: fmt.Sprintf("cannot tell the kind of network %s, so its security group is left as it is", network),
				})
				continue
			}
			out = append(out, Perimeter{
				Network: network, RuleIDs: keys(asked), NoVPC: true,
				Reason: fmt.Sprintf("network %s is %s: its VMs have no VPC interface, so OVN alone enforces this rule", network, kind),
			})
			continue
		}

		p := Perimeter{Network: network, Name: PerimeterGroupName(clusterID, network), RuleIDs: keys(asked)}
		switch {
		case unrestricted != "":
			p.Open = true
			p.Reason = unrestricted + " accepts all inbound traffic, so the group has to allow all inbound traffic"
		case rules[PerimeterRule{Protocol: "any", CIDR: "0.0.0.0/0"}]:
			p.Open = true
			p.Reason = "the allowed set covers every protocol from everywhere (the VPC cannot name SCTP, so an unmentioned SCTP port widens it), so the group restricts nothing"
		case len(rules) > MaxPerimeterRules:
			p.Open = true
			p.Reason = fmt.Sprintf("the group needs %d inbound rules and takes at most %d (a security group holds %d), so it allows all inbound traffic", len(rules), MaxPerimeterRules, MaxSecurityGroupRules)
		default:
			for r := range rules {
				p.Rules = append(p.Rules, r)
			}
			sort.Slice(p.Rules, func(i, j int) bool { return lessRule(p.Rules[i], p.Rules[j]) })
		}
		if p.Open {
			p.Rules = []PerimeterRule{{Protocol: "any", CIDR: "0.0.0.0/0"}}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Network != out[j].Network {
			return out[i].Network < out[j].Network
		}
		return !out[i].Primary && out[j].Primary
	})
	return out
}

// perimeterRules writes one allow entry as security group rules: one per peer
// address and port range. An entry with no ports, or with a protocol the VPC
// cannot name, becomes an all-protocol rule for the peer.
func perimeterRules(a Allow) []PerimeterRule {
	var out []PerimeterRule
	for _, cidr := range a.Peers {
		if len(a.Ports) == 0 {
			out = append(out, PerimeterRule{Protocol: "any", CIDR: cidr})
			continue
		}
		for _, p := range a.Ports {
			end := p.EndPort
			if end == 0 {
				end = p.Port
			}
			switch p.Proto {
			case "TCP":
				out = append(out, PerimeterRule{Protocol: "tcp", PortMin: p.Port, PortMax: end, CIDR: cidr})
			case "UDP":
				out = append(out, PerimeterRule{Protocol: "udp", PortMin: p.Port, PortMax: end, CIDR: cidr})
			default:
				out = append(out, PerimeterRule{Protocol: "any", CIDR: cidr})
			}
		}
	}
	return out
}

func lessRule(a, b PerimeterRule) bool {
	if a.CIDR != b.CIDR {
		return a.CIDR < b.CIDR
	}
	if a.Protocol != b.Protocol {
		return a.Protocol < b.Protocol
	}
	if a.PortMin != b.PortMin {
		return a.PortMin < b.PortMin
	}
	return a.PortMax < b.PortMax
}

// AttachableGroup says whether a new VM may be created with this security
// group, judged by the group's rules. A group with no inbound rule blocks all
// inbound traffic, and a VM cannot change its groups after it is created, so
// such a VM would stay cut off. A group that allows all inbound traffic would
// widen the VPC default group that the VM gets otherwise.
func AttachableGroup(rules []vpc.SecurityGroupRule) bool {
	inbound := false
	for _, r := range rules {
		if r.Direction != "inbound" {
			continue
		}
		inbound = true
		if SecurityGroupOpen(r) {
			return false
		}
	}
	return inbound
}

// SecurityGroupOpen is true for the rule that allows all inbound traffic from everywhere.
func SecurityGroupOpen(r vpc.SecurityGroupRule) bool {
	return vpc.SecurityGroupRuleKey(r) == vpc.SecurityGroupRuleKey(vpc.SecurityGroupRule{
		Direction: "inbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"},
	})
}
