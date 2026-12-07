package vlanattachment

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
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/refs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// refResolveRequeue is the backoff for a *Ref that names a CR which is missing
// or has not yet recorded its VPC id. Both are expected to be transient during
// ordered creation, so requeue rather than fail the reconcile.
const refResolveRequeue = 15 * time.Second

// Reconciler reconciles VLANAttachment objects.
//
// On unmanaged clusters, VLAN attachments are created/deleted via the VPC API.
// On ROVS clusters, VLAN attachments are carried by the VNI attachment (managed
// by the VNI reconciler) and this reconciler is a no-op.
type Reconciler struct {
	client.Client
	Scheme    *runtime.Scheme
	Recorder  record.EventRecorder
	VPC       vpc.Client
	ROVS      rovs.ROVSClient // nil on unmanaged clusters
	ClusterID string
	Mode      rovs.ClusterMode
}

// Reconcile handles VLANAttachment create/update/delete events.
//
// On unmanaged clusters:
//   - Full lifecycle via VPC API
//
// On ROVS clusters:
//   - VLAN is a field on the VNI attachment; this controller is a no-op,
//     only updating status to report the attachment as handled by the VNI reconciler
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling VLANAttachment", "name", req.Name, "namespace", req.Namespace, "mode", r.Mode)

	// Fetch the VLANAttachment object
	vlanAtt := &v1alpha1.VLANAttachment{}
	if err := r.Get(ctx, req.NamespacedName, vlanAtt); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Failed to fetch VLANAttachment")
		return ctrl.Result{}, err
	}

	// Route to appropriate handler based on cluster mode
	if r.Mode == rovs.ModeROVS {
		return r.reconcileROVS(ctx, vlanAtt)
	}

	// Unmanaged cluster: full lifecycle via VPC API
	if !vlanAtt.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, vlanAtt)
	}
	return r.reconcileNormal(ctx, vlanAtt)
}

// reconcileROVS handles VLAN attachment reconciliation on ROVS clusters.
//
// In ROVS mode the VLAN is carried by the VNI network attachment
// (see the VNI reconciler); there is no standalone VPC VLAN-attachment
// resource to manage. This CRD is a RYO-only concept, so ROVS mode is a
// deliberate no-op that just reports Synced.
func (r *Reconciler) reconcileROVS(ctx context.Context, vlanAtt *v1alpha1.VLANAttachment) (ctrl.Result, error) {
	// A finalizer may remain from a prior RYO-mode reconcile. ROVS mode manages
	// no standalone VPC VLAN resource, so on deletion just remove the finalizer
	// (if present) and let the CR be garbage-collected.
	if !vlanAtt.DeletionTimestamp.IsZero() {
		if err := finalizers.EnsureRemoved(ctx, r.Client, vlanAtt, "vpc.rovs.ibm.com/vlan-protection"); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	vlanAtt.Status.SyncStatus = "Synced"
	vlanAtt.Status.AttachmentStatus = "attached"
	vlanAtt.Status.Message = "VLAN handled via VNI attachment in ROVS mode; no standalone VLAN attachment."
	now := metav1.Now()
	vlanAtt.Status.LastSyncTime = &now
	if err := r.Status().Update(ctx, vlanAtt); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// reconcileNormal handles VLAN attachment creation/update on unmanaged clusters.
func (r *Reconciler) reconcileNormal(ctx context.Context, vlanAtt *v1alpha1.VLANAttachment) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Step 1: Add finalizer
	if err := finalizers.EnsureAdded(ctx, r.Client, vlanAtt, "vpc.rovs.ibm.com/vlan-protection"); err != nil {
		logger.Error(err, "Failed to add finalizer")
		return ctrl.Result{}, err
	}

	// Step 2: Create VLAN attachment (only on initial creation)
	if vlanAtt.Status.AttachmentID == "" {
		subnetID := vlanAtt.Spec.SubnetID
		if subnetID == "" && vlanAtt.Spec.SubnetRef != "" {
			resolved, err := refs.ResolveSubnetID(ctx, r.Client, vlanAtt.Namespace, vlanAtt.Spec.SubnetRef)
			if err != nil {
				logger.Info("Waiting on subnetRef", "subnetRef", vlanAtt.Spec.SubnetRef, "reason", err)
				vlanAtt.Status.SyncStatus = "Pending"
				vlanAtt.Status.Message = fmt.Sprintf("waiting on subnetRef %q: %v", vlanAtt.Spec.SubnetRef, err)
				now := metav1.Now()
				vlanAtt.Status.LastSyncTime = &now
				_ = r.Status().Update(ctx, vlanAtt)
				return ctrl.Result{RequeueAfter: refResolveRequeue}, nil
			}
			subnetID = resolved
		}

		// The CRD defaults allowToFloat to true, so the API server always
		// supplies a value; pass it through rather than assuming.
		allowToFloat := vlanAtt.Spec.AllowToFloat
		createOpts := vpc.CreateVLANAttachmentOptions{
			BMServerID:   vlanAtt.Spec.BMServerID,
			Name:         network.VPCName(r.ClusterID, "vla", vlanAtt.Namespace, vlanAtt.Name),
			VLANID:       vlanAtt.Spec.VLANID,
			SubnetID:     subnetID,
			AllowToFloat: &allowToFloat,
		}

		// Idempotency: the name is unique per bare metal server, so an
		// attachment already carrying it is ours from a create whose status
		// write was lost. Adopt it; create only when the lookup succeeded empty.
		vpcVLANAtt, err := vpc.FindVLANAttachmentByName(ctx, r.VPC, createOpts.BMServerID, createOpts.Name, createOpts.VLANID)
		adopted := vpcVLANAtt != nil
		if err != nil {
			err = fmt.Errorf("look up VLAN attachment %q: %w", createOpts.Name, err)
		} else if !adopted {
			vpcVLANAtt, err = r.VPC.CreateVLANAttachment(ctx, createOpts)
		}
		if err != nil {
			logger.Error(err, "Failed to create VLAN attachment")
			operatormetrics.ReconcileOpsTotal.WithLabelValues("vlanattachment", "create", "error").Inc()
			r.emitEvent(vlanAtt, "Warning", "CreateFailed", "Failed to create VLAN attachment: %v", err)
			meta.SetStatusCondition(&vlanAtt.Status.Conditions, metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionFalse,
				Reason:  "CreateFailed",
				Message: fmt.Sprintf("VPC API error: %v", err),
			})
			vlanAtt.Status.SyncStatus = "Failed"
			vlanAtt.Status.Message = fmt.Sprintf("Failed to create VLAN attachment: %v", err)
			if err := r.Status().Update(ctx, vlanAtt); err != nil {
				logger.Error(err, "Failed to update status after create failure")
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		if adopted {
			logger.Info("Adopted existing VLAN attachment", "attachmentID", vpcVLANAtt.ID, "name", createOpts.Name)
			r.emitEvent(vlanAtt, "Normal", "Adopted", "Adopted existing VLAN attachment %s", vpcVLANAtt.ID)
		} else {
			logger.Info("Created VLAN attachment", "attachmentID", vpcVLANAtt.ID)
			operatormetrics.ReconcileOpsTotal.WithLabelValues("vlanattachment", "create", "success").Inc()
			r.emitEvent(vlanAtt, "Normal", "Created", "Created VLAN attachment %s", vpcVLANAtt.ID)
		}

		vlanAtt.Status.AttachmentID = vpcVLANAtt.ID
		vlanAtt.Status.AttachmentStatus = "attached"
	}

	// Update common status fields
	vlanAtt.Status.SyncStatus = "Synced"
	meta.SetStatusCondition(&vlanAtt.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionTrue,
		Reason:  "Synced",
		Message: fmt.Sprintf("VLAN attachment %s is ready", vlanAtt.Status.AttachmentID),
	})
	now := metav1.Now()
	vlanAtt.Status.LastSyncTime = &now
	vlanAtt.Status.Message = fmt.Sprintf("Synced with VLAN attachment %s", vlanAtt.Status.AttachmentID)

	if err := r.Status().Update(ctx, vlanAtt); err != nil {
		logger.Error(err, "Failed to update status after create")
		return ctrl.Result{}, err
	}

	logger.Info("Successfully synced VLANAttachment", "attachmentID", vlanAtt.Status.AttachmentID)
	return ctrl.Result{}, nil
}

// reconcileDelete handles VLAN attachment deletion on unmanaged clusters.
func (r *Reconciler) reconcileDelete(ctx context.Context, vlanAtt *v1alpha1.VLANAttachment) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if vlanAtt.Status.AttachmentID != "" {
		if err := r.VPC.DeleteVLANAttachment(ctx, vlanAtt.Spec.BMServerID, vlanAtt.Status.AttachmentID); err != nil {
			logger.Error(err, "Failed to delete VLAN attachment", "attachmentID", vlanAtt.Status.AttachmentID)
			operatormetrics.ReconcileOpsTotal.WithLabelValues("vlanattachment", "delete", "error").Inc()
			r.emitEvent(vlanAtt, "Warning", "DeleteFailed", "Failed to delete VLAN attachment %s: %v", vlanAtt.Status.AttachmentID, err)
			vlanAtt.Status.SyncStatus = "Failed"
			vlanAtt.Status.Message = fmt.Sprintf("Failed to delete VLAN attachment: %v", err)
			if err := r.Status().Update(ctx, vlanAtt); err != nil {
				logger.Error(err, "Failed to update status after delete failure")
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		logger.Info("Deleted VLAN attachment", "attachmentID", vlanAtt.Status.AttachmentID)
		operatormetrics.ReconcileOpsTotal.WithLabelValues("vlanattachment", "delete", "success").Inc()
		r.emitEvent(vlanAtt, "Normal", "Deleted", "Deleted VLAN attachment %s", vlanAtt.Status.AttachmentID)
	}

	if err := finalizers.EnsureRemoved(ctx, r.Client, vlanAtt, "vpc.rovs.ibm.com/vlan-protection"); err != nil {
		logger.Error(err, "Failed to remove finalizer")
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

func (r *Reconciler) emitEvent(obj runtime.Object, eventType, reason, messageFmt string, args ...interface{}) {
	if r.Recorder != nil {
		r.Recorder.Eventf(obj, eventType, reason, messageFmt, args...)
	}
}

// SetupWithManager registers the VLANAttachment reconciler with the controller manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("vlanattachment-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VLANAttachment{}).
		Complete(r)
}
