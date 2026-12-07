package sitevpn

import (
	"context"
	"fmt"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// deleteRetry is how long a delete that VPC has not finished waits.
const deleteRetry = 30 * time.Second

// reconcileDelete removes what the VPCSiteVPN made, in this order: routes,
// connections, then the VPN gateway. An adopted gateway, or one renamed since
// we made it, is left. A step that fails keeps the finalizer and says so in
// status: the VPN gateway bills while it exists.
func (r *Reconciler) reconcileDelete(ctx context.Context, vpn *v1alpha1.VPCSiteVPN) (ctrl.Result, error) {
	if !finalizers.Has(vpn, finalizers.SiteVPNCleanup) {
		return ctrl.Result{}, nil
	}

	if vpn.Spec.Provider == "gateway" {
		// The router pod runs the VPN; the gateway reconciler drops the tunnel
		// when this object is gone. There is nothing in VPC to remove.
		forgetMetrics(vpn)
		return ctrl.Result{}, finalizers.EnsureRemoved(ctx, r.Client, vpn, finalizers.SiteVPNCleanup)
	}

	gwID, createdName := vpn.Status.VPNGatewayID, vpn.Status.CreatedName
	if gwID == "" && vpn.Spec.GatewayID == "" {
		// The gateway may exist without being recorded: the operator can stop
		// between creating it and writing its ID.
		all, err := r.VPC.ListVPNGateways(ctx)
		if err != nil {
			return r.stuck(ctx, vpn, "listing VPN gateways", err)
		}
		for _, g := range all {
			if g.Name == r.gatewayName(vpn) {
				gwID, createdName = g.ID, g.Name
			}
		}
	}

	if gwID != "" {
		if done, res, err := r.teardown(ctx, vpn, gwID, createdName); !done {
			return res, err
		}
	}
	forgetMetrics(vpn)
	if err := finalizers.EnsureRemoved(ctx, r.Client, vpn, finalizers.SiteVPNCleanup); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// teardown deletes routes, connections and the gateway. done is false when the
// caller must return res and err as they are.
func (r *Reconciler) teardown(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, gwID, createdName string) (bool, ctrl.Result, error) {
	fail := func(what string, err error) (bool, ctrl.Result, error) {
		res, rerr := r.stuck(ctx, vpn, what, err)
		return false, res, rerr
	}

	if vpn.Spec.Mode == "route" {
		if err := r.deleteAllRoutes(ctx, vpn); err != nil {
			return fail("deleting routes", err)
		}
	}

	conns, err := r.VPC.ListVPNConnections(ctx, gwID)
	if err != nil && !vpc.IsNotFoundError(err) {
		return fail("listing connections", err)
	}
	for _, c := range conns {
		if !r.ownsConnection(vpn, c.Name) {
			continue
		}
		if err := r.VPC.DeleteVPNConnection(ctx, gwID, c.ID); err != nil && !vpc.IsNotFoundError(err) {
			return fail("deleting connection "+c.ID, err)
		}
	}

	if vpn.Spec.GatewayID != "" || vpn.Status.Adopted {
		return true, ctrl.Result{}, nil
	}
	gw, err := r.VPC.GetVPNGateway(ctx, gwID)
	if vpc.IsNotFoundError(err) {
		return true, ctrl.Result{}, nil
	}
	if err != nil {
		return fail("reading VPN gateway "+gwID, err)
	}
	if createdName == "" {
		createdName = r.gatewayName(vpn)
	}
	if gw.Name != createdName {
		// Another team renamed it: it is no longer ours to delete.
		return true, ctrl.Result{}, nil
	}
	if gw.Status != "deleting" {
		if err := r.VPC.DeleteVPNGateway(ctx, gwID); err != nil && !vpc.IsNotFoundError(err) {
			return fail("deleting VPN gateway "+gwID, err)
		}
	}
	if _, err := r.VPC.GetVPNGateway(ctx, gwID); err == nil {
		res, rerr := r.stuck(ctx, vpn, "VPN gateway "+gwID+" is still being deleted", nil)
		return false, res, rerr
	} else if !vpc.IsNotFoundError(err) {
		return fail("reading VPN gateway "+gwID, err)
	}
	return true, ctrl.Result{}, nil
}

// deleteAllRoutes deletes every route this VPCSiteVPN made. A table or route
// that is already gone counts as done.
func (r *Reconciler) deleteAllRoutes(ctx context.Context, vpn *v1alpha1.VPCSiteVPN) error {
	table, err := r.routingTableID(ctx, vpn)
	if err != nil {
		return err
	}
	routes, err := r.VPC.ListRoutes(ctx, r.VPCID, table)
	if vpc.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, rt := range r.ownedRoutes(vpn, routes) {
		if err := r.VPC.DeleteRoute(ctx, r.VPCID, table, rt.ID); err != nil && !vpc.IsNotFoundError(err) {
			return err
		}
	}
	return nil
}

// stuck keeps the finalizer, says in status what is not finished, and retries.
func (r *Reconciler) stuck(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, what string, err error) (ctrl.Result, error) {
	msg := fmt.Sprintf("delete is not finished: %s", what)
	if err != nil {
		msg = fmt.Sprintf("%s: %v", msg, err)
	}
	msg += "; a VPN gateway bills until it is gone"
	return r.setPhase(ctx, vpn, "Failed", msg, deleteRetry)
}
