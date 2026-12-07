package tenant

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Topology values of a network, as the VM reconciler reads them from the CUDN.
const (
	TopologyLocalNet = "LocalNet"
	TopologyLayer2   = "Layer2"
)

const (
	kindCUDN = "ClusterUserDefinedNetwork"
	kindUDN  = "UserDefinedNetwork"
)

// NetworkRef names a network an object attaches to. Kind is empty when the
// object's spec does not say (a gateway uplink).
type NetworkRef struct {
	Name, Kind, Namespace string
}

// Uses is what an object needs from the tenant's allow lists.
type Uses struct {
	Networks              []NetworkRef
	SecurityGroupIDs      []string
	FloatingIPIDs         []string
	PublicAddressRangeIDs []string
	SubnetIDs             []string
	VPNGatewayIDs         []string
}

// WantVM returns what a VPCVirtualMachine holds and uses. A Layer2 network
// makes no VNI or floating IP. Any other network counts in full, and so does
// one whose topology is not in the map: a missing answer must not lower the
// count. Every listed security group is a use, whatever the topology.
func WantVM(vvm *v1alpha1.VPCVirtualMachine, topology map[string]string) (v1alpha1.TenantCounts, Uses) {
	counts := v1alpha1.TenantCounts{VMs: 1}
	var uses Uses
	for _, n := range vvm.Spec.Networks {
		uses.Networks = append(uses.Networks, NetworkRef{Name: n.CUDNRef, Kind: kindCUDN})
		uses.SecurityGroupIDs = append(uses.SecurityGroupIDs, n.SecurityGroups...)
		if topology[n.CUDNRef] == TopologyLayer2 {
			continue
		}
		counts.VNIs++
		if n.FloatingIP {
			counts.FloatingIPs++
		}
	}
	return counts, uses
}

// WantGateway returns what a VPCNetworkGateway holds and uses. A gateway
// without an uplink holds no VPC resource. An adopted floating IP or range (it
// has an id) counts zero and is listed as a use instead.
func WantGateway(vng *v1alpha1.VPCNetworkGateway) (v1alpha1.TenantCounts, Uses) {
	counts := v1alpha1.TenantCounts{Gateways: 1}
	var uses Uses
	for _, n := range vng.Spec.Networks {
		uses.Networks = append(uses.Networks, NetworkRef{Name: n.Name, Kind: n.Kind, Namespace: n.Namespace})
	}
	up := vng.Spec.Uplink
	if up == nil {
		return counts, uses
	}
	uses.Networks = append(uses.Networks, NetworkRef{Name: up.Network, Namespace: up.Namespace})
	uses.SecurityGroupIDs = append(uses.SecurityGroupIDs, up.SecurityGroupIDs...)
	counts.VNIs++
	if vng.Spec.HighAvailability != nil {
		counts.VNIs++ // the standby holds its own uplink VNI
	}
	if fip := up.FloatingIP; fip != nil && fip.Enabled {
		if fip.ID != "" {
			uses.FloatingIPIDs = append(uses.FloatingIPIDs, fip.ID)
		} else {
			counts.FloatingIPs++
		}
	}
	if par := up.PublicAddressRange; par != nil && par.Enabled {
		if par.ID != "" {
			uses.PublicAddressRangeIDs = append(uses.PublicAddressRangeIDs, par.ID)
		} else {
			counts.PublicAddressRanges++
		}
	}
	return counts, uses
}

// WantLoadBalancer returns what a VPCLoadBalancer holds and uses. Only a load
// balancer on the VPC engine makes a VPC resource; one on the gateway engine
// runs in a router pod and counts zero. vpcEngine says which it is. Every
// network it names (its placement and each pool's members) and every VPC
// subnet and security group it names is a use.
func WantLoadBalancer(lb *v1alpha1.VPCLoadBalancer, vpcEngine bool) (v1alpha1.TenantCounts, Uses) {
	var counts v1alpha1.TenantCounts
	var uses Uses
	if vpcEngine {
		counts.LoadBalancers = 1
	}
	seen := map[string]bool{}
	addNetwork := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			uses.Networks = append(uses.Networks, NetworkRef{Name: n, Kind: kindCUDN})
		}
	}
	addNetwork(lb.Spec.Placement.Network)
	for _, p := range lb.Spec.Pools {
		addNetwork(p.Members.Network)
	}
	if id := lb.Spec.Placement.SubnetID; id != "" {
		uses.SubnetIDs = append(uses.SubnetIDs, id)
	}
	uses.SecurityGroupIDs = append(uses.SecurityGroupIDs, lb.Spec.SecurityGroupIDs...)
	return counts, uses
}

// WantSiteVPN returns what a VPCSiteVPN holds and uses. Only the VPC provider
// uses a VPC VPN gateway; the gateway provider runs in a router pod and counts
// zero. A VPN that adopts a gateway it did not make counts against the quota
// too, and the gateway ID is a use that must be on an allow list.
func WantSiteVPN(vpn *v1alpha1.VPCSiteVPN) (v1alpha1.TenantCounts, Uses) {
	var uses Uses
	if vpn.Spec.Provider != "" && vpn.Spec.Provider != "vpc" {
		return v1alpha1.TenantCounts{}, uses
	}
	if id := vpn.Spec.GatewayID; id != "" {
		uses.VPNGatewayIDs = append(uses.VPNGatewayIDs, id)
	}
	return v1alpha1.TenantCounts{SiteVPNs: 1}, uses
}

// WantFloatingIP returns what a standalone FloatingIP holds. A floating IP that
// names a VNI by VPC ID is checked against the VNI's tenant tag by the
// FloatingIP reconciler, so it needs no use here.
func WantFloatingIP(*v1alpha1.FloatingIP) v1alpha1.TenantCounts {
	return v1alpha1.TenantCounts{FloatingIPs: 1}
}

// WantVNI returns what a standalone VirtualNetworkInterface holds and uses.
func WantVNI(vni *v1alpha1.VirtualNetworkInterface) (v1alpha1.TenantCounts, Uses) {
	return v1alpha1.TenantCounts{VNIs: 1}, Uses{SecurityGroupIDs: append([]string(nil), vni.Spec.SecurityGroupIDs...)}
}

// ParentVM returns the VPCVirtualMachine that controls the object, or nil. A
// namespace editor can write any owner reference, so the reference is trusted
// only when its group and kind are right, a VM of that name and UID exists in
// the object's namespace, and the object has a name that VM would make.
func ParentVM(ctx context.Context, r client.Reader, obj client.Object) (*v1alpha1.VPCVirtualMachine, error) {
	ref := metav1.GetControllerOf(obj)
	if ref == nil || ref.Kind != "VPCVirtualMachine" {
		return nil, nil
	}
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	if err != nil || gv.Group != v1alpha1.GroupVersion.Group {
		return nil, nil
	}
	var vm v1alpha1.VPCVirtualMachine
	if err := r.Get(ctx, client.ObjectKey{Namespace: obj.GetNamespace(), Name: ref.Name}, &vm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get parent VPCVirtualMachine %s/%s: %w", obj.GetNamespace(), ref.Name, err)
	}
	if vm.UID != ref.UID || !isChildName(&vm, obj) {
		return nil, nil
	}
	return &vm, nil
}

// isChildName reports whether the VM's reconciler would give the object this
// name. A namespace editor can name any object and point its owner reference at
// their own VM, so a child must also carry a name the VM would make.
func isChildName(vm *v1alpha1.VPCVirtualMachine, obj client.Object) bool {
	for _, n := range vm.Spec.Networks {
		switch obj.(type) {
		case *v1alpha1.VirtualNetworkInterface:
			if obj.GetName() == vm.Name+"-"+n.Name {
				return true
			}
		case *v1alpha1.FloatingIP:
			if n.FloatingIP && obj.GetName() == vm.Name+"-"+n.Name+"-fip" {
				return true
			}
		}
	}
	return false
}

// CountedByParent reports whether a real VPCVirtualMachine controls the object.
// The VM's grant already counts the child's VNI and floating IP, so the child
// is not counted again, up to what the grant covers (see Admitter.Usage). The
// caller must still check the child's Uses against the allow lists.
func CountedByParent(ctx context.Context, r client.Reader, obj client.Object) (bool, error) {
	vm, err := ParentVM(ctx, r, obj)
	return vm != nil, err
}

// HeldVM is what a VPCVirtualMachine already holds in the VPC, read from its
// status, or nil if nothing yet.
func HeldVM(vvm *v1alpha1.VPCVirtualMachine) *v1alpha1.TenantCounts {
	var c v1alpha1.TenantCounts
	for _, n := range vvm.Status.Networks {
		if n.VNIName != "" {
			c.VNIs++
		}
		if n.FIPAddress != "" {
			c.FloatingIPs++
		}
	}
	if c.VNIs == 0 && c.FloatingIPs == 0 && vvm.Status.VirtualMachineName == "" {
		return nil
	}
	c.VMs = 1
	return &c
}

// HeldGateway is what a VPCNetworkGateway already holds, or nil if nothing yet.
// A floating IP or range it adopted is not held: the cluster did not make it.
func HeldGateway(vng *v1alpha1.VPCNetworkGateway) *v1alpha1.TenantCounts {
	st := vng.Status
	var c v1alpha1.TenantCounts
	if st.UplinkVNIID != "" {
		c.VNIs = 1
	}
	if ha := st.HighAvailability; ha != nil { // whatever the spec says: the VNIs exist until released
		c.VNIs = 0
		for _, m := range ha.Members {
			if m.UplinkVNIID != "" {
				c.VNIs++
			}
		}
	}
	if st.FloatingIPID != "" && !st.FloatingIPAdopted {
		c.FloatingIPs = 1
	}
	if st.PublicAddressRangeID != "" && !st.PublicAddressRangeAdopted {
		c.PublicAddressRanges = 1
	}
	if c == (v1alpha1.TenantCounts{}) && st.UplinkVNIID == "" && st.Phase != "Ready" && st.Phase != "Provisioning" {
		return nil
	}
	c.Gateways = 1
	return &c
}

// HeldFloatingIP is what a FloatingIP already holds, or nil if nothing yet.
func HeldFloatingIP(fip *v1alpha1.FloatingIP) *v1alpha1.TenantCounts {
	if fip.Status.FIPID == "" || fip.Status.Adopted {
		return nil
	}
	return &v1alpha1.TenantCounts{FloatingIPs: 1}
}

// HeldVNI is what a VirtualNetworkInterface already holds, or nil if nothing yet.
func HeldVNI(vni *v1alpha1.VirtualNetworkInterface) *v1alpha1.TenantCounts {
	if vni.Status.VNIID == "" {
		return nil
	}
	return &v1alpha1.TenantCounts{VNIs: 1}
}

// HeldLoadBalancer is what a VPCLoadBalancer already holds, or nil if nothing
// yet: a load balancer holds one once the VPC has made it.
func HeldLoadBalancer(lb *v1alpha1.VPCLoadBalancer) *v1alpha1.TenantCounts {
	if lb.Status.VPCLoadBalancer == nil || lb.Status.VPCLoadBalancer.ID == "" {
		return nil
	}
	return &v1alpha1.TenantCounts{LoadBalancers: 1}
}

// HeldSiteVPN is what a VPCSiteVPN already holds, or nil if nothing yet: it
// holds a VPN gateway once the VPC has made one.
func HeldSiteVPN(vpn *v1alpha1.VPCSiteVPN) *v1alpha1.TenantCounts {
	if vpn.Status.VPNGatewayID == "" {
		return nil
	}
	return &v1alpha1.TenantCounts{SiteVPNs: 1}
}
