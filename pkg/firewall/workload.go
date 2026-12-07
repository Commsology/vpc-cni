package firewall

import "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"

// PodNetwork is the network name of a VM's pod network.
const PodNetwork = "default"

// Port is one network interface of a workload.
type Port struct {
	Network string // CUDN/UDN name, or PodNetwork
	Name    string // interface name in the VM (VPCVMNetwork.Name); "" for a primary port
	IP      string // "" while unknown
	Primary bool   // true for the pod network or a primary UDN
}

// Workload is anything a group can select and a rule can govern: one VM and
// its network ports.
type Workload struct {
	Namespace string
	Name      string            // the member name: VPCVirtualMachine name, or VirtualMachine name
	VMName    string            // KubeVirt VM name; launcher pods carry it as kubevirt.io/domain
	Labels    map[string]string // what group selectors match
	Ports     []Port
}

// WorkloadsFromVPCVMs turns VPCVirtualMachines into workloads: one non-primary
// port per spec network, with its address taken from the status by name.
func WorkloadsFromVPCVMs(vms []v1alpha1.VPCVirtualMachine) []Workload {
	out := make([]Workload, 0, len(vms))
	for _, vm := range vms {
		ips := map[string]string{}
		for _, n := range vm.Status.Networks {
			ips[n.Name] = n.IP
		}
		w := Workload{Namespace: vm.Namespace, Name: vm.Name, VMName: vm.Status.VirtualMachineName, Labels: vm.Labels}
		if w.VMName == "" {
			w.VMName = vm.Name
		}
		for _, n := range vm.Spec.Networks {
			w.Ports = append(w.Ports, Port{Network: n.CUDNRef, Name: n.Name, IP: ips[n.Name]})
		}
		out = append(out, w)
	}
	return out
}
