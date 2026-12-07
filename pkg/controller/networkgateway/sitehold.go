package networkgateway

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/site"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// holdFor reads whether this cluster's site holds its gateways back.
func (r *Reconciler) holdFor(ctx context.Context) (site.Hold, error) {
	return site.For(ctx, r.Client, r.SiteName)
}

// holdUplink brings the shared uplink resources to the Warm hold state: the
// floating IP exists with no target, no VPC routes, and the public range and
// its ingress table exist without the ingress route.
func (r *Reconciler) holdUplink(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	uplink := vng.Spec.Uplink
	if uplink.FloatingIP != nil && uplink.FloatingIP.Enabled {
		if err := r.ensureFloatingIP(ctx, vng); err != nil {
			return fmt.Errorf("ensureFloatingIP: %w", err)
		}
		if err := r.unbindOwnFloatingIP(ctx, vng); err != nil {
			return err
		}
	}
	if err := r.deleteOwnedRoutes(ctx, vng); err != nil {
		return err
	}
	if uplink.PublicAddressRange != nil && uplink.PublicAddressRange.Enabled {
		if err := r.ensurePAR(ctx, vng); err != nil {
			return fmt.Errorf("ensurePAR: %w", err)
		}
		if err := r.deleteIngressRoute(ctx, vng); err != nil {
			return err
		}
	}
	return nil
}

// unbindOwnFloatingIP removes the floating IP's target when it is one of this
// gateway's uplink VNIs. A floating IP bound elsewhere is left alone.
func (r *Reconciler) unbindOwnFloatingIP(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	id := vng.Status.FloatingIPID
	if id == "" {
		return nil
	}
	fip, err := r.VPC.GetFloatingIP(ctx, id)
	if err != nil {
		if isVPCNotFound(err) {
			return nil
		}
		return fmt.Errorf("GetFloatingIP(%s): %w", id, err)
	}
	if fip.Target == "" {
		// Already unbound: a hold pass may have unbound it and then lost the
		// status write to a conflict. Held is derived from what is observed.
		vng.Status.FloatingIPHeld = true
		return nil
	}
	if !ownsUplinkVNI(vng, fip.Target) {
		log.FromContext(ctx).Info("Leaving floating IP bound to a target this gateway does not own", "fipID", id, "target", fip.Target)
		return nil
	}
	if _, err := r.VPC.UpdateFloatingIP(ctx, id, vpc.UpdateFloatingIPOptions{}); err != nil && !isVPCNotFound(err) {
		return fmt.Errorf("UpdateFloatingIP(%s) unbind: %w", id, err)
	}
	vng.Status.FloatingIPHeld = true
	return nil
}

// ownsUplinkVNI reports whether vniID is this gateway's uplink VNI, or a member's.
func ownsUplinkVNI(vng *v1alpha1.VPCNetworkGateway, vniID string) bool {
	if vniID == vng.Status.UplinkVNIID {
		return true
	}
	if ha := vng.Status.HighAvailability; ha != nil {
		for _, m := range ha.Members {
			if m.UplinkVNIID == vniID {
				return true
			}
		}
	}
	return false
}

// bindFloatingIP binds the floating IP that a site hold left unbound to the
// active uplink VNI. A floating IP unbound by hand stays unbound, and a gateway
// that was never held makes no extra call.
func (r *Reconciler) bindFloatingIP(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	id := vng.Status.FloatingIPID
	if !vng.Status.FloatingIPHeld || id == "" || vng.Status.UplinkVNIID == "" {
		return nil
	}
	fip, err := r.VPC.GetFloatingIP(ctx, id)
	if err != nil {
		if isVPCNotFound(err) {
			// Deleted outside the operator: the routes must still be built.
			log.FromContext(ctx).Info("Tracked floating IP not found; not binding it", "fipID", id)
			vng.Status.FloatingIPHeld = false
			return nil
		}
		return fmt.Errorf("GetFloatingIP(%s): %w", id, err)
	}
	if fip.Target == "" {
		if _, err := r.VPC.UpdateFloatingIP(ctx, id, vpc.UpdateFloatingIPOptions{TargetID: vng.Status.UplinkVNIID}); err != nil {
			return fmt.Errorf("UpdateFloatingIP(%s) bind: %w", id, err)
		}
	}
	vng.Status.FloatingIPHeld = false
	log.FromContext(ctx).Info("Bound held floating IP", "fipID", id, "vniID", vng.Status.UplinkVNIID)
	return nil
}

// deleteIngressRoute removes the route for the public range from the
// gateway's own ingress routing table.
func (r *Reconciler) deleteIngressRoute(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	rtID, cidr := vng.Status.IngressRoutingTableID, vng.Status.PublicAddressRangeCIDR
	if rtID == "" || cidr == "" {
		return nil
	}
	routes, err := r.VPC.ListRoutes(ctx, r.VPCID, rtID)
	if err != nil {
		return fmt.Errorf("ListRoutes(ingress): %w", err)
	}
	for _, rt := range routes {
		if rt.Destination != cidr {
			continue
		}
		if err := r.VPC.DeleteRoute(ctx, r.VPCID, rtID, rt.ID); err != nil && !isVPCNotFound(err) {
			return fmt.Errorf("DeleteRoute(ingress, %s): %w", rt.ID, err)
		}
		log.FromContext(ctx).Info("Deleted ingress route while the site is held", "dest", cidr)
	}
	return nil
}

// sitesToGateways maps any VPCSite event to every VPCNetworkGateway.
func (r *Reconciler) sitesToGateways(ctx context.Context, _ client.Object) []reconcile.Request {
	var list v1alpha1.VPCNetworkGatewayList
	if err := r.List(ctx, &list); err != nil {
		log.FromContext(ctx).Error(err, "list gateways for a site change")
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: list.Items[i].Namespace, Name: list.Items[i].Name}})
	}
	return reqs
}

// releaseForPilotLight removes the router pod and the uplink VNI of each
// member (the standby first) and keeps the floating IP and the public range,
// held. High availability state is dropped; activation builds the members again.
func (r *Reconciler) releaseForPilotLight(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	ha := vng.Status.HighAvailability
	if ha == nil {
		if err := r.deleteRouterPod(ctx, vng, vngPodName(vng)); err != nil {
			return err
		}
		return r.deleteLoadedUplink(ctx, vng)
	}
	for _, i := range []int32{1 - ha.ActiveMember, ha.ActiveMember} {
		err := r.inMember(ctx, vng, i, func(ctx context.Context) error {
			if err := r.deleteRouterPod(ctx, vng, memberPodName(vng, i)); err != nil {
				return err
			}
			return r.deleteLoadedUplink(ctx, vng)
		})
		if err != nil {
			return fmt.Errorf("member %d: %w", i, err)
		}
	}
	vng.Status.HighAvailability = nil
	r.forgetGateway(vng)
	return nil
}

// deleteRouterPod deletes the named pod when this gateway controls it.
func (r *Reconciler) deleteRouterPod(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, name string) error {
	pod := &corev1.Pod{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: vng.Namespace, Name: name}, pod); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("read router pod %s: %w", name, err)
	}
	if !metav1.IsControlledBy(pod, vng) {
		return nil
	}
	if err := r.Delete(ctx, pod); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete router pod %s: %w", name, err)
	}
	return nil
}

// reconcilePilotLight holds a gateway on a PilotLight standby site: no live
// routes or binding, and no router pod or uplink VNI.
func (r *Reconciler) reconcilePilotLight(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, hold site.Hold) (ctrl.Result, error) {
	if vng.Spec.Uplink != nil {
		if err := r.holdUplink(ctx, vng); err != nil {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "UplinkFailed", fmt.Sprintf("Uplink hold failed: %v", err))
		}
	}
	if err := r.releaseForPilotLight(ctx, vng); err != nil {
		if isHalfAttached(err) {
			vng.Status.Phase = "Error"
			vng.Status.Message = "PilotLight: the uplink cannot be removed yet: " + err.Error()
			if uerr := r.Status().Update(ctx, vng); uerr != nil {
				log.FromContext(ctx).Info("Could not record why the PilotLight release waits", "error", uerr.Error())
			}
			return ctrl.Result{RequeueAfter: halfAttachedRequeue}, nil
		}
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "PilotLightReleaseFailed", err.Error())
	}
	now := metav1.Now()
	vng.Status.PodName, vng.Status.PodReady = "", false
	vng.Status.Phase = "Held"
	vng.Status.Message = hold.Reason + ": no router pod or uplink"
	meta.SetStatusCondition(&vng.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: metav1.ConditionFalse, Reason: "SiteHeld", Message: vng.Status.Message, ObservedGeneration: vng.Generation,
	})
	vng.Status.LastSyncTime = &now
	if err := r.Status().Update(ctx, vng); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
}

// siteHoldChanged reports whether a VPCSite update can change a gateway's
// hold. Other status writes (every few seconds while a swap steps) are ignored.
func siteHoldChanged(oldObj, newObj client.Object) bool {
	o, ok1 := oldObj.(*v1alpha1.VPCSite)
	n, ok2 := newObj.(*v1alpha1.VPCSite)
	if !ok1 || !ok2 {
		return true
	}
	return o.Spec.Name != n.Spec.Name || o.Spec.State != n.Spec.State ||
		o.Spec.StandbyMode != n.Spec.StandbyMode || o.Status.State != n.Status.State
}

// siteHoldPredicate passes creates, deletes and updates that can change a hold.
var siteHoldPredicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool { return siteHoldChanged(e.ObjectOld, e.ObjectNew) },
}

// dropLiveWhileHeld removes what makes a held gateway live (the floating IP
// binding, its routes and the ingress route) for a gateway refused before the
// hold step. It creates nothing; a failure is logged and retried next pass.
func (r *Reconciler) dropLiveWhileHeld(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) {
	if vng.Status.SiteHold == "" || vng.Spec.Uplink == nil {
		return
	}
	for _, step := range []func(context.Context, *v1alpha1.VPCNetworkGateway) error{
		r.unbindOwnFloatingIP, r.deleteOwnedRoutes, r.deleteIngressRoute,
	} {
		if err := step(ctx, vng); err != nil {
			log.FromContext(ctx).Info("Could not hold back a refused gateway", "error", err.Error())
		}
	}
}
