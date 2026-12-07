package handler

import (
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// cudnWithLayer2IPAM builds a minimal ClusterUserDefinedNetwork with a Layer2
// secondary network and the given IPAM mode.
func cudnWithLayer2IPAM(ipamMode string) *unstructured.Unstructured {
	layer2 := map[string]interface{}{"role": "Secondary"}
	if ipamMode != "" {
		layer2["ipam"] = map[string]interface{}{"mode": ipamMode}
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1",
		"kind":       "ClusterUserDefinedNetwork",
		"metadata":   map[string]interface{}{"name": "nrt-l2"},
		"spec": map[string]interface{}{
			"network": map[string]interface{}{
				"topology": "Layer2",
				"layer2":   layer2,
			},
		},
	}}
}

func TestUnstructuredToNetworkDef_IPMode(t *testing.T) {
	tests := []struct {
		name     string
		ipamMode string
		want     model.IPAssignmentMode
	}{
		{"disabled IPAM reports none", "Disabled", model.IPModeNone},
		{"enabled IPAM reports dhcp", "Enabled", model.IPModeDHCP},
		{"absent IPAM defaults to dhcp", "", model.IPModeDHCP},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			nd := unstructuredToNetworkDef(cudnWithLayer2IPAM(tc.ipamMode), "ClusterUserDefinedNetwork")
			if nd.IPMode != tc.want {
				t.Fatalf("IPMode = %q, want %q", nd.IPMode, tc.want)
			}
		})
	}
}

func TestUnstructuredToNetworkDef_LocalNetIPModeUnaffectedByIPAM(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"kind":     "ClusterUserDefinedNetwork",
		"metadata": map[string]interface{}{"name": "ln"},
		"spec": map[string]interface{}{
			"network": map[string]interface{}{
				"topology": "Localnet",
				"localnet": map[string]interface{}{
					"role": "Secondary",
					"ipam": map[string]interface{}{"mode": "Disabled"},
				},
			},
		},
	}}
	nd := unstructuredToNetworkDef(obj, "ClusterUserDefinedNetwork")
	if nd.IPMode != model.IPModeStaticReserved {
		t.Fatalf("LocalNet IPMode = %q, want %q", nd.IPMode, model.IPModeStaticReserved)
	}
}
