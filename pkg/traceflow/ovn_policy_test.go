package traceflow

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const nad = "a/vlan250"

var (
	self  = Endpoint{IP: "10.0.0.5", Namespace: "a", Labels: map[string]string{"kubevirt.io/domain": "web", "tier": "web"}, Known: true}
	known = Endpoint{IP: "10.0.0.9", Namespace: "a", Labels: map[string]string{"tier": "app"}, NamespaceLabels: map[string]string{"team": "x"}, Known: true}
	stray = Endpoint{IP: "10.0.0.77"}
	in443 = Packet{Proto: "tcp", SrcIP: "10.0.0.9", DstIP: "10.0.0.5", DstPort: 443}
)

func port(n int32) networkingv1.NetworkPolicyPort {
	p := intstr.FromInt32(n)
	return networkingv1.NetworkPolicyPort{Port: &p}
}

func mnp(name string, spec networkingv1.NetworkPolicySpec) Policy {
	return Policy{Kind: "MultiNetworkPolicy", Namespace: "a", Name: name, Spec: spec, Networks: []string{nad}}
}

func selectWeb() metav1.LabelSelector {
	return metav1.LabelSelector{MatchLabels: map[string]string{"tier": "web"}}
}

func TestPolicies_NoneSelectsAllows(t *testing.T) {
	h := EvalPolicies(nil, nad, "in", self, known, in443)
	if h.Decision != Allow || h.Kind != "ovnPolicy" {
		t.Fatalf("hop %+v", h)
	}
}

func TestPolicies_SelectedMeansDefaultDeny(t *testing.T) {
	ps := []Policy{mnp("lockdown", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}})}
	h := EvalPolicies(ps, nad, "in", self, known, in443)
	if h.Decision != Deny || !strings.Contains(h.Reason, "a/lockdown") {
		t.Fatalf("hop %+v", h)
	}
}

func TestPolicies_PodSelectorPeer(t *testing.T) {
	ps := []Policy{mnp("from-app", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), Ingress: []networkingv1.NetworkPolicyIngressRule{{
		From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "app"}}}},
	}}})}
	if h := EvalPolicies(ps, nad, "in", self, known, in443); h.Decision != Allow || h.Rule != "a/from-app" {
		t.Fatalf("known peer: %+v", h)
	}
	p := in443
	p.SrcIP = stray.IP
	if h := EvalPolicies(ps, nad, "in", self, stray, p); h.Decision != Deny {
		t.Fatalf("an address with no VM matched a pod selector: %+v", h)
	}
}

func TestPolicies_NamespaceSelectorPeer(t *testing.T) {
	ps := []Policy{mnp("from-team", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), Ingress: []networkingv1.NetworkPolicyIngressRule{{
		From: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "x"}}}},
	}}})}
	if h := EvalPolicies(ps, nad, "in", self, known, in443); h.Decision != Allow {
		t.Fatalf("hop %+v", h)
	}
}

func TestPolicies_IPBlockExcept(t *testing.T) {
	ps := []Policy{mnp("block", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), Ingress: []networkingv1.NetworkPolicyIngressRule{{
		From: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "10.0.0.0/24", Except: []string{"10.0.0.9/32"}}}},
	}}})}
	if h := EvalPolicies(ps, nad, "in", self, known, in443); h.Decision != Deny {
		t.Fatalf("excepted: %+v", h)
	}
	p := in443
	p.SrcIP = stray.IP
	if h := EvalPolicies(ps, nad, "in", self, stray, p); h.Decision != Allow {
		t.Fatalf("inside the block: %+v", h)
	}
}

func TestPolicies_PortsAndProtocol(t *testing.T) {
	udp := corev1.ProtocolUDP
	p53 := port(53)
	p53.Protocol = &udp
	ps := []Policy{mnp("ports", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), Ingress: []networkingv1.NetworkPolicyIngressRule{{
		Ports: []networkingv1.NetworkPolicyPort{port(443), p53},
	}}})}
	if h := EvalPolicies(ps, nad, "in", self, known, in443); h.Decision != Allow {
		t.Fatalf("tcp 443: %+v", h)
	}
	p := in443
	p.Proto = "udp"
	if h := EvalPolicies(ps, nad, "in", self, known, p); h.Decision != Deny {
		t.Fatalf("udp 443: %+v", h)
	}
	p.Proto = "icmp"
	if h := EvalPolicies(ps, nad, "in", self, known, p); h.Decision != Deny {
		t.Fatalf("icmp against a port list: %+v", h)
	}
}

func TestPolicies_EgressDirection(t *testing.T) {
	ps := []Policy{mnp("egress", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}})}
	out := Packet{Proto: "tcp", SrcIP: "10.0.0.5", DstIP: "1.2.3.4", DstPort: 443}
	if h := EvalPolicies(ps, nad, "out", self, Endpoint{IP: "1.2.3.4"}, out); h.Decision != Deny {
		t.Fatalf("egress: %+v", h)
	}
	if h := EvalPolicies(ps, nad, "in", self, known, in443); h.Decision != Allow {
		t.Fatalf("an egress-only policy judged ingress: %+v", h)
	}
}

func TestPolicies_NetworkScoping(t *testing.T) {
	p := mnp("other-net", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}})
	p.Networks = []string{"a/vlan999"}
	if h := EvalPolicies([]Policy{p}, nad, "in", self, known, in443); h.Decision != Allow {
		t.Fatalf("hop %+v", h)
	}
	np := Policy{Kind: "NetworkPolicy", Namespace: "a", Name: "pod-net", Spec: p.Spec}
	if h := EvalPolicies([]Policy{np}, nad, "in", self, known, in443); h.Decision != Allow {
		t.Fatalf("a NetworkPolicy judged a secondary network: %+v", h)
	}
	if h := EvalPolicies([]Policy{np}, "", "in", self, known, in443); h.Decision != Deny {
		t.Fatalf("a NetworkPolicy must judge the primary network: %+v", h)
	}
}

func TestPolicies_SkipsOperatorPolicies(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.cni.cncf.io/v1beta1", "kind": "MultiNetworkPolicy",
		"metadata": map[string]interface{}{"name": "fw", "namespace": "a",
			"labels":      map[string]interface{}{"vpc.rovs.ibm.com/managed-by": "x"},
			"annotations": map[string]interface{}{"k8s.v1.cni.cncf.io/policy-for": "vlan250"}},
		"spec": map[string]interface{}{"podSelector": map[string]interface{}{}, "policyTypes": []interface{}{"Ingress"}},
	}}
	p, err := PolicyFromUnstructured(u)
	if err != nil || !p.Managed || len(p.Networks) != 1 || p.Networks[0] != nad {
		t.Fatalf("policy %+v err %v", p, err)
	}
	if h := EvalPolicies([]Policy{p}, nad, "in", self, known, in443); h.Decision != Allow {
		t.Fatalf("an operator policy was judged here: %+v", h)
	}
}

func TestAdminPolicyHop(t *testing.T) {
	if _, ok := AdminPolicyHop(0); ok {
		t.Fatal("a hop for no admin policies")
	}
	h, ok := AdminPolicyHop(2)
	if !ok || h.Decision != NotChecked || !h.decides || h.Kind != "adminPolicy" {
		t.Fatalf("hop %+v", h)
	}
}

// A VM whose pod labels are not known cannot be matched against a policy's
// selector: if a policy could apply, the hop is not checked.
func TestPolicies_UnknownLabelsNotChecked(t *testing.T) {
	ps := []Policy{mnp("lockdown", networkingv1.NetworkPolicySpec{PodSelector: selectWeb(), PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}})}
	s := self
	s.Labels = nil
	if h := EvalPolicies(ps, nad, "in", s, known, in443); h.Decision != NotChecked {
		t.Fatalf("hop %+v", h)
	}
	if h := EvalPolicies(nil, nad, "in", s, known, in443); h.Decision != Allow {
		t.Fatalf("no policy at all: %+v", h)
	}
}

// A policy that could not be read cannot be shown to allow.
func TestPolicies_UnreadableNotChecked(t *testing.T) {
	ps := []Policy{{Kind: "MultiNetworkPolicy", Namespace: "a", Name: "broken", Networks: []string{nad}, Unreadable: true}}
	if h := EvalPolicies(ps, nad, "in", self, known, in443); h.Decision != NotChecked || !strings.Contains(h.Reason, "a/broken") {
		t.Fatalf("hop %+v", h)
	}
}

func TestPolicyFromUnstructured_BadSpecIsUnreadable(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.cni.cncf.io/v1beta1", "kind": "MultiNetworkPolicy",
		"metadata": map[string]interface{}{"name": "bad", "namespace": "a", "annotations": map[string]interface{}{"k8s.v1.cni.cncf.io/policy-for": "vlan250"}},
		"spec":     map[string]interface{}{"podSelector": "not-a-selector"},
	}}
	p, err := PolicyFromUnstructured(u)
	if err == nil || !p.Unreadable || len(p.Networks) != 1 {
		t.Fatalf("policy %+v err %v", p, err)
	}
}
