package sitevpn

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

// tenantRetry is how long a VPN waits when a quota or an account limit refuses
// it. A change to any Tenant wakes it sooner.
const tenantRetry = 5 * time.Minute

// admitTenant asks the tenant that owns the VPN's namespace whether it may make
// a VPN gateway. The bool is true when the caller must stop. A namespace that
// belongs to no tenant is admitted as before.
func (r *Reconciler) admitTenant(ctx context.Context, vpn *v1alpha1.VPCSiteVPN) (ctrl.Result, bool, error) {
	if r.Tenants == nil {
		return ctrl.Result{}, false, nil
	}
	want, uses := tenant.WantSiteVPN(vpn)
	grant, err := r.Tenants.Admit(ctx, tenant.Request{
		Object: vpn, Current: vpn.Status.Tenant, Want: want, Uses: uses, Held: tenant.HeldSiteVPN(vpn),
	})
	if refusal, ok := tenant.AsRefusal(err); ok {
		if grant != nil {
			vpn.Status.Tenant = grant // what it already holds still counts
		}
		if r.Recorder != nil {
			r.Recorder.Eventf(vpn, "Warning", refusal.Reason, "%s", refusal.Message)
		}
		if refusal.Waits() {
			res, err := r.setPhase(ctx, vpn, "Pending", refusal.Message, tenantRetry)
			return res, true, err
		}
		res, err := r.fail(ctx, vpn, refusal.Message)
		return res, true, err
	}
	if err != nil {
		return ctrl.Result{}, true, err
	}
	if grant != nil && (vpn.Status.Tenant == nil || *vpn.Status.Tenant != *grant) {
		vpn.Status.Tenant = grant
		if err := r.Status().Update(ctx, vpn); err != nil {
			return ctrl.Result{}, true, err
		}
	}
	return ctrl.Result{}, false, nil
}

// vpnsOfTenant wakes every VPN in the namespaces a Tenant lists.
func (r *Reconciler) vpnsOfTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	t, ok := obj.(*v1alpha1.Tenant)
	if !ok {
		return nil
	}
	var out []reconcile.Request
	for _, ns := range t.Spec.Namespaces {
		var list v1alpha1.VPCSiteVPNList
		if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
			continue
		}
		for _, v := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: v.Namespace, Name: v.Name}})
		}
	}
	return out
}
