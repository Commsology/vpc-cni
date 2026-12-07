package firewall

import (
	"net"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

const (
	launcherLabel   = "kubevirt.io"
	launcherValue   = "virt-launcher"
	launcherVMLabel = "vm.kubevirt.io/name"
)

// podNetworkAddress is the pod's first IPv4 address on the pod network, from
// status.podIPs (or status.podIP), which the kubelet writes.
func podNetworkAddress(pod corev1.Pod) string {
	addrs := make([]string, 0, len(pod.Status.PodIPs)+1)
	for _, p := range pod.Status.PodIPs {
		addrs = append(addrs, p.IP)
	}
	addrs = append(addrs, pod.Status.PodIP)
	return firstIPv4(addrs)
}

func firstIPv4(addrs []string) string {
	for _, a := range addrs {
		ip, _, err := net.ParseCIDR(a)
		if err != nil {
			ip = net.ParseIP(a)
		}
		if v4 := ip.To4(); v4 != nil {
			return v4.String()
		}
	}
	return ""
}

// Workloads builds the full member list: every VPCVirtualMachine with its
// secondary ports, plus a primary port for each running KubeVirt VM that has
// a pod network. A VM runs when it has a VirtualMachineInstance; whether it
// has a pod network is read from that instance's spec.networks, which cannot
// be edited once the VM runs. A stopped VM (no instance) sends no traffic and
// gets no primary port. A VM made by a VPCVirtualMachine adds its primary port
// to that VPCVirtualMachine's workload; any other VM is a workload of its own,
// matched by its own labels. A VM counts as made by a VPCVirtualMachine only
// when its owner reference carries the UID of a live VPCVirtualMachine in its
// namespace and its name is the name that VPCVirtualMachine gave its VM. A
// plain VM with no primary port is left out.
//
// Which network a VM is on comes from primary (see PrimaryNetworks), built
// from Namespace, UserDefinedNetwork and ClusterUserDefinedNetwork objects.
// The address comes only from sources a namespace user cannot write:
//
//   - pod network (Name ""): the status.podIPs of the newest running launcher
//     pod that the VM's instance lists in status.activePods. Only the kubelet
//     writes podIPs, and only virt-controller writes activePods, so a pod a
//     namespace user made with launcher labels is never trusted.
//   - primary UDN or CUDN: the one address in the network's subnets held by
//     IPAMClaims the live VM owns (its UID). OVN-Kubernetes writes these
//     claims when the network has persistent IPAM. With no claim, or when
//     another VM's claim holds the same address on the same network, the
//     address is not trusted.
//   - namespace not in primary: unknown.
//
// Without a trusted address the port is pending: it keeps the namespace's
// network name (none when that is unknown) and has no address, and Compile
// denies all its traffic.
func Workloads(vvms []v1alpha1.VPCVirtualMachine, vms, vmis []unstructured.Unstructured, pods []corev1.Pod, primary map[string]PrimaryNetwork, claims []unstructured.Unstructured) []Workload {
	out := WorkloadsFromVPCVMs(vvms)
	vmiOf := map[[2]string]*unstructured.Unstructured{}
	for i := range vmis {
		vmiOf[[2]string{vmis[i].GetNamespace(), vmis[i].GetName()}] = &vmis[i]
	}

	// A candidate is one VM's primary port before the collision check.
	type candidate struct {
		vm     *unstructured.Unstructured
		port   Port
		shared string          // the network's identity across namespaces
		held   map[string]bool // addresses the VM's trusted IPAMClaims hold
	}
	var cands []candidate
	for i := range vms {
		vm := &vms[i]
		vmi := vmiOf[[2]string{vm.GetNamespace(), vm.GetName()}]
		if vmi == nil || !hasPodNetwork(vmi) {
			continue
		}
		c := candidate{vm: vm, port: Port{Primary: true}}
		pn, known := primary[vm.GetNamespace()]
		switch {
		case !known:
			// The namespace's network is unknown: pending with no network.
		case pn.Name == "":
			c.port.Network = PodNetwork
			trusted, _, _ := unstructured.NestedMap(vmi.Object, "status", "activePods")
			if pod := newestLauncher(pods, vm.GetNamespace(), vm.GetName(), trusted); pod != nil {
				c.port.IP = podNetworkAddress(*pod)
			}
		default:
			c.port.Network = pn.Name
			c.shared = pn.Shared
			c.held = claimedAddresses(claims, vm, pn.Subnets)
			if len(c.held) == 1 {
				for ip := range c.held {
					c.port.IP = ip
				}
			}
		}
		cands = append(cands, c)
	}

	// An address held by the trusted claims of two VMs on one network is
	// trusted for neither.
	type addr [2]string // {shared network, ip}
	holders := map[addr]int{}
	for _, c := range cands {
		for ip := range c.held {
			holders[addr{c.shared, ip}]++
		}
	}
	for i, c := range cands {
		if c.port.IP != "" && c.shared != "" && holders[addr{c.shared, c.port.IP}] > 1 {
			cands[i].port.IP = ""
		}
	}

	for _, c := range cands {
		vm := c.vm
		if idx := vvmOwner(vm, vvms); idx >= 0 {
			out[idx].Ports = append(out[idx].Ports, c.port)
			continue
		}
		out = append(out, Workload{
			Namespace: vm.GetNamespace(), Name: vm.GetName(), VMName: vm.GetName(),
			Labels: vm.GetLabels(), Ports: []Port{c.port},
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// claimedAddresses are the IPv4 addresses in subnets held by the IPAMClaims
// the VM owns (status.ips, written by OVN-Kubernetes). A claim counts only
// when its owner reference carries the live VM's UID, so a claim left by a
// deleted VM of the same name, or one a user wrote naming the VM, never
// counts. Claims for the VM's other networks fall outside the primary
// network's subnets and are left out.
func claimedAddresses(claims []unstructured.Unstructured, vm *unstructured.Unstructured, subnets []string) map[string]bool {
	out := map[string]bool{}
	for i := range claims {
		c := &claims[i]
		if c.GetNamespace() != vm.GetNamespace() || !ownedByVM(c, vm) {
			continue
		}
		ips, _, _ := unstructured.NestedStringSlice(c.Object, "status", "ips")
		for _, a := range ips {
			if ip := firstIPv4([]string{a}); ip != "" && inSubnets(ip, subnets) {
				out[ip] = true
			}
		}
	}
	return out
}

func ownedByVM(obj, vm *unstructured.Unstructured) bool {
	if vm.GetUID() == "" {
		return false
	}
	for _, o := range obj.GetOwnerReferences() {
		if o.Kind == "VirtualMachine" && o.UID == vm.GetUID() && strings.HasPrefix(o.APIVersion, "kubevirt.io/") {
			return true
		}
	}
	return false
}

// inSubnets is true when ip is inside one of the IPv4 CIDRs.
func inSubnets(ip string, subnets []string) bool {
	addr := net.ParseIP(ip)
	for _, s := range subnets {
		if _, n, err := net.ParseCIDR(s); err == nil && n.Contains(addr) {
			return true
		}
	}
	return false
}

// hasPodNetwork is true when the running VM's instance has a network with a
// pod key. The instance's spec.networks cannot be edited while it runs; the VM
// template, which a namespace editor can change without a restart, is not read.
func hasPodNetwork(vmi *unstructured.Unstructured) bool {
	nets, _, _ := unstructured.NestedSlice(vmi.Object, "spec", "networks")
	for _, n := range nets {
		if m, ok := n.(map[string]interface{}); ok {
			if _, has := m["pod"]; has {
				return true
			}
		}
	}
	return false
}

// vvmOwner is the index in vvms of the VPCVirtualMachine that made vm, or -1.
// A namespace editor can write any owner reference on a VM, so one counts only
// when its UID is that of a live VPCVirtualMachine in the VM's namespace and
// the VM has the name that VPCVirtualMachine gave its VM.
func vvmOwner(vm *unstructured.Unstructured, vvms []v1alpha1.VPCVirtualMachine) int {
	for _, o := range vm.GetOwnerReferences() {
		if o.Kind != "VPCVirtualMachine" || !strings.HasPrefix(o.APIVersion, v1alpha1.GroupVersion.Group+"/") || o.UID == "" {
			continue
		}
		for i := range vvms {
			v := &vvms[i]
			if v.UID != o.UID || v.Namespace != vm.GetNamespace() {
				continue
			}
			name := v.Status.VirtualMachineName
			if name == "" {
				name = v.Name
			}
			if name == vm.GetName() {
				return i
			}
		}
	}
	return -1
}

// newestLauncher is the newest running launcher pod of a VM among those whose
// UID is in trusted. During a live migration there are two; the newer one has
// the address the VM now uses.
func newestLauncher(pods []corev1.Pod, namespace, vm string, trusted map[string]interface{}) *corev1.Pod {
	var best *corev1.Pod
	for i := range pods {
		p := &pods[i]
		if p.Namespace != namespace || p.Labels[launcherLabel] != launcherValue || p.Labels[launcherVMLabel] != vm {
			continue
		}
		if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
			continue
		}
		if _, ok := trusted[string(p.UID)]; !ok {
			continue
		}
		if best == nil || best.CreationTimestamp.Before(&p.CreationTimestamp) ||
			(best.CreationTimestamp.Equal(&p.CreationTimestamp) && p.Name < best.Name) {
			best = p
		}
	}
	return best
}

// PrimaryNetwork is the primary network of a namespace, read from objects
// only cluster or namespace admins write.
type PrimaryNetwork struct {
	// Name is "" for the pod network, or "<namespace>/<name>" for a primary
	// UDN or CUDN, as the pod-networks annotation keys it.
	Name string
	// Subnets are the network's configured IPv4 CIDRs.
	Subnets []string
	// Shared names the network across namespaces: "udn:<ns>/<name>" or
	// "cudn:<name>". Two ports with the same Shared value are on one network.
	Shared string
}

const primaryUDNLabel = "k8s.ovn.org/primary-user-defined-network"

// PrimaryNetworks works out the primary network of each namespace. A
// namespace without the k8s.ovn.org/primary-user-defined-network label is on
// the pod network. A labelled one is on its one UserDefinedNetwork with role
// Primary or, when it has none, on the one ClusterUserDefinedNetwork with role
// Primary whose namespaceSelector matches it. A labelled namespace with no
// candidate, or more than one, is left out of the map: its VMs are pending.
func PrimaryNetworks(namespaces, udns, cudns []unstructured.Unstructured) map[string]PrimaryNetwork {
	out := map[string]PrimaryNetwork{}
	for i := range namespaces {
		ns := &namespaces[i]
		if _, labelled := ns.GetLabels()[primaryUDNLabel]; !labelled {
			out[ns.GetName()] = PrimaryNetwork{}
			continue
		}
		var found []PrimaryNetwork
		for j := range udns {
			u := &udns[j]
			if u.GetNamespace() != ns.GetName() {
				continue
			}
			if subnets, ok := primaryLayer(u.Object, "spec"); ok {
				found = append(found, PrimaryNetwork{Name: ns.GetName() + "/" + u.GetName(), Subnets: subnets, Shared: "udn:" + ns.GetName() + "/" + u.GetName()})
			}
		}
		if len(found) == 0 {
			for j := range cudns {
				c := &cudns[j]
				subnets, ok := primaryLayer(c.Object, "spec", "network")
				if !ok || !SelectsNamespace(c, ns.GetLabels()) {
					continue
				}
				found = append(found, PrimaryNetwork{Name: ns.GetName() + "/" + c.GetName(), Subnets: subnets, Shared: "cudn:" + c.GetName()})
			}
		}
		if len(found) == 1 {
			out[ns.GetName()] = found[0]
		}
	}
	return out
}

// primaryLayer reads the layer2 or layer3 block under path. ok is true when its
// role is Primary; subnets are its IPv4 CIDRs (strings for layer2, {cidr}
// objects for layer3).
func primaryLayer(obj map[string]interface{}, path ...string) (subnets []string, ok bool) {
	for _, layer := range []string{"layer2", "layer3"} {
		spec, found, _ := unstructured.NestedMap(obj, append(path, layer)...)
		if !found {
			continue
		}
		if role, _ := spec["role"].(string); !strings.EqualFold(role, "Primary") {
			continue
		}
		list, _ := spec["subnets"].([]interface{})
		for _, item := range list {
			cidr, _ := item.(string)
			if m, isMap := item.(map[string]interface{}); isMap {
				cidr, _ = m["cidr"].(string)
			}
			if _, n, err := net.ParseCIDR(cidr); err == nil && n.IP.To4() != nil {
				subnets = append(subnets, cidr)
			}
		}
		return subnets, true
	}
	return nil, false
}

// SelectsNamespace is true when the CUDN's namespaceSelector matches the
// namespace labels. Only a cluster admin can change a namespace's labels, so
// this, not a network attachment a team can make, says who may use a CUDN.
func SelectsNamespace(cudn *unstructured.Unstructured, labels map[string]string) bool {
	raw, found, _ := unstructured.NestedMap(cudn.Object, "spec", "namespaceSelector")
	if !found {
		return false
	}
	var sel metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &sel); err != nil {
		return false
	}
	s, err := metav1.LabelSelectorAsSelector(&sel)
	return err == nil && s.Matches(k8slabels.Set(labels))
}
