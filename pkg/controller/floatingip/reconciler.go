package floatingip

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/refs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// refResolveRequeue is the backoff for a vniRef that names a CR which is
// missing or has not yet recorded its VPC id — both transient during ordered
// creation, so requeue rather than fail the reconcile.
const refResolveRequeue = 15 * time.Second

// Reconciler reconciles FloatingIP objects.
type Reconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	VPC      vpc.Client
	// IDs checks the VPC IDs a spec names. nil skips the checks; main.go must set it.
	IDs       *idcheck.Checker
	ClusterID string
	// Tenants decides whether a tenant's namespace may hold this floating IP.
	// nil skips the check, as does a namespace that belongs to no tenant.
	Tenants *tenant.Admitter
}

// Reconcile handles FloatingIP create/update/delete events.
//
// Creation/Update flow:
//  1. Add finalizer
//  2. Create floating IP via vpc.FloatingIPService.CreateFloatingIP()
//  3. Update status with fipID, address, and lastSyncTime
//
// Deletion flow:
//  1. Delete floating IP via vpc.FloatingIPService.DeleteFloatingIP()
//  2. Remove finalizer
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling FloatingIP", "name", req.Name, "namespace", req.Namespace)

	// Fetch the FloatingIP object
	fip := &v1alpha1.FloatingIP{}
	if err := r.Get(ctx, req.NamespacedName, fip); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Failed to fetch FloatingIP")
		return ctrl.Result{}, err
	}

	// Handle deletion
	if !fip.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, fip)
	}

	// Handle creation/update
	return r.reconcileNormal(ctx, fip)
}

// reconcileNormal handles FloatingIP creation and updates.
func (r *Reconciler) reconcileNormal(ctx context.Context, fip *v1alpha1.FloatingIP) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if err := finalizers.EnsureAdded(ctx, r.Client, fip, "vpc.rovs.ibm.com/fip-protection"); err != nil {
		logger.Error(err, "Failed to add finalizer")
		return ctrl.Result{}, err
	}

	vniID, vniField := fip.Spec.VNIID, "spec.vniID"
	if vniID == "" && fip.Spec.VNIRef != "" {
		resolved, err := refs.ResolveVNIID(ctx, r.Client, fip.Namespace, fip.Spec.VNIRef)
		if err != nil {
			logger.Info("Waiting on vniRef", "vniRef", fip.Spec.VNIRef, "reason", err)
			fip.Status.SyncStatus = "Pending"
			fip.Status.Message = fmt.Sprintf("waiting on vniRef %q: %v", fip.Spec.VNIRef, err)
			now := metav1.Now()
			fip.Status.LastSyncTime = &now
			_ = r.Status().Update(ctx, fip)
			return ctrl.Result{RequeueAfter: refResolveRequeue}, nil
		}
		vniID, vniField = resolved, "spec.vniRef"
	}

	// Check the VNI before any floating IP lookup or write. A floating IP that
	// already exists and now breaks the rule is left as it is.
	if err := r.checkVNI(ctx, vniField, vniID); err != nil {
		return r.failCreate(ctx, fip, err)
	}

	tag, res, stop, err := r.admitTenant(ctx, fip)
	if stop || err != nil {
		return res, err
	}
	if tag != "" && fip.Status.FIPID == "" {
		if err := r.targetBelongsTo(ctx, fip, vniID, tag); err != nil {
			return r.failCreate(ctx, fip, err)
		}
	}

	// Create or adopt the floating IP (only until its ID is recorded).
	if fip.Status.FIPID == "" {
		generated := r.generatedName(fip)
		name := fip.Spec.Name
		if name == "" {
			name = generated
		}

		vpcFIP, createdName, adopted, err := r.findOrCreate(ctx, fip, name, generated, vniID, tag)
		if err != nil {
			return r.failCreate(ctx, fip, err)
		}
		fip.Status.FIPID = vpcFIP.ID
		fip.Status.Address = vpcFIP.Address
		fip.Status.TargetVNIID = vpcFIP.Target
		fip.Status.CreatedName = createdName
		fip.Status.Adopted = adopted
	}

	fip.Status.SyncStatus = "Synced"
	now := metav1.Now()
	fip.Status.LastSyncTime = &now
	fip.Status.Message = fmt.Sprintf("Synced with floating IP %s (%s)", fip.Status.FIPID, fip.Status.Address)
	meta.SetStatusCondition(&fip.Status.Conditions, metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionTrue,
		Reason:  "Synced",
		Message: fmt.Sprintf("Floating IP %s (%s) is ready", fip.Status.FIPID, fip.Status.Address),
	})

	if err := r.Status().Update(ctx, fip); err != nil {
		logger.Error(err, "Failed to update status after create")
		return ctrl.Result{}, err
	}

	logger.Info("Successfully synced FloatingIP", "fipID", fip.Status.FIPID, "address", fip.Status.Address)
	return ctrl.Result{}, nil
}

func (r *Reconciler) generatedName(fip *v1alpha1.FloatingIP) string {
	return network.VPCName(r.ClusterID, "fip", fip.Namespace, fip.Name)
}

// notTaggedError means an existing floating IP with the wanted name is not this
// cluster's and was not asked for by binding. Nothing is written to VPC.
type notTaggedError struct{ name, clusterTag string }

func (e *notTaggedError) Error() string {
	return fmt.Sprintf("Floating IP `%s` exists and is not tagged for this cluster. To use it, tag it `%s`.", e.name, e.clusterTag)
}

// ownedByOtherError means a cluster-tagged floating IP records another resource
// as its owner. Nothing is written to VPC.
type ownedByOtherError struct{ name, owner string }

func (e *ownedByOtherError) Error() string {
	return fmt.Sprintf("Floating IP `%s` belongs to another resource (%s).", e.name, e.owner)
}

// checkReadError means a check could not be read: transient, not a refusal.
type checkReadError struct {
	field string
	err   error
}

func (e *checkReadError) Error() string {
	return fmt.Sprintf("could not check %s: %v", e.field, e.err)
}
func (e *checkReadError) Unwrap() error { return e.err }

// checkVNI requires the VNI the floating IP targets to be in this cluster's
// VPC. It is a no-op without a target or without a configured checker.
func (r *Reconciler) checkVNI(ctx context.Context, field, vniID string) error {
	if r.IDs == nil || vniID == "" {
		return nil
	}
	err := r.IDs.VNIInVPC(ctx, field, vniID)
	if err != nil && !idcheck.IsRefused(err) {
		return &checkReadError{field: field, err: err}
	}
	return err
}

const ownerKind = "floatingip"

// ownerName is the owner recorded on floating IPs this CR creates. It includes
// the namespace so same-named CRs in different namespaces cannot claim each other's.
// The separator is ":": it never appears in a namespace or CR name, and tag
// sanitising keeps it. A "." would not do: the old build recorded only the CR
// name, which may contain dots, so "ns-b.test" would match namespace ns-b name test.
func ownerName(fip *v1alpha1.FloatingIP) string { return fip.Namespace + ":" + fip.Name }

// findOrCreate returns the floating IP for this CR. createdName is set when the
// operator made it (now, or in an earlier reconcile whose status write was
// lost); adopted is set when it took over one it did not make.
func (r *Reconciler) findOrCreate(ctx context.Context, fip *v1alpha1.FloatingIP, name, generated, vniID, tag string) (found *vpc.FloatingIP, createdName string, adopted bool, err error) {
	existing, err := vpc.FindFloatingIPByName(ctx, r.VPC, name, vniID)
	if err != nil {
		return nil, "", false, fmt.Errorf("look up floating IP %q: %w", name, err)
	}

	if existing == nil {
		created, err := r.VPC.CreateFloatingIP(ctx, vpc.CreateFloatingIPOptions{
			Name:      name,
			Zone:      fip.Spec.Zone,
			VNIID:     vniID,
			ClusterID: r.ClusterID,
			OwnerKind: ownerKind,
			OwnerName: ownerName(fip),
			Tenant:    tag,
		})
		if err != nil {
			return nil, "", false, err
		}
		logger := log.FromContext(ctx)
		logger.Info("Created floating IP", "fipID", created.ID)
		operatormetrics.ReconcileOpsTotal.WithLabelValues("floatingip", "create", "success").Inc()
		r.emitEvent(fip, "Normal", "Created", "Created floating IP %s (%s)", created.ID, created.Address)
		return created, name, false, nil
	}

	// A generated name can only be this operator's own (recovery after a lost status write).
	if name == generated {
		r.emitEvent(fip, "Normal", "Adopted", "Adopted existing floating IP %s (%s)", existing.ID, existing.Address)
		return existing, name, false, nil
	}

	var tags []string
	if existing.CRN != "" {
		if tags, err = r.VPC.ListAttachedTags(ctx, existing.CRN); err != nil {
			return nil, "", false, &checkReadError{field: "spec.name", err: err}
		}
	}
	clusterTagged := vpc.HasClusterTag(tags, r.ClusterID)
	if clusterTagged {
		if vpc.HasTag(tags, vpc.OwnerTag(ownerKind, ownerName(fip))) {
			r.emitEvent(fip, "Normal", "Adopted", "Adopted existing floating IP %s (%s)", existing.ID, existing.Address)
			return existing, name, false, nil
		}
		for _, t := range tags {
			if v, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(t)), vpc.TagOwnerPrefix); ok {
				return nil, "", false, &ownedByOtherError{name: name, owner: v}
			}
		}
	}
	if !clusterTagged && (vniID == "" || existing.Target != vniID) {
		return nil, "", false, &notTaggedError{name: name, clusterTag: vpc.ClusterTag(r.ClusterID)}
	}
	// The rest takes over a floating IP the cluster did not make: the tenant
	// must list it, and it counts as used, not made.
	if err := r.adoptAllowed(ctx, fip, existing.ID); err != nil {
		return nil, "", false, err
	}
	if existing.Target == "" && vniID != "" {
		if _, err := r.VPC.UpdateFloatingIP(ctx, existing.ID, vpc.UpdateFloatingIPOptions{TargetID: vniID}); err != nil {
			return nil, "", false, fmt.Errorf("bind floating IP %q: %w", name, err)
		}
		existing.Target = vniID
	}
	r.emitEvent(fip, "Normal", "Adopted", "Adopted existing floating IP %s (%s)", existing.ID, existing.Address)
	return existing, "", true, nil
}

func (r *Reconciler) failCreate(ctx context.Context, fip *v1alpha1.FloatingIP, err error) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	var notTagged *notTaggedError
	var other *ownedByOtherError
	var unread *checkReadError

	var refusal *tenant.Refusal

	switch {
	case errors.As(err, &refusal):
		fip.Status.SyncStatus = "Failed"
		fip.Status.Message = refusal.Message
		r.emitEvent(fip, "Warning", refusal.Reason, "%s", refusal.Message)
		meta.SetStatusCondition(&fip.Status.Conditions, metav1.Condition{
			Type: "Ready", Status: metav1.ConditionFalse, Reason: refusal.Reason, Message: refusal.Message,
		})
	case errors.As(err, &unread):
		fip.Status.SyncStatus = "Pending"
		fip.Status.Message = err.Error()
	case errors.As(err, &notTagged), errors.As(err, &other), idcheck.IsRefused(err):
		r.emitEvent(fip, "Warning", "RefusedReference", "%s", err.Error())
		meta.SetStatusCondition(&fip.Status.Conditions, metav1.Condition{
			Type: "Ready", Status: metav1.ConditionFalse, Reason: "RefusedReference", Message: err.Error(),
		})
		fip.Status.SyncStatus = "Failed"
		fip.Status.Message = err.Error()
	default:
		logger.Error(err, "Failed to create floating IP")
		operatormetrics.ReconcileOpsTotal.WithLabelValues("floatingip", "create", "error").Inc()
		r.emitEvent(fip, "Warning", "CreateFailed", "Failed to create floating IP: %v", err)
		meta.SetStatusCondition(&fip.Status.Conditions, metav1.Condition{
			Type: "Ready", Status: metav1.ConditionFalse, Reason: "CreateFailed", Message: fmt.Sprintf("VPC API error: %v", err),
		})
		fip.Status.SyncStatus = "Failed"
		fip.Status.Message = fmt.Sprintf("Failed to create floating IP: %v", err)
	}
	if err := r.Status().Update(ctx, fip); err != nil {
		logger.Error(err, "Failed to update status after create failure")
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

type fipAction int

const (
	fipDelete fipAction = iota // the operator made it: delete it
	fipUnbind                  // it was bound for this CR: unbind it, then leave it
	fipLeave                   // not ours: leave it untouched
)

// deleteDecision says what to do with the VPC floating IP when its CR is
// deleted. Only a floating IP under the generated name, or under the name the
// operator recorded creating it with, is deleted.
func deleteDecision(fip *vpc.FloatingIP, cr *v1alpha1.FloatingIP, generated string) fipAction {
	if fip.Name == generated {
		return fipDelete
	}
	if cr.Status.CreatedName != "" && fip.Name == cr.Status.CreatedName {
		return fipDelete
	}
	if fip.Target != "" && fip.Target == cr.Status.TargetVNIID {
		return fipUnbind
	}
	return fipLeave
}

// reconcileDelete handles FloatingIP deletion.
func (r *Reconciler) reconcileDelete(ctx context.Context, fip *v1alpha1.FloatingIP) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if fip.Status.FIPID != "" {
		if err := r.releaseVPCFloatingIP(ctx, fip); err != nil {
			logger.Error(err, "Failed to release floating IP", "fipID", fip.Status.FIPID)
			operatormetrics.ReconcileOpsTotal.WithLabelValues("floatingip", "delete", "error").Inc()
			r.emitEvent(fip, "Warning", "DeleteFailed", "Failed to %v", err)
			fip.Status.SyncStatus = "Failed"
			fip.Status.Message = fmt.Sprintf("Failed to %v", err)
			if err := r.Status().Update(ctx, fip); err != nil {
				logger.Error(err, "Failed to update status after delete failure")
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
	}

	if err := finalizers.EnsureRemoved(ctx, r.Client, fip, "vpc.rovs.ibm.com/fip-protection"); err != nil {
		logger.Error(err, "Failed to remove finalizer")
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// releaseVPCFloatingIP deletes, unbinds or leaves the VPC floating IP. A floating
// IP that is already gone counts as released.
func (r *Reconciler) releaseVPCFloatingIP(ctx context.Context, fip *v1alpha1.FloatingIP) error {
	logger := log.FromContext(ctx)
	id := fip.Status.FIPID

	current, err := r.VPC.GetFloatingIP(ctx, id)
	if err != nil {
		if vpc.IsNotFoundError(err) {
			return nil
		}
		return fmt.Errorf("read floating IP %s: %w", id, err)
	}

	action := deleteDecision(current, fip, r.generatedName(fip))
	if action == fipDelete {
		if err := r.VPC.DeleteFloatingIP(ctx, id); err != nil && !vpc.IsNotFoundError(err) {
			return fmt.Errorf("delete floating IP %s: %w", id, err)
		}
		logger.Info("Deleted floating IP", "fipID", id)
		operatormetrics.ReconcileOpsTotal.WithLabelValues("floatingip", "delete", "success").Inc()
		r.emitEvent(fip, "Normal", "Deleted", "Deleted floating IP %s", id)
		return nil
	}

	if action == fipUnbind {
		if _, err := r.VPC.UpdateFloatingIP(ctx, id, vpc.UpdateFloatingIPOptions{TargetID: ""}); err != nil && !vpc.IsNotFoundError(err) {
			return fmt.Errorf("unbind floating IP %s: %w", id, err)
		}
	}
	logger.Info("Left floating IP", "fipID", id, "name", current.Name)
	r.emitEvent(fip, "Normal", "Left", "Left floating IP `%s`: this operator did not create it.", current.Name)
	return nil
}

func (r *Reconciler) emitEvent(obj runtime.Object, eventType, reason, messageFmt string, args ...interface{}) {
	if r.Recorder != nil {
		r.Recorder.Eventf(obj, eventType, reason, messageFmt, args...)
	}
}

// SetupWithManager registers the FloatingIP reconciler with the controller manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("floatingip-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.FloatingIP{}).
		Watches(&v1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.fipsOfTenant)).
		Complete(r)
}

// tenantRetry is how long a floating IP waits when a quota or account limit
// refuses it. A change to any Tenant wakes it sooner.
const tenantRetry = 5 * time.Minute

// admitTenant asks the tenant that owns the namespace whether the floating IP
// may be made. tag is the tenant to put on the VPC floating IP, "" for the
// platform. The bool is true when the caller must stop. A floating IP a real VM
// controls is already counted by the VM and is not admitted again.
func (r *Reconciler) admitTenant(ctx context.Context, fip *v1alpha1.FloatingIP) (tag string, res ctrl.Result, stop bool, err error) {
	if r.Tenants == nil {
		return "", ctrl.Result{}, false, nil
	}
	child, err := r.Tenants.CoveredByParent(ctx, fip)
	if err != nil {
		return "", ctrl.Result{}, true, err
	}
	if !child {
		want := tenant.WantFloatingIP(fip)
		if fip.Status.Adopted {
			want = v1alpha1.TenantCounts{} // used, not made
		}
		held := tenant.HeldFloatingIP(fip)
		grant, err := r.Tenants.Admit(ctx, tenant.Request{Object: fip, Current: fip.Status.Tenant, Want: want, Held: held})
		if refusal, ok := tenant.AsRefusal(err); ok {
			if grant != nil {
				fip.Status.Tenant = grant // what it already holds still counts
			}
			res, err := r.refuse(ctx, fip, refusal, held != nil)
			return "", res, true, err
		}
		if err != nil {
			return "", ctrl.Result{}, true, err
		}
		if grant != nil && (fip.Status.Tenant == nil || *fip.Status.Tenant != *grant) {
			fip.Status.Tenant = grant
			if err := r.Status().Update(ctx, fip); err != nil {
				return "", ctrl.Result{}, true, err
			}
		}
	}
	tag, err = r.Tenants.TagFor(ctx, fip, fip.Status.Tenant)
	if err != nil {
		return "", ctrl.Result{}, true, err
	}
	return tag, ctrl.Result{}, false, nil
}

// adoptAllowed checks that the tenant lists a floating IP before the
// reconciler takes it over, then records that the floating IP counts as used,
// not made. A refusal still records the zero grant, so the quota the early
// admission held back is released.
func (r *Reconciler) adoptAllowed(ctx context.Context, fip *v1alpha1.FloatingIP, id string) error {
	if r.Tenants == nil {
		return nil
	}
	grant, err := r.Tenants.Admit(ctx, tenant.Request{
		Object: fip, Current: fip.Status.Tenant, Want: v1alpha1.TenantCounts{}, Uses: tenant.Uses{FloatingIPIDs: []string{id}},
	})
	if tenant.IsRefusal(err) {
		// Not allowed: nothing is taken over and nothing is held. Release the
		// count the early admission made.
		if g, gerr := r.Tenants.Admit(ctx, tenant.Request{Object: fip, Current: fip.Status.Tenant, Want: v1alpha1.TenantCounts{}}); gerr == nil && g != nil {
			fip.Status.Tenant = g
		}
		return err
	}
	if err != nil {
		return err
	}
	if grant != nil {
		fip.Status.Tenant = grant
	}
	return nil
}

// refuse records a tenant refusal on the object.
func (r *Reconciler) refuse(ctx context.Context, fip *v1alpha1.FloatingIP, refusal *tenant.Refusal, holds bool) (ctrl.Result, error) {
	r.emitEvent(fip, "Warning", refusal.Reason, "%s", refusal.Message)
	msg, result := refusal.Message, ctrl.Result{}
	if refusal.Waits() {
		fip.Status.SyncStatus = "Pending"
		result.RequeueAfter = tenantRetry
	} else {
		fip.Status.SyncStatus = "Failed"
		if holds {
			msg = "no longer allowed: " + msg
		}
	}
	meta.SetStatusCondition(&fip.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: metav1.ConditionFalse, Reason: refusal.Reason, Message: msg,
	})
	fip.Status.Message = msg
	now := metav1.Now()
	fip.Status.LastSyncTime = &now
	if err := r.Status().Update(ctx, fip); err != nil {
		return ctrl.Result{}, err
	}
	return result, nil
}

// fipsOfTenant wakes every floating IP in the namespaces a Tenant lists.
func (r *Reconciler) fipsOfTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	t, ok := obj.(*v1alpha1.Tenant)
	if !ok {
		return nil
	}
	var out []reconcile.Request
	for _, ns := range t.Spec.Namespaces {
		var list v1alpha1.FloatingIPList
		if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
			continue
		}
		for _, f := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: f.Namespace, Name: f.Name}})
		}
	}
	return out
}

// targetBelongsTo refuses a floating IP that would be bound to another team's
// network interface. The target is the tenant's own when a VirtualNetworkInterface
// in the namespace records it, or when the VPC VNI is tagged for the tenant. A
// VNI with no tag and no object here is nobody's we can vouch for.
func (r *Reconciler) targetBelongsTo(ctx context.Context, fip *v1alpha1.FloatingIP, vniID, tenantName string) error {
	if vniID == "" {
		return nil
	}
	var vnis v1alpha1.VirtualNetworkInterfaceList
	if err := r.List(ctx, &vnis, client.InNamespace(fip.Namespace)); err != nil {
		return &checkReadError{field: "the target network interface", err: err}
	}
	for i := range vnis.Items {
		if vnis.Items[i].Status.VNIID == vniID {
			return nil
		}
	}
	v, err := r.VPC.GetVNI(ctx, vniID)
	if err != nil {
		return &checkReadError{field: "the target network interface", err: err}
	}
	tags, err := r.VPC.ListAttachedTags(ctx, v.CRN)
	if err != nil {
		return &checkReadError{field: "the target network interface", err: err}
	}
	if owner, _ := vpc.TenantOf(tags); owner != strings.TrimPrefix(vpc.TenantTag(tenantName), vpc.TagTenantPrefix) {
		return &tenant.Refusal{Reason: tenant.ReasonNotAllowed, Tenant: tenantName,
			Message: fmt.Sprintf("tenant %q may not use network interface %s", tenantName, vniID)}
	}
	return nil
}
