package firewall

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// KubeVirtGV is the KubeVirt API group and version.
var KubeVirtGV = schema.GroupVersion{Group: "kubevirt.io", Version: "v1"}

// launcherSelector picks KubeVirt launcher pods: their status.podIPs hold a
// running VM's pod network address.
var launcherSelector = client.MatchingLabels{"kubevirt.io": "virt-launcher"}

// Loaded is every workload, with the KubeVirt objects it was built from.
type Loaded struct {
	Workloads []Workload
	VMs, VMIs []unstructured.Unstructured
}

// LoadWorkloads builds every member: the VPCVirtualMachines and the KubeVirt
// VMs with a primary port (see Workloads).
func LoadWorkloads(ctx context.Context, c client.Reader, vvms []v1alpha1.VPCVirtualMachine, nets NetworkObjects) (Loaded, error) {
	vms, err := ListKubeVirt(ctx, c, "VirtualMachineList")
	if err != nil {
		return Loaded{}, err
	}
	vmis, err := ListKubeVirt(ctx, c, "VirtualMachineInstanceList")
	if err != nil {
		return Loaded{}, err
	}
	var pods corev1.PodList
	if err := c.List(ctx, &pods, launcherSelector); err != nil {
		return Loaded{}, fmt.Errorf("list launcher pods: %w", err)
	}
	primary, claims, err := LoadPrimaryInputs(ctx, c, nets)
	if err != nil {
		return Loaded{}, err
	}
	return Loaded{Workloads: Workloads(vvms, vms, vmis, pods.Items, primary, claims), VMs: vms, VMIs: vmis}, nil
}

// ListKubeVirt lists a kubevirt.io/v1 kind. A cluster without KubeVirt has
// none, so a kind that is not served gives an empty list.
func ListKubeVirt(ctx context.Context, c client.Reader, listKind string) ([]unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(KubeVirtGV.WithKind(listKind))
	if err := c.List(ctx, l); err != nil {
		if meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list %s: %w", listKind, err)
	}
	return l.Items, nil
}
