package networkgateway

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func TestEnsureSyncPolicy_MembersMayReachEachOthersStatusPortOnly(t *testing.T) {
	gw := haGateway()
	gw.UID = "uid-gw"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0}, {Index: 1}}}
	scheme := newTestScheme()
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw, memberPodFor(gw, "vng-gw", "172.30.0.4"), memberPodFor(gw, "vngb-gw", "172.30.0.5")).Build(), Scheme: scheme}
	if err := r.ensureSyncPolicy(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	np := statusPolicyOf(t, r, gw)
	if np.Spec.PodSelector.MatchLabels["app"] != "vng-gw" {
		t.Errorf("selects this gateway's pods only, got %v", np.Spec.PodSelector.MatchLabels)
	}
	if len(np.Spec.Ingress) != 1 || len(np.Spec.Ingress[0].Ports) != 1 {
		t.Fatalf("one rule, one port: %+v", np.Spec.Ingress)
	}
	port := np.Spec.Ingress[0].Ports[0]
	if *port.Protocol != corev1.ProtocolTCP || port.Port.IntVal != statusPort {
		t.Errorf("TCP %d only, got %+v", statusPort, port)
	}
	if port.Port.IntVal == agentPort {
		t.Error("members must never reach each other's control port")
	}
	if np.Name != "vng-gw-status" {
		t.Errorf("the policy is named for what it opens, got %s", np.Name)
	}
	got := sourcesOf(np)
	if len(got) != 2 || !got["172.30.0.4/32"] || !got["172.30.0.5/32"] {
		t.Errorf("sources are the two members' current addresses: %v", got)
	}
	if len(np.OwnerReferences) != 1 || np.OwnerReferences[0].UID != "uid-gw" {
		t.Errorf("the policy goes with the gateway, owner = %+v", np.OwnerReferences)
	}
}

func TestEnsureSyncPolicy_StatusPortRuleDoesNotDependOnStateSync(t *testing.T) {
	gw := haGateway()
	gw.UID = "uid-gw"
	gw.Spec.HighAvailability.StateSync = &v1alpha1.HAStateSync{Enabled: false}
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{Members: []v1alpha1.HAMember{{Index: 0}, {Index: 1}}}
	scheme := newTestScheme()
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw, memberPodFor(gw, "vng-gw", "172.30.0.4"), memberPodFor(gw, "vngb-gw", "172.30.0.5")).Build(), Scheme: scheme}
	if err := r.ensureSyncPolicy(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(statusPolicyOf(t, r, gw)); len(got) != 2 {
		t.Errorf("the witness works with state sync off: %v", got)
	}
}

func statusPolicyOf(t *testing.T, r *Reconciler, gw *v1alpha1.VPCNetworkGateway) *networkingv1.NetworkPolicy {
	t.Helper()
	np := &networkingv1.NetworkPolicy{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: gw.Namespace, Name: statusPolicyName(gw)}, np); err != nil {
		t.Fatal(err)
	}
	return np
}
