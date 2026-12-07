package networkgateway

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func policyOf(t *testing.T, r *Reconciler, ns string) *networkingv1.NetworkPolicy {
	t.Helper()
	np := &networkingv1.NetworkPolicy{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: routerPolicyName}, np); err != nil {
		t.Fatalf("get policy: %v", err)
	}
	return np
}

// portsFor returns the ports of the ingress rule that admits the pods with the
// given component label from the operator namespace. Namespace and pod
// selectors sit in one peer, so a pod must match both.
func portsFor(t *testing.T, np *networkingv1.NetworkPolicy, component string) map[int32]bool {
	t.Helper()
	var found *networkingv1.NetworkPolicyIngressRule
	for i := range np.Spec.Ingress {
		for _, p := range np.Spec.Ingress[i].From {
			if p.NamespaceSelector != nil && p.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "rovs-op" &&
				p.PodSelector != nil && p.PodSelector.MatchLabels["app.kubernetes.io/component"] == component {
				found = &np.Spec.Ingress[i]
			}
		}
	}
	if found == nil {
		t.Fatalf("no ingress rule for the %s pods of the operator namespace: %+v", component, np.Spec.Ingress)
	}
	ports := map[int32]bool{}
	for _, p := range found.Ports {
		ports[p.Port.IntVal] = true
	}
	return ports
}

func TestEnsureRouterNetworkPolicy_OnlyTheOperatorPodsReachTheAgentAndStatusPorts(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	if err := r.ensureRouterNetworkPolicy(context.Background(), "tenant-a"); err != nil {
		t.Fatal(err)
	}
	np := policyOf(t, r, "tenant-a")
	if got := np.Spec.PodSelector.MatchLabels["vpc.rovs.ibm.com/managed-by"]; got != "networkgateway" {
		t.Errorf("the policy must select router pods only, got selector %v", np.Spec.PodSelector.MatchLabels)
	}
	ports := portsFor(t, np, "operator")
	if len(ports) != 2 || !ports[statusPort] || !ports[agentPort] {
		t.Errorf("the operator may reach only the status and agent ports, got %v", ports)
	}
}

func TestEnsureRouterNetworkPolicy_TheBFFReachesTheStatusPortOnly(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	if err := r.ensureRouterNetworkPolicy(context.Background(), "tenant-a"); err != nil {
		t.Fatal(err)
	}
	ports := portsFor(t, policyOf(t, r, "tenant-a"), "bff")
	if len(ports) != 1 || !ports[statusPort] {
		t.Errorf("the BFF may read the status port and nothing else, got %v", ports)
	}
}

func TestEnsureRouterNetworkPolicy_NoOtherPodOfTheOperatorNamespaceReachesTheAgentOrStatusPort(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	if err := r.ensureRouterNetworkPolicy(context.Background(), "tenant-a"); err != nil {
		t.Fatal(err)
	}
	for _, rule := range policyOf(t, r, "tenant-a").Spec.Ingress {
		guarded := false
		for _, p := range rule.Ports {
			if p.Port != nil && p.EndPort == nil && (p.Port.IntVal == statusPort || p.Port.IntVal == agentPort) {
				guarded = true
			}
		}
		if !guarded {
			continue
		}
		for _, peer := range rule.From {
			c := ""
			if peer.PodSelector != nil {
				c = peer.PodSelector.MatchLabels["app.kubernetes.io/component"]
			}
			if c != "operator" && c != "bff" {
				t.Errorf("a peer without the operator or bff label reaches the status or agent port: %+v", peer)
			}
		}
	}
}

func TestEnsureRouterNetworkPolicy_KeepsMonitoringScrapesWorking(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	if err := r.ensureRouterNetworkPolicy(context.Background(), "tenant-a"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, rule := range policyOf(t, r, "tenant-a").Spec.Ingress {
		for _, p := range rule.From {
			if p.NamespaceSelector != nil {
				seen[p.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"]] = true
			}
		}
	}
	if !seen["openshift-monitoring"] || !seen["openshift-user-workload-monitoring"] {
		t.Errorf("the metrics sidecar must stay scrapeable, got namespaces %v", seen)
	}
}

func TestEnsureRouterNetworkPolicy_PutsBackAnEditedPolicy(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	ctx := context.Background()
	if err := r.ensureRouterNetworkPolicy(ctx, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	np := policyOf(t, r, "tenant-a")
	np.Spec.Ingress = nil // a namespace editor opens the agent to nobody, or to everybody
	np.Spec.PodSelector.MatchLabels = map[string]string{"x": "y"}
	if err := r.Update(ctx, np); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureRouterNetworkPolicy(ctx, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	back := policyOf(t, r, "tenant-a")
	if len(back.Spec.Ingress) == 0 || back.Spec.PodSelector.MatchLabels["vpc.rovs.ibm.com/managed-by"] != "networkgateway" {
		t.Errorf("an edited policy must be put back, got %+v", back.Spec)
	}
}

func TestGatewaysOfRouterPolicy_WakesTheGatewaysOfThatNamespaceOnly(t *testing.T) {
	a, b, other := makeTestVNG("a", "tenant-a"), makeTestVNG("b", "tenant-a"), makeTestVNG("c", "tenant-b")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(a, b, other).Build()}
	ctx := context.Background()

	mine := &networkingv1.NetworkPolicy{}
	mine.Name, mine.Namespace = routerPolicyName, "tenant-a"
	if got := r.gatewaysOfRouterPolicy(ctx, mine); len(got) != 2 {
		t.Errorf("an edit of our policy must wake both gateways of its namespace, got %v", got)
	}
	foreign := &networkingv1.NetworkPolicy{}
	foreign.Name, foreign.Namespace = "someone-elses", "tenant-a"
	if got := r.gatewaysOfRouterPolicy(ctx, foreign); len(got) != 0 {
		t.Errorf("a policy of ours only: others must wake nothing, got %v", got)
	}
}

func TestEnsurePod_KeepsTheRouterPolicyForEveryGateway(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	for name, ha := range map[string]*v1alpha1.GatewayHA{"single pod": nil, "high availability": {Mode: "ActiveStandby"}} {
		gw := makeTestVNG("gw", "tenant-a")
		gw.Spec.HighAvailability = ha
		scheme := newTestScheme()
		r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw).Build(), Scheme: scheme, ClusterID: "c", GatewayImage: testRouterImage}
		if _, err := r.ensurePod(context.Background(), gw); err != nil {
			t.Fatalf("%s: ensurePod: %v", name, err)
		}
		np := &networkingv1.NetworkPolicy{}
		if err := r.Get(context.Background(), types.NamespacedName{Namespace: "tenant-a", Name: routerPolicyName}, np); err != nil {
			t.Errorf("%s: the status port is always guarded, so the policy must exist: %v", name, err)
		}
	}
}

func TestEnsureRouterNetworkPolicy_NoRuleLetsPodsByLabelReachRouterPods(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	if err := r.ensureRouterNetworkPolicy(context.Background(), "tenant-a"); err != nil {
		t.Fatal(err)
	}
	for _, rule := range policyOf(t, r, "tenant-a").Spec.Ingress {
		for _, p := range rule.From {
			// A pod label alone matches pods in the router's own namespace, where
			// a tenant sets labels. It is safe only together with the operator
			// namespace selector in the same peer.
			if p.PodSelector != nil && p.NamespaceSelector == nil {
				t.Errorf("a label an editor can set must not open a port on a router pod: %+v", rule)
			}
		}
	}
}

func memberPodFor(gw *v1alpha1.VPCNetworkGateway, name, ip string) *corev1.Pod {
	yes := true
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: gw.Namespace, OwnerReferences: []metav1.OwnerReference{
			{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: gw.Name, UID: gw.UID, Controller: &yes}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip},
	}
}

func syncPolicyOf(t *testing.T, r *Reconciler, gw *v1alpha1.VPCNetworkGateway) *networkingv1.NetworkPolicy {
	t.Helper()
	np := &networkingv1.NetworkPolicy{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: gw.Namespace, Name: syncPolicyName(gw)}, np); err != nil {
		t.Fatal(err)
	}
	return np
}

func sourcesOf(np *networkingv1.NetworkPolicy) map[string]bool {
	out := map[string]bool{}
	for _, rule := range np.Spec.Ingress {
		for _, p := range rule.From {
			if p.IPBlock != nil {
				out[p.IPBlock.CIDR] = true
			}
		}
	}
	return out
}

func TestEnsureSyncPolicy_AllowsConntrackOnlyFromTheTwoMembersCurrentAddresses(t *testing.T) {
	gw := haGateway()
	gw.UID = "uid-gw"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0, PodIP: "10.9.9.9"}, {Index: 1, PodIP: "10.9.9.8"}}} // stale copies: never used
	scheme := newTestScheme()
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw, memberPodFor(gw, "vng-gw", "172.30.0.4"), memberPodFor(gw, "vngb-gw", "172.30.0.5")).Build(), Scheme: scheme}
	if err := r.ensureSyncPolicy(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	np := syncPolicyOf(t, r, gw)
	if np.Spec.PodSelector.MatchLabels["app"] != "vng-gw" {
		t.Errorf("selects this gateway's pods only, got %v", np.Spec.PodSelector.MatchLabels)
	}
	if len(np.Spec.Ingress) != 1 || len(np.Spec.Ingress[0].Ports) != 1 {
		t.Fatalf("one rule, one port: %+v", np.Spec.Ingress)
	}
	for _, p := range np.Spec.Ingress[0].From {
		if p.IPBlock == nil || p.PodSelector != nil || p.NamespaceSelector != nil {
			t.Fatalf("sources are addresses, nothing selected by label: %+v", p)
		}
	}
	got := sourcesOf(np)
	if len(got) != 2 || !got["172.30.0.4/32"] || !got["172.30.0.5/32"] {
		t.Errorf("sources must be the pods' current addresses, not status copies: %v", got)
	}
	if len(np.OwnerReferences) != 1 || np.OwnerReferences[0].UID != "uid-gw" {
		t.Errorf("the policy goes with the gateway, owner = %+v", np.OwnerReferences)
	}
}

func TestEnsureSyncPolicy_FollowsAMemberToItsNewAddressAndDropsOneThatIsGone(t *testing.T) {
	gw := haGateway()
	gw.UID = "uid-gw"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0}, {Index: 1}}}
	scheme := newTestScheme()
	p0, p1 := memberPodFor(gw, "vng-gw", "172.30.0.4"), memberPodFor(gw, "vngb-gw", "172.30.0.5")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw, p0, p1).Build(), Scheme: scheme}
	ctx := context.Background()
	if err := r.ensureSyncPolicy(ctx, gw); err != nil {
		t.Fatal(err)
	}
	p1.Status.PodIP = "172.30.0.77"
	if err := r.Status().Update(ctx, p1); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureSyncPolicy(ctx, gw); err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(syncPolicyOf(t, r, gw)); !got["172.30.0.77/32"] || got["172.30.0.5/32"] {
		t.Errorf("the policy follows the member to its new address: %v", got)
	}
	if err := r.Delete(ctx, p1); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureSyncPolicy(ctx, gw); err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(syncPolicyOf(t, r, gw)); len(got) != 1 || !got["172.30.0.4/32"] {
		t.Errorf("a gone member's address (which another pod may get next) is no longer allowed: %v", got)
	}
}

func TestEnsureSyncPolicy_StateSyncOffClosesThePortInsteadOfLeavingItOpen(t *testing.T) {
	gw := haGateway()
	gw.UID = "uid-gw"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0}, {Index: 1}}}
	scheme := newTestScheme()
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw, memberPodFor(gw, "vng-gw", "172.30.0.4"), memberPodFor(gw, "vngb-gw", "172.30.0.5")).Build(), Scheme: scheme}
	ctx := context.Background()
	if err := r.ensureSyncPolicy(ctx, gw); err != nil {
		t.Fatal(err)
	}
	gw.Spec.HighAvailability.StateSync = &v1alpha1.HAStateSync{Enabled: false}
	if err := r.ensureSyncPolicy(ctx, gw); err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(syncPolicyOf(t, r, gw)); len(got) != 0 {
		t.Errorf("with state sync off nothing may reach the port: %v", got)
	}
}

// covers says whether a rule's ports include port (a single port or a range).
func covers(rule networkingv1.NetworkPolicyIngressRule, port int32) bool {
	if len(rule.Ports) == 0 {
		return true
	}
	for _, p := range rule.Ports {
		lo := p.Port.IntVal
		hi := lo
		if p.EndPort != nil {
			hi = *p.EndPort
		}
		if port >= lo && port <= hi {
			return true
		}
	}
	return false
}

// Monitoring may scrape the metrics sidecar, whatever port the gateway chose,
// but the namespaces it runs in have no business at the status or agent port.
func TestEnsureRouterNetworkPolicy_MonitoringCannotReachTheAgentOrStatusPort(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "rovs-op")
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	if err := r.ensureRouterNetworkPolicy(context.Background(), "tenant-a"); err != nil {
		t.Fatal(err)
	}
	for _, rule := range policyOf(t, r, "tenant-a").Spec.Ingress {
		for _, p := range rule.From {
			if p.NamespaceSelector == nil || p.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "rovs-op" {
				continue
			}
			for _, closed := range []int32{statusPort, agentPort} {
				if covers(rule, closed) {
					t.Errorf("namespace %v reaches port %d", p.NamespaceSelector.MatchLabels, closed)
				}
			}
			for _, open := range []int32{defaultMetricsPort, 8080, 9101, 9104, 65535} {
				if !covers(rule, open) {
					t.Errorf("namespace %v must still reach port %d (metrics)", p.NamespaceSelector.MatchLabels, open)
				}
			}
		}
	}
}
