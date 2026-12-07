package loadbalancer

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// desiredEngine is what the VPC load balancer should hold. Listeners are
// matched by port, so policies are kept by listener port too.
type desiredEngine struct {
	// securityGroups are the spec's groups; empty leaves the VPC's choice.
	securityGroups []string
	pools          []vpc.LBPoolSpec
	listeners      []vpc.LBListenerSpec
	policies       map[int64][]vpc.LBPolicySpec
}

func newDesiredEngine(spec v1alpha1.VPCLoadBalancerSpec, pools []vpc.LBPoolSpec, ls []vpc.LBListenerSpec, byName map[string][]vpc.LBPolicySpec) desiredEngine {
	d := desiredEngine{securityGroups: spec.SecurityGroupIDs, pools: pools, listeners: ls, policies: map[int64][]vpc.LBPolicySpec{}}
	for _, l := range spec.Listeners {
		d.policies[int64(l.Port)] = byName[l.Name]
	}
	return d
}

// syncEngine makes at most one change to bring the active VPC load balancer
// to want, and says whether it made one. The VPC refuses a second change
// until the first is done, so each pass makes one and the caller looks again.
// Order: security groups first, then pools before the listeners that use
// them, listeners before their policies, and deletes last, listeners before
// the pools they use.
func (r *Reconciler) syncEngine(ctx context.Context, lb *vpc.LoadBalancer, want desiredEngine) (bool, error) {
	if changed, err := r.syncSecurityGroups(ctx, lb, want.securityGroups); changed {
		return true, err
	}
	pools := map[string]*vpc.LBPoolRef{}
	for i := range lb.Pools {
		pools[lb.Pools[i].Name] = &lb.Pools[i]
	}
	for _, p := range want.pools {
		if pools[p.Name] == nil {
			_, err := r.VPC.CreateLoadBalancerPool(ctx, lb.ID, p)
			return true, err
		}
	}
	for _, p := range want.pools {
		if have := pools[p.Name]; !samePool(have.Spec, p) {
			return true, r.VPC.UpdateLoadBalancerPool(ctx, lb.ID, have.ID, p)
		}
	}
	for _, p := range want.pools {
		weighted := p.Algorithm == "weighted_round_robin"
		if have := pools[p.Name]; !slices.Equal(sortedMembers(have.Spec.Members, weighted), p.Members) {
			return true, r.VPC.ReplaceLoadBalancerPoolMembers(ctx, lb.ID, have.ID, p.Members, weighted)
		}
	}

	listeners := map[int64]*vpc.LBListenerRef{}
	for i := range lb.Listeners {
		listeners[lb.Listeners[i].Spec.Port] = &lb.Listeners[i]
	}
	for _, l := range want.listeners {
		if listeners[l.Port] == nil {
			_, err := r.VPC.CreateLoadBalancerListener(ctx, lb.ID, l, want.policies[l.Port])
			return true, err
		}
	}
	for _, l := range want.listeners {
		if have := listeners[l.Port]; !sameListener(have.Spec, l) {
			return true, r.VPC.UpdateLoadBalancerListener(ctx, lb.ID, have.ID, l)
		}
	}
	for _, l := range want.listeners {
		if changed, err := r.syncPolicies(ctx, lb.ID, listeners[l.Port], want.policies[l.Port]); changed {
			return true, err
		}
	}

	wantPort := map[int64]bool{}
	for _, l := range want.listeners {
		wantPort[l.Port] = true
	}
	for _, l := range lb.Listeners {
		if !wantPort[l.Spec.Port] {
			return true, r.VPC.DeleteLoadBalancerListener(ctx, lb.ID, l.ID)
		}
	}
	wantPool := map[string]bool{}
	for _, p := range want.pools {
		wantPool[p.Name] = true
	}
	for _, p := range lb.Pools {
		if !wantPool[p.Name] {
			return true, r.VPC.DeleteLoadBalancerPool(ctx, lb.ID, p.ID)
		}
	}
	return false, nil
}

// syncSecurityGroups makes at most one group change. A stale group goes
// first, which only closes traffic, except the last one: a load balancer
// keeps at least one group, so the last waits for its replacement. An empty
// spec leaves the groups the VPC gave the load balancer.
func (r *Reconciler) syncSecurityGroups(ctx context.Context, lb *vpc.LoadBalancer, want []string) (bool, error) {
	if len(want) == 0 {
		return false, nil
	}
	var stale []string
	for _, id := range lb.SecurityGroupIDs {
		if !slices.Contains(want, id) {
			stale = append(stale, id)
		}
	}
	if len(stale) > 0 && len(lb.SecurityGroupIDs) > 1 {
		return true, r.VPC.DetachLoadBalancerSecurityGroup(ctx, lb.ID, stale[0])
	}
	for _, id := range want {
		if !slices.Contains(lb.SecurityGroupIDs, id) {
			return true, r.VPC.AttachLoadBalancerSecurityGroup(ctx, lb.ID, id)
		}
	}
	if len(stale) > 0 {
		return true, r.VPC.DetachLoadBalancerSecurityGroup(ctx, lb.ID, stale[0])
	}
	return false, nil
}

// syncPolicies makes at most one policy change on a listener. A reject
// policy guards the listener, so it is never missing longer than it must be:
// missing policies are added first, rejects before others, wherever their
// priority is free; then stale policies go, rejects last. A stale reject
// holding a priority that a new policy needs is the one case where a reject
// goes before its replacement is in place.
func (r *Reconciler) syncPolicies(ctx context.Context, lbID string, l *vpc.LBListenerRef, want []vpc.LBPolicySpec) (bool, error) {
	used := map[int64]bool{}
	for _, h := range l.Policies {
		used[h.Spec.Priority] = true
	}
	var missing []vpc.LBPolicySpec
	for _, w := range want {
		if !slices.ContainsFunc(l.Policies, func(h vpc.LBPolicyRef) bool { return samePolicy(h.Spec, w) }) {
			missing = append(missing, w)
		}
	}
	slices.SortStableFunc(missing, func(a, b vpc.LBPolicySpec) int { return rejectFirst(a) - rejectFirst(b) })
	for _, m := range missing {
		if !used[m.Priority] {
			_, err := r.VPC.CreateLoadBalancerListenerPolicy(ctx, lbID, l.ID, m)
			return true, err
		}
	}
	var stale []vpc.LBPolicyRef
	for _, h := range l.Policies {
		if !slices.ContainsFunc(want, func(w vpc.LBPolicySpec) bool { return samePolicy(h.Spec, w) }) {
			stale = append(stale, h)
		}
	}
	slices.SortStableFunc(stale, func(a, b vpc.LBPolicyRef) int { return rejectFirst(b.Spec) - rejectFirst(a.Spec) })
	if len(stale) > 0 {
		return true, r.VPC.DeleteLoadBalancerListenerPolicy(ctx, lbID, l.ID, stale[0].ID)
	}
	return false, nil
}

// sortedMembers orders members as lbpkg.Members does: the VPC lists them in
// any order. In a pool that is not weighted the VPC reports its own default
// weight, which is not a change, so it is cleared.
func sortedMembers(ms []vpc.LBMemberSpec, weighted bool) []vpc.LBMemberSpec {
	out := slices.Clone(ms)
	if !weighted {
		for i := range out {
			out[i].Weight = 0
		}
	}
	slices.SortFunc(out, func(a, b vpc.LBMemberSpec) int {
		if c := strings.Compare(a.Address, b.Address); c != 0 {
			return c
		}
		return int(a.Port - b.Port)
	})
	return out
}

// rejectFirst orders reject policies before the others.
func rejectFirst(p vpc.LBPolicySpec) int {
	if p.Action == "reject" {
		return 0
	}
	return 1
}

// samePool compares what an update can change; members are compared apart.
// A TCP health check has no path, whatever the VPC reports.
func samePool(have, want vpc.LBPoolSpec) bool {
	have.Members, want.Members = nil, nil
	if want.Monitor.Type == "tcp" {
		have.Monitor.URLPath, want.Monitor.URLPath = "", ""
	}
	return reflect.DeepEqual(have, want)
}

// sameListener compares a listener. A limit or timeout the spec leaves at 0
// takes the VPC default, so the value the VPC reports is not a change.
func sameListener(have, want vpc.LBListenerSpec) bool {
	if want.ConnectionLimit == 0 {
		have.ConnectionLimit = 0
	}
	if want.IdleTimeout == 0 {
		have.IdleTimeout = 0
	}
	return have == want
}

// samePolicy compares two policies. A policy's rules all must match, so their
// order does not matter, and the VPC may list them in any order.
func samePolicy(have, want vpc.LBPolicySpec) bool {
	return have.Name == want.Name && have.Action == want.Action && have.Priority == want.Priority &&
		have.TargetPool == want.TargetPool && have.RedirectURL == want.RedirectURL &&
		have.RedirectCode == want.RedirectCode && slices.Equal(sortedRules(have.Rules), sortedRules(want.Rules))
}

func sortedRules(rs []vpc.LBPolicyRuleSpec) []vpc.LBPolicyRuleSpec {
	out := slices.Clone(rs)
	slices.SortFunc(out, func(a, b vpc.LBPolicyRuleSpec) int {
		return strings.Compare(a.Type+"\x00"+a.Condition+"\x00"+a.Field+"\x00"+a.Value, b.Type+"\x00"+b.Condition+"\x00"+b.Field+"\x00"+b.Value)
	})
	return out
}

// memberHealth reads each pool's member health into status and names the
// faulted members. It changes nothing in the VPC.
func (r *Reconciler) memberHealth(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, v *vpc.LoadBalancer, vms []v1alpha1.VPCVirtualMachine) ([]string, error) {
	ws := r.workloads(lb, vms)
	byName := map[string]v1alpha1.LBPool{}
	for _, p := range lb.Spec.Pools {
		byName[p.Name] = p
	}
	var pools []v1alpha1.LBPoolStatus
	var faulted []string
	for _, p := range v.Pools {
		states, err := r.VPC.ListLoadBalancerPoolMembers(ctx, v.ID, p.ID)
		if err != nil {
			return nil, err
		}
		vmOf := lbpkg.MemberVMs(byName[p.Name], lb.Namespace, ws)
		ps := v1alpha1.LBPoolStatus{Name: p.Name}
		for _, s := range states {
			m := v1alpha1.LBMemberStatus{VM: vmOf[s.Address], Address: s.Address, Port: int32(s.Port), Weight: int32(s.Weight), Health: s.Health}
			if m.Health == "" {
				m.Health = "unknown"
			}
			if m.Health == "faulted" {
				who := m.Address
				if m.VM != "" {
					who = m.VM
				}
				faulted = append(faulted, fmt.Sprintf("%s (%s:%d)", who, m.Address, m.Port))
			}
			ps.Members = append(ps.Members, m)
		}
		pools = append(pools, ps)
	}
	lb.Status.Pools = pools
	return faulted, nil
}

func faultedMessage(faulted []string) string {
	return "members failing their health check: " + strings.Join(faulted, ", ")
}
