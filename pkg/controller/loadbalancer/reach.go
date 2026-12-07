package loadbalancer

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// reportReach sets MembersReachable: whether each VM member's security
// groups and the distributed firewall admit the load balancer's source
// addresses for its pool on the member port. lbGroups are the load balancer's
// own security groups, for a rule whose remote is a group. A pool with no known
// source is not judged. It only reads; the operator never changes a VM's
// security groups or firewall rules for a load balancer.
func (r *Reconciler) reportReach(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, sources func(v1alpha1.LBPool) []string, lbGroups []string, vms []v1alpha1.VPCVirtualMachine) error {
	plan, err := r.firewallPlan(ctx, vms)
	if err != nil {
		return err
	}
	byName := map[string]v1alpha1.VPCVirtualMachine{}
	for _, vm := range vms {
		if vm.Namespace == lb.Namespace {
			byName[vm.Name] = vm
		}
	}
	ws := r.workloads(lb, vms)
	rules := map[string][]vpc.SecurityGroupRule{} // read once per group
	var problems []string
	judged := false
	for _, p := range lb.Spec.Pools {
		srcs := sources(p)
		if len(srcs) == 0 {
			continue
		}
		judged = true
		proto := "TCP"
		if p.Protocol == "udp" {
			proto = "UDP"
		}
		for _, name := range lbpkg.MemberVMs(p, lb.Namespace, ws) {
			sgs, err := r.memberGroups(ctx, byName[name], p.Members.Network)
			if err != nil {
				return err
			}
			for _, sg := range sgs {
				if _, ok := rules[sg]; !ok {
					if rules[sg], err = r.VPC.ListSecurityGroupRules(ctx, sg); err != nil {
						return err
					}
				}
			}
			if len(sgs) > 0 && !groupsAdmit(sgs, rules, srcs, lbGroups, proto, int64(p.Members.Port)) {
				problems = append(problems, fmt.Sprintf("%s: the security group %s does not admit the load balancer on port %d", name, strings.Join(sgs, ", "), p.Members.Port))
			}
			for _, src := range srcs {
				if ok, _ := firewall.Admits(plan, lb.Namespace, name, p.Members.Network, src, proto, p.Members.Port); !ok {
					problems = append(problems, fmt.Sprintf("%s: the firewall does not admit the load balancer on port %d", name, p.Members.Port))
					break
				}
			}
		}
	}
	slices.Sort(problems)
	problems = slices.Compact(problems)
	c := metav1.Condition{Type: v1alpha1.LBConditionMembersReachable, Status: metav1.ConditionTrue, Reason: "Admitted",
		Message: "every member admits the load balancer", ObservedGeneration: lb.Generation}
	switch {
	case len(problems) > 0:
		c.Status, c.Reason, c.Message = metav1.ConditionFalse, "Blocked", strings.Join(problems, "; ")
	case !judged:
		c.Status, c.Reason, c.Message = metav1.ConditionUnknown, "SourceUnknown", "the load balancer keeps the client address, so what the members must admit is not known"
	}
	meta.SetStatusCondition(&lb.Status.Conditions, c)
	return nil
}

// firewallPlan resolves the distributed firewall's groups and policies
// against the VMs, as the firewall reconciler does.
func (r *Reconciler) firewallPlan(ctx context.Context, vms []v1alpha1.VPCVirtualMachine) (firewall.Plan, error) {
	groups := &v1alpha1.WorkloadGroupList{}
	if err := r.List(ctx, groups); err != nil {
		return firewall.Plan{}, err
	}
	policies := &v1alpha1.FirewallPolicyList{}
	if err := r.List(ctx, policies); err != nil {
		return firewall.Plan{}, err
	}
	return firewall.NewPlan(groups.Items, policies.Items, firewall.WorkloadsFromVPCVMs(vms)), nil
}

// memberGroups returns the security groups on the VM's interface on network.
func (r *Reconciler) memberGroups(ctx context.Context, vm v1alpha1.VPCVirtualMachine, network string) ([]string, error) {
	var iface string
	for _, n := range vm.Spec.Networks {
		if n.CUDNRef == network {
			iface = n.Name
		}
	}
	for _, n := range vm.Status.Networks {
		if n.Name != iface || n.VNIName == "" {
			continue
		}
		v := &v1alpha1.VirtualNetworkInterface{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: vm.Namespace, Name: n.VNIName}, v); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, nil
			}
			return nil, err
		}
		return v.Spec.SecurityGroupIDs, nil
	}
	return nil, nil
}

// groupsAdmit says whether some inbound rule of the groups admits each of the
// load balancer's private addresses with proto on port. A rule whose remote
// is a group admits the load balancer when it is in that group.
func groupsAdmit(sgs []string, rules map[string][]vpc.SecurityGroupRule, srcs, lbGroups []string, proto string, port int64) bool {
	for _, src := range srcs {
		addr, err := netip.ParseAddr(src)
		if err != nil {
			return false
		}
		admitted := false
		for _, sg := range sgs {
			for _, rule := range rules[sg] {
				if ruleAdmits(rule, lbGroups, addr, proto, port) {
					admitted = true
					break
				}
			}
		}
		if !admitted {
			return false
		}
	}
	return true
}

func ruleAdmits(rule vpc.SecurityGroupRule, lbGroups []string, addr netip.Addr, proto string, port int64) bool {
	if rule.Direction != "inbound" {
		return false
	}
	p := strings.ToLower(rule.Protocol)
	if p != "all" && p != "any" && p != strings.ToLower(proto) {
		return false
	}
	if rule.PortMin != nil && rule.PortMax != nil && (port < *rule.PortMin || port > *rule.PortMax) {
		return false
	}
	switch {
	case rule.Remote.SecurityGroupID != "":
		return slices.Contains(lbGroups, rule.Remote.SecurityGroupID)
	case rule.Remote.CIDRBlock != "":
		pfx, err := netip.ParsePrefix(rule.Remote.CIDRBlock)
		return err == nil && pfx.Contains(addr)
	}
	return true // no remote: any address
}
