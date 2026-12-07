package firewall

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	fw "github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const vpcNotConfigured = "VPC access is not configured"

// openOutbound lets a VM that carries only the firewall group start traffic.
// The API makes a group with just the rules it is sent.
var openOutbound = vpc.SecurityGroupRule{Direction: "outbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}

// openRule is the one rule of a group that allows all inbound traffic.
var openRule = vpc.SecurityGroupRule{Direction: "inbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}

// perimeterOutcome is how the VPC layer stands on one network.
type perimeterOutcome struct {
	Network string
	// Group is the name of the security group.
	Group  string
	State  string
	Reason string
}

// outcomeKey names a perimeter's network among the outcomes. A primary network
// is kept apart from a secondary one of the same name (a CUDN may be named
// "default", like the pod network).
func outcomeKey(p fw.Perimeter) string {
	if p.Primary {
		return p.Network + " (primary)"
	}
	return p.Network
}

// groupPrefix starts the name of every security group this layer makes. A group
// without it is never changed or deleted.
func (r *Reconciler) groupPrefix() string { return vpc.NamePrefix(r.ClusterID) + "fwsg-" }

// applyPerimeter brings the VPC security groups to match. With holdGroups set,
// groups that are no longer wanted are left alone instead of retired. It returns the
// outcome per network (see outcomeKey). An error means some VPC call failed; the outcomes then
// say so, and the caller retries the whole pass.
func (r *Reconciler) applyPerimeter(ctx context.Context, perims []fw.Perimeter, vms []v1alpha1.VPCVirtualMachine, holdGroups bool) (map[string]perimeterOutcome, error) {
	out := map[string]perimeterOutcome{}
	// A network that cannot carry a group is settled by its Reason alone. It is
	// not wanted, so a group an older pass made for it is retired below.
	var placed []fw.Perimeter
	// keep are groups of networks whose kind is unknown: never changed, opened
	// or retired, because they may be real groups of a LocalNet.
	keep := map[string]bool{}
	// noVPCGroups are the names a group for such a network would have. The hold
	// protects groups that restrict something; a group on a network with no VPC
	// interface restricts nothing, so it is retired even while groups are held.
	noVPCGroups := map[string]bool{}
	for _, p := range perims {
		if p.UnknownKind {
			keep[p.Name] = true
			out[outcomeKey(p)] = perimeterOutcome{Network: p.Network, State: v1alpha1.FWStatePending, Reason: p.Reason}
			continue
		}
		if p.NoVPC {
			if !p.Primary {
				noVPCGroups[fw.PerimeterGroupName(r.ClusterID, p.Network)] = true
			}
			out[outcomeKey(p)] = perimeterOutcome{Network: p.Network, State: v1alpha1.FWStateNotEnforceable, Reason: p.Reason}
			continue
		}
		placed = append(placed, p)
	}
	perims = placed
	if r.VPC == nil || r.VPCID == "" {
		for _, p := range perims {
			out[outcomeKey(p)] = perimeterOutcome{p.Network, p.Name, v1alpha1.FWStateNotEnforceable, vpcNotConfigured}
		}
		return out, nil
	}

	groups, err := r.VPC.ListSecurityGroups(ctx, r.VPCID)
	if err != nil {
		for _, p := range perims {
			out[outcomeKey(p)] = perimeterOutcome{p.Network, p.Name, v1alpha1.FWStatePending, fmt.Sprintf("cannot read the VPC security groups: %v", err)}
		}
		return out, fmt.Errorf("list security groups: %w", err)
	}
	ownedGroups := map[string]vpc.SecurityGroup{}
	for _, g := range groups {
		if strings.HasPrefix(g.Name, r.groupPrefix()) {
			ownedGroups[g.Name] = g
		}
	}

	var vnis v1alpha1.VirtualNetworkInterfaceList
	if len(perims) > 0 {
		if err := r.List(ctx, &vnis); err != nil {
			return out, fmt.Errorf("list network interfaces: %w", err)
		}
	}
	carries := map[types.NamespacedName][]string{}
	for _, v := range vnis.Items {
		carries[types.NamespacedName{Namespace: v.Namespace, Name: v.Name}] = v.Spec.SecurityGroupIDs
	}

	var first error
	wanted := map[string]bool{}
	for _, p := range perims {
		wanted[p.Name] = true
		// While a policy is faulty, a restrictive group is not replaced by an open
		// one: the open result may only be the fault hiding a deny rule.
		if _, exists := ownedGroups[p.Name]; exists && holdGroups && p.Open {
			out[outcomeKey(p)] = perimeterOutcome{p.Network, p.Name, v1alpha1.FWStatePending, "held as it was: a policy is invalid or in conflict"}
			continue
		}
		sgID, err := r.ensureGroup(ctx, p, ownedGroups[p.Name])
		if err != nil {
			out[outcomeKey(p)] = perimeterOutcome{p.Network, p.Name, v1alpha1.FWStatePending, fmt.Sprintf("VPC: %v", err)}
			if first == nil {
				first = err
			}
			continue
		}
		out[outcomeKey(p)] = outcomeOf(p, sgID, vms, carries)
	}

	names := make([]string, 0, len(ownedGroups))
	for name := range ownedGroups {
		if !wanted[name] && !keep[name] && (!holdGroups || noVPCGroups[name]) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := r.retire(ctx, ownedGroups[name]); err != nil && first == nil {
			first = err
		}
	}
	return out, first
}

// ensureGroup creates the group with its rules, or brings an existing group's
// inbound rules to match. Rules are added before others are removed, so the
// group is never narrower than the wanted set while it changes. It returns the ID.
func (r *Reconciler) ensureGroup(ctx context.Context, p fw.Perimeter, have vpc.SecurityGroup) (string, error) {
	want := make([]vpc.SecurityGroupRule, 0, len(p.Rules))
	for _, w := range p.Rules {
		want = append(want, fw.VPCRule(w))
	}
	if have.ID == "" {
		want = append(want, openOutbound)
		sg, err := r.VPC.CreateSecurityGroup(ctx, vpc.CreateSecurityGroupOptions{
			Name: p.Name, VPCID: r.VPCID, ResourceGroupID: r.ResourceGroupID, Rules: want,
			Tags: vpc.BuildTags(r.ClusterID, "security-group", "firewall", "perimeter"),
		})
		if err != nil {
			return "", fmt.Errorf("create security group %s: %w", p.Name, err)
		}
		return sg.ID, nil
	}
	return have.ID, r.syncInbound(ctx, have.ID, want)
}

// syncInbound makes the inbound rules of a group equal want. Outbound rules are
// never removed; a group with none gets an allow-all one. Rules are added before
// others are removed. When the group has no room for them, only as many rules
// as it takes to make room are removed first.
func (r *Reconciler) syncInbound(ctx context.Context, sgID string, want []vpc.SecurityGroupRule) error {
	existing, err := r.VPC.ListSecurityGroupRules(ctx, sgID)
	if err != nil {
		return fmt.Errorf("list rules of %s: %w", sgID, err)
	}
	wantByKey := map[string]vpc.SecurityGroupRule{}
	for _, w := range want {
		wantByKey[vpc.SecurityGroupRuleKey(w)] = w
	}
	kept := map[string]bool{}
	var extra []vpc.SecurityGroupRule
	for _, h := range existing {
		if h.Direction != "inbound" {
			continue
		}
		k := vpc.SecurityGroupRuleKey(h)
		if _, ok := wantByKey[k]; ok && !kept[k] {
			kept[k] = true
			continue
		}
		extra = append(extra, h)
	}

	hasOutbound := false
	for _, h := range existing {
		if h.Direction == "outbound" {
			hasOutbound = true
		}
	}
	if !hasOutbound {
		wantByKey[vpc.SecurityGroupRuleKey(openOutbound)] = openOutbound
	}

	missing := make([]string, 0, len(wantByKey))
	for k := range wantByKey {
		if !kept[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if short := len(existing) + len(missing) - fw.MaxSecurityGroupRules; short > 0 {
		short = min(short, len(extra))
		for _, e := range extra[:short] {
			if err := r.VPC.DeleteSecurityGroupRule(ctx, sgID, e.ID); err != nil {
				return fmt.Errorf("remove rule from %s: %w", sgID, err)
			}
		}
		extra = extra[short:]
	}
	for _, k := range missing {
		if _, err := r.VPC.CreateSecurityGroupRule(ctx, sgID, wantByKey[k]); err != nil {
			return fmt.Errorf("add rule to %s: %w", sgID, err)
		}
	}
	for _, e := range extra {
		if err := r.VPC.DeleteSecurityGroupRule(ctx, sgID, e.ID); err != nil {
			return fmt.Errorf("remove rule from %s: %w", sgID, err)
		}
	}
	return nil
}

// retire handles a group this layer made that is no longer wanted. Running VMs
// may still carry it, and an empty group blocks all inbound traffic, so it is
// opened first. Then the delete is tried. The VPC refuses while a VM uses the
// group; that is not an error, the group stays open and the next pass tries again.
func (r *Reconciler) retire(ctx context.Context, g vpc.SecurityGroup) error {
	if err := r.syncInbound(ctx, g.ID, []vpc.SecurityGroupRule{openRule}); err != nil {
		return err
	}
	if err := r.VPC.DeleteSecurityGroup(ctx, g.ID); err != nil {
		ctrl.LoggerFrom(ctx).Info("security group opened but not deleted; it may still be in use, or the delete was refused", "group", g.Name, "reason", err.Error())
	}
	return nil
}

// outcomeOf says how the layer stands once the group exists: not restricting
// anything (open), waiting for VMs that lack the group, or in force.
func outcomeOf(p fw.Perimeter, sgID string, vms []v1alpha1.VPCVirtualMachine, carries map[types.NamespacedName][]string) perimeterOutcome {
	out := perimeterOutcome{Network: p.Network, Group: p.Name}
	if p.Open {
		out.State, out.Reason = v1alpha1.FWStateNotEnforceable, p.Reason
		return out
	}
	var lacking []string
	for _, vm := range vms {
		for _, n := range vm.Spec.Networks {
			if n.CUDNRef != p.Network {
				continue
			}
			if !hasGroup(vm, n.Name, sgID, carries) {
				lacking = append(lacking, vm.Namespace+"/"+vm.Name)
			}
		}
	}
	if len(lacking) == 0 {
		out.State = v1alpha1.FWStateEnforced
		return out
	}
	sort.Strings(lacking)
	out.State = v1alpha1.FWStatePending
	out.Reason = fmt.Sprintf("%s do not carry the group yet. The VPC does not let a running VM change its groups, so a VM gets it when it is created again", strings.Join(lacking, ", "))
	return out
}

// hasGroup is true when the VM's interface on the named network carries the group.
func hasGroup(vm v1alpha1.VPCVirtualMachine, network, sgID string, carries map[types.NamespacedName][]string) bool {
	for _, st := range vm.Status.Networks {
		if st.Name != network || st.VNIName == "" {
			continue
		}
		for _, id := range carries[types.NamespacedName{Namespace: vm.Namespace, Name: st.VNIName}] {
			if id == sgID {
				return true
			}
		}
	}
	return false
}

// vpcLayer is the VPC layer status of one rule. blocked is the reason the rule
// is not in force at all, when it is not. outcomes are the networks the rule
// reaches. The worst state wins: NotEnforceable, then Pending, then Enforced.
func vpcLayer(rule v1alpha1.FWRule, blocked string, hasTargets bool, outcomes []perimeterOutcome) v1alpha1.FWLayerStatus {
	layer := v1alpha1.FWLayerStatus{Layer: v1alpha1.FWLayerVPCSG}
	switch {
	case blocked != "":
		layer.State, layer.Reason = v1alpha1.FWStateNotEnforceable, blocked
	case rule.Direction == "out":
		layer.State, layer.Reason = v1alpha1.FWStateNotEnforceable, "the VPC layer enforces inbound traffic only; OVN enforces this rule"
	case !hasTargets:
		layer.State, layer.Reason = v1alpha1.FWStatePending, "no VM matches appliedTo yet"
	case len(outcomes) == 0:
		layer.State, layer.Reason = v1alpha1.FWStatePending, "no group has been compiled for this rule yet"
	default:
		layer.State = v1alpha1.FWStateEnforced
		var reasons []string
		for _, o := range outcomes {
			if o.Group != "" {
				layer.Objects = append(layer.Objects, o.Group)
			}
			if o.State == v1alpha1.FWStateEnforced {
				continue
			}
			reasons = append(reasons, o.Network+": "+o.Reason)
			if o.State == v1alpha1.FWStateNotEnforceable || layer.State == v1alpha1.FWStateEnforced {
				layer.State = o.State
			}
		}
		sort.Strings(layer.Objects)
		layer.Reason = strings.Join(reasons, "; ")
	}
	return layer
}
