// Package loadbalancer reconciles VPCLoadBalancer objects into VPC
// application load balancers whose pools follow VMs by label.
package loadbalancer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	// busyInterval is the look-again time while the VPC load balancer is
	// provisioning or updating. It refuses changes until it is active again.
	busyInterval = 15 * time.Second
	// clearedRecheck is how often a settled gateway load balancer looks again
	// for a VPC load balancer that status does not record.
	clearedRecheck = time.Hour
	// pendingInterval is the look-again time while the network's subnet is
	// not made yet.
	pendingInterval = 30 * time.Second
	// quietInterval is the look-again time when all is ready, to refresh
	// member health.
	quietInterval = time.Minute
	// refusedRetry is how long a refused spec waits before it is looked at
	// again. A change to the object wakes it sooner.
	refusedRetry = time.Minute
)

var (
	cudnGVK = schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"}
)

// Reconciler reconciles VPCLoadBalancer objects.
type Reconciler struct {
	client.Client
	Recorder                                record.EventRecorder
	VPC                                     vpc.Client
	IDs                                     *idcheck.Checker
	VPCID, Zone, ResourceGroupID, ClusterID string
	// AllowedSecretsManagerInstances are the Secrets Manager instances whose
	// certificates a listener may use. Empty allows none, so https on a VPC
	// load balancer is refused.
	AllowedSecretsManagerInstances []string
	// StaticMemberCIDRs are address ranges an admin allows as static members
	// in any namespace, for appliances outside the namespace's own networks.
	StaticMemberCIDRs []string
	// Secrets reads TLS Secrets. It must be an uncached reader: the operator
	// may get Secrets but not list or watch them. nil uses Client.
	Secrets client.Reader
	// Tenants admits a load balancer against its tenant's allow lists, quota and
	// the account limits before anything is made. nil admits everything.
	Tenants *tenant.Admitter
	// RouterStatus reads a gateway router's status snapshot from its pod IP;
	// nil means a TCP read of the status port. Tests set it.
	RouterStatus func(ctx context.Context, podIP string) ([]byte, error)

	// cleared records when a gateway load balancer was last found to have no
	// VPC load balancer, by UID. It is in memory: a restart looks again.
	cleared sync.Map
	// now is the clock; nil means time.Now. Tests set it.
	now func() time.Time
}

// Reconcile makes the VPC load balancer of a VPCLoadBalancer and keeps its
// status.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	lb := &v1alpha1.VPCLoadBalancer{}
	if err := r.Get(ctx, req.NamespacedName, lb); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !lb.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, lb)
	}
	if err := finalizers.EnsureAdded(ctx, r.Client, lb, finalizers.LoadBalancerCleanup); err != nil {
		return ctrl.Result{}, err
	}

	if err := lbpkg.Validate(lb.Spec); err != nil {
		return r.refuse(ctx, lb, err.Error())
	}
	engine, err := lbpkg.ChooseEngine(lb.Spec)
	if err != nil {
		return r.refuse(ctx, lb, err.Error())
	}
	settled := lb.Status.Engine == string(lbpkg.EngineGateway) && lb.Status.ObservedGeneration == lb.Generation
	lb.Status.Engine = string(engine)
	if res, stop, err := r.admitTenant(ctx, lb, engine != lbpkg.EngineGateway); stop {
		return res, err
	}
	if engine == lbpkg.EngineGateway {
		return r.reconcileGateway(ctx, lb, settled)
	}

	subnetID, err := r.placementSubnet(ctx, lb)
	switch {
	case errors.Is(err, errSubnetPending):
		return r.setPhase(ctx, lb, v1alpha1.LBPhasePending, fmt.Sprintf("waiting for network %s to get its VPC subnet", lb.Spec.Placement.Network), pendingInterval)
	case idcheck.IsRefused(err):
		return r.refuse(ctx, lb, err.Error())
	case err != nil:
		return ctrl.Result{}, err
	}
	vms := &v1alpha1.VPCVirtualMachineList{}
	if err := r.List(ctx, vms); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.checkReferences(ctx, lb, vms.Items); err != nil {
		if idcheck.IsRefused(err) {
			return r.refuse(ctx, lb, err.Error())
		}
		return ctrl.Result{}, err
	}
	pools, listeners, policies := r.desired(lb, vms.Items)

	found, err := r.find(ctx, lb)
	if err != nil {
		return ctrl.Result{}, err
	}
	if found == nil {
		made, err := r.VPC.CreateLoadBalancer(ctx, vpc.CreateLoadBalancerOptions{
			Name:             lbpkg.GeneratedName(r.ClusterID, lb.Namespace, lb.Name),
			ResourceGroupID:  r.ResourceGroupID,
			Public:           lb.Spec.Exposure == "public",
			SubnetIDs:        []string{subnetID},
			SecurityGroupIDs: lb.Spec.SecurityGroupIDs,
			Pools:            pools,
			Listeners:        withoutPolicies(listeners, lb.Spec, policies),
			Tags:             vpc.BuildTags(r.ClusterID, "load-balancer", "vpcloadbalancer", lb.Namespace+"/"+lb.Name),
		})
		if err != nil {
			return ctrl.Result{}, err
		}
		r.record(lb, made)
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseProvisioning, "the VPC load balancer is being made", busyInterval)
	}

	full, err := r.VPC.GetLoadBalancer(ctx, found.ID)
	if err != nil {
		return ctrl.Result{}, err
	}
	r.record(lb, full)
	switch full.ProvisioningStatus {
	case "active":
	case "failed":
		return r.fail(ctx, lb, fmt.Sprintf("the VPC load balancer %s failed to provision", full.ID))
	default:
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseProvisioning, "the VPC load balancer is "+full.ProvisioningStatus, busyInterval)
	}

	// A VPC load balancer cannot change between public and private, or move
	// to another subnet: it is made again, and its address changes.
	what := ""
	switch {
	case full.IsPublic != (lb.Spec.Exposure == "public"):
		what = "exposure"
	case !slices.Equal(full.SubnetIDs, []string{subnetID}):
		what = "placement"
	}
	if what != "" {
		if err := r.VPC.DeleteLoadBalancer(ctx, full.ID); err != nil {
			return r.writeFailed(ctx, lb, err)
		}
		lb.Status.VPCLoadBalancer = nil
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseProvisioning, what+" changed: the load balancer is made again and its address changes", busyInterval)
	}
	changed, err := r.syncEngine(ctx, full, newDesiredEngine(lb.Spec, pools, listeners, policies))
	if err != nil {
		return r.writeFailed(ctx, lb, err)
	}
	if changed {
		return ctrl.Result{RequeueAfter: busyInterval}, nil
	}

	meta.SetStatusCondition(&lb.Status.Conditions, metav1.Condition{
		Type: v1alpha1.LBConditionEngineReady, Status: metav1.ConditionTrue, Reason: "Active",
		Message: "the VPC load balancer is active", ObservedGeneration: lb.Generation,
	})
	faulted, err := r.memberHealth(ctx, lb, full, vms.Items)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reportReach(ctx, lb, func(v1alpha1.LBPool) []string { return full.PrivateIPs }, full.SecurityGroupIDs, vms.Items); err != nil {
		return ctrl.Result{}, err
	}
	if len(faulted) > 0 {
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseDegraded, faultedMessage(faulted), quietInterval)
	}
	return r.setPhase(ctx, lb, v1alpha1.LBPhaseReady, "", quietInterval)
}

// writeFailed handles a refused VPC write. A 409 means the load balancer is
// still updating: look again soon and change nothing. Any other error makes
// the load balancer Degraded and goes back for backoff.
func (r *Reconciler) writeFailed(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, err error) (ctrl.Result, error) {
	if vpc.IsConflictError(err) {
		return ctrl.Result{RequeueAfter: busyInterval}, nil
	}
	if _, serr := r.setPhase(ctx, lb, v1alpha1.LBPhaseDegraded, err.Error(), 0); serr != nil {
		return ctrl.Result{}, serr
	}
	return ctrl.Result{}, err
}

// workloads are the VMs of the load balancer's namespace as the firewall sees them.
func (r *Reconciler) workloads(lb *v1alpha1.VPCLoadBalancer, all []v1alpha1.VPCVirtualMachine) []firewall.Workload {
	var own []v1alpha1.VPCVirtualMachine
	for _, vm := range all {
		if vm.Namespace == lb.Namespace {
			own = append(own, vm)
		}
	}
	return firewall.WorkloadsFromVPCVMs(own)
}

// desired builds the VPC pools, listeners and policies from the spec and the
// VMs in the load balancer's namespace. A VM being deleted drains at weight 0.
func (r *Reconciler) desired(lb *v1alpha1.VPCLoadBalancer, all []v1alpha1.VPCVirtualMachine) ([]vpc.LBPoolSpec, []vpc.LBListenerSpec, map[string][]vpc.LBPolicySpec) {
	deleting := map[string]bool{}
	for _, vm := range all {
		if vm.Namespace == lb.Namespace && !vm.DeletionTimestamp.IsZero() {
			deleting[vm.Name] = true
		}
	}
	ws := r.workloads(lb, all)
	members := map[string][]vpc.LBMemberSpec{}
	for _, p := range lb.Spec.Pools {
		members[p.Name] = lbpkg.Members(p, lb.Namespace, ws, deleting)
	}
	return lbpkg.Desired(lb.Spec, members)
}

// find returns the VPC load balancer with this object's generated name, or nil.
func (r *Reconciler) find(ctx context.Context, lb *v1alpha1.VPCLoadBalancer) (*vpc.LoadBalancer, error) {
	all, err := r.VPC.ListLoadBalancers(ctx)
	if err != nil {
		return nil, err
	}
	name := lbpkg.GeneratedName(r.ClusterID, lb.Namespace, lb.Name)
	for i := range all {
		if all[i].Name == name {
			return &all[i], nil
		}
	}
	return nil, nil
}

// record copies what the VPC reports into status.
func (r *Reconciler) record(lb *v1alpha1.VPCLoadBalancer, v *vpc.LoadBalancer) {
	st := &v1alpha1.LBVPCStatus{
		ID: v.ID, Name: v.Name, Hostname: v.Hostname, PrivateIPs: v.PrivateIPs, PublicIPs: v.PublicIPs,
		ProvisioningStatus: v.ProvisioningStatus,
	}
	for _, l := range v.Listeners {
		if l.Spec.Protocol != "" {
			st.Listeners = append(st.Listeners, fmt.Sprintf("%s/%d", l.Spec.Protocol, l.Spec.Port))
		}
	}
	lb.Status.VPCLoadBalancer = st
}

// withoutPolicies leaves out of the create call each listener that has
// rules. Such a listener is made later together with its policies, so a
// reject rule is in force from its first packet.
func withoutPolicies(ls []vpc.LBListenerSpec, spec v1alpha1.VPCLoadBalancerSpec, policies map[string][]vpc.LBPolicySpec) []vpc.LBListenerSpec {
	var out []vpc.LBListenerSpec
	for i, l := range ls {
		if len(policies[spec.Listeners[i].Name]) == 0 {
			out = append(out, l)
		}
	}
	return out
}

// refuse records a refused spec. The VPC load balancer keeps the last
// accepted spec, with one exception that only narrows exposure: a public
// load balancer whose spec no longer says public is deleted. The VPC is read
// only when status records a load balancer, so a spec that was never
// accepted costs no VPC call.
func (r *Reconciler) refuse(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, msg string) (ctrl.Result, error) {
	if lb.Status.VPCLoadBalancer == nil {
		return r.fail(ctx, lb, msg)
	}
	found, err := r.find(ctx, lb)
	if err != nil {
		return ctrl.Result{}, err
	}
	if found != nil && found.IsPublic && lb.Spec.Exposure != "public" {
		if err := r.VPC.DeleteLoadBalancer(ctx, found.ID); err != nil && !vpc.IsConflictError(err) && !vpc.IsNotFoundError(err) {
			return ctrl.Result{}, err
		}
		lb.Status.VPCLoadBalancer = nil
		return r.fail(ctx, lb, msg)
	}
	if found != nil {
		msg += "; the VPC load balancer keeps serving the last accepted spec"
	}
	return r.fail(ctx, lb, msg)
}

// fail records a refusal and waits for the admin or a neighbour to change.
func (r *Reconciler) fail(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, msg string) (ctrl.Result, error) {
	log.FromContext(ctx).Info("VPCLoadBalancer refused", "namespace", lb.Namespace, "name", lb.Name, "reason", msg)
	meta.SetStatusCondition(&lb.Status.Conditions, metav1.Condition{
		Type: v1alpha1.LBConditionEngineReady, Status: metav1.ConditionFalse, Reason: "Refused",
		Message: msg, ObservedGeneration: lb.Generation,
	})
	return r.setPhase(ctx, lb, v1alpha1.LBPhaseFailed, msg, refusedRetry)
}

// setPhase writes phase and message to status and returns the requeue.
func (r *Reconciler) setPhase(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, phase, msg string, requeue time.Duration) (ctrl.Result, error) {
	lb.Status.Phase = phase
	lb.Status.Message = msg
	lb.Status.ObservedGeneration = lb.Generation
	if err := r.Status().Update(ctx, lb); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// SetupWithManager registers the controller. A change to a VPCVirtualMachine
// wakes every VPCLoadBalancer in its namespace, so members follow VMs.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("loadbalancer-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VPCLoadBalancer{}).
		Watches(&v1alpha1.VPCVirtualMachine{}, handler.EnqueueRequestsFromMapFunc(r.lbsInNamespace)).
		Watches(&v1alpha1.VPCNetworkGateway{}, handler.EnqueueRequestsFromMapFunc(r.lbsOfGateway)).
		Watches(&v1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.lbsOfTenant)).
		Complete(r)
}

func (r *Reconciler) lbsInNamespace(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &v1alpha1.VPCLoadBalancerList{}
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	out := make([]reconcile.Request, 0, len(list.Items))
	for _, l := range list.Items {
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: l.Namespace, Name: l.Name}})
	}
	return out
}
