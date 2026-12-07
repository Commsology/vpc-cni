package vni

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/refs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// refResolveRequeue is the backoff for a subnetRef that names a CR which is
// missing or has not yet recorded its VPC id — both transient during ordered
// creation, so requeue rather than fail the reconcile.
const refResolveRequeue = 15 * time.Second

// Reconciler reconciles VirtualNetworkInterface objects.
//
// On unmanaged clusters, VNIs are created/deleted via the VPC API (vpc.Client).
// On ROVS clusters, VNIs are created in the customer VPC account (vpc.Client),
// then attached to the cluster cross-account via the ROVS containers API
// (rovs.ROVSClient). Detach-before-delete finalizer ensures proper cleanup.
type Reconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	VPC      vpc.Client
	// IDs checks the VPC IDs a spec names. nil skips the checks; main.go must set it.
	IDs       *idcheck.Checker
	ROVS      rovs.ROVSClient // nil on unmanaged clusters
	ClusterID string
	Mode      rovs.ClusterMode
	// Tenants decides whether a tenant's namespace may hold this interface. nil
	// skips the check, as does a namespace that belongs to no tenant.
	Tenants *tenant.Admitter
}

// Reconcile handles VirtualNetworkInterface create/update/delete events.
//
// On unmanaged clusters:
//   - Creation: Create VPC VNI via vpc.VNIService.CreateVNI()
//   - Deletion: Delete VPC VNI via vpc.VNIService.DeleteVNI() + remove finalizer
//
// On ROVS clusters:
//   - Creation: Create VPC VNI, then attach via ROVS API with floating/pinned mode
//   - Deletion: Detach via ROVS API, then delete VPC VNI + remove finalizer
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling VirtualNetworkInterface", "name", req.Name, "namespace", req.Namespace, "mode", r.Mode)

	// Fetch the VirtualNetworkInterface object
	vni := &v1alpha1.VirtualNetworkInterface{}
	if err := r.Get(ctx, req.NamespacedName, vni); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Failed to fetch VirtualNetworkInterface")
		return ctrl.Result{}, err
	}

	// Route to appropriate handler based on cluster mode
	if r.Mode == rovs.ModeROVS {
		return r.reconcileROVS(ctx, vni)
	}

	// Unmanaged cluster: full lifecycle via VPC API
	if !vni.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, vni)
	}
	return r.reconcileNormal(ctx, vni)
}

// reconcileROVS handles VNI reconciliation on ROVS clusters.
//
// Unlike unmanaged mode, the worker nodes live in IBM's account, so the VNI is
// created in the customer VPC account (vpc.Client) and then attached to the
// cluster cross-account via the ROVS containers API (rovs.ROVSClient). Delete
// detaches then deletes the VPC VNI. Finalizers are used for detach-before-delete.
func (r *Reconciler) reconcileROVS(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if !vni.DeletionTimestamp.IsZero() {
		return r.reconcileDeleteROVS(ctx, vni)
	}

	// ROVS API must be reachable before we create/attach anything.
	if r.ROVS == nil || !r.ROVS.IsAvailable(ctx) {
		vni.Status.SyncStatus = "Pending"
		vni.Status.Message = "ROVS API unavailable; will retry."
		now := metav1.Now()
		vni.Status.LastSyncTime = &now
		if err := r.Status().Update(ctx, vni); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
	}

	// Finalizer for detach-before-delete.
	if err := finalizers.EnsureAdded(ctx, r.Client, vni, "vpc.rovs.ibm.com/vni-protection"); err != nil {
		return ctrl.Result{}, err
	}

	subnetID, subnetField, err := r.effectiveSubnet(ctx, vni)
	if err != nil {
		return r.waitOnSubnetRef(ctx, vni, err)
	}
	if err := r.checkIDs(ctx, vni, subnetField, subnetID); err != nil {
		return r.failCheck(ctx, vni, err)
	}
	tag, res, stop, err := r.admitTenant(ctx, vni)
	if stop || err != nil {
		return res, err
	}

	existed := vni.Status.VNIID != ""

	// Step 1: ensure the VPC VNI exists in the customer account (idempotent).
	if vni.Status.VNIID == "" {
		existing, listErr := r.VPC.GetVNIByName(ctx, r.vpcName(vni))
		if listErr == nil && existing != nil {
			// The name carries cluster and namespace, but never adopt a VNI that
			// sits in a different subnet than the one this object asks for.
			listErr = vpc.CheckVNIAdoptable(existing, r.vpcName(vni), subnetID)
		}
		if listErr != nil {
			logger.Error(listErr, "GetVNIByName failed; requeuing to avoid duplicate VNI", "name", r.vpcName(vni))
			vni.Status.SyncStatus = "Pending"
			vni.Status.Message = fmt.Sprintf("VNI lookup failed, retrying: %v", listErr)
			now := metav1.Now()
			vni.Status.LastSyncTime = &now
			_ = r.Status().Update(ctx, vni)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		if existing != nil {
			vni.Status.VNIID = existing.ID
			vni.Status.MACAddress = existing.MACAddress
			vni.Status.PrimaryIPv4 = existing.PrimaryIP.Address
			vni.Status.ReservedIPID = existing.PrimaryIP.ID
		} else {
			// Pass spec values through; vpc.CreateVNI is the single authority
			// that normalizes the spoofing/NAT relationship.
			nat := vni.Spec.EnableInfrastructureNat
			spoof := vni.Spec.AllowIPSpoofing
			created, err := r.VPC.CreateVNI(ctx, vpc.CreateVNIOptions{
				Name:                    r.vpcName(vni),
				SubnetID:                subnetID,
				SecurityGroupIDs:        vni.Spec.SecurityGroupIDs,
				EnableInfrastructureNat: &nat,
				AllowIPSpoofing:         &spoof,
				ClusterID:               r.ClusterID,
				Namespace:               vni.Namespace,
				RequestedIP:             vni.Spec.RequestedIP,
				Tenant:                  tag,
			})
			if err != nil {
				vni.Status.SyncStatus = "Failed"
				vni.Status.Message = fmt.Sprintf("VPC CreateVNI failed: %v", err)
				now := metav1.Now()
				vni.Status.LastSyncTime = &now
				_ = r.Status().Update(ctx, vni)
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			vni.Status.VNIID = created.ID
			vni.Status.MACAddress = created.MACAddress
			vni.Status.PrimaryIPv4 = created.PrimaryIP.Address
			vni.Status.ReservedIPID = created.PrimaryIP.ID
		}
	}

	// Step 2: poll VPC for MAC/IP if not yet assigned.
	if vni.Status.MACAddress == "" || vni.Status.PrimaryIPv4 == "" || vni.Status.PrimaryIPv4 == "0.0.0.0" {
		fresh, err := r.VPC.GetVNI(ctx, vni.Status.VNIID)
		if err != nil {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		if fresh.MACAddress == "" || fresh.PrimaryIP.Address == "" || fresh.PrimaryIP.Address == "0.0.0.0" {
			vni.Status.SyncStatus = "Pending"
			vni.Status.Message = "Awaiting MAC/IP assignment from VPC"
			now := metav1.Now()
			vni.Status.LastSyncTime = &now
			_ = r.Status().Update(ctx, vni)
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		vni.Status.MACAddress = fresh.MACAddress
		vni.Status.PrimaryIPv4 = fresh.PrimaryIP.Address
		vni.Status.ReservedIPID = fresh.PrimaryIP.ID
	}

	// Step 3: attach the VNI to the cluster (floating) or a worker (pinned).
	if !vni.Status.Attached {
		// Idempotency: the platform is the source of truth. If a prior reconcile
		// attached this VNI but failed to persist status, don't re-attach.
		if atts, listErr := r.ROVS.ListAttachments(ctx, r.ClusterID); listErr == nil {
			for _, a := range atts {
				if a.VNIID == vni.Status.VNIID {
					vni.Status.Attached = true
					vni.Status.WorkerID = a.WorkerID
					break
				}
			}
		}
	}
	if !vni.Status.Attached {
		attachOpts := rovs.AttachOptions{
			VNIID:      vni.Status.VNIID,
			VLANID:     vni.Spec.VLANID,
			AutoDelete: vni.Spec.AutoDelete,
		}
		if vni.Spec.WorkerID != "" {
			attachOpts.WorkerID = vni.Spec.WorkerID
		} else {
			attachOpts.ClusterID = r.ClusterID
		}
		att, err := r.ROVS.AttachVNI(ctx, attachOpts)
		if err != nil {
			vni.Status.SyncStatus = "Failed"
			vni.Status.Message = fmt.Sprintf("ROVS AttachVNI failed: %v", err)
			now := metav1.Now()
			vni.Status.LastSyncTime = &now
			_ = r.Status().Update(ctx, vni)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		vni.Status.Attached = true
		vni.Status.WorkerID = att.WorkerID
		// Eagerly persist the attached state so that a subsequent crash does not
		// cause a duplicate attach on the next reconcile.
		if statusErr := r.Status().Update(ctx, vni); statusErr != nil {
			logger.Error(statusErr, "Failed to persist Attached=true after AttachVNI", "vniID", vni.Status.VNIID)
		}
	}

	if existed && groupsMayHaveChanged(vni) {
		if res, failed := r.syncSecurityGroups(ctx, vni); failed {
			return res, nil
		}
	}

	msg := fmt.Sprintf("VNI %s attached to cluster %s (VLAN %d)", vni.Status.VNIID, r.ClusterID, vni.Spec.VLANID)
	if unchangedSync(vni, msg) {
		return ctrl.Result{}, nil
	}
	vni.Status.SyncStatus = "Synced"
	vni.Status.Message = msg
	now := metav1.Now()
	vni.Status.LastSyncTime = &now
	meta.SetStatusCondition(&vni.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionTrue,
		Reason:             "Synced",
		Message:            fmt.Sprintf("VPC VNI %s is ready", vni.Status.VNIID),
		ObservedGeneration: vni.Generation,
	})
	if err := r.Status().Update(ctx, vni); err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("Synced ROVS VNI attachment", "vniID", vni.Status.VNIID, "worker", vni.Status.WorkerID)
	return ctrl.Result{}, nil
}

// reconcileDeleteROVS detaches the VNI from the cluster (ROVS API) and then
// deletes the VPC VNI (unless the platform auto-deleted it), then removes the
// finalizer.
func (r *Reconciler) reconcileDeleteROVS(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// The VPC VNI may exist without status.vniID: the object was deleted after
	// create but before the ID was saved. The generated name carries the
	// cluster, namespace and object name, so look it up the way create does.
	vniID := vni.Status.VNIID
	if vniID == "" {
		existing, err := r.VPC.GetVNIByName(ctx, r.vpcName(vni))
		if err != nil {
			logger.Error(err, "GetVNIByName failed; keeping the finalizer so the VNI is not leaked", "name", r.vpcName(vni))
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		if existing != nil {
			vniID = existing.ID
		}
	}

	// Step 1: detach from the cluster/worker if attached.
	// Derive actual attachment state from the platform — status.Attached may be
	// stale if a prior reconcile attached the VNI but crashed before persisting.
	attached := vni.Status.Attached
	if !attached && r.ROVS != nil && vniID != "" {
		atts, err := r.ROVS.ListAttachments(ctx, r.ClusterID)
		if err != nil {
			// Not knowing is not the same as "detached": deleting a VNI that
			// may still be attached would fail or leak the binding.
			logger.Error(err, "ROVS ListAttachments failed; keeping the finalizer", "vniID", vniID)
			vni.Status.Message = fmt.Sprintf("ROVS ListAttachments failed: %v", err)
			_ = r.Status().Update(ctx, vni)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		for _, a := range atts {
			if a.VNIID == vniID {
				attached = true
				break
			}
		}
	}
	if attached && r.ROVS != nil && vniID != "" {
		detach := rovs.DetachOptions{VNIID: vniID}
		if vni.Spec.WorkerID != "" {
			detach.WorkerID = vni.Spec.WorkerID
		} else {
			detach.ClusterID = r.ClusterID
		}
		if err := r.ROVS.DetachVNI(ctx, detach); err != nil && rovs.IsAlreadyDetached(err) {
			logger.Info("Platform reports the VNI is not attached; nothing to detach", "vniID", vniID)
		} else if err != nil {
			// A VPC VNI that is already gone cannot be detached, and is not
			// attached to anything: go on and remove the finalizer.
			if _, gerr := r.VPC.GetVNI(ctx, vniID); !vpc.IsNotFoundError(gerr) {
				logger.Error(err, "ROVS DetachVNI failed", "vniID", vniID)
				vni.Status.Message = fmt.Sprintf("ROVS DetachVNI failed: %v", err)
				_ = r.Status().Update(ctx, vni)
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			logger.Info("VPC VNI already deleted; nothing to detach", "vniID", vniID)
		}
		vni.Status.Attached = false
	}

	// Always delete the VPC VNI — it was created with auto_delete=false, so we
	// must delete it explicitly.
	if vniID != "" {
		if err := r.VPC.DeleteVNI(ctx, vniID); err != nil && !vpc.IsNotFoundError(err) {
			logger.Error(err, "VPC DeleteVNI failed", "vniID", vniID)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
	}

	// Step 3: remove finalizer.
	if err := finalizers.EnsureRemoved(ctx, r.Client, vni, "vpc.rovs.ibm.com/vni-protection"); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// effectiveSubnet returns the subnet this VNI asks for and the field it came
// from: spec.subnetID, or else the subnet that spec.subnetRef resolves to.
func (r *Reconciler) effectiveSubnet(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface) (id, field string, err error) {
	if vni.Spec.SubnetID != "" || vni.Spec.SubnetRef == "" {
		return vni.Spec.SubnetID, "spec.subnetID", nil
	}
	id, err = refs.ResolveSubnetID(ctx, r.Client, vni.Namespace, vni.Spec.SubnetRef)
	return id, "spec.subnetRef", err
}

// waitOnSubnetRef records that spec.subnetRef cannot be resolved yet.
func (r *Reconciler) waitOnSubnetRef(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface, err error) (ctrl.Result, error) {
	log.FromContext(ctx).Info("Waiting on subnetRef", "subnetRef", vni.Spec.SubnetRef, "reason", err)
	vni.Status.SyncStatus = "Pending"
	vni.Status.Message = fmt.Sprintf("waiting on subnetRef %q: %v", vni.Spec.SubnetRef, err)
	now := metav1.Now()
	vni.Status.LastSyncTime = &now
	_ = r.Status().Update(ctx, vni)
	return ctrl.Result{RequeueAfter: refResolveRequeue}, nil
}

// checkIDs checks the subnet, security groups, cluster ID and (ROVS) worker
// the spec names. It is a no-op when no checker is configured.
func (r *Reconciler) checkIDs(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface, subnetField, subnetID string) error {
	c := r.IDs
	if c == nil {
		return nil
	}
	if err := idcheck.Wrap(subnetField, c.SubnetInVPCZone(ctx, subnetField, subnetID)); err != nil {
		return err
	}
	if err := idcheck.Wrap("spec.securityGroupIDs", c.SecurityGroupsInVPC(ctx, "spec.securityGroupIDs", vni.Spec.SecurityGroupIDs)); err != nil {
		return err
	}
	if err := c.EmptyOrEqual("spec.clusterID", vni.Spec.ClusterID, c.ClusterID, "cluster ID"); err != nil {
		return err
	}
	if r.Mode == rovs.ModeROVS && vni.Spec.WorkerID != "" {
		return idcheck.Wrap("spec.workerID", c.WorkerInCluster(ctx, "spec.workerID", vni.Spec.WorkerID))
	}
	return nil
}

// failCheck records a failed ID check without touching the VPC VNI. A refusal
// sets Failed and waits for the spec to change; an answer that could not be
// read sets Pending and retries.
func (r *Reconciler) failCheck(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface, err error) (ctrl.Result, error) {
	result := ctrl.Result{}
	if idcheck.IsRefused(err) {
		r.emitEvent(vni, "Warning", "RefusedReference", "%s", err.Error())
		vni.Status.SyncStatus = "Failed"
		meta.SetStatusCondition(&vni.Status.Conditions, metav1.Condition{
			Type: "Ready", Status: metav1.ConditionFalse, Reason: "RefusedReference", Message: err.Error(),
		})
	} else {
		vni.Status.SyncStatus = "Pending"
		result.RequeueAfter = 30 * time.Second
	}
	vni.Status.Message = err.Error()
	now := metav1.Now()
	vni.Status.LastSyncTime = &now
	if err := r.Status().Update(ctx, vni); err != nil {
		return ctrl.Result{}, err
	}
	return result, nil
}

// vpcName is the name of the VNI in the VPC. It carries the cluster and
// namespace so same-named VNIs in different namespaces never share a name.
func (r *Reconciler) vpcName(vni *v1alpha1.VirtualNetworkInterface) string {
	return network.VPCName(r.ClusterID, "vni", vni.Namespace, vni.Name)
}

// reconcileNormal handles VNI creation/update on unmanaged clusters via VPC API.
func (r *Reconciler) reconcileNormal(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Step 1: Add finalizer
	if err := finalizers.EnsureAdded(ctx, r.Client, vni, "vpc.rovs.ibm.com/vni-protection"); err != nil {
		logger.Error(err, "Failed to add finalizer")
		return ctrl.Result{}, err
	}

	subnetID, subnetField, err := r.effectiveSubnet(ctx, vni)
	if err != nil {
		return r.waitOnSubnetRef(ctx, vni, err)
	}
	if err := r.checkIDs(ctx, vni, subnetField, subnetID); err != nil {
		return r.failCheck(ctx, vni, err)
	}
	tag, res, stop, err := r.admitTenant(ctx, vni)
	if stop || err != nil {
		return res, err
	}

	existed := vni.Status.VNIID != ""

	// Step 2: Create VPC VNI (only on initial creation, not on updates)
	if vni.Status.VNIID == "" {
		// Pass spec values through; vpc.CreateVNI is the single authority that
		// normalizes the spoofing/NAT relationship.
		nat := vni.Spec.EnableInfrastructureNat
		spoof := vni.Spec.AllowIPSpoofing

		// Build VNI creation options
		createOpts := vpc.CreateVNIOptions{
			Name:                    r.vpcName(vni),
			SubnetID:                subnetID,
			SecurityGroupIDs:        vni.Spec.SecurityGroupIDs,
			EnableInfrastructureNat: &nat,
			AllowIPSpoofing:         &spoof,
			ClusterID:               r.ClusterID,
			Namespace:               vni.Namespace,
			VMName:                  "",
			RequestedIP:             vni.Spec.RequestedIP,
			Tenant:                  tag,
		}

		// Extract VM name from reference if available
		if vni.Spec.VMRef != nil {
			createOpts.VMName = vni.Spec.VMRef.Name
		}

		// Idempotency: check for an existing VNI with this name in case a previous
		// reconcile created it but the status update failed before recording the ID.
		existing, listErr := r.VPC.GetVNIByName(ctx, r.vpcName(vni))
		if listErr == nil && existing != nil {
			// The name carries cluster and namespace, but never adopt a VNI that
			// sits in a different subnet than the one this object asks for.
			listErr = vpc.CheckVNIAdoptable(existing, r.vpcName(vni), subnetID)
		}
		if listErr != nil {
			logger.Error(listErr, "GetVNIByName failed; requeuing to avoid duplicate VNI", "name", r.vpcName(vni))
			vni.Status.SyncStatus = "Pending"
			vni.Status.Message = fmt.Sprintf("VNI lookup failed, retrying: %v", listErr)
			now := metav1.Now()
			vni.Status.LastSyncTime = &now
			_ = r.Status().Update(ctx, vni)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}

		if existing != nil {
			// Previous create succeeded but status was never persisted — adopt it.
			logger.Info("Adopting existing VPC VNI by name", "vniID", existing.ID, "name", r.vpcName(vni))
			r.emitEvent(vni, "Normal", "Adopted", "Adopted existing VPC VNI %s", existing.ID)
			vni.Status.VNIID = existing.ID
			vni.Status.MACAddress = existing.MACAddress
			vni.Status.PrimaryIPv4 = existing.PrimaryIP.Address
			vni.Status.ReservedIPID = existing.PrimaryIP.ID
		} else {
			vpcVNI, err := r.VPC.CreateVNI(ctx, createOpts)
			if err != nil {
				logger.Error(err, "Failed to create VPC VNI")
				operatormetrics.ReconcileOpsTotal.WithLabelValues("vni", "create", "error").Inc()
				r.emitEvent(vni, "Warning", "CreateFailed", "Failed to create VNI: %v", err)
				vni.Status.SyncStatus = "Failed"
				vni.Status.Message = fmt.Sprintf("Failed to create VNI: %v", err)
				meta.SetStatusCondition(&vni.Status.Conditions, metav1.Condition{
					Type:    "Ready",
					Status:  metav1.ConditionFalse,
					Reason:  "CreateFailed",
					Message: fmt.Sprintf("VPC API error: %v", err),
				})
				if err := r.Status().Update(ctx, vni); err != nil {
					logger.Error(err, "Failed to update status after create failure")
				}
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			operatormetrics.ReconcileOpsTotal.WithLabelValues("vni", "create", "success").Inc()
			r.emitEvent(vni, "Normal", "Created", "Created VPC VNI %s", vpcVNI.ID)
			logger.Info("Created VPC VNI", "vniID", vpcVNI.ID)
			vni.Status.VNIID = vpcVNI.ID
			vni.Status.MACAddress = vpcVNI.MACAddress
			vni.Status.PrimaryIPv4 = vpcVNI.PrimaryIP.Address
			vni.Status.ReservedIPID = vpcVNI.PrimaryIP.ID
		}
	}

	// VPC assigns MAC and reserved IP asynchronously after creation.
	// Refresh from VPC if they are not yet populated; requeue if still pending.
	if vni.Status.VNIID != "" && (vni.Status.MACAddress == "" || vni.Status.PrimaryIPv4 == "" || vni.Status.PrimaryIPv4 == "0.0.0.0") {
		fresh, err := r.VPC.GetVNI(ctx, vni.Status.VNIID)
		if err != nil {
			logger.Error(err, "Failed to poll VNI for MAC/IP", "vniID", vni.Status.VNIID)
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		if fresh.MACAddress == "" || fresh.PrimaryIP.Address == "" || fresh.PrimaryIP.Address == "0.0.0.0" {
			logger.Info("VNI MAC/IP not yet assigned by VPC, requeueing", "vniID", vni.Status.VNIID)
			vni.Status.SyncStatus = "Pending"
			vni.Status.Message = "VPC VNI created, awaiting MAC/IP assignment"
			pendingNow := metav1.Now()
			vni.Status.LastSyncTime = &pendingNow
			if statusErr := r.Status().Update(ctx, vni); statusErr != nil {
				logger.Error(statusErr, "Failed to update pending status")
			}
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		vni.Status.MACAddress = fresh.MACAddress
		vni.Status.PrimaryIPv4 = fresh.PrimaryIP.Address
		vni.Status.ReservedIPID = fresh.PrimaryIP.ID
	}

	if existed && groupsMayHaveChanged(vni) {
		if res, failed := r.syncSecurityGroups(ctx, vni); failed {
			return res, nil
		}
	}

	msg := fmt.Sprintf("Synced with VPC VNI %s", vni.Status.VNIID)
	if unchangedSync(vni, msg) {
		return ctrl.Result{}, nil
	}

	// Update common status fields
	vni.Status.SyncStatus = "Synced"
	now := metav1.Now()
	vni.Status.LastSyncTime = &now
	vni.Status.Message = msg
	meta.SetStatusCondition(&vni.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionTrue,
		Reason:             "Synced",
		Message:            fmt.Sprintf("VPC VNI %s is ready", vni.Status.VNIID),
		ObservedGeneration: vni.Generation,
	})

	if err := r.Status().Update(ctx, vni); err != nil {
		logger.Error(err, "Failed to update status after create")
		return ctrl.Result{}, err
	}

	logger.Info("Successfully synced VirtualNetworkInterface", "vniID", vni.Status.VNIID)
	return ctrl.Result{}, nil
}

// unchangedSync reports whether the VNI is already Synced with this message
// and a Ready condition for its generation. Writing the status again would
// change only the time, and each write starts another pass.
func unchangedSync(vni *v1alpha1.VirtualNetworkInterface, msg string) bool {
	c := meta.FindStatusCondition(vni.Status.Conditions, "Ready")
	return vni.Status.SyncStatus == "Synced" && vni.Status.Message == msg &&
		c != nil && c.Status == metav1.ConditionTrue && c.ObservedGeneration == vni.Generation &&
		c.Message == fmt.Sprintf("VPC VNI %s is ready", vni.Status.VNIID)
}

// groupsMayHaveChanged reports whether the spec changed since the last pass
// that synced. The sync reads the VPC, so an unchanged VNI skips it.
func groupsMayHaveChanged(vni *v1alpha1.VirtualNetworkInterface) bool {
	c := meta.FindStatusCondition(vni.Status.Conditions, "Ready")
	return c == nil || c.Status != metav1.ConditionTrue || c.ObservedGeneration != vni.Generation
}

// syncSecurityGroups makes the VPC VNI's security groups match the spec. It
// adds the missing groups before it removes the extra ones, so the VNI never
// has no group. An empty spec means the VPC default group, chosen when the VNI
// was created, and is left alone. On a failure it records the reason and
// returns the requeue with failed set.
func (r *Reconciler) syncSecurityGroups(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface) (ctrl.Result, bool) {
	want := vni.Spec.SecurityGroupIDs
	if len(want) == 0 {
		return ctrl.Result{}, false
	}
	logger := log.FromContext(ctx)
	fail := func(err error) (ctrl.Result, bool) {
		logger.Error(err, "security groups not yet applied", "vniID", vni.Status.VNIID)
		vni.Status.SyncStatus = "Pending"
		vni.Status.Message = fmt.Sprintf("security groups not yet applied, retrying: %v", err)
		now := metav1.Now()
		vni.Status.LastSyncTime = &now
		_ = r.Status().Update(ctx, vni)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, true
	}
	cur, err := r.VPC.GetVNI(ctx, vni.Status.VNIID)
	if err != nil {
		return fail(err)
	}
	has := map[string]bool{}
	for _, id := range cur.SecurityGroupIDs {
		has[id] = true
	}
	wanted := map[string]bool{}
	for _, id := range want {
		wanted[id] = true
		if !has[id] {
			if err := r.VPC.AttachVNISecurityGroup(ctx, vni.Status.VNIID, id); err != nil {
				return fail(err)
			}
			logger.Info("Attached security group", "vniID", vni.Status.VNIID, "securityGroup", id)
		}
	}
	for _, id := range cur.SecurityGroupIDs {
		if wanted[id] {
			continue
		}
		// The firewall's group stays: an edit to the VNI must not take the VM
		// out from under the firewall.
		g, err := r.VPC.GetSecurityGroup(ctx, id)
		if err != nil {
			return fail(err)
		}
		if firewall.IsPerimeterGroup(r.ClusterID, g.Name) {
			continue
		}
		if err := r.VPC.DetachVNISecurityGroup(ctx, vni.Status.VNIID, id); err != nil {
			return fail(err)
		}
		logger.Info("Detached security group", "vniID", vni.Status.VNIID, "securityGroup", id)
	}
	return ctrl.Result{}, false
}

// reconcileDelete handles VNI deletion on unmanaged clusters.
// On ROVS clusters, VNIs are managed by the platform and cannot be deleted directly.
func (r *Reconciler) reconcileDelete(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Step 1: Delete VPC VNI if it exists
	if vni.Status.VNIID != "" {
		if err := r.VPC.DeleteVNI(ctx, vni.Status.VNIID); err != nil {
			if vpc.IsNotFoundError(err) {
				logger.Info("VPC VNI already deleted, proceeding with finalizer removal", "vniID", vni.Status.VNIID)
			} else {
				logger.Error(err, "Failed to delete VPC VNI", "vniID", vni.Status.VNIID)
				operatormetrics.ReconcileOpsTotal.WithLabelValues("vni", "delete", "error").Inc()
				r.emitEvent(vni, "Warning", "DeleteFailed", "Failed to delete VNI %s: %v", vni.Status.VNIID, err)
				vni.Status.SyncStatus = "Failed"
				vni.Status.Message = fmt.Sprintf("Failed to delete VNI: %v", err)
				if err := r.Status().Update(ctx, vni); err != nil {
					logger.Error(err, "Failed to update status after delete failure")
				}
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
		}
		operatormetrics.ReconcileOpsTotal.WithLabelValues("vni", "delete", "success").Inc()
		r.emitEvent(vni, "Normal", "Deleted", "Deleted VPC VNI %s", vni.Status.VNIID)
		logger.Info("Deleted VPC VNI", "vniID", vni.Status.VNIID)
	}

	// Step 2: Remove finalizer
	if err := finalizers.EnsureRemoved(ctx, r.Client, vni, "vpc.rovs.ibm.com/vni-protection"); err != nil {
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

// SetupWithManager registers the VirtualNetworkInterface reconciler with the controller manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("vni-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VirtualNetworkInterface{}).
		Watches(&v1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.vnisOfTenant)).
		Complete(r)
}

// tenantRetry is how long an interface waits when a quota or account limit
// refuses it. A change to any Tenant wakes it sooner.
const tenantRetry = 5 * time.Minute

// admitTenant asks the tenant that owns the interface's namespace whether it
// may hold a VNI. tag is the tenant to put on the VPC VNI, "" for the platform.
// The bool is true when the caller must stop. An interface a real VM controls
// is already counted by the VM, so only its allow lists are checked.
func (r *Reconciler) admitTenant(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface) (tag string, res ctrl.Result, stop bool, err error) {
	if r.Tenants == nil {
		return "", ctrl.Result{}, false, nil
	}
	want, uses := tenant.WantVNI(vni)
	held := tenant.HeldVNI(vni)
	holds := held != nil

	child, err := r.Tenants.CoveredByParent(ctx, vni)
	if err != nil {
		return "", ctrl.Result{}, true, err
	}
	var grant *v1alpha1.TenantGrant
	if child {
		err = r.Tenants.AllowUses(ctx, vni, uses)
	} else {
		grant, err = r.Tenants.Admit(ctx, tenant.Request{
			Object: vni, Current: vni.Status.Tenant, Want: want, Uses: uses, Held: held,
		})
	}
	if refusal, ok := tenant.AsRefusal(err); ok {
		if grant != nil {
			vni.Status.Tenant = grant // what it already holds still counts
		}
		res, err := r.refuse(ctx, vni, refusal, holds)
		return "", res, true, err
	}
	if err != nil {
		return "", ctrl.Result{}, true, err
	}
	if grant != nil && (vni.Status.Tenant == nil || *vni.Status.Tenant != *grant) {
		vni.Status.Tenant = grant
		if err := r.Status().Update(ctx, vni); err != nil {
			return "", ctrl.Result{}, true, err
		}
	}
	tag, err = r.Tenants.TagFor(ctx, vni, vni.Status.Tenant)
	if err != nil {
		return "", ctrl.Result{}, true, err
	}
	return tag, ctrl.Result{}, false, nil
}

// refuse records a tenant refusal on the object.
func (r *Reconciler) refuse(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface, refusal *tenant.Refusal, holds bool) (ctrl.Result, error) {
	r.emitEvent(vni, "Warning", refusal.Reason, "%s", refusal.Message)
	msg, result := refusal.Message, ctrl.Result{}
	if refusal.Waits() {
		vni.Status.SyncStatus = "Pending"
		result.RequeueAfter = tenantRetry
	} else {
		vni.Status.SyncStatus = "Failed"
		if holds {
			msg = "no longer allowed: " + msg
		}
	}
	meta.SetStatusCondition(&vni.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: metav1.ConditionFalse, Reason: refusal.Reason, Message: msg,
	})
	vni.Status.Message = msg
	now := metav1.Now()
	vni.Status.LastSyncTime = &now
	if err := r.Status().Update(ctx, vni); err != nil {
		return ctrl.Result{}, err
	}
	return result, nil
}

// vnisOfTenant wakes every interface in the namespaces a Tenant lists.
func (r *Reconciler) vnisOfTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	t, ok := obj.(*v1alpha1.Tenant)
	if !ok {
		return nil
	}
	var out []reconcile.Request
	for _, ns := range t.Spec.Namespaces {
		var list v1alpha1.VirtualNetworkInterfaceList
		if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
			continue
		}
		for _, v := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: v.Namespace, Name: v.Name}})
		}
	}
	return out
}
