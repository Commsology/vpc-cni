package traceflow

import (
	"fmt"
	"net/netip"
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

const policyForAnnotation = "k8s.v1.cni.cncf.io/policy-for"

// Policy is a NetworkPolicy or a MultiNetworkPolicy. A MultiNetworkPolicy has
// the NetworkPolicy schema; Networks are the "ns/nad" names it is for.
type Policy struct {
	Kind, Namespace, Name string
	Spec                  networkingv1.NetworkPolicySpec
	Networks              []string
	// Managed marks a policy the operator compiled from a FirewallPolicy;
	// those are judged from the firewall plan instead.
	Managed bool
	// Unreadable marks a policy whose spec could not be read; nothing can be
	// said about what it selects or allows.
	Unreadable bool
}

// Endpoint is one end of a packet as a policy sees it. Known is true when the
// address belongs to a VM, so its labels count for pod and namespace selectors.
type Endpoint struct {
	IP, Namespace           string
	Labels, NamespaceLabels map[string]string
	Known                   bool
}

// PolicyFromUnstructured reads a NetworkPolicy or MultiNetworkPolicy object.
func PolicyFromUnstructured(u *unstructured.Unstructured) (Policy, error) {
	p := Policy{Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName()}
	_, p.Managed = u.GetLabels()[firewall.ManagedByLabel]
	for _, n := range strings.Split(u.GetAnnotations()[policyForAnnotation], ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		if !strings.Contains(n, "/") {
			n = p.Namespace + "/" + n
		}
		p.Networks = append(p.Networks, n)
	}
	if spec, ok := u.Object["spec"]; ok {
		m, isMap := spec.(map[string]interface{})
		err := fmt.Errorf("spec is not an object")
		if isMap {
			err = runtime.DefaultUnstructuredConverter.FromUnstructured(m, &p.Spec)
		}
		if err != nil {
			p.Unreadable = true
			return p, fmt.Errorf("%s %s/%s: %w", p.Kind, p.Namespace, p.Name, err)
		}
	}
	return p, nil
}

// EvalPolicies judges a packet at self's port by the policy objects not made
// by the operator. network is the interface's "ns/nad", or "" for the primary
// network. dir is "in" (peer is the source) or "out" (peer is the target).
// A policy that selects self in that direction denies by default; any rule of
// any such policy that matches the peer and the port allows.
func EvalPolicies(policies []Policy, network, dir string, self, peer Endpoint, p Packet) Hop {
	h := hop("ovn", "ovnPolicy", "network policies", dir)
	var selecting, unread, possible []string
	for _, pol := range policies {
		if pol.Managed || !forNetwork(pol, network) || pol.Namespace != self.Namespace {
			continue
		}
		name := pol.Namespace + "/" + pol.Name
		switch {
		case pol.Unreadable:
			unread = append(unread, name)
			continue
		case !hasType(pol.Spec, dir):
			continue
		case self.Labels == nil:
			possible = append(possible, name)
			continue
		case !selects(&pol.Spec.PodSelector, self.Labels):
			continue
		}
		selecting = append(selecting, name)
		if policyAdmits(pol, dir, peer, p) {
			h.Decision, h.Rule, h.selected = Allow, name, true
			h.Reason = fmt.Sprintf("%s %s allows %s", pol.Kind, name, describe(p))
			return h
		}
	}
	switch {
	case len(unread) > 0:
		h.Decision, h.Reason = NotChecked, fmt.Sprintf("%s could not be read, so what it allows is not known", strings.Join(unread, ", "))
		return h
	case len(possible) > 0:
		h.Decision, h.Reason = NotChecked, fmt.Sprintf("the VM's pod labels are not known (is it running?), so it cannot be told whether %s select it", strings.Join(possible, ", "))
		return h
	case len(selecting) == 0:
		h.Decision, h.Reason = Allow, "no network policy selects this VM"
		return h
	}
	h.Decision, h.selected = Deny, true
	h.Reason = fmt.Sprintf("%s select this VM and none allows %s", strings.Join(selecting, ", "), describe(p))
	return h
}

// AdminPolicyHop is a hop for the admin network policies that could select the
// VM. This release does not judge them, so the verdict cannot rest on them.
func AdminPolicyHop(n int) (Hop, bool) {
	if n == 0 {
		return Hop{}, false
	}
	h := hop("ovn", "adminPolicy", "admin network policies", "in")
	h.Decision = NotChecked
	h.Reason = fmt.Sprintf("%d admin network policies could apply to this VM; this tool does not check them yet", n)
	return h, true
}

func forNetwork(pol Policy, network string) bool {
	if pol.Kind == "NetworkPolicy" {
		return network == ""
	}
	for _, n := range pol.Networks {
		if n == network {
			return true
		}
	}
	return false
}

// hasType: with no policyTypes, a policy is for Ingress, and for Egress too
// when it has egress rules.
func hasType(spec networkingv1.NetworkPolicySpec, dir string) bool {
	want := networkingv1.PolicyTypeIngress
	if dir == "out" {
		want = networkingv1.PolicyTypeEgress
	}
	if len(spec.PolicyTypes) == 0 {
		return want == networkingv1.PolicyTypeIngress || len(spec.Egress) > 0
	}
	for _, t := range spec.PolicyTypes {
		if t == want {
			return true
		}
	}
	return false
}

func policyAdmits(pol Policy, dir string, peer Endpoint, p Packet) bool {
	if dir == "out" {
		for _, r := range pol.Spec.Egress {
			if peersMatch(r.To, pol.Namespace, peer) && npPortsMatch(r.Ports, p) {
				return true
			}
		}
		return false
	}
	for _, r := range pol.Spec.Ingress {
		if peersMatch(r.From, pol.Namespace, peer) && npPortsMatch(r.Ports, p) {
			return true
		}
	}
	return false
}

// peersMatch: no peers means every peer.
func peersMatch(peers []networkingv1.NetworkPolicyPeer, policyNS string, e Endpoint) bool {
	if len(peers) == 0 {
		return true
	}
	for _, pr := range peers {
		switch {
		case pr.IPBlock != nil:
			if inBlock(pr.IPBlock, e.IP) {
				return true
			}
		case !e.Known:
			// A pod or namespace selector names VMs; an address with no VM
			// cannot match it.
		case pr.NamespaceSelector != nil && pr.PodSelector == nil:
			if selects(pr.NamespaceSelector, e.NamespaceLabels) {
				return true
			}
		case pr.NamespaceSelector != nil:
			if selects(pr.NamespaceSelector, e.NamespaceLabels) && selects(pr.PodSelector, e.Labels) {
				return true
			}
		case pr.PodSelector != nil:
			if e.Namespace == policyNS && selects(pr.PodSelector, e.Labels) {
				return true
			}
		}
	}
	return false
}

func inBlock(b *networkingv1.IPBlock, ip string) bool {
	if !cidrHas(b.CIDR, ip) {
		return false
	}
	for _, ex := range b.Except {
		if cidrHas(ex, ip) {
			return false
		}
	}
	_, err := netip.ParseAddr(ip)
	return err == nil
}

// npPortsMatch: no ports means every port and protocol, ICMP included; a port
// entry is TCP unless it says otherwise. A named port cannot be resolved here
// and does not match.
func npPortsMatch(ports []networkingv1.NetworkPolicyPort, p Packet) bool {
	if len(ports) == 0 {
		return true
	}
	if p.Proto == "icmp" {
		return false
	}
	for _, np := range ports {
		proto := "TCP"
		if np.Protocol != nil {
			proto = string(*np.Protocol)
		}
		if !strings.EqualFold(proto, p.Proto) {
			continue
		}
		if np.Port == nil {
			return true
		}
		if np.Port.StrVal != "" {
			continue
		}
		end := np.Port.IntVal
		if np.EndPort != nil {
			end = *np.EndPort
		}
		if p.DstPort >= np.Port.IntVal && p.DstPort <= end {
			return true
		}
	}
	return false
}

// selects: an empty selector selects everything.
func selects(sel *metav1.LabelSelector, l map[string]string) bool {
	if sel == nil {
		return true
	}
	s, err := metav1.LabelSelectorAsSelector(sel)
	return err == nil && s.Matches(labels.Set(l))
}
