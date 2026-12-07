package networkgateway

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// bindingRejection names a VM whose binding was refused, and why.
type bindingRejection struct {
	VM     string
	Reason string
}

// discoverBindings builds the DHCP bindings of one segment from the
// VPCVirtualMachine objects in the gateway's namespace. The MAC and IP come
// from status, which only the operator writes; the hostname is the object name.
// A VM matches when its spec network named by a status entry has cudnRef equal
// to networkName. An entry with no address yet is skipped quietly.
//
// manual holds the spec's own reservations. They win: a VM whose MAC or IP is
// already reserved there is rejected. A rejected VM never blocks the others.
// A list error is returned, so the reconcile fails instead of dropping
// bindings. Results are sorted by VM name so the ConfigMap does not churn.
func discoverBindings(
	ctx context.Context,
	c client.Client,
	namespace, networkName, cidr, routerIP string,
	manual []v1alpha1.DHCPStaticReservation,
) ([]binding, []bindingRejection, error) {
	vms := &v1alpha1.VPCVirtualMachineList{}
	if err := c.List(ctx, vms, client.InNamespace(namespace)); err != nil {
		return nil, nil, fmt.Errorf("list VPCVirtualMachines in namespace %q: %w", namespace, err)
	}
	sort.Slice(vms.Items, func(i, j int) bool { return vms.Items[i].Name < vms.Items[j].Name })

	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil, nil, fmt.Errorf("segment CIDR %q: %w", cidr, err)
	}

	seenMAC := map[string]string{}
	seenIP := map[string]string{}
	for _, m := range manual {
		seenMAC[strings.ToLower(m.MAC)] = "manual"
		seenIP[m.IP] = "manual"
	}

	var good []binding
	var rejected []bindingRejection
	for i := range vms.Items {
		vm := &vms.Items[i]
		for _, sn := range vm.Status.Networks {
			if !attachedTo(vm, sn.Name, networkName) {
				continue
			}
			if sn.IP == "" || sn.IP == "0.0.0.0" || sn.MAC == "" {
				continue
			}
			mac := strings.ToLower(sn.MAC)
			reject := func(reason string) {
				rejected = append(rejected, bindingRejection{VM: vm.Name, Reason: reason})
			}

			opts := vmDHCPOptions(vm, sn.Name)
			if err := checkReservation("binding", v1alpha1.DHCPStaticReservation{MAC: sn.MAC, IP: sn.IP, Hostname: vm.Name, Options: opts}); err != nil {
				reject(err.Error())
				continue
			}
			if addr, _ := netip.ParseAddr(sn.IP); !prefix.Contains(addr) {
				reject(fmt.Sprintf("address %s is outside %s", sn.IP, cidr))
				continue
			}
			if sn.IP == routerIP {
				reject(fmt.Sprintf("address %s is the router address", sn.IP))
				continue
			}
			if who, dup := seenMAC[mac]; dup {
				reject(duplicateReason("MAC", sn.MAC, who))
				continue
			}
			if who, dup := seenIP[sn.IP]; dup {
				reject(duplicateReason("IP", sn.IP, who))
				continue
			}
			seenMAC[mac] = vm.Name
			seenIP[sn.IP] = vm.Name
			good = append(good, binding{MAC: mac, IP: sn.IP, Hostname: vm.Name, Options: opts})
		}
	}
	return good, rejected, nil
}

// attachedTo reports whether the VM's spec network called nicName uses the
// CUDN networkName.
func attachedTo(vm *v1alpha1.VPCVirtualMachine, nicName, networkName string) bool {
	for _, n := range vm.Spec.Networks {
		if n.Name == nicName {
			return n.CUDNRef == networkName
		}
	}
	return false
}

// vmDHCPOptions returns the DHCP options a VM asks for on its network nicName.
func vmDHCPOptions(vm *v1alpha1.VPCVirtualMachine, nicName string) []string {
	for _, n := range vm.Spec.Networks {
		if n.Name == nicName {
			return n.DHCPOptions
		}
	}
	return nil
}

func duplicateReason(kind, value, who string) string {
	if who == "manual" {
		return fmt.Sprintf("%s %s is already reserved manually in the gateway spec", kind, value)
	}
	return fmt.Sprintf("duplicate %s %s: already bound to VM %s", kind, value, who)
}

// segmentCIDR splits a router address such as "10.100.0.1/24" into the network
// CIDR "10.100.0.0/24" and the router IP "10.100.0.1". A bare address means /24.
func segmentCIDR(address string) (cidr, routerIP string, err error) {
	if !strings.Contains(address, "/") {
		address += "/24"
	}
	p, err := netip.ParsePrefix(address)
	if err != nil {
		return "", "", err
	}
	return p.Masked().String(), p.Addr().String(), nil
}
