package traceflow

import (
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// Admin policy kinds.
const (
	KindAdminNetworkPolicy         = "AdminNetworkPolicy"
	KindBaselineAdminNetworkPolicy = "BaselineAdminNetworkPolicy"
)

// AdminPolicy is an AdminNetworkPolicy or a BaselineAdminNetworkPolicy, read
// down to what a trace needs. A baseline policy has no priority.
type AdminPolicy struct {
	Kind, Name      string
	Priority        int64
	Subject         AdminSubject
	Ingress, Egress []AdminRule
}

// AdminSubject is the pods a policy applies to: every pod in the namespaces
// Namespaces selects, or the pods Pods selects in the namespaces PodNamespaces
// selects.
type AdminSubject struct {
	Namespaces, PodNamespaces, Pods *metav1.LabelSelector
}

// AdminRule is one rule. Action is Allow, Deny or Pass. No peers means every
// peer; no ports means every port.
type AdminRule struct {
	Name, Action string
	Peers        []AdminPeer
	Ports        []AdminPort
}

// AdminPeer is one peer of a rule: the VMs in selected namespaces, the VMs
// selected in selected namespaces, or an address range. Unjudgeable is a node
// or domain-name peer, which cannot be matched from what a trace knows;
// NodesOnly is the node peer, which never matches a VM.
type AdminPeer struct {
	Namespaces, PodNamespaces, Pods *metav1.LabelSelector
	Networks                        []string
	Unjudgeable, NodesOnly          bool
}

// AdminPort is a port number or range of one protocol. A named port cannot be
// resolved here.
type AdminPort struct {
	Proto      string
	Start, End int32
	Named      bool
}

// AdminOutcome is what a set of admin policies decides for a packet.
type AdminOutcome string

const (
	// AdminNoMatch: no rule of any policy applies.
	AdminNoMatch AdminOutcome = "no-match"
	AdminAllowed AdminOutcome = "allowed"
	AdminDenied  AdminOutcome = "denied"
	// AdminPassed: a rule hands the decision to the network policies.
	AdminPassed AdminOutcome = "passed"
	// AdminUnknown: a rule might apply and this tool cannot tell.
	AdminUnknown AdminOutcome = "unknown"
)

// AdminVerdict is the outcome and the policy and rule that caused it.
type AdminVerdict struct {
	Outcome      AdminOutcome
	Policy, Rule string
	Reason       string
}

type tri int

const (
	no tri = iota
	maybe
	yes
)

func and(a, b tri) tri {
	if a < b {
		return a
	}
	return b
}

// EvalAdmin judges a packet at self's port by the policies of one kind (admin
// network policies, or baseline ones). Policies run by priority, lowest number
// first, and rules in order; the first rule that matches decides. A rule that
// might match, and has a different action from the rule that does, makes the
// answer unknown.
func EvalAdmin(policies []AdminPolicy, kind, dir string, self, peer Endpoint, p Packet) AdminVerdict {
	var of []AdminPolicy
	for _, pol := range policies {
		if pol.Kind == kind {
			of = append(of, pol)
		}
	}
	sort.SliceStable(of, func(i, j int) bool {
		if of[i].Priority != of[j].Priority {
			return of[i].Priority < of[j].Priority
		}
		return of[i].Name < of[j].Name
	})
	var unsure *AdminVerdict
	var unsureAction string
	for _, pol := range of {
		switch subjectMatch(pol.Subject, self) {
		case no:
			continue
		case maybe:
			return AdminVerdict{Outcome: AdminUnknown, Policy: pol.Name, Reason: "the VM's labels are not known (is it running?), so it cannot be told whether the policy applies"}
		}
		rules := pol.Egress
		if dir == "in" {
			rules = pol.Ingress
		}
		for _, r := range rules {
			switch and(peersMatch2(r.Peers, peer), portsMatch2(r.Ports, p)) {
			case no:
				continue
			case maybe:
				if unsure == nil {
					unsure = &AdminVerdict{Outcome: AdminUnknown, Policy: pol.Name, Rule: r.Name, Reason: "the rule names a peer or port this tool cannot match (a node, a domain name or a named port)"}
					unsureAction = r.Action
				} else if unsureAction != r.Action {
					unsureAction = ""
				}
				continue
			}
			if unsure != nil && unsureAction != r.Action {
				return *unsure
			}
			v := AdminVerdict{Policy: pol.Name, Rule: r.Name}
			switch r.Action {
			case "Allow":
				v.Outcome = AdminAllowed
			case "Deny":
				v.Outcome = AdminDenied
			default:
				v.Outcome = AdminPassed
			}
			return v
		}
	}
	if unsure != nil {
		return *unsure
	}
	return AdminVerdict{Outcome: AdminNoMatch}
}

func subjectMatch(s AdminSubject, self Endpoint) tri {
	switch {
	case s.Namespaces != nil:
		if self.NamespaceLabels == nil {
			return maybe
		}
		return boolTri(selects(s.Namespaces, self.NamespaceLabels))
	case s.Pods != nil:
		if self.NamespaceLabels == nil || self.Labels == nil {
			return maybe
		}
		return boolTri(selects(s.PodNamespaces, self.NamespaceLabels) && selects(s.Pods, self.Labels))
	}
	return no
}

func boolTri(b bool) tri {
	if b {
		return yes
	}
	return no
}

func peersMatch2(peers []AdminPeer, e Endpoint) tri {
	if len(peers) == 0 {
		return yes
	}
	best := no
	for _, pr := range peers {
		m := no
		switch {
		case pr.Unjudgeable:
			if !pr.NodesOnly || !e.Known {
				m = maybe
			}
		case len(pr.Networks) > 0:
			for _, n := range pr.Networks {
				if cidrHas(n, e.IP) {
					m = yes
				}
			}
		case !e.Known:
			// A namespace or pod selector names VMs; an address with no VM
			// cannot match it.
		case pr.Namespaces != nil:
			m = boolTri(selects(pr.Namespaces, e.NamespaceLabels))
		case pr.Pods != nil:
			m = boolTri(selects(pr.PodNamespaces, e.NamespaceLabels) && selects(pr.Pods, e.Labels))
		}
		if m > best {
			best = m
		}
	}
	return best
}

func portsMatch2(ports []AdminPort, p Packet) tri {
	if len(ports) == 0 {
		return yes
	}
	if p.Proto == "icmp" {
		return no
	}
	best := no
	for _, ap := range ports {
		switch {
		case ap.Named:
			if maybe > best {
				best = maybe
			}
		case strings.EqualFold(ap.Proto, p.Proto) && p.DstPort >= ap.Start && p.DstPort <= ap.End:
			return yes
		}
	}
	return best
}

// AdminPolicyFromUnstructured reads an AdminNetworkPolicy or a
// BaselineAdminNetworkPolicy.
func AdminPolicyFromUnstructured(u *unstructured.Unstructured) (AdminPolicy, error) {
	p := AdminPolicy{Kind: u.GetKind(), Name: u.GetName()}
	fail := func(err error) (AdminPolicy, error) {
		return p, fmt.Errorf("%s %s: %w", p.Kind, p.Name, err)
	}
	spec, _ := u.Object["spec"].(map[string]interface{})
	if raw, ok := spec["priority"]; ok {
		n, ok := asInt(raw)
		if !ok {
			return fail(fmt.Errorf("priority is not a number"))
		}
		p.Priority = n
	}
	subj, _ := spec["subject"].(map[string]interface{})
	var err error
	if p.Subject.Namespaces, err = selectorAt(subj, "namespaces"); err != nil {
		return fail(err)
	}
	if pods, ok := subj["pods"].(map[string]interface{}); ok {
		if p.Subject.PodNamespaces, err = selectorAt(pods, "namespaceSelector"); err != nil {
			return fail(err)
		}
		if p.Subject.Pods, err = selectorAt(pods, "podSelector"); err != nil {
			return fail(err)
		}
	}
	if p.Ingress, err = rulesAt(spec, "ingress", "from"); err != nil {
		return fail(err)
	}
	if p.Egress, err = rulesAt(spec, "egress", "to"); err != nil {
		return fail(err)
	}
	return p, nil
}

func rulesAt(spec map[string]interface{}, key, peersKey string) ([]AdminRule, error) {
	list, _ := spec[key].([]interface{})
	var out []AdminRule
	for _, item := range list {
		m, _ := item.(map[string]interface{})
		r := AdminRule{}
		r.Name, _ = m["name"].(string)
		r.Action, _ = m["action"].(string)
		peers, _ := m[peersKey].([]interface{})
		for _, raw := range peers {
			pm, _ := raw.(map[string]interface{})
			peer := AdminPeer{}
			var err error
			if peer.Namespaces, err = selectorAt(pm, "namespaces"); err != nil {
				return nil, err
			}
			if pods, ok := pm["pods"].(map[string]interface{}); ok {
				if peer.PodNamespaces, err = selectorAt(pods, "namespaceSelector"); err != nil {
					return nil, err
				}
				if peer.Pods, err = selectorAt(pods, "podSelector"); err != nil {
					return nil, err
				}
			}
			if nets, ok := pm["networks"].([]interface{}); ok {
				for _, n := range nets {
					peer.Networks = append(peer.Networks, fmt.Sprint(n))
				}
			}
			if _, ok := pm["nodes"]; ok {
				peer.Unjudgeable, peer.NodesOnly = true, true
			}
			if _, ok := pm["domainNames"]; ok {
				peer.Unjudgeable = true
			}
			r.Peers = append(r.Peers, peer)
		}
		ports, _ := m["ports"].([]interface{})
		for _, raw := range ports {
			pm, _ := raw.(map[string]interface{})
			if num, ok := pm["portNumber"].(map[string]interface{}); ok {
				port, _ := asInt(num["port"])
				proto, _ := num["protocol"].(string)
				r.Ports = append(r.Ports, AdminPort{Proto: proto, Start: int32(port), End: int32(port)})
			} else if rng, ok := pm["portRange"].(map[string]interface{}); ok {
				start, _ := asInt(rng["start"])
				end, _ := asInt(rng["end"])
				proto, _ := rng["protocol"].(string)
				r.Ports = append(r.Ports, AdminPort{Proto: proto, Start: int32(start), End: int32(end)})
			} else {
				r.Ports = append(r.Ports, AdminPort{Named: true})
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func selectorAt(m map[string]interface{}, key string) (*metav1.LabelSelector, error) {
	raw, ok := m[key].(map[string]interface{})
	if !ok {
		return nil, nil
	}
	var sel metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &sel); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return &sel, nil
}

func asInt(v interface{}) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	}
	return 0, false
}
