// Package firewall reconciles WorkloadGroups and FirewallPolicies. One pass
// looks at every group, policy and VM, compiles the policies to
// MultiNetworkPolicy objects (secondary networks) and NetworkPolicy objects
// (primary networks), writes the ones that changed, removes the ones that are
// no longer wanted, and reports what happened in status.
package firewall

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	fw "github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	resync = time.Minute
	// GroupFinalizer holds a WorkloadGroup while a policy still names it.
	GroupFinalizer = "vpc.rovs.ibm.com/workloadgroup-in-use"
	// singleton is the one reconcile key: every change recompiles everything,
	// because one VM's rules depend on every group and policy.
	singleton = "firewall"

	mnpOffReason = "multi-network policy is off"
)

var (
	mnpGVK     = schema.GroupVersionKind{Group: "k8s.cni.cncf.io", Version: "v1beta1", Kind: "MultiNetworkPolicy"}
	mnpListGVK = mnpGVK.GroupVersion().WithKind("MultiNetworkPolicyList")
	npListGVK  = schema.GroupVersionKind{Group: "networking.k8s.io", Version: "v1", Kind: "NetworkPolicyList"}
)

// Reconciler reconciles the whole distributed firewall.
type Reconciler struct {
	client.Client
	// VPC, VPCID, ResourceGroupID and ClusterID drive the VPC layer. A nil VPC
	// leaves that layer off: its rules report NotEnforceable and OVN still works.
	VPC             vpc.Client
	VPCID           string
	ResourceGroupID string
	ClusterID       string
}

// Reconcile compiles every active policy and brings the cluster to match.
func (r *Reconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	var groups v1alpha1.WorkloadGroupList
	if err := r.List(ctx, &groups); err != nil {
		return ctrl.Result{}, fmt.Errorf("list groups: %w", err)
	}
	var policies v1alpha1.FirewallPolicyList
	if err := r.List(ctx, &policies); err != nil {
		return ctrl.Result{}, fmt.Errorf("list policies: %w", err)
	}
	var vms v1alpha1.VPCVirtualMachineList
	if err := r.List(ctx, &vms); err != nil {
		return ctrl.Result{}, fmt.Errorf("list VMs: %w", err)
	}
	// The Tenants say which namespaces a tenant's groups may select and whose
	// groups a tenant's policy may name. If they cannot be read the pass fails
	// and retries: guessing could enforce a tenant object outside its limits.
	var tenants v1alpha1.TenantList
	if err := r.List(ctx, &tenants); err != nil {
		return ctrl.Result{}, fmt.Errorf("list tenants: %w", err)
	}

	// The UDNs and CUDNs are read once, for both the primary networks and the
	// network kinds. If anything the primary networks need cannot be read, the
	// pass goes on with the VPCVirtualMachines' secondary ports only: their
	// MultiNetworkPolicies and security groups still follow, the
	// NetworkPolicies are kept as they are, and the pass retries.
	nets, netErr := fw.LoadNetworkObjects(ctx, r.Client)
	primaryErr := netErr
	var workloads []fw.Workload
	if primaryErr == nil {
		var loaded fw.Loaded
		loaded, primaryErr = fw.LoadWorkloads(ctx, r.Client, vms.Items, nets)
		workloads = loaded.Workloads
	}
	if primaryErr != nil {
		workloads = fw.WorkloadsFromVPCVMs(vms.Items)
	}
	plan := fw.NewPlanFor(groups.Items, policies.Items, workloads, fw.CheckTenants(groups.Items, policies.Items, tenants.Items))
	resolved, valid, conflicts, invalid, holdGroups := plan.Resolved, plan.Valid, plan.Conflicts, plan.Invalid, plan.Hold
	desired := fw.Compile(valid, resolved, workloads)
	emptyPeers := fw.EmptyPeers(valid, resolved)
	foreignPeers := fw.ForeignPrimaryPeers(valid, resolved)

	existing, off, err := r.listOwned(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	// With MultiNetworkPolicy off, only the NetworkPolicies are written.
	writable := desired
	if off {
		writable = nil
		for _, d := range desired {
			if !isMNP(d.Object) {
				writable = append(writable, d)
			}
		}
	}
	// Without the primary inputs nothing is known about the NetworkPolicies,
	// so none is removed.
	removable := existing
	if primaryErr != nil {
		removable = nil
		for _, o := range existing {
			if isMNP(&o) {
				removable = append(removable, o)
			}
		}
	}
	taken, applyErr := r.apply(ctx, writable)
	if applyErr == nil {
		applyErr = r.removeStale(ctx, removable, desired)
	}

	// OVN logs per namespace, so logging goes on the Namespaces. Without the
	// primary inputs the VM list is incomplete and a namespace could lose its
	// logging by mistake, so the pass leaves the namespaces as they are.
	var logging *loggingView
	var loggingErr error
	if primaryErr == nil {
		var foreign map[string]bool
		foreign, loggingErr = r.applyNamespaceLogging(ctx, fw.NamespaceLogging(valid, resolved))
		if loggingErr == nil {
			logging = &loggingView{foreign: foreign}
		}
	}

	// The VPC layer runs after OVN, and a failure there never stops OVN.
	// If the kinds of the networks cannot be read, the VPC layer is skipped and
	// the pass retries: guessing a kind could make or keep a wrong group.
	var perims []fw.Perimeter
	outcomes := map[string]perimeterOutcome{}
	vpcErr := netErr
	if vpcErr == nil {
		perims = fw.CompilePerimeter(r.ClusterID, valid, resolved, workloads, nets.Kinds())
		outcomes, vpcErr = r.applyPerimeter(ctx, perims, vms.Items, holdGroups)
	}
	byRuleVPC := map[string][]perimeterOutcome{}
	for _, p := range perims {
		for _, id := range p.RuleIDs {
			byRuleVPC[id] = append(byRuleVPC[id], outcomes[outcomeKey(p)])
		}
	}

	statusErr := r.writeStatus(ctx, groups.Items, policies.Items, resolved, conflicts, invalid, desired, emptyPeers, foreignPeers, off, taken, byRuleVPC, primaryErr, logging)
	for _, err := range []error{applyErr, primaryErr, loggingErr, vpcErr, statusErr} {
		if err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: resync}, nil
}

// listOwned lists the MultiNetworkPolicies and NetworkPolicies that carry our
// label. off is true when the cluster does not serve MultiNetworkPolicy; the
// NetworkPolicies are listed either way.
func (r *Reconciler) listOwned(ctx context.Context) (items []unstructured.Unstructured, off bool, err error) {
	mine := client.MatchingLabels{fw.ManagedByLabel: fw.ManagedByValue}
	mnps := &unstructured.UnstructuredList{}
	mnps.SetGroupVersionKind(mnpListGVK)
	if err := r.List(ctx, mnps, mine); err != nil {
		if !meta.IsNoMatchError(err) {
			return nil, false, fmt.Errorf("list MultiNetworkPolicies: %w", err)
		}
		off = true
	}
	nps := &unstructured.UnstructuredList{}
	nps.SetGroupVersionKind(npListGVK)
	if err := r.List(ctx, nps, mine); err != nil {
		return nil, off, fmt.Errorf("list NetworkPolicies: %w", err)
	}
	return append(mnps.Items, nps.Items...), off, nil
}

func isMNP(o *unstructured.Unstructured) bool {
	return o.GroupVersionKind().GroupKind() == mnpGVK.GroupKind()
}

// objectKey names an object by kind, namespace and name.
func objectKey(o *unstructured.Unstructured) string {
	return o.GetKind() + "/" + o.GetNamespace() + "/" + o.GetName()
}

// ours is true for an object this controller made: it has our label and our name.
// Anything else is never changed or deleted.
func ours(o *unstructured.Unstructured) bool {
	return o.GetLabels()[fw.ManagedByLabel] == fw.ManagedByValue && strings.HasPrefix(o.GetName(), fw.NamePrefix)
}

// apply creates or updates every desired object. taken names objects it could
// not write because another object with that name is not ours.
func (r *Reconciler) apply(ctx context.Context, desired []fw.Desired) (taken map[string]bool, err error) {
	taken = map[string]bool{}
	for _, d := range desired {
		want := d.Object
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(want.GroupVersionKind())
		getErr := r.Get(ctx, client.ObjectKeyFromObject(want), cur)
		switch {
		case apierrors.IsNotFound(getErr):
			if e := r.Create(ctx, want.DeepCopy()); e != nil && err == nil {
				err = fmt.Errorf("create %s: %w", want.GetName(), e)
			}
		case getErr != nil:
			if err == nil {
				err = fmt.Errorf("get %s: %w", want.GetName(), getErr)
			}
		case !ours(cur):
			taken[objectKey(want)] = true
		case !sameContent(cur, want):
			next := want.DeepCopy()
			next.SetResourceVersion(cur.GetResourceVersion())
			if e := r.Update(ctx, next); e != nil && err == nil {
				err = fmt.Errorf("update %s: %w", want.GetName(), e)
			}
		}
	}
	return taken, err
}

// sameContent compares what this controller sets: spec, labels, annotations.
// Both sides go through JSON so numeric types do not matter.
func sameContent(a, b *unstructured.Unstructured) bool {
	norm := func(o *unstructured.Unstructured) string {
		raw, _ := json.Marshal(map[string]interface{}{"spec": o.Object["spec"], "labels": o.GetLabels(), "annotations": o.GetAnnotations()})
		return string(raw)
	}
	return norm(a) == norm(b)
}

// removeStale deletes owned objects that are no longer desired. It runs after
// apply, so a changed rule set is enforced by the new object before the old
// one goes.
func (r *Reconciler) removeStale(ctx context.Context, existing []unstructured.Unstructured, desired []fw.Desired) error {
	want := map[string]bool{}
	for _, d := range desired {
		want[objectKey(d.Object)] = true
	}
	var first error
	for i := range existing {
		o := &existing[i]
		if !ours(o) || want[objectKey(o)] {
			continue
		}
		if err := r.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) && first == nil {
			first = fmt.Errorf("delete %s: %w", o.GetName(), err)
		}
	}
	return first
}

func (r *Reconciler) writeStatus(ctx context.Context, groups []v1alpha1.WorkloadGroup, policies []v1alpha1.FirewallPolicy,
	resolved map[string]fw.Resolved, conflicts map[string]string, invalid map[string]error,
	desired []fw.Desired, emptyPeers, foreignPeers map[string][]string, off bool, taken map[string]bool, byRuleVPC map[string][]perimeterOutcome,
	primaryErr error, logging *loggingView) error {

	used := map[string]bool{}
	for _, p := range policies {
		for _, g := range p.Spec.AppliedTo {
			used[g] = true
		}
		for _, rule := range p.Spec.Rules {
			for _, peer := range rule.Peers {
				if peer.Group != "" {
					used[peer.Group] = true
				}
			}
		}
	}

	var first error
	keep := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	// Without the primary inputs the members are incomplete, so the groups
	// keep the status of the last full pass. That status also says which
	// groups have members on primary networks.
	primaryGroups := map[string]bool{}
	for i := range groups {
		if primaryErr == nil {
			keep(r.groupStatus(ctx, &groups[i], resolved[groups[i].Name], used[groups[i].Name]))
			continue
		}
		for _, m := range groups[i].Status.Members {
			if m.Primary {
				primaryGroups[groups[i].Name] = true
			}
		}
	}

	byRule := map[string][]string{}
	collides := map[string]bool{}
	// offRules are the rules that need a MultiNetworkPolicy the cluster cannot take.
	offRules := map[string]bool{}
	for _, d := range desired {
		for _, id := range d.Rules {
			byRule[id] = append(byRule[id], d.Object.GetName())
			if taken[objectKey(d.Object)] {
				collides[id] = true
			}
			if off && isMNP(d.Object) {
				offRules[id] = true
			}
		}
	}
	for i := range policies {
		p := &policies[i]
		v := ruleView{mnpOff: off, byRule: byRule, collides: collides, emptyPeers: emptyPeers, foreignPeers: foreignPeers, offRules: offRules, byRuleVPC: byRuleVPC,
			pendingTargets: pendingTargets(p, resolved), logging: logging}
		if primaryErr != nil {
			v.primaryErr, v.primaryRules = primaryErr, primaryRules(p, primaryGroups)
		}
		keep(r.policyStatus(ctx, p, resolved, conflicts[p.Name], invalid[p.Name], v))
	}
	return first
}

// ruleView is what the pass learned that decides each rule's status.
type ruleView struct {
	byRule                   map[string][]string
	collides, offRules       map[string]bool
	mnpOff                   bool
	emptyPeers, foreignPeers map[string][]string
	byRuleVPC                map[string][]perimeterOutcome
	// pendingTargets are the policy's VMs whose primary address is not known.
	pendingTargets []string
	// primaryErr is why the primary inputs could not be read; primaryRules are
	// the rule names of the policy that reach a primary network.
	primaryErr   error
	primaryRules map[string]bool
	// logging is what the pass learned about namespace logging; nil when it could not tell.
	logging *loggingView
}

// pendingTargets are the "namespace/VM" names of the policy's targets that
// have a primary port with no known address. Compile denies all their traffic.
func pendingTargets(p *v1alpha1.FirewallPolicy, resolved map[string]fw.Resolved) []string {
	if p.Spec.Suspended {
		return nil
	}
	set := map[string]bool{}
	for _, g := range p.Spec.AppliedTo {
		for _, m := range resolved[g].Members {
			if m.Primary && m.Pending {
				set[m.Namespace+"/"+m.VM] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// primaryRules are the rules of a policy whose targets or peers include a
// group that, at the last full pass, had members on a primary network.
func primaryRules(p *v1alpha1.FirewallPolicy, primaryGroups map[string]bool) map[string]bool {
	applied := false
	for _, g := range p.Spec.AppliedTo {
		applied = applied || primaryGroups[g]
	}
	out := map[string]bool{}
	for _, rule := range p.Spec.Rules {
		hit := applied
		for _, peer := range rule.Peers {
			hit = hit || primaryGroups[peer.Group]
		}
		if hit {
			out[rule.Name] = true
		}
	}
	return out
}

func (r *Reconciler) groupStatus(ctx context.Context, g *v1alpha1.WorkloadGroup, res fw.Resolved, inUse bool) error {
	if !g.DeletionTimestamp.IsZero() {
		if !inUse && controllerutil.RemoveFinalizer(g, GroupFinalizer) {
			return client.IgnoreNotFound(r.Update(ctx, g))
		}
	} else if controllerutil.AddFinalizer(g, GroupFinalizer) {
		if err := r.Update(ctx, g); err != nil {
			return err
		}
	}

	old := g.Status.DeepCopy()
	g.Status.Members = append([]v1alpha1.GroupMember(nil), res.Members...)
	ready := metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Resolved", ObservedGeneration: g.Generation}
	if res.Invalid != nil {
		ready.Status, ready.Reason, ready.Message = metav1.ConditionFalse, "Invalid", res.Invalid.Error()
	}
	meta.SetStatusCondition(&g.Status.Conditions, ready)
	use := metav1.Condition{Type: "InUse", Status: metav1.ConditionFalse, Reason: "NotUsed", ObservedGeneration: g.Generation}
	if inUse {
		use.Status, use.Reason = metav1.ConditionTrue, "NamedByAPolicy"
	}
	meta.SetStatusCondition(&g.Status.Conditions, use)

	if equality.Semantic.DeepEqual(old, &g.Status) {
		return nil
	}
	return client.IgnoreNotFound(r.Status().Update(ctx, g))
}

func (r *Reconciler) policyStatus(ctx context.Context, p *v1alpha1.FirewallPolicy, resolved map[string]fw.Resolved,
	conflict string, invalid error, v ruleView) error {
	byRule, collides, emptyPeers, foreignPeers, offRules, byRuleVPC := v.byRule, v.collides, v.emptyPeers, v.foreignPeers, v.offRules, v.byRuleVPC

	old := p.Status.DeepCopy()
	st := &p.Status
	st.ObservedGeneration = p.Generation
	st.Rules = nil
	st.DefaultAction = nil
	// A default deny on a secondary network is a MultiNetworkPolicy, so it is
	// in force nowhere while the cluster cannot take one. On a primary
	// network it is a NetworkPolicy and is enforced.
	if v.mnpOff && p.Spec.Category == v1alpha1.FWCategoryDefault && p.Spec.DefaultAction == "deny" && !p.Spec.Suspended {
		for _, g := range p.Spec.AppliedTo {
			for _, m := range resolved[g].Members {
				if !m.Primary {
					st.DefaultAction = &v1alpha1.FWLayerStatus{Layer: v1alpha1.FWLayerOVN, State: v1alpha1.FWStateNotEnforceable, Reason: mnpOffReason}
				}
			}
		}
	}

	hasTargets := false
	for _, g := range p.Spec.AppliedTo {
		if len(resolved[g].Members) > 0 {
			hasTargets = true
		}
	}

	for _, rule := range p.Spec.Rules {
		id := p.Name + "/" + rule.Name
		layer := v1alpha1.FWLayerStatus{Layer: v1alpha1.FWLayerOVN}
		notEnforceable := func(reason string) {
			layer.State, layer.Reason = v1alpha1.FWStateNotEnforceable, reason
		}
		// blocked is why the rule is in force on no layer at all.
		blocked := ""
		switch {
		case conflict != "":
			blocked = conflict
		case invalid != nil:
			blocked = invalid.Error()
		case p.Spec.Suspended:
			blocked = "policy is suspended"
		case rule.Disabled:
			blocked = "rule is disabled"
		}
		switch {
		case blocked != "":
			notEnforceable(blocked)
		case offRules[id]:
			notEnforceable(mnpOffReason)
		case collides[id]:
			notEnforceable("an object with the generated name exists that this operator does not own")
		case !hasTargets:
			layer.State, layer.Reason = v1alpha1.FWStatePending, "no VM matches appliedTo yet"
		default:
			objects := append([]string(nil), byRule[id]...)
			sort.Strings(objects)
			layer.State, layer.Objects = v1alpha1.FWStateEnforced, objects
			if len(objects) == 0 {
				layer.Reason = "needs no policy: it restricts nothing"
			}
			if n := pendingPeers(rule, resolved); n > 0 {
				layer.State = v1alpha1.FWStatePending
				layer.Reason = fmt.Sprintf("%d peer VM(s) have no address yet and are left out until they do", n)
			}
			// A rule with nobody to talk to on a network does nothing there. For
			// a deny that means the traffic still passes, so it is not "Enforced".
			if where := emptyPeers[id]; len(where) > 0 {
				layer.State = v1alpha1.FWStatePending
				layer.Reason = fmt.Sprintf("no peer address on %s: the rule does nothing there until a peer VM on that network has an address", strings.Join(where, ", "))
			}
			// A primary CUDN is "<namespace>/<name>" in each namespace, so peers
			// in other namespaces are left out; a deny naming them would leak.
			if names := foreignPeers[id]; len(names) > 0 {
				layer.State = v1alpha1.FWStatePending
				layer.Reason = fmt.Sprintf("peers on primary network %s in other namespaces are not used", strings.Join(names, ", "))
			}
			// A target whose primary address is not known is denied all traffic,
			// so the rule is not in force as written for it.
			if names := v.pendingTargets; len(names) > 0 {
				layer.State = v1alpha1.FWStatePending
				layer.Reason = fmt.Sprintf("address not known for %s; all its traffic is blocked until it is", strings.Join(names, ", "))
			}
		}
		if blocked == "" && v.primaryRules[rule.Name] {
			layer.State = v1alpha1.FWStatePending
			layer.Reason = fmt.Sprintf("cannot read the VMs on primary networks, so their NetworkPolicies are kept as they were: %v", v.primaryErr)
		}
		layers := []v1alpha1.FWLayerStatus{layer}
		if rule.Enforce == v1alpha1.FWEnforcePerimeter {
			layers = append(layers, vpcLayer(rule, blocked, hasTargets, byRuleVPC[id]))
		}
		st.Rules = append(st.Rules, v1alpha1.FWRuleStatus{Name: rule.Name, Layers: layers})
	}

	ready := metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Compiled", ObservedGeneration: p.Generation}
	invalidCond := metav1.Condition{Type: "Invalid", Status: metav1.ConditionFalse, Reason: "Valid", ObservedGeneration: p.Generation}
	conflictCond := metav1.Condition{Type: "Conflict", Status: metav1.ConditionFalse, Reason: "NoConflict", ObservedGeneration: p.Generation}
	switch {
	case conflict != "":
		conflictCond.Status, conflictCond.Reason, conflictCond.Message = metav1.ConditionTrue, "SameSequence", conflict
		ready.Status, ready.Reason = metav1.ConditionFalse, "Conflict"
	case invalid != nil:
		invalidCond.Status, invalidCond.Reason, invalidCond.Message = metav1.ConditionTrue, "Invalid", invalid.Error()
		ready.Status, ready.Reason = metav1.ConditionFalse, "Invalid"
	}
	for _, c := range []metav1.Condition{ready, invalidCond, conflictCond} {
		meta.SetStatusCondition(&st.Conditions, c)
	}

	inactive := ""
	switch {
	case conflict != "":
		inactive = "policy is in conflict"
	case invalid != nil:
		inactive = "policy is invalid"
	case p.Spec.Suspended:
		inactive = "policy is suspended"
	}
	setLoggingCondition(p, resolved, v.logging, inactive)

	if equality.Semantic.DeepEqual(old, st) {
		return nil
	}
	return client.IgnoreNotFound(r.Status().Update(ctx, p))
}

// pendingPeers counts members of the groups a rule names as peers that have no address.
func pendingPeers(rule v1alpha1.FWRule, resolved map[string]fw.Resolved) int {
	n := 0
	for _, peer := range rule.Peers {
		for _, m := range resolved[peer.Group].Members {
			if m.Pending {
				n++
			}
		}
	}
	return n
}

// SetupWithManager registers the controller. Any change to a policy, a group
// or a VPCVirtualMachine runs the single reconcile. A KubeVirt VM, VM instance
// or launcher pod runs it only when something the pass reads changes, so the
// frequent status writes of running VMs (guest agent, conditions) do not.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	one := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: singleton}}}
	})
	kvVM := &unstructured.Unstructured{}
	kvVM.SetGroupVersionKind(fw.KubeVirtGV.WithKind("VirtualMachine"))
	kvVMI := &unstructured.Unstructured{}
	kvVMI.SetGroupVersionKind(fw.KubeVirtGV.WithKind("VirtualMachineInstance"))
	kubevirt := predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool { return kubevirtChanged(e.ObjectOld, e.ObjectNew) }}
	launchers := predicate.NewPredicateFuncs(func(o client.Object) bool {
		return o.GetLabels()["kubevirt.io"] == "virt-launcher"
	})
	launcherUpdates := predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		o, okOld := e.ObjectOld.(*corev1.Pod)
		n, okNew := e.ObjectNew.(*corev1.Pod)
		return !okOld || !okNew || launcherChanged(o, n)
	}}
	return ctrl.NewControllerManagedBy(mgr).
		Named("firewall").
		Watches(&v1alpha1.FirewallPolicy{}, one).
		Watches(&v1alpha1.WorkloadGroup{}, one).
		Watches(&v1alpha1.Tenant{}, one).
		Watches(&v1alpha1.VPCVirtualMachine{}, one).
		Watches(kvVM, one, builder.WithPredicates(kubevirt)).
		Watches(kvVMI, one, builder.WithPredicates(kubevirt)).
		Watches(&corev1.Pod{}, one, builder.WithPredicates(launchers, launcherUpdates)).
		Complete(r)
}

// kubevirtChanged is true when a VirtualMachine or VirtualMachineInstance
// update changes what the pass reads: the spec (generation), labels, owner
// references, or the instance's status.activePods.
func kubevirtChanged(oldObj, newObj client.Object) bool {
	if oldObj.GetGeneration() != newObj.GetGeneration() ||
		!equality.Semantic.DeepEqual(oldObj.GetLabels(), newObj.GetLabels()) ||
		!equality.Semantic.DeepEqual(oldObj.GetOwnerReferences(), newObj.GetOwnerReferences()) {
		return true
	}
	o, okOld := oldObj.(*unstructured.Unstructured)
	n, okNew := newObj.(*unstructured.Unstructured)
	if !okOld || !okNew {
		return true
	}
	a, _, _ := unstructured.NestedFieldNoCopy(o.Object, "status", "activePods")
	b, _, _ := unstructured.NestedFieldNoCopy(n.Object, "status", "activePods")
	return !equality.Semantic.DeepEqual(a, b)
}

// launcherChanged is true when a launcher pod update changes what the pass
// reads: its labels, phase, addresses, or the start of its deletion.
func launcherChanged(o, n *corev1.Pod) bool {
	return !equality.Semantic.DeepEqual(o.Labels, n.Labels) ||
		o.Status.Phase != n.Status.Phase ||
		o.Status.PodIP != n.Status.PodIP ||
		!equality.Semantic.DeepEqual(o.Status.PodIPs, n.Status.PodIPs) ||
		(o.DeletionTimestamp == nil) != (n.DeletionTimestamp == nil)
}
