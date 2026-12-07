package handler

import (
	"fmt"
	"net/url"
	"sort"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
)

// LoadBalancerInfo is a VPCLoadBalancer as the topology needs it. Address is
// the hostname, else the first public, else the first private address.
// PoolNetworks maps each pool to the network its VM members are on.
type LoadBalancerInfo struct {
	Namespace, Name, Exposure, Phase, Address, Gateway string
	PoolNetworks                                       map[string]string
	Listeners                                          []v1alpha1.LBListener
	Pools                                              []v1alpha1.LBPoolStatus
}

func loadBalancerInfoFrom(lb *v1alpha1.VPCLoadBalancer) LoadBalancerInfo {
	info := LoadBalancerInfo{
		Namespace: lb.Namespace, Name: lb.Name, Exposure: lb.Spec.Exposure, Phase: lb.Status.Phase,
		PoolNetworks: map[string]string{}, Listeners: lb.Spec.Listeners, Pools: lb.Status.Pools,
	}
	for _, p := range lb.Spec.Pools {
		info.PoolNetworks[p.Name] = p.Members.Network
	}
	if g := lb.Status.Gateway; g != nil {
		info.Gateway, info.Address = g.Name, g.Address
	}
	if v := lb.Status.VPCLoadBalancer; v != nil {
		switch {
		case v.Hostname != "":
			info.Address = v.Hostname
		case len(v.PublicIPs) > 0:
			info.Address = v.PublicIPs[0]
		case len(v.PrivateIPs) > 0:
			info.Address = v.PrivateIPs[0]
		}
	}
	return info
}

// lbMemberOn returns the member of pool that is this interface: the same
// namespace, the pool's network, and the interface's address.
func lbMemberOn(lb *LoadBalancerInfo, pool v1alpha1.LBPoolStatus, vm VMInfo, iface VMInterface, cl *ClusterSnapshot) (v1alpha1.LBMemberStatus, bool) {
	if lb.Namespace != vm.Namespace || iface.IP == "" {
		return v1alpha1.LBMemberStatus{}, false
	}
	if n, ok := cl.Networks[iface.NetworkKey]; !ok || n.Name != lb.PoolNetworks[pool.Name] {
		return v1alpha1.LBMemberStatus{}, false
	}
	for _, m := range pool.Members {
		if m.Address == iface.IP {
			return m, true
		}
	}
	return v1alpha1.LBMemberStatus{}, false
}

// listenersOf are the listeners that send to pool, by default or by a rule.
func listenersOf(lb *LoadBalancerInfo, pool string) []v1alpha1.LBListener {
	var out []v1alpha1.LBListener
	for _, l := range lb.Listeners {
		uses := l.Pool == pool
		for _, r := range l.Rules {
			if r.Action == "forward" && r.Pool == pool {
				uses = true
			}
		}
		if uses {
			out = append(out, l)
		}
	}
	return out
}

func lbLink(lb *LoadBalancerInfo) string {
	return "/vpc-networking/load-balancers/" + url.PathEscape(lb.Name) + "?namespace=" + url.QueryEscape(lb.Namespace)
}

// loadBalancerHops has one hop per listener that can send to this interface.
func loadBalancerHops(vm VMInfo, iface VMInterface, cl *ClusterSnapshot) []model.Hop {
	hops := []model.Hop{}
	for i := range cl.LoadBalancers {
		lb := &cl.LoadBalancers[i]
		for _, pool := range lb.Pools {
			m, ok := lbMemberOn(lb, pool, vm, iface, cl)
			if !ok {
				continue
			}
			state, words := model.HopNotChecked, "member health unknown"
			switch m.Health {
			case "ok":
				state, words = model.HopOK, "member healthy"
			case "faulted":
				state, words = model.HopBroken, "member failing its health check"
			}
			for _, l := range listenersOf(lb, pool.Name) {
				hops = append(hops, model.Hop{
					Kind: "load-balancer", Name: lb.Name, State: state, Link: lbLink(lb),
					Reason: fmt.Sprintf("listener %d, %s", l.Port, words),
				})
			}
		}
	}
	return hops
}

// withLoadBalancers adds the load balancer hops to each path of an interface.
// They raise the interface state, except for a stopped VM (state none).
func withLoadBalancers(paths []model.InterfacePath, vm VMInfo, iface VMInterface, cl *ClusterSnapshot) []model.InterfacePath {
	hops := loadBalancerHops(vm, iface, cl)
	for i := range paths {
		paths[i].LoadBalancers = hops
		if paths[i].State == model.HopNone {
			continue
		}
		for _, h := range hops {
			if stateRank(h.State) > stateRank(paths[i].State) {
				paths[i].State = h.State
			}
		}
	}
	return paths
}

// mapLoadBalancers are the load balancers as the topology map draws them.
func mapLoadBalancers(cl *ClusterSnapshot) []model.MapLoadBalancer {
	out := []model.MapLoadBalancer{}
	for i := range cl.LoadBalancers {
		lb := &cl.LoadBalancers[i]
		m := model.MapLoadBalancer{
			Namespace: lb.Namespace, Name: lb.Name, Exposure: lb.Exposure, Address: lb.Address, Gateway: lb.Gateway,
			State: lbPhaseState(lb.Phase), MemberVMs: []string{},
		}
		seen := map[string]bool{}
		for _, pool := range lb.Pools {
			for _, mem := range pool.Members {
				if mem.Health == "faulted" {
					m.State = model.HopBroken
				}
			}
			for _, vm := range cl.VMs {
				for _, iface := range vm.Interfaces {
					key := vm.Namespace + "/" + vm.Name
					if _, ok := lbMemberOn(lb, pool, vm, iface, cl); ok && !seen[key] {
						seen[key] = true
						m.MemberVMs = append(m.MemberVMs, key)
					}
				}
			}
		}
		sort.Strings(m.MemberVMs)
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Namespace+"/"+out[i].Name < out[j].Namespace+"/"+out[j].Name
	})
	return out
}

func lbPhaseState(phase string) string {
	switch phase {
	case v1alpha1.LBPhaseReady:
		return model.HopOK
	case v1alpha1.LBPhaseDegraded:
		return model.HopWarning
	case v1alpha1.LBPhaseFailed:
		return model.HopBroken
	}
	return model.HopNotChecked
}
