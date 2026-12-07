package vpcsubnet

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// Reconciler reconciles VPCSubnet objects.
type Reconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	VPC      vpc.Client
	// IDs checks the VPC IDs a spec names. nil skips the checks; main.go must set it.
	IDs       *idcheck.Checker
	ClusterID string
}

// Reconcile handles VPCSubnet create/update/delete events.
//
// Creation/Update flow:
//  1. Add finalizer
//  2. Get or create VPC subnet via vpc.SubnetService
//  3. Update status with subnetID, syncStatus, and lastSyncTime
//
// Deletion flow:
//  1. Delete VPC subnet via vpc.SubnetService.DeleteSubnet()
//  2. Remove finalizer
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling VPCSubnet", "name", req.Name, "namespace", req.Namespace)

	// Fetch the VPCSubnet object
	subnet := &v1alpha1.VPCSubnet{}
	if err := r.Get(ctx, req.NamespacedName, subnet); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Failed to fetch VPCSubnet")
		return ctrl.Result{}, err
	}

	// Handle deletion
	if !subnet.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, subnet)
	}

	// Handle creation/update
	return r.reconcileNormal(ctx, subnet)
}

// reconcileNormal handles VPCSubnet creation and updates.
func (r *Reconciler) reconcileNormal(ctx context.Context, subnet *v1alpha1.VPCSubnet) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Step 1: Add finalizer
	if err := finalizers.EnsureAdded(ctx, r.Client, subnet, "vpc.rovs.ibm.com/subnet-protection"); err != nil {
		logger.Error(err, "Failed to add finalizer")
		return ctrl.Result{}, err
	}

	// Check every ID the spec names before any VPC read or write. A subnet
	// that already exists and now breaks a rule is left as it is.
	if err := r.checkIDs(ctx, subnet); err != nil {
		return r.failCheck(ctx, subnet, err)
	}

	// Step 2: Create or get VPC subnet
	subnetName := network.VPCName(r.ClusterID, "vsn", subnet.Namespace, subnet.Name)

	// Try to get existing subnet first
	var vpcSubnet *vpc.Subnet
	if subnet.Status.SubnetID != "" {
		// Subnet already exists, try to get it
		existing, err := r.VPC.GetSubnet(ctx, subnet.Status.SubnetID)
		if err != nil {
			logger.Error(err, "Failed to get existing subnet", "subnetID", subnet.Status.SubnetID)
			// Continue to try creating a new one
		} else {
			vpcSubnet = existing
		}
	}

	// If no existing subnet, create a new one
	if vpcSubnet == nil {
		createOpts := vpc.CreateSubnetOptions{
			Name:            subnetName,
			VPCID:           subnet.Spec.VPCID,
			Zone:            subnet.Spec.Zone,
			CIDR:            subnet.Spec.IPv4CIDRBlock,
			ACLID:           subnet.Spec.ACLID,
			ResourceGroupID: subnet.Spec.ResourceGroupID,
			ClusterID:       r.ClusterID,
			CUDNName:        subnet.Spec.CUDNName,
			OwnerKind:       "vpcsubnet",
			OwnerName:       subnet.Name,
		}

		// Idempotency: a previous reconcile may have created the subnet but lost
		// the status write, and the VPC API rejects a second create of the same
		// name. Adopt it; create only when the lookup succeeded empty.
		var err error
		vpcSubnet, err = r.findSubnetByName(ctx, subnet.Spec.VPCID, subnetName, subnet.Spec.IPv4CIDRBlock, subnet.Spec.Zone)
		adopted := vpcSubnet != nil
		if err != nil {
			err = fmt.Errorf("look up subnet %q: %w", subnetName, err)
		} else if !adopted {
			vpcSubnet, err = r.VPC.CreateSubnet(ctx, createOpts)
		}
		if err != nil {
			logger.Error(err, "Failed to create VPC subnet")
			operatormetrics.ReconcileOpsTotal.WithLabelValues("vpcsubnet", "create", "error").Inc()
			r.emitEvent(subnet, "Warning", "CreateFailed", "Failed to create VPC subnet: %v", err)
			subnet.Status.SyncStatus = "Failed"
			subnet.Status.Message = fmt.Sprintf("Failed to create subnet: %v", err)
			meta.SetStatusCondition(&subnet.Status.Conditions, metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionFalse,
				Reason:  "CreateFailed",
				Message: fmt.Sprintf("VPC API error: %v", err),
			})
			if err := r.Status().Update(ctx, subnet); err != nil {
				logger.Error(err, "Failed to update status after create failure")
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		if adopted {
			r.emitEvent(subnet, "Normal", "Adopted", "Adopted existing VPC subnet %s", vpcSubnet.ID)
			logger.Info("Adopted existing VPC subnet", "subnetID", vpcSubnet.ID, "name", subnetName)
		} else {
			operatormetrics.ReconcileOpsTotal.WithLabelValues("vpcsubnet", "create", "success").Inc()
			r.emitEvent(subnet, "Normal", "Created", "Created VPC subnet %s", vpcSubnet.ID)
			logger.Info("Created VPC subnet", "subnetID", vpcSubnet.ID)
		}
	}

	// Step 3: Update status
	subnet.Status.SubnetID = vpcSubnet.ID
	subnet.Status.VPCSubnetStatus = vpcSubnet.Status
	// The VPC API already returns this on every get/create and the BFF topology
	// handler reads status.availableIPv4; nothing was writing it, so the field
	// was always 0.
	subnet.Status.AvailableIPv4 = vpcSubnet.AvailableIPv4AddressCount
	subnet.Status.SyncStatus = "Synced"
	now := metav1.Now()
	subnet.Status.LastSyncTime = &now
	subnet.Status.Message = fmt.Sprintf("Synced with VPC subnet %s", vpcSubnet.ID)
	meta.SetStatusCondition(&subnet.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionTrue,
		Reason:  "Synced",
		Message: fmt.Sprintf("VPC subnet %s is ready", vpcSubnet.ID),
	})

	if err := r.Status().Update(ctx, subnet); err != nil {
		logger.Error(err, "Failed to update status after create")
		return ctrl.Result{}, err
	}

	logger.Info("Successfully synced VPCSubnet", "subnetID", vpcSubnet.ID)
	return ctrl.Result{}, nil
}

// checkIDs checks the VPC, resource group, cluster ID and ACL the spec names.
// It is a no-op when no checker is configured.
func (r *Reconciler) checkIDs(ctx context.Context, subnet *v1alpha1.VPCSubnet) error {
	c := r.IDs
	if c == nil {
		return nil
	}
	if err := c.VPCIs("spec.vpcID", subnet.Spec.VPCID); err != nil {
		return err
	}
	if err := c.EmptyOrEqual("spec.resourceGroupID", subnet.Spec.ResourceGroupID, c.ResourceGroupID, "resource group"); err != nil {
		return err
	}
	if err := c.EmptyOrEqual("spec.clusterID", subnet.Spec.ClusterID, c.ClusterID, "cluster ID"); err != nil {
		return err
	}
	if subnet.Spec.ACLID != "" {
		return idcheck.Wrap("spec.aclID", c.ACLInVPC(ctx, "spec.aclID", subnet.Spec.ACLID))
	}
	return nil
}

// failCheck records a failed ID check. A refusal sets Failed and waits for the
// spec to change; an answer that could not be read sets Pending and retries.
func (r *Reconciler) failCheck(ctx context.Context, subnet *v1alpha1.VPCSubnet, err error) (ctrl.Result, error) {
	result := ctrl.Result{}
	if idcheck.IsRefused(err) {
		r.emitEvent(subnet, "Warning", "RefusedReference", "%s", err.Error())
		subnet.Status.SyncStatus = "Failed"
		meta.SetStatusCondition(&subnet.Status.Conditions, metav1.Condition{
			Type: "Ready", Status: metav1.ConditionFalse, Reason: "RefusedReference", Message: err.Error(),
		})
	} else {
		subnet.Status.SyncStatus = "Pending"
		result.RequeueAfter = 30 * time.Second
	}
	subnet.Status.Message = err.Error()
	now := metav1.Now()
	subnet.Status.LastSyncTime = &now
	if err := r.Status().Update(ctx, subnet); err != nil {
		return ctrl.Result{}, err
	}
	return result, nil
}

// findSubnetByName returns the subnet with exactly this name in the VPC, or nil
// when none exists. ListSubnets can return stale ghost entries after
// out-of-band deletion, so a match is only returned if GetSubnet confirms it.
func (r *Reconciler) findSubnetByName(ctx context.Context, vpcID, name, wantCIDR, wantZone string) (*vpc.Subnet, error) {
	subnets, err := r.VPC.ListSubnets(ctx, vpcID)
	if err != nil {
		return nil, err
	}
	for i := range subnets {
		if subnets[i].Name != name {
			continue
		}
		confirmed, err := r.VPC.GetSubnet(ctx, subnets[i].ID)
		if err != nil {
			continue
		}
		if confirmed.CIDR != wantCIDR || confirmed.Zone != wantZone {
			return nil, &vpc.NameConflictError{Name: name, Reason: fmt.Sprintf("it is %s in %s, not %s in %s", confirmed.CIDR, confirmed.Zone, wantCIDR, wantZone)}
		}
		return confirmed, nil
	}
	return nil, nil
}

// reconcileDelete handles VPCSubnet deletion.
func (r *Reconciler) reconcileDelete(ctx context.Context, subnet *v1alpha1.VPCSubnet) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Step 1: Delete VPC subnet if it exists
	if subnet.Status.SubnetID != "" {
		if err := r.VPC.DeleteSubnet(ctx, subnet.Status.SubnetID); err != nil && !vpc.IsNotFoundError(err) {
			logger.Error(err, "Failed to delete VPC subnet", "subnetID", subnet.Status.SubnetID)
			operatormetrics.ReconcileOpsTotal.WithLabelValues("vpcsubnet", "delete", "error").Inc()
			r.emitEvent(subnet, "Warning", "DeleteFailed", "Failed to delete VPC subnet %s: %v", subnet.Status.SubnetID, err)
			subnet.Status.SyncStatus = "Failed"
			subnet.Status.Message = fmt.Sprintf("Failed to delete subnet: %v", err)
			if err := r.Status().Update(ctx, subnet); err != nil {
				logger.Error(err, "Failed to update status after delete failure")
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		operatormetrics.ReconcileOpsTotal.WithLabelValues("vpcsubnet", "delete", "success").Inc()
		r.emitEvent(subnet, "Normal", "Deleted", "Deleted VPC subnet %s", subnet.Status.SubnetID)
		logger.Info("Deleted VPC subnet", "subnetID", subnet.Status.SubnetID)
	}

	// Step 2: Remove finalizer
	if err := finalizers.EnsureRemoved(ctx, r.Client, subnet, "vpc.rovs.ibm.com/subnet-protection"); err != nil {
		logger.Error(err, "Failed to remove finalizer")
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// emitEvent records a Kubernetes event if the recorder is configured.
func (r *Reconciler) emitEvent(obj runtime.Object, eventType, reason, messageFmt string, args ...interface{}) {
	if r.Recorder != nil {
		r.Recorder.Eventf(obj, eventType, reason, messageFmt, args...)
	}
}

// SetupWithManager registers the VPCSubnet reconciler with the controller manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("vpcsubnet-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VPCSubnet{}).
		Complete(r)
}
