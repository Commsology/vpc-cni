package networkgateway

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
)

// routerPolicyName is the NetworkPolicy the operator keeps in each gateway
// namespace. The member agent can remove a router's segment addresses, so only
// the operator pods may reach it (and the status port beside it); the BFF pods
// may read the status port. Without a policy any pod in the cluster could.
const routerPolicyName = "vng-router-ingress"

// ensureRouterNetworkPolicy creates the policy, or puts back one a namespace
// editor changed. It selects router pods only; the primary-network ports it
// opens are the operator's, and monitoring may scrape the metrics sidecar.
func (r *Reconciler) ensureRouterNetworkPolicy(ctx context.Context, namespace string) error {
	tcp := corev1.ProtocolTCP
	port := func(p int) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(int32(p))
		return networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &v}
	}
	// Monitoring scrapes whatever port the gateway's metrics sidecar uses, so it is
	// given every port except the status and agent ports.
	lo, hi := int32(statusPort), int32(agentPort)
	if lo > hi {
		lo, hi = hi, lo
	}
	var scrape []networkingv1.NetworkPolicyPort
	for _, r := range [][2]int32{{1, lo - 1}, {lo + 1, hi - 1}, {hi + 1, 65535}} {
		if r[0] > r[1] {
			continue
		}
		start, end := intstr.FromInt32(r[0]), r[1]
		scrape = append(scrape, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &start, EndPort: &end})
	}
	fromNamespace := func(name string) networkingv1.NetworkPolicyPeer {
		return networkingv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"kubernetes.io/metadata.name": name},
		}}
	}
	// A peer with both selectors admits a pod only when it is in that namespace
	// and carries the label, so a label set in a tenant's namespace opens nothing.
	// The operator pods may use both ports; the BFF only reads the status port.
	fromPods := func(namespace, component string) networkingv1.NetworkPolicyPeer {
		peer := fromNamespace(namespace)
		peer.PodSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/component": component}}
		return peer
	}
	desired := networkingv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"}},
		PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
		Ingress: []networkingv1.NetworkPolicyIngressRule{
			{From: []networkingv1.NetworkPolicyPeer{fromPods(network.OperatorNamespace(), "operator")}, Ports: []networkingv1.NetworkPolicyPort{port(statusPort), port(agentPort)}},
			{From: []networkingv1.NetworkPolicyPeer{fromPods(network.OperatorNamespace(), "bff")}, Ports: []networkingv1.NetworkPolicyPort{port(statusPort)}},
			{From: []networkingv1.NetworkPolicyPeer{fromNamespace("openshift-monitoring"), fromNamespace("openshift-user-workload-monitoring")}, Ports: scrape},
		},
	}

	existing := &networkingv1.NetworkPolicy{}
	err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: routerPolicyName}, existing)
	if apierrors.IsNotFound(err) {
		np := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: routerPolicyName, Namespace: namespace, Labels: map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"}},
			Spec:       desired,
		}
		if err := r.Create(ctx, np); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create NetworkPolicy %s/%s: %w", namespace, routerPolicyName, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get NetworkPolicy %s/%s: %w", namespace, routerPolicyName, err)
	}
	if equality.Semantic.DeepEqual(existing.Spec, desired) {
		return nil
	}
	existing.Spec = desired
	if err := r.Update(ctx, existing); err != nil {
		return fmt.Errorf("update NetworkPolicy %s/%s: %w", namespace, routerPolicyName, err)
	}
	return nil
}

// gatewaysOfRouterPolicy wakes the gateways of a namespace when our policy there
// changes or goes, so an edit or a delete is put back at once, not at the next
// requeue.
func (r *Reconciler) gatewaysOfRouterPolicy(ctx context.Context, obj client.Object) []reconcile.Request {
	if obj.GetName() != routerPolicyName {
		return nil
	}
	var list v1alpha1.VPCNetworkGatewayList
	if err := r.List(ctx, &list, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	out := make([]reconcile.Request, 0, len(list.Items))
	for _, g := range list.Items {
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: g.Namespace, Name: g.Name}})
	}
	return out
}

// conntrackSyncPort is the UDP port the two members of a gateway keep their
// connection tables in step over.
const conntrackSyncPort = 3780

// syncPolicyName is the per-gateway policy that lets the members reach each other.
func syncPolicyName(gw *v1alpha1.VPCNetworkGateway) string {
	name := "vng-" + gw.Name + "-sync"
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

// ensureSyncPolicy lets the two members of an HA gateway send each other
// connection state, and nobody else. The sources are the members' own addresses
// (an address, unlike a label, cannot be set by a namespace editor), so the
// policy follows the pods when one comes back with a new address.
func (r *Reconciler) ensureSyncPolicy(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	if gw.Status.HighAvailability == nil {
		return nil
	}
	// The sources are read from the pods now, not from status: an address that
	// belonged to a member that is gone may be given to any other pod next.
	var from []networkingv1.NetworkPolicyPeer
	if stateSyncOn(gw) {
		for i := int32(0); i < memberCount(gw); i++ {
			if ip := r.controlledPodIP(ctx, gw, i); ip != "" {
				from = append(from, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: ip + "/32"}})
			}
		}
	}
	udp := corev1.ProtocolUDP
	port := intstr.FromInt32(conntrackSyncPort)
	desired := networkingv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "vng-" + gw.Name}},
		PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
	}
	// With nobody to allow (state sync off, or no member has an address) the
	// policy has no rule, so the port is closed. It is not deleted: the operator
	// may not delete policies, and an empty one costs nothing.
	if len(from) > 0 {
		desired.Ingress = []networkingv1.NetworkPolicyIngressRule{{From: from, Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &port}}}}
	}
	if err := r.applyMemberPolicy(ctx, gw, syncPolicyName(gw), desired); err != nil {
		return err
	}
	return r.ensureStatusPolicy(ctx, gw)
}

// statusPolicyName is the per-gateway policy that lets the members reach each
// other's read-only status port, so the standby can act as a witness. It never
// opens the control port: a member must not be able to give the other orders.
func statusPolicyName(gw *v1alpha1.VPCNetworkGateway) string {
	name := "vng-" + gw.Name + "-status"
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

// ensureStatusPolicy lets each member's own address reach the status port (TCP).
// The operator is allowed by the router policy. It does not depend on state sync.
func (r *Reconciler) ensureStatusPolicy(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	var from []networkingv1.NetworkPolicyPeer
	for i := int32(0); i < memberCount(gw); i++ {
		if ip := r.controlledPodIP(ctx, gw, i); ip != "" {
			from = append(from, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: ip + "/32"}})
		}
	}
	tcp := corev1.ProtocolTCP
	port := intstr.FromInt32(statusPort)
	desired := networkingv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "vng-" + gw.Name}},
		PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
	}
	if len(from) > 0 {
		desired.Ingress = []networkingv1.NetworkPolicyIngressRule{{From: from, Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &port}}}}
	}
	return r.applyMemberPolicy(ctx, gw, statusPolicyName(gw), desired)
}

// applyMemberPolicy creates a per-gateway policy, or puts back one that differs.
func (r *Reconciler) applyMemberPolicy(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, name string, desired networkingv1.NetworkPolicySpec) error {
	existing := &networkingv1.NetworkPolicy{}
	err := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: name}, existing)
	if apierrors.IsNotFound(err) {
		np := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: gw.Namespace, Labels: map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"}},
			Spec:       desired,
		}
		if err := controllerutil.SetControllerReference(gw, np, r.Scheme); err != nil {
			return fmt.Errorf("owner of the sync policy: %w", err)
		}
		if err := r.Create(ctx, np); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create NetworkPolicy %s/%s: %w", gw.Namespace, name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get NetworkPolicy %s/%s: %w", gw.Namespace, name, err)
	}
	if equality.Semantic.DeepEqual(existing.Spec, desired) {
		return nil
	}
	existing.Spec = desired
	if err := r.Update(ctx, existing); err != nil {
		return fmt.Errorf("update NetworkPolicy %s/%s: %w", gw.Namespace, name, err)
	}
	return nil
}
