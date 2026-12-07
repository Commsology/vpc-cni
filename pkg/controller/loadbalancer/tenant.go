package loadbalancer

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

// tenantRetry is how long a load balancer waits when a quota or an account limit
// refuses it. A change to any Tenant wakes it sooner.
const tenantRetry = 5 * time.Minute

// admitTenant asks the tenant that owns the load balancer's namespace whether it
// may hold what it wants and use what it names. The bool is true when the caller
// must stop. A namespace that belongs to no tenant is admitted as before.
func (r *Reconciler) admitTenant(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, vpcEngine bool) (ctrl.Result, bool, error) {
	if r.Tenants == nil {
		return ctrl.Result{}, false, nil
	}
	want, uses := tenant.WantLoadBalancer(lb, vpcEngine)
	grant, err := r.Tenants.Admit(ctx, tenant.Request{
		Object: lb, Current: lb.Status.Tenant, Want: want, Uses: uses, Held: tenant.HeldLoadBalancer(lb),
	})
	if refusal, ok := tenant.AsRefusal(err); ok {
		if grant != nil {
			lb.Status.Tenant = grant // what it already holds still counts
		}
		if r.Recorder != nil {
			r.Recorder.Eventf(lb, "Warning", refusal.Reason, "%s", refusal.Message)
		}
		if refusal.Waits() {
			res, err := r.setPhase(ctx, lb, v1alpha1.LBPhasePending, refusal.Message, tenantRetry)
			return res, true, err
		}
		res, err := r.fail(ctx, lb, refusal.Message)
		return res, true, err
	}
	if err != nil {
		return ctrl.Result{}, true, err
	}
	if grant != nil && (lb.Status.Tenant == nil || *lb.Status.Tenant != *grant) {
		lb.Status.Tenant = grant
		if err := r.Status().Update(ctx, lb); err != nil {
			return ctrl.Result{}, true, err
		}
	}
	return ctrl.Result{}, false, nil
}

// lbsOfTenant wakes every load balancer in the namespaces a Tenant lists.
func (r *Reconciler) lbsOfTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	t, ok := obj.(*v1alpha1.Tenant)
	if !ok {
		return nil
	}
	var out []reconcile.Request
	for _, ns := range t.Spec.Namespaces {
		var list v1alpha1.VPCLoadBalancerList
		if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
			continue
		}
		for _, l := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: l.Namespace, Name: l.Name}})
		}
	}
	return out
}
