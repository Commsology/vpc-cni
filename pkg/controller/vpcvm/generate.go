package vpcvm

import (
	"encoding/json"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// NetMACIP carries the MAC + IP and (for cloud-init) prefix/gateway for a network.
type NetMACIP struct {
	MAC          string
	IP           string
	PrefixLength int
	Gateway      string
	Nameservers  []string
}

// BuildVM produces the owned kubevirt.io/v1 VirtualMachine for a vvm, injecting
// one LocalNet interface + network per spec.networks (with the VNI MAC) and
// cloud-init IPs.
func BuildVM(vvm *v1alpha1.VPCVirtualMachine, macIP map[string]NetMACIP) (*unstructured.Unstructured, error) {
	var spec map[string]interface{}
	if err := json.Unmarshal(vvm.Spec.VirtualMachineTemplate.Raw, &spec); err != nil {
		return nil, fmt.Errorf("parse virtualMachineTemplate: %w", err)
	}
	// The field carries the VirtualMachine spec, and is used verbatim as one. A
	// whole VM object is the easy mistake: it nests everything a level deeper,
	// so KubeVirt reports a missing runStrategy rather than the real problem.
	if _, nested := spec["spec"]; nested {
		if _, hasKind := spec["kind"]; hasKind {
			return nil, fmt.Errorf(
				"spec.virtualMachineTemplate must contain the VirtualMachine spec only " +
					"(runStrategy, dataVolumeTemplates, template) — not a full VirtualMachine " +
					"object with apiVersion/kind/metadata; move the contents of its .spec up one level")
		}
	}
	t := true
	vmObj := map[string]interface{}{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachine",
		"metadata": map[string]interface{}{
			"name":      vvm.Name,
			"namespace": vvm.Namespace,
			"ownerReferences": []interface{}{map[string]interface{}{
				"apiVersion":         "vpc.rovs.ibm.com/v1alpha1",
				"kind":               "VPCVirtualMachine",
				"name":               vvm.Name,
				"uid":                string(vvm.UID),
				"controller":         t,
				"blockOwnerDeletion": t,
			}},
		},
		"spec": spec,
	}

	var cloudInit []CloudInitIP
	for _, n := range vvm.Spec.Networks {
		mi, ok := macIP[n.Name]
		if !ok {
			return nil, fmt.Errorf("no MAC/IP for network %q", n.Name)
		}
		// Append interface + network entries for this LocalNet.
		appendInterfaceAndNetwork(vmObj, n.Name, n.CUDNRef, mi.MAC)
		cloudInit = append(cloudInit, CloudInitIP{
			IP: mi.IP, MAC: mi.MAC, Name: n.Name,
			PrefixLength: mi.PrefixLength, Gateway: mi.Gateway,
			Nameservers: mi.Nameservers,
		})
	}
	InjectCloudInitNetwork(vmObj, cloudInit)

	return &unstructured.Unstructured{Object: vmObj}, nil
}

// appendInterfaceAndNetwork adds a bridge/localnet interface (with MAC) and a
// matching multus network to the VM spec. The interface and network entry are
// both named after the logical network name (name), while the multus networkName
// references the CUDN/NAD (cudnRef) so KubeVirt attaches to the correct NAD.
func appendInterfaceAndNetwork(vmObj map[string]interface{}, name, cudnRef, mac string) {
	ifaces, _, _ := unstructured.NestedSlice(vmObj, "spec", "template", "spec", "domain", "devices", "interfaces")
	ifaces = append(ifaces, map[string]interface{}{
		"name":       name,
		"bridge":     map[string]interface{}{},
		"macAddress": mac,
	})
	_ = unstructured.SetNestedSlice(vmObj, ifaces, "spec", "template", "spec", "domain", "devices", "interfaces")

	nets, _, _ := unstructured.NestedSlice(vmObj, "spec", "template", "spec", "networks")
	nets = append(nets, map[string]interface{}{
		"name":   name,
		"multus": map[string]interface{}{"networkName": cudnRef},
	})
	_ = unstructured.SetNestedSlice(vmObj, nets, "spec", "template", "spec", "networks")
}
