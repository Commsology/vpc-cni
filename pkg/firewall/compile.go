package firewall

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

const (
	// ManagedByLabel and ManagedByValue mark every object this package makes.
	ManagedByLabel = "vpc.rovs.ibm.com/managed-by"
	ManagedByValue = "firewall"
	// NamePrefix starts the name of every object this package makes.
	NamePrefix = "fw-"

	policyForAnnotation = "k8s.v1.cni.cncf.io/policy-for"
	podDomainLabel      = "kubevirt.io/domain"
)

// Target is one VM port: a VM on one network.
type Target struct {
	Namespace string
	// VMName is the name of the KubeVirt VM. Its pod carries it in the label kubevirt.io/domain.
	VMName string
	// Network is the network-attachment name (the CUDN name), or the primary
	// network name (PodNetwork or the primary UDN name).
	Network string
}

// Desired is one object the operator wants to exist: a MultiNetworkPolicy
// for a secondary network, or a NetworkPolicy for a primary one. Callers tell
// them apart with Object.GroupVersionKind().
type Desired struct {
	Object  *unstructured.Unstructured
	Targets []Target
	// Rules are the "policy/rule" names behind this object.
	Rules []string
}

// portKey is one VM port. primary tells a primary network from a secondary
// one of the same name (a CUDN may be named "default").
type portKey struct {
	ns, vm, net string
	primary     bool
}

// Compile builds the objects that enforce the policies: a MultiNetworkPolicy
// for a port on a secondary network, a NetworkPolicy for a port on a primary
// network (the pod network or a primary UDN).
// It expects validated policies in running order (see OrderPolicies and
// ValidatePolicy). For each VM port it collects the rules that apply, in
// order, per direction; turns group peers into addresses on the same network;
// flattens first match into allow-only sets; and writes one object per
// distinct result, shared by every VM port that has it. A port that ends up
// unrestricted gets no object.
func Compile(policies []v1alpha1.FirewallPolicy, groups map[string]Resolved, vms []Workload) []Desired {
	kubevirtName := map[[2]string]string{}
	for _, vm := range vms {
		kubevirtName[[2]string{vm.Namespace, vm.Name}] = vm.VMName
	}

	// Every port that some active policy applies to. pending marks primary
	// ports with no trusted address.
	targets := map[portKey]bool{}
	pending := map[portKey]bool{}
	for _, p := range policies {
		if p.Spec.Suspended {
			continue
		}
		for _, g := range p.Spec.AppliedTo {
			for _, m := range groups[g].Members {
				k := portKey{m.Namespace, m.VM, m.Network, m.Primary}
				targets[k] = true
				if m.Primary && m.IP == "" {
					pending[k] = true
				}
			}
		}
	}

	type built struct {
		ns, net string
		primary bool
		specKey string
		spec    networkingv1.NetworkPolicySpec
		vms     map[string]bool
		targets []Target
		rules   map[string]bool
	}
	byKey := map[string]*built{}

	for t := range targets {
		view := gather(policies, groups, t)
		in, out, ids, defaultAllow := view.in, view.out, view.ids, view.defaultAllow

		inAllows, inRestricted := Flatten(in, defaultAllow)
		outAllows, outRestricted := Flatten(out, defaultAllow)
		// A primary port whose network or address is not known yet fails
		// closed whenever any policy governs it: an enabled rule or a default
		// deny. Its peers are not looked at, because a rule whose peers have no
		// address on an unknown network would otherwise seem to restrict nothing.
		if pending[t] {
			if len(ids) == 0 && defaultAllow {
				continue
			}
		} else if !inRestricted && !outRestricted {
			continue
		}

		// Both directions are always written. On a LocalNet port OVN tracks
		// connections only for a direction with an allow rule, so a direction left
		// out would drop the replies to traffic the other direction lets through.
		// An open direction is one allow-all rule.
		spec := networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}}
		// A pending port gets no rule: the spec keeps both policy types and no
		// rules, which denies all traffic in both directions.
		if !pending[t] {
			if inRestricted {
				for _, a := range inAllows {
					spec.Ingress = append(spec.Ingress, networkingv1.NetworkPolicyIngressRule{From: ipBlocks(a.Peers), Ports: netPorts(a.Ports)})
				}
			} else {
				spec.Ingress = []networkingv1.NetworkPolicyIngressRule{{}}
			}
			if outRestricted {
				for _, a := range outAllows {
					spec.Egress = append(spec.Egress, networkingv1.NetworkPolicyEgressRule{To: ipBlocks(a.Peers), Ports: netPorts(a.Ports)})
				}
			} else {
				spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
			}
		}

		raw, _ := json.Marshal(spec)
		key := t.ns + "\x00" + t.net + "\x00" + string(raw)
		// A NetworkPolicy key starts with its kind, so it never hashes to the
		// name of a MultiNetworkPolicy. The MultiNetworkPolicy key is unchanged,
		// so the names of existing objects stay the same.
		if t.primary {
			key = "NetworkPolicy\x00" + key
		}
		b := byKey[key]
		if b == nil {
			b = &built{ns: t.ns, net: t.net, primary: t.primary, specKey: key, spec: spec, vms: map[string]bool{}, rules: map[string]bool{}}
			byKey[key] = b
		}
		vmName := kubevirtName[[2]string{t.ns, t.vm}]
		if vmName == "" {
			vmName = t.vm
		}
		b.vms[vmName] = true
		b.targets = append(b.targets, Target{Namespace: t.ns, VMName: vmName, Network: t.net})
		for id := range ids {
			b.rules[id] = true
		}
	}

	var out []Desired
	for _, b := range byKey {
		sum := sha256.Sum256([]byte(b.specKey))
		name := NamePrefix + hex.EncodeToString(sum[:])[:10]

		vmNames := keys(b.vms)
		spec := b.spec
		spec.PodSelector = metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{
			Key: podDomainLabel, Operator: metav1.LabelSelectorOpIn, Values: vmNames,
		}}}
		content, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)

		obj := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "k8s.cni.cncf.io/v1beta1",
			"kind":       "MultiNetworkPolicy",
			"spec":       content,
		}}
		if b.primary {
			obj.SetAPIVersion("networking.k8s.io/v1")
			obj.SetKind("NetworkPolicy")
		}
		obj.SetName(name)
		obj.SetNamespace(b.ns)
		obj.SetLabels(map[string]string{ManagedByLabel: ManagedByValue})
		ann := map[string]string{}
		if !b.primary {
			ann[policyForAnnotation] = b.ns + "/" + b.net
		}
		if len(ann) > 0 {
			obj.SetAnnotations(ann)
		}

		sort.Slice(b.targets, func(i, j int) bool { return b.targets[i].VMName < b.targets[j].VMName })
		out = append(out, Desired{Object: obj, Targets: b.targets, Rules: keys(b.rules)})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Object, out[j].Object
		if a.GetNamespace() != b.GetNamespace() {
			return a.GetNamespace() < b.GetNamespace()
		}
		return a.GetName() < b.GetName()
	})
	return out
}

// portView is everything the policies say about one VM port.
type portView struct {
	in, out      []Rule
	defaultAllow bool
	// ids are the "policy/rule" names that apply to the port.
	ids map[string]bool
	// perimeter are the ids of enabled inbound rules that ask for the VPC layer.
	perimeter map[string]bool
}

// gather collects the rules that apply to one port, in running order and per
// direction, with their peers turned into addresses on the port's network.
func gather(policies []v1alpha1.FirewallPolicy, groups map[string]Resolved, t portKey) portView {
	v := portView{defaultAllow: true, ids: map[string]bool{}, perimeter: map[string]bool{}}
	for _, p := range policies {
		if p.Spec.Suspended || !appliesTo(p, groups, t) {
			continue
		}
		// Any applicable default deny wins, whatever the order, so a later
		// "allow" cannot reopen what an earlier "deny" closed.
		if p.Spec.Category == v1alpha1.FWCategoryDefault && p.Spec.DefaultAction == "deny" {
			v.defaultAllow = false
		}
		for _, r := range p.Spec.Rules {
			if r.Disabled {
				continue
			}
			id := p.Name + "/" + r.Name
			rule := Rule{ID: id, Allow: r.Action == "allow", Peers: peerSet(r.Peers, groups, t.net, t.primary), Services: services(r.Services)}
			v.ids[id] = true
			if r.Direction == "in" || r.Direction == "both" {
				v.in = append(v.in, rule)
				if r.Enforce == v1alpha1.FWEnforcePerimeter {
					v.perimeter[id] = true
				}
			}
			if r.Direction == "out" || r.Direction == "both" {
				v.out = append(v.out, rule)
			}
		}
	}
	return v
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func appliesTo(p v1alpha1.FirewallPolicy, groups map[string]Resolved, t portKey) bool {
	return appliesToMember(p, groups, func(m v1alpha1.GroupMember) bool {
		return m.Namespace == t.ns && m.VM == t.vm && m.Network == t.net && m.Primary == t.primary
	})
}

// appliesToMember is true when some member of a group the policy is applied to passes match.
func appliesToMember(p v1alpha1.FirewallPolicy, groups map[string]Resolved, match func(v1alpha1.GroupMember) bool) bool {
	for _, g := range p.Spec.AppliedTo {
		for _, m := range groups[g].Members {
			if match(m) {
				return true
			}
		}
	}
	return false
}

// peerSet is the addresses a rule's peers stand for, as seen from one
// network. A member counts only when both its network name and its
// primary-ness match, so a secondary CUDN named "default" never mixes with the
// pod network. It expects policies that passed ValidatePolicy: a CIDR it cannot
// parse is skipped here, which for a deny rule would fail open, so validation
// must refuse such input first. A group is its members' addresses on that network plus its fixed
// CIDRs. A member with no address contributes nothing.
func peerSet(peers []v1alpha1.FWPeer, groups map[string]Resolved, network string, primary bool) IPSet {
	var set IPSet
	for _, p := range peers {
		switch {
		case p.Any:
			set = set.Union(Full())
		case p.CIDR != "":
			if s, err := ParseCIDR(p.CIDR); err == nil {
				set = set.Union(s)
			}
		case p.Group != "":
			g := groups[p.Group]
			for _, c := range g.CIDRs {
				if s, err := ParseCIDR(c); err == nil {
					set = set.Union(s)
				}
			}
			for _, m := range g.Members {
				if m.Network != network || m.Primary != primary || m.IP == "" {
					continue
				}
				if s, err := ParseCIDR(m.IP + "/32"); err == nil {
					set = set.Union(s)
				}
			}
		}
	}
	return set
}

func services(in []v1alpha1.FWService) []Service {
	var out []Service
	for _, s := range in {
		svc := Service{Proto: s.Protocol, Port: s.Port}
		if s.EndPort != nil {
			svc.EndPort = *s.EndPort
		}
		out = append(out, svc)
	}
	return out
}

func ipBlocks(cidrs []string) []networkingv1.NetworkPolicyPeer {
	out := make([]networkingv1.NetworkPolicyPeer, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: c}})
	}
	return out
}

func netPorts(ports []AllowPort) []networkingv1.NetworkPolicyPort {
	var out []networkingv1.NetworkPolicyPort
	for _, p := range ports {
		proto := corev1.Protocol(p.Proto)
		port := intstr.FromInt32(p.Port)
		np := networkingv1.NetworkPolicyPort{Protocol: &proto, Port: &port}
		if p.EndPort != 0 {
			end := p.EndPort
			np.EndPort = &end
		}
		out = append(out, np)
	}
	return out
}

// EmptyPeers finds rules that do nothing on some network because their peers
// stand for no address there: a group that matches no VM, or whose VMs are all
// on other networks. For a deny rule that means the traffic it was written to
// stop still passes, so the caller must not report such a rule as enforced.
// The result maps "policy/rule" to the sorted "namespace/network" ports where
// the peers are empty; a primary port reads "namespace/network (primary)". It expects validated policies; suspended ones and
// disabled rules are skipped.
func EmptyPeers(policies []v1alpha1.FirewallPolicy, groups map[string]Resolved) map[string][]string {
	out := map[string][]string{}
	for _, p := range policies {
		if p.Spec.Suspended {
			continue
		}
		type netKey struct {
			net     string
			primary bool
		}
		// "ns/net", or "ns/net (primary)" for a primary port, -> network.
		// A pending primary port with no known network is denied all traffic,
		// so a rule's peers do not matter there. A pending port on a known
		// network is counted: the rule applies there once it has an address.
		ports := map[string]netKey{}
		for _, g := range p.Spec.AppliedTo {
			for _, m := range groups[g].Members {
				if m.Network == "" {
					continue
				}
				key := m.Namespace + "/" + m.Network
				if m.Primary {
					key += " (primary)"
				}
				ports[key] = netKey{m.Network, m.Primary}
			}
		}
		for _, r := range p.Spec.Rules {
			if r.Disabled {
				continue
			}
			empty := map[string]bool{}
			for key, net := range ports {
				if peerSet(r.Peers, groups, net.net, net.primary).Empty() {
					empty[key] = true
				}
			}
			if len(empty) > 0 {
				out[p.Name+"/"+r.Name] = keys(empty)
			}
		}
	}
	return out
}

// ForeignPrimaryPeers finds rules whose peers are dropped because they sit in
// another namespace. A primary ClusterUserDefinedNetwork "<name>" is seen from
// each namespace as "<namespace>/<name>", so a peer member on "nsB/<name>" is
// not used on a port on "nsA/<name>". For a deny rule that traffic still
// passes, so the caller must not report the rule as enforced. Two unrelated
// namespaced UDNs with the same name also match; that errs toward Pending.
// The result maps "policy/rule" to the sorted bare network names.
func ForeignPrimaryPeers(policies []v1alpha1.FirewallPolicy, groups map[string]Resolved) map[string][]string {
	out := map[string][]string{}
	for _, p := range policies {
		if p.Spec.Suspended {
			continue
		}
		var targets [][2]string // {namespace, bare name}
		for _, g := range p.Spec.AppliedTo {
			for _, m := range groups[g].Members {
				if ns, name, ok := strings.Cut(m.Network, "/"); ok && m.Primary {
					targets = append(targets, [2]string{ns, name})
				}
			}
		}
		for _, r := range p.Spec.Rules {
			if r.Disabled {
				continue
			}
			dropped := map[string]bool{}
			for _, peer := range r.Peers {
				for _, m := range groups[peer.Group].Members {
					ns, name, ok := strings.Cut(m.Network, "/")
					if !ok || !m.Primary {
						continue
					}
					for _, t := range targets {
						if t[1] == name && t[0] != ns {
							dropped[name] = true
						}
					}
				}
			}
			if len(dropped) > 0 {
				out[p.Name+"/"+r.Name] = keys(dropped)
			}
		}
	}
	return out
}
