package traceflow

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var (
	adminSelf = Endpoint{IP: "10.128.0.9", Namespace: "app", Labels: map[string]string{"tier": "web"}, NamespaceLabels: map[string]string{"team": "x"}, Known: true}
	adminPeer = Endpoint{IP: "10.128.0.20", Namespace: "db", Labels: map[string]string{"tier": "db"}, NamespaceLabels: map[string]string{"team": "y"}, Known: true}
	adminOut  = Packet{Proto: "tcp", SrcIP: "10.128.0.9", DstIP: "10.128.0.20", DstPort: 5432}
)

func nsSel(k, v string) *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{k: v}}
}

func anp(name string, prio int64, rules ...AdminRule) AdminPolicy {
	return AdminPolicy{
		Kind: "AdminNetworkPolicy", Name: name, Priority: prio,
		Subject: AdminSubject{Namespaces: nsSel("team", "x")},
		Egress:  rules,
	}
}

func toDB(name, action string) AdminRule {
	return AdminRule{Name: name, Action: action, Peers: []AdminPeer{{Namespaces: nsSel("team", "y")}}}
}

func TestAdmin_NoPolicyNoMatch(t *testing.T) {
	v := EvalAdmin(nil, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut)
	if v.Outcome != AdminNoMatch {
		t.Fatalf("outcome %s", v.Outcome)
	}
}

func TestAdmin_DenyRuleNamesPolicyAndRule(t *testing.T) {
	v := EvalAdmin([]AdminPolicy{anp("no-db", 10, toDB("block-db", "Deny"))}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut)
	if v.Outcome != AdminDenied || v.Policy != "no-db" || v.Rule != "block-db" {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_LowerPriorityNumberWins(t *testing.T) {
	ps := []AdminPolicy{anp("late-deny", 50, toDB("d", "Deny")), anp("early-allow", 5, toDB("a", "Allow"))}
	v := EvalAdmin(ps, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut)
	if v.Outcome != AdminAllowed || v.Policy != "early-allow" {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_PassLeavesTheDecisionToNetworkPolicies(t *testing.T) {
	ps := []AdminPolicy{anp("pass", 5, toDB("p", "Pass")), anp("deny", 6, toDB("d", "Deny"))}
	v := EvalAdmin(ps, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut)
	if v.Outcome != AdminPassed || v.Policy != "pass" {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_RulesRunInOrderWithinAPolicy(t *testing.T) {
	v := EvalAdmin([]AdminPolicy{anp("p", 1, toDB("first", "Allow"), toDB("second", "Deny"))}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut)
	if v.Outcome != AdminAllowed || v.Rule != "first" {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_SubjectThatDoesNotSelectIsIgnored(t *testing.T) {
	p := anp("other-team", 1, toDB("d", "Deny"))
	p.Subject = AdminSubject{Namespaces: nsSel("team", "z")}
	if v := EvalAdmin([]AdminPolicy{p}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminNoMatch {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_PodSubjectNeedsBothSelectors(t *testing.T) {
	p := anp("pods", 1, toDB("d", "Deny"))
	p.Subject = AdminSubject{PodNamespaces: nsSel("team", "x"), Pods: nsSel("tier", "cache")}
	if v := EvalAdmin([]AdminPolicy{p}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminNoMatch {
		t.Fatalf("pod labels differ, got %+v", v)
	}
	p.Subject.Pods = nsSel("tier", "web")
	if v := EvalAdmin([]AdminPolicy{p}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminDenied {
		t.Fatalf("pod labels match, got %+v", v)
	}
}

func TestAdmin_IngressUsesTheIngressRules(t *testing.T) {
	p := anp("in", 1)
	p.Egress = nil
	p.Ingress = []AdminRule{toDB("from-db", "Deny")}
	in := Packet{Proto: "tcp", SrcIP: "10.128.0.20", DstIP: "10.128.0.9", DstPort: 80}
	if v := EvalAdmin([]AdminPolicy{p}, "AdminNetworkPolicy", "in", adminSelf, adminPeer, in); v.Outcome != AdminDenied {
		t.Fatalf("verdict %+v", v)
	}
	if v := EvalAdmin([]AdminPolicy{p}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminNoMatch {
		t.Fatalf("an ingress rule must not judge egress, got %+v", v)
	}
}

func TestAdmin_PortsFilterTheRule(t *testing.T) {
	r := toDB("pg", "Deny")
	r.Ports = []AdminPort{{Proto: "tcp", Start: 5432, End: 5432}}
	ps := []AdminPolicy{anp("p", 1, r)}
	if v := EvalAdmin(ps, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminDenied {
		t.Fatalf("matching port: %+v", v)
	}
	other := adminOut
	other.DstPort = 80
	if v := EvalAdmin(ps, "AdminNetworkPolicy", "out", adminSelf, adminPeer, other); v.Outcome != AdminNoMatch {
		t.Fatalf("other port: %+v", v)
	}
	icmp := Packet{Proto: "icmp", SrcIP: adminSelf.IP, DstIP: adminPeer.IP}
	if v := EvalAdmin(ps, "AdminNetworkPolicy", "out", adminSelf, adminPeer, icmp); v.Outcome != AdminNoMatch {
		t.Fatalf("icmp is not a port protocol: %+v", v)
	}
}

func TestAdmin_PortRange(t *testing.T) {
	r := toDB("range", "Deny")
	r.Ports = []AdminPort{{Proto: "tcp", Start: 5000, End: 6000}}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, r)}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminDenied {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_NetworksPeerMatchesAnAddressWithNoVM(t *testing.T) {
	r := AdminRule{Name: "corp", Action: "Deny", Peers: []AdminPeer{{Networks: []string{"192.0.2.0/24"}}}}
	stranger := Endpoint{IP: "192.0.2.7"}
	p := Packet{Proto: "tcp", SrcIP: adminSelf.IP, DstIP: stranger.IP, DstPort: 443}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, r)}, "AdminNetworkPolicy", "out", adminSelf, stranger, p); v.Outcome != AdminDenied {
		t.Fatalf("verdict %+v", v)
	}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, r)}, "AdminNetworkPolicy", "out", adminSelf, Endpoint{IP: "198.51.100.1"}, p); v.Outcome != AdminNoMatch {
		t.Fatalf("address outside the network: %+v", v)
	}
}

func TestAdmin_NamespacePeerNeverMatchesAnAddressWithNoVM(t *testing.T) {
	stranger := Endpoint{IP: "192.0.2.7"}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, toDB("d", "Deny"))}, "AdminNetworkPolicy", "out", adminSelf, stranger, adminOut); v.Outcome != AdminNoMatch {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_PodPeerNeedsNamespaceAndPodSelectors(t *testing.T) {
	r := AdminRule{Name: "r", Action: "Deny", Peers: []AdminPeer{{PodNamespaces: nsSel("team", "y"), Pods: nsSel("tier", "cache")}}}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, r)}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminNoMatch {
		t.Fatalf("verdict %+v", v)
	}
	r.Peers[0].Pods = nsSel("tier", "db")
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, r)}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminDenied {
		t.Fatalf("verdict %+v", v)
	}
}

// A node or domain-name peer cannot be matched from what this tool knows. A
// rule that might match, ahead of a decision that differs, makes the answer
// unknown.
func TestAdmin_UnjudgeablePeerBeforeADifferentDecisionIsUnknown(t *testing.T) {
	maybe := AdminRule{Name: "nodes", Action: "Deny", Peers: []AdminPeer{{Unjudgeable: true}}}
	stranger := Endpoint{IP: "192.0.2.7"}
	p := Packet{Proto: "tcp", SrcIP: adminSelf.IP, DstIP: stranger.IP, DstPort: 80}
	allowAll := AdminRule{Name: "rest", Action: "Allow"}
	v := EvalAdmin([]AdminPolicy{anp("p", 1, maybe, allowAll)}, "AdminNetworkPolicy", "out", adminSelf, stranger, p)
	if v.Outcome != AdminUnknown || v.Policy != "p" || v.Rule != "nodes" {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_UnjudgeablePeerBeforeTheSameDecisionStaysKnown(t *testing.T) {
	maybe := AdminRule{Name: "nodes", Action: "Deny", Peers: []AdminPeer{{Unjudgeable: true}}}
	stranger := Endpoint{IP: "192.0.2.7"}
	p := Packet{Proto: "tcp", SrcIP: adminSelf.IP, DstIP: stranger.IP, DstPort: 80}
	denyAll := AdminRule{Name: "rest", Action: "Deny"}
	v := EvalAdmin([]AdminPolicy{anp("p", 1, maybe, denyAll)}, "AdminNetworkPolicy", "out", adminSelf, stranger, p)
	if v.Outcome != AdminDenied || v.Rule != "rest" {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_UnjudgeablePeerWithNothingAfterIsUnknown(t *testing.T) {
	maybe := AdminRule{Name: "dns", Action: "Deny", Peers: []AdminPeer{{Unjudgeable: true}}}
	stranger := Endpoint{IP: "192.0.2.7"}
	p := Packet{Proto: "tcp", SrcIP: adminSelf.IP, DstIP: stranger.IP, DstPort: 80}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, maybe)}, "AdminNetworkPolicy", "out", adminSelf, stranger, p); v.Outcome != AdminUnknown {
		t.Fatalf("verdict %+v", v)
	}
}

// A VM is never a node, so a node peer cannot match it.
func TestAdmin_NodePeerDoesNotMatchAKnownVM(t *testing.T) {
	r := AdminRule{Name: "nodes", Action: "Deny", Peers: []AdminPeer{{Unjudgeable: true, NodesOnly: true}}}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, r)}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminNoMatch {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_NamedPortCouldMatch(t *testing.T) {
	r := toDB("named", "Deny")
	r.Ports = []AdminPort{{Named: true}}
	if v := EvalAdmin([]AdminPolicy{anp("p", 1, r)}, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminUnknown {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_PodLabelsUnknownIsUnknown(t *testing.T) {
	self := adminSelf
	self.Labels = nil
	p := anp("pods", 1, toDB("d", "Deny"))
	p.Subject = AdminSubject{PodNamespaces: nsSel("team", "x"), Pods: nsSel("tier", "web")}
	if v := EvalAdmin([]AdminPolicy{p}, "AdminNetworkPolicy", "out", self, adminPeer, adminOut); v.Outcome != AdminUnknown {
		t.Fatalf("verdict %+v", v)
	}
}

func TestAdmin_BaselineIsJudgedApartFromAdminPolicies(t *testing.T) {
	b := AdminPolicy{Kind: "BaselineAdminNetworkPolicy", Name: "default", Subject: AdminSubject{Namespaces: nsSel("team", "x")}, Egress: []AdminRule{toDB("base-deny", "Deny")}}
	ps := []AdminPolicy{b}
	if v := EvalAdmin(ps, "AdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminNoMatch {
		t.Fatalf("baseline judged as an admin policy: %+v", v)
	}
	if v := EvalAdmin(ps, "BaselineAdminNetworkPolicy", "out", adminSelf, adminPeer, adminOut); v.Outcome != AdminDenied || v.Policy != "default" {
		t.Fatalf("baseline verdict %+v", v)
	}
}

func TestAdmin_ReadFromUnstructured(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "policy.networking.k8s.io/v1alpha1", "kind": "AdminNetworkPolicy",
		"metadata": map[string]interface{}{"name": "no-db"},
		"spec": map[string]interface{}{
			"priority": int64(10),
			"subject":  map[string]interface{}{"namespaces": map[string]interface{}{"matchLabels": map[string]interface{}{"team": "x"}}},
			"egress": []interface{}{
				map[string]interface{}{
					"name": "block-db", "action": "Deny",
					"to": []interface{}{
						map[string]interface{}{"namespaces": map[string]interface{}{"matchLabels": map[string]interface{}{"team": "y"}}},
						map[string]interface{}{"nodes": map[string]interface{}{}},
						map[string]interface{}{"networks": []interface{}{"192.0.2.0/24"}},
					},
					"ports": []interface{}{
						map[string]interface{}{"portNumber": map[string]interface{}{"protocol": "TCP", "port": int64(5432)}},
						map[string]interface{}{"portRange": map[string]interface{}{"protocol": "TCP", "start": int64(6000), "end": int64(6010)}},
						map[string]interface{}{"namedPort": "pg"},
					},
				},
			},
		},
	}}
	p, err := AdminPolicyFromUnstructured(u)
	if err != nil {
		t.Fatal(err)
	}
	if p.Kind != "AdminNetworkPolicy" || p.Name != "no-db" || p.Priority != 10 || len(p.Egress) != 1 {
		t.Fatalf("policy %+v", p)
	}
	r := p.Egress[0]
	if r.Name != "block-db" || r.Action != "Deny" || len(r.Peers) != 3 || len(r.Ports) != 3 {
		t.Fatalf("rule %+v", r)
	}
	if r.Peers[0].Namespaces == nil || !r.Peers[1].Unjudgeable || !r.Peers[1].NodesOnly || len(r.Peers[2].Networks) != 1 {
		t.Fatalf("peers %+v", r.Peers)
	}
	if r.Ports[0].Start != 5432 || r.Ports[0].End != 5432 || r.Ports[1].End != 6010 || !r.Ports[2].Named {
		t.Fatalf("ports %+v", r.Ports)
	}
}

func TestAdmin_UnreadableObjectIsAnError(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"kind": "AdminNetworkPolicy", "metadata": map[string]interface{}{"name": "bad"},
		"spec": map[string]interface{}{"priority": "high"},
	}}
	if _, err := AdminPolicyFromUnstructured(u); err == nil {
		t.Fatal("a priority that is not a number must be an error")
	}
}
