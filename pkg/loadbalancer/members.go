package loadbalancer

import (
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// defaultWeight is the weight of a member that names none.
const defaultWeight = 50

// memberAddresses gives, for each workload of the pool, its address on the
// pool's network: workloads in namespace only, whose labels match the
// selector and that have an address on members.network.
func memberAddresses(pool v1alpha1.LBPool, namespace string, ws []firewall.Workload) map[string]string {
	out := map[string]string{}
	sel, err := metav1.LabelSelectorAsSelector(&pool.Members.Selector)
	if err != nil || sel.Empty() {
		// An empty selector picks no VMs, as for a Service: a pool of static
		// members must not pull in every VM of the namespace.
		return out
	}
	for _, w := range ws {
		if w.Namespace != namespace || !sel.Matches(labels.Set(w.Labels)) {
			continue
		}
		for _, p := range w.Ports {
			if p.Network == pool.Members.Network && p.IP != "" {
				out[p.IP] = w.Name
				break
			}
		}
	}
	return out
}

// Weighted says whether the pool's members carry a weight. The VPC takes a
// member weight only in a weighted_round_robin pool.
func Weighted(pool v1alpha1.LBPool) bool { return pool.Algorithm == "weighted_round_robin" }

// Members is the pool's member list: the matching VMs, then the static
// members, sorted by address. In a weighted pool a VM in deleting gets weight
// 0, so the load balancer finishes its open connections, and a static member
// without a weight takes the pool's. In another pool members have no weight
// and a VM in deleting leaves at once. A static member without a port takes
// the pool's.
func Members(pool v1alpha1.LBPool, namespace string, ws []firewall.Workload, deleting map[string]bool) []vpc.LBMemberSpec {
	weighted := Weighted(pool)
	weight := int64(pool.Members.Weight)
	if weight == 0 {
		weight = defaultWeight
	}
	if !weighted {
		weight = 0
	}
	port := int64(pool.Members.Port)
	var out []vpc.LBMemberSpec
	seen := map[vpc.LBMemberSpec]bool{}
	for addr, vm := range memberAddresses(pool, namespace, ws) {
		w := weight
		if deleting[vm] {
			if !weighted {
				continue
			}
			w = 0
		}
		m := vpc.LBMemberSpec{Address: addr, Port: port, Weight: w}
		seen[vpc.LBMemberSpec{Address: addr, Port: port}] = true
		out = append(out, m)
	}
	for _, s := range pool.Members.Static {
		m := vpc.LBMemberSpec{Address: s.Address, Port: int64(s.Port), Weight: int64(s.Weight)}
		if m.Port == 0 {
			m.Port = port
		}
		if m.Weight == 0 {
			m.Weight = weight
		}
		if key := (vpc.LBMemberSpec{Address: m.Address, Port: m.Port}); !seen[key] {
			seen[key] = true
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Address != out[j].Address {
			return out[i].Address < out[j].Address
		}
		return out[i].Port < out[j].Port
	})
	return out
}

// MemberVMs maps each VM member's address to the VM name, for status.
func MemberVMs(pool v1alpha1.LBPool, namespace string, ws []firewall.Workload) map[string]string {
	return memberAddresses(pool, namespace, ws)
}
