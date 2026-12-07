package handler

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// localnetCUDN builds a LocalNet ClusterUserDefinedNetwork with an access VLAN in its
// OVN spec and, optionally, the operator's vlan-id annotation.
func localnetCUDN(vlan int64, annotation string) *unstructured.Unstructured {
	meta := map[string]interface{}{"name": "vsrx-north"}
	if annotation != "" {
		meta["annotations"] = map[string]interface{}{"vpc.rovs.ibm.com/vlan-id": annotation}
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1",
		"kind":       "ClusterUserDefinedNetwork",
		"metadata":   meta,
		"spec": map[string]interface{}{
			"network": map[string]interface{}{
				"topology": "Localnet",
				"localnet": map[string]interface{}{
					"role": "Secondary",
					"vlan": map[string]interface{}{
						"mode":   "Access",
						"access": map[string]interface{}{"id": vlan},
					},
				},
			},
		},
	}}
}

func TestUnstructuredToNetworkDef_VLANFromOVNSpec(t *testing.T) {
	// An unmanaged LocalNet carries its VLAN only in the OVN spec.
	nd := unstructuredToNetworkDef(localnetCUDN(190, ""), "ClusterUserDefinedNetwork")
	if nd.VLANID != "190" {
		t.Fatalf("VLANID = %q, want 190", nd.VLANID)
	}
}

func TestUnstructuredToNetworkDef_VLANAnnotationWins(t *testing.T) {
	nd := unstructuredToNetworkDef(localnetCUDN(190, "191"), "ClusterUserDefinedNetwork")
	if nd.VLANID != "191" {
		t.Fatalf("VLANID = %q, want the annotation value 191", nd.VLANID)
	}
}

func TestUnstructuredToNetworkDef_NoVLANWhenLayer2(t *testing.T) {
	nd := unstructuredToNetworkDef(cudnWithLayer2IPAM(""), "ClusterUserDefinedNetwork")
	if nd.VLANID != "" {
		t.Fatalf("VLANID = %q, want empty for a Layer2 network", nd.VLANID)
	}
}
