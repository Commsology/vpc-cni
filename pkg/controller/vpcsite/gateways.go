package vpcsite

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// readGateways lists the gateways on this cluster into the site status and
// keeps each one's message for the readiness check.
func (r *Reconciler) readGateways(ctx context.Context, p *pass) error {
	var list v1alpha1.VPCNetworkGatewayList
	if err := r.List(ctx, &list); err != nil {
		return err
	}
	p.gwMessages = map[string]string{}
	gws := make([]v1alpha1.SiteGateway, 0, len(list.Items))
	for i := range list.Items {
		g := &list.Items[i]
		gws = append(gws, v1alpha1.SiteGateway{Namespace: g.Namespace, Name: g.Name, Ready: g.Status.Phase == "Ready", Held: g.Status.SiteHold})
		p.gwMessages[g.Namespace+"/"+g.Name] = g.Status.Message
	}
	p.site.Status.Gateways = gws
	p.gwRead = true
	return nil
}

// gatewayBlock returns what blocks an activation, or "". Only a Warm site that
// is becoming Active and has not yet cut off the other site checks its
// gateways: once the other site is cut off, stopping would leave the shared
// ranges unreachable everywhere.
func gatewayBlock(site *v1alpha1.VPCSite, gws []v1alpha1.SiteGateway, messages map[string]string) string {
	if site.Spec.State != "Active" || site.Status.State == "Active" ||
		site.Spec.StandbyMode == "PilotLight" || site.Status.Link.PeerDeniedEpoch == site.Spec.Epoch {
		return ""
	}
	for _, g := range gws {
		if !g.Ready {
			key := g.Namespace + "/" + g.Name
			return fmt.Sprintf("gateway %s is not ready: %s", key, messages[key])
		}
	}
	return ""
}

// networksReady is true when the site is Ready and every gateway is live. A
// blocked site is not ready: its gateway list may be old.
func networksReady(s *v1alpha1.VPCSiteStatus) bool {
	return s.Phase == "Ready" && gatewaysLive(s)
}

// gatewaysLive is true when the site is Active and every gateway is live and
// Ready.
func gatewaysLive(s *v1alpha1.VPCSiteStatus) bool {
	if s.State != "Active" {
		return false
	}
	for _, g := range s.Gateways {
		if !g.Ready || g.Held != "" {
			return false
		}
	}
	return true
}

// gatewaysToSites maps any gateway event to every VPCSite.
func (r *Reconciler) gatewaysToSites(ctx context.Context, _ client.Object) []reconcile.Request {
	var list v1alpha1.VPCSiteList
	if err := r.List(ctx, &list); err != nil {
		log.FromContext(ctx).Error(err, "list sites for a gateway change")
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: list.Items[i].Name}})
	}
	return reqs
}

// gatewayReadinessChanged reports whether a gateway update can change what the
// site reports: its phase or its hold. Other status writes are ignored.
func gatewayReadinessChanged(oldObj, newObj client.Object) bool {
	o, ok1 := oldObj.(*v1alpha1.VPCNetworkGateway)
	n, ok2 := newObj.(*v1alpha1.VPCNetworkGateway)
	if !ok1 || !ok2 {
		return true
	}
	return o.Status.Phase != n.Status.Phase || o.Status.SiteHold != n.Status.SiteHold
}

// gatewayReadinessPredicate passes creates, deletes and updates that can change readiness.
var gatewayReadinessPredicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool { return gatewayReadinessChanged(e.ObjectOld, e.ObjectNew) },
}
