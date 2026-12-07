package firewall

import (
	"reflect"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestWorkloadsFromVPCVMs(t *testing.T) {
	vms := []v1alpha1.VPCVirtualMachine{
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ns1", Name: "vvm1", Labels: map[string]string{"tier": "db"}},
			Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{
				{Name: "eth1", CUDNRef: "vlan250"},
				{Name: "eth2", CUDNRef: "vlan300"},
			}},
			Status: v1alpha1.VPCVirtualMachineStatus{
				VirtualMachineName: "kv1",
				Networks:           []v1alpha1.VPCVMNetworkStatus{{Name: "eth1", IP: "10.0.0.5"}},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ns2", Name: "vvm2"},
			Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "eth1", CUDNRef: "vlan250"}}},
		},
	}
	want := []Workload{
		{
			Namespace: "ns1", Name: "vvm1", VMName: "kv1", Labels: map[string]string{"tier": "db"},
			Ports: []Port{
				{Network: "vlan250", Name: "eth1", IP: "10.0.0.5"},
				{Network: "vlan300", Name: "eth2"},
			},
		},
		{
			Namespace: "ns2", Name: "vvm2", VMName: "vvm2",
			Ports: []Port{{Network: "vlan250", Name: "eth1"}},
		},
	}
	if got := WorkloadsFromVPCVMs(vms); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
