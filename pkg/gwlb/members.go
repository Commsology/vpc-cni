package gwlb

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
)

// Lease is one DHCP lease the gateway handed out.
type Lease struct{ MAC, IP string }

// L2Iface is a running VM's interface on a gateway network, with its MAC as
// the VM's instance reports it, and the VM's labels.
type L2Iface struct {
	Namespace, VM, Network, MAC string
	Labels                      map[string]string
}

// Member is one server of a pool in the router.
type Member struct {
	Name    string // the VM, or static_<n> for the nth static member ('_' is in no VM name)
	Address string
	Port    int32
	Weight  int32
	Backup  bool
}

// PoolMembers is the pool's member list for the gateway engine: the members
// the VPC engine would take (see loadbalancer.Members), plus VMs on a network
// with no IPAM, found by the gateway's DHCP lease for their MAC. A MAC that
// two running VMs hold on one network, or that has two leases, is trusted for
// neither. The pool's
// backup pool follows, marked Backup.
func PoolMembers(lb v1alpha1.VPCLoadBalancer, pool v1alpha1.LBPool, ws []firewall.Workload, l2 []L2Iface, leases map[string][]Lease, deleting map[string]bool) []Member {
	ws = append(append([]firewall.Workload(nil), ws...), LeaseWorkloads(lb.Namespace, l2, leases)...)
	out := poolOnly(lb.Namespace, pool, ws, deleting, false)
	if pool.BackupPool != "" {
		// A member of the pool itself is not its backup too: HAProxy refuses two
		// servers of one name in a backend.
		have := map[string]bool{}
		for _, m := range out {
			have[m.Name] = true
		}
		for _, p := range lb.Spec.Pools {
			if p.Name != pool.BackupPool || p.Name == pool.Name {
				continue
			}
			for _, m := range poolOnly(lb.Namespace, p, ws, deleting, true) {
				if !have[m.Name] {
					have[m.Name] = true
					out = append(out, m)
				}
			}
		}
	}
	return out
}

func poolOnly(namespace string, pool v1alpha1.LBPool, ws []firewall.Workload, deleting map[string]bool, backup bool) []Member {
	names := lbpkg.MemberVMs(pool, namespace, ws)
	var out []Member
	for _, m := range lbpkg.Members(pool, namespace, ws, deleting) {
		name, ok := names[m.Address]
		if !ok {
			name = staticName(pool, m.Address, int32(m.Port))
		}
		out = append(out, Member{Name: name, Address: m.Address, Port: int32(m.Port), Weight: int32(m.Weight), Backup: backup})
	}
	return out
}

func staticName(pool v1alpha1.LBPool, addr string, port int32) string {
	for i, s := range pool.Members.Static {
		p := s.Port
		if p == 0 {
			p = pool.Members.Port
		}
		if s.Address == addr && p == port {
			return fmt.Sprintf("static_%d", i)
		}
	}
	return "static_"
}

// LeaseWorkloads turns the namespace's Layer2 interfaces with a trusted lease
// into workloads, one port each.
func LeaseWorkloads(namespace string, l2 []L2Iface, leases map[string][]Lease) []firewall.Workload {
	holders := map[string]int{} // network/mac → running VMs that hold it
	for _, i := range l2 {
		holders[i.Network+"/"+strings.ToLower(i.MAC)]++
	}
	leased := map[string][]string{} // network/mac → the addresses leased to it
	for network, ls := range leases {
		for _, l := range ls {
			if l.IP != "" {
				k := network + "/" + strings.ToLower(l.MAC)
				leased[k] = append(leased[k], l.IP)
			}
		}
	}
	var out []firewall.Workload
	for _, i := range l2 {
		mac := strings.ToLower(i.MAC)
		k := i.Network + "/" + mac
		// One VM and one lease per MAC, or neither is trusted.
		if i.Namespace != namespace || holders[k] != 1 || len(leased[k]) != 1 {
			continue
		}
		out = append(out, firewall.Workload{Namespace: i.Namespace, Name: i.VM, VMName: i.VM, Labels: i.Labels,
			Ports: []firewall.Port{{Network: i.Network, IP: leased[k][0]}}})
	}
	return out
}

// L2Interfaces lists the interfaces of running VM instances on the networks
// nadNetwork names. nadNetwork maps "<namespace>/<attachment>" to a network
// name; an attachment named without a namespace is in the VM's. The labels
// are the VM's, as for any workload.
func L2Interfaces(vms, vmis []unstructured.Unstructured, nadNetwork map[string]string) []L2Iface {
	labels := map[string]map[string]string{}
	for _, vm := range vms {
		labels[vm.GetNamespace()+"/"+vm.GetName()] = vm.GetLabels()
	}
	var out []L2Iface
	for _, vmi := range vmis {
		if phase, _, _ := unstructured.NestedString(vmi.Object, "status", "phase"); phase != "Running" {
			continue
		}
		ns := vmi.GetNamespace()
		nets, _, _ := unstructured.NestedSlice(vmi.Object, "spec", "networks")
		byIface := map[string]string{}
		for _, n := range nets {
			m, _ := n.(map[string]interface{})
			name, _, _ := unstructured.NestedString(m, "name")
			nad, _, _ := unstructured.NestedString(m, "multus", "networkName")
			if nad == "" {
				continue
			}
			if !strings.Contains(nad, "/") {
				nad = ns + "/" + nad
			}
			if network, ok := nadNetwork[nad]; ok {
				byIface[name] = network
			}
		}
		ifaces, _, _ := unstructured.NestedSlice(vmi.Object, "status", "interfaces")
		for _, i := range ifaces {
			m, _ := i.(map[string]interface{})
			name, _, _ := unstructured.NestedString(m, "name")
			mac, _, _ := unstructured.NestedString(m, "mac")
			if network, ok := byIface[name]; ok && mac != "" {
				out = append(out, L2Iface{Namespace: ns, VM: vmi.GetName(), Network: network, MAC: mac, Labels: labels[ns+"/"+vmi.GetName()]})
			}
		}
	}
	return out
}
