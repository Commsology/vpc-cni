package handler

import (
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Management values describe whether this tool manages a network's VPC side.
const (
	ManagementManaged    = "managed"
	ManagementAdopted    = "managed-adopted"
	ManagementNotManaged = "not-managed"
	ManagementLayer2     = "layer2"
)

// NetworkManagement reports whether this tool manages the VPC side of a CUDN
// or UDN. Layer2 networks have no VPC side. A network is managed once the
// operator has recorded a subnet on it or put its cleanup finalizer on it;
// opt-in annotations alone (for example a VLAN ID) do not make it managed.
func NetworkManagement(obj *unstructured.Unstructured) string {
	topology, _, _ := unstructured.NestedString(obj.Object, "spec", "topology")
	if topology == "" {
		topology, _, _ = unstructured.NestedString(obj.Object, "spec", "network", "topology")
	}
	if topology == "Layer2" {
		return ManagementLayer2
	}

	annots := obj.GetAnnotations()
	if annots[annotations.SubnetID] != "" {
		if annots[annotations.SubnetAdopted] == "true" {
			return ManagementAdopted
		}
		return ManagementManaged
	}
	for _, f := range obj.GetFinalizers() {
		if f == finalizers.CUDNCleanup || f == finalizers.UDNCleanup {
			return ManagementManaged
		}
	}
	return ManagementNotManaged
}
