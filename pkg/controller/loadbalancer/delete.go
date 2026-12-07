package loadbalancer

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// reconcileDelete deletes the VPC load balancer that has this object's
// generated name, and removes the finalizer once the VPC no longer lists it.
// The VPC removes pools, listeners and policies with the load balancer. A
// load balancer without the generated name is never deleted, even when status
// names it.
func (r *Reconciler) reconcileDelete(ctx context.Context, lb *v1alpha1.VPCLoadBalancer) (ctrl.Result, error) {
	found, err := r.find(ctx, lb)
	if err != nil {
		return ctrl.Result{}, err
	}
	if found != nil {
		if err := r.VPC.DeleteLoadBalancer(ctx, found.ID); err != nil && !vpc.IsConflictError(err) && !vpc.IsNotFoundError(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: busyInterval}, nil
	}
	r.reportLeftBehind(ctx, lb)
	r.cleared.Delete(lb.UID)
	return ctrl.Result{}, finalizers.EnsureRemoved(ctx, r.Client, lb, finalizers.LoadBalancerCleanup)
}

// reportLeftBehind records an event when status names a VPC load balancer
// that still exists but does not have the generated name.
func (r *Reconciler) reportLeftBehind(ctx context.Context, lb *v1alpha1.VPCLoadBalancer) {
	st := lb.Status.VPCLoadBalancer
	if st == nil || st.ID == "" || r.Recorder == nil {
		return
	}
	v, err := r.VPC.GetLoadBalancer(ctx, st.ID)
	if err != nil || v.Name == lbpkg.GeneratedName(r.ClusterID, lb.Namespace, lb.Name) {
		return
	}
	r.Recorder.Event(lb, corev1.EventTypeWarning, "LeftBehind",
		fmt.Sprintf("VPC load balancer %s (%s) does not have the name this operator gives; it was left in place", v.ID, v.Name))
}
